#!/bin/sh
# collect-ui.sh <ctx> <dst>   (<ctx> is next/)
# Copies only what the frontend build needs, keeping the repository layout, so
# the npm stage cache is not invalidated by Go changes. Dockerfile.dockerignore
# keeps node_modules and earlier UI build output out of the context.
set -eu
CTX=$1
DST=$2
mkdir -p "$DST/server/web" "$DST/deploy/docker"
cp -a "$CTX/deploy/docker/build-ui.sh" "$DST/deploy/docker/"
cp -a "$CTX/server/web/dist" "$DST/server/web/dist"
# Data files outside web/ that the console imports (vue-tsc -b also checks specs);
# next/Dockerfile copies the one of sdk/, which is not under <ctx>.
for f in server/internal/billing/expr/testdata/generate_golden.json; do
  mkdir -p "$DST/$(dirname "$f")"
  cp -a "$CTX/$f" "$DST/$f"
done
cp -a "$CTX/web" "$DST/web"
for ui in "$CTX"/plugins/*/ui; do
  [ -d "$ui" ] || continue
  rel=${ui#"$CTX"/}
  mkdir -p "$DST/$(dirname "$rel")"
  cp -a "$ui" "$DST/$rel"
done
# Sources the plugin UIs of the Hub plugins share and import by path.
if [ -d "$CTX/subhub/plugin-ui" ]; then
  mkdir -p "$DST/subhub"
  cp -a "$CTX/subhub/plugin-ui" "$DST/subhub/plugin-ui"
fi
