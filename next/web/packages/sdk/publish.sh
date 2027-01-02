#!/bin/sh
# publish.sh <folder>: publishes the package sub2api-sdk-<version>.tgz in the
# folder, which .github/workflows/sdk-release.yml has built and checked, with
# npm trusted publishing (the workflow's OIDC identity, no npm token).
set -eu

fail() {
  echo "::error::$*" >&2
  exit 1
}

set -- "$1"/sub2api-sdk-*.tgz
[ $# -eq 1 ] && [ -f "$1" ] || fail "expected one package, got: $*"

npm=$(npm --version)
[ "$(printf '%s\n' 11.5.1 "$npm" | sort -V | head -n1)" = 11.5.1 ] ||
  fail "npm $npm is too old for trusted publishing, which needs 11.5.1"

# npm says why it refuses the OIDC identity only in its verbose log ("npm verbose oidc").
npm publish "./$1" --tag latest --loglevel verbose ||
  fail "npm publish failed, see the npm error above. With ENEEDAUTH, E403 or E404 npm does not accept this workflow:" \
    "on npmjs.com, settings of @sub2api/sdk, Trusted Publisher must be GitHub Actions, organization Sub2API-Devs, repository sup2api," \
    "workflow sdk-release.yml, no environment, with npm publish among the allowed actions (case matters; a new entry expires after 2 days without a publish)." \
    "Then re-run the failed job: nothing was published, and what is out already is skipped."
