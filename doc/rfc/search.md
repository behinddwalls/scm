# Search

How `scm grep` finds text in a repository's files on the server, for someone without a
full checkout, or an agent without any.

> Not built yet ([#61](https://github.com/behinddwalls/scm/issues/61)). Until then, the
> way to search a repository is to check it out.

```sh
scm grep 'TODO\(ada\)'                       # the changeset you have checked out
scm grep -i --revision main 'retry' server   # only the folder server
scm grep -F --repo project 'a.b()'           # plain text, with no checkout
```

It prints each match and each skipped path in the order the pages give them, and a
matching line once. At the end it prints the changeset that it searched. `scm grep` asks
again while `next_page_token` is set, also when a page is empty, and prints the changeset
only after the last page. With `--repo` and no revision, it searches `main`. In a
checkout, a folder is relative to the current folder. A checkout of only some folders
still searches the whole changeset, unless you name a folder. Local edits are not
searched.

## What is searched

One revision, which can be any changeset or ref, and all of it or one folder. The answer
is complete for that changeset, except for text files over 1 MiB or with a line of over 64
KiB, such as generated ones. They are skipped, and named in `skipped_paths`. Binary files
and symlinks are left out and not named, as `git grep -I` does. A file is binary if there
is a zero byte in its first 8,000 bytes, as in git. A file that is binary or a symlink is
left out even if it is also over 1 MiB or has a long line.

A pattern is a regular expression in [Go's syntax](https://pkg.go.dev/regexp/syntax), or
plain text, of at most 1,000 bytes. Each line is matched by itself. A line ends at a
newline, and a last line without one still counts. Line numbers start at 1. A line of over
1,000 bytes is cut to the part around its first match.

A pattern must not keep a server busy. The time that Go takes grows with the length of the
text times the size of the compiled pattern, and a short pattern can be huge when
compiled: 100 times `.{0,999}` in a row is over 100,000 instructions. Go also can't stop
in the middle of a match. So there are three limits:

- A regular expression that compiles to over 1,000 instructions is refused.
- After each line, the server looks at the clock, and whether the caller is still there.
  Because no line is over 64 KiB, that is at the latest after about a second.
- All searches of a server together read records, make them and match on at most half of its
  processor cores, or on one if it has only one. The others wait, and pass the turn on after
  each file or second. A search that waits stops when its caller leaves.

It is meant for repositories of up to about 100,000 files, or for a folder of that size in
a larger one. There, a search takes seconds. A folder with many thousands of files
directly in it is slower: after any change in it, all of them are read again.

## How it works

Reading each file by itself is too slow, because each is a call to the blob store. The
server therefore keeps copies of the text of up to 100 files together, in **text
records**. It counts the files in the folder and below it by reading trees, and stops at
101. If that count is at most 100, it reads the one record of that folder. If the count is
over 100, the folder is split: it reads the marker at that folder's tree ID, then each
part of the files directly in it, and does the same for each child folder. A missing
marker is made. The marker must have no files. A marker that cannot be read as one is
`ErrDamaged`, and one with an unknown format is `ErrUnknownFormat`. The tree says how
many files are directly in a split folder, so it knows which parts to read. The store
cannot list keys. A missing record is made. A part past the last one is not asked for.
Then it matches every line. There is no index of words.

### Text records

A record belongs to a directory, and its key has the ID of the directory's tree:

| Directory                                      | What is stored                                                                                                                                                           |
| ---------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| Up to 100 files in it and all folders below it | `<repo>/derived/text/1/<tree ID>` has the text of them all                                                                                                               |
| More than that                                 | `<repo>/derived/text/1/<tree ID>` only says that it is split. `<tree ID>.0`, `<tree ID>.1` and so on have the files directly in it, 100 each. Every folder in it has records of its own |

A record is a format number and one compressed stream. For each file, it has the path from
the directory, the size and the text. For a skipped text file, it has only the path.
Every file counts toward the 100, including a skipped file, a binary file and a symlink.
Binary files and symlinks are left out of the record. The files directly in a folder come
first, and then its folders, both by name. Answers come in the same order. The record
under a key is determined only by that tree, in this order.

The server reads a stored record as a stream and holds one file at a time, so that a
record of 100 large files doesn't fill its memory. It returns matches from that record
only once it has read the record to its end, where the checksum is. After that, the
paths are exactly the files that belong in that record, in that order. An unsplit record has every text file in the
directory and below it, except a binary file or a symlink. A split marker has no files.
Part `n` covers the files directly in the directory, from `n` times 100, and holds each of
those that is not binary and not a symlink. A missing path, an extra path, or a path out
of order is `ErrDamaged`. A path the record leaves out is a symlink, by the tree, or a
binary file, which is read to confirm it. A path stored with only the path is read. It
must be text, not binary and not a symlink, and it must be over 1 MiB or have a line of
over 64 KiB. For a file whose text is stored, the size is the length of that text, the
blob ID of the text is the ID in the tree, and the text is searched: not binary, at most
1 MiB, and no line over 64 KiB. Otherwise the record is `ErrDamaged`. If a call has to
stop in the middle of a record, it stops matching but still reads the rest. Those later
lines were not examined. The next call reads the record again and examines them, starting
at the next path and line that have not been examined. A skipped path that was already
returned is not returned again. Text records don't go into the cache for trees and
changesets, where they would push those out.

A tree's ID stands for everything below it. So a record is never out of date, and two
revisions share the records of all directories that are the same in both.

### Making a record

The first search that needs a record makes it. It counts the files in the directory and
below it by reading trees, and stops counting at 101. To decide whether a file is skipped
or left out, it reads that file, and matches it then. It stores the text only of a file
that is searched. It writes a record as a stream too. If the call stops before the record
is stored, nothing of that record is kept, and the token still names the next place not
yet examined. The next call starts at that token and reads the files of the missing
record again. Reading a file that an earlier page already examined does not end the
page, and does not return that match or skipped path again. The call stops for time or
for store calls only after it has examined a later place, unless the search is done.
One call holds at most 32 files in memory for this, however many records it makes.
Landing does nothing extra, and older repositories need no migration.
A text record may be deleted and is made again. Nothing deletes one until
[#49](https://github.com/behinddwalls/scm/issues/49) is built. An unknown format is
`ErrUnknownFormat`. That record is left in place, and the server is too old for it. A new
format uses a new number in the key.

After a land, only the directories that changed need new records. For example, a change to
`server/refs/move.go` changes the trees of `server/refs`, `server` and the root. If
`server` has over 100 files and `server/refs` has 20, the next search reads those 20 files
again, and the files directly in `server` and in the root.

### One call

`SearchFiles` is a call of the `FileService`, and a method of the `Files` controller:

| Request                                              | Response                                                         |
| ---------------------------------------------------- | ---------------------------------------------------------------- |
| `repo`, `revision`, and `path` of a folder, or empty | `changeset_id`, which was searched                               |
| `pattern`, `plain_text`, `ignore_case`               | `matches`: `path`, `line_number`, `line` as bytes, and `cut`     |
| `page_size`, up to 1,000, and `page_token`           | `skipped_paths`, and `next_page_token`   |

`page_size` is at most 1,000. Zero means 100. A negative size is refused, as on the other
list calls. `cut` is true when the line was cut. One call stops at `page_size` matches and
skipped paths together, after about 1,000 store calls, or after 5 seconds of work or 20
with waiting, and says where to continue. A page can be empty without being the last. The
token holds the changeset, so that all pages search the same one even if the ref moves,
and the pattern, folder, flags, and the next path and line not yet examined. After a
match on line N, that is line N+1, or the next path if the file has no later line. After
a skipped path, that is the next path. After a line that did not match, that is the
following line, or the next path. A file with no lines has no line to examine, so the
next place is the next path. An empty page still names a later place, so the search
moves on. A page that examined nothing is returned only when the search is done. The
next call starts at that path and line, and does not return an earlier match or skipped
path again. A token is refused if the pattern, folder or flags differ. A call that stops
early keeps the records that it has made.

A caller needs read access to the repository, which the host checks as for every other
call. [Path rules](path-access.md) limit changing a path, and not reading it, so a search
returns every file of the revision.

### When something fails

| What fails                                                | What happens                                                                                             |
| --------------------------------------------------------- | -------------------------------------------------------------------------------------------------------- |
| The pattern is not valid, or too large                    | A request error that says why                                                                            |
| The revision or the folder does not exist                 | Not found, as when a file is read                                                                        |
| The path is a file or a symlink                           | A request error, as when a directory is listed                                                           |
| A negative or oversized `page_size`, or a bad token       | A request error                                                                                          |
| A record is missing                                       | It is made                                                                                               |
| A record can't be stored                                  | Files read for it are still searched. The token names the next file not yet read. The metric of store calls has the failure |
| A record can't be read as one, or does not match its tree | `ErrDamaged`, which names the key. Deleting that object repairs it                                       |
| A record has an unknown format                            | `ErrUnknownFormat`. The record is left in place                                                          |
| A file is missing or damaged                              | `ErrDamaged`, as when the file itself is read. No record is stored, and no answer leaves it out silently |
| The server is too old for the call                        | `scm grep` says so                                                                                       |

## How fast it is

Tried with a prototype on the files of Kubernetes: 32,128 files with 255 MB of text. It
ran on 4 processor cores, with 30 ms added to each blob store call and nothing cached. It
leaves out reading the directories themselves. The slower searches kept all four cores
busy, so they take up to twice as long with half of them.

| Files in one record | Records | Time for a search | Files read again after 10 changesets, and after 100 |
| ------------------- | ------- | ----------------- | --------------------------------------------------- |
| 1                   | 31,101  | 30 seconds        | None                                                |
| **100**             | 1,800   | 1.8 to 2.5 seconds | 800, and 6,600                                     |
| 300                 | 916     | 0.9 to 2.6 seconds | 1,900, and 10,500                                  |
| 1,000               | 359     | 0.4 to 2.4 seconds | 5,500, and 15,800                                  |

The last column is the median over the newest 1,000 changesets of Kubernetes. The server
reads about 1,000 files a second. So the first search of this repository takes about half
a minute, and the next one after 10 landed changesets about a second longer than usual.
The records take 39 MB, where the text files take 59 MB.

## Decisions

**Is an index needed?** Not of words, but the files have to be stored together. Reading
them one by one is simplest and stores nothing, but takes 30 seconds each time for a
repository like Kubernetes. An index of every three letters, as code search engines have,
reads less for each search. It also needs a format of its own, a way to turn a pattern
into a lookup, and for some patterns it doesn't help. Matching everything is exact for
every pattern, with far less code.

**Is it part of the server?** Yes. The other design was a separate program that follows
`main` through the API and keeps an index on its disk, such as
[Zoekt](https://github.com/sourcegraph/zoekt). That is the better choice beyond the size
above, and anyone can run it. But it has a disk to look after, its own access checks, and
an answer that is only as new as its last update. In the server, a search uses the same
stores and access checks as reading a file, and any server can answer it.

**Only the newest revision, or any?** Any. Records belong to directories and not to
revisions, so this costs nothing extra to build, and an agent can search exactly what it
is working on.

**Why up to 100 files in a record?** The table shows both sides: larger records make a
search faster, but more files have to be read again after each change.

**What does it cost to store?** A second copy of the text, and a new copy of a changed
directory's text for each version that someone searches. Nothing deletes old ones until
[#49](https://github.com/behinddwalls/scm/issues/49) is built. Then, any text record may
be deleted at any time. Someone with read access can cause these writes, but only with
what is already in the repository.

**Why pages and not one long stream?** The history of a file works the same way, a proxy
can't cut off a long call halfway, and each page tells the client what has been searched.
