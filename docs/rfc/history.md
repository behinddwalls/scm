# History

How the server lists changesets, and those that changed one file, without reading all of
them.

Both follow first parents, so a merge that was imported from git counts as one changeset
that brings in everything it merged. What is stored for this is derived from the
changesets, and never changes once written, so servers can cache it freely.

## All changesets

Following parents one object at a time would be slow. The server therefore keeps a small
ancestry record beside each changeset. It lists the 32 nearest ancestors and one much
further back, so listing history needs few reads, and asking whether one changeset
contains another takes a number of steps that grows only with the logarithm of the
distance. The records can be rebuilt from the changesets.

## The changesets of one file

> Not built yet ([#60](https://github.com/behinddwalls/scm/issues/60)). Until then,
> nothing is stored for this, and the server looks for the path in every changeset's
> list of changed paths. One call searches 512 changesets.

`scm log --file` lists the changesets that changed one file. A **path record** says which
paths changed in 512 changesets in a row, so the server reads one record in place of those
512, and then only the changesets that the record names.

### What a path record holds

The changesets on a line of first parents are counted from the first one. Every 512th has
a path record, which covers it and the 511 before it. The key is
`<repo>/derived/paths/1/<changeset ID>`. The content is JSON, compressed like every other
record:

| Field        | What it holds                                                                                                    |
| ------------ | ---------------------------------------------------------------------------------------------------------------- |
| `changesets` | The IDs of the 512, newest first                                                                                 |
| `paths`      | For each path that changed, the first 4 bytes of its SHA-256 hash, and the positions in `changesets` that changed it |
| `large`      | The positions of changesets with more than 1,000 changed paths. Their paths are not in `paths`                    |
| `previous`   | The next 32 changesets further back that a record belongs to, whether or not it has been made, so that the server can read these at once |

The server always reads a changeset that a record names, and looks for the whole path in
it. So two paths with the same hash cost a read, and never give a wrong answer. The same
goes for `large`, which keeps a huge import from making a huge record. No record can be
larger than about 10 MB before it is compressed.

### Finding a file's changesets

For `scm log --file docs/setup.md` on a history of 1,300 changesets:

1. The newest 276 are not in a record yet, because the last full 512 end at changeset
   1,024. The server looks through them one by one.
2. It reads the record of changeset 1,024. That names changeset 700, which the server
   reads and lists.
3. It reads the record of changeset 512, which `previous` named. That names none, and
   there is nothing before it.

One call stops after it has read 512 records or 512 changesets, and says where to
continue. A page can therefore be empty without being the last. A page that ends in the
middle of a record continues there one by one, up to the next record.

### Making a record

The first search that needs a record and finds none makes it. It reads the 512 changesets,
as it would without records, answers from them, and stores the record. A call makes at
most one record, and only if it hasn't read other changesets before. Otherwise it stops
there, and the next call makes it. So no call reads more than about 512 changesets. This
has three effects:

- **Landing does nothing extra** and takes as long as before.
- **Older and newly imported repositories need no migration.** The first search of a
  long history takes about a third longer than one without records, and each part of it is
  slow only once. A search that is stopped keeps the records it has made.
- **Records can be deleted** at any time, and are made again.

Two servers that make the same record at once write the same content. The changesets in
`previous` are looked up at the same time, through the ancestry records.

### When something fails

| What fails                              | What happens                                                                                    |
| --------------------------------------- | ----------------------------------------------------------------------------------------------- |
| A record is missing                     | It is made                                                                                      |
| A record can't be stored                | The search still answers, because it has read the changesets. The metric of store calls has the failure, and a later search tries again |
| A record can't be read as one, doesn't have 512 changesets starting with the one in its key, or names a position outside them | `ErrDamaged`, which names the key. Deleting that object repairs it, because it is made again. A server caches a record only after these checks |
| The store is slow or down               | The call fails, and can be repeated                                                             |

### How fast it is

Measured with a prototype on 100,300 changesets, with 30 ms added to each blob store call.
The changed paths are those of the Kubernetes repository's main line, 10 per changeset,
repeated once its 60,334 changesets ran out. The file changed once.

|                                         | Time               |
| --------------------------------------- | ------------------ |
| Without records                         | 3 minutes 20 seconds |
| The first search, which makes the records | 4 minutes 30 seconds |
| With records, nothing cached            | 1.6 seconds        |
| With records, again on the same server  | 0.2 seconds        |
| Making one record                       | 1.4 seconds, of which 1.0 is reading the changesets |

The first two times are worked out from 7,680 changesets and from 10 records. The 195
records take 8 MB, where the changesets take 64 MB. Both ways found the same changesets,
for this file and for one that changed 2,898 times.

## Decisions

**What is stored for each range?** The paths themselves, as short hashes. A Bloom filter
would only say whether a path changed somewhere in the range. The server would then have
to read all of the range, where a record names the changesets. Records are small enough as
they are.

**When is a record written?** On the first read. Writing it on landing would make every
512th land read 512 changesets while others wait for the branch, and older repositories
would need a separate step. The price is that someone with read access causes a write. It
is one record for 512 changesets, with nothing in it that the reader chose.

**Why 512 changesets?** That is what one call can read in about a second, so making a
record fits in one call. With more, there are fewer records to read, but more newest
changesets to look through one by one.

**One record for each changeset, like the ancestry records?** No. Each would have to
repeat what the one before it says, and landing would have to write it.

**Is a damaged record ignored?** No. The server could read the changesets instead and be
right, but every search would be slow without anyone knowing why.

**Do records cover folders?** No, because no command lists the history of a folder. If one
does, a new version of the record can hold the folders too, under a key with the next
number.
