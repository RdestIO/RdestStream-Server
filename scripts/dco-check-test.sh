#!/bin/sh
# Tests scripts/dco-check.sh on throwaway repositories under a temporary
# directory. CI runs it with sh (dash on Ubuntu), the shell the check runs
# under; DCO_SH picks another shell.
#
#   sh scripts/dco-check-test.sh
set -eu

check=$(cd "$(dirname "$0")" && pwd)/dco-check.sh
shell=${DCO_SH:-sh}
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
failures=0

cd "$tmp"
git -c init.defaultBranch=main init -q repo
cd repo
c() { # name email message...
  n=$1 e=$2
  shift 2
  for m in "$@"; do set -- "$@" -m "$m"; shift; done
  git -c user.name="$n" -c user.email="$e" commit -q --allow-empty "$@"
}
c Base base@example.com base
base=$(git rev-parse HEAD)
branch() { git switch -q -C "$1" "$base"; }

# expect NAME EXIT [ARG...]: runs the check (default arguments: base HEAD),
# compares its exit status, and fails when any output line, also split at
# carriage returns, starts with "::" (a workflow command), or the output
# holds a control character other than a newline.
expect() {
  name=$1 want=$2
  shift 2
  [ $# -gt 0 ] || set -- "$base" HEAD
  set +e
  out=$("$shell" "$check" "$@" 2>&1)
  got=$?
  set -e
  if [ "$got" -ne "$want" ]; then
    printf 'FAIL %s: exit %s, expected %s\n' "$name" "$got" "$want"
    printf '%s\n' "$out" | LC_ALL=C tr -d '\001-\011\013-\037\177' | sed 's/^/     | /'
    failures=$((failures + 1))
  elif printf '%s\n' "$out" | tr '\r' '\n' | grep -q '^::'; then
    printf 'FAIL %s: output line starts with "::"\n' "$name"
    printf '%s\n' "$out" | LC_ALL=C tr -d '\001-\011\013-\037\177' | sed 's/^/     | /'
    failures=$((failures + 1))
  elif [ "$out" != "$(printf '%s' "$out" | LC_ALL=C tr -d '\001-\011\013-\037\177')" ]; then
    printf 'FAIL %s: output holds a control character\n' "$name"
    failures=$((failures + 1))
  else
    printf 'ok   %s (exit %s)\n' "$name" "$got"
  fi
}

branch signed
c Ann ann@example.com one 'Signed-off-by: Ann <ann@example.com>'
expect 'signed commit' 0

branch unsigned
c Ann ann@example.com one
expect 'unsigned commit' 1

branch other
c Ann ann@example.com one 'Signed-off-by: Bob <bob@example.com>'
expect 'sign-off by someone else' 1

branch middle
c Ann ann@example.com a 'Signed-off-by: Ann <ann@example.com>'
c Ann ann@example.com b
c Ann ann@example.com c 'Signed-off-by: Ann <ann@example.com>'
expect 'three commits, middle unsigned' 1

branch body
c Ann ann@example.com one 'Signed-off-by: Ann <ann@example.com> is in this paragraph' 'More text.'
expect 'sign-off in the body, not a trailer' 1

branch case
c Ann ann@example.com one 'Signed-off-by: Ann <Ann@Example.com>'
expect 'e-mail differs in case' 1

branch coauthor
c Ann ann@example.com one 'Co-authored-by: Bob <bob@example.com>
Signed-off-by: Ann <ann@example.com>'
expect 'co-author without sign-off' 0

branch side
c Ann ann@example.com side 'Signed-off-by: Ann <ann@example.com>'
branch merge
c Ann ann@example.com main-side 'Signed-off-by: Ann <ann@example.com>'
git -c user.name=Merger -c user.email=merger@example.com merge -q --no-ff -m 'Merge side' side
expect 'unsigned merge of signed commits' 0

branch empty
expect 'empty range' 0

expect 'wrong argument count' 2 "$base"

branch subject
c Ann ann@example.com 'subj \n::error title=x::injected \c tail'
expect 'unsigned, subject with \n::error' 1

branch author
c 'Eve \n::warning::from-author' eve@example.com one
expect 'unsigned, author with \n::warning' 1

branch dash-e
c -eMallory m@example.com one 'Signed-off-by: Mallory <m@example.com>'
expect 'author "-eMallory", sign-off by Mallory' 1

branch dash-e-signed
c -eMallory m@example.com one 'Signed-off-by: -eMallory <m@example.com>'
expect 'author "-eMallory", own sign-off' 0

cr=$(printf '\r')
branch cr-name
c "Eve${cr}::warning::x z" eve@example.com one
expect 'unsigned, author name with CR::warning' 1

branch cr-email
c Mal "m${cr}::error::x@example.com" one
expect 'unsigned, author e-mail with CR::error' 1

# Merges with changes of their own: a file added while merging.
branch side2
c Ann ann@example.com side 'Signed-off-by: Ann <ann@example.com>'
branch evil
c Ann ann@example.com main-side 'Signed-off-by: Ann <ann@example.com>'
git -c user.name=Merger -c user.email=merger@example.com merge -q --no-ff --no-commit side2 >/dev/null 2>&1
echo added > added
git add added
git -c user.name=Merger -c user.email=merger@example.com commit -q -m 'Merge side2'
expect 'unsigned merge that adds a file' 1

branch evil-signed
c Ann ann@example.com main-side 'Signed-off-by: Ann <ann@example.com>'
git -c user.name=Merger -c user.email=merger@example.com merge -q --no-ff --no-commit side2 >/dev/null 2>&1
echo added > added
git add added
git -c user.name=Merger -c user.email=merger@example.com commit -q -m 'Merge side2' -m 'Signed-off-by: Merger <merger@example.com>'
expect 'signed merge that adds a file' 0

# A pull request of one merge commit whose second parent is an ancestor of
# its first, adding a file: no non-merge commit in the range.
branch bypass
c Ann ann@example.com second 'Signed-off-by: Ann <ann@example.com>'
second=$(git rev-parse HEAD)
echo added > added
git add added
tree=$(git write-tree)
git reset -q --hard
bypass=$(git -c user.name=Merger -c user.email=merger@example.com commit-tree -p "$second" -p "$base" -m 'Merge' "$tree")
expect 'single merge commit adding a file, parent and grandparent' 1 "$second" "$bypass"

branch octo-a
c Ann ann@example.com a 'Signed-off-by: Ann <ann@example.com>'
branch octo-b
c Ann ann@example.com b 'Signed-off-by: Ann <ann@example.com>'
branch octopus
c Ann ann@example.com c 'Signed-off-by: Ann <ann@example.com>'
git -c user.name=Merger -c user.email=merger@example.com merge -q --no-ff -m 'Merge a and b' octo-a octo-b >/dev/null 2>&1
expect 'unsigned octopus merge of signed commits' 1

# git without --remerge-diff: a range with a merge cannot be checked.
mkdir "$tmp/oldgit"
realgit=$(command -v git)
cat > "$tmp/oldgit/git" <<EOF
#!/bin/sh
for a in "\$@"; do
  if [ "\$a" = --remerge-diff ]; then echo "fatal: unrecognized argument: --remerge-diff" >&2; exit 128; fi
done
exec "$realgit" "\$@"
EOF
chmod +x "$tmp/oldgit/git"
saved_path=$PATH
PATH=$tmp/oldgit:$PATH
git switch -q merge
expect 'git without --remerge-diff, range with a merge' 2
git switch -q signed
expect 'git without --remerge-diff, no merge' 0
PATH=$saved_path

if [ "$failures" -ne 0 ]; then
  printf '%s case(s) failed\n' "$failures"
  exit 1
fi
printf 'all cases passed (%s)\n' "$shell"
