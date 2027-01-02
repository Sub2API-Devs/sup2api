#!/bin/sh
# Fails when the build had to add checksums to next/go.work.sum or a module's
# go.sum, i.e. the committed sums were incomplete. In workspace mode a missing
# go.work.sum entry either breaks the build outright or is silently written
# into the working tree; this turns the second case into a clear failure.
#
# Also fails when `go mod tidy` would change a module of the standalone Hubs:
# subhub, subhub-client, every next/hubs/* and every plugin that uses
# subhub-client (discovered). Their images build with GOWORK=off, where the
# workspace cannot make up for an incomplete go.mod.
# Run from the repository root, after the build/test steps.
set -eu

if ! git diff --exit-code -- next/go.work.sum 'next/**/go.sum' sdk/go.sum runtime-contract/go.sum; then
  echo "::error::the build added checksums that are not committed; run 'cd next && go work sync' and, in the affected module, 'GOWORK=off go mod tidy' (CONTRACTS §2), then commit the diff above" >&2
  exit 1
fi
echo "next/go.work.sum and the module go.sum files are unchanged"

set -- next/subhub next/subhub-client
for mod in next/hubs/*/go.mod; do
  [ -f "$mod" ] && set -- "$@" "${mod%/go.mod}"
done
for mod in next/plugins/*/go.mod; do
  if grep -q '/next/subhub-client ' "$mod"; then
    set -- "$@" "${mod%/go.mod}"
  fi
done

untidy=''
for dir in "$@"; do
  # Prints the diff and exits non-zero when there is one.
  (cd "$dir" && GOWORK=off go mod tidy -diff) || untidy="$untidy $dir"
done
if [ -n "$untidy" ]; then
  echo "::error::go mod tidy -diff failed in:$untidy; run 'GOWORK=off go mod tidy' there and commit go.mod and go.sum" >&2
  exit 1
fi
echo "go mod tidy: clean in $*"
