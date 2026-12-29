# Lay scm out as a library, with the server as an example

Issue: [#84](https://github.com/behinddwalls/scm/issues/84). This replaces the
functions that [RFC 52](52-recover-refs.md) adds to `server`. What that one says
about restoring a database, and about what the commands print, still holds.

## Problem

scm is meant to be imported. You bring the stores, the access rules, the logs and
the metrics, and run the result in a server of your own. The layout says something
else:

- **The core is private.** Landing, history and recovery are in `internal/repo`.
  Another Go module reaches them only through HTTP, and can't recover a ref at all.
- **The importable package is called `server`, and is half a server.** It answers
  the API, but it also listens, shuts down and serves health checks. A program that
  has its own way to do those has to work around it.
- **Our own server looks like the product.** `cmd/scm-server` sits beside the
  client that we release.

The model is [uber/submitqueue](https://github.com/uber/submitqueue/blob/main/AGENTS.md),
whose rule is: "The library owns behavior; the host owns integration."

## Design

```
repo/                 version control. Was internal/repo
handler/              the API, as an http.Handler. Was server
  handlertest/        runs it on temporary stores. Was server/servertest
extension/            the contracts for stores and auth, and what implements them
object/  api/         as today
example/scm-server/   one way to wire it all into a server. Was cmd/scm-server
cmd/scm/, client/     the command line client, as today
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

A host builds the two layers one after the other:

```go
repos, err := repo.NewService(repo.Options{
    Blobs: blobs, Refs: refs,          // your factories
    Tracers: tracers, Meters: meters,  // OpenTelemetry, or nothing
})
api, err := handler.New(handler.Options{
    Repos: repos, Auth: auth,          // your auth.Provider
    Logger: logger,                    // any *slog.Logger
    Version: version,                  // shown to clients
    Tracers: tracers, Meters: meters,
})
mux.Handle("/", api)                   // in a server of your own
```

`NewService` requires both factories, and sets the largest file to 2 GiB unless
told otherwise. `handler` asks the service for that limit when a client wants to
know, so there is one value and not two.

### Who owns what

| Part                 | Owns                                                                                                                       | Leaves to its caller                                    |
| -------------------- | -------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------- |
| `repo`               | Everything that keeps data right, the limit on file sizes, and the measurements of store calls and lands                    | Who is calling and what they may do                     |
| `handler`            | Asking `auth.Provider` about every call, turning errors into API codes, logging and measuring the calls                    | Listening, HTTP/2, TLS, health checks, stopping         |
| `extension`          | The contracts, their tests, and the stores and the token list that come with scm                                           | Which one serves which repository                       |
| `example/scm-server` | Environment variables, the admin token, picking stores, JSON logs, sending telemetry, health endpoints, shutdown, the image | Nothing. No other package imports it                    |

`repo` returns errors that a caller can tell apart, such as `repo.ErrNotFound`, and
never logs. Its errors may hold addresses and keys from storage. `handler` tells
clients only about errors in their own request, and gives a fixed text for any
other. A host that calls `repo` directly has to do so itself. Errors of `repo` name
its functions, such as `Recover`, and not a command of `scm-server`.

The host also gets these from `repo`:

```go
// Ready checks that the stores of a repository answer, for a health check. The
// repository need not exist, so any name will do if all use the same stores. The
// caller sets the time limit. These calls are not measured.
func (s *Service) Ready(ctx context.Context, repoName string) error

// RecoverAll recovers every ref that the database has. If some fail, it still
// recovers the others, and returns an error as well. It can't find refs made after
// the backup. Recover brings those back by name.
//
// Stop every server before the database is restored, and start them after this.
// One that runs through the restore can lose changes that it reports as landed.
func (r *Repo) RecoverAll(ctx context.Context) ([]Recovery, error)

// Recovery is what happened to one ref. If Err is set, From and To mean nothing.
type Recovery struct {
	Ref      string
	From, To int64
	Err      error
}
```

`Recover` exists and stays a method of `Repo`, with the same warning. It now returns
`ErrNotFound` if neither the database nor the log knows the ref, and so does
`RecoverAll` for a repository without refs.

`handlertest` hands out the options of both layers and builds them when a test
starts the server, so that a test can still replace a store.

### What programs have to change

The packages `server` and `server/servertest` go away without an alias. A program
that uses them builds `repo` and `handler` instead, and listens, stops and answers
health checks itself, as the example does.

### What stays the same

- Stored data, the API, and so every client.
- The settings, commands and output of `scm-server`, and the name of its image.
- The names of metrics and spans. The instrumentation scope that OpenTelemetry
  reports beside them is the import path, so it changes with it.

### How the boundaries are checked

`//test/dependencies` fails if

- `repo` or `handler` needs an implementation of a contract,
- `repo` needs `handler` or `api`,
- the `scm` client needs `repo`, `handler`, `extension` or `internal`, or
- the library needs `example`.

The tests of `example/scm-server` run the whole program. It may import only what
any other module can, so nothing under `internal` outside its tests, which the same
check covers.

## Decisions

**Is version control public, or only the API handler?** Both. A host needs recovery
without HTTP, and may want the rest that way too. A function in `handler` for each such need would be a second, thinner copy
of `repo`. The price is that changes to `repo` can now break someone's build. scm is
before version 1, so a release may still do that.

**Does the code between HTTP and `repo` belong in the example, as submitqueue has
it?** No, this is where we differ. Submitqueue's hosts choose their own transport.
Here, the `scm` client works only with exactly this API. The code also decides which
errors a client may read and checks access on every call. Each host would have to
copy a thousand lines, and a mistake in them leaks data.

**Why not keep `server` and its `Run`?** A host has its own way to listen and stop,
and `Run` with its health endpoints is some 60 lines that the example can show. What
is left is an `http.Handler`, so the package is named after that. A host that wants
to serve gRPC clients has to allow HTTP/2, which Go does by itself only with TLS. The
`scm` client doesn't need it.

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
