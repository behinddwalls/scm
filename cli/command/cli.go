// Package command defines the commands of the scm program.
//
// Each command lives in a file of its own, as a function that takes the App
// and returns a *cobra.Command. New lists them all.
package command

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"

	"connectrpc.com/connect"
	"github.com/spf13/cobra"

	"github.com/behinddwalls/scm/cli/core/config"
	"github.com/behinddwalls/scm/cli/core/workflow"
)

// App is what every command gets from the outside world. Commands use it in
// place of the os package's globals, so that tests can run them in-process.
type App struct {
	In  io.Reader
	Out io.Writer // results, which scripts may read
	Err io.Writer // progress, prompts and warnings

	// Dir is the folder that commands run in. The -C flag changes it.
	Dir string
	// ConfigDir holds the saved logins.
	ConfigDir string
	Getenv    func(string) string
	// HTTP makes the requests to servers. If nil, it is http.DefaultClient.
	HTTP *http.Client
	// Version is what --version prints.
	Version string
}

// New returns the scm command with all of its subcommands.
func New(app *App) *cobra.Command {
	root := &cobra.Command{
		Use:     "scm",
		Short:   "A server-first version control system",
		Version: app.Version,
		Args:    knownCommand,
		// Run reports errors, once and in one format.
		SilenceErrors: true,
		SilenceUsage:  true,
		RunE:          func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	root.SuggestionsMinimumDistance = 2
	root.PersistentFlags().StringVarP(&app.Dir, "directory", "C", app.Dir, "run as if started in this folder")
	root.SetIn(app.In)
	root.SetOut(app.Out)
	root.SetErr(app.Err)
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error { return usageError{err} })

	root.AddCommand(
		newLoginCommand(app),
		newImportCommand(app),
		newCheckoutCommand(app),
		newCommitCommand(app),
		newLandCommand(app),
		newStatusCommand(app),
		newDiffCommand(app),
		newSyncCommand(app),
		newBranchCommand(app),
		newLogCommand(app),
		newShowCommand(app),
		newCatCommand(app),
	)
	return root
}

// knownCommand runs when the first argument names no command.
func knownCommand(root *cobra.Command, args []string) error {
	if len(args) == 0 {
		return nil
	}
	hint := `Run "scm --help" for a list.`
	if similar := root.SuggestionsFor(args[0]); len(similar) > 0 {
		hint = fmt.Sprintf("Did you mean %q?", similar[0])
	}
	return usagef("there is no command %q. %s", args[0], hint)
}

// Exit codes. Scripts rely on them, so they must not change.
const (
	ExitOK    = 0
	ExitError = 1
	ExitUsage = 2 // the command line itself was wrong
)

type usageError struct{ error }

func (e usageError) Unwrap() error { return e.error }

// usagef reports a mistake in how a command was called.
func usagef(format string, args ...any) error {
	return usageError{fmt.Errorf(format, args...)}
}

// Run executes one command line and returns the exit code.
func Run(ctx context.Context, app *App, args []string) int {
	root := New(app)
	root.SetArgs(args)
	err := root.ExecuteContext(ctx)
	if err == nil {
		return ExitOK
	}
	fmt.Fprintf(app.Err, "scm: %s\n", describe(err))
	if _, ok := errors.AsType[usageError](err); ok {
		return ExitUsage
	}
	return ExitError
}

// describe puts an error in words for the user, with what to do about it.
func describe(err error) string {
	if errors.Is(err, config.ErrNoServer) {
		return err.Error() + "\nRun \"scm login <server>\" first."
	}
	if errors.Is(err, context.Canceled) {
		return "stopped"
	}
	if conflict, ok := errors.AsType[*workflow.ConflictError](err); ok {
		clean := workflow.ConflictError{Ref: conflict.Ref}
		for _, p := range conflict.Paths {
			clean.Paths = append(clean.Paths, printablePath(p))
		}
		return clean.Error()
	}
	call, ok := errors.AsType[*connect.Error](err)
	if !ok {
		return printable(err.Error())
	}
	switch call.Code() {
	case connect.CodeUnauthenticated:
		return "the server did not accept your token\nRun \"scm login <server>\" with a new one."
	case connect.CodeUnavailable:
		return "can't reach the server: " + printable(call.Message())
	}
	return printable(call.Message())
}

// args turns a complaint about the number of arguments into a usage error.
func args(check cobra.PositionalArgs) cobra.PositionalArgs {
	return func(cmd *cobra.Command, a []string) error {
		if err := check(cmd, a); err != nil {
			return usagef("%w\nUsage: %s", err, cmd.UseLine())
		}
		return nil
	}
}
