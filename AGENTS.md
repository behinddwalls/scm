# Working on scm

scm is a server-first version control system in Go. [README.md](README.md) lists
the packages and says how to run everything.
[docs/Architecture.md](docs/Architecture.md) shows how it works at a high level, and
links to an RFC for each part. Read [the one on landing](docs/rfc/landing.md) before you
change `repo`.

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

A change whose shape isn't clear, that would be hard to undo or that is significant
starts in the RFC of its component or feature, `docs/rfc/<name>.md`, or in a new one if
there is none. No RFC is named after an issue. The design is merged before anyone writes
the code.

An issue that leaves only a small choice needs no RFC. Its pull request gives the reason
for the choice, and corrects the RFC if a detail in it changes.

An RFC describes how its part of scm works in the end, and why, for someone who wants to
learn about it:

- **Edit, don't append.** Rewrite what changes as if it had always been so, and replace a
  decision that no longer holds. Give the options and the reason for each decision. Git
  has the history, and the issue has the problem.
- **Say what has to keep working** with older versions and stored data.
- **Mark what isn't built.** Such a part starts with a line that names the issue and says
  how it works until then. The pull request that builds it removes the line. A limit that
  scm has today may link the issue about it, but plans stay in the issue.
- **Say it once.** `docs/Architecture.md` shows the whole at a high level and links to
  every RFC. It leaves the details to them.

A significant design also waits for the approval of Preetam (`behinddwalls` on GitHub).
That is Preetam's own comment `approve <commit>` on the RFC's pull request, which no agent
may ever write. `/craft:loop`, on the latest `main` of behinddwalls/plugins, says which
comments count and what is significant. All of that applies to every agent, also outside a
round of the loop.

A change that is hard to undo is always significant. So are these, for example:

- a change to what is written to a store, or to what happens to data that is already there
- a new component, or a change to the rules under "What depends on what"
- a change to the API or to a contract in `extension` that others have to follow
- a change to the steps or guarantees of landing, or to who may do what

The RFC's pull request says whether its design is significant, and why.

## Merging a pull request

Merge your own pull request without asking anyone once all of this is true, unless
it needs a person as described below. The owner agreed to that in advance. "Your
own" includes one that `/craft:loop` tells a round to finish.

- **Two reviews cover its latest commit.** Only a clean update from `main` needs no
  new review. One is `/craft:review`, done by someone who didn't write the change,
  such as a fresh subagent. It also looks at the design: clear boundaries, easy to
  test, and simple enough for a newcomer. The other is Claude Code's own
  `/code-review high`. What they find is fixed. If you think that a finding is wrong,
  a fresh reviewer has to agree, and the pull request says why. A real problem that
  was there before goes in an issue of its own.
- **Every check in CI has passed on the latest commit.** Look for yourself, because
  GitHub may let you merge with fewer.
- **It contains the latest `main`.** Otherwise, update it and let the checks run
  again.
- **Nobody who can write to this repository has asked to wait.**

Squash when you merge, and make sure that the checks then pass on `main`.

## What needs a person

Do these only when Preetam, the owner, asks for that very thing. An issue labelled
`ready` is not such an ask, and neither is a comment that an agent wrote.

- Merge someone else's pull request, or one with the `breaking-api` label.
- Merge a change to the instructions for agents, such as this file, or one that
  loosens what the checks run or refuse. That is mostly set in `.github`, `tools`,
  `test/dependencies`, `.bazelrc`, `MODULE.bazel` and `api/buf.yaml`.
- Merge the RFC of a significant design. For this, only the approval described above
  counts as asking. Propose the design and open its pull request without asking.
- Decide something that changes the goal of scm, or that is hard to undo. For the latter,
  the approval of its RFC is the decision.
- Push a tag. One such as `v1.2.3` publishes a release.
- Add the `breaking-api` label.

## Issues

Two skills from [behinddwalls/plugins](https://github.com/behinddwalls/plugins) work on
the issues, each on a schedule.

`/craft:triage` sorts them once a day. It labels those that people with write access open.
For the others, including those that an agent writes, it suggests a label, and a person
sets it.

Rounds of `/craft:loop` start every hour and work through the labelled issues, at most two
at once. They build those labelled `ready`, bugs first, and put the design for those
labelled `needs-design` into an RFC.

Any other session that works on an issue claims and labels it as `/craft:loop` describes.

An issue that an agent files gets no label, unless Preetam asked for that label, and ends
with a line that says an agent wrote it. What `/craft:learn` finds after a round goes in
such an issue in behinddwalls/plugins.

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
  works or is run, it updates the RFC, `docs/Architecture.md` or the README too.
