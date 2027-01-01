# scm as a library

What another program can import, what each package owns, and what the program
around it brings.

scm is meant to be imported. You write the server, with its protocol, its sign-in and
its logs, and call scm's controllers from there. The model is
[uber/submitqueue](https://github.com/uber/submitqueue/blob/main/AGENTS.md), whose
rule is: "The library owns behavior; the host owns integration."

> [Search](search.md) is not built yet
> ([#61](https://github.com/behinddwalls/scm/issues/61)). Until then, the library only has
> ancestry records as derived data, and no search.
>
> [Limits on paths](path-access.md) are not built yet
> ([#66](https://github.com/behinddwalls/scm/issues/66)). Until then, whoever may write to a
> repository may change every path in it.

## The parts

[AGENTS.md](../../AGENTS.md#where-things-go) has the whole folder tree. The library is
`server`, and what an importer uses of it is `controller`, `entity` and `extension`. Each
thing that can be swapped is a small Go contract in its own folder in `extension`, with
implementations in subfolders. Only the program that wires it all together knows which
one is in use.

```mermaid
flowchart TD
    client["cli: the scm client. Also CI jobs, agents"] -- "HTTP, as api defines it" --> handler
    subgraph host["Host: your program, or example/scm-server"]
        main["main: settings, listener, health checks,<br>log handler, telemetry exporters, choice of stores"]
        handler["handler: the API's messages and errors, logs"]
        auth["auth: who is calling, and what they may do"]
    end
    subgraph library["Library: server"]
        controller["controller: blobs, changesets, files, refs, import, recovery"]
        core["core: stores, objects, refs and their log"]
        contracts["extension: contracts"]
    end
    main -- builds --> handler
    handler -- "1. asks" --> auth
    handler -- "2. calls" --> controller --> core --> contracts
    main -. "calls directly, such as to recover a ref" .-> controller
    main -- picks --> stores["Stores: ours or yours"]
    stores -. implement .-> contracts
```

## Calling the controllers

There is one controller for each service of the API that works on a repository, and one
for recovery, which the API doesn't offer. A host builds them all at once:

```go
c, err := controller.New(controller.Options{
	Blobs: blobs, // your blobstore.Factory and refstore.Factory, which return
	Refs:  refs,  // the stores of a repository
	Tracers: tracers, Meters: meters, // OpenTelemetry's, or leave them out
})

result, err := c.Refs.Land(ctx, entity.LandRequest{
	Repo:      "project",
	By:        entity.Person{Name: "Ada", Email: "ada@example.com"},
	Ref:       "main",
	Changeset: id,
	RequestID: "7f3a", // the same one if you try again
})
```

`c.Blobs`, `c.Changesets`, `c.Files`, `c.Refs`, `c.Imports` and `c.Recovery` are the
controllers. Each operation of the API is one method. It takes a repository's name and
Go values, and returns types of `entity` and `platform/base/object`. It knows nothing of
HTTP, the API's messages or access tokens. `Options` also sets the largest file, which is
2 GiB by default. `c.MaxBlobSize()` returns it for a client that asks, so there is one
value and not two.

**The controllers don't check access.** Whoever can call them can do everything in every
repository. The host finds out who is calling, and decides whether they may do it, before
it calls a controller. A host can also [keep some paths for a few people](path-access.md),
and then passes that decision into the call:

| Access | Operations                                                                               |
| ------ | ---------------------------------------------------------------------------------------- |
| Read   | Download blobs, get and list changesets, list directories, read and search files, get and list refs |
| Write  | Also find missing blobs, upload blobs, create changesets, create refs, land              |
| Import | Also everything of `c.Imports`, which records any author and date that it is given       |
| Host   | Everything of `c.Recovery`. No client should reach it                                    |

An operation that records who did it takes an `entity.Person`, and writes down whatever
it is given. `c.Imports.Commits` takes none, because the changesets keep the authors that
git has. Who imported them is in the log of the ref that `c.Imports.Finish` moves.

When someone lands a change through the example server:

1. `handler` reads the access token from the request, and `auth` says that it belongs to
   Ada. Without a known token, the request ends here.
2. `handler` asks `auth` whether Ada may write in `project`. If not, it ends here.
3. If a rule of `project` limits Ada, `handler` fills in `Allow`. It calls
   `c.Refs.Land` with Ada's name and email address.
4. `Land` rebases if the ref has moved, and may return a conflict without moving
   the ref. A clean rebase goes on. If `Allow` is set, `Land` asks it about each
   path that landing would change. It moves the ref only if nothing refused.
   A conflict or a refusal leaves the ref where it was. `handler` turns the
   result into the API's message, and logs and measures the call.

The first `scm land` of a new repository calls `CreateRef` for the checkout's ref,
not `Land`. For a caller whom a rule limits, the host sets `OnlyFromMain`. A missing
ref may be created only at a changeset that is on `main`, and not at all if there is
no `main` yet. If that ref already points at the changeset, `CreateRef` succeeds. If
it points at another changeset, `CreateRef` says the ref exists, and `scm land` then
lands, where `Allow` checks the paths.

Limits that protect the server's memory are the controllers' own, such as how many IDs
one call may name. The size of a message belongs to the host. So methods that return
much, such as directories and file contents, hand over one piece after another, and the
host stops when its message is full. Content is only known to be undamaged once it has
been read to its end, so a host tells its client that a file is complete after that and
not before.

## Who owns what

| Part                 | Owns                                                                                                                                                            | Leaves to its caller                                           |
| -------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------- | -------------------------------------------------------------- |
| `server/controller`  | One operation from start to end: checking what is asked for, limits, the order of the steps, and the count of attempts to land                                  | Who is calling and what they may do, any protocol, and logging |
| `server/core`        | What several controllers need to keep data right, and the measurements of store calls                                                                           | Which operation it is for                                      |
| `server/extension`   | The contracts, their tests, and the stores that come with scm                                                                                                   | Which one serves which repository                              |
| `api`                | The definition of the API that the `scm` client speaks                                                                                                          | Serving it                                                     |
| `example/scm-server` | The API over HTTP, tokens and permissions, logging and measuring calls, settings, the choice of stores, telemetry exporters, health checks, shutdown, the image | Nothing                                                        |

## Errors and health

The controllers return errors that a caller can tell apart, such as
`entity.ErrNotFound`, and never log. An error can hold addresses and keys from storage,
unless `entity.IsRequestError` says that it is about the request itself. The controllers
write the text of those themselves and never include what a store said, so it is fit for
a client. For any other error, a host gives a fixed text and logs the error. Errors name
functions, such as `Recover`, and not a command of `scm-server`.

| What fails                                              | What the controller returns                                          | What the example server tells the client                          |
| ------------------------------------------------------- | -------------------------------------------------------------------- | ----------------------------------------------------------------- |
| The request can't work as it stands                     | An error for which `IsRequestError` is true                          | The error's text                                                  |
| The content that the host passes in stops with an error | The host's own error, so that the host can recognize it              | What went wrong with the upload, such as a message over the limit |
| The call was canceled or ran out of time                | An error, while the call's context says which                        | That it was canceled or took too long                             |
| The host's `Allow` refuses a path                       | The host's own error                                                 | That the caller may not change this path, and the rule, and names `scm land <changeset ID>` and `scm uncommit` |
| A ref may only be made from `main`, and isn't           | `ErrNotFromMain`                                                     | That the caller may only make refs from `main`                    |
| Others kept moving the ref first                        | `ErrContention`                                                      | To try again                                                      |
| A store is slow or down                                 | The store's error. Repeating a land with the same request ID is safe | That it can't be done now                                         |
| A newer server wrote to the repository                  | `ErrUnknownFormat`. The host has to be updated                       | That the server is too old for this repository                    |
| The database lacks moves that the log has               | `ErrBehind`. Someone has to [recover the refs](recovery.md)          | That the database needs recovery                                  |
| Stored data is missing or wrong                         | `ErrDamaged`. Someone has to look at the storage                     | That the server has damaged data                                  |
| The host can't find out what a caller may do            | Nothing, because it isn't called                                     | That it can't be done now                                         |

Before it calls a controller, the example server also refuses a caller without a known
token or without the right to do something. It logs the error in every one of these cases.
An API code that a store or `auth` has put on its error changes nothing about this.

For a health check, the host calls `c.Ready`, which checks that the stores of a
repository answer. The repository need not exist, so any name will do if all use the same
stores. The host sets the time limit, and these calls are not measured.

## What can be swapped

| Part               | Built in                                         | Possible later                         |
| ------------------ | ------------------------------------------------ | -------------------------------------- |
| `blobstore`        | Local disk, S3-compatible                        | Google Cloud Storage, Azure            |
| `refstore`         | SQLite, Postgres                                 | MySQL, DynamoDB, S3 conditional writes |
| Merging            | Refuse same-file edits. There is no contract yet | Line merge, then an AI resolver        |
| Derived data       | Ancestry records, and text for [searching](search.md). There is no contract yet | Blame |
| Metrics and traces | OpenTelemetry, or off                            | Any OpenTelemetry exporter             |

Signing in, permissions, logs and the protocol have no contract, because the library
doesn't use them. The example has one version of each to copy or replace. Its access
tokens come from a fixed list, each with read, write or import access to some or all
repositories.

## What a host has to get right

The library can't check these, so whoever copies the example should keep its tests for
them.

- **Every call checks access.** In the example, a test goes through all that `scm.proto`
  defines. Without a token, every call must be refused as unauthenticated. With a token
  for one level of access less than it needs, every call that names a repository must be
  refused as forbidden, before anything else in it is looked at. Only `GetInfo` names
  none.
- **A host that limits paths does so in three places.** For callers whom a rule limits, it
  sets `Allow` for every land and `OnlyFromMain` for every new ref, and refuses all of
  `c.Imports`. If it forgets one, that way is open. See [Access to paths](path-access.md).
- **Only the text of request errors reaches a client.** For any other error, a client gets
  a fixed text. The host also tells the client when `ErrNotFromMain` says a ref may only
  be made from `main`. The only other exceptions are the host's own errors that a
  controller hands back: a refusal from `Allow`, and an upload that stopped. In the
  example, a test uses stores that fail with an address in their error, and with an API
  code on it.
- **A copy uses its own `auth`, `handler` and `handlertest`.** They are packages of their
  own, so copied files still import ours until those lines are changed. The example's
  README gives the command that changes them. Otherwise, edits to the copied access checks
  would have no effect, and its tests would check ours.
- **The `scm` client needs the API as `api` defines it**, over HTTP/1 or HTTP/2, with an
  access token in the `Authorization` header. CI refuses a change to the API that breaks
  clients. A call that is new in the API breaks the build of a copied `handler`, which
  shows its owner what to add.

## Where this differs from submitqueue

- **Scope.** Submitqueue resolves an implementation per queue. Here it is per
  repository.
- **Controllers.** Submitqueue has one for each operation or small group, and its hosts
  build each by itself, because they need different things. Ours all need the same two
  stores, one cache and one set of locks. So there is one for each service of the API,
  and `controller.New` builds them together. Large operations, such as landing, have a
  file of their own.
- **Errors.** Submitqueue declares them where they arise. Ours are in `entity`, because
  `core` returns the same ones as the controllers, and hosts don't import `core`.
- **Folders.** Submitqueue's hosts are in `service` and ours is in `example`, because we
  ship no service. Our API is in `api/scm/v1`, which has the version that its folders lack.
- **Contract tests.** Submitqueue keeps its shared suites under
  `test/integration`. Here they sit beside each contract, so outside authors
  find them easily. The tests that run them on a real Postgres or S3 server are in
  `test/integration`, as in submitqueue.
- **Telemetry.** Submitqueue uses Zap and Tally, also in its controllers. Here it is
  OpenTelemetry, which already has its own plug-in points, and only the host logs.

## Decisions

**Is the API's handler part of the library?** No. A host chooses its own protocol, and
the library should have nothing to do with servers. The price is that a host that wants
to work with the `scm` client copies the example's handler, about a thousand lines, and
keeps it up to date. A handler in the library would save that, but ties every host to
Connect, to one way of signing in and to our idea of a log line.

**Does the library check access?** No. Who may do what depends on how a company signs
people in, which only the host knows. The library could ask a contract about each call,
so that no host can forget to. But then it would have to know callers and levels of
access, and each host would have to fit its rules into them. The price is that a mistake
in a host can open a repository to everyone, which is why the example tests every call.

**Are the controllers a thin layer, or do they hold the logic?** They hold it, as in
submitqueue. How a land goes is in the controller that lands. Only what several of them
need, such as reading trees or moving a ref with its log entry, is in `server/core`. A
thin layer over the logic would repeat every operation and add nothing.

**Can an importer use `server/core`?** Go allows it, but nothing promises that it stays
the same. Whatever a host turns out to need becomes a method of a controller.

**Why don't the controllers log?** An error should be logged once, and the host knows
more about the call, such as who made it. The error it gets has the whole reason.

**Does the library export telemetry by itself?** No. The library uses only
OpenTelemetry's API and measures what a host can't see, which are store calls and lands.
The names of its metrics, `scm.store.call.duration` and `scm.land.attempts`, stay.
OpenTelemetry's SDK and exporters are in the example, and so is measuring the API's
calls. We define no logger or metrics interface of our own.

**Can someone import the example's handler instead of copying it?** Go doesn't prevent
it, and our integration tests do so. But it is an example, and changes without notice.

**Do we offer ready-made factories, which every host has to write?** No. A factory
decides which store serves which repository, and only the host knows that. The
example has one of about 20 lines to copy.

**Is the server released?** No. The example is built and run from a checkout, by
`make start` and the end-to-end test. Releases have the client.
