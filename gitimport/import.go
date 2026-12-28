// Package gitimport copies the history of a git repository to an scm server,
// one changeset for each commit. It reads git on the client, with the user's
// own git and access, so the server needs neither.
package gitimport

import (
	"bytes"
	"context"
	"fmt"
	"slices"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	scmv1 "github.com/behinddwalls/scm/api/scm/v1"
	"github.com/behinddwalls/scm/api/scm/v1/scmv1connect"
	"github.com/behinddwalls/scm/object"
)

// Server holds the parts of the API that an import uses.
type Server struct {
	Info    scmv1connect.ServerServiceClient
	Blobs   scmv1connect.BlobServiceClient
	Refs    scmv1connect.RefServiceClient
	Imports scmv1connect.ImportServiceClient
}

// Report says what an import did.
type Report struct {
	// Imported counts the new changesets, and Existing the commits that an
	// earlier import had already recorded.
	Imported, Existing int
	// Head is the changeset of the branch's newest commit.
	Head string
	// MainUpdated is false if main was left alone.
	MainUpdated bool
	// Notices lists what differs from git, once for each path and reason.
	Notices []Notice
}

// Notice reports something that was not copied exactly as it is in git.
type Notice struct {
	Reason Reason
	// Path is empty when the notice is about the commit itself.
	Path string
	// GitCommit is the first commit in which it was seen.
	GitCommit string
}

// Reason says why there is a Notice.
type Reason string

const (
	// SkippedSubmodule means that a submodule was left out.
	SkippedSubmodule Reason = "submodule"
	// SkippedPath means that a file was left out because its path is not
	// allowed here.
	SkippedPath Reason = "path not allowed"
	// SkippedSize means that a version of a file was left out because it is
	// too large. Smaller versions of the same file are kept.
	SkippedSize Reason = "too large"
	// LFSPointer means that a file is stored in Git LFS, so only the short
	// text that points to it was imported.
	LFSPointer Reason = "Git LFS pointer"
	// AlteredText means that a commit's names, message or dates were not valid
	// and the bad parts were replaced.
	AlteredText Reason = "invalid text or date"
)

const (
	// maxItems is how many IDs the server takes in one lookup.
	maxItems = 1000
	// maxCommits and maxCommitsSize limit how many commits are read before they
	// are recorded, and so about how much an interruption can lose. The size
	// keeps a request well under the server's limit of 64 MiB.
	maxCommits     = 200
	maxCommitsSize = 16 << 20
)

// Import copies to repo every commit on the branch that the server does not
// have yet. After an interruption, running it again continues where it stopped.
//
// Progress may be nil. Otherwise it is called as commits are recorded.
func Import(ctx context.Context, src *Source, dst Server, repo string, progress func(done, total int)) (Report, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	info, err := dst.Info.GetInfo(ctx, connect.NewRequest(&scmv1.GetInfoRequest{}))
	if err != nil {
		return Report{}, err
	}
	refs, err := src.commits(ctx)
	if err != nil {
		return Report{}, err
	}
	im := &importer{
		dst: dst, repo: repo, git: src.git, maxBlobSize: info.Msg.MaxBlobSize,
		progress: progress, total: len(refs),
		upload: &uploader{client: dst.Blobs, repo: repo, git: src.git},
		blobs:  make(map[string]blob), noticed: make(map[Notice]bool),
	}
	todo, err := im.notImported(ctx, refs)
	if err != nil {
		return Report{}, fmt.Errorf("looking up imported commits: %w", err)
	}
	if len(todo) > 0 {
		if err := im.copy(ctx, todo); err != nil {
			return im.report, err
		}
	}
	if err := im.finish(ctx, src); err != nil {
		return im.report, fmt.Errorf("moving git/%s: %w", src.Branch, err)
	}
	return im.report, nil
}

type importer struct {
	dst         Server
	repo        string
	git         gitDir
	objects     *objects
	maxBlobSize int64
	progress    func(done, total int)
	total       int
	report      Report
	noticed     map[Notice]bool // with an empty GitCommit

	blobs  map[string]blob // by git ID
	upload *uploader

	// commits wait here until their files are uploaded.
	commits     []*scmv1.GitCommit
	commitsSize int
}

