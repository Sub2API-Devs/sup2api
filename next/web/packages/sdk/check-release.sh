#!/bin/sh
# Checks of .github/workflows/sdk-release.yml, runnable locally:
#
#   check-release.sh npm <owner/repo>   prints publish=true when npm does not
#       have the core's version of the package, publish=false when it does;
#       fails when npm gives no clear answer, or when package.json does not
#       name the publishing repository (npm compares them, case included)
#   check-release.sh tarball [<prerelease>]   after `npm run pack:sdk`: the
#       package has the version of the core, or the prerelease of it that was
#       packed, and holds dist/ (checked by build.mjs) and the three root files
set -eu
cd "$(dirname "$0")"

fail() {
  echo "::error::$*" >&2
  exit 1
}

main=../../../server/cmd/sub2api/main.go
version=$(sed -n 's/^var Version = "\(.*\)"$/\1/p' "$main")
[ -n "$version" ] || fail "no core version in $main"

check_npm() {
  url=$(node -p "require('./package.json').repository.url")
  [ "$url" = "git+https://github.com/$1.git" ] || fail "repository.url $url is not the publishing repository $1"
  status=$(curl -sS --retry 3 -o /dev/null -w '%{http_code}' "https://registry.npmjs.org/@sub2api%2fsdk/$version") ||
    fail "cannot ask npm for @sub2api/sdk@$version"
  case $status in
    404)
      echo "@sub2api/sdk@$version is not on npm yet" >&2
      echo publish=true
      ;;
    200)
      echo "@sub2api/sdk@$version is on npm already, nothing to publish" >&2
      echo publish=false
      ;;
    *) fail "npm answered $status when asked for @sub2api/sdk@$version" ;;
  esac
}

check_tarball() {
  case $1 in
    "$version" | "$version"-?*) ;;
    *) fail "$1 is not the core version $version or a prerelease of it" ;;
  esac
  tarball=sub2api-sdk-$1.tgz
  [ -f "$tarball" ] || fail "no $tarball: run npm run pack:sdk first"
  packed_version=$(tar -xzOf "$tarball" package/package.json | node -p 'JSON.parse(require("fs").readFileSync(0)).version')
  [ "$packed_version" = "$1" ] || fail "$tarball holds version $packed_version"
  packed=$(tar -tzf "$tarball" | sed 's#^package/##' | LC_ALL=C sort)
  expected=$({ printf '%s\n' LICENSE README.md package.json; (cd package && find dist -type f); } | LC_ALL=C sort)
  echo "$packed"
  [ "$packed" = "$expected" ] || fail "$tarball does not hold exactly LICENSE, README.md, package.json and dist/"
}

case ${1-} in
  npm) check_npm "$2" ;;
  tarball) check_tarball "${2-$version}" ;;
  *) fail "usage: check-release.sh npm <owner/repo> | tarball [<prerelease>]" ;;
esac
