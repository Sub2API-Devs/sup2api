#!/bin/sh
# package-plugin.sh <tag> <outdir>
#
# Packs the plugin a release tag names, for its GitHub release (CONTRACTS
# §135): tag plugin-<key>-v<version>, where <key> is a next/plugins/*/
# manifest's key and <version> its manifest version. Writes
# <outdir>/<key>-<version>.s2plugin (with source.json) and prints its path.
#
# The package is not signed: an install from the store trusts the index's
# sha256 and publisher, not a signature (CONTRACTS §136). A native UI goes
# through next CI's gate first (next-check-plugin-ui.sh: typecheck, test,
# build; next/web must be installed). pack compares the GORM models with
# migrations/ on TEST_DATABASE_URL.
# Run from the repository root.
set -eu
TAG=$1
OUT=$2

rest=${TAG#plugin-}
key=${rest%-v*}
ver=${rest##*-v}
if [ "$rest" = "$TAG" ] || [ -z "$key" ] || [ "$key-v$ver" != "$rest" ]; then
  echo "::error::tag $TAG is not plugin-<key>-v<version>" >&2
  exit 1
fi

# plugin_dir prints the next/plugins directory whose manifest key is $key.
plugin_dir() {
  for m in next/plugins/*/manifest.json; do
    if [ "$(jq -r .key "$m")" = "$key" ]; then dirname "$m"; return 0; fi
  done
  return 1
}
dir=$(plugin_dir) || { echo "::error::no plugin with key $key under next/plugins" >&2; exit 1; }
have=$(jq -r .version "$dir/manifest.json")
if [ "$have" != "$ver" ]; then
  echo "::error::tag $TAG names version $ver, $dir/manifest.json has $have" >&2
  exit 1
fi

if [ -f "$dir/ui/native/package.json" ]; then
  sh .github/next-ci/next-check-plugin-ui.sh "$dir/ui/native" >&2
fi

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT INT TERM
cli="$work/sub2api-plugin"
(cd next/tools/sub2api-plugin && CGO_ENABLED=0 go build -trimpath -o "$cli" .)
echo "==> building $key $ver runtimes" >&2
"$cli" build --dir "$dir" --out "$work/stage" >&2

# stage_multiarch_helper <stage_dir> <bin_name> <bins_dir>
stage_multiarch_helper() {
  stage_dir=$1; bin_name=$2; bins_dir=$3
  for pair in linux_amd64:linux-amd64 linux_arm64:linux-arm64; do
    sub=${pair%:*}
    plat=${pair#*:}
    src="$bins_dir/$sub/$bin_name"
    if [ ! -f "$src" ]; then
      for cand in "$bins_dir/${sub}"_*/"$bin_name"; do
        if [ -f "$cand" ]; then src=$cand; break; fi
      done
    fi
    if [ ! -f "$src" ]; then
      echo "::error::missing $plat helper binary $bin_name under $bins_dir" >&2
      exit 1
    fi
    sh .github/next-ci/next-check-static-tls.sh "$src" >&2
    mkdir -p "$stage_dir/runtimes/$plat"
    cp "$src" "$stage_dir/runtimes/$plat/$bin_name"
    chmod 0755 "$stage_dir/runtimes/$plat/$bin_name"
  done
}

has_exec=$(jq -r '[.hostPermissions[]? | select(.id == "exec")] | length > 0' "$dir/manifest.json")
if [ "$has_exec" = true ]; then
  case "$key" in
    codex)
      bins_dir=${CODEX_CLI_BINS_DIR:-}
      if [ -z "$bins_dir" ]; then
        bins_dir="$work/codex-cli"
        echo "==> building sub2api-codex-cli (linux/amd64 and linux/arm64)" >&2
        docker buildx build --platform linux/amd64,linux/arm64 \
          --target codex-cli-bins --output "type=local,dest=$bins_dir" -f next/Dockerfile next >&2
      fi
      stage_multiarch_helper "$work/stage" "sub2api-codex-cli" "$bins_dir"
      ;;
    grok_build)
      bins_dir=${GROK_CLI_BINS_DIR:-}
      if [ -z "$bins_dir" ]; then
        bins_dir="$work/grok-cli"
        echo "==> building sub2api-grok-cli (linux/amd64 and linux/arm64)" >&2
        docker buildx build --platform linux/amd64,linux/arm64 \
          --target grok-cli-bins --output "type=local,dest=$bins_dir" -f next/Dockerfile next >&2
      fi
      stage_multiarch_helper "$work/stage" "sub2api-grok-cli" "$bins_dir"
      ;;
    *)
      if [ -n "${EXEC_HELPERS_DIR:-}" ]; then
        for tmpl in $(jq -r '.hostPermissions[]? | select(.id == "exec") | .scope.binaries[]?' "$dir/manifest.json"); do
          stage_multiarch_helper "$work/stage" "$(basename "$tmpl")" "$EXEC_HELPERS_DIR"
        done
      else
        echo "::error::plugin $key declares exec host permission; set EXEC_HELPERS_DIR or add a buildx rule in package-plugin.sh" >&2
        exit 1
      fi
      ;;
  esac
fi

mkdir -p "$OUT"
"$cli" pack --dir "$dir" --runtimes "$work/stage" --out-dir "$OUT" \
  --require-exec-helpers --exec-platforms linux/amd64,linux/arm64
