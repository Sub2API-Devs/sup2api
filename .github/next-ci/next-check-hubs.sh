#!/bin/sh
# next-check-hubs.sh [<hub dir>...]
#
# The gate of next/'s CI for the standalone Hub services. For every given
# directory, or when none is given for every next/hubs/<name> with a go.mod
# (discovered, so a new Hub needs no change here or in the workflow), it runs
#
#   gofmt, go vet, go build    in workspace mode and with GOWORK=off
#   go test -race -v           ./internal/store ./internal/httpapi (those that
#                              exist): a skipped test fails
#   go test -race ./...
#
# The tests run with GOWORK=off, which is how each Hub's Dockerfile builds it.
# They need PostgreSQL 16 (TEST_DATABASE_URL, or the server testpg starts).
# Only the packages above must not skip: others compare with an official client
# checkout that neither CI nor most machines have. Run from the repository
# root; usable locally: `sh .github/next-ci/next-check-hubs.sh next/hubs/codex`.
set -eu

if [ "$#" -eq 0 ]; then
  for mod in next/hubs/*/go.mod; do
    [ -f "$mod" ] || continue
    set -- "$@" "${mod%/go.mod}"
  done
fi
if [ "$#" -eq 0 ]; then
  echo "::error::no Hub modules found under next/hubs" >&2
  exit 1
fi

# Runs the database and HTTP packages of the Hub in the current directory and
# fails when a test skipped or a package ran none.
strict_tests() {
  hub=$1
  log=$2
  set --
  for pkg in ./internal/store ./internal/httpapi; do
    [ -d "$pkg" ] && set -- "$@" "$pkg"
  done
  if [ "$#" -eq 0 ]; then
    echo "::error::$hub has neither internal/store nor internal/httpapi" >&2
    return 1
  fi
  for pkg in "$@"; do
    echo "--- go test -race -v $pkg (no skips allowed)"
    rc=0
    go test -race -count=1 -timeout 15m -v "$pkg" >"$log" 2>&1 || rc=$?
    cat "$log"
    [ "$rc" -eq 0 ] || return "$rc"
    if grep -q -e '--- SKIP' "$log"; then
      echo "::error::$hub: tests in $pkg skipped; check TEST_DATABASE_URL" >&2
      return 1
    fi
    if ! grep -q -e '--- PASS' "$log"; then
      echo "::error::$hub: no test in $pkg reported PASS" >&2
      return 1
    fi
  done
}

log=$(mktemp)
trap 'rm -f "$log"' EXIT
trap 'exit 1' INT TERM

for hub in "$@"; do
  echo "::group::$hub"
  sh .github/next-ci/next-check-module.sh --no-test "$hub"
  echo "--- GOWORK=off"
  GOWORK=off sh .github/next-ci/next-check-module.sh --no-test "$hub"
  (
    cd "$hub"
    export GOWORK=off
    strict_tests "$hub" "$log"
    echo "--- go test -race ./..."
    go test -race -count=1 -timeout 30m ./...
  )
  echo "$hub: ok"
  echo "::endgroup::"
done
echo "checked $# Hub module(s)"
