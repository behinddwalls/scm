# An example server

`scm-server` is one way to wire scm into a server. It speaks the API that the `scm`
client uses.

| File                   | What it does                                                            |
| ---------------------- | ----------------------------------------------------------------------- |
| `main.go`              | The commands, the access tokens, and how the parts are put together     |
| `config.go`            | Reads the settings from environment variables                           |
| `stores.go`            | Picks and opens the stores. Return your own here                        |
| `serve.go`             | Listens, answers health checks, and stops without cutting off a land    |
| `telemetry.go`         | Sends OpenTelemetry's traces and metrics to a collector                 |
| `handler/`             | The API over HTTP: checks access, calls scm's controllers and logs      |
| `handler/handlertest/` | Runs the handler on temporary stores, for tests                         |
| `auth/`                | Who a token belongs to, and what they may do. Ask your own service here |
| `compose.yaml`         | Runs it with Postgres and an S3 server. `make start` uses this          |

## Making your own

Copy this folder into your repository, without `BUILD.bazel` if you don't use Bazel.
The copied files still import scm's own `auth`, `handler` and `handlertest`. Make them
import yours, or your changes to those have no effect. In your copy, run this with its
import path at the end:

```sh
grep -rl --include='*.go' behinddwalls/scm/example/scm-server . |
  xargs perl -pi -e 's{github.com/behinddwalls/scm/example/scm-server}{example.com/you/server}'
```

Keep the tests, above all `handler/access_test.go`. The controllers check no access, so
only the handler does, and that test goes through every call of the API.

## Running it

In a checkout of scm:

```sh
./tools/bazel run --stamp //example/scm-server:load   # builds the image for Docker

export SCM_ADMIN_TOKEN=$(openssl rand -hex 32)
docker run -d --name scm-server -p 127.0.0.1:8080:8080 -v scm-data:/data \
  -e SCM_ADMIN_TOKEN -e SCM_ADMIN_NAME='Your Name' -e SCM_ADMIN_EMAIL=you@example.com \
  scm-server
```

Keep the token, because clients log in with it. This server stores everything
in the `scm-data` volume, using SQLite and plain files. It runs as user 65532,
so if you mount a folder in place of the volume, that user must be able to write
to it.

`GET /readyz` answers 200 while the server and its stores work. Inside the
container, `scm-server healthcheck` asks the same. The image itself doesn't name
a health check, because its format, OCI, has no place for one.
[compose.yaml](compose.yaml) shows how to set it.

To update a server that uses Postgres, stop every server, run
`scm-server migrate` with the new version, and start them again. `make start`
does that for the one it runs. SQLite needs no such step.

`docker run --rm scm-server help` lists all settings. To run without Docker, use
`./tools/bazel run //example/scm-server` and set `SCM_DATA_DIR` to a folder of yours.

The server speaks plain HTTP, so put a proxy with TLS in front of it before you
let it listen on a network.

The admin token may do everything. To give others their own, point
`SCM_TOKENS_FILE` at a file like this one, and restart the server when it
changes:

```json
[
  {
    "sha256": "<hash of the token>",
    "name": "Ada",
    "email": "ada@example.com",
    "access": "write",
    "repos": ["*"]
  }
]
```

`printf %s "$TOKEN" | sha256sum` prints the hash. `access` is `read`, `write` or
`import`, and each includes the ones before it.

To send traces and metrics to an OpenTelemetry collector, set
`OTEL_EXPORTER_OTLP_ENDPOINT`. Every API call and every storage call is timed,
and `scm.land.attempts` counts lands by their result.

## Backups

Back up the blob store and the database. The blob store must never be older than
the database, so copy the database first.

If you restore the database alone, it lacks the newest moves of each ref, and
the server refuses to land until they are back. The log in the blob store still
has them:

1. Stop every server that uses the database.
2. Restore the database. With Postgres, run `scm-server migrate` next, because
   the backup may come from an older version.
3. For every repository, run `scm-server recover <repo>` with the server's
   settings. It brings back every ref that the backup has, and says if one failed.
   If the database has a damaged row, it can't list the refs, and stops before it
   changes any. Then recover them one by one, as in step 4.
   For the server that `make start` runs, that is:

   ```sh
   ./tools/bazel run //tools:compose -- --file "$PWD/example/scm-server/compose.yaml" \
     --project-directory "$PWD" run --rm scm-server recover <repo>
   ```

4. The backup lacks the refs that were made after it. For each that you know of, run
   `scm-server recover <repo> <ref>`. Importing makes refs too, which start with
   `git/`.
5. Start the servers again.

If a standby can take over from the database, replicate to it synchronously.
Otherwise a move that it lacks may not be in the log yet, and goes unnoticed.
