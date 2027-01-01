# Access to paths

How some folders of a repository can be kept for a few people to change.

> Not built yet ([#66](https://github.com/behinddwalls/scm/issues/66)). Until then,
> whoever may write to a repository may change every file in it.

In a large shared repository, a mistake in some folders costs more than in others, such as
in the one that says what runs in production. A **path rule** names a path and who may
change it. Nobody else can land a change to that path, or to anything below it.

Rules limit changing, and not reading. Whoever may read a repository sees all of it.

## Who does what

The library knows no users and no rules. The host decides, as it does for [all
access](library.md), but it can't tell alone what a land will change: that depends on
which of the changeset's ancestors have landed, and on the rebase. So the host passes in a
function, and the library asks it about every path before the ref moves:

```go
type LandRequest struct {
	// ...
	// Allow is asked about each path that landing changes, before the ref moves.
	// If it returns an error, nothing lands and Land returns that error. Without
	// it, every path is allowed. It is called while other lands wait, so it has to
	// answer from memory.
	Allow func(path string) error
}
```

| Part                 | Does                                                                                         |
| -------------------- | -------------------------------------------------------------------------------------------- |
| `server/controller`  | Knows which paths a land changes, and asks `Allow` about them. Knows what `main` includes, for `OnlyFromMain` |
| `example/scm-server` | Reads the rules, knows the caller, fills in `Allow` and `OnlyFromMain`, and turns a refusal into the API's `PERMISSION_DENIED` |

For example, `infra` is kept for Grace, and Ada wants to land a changeset that changes
`docs/setup.md`. It is made on top of one of hers that changes `infra/dns.yaml` and hasn't
landed:

1. The server finds that both changesets would land, and rebases them.
2. It asks `Allow` about `infra/dns.yaml` and `docs/setup.md`.
3. `Allow` refuses the first. Nothing lands, and Ada sees that `infra/dns.yaml`
   can't be changed, because only some people may change `infra`. The message
   also names `scm land <changeset ID>` and `scm uncommit`.
4. Ada sends Grace the changeset's ID, and Grace runs `scm land <changeset ID>`. Or Ada runs
   `scm uncommit`, takes back the edit to `infra/dns.yaml`, and commits the rest again.

## What is checked

| Operation                  | What someone limited by a rule can do                                                                                          |
| -------------------------- | ------------------------------------------------------------------------------------------------------------------------------ |
| Create a changeset         | Everything. It changes no ref, and someone else can then land it                                                               |
| Land                       | Land changesets if none of them, after the rebase, changes a path that a rule keeps from them                                 |
| Create a ref               | A new ref, only at a changeset on `main`. Otherwise a ref could hold a change that couldn't land                               |
| Import                     | Nothing. An import brings in whole histories and can move `main`, so it is for those who may change every path                 |
| Recover a ref              | Not reachable by any client                                                                                                    |

- **A stack counts as each of its changesets.** One that changes a path and another that
  changes it back are refused together, because both would be in the history.
- **A changeset lists every path that it changes**, also files that go because their folder
  became a file. So replacing a folder above `infra` with a file is refused too.
- **Rules apply to every ref**, and are asked about each changeset that is new to that
  ref, even if another ref has it already.
- **A repeated request** that has landed gets its first result, and is not checked again.

For `CreateRef`, the host sets `OnlyFromMain` in the request of a caller whom a rule of
the repository limits. A changeset is on `main` when it is `main`'s current changeset
or an ancestor of it. A changeset that landed as a rebased copy is not itself on
`main`; the copy is. If the ref
does not exist yet, the library refuses a changeset that is not on `main`, and every
changeset if there is no `main` yet. It returns `ErrNotFromMain`, which the host turns
into `PERMISSION_DENIED`. After a land that rebased, the changeset on `main` is the
copy, and a limited caller who names a changeset for a new ref names one that is on
`main`. If the ref already exists, `OnlyFromMain` does not change the answer:
`CreateRef` succeeds if the ref already points at that changeset, and says that the
ref exists if it points at another. `scm land` then lands, and `Allow` checks the
paths. The host refuses all of `c.Imports` to such a caller by itself.

## In the client

After a refusal, `scm land` would send the same changesets again. Undoing the edit in a
new one doesn't help either, as said above. Two things in the client lead out of this, and
the message of a refused land names both:

- **`scm land <changeset ID>`** lands a changeset that someone else made, with those below
  it, on `main` or the branch given with `--branch`. It needs no checkout of it. Without an
  ID, `scm land` lands what was committed here.
- **`scm uncommit`** turns everything that was committed here and hasn't landed into local
  changes again, and leaves the files as they are. `scm sync` does this too, but only when
  `main` has moved on.

## Rules in the example server

`SCM_PATH_RULES_FILE` names a JSON file that is read when the server starts, like the list
of access tokens:

```json
[{"repo": "project", "path": "infra", "writers": ["grace@example.com"]}]
```

- `writers` are the email addresses of access tokens. They still need write access to the
  repository. The admin token passes every rule.
- A rule covers its path and everything below. It also covers a file or symlink in place of a
  folder above, such as `infra` for a rule about `infra/dns`, which would keep the folder
  from being made.
- If several rules cover a path, all of them have to allow the change. So a rule for
  `infra/dns` can narrow the one for `infra`, and never opens it.
- A path is compared without regard to upper and lower case, or to the two ways of writing
  an accent in Unicode. On some computers, `Infra` and `infra` are the same folder.
- Names are compared in full. After that comparison, `infra` covers `infra` and the paths
  below it, and not `infrastructure`.
- A rule names one repository, and `*` is refused.
- If `SCM_PATH_RULES_FILE` is set and the file can't be read, the server doesn't start.
  It also doesn't start if a repository's name or a path is not valid, a rule has no
  writers, or a writer is empty, has no token, or has no write access to that
  repository. A caller without an email address matches
  no writer. It can't tell that a valid name is misspelled, and
  such a rule protects nothing. So it logs all rules when it starts.

The rules that count are those of the server when the change lands, however old the change
is. They are asked again on each attempt. Someone who loses a right can no longer land
what they had prepared. While servers restart one after the other with a new file, the old
rules still hold on those that haven't.

## What keeps working

Without `Allow` and `OnlyFromMain`, or without a rules file, everything works as before.
Nothing is stored, and the API stays as it is: `PERMISSION_DENIED` already means that a
token may not do something. `scm land` shows the text. For a host, both are new fields
that it can leave out. The metric of lands counts a refused one as `refused`.

The tests of the example go through every call that can move a ref, as someone whom a rule
limits: a single changeset, a stack, a rebased one, a land on a ref other than `main`, a
new ref, the first ref of a repository, `scm land` from a checkout that began before
`main` existed, and an import.

## Decisions

**Does `auth` change?** What it answers today doesn't: who a caller is, and what they may
do in a repository. The rules are a list of their own in the example's `auth` package,
with one more question, which paths of a repository a caller may not change. `handler`
asks it and fills in the two fields.

**Is reading limited too?** No. Names and contents of files are in directories,
changesets, conflicts, the history of a file, and copies that people have checked
out, and a file can be read by its ID alone. Each of these would need its own check, and
one mistake shows what is meant to be hidden. What some people must not see belongs in a
repository of its own, for which there are access rules already.

**Who asks whom?** The library asks a function of the host. The host could check the
changeset by itself before it calls `Land`, but would have to work out the stack, and the
ref could move in between. If the library had the rules, it would have to know users,
which [it leaves to the host](library.md#decisions).

**Where are the rules?** With the server's settings, next to the access tokens, and out of
reach of whoever they limit. A file in the repository would let its owners change the
rules by landing them, with a history of who did. But that file needs protection from its
own rules, a landed mistake could lock everyone out, and every land would read it. The
price is that a change takes someone who runs the server, and a restart. The library
doesn't depend on this choice, so another host can keep its rules elsewhere.

**Is a change refused when it is committed?** No. Preparing a change for someone else to
land is useful, and only landing affects others. The price is that an author hears of the
rule late.
