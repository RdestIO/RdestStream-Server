#!/bin/sh
# Static analysis of the Go code with staticcheck and gosec, in the image of
# the Dockerfile's Go build stage. Fails on a finding that
# scripts/go-lint-baseline.tsv does not list, on a baseline line without a
# reason, and on a "#nosec" comment without a reason on the same line.
#
#   sh scripts/go-lint.sh             check
#   sh scripts/go-lint.sh --current   print the findings as baseline lines
#                                     with an empty reason column
#
# Baseline columns, tab-separated: tool, rule, file, message, reason. A
# finding matches on the first four, not on its line number, so edits
# elsewhere in the file keep it matched; the same finding twice in one file
# needs two lines. GO_LINT_MODCACHE names a Docker volume to keep the Go
# module cache in between runs; without it the cache lives and goes with the
# container.
set -eu

STATICCHECK=honnef.co/go/tools/cmd/staticcheck@v0.8.2
GOSEC=github.com/securego/gosec/v2/cmd/gosec@v2.30.0

REPO=$(cd "$(dirname "$0")/.." && pwd)
mode=check
case ${1:-} in
  '') ;;
  --current) mode=current ;;
  *) echo "usage: sh scripts/go-lint.sh [--current]" >&2; exit 2 ;;
esac
GO_IMAGE=$(sed -n 's/^FROM \(--platform=[^ ]* \)\{0,1\}\(golang:[^ ]*\) AS build$/\2/p' "$REPO/Dockerfile")
[ -n "$GO_IMAGE" ] || { echo "go-lint: no golang build stage in the Dockerfile" >&2; exit 2; }

set --
[ -z "${GO_LINT_MODCACHE:-}" ] || set -- -v "$GO_LINT_MODCACHE:/go/pkg/mod"
# shellcheck disable=SC2016 # expanded by the container's shell
exec docker run --rm -v "$REPO:/src:ro" -w /src "$@" \
  -e GOFLAGS=-buildvcs=false -e MODE="$mode" -e STATICCHECK="$STATICCHECK" -e GOSEC="$GOSEC" \
  "$GO_IMAGE" sh -euc '
t=$(mktemp -d)
go install "$STATICCHECK"
go install "$GOSEC"
# Both tools exit 1 when they report findings; anything else is an error.
st=0
staticcheck -f text ./... > "$t/staticcheck" 2> "$t/staticcheck.err" || st=$?
[ "$st" -le 1 ] || { cat "$t/staticcheck.err" >&2; echo "go-lint: staticcheck failed (exit $st)" >&2; exit 2; }
st=0
gosec -quiet -fmt golint ./... > "$t/gosec" 2> "$t/gosec.err" || st=$?
[ "$st" -le 1 ] || { cat "$t/gosec.err" >&2; echo "go-lint: gosec failed (exit $st)" >&2; exit 2; }
# Anything on gosec'"'"'s stderr (a package that does not compile, for one) is
# an error.
if [ -s "$t/gosec.err" ]; then cat "$t/gosec.err" >&2; echo "go-lint: gosec reported errors" >&2; exit 2; fi

# staticcheck: path:line:col: message (CODE)
# gosec:       /src/path:line:col: [CWE-n] message (Rule:Gnnn, Severity:..., Confidence:...)
{
  awk -v OFS="\t" "match(\$0, / \\([A-Za-z0-9-]+\\)\$/) {
      code = substr(\$0, RSTART + 2, RLENGTH - 3); rest = substr(\$0, 1, RSTART - 1); sub(/ +\$/, \"\", rest)
      i = index(rest, \":\"); file = substr(rest, 1, i - 1); msg = substr(rest, i + 1); sub(/^[0-9]+:[0-9]+: /, \"\", msg)
      print \"staticcheck\", code, file, msg; next }
    { print \"unparsed staticcheck line: \" \$0 > \"/dev/stderr\"; bad = 1 }
    END { exit bad }" "$t/staticcheck"
  awk -v OFS="\t" "match(\$0, / \\(Rule:G[0-9]+, /) {
      rule = substr(\$0, RSTART + 7, RLENGTH - 9); line = substr(\$0, 1, RSTART - 1)
      i = index(line, \":\"); file = substr(line, 1, i - 1); sub(/^\\/src\\//, \"\", file)
      msg = substr(line, i + 1); sub(/^[0-9]+:[0-9]+: /, \"\", msg); sub(/^\\[CWE-[0-9]+\\] /, \"\", msg)
      print \"gosec\", rule, file, msg; next }
    { print \"unparsed gosec line: \" \$0 > \"/dev/stderr\"; bad = 1 }
    END { exit bad }" "$t/gosec"
} | LC_ALL=C sort > "$t/current"

if [ "$MODE" = current ]; then
  sed "s/\$/\t/" "$t/current"
  exit 0
fi

rc=0
awk -F "\t" "NF != 5 || \$5 == \"\" { print \"scripts/go-lint-baseline.tsv:\" NR \": want 5 tab-separated columns, the last a reason\"; bad = 1 } END { exit bad }" \
  scripts/go-lint-baseline.tsv >&2 || rc=1
cut -f 1-4 scripts/go-lint-baseline.tsv | LC_ALL=C sort > "$t/baseline"
LC_ALL=C comm -23 "$t/current" "$t/baseline" > "$t/new"
LC_ALL=C comm -13 "$t/current" "$t/baseline" > "$t/gone"
if [ -s "$t/new" ]; then
  echo "go-lint: findings not in scripts/go-lint-baseline.tsv (fix them in the code: the baseline only shrinks, and a suppression needs a reason a maintainer approved, see AGENTS.md):" >&2
  sed "s/^/  /" "$t/new" >&2
  rc=1
fi
if [ -s "$t/gone" ]; then
  echo "go-lint: baseline lines no longer found (remove them):" >&2
  sed "s/^/  /" "$t/gone" >&2
fi
find . -name "*.go" -not -path "./web/node_modules/*" -exec grep -Hn "#nosec" {} + > "$t/nosec" || true
if grep -v "#nosec G[0-9][0-9]* -- [^ ]" "$t/nosec" > "$t/nosec.bad"; then
  echo "go-lint: #nosec without a rule and a reason (#nosec Gnnn -- reason):" >&2
  sed "s/^/  /" "$t/nosec.bad" >&2
  rc=1
fi
[ "$rc" = 0 ] && echo "go-lint: $(wc -l < "$t/current") findings, all in the baseline"
exit "$rc"
'
