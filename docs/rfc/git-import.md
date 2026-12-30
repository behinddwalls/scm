# Git import

`scm import` copies a git repository into the server, from a local folder or any
git URL, including GitHub. The client does the reading, with your own git
access, so the server never sees your GitHub credentials.

1. For a URL, the client makes a temporary local clone using your installed
   `git`.
2. It walks the commits of the default branch, or of the one you name, parents
   before children.
3. For each commit, it uploads the file contents the server doesn't have.
4. The server creates one changeset per commit. It keeps the author, committer,
   dates, message and all parents, and labels the changeset with the git commit
   ID.
5. The server records which changeset each git commit became.
6. At the end, `main` moves to the last imported changeset, unless it holds
   changes that were landed here. A branch that you named, and that isn't the
   default one, moves `main` only if there is none yet.
7. The ref `git/<branch>` moves there last. So if an import stops between the
   two moves, repeating it finishes the job.

**Running it again** picks up only new commits, because the client first asks
the server which ones it has recorded. An interrupted import resumes the same way.
If `main` has local changes, only `git/<branch>` moves, and the command says so. A
repository that has no history in common with the source is never replaced.

**Permission.** Importing sets author names and dates freely, so it needs its
own permission.

**Not imported**

- Tags and other branches unless named
  ([#62](https://github.com/behinddwalls/scm/issues/62)).
- Commit signatures.
- Submodules, which are skipped and reported.
- Large files kept in Git LFS ([#63](https://github.com/behinddwalls/scm/issues/63)),
  which arrive as their pointer files and are reported.
- Files over the size limit or with a name that isn't allowed here, such as
  `.scm`, which are skipped and reported.
- Text that isn't valid UTF-8 and dates that make no sense, which are replaced
  and reported.
- GitHub pull requests and issues.

Import is one-way. `git clone`, `git push` and `git pull` won't work against
this server, because that means serving git's own formats and transfer protocol,
which is a project of its own.
