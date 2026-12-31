// Command licences writes the licences of Go and of every library inside a program to a
// file. Most of them ask for that wherever the program is handed out.
//
//	./tools/bazel run //tools/licences -- ./cli/scm cli/scm/release/THIRD_PARTY_LICENSES
package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/behinddwalls/scm/tools/gocmd"
)

func main() {
	root := os.Getenv("BUILD_WORKSPACE_DIRECTORY")
	if root == "" || len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: ./tools/bazel run //tools/licences -- <package> <file>")
		os.Exit(2)
	}
	if err := update(root, os.Args[1], os.Args[2]); err != nil {
		fmt.Fprintf(os.Stderr, "licences: %v\n", err)
		os.Exit(1)
	}
}

// update writes the file, or leaves it as it is after an error. Its path is relative to
// root.
func update(root, pkg, file string) error {
	software, err := contents(root, pkg)
	if err != nil {
		return err
	}
	content, err := licences(software)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(root, file), content, 0o644)
}

// licences returns the text of all licences in the folders that contents returned.
func licences(software []string) ([]byte, error) {
	var out bytes.Buffer
	out.WriteString("scm contains the software below, under these licences.\n")
	line := strings.Repeat("=", 80)
	for _, s := range software {
		name, dir, _ := strings.Cut(s, " ")
		files, err := licenceFiles(dir)
		if err != nil {
			return nil, err
		}
		if len(files) == 0 {
			return nil, fmt.Errorf("there is no licence for %s in %s", name, dir)
		}
		for _, file := range files {
			text, err := os.ReadFile(filepath.Join(dir, file))
			if err != nil {
				return nil, err
			}
			fmt.Fprintf(&out, "\n%s\n%s: %s\n%s\n\n%s", line, name, file, line, text)
		}
	}
	return out.Bytes(), nil
}

// contents returns what is inside the program: for each library and then for Go, its name,
// a space, and the folder that it is in.
func contents(root, pkg string) ([]string, error) {
	var libraries []string
	// The two systems may need different libraries.
	for _, system := range []string{"darwin", "linux"} {
		out, err := goOutput(root, []string{"GOOS=" + system}, "list", "-deps",
			"-f", "{{with .Module}}{{if not .Main}}{{.Path}} {{.Dir}}{{end}}{{end}}", pkg)
		if err != nil {
			return nil, err
		}
		libraries = append(libraries, strings.Split(out, "\n")...)
	}
	// Packages of the program itself and of Go give empty lines.
	libraries = slices.DeleteFunc(libraries, func(s string) bool { return s == "" })
	slices.Sort(libraries)
	libraries = slices.Compact(libraries)

	goroot, err := goOutput(root, nil, "env", "GOROOT")
	if err != nil {
		return nil, err
	}
	return append(libraries, "Go "+goroot), nil
}

func goOutput(root string, env []string, args ...string) (string, error) {
	cmd, err := gocmd.Command(root, args...)
	if err != nil {
		return "", err
	}
	cmd.Env = append(cmd.Env, env...)
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("go %s: %w", args[0], err)
	}
	return strings.TrimSpace(string(out)), nil
}

var licenceName = regexp.MustCompile(`(?i)^(licen[cs]e|copying|notice|patents)`)

// licenceFiles returns the names of the files in a folder that hold licences, sorted.
func licenceFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		if entry.Type().IsRegular() && licenceName.MatchString(entry.Name()) {
			names = append(names, entry.Name())
		}
	}
	return names, nil
}
