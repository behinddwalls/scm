// Command foldername fails if a folder has a plural name, such as docs. With one form for
// all, nobody has to remember which folder has which.
//
//	./tool/bazel run //tool/linter/foldername
package main

import (
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// singular has words that end like a plural and aren't one.
var singular = []string{"postgres"}

func main() {
	root := os.Getenv("BUILD_WORKSPACE_DIRECTORY")
	if root == "" || len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "usage: ./tool/bazel run //tool/linter/foldername")
		os.Exit(2)
	}
	files, err := list(root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "foldername: %v\n", err)
		os.Exit(1)
	}
	found := plurals(files)
	for _, folder := range found {
		fmt.Fprintf(os.Stderr, "%s: the name of a folder is singular, such as doc and not docs\n", folder)
	}
	if len(found) > 0 {
		fmt.Fprintln(os.Stderr, "If a name isn't a plural, add it to the list in tool/linter/foldername/main.go.")
		os.Exit(1)
	}
}

// list returns the files that are in the repository now, also those that aren't committed
// yet, but not those that git ignores.
func list(root string) ([]string, error) {
	cmd := exec.Command("git", "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	cmd.Dir = root
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git ls-files: %w", err)
	}
	files := strings.FieldsFunc(string(out), func(r rune) bool { return r == 0 })
	return slices.DeleteFunc(files, func(file string) bool {
		_, err := os.Lstat(filepath.Join(root, file))
		return err != nil // deleted, but still in git's index
	}), nil
}

// plurals returns the folders with a plural name that hold any of the files, sorted.
// It leaves out what is in a folder such as .github, because the program that reads that
// one chooses the names in it.
func plurals(files []string) []string {
	var found []string
	for _, file := range files {
		if strings.HasPrefix(file, ".") {
			continue
		}
		for dir := path.Dir(file); dir != "."; dir = path.Dir(dir) {
			if plural(path.Base(dir)) {
				found = append(found, dir)
			}
		}
	}
	slices.Sort(found)
	return slices.Compact(found)
}

// plural guesses from the end of a name, so it misses such as "children" and "apis".
func plural(name string) bool {
	if !strings.HasSuffix(name, "s") || slices.Contains(singular, name) {
		return false
	}
	for _, end := range []string{"ss", "us", "is"} { // such as access, status and analysis
		if strings.HasSuffix(name, end) {
			return false
		}
	}
	return true
}
