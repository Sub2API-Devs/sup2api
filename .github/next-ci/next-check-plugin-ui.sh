#!/bin/sh
# next-check-plugin-ui.sh [<ui dir>...]
#
# The gate of next/'s CI for plugin native UIs. For every given directory, or
# when none is given for every next/plugins/<name>/ui/native with a
# package.json (discovered, so a new UI project needs no change here or in the
# workflow), it runs
#
#   npm ci             (only a project with its own package-lock.json)
#   npm run typecheck
#   npm test
#   npm run build      (the dist/entry.js the image packs, see build-ui.sh)
#
# The repository's projects take vite, vue-tsc and vitest from the console, so
# next/web must be installed first (`npm ci` in next/web). Run from the
# repository root; usable locally: `sh .github/next-ci/next-check-plugin-ui.sh next/plugins/guard/ui/native`.
# Multiple projects are checked in parallel (NEXT_PLUGIN_UI_JOBS, default 4)
# with per-project ::group:: output buffered so logs never interleave.
set -u

if [ "$#" -eq 0 ]; then
  if [ -f next/plugins/moderation/ui/native/package.json ]; then
    set -- next/plugins/moderation/ui/native
  fi
  for pkg in next/plugins/*/ui/native/package.json; do
    [ -f "$pkg" ] || continue
    dir=${pkg%/package.json}
    [ "$dir" = "next/plugins/moderation/ui/native" ] && continue
    set -- "$@" "$dir"
  done
fi
if [ "$#" -eq 0 ]; then
  echo "::error::no plugin UI projects found under next/plugins/*/ui/native" >&2
  exit 1
fi

# run <label> <command...>: runs the command, naming the label (the project
# directory) and the command when it fails.
run() {
  label=$1
  shift
  "$@" || { echo "::error::$label: $* failed" >&2; return 1; }
}

# Runs the steps in order and stops at the first failing one. The steps are
# chained explicitly: set -e has no effect inside the condition of the
# caller's if.
check() {
  cd "$1" || return 1
  if [ -f package-lock.json ]; then run "$1" npm ci --no-audit --no-fund || return 1; fi
  run "$1" npm run typecheck && run "$1" npm test && run "$1" npm run build
}

if [ "$#" -eq 1 ]; then
  echo "::group::$1"
  if (check "$1"); then
    echo "$1: ok"
    echo "::endgroup::"
    echo "checked 1 plugin UI project(s)"
    exit 0
  fi
  echo "::endgroup::"
  echo "::error::failing plugin UI projects: $1" >&2
  exit 1
fi

jobs=${NEXT_PLUGIN_UI_JOBS:-4}
case "$jobs" in
  ''|*[!0-9]*|0) jobs=4 ;;
esac
if [ "$jobs" -gt "$#" ]; then
  jobs=$#
fi

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT INT TERM

total=0
for dir in "$@"; do
  total=$((total + 1))
  printf '%s\n' "$dir" >> "$tmp/list"
done

worker() {
  i=1
  while [ "$i" -le "$total" ]; do
    if mkdir "$tmp/claim.$i" 2>/dev/null; then
      dir=$(sed -n "${i}p" "$tmp/list")
      if (check "$dir") >"$tmp/$i.log" 2>&1; then
        echo 0 >"$tmp/$i.rc"
      else
        echo 1 >"$tmp/$i.rc"
      fi
    fi
    i=$((i + 1))
  done
}

w=1
while [ "$w" -le "$jobs" ]; do
  worker &
  w=$((w + 1))
done
wait

failed=''
i=1
while [ "$i" -le "$total" ]; do
  dir=$(sed -n "${i}p" "$tmp/list")
  echo "::group::$dir"
  [ -f "$tmp/$i.log" ] && cat "$tmp/$i.log"
  rc=1
  [ -f "$tmp/$i.rc" ] && rc=$(cat "$tmp/$i.rc")
  if [ "$rc" = "0" ]; then
    echo "$dir: ok"
  else
    failed="$failed $dir"
  fi
  echo "::endgroup::"
  i=$((i + 1))
done

echo "checked $total plugin UI project(s) (workers: $jobs)"
if [ -n "$failed" ]; then
  echo "::error::failing plugin UI projects:$failed" >&2
  exit 1
fi
