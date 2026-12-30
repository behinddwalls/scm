# Data model

What the server stores, and where.

## Objects

Everything except a ref is immutable and named by the SHA-256 hash of its
content. Any server can cache these objects without coordinating.

| Object    | What it holds                                                                           | Stored in  |
| --------- | --------------------------------------------------------------------------------------- | ---------- |
| Blob      | One file's contents, compressed with zstd                                               | Blob store |
| Tree      | One directory: sorted names, each with a mode and the ID of a blob or another tree      | Blob store |
| Changeset | One log entry: parents, root tree, changed paths, author, committer, message, labels    | Blob store |
| Ref       | A branch name, the changeset it points to, and a version number                         | Database   |

- **Changed paths and a root tree.** A changeset lists the files changed against
  its first parent, as Scion's does. It also names the full root tree, so a
  checkout never has to replay history.
- **Cheap trees.** A commit rewrites only the directories above the changed
  files. Every other directory keeps its ID.
- **IDs.** The hash covers a short prefix naming the kind of object, then the
  uncompressed content, so compression can change later. Each ID carries an
  algorithm tag, so the hash can change too.
- **Encoding.** Trees and changesets use a small canonical binary format with
  fixed test vectors. Protobuf is used for the API but not for hashing, because
  its output is not guaranteed to be identical across versions.
- **File modes.** Regular, executable and symlink. Files over a limit, 2 GiB by
  default, are refused. A file is one object, however large it is
  ([#50](https://github.com/behinddwalls/scm/issues/50)).

## Where objects are kept

```
<repo>/blob/<first 2 hex>/<ID>
<repo>/tree/<first 2 hex>/<ID>
<repo>/changeset/<first 2 hex>/<ID>
<repo>/reflog/<hash of ref name>/<version>        one entry per move
<repo>/land/<hash of ref name>/<request ID>       result of a landed request
<repo>/copy/<hash of ref name>/<changeset ID>     what a rebased changeset landed as
<repo>/gitcommit/<first 2 hex>/<git commit>       what a git commit was imported as
<repo>/derived/ancestry/1/<changeset ID>          speeds up reading history
<repo>/derived/paths/1/<changeset ID>             which paths 512 changesets changed
<repo>/derived/text/1/<tree ID>                   the text of a directory, for searching
<repo>/derived/text/1/<tree ID>.<number>          the same, for a directory with many files
```

> `derived/paths` ([#60](https://github.com/behinddwalls/scm/issues/60)) and
> `derived/text` ([#61](https://github.com/behinddwalls/scm/issues/61)) are not built yet.

What is under `derived` repeats what other objects say. [History](history.md) and
[Search](search.md) describe it.

Blobs are stored per repository, so knowing a hash never exposes a file from a
repository you can't read.

Nothing is deleted. Unused objects stay until garbage collection is designed
([#49](https://github.com/behinddwalls/scm/issues/49)), because deleting safely
during uploads needs its own care.
