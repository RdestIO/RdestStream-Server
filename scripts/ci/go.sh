#!/bin/sh
# The Go job of .github/workflows/ci.yml: go vet, gofmt, go test against
# compose.yaml's Postgres and govulncheck, in the image of the Dockerfile's
# Go build stage. CI and workstations run it the same way:
#
#   sh scripts/ci/go.sh
#
# Every step runs; the script fails at the end when one of them failed. The
# Postgres container and the network it creates are removed when it ends,
# also after a failure or an interrupt. GO_MODCACHE names a Docker volume to
# keep the Go module cache in between runs; without it the cache goes with
# the container.
set -eu

REPO=$(cd "$(dirname "$0")/../.." && pwd)
cd "$REPO"

GO_IMAGE=$(sed -n 's/^FROM \(--platform=[^ ]* \)\{0,1\}\(golang:[^ ]*\) AS build$/\2/p' Dockerfile)
[ -n "$GO_IMAGE" ] || { echo "ci/go: no golang build stage in the Dockerfile" >&2; exit 2; }
# The Postgres image of compose.yaml, tag and digest, so that the tests run
# against what the stack runs and Dependabot updates one place.
PG_IMAGE=$(sed -n 's/^ *image: *\(postgres:[^ ]*@sha256:[0-9a-f]\{64\}\)$/\1/p' compose.yaml | head -n 1)
[ -n "$PG_IMAGE" ] || { echo "ci/go: no digest-pinned postgres image in compose.yaml" >&2; exit 2; }
GOVULNCHECK=golang.org/x/vuln/cmd/govulncheck@v1.11.0

run=rdest-ci-go-$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')
cleanup() {
  # -v: the Postgres image declares a volume for its data directory.
  docker rm -f -v "$run-test" "$run-pg" > /dev/null 2>&1 || true
  docker network rm "$run" > /dev/null 2>&1 || true
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM HUP

docker network create "$run" > /dev/null
# -h 127.0.0.1: the server that initdb starts first listens on the socket
# only, so the check passes once the final server accepts TCP connections.
docker run -d --name "$run-pg" --network "$run" \
  -e POSTGRES_USER=test -e POSTGRES_PASSWORD=test -e POSTGRES_DB=test \
  --health-cmd 'pg_isready -h 127.0.0.1 -U test -d test' --health-interval 1s "$PG_IMAGE" > /dev/null
i=0
until [ "$(docker inspect -f '{{.State.Health.Status}}' "$run-pg")" = healthy ]; do
  i=$((i + 1))
  if [ "$i" -gt 90 ]; then
    docker logs "$run-pg"
    echo "ci/go: Postgres not healthy after 90 s" >&2
    exit 1
  fi
  sleep 1
done

set --
[ -z "${GO_MODCACHE:-}" ] || set -- -v "$GO_MODCACHE:/go/pkg/mod"
# shellcheck disable=SC2016 # expanded by the container's shell
docker run --rm --name "$run-test" --network "$run" -v "$REPO:/src" -w /src "$@" \
  -e GOFLAGS=-buildvcs=false -e GOVULNCHECK="$GOVULNCHECK" \
  -e TEST_DB_URL="postgres://test:test@$run-pg:5432/test?sslmode=disable" \
  "$GO_IMAGE" sh -uc '
failed=
step() { name=$1; shift; echo "== ci/go: $name"; "$@" || failed="$failed, $name"; }
gofmt_check() {
  files=$(gofmt -l .) || return 1
  [ -z "$files" ] || { echo "not gofmt-formatted:"; echo "$files"; return 1; }
}
step "go vet" go vet ./...
step gofmt gofmt_check
step "go test" go test -count=1 ./...
step govulncheck go run "$GOVULNCHECK" ./...
if [ -n "$failed" ]; then echo "ci/go: failed: ${failed#, }" >&2; exit 1; fi
echo "ci/go: all steps passed"
'
