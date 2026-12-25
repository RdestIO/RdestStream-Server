#!/bin/sh
# Runs in the final stage of the Dockerfile, after `apk add`. It lists the
# installed Alpine packages with their licences in DEST/alpine-packages.md
# and DEST/alpine-packages.tsv, and checks:
#   - every package licence against the allow-lists below;
#   - that every licence has its text in DEST (DEST/texts/ holds the files
#     of licenses/ in the repository), or is one whose text is the
#     package's own copyright notice;
#   - ffmpeg's own licence statement (ffmpeg -L) and its libraries;
#   - that every notice kept in the repository (DEST/texts/notices/<origin>/)
#     names, in its first line, the version of <origin> the image has.
# The last column of the TSV, the licence texts, tells
# scripts/image-sources.sh which packages need their own notice.
# Where apk's licence string is known to be wrong for the files in the
# image, APK_CORRECTED below gives the licence used instead.
#
#   sh image-licenses.sh DEST GATE SOURCE_IMAGE
#
# GATE strict: any finding fails the build (release builds). GATE warn: the
# findings are printed and the build goes on (all other builds).
# SOURCE_IMAGE: the image that publishes this image's corresponding source,
# or empty for a build outside the release workflow.
# Backticks in single-quoted strings are Markdown code spans.
# shellcheck disable=SC2016
set -eu

if [ $# -ne 3 ]; then
  echo "usage: sh image-licenses.sh DEST strict|warn SOURCE_IMAGE" >&2
  exit 2
fi
dest=$1 gate=$2 source_image=$3
case $gate in
  strict | warn) ;;
  *) echo "image-licenses: LICENSE_GATE must be strict or warn, not '$gate'" >&2; exit 2 ;;
esac

# Licence identifiers accepted for the Alpine packages of the image.
APK_ALLOW='0BSD AFL-2.1 Apache-2.0 BSD-2-Clause BSD-3-Clause BSD-3-Clause-Clear bzip2-1.0.6 FTL GPL-2.0-only GPL-2.0-or-later IJG ISC LGPL-2.0-or-later LGPL-2.1-only LGPL-2.1-or-later Libpng MIT MPL-1.1 MPL-2.0 X11 XFree86-1.1 Zlib'

# Packages whose licence string was reviewed by hand, as "package|licence
# exactly as apk prints it": strings with identifiers that are not on
# APK_ALLOW or are not valid SPDX. A changed string is a finding again.
APK_REVIEWED='aom-libs|BSD-2-Clause AND custom
glslang-libs|BSD-3-Clause AND BSD-2-Clause AND MIT AND Apache-2.0 AND GPL-3.0-or-later
libmd|BSD-3-Clause AND BSD-2-Clause AND ISC AND Beerware AND Public Domain
libssh|LGPL-2.1-or-later BSD-2-Clause
rav1e-libs|BSD-2-Clause custom
tdb-libs|LGPL-3.0-or-later
xz-libs|GPL-2.0-or-later AND 0BSD AND Public-Domain AND LGPL-2.1-or-later
zimg|WTFPL'

# Packages whose apk licence string does not describe the files in the
# image, as "package|licence exactly as apk prints it|licence of the
# files|reason". The licence of the files is what the table shows and the
# text check uses; a changed apk string is a finding until this is reviewed.
APK_CORRECTED='libgcc|GPL-2.0-or-later AND LGPL-2.1-or-later|GPL-3.0-or-later WITH GCC-exception-3.1|GCC'"'"'s runtime libraries are under GPL-3.0-or-later with the GCC Runtime Library Exception 3.1 (their source headers, COPYING.RUNTIME of gcc); apk'"'"'s string is that of the gcc source package
libgomp|GPL-2.0-or-later AND LGPL-2.1-or-later|GPL-3.0-or-later WITH GCC-exception-3.1|as libgcc
libstdc++|GPL-2.0-or-later AND LGPL-2.1-or-later|GPL-3.0-or-later WITH GCC-exception-3.1|as libgcc
libjxl|Apache-2.0|BSD-3-Clause|libjxl'"'"'s LICENSE is BSD-3-Clause; it also has a PATENTS file'

