# Recovery

How a ref gets back the moves that a restored database lacks. The
[example server's README](../../example/scm-server/README.md#backups) has the steps for
restoring a backup.

After the database is restored from a backup, each ref lacks its newest moves, and
the server refuses to [land](landing.md) on it, because it would reuse version
numbers that the log already has. The log in the blob store still has the moves, and
recovery brings them back. That works only while the log is complete, which is why the
blob store must never be older than the database. If the log doesn't follow from what
the database has, recovery fails and changes nothing.

A program calls the [recovery controller](library.md#calling-the-controllers), which
needs no HTTP and no access tokens:

```go
func (c *RecoveryController) Recover(ctx context.Context, repo, ref string) (from, to int64, err error)
func (c *RecoveryController) RecoverAll(ctx context.Context, repo string) ([]entity.Recovery, error)
```

> Not built yet ([#102](https://github.com/behinddwalls/scm/issues/102)). Until then,
> these are methods of `repo.Repo`, without the argument `repo`.

**Stop every server before the database is restored.** Recovery can't make up for one
that ran through the restore, as [Decisions](#decisions) explains.

`Recover` moves one ref to the end of its log, and returns the versions that the ref was
at and is at now. It works for a ref that the database doesn't have, and returns
`ErrNotFound` if there is no log of it either.

`RecoverAll` does this for every ref that the database has. It first lists all
names, page by page, so if listing fails, no ref has moved. If a ref can't be
recovered, it goes on with the others. It returns `ErrNotFound` for a repository
without any ref, because its name is probably misspelled.

`scm-server recover <repo> <ref>` recovers one ref. `scm-server recover <repo>`
recovers them all, prints a line for each, and exits with an error if any of them
failed. It also says that refs made after the backup are not among them, and how to
recover those.

Two kinds of refs have to be named one at a time:

- **Refs made after the backup.** The database doesn't have them, and finding
  their logs would take a list of blobs, which the storage contract doesn't offer.
- **All refs of a repository with a damaged row.** `List` fails for a whole page
  if it can't read one of its rows. The error says so, and the other refs can
  still be recovered by name.

## Decisions

**One error for `RecoverAll`, or only one for each ref?** Both. A program that
only checks the returned error must not take a failed ref for a recovered one. The
list says which ones failed, for a program that prints them.

**Is a ref that nobody knows an error?** Yes, from the method itself. If only
`scm-server` turned this case into an error, another program would easily miss it
and report a misspelled name as recovered.

**How is recovery kept from running beside a server?** By the instructions: stop
every server before the database is restored. The stores can't tell who uses them. A
lock would need a place that every store has, and one that a crashed server left
behind would block recovery when it is needed most.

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
