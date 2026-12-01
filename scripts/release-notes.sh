#!/bin/sh
# Select an optional GoReleaser release-notes argument for a stable tag.
#
# Usage: scripts/release-notes.sh MANIFEST STREAM TAG SHA OUT_DIR
#
# Prints a leading-space argument such as
# " --release-notes=/tmp/curated.md" when a stable tag has a previous reachable
# stable tag and a non-empty valid render. Prints nothing (exit 0) for an
# unsupported tag, a missing previous tag, an empty render or any render error,
# so the caller keeps the existing generated-notes path. It never creates a
# tag, pushes, publishes or reads credentials.
set -eu

manifest=${1:-.github/changelog.json}
stream=${2:-stable}
tag=${3:-}
sha=${4:-}
out_dir=${5:-}

if [ -z "$tag" ] || [ -z "$sha" ] || [ -z "$out_dir" ]; then
  exit 0
fi
printf '%s\n' "$tag" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+$' || exit 0

target=$(git rev-parse --verify "${sha}^{commit}" 2>/dev/null || true)
[ -n "$target" ] || exit 0
parent=$(git rev-parse --verify "${target}^" 2>/dev/null || true)
[ -n "$parent" ] || exit 0

previous=$(git describe --tags --abbrev=0 --match 'v[0-9]*' "$parent" 2>/dev/null || true)
printf '%s\n' "$previous" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+$' || exit 0

notes="$out_dir/curated-release-notes.md"
manifest_out="$out_dir/curated-release-notes.json"
mkdir -p "$out_dir"
if node scripts/changelog.mjs render \
  --manifest "$manifest" \
  --stream "$stream" \
  --base "$previous" \
  --end "$target" \
  --version "${tag#v}" \
  --date "$(date -u +%F)" \
  --output "$notes" \
  --manifest-output "$manifest_out"; then
  if [ -s "$notes" ]; then
    printf ' --release-notes=%s\n' "$notes"
  fi
else
  echo "release-notes: rendered notes were not used; generated notes remain" >&2
fi
