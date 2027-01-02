#!/bin/sh
# Checks of .github/workflows/npm-sdk-release.yml, runnable locally in next/web:
#
#   check-release.sh tag <tag> <owner/repo>   before the build: the tag names
#       the version of the core, package.json names the publishing repository
#       (npm compares them, case included), npm does not have the version yet
#   check-release.sh tarball                  after `npm run pack:sdk`: the
#       package has the version of the core and holds dist/ (checked by
#       build.mjs) and the three root files
set -eu
cd "$(dirname "$0")"

fail() {
  echo "::error::$*" >&2
  exit 1
}

main=../../../server/cmd/sub2api/main.go
version=$(sed -n 's/^var Version = "\(.*\)"$/\1/p' "$main")
[ -n "$version" ] || fail "no core version in $main"

check_tag() {
  [ "$1" = "npm-sdk-v$version" ] || fail "tag $1 does not match the core version $version (next/server/cmd/sub2api/main.go), which needs the tag npm-sdk-v$version"
  url=$(node -p "require('./package.json').repository.url")
  [ "$url" = "git+https://github.com/$2.git" ] || fail "repository.url $url is not the publishing repository $2"
  status=$(curl -sS --retry 3 -o /dev/null -w '%{http_code}' "https://registry.npmjs.org/@sub2api%2fsdk/$version")
  case $status in
    404) echo "@sub2api/sdk@$version is not on npm yet" ;;
    200) fail "@sub2api/sdk@$version is already on npm; a version cannot be published twice, the next one needs a higher core version" ;;
    *) fail "npm answered $status when asked for @sub2api/sdk@$version" ;;
  esac
}

check_tarball() {
  tarball=sub2api-sdk-$version.tgz
  [ -f "$tarball" ] || fail "no $tarball: the package does not have the core version $version"
  packed_version=$(tar -xzOf "$tarball" package/package.json | node -p 'JSON.parse(require("fs").readFileSync(0)).version')
  [ "$packed_version" = "$version" ] || fail "the package has version $packed_version, the core $version"
  packed=$(tar -tzf "$tarball" | sed 's#^package/##' | LC_ALL=C sort)
  expected=$({ printf '%s\n' LICENSE README.md package.json; (cd package && find dist -type f); } | LC_ALL=C sort)
  echo "$packed"
  [ "$packed" = "$expected" ] || fail "$tarball does not hold exactly LICENSE, README.md, package.json and dist/"
}

case ${1-} in
  tag) check_tag "$2" "$3" ;;
  tarball) check_tarball ;;
  *) fail "usage: check-release.sh tag <tag> <owner/repo> | tarball" ;;
esac
