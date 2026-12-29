# Design

How scm works, and why it was built this way. The [README](../README.md) says
how to run it. Change this file in the same pull request as the behavior it
describes.

## Summary

This is a server-first version control system, written in Go. File contents and
log entries live in a blob store such as S3. A small database makes one
decision: which changeset a branch points to.

The model is
[Anthropic's Scion](https://www.anthropic.com/engineering/redesigning-source-control),
whose published design keeps file contents in blob storage and moves a branch
with a compare-and-swap on one Spanner row. Anthropic has not published its
schema, log format or landing rules, so those parts here are our own design.

**Goals**

- Commits cost what the change costs, not what the repository costs.
- Many clients can land on `main` at once without a global lock.
- Storage, database, auth, logging and metrics can each be swapped without
  touching the core.
- The whole system starts with one container command.
- The code is clean enough for others to read and extend.

**Left out of the first version**

- Offline commits, and access from normal git clients.
- Virtual file systems, regional caches and a daemon on each machine.
- Code review, a web interface and a merge queue.

## Architecture

The project has two programs. The server (`scm-server`) does all the version
control work, and the command line client (`scm`) stays thin. Any server can
answer any request.

```mermaid
flowchart TD
    cli["Command line client (scm)"] --> server
    jobs["CI jobs and agents"] --> server
    subgraph server["Server (scm-server), one or many"]
        land["Land: rebase, move the ref, write the log entry"]
        read["Read: files, trees, history"]
    end
    server --> blobs[("Blob store, S3 or local disk:<br>blobs, trees, changesets, ref log")]
    server --> refs[("Ref store, Postgres or SQLite:<br>one row per ref")]
    server --> monitoring["Your monitoring: logs, metrics, traces"]
```

Landing touches both stores: it writes the changeset to the blob store, then
asks the database to move the ref. Reads of files and trees need only the blob
store once the changeset is known.

## Using it

The server runs in a container, and the client on your machine talks to it over
the API.

```sh
docker run -d -p 127.0.0.1:8080:8080 -v scm-data:/data -e SCM_ADMIN_TOKEN \
  scm-server

scm login http://localhost:8080
scm import https://github.com/you/project     # or: scm import ./project
scm checkout project
# edit files
scm commit -m "Fix the parser"               # creates a changeset on the server
scm land                                     # moves main
```

There is no push. `scm commit` uploads new file contents and the server creates
the changeset, so it is already on the server when the command returns. A
repository exists as soon as it has a ref, which is normally `main`, so the
server needs no separate table of repositories.

### Commands

| Command                  | What it does                                                         |
| ------------------------ | -------------------------------------------------------------------- |
| `scm login`              | Saves a server address and token                                     |
| `scm checkout`           | Writes a repository's files, or some folders of it, to your machine  |
| `scm commit`             | Uploads changes and creates a changeset on the server                |
| `scm land`               | Moves a ref, normally `main`, to include a changeset                 |
| `scm log`                | Lists changesets, or only those that changed one file                |
| `scm show`, `scm cat`    | Shows one changeset or one file, with no checkout                    |
| `scm import`             | Copies a git repository in, or its new commits                       |
| `scm status`, `scm diff` | Shows local changes                                                  |
| `scm sync`               | Moves a checkout to the latest `main`, keeping local changes         |
| `scm branch`             | Lists and creates refs, meant for releases and not for everyday work |

### Server API

| Service    | Calls                                                                        |
| ---------- | ---------------------------------------------------------------------------- |
| Server     | Get its version and largest file size, and who the token belongs to          |
| Blobs      | Find which are missing, upload, download                                     |
| Changesets | Create, get, list history, list one file's history                           |
| Files      | List a directory, read a file, get many directories by ID                    |
| Refs       | Get, list, create, land                                                      |
| Import     | Find imported commits, create changesets from commits, move refs to them     |

[`scm.proto`](../api/scm/v1/scm.proto) defines the API. It is served with
[Connect](https://connectrpc.com), so gRPC clients can use it, and so can plain
HTTP with JSON. The client uses only this API, so anything it does can also be
done by a CI job or an agent.

## Data model

Everything except a ref is immutable and named by the SHA-256 hash of its
content. Any server can cache these objects without coordinating.

| Object    | What it holds                                                                           | Stored in  |
| --------- | --------------------------------------------------------------------------------------- | ---------- |
| Blob      | One file's contents, compressed with zstd                                               | Blob store |
| Tree      | One directory: sorted names, each with a mode and the ID of a blob or another tree      | Blob store |
| Changeset | One log entry: parents, root tree, changed paths, author, committer, message, labels    | Blob store |
| Ref       | A branch name, the changeset it points to, and a version number                         | Database   |

- **Changed paths and a root tree.** A changeset lists the files changed against
  its first parent, as Scion's does. It also names the full root tree, so a
  checkout never has to replay history.
- **Cheap trees.** A commit rewrites only the directories above the changed
  files. Every other directory keeps its ID.
- **IDs.** The hash covers a short prefix naming the kind of object, then the
  uncompressed content, so compression can change later. Each ID carries an
  algorithm tag, so the hash can change too.
- **Encoding.** Trees and changesets use a small canonical binary format with
  fixed test vectors. Protobuf is used for the API but not for hashing, because
  its output is not guaranteed to be identical across versions.
- **File modes.** Regular, executable and symlink. Files over a limit, 2 GiB by
  default, are refused. Chunking large files can come later.

## The log and how a change lands

The whole log lives in the blob store as immutable objects: one per changeset,
and one per ref move. Standard S3 objects can't be appended to safely by many
writers, so there is no single log file. The database holds one row per ref and
nothing else. Every ref log entry has a format number, and a server refuses to
move a ref whose newest entry has a format it doesn't know.

```
<repo>/blob/<first 2 hex>/<ID>
<repo>/tree/<first 2 hex>/<ID>
<repo>/changeset/<first 2 hex>/<ID>
<repo>/reflog/<hash of ref name>/<version>        one entry per move
<repo>/land/<hash of ref name>/<request ID>       result of a landed request
<repo>/copy/<hash of ref name>/<changeset ID>     what a rebased changeset landed as
<repo>/gitcommit/<first 2 hex>/<git commit>       what a git commit was imported as
<repo>/derived/ancestry/1/<changeset ID>          see Reading history
```

Blobs are stored per repository, so knowing a hash never exposes a file from a
repository you can't read.

### Landing steps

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
8. The server moves the ref with one conditional update, which succeeds only if
   the version is unchanged. If it has changed, the server goes back to step 4,
   and after a set number of tries returns a retryable error.
9. The server writes the new ref log entry, then the land record, and only then
   replies that the change landed. If it can't store them, it returns a
   retryable error, and repeating the request finishes the job.

Step 5 replaces a multi-table transaction. A ref can't move past a version until
that version's log entry exists. So only the newest entry can ever be missing,
and the ref's row can recreate it.

The rebase check depends on the number of changed paths, not on how many commits
landed in between. It also refuses a file landing where a directory now exists,
and the reverse. Refs can't be deleted, so version numbers are never reused.

### What a crash leaves behind

A changeset is always written before a ref points to it, so a ref never points
at something missing.

| The server stops after                | What is left                                         | Recovery                                                                |
| ------------------------------------- | ---------------------------------------------------- | ----------------------------------------------------------------------- |
| Uploading blobs                       | Unused blobs                                         | None needed                                                             |
| Writing the changeset                 | A changeset no ref points to                         | The client retries with the same request ID                             |
| Moving the ref                        | A landed change with no log entry or land record yet | The next land on that ref, or the retry, writes both from the ref's row |
| Writing the log entry and land record | A landed change the client doesn't know about        | The retry finds the land record and returns the first result            |

If the database is restored from an older backup, the ref log still has the
moves that the database lacks. Landing on such a ref would reuse a version
number that the log already has, so the server refuses until someone recovers
the ref from the log. That works only while the log is complete, which is why
the blob store must never be older than the database. The README has the
[steps](../README.md#backups).

### Reading history

Following parents one object at a time would be slow. The server therefore keeps
a small ancestry record beside each changeset. It lists the 32 nearest ancestors
and one much further back, so listing history needs few reads, and asking
whether one changeset contains another takes a number of steps that grows only
with the logarithm of the distance. The records are immutable, so servers can
cache them freely, and they can be rebuilt from the changesets.

`scm log --file` lists the changesets that changed one file. Nothing extra is
stored for it. The server walks the history and looks for the path in each
changeset's list of changed paths, so the time it takes grows with the length of
the history, and not with how often the file changed. It searches about 500
changesets a second, measured with 30 ms added to each blob store call and
nothing cached. One call searches a limited number of changesets and says where
to continue. A page can therefore be empty without being the last. An index of
paths would make this faster. It can come later, as another derived record.

### Limits accepted for now

- **Clean does not mean correct.** Two changes to different files can land
  cleanly and still break the build. Scion accepts this too and relies on
  testing after merge. A client that wants more safety can ask to land only if
  the head is exactly what it tested.
- **Same-file edits conflict.** Landing never combines two different edits of
  one file. `scm sync` does, line by line, so the client can sync, commit and
  land again.
- **Nothing is deleted.** Unused objects stay until garbage collection is
  designed, because deleting safely during uploads needs its own care.
- **One land at a time per branch.** A branch takes about 4.5 lands a second,
  measured with 30 ms added to each blob store call and 2 ms to each database
  call. Scion's reported 30,000 merges a day averages about one every three
  seconds. Landing several changes in one move would be faster. It needs a new
  log entry format, because an entry has room for one request. A land that takes
  over 30 seconds gives up its turn, so that a call that hangs can't hold up the
  others.

## Database choice

Postgres is the database for servers, and SQLite covers a single machine. The
job is small enough that almost any database can do it, so others can be added
without changing the design.

The whole requirement is reading a row by key, creating one, listing by key
prefix, and one conditional update:

```sql
UPDATE refs
SET version = :new_version, changeset = :new_changeset, entry = :new_entry
WHERE repo = :repo AND name = :name AND version = :old_version;
-- 1 row changed: this land won. 0 rows: someone else moved the ref, so retry.
```

| Database     | Does the job?                                                                                                                           | For                                                          | Against                                                                                                      | Status                             |
| ------------ | --------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------ | ------------------------------------------------------------------------------------------------------------ | ---------------------------------- |
| Postgres     | Yes. A waiting update [checks the condition again](https://www.postgresql.org/docs/16/transaction-iso.html) after the other one commits | Widely run, permissive licence, offered by every large cloud | One primary takes all writes                                                                                 | Built in, for servers              |
| MySQL        | Yes. An update [reports how many rows changed](https://dev.mysql.com/doc/refman/8.4/en/update.html)                                     | Just as good for this job, and submitqueue's own choice      | One primary takes all writes                                                                                 | Add when someone wants it          |
| SQLite       | Yes, with one server                                                                                                                    | Nothing to install, ideal for tests and trials               | One writer at a time, one machine                                                                            | Built in, for a single machine     |
| CockroachDB  | Yes                                                                                                                                     | Spreads writes over many machines, closest to Spanner        | [Free only under $10M revenue, with telemetry required](https://cockroachlabs.com/enterprise-license-update) | Later, if one primary is too small |
| DynamoDB     | Yes, with conditional writes                                                                                                            | Nothing to operate                                           | AWS only                                                                                                     | Later, for AWS users               |
| FoundationDB | Yes                                                                                                                                     | Strong transactions at large scale                           | More to operate than this job needs                                                                          | Not planned                        |
| S3 alone     | Yes, using [`If-Match`](https://docs.aws.amazon.com/AmazonS3/latest/userguide/conditional-writes.html)                                  | No database at all                                           | Slower moves, and not every S3-compatible store supports it                                                  | Worth trying later                 |

The contract avoids transactions, secondary indexes and notifications on
purpose. That is what keeps every row in this table possible.

## Extension model

The model follows
[uber/submitqueue](https://github.com/uber/submitqueue/blob/main/AGENTS.md).
Each thing that can be swapped is a small Go contract in its own folder,
implementations sit in subfolders, and only the server program,
`cmd/scm-server`, knows which one is in use.

```
extension/
  blobstore/
    blobstore.go      interface, Config, Factory interface, errors
    disk/  s3/        implementations, each exposing New(...)
    blobstoretest/    contract tests every implementation must pass
  refstore/
    refstore.go
    sqlite/  postgres/  refstoretest/
  auth/
    auth.go
    static/           a fixed list of access tokens
object/               blobs, trees and changesets, and their IDs
internal/repo/        version control: changesets, landing, history, import
server/               the API as a library: New(Options), then Run
cmd/scm-server/       wiring: reads the settings and picks the implementations
cmd/scm/, client/     command line client
```

### The two storage contracts

- [`refstore.Store`](../extension/refstore/refstore.go) reads a ref by name,
  creates one, lists them by prefix, and updates one only if its stored version
  is the expected one. That conditional update is what decides who lands.
- [`blobstore.Store`](../extension/blobstore/blobstore.go) stores, reads and
  describes a blob by key. Whatever is written under one key always means the
  same thing, so no conditional write is needed. If the reader passed to `Put`
  fails, nothing may become visible, because the server checks a file while it
  streams through.

Each comes with a `Factory`, which returns the store for one repository.

Both contracts require that a read after a successful write sees that write.
Listing blobs is not part of the contract. Recovering a ref whose name you know
doesn't need it, because the keys of its log are numbered. Finding refs that the
database lost altogether would need it, and so would deleting unused objects.
That can be a separate optional interface.

### Rules for every contract

- **Design for the whole range of technologies.** A contract may not assume
  transactions across records, lookups by several keys at once, or secondary
  indexes. If DynamoDB or an in-memory map would struggle to satisfy it, the
  contract is too demanding.
- **The caller owns version numbers.** The store only performs the conditional
  write.
- **Implementations don't choose themselves.** They expose `New(...)` and
  nothing global. There is no registry and nothing registers itself on import.
- **Pass IDs, not loaded data.** An implementation reads what it needs through a
  store given to it at construction.

### Adding your own

1. Write a package in your own repository that implements `blobstore.Store` or
   `refstore.Store`.
2. Run the contract tests against it. The `refstore` suite includes many clients
   updating one ref at once.
3. Write a short `main.go` that builds your implementation and passes it to the
   server library.

```go
func main() {
    // ... open your database and container, and a listener
    s, err := server.New(server.Options{
        Refs:  refFactory{db},         // small adapters that implement Factory,
        Blobs: blobFactory{container}, // and can route per repository
        Auth:  tokens,
    })
    // ...
    err = s.Run(ctx, listener) // until ctx ends
}
```

Nothing has to be merged into this project. `cmd/scm-server` works the same way:
it reads the settings and picks from the bundled implementations. It also has a
command to recover refs, which a program outside this repository can't offer yet.
The other way is therefore to add your store to `cmd/scm-server` in a copy of
this repository.

The cost is that adding a store means building your own server binary. An
implementation that forwards calls to a separate process over gRPC could remove
that later, without changing any contract.

### What can be swapped

| Part               | Built in                                                                                          | Possible later                         |
| ------------------ | ------------------------------------------------------------------------------------------------- | -------------------------------------- |
| `blobstore`        | Local disk, S3-compatible                                                                         | Google Cloud Storage, Azure            |
| `refstore`         | SQLite, Postgres                                                                                  | MySQL, DynamoDB, S3 conditional writes |
| `auth`             | A fixed list of access tokens, each with read, write or import access to some or all repositories | Single sign-on, path-level rules       |
| Merging            | Refuse same-file edits. There is no contract yet                                                  | Line merge, then an AI resolver        |
| Derived data       | Ancestry records. There is no contract yet                                                        | Blame, search index                    |
| Logs               | Go's `slog`                                                                                       | Any `slog` handler                     |
| Metrics and traces | OpenTelemetry, or off                                                                             | Any OpenTelemetry exporter             |

### Where this differs from submitqueue

- **Scope.** Submitqueue resolves an implementation per queue. Here it is per
  repository.
- **Contract tests.** Submitqueue keeps its shared suites under
  `test/integration`. Here they sit beside each contract, so outside authors
  find them easily.
- **Telemetry.** Submitqueue uses Zap and Tally. Here it is `slog` and
  OpenTelemetry, which already have their own plug-in points.

## Containers

The server ships as one container image that runs in two ways.

| Setup            | What runs                                                    | Use                                               |
| ---------------- | ------------------------------------------------------------ | ------------------------------------------------- |
| Single container | The server, with SQLite and local disk on one mounted volume | Trying it out, small personal use                 |
| Docker Compose   | The server, Postgres and SeaweedFS as the S3 store           | Development, the end-to-end test, a realistic trial |

- **S3 stand-in.** MinIO's open source repository was
  [archived in February 2026](https://lwn.net/Articles/1077739/).
  [SeaweedFS](https://raw.githubusercontent.com/chrislusf/seaweedfs/master/README.md)
  is Apache 2.0 and starts an S3 endpoint from one container.
- **Image.** A static Go binary on a minimal base, running as a non-root user.
  Bazel builds it for amd64 and arm64. It is not published anywhere yet.
- **Settings.** Environment variables, and a mounted file for access tokens.
  Secrets are never baked into the image.
- **Database changes.** Schema migrations run as a separate `migrate` command,
  so several servers never race to apply them. The README says
  [how to update](../README.md#running-a-server).
- **Scaling.** Servers keep no lasting state, so with Postgres and S3 you can
  run several behind a load balancer. SQLite supports only one.
- **Operations.** Separate health and readiness endpoints, and a shutdown that
  finishes lands in progress.

The command line client stays a native binary, because it writes to your working
directory. A Kubernetes chart could follow once the server settles.

## Language

scm is written in Go, mainly because the extension model depends on other people
finding implementations easy to write. Submitqueue is also written in Go, so its
extension pattern carries over directly.

|                                     | Go                                                       | Rust                                     |
| ----------------------------------- | -------------------------------------------------------- | ---------------------------------------- |
| Writing a driver                    | Small interfaces, little to learn                        | Async traits and lifetimes raise the bar |
| S3, SQL and OpenTelemetry libraries | Mature                                                   | Good, with more variation                |
| Containers                          | One static binary, simple builds for two processor types | Also one binary, with slower builds      |
| Speed                               | Enough here, since the time goes to S3 and the database  | Better for heavy hashing and compression |
| Memory                              | Garbage collected, so large files must be streamed       | Tighter control                          |

Rust would be the better pick if the hardest part were a client-side virtual
file system or a very hot cache. Neither is in the first version. The API is
defined separately from the server, so a later client component could be written
in Rust.

## Git import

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
the server which ones it has recorded. An interrupted import resumes the same way. If `main`
has local changes, only `git/<branch>` moves, and the command says so. A
repository that has no history in common with the source is never replaced.

**Permission.** Importing sets author names and dates freely, so it needs its
own permission.

**Not imported at first**

- Tags, other branches unless named, and commit signatures.
- Submodules, which are skipped and reported.
- Large files kept in Git LFS, which arrive as their pointer files and are
  reported.
- Files over the size limit or with a name that isn't allowed here, such as
  `.scm`, which are skipped and reported.
- Text that isn't valid UTF-8 and dates that make no sense, which are replaced
  and reported.
- GitHub pull requests and issues.

Import is one-way. `git clone`, `git push` and `git pull` won't work against
this server, because that means serving git's own formats and transfer protocol,
which is a project of its own.

## Tests

Three kinds of tests matter most:

- **Lost and failed calls.** Several servers land on one branch while their
  storage calls fail at random, before or after they take effect. Every accepted
  change must be in the history exactly once, and nothing else may be.
- **Fuzzing.** The decoders for trees and changesets take arbitrary bytes, and
  must never crash or accept two encodings of one object.
- **Path safety.** Names such as `..` and `.git`, absolute paths, and names that
  differ only by case are tested on the server or in checkout.

Every store also has to pass the contract tests, and an end-to-end test uses the
client against the container image.

Bazel builds and tests everything. It pins the Go toolchain, the C compiler that
the race detector needs, and the git, Postgres and SeaweedFS that tests run. So
every machine uses the same tools, and a test whose inputs didn't change isn't
run again. The test of many clients landing at once is different each time, so
it also runs every night, many times over, beside the fuzzing.

## Not built yet

[The issues](https://github.com/behinddwalls/scm/issues) list what is planned,
with what each part still has to settle. These are designed and can be built.

### Recovering refs with a server program of your own

Only `scm-server recover` can bring back what a ref lost when its database was
restored. The `server` package will offer the same to any program:

```go
// Recovery says what happened to one ref. From and To are the versions that it
// was at and is at now, and 0 stands for a ref that does not exist.
type Recovery struct {
    Ref      string
    From, To int64
    Err      error
}

func Recover(ctx context.Context, blobs blobstore.Factory, refs refstore.Factory, repo, ref string) (from, to int64, err error)
func RecoverAll(ctx context.Context, blobs blobstore.Factory, refs refstore.Factory, repo string) ([]Recovery, error)
```

- **Functions, and not methods of `Server`.** A server needs access tokens, and
  recovery has no use for them. It only needs the two stores.
- **Errors are for the person who runs it.** A program prints them and stops, so
  there are none to tell apart. They can hold addresses and keys, and must not
  reach a client of the API.
- **All refs of one repository.** `RecoverAll` goes through every ref that the
  database still has. One that fails has its error in its `Recovery` and doesn't
  stop the others. The function itself fails if it can't list the refs. It can't
  find a ref that was made after the backup, because that would need a list of
  blobs. `Recover` can, once someone names it.
- **Servers have to be stopped first,** as the README says. Nothing checks this,
  because the stores can't tell who uses them. A mistake is not fatal: recovery
  moves a ref with the same conditional update as a land, so it fails if the ref
  has moved in the meantime.

`scm-server recover <repo> <ref>` will call `Recover`, and `scm-server recover
<repo>` will call `RecoverAll`, so there is one way to do it.

## Open decision

The project name. `scm` is a placeholder, since Scion is Anthropic's name.