# Where the text of a licence is, relative to DEST: files, "notice" (the
# text is the package's own copyright notice and licence wording, in its
# source), "none" (no licence text), or "unknown".
texts_for() {
  case $1 in
    GPL-2.0-only | GPL-2.0-or-later) echo texts/GPL-2.0.txt ;;
    GPL-3.0-only | GPL-3.0-or-later) echo texts/GPL-3.0.txt ;;
    LGPL-2.0-only | LGPL-2.0-or-later) echo texts/LGPL-2.0.txt ;;
    LGPL-2.1-only | LGPL-2.1-or-later) echo texts/LGPL-2.1.txt ;;
    LGPL-3.0-only | LGPL-3.0-or-later) echo texts/LGPL-3.0.txt texts/GPL-3.0.txt ;;
    MPL-1.1) echo texts/MPL-1.1.txt ;;
    MPL-2.0) echo texts/MPL-2.0.txt ;;
    WTFPL) echo texts/WTFPL.txt ;;
    FTL) echo texts/FTL.txt ;;
    GCC-exception-3.1) echo texts/GCC-exception-3.1.txt ;;
    Apache-2.0) echo LICENSE ;;
    0BSD | AFL-2.1 | Beerware | BSD-2-Clause | BSD-3-Clause | BSD-3-Clause-Clear | bzip2-1.0.6 | custom | IJG | ISC | Libpng | MIT | X11 | XFree86-1.1 | Zlib) echo notice ;;
    Public-Domain) echo none ;;
    *) echo unknown ;;
  esac
}

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
findings=$tmp/findings
: > "$findings"
finding() { printf '%s\n' "$*" >> "$findings"; }

arch=$(apk --print-arch)
release=$(cat /etc/alpine-release)

# name|version|licence|origin|commit|repository, one line per package.
apk query --installed --fields name,version,license,origin,commit '*' > "$tmp/query"
# policy downloads the repository indexes into /var/cache/apk; the files it
# adds there are removed, so none stay in the image.
find /var/cache/apk -mindepth 1 -maxdepth 1 > "$tmp/cache-before" 2>/dev/null || :
# shellcheck disable=SC2046
apk policy $(apk info) > "$tmp/policy"
find /var/cache/apk -mindepth 1 -maxdepth 1 2>/dev/null | while IFS= read -r f; do
  grep -qxF -e "$f" "$tmp/cache-before" || rm -rf "$f"
