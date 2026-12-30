package command

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/behinddwalls/scm/cli/core/workflow"
	"github.com/behinddwalls/scm/cli/core/worktree"
)

func newStatusCommand(app *App) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "List what you have edited",
		Long: `List the files you have edited, and how much you have committed without
landing it. This does not contact the server.`,
		Args: args(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			w, found, err := app.openAndScan(cmd)
			if err != nil {
				return err
			}
			defer w.Close()
			at := w.Checkout()
			fmt.Fprintf(app.Out, "%s, branch %s\n", at.Repo, at.Ref)
			if len(at.Scope) > 0 {
				fmt.Fprintf(app.Out, "Partial checkout of: %s\n", printablePath(strings.Join(at.Scope, ", ")))
			}
			if at.Unlanded != nil {
				fmt.Fprintf(app.Out, "Committed but not landed: %d\n", len(at.Unlanded.Changesets))
			}
			if !at.SyncingTo.IsZero() {
				fmt.Fprintln(app.Out, `A sync was interrupted. Run "scm sync" to finish it before you edit anything. Until then, some of the edits below are not yours.`)
			} else {
				printPaths(app, "Conflicts. Choose a version in each of these files, and remove the marker lines:", workflow.Unresolved(w))
			}
			if len(found.Changes) == 0 {
				fmt.Fprintln(app.Out, "No edits.")
				return nil
			}
			printChanges(app.Out, found.Changes)
			return nil
		},
	}
}

// openAndScan opens the checkout and looks for local changes. The caller must
// close the checkout.
func (a *App) openAndScan(cmd *cobra.Command) (*worktree.Worktree, worktree.Result, error) {
	ignore, err := a.ignorePatterns()
	if err != nil {
		return nil, worktree.Result{}, err
	}
	w, err := worktree.Open(cmd.Context(), a.Dir)
	if err != nil {
		return nil, worktree.Result{}, err
	}
	found, err := w.Scan(cmd.Context(), ignore)
	if err != nil {
		w.Close()
		return nil, worktree.Result{}, err
	}
	printSkipped(a.Err, found.Skipped)
	return w, found, nil
}

func newDiffCommand(app *App) *cobra.Command {
	return &cobra.Command{
		Use:   "diff [file or folder...]",
		Short: "Show your edits line by line",
		Long: `Show how your files differ from what you last committed or checked out. The
output is a patch that git and other tools can read, except that it
lacks the content of binary files.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			w, found, err := app.openAndScan(cmd)
			if err != nil {
				return err
			}
			defer w.Close()
			var only []string
			for _, name := range args {
				p, err := w.Checkout().Rel(app.path(name))
				if err != nil {
					return usageError{err}
				}
				only = append(only, p)
			}
			client, err := app.serverOf(w.Checkout())
			if err != nil {
				return err
			}
			leftOut, err := workflow.Diff(cmd.Context(), client, w, workflow.Within(found.Changes, only), app.Out)
			if err != nil {
				return err
			}
			// If they were modified, git applies the rest without a word about them.
			// If they were added or deleted, it refuses the whole patch.
			for _, p := range leftOut {
				fmt.Fprintf(app.Err, "Warning: the diff lacks the content of %s, which is binary or very large\n", printablePath(p))
			}
			return nil
		},
	}
}
