# Working on scm

scm is a server-first version control system in Go. [README.md](README.md) lists
the packages and says how to run everything. [docs/design.md](docs/design.md)
explains how it works and why. Read the part about landing before you change
`internal/repo`.

## Check your work

```sh
make tidy              # formats, and updates BUILD.bazel files and generated code
./bazel test //...     # builds, vets and tests everything, with the race detector
```

Use `./bazel`, which downloads the right version of Bazel, and not the `go`
command, so that everyone builds with the same versions of everything. Tests
start their own Postgres and S3 server, so nothing is skipped.

The end-to-end test needs Docker and is described in the README. Run it when you
change the image, `compose.yaml`, or a command's name or output. CI runs
everything.

`make tidy` also regenerates the Go code after a change to
`api/scm/v1/scm.proto`. Never edit the generated files. CI refuses a change that
breaks existing clients, unless the pull request has the `breaking-api` label.

A program or library from outside is pinned in `MODULE.bazel`,
`tools/prebuilt.bzl` or `go.mod`. Never rely on one that happens to be installed.

## What depends on what

`//test/dependencies` checks the first three.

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

A review of a change checks these before anything else.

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

## Merging a pull request

Merge your own pull request without asking anyone once all of this is true of its
latest commit. The owner agreed to that in advance.

- **Two reviews cover the whole change.** One is `/craft:review`, done by someone
  who didn't write the change, such as a fresh subagent. The other is Claude Code's
  own `/code-review high`. What they find is fixed, or answered on the pull request
  with the reason.
- **`test`, `tidy` and `image` have passed.** Look for yourself, because GitHub may
  let you merge with fewer.
- **It contains the latest `main`.** Otherwise, update it and let the checks run
  again.

Squash when you merge, and make sure that the checks then pass on `main`.

## What needs a person

Do these only when a person asks for that very thing. An issue labelled `ready`
is not such an ask.

- Merge a pull request that changes this section or the one above.
- Push a tag. One such as `v1.2.3` publishes a release.
- Add the `breaking-api` label.

`/craft:triage`, from [behinddwalls/plugins](https://github.com/behinddwalls/plugins),
builds `ready` issues one at a time. An issue labelled `needs-design` first needs
its open questions answered in `docs/design.md`.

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
