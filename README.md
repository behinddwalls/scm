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
- `client/gitimport`: copies a git repository's history to a server, one changeset for
  each commit.

## Development

```sh
go test -race ./...
```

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
