#!/bin/sh
# package-core.sh <build> <out>
#
# Packages a core release from the core-build job of next-release.yml.
# <build>/core-stage.tar holds:
#   bin-<arch>/   sub2api and sub2api-plugin of each linux architecture
#   builtin/      the builtin plugin packages and install-only.txt, as
#                 deploy/docker/build-go.sh made them
#
# Each architecture is staged as package-release.sh expects (bin/ + builtin/)
# and packed into one manifest. <out> receives next-core-manifest.json
# (unsigned; its SHA-256 is the release digest) and <bundle_digest>.tar.gz per
# architecture.
#
# Environment: VERSION, TAG, SOURCE_COMMIT, BUILD_ID, SCHEMA (schema-contract
# of the new core); SCHEMA_BEFORE from release-meta.sh. sub2api-release must
# be on PATH, built from source.
set -eu
build=$1
out=$2
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
tar -C "$stage" -xf "$build/core-stage.tar"

builtin=$stage/builtin
set --
for bin in "$stage"/bin-*; do
  arch=${bin##*/bin-}
  dir=$stage/linux-$arch
  mkdir "$dir"
  cp -a "$bin" "$dir/bin"
  cp -a "$builtin" "$dir/builtin"
  set -- "$@" --platform "linux/$arch=$dir"
done
digests=$(sub2api-release pack "$@" --out "$out" \
  --release-id "$TAG" --core-version "$VERSION" --source-commit "$SOURCE_COMMIT" --build-id "$BUILD_ID" \
  --schema "$SCHEMA" --schema-before "$SCHEMA_BEFORE" --runtime-abi linux-static-v1)
printf '%s\n' "$digests"
manifest=$(printf '%s\n' "$digests" | sed -n 's/^manifest_digest=//p')
mv "$out/$manifest.json" "$out/next-core-manifest.json"
