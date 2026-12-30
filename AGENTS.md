# Working on scm

scm is a server-first version control system in Go. [README.md](README.md) lists
the packages and says how to run everything. [docs/design.md](docs/design.md)
explains how it works and why. Read the part about landing before you change
`repo`.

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

## Design principles

These settle a choice that the rules below don't cover.

- **scm is a library, and the importer brings the server.** scm owns version control,
  the API as a handler, and the access check on every API call. The importing program
  brings the listener, settings, stores, auth, log output and telemetry exporters.
  Library code never reads an environment variable, opens a port or picks an
  implementation. Our server is an example to copy and not a product. Only the `scm`
  client is released.
- **RFCs describe the final state.** There is one for each component or feature that
  someone may want to learn about by itself, with the decisions behind it. A small issue
  gets none, and rollout plans and follow-up work go in issues.
- **Use the interface that exists.** Logs go through Go's `log/slog`, and metrics and
  traces through OpenTelemetry. Don't define our own.
- **Build only what someone needs now.** Prefer the simplest code that a newcomer can
  follow. A layer, an option or an interface waits until something uses it, and so do
  features and more stores.
- **When these pull apart,** people's data comes first, even before speed. A library
  free of server code comes before a shorter example. Simpler code comes before
  convenience, unless people would lose work, get a wrong answer or not know what to do
  next.
- **Compatibility.** Stored data always stays readable, and the API breaks only with the
  owner's yes. The Go packages may change until version 1.

## What depends on what

`//test/dependencies` checks the first four.

- `object` imports nothing else from this module.
- `repo` and `handler` know the storage contracts, never an implementation, and
  `repo` knows nothing of `handler` or the API. Only `example/scm-server` picks
  implementations. Tests may use them.
- `example/scm-server` imports nothing under `internal` outside tests, so that
  anyone can copy it.
- The client talks to the server through the API in `api` alone. It may share
  `object`, but never imports `handler` or `repo` outside tests.
- `repo` returns its own errors. `handler/errors.go` alone turns them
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

## Design before you build

A change whose shape isn't clear, or that would be hard to undo, starts in the RFC
of its component or feature, `docs/rfc/<name>.md`, or in a new one if there is none. No
RFC is named after an issue. The design is merged before anyone writes the code.

An RFC captures the problem, the design and the decisions, with the options and the
reason for each. What has to keep working with older versions and stored data is
part of the design. `docs/design.md` says how scm works today, so it changes with the
code and not with the RFC.

## Merging a pull request

Merge your own pull request without asking anyone once all of this is true, unless
it needs a person as described below. The owner agreed to that in advance. "Your
own" includes one that an earlier `/craft:triage` round opened.

- **Two reviews cover its latest commit.** Only a clean update from `main` needs no
  new review. One is `/craft:review`, done by someone who didn't write the change,
  such as a fresh subagent. It also looks at the design: clear boundaries, easy to
  test, and simple enough for a newcomer. The other is Claude Code's own
  `/code-review high`. What they find is fixed. If you think that a finding is wrong,
  a fresh reviewer has to agree, and the pull request says why. A real problem that
  was there before goes in an issue of its own, and a person labels it.
- **Every check in CI has passed on the latest commit.** Look for yourself, because
  GitHub may let you merge with fewer.
- **It contains the latest `main`.** Otherwise, update it and let the checks run
  again.
- **Nobody who can write to this repository has asked to wait.**

Squash when you merge, and make sure that the checks then pass on `main`.

## What needs a person

Do these only when a person asks for that very thing. An issue labelled `ready`
is not such an ask.

- Merge someone else's pull request, or one with the `breaking-api` label.
- Merge a change to the instructions for agents, such as this file, or one that
  loosens what the checks run or refuse. That is mostly set in `.github`, `tools`,
  `test/dependencies`, `.bazelrc`, `MODULE.bazel` and `api/buf.yaml`.
- Decide something that changes the goal of scm, or that is hard to undo, such as a
  format that stored data keeps. An RFC with such a decision is merged only after a
  person has made it.
- Push a tag. One such as `v1.2.3` publishes a release.
- Add the `breaking-api` label.

`/craft:triage`, from [behinddwalls/plugins](https://github.com/behinddwalls/plugins),
works through the issues one at a time. It builds those labelled `ready`, bugs first,
and writes the design for those labelled `needs-design` into an RFC.

`/find-gaps`, in [.claude/skills](.claude/skills/find-gaps/SKILL.md), finds out
whether scm works and scales for a monorepo, and proposes issues. Only what the owner
picks from its list is filed. That pick also sets the issue's label, although an agent
files it.

## Changing a storage contract

Keep the contracts in `extension` small, because other people implement them. A
contract may not need transactions across records, secondary indexes or a list
of blobs. Say what you add in the contract's comments, and test it in
`blobstoretest` or `refstoretest`, which every implementation runs.

## Style

- Write checks and tools in Go, or in Python if Go won't do, and not in shell. Only what
  has to run before there is a Go toolchain, such as `./bazel`, stays a shell script.
- A linter goes in `tools/linter/<name>`. Any other tool gets a folder in `tools` that is
  named after what it does, such as `tools/fuzz`.
- Comments say what a reader can't see in the code, such as why something is
  done, in plain and full sentences.
- Test behavior through the package's own functions. Never skip or weaken a test
  to make it pass.
- Commit titles say what the change does, like "Limit how long one land can hold
  up the others".
- One pull request makes one change, along with its tests. If it changes how scm
  works or is run, it updates `docs/design.md` or the README too.
