#!/bin/sh
# Developer Certificate of Origin check: every commit in BASE..HEAD must
# carry a "Signed-off-by:" trailer that equals its author, "Name <email>",
# as `git commit -s` writes it. Co-authors need no sign-off.
#
# A two-parent merge is skipped when it only merges its parents; when its
# result differs from the automatic merge (a conflict resolution or other
# edits, as `git show --remerge-diff` shows them), it is checked like any
# commit. git without --remerge-diff (before 2.36) fails the check. Merges
# of more than two parents are always checked: remerge-diff skips them.
#
#   sh scripts/dco-check.sh BASE HEAD
#
# Output goes through printf '%s', author names are printed without control
# characters (CR included), and every line starts with fixed text, so an
# author is never read as a format or as a workflow command (::…); subjects
# are not printed. scripts/dco-check-test.sh tests it.
set -eu

if [ $# -ne 2 ]; then
  echo "usage: sh scripts/dco-check.sh BASE HEAD" >&2
  exit 2
fi

short() { git show -s --format=%h "$1"; }

commits=$(git rev-list --no-merges --reverse "$1..$2")
for m in $(git rev-list --merges --max-parents=2 --reverse "$1..$2"); do
  if ! d=$(git show --remerge-diff --format= "$m"); then
    printf 'merge %s: git show --remerge-diff failed; this check needs git 2.36 or later.\n' "$(short "$m")"
    exit 2
  fi
  [ -z "$d" ] || commits="$commits $m"
done
commits="$commits $(git rev-list --min-parents=3 --reverse "$1..$2")"

failed=0 n=0
for c in $commits; do
  n=$((n + 1))
  author=$(git show -s --format='%an <%ae>' "$c")
  if ! git show -s --format='%(trailers:key=Signed-off-by,valueonly,unfold)' "$c" | grep -qxF -e "$author"; then
    printf 'commit %s: no Signed-off-by: %s\n' "$(short "$c")" "$(printf '%s' "$author" | LC_ALL=C tr -d '\000-\037\177')"
    failed=1
  fi
done
if [ "$failed" -ne 0 ]; then
  printf '%s\n' "Sign off every commit with the author's name and e-mail (git commit -s); see CONTRIBUTING.md."
  exit 1
fi
printf 'Signed-off-by present on %s commit(s).\n' "$n"
