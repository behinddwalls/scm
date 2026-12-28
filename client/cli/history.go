package cli

import (
	"errors"
	"fmt"
	"io"

	"connectrpc.com/connect"
	"github.com/spf13/cobra"

	scmv1 "github.com/behinddwalls/scm/api/scm/v1"
)

func newLogCommand(app *App) *cobra.Command {
	var repo string
	var limit int
	cmd := &cobra.Command{
		Use:   "log [revision]",
		Short: "List changesets, newest first",
		Long: `List a revision and the changesets before it, newest first. A revision is a
changeset ID or a branch name. It defaults to what you have checked out.`,
		Example: `  scm log
  scm log main -n 5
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
			req := &scmv1.ListHistoryRequest{Repo: src.repo, Revision: src.revision}
			for shown := 0; shown < limit; {
				req.PageSize = int32(min(limit-shown, 1000))
				resp, err := src.client.Changesets.ListHistory(cmd.Context(), connect.NewRequest(req))
				if err != nil {
					return err
				}
				for _, c := range resp.Msg.Changesets {
					if shown > 0 {
						fmt.Fprintln(app.Out)
					}
					printChangeset(app.Out, c)
					shown++
				}
				if req.PageToken = resp.Msg.NextPageToken; req.PageToken == "" {
					break
				}
			}
			return nil
		},
	}
	addRepoFlag(cmd, &repo)
	cmd.Flags().IntVarP(&limit, "limit", "n", 20, "how many to list")
	return cmd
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
			path := args[0]
			if src.checkout != nil {
				if path, err = src.checkout.Rel(app.path(path)); err != nil {
					return usageError{err}
				}
			}
			stream, err := src.client.Files.ReadFile(cmd.Context(), connect.NewRequest(&scmv1.ReadFileRequest{
				Repo: src.repo, Revision: src.revision, Path: path,
			}))
			if err != nil {
				return err
			}
			defer stream.Close()
			return copyFile(app.Out, stream)
		},
	}
	addRepoFlag(cmd, &repo)
	cmd.Flags().StringVar(&revision, "revision", "", "a changeset ID or a branch name (default: what you have checked out)")
	return cmd
}

// copyFile writes a file out, and notices if part of it is missing.
func copyFile(w io.Writer, stream *connect.ServerStreamForClient[scmv1.ReadFileResponse]) error {
	var size, written int64
	for first := true; stream.Receive(); first = false {
		msg := stream.Msg()
		if first {
			size = msg.Size
		}
		n, err := w.Write(msg.Data)
		if err != nil {
			return err
		}
		written += int64(n)
	}
	if err := stream.Err(); err != nil {
		return err
	}
	if written != size {
		return errors.New("the server sent only part of the file")
	}
	return nil
}

// firstOf returns the first argument, or "" if there is none.
func firstOf(args []string) string {
	if len(args) == 0 {
		return ""
	}
	return args[0]
}
