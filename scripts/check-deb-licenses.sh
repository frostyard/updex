#!/bin/sh
set -eu

if [ "$#" -ne 1 ] || [ ! -f "$1" ]; then
  echo "usage: $0 PACKAGE.deb (a single, existing file)" >&2
  exit 2
fi

listing=$(dpkg-deb -c "$1")
status=0
for file in copyright THIRD_PARTY_NOTICES.txt; do
  path="./usr/share/doc/frostyard-updex/$file"
  if ! printf '%s\n' "$listing" | awk -v path="$path" '
    $1 == "-rw-r--r--" && $3 > 0 && $NF == path { found = 1 }
    END { exit !found }
  '; then
    echo "error: $1 lacks a non-empty 0644 file at $path" >&2
    status=1
  fi
done
exit "$status"
