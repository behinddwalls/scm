#!/usr/bin/env bash
# Prints the licences of Go and of every library inside scm. Most of them ask
# for that wherever the program is handed out. "make tidy" keeps the result in
# cli/scm/release. The arguments are the command that runs Go.
set -euo pipefail

# Each line is a name and the folder that the software is in.
software=$(
  set -e # bash turns this off in here
  # The two systems may need different libraries.
  for os in darwin linux; do
    GOOS=$os "$@" list -deps \
      -f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Dir}}{{end}}{{end}}' ./cli/scm
  done | LC_ALL=C sort -u
  goroot=$("$@" env GOROOT)
  echo "Go $goroot"
)

echo "scm contains the software below, under these licences."
line=$(printf '=%.0s' {1..80})

while read -r name dir; do
  files=$(find "$dir/" -maxdepth 1 -type f \
    \( -iname 'licen[cs]e*' -o -iname 'copying*' -o -iname 'notice*' -o -iname 'patents*' \) |
    LC_ALL=C sort)
  if [ -z "$files" ]; then
    echo "tools/licences.sh finds no licence for $name in $dir" >&2
    exit 1
  fi
  while read -r file; do
    printf '\n%s\n%s: %s\n%s\n\n' "$line" "$name" "$(basename "$file")" "$line"
    cat "$file"
  done <<<"$files"
done <<<"$software"
