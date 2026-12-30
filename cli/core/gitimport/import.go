// Package gitimport copies the history of a git repository to an scm server,
// one changeset for each commit. It reads git on the client, with the user's
// own git and access, so the server needs neither.
package gitimport

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	scmv1 "github.com/behinddwalls/scm/api/scm/v1"
	"github.com/behinddwalls/scm/cli/core/remote"
	"github.com/behinddwalls/scm/platform/base/object"
)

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
	// Files up to maxBuffered stay in memory between hashing and upload. Larger
	// ones are read from git a second time.
	maxBuffered = 1 << 20
	// maxPending is how much waits in memory before it is uploaded.
	maxPending = 16 << 20
)

// ErrNameTaken means that the repository on the server holds something that has
// nothing in common with what was to be imported.
var ErrNameTaken = errors.New("the repository already holds another history")

// Import copies to repo every commit on the branch that the server does not
// have yet. After an interruption, running it again continues where it stopped.
// If it would replace an unrelated history, it uploads nothing and returns
// ErrNameTaken.
//
// Progress may be nil. Otherwise it is called as commits are recorded.
func Import(ctx context.Context, src *Source, dst *remote.Client, repo string, progress func(done, total int)) (Report, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	info, err := dst.GetInfo(ctx)
	if err != nil {
		return Report{}, err
	}
	refs, err := src.commits(ctx)
	if err != nil {
		return Report{}, err
	}
	im := &importer{
		dst: dst, repo: repo, git: src.git, maxBlobSize: info.MaxBlobSize,
		progress: progress, total: len(refs),
		blobs: make(map[string]blob), noticed: make(map[Notice]bool),
	}
	todo, err := im.notImported(ctx, refs)
	if err != nil {
		return Report{}, fmt.Errorf("looking up imported commits: %w", err)
	}
	updateMain, err := im.planRefs(ctx, src)
	if err != nil {
		return Report{}, err
	}
	if len(todo) > 0 {
		if err := im.copy(ctx, todo); err != nil {
			return im.report, err
		}
	}
	if err := im.finish(ctx, src, updateMain); err != nil {
		return im.report, fmt.Errorf("moving git/%s: %w", src.Branch, err)
	}
	return im.report, nil
}

