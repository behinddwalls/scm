package command

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/behinddwalls/scm/cli/core/workflow"
	"github.com/behinddwalls/scm/cli/core/worktree"
)

func newSyncCommand(app *App) *cobra.Command {
	return &cobra.Command{
		Use:   "sync",
		Short: "Update your checkout to the latest main",
		Long: `Update your checkout to the latest main, or the latest of the branch it is on,
and keep your edits.

If others changed the same file, your edits are combined with theirs line by
line. Where both changed the same lines, the file gets both versions, between
marker lines, and you choose before the next commit.

Changesets that you committed but did not land become edits again, on top of
the latest main.`,
		Args: args(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			ignore, err := app.ignorePatterns()
			if err != nil {
				return err
			}
			w, err := worktree.Open(cmd.Context(), app.Dir)
			if err != nil {
				return err
			}
			defer w.Close()
			client, err := app.serverOf(w.Checkout())
			if err != nil {
				return err
			}
			before := w.Checkout().Base
			got, err := workflow.Sync(cmd.Context(), client, w, ignore)
			if err != nil {
				return err
			}
			if got.Head == before {
				fmt.Fprintln(app.Out, "Already up to date.")
				return nil
			}
			fmt.Fprintf(app.Out, "Now at %s. Files updated: %d\n", got.Head, got.Updated)
			printPaths(app, "Your edits were combined with new ones in:", got.Merged)
			printPaths(app, "These also changed on "+w.Checkout().Ref+" and can't be combined. Yours were kept, and your next commit replaces theirs:", got.Kept)
			printPaths(app, "Conflicts. Choose a version in each of these files, and remove the marker lines:", got.Conflicts)
			if got.Unfolded > 0 {
				fmt.Fprintf(app.Out, "Changesets that you had not landed are edits again (%d). Commit them when you are ready.\n", got.Unfolded)
			}
			return nil
		},
	}
}

func printPaths(app *App, title string, paths []string) {
	if len(paths) == 0 {
		return
	}
	fmt.Fprintln(app.Out, title)
	for _, p := range paths {
		fmt.Fprintf(app.Out, "  %s\n", printablePath(p))
	}
}