// blob is what is known about a git blob.
type blob struct {
	id  string // empty if the blob is too large
	lfs bool
}

// notImported returns the commits that the server has no record of.
func (im *importer) notImported(ctx context.Context, refs []commitRef) ([]commitRef, error) {
	var todo []commitRef
	for batch := range slices.Chunk(refs, maxItems) {
		req := &scmv1.FindImportedCommitsRequest{Repo: im.repo}
		for _, r := range batch {
			req.GitCommits = append(req.GitCommits, r.id)
		}
		resp, err := im.dst.Imports.FindImportedCommits(ctx, connect.NewRequest(req))
		if err != nil {
			return nil, err
		}
		found := make(map[string]bool)
		for _, c := range resp.Msg.Commits {
			found[c.GitCommit] = true
		}
		for _, r := range batch {
			if !found[r.id] {
				todo = append(todo, r)
			}
		}
	}
	im.report.Existing = len(refs) - len(todo)
	return todo, nil
}

// finish moves the refs. It runs even when there was nothing new to import,
// because an earlier import may have stopped just before this.
func (im *importer) finish(ctx context.Context, src *Source) error {
	// A branch that was asked for by name should not take main over, but a new
	// repository needs a main.
	updateMain := src.IsDefault
	if !updateMain {
		_, err := im.dst.Refs.GetRef(ctx, connect.NewRequest(&scmv1.GetRefRequest{Repo: im.repo, Name: "main"}))
		if err != nil && connect.CodeOf(err) != connect.CodeNotFound {
			return err
		}
		updateMain = err != nil
	}
	resp, err := im.dst.Imports.FinishImport(ctx, connect.NewRequest(&scmv1.FinishImportRequest{
		Repo: im.repo, Branch: src.Branch, HeadGitCommit: src.tip, UpdateMain: updateMain,
	}))
	if err != nil {
		return err
	}
	im.report.Head = resp.Msg.GetGitRef().GetChangesetId()
	im.report.MainUpdated = resp.Msg.MainUpdated
	return nil
}

func (im *importer) copy(ctx context.Context, refs []commitRef) error {
	h, err := im.git.history(ctx, refs)
	if err != nil {
		return err
	}
	defer h.close()
	if im.objects, err = im.git.objects(ctx); err != nil {
		return err
	}
	defer im.objects.close()

	for range refs {
		c, files, err := h.next()
		if err != nil {
			return err
		}
		if err := im.add(ctx, c, files); err != nil {
			return fmt.Errorf("commit %s: %w", c.id, err)
		}
		if len(im.commits) == maxCommits || im.commitsSize > maxCommitsSize {
			if err := im.record(ctx); err != nil {
				return err
			}
		}
	}
	return im.record(ctx)
}

func (im *importer) notice(reason Reason, path, commit string) {
	key := Notice{Reason: reason, Path: path}
	if reason == AlteredText {
		key.GitCommit = commit // each such commit is worth naming
	}
	if im.noticed[key] {
		return
	}
	im.noticed[key] = true
	key.GitCommit = commit
	im.report.Notices = append(im.report.Notices, key)
}

// add prepares a commit, and queues the files the server may not have.
func (im *importer) add(ctx context.Context, c commit, files []fileChange) error {
	if c.altered {
		im.notice(AlteredText, "", c.id)
	}
	var changes []*scmv1.Change
	for _, f := range files {
		// A file that was left out of the parent does not exist there, so both
		// sides are judged by the same rules. This relies on the server's size
		// limit staying the same between imports.
		oldMode, _, err := im.convert(ctx, f.path, f.oldMode, f.oldBlob, "")
		if err != nil {
			return err
		}
		newMode, id, err := im.convert(ctx, f.path, f.newMode, f.newBlob, c.id)
		if err != nil {
			return err
		}
		switch {
		case newMode == 0 && oldMode == 0:
		case newMode == 0:
			changes = append(changes, &scmv1.Change{Path: f.path, Deleted: true})
		case newMode == oldMode && f.newBlob == f.oldBlob:
			// Git records some permissions that make no difference here.
		default:
			changes = append(changes, &scmv1.Change{Path: f.path, Mode: newMode, BlobId: id})
		}
	}
	gc := &scmv1.GitCommit{
		GitCommit: c.id, ParentGitCommits: c.parents, Changes: changes,
		Author: c.author, Committer: c.committer, Message: c.message,
	}
	im.commits = append(im.commits, gc)
	im.commitsSize += proto.Size(gc)
	return nil
}

