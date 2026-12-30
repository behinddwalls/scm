#!/usr/bin/env bash
# Makes a first change on the server that "make start" started, and then opens a
# shell where scm works, to go on by hand.
set -euo pipefail

if [ -z "${SCM_ADMIN_TOKEN:-}" ]; then
  source ./.env
fi
SCM_SERVER=$(make --no-print-directory url)
export SCM_SERVER SCM_TOKEN="$SCM_ADMIN_TOKEN"

dir=$(mktemp -d)
make --no-print-directory install BIN="$dir/bin"
export PATH="$dir/bin:$PATH"

# A name of its own, so that this can run again on the same server.
repo="try-$(date +%Y%m%d-%H%M%S)"

run() {
  printf '\n$ %s\n' "$*"
  "$@"
}

cd "$dir"
run scm checkout --create "$repo"
run cd "$repo"
printf '\n$ echo hello > README\n'
echo hello > README
run scm status
run scm commit -m "Say hello"
run scm land
run scm log
printf '\n"%s" is on %s now.\n' "$repo" "$SCM_SERVER"

# Without a terminal, there is nobody to go on.
if [ ! -t 0 ]; then
  exit 0
fi
cat <<END
This shell is in its checkout. Edit a file, and try "scm diff",
"scm commit -m <message>" and "scm land". "scm --help" lists the rest.
Type "exit" to leave. The server keeps running until "make stop".

END
# A shell ends with the result of its last command, which may well have failed.
"${SHELL:-bash}" || true
