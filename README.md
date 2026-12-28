# scm

An experimental, server-first version control system. File contents and the
log live in a blob store such as S3, and a small database decides which
changeset each ref points to.

This is early work. What exists so far:

- `api/scm/v1/scm.proto`: the server's API, and the best place to start
  reading.
- `object`: the immutable objects (blobs, trees and changesets), their IDs and
  their encoding.
- `extension/blobstore`: the contract for storing those objects, a local disk
  implementation, and the tests every implementation must pass.
- `extension/refstore`: the same for refs, with a SQLite implementation.
- `cmd/scm` and `client`: the command line client. It can save a login, and has
  the code that manages a checkout, but no commands that use it yet.

## Development

```sh
go test -race ./...
```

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
