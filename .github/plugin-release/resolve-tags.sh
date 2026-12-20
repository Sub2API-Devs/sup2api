#!/bin/sh
# resolve-tags.sh
#
# Prints, as a JSON array, the release tags plugin-release.yml publishes on a
# push to main: plugin-<key>-v<version> for every next/plugins/*/
# manifest.json at its manifest version, leaving out tags that already have a
# release (fetched in a single paginated API query instead of one request per
# plugin). Run from the repository root.
set -eu

repo=${GH_REPO:-}
if [ -z "$repo" ]; then
  repo=$(gh repo view --json nameWithOwner --jq .nameWithOwner)
fi
released=$(gh api --paginate "repos/$repo/releases?per_page=100" --jq '.[].tag_name')

for m in next/plugins/*/manifest.json; do
  tag="plugin-$(jq -r .key "$m")-v$(jq -r .version "$m")"
  if printf '%s\n' "$released" | grep -qxF "$tag"; then
    echo "$tag: already released" >&2
  else
    echo "$tag"
  fi
done | jq -R . | jq -sc .
