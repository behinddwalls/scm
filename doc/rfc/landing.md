# Landing

How a change gets onto a branch, and what happens when something fails on the way.
The objects named here are described in the [data model](data-model.md).

## The log

The whole log lives in the blob store as immutable objects: one per changeset,
and one per ref move. Standard S3 objects can't be appended to safely by many
writers, so there is no single log file. The database holds one row per ref and
nothing else. Every ref log entry has a format number, and a server refuses to
move a ref whose newest entry has a format it doesn't know.

## Landing steps

1. The client uploads any new blobs. The server checks each hash.
2. The client sends its base changeset and list of changed paths. The server
   builds the trees and writes a changeset. Nothing is locked, and the changeset
   is readable by ID at once.
3. The client asks to land that changeset on a ref, with a request ID it
   generated.
4. The server reads the ref's row. It holds the current changeset, the version,
   and a full copy of the newest ref log entry.
5. The server makes sure that newest entry and its land record are in the blob
   store, and writes them if they are missing. Then it looks for a later entry.
   If there is one, the database has lost moves, and the server refuses to land
   until someone recovers them.
6. The server looks for a land record with this request ID. If there is one,
   this is a retry, and it returns the earlier result.
7. If the ref has moved since the base, the server rebases. For each changed
   path, it compares the entry at the base with the entry at the current head.
   If any differ, it returns a conflict listing those paths, except where the
   head already holds the same edit. Otherwise it writes the rebased changeset.
   Ancestors that the ref does not have yet are rebased and landed in the same
   move, so a stack of up to 100 changesets lands completely or not at all. An
   ancestor that already landed as a rebased copy is skipped.
8. (Not built yet, [#66](https://github.com/behinddwalls/scm/issues/66). Until then, the
   server goes on with the next step.) If the host
   [limits who may change some paths](path-access.md), the server asks it about every
   path that the changesets to be landed change, whether or not they were rebased. If the
   host refuses one, nothing lands.
9. The server moves the ref with one conditional update, which succeeds only if
   the version is unchanged. If it has changed, the server goes back to step 4,
   and after a set number of tries returns a retryable error.
10. The server writes the new ref log entry, then the land record, and only then
    replies that the change landed. If it can't store them, it returns a
    retryable error, and repeating the request finishes the job.

Step 5 replaces a multi-table transaction. A ref can't move past a version until
that version's log entry exists. So only the newest entry can ever be missing,
and the ref's row can recreate it.

The rebase check depends on the number of changed paths, not on how many commits
landed in between. It also refuses a file landing where a directory now exists,
and the reverse. Refs can't be deleted, so version numbers are never reused.

## What a crash leaves behind

A changeset is always written before a ref points to it, so a ref never points
at something missing.

| The server stops after                | What is left                                         | Recovery                                                                |
| ------------------------------------- | ---------------------------------------------------- | ----------------------------------------------------------------------- |
| Uploading blobs                       | Unused blobs                                         | None needed                                                             |
| Writing the changeset                 | A changeset no ref points to                         | The client retries with the same request ID                             |
| Moving the ref                        | A landed change with no log entry or land record yet | The next land on that ref, or the retry, writes both from the ref's row |
| Writing the log entry and land record | A landed change the client doesn't know about        | The retry finds the land record and returns the first result            |

If the database is restored from an older backup, the server refuses to land until
someone [recovers](recovery.md) the moves that the database lacks.

## Limits accepted for now

- **Clean does not mean correct.** Two changes to different files can land
  cleanly and still break the build. Scion accepts this too and relies on
  testing after merge. A client that wants more safety can ask to land only if
  the head is exactly what it tested.
- **Same-file edits conflict.** Landing never combines two different edits of
  one file. `scm sync` does, line by line, so the client can sync, commit and
  land again. The server doesn't
  ([#58](https://github.com/behinddwalls/scm/issues/58)).
- **One land at a time per branch.** A branch takes about 4.5 lands a second,
  measured with 30 ms added to each blob store call and 2 ms to each database
  call. Scion's reported 30,000 merges a day averages about one every three
  seconds. A move lands one change, and its log entry has room for one request
  ([#51](https://github.com/behinddwalls/scm/issues/51)). A land that takes over
  30 seconds gives up its turn, so that a call that hangs can't hold up the
  others.