// convert returns the mode that a path has here, which is zero if there is
// nothing at the path in git or it is left out. For the new side of a change,
// commit names the commit; then the file is also hashed, queued for upload and
// reported if it needs to be.
func (im *importer) convert(ctx context.Context, path string, gitMode uint32, gitBlob, commit string) (scmv1.Mode, string, error) {
	isNew := commit != ""
	skip := func(reason Reason) (scmv1.Mode, string, error) {
		if isNew {
			im.notice(reason, path, commit)
		}
		return 0, "", nil
	}
	var mode scmv1.Mode
	switch gitMode & gitTypeMask {
	case 0:
		return 0, "", nil
	case gitRegular:
		mode = scmv1.Mode_MODE_FILE
		if gitMode&0o100 != 0 {
			mode = scmv1.Mode_MODE_EXECUTABLE
		}
	case gitSymlink:
		mode = scmv1.Mode_MODE_SYMLINK
	case gitSubmodule:
		return skip(SkippedSubmodule)
	default:
		return 0, "", fmt.Errorf("%q has unknown git mode %o", path, gitMode)
	}
	if object.ValidatePath(path) != nil {
		return skip(SkippedPath)
	}

	b, known := im.blobs[gitBlob]
	if !known {
		size, err := im.objects.size(gitBlob)
		if err != nil {
			return 0, "", err
		}
		switch {
		case size > im.maxBlobSize:
			im.blobs[gitBlob] = b // without an ID
		case isNew:
			if b, err = im.queue(ctx, gitBlob, size); err != nil {
				return 0, "", err
			}
			im.blobs[gitBlob] = b
		default:
			return mode, "", nil // the old side's ID is not needed
		}
	}
	if b.id == "" {
		return skip(SkippedSize)
	}
	if isNew && b.lfs && mode != scmv1.Mode_MODE_SYMLINK {
		im.notice(LFSPointer, path, commit)
	}
	return mode, b.id, nil
}

// queue hashes a git blob and lines it up for upload.
func (im *importer) queue(ctx context.Context, gitBlob string, size int64) (blob, error) {
	hash := object.NewHasher(object.KindBlob)
	p := pendingBlob{git: gitBlob, size: size}
	if size <= maxSmallBlob {
		var buf bytes.Buffer
		if err := im.objects.copy(&buf, gitBlob); err != nil {
			return blob{}, err
		}
		p.content = buf.Bytes()
		hash.Write(p.content)
	} else if err := im.objects.copy(hash, gitBlob); err != nil {
		return blob{}, err
	}
	p.id = hash.ID().String()
	return blob{id: p.id, lfs: isLFSPointer(p.content)}, im.upload.add(ctx, p)
}

func isLFSPointer(content []byte) bool {
	return bytes.HasPrefix(content, []byte("version https://git-lfs.github.com/spec/"))
}

// record uploads what the waiting commits need and then creates their
// changesets.
func (im *importer) record(ctx context.Context) error {
	if len(im.commits) == 0 {
		return nil
	}
	if err := im.upload.flush(ctx); err != nil {
		return err
	}
	_, err := im.dst.Imports.ImportCommits(ctx, connect.NewRequest(&scmv1.ImportCommitsRequest{
		Repo: im.repo, Commits: im.commits,
	}))
	if err != nil {
		return fmt.Errorf("creating changesets for commits %s to %s: %w",
			im.commits[0].GitCommit, im.commits[len(im.commits)-1].GitCommit, err)
	}
	im.report.Imported += len(im.commits)
	im.commits, im.commitsSize = nil, 0
	if im.progress != nil {
		im.progress(im.report.Existing+im.report.Imported, im.total)
	}
	return nil
}
