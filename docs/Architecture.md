# Architecture

The whole of scm at a high level. The [README](../README.md) says how to run it. Each
part that is worth learning about by itself has an RFC, which describes how that part
works in the finished project, and why:

| To learn about                                                            | Read                              |
| ------------------------------------------------------------------------- | --------------------------------- |
| What is stored: blobs, trees, changesets, their IDs and where they are    | [Data model](rfc/data-model.md)   |
| How a change gets onto a branch, conflicts, and what a crash leaves behind | [Landing](rfc/landing.md)         |
| Listing changesets, and those that changed one file                       | [History](rfc/history.md)         |
| Finding text in files, without a checkout                                 | [Search](rfc/search.md)           |
| Keeping some folders for a few people to change                           | [Access to paths](rfc/path-access.md) |
| The storage contracts, the choice of database, and adding your own store  | [Stores](rfc/stores.md)           |
| The packages, who owns what, and what your own server has to do            | [scm as a library](rfc/library.md) |
| Containers, settings and running several servers                          | [Running a server](rfc/server.md) |
| Getting back what a restored database lacks                               | [Recovery](rfc/recovery.md)       |
| Copying a git repository in                                               | [Git import](rfc/git-import.md)   |

What is designed but not built yet is marked where it starts, with its issue.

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
- Storage and database can be swapped without touching the core. Auth, logging and
  the protocol are not part of it at all.
- The whole system starts with one container command.
- The code is clean enough for others to read and extend.

**Left out of the first version**

- Offline commits, and access from normal git clients.
- Virtual file systems, regional caches and a daemon on each machine.
- Code review, a web interface and a merge queue.

## Architecture

scm has two components: `server`, a library that does all the version control work, and
`cli`, the command line client, which stays thin. In the library, controllers hold the
logic, and `extension` has the contracts for the stores. Your own server calls the
controllers. It speaks HTTP, finds out who is calling and decides what they may do.
`example/scm-server` is one that you can copy. Any server can answer any request.

[AGENTS.md](../AGENTS.md#where-things-go) shows where everything is, and
[scm as a library](rfc/library.md) explains the parts of the library.

> Not built yet ([#102](https://github.com/behinddwalls/scm/issues/102)). Until then,
> the folders have [other names](../AGENTS.md#where-things-go), and HTTP and access
> checks are in the library too.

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

[Landing](rfc/landing.md) touches both stores: it writes the changeset to the blob
store, then asks the database to move the ref. Reads of files and trees need only
the blob store once the changeset is known.

## Using it

The server runs in a container, and the client on your machine talks to it over
the API. The image isn't published, so
[build it first](../example/scm-server/README.md).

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

## Language

scm is written in Go, mainly because other people should find it easy to write stores
for it, and to build servers with it.
[uber/submitqueue](https://github.com/uber/submitqueue), the model for
[how scm is extended](rfc/library.md), is also written in Go, so its pattern carries
over directly.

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

## Tests

Three kinds of tests matter most:

- **Lost and failed calls.** Several servers land on one branch while their
  storage calls fail at random, before or after they take effect. Every accepted
  change must be in the history exactly once, and nothing else may be.
- **Fuzzing.** The decoders for trees and changesets take arbitrary bytes, and
  must never crash or accept two encodings of one object.
- **Path safety.** Names such as `..` and `.git`, absolute paths, and names that
  differ only by case or in how an accent is written are tested on the server or
  in checkout.

Every store also has to pass the contract tests, and an end-to-end test uses the
client against the container image.

Bazel builds and tests everything. It pins the Go toolchain, the C compiler that
the race detector needs, and the git, Postgres and SeaweedFS that tests run. So
every machine uses the same tools, and a test whose inputs didn't change isn't
run again. The test of many clients landing at once is different each time, so
it also runs every night, many times over, beside the fuzzing.

## Open decision

The project name. `scm` is a placeholder, since Scion is Anthropic's name.
