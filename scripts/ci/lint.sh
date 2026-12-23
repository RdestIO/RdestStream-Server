#!/bin/sh
# The Lint job of .github/workflows/ci.yml: scripts/go-lint.sh (staticcheck
# and gosec against scripts/go-lint-baseline.tsv), shellcheck, hadolint,
# actionlint, zizmor and scripts/compose-check.sh. CI and workstations run
# it the same way:
#
#   sh scripts/ci/lint.sh
#
# Every check runs; the script fails at the end when one of them failed. The
# linters run from images pinned by tag and digest; Dependabot does not
# update these pins (docs/security.md, "Supply chain and releases").
set -u

REPO=$(cd "$(dirname "$0")/../.." && pwd)
cd "$REPO" || exit 2

SHELLCHECK=koalaman/shellcheck:v0.12.0@sha256:58f379f5dc85dd049c9795f66706745f7cf9c8638f5149f4a5b87c0d42de4149
HADOLINT=hadolint/hadolint:v2.17.0@sha256:fcfb13bca1f605f3eb57d6afe57feb3451d1d4cbdfee1d3bdeeb3e7275b0f569
ACTIONLINT=rhysd/actionlint:1.7.12@sha256:b1934ee5f1c509618f2508e6eb47ee0d3520686341fec936f3b79331f9315667
ZIZMOR=ghcr.io/zizmorcore/zizmor:1.33.1@sha256:ecd3ffe6158de1322e05a044ed43749bee12b1dccb7e1a7859bc6ac4b2a1c516

failed=
step() { name=$1; shift; echo "== ci/lint: $name"; "$@" || failed="$failed, $name"; }

shellcheck_all() {
  docker run --rm -v "$REPO:/src:ro" -w /src "$SHELLCHECK" -s sh scripts/*.sh scripts/ci/*.sh &&
    docker run --rm -v "$REPO:/src:ro" -w /src "$SHELLCHECK" -S warning scripts/recjoin-corpus/*.sh
}
hadolint_all() {
  rc=0
  for f in Dockerfile scripts/e2e/Dockerfile deploy/zitadel/Dockerfile; do
    echo "$f"
    docker run --rm -i "$HADOLINT" hadolint - < "$f" || rc=1
  done
  return "$rc"
}

step go-lint sh scripts/go-lint.sh
step shellcheck shellcheck_all
step hadolint hadolint_all
step actionlint docker run --rm -v "$REPO:/src:ro" -w /src "$ACTIONLINT" -color .github/workflows/*.yml
# Every audit, the pedantic ones included, over the workflows and
# dependabot.yml; offline, so the audits that ask GitHub's API (impostor
# commits, known-vulnerable actions) do not run.
step zizmor docker run --rm -v "$REPO:/src:ro" -w /src "$ZIZMOR" --offline --persona pedantic .github
# Every documented compose file combination renders, and every service keeps
# its limits, log rotation, user and digest pin (compose.dev.yaml: the digest
# pin only).
step compose-check sh scripts/compose-check.sh

if [ -n "$failed" ]; then
  echo "ci/lint: failed: ${failed#, }" >&2
  exit 1
fi
echo "ci/lint: all checks passed"
