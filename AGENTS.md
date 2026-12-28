# Working on scm

scm is a server-first version control system in Go. [README.md](README.md) lists
the packages and says how to run everything. [docs/design.md](docs/design.md)
explains how it works and why. Read the part about landing before you change
`internal/repo`.

## Check your work

```sh
gofmt -l .                       # must print nothing
go vet ./...
go vet -tags e2e ./test/e2e
GOOS=darwin GOARCH=arm64 go vet ./...
go mod tidy -diff
go test -race ./...
```

Tests that need Postgres or S3 are skipped until you start both and set two
variables, as the README says under "Development". Do that when you change a
store or `internal/repo`. The end-to-end test needs Docker and is described
there too. Run it when you change the image, `compose.yaml`, or a command's name
or output. CI runs everything.

After a change to `api/scm/v1/scm.proto`, run `go generate ./...` and commit the
result. Never edit the generated files. CI also refuses a change that breaks
existing clients, unless the pull request has the `breaking-api` label.

## What depends on what

- `object` imports nothing else from this module.
- `internal/repo` and `server` know the storage contracts, never an
  implementation. Only `cmd/scm-server` picks implementations. Tests may use
  them.
- The client talks to the server through the API in `api` alone. It may share
  `object`, but never imports `server` or `internal/repo` outside tests.
- `internal/repo` returns its own errors. `server/errors.go` alone turns them
  into API codes and decides what a client may read. An error from storage can
  hold addresses and keys, so it goes to the log and not to the client.

## Rules that protect people's data

- **IDs are permanent.** An ID is the hash of an object's encoding, so a changed
  encoding breaks every repository. If `TestFixedIDs` fails, don't change its
  values. A new encoding needs a new encoding version.
- **Write first, then move the ref.** Everything a changeset needs is stored
  before a ref points to it. A land is reported only once its log entry and land
  record are stored.
- **Requests get repeated.** Any storage call can fail after it took effect, so
  every step of a land must be safe to run again. `TestConcurrentLands` checks
  this, and a change to landing has to keep it passing.
- **Ref log entries have a format number.** The comment on `entryFormat` says
  how to change the format without breaking running servers.
- **Stored data can be damaged.** Anything read from storage is checked. If it
  is missing or wrong, that is `ErrDamaged`, unless the client itself named
  something that doesn't exist.
- **Databases outlive versions.** A new version must open a database that an
  older one made. For Postgres, the change goes in `Migrate`, which must be safe
  to run twice.

## Changing a storage contract

Keep the contracts in `extension` small, because other people implement them. A
contract may not need transactions across records, secondary indexes or a list
of blobs. Say what you add in the contract's comments, and test it in
`blobstoretest` or `refstoretest`, which every implementation runs.

## Style

- Prefer the simplest code that a newcomer can follow. Add an option, a layer or
  an interface only when something uses it today.
- Comments say what a reader can't see in the code, such as why something is
  done, in plain and full sentences.
- Test behavior through the package's own functions. Never skip or weaken a test
  to make it pass.
- Commit titles say what the change does, like "Limit how long one land can hold
  up the others".
- One pull request makes one change, along with its tests. If it changes how scm
  works or is run, it updates `docs/design.md` or the README too.
