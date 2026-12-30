package command

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"connectrpc.com/connect"
	"github.com/spf13/cobra"

	"github.com/behinddwalls/scm/cli/core/gitimport"
)

func newImportCommand(app *App) *cobra.Command {
	var branch string
	cmd := &cobra.Command{
		Use:   "import <folder or git URL> [repository]",
		Short: "Copy a git repository to the server, with its history",
		Long: `Copy a git repository to the server, with its history.

The source is a folder on this machine or any URL that git can clone. It is read
with your own git, so a private repository works if git can already reach it.
On the server it gets the same name, unless you give another one.

Import the same source again to add new commits, or to continue after an
interruption. An import never overwrites changes that were landed on main here:
it then updates only the branch git/<branch>. It also refuses to replace a
repository that has no history in common with the source.`,
		Example: `  scm import https://github.com/you/project
  scm import ./project new-name
  scm import --branch release https://github.com/you/project`,
		Args: args(cobra.RangeArgs(1, 2)),
		RunE: func(cmd *cobra.Command, args []string) error {
			source := args[0]
			if folder := app.path(source); exists(folder) {
				source = folder
			}
			repo := repoName(source)
			if len(args) == 2 {
				repo = args[1]
			}
			if !validRepo.MatchString(repo) {
				return usagef("%q can't be the name of a repository. Add one to the end of the command, using lower-case letters, digits, \"-\", \"_\" and \".\"", repo)
			}
			return app.importGit(cmd.Context(), source, branch, repo)
		},
	}
	cmd.Flags().StringVarP(&branch, "branch", "b", "", "the git branch to import, if not the default one")
	return cmd
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// validRepo is the server's rule for names. Checking it here gives an answer
// before a long clone.
var validRepo = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,99}$`)

// repoName suggests a name for a source, such as "project" for both
// "https://github.com/you/Project.git" and "/home/you/project/.git".
func repoName(source string) string {
	s := strings.TrimRight(filepath.ToSlash(source), "/")
	s = strings.TrimRight(strings.TrimSuffix(s, ".git"), "/")
	return strings.ToLower(s[strings.LastIndexAny(s, "/:")+1:])
}

func (a *App) importGit(ctx context.Context, source, branch, repo string) error {
	_, client, err := a.defaultServer()
	if err != nil {
		return err
	}
	src, err := gitimport.Open(ctx, source, gitimport.SourceOptions{Branch: branch, Stderr: a.Err})
	if err != nil {
		return err
	}
	defer src.Close()

	report, err := gitimport.Import(ctx, src, client, repo, func(done, total int) {
		fmt.Fprintf(a.Err, "%d of %d commits\n", done, total)
	})
	printNotices(a.Err, report.Notices)
	if errors.Is(err, gitimport.ErrNameTaken) {
		return fmt.Errorf("%s already holds another history, which this import would replace\nTo import under another name, add it to the end of the command", repo)
	}
	if err != nil {
		if canContinue(err) {
			fmt.Fprintln(a.Err, "The import is not finished. Run the same command again to continue.")
		}
		return err
	}

	fmt.Fprintf(a.Out, "Imported %s into %s (%d new commits, %d already there, changeset %s).\n",
		printablePath(src.Branch), repo, report.Imported, report.Existing, report.Head)
	switch {
	case report.MainUpdated:
	case src.IsDefault:
		fmt.Fprintf(a.Err, "main has changes that were landed here, so it was left alone. The imported history is in git/%s.\n", printablePath(src.Branch))
	default:
		fmt.Fprintf(a.Err, "main was left alone, because this is not the default branch. The imported history is in git/%s.\n", printablePath(src.Branch))
	}
	return nil
}

// canContinue reports whether running an import again could get further.
func canContinue(err error) bool {
	switch connect.CodeOf(err) {
	case connect.CodePermissionDenied, connect.CodeUnauthenticated, connect.CodeInvalidArgument, connect.CodeDataLoss:
		return false
	}
	return true
}

// maxNotices is how many paths or commits are listed for each reason.
const maxNotices = 10

var noticeTitles = []struct {
	reason gitimport.Reason
	title  string
}{
	{gitimport.SkippedSubmodule, "Left out, because submodules can't be imported"},
	{gitimport.SkippedPath, "Left out, because the name is not allowed here"},
	{gitimport.SkippedSize, "Left out, because the server does not accept files this large"},
	{gitimport.LFSPointer, "Imported as pointers only, because the content is in Git LFS"},
	{gitimport.AlteredText, "Commits with invalid text or dates, which were replaced"},
}

// printNotices lists what differs from git, grouped by reason.
func printNotices(w io.Writer, notices []gitimport.Notice) {
	byReason := make(map[gitimport.Reason][]gitimport.Notice)
	for _, n := range notices {
		byReason[n.Reason] = append(byReason[n.Reason], n)
	}
	for _, t := range noticeTitles {
		list := byReason[t.reason]
		if len(list) == 0 {
			continue
		}
		fmt.Fprintf(w, "%s:\n", t.title)
		for _, n := range list[:min(len(list), maxNotices)] {
			if n.Path == "" {
				fmt.Fprintf(w, "  %.12s\n", n.GitCommit)
			} else {
				fmt.Fprintf(w, "  %s (since %.12s)\n", printablePath(n.Path), n.GitCommit)
			}
		}
		if more := len(list) - maxNotices; more > 0 {
			fmt.Fprintf(w, "  and %d more\n", more)
		}
	}
}
