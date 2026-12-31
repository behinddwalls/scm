// Package gocmd runs the go command of the Go toolchain that Bazel uses, for tools that
// need more than Bazel's Go rules offer.
package gocmd

import (
	"os"
	"os/exec"

	"github.com/bazelbuild/rules_go/go/runfiles"
)

// Where Bazel put the go command. BUILD.bazel sets it.
var path string

// Command returns a go command that isn't started yet, and runs in the module at the
// absolute path root. More variables can be added to its Env.
func Command(root string, args ...string) (*exec.Cmd, error) {
	program, err := runfiles.Rlocation(path)
	if err != nil {
		return nil, err
	}
	env, err := runfiles.Env()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(program, args...)
	// The program is a wrapper of rules_go, which takes the folder to work in from these.
	cmd.Env = append(append(os.Environ(), env...),
		"BUILD_WORKSPACE_DIRECTORY="+root, "BUILD_WORKING_DIRECTORY="+root)
	return cmd, nil
}
