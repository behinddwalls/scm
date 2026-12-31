// Command fuzz runs every fuzz target of scm for the given time each, such as 30s or 5m:
//
//	./tools/bazel run //tools/fuzz -- 5m
//
// Bazel's go_test can't guide a fuzzer by coverage, so this uses "go test", which accepts
// only one target in one package at a time.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/behinddwalls/scm/tools/gocmd"
)

func main() {
	root := os.Getenv("BUILD_WORKSPACE_DIRECTORY")
	if root == "" || len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: ./tools/bazel run //tools/fuzz -- <time per target>")
		os.Exit(2)
	}
	if err := fuzz(root, os.Args[1], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "fuzz: %v\n", err)
		os.Exit(1)
	}
}

// fuzz runs all targets of the module at root, also after one fails. It is an error if
// any fails, or if there are none, because then this program is broken.
func fuzz(root, perTarget string, stdout, stderr io.Writer) error {
	packages, err := goLines(root, stderr, "list", "./...")
	if err != nil {
		return err
	}
	found, failed := 0, 0
	for _, pkg := range packages {
		lines, err := goLines(root, stderr, "test", "-list", "^Fuzz", pkg)
		if err != nil {
			return err
		}
		for _, target := range lines {
			// The last line is about the package.
			if !strings.HasPrefix(target, "Fuzz") {
				continue
			}
			found++
			fmt.Fprintf(stdout, "== %s %s\n", pkg, target)
			cmd, err := gocmd.Command(root, "test", "-run", "^$", "-fuzz", "^"+target+"$", "-fuzztime", perTarget, pkg)
			if err != nil {
				return err
			}
			cmd.Stdout, cmd.Stderr = stdout, stderr
			if err := cmd.Run(); err != nil {
				fmt.Fprintf(stderr, "%s %s: %v\n", pkg, target, err)
				failed++
			}
		}
	}
	fmt.Fprintf(stdout, "%d targets, %d failed\n", found, failed)
	if found == 0 {
		return errors.New("there are no fuzz targets")
	}
	if failed > 0 {
		return fmt.Errorf("%d of %d targets failed", failed, found)
	}
	return nil
}

// goLines runs a go command and returns the lines that it prints.
func goLines(root string, stderr io.Writer, args ...string) ([]string, error) {
	cmd, err := gocmd.Command(root, args...)
	if err != nil {
		return nil, err
	}
	// What a failed "go test" has to say is in its output.
	cmd.Stderr = stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go %s: %w\n%s", strings.Join(args, " "), err, out)
	}
	return strings.Split(strings.TrimSpace(string(out)), "\n"), nil
}
