#!/bin/sh
# The Web job of .github/workflows/ci.yml: npm ci, the panel's tests, its
# production build (npm run build type-checks first) and npm audit
# --omit=dev, in the image of the Dockerfile's web stage. CI and
# workstations run it the same way:
#
#   sh scripts/ci/web.sh
#
# web/ is mounted read-only and copied into the container without
# node_modules and dist, so the run writes nothing into the checkout
# (web/dist/.gitkeep, which web/embed.go needs, stays) and creates no
# volume. After npm ci every step runs; the script fails at the end when one
# of them failed.
set -eu

REPO=$(cd "$(dirname "$0")/../.." && pwd)
NODE_IMAGE=$(sed -n 's/^FROM \(--platform=[^ ]* \)\{0,1\}\(node:[^ ]*\) AS webbuild$/\2/p' "$REPO/Dockerfile")
[ -n "$NODE_IMAGE" ] || { echo "ci/web: no node web stage in the Dockerfile" >&2; exit 2; }

name=rdest-ci-web-$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')
trap 'docker rm -f -v "$name" > /dev/null 2>&1 || true' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM HUP

docker run --rm --name "$name" -v "$REPO/web:/src:ro" -e NPM_CONFIG_UPDATE_NOTIFIER=false \
  "$NODE_IMAGE" sh -euc '
mkdir /web
tar -C /src --exclude=./node_modules --exclude=./dist -cf - . | tar -C /web -xf -
cd /web
echo "== ci/web: npm ci"
npm ci --no-audit --no-fund
failed=
step() { name=$1; shift; echo "== ci/web: $name"; "$@" || failed="$failed, $name"; }
step "npm test" npm test
step "npm run build" npm run build
step "npm audit" npm audit --omit=dev
if [ -n "$failed" ]; then echo "ci/web: failed: ${failed#, }" >&2; exit 1; fi
echo "ci/web: all steps passed"
'
