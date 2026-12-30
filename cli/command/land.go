package command

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/behinddwalls/scm/cli/core/workflow"
	"github.com/behinddwalls/scm/cli/core/worktree"
)

func newLandCommand(app *App) *cobra.Command {
	return &cobra.Command{
		Use:   "land",
		Short: "Move main to include what you committed",
		Long: `Move main to include what you committed. If main has moved on, the server
puts your changesets on top of it. That fails if someone else changed the same
files, and then main stays as it was.

It is safe to run this again after an error. A changeset never lands twice.`,
		Args: args(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			w, err := worktree.Open(cmd.Context(), app.Dir)
			if err != nil {
				return err
			}
			defer w.Close()
			client, err := app.serverOf(w.Checkout())
			if err != nil {
				return err
			}
			landed, err := workflow.Land(cmd.Context(), client, w)
			if err != nil {
				return err
			}
			for _, id := range landed.Changesets {
				fmt.Fprintf(app.Out, "Landed %s on %s.\n", id, w.Checkout().Ref)
			}
			if landed.Head != w.Checkout().Base {
				fmt.Fprintf(app.Out, "%s had moved on, so the newest is there as %s.\n", w.Checkout().Ref, landed.Head)
			}
			return nil
		},
	}
}
