// Command scm is the command line client.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"

	"github.com/behinddwalls/scm/cli/command"
	"github.com/behinddwalls/scm/cli/core/config"
)

// version is set when a release is built.
var version = ""

func main() { os.Exit(run()) }

func run() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// After the first signal, a second one ends the program at once.
	context.AfterFunc(ctx, stop)

	configDir, err := config.DefaultDir()
	if err != nil {
		fmt.Fprintf(os.Stderr, "scm: %v\n", err)
		return command.ExitError
	}
	return command.Run(ctx, &command.App{
		In:        os.Stdin,
		Out:       os.Stdout,
		Err:       os.Stderr,
		Dir:       ".",
		ConfigDir: configDir,
		Getenv:    os.Getenv,
		Version:   buildVersion(),
	}, os.Args[1:])
}

func buildVersion() string {
	if version != "" {
		return version
	}
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		return info.Main.Version
	}
	return "unknown"
}
