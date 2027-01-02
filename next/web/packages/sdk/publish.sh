#!/bin/sh
# publish.sh <folder>: publishes the package sub2api-sdk-<version>.tgz in the
# folder, which .github/workflows/sdk-release.yml has built and checked. npm
# must be signed in already.
set -eu

set -- "$1"/sub2api-sdk-*.tgz
if [ $# -ne 1 ] || [ ! -f "$1" ]; then
  echo "::error::expected one package, got: $*" >&2
  exit 1
fi

version=${1##*/sub2api-sdk-}
version=${version%.tgz}
# npm refuses a prerelease without a dist-tag; `latest` stays on the last release.
case $version in
  *-*) dist_tag=next ;;
  *) dist_tag=latest ;;
esac
npm publish "./$1" --tag "$dist_tag"
