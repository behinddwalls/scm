# Stores

The contracts for storing files and refs, what comes with scm, and how to add a
store of your own.

## The two storage contracts

- [`refstore.Store`](../../server/extension/refstore/refstore.go) reads a ref by name,
  creates one, lists them by prefix, and updates one only if its stored version
  is the expected one. That conditional update is what decides who lands.
- [`blobstore.Store`](../../server/extension/blobstore/blobstore.go) stores, reads and
  describes a blob by key. Whatever is written under one key always means the
  same thing, so no conditional write is needed. If the reader passed to `Put`
  fails, nothing may become visible, because the server checks a file while it
  streams through.

Each comes with a `Factory`, which returns the store for one repository.

Both contracts require that a read after a successful write sees that write.
Listing blobs is not part of the contract. Recovering a ref whose name you know
doesn't need it, because the keys of its log are numbered. Finding refs that the
database lost altogether would need it, and so would deleting unused objects.
That can be a separate optional interface.

## Rules for every contract

- **Design for the whole range of technologies.** A contract may not assume
  transactions across records, lookups by several keys at once, or secondary
  indexes. If DynamoDB or an in-memory map would struggle to satisfy it, the
  contract is too demanding.
- **The caller owns version numbers.** The store only performs the conditional
  write.
- **Implementations don't choose themselves.** They expose `New(...)` and
  nothing global. There is no registry and nothing registers itself on import.
- **Pass IDs, not loaded data.** An implementation reads what it needs through a
  store given to it at construction.

## Adding your own

1. Write a package in your own repository that implements `blobstore.Store` or
   `refstore.Store`.
2. Run the contract tests against it. The `refstore` suite includes many clients
   updating one ref at once.
3. Pass it to the library in
   [a server of your own](../../README.md#building-a-server-with-it).

Nothing has to be merged into this project. The cost is that adding a store means
building your own server binary. An implementation that forwards calls to a
separate process over gRPC could remove that later, without changing any contract.

## Database choice

Postgres is the database for servers, and SQLite covers a single machine. The
job is small enough that almost any database can do it, so others can be added
without changing the design.

The whole requirement is reading a row by key, creating one, listing by key
prefix, and one conditional update:

```sql
UPDATE refs
SET version = :new_version, changeset = :new_changeset, entry = :new_entry
WHERE repo = :repo AND name = :name AND version = :old_version;
-- 1 row changed: this land won. 0 rows: someone else moved the ref, so retry.
```

| Database     | Does the job?                                                                                                                           | For                                                          | Against                                                                                                      | Status                             |
| ------------ | --------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------ | ------------------------------------------------------------------------------------------------------------ | ---------------------------------- |
| Postgres     | Yes. A waiting update [checks the condition again](https://www.postgresql.org/docs/16/transaction-iso.html) after the other one commits | Widely run, permissive licence, offered by every large cloud | One primary takes all writes                                                                                 | Built in, for servers              |
| MySQL        | Yes. An update [reports how many rows changed](https://dev.mysql.com/doc/refman/8.4/en/update.html)                                     | Just as good for this job, and the choice of [submitqueue](https://github.com/uber/submitqueue)      | One primary takes all writes                                                                                 | Add when someone wants it          |
| SQLite       | Yes, with one server                                                                                                                    | Nothing to install, ideal for tests and trials               | One writer at a time, one machine                                                                            | Built in, for a single machine     |
| CockroachDB  | Yes                                                                                                                                     | Spreads writes over many machines, closest to Spanner        | [Free only under $10M revenue, with telemetry required](https://cockroachlabs.com/enterprise-license-update) | Later, if one primary is too small |
| DynamoDB     | Yes, with conditional writes                                                                                                            | Nothing to operate                                           | AWS only                                                                                                     | Later, for AWS users               |
| FoundationDB | Yes                                                                                                                                     | Strong transactions at large scale                           | More to operate than this job needs                                                                          | Not planned                        |
| S3 alone     | Yes, using [`If-Match`](https://docs.aws.amazon.com/AmazonS3/latest/userguide/conditional-writes.html)                                  | No database at all                                           | Slower moves, and not every S3-compatible store supports it                                                  | Worth trying later                 |

The contract avoids transactions, secondary indexes and notifications on
purpose. That is what keeps every row in this table possible.
