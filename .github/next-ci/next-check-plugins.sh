#!/bin/sh
# next-check-plugins.sh [<plugin dir>...]
#
# Runs .github/next-ci/next-check-module.sh across every plugin Go module under
# next/plugins/*/go.mod (or the given plugin directories). Modules run in a
# small worker pool (NEXT_PLUGIN_JOBS, default 3) with next/plugins/moderation
# scheduled first because its suite is over half of the serial total; each
# module's output is buffered and printed in its own ::group:: block so logs
# never interleave.
set -u

if [ "$#" -eq 0 ]; then
  if [ -f next/plugins/moderation/go.mod ]; then
    set -- next/plugins/moderation
  fi
  for mod in next/plugins/*/go.mod; do
    [ -f "$mod" ] || continue
    dir=${mod%/go.mod}
    [ "$dir" = "next/plugins/moderation" ] && continue
    set -- "$@" "$dir"
  done
fi

if [ "$#" -eq 0 ]; then
  echo "::error::no plugin modules found under next/plugins" >&2
  exit 1
fi

if [ "$#" -eq 1 ]; then
  echo "::group::$1"
  if sh .github/next-ci/next-check-module.sh "$1"; then
    echo "$1: ok"
    echo "::endgroup::"
    echo "checked 1 plugin module(s)"
    exit 0
  fi
  echo "::endgroup::"
  echo "::error::failing plugin modules: $1" >&2
  exit 1
fi

jobs=${NEXT_PLUGIN_JOBS:-3}
case "$jobs" in
  ''|*[!0-9]*|0) jobs=3 ;;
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
      if GOFLAGS="${GOFLAGS:-} -p=2" sh .github/next-ci/next-check-module.sh "$dir" >"$tmp/$i.log" 2>&1; then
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
  echo "::group::${dir}"
  [ -f "$tmp/$i.log" ] && cat "$tmp/$i.log"
  rc=1
  [ -f "$tmp/$i.rc" ] && rc=$(cat "$tmp/$i.rc")
  if [ "$rc" = "0" ]; then
    echo "${dir}: ok"
  else
    failed="$failed $dir"
  fi
  echo "::endgroup::"
  i=$((i + 1))
done

echo "checked $total plugin module(s) (workers: $jobs)"
if [ -n "$failed" ]; then
  echo "::error::failing plugin modules:$failed" >&2
  exit 1
fi
