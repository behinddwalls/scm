// Command apigen checks the definition of an API with buf's linter, and generates its Go
// code. Bazel runs it as a step of the build:
//
//	apigen <buf> <folder with buf.yaml> <output folder> <plugin>...
//
// buf.gen.yaml names the plugins, and buf looks for them on the PATH.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func main() {
	if len(os.Args) < 5 {
		fmt.Fprintln(os.Stderr, "usage: apigen <buf> <folder with buf.yaml> <output folder> <plugin>...")
		os.Exit(2)
	}
	if err := generate(os.Args[1], os.Args[2], os.Args[3], os.Args[4:]); err != nil {
		fmt.Fprintf(os.Stderr, "apigen: %v\n", err)
		os.Exit(1)
	}
}

func generate(buf, api, out string, plugins []string) error {
	// buf runs in the folder of the API, so nothing may be relative to this one.
	buf, err := filepath.Abs(buf)
	if err != nil {
		return err
	}
	out, err = filepath.Abs(out)
	if err != nil {
		return err
	}
	var path []string
	for _, plugin := range plugins {
		plugin, err := filepath.Abs(plugin)
		if err != nil {
			return err
		}
		path = append(path, filepath.Dir(plugin))
	}
	path = append(path, os.Getenv("PATH"))
	// buf keeps a cache there.
	home, err := os.MkdirTemp("", "apigen")
	if err != nil {
		return err
	}
	defer os.RemoveAll(home)

	for _, args := range [][]string{
		{"lint"},
		{"generate", "--output", out},
	} {
		cmd := exec.Command(buf, args...)
		cmd.Dir = api
		cmd.Env = append(os.Environ(), "HOME="+home, "PATH="+strings.Join(path, string(filepath.ListSeparator)))
		// buf prints what is wrong on standard output, and Bazel shows both after a failure.
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("buf %s: %w", args[0], err)
		}
	}
	return nil
}
