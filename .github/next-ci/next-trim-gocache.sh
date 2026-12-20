#!/bin/sh
# next-trim-gocache.sh <mark|trim> <mark-file>
#
# Bounds Go's build cache (GOCACHE) to the entries actually touched during the
# current CI job. Go updates the mtime of every cache entry it reads or writes,
# so entries older than a marker created right before building are stale
# leftovers from earlier commits restored via actions/cache restore-keys.
# Deleting them before actions/cache/save prevents multi-gigabyte snowballing.
set -eu

cmd=${1:-}
mark=${2:-}
if [ -z "$cmd" ] || [ -z "$mark" ]; then
  echo "usage: $0 <mark|trim> <mark-file>" >&2
  exit 2
fi

case "$cmd" in
  mark)
    mkdir -p "$(dirname "$mark")"
    : > "$mark"
    # Ensure subsequent Go cache hits/writes get a strictly newer mtime even on
    # coarse filesystem timestamp granularity.
    sleep 1
    ;;
  trim)
    if [ ! -f "$mark" ]; then
      echo "next-trim-gocache.sh: marker $mark not found; skipping trim"
      exit 0
    fi
    dir=$(go env GOCACHE)
    if [ -z "$dir" ] || [ ! -d "$dir" ]; then
      exit 0
    fi
    before=$(du -sm "$dir" | awk '{print $1}')
    find "$dir" -type f ! -newer "$mark" ! -name 'trim.txt' ! -name 'README' -delete
    after=$(du -sm "$dir" | awk '{print $1}')
    echo "GOCACHE ($dir) trimmed: ${before} MiB -> ${after} MiB"
    ;;
  *)
    echo "unknown subcommand: $cmd (want mark or trim)" >&2
    exit 2
    ;;
esac
