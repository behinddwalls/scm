# scm

An experimental, server-first version control system. File contents and the
log live in a blob store such as S3, and a small database decides which
changeset each ref points to.

scm is a Go library. You bring the stores, the access rules, the logs and the
metrics, and run the result in a server of your own. The
[example server](example/scm-server) shows one way to wire it, with the stores
that come with scm.

This is early work, and the Go packages may change until version 1.
[docs/Architecture.md](docs/Architecture.md) explains how it works as a whole, and links
to an RFC for each part.

**The library**

- `repo`: the version control itself: changesets, landing, history, git import and
  recovery. It works without HTTP.
- `handler`: the API as an `http.Handler`, on top of `repo`.
  `handler/handlertest` runs it in tests.
- `extension/blobstore`: the contract for storing files and the log,
  implementations for local disk and S3, and the tests every implementation must
  pass.
- `extension/refstore`: the same for refs, with SQLite and Postgres
  implementations.
- `extension/auth`: the contract for who may do what, with access tokens from a
  fixed list.
- `object`: the immutable objects (blobs, trees and changesets), their IDs and
  their encoding.
- `api/scm/v1/scm.proto`: the API, and the best place to start reading.

**What uses it**

- `example/scm-server`: a server, and the only place that picks the stores.
- `cmd/scm` and `client`: the command line client. `scm --help`
  lists its commands.
- `client/gitimport`: copies a git repository's history to a server, one
  changeset for each commit.

## Building a server with it

```go
repos, err := repo.NewService(repo.Options{
	Blobs: blobs, // your blobstore.Factory and refstore.Factory, which return
	Refs:  refs,  // the stores of a repository
	Tracers: tracers, Meters: meters, // OpenTelemetry's, or leave them out
})
// ...
api, err := handler.New(handler.Options{
	Repos:  repos,
	Auth:   auth,   // your auth.Provider
	Logger: logger, // a *slog.Logger, with any handler behind it
	Tracers: tracers, Meters: meters,
})
// ...
mux.Handle("/", api) // in a server of your own
```

The easiest start is to copy [example/scm-server](example/scm-server) into your
repository, without `services_test.go`, and change what you need. What the library
leaves to you is all there: settings, listening, health checks,
stopping, where logs and telemetry go, and recovering refs after a
[backup](example/scm-server/README.md#backups) is restored.

## Trying it out

You need Docker. The build downloads everything else.

```sh
make try      # starts a server, makes a first change on it, and opens a shell
make stop     # stops the server, and keeps its data
```

This runs the [example server](example/scm-server). `make try` shows each `scm`
command as it runs it. The shell it opens is in a checkout, where `scm` works, so
you can go on from there. `make start` starts the server alone, `make url` prints
its address, `make logs` follows its log, and `make reset` deletes its data.

This server is like a larger one: it keeps refs in Postgres and everything else
in S3, for which [SeaweedFS](https://github.com/seaweedfs/seaweedfs) stands in.
Docker picks free ports for those two. The server gets a free port the first time
and keeps it in `.env`, so that a login keeps working. If something else has
taken that port since, remove the `SCM_PORT` line there, and start again. To
choose the ports, set `SCM_PORT`, `SCM_POSTGRES_PORT` or `SCM_S3_PORT`.

## Development

Everything is built and tested with [Bazel](https://bazel.build), which
downloads the Go toolchain and all else it needs, at fixed versions. You don't
install Bazel either: the script `./bazel` downloads the right version and runs
it. The first build takes a few minutes, and later ones only redo what changed.

```sh
./bazel build //...                    # everything, checked as "go vet" would
./bazel test //...                     # all tests, with the race detector
./bazel test //repo:repo_test          # the tests of one package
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

Then return it from a factory in your server. In a copy of the example, that is in
`stores.go`. [The RFC on stores](docs/rfc/stores.md) says what the contracts ask for,
and why.

## Licence

Copyright 2026 Preetam Dwivedi. Licensed under the [Apache License 2.0](LICENSE).
