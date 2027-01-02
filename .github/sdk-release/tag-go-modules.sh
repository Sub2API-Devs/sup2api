#!/bin/sh
# Releases the Go modules runtime-contract and sdk (repository root) under the
# core's version: pushes the tags runtime-contract/v<version> and then
# sdk/v<version>, which requires it, for the checked out commit. Run from the
# repository root; used by .github/workflows/sdk-release.yml.
#
# A tag that exists is never moved. When only one exists (a run that stopped
# half way), the other goes on the same commit, whatever is checked out now.
set -eu

fail() {
  echo "::error::$*" >&2
  exit 1
}

main=next/server/cmd/sub2api/main.go
version=$(sed -n 's/^var Version = "\(.*\)"$/\1/p' "$main")
[ -n "$version" ] || fail "no core version in $main"

# commit_of <tag>: the commit of a tag of origin, empty when there is none.
commit_of() {
  refs=$(git ls-remote origin "refs/tags/$1" "refs/tags/$1^{}") || fail "cannot read the tags of origin"
  printf '%s\n' "$refs" | tail -n1 | cut -f1
}

contract_tag=runtime-contract/v$version
sdk_tag=sdk/v$version
contract=$(commit_of "$contract_tag")
sdk=$(commit_of "$sdk_tag")

if [ -n "$contract" ] && [ -n "$sdk" ]; then
  echo "$contract_tag and $sdk_tag exist already"
  exit 0
fi

commit=${contract:-$sdk}
if [ -n "$commit" ]; then
  git fetch --quiet --depth=1 origin "$commit"
else
  commit=$(git rev-parse HEAD)
fi

# Tags are for good (the Go proxy keeps what it has seen), so look first.
module() { git show "$commit:$1/go.mod" 2>/dev/null || fail "no $1/go.mod in $commit"; }
runtime_mod=$(module runtime-contract)
sdk_mod=$(module sdk)
path=$(printf '%s\n' "$runtime_mod" | sed -n 's/^module //p')
printf '%s\n' "$sdk_mod" | grep -qE "^[[:space:]]*(require )?$path v$version( |$)" ||
  fail "sdk/go.mod in $commit does not require $path v$version"

# No force: origin refuses a tag that another push has made meanwhile.
push() {
  git push --quiet origin "$commit:refs/tags/$1"
  echo "tagged $commit as $1"
}
[ -n "$contract" ] || push "$contract_tag"
[ -n "$sdk" ] || push "$sdk_tag"
