# scm

An experimental, server-first version control system. File contents and the
log live in a blob store such as S3, and a small database decides which
changeset each ref points to.

This is early work. [docs/design.md](docs/design.md) explains how it works and
why. What exists so far:

- `api/scm/v1/scm.proto`: the server's API, and the best place to start
  reading.
- `object`: the immutable objects (blobs, trees and changesets), their IDs and
  their encoding.
- `extension/blobstore`: the contract for storing those objects, implementations
  for local disk and S3, and the tests every implementation must pass.
- `extension/refstore`: the same for refs, with SQLite and Postgres
  implementations.
- `extension/auth`: the contract for who may do what, with access tokens from a
  fixed list.
- `internal/repo`: the version control itself: changesets, landing, history and
  git import.
- `server`: serves the API on top of any stores. `server/servertest` runs it in
  tests.
- `cmd/scm-server`: the server program, and the only place that picks the
  stores.
- `cmd/scm` and `client`: the command line client. `scm --help`
  lists its commands.
- `client/gitimport`: copies a git repository's history to a server, one
  changeset for each commit.

## Trying it out

You need Docker. The build downloads everything else.

```sh
make try      # starts a server, makes a first change on it, and opens a shell
make stop     # stops the server, and keeps its data
```

`make try` shows each `scm` command as it runs it. The shell it opens is in a
checkout, where `scm` works, so you can go on from there. `make start` starts the
server alone, `make url` prints its address, `make logs` follows its log, and
`make reset` deletes its data.

