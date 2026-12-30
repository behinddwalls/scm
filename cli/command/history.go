package command

import (
	"context"
	"errors"
	"fmt"

	"connectrpc.com/connect"
	"github.com/spf13/cobra"

	scmv1 "github.com/behinddwalls/scm/api/scm/v1"
)

func newLogCommand(app *App) *cobra.Command {
	var repo, file string
	var limit int
	cmd := &cobra.Command{
		Use:   "log [revision]",
		Short: "List changesets, newest first",
		Long: `List a revision and the changesets before it, newest first. A revision is a
changeset ID or a branch name. It defaults to what you have checked out.

With --file, list only the changesets that added, changed or deleted that file.
In a checkout, its name is relative to the current folder. With --repo, it is
relative to the top of the repository. The file need not exist any more.`,
		Example: `  scm log
  scm log main -n 5
  scm log --file README.md
  scm log --repo project`,
		Args: args(cobra.MaximumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			if limit < 1 {
				return usagef("--limit must be at least 1")
			}
			src, err := app.source(repo, firstOf(args))
			if err != nil {
				return err
			}
			list := src.listHistory
			byFile := cmd.Flags().Changed("file")
			if byFile {
				if file, err = app.pathIn(src, file); err != nil {
					return err
				}
				list = func(ctx context.Context, size int32, token string) ([]*scmv1.Changeset, string, error) {
					return src.listFileHistory(ctx, file, size, token)
				}
			}
			shown := 0
			for token := ""; shown < limit; {
				page, next, err := list(cmd.Context(), int32(min(limit-shown, 1000)), token)
				if err != nil {
					return err
				}
				for _, c := range page {
					if shown > 0 {
						fmt.Fprintln(app.Out)
					}
					printChangeset(app.Out, c)
					shown++
				}
				if token = next; token == "" {
					break
				}
			}
			if byFile && shown == 0 {
				return fmt.Errorf("no changeset in this history changed a file named %s", printablePath(file))
			}
			return nil
		},
	}
	addRepoFlag(cmd, &repo)
	cmd.Flags().IntVarP(&limit, "limit", "n", 20, "how many to list")
	cmd.Flags().StringVar(&file, "file", "", "list only the changesets that changed this file")
	return cmd
}

// listHistory returns one page of the history of the source's revision, and the
// token of the next page.
func (s source) listHistory(ctx context.Context, size int32, token string) ([]*scmv1.Changeset, string, error) {
	resp, err := s.client.Changesets.ListHistory(ctx, connect.NewRequest(&scmv1.ListHistoryRequest{
		Repo: s.repo, Revision: s.revision, PageSize: size, PageToken: token,
	}))
	if err != nil {
		return nil, "", err
	}
	return resp.Msg.Changesets, resp.Msg.NextPageToken, nil
}

// listFileHistory is listHistory for only what changed one file. A page can be
// empty without being the last.
func (s source) listFileHistory(ctx context.Context, path string, size int32, token string) ([]*scmv1.Changeset, string, error) {
	resp, err := s.client.Changesets.ListFileHistory(ctx, connect.NewRequest(&scmv1.ListFileHistoryRequest{
		Repo: s.repo, Revision: s.revision, Path: path, PageSize: size, PageToken: token,
	}))
	if connect.CodeOf(err) == connect.CodeUnimplemented {
		return nil, "", errors.New("the server is too old to list the history of one file")
	}
	if err != nil {
		return nil, "", err
	}
	return resp.Msg.Changesets, resp.Msg.NextPageToken, nil
}

func newShowCommand(app *App) *cobra.Command {
	var repo string
	cmd := &cobra.Command{
		Use:   "show [revision]",
		Short: "Show one changeset and the files it changed",
		Long: `Show one changeset and the files it changed. A revision is a changeset ID or
a branch name. It defaults to what you have checked out.`,
		Args: args(cobra.MaximumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			src, err := app.source(repo, firstOf(args))
			if err != nil {
				return err
			}
			resp, err := src.client.Changesets.GetChangeset(cmd.Context(), connect.NewRequest(&scmv1.GetChangesetRequest{
				Repo: src.repo, Revision: src.revision,
			}))
			if err != nil {
				return err
			}
			printChangeset(app.Out, resp.Msg.Changeset)
			fmt.Fprintln(app.Out)
			for _, c := range resp.Msg.Changeset.GetChanges() {
				what := "changed"
				if c.Deleted {
					what = "deleted"
				}
				fmt.Fprintf(app.Out, "  %s  %s\n", what, printablePath(c.Path))
			}
			return nil
		},
	}
	addRepoFlag(cmd, &repo)
	return cmd
}

func newCatCommand(app *App) *cobra.Command {
	var repo, revision string
	cmd := &cobra.Command{
		Use:   "cat <file>",
		Short: "Print one file as it is on the server",
		Long: `Print one file as it is on the server, without your local edits. In a
checkout, the name is relative to the current folder. With --repo, it is
relative to the top of the repository.`,
		Example: `  scm cat README.md
  scm cat --revision main README.md
  scm cat --repo project docs/index.md`,
		Args: args(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			src, err := app.source(repo, revision)
			if err != nil {
				return err
			}
			path, err := app.pathIn(src, args[0])
			if err != nil {
				return err
			}
			return src.client.CopyFile(cmd.Context(), src.repo, src.revision, path, app.Out)
		},
	}
	addRepoFlag(cmd, &repo)
	cmd.Flags().StringVar(&revision, "revision", "", "a changeset ID or a branch name (default: what you have checked out)")
	return cmd
}

// firstOf returns the first argument, or "" if there is none.
func firstOf(args []string) string {
	if len(args) == 0 {
		return ""
	}
	return args[0]
}
