#!/usr/bin/env bash
# Runs every fuzz target in the module for the given time, such as 30s or 5m.
# go test accepts only one target in one package at a time.
set -euo pipefail

time=${1:?usage: fuzz.sh <time per target>}
found=0
failed=0
for pkg in $(go list ./...); do
  list=$(go test -list '^Fuzz' "$pkg")
  for target in $(grep '^Fuzz' <<<"$list" || true); do
    found=$((found + 1))
    echo "== $pkg $target"
    go test -run '^$' -fuzz "^$target\$" -fuzztime "$time" "$pkg" || failed=$((failed + 1))
  done
done
echo "$found targets, $failed failed"
# Finding no targets means this script is broken.
[ "$found" -gt 0 ] && [ "$failed" -eq 0 ]
