package gitimport

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// commitRef is a commit's place in the history.
type commitRef struct {
	id      string
	parents []string
}

// signature says who did something, and when.
type signature struct {
	name, email   string
	unixSeconds   int64
	offsetMinutes int // east of UTC
}

// commit is what a changeset takes from a git commit, apart from its files.
type commit struct {
	commitRef
	author, committer signature
	message           string
	// altered means that some text was not valid, or a date was not usable,
	// and had to be replaced.
	altered bool
}

// fileChange is one path that differs from the commit's first parent. A mode of
// zero means that there was nothing at the path on that side.
type fileChange struct {
	path             string
	oldMode, newMode uint32
	oldBlob, newBlob string
}

// Git's file modes, of which only these kinds exist.
const (
	gitTypeMask  = 0o170000
	gitRegular   = 0o100000
	gitSymlink   = 0o120000
	gitSubmodule = 0o160000
)

// commits lists everything the branch contains, parents before children.
func (s *Source) commits(ctx context.Context) ([]commitRef, error) {
	out, err := s.git.output(ctx, "rev-list", "--topo-order", "--reverse", "--parents", s.tip)
	if err != nil {
		return nil, err
	}
	var refs []commitRef
	for line := range strings.Lines(out) {
		ids := strings.Fields(line)
		refs = append(refs, commitRef{id: ids[0], parents: ids[1:]})
	}
	return refs, nil
}

// history reads the details and changed files of a list of commits, in order.
// It runs git twice for the whole list, not once or more for each commit.
type history struct {
	refs    []commitRef
	details *process
	diffs   *process
	// header is the commit line that ended the previous commit's changes.
	header string
}

func (g gitDir) history(ctx context.Context, refs []commitRef) (*history, error) {
	var ids, pairs strings.Builder
	for _, r := range refs {
		ids.WriteString(r.id + "\n")
		pairs.WriteString(r.id)
		if len(r.parents) > 0 {
			pairs.WriteString(" " + r.parents[0])
		}
		pairs.WriteString("\n")
	}
	details, err := g.start(ctx, strings.NewReader(ids.String()),
		"rev-list", "--stdin", "--no-walk=unsorted", "--encoding=UTF-8", "--date=raw",
		"--format=%an%x00%ae%x00%ad%x00%cn%x00%ce%x00%cd%x00%B%x00")
	if err != nil {
		return nil, err
	}
	diffs, err := g.start(ctx, strings.NewReader(pairs.String()),
		"diff-tree", "--stdin", "--root", "--always", "-r", "-z", "--raw",
		"--no-abbrev", "--no-renames", "--ignore-submodules=none")
	if err != nil {
		details.close()
		return nil, err
	}
	return &history{refs: refs, details: details, diffs: diffs}, nil
}

func (h *history) close() {
	h.details.close()
	h.diffs.close()
}

// next returns the next commit in the list.
func (h *history) next() (commit, []fileChange, error) {
	ref := h.refs[0]
	h.refs = h.refs[1:]
	c, err := h.readDetails(ref)
	if err != nil {
		return commit{}, nil, fmt.Errorf("commit %s: %w", ref.id, err)
	}
	files, err := h.readFiles(ref.id)
	if err != nil {
		return commit{}, nil, fmt.Errorf("commit %s: %w", ref.id, err)
	}
	return c, files, nil
}

func (h *history) readDetails(ref commitRef) (commit, error) {
	line, err := h.details.stdout.ReadString('\n')
	if err != nil {
		return commit{}, h.details.ended(err)
	}
	if line != "commit "+ref.id+"\n" {
		return commit{}, fmt.Errorf("unexpected output from git rev-list: %q", line)
	}
	var fields [7]string
	for i := range fields {
		if fields[i], err = h.details.field(); err != nil {
			return commit{}, err
		}
	}
	if _, err := h.details.stdout.Discard(1); err != nil { // a line break follows
		return commit{}, h.details.ended(err)
	}
	c := commit{commitRef: ref}
	c.author = c.signature(fields[0], fields[1], fields[2])
	c.committer = c.signature(fields[3], fields[4], fields[5])
	c.message = c.text(fields[6])
	return c, nil
}

func (c *commit) text(s string) string {
	if utf8.ValidString(s) {
		return s
	}
	c.altered = true
	return strings.ToValidUTF8(s, "\uFFFD")
}

// signature reads a date such as "1700000000 +0530". Old tools wrote some dates
// that make no sense, and a history should not be impossible to import for it.
func (c *commit) signature(name, email, date string) signature {
	s := signature{name: c.text(name), email: c.text(email)}
	seconds, zone, _ := strings.Cut(date, " ")
	unix, err := strconv.ParseInt(seconds, 10, 64)
	if err != nil {
		c.altered = true
		return s
	}
	s.unixSeconds = unix
	offset, err := strconv.Atoi(zone)
	minutes := offset/100*60 + offset%100 // both parts carry the sign
	if err != nil || minutes <= -100*60 || minutes >= 100*60 {
		c.altered = true
		return s
	}
	s.offsetMinutes = minutes
	return s
}

// readFiles reads the commit's line and then its changes, which end at the next
// commit's line or at the end of the output.
func (h *history) readFiles(id string) ([]fileChange, error) {
	if h.header == "" {
		header, err := h.diffs.field()
		if err != nil {
			return nil, err
		}
		h.header = header
	}
	if h.header != id {
		return nil, fmt.Errorf("unexpected output from git diff-tree: %q", h.header)
	}
	h.header = ""
	var files []fileChange
	for {
		// Only the last commit may be followed by the end of the output.
		if len(h.refs) == 0 {
			if _, err := h.diffs.stdout.Peek(1); err != nil {
				if h.diffs.wait() != nil {
					return nil, h.diffs.ended(err)
				}
				return files, nil
			}
		}
		line, err := h.diffs.field()
		if err != nil {
			return nil, err
		}
		if !strings.HasPrefix(line, ":") {
			h.header = line
			return files, nil
		}
		f, err := parseChange(line)
		if err != nil {
			return nil, err
		}
		if f.path, err = h.diffs.field(); err != nil {
			return nil, err
		}
		files = append(files, f)
	}
}

// parseChange reads a line such as ":100644 100755 <old> <new> M".
func parseChange(line string) (fileChange, error) {
	fields := strings.Fields(strings.TrimPrefix(line, ":"))
	if len(fields) != 5 {
		return fileChange{}, fmt.Errorf("unexpected output from git diff-tree: %q", line)
	}
	oldMode, err1 := strconv.ParseUint(fields[0], 8, 32)
	newMode, err2 := strconv.ParseUint(fields[1], 8, 32)
	if err1 != nil || err2 != nil {
		return fileChange{}, fmt.Errorf("unexpected output from git diff-tree: %q", line)
	}
	return fileChange{
		oldMode: uint32(oldMode), newMode: uint32(newMode),
		oldBlob: fields[2], newBlob: fields[3],
	}, nil
}
