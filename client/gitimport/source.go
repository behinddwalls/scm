package gitimport

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Source is one branch of a git repository on this machine.
type Source struct {
	// Branch is the branch's short name, such as "main".
	Branch string
	// IsDefault reports whether Branch is the branch git's HEAD names: the
	// default branch of a remote, or the one checked out in a local folder.
	IsDefault bool

	git gitDir
	tip string // the commit the branch pointed to when it was opened
	tmp string // the temporary clone to delete, if there is one
}

// SourceOptions adjusts Open. The zero value is ready to use.
type SourceOptions struct {
	// Branch is the branch to import. Empty means the one HEAD names.
	Branch string
	// Stderr receives git's own output while it clones.
	Stderr io.Writer
}

// Open prepares a git repository for import. The source is a local folder or
// anything git can clone. A clone is made with the user's own git, so it has
// their access, and it is deleted by Close.
func Open(ctx context.Context, source string, opts SourceOptions) (_ *Source, err error) {
	s := &Source{}
	defer func() {
		if err != nil {
			s.Close()
		}
	}()

	var head string // the short name of the branch that HEAD names
	info, statErr := os.Stat(source)
	switch {
	case statErr == nil && !info.IsDir():
		return nil, fmt.Errorf("%s is a file, not a git repository", source)
	case statErr == nil:
		if s.git, err = findGitDir(ctx, source); err != nil {
			return nil, err
		}
		// This fails if no branch is checked out, which leaves head empty.
		head, _ = s.git.output(ctx, "symbolic-ref", "--quiet", "--short", "HEAD")
	case isURL(source):
		if s.tmp, err = os.MkdirTemp("", "scm-import-*"); err != nil {
			return nil, err
		}
		s.git = gitDir(filepath.Join(s.tmp, "repo.git"))
		if err := s.git.clone(ctx, source, opts); err != nil {
			return nil, err
		}
		if head, err = remoteHead(ctx, source); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("%s is neither a folder nor a git URL such as https://github.com/you/project", source)
	}

	// Without its older commits, the oldest one left would look like the start
	// of the history, and the server would record it that way for good.
	shallow, err := s.git.output(ctx, "rev-parse", "--is-shallow-repository")
	if err != nil {
		return nil, err
	}
	if shallow == "true" {
		return nil, fmt.Errorf("%s is a shallow clone, so part of its history is missing; run git fetch --unshallow in it first", source)
	}

	s.Branch = cmp.Or(opts.Branch, head)
	if s.Branch == "" {
		return nil, fmt.Errorf("%s has no default branch, so name the branch to import", source)
	}
	s.IsDefault = s.Branch == head
	s.tip, err = s.git.output(ctx, "rev-parse", "--verify", "--quiet", "--end-of-options", "refs/heads/"+s.Branch+"^{commit}")
	if err != nil {
		return nil, fmt.Errorf("%s has no branch %q with commits on it", source, s.Branch)
	}
	return s, nil
}

// Close deletes the temporary clone, if there is one.
func (s *Source) Close() error {
	if s.tmp == "" {
		return nil
	}
	return os.RemoveAll(s.tmp)
}

// isURL recognizes URLs and the host:path form that ssh users write.
func isURL(s string) bool {
	if strings.Contains(s, "://") {
		return true
	}
	host, _, ok := strings.Cut(s, ":")
	return ok && host != "" && !strings.ContainsAny(host, `/\`)
}

// remoteHead asks for the default branch, because a clone of another branch does
// not record it. It returns nothing if the remote does not say.
func remoteHead(ctx context.Context, url string) (string, error) {
	out, err := run(gitCommand(ctx, "ls-remote", "--symref", "--", url, "HEAD"))
	if err != nil {
		return "", err
	}
	line, _, _ := strings.Cut(out, "\n") // such as "ref: refs/heads/main\tHEAD"
	ref, _, _ := strings.Cut(line, "\t")
	branch, _ := strings.CutPrefix(ref, "ref: refs/heads/")
	if branch == ref {
		return "", nil
	}
	return branch, nil
}

func findGitDir(ctx context.Context, folder string) (gitDir, error) {
	out, err := run(gitCommand(ctx, "-C", folder, "rev-parse", "--absolute-git-dir", "--show-prefix"))
	if err != nil {
		return "", err
	}
	dir, prefix, _ := strings.Cut(out, "\n")
	// Git also accepts any folder inside a repository. Importing the whole
	// repository would then be a surprise.
	if prefix != "" {
		return "", fmt.Errorf("%s is a folder inside a git repository, not the repository itself", folder)
	}
	return gitDir(dir), nil
}
