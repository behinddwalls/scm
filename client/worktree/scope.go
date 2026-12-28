package worktree

import (
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/behinddwalls/scm/object"
)

// Scope is the part of a repository that a checkout holds: some folders with
// all that is in them, and the files that lie directly in the folders above
// them. Those include the .gitignore files that apply to the folders. The empty
// Scope is the whole repository.
type Scope []string

// NewScope checks a list of folders, and sorts it.
func NewScope(folders []string) (Scope, error) {
	var s Scope
	for _, f := range folders {
		f = path.Clean(strings.Trim(f, "/"))
		if f == "." {
			return nil, nil // the top folder is everything
		}
		if err := object.ValidatePath(f); err != nil {
			return nil, fmt.Errorf("folder %q: %w", f, err)
		}
		s = append(s, f)
	}
	slices.Sort(s)
	return slices.Compact(s), nil
}

// Has reports whether a file belongs to the checkout.
func (s Scope) Has(file string) bool { return s.HasFolder(path.Dir(file)) }

// HasFolder reports whether the files directly in a folder belong to the
// checkout. The top folder is ".".
func (s Scope) HasFolder(dir string) bool {
	if len(s) == 0 || dir == "." {
		return true
	}
	for _, f := range s {
		if dir == f || strings.HasPrefix(dir, f+"/") || strings.HasPrefix(f, dir+"/") {
			return true
		}
	}
	return false
}

// HasAllOf reports whether a folder is in the checkout with all that is in it.
func (s Scope) HasAllOf(dir string) bool {
	return len(s) == 0 || slices.ContainsFunc(s, func(f string) bool {
		return dir == f || strings.HasPrefix(dir, f+"/")
	})
}
