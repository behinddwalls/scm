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
512, and then only the changesets that the record names. Checking that record also reads
ancestry records, as below.

### What a path record holds

The changesets on a line of first parents are counted from the first one. Every 512th has
a path record, which covers it and the 511 before it. A changeset's ancestry record stores
its depth, the number of ancestors, so the count is that depth plus one. A record belongs
to a changeset when that count is a multiple of 512. Counting back from the tip would put
the records on different changesets each time the history grows. The path record is still
checked against the parent chain, so a depth that does not match that chain does not by
itself make a search skip a change. If the ancestry record cannot be read, that is
`ErrDamaged`, and the error names that ancestry record. The key is
`<repo>/derived/paths/1/<changeset ID>`. The content is JSON, compressed like every other
record:

| Field        | What it holds                                                                                                    |
| ------------ | ---------------------------------------------------------------------------------------------------------------- |
| `changesets` | The IDs of the 512, newest first                                                                                 |
| `paths`      | For each path that changed, the first 4 bytes of the SHA-256 of the path as the changeset stores it, and the positions in `changesets` that changed it |
| `large`      | The positions of changesets with more than 1,000 changed paths. Their paths are not in `paths`                    |
| `previous`   | The next 32 changesets further back that a record belongs to, whether or not it has been made, so that the server can read these at once |

The JSON uses those field names. `paths` is an object. A changeset ID is written as text,
as in other records. A path hash is 8 lower-case hex digits, and no key is repeated. A
position is counted from 0 in `changesets`. Positions in each `paths` value, and in
`large`, are sorted and name each position once. Path keys are written in sorted order, so
two servers that make the same record write the same content.

The server always reads a changeset that a record names, and looks for the whole path in
it. So two paths with the same hash cost a read, and never give a wrong answer. The same
goes for `large`, which keeps a huge import from making a huge record. No record can be
larger than about 10 MB before it is compressed.

Before a server uses a record, it checks it. The stored bytes are unpacked as for every
other record. If that fails, the record is `ErrDamaged`, and the error names it. The
record is also `ErrDamaged` unless all of this holds:

- It is JSON with `changesets`, `paths`, `large` and `previous`. A missing field, or a
  field that is null, is damaged. `paths` and `large` may be empty. `paths` is an object
  whose keys are each 8 lower-case hex digits, with no key repeated. The check looks at
  the JSON text for a repeated key, because decoding into an object keeps one of the
  lists. Each value is a non-empty list of positions.
- `changesets` is the changeset in the key, followed by its 511 first parents, newest
  first. Each ID is the text other records use. The ancestry records say what those
  parents are, as listing history already trusts those records. If an ancestry record
  is itself damaged, that is `ErrDamaged` too, and the error names that ancestry record.
- Every position in `paths` and `large` is inside those 512. Each list names a position
  only once, in ascending order. No position is in both `paths` and `large`.
- `previous` is the ancestors 512, 1,024 and so on further back, as many as exist, up to
  32. It is empty only when no earlier record belongs on this line.