type importer struct {
	dst         *remote.Client
	repo        string
	git         gitDir
	objects     *objects
	maxBlobSize int64
	progress    func(done, total int)
	total       int
	report      Report
	noticed     map[Notice]bool // with an empty GitCommit

	blobs map[string]blob // by git ID

	// pending holds the files that wait for upload, and commits those that wait
	// for their files.
	pending     []remote.Blob
	pendingSize int64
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
		resp, err := im.dst.Import.FindImportedCommits(ctx, connect.NewRequest(req))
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

// planRefs decides whether main should move along with git/<branch>, and makes
// sure that neither belongs to an unrelated history.
func (im *importer) planRefs(ctx context.Context, src *Source) (updateMain bool, err error) {
	hasMain, err := im.hasRef(ctx, "main")
	if err != nil {
		return false, err
	}
	hasBranch, err := im.hasRef(ctx, "git/"+src.Branch)
	if err != nil {
		return false, err
	}
	// A branch that was asked for by name should not take main over, but a new
	// repository needs a main.
	updateMain = src.IsDefault || !hasMain
	if im.report.Existing == 0 && (hasBranch || hasMain && updateMain) {
		return false, ErrNameTaken
	}
	return updateMain, nil
}

func (im *importer) hasRef(ctx context.Context, name string) (bool, error) {
	_, err := im.dst.Refs.GetRef(ctx, connect.NewRequest(&scmv1.GetRefRequest{Repo: im.repo, Name: name}))
	if connect.CodeOf(err) == connect.CodeNotFound {
		return false, nil
	}
	return err == nil, err
}

// finish moves the refs. It runs even when there was nothing new to import,
// because an earlier import may have stopped just before this.
func (im *importer) finish(ctx context.Context, src *Source, updateMain bool) error {
	resp, err := im.dst.Import.FinishImport(ctx, connect.NewRequest(&scmv1.FinishImportRequest{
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
		change, err := im.change(ctx, f, c.id)
		if err != nil {
			return err
		}
		if change != nil {
			changes = append(changes, change)
		}
	}
	gc := &scmv1.GitCommit{
		GitCommit: c.id, ParentGitCommits: c.parents, Changes: changes,
		Author: apiSignature(c.author), Committer: apiSignature(c.committer), Message: c.message,
	}
	im.commits = append(im.commits, gc)
	im.commitsSize += proto.Size(gc)
	return nil
}

func apiSignature(s signature) *scmv1.Signature {
	return &scmv1.Signature{
		Name: s.name, Email: s.email,
		UnixSeconds: s.unixSeconds, OffsetMinutes: int32(s.offsetMinutes),
	}
}

// change returns what a changed path means here, or nil if it means nothing.
//
// It looks only at what the path is now. What is there on the server may differ
// from git's old side, because an earlier version may have been left out. The
// server knows, and ignores changes that have no effect.
func (im *importer) change(ctx context.Context, f fileChange, commit string) (*scmv1.Change, error) {
	mode, skip, err := convertMode(f.path, f.newMode)
	if err != nil {
		return nil, err
	}
	if mode != 0 {
		b, err := im.content(ctx, f.newBlob)
		if err != nil {
			return nil, err
		}
		if b.lfs && mode != scmv1.Mode_MODE_SYMLINK {
			im.notice(LFSPointer, f.path, commit)
		}
		if b.id != "" {
			return &scmv1.Change{Path: f.path, Mode: mode, BlobId: b.id}, nil
		}
		skip = SkippedSize
	}
	if skip != "" && f.newMode != 0 {
		im.notice(skip, f.path, commit)
	}
	if skip == SkippedPath || f.oldMode == 0 {
		return nil, nil // it was never there
	}
	return &scmv1.Change{Path: f.path, Deleted: true}, nil
}

// convertMode returns the mode that a path gets here. It is zero if the path
// was deleted in git, or has to be left out for the reason returned.
func convertMode(path string, gitMode uint32) (scmv1.Mode, Reason, error) {
	if object.ValidatePath(path) != nil {
		return 0, SkippedPath, nil
	}
	switch gitMode & gitTypeMask {
	case 0:
		return 0, "", nil
	case gitRegular:
		if gitMode&0o100 != 0 {
			return scmv1.Mode_MODE_EXECUTABLE, "", nil
		}
		return scmv1.Mode_MODE_FILE, "", nil
	case gitSymlink:
		return scmv1.Mode_MODE_SYMLINK, "", nil
	case gitSubmodule:
		return 0, SkippedSubmodule, nil
	}
	return 0, "", fmt.Errorf("%q has unknown git mode %o", path, gitMode)
}

// content looks up a git blob, and queues it for upload the first time.
func (im *importer) content(ctx context.Context, gitBlob string) (blob, error) {
	if b, ok := im.blobs[gitBlob]; ok {
		return b, nil
	}
	size, err := im.objects.size(gitBlob)
	if err != nil {
		return blob{}, err
	}
	var b blob
	if size <= im.maxBlobSize {
		if b, err = im.queue(ctx, gitBlob, size); err != nil {
			return blob{}, err
		}
	}
	im.blobs[gitBlob] = b
	return b, nil
}

// queue hashes a git blob and lines it up for upload.
func (im *importer) queue(ctx context.Context, gitBlob string, size int64) (blob, error) {
	hash := object.NewHasher(object.KindBlob)
	var content bytes.Buffer // stays empty for a large blob
	open := func() (io.ReadCloser, error) { return im.git.open(ctx, gitBlob) }
	var w io.Writer = hash
	if size <= maxBuffered {
		w = io.MultiWriter(hash, &content)
		open = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(content.Bytes())), nil }
	}
	if err := im.objects.copy(w, gitBlob); err != nil {
		return blob{}, err
	}
	id := hash.ID()
	im.pending = append(im.pending, remote.Blob{ID: id, Size: size, Name: "git blob " + gitBlob, Open: open})
	im.pendingSize += int64(content.Len())
	b := blob{id: id.String(), lfs: isLFSPointer(content.Bytes())}
	if len(im.pending) == maxItems || im.pendingSize > maxPending {
		return b, im.upload(ctx)
	}
	return b, nil
}

func (im *importer) upload(ctx context.Context) error {
	if err := im.dst.Upload(ctx, im.repo, im.pending); err != nil {
		return fmt.Errorf("uploading files: %w", err)
	}
	im.pending, im.pendingSize = nil, 0
	return nil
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
	if err := im.upload(ctx); err != nil {
		return err
	}
	_, err := im.dst.Import.ImportCommits(ctx, connect.NewRequest(&scmv1.ImportCommitsRequest{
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
