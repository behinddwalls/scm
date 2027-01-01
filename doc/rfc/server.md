# Running a server

How our example server is packaged and run.
[Its README](../../example/scm-server/README.md) has the commands, and
[scm as a library](library.md) says what it is built from.

The server ships as one container image that runs in two ways.

| Setup            | What runs                                                    | Use                                               |
| ---------------- | ------------------------------------------------------------ | ------------------------------------------------- |
| Single container | The server, with SQLite and local disk on one mounted volume | Trying it out, small personal use                 |
| Docker Compose   | The server, Postgres and SeaweedFS as the S3 store           | Development, the end-to-end test, a realistic trial |

- **S3 stand-in.** MinIO's open source repository was
  [archived in February 2026](https://lwn.net/Articles/1077739/).
  [SeaweedFS](https://raw.githubusercontent.com/chrislusf/seaweedfs/master/README.md)
  is Apache 2.0 and starts an S3 endpoint from one container.
- **Image.** A static Go binary on a minimal base, running as a non-root user.
  Bazel builds it for amd64 and arm64. It is not published, because the server is
  [an example](library.md#decisions).
- **Settings.** Environment variables, and a mounted file for access tokens.
  [Limits on paths](path-access.md) add a mounted rules file
  ([#66](https://github.com/behinddwalls/scm/issues/66)). Until then, there is no such
  file. Secrets are never baked into the image.
- **Database changes.** Schema migrations run as a separate `migrate` command,
  so several servers never race to apply them. Its README says how
  to update.
- **Scaling.** Servers keep no lasting state, so with Postgres and S3 you can
  run several behind a load balancer. SQLite supports only one.
- **Operations.** Separate health and readiness endpoints, and a shutdown that
  finishes lands in progress.

The command line client stays a native binary, because it writes to your working
directory.
