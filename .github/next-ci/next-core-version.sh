#!/bin/sh
# Keeps the core version the same everywhere it is written: the core's main.go
# (the source), the image and build script defaults, and the runtime-contract
# requirement of every module (the Go SDK is released under the core's
# version, CONTRACTS §2). Run from the repository root.
#   next-core-version.sh          check; fails and lists the files that differ
#   next-core-version.sh X.Y.Z    write X.Y.Z to all of them
set -eu

main=next/server/cmd/sub2api/main.go
semver='[0-9]+\.[0-9]+\.[0-9]+'
version=${1:-$(sed -n 's/^var Version = "\(.*\)"$/\1/p' "$main")}
if ! printf '%s\n' "$version" | grep -qxE "$semver"; then
  echo "::error::core version '$version' is not X.Y.Z" >&2
  exit 2
fi

# A line that holds exactly this version where sed below writes it.
v=$(printf '%s' "$version" | sed 's/\./\\./g')
written="^(var Version = \"$v\"|ARG VERSION=$v|VERSION=.*:-$v\})\$|runtime-contract v$v( |\$)"

tmp=$(mktemp)
trap 'rm -f "$tmp"' EXIT
bad=0
for f in "$main" next/Dockerfile next/deploy/docker/build-go.sh \
  $(git grep -lE 'runtime-contract v[0-9]' -- '*go.mod'); do
  sed -E -e "s/^(var Version = \")$semver/\1$version/" \
    -e "s/^(ARG VERSION=)$semver/\1$version/" \
    -e "s/^(VERSION=.*:-)$semver/\1$version/" \
    -e "s#(runtime-contract v)$semver[^ ]*#\1$version#" "$f" >"$tmp"
  if ! grep -qE "$written" "$tmp"; then
    echo "::error file=$f::no core version found; update $0" >&2
    bad=1
  elif ! cmp -s "$tmp" "$f"; then
    if [ $# -gt 0 ]; then
      cat "$tmp" >"$f"
    else
      echo "::error file=$f::differs from core version $version; run 'sh $0 $version'" >&2
      bad=1
    fi
  fi
done
[ "$bad" = 0 ] && echo "core version $version: all files agree"