done
awk '
  FILENAME ~ /policy$/ {
    if ($0 ~ /^[^ ].* policy:$/) { pkg = $1; next }
    if ($0 ~ /^    https?:\/\// && !(pkg in repo)) { n = split($1, a, "/"); repo[pkg] = a[n] }
    next
  }
  /^Name: / { name = substr($0, 7); version = lic = origin = commit = "" }
  /^Version: / { version = substr($0, 10) }
  /^License: / { lic = substr($0, 10) }
  /^Origin: / { origin = substr($0, 9) }
  /^Commit: / { commit = substr($0, 9) }
  /^$/ { if (name != "") rows[name] = version "|" lic "|" origin "|" commit; name = "" }
  END {
    if (name != "") rows[name] = version "|" lic "|" origin "|" commit
    for (n in rows) print n "|" rows[n] "|" repo[n]
  }' "$tmp/policy" "$tmp/query" | LC_ALL=C sort > "$tmp/pkgs"
[ -s "$tmp/pkgs" ] || finding "apk reported no installed packages"
awk -F'|' 'NF != 6 || $2 == "" || $3 == "" || $4 == "" || $5 == "" || $6 == "" { print }' "$tmp/pkgs" > "$tmp/incomplete"
while IFS= read -r row; do
  finding "package with a missing version, licence, origin, commit or repository: $row"
done < "$tmp/incomplete"

# ffmpeg: the licence of the build, as ffmpeg -L states it, and the same
# statement in each of its libraries.
ffmpeg_note=
if [ -x /usr/bin/ffmpeg ]; then
  /usr/bin/ffmpeg -hide_banner -L > "$tmp/ffmpeg-L" 2>&1 || finding "ffmpeg -L failed: $(head -n 3 "$tmp/ffmpeg-L")"
  ffmpeg_lic='' lib_string=''
  if grep -q 'GNU General Public License' "$tmp/ffmpeg-L" && grep -q 'either version 3 of the License' "$tmp/ffmpeg-L"; then
    ffmpeg_lic=GPL-3.0-or-later lib_string='license: GPL version 3 or later'
  elif grep -q 'GNU General Public License' "$tmp/ffmpeg-L" && grep -q 'either version 2 of the License' "$tmp/ffmpeg-L"; then
    ffmpeg_lic=GPL-2.0-or-later lib_string='license: GPL version 2 or later'
  elif grep -q 'GNU Lesser General Public License' "$tmp/ffmpeg-L" && grep -q 'either version 3 of the License' "$tmp/ffmpeg-L"; then
    ffmpeg_lic=LGPL-3.0-or-later lib_string='license: LGPL version 3 or later'
  elif grep -q 'GNU Lesser General Public License' "$tmp/ffmpeg-L" && grep -q 'either version 2.1 of the License' "$tmp/ffmpeg-L"; then
    ffmpeg_lic=LGPL-2.1-or-later lib_string='license: LGPL version 2.1 or later'
  else
    finding "ffmpeg -L names no licence this script knows: $(head -n 4 "$tmp/ffmpeg-L")"
  fi
  if [ -n "$ffmpeg_lic" ]; then
    for f in $(texts_for "$ffmpeg_lic"); do
      [ -f "$dest/$f" ] || finding "ffmpeg -L states $ffmpeg_lic: $dest/$f is missing"
    done
    libs=$(find /usr/lib -maxdepth 1 -type f \( -name 'libav*.so.*' -o -name 'libsw*.so.*' -o -name 'libpostproc.so.*' \) | LC_ALL=C sort)
    [ -n "$libs" ] || finding "ffmpeg is installed but no libav*/libsw* library was found"
    for l in $libs; do
      grep -qF -e "$lib_string" "$l" || finding "$l does not state \"$lib_string\" like ffmpeg -L"
    done
    ffmpeg_note="\`ffmpeg -L\` states $ffmpeg_lic for this build, and its libraries ($(for l in $libs; do printf '%s\n' "${l##*/}"; done | paste -sd ',' - | sed 's/,/, /g')) state the same (\"${lib_string#license: }\"); Alpine's licence string for the ffmpeg packages, \`$(awk -F'|' '$1 == "ffmpeg" { print $3 }' "$tmp/pkgs")\`, describes the source package, so the table lists the packages of origin ffmpeg with $ffmpeg_lic. The text of $ffmpeg_lic is \`$(texts_for "$ffmpeg_lic" | sed 's| |`, `|g')\`."
  fi
fi

# Licence check per package; the texts column of the table.
: > "$tmp/rows"
: > "$tmp/corrected"
while IFS='|' read -r name version lic origin commit repo; do
  # files: the licence of the files in the image (apk's unless corrected).
  files=$lic
  corr=$(printf '%s\n' "$APK_CORRECTED" | awk -F'|' -v n="$name" '$1 == n')
  if [ -n "$corr" ]; then
    if [ "$(printf '%s\n' "$corr" | cut -d'|' -f2)" = "$lic" ]; then
      files=$(printf '%s\n' "$corr" | cut -d'|' -f3)
      printf '%s|%s|%s|%s\n' "$name" "$lic" "$files" "$(printf '%s\n' "$corr" | cut -d'|' -f4-)" >> "$tmp/corrected"
    else
      finding "$name $version: apk's licence is now \"$lic\"; review its entry in APK_CORRECTED"
    fi
  elif [ "$origin" = ffmpeg ] && [ -n "${ffmpeg_lic:-}" ]; then
    files=$ffmpeg_lic
    printf '%s|%s|%s|%s\n' "$name" "$lic" "$files" 'as built: `ffmpeg -L` and its libraries state it (section ffmpeg)' >> "$tmp/corrected"
  fi
  if ! printf '%s\n' "$APK_REVIEWED" | grep -qxF -e "$name|$lic"; then
    for id in $(printf '%s\n' "$lic" | tr '()' '  '); do
      case $id in AND | OR | WITH) continue ;; esac
      case " $APK_ALLOW " in
        *" $id "*) ;;
        *) finding "$name $version is \"$lic\": $id is not on the allow-list"; break ;;
      esac
    done
  fi
  # "A OR B" needs one alternative covered, anything else all identifiers.
  ids=$(printf '%s\n' "$files" | sed 's/Public Domain/Public-Domain/g' | tr '()' '  ')
  case " $ids " in
    *' OR '*' AND '* | *' AND '*' OR '* | *' WITH '*) mode=all ;;
    *' OR '*) mode=any ;;
    *) mode=all ;;
  esac
  covered='' missing=''
  for id in $ids; do
    case $id in AND | OR | WITH) continue ;; esac
    t=$(texts_for "$id")
    ok=yes
    case $t in
      unknown) ok=no ;;
      notice | none) ;;
      *) for f in $t; do [ -f "$dest/$f" ] || ok=no; done ;;
    esac
    if [ "$ok" = yes ]; then
      case $t in
        none) ;;
        notice) covered="$covered notice" ;;
        *) covered="$covered $t" ;;
      esac
    else
      missing="$missing $id"
    fi
  done
  if [ -n "$missing" ] && { [ "$mode" = all ] || [ -z "$covered" ]; }; then
    finding "$name $version is \"$files\": no licence text for$missing"
  fi
  cell=$(for c in $covered; do echo "$c"; done | LC_ALL=C sort -u | sed 's|^notice$|own notice|; s|^texts/||; s|^LICENSE$|LICENSE (Apache-2.0)|' | paste -sd ',' - | sed 's/,/, /g')
  printf '%s|%s|%s|%s|%s|%s|%s|%s\n' "$name" "$version" "$lic" "$origin" "$commit" "$repo" "${cell:--}" "$files" >> "$tmp/rows"
