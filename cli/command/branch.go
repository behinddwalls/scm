package command

import (
	"fmt"

	"connectrpc.com/connect"
	"github.com/spf13/cobra"

	scmv1 "github.com/behinddwalls/scm/api/scm/v1"
)

func newBranchCommand(app *App) *cobra.Command {
	var repo string
	cmd := &cobra.Command{
		Use:   "branch [new-branch [revision]]",
		Short: "List branches, or create one",
		Long: `List the branches of a repository, or create one. A new branch starts at the
revision, which defaults to the latest main.

Everyday work needs no branches, because a commit is private to you until it
lands. They are for things like releases. To work on one, check it out with
"scm checkout --branch".`,
		Example: `  scm branch
  scm branch release-1`,
		Args: args(cobra.MaximumNArgs(2)),
		RunE: func(cmd *cobra.Command, args []string) error {
			revision := defaultRef
			if len(args) == 2 {
				revision = args[1]
			}
			src, err := app.source(repo, revision)
			if err != nil {
				return err
			}
			if len(args) == 0 {
				return app.listBranches(cmd, src)
			}
			// CreateRef takes a changeset ID, and this turns a name into one.
			at, err := src.client.Changesets.GetChangeset(cmd.Context(), connect.NewRequest(&scmv1.GetChangesetRequest{
				Repo: src.repo, Revision: src.revision,
			}))
			if err != nil {
				return err
			}
			id := at.Msg.Changeset.GetId()
			if _, err := src.client.Refs.CreateRef(cmd.Context(), connect.NewRequest(&scmv1.CreateRefRequest{
				Repo: src.repo, Name: args[0], ChangesetId: id,
			})); err != nil {
				return err
			}
			fmt.Fprintf(app.Out, "Created branch %s at %s.\n", args[0], id)
			return nil
		},
	}
	addRepoFlag(cmd, &repo)
	return cmd
}

func (a *App) listBranches(cmd *cobra.Command, src source) error {
	req := &scmv1.ListRefsRequest{Repo: src.repo}
	for {
		resp, err := src.client.Refs.ListRefs(cmd.Context(), connect.NewRequest(req))
		if err != nil {
			return err
		}
		for _, r := range resp.Msg.Refs {
			fmt.Fprintf(a.Out, "%s  %s\n", printablePath(r.ChangesetId), printablePath(r.Name))
		}
		if req.PageToken = resp.Msg.NextPageToken; req.PageToken == "" {
			return nil
		}
	}
}
