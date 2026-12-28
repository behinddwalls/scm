---
name: triage
description: Take the oldest ready issue of behinddwalls/scm and turn it into one pull request for a person to review. Use only when asked to run triage or the issue work loop, by a person or a schedule.
---

# Triage

One run takes at most one issue, and ends with a pull request, a blocked issue
or nothing to do. A person decides what is `ready`, and a person merges.

Use `gh api` for GitHub. The other `gh` commands don't work in every place where
this skill runs. The list of issues also has the pull requests in it: they are
the ones with a `pull_request` field.

## 1. Stop if work is under way

Stop, change nothing and say why, if either is true:

- An open issue has the label `in-progress`.
- A pull request is open from a branch whose name starts with `claude/`.

## 2. Take an issue

Take the oldest open issue with the label `ready`. If there is none, say so and
stop.

Swap its label `ready` for `in-progress`, and then read the issue and its
comments. An issue has only one of `ready`, `in-progress`, `needs-review` and
`blocked` at a time. A label left behind would stop every later run, or start
the same work twice.

## 3. Build it

1. Start a branch from the latest `main`. Its name starts with `claude/`, so that
   the next run sees the pull request.
2. Follow [AGENTS.md](../../../AGENTS.md), and meet every acceptance criterion in
   the issue.
3. Run `make tidy` and `./bazel test //...`. Both have to succeed.

## 4. Have it reviewed

Start a fresh subagent, which hasn't seen how you got here. Give it the issue and
the diff against `main`. Ask it to review the diff against AGENTS.md, above all
against "Rules that protect people's data", and to say what is wrong and where.

Fix what it finds. If that changed anything, run step 3's commands again.

## 5. Open one pull request

Open one pull request for the issue, with `Closes #<number>` in its description.
Then swap the issue's label `in-progress` for `needs-review`, and stop.

## If you are blocked

This is when you can't go on, or the work needs a design choice that neither the
issue nor `docs/design.md` settles. Don't guess, and don't open a pull request.

Comment on the issue with what you need, what you found out, and the options if
it is a choice. Swap its label `in-progress` for `blocked`, and stop.

## Never

- Merge a pull request.
- Push a tag. That publishes a release.
- Add the label `breaking-api`. If the work needs it, you are blocked.
- Change the values in `TestFixedIDs`. If the test fails, the change breaks every
  repository there is.
