# scm as a library

What another program can import, what each package owns, and what the program
around it brings.

scm is meant to be imported. You bring the stores, the access rules, the logs and
the metrics, and run the result in a server of your own. The model is
[uber/submitqueue](https://github.com/uber/submitqueue/blob/main/AGENTS.md), whose
rule is: "The library owns behavior; the host owns integration."

## Packages

Each thing that can be swapped is a small Go contract in its own folder, with
implementations in subfolders. Only the program that wires it all together knows
which one is in use.

```
repo/                 version control: changesets, landing, history, import, recovery
handler/              the API, as an http.Handler
  handlertest/        runs it on temporary stores
extension/
  blobstore/
    blobstore.go      interface, Config, Factory interface, errors
    disk/  s3/        implementations, each exposing New(...)
    blobstoretest/    contract tests every implementation must pass
  refstore/
    refstore.go
    sqlite/  postgres/  refstoretest/
  auth/
    auth.go
    static/           a fixed list of access tokens
object/               blobs, trees and changesets, and their IDs
api/                  the definition of the API
example/scm-server/   one way to wire it all into a server
cmd/scm/, client/     the command line client
```

```mermaid
flowchart TD
    subgraph host["Host: your program, or example/scm-server"]
        main["Settings, listener, TLS, health checks,<br>log handler, telemetry exporters, choice of stores and auth"]
    end
    subgraph library["Library"]
        handler["handler: who may do what, and the API's messages and errors"]
        repo["repo: changesets, landing, history, import, recovery"]
        contracts["extension: contracts"]
    end
    client["scm client, CI jobs, agents"] -- HTTP --> main
    main --> handler --> repo --> contracts
    main -. "calls directly, such as to recover a ref" .-> repo
    main -- picks --> stores["Stores and auth: ours or yours"]
    stores -. implement .-> contracts
```

A host builds `repo` first and then `handler`, as
[the README](../../README.md#building-a-server-with-it) shows. `repo` requires a factory
for each of the two stores, and sets the largest file to 2 GiB unless told otherwise.
`handler` asks it for that limit when a client wants to know, so there is one value and
not two.

## Who owns what

| Part                 | Owns                                                                                                                       | Leaves to its caller                                    |
| -------------------- | -------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------- |
| `repo`               | Everything that keeps data right, the limit on file sizes, and the measurements of store calls and lands                    | Who is calling and what they may do                     |
| `handler`            | Asking `auth.Provider` about every call, turning errors into API codes, logging and measuring the calls                    | Listening, HTTP/2, TLS, health checks, stopping         |
| `extension`          | The contracts, their tests, and the stores and the token list that come with scm                                           | Which one serves which repository                       |
| `example/scm-server` | Environment variables, the admin token, picking stores, JSON logs, sending telemetry, health endpoints, shutdown, the image | Nothing. No other package imports it                    |

> Not all built yet ([#86](https://github.com/behinddwalls/scm/issues/86)). Until then,
> `handler` passes on the text of an error to which a store or `auth.Provider` has
> already given an API code.

`repo` returns errors that a caller can tell apart, such as `repo.ErrNotFound`, and
never logs. Its errors may hold addresses and keys from storage. `handler` tells
clients only about errors in their own request, and gives a fixed text for any
other. A host that calls `repo` directly has to do so itself. Errors of `repo` name
its functions, such as `Recover`, and not a command of `scm-server`.

For a health check, the host calls `Ready` of `repo.Service`, which checks that the
stores of a repository answer. The repository need not exist, so any name will do if
all use the same stores. The host sets the time limit, and these calls are not
measured. `repo.Repo` also [recovers refs](recovery.md).

`handlertest` hands out the options of both layers and builds them when a test
starts the server, so that a test can still replace a store.

`//test/dependencies` checks who may know whom.
[AGENTS.md](../../AGENTS.md#what-depends-on-what) has the rules.

## What can be swapped

| Part               | Built in                                                                                          | Possible later                         |
| ------------------ | ------------------------------------------------------------------------------------------------- | -------------------------------------- |
| `blobstore`        | Local disk, S3-compatible                                                                         | Google Cloud Storage, Azure            |
| `refstore`         | SQLite, Postgres                                                                                  | MySQL, DynamoDB, S3 conditional writes |
| `auth`             | A fixed list of access tokens, each with read, write or import access to some or all repositories | Single sign-on, path-level rules       |
| Merging            | Refuse same-file edits. There is no contract yet                                                  | Line merge, then an AI resolver        |
| Derived data       | Ancestry records. There is no contract yet                                                        | Blame, search index                    |
| Logs               | Go's `slog`                                                                                       | Any `slog` handler                     |
| Metrics and traces | OpenTelemetry, or off                                                                             | Any OpenTelemetry exporter             |

## Where this differs from submitqueue

- **Scope.** Submitqueue resolves an implementation per queue. Here it is per
  repository.
- **Contract tests.** Submitqueue keeps its shared suites under
  `test/integration`. Here they sit beside each contract, so outside authors
  find them easily.
- **Telemetry.** Submitqueue uses Zap and Tally. Here it is `slog` and
  OpenTelemetry, which already have their own plug-in points.

## Decisions

**Is version control public, or only the API handler?** Both. A host needs recovery
without HTTP, and may want the rest that way too. A function in `handler` for each
such need would be a second, thinner copy of `repo`. The price is that a change to
`repo` can break someone's build. scm is before version 1, so a release may still do
that.

**Does the code between HTTP and `repo` belong in the example, as submitqueue has
it?** No, this is where we differ. Submitqueue's hosts choose their own transport.
Here, the `scm` client works only with exactly this API. The code also decides which
errors a client may read and checks access on every call. Each host would have to
copy a thousand lines, and a mistake in them leaks data.

**Why is there no `Run` that listens and stops?** A host has its own way to do that.
With health endpoints it is some 60 lines, which the example shows. A host that
wants to serve gRPC clients has to allow HTTP/2, which Go does by itself only with
TLS. The `scm` client doesn't need it.

**Does the library log or export by itself?** No. `handler` writes to the
`*slog.Logger` it is given. `slog` is in Go's standard library, and most logging
libraries can sit behind it. `repo` and `handler` use only OpenTelemetry's API. Its
SDK and exporters are in the example. We define no logger or metrics interface of our
own, because these two already are that.

**Can the host identify the caller itself, in its own middleware?** No. `handler`
reads a bearer token, because that is all the `scm` client sends, and asks the
host's `auth.Provider` whose it is and what they may do. A second way in would be a
second thing to get right.

**Does the list of access tokens stay in the library?** Yes, as
`extension/auth/static`, one implementation of `auth.Provider` beside which you can
put your own. The admin token from the environment is the example's.

**Do we offer ready-made factories, which every host has to write?** No. A factory
decides which store serves which repository, and only the host knows that. The
example has one of about 20 lines to copy.

**Is the server released?** No. The example is built and run from a checkout, by
`make start` and the end-to-end test. Releases have the client.