This server is like a larger one: it keeps refs in Postgres and everything else
in S3, for which [SeaweedFS](https://github.com/seaweedfs/seaweedfs) stands in.
Docker picks free ports for those two. The server gets a free port the first time
and keeps it in `.env`, so that a login keeps working. If something else has
taken that port since, remove the `SCM_PORT` line there, and start again. To
choose the ports, set `SCM_PORT`, `SCM_POSTGRES_PORT` or `SCM_S3_PORT`.

## Running a server

```sh
./bazel run --stamp //cmd/scm-server:load   # builds the image for Docker

export SCM_ADMIN_TOKEN=$(openssl rand -hex 32)
docker run -d --name scm-server -p 127.0.0.1:8080:8080 -v scm-data:/data \
  -e SCM_ADMIN_TOKEN -e SCM_ADMIN_NAME='Your Name' -e SCM_ADMIN_EMAIL=you@example.com \
  scm-server
```

Keep the token, because clients log in with it. This server stores everything
in the `scm-data` volume, using SQLite and plain files. It runs as user 65532,
so if you mount a folder in place of the volume, that user must be able to write
to it.

`GET /readyz` answers 200 while the server and its stores work. Inside the
container, `scm-server healthcheck` asks the same. The image itself doesn't name
a health check, because its format, OCI, has no place for one.
[compose.yaml](compose.yaml) shows how to set it.

To update a server that uses Postgres, stop every server, run
`scm-server migrate` with the new version, and start them again. `make start`
does that for the one it runs. SQLite needs no such step.

`docker run --rm scm-server help` lists all settings. To run without Docker, use
`./bazel run //cmd/scm-server` and set `SCM_DATA_DIR` to a folder of yours.

The server speaks plain HTTP, so put a proxy with TLS in front of it before you
let it listen on a network.

The admin token may do everything. To give others their own, point
`SCM_TOKENS_FILE` at a file like this one, and restart the server when it
changes:

```json
[
  {
    "sha256": "<hash of the token>",
    "name": "Ada",
    "email": "ada@example.com",
    "access": "write",
    "repos": ["*"]
  }
]
```

`printf %s "$TOKEN" | sha256sum` prints the hash. `access` is `read`, `write` or
`import`, and each includes the ones before it.

To send traces and metrics to an OpenTelemetry collector, set
`OTEL_EXPORTER_OTLP_ENDPOINT`. Every API call and every storage call is timed,
and `scm.land.attempts` counts lands by their result.

### Backups

Back up the blob store and the database. The blob store must never be older than
the database, so copy the database first.

If you restore the database alone, it lacks the newest moves of each ref, and
the server refuses to land until they are back. The log in the blob store still
has them:

1. Stop every server that uses the database.
2. Restore the database. With Postgres, run `scm-server migrate` next, because
   the backup may come from an older version.
3. For every ref you know of, run `scm-server recover <repo> <ref>` with the
   server's settings. That includes refs made after the backup, and the `git/`
   ones that importing makes. For the server that `make start` runs, that is:

   ```sh
   ./bazel run //tools:compose -- --project-directory "$PWD" \
     run --rm scm-server recover <repo> <ref>
   ```

4. Start the servers again.

If a standby can take over from the database, replicate to it synchronously.
Otherwise a move that it lacks may not be in the log yet, and goes unnoticed.

## Development

Everything is built and tested with [Bazel](https://bazel.build), which
downloads the Go toolchain and all else it needs, at fixed versions. You don't
install Bazel either: the script `./bazel` downloads the right version and runs
it. The first build takes a few minutes, and later ones only redo what changed.

```sh
./bazel build //...                    # everything, checked as "go vet" would
./bazel test //...                     # all tests, with the race detector
./bazel test //internal/repo:repo_test # the tests of one package
./bazel run //cmd/scm -- --help        # a program, with its arguments
```

Tests that need git, Postgres or S3 start one of their own, so nothing has to be
running first. S3 there is [SeaweedFS](https://github.com/seaweedfs/seaweedfs).
[internal/testtools](internal/testtools) does this, and
[tools/prebuilt.bzl](tools/prebuilt.bzl) has the versions. The tests run on a Mac
too, but CI only runs them on Linux, because servers run there.

`make tidy` formats the code and updates the files that are made from others:
the `BUILD.bazel` files after you add a file or an import, `go.mod`, and the Go
code for the API. Run it before you commit. `make help` lists the other
shortcuts.

The end-to-end test starts the server's container, alone and with Compose, and
uses `scm` against it. It needs Docker, so it only runs when you name it. It
leaves your own containers alone and cleans up after itself, except that Docker's
`scm-server` image is then the one it tested:

```sh
./bazel test //test/e2e:e2e_test
```

Editors and `go build` keep working, because `go.mod` stays the list of Go
dependencies. `go test` skips the tests that need Postgres or S3.

## Using the client

This installs the [latest release](https://github.com/behinddwalls/scm/releases)
on Linux or macOS, with an Intel, AMD or ARM processor:

```sh
mkdir -p ~/.local/bin
curl -fsSL "https://github.com/behinddwalls/scm/releases/latest/download/scm_$(uname -s)_$(uname -m).tar.gz" |
  tar -xz -C ~/.local/bin scm
```

On a Mac, use this command and not a browser, because macOS blocks programs from
a browser that Apple hasn't checked. `make install` builds scm from this
repository instead. Both put it in `~/.local/bin`, which has to be in your
`PATH`.

```sh
scm login http://localhost:8080   # asks for your access token
scm checkout --create project     # or, if it exists: scm checkout project
cd project
echo hello > README
scm commit -m "Start"             # sends your edits to the server
scm land                          # adds them to main
```

The token to log in with is the server's `SCM_ADMIN_TOKEN`. `make start` keeps
its own in the file `.env`.

`scm commit` includes every new file that no `.gitignore` leaves out. Patterns for
all your checkouts, such as `.DS_Store` for what Finder leaves in folders, go in a
file of your own, one pattern per line:

- on macOS, `~/Library/Application Support/scm/ignore`
- on Linux, `~/.config/scm/ignore`, or `scm/ignore` in `$XDG_CONFIG_HOME` if that is
  set

`scm commit --help` shows the full path.

## Adding a command

Each command is a file in `client/cli` with one function that takes the `App`
and returns a `*cobra.Command`. Add it to the list in `New`. Keep the work
itself in a package of its own, so that it can be tested without a terminal.

## Adding a store

Implement `blobstore.Store` or `refstore.Store` in a package of your own, then
run the contract tests against it:

```go
func TestStore(t *testing.T) {
	blobstoretest.Run(t, func(t *testing.T) blobstore.Store {
		return mystore.New(...)
	})
}
```

To run a server with it, make a copy of this repository and return your store
from the factory in `cmd/scm-server/stores.go`. You can also write a small
server program in a repository of your own, as
[the design doc](docs/design.md#adding-your-own) shows. That one has no
`recover` command yet, which [restoring a backup](#backups) may need.

## Licence

Copyright 2026 Preetam Dwivedi. Licensed under the [Apache License 2.0](LICENSE).
