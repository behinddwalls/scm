package command

import (
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/behinddwalls/scm/cli/core/workflow"
	"github.com/behinddwalls/scm/cli/core/worktree"
)

func newCommitCommand(app *App) *cobra.Command {
	var message string
	cmd := &cobra.Command{
		Use:   "commit -m <message>",
		Short: "Send your edits to the server as a changeset",
		Long: `Send your edits to the server as a changeset. Others see it on main once
you run "scm land".

Every changed, new and deleted file in the checkout is included, except for
new files that a .gitignore file leaves out. Patterns for all your checkouts,
such as .DS_Store on a Mac, can go in this file:

  ` + app.ignoreFile(),
		Args: args(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(message) == "" {
				return usagef("a commit needs a message: scm commit -m \"what you changed\"")
			}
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
			done, err := workflow.Commit(cmd.Context(), client, w, message, ignore)
			printSkipped(app.Err, done.Found.Skipped)
			if err != nil {
				return err
			}
			printChanges(app.Out, done.Found.Changes)
			fmt.Fprintf(app.Out, "Committed %s. Run \"scm land\" to add it to %s.\n", done.Changeset, w.Checkout().Ref)
			return nil
		},
	}
	cmd.Flags().StringVarP(&message, "message", "m", "", "what you changed, and why")
	return cmd
}

func printChanges(w io.Writer, changes []worktree.Change) {
	names := map[worktree.Kind]string{
		worktree.Added:    "added",
		worktree.Modified: "modified",
		worktree.Deleted:  "deleted",
	}
	for _, c := range changes {
		fmt.Fprintf(w, "  %-8s  %s\n", names[c.Kind], printablePath(c.Path))
	}
}

func printSkipped(w io.Writer, skipped []worktree.Skipped) {
	for _, s := range skipped {
		fmt.Fprintf(w, "Warning: leaving out %s: %s\n", printablePath(s.Path), printablePath(s.Reason))
	}
}
