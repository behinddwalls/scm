package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/behinddwalls/scm/client/workflow"
	"github.com/behinddwalls/scm/client/worktree"
)

func newCheckoutCommand(app *App) *cobra.Command {
	var create bool
	var ref string
	cmd := &cobra.Command{
		Use:   "checkout <repository> [folder]",
		Short: "Get a repository's files onto your machine",
		Long: `Write the latest files of a branch, normally main, to a folder, which is
named after the repository unless you say otherwise. The history stays on the server.`,
		Example: `  scm checkout project
  scm checkout project /tmp/project
  scm checkout --create new-project`,
		Args: args(cobra.RangeArgs(1, 2)),
		RunE: func(cmd *cobra.Command, args []string) error {
			repo := args[0]
			dir := repo
			if len(args) == 2 {
				dir = args[1]
			}
			server, client, err := app.defaultServer()
			if err != nil {
				return err
			}
			got, err := workflow.Checkout(cmd.Context(), client, workflow.CheckoutOptions{
				Source: worktree.Source{Server: server.URL, Repo: repo, Ref: ref},
				Dir:    app.path(dir),
				Create: create,
			})
			if err != nil {
				return err
			}
			if create {
				fmt.Fprintf(app.Out, "Started %s in %s. It will be on the server once you commit and land.\n", repo, dir)
				return nil
			}
			fmt.Fprintf(app.Out, "Checked out %s to %s (%d files, changeset %s).\n", repo, dir, got.Files, got.Changeset)
			return nil
		},
	}
	cmd.Flags().StringVarP(&ref, "branch", "b", defaultRef, "the branch to check out, which commits will land on")
	cmd.Flags().BoolVar(&create, "create", false, "start a new, empty repository")
	return cmd
}
