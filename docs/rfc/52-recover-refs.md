# Recover refs with a server program of your own

Issues: [#52](https://github.com/behinddwalls/scm/issues/52) and
[#56](https://github.com/behinddwalls/scm/issues/56)

[RFC 84](84-library-first.md) replaces the functions of the `server` package below
with methods of `repo.Repo`, and settles the first two decisions differently. The
rest still holds.

## Problem

After the database is restored from a backup, each ref lacks its newest moves,
and the server refuses to land on it. The log in the blob store still has them.
`scm-server recover <repo> <ref>` brings them back. Two things are missing:

- **Other server programs can't do it.** Someone who wrote their own store runs a
  small server program from their own repository. The code that recovers a ref is
  in `internal/repo`, which that program can't import.
- **It takes one ref at a time.** A ref that was forgotten can't be landed on, but
  people who read it get its old state without a warning.

## Design

The `server` package gets two functions:

```go
// Recover moves a ref to the end of its log. It returns the versions that the
// ref was at and is at now, which are the same if nothing was lost. Version 0
// means that the database did not have the ref. It is an error if there is no log
// of it either.
//
// Stop every server before the database is restored, and start them after this.
// One that runs through the restore can lose changes that it reports as landed.
func Recover(ctx context.Context, blobs blobstore.Factory, refs refstore.Factory, repoName, ref string) (from, to int64, err error)

// RecoverAll does the same for every ref of a repository that the database has.
// If some fail, it still recovers the others, and returns an error as well. It
// can't find refs made after the backup. Recover brings those back by name.
func RecoverAll(ctx context.Context, blobs blobstore.Factory, refs refstore.Factory, repoName string) ([]Recovery, error)

// Recovery is what happened to one ref. If Err is set, From and To mean nothing.
type Recovery struct {
	Ref      string
	From, To int64
	Err      error
}
```

`RecoverAll` first lists the names of all refs, page by page, and then recovers
them one by one. So if listing fails, no ref has moved. A repository without any
ref is an error, because its name is probably misspelled.

`scm-server recover <repo> <ref>` calls `Recover`, and its output stays the same.
`scm-server recover <repo>` calls `RecoverAll`, prints a line for each ref, and
exits with an error if any of them failed. It also says that refs made after the
backup are not among them, and how to recover those.

Two kinds of refs still have to be named one at a time:

- **Refs made after the backup.** The database doesn't have them, and finding
  their logs would take a list of blobs, which the storage contract doesn't offer.
- **All refs of a repository with a damaged row.** `List` fails for a whole page
  if it can't read one of its rows. The error says so, and the other refs can
  still be recovered by name.

## Decisions

**Functions, or methods of `Server`?** Functions. `server.New` asks for access
tokens, and recovery has no use for them. A method would make every program invent
some.

**Which errors can a caller tell apart?** None. A person runs this, reads the
error and decides what to do. Naming the errors of `internal/repo` in public would
promise to keep them. The errors can hold addresses and keys, so they are for that
person and must not reach a client of the API.

**One error for `RecoverAll`, or only one for each ref?** Both. A program that
only checks the returned error must not take a failed ref for a recovered one. The
list says which ones failed, for a program that prints them.

**Is a ref that nobody knows an error?** Yes, from the function itself. Today only
`scm-server` turns this case into an error, and another program would easily miss
it and report a misspelled name as recovered.

**How is it kept from running beside a server?** By the instructions, as today:
stop every server before the database is restored. The stores can't tell who uses
them. A lock would need a place that every store has, and one that a crashed
server left behind would block recovery when it is needed most.

This matters, because recovery can't make up for a server that ran through the
restore. The conditional update keeps recovery from overwriting a move that the
database has. But a server that moved the ref before the restore may write its log
entry only after recovery has read the log. Two things can then go wrong:

- It tells its client that the change landed, although the ref doesn't have it.
- If another change has landed at that version since, the late entry can replace
  that change's entry in the log. The next recovery then finds a log that doesn't
  fit together, and refuses.

Servers that start after the restore are no danger, because they refuse to move a
ref whose log goes on.