done < "$tmp/pkgs"

# The first line of every file in licenses/notices/<origin>/ names the
# version of the package it was taken from ("... of <origin> <version>:").
# Another version in the image may have other notices: the files are made
# again from it. Alpine publishes new package versions without a change to
# this repository, so the build checks this before anything is pushed;
# scripts/image-sources.sh repeats the check.
for f in "$dest"/texts/notices/*/*; do
  [ -f "$f" ] || continue
  o=${f%/*} o=${o##*/} n=licenses/notices/$o/${f##*/}
  v=$(awk -v o="$o" 'NR == 1 { i = index($0, " of " o " "); if (i) { s = substr($0, i + length(o) + 5); sub(/:.*/, "", s); if (s !~ /[ \t]/) print s } exit }' "$f")
  if [ -z "$v" ]; then
    finding "$n does not name, in its first line, the version of $o it was taken from (\"... of $o <version>:\")"
    continue
  fi
  got=$(awk -F'|' -v o="$o" '$4 == o { v = $2; sub(/-r[0-9]+$/, "", v); print v }' "$tmp/pkgs" | LC_ALL=C sort -u | paste -sd ' ' -)
  [ -z "$got" ] || [ "$got" = "$v" ] ||
    finding "$o: the image has version $got, but $n was taken from $v; make the files of licenses/notices/$o/ again from $got: licenses/README.md#another-version-of-a-package-with-kept-notices"
done

nfind=$(grep -c . "$findings" || true)
if [ "$nfind" -eq 0 ]; then
  check="passed"
else
  check="$nfind finding(s), printed in the build log (gate: $gate)"
fi

{
  printf '# name\tversion\tlicense (apk)\torigin\tcommit\trepository\tarch\tlicense of the files\tlicense texts\n'
  awk -F'|' -v arch="$arch" '{ printf "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", $1, $2, $3, $4, $5, $6, arch, $8, $7 }' "$tmp/rows"
} > "$dest/alpine-packages.tsv"

{
  echo '# Alpine packages in this image'
  echo
  echo "Architecture \`$arch\`, Alpine Linux $release. Written during the image build by \`scripts/image-licenses.sh\` of RdestStream Server; also as \`alpine-packages.tsv\`. Licence check: $check."
  echo
  echo 'The RdestStream server (`/usr/local/bin/server`) is licensed under the Apache License 2.0 (`LICENSE`). It runs `ffmpeg` and `ffprobe` from the packages below as separate processes and does not link any of them. Each package is under its own licence, as listed.'
  echo
  echo '## Corresponding source'
  echo
  if [ -n "$source_image" ]; then
    echo "The corresponding source of these packages is published as the image \`$source_image\`: for every package its Alpine build recipe (APKBUILD and patches, from aports at the commit in the table) and the upstream source archives the recipe references, verified against the recipe's checksums; for a recipe whose \`prepare()\` runs \`cargo fetch\`, every Rust crate its \`Cargo.lock\` names, checked against the lock's sha256, which includes crates that are not compiled in; the licence, notice and patent files found at any depth of those archives and crates; and \`MANIFEST.tsv\`, mapping each package to its files. To copy it out (the bundle is the same for every platform):"
    echo
    echo '```sh'
    echo "docker create --platform linux/amd64 --name sources $source_image none"
    echo 'docker cp sources:/sources ./sources'
    echo 'docker rm sources'
    echo '```'
  else
    echo 'This image was not built by the release workflow of RdestStream Server, and no source bundle was published for it. A released image names its bundle here; `scripts/image-sources.sh` builds one for this image.'
  fi
  echo
  echo 'Each row links the APKBUILD the package was built from: `https://gitlab.alpinelinux.org/alpine/aports/-/raw/<commit>/<repository>/<origin>/APKBUILD`.'
  echo
  echo '## Licence texts and notices'
  echo
  echo 'The licence texts are in `texts/` next to this file; Apache-2.0 is `LICENSE`. "Own notice" marks licences whose text is each package'"'"'s own copyright notice and licence wording (MIT, BSD, ISC, Zlib and similar). For "A OR B", the text of one alternative is enough.'
  kept=$(find "$dest/texts/notices" -mindepth 1 -maxdepth 1 -type d 2>/dev/null | sed 's|.*/||' | LC_ALL=C sort | paste -sd ',' - | sed 's/,/, /g')
  if [ -n "$kept" ]; then
    echo
    echo "\`texts/notices/<origin>/\` holds notices copied from the source files of packages whose upstream archives contain no licence, notice or patent file: $kept."
  fi
  echo
  if [ -n "$source_image" ]; then
    echo 'The tagged release image carries the licence, notice and patent files found at any depth of the upstream archives of every package that has such files (third-party code inside a package included) and of the crates in the source bundle, which include crates that are not compiled in, in `packages/<origin>/<archive>/` next to this file, added from the source bundle as its top layer. The untagged build it is layered on, named in the description of the source image, does not.'
  else
    echo 'This image has no `packages/` directory next to this file: the release workflow adds the licence, notice and patent files found at any depth of the upstream archives of every package that has such files and of the crates in the source bundle to released images only. For this image, `scripts/image-sources.sh` extracts the same files into `licenses/` of the bundle it builds.'
  fi
  echo
  echo 'The licence column is Alpine'"'"'s package metadata, set per source package, except for the corrections below.'
  if [ -s "$tmp/corrected" ]; then
    echo
    echo '| Package | Licence (apk) | Licence of the files | Reason |'
    echo '|---|---|---|---|'
    awk -F'|' '{ printf "| %s | %s | %s | %s |\n", $1, $2, $3, $4 }' "$tmp/corrected"
  fi
  echo
  if [ -n "$ffmpeg_note" ]; then
    echo '## ffmpeg'
    echo
    echo "$ffmpeg_note"
    echo
  fi
  echo '## Packages'
  echo
  echo '| Package | Version | Licence | Licence texts | Recipe: repository/origin at aports commit |'
  echo '|---|---|---|---|---|'
  awk -F'|' '{ printf "| %s | %s | %s | %s | [%s/%s at %s](https://gitlab.alpinelinux.org/alpine/aports/-/raw/%s/%s/%s/APKBUILD) |\n", $1, $2, $8, $7, $6, $4, substr($5, 1, 12), $5, $6, $4 }' "$tmp/rows"
} > "$dest/alpine-packages.md"

if [ "$nfind" -ne 0 ]; then
  if [ "$gate" = strict ]; then
    sed 's/^/image-licenses: /' "$findings" >&2
    echo "image-licenses: $nfind finding(s); the build fails because LICENSE_GATE=strict" >&2
    exit 1
  fi
  sed 's/^/image-licenses: warning: /' "$findings" >&2
fi
echo "image-licenses: $(grep -c . "$tmp/rows") packages, licence check $check" >&2