A record that fails these checks can name the wrong changesets, or skip the rest of the
history. Those checks do not read the 512 changesets, so they cannot tell whether `paths`
names every change. The search trusts a record that passes them for which changesets to
skip. If a well-formed record left a change out, file history would leave that changeset
out. Checking every path against the changesets would read those 512 again, which is what
the record is there to avoid. When this is built, a test compares random histories with and
without records, as [#60](https://github.com/behinddwalls/scm/issues/60) asks.

The server caches a path record only after it passes these checks. It does not read a path
record through `Load`, which caches the unpacked bytes before anything checks them. A
record that fails the checks is therefore not cached. The blob store has no call that
deletes a key, and writing a key that is already stored may keep the bytes that are there.
The server cannot remove a damaged path record, and it cannot replace one by writing it
again. Someone removes that object from the store itself. The next search then finds no
record and makes it again. A well-formed wrong record may already be cached. The cache
has no time limit, and it drops an entry only when the cache is full or the server
restarts, so removing that record repairs a server once its cached copy is gone. If a bug
in the server wrote wrong records, the fixed version uses the next number in the key, so
that it does not read them.

### Finding a file's changesets

For `scm log --file docs/setup.md` on a history of 1,300 changesets:

1. The newest 276 are not in a record yet, because the last full 512 end at changeset
   1,024. The server looks through them one by one.
2. It reads the record of changeset 1,024. That names changeset 700, which the server
   reads and lists. The search also reads every changeset whose position is in `large`,
   and looks for the whole path in it.
3. It reads the record of changeset 512, which `previous` named. That names none, and
   there is nothing before it.

A page can start at any changeset, including one that a record covers but that is not the
record's key. From a changeset that is not a record's key, the search looks through
changesets one by one until it reaches the next older record, or the end of the history.
It does not use the newer record that covers that changeset.

One call stops when it has listed as many changesets as the page asks for, or after it has
read 512 records or 512 changesets, and says where to continue. Making a missing record
still finishes those 512 changesets, even if the page is already full, and then stores the
record. If the page is already full, the next page continues at the changeset after the
last one listed, not after those 512. That limit does not count the ancestry records that
checking a path record reads. Checking `changesets` reads about 16 ancestry records,
because each lists 32 parents. The
same reads also reach the first entry of `previous`. Each later entry of `previous` is
looked up through ancestry records as well, and that takes further reads. A page can
therefore be empty without being the last. A page that ends in the middle of a record
continues there one by one, up to the next record.

### Making a record

A search that needs a record and finds none makes it only if that call has not yet read
other changesets. It reads the 512 changesets, as it would without records, answers from
them, and stores the record, even if the page is already full. A call makes at most one
record. If it has already read other changesets, it stops there, and the next call makes
the record. So no call reads more than about 512 changesets. In the example above, if the
record of changeset 1,024 is missing after the newest 276 have been read, this call stops,
and the next call makes that record. This has four effects:

- **Landing does nothing extra** and takes as long as before.
- **Older and newly imported repositories need no migration.** The first search of a
  long history takes about a third longer than one without records. That time was scaled,
  as the speed section says. Each part of the search is slow only once. A search that is
  stopped keeps the records it has made.
- **Older servers ignore these records.** A newer server can read a repository that an
  older one wrote, because a missing record is made on a later search. Rolling back is
  safe for the same reason.
- **Records can be removed** from the store at any time. The next search makes a removed
  record again only after no server still holds it in the cache. The blob store has no
  call that deletes a key, so this removal is done on the store itself.

Two servers that make the same record at once write the same content. The changesets in
`previous` are looked up at the same time, through the ancestry records.

### When something fails

| What fails                              | What happens                                                                                    |
| --------------------------------------- | ----------------------------------------------------------------------------------------------- |
| A record is missing, and one belongs to that changeset | It is made, if this call has not yet read other changesets. Otherwise the call stops, and the next call makes it |
| A record can't be stored                | The search still answers, because it has read the changesets. The failed store call is measured with the other store calls, and a later search tries again |
| A record fails the checks above         | `ErrDamaged`, which names the damaged record. If that is the path record, removing it from the store repairs it, because a record that fails the checks is not cached. If an ancestry record is damaged, removing the path record does not help |
| The store is slow or down               | The call fails, and can be repeated                                                             |

### How fast it is

A prototype used a history of 100,300 changesets, with 30 ms added to each blob store
call. The changed paths are those of the Kubernetes repository's main line, 10 per
changeset, repeated once its 60,334 changesets ran out. The file changed once. The times
with records, and the time to make one record, were measured on that history, before the
checks above were added. Those checks also read ancestry records: about 16 for each path
record to check `changesets`, and further reads to check `previous`. A later measurement
has to include them. The limit on one call does not count those reads.

|                                         | Time               |
| --------------------------------------- | ------------------ |
| Without records                         | 3 minutes 20 seconds |
| The first search, which makes the records | 4 minutes 30 seconds |
| With records, nothing cached            | 1.6 seconds        |
| With records, again on the same server  | 0.2 seconds        |
| Making one record                       | 1.4 seconds, of which 1.0 is reading the changesets |

The first two times are worked out from searching 7,680 changesets and from making 10
records, then scaled to 100,300. The 195 records take 8 MB, where the changesets take
64 MB. Both ways found the same changesets, for this file and for one that changed 2,898
times.

### Decisions

These decisions are part of the design that is not built yet.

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
