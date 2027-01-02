#!/bin/sh
# Checks of .github/workflows/npm-sdk-release.yml, runnable locally in next/web:
#
#   check-release.sh tag <tag> <owner/repo>   before the build: the tag names
#       the package's version, package.json names the publishing repository
#       (npm compares them, case included), npm does not have the version yet
#   check-release.sh tarball                  after `npm run pack:sdk`: the
#       tarball holds dist/ (checked by build.mjs) and the three root files
set -eu
cd "$(dirname "$0")"

fail() {
  echo "::error::$*" >&2
  exit 1
}
field() { node -p "require('./package.json').$1"; }

version=$(field version)

check_tag() {
  [ "$1" = "npm-sdk-v$version" ] || fail "tag $1 does not match packages/sdk/package.json, whose version $version needs the tag npm-sdk-v$version"
  url=$(field repository.url)
  [ "$url" = "git+https://github.com/$2.git" ] || fail "repository.url $url is not the publishing repository $2"
  status=$(curl -sS --retry 3 -o /dev/null -w '%{http_code}' "https://registry.npmjs.org/@sub2api%2fsdk/$version")
  case $status in
    404) echo "@sub2api/sdk@$version is not on npm yet" ;;
    200) fail "@sub2api/sdk@$version is already on npm; a version cannot be published twice, raise it and tag again" ;;
    *) fail "npm answered $status when asked for @sub2api/sdk@$version" ;;
  esac
}

check_tarball() {
  tarball=sub2api-sdk-$version.tgz
  packed=$(tar -tzf "$tarball" | sed 's#^package/##' | LC_ALL=C sort)
  expected=$({ printf '%s\n' LICENSE README.md package.json; find dist -type f; } | LC_ALL=C sort)
  echo "$packed"
  [ "$packed" = "$expected" ] || fail "$tarball does not hold exactly LICENSE, README.md, package.json and dist/"
}

case ${1-} in
  tag) check_tag "$2" "$3" ;;
  tarball) check_tarball ;;
  *) fail "usage: check-release.sh tag <tag> <owner/repo> | tarball" ;;
esac
