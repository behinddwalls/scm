# scm

An experimental, server-first version control system. File contents and the
log live in a blob store such as S3, and a small database decides which
changeset each ref points to.

This is early work. What exists so far:

- `api/scm/v1/scm.proto`: the server's API, and the best place to start
  reading.
- `object`: the immutable objects (blobs, trees and changesets), their IDs and
  their encoding.
- `extension/blobstore`: the contract for storing those objects, implementations
  for local disk and S3, and the tests every implementation must pass.
- `extension/refstore`: the same for refs, with SQLite and Postgres
  implementations.
- `cmd/scm` and `client`: the command line client. `scm --help`
  lists what it can do: log in, check out a repository, commit and land.
- `client/gitimport`: copies a git repository's history to a server, one
  changeset for each commit. No command uses it yet.

## Development

```sh
go test -race ./...
```

Tests that need Postgres or S3 are skipped unless their settings are present.
To run everything, start both services with Docker and set:

```sh
docker compose up -d --wait

export SCM_TEST_POSTGRES_URL='postgres://scm:scm@127.0.0.1:5432/scm?sslmode=disable'
export SCM_TEST_S3_URL='http://scm:scm-secret@127.0.0.1:8333'
go test -race ./...

docker compose down      # add -v to delete the data too
```

S3 here is [SeaweedFS](https://github.com/seaweedfs/seaweedfs). If port 5432 or
8333 is taken, set `SCM_POSTGRES_PORT` or `SCM_S3_PORT` before starting.

## Using the client

```sh
go install ./cmd/scm
scm login http://localhost:8080
scm checkout --create project     # or, if it exists: scm checkout project
cd project
echo hello > README
scm commit -m "Start"             # sends your edits to the server
scm land                          # adds them to main
```

There is no server to log in to yet.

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
