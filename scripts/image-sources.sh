#!/bin/sh
# Builds the corresponding-source bundle of the Alpine packages in a built
# server image, from the package list the image carries
# (/licenses/alpine-packages.tsv, written by scripts/image-licenses.sh).
#
#   sh scripts/image-sources.sh OUTDIR IMAGE PLATFORM...
#   sh scripts/image-sources.sh /tmp/sources ghcr.io/rdestio/rdeststream-server@sha256:... linux/amd64,linux/arm64
#
# Platforms are separate arguments or comma-separated. OUTDIR must not exist
# or be empty. ALPINE_IMAGE names the image the bundle is built in (default:
# the Dockerfile's runtime base, pinned by digest, for an image of its
# Alpine release). For every package of the image, on every platform given, the
# bundle holds:
#   recipes/<repository>/<origin>/<commit>/  the aports directory the package
#       was built from (APKBUILD, patches, other local files);
#   distfiles/  the upstream source archives the recipe references, for
#       every package, each verified against the recipe's sha512sums by
#       abuild;
#   crates/  for a recipe whose prepare() runs `cargo fetch`, every crate
#       its Cargo.lock names (the lock next to each manifest it fetches for,
#       in the unpacked source): a superset of the crates compiled in, dev,
#       build and other-platform crates included; downloaded from crates.io
#       and checked against the lock's sha256;
#   licenses/<origin>/<archive>/  the licence, notice and patent files found
#       at any depth of the upstream archives of every package that has such
#       files and of the crates above, readable by anyone; the release
#       workflow adds this directory to the released image as
#       /licenses/packages/;
#   MANIFEST.tsv  package, version, licence, architectures, origin, commit,
#       kind and path of every file, with its sha512;
#   SHA512SUMS, README.md.
#
# The script fails when a recipe, a source or a crate cannot be obtained, a
# checksum differs, a recipe's version is not the package's, a recipe uses
# the network while building in a way the script does not collect (see
# NET_REVIEWED), or a package whose licence text is its own notice (MIT,
# BSD, ...) has none in the bundle or the image (see NO_NOTICE). Everything
# runs in Docker; network access to gitlab.alpinelinux.org,
# distfiles.alpinelinux.org, static.crates.io and the upstream download
# sites is needed.
set -eu

# Recipes with "net" in options= that fetch nothing the package is built
# from, as "origin|reason". Every other recipe with "net" must run
# `cargo fetch` (its crates are collected) or the script fails. An entry
# for an origin the image lacks, or whose recipe has no "net", fails too.
NET_REVIEWED='busybox|options="net" is for check(), the test suite; prepare() and build() fetch nothing'

# Origins under a licence whose text is the package's own notice, for which
# no notice exists in any of their sources, as "origin|reason"; listed in
# the bundle's README. Every other such origin needs licence files in its
# archives or a notice kept in licenses/notices/<origin>/ of this
# repository (/licenses/texts/notices/ in the image). An entry for an
# origin the image lacks, or that has notice files, fails the script.
NO_NOTICE='alpine-base|MIT in Alpine'"'"'s metadata; its recipe writes the files of alpine-release itself, and neither the recipe nor the aports repository has a copyright notice or licence file
alpine-keys|MIT in Alpine'"'"'s metadata; it holds the public keys that sign Alpine'"'"'s packages, from its recipe directory, and neither they, the recipe nor the aports repository has a copyright notice or licence file'

die() {
  echo "image-sources: $*" >&2
  exit 1
}

[ $# -ge 3 ] || { echo "usage: sh scripts/image-sources.sh OUTDIR IMAGE PLATFORM..." >&2; exit 2; }
out=$1 image=$2
shift 2
platforms=$(printf '%s ' "$@" | tr ',' ' ')
if [ -e "$out" ] && [ -n "$(ls -A "$out")" ]; then die "$out is not empty"; fi
mkdir -p "$out"
out=$(cd "$out" && pwd)

TMP=$(mktemp -d)
cid=
cleanup() {
  if [ -n "$cid" ]; then docker rm "$cid" >/dev/null 2>&1 || true; fi
  rm -rf "$TMP"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM
mkdir "$TMP/in"

# The package list of each platform, read from the image without running it.
release=
: > "$TMP/in/images"
printf '%s\n' "$image" > "$TMP/in/ref"
for p in $platforms; do
  case $p in
    linux/amd64) arch=x86_64 ;;
    linux/arm64) arch=aarch64 ;;
    *) die "unsupported platform $p" ;;
  esac
  # An image pulled here is removed again: the classic image store keeps one
  # platform per reference and refuses to pull the next one by the same
  # digest. A local image is left alone.
  pulled=no
  docker image inspect "$image" >/dev/null 2>&1 || pulled=yes
  cid=$(docker create --platform "$p" "$image")
  docker cp "$cid:/licenses/alpine-packages.tsv" "$TMP/in/$arch.tsv" ||
    die "$image ($p) has no /licenses/alpine-packages.tsv"
  docker cp "$cid:/etc/alpine-release" "$TMP/in/$arch.release"
  docker cp "$cid:/licenses/texts/notices" "$TMP/in/notices.$arch" 2>/dev/null || mkdir "$TMP/in/notices.$arch"
  printf '%s\t%s\n' "$p" "$(docker inspect -f '{{.Image}}' "$cid")" >> "$TMP/in/images"
  docker rm "$cid" >/dev/null
  cid=
  if [ "$pulled" = yes ]; then docker image rm "$image" >/dev/null; fi
  got=$(awk -F'\t' '!/^#/ { print $7 }' "$TMP/in/$arch.tsv" | sort -u)
  [ "$got" = "$arch" ] || die "$image ($p): package list is for '$got', expected $arch"
  r=$(cat "$TMP/in/$arch.release")
  [ -z "$release" ] || [ "$release" = "$r" ] || die "platforms differ in Alpine release: $release, $r"
  release=$r
done
grep -hv '^#' "$TMP/in"/*.tsv > "$TMP/in/packages.tsv"
[ -s "$TMP/in/packages.tsv" ] || die "empty package lists"

cat > "$TMP/sources.sh" <<'EOF'
# Backticks in single-quoted strings are Markdown code spans.
# shellcheck disable=SC2016
set -eu
die() { echo "image-sources: $*" >&2; exit 1; }
apk add --quiet --no-cache abuild tar xz zstd bzip2 lzip unzip >/dev/null
mirror=https://distfiles.alpinelinux.org/distfiles/v${RELEASE%.*}
srcdest=/work/srcdest
mkdir -p "$srcdest" /work/tmp /work/crates /out/recipes /out/distfiles /out/licenses
tab=$(printf '\t')
listed() { printf '%s\n' "$1" | cut -d'|' -f1 | grep -qxF -e "$2"; }

# crates REPO ORIGIN COMMIT DIR: the crates.io crates of a recipe whose
# prepare() runs `cargo fetch`, as the Cargo.lock in the unpacked source
# (DIR/src) names them: the lock next to each manifest fetched for
# (--manifest-path, default Cargo.toml), or the one at the top of the source
# for a workspace member. Each is checked against the lock's sha256, which
# is also what cargo checks.
crates() {
  # shellcheck disable=SC1091,SC2154,SC2034
  b=$(cd "$4" && (set +eu; srcdir=$4/src; CARCH=$(apk --print-arch); . ./APKBUILD >/dev/null 2>&1; printf '%s' "${builddir:-$srcdir/$pkgname-$pkgver}"))
  grep '^[[:space:]]*cargo fetch' "$4/APKBUILD" | tr -d '"' > /work/tmp/fetches
  : > /work/tmp/locks
  while IFS= read -r line; do
    case $line in *\\) die "$1/$2: its \`cargo fetch\` line continues on the next line, and this script reads --manifest-path from one line" ;; esac
    m=$(printf '%s\n' "$line" | sed -n 's/.*--manifest-path[= ]\([^ ]*\).*/\1/p')
    m=${m:-Cargo.toml}
    m=${m#\$builddir/}
    m=${m#\$\{builddir\}/}
    case $m in *'$'* | /*) die "$1/$2: cannot tell the manifest of \"$line\"" ;; esac
    if [ -f "$b/${m%Cargo.toml}Cargo.lock" ]; then
      echo "${m%Cargo.toml}Cargo.lock" >> /work/tmp/locks
    elif [ -f "$b/Cargo.lock" ]; then
      echo Cargo.lock >> /work/tmp/locks
    else
      die "$1/$2: no Cargo.lock for $m in its source, so the crates it builds against cannot be told"
    fi
  done < /work/tmp/fetches
  [ -s /work/tmp/locks ] || die "$1/$2: no \`cargo fetch\` line in its APKBUILD"
  : > /work/tmp/lockcrates
  sort -u /work/tmp/locks > /work/tmp/locks.u
  while read -r lock; do
    awk -v lock="$lock" '
      function val(s) { sub(/^[a-z]+ = "/, "", s); sub(/"$/, "", s); return s }
      function flush() { if (inpkg && source != "") print name "\t" version "\t" source "\t" checksum "\t" lock; inpkg = 0 }
      /^\[\[package\]\]$/ { flush(); inpkg = 1; name = version = source = checksum = ""; next }
      /^\[/ { flush(); next }
      inpkg && /^name = "/ { name = val($0) }
      inpkg && /^version = "/ { version = val($0) }
      inpkg && /^source = "/ { source = val($0) }
      inpkg && /^checksum = "/ { checksum = val($0) }
      END { flush() }' "$b/$lock" >> /work/tmp/lockcrates
  done < /work/tmp/locks.u
  nc=0
  while IFS="$tab" read -r name version source checksum lock; do
    case $source in
      registry+https://github.com/rust-lang/crates.io-index | sparse+https://index.crates.io/) ;;
      *) die "$1/$2: crate $name $version in $lock comes from $source, which this script does not fetch" ;;
    esac
    [ -n "$checksum" ] || die "$1/$2: crate $name $version has no checksum in $lock"
    f=/work/crates/$name-$version.crate
    if [ ! -f "$f" ]; then
      # crates.io's download URL, as cargo builds it from the index's "dl".
      n=0
      until wget -q -T 120 -O "$f.part" "https://static.crates.io/crates/$name/$version/download" < /dev/null; do
        n=$((n + 1))
        [ "$n" -lt 3 ] || die "$1/$2: cannot fetch crate $name $version"
        sleep 10
      done
      mv "$f.part" "$f"
    fi
    [ "$(sha256sum "$f" | cut -d' ' -f1)" = "$checksum" ] || die "$1/$2: crate $name $version does not match the sha256 in $lock"
    printf '%s\t%s\t%s\tcrate\t%s\n' "$1" "$2" "$3" "${f##*/}" >> /work/files
    nc=$((nc + 1))
  done < /work/tmp/lockcrates
  printf '%s/%s: %s crates from %s, sha256 verified\n' "$1" "$2" "$nc" "$(paste -sd ' ' /work/tmp/locks.u)" >&2
}

# One line per package and platform: name version licence origin commit repo
# arch, licence of the files, licence texts (column 9, read by the notice
# check below).
awk -F'\t' 'NF < 9 { bad = 1 } END { exit bad }' /in/packages.tsv ||
  die "the image's package list has no licence texts column (column 9); build the image from this repository"
# The first line of every file in licenses/notices/<origin>/ names the
# version of the package it was taken from ("... of <origin> <version>:").
# Another version in the image may have other notices: the files must be
# made again from it. scripts/image-licenses.sh checks this during the image
# build, so in a release this repeat finds nothing.
for f in /in/notices.*/*/*; do
  [ -f "$f" ] || continue
  a=${f#/in/notices.} a=${a%%/*} o=${f%/*} o=${o##*/} n=licenses/notices/$o/${f##*/}
  v=$(awk -v o="$o" 'NR == 1 { i = index($0, " of " o " "); if (i) { s = substr($0, i + length(o) + 5); sub(/:.*/, "", s); if (s !~ /[ \t]/) print s } exit }' "$f")
  [ -n "$v" ] || die "$n does not name, in its first line, the version of $o it was taken from (\"... of $o <version>:\")"
  got=$(awk -F'\t' -v o="$o" -v a="$a" '$4 == o && $7 == a { v = $2; sub(/-r[0-9]+$/, "", v); print v }' /in/packages.tsv | sort -u | paste -sd ' ' -)
  [ -z "$got" ] || [ "$got" = "$v" ] ||
    die "$o ($a): the image has version $got, but $n was taken from $v; make the files of licenses/notices/$o/ again from $got: licenses/README.md#another-version-of-a-package-with-kept-notices"
done
# Origins: repo origin commit archs
awk -F'\t' '
  {
    key = $6 "\t" $4 "\t" $5
    if (!(key in archs)) { order[++n] = key; archs[key] = $7 }
    else if (index("," archs[key] ",", "," $7 ",") == 0) archs[key] = archs[key] "," $7
  }
  END { for (i = 1; i <= n; i++) print order[i] "\t" archs[order[i]] }
' /in/packages.tsv | LC_ALL=C sort > /work/origins

: > /work/files
: > /work/kept
: > /work/net-reviewed-seen
while IFS="$tab" read -r repo origin commit archs; do
  dir=/out/recipes/$repo/$origin/$commit
  archive=/work/tmp/recipe.tar.gz
  n=0
  until wget -q -T 120 -O "$archive" "https://gitlab.alpinelinux.org/alpine/aports/-/archive/$commit/aports-$commit.tar.gz?path=$repo/$origin" < /dev/null; do
    n=$((n + 1))
    [ "$n" -lt 3 ] || die "$repo/$origin: cannot fetch the aports directory at $commit"
    sleep 10
  done
  mkdir -p "$dir"
  tar -xzf "$archive" -C "$dir" --strip-components=3 || die "$repo/$origin: aports archive at $commit is not a tar archive"
  rm -f "$archive"
  [ -f "$dir/APKBUILD" ] || die "$repo/$origin: no APKBUILD at $commit"
  # The recipe must be the one of the packages' version.
  # shellcheck disable=SC1091,SC2154,SC2034
  v=$(cd "$dir" && (set +eu; CARCH=$(apk --print-arch); . ./APKBUILD >/dev/null 2>&1; printf '%s-r%s' "$pkgver" "$pkgrel"))
  awk -F'\t' -v r="$repo" -v o="$origin" -v c="$commit" '$6 == r && $4 == o && $5 == c { print $2 }' /in/packages.tsv | sort -u > /work/tmp/versions
  [ "$(cat /work/tmp/versions)" = "$v" ] || die "$repo/$origin at $commit is $v, the image has $(tr '\n' ' ' < /work/tmp/versions)"
  # A recipe that uses the network while building ("net" in options=) may
  # build from code outside source=.
  # shellcheck disable=SC1091,SC2154,SC2034
  opts=$(cd "$dir" && (set +eu; CARCH=$(apk --print-arch); . ./APKBUILD >/dev/null 2>&1; printf '%s' "$options"))
  phases='fetch verify'
  case " $opts " in
    *' net '*)
      if grep -q '^[[:space:]]*cargo fetch' "$dir/APKBUILD"; then
        phases='fetch verify unpack'
      elif listed "$NET_REVIEWED" "$origin"; then
        echo "$origin" >> /work/net-reviewed-seen
      else
        die "$repo/$origin: its recipe uses the network while building (options=\"$opts\") and does not run \`cargo fetch\`; collect what it fetches, or add it to NET_REVIEWED with the reason"
      fi ;;
  esac
  for arch in $(echo "$archs" | tr ',' ' '); do
    # shellcheck disable=SC2086
    if ! (cd "$dir" && SRCDEST=$srcdest DISTFILES_MIRROR=$mirror CHOST=$arch abuild -F $phases) < /dev/null > /work/tmp/abuild.log 2>&1; then
      tail -n 20 /work/tmp/abuild.log >&2
      die "$repo/$origin ($arch): a source could not be fetched or failed its checksum"
    fi
    # Every source abuild linked into src/ must have passed the sha512 check
    # ("<path>: OK"). A recipe without sources (a meta package) has no src/.
    total=0
    for l in "$dir"/src/* "$dir"/src/.[!.]*; do
      [ -L "$l" ] || continue
      total=$((total + 1))
      t=$(readlink "$l")
      grep -qxF -e "$t: OK" /work/tmp/abuild.log || die "$repo/$origin ($arch): no checksum verification of $t"
      case $t in
        "$srcdest"/*) printf '%s\t%s\t%s\tremote\t%s\n' "$repo" "$origin" "$commit" "${t##*/}" >> /work/files ;;
      esac
    done
    printf '%s/%s %s %s: %s sources, sha512 verified\n' "$repo" "$origin" "${commit%"${commit#????????????}"}" "$arch" "$total" >&2
    # The lock is the same for every architecture: crates once.
    if [ "$phases" != 'fetch verify' ]; then
      crates "$repo" "$origin" "$commit" "$dir"
      phases='fetch verify'
    fi
    rm -rf "$dir/src"
  done
done < /work/origins
printf '%s\n' "$NET_REVIEWED" | cut -d'|' -f1 | while read -r o; do
  [ -n "$o" ] || continue
  grep -qxF -e "$o" /work/net-reviewed-seen || die "NET_REVIEWED lists $o, but the image has no package of that origin with \"net\" in its recipe's options; remove the entry"
done

# Every distfile and crate is kept as it is, and gives up its licence,
# notice and patent files, at any depth (third-party code inside a package
# has its own).
licence_re='(^|/)((copying|copyright|licen[cs]e|notice|patents|unlicense)([._-][^/]*)?|licenses/[^/]+)$'
sort -u /work/files > /work/files.u
: > /work/crates-nolicence
while IFS="$tab" read -r repo origin commit kind name; do
  case $kind in
    crate) f=/work/crates/$name k=crate path=crates/$name ;;
    *) f=$srcdest/$name k=source path=distfiles/$name ;;
  esac
  printf '%s\t%s\t%s\t%s\t%s\n' "$repo" "$origin" "$commit" "$k" "$path" >> /work/kept
  case $name in
    *.zip) unzip -Z1 "$f" > /work/tmp/list 2>/dev/null || : > /work/tmp/list ;;
    *) tar -tf "$f" > /work/tmp/list 2>/dev/null || : > /work/tmp/list ;;
  esac
  grep -iE "$licence_re" /work/tmp/list | grep -v '/$' > /work/tmp/sel || true
  if [ "$k" = crate ] && [ ! -s /work/tmp/sel ]; then
    printf '%s\t%s\n' "$origin" "${name%.crate}" >> /work/crates-nolicence
  fi
  if [ -s /work/tmp/sel ]; then
    d=/out/licenses/$origin/$name
    mkdir -p "$d"
    case $name in
      *.zip) xargs unzip -q -o "$f" -d "$d" < /work/tmp/sel ;;
      *) tar -xf "$f" -C "$d" -T /work/tmp/sel ;;
    esac
    # A matched symbolic link becomes a copy of the file it points to; one
    # that points outside the extracted files is dropped and reported.
    find "$d" -type l | while read -r l; do
      if [ -f "$l" ]; then
        cp -L "$l" "$l.copy" && mv -f "$l.copy" "$l"
      else
        rm -f "$l"
        echo "image-sources: $repo/$origin: ${l#"$d"/} in $name is a link to a file not extracted; dropped" >&2
      fi
    done
    find "$d" -type f | LC_ALL=C sort | while read -r x; do
      printf '%s\t%s\t%s\tlicence\t%s\n' "$repo" "$origin" "$commit" "${x#/out/}" >> /work/kept
    done
  fi
done < /work/files.u
chmod -R a+rX /out/licenses

# A package whose licence text is its own notice (image-licenses.sh marks
# the licence "own notice" in column 9 of the package list) needs that
# notice: files from its archives in licenses/<origin>/, a notice the
# image keeps in /licenses/texts/notices/<origin>/, or a NO_NOTICE entry.
awk -F'\t' 'index($9, "own notice") { print $4 "\t" $7 }' /in/packages.tsv | LC_ALL=C sort -u > /work/own-notice
: > /work/no-notice-seen
while IFS="$tab" read -r origin arch; do
  [ ! -d "/out/licenses/$origin" ] || continue
  [ -z "$(ls -A "/in/notices.$arch/$origin" 2>/dev/null)" ] || continue
  if listed "$NO_NOTICE" "$origin"; then
    echo "$origin" >> /work/no-notice-seen
    continue
  fi
  die "$origin ($arch): its licence text is its own notice, but its archives hold no licence, notice or patent file and the image has no /licenses/texts/notices/$origin/; put its notice into licenses/notices/$origin/"
done < /work/own-notice
printf '%s\n' "$NO_NOTICE" | cut -d'|' -f1 | while read -r o; do
  [ -n "$o" ] || continue
  grep -qxF -e "$o" /work/no-notice-seen || die "NO_NOTICE lists $o, but the image has no package of that origin under such a licence, or it has notice files; remove the entry"
done
# Every platform's image has the same kept notices; an origin on any
# platform justifies one.
for d in /in/notices.*/*; do
  [ -d "$d" ] || continue
  o=${d##*/}
  awk -F'\t' -v o="$o" '$4 == o { f = 1 } END { exit !f }' /in/packages.tsv ||
    die "the image keeps a notice for $o in /licenses/texts/notices/, but has no package of that origin; remove licenses/notices/$o/"
done

touch /work/kept
awk -F'\t' '$4 == "source" || $4 == "crate" { print $5 }' /work/kept | sort -u | while read -r path; do
  case $path in
    crates/*) mkdir -p /out/crates && cp "/work/crates/${path#crates/}" "/out/$path" ;;
    *) cp "$srcdest/${path#distfiles/}" "/out/$path" ;;
  esac
done
find /out/recipes -type f | LC_ALL=C sort | while read -r x; do
  rel=${x#/out/recipes/}
  repo=${rel%%/*} rest=${rel#*/}
  origin=${rest%%/*} rest=${rest#*/}
  commit=${rest%%/*}
  printf '%s\t%s\t%s\trecipe\t%s\n' "$repo" "$origin" "$commit" "${x#/out/}" >> /work/kept
done

# MANIFEST.tsv: one line per package and file.
{
  printf '# package\tversion\tlicense\tarchitectures\trepository/origin\taports_commit\tkind\tpath\tsha512\n'
  sort -u /work/kept | while IFS="$(printf '\t')" read -r repo origin commit kind path; do
    printf '%s\t%s\t%s\t%s\t%s\t%s\n' "$repo" "$origin" "$commit" "$kind" "$path" "$(sha512sum "/out/$path" | cut -d' ' -f1)"
  done > /work/filesums
  awk -F'\t' '
    FILENAME ~ /packages/ {
      k = $6 "\t" $4 "\t" $5 "\t" $1
      if (!(k in ver)) { ver[k] = $2; lic[k] = ($8 == "" ? $3 : $8); pl[k] = $7; keys[++n] = k }
      else if (index("," pl[k] ",", "," $7 ",") == 0) pl[k] = pl[k] "," $7
      next
    }
    { f[$1 "\t" $2 "\t" $3] = f[$1 "\t" $2 "\t" $3] $4 "\t" $5 "\t" $6 "\n" }
    END {
      for (i = 1; i <= n; i++) {
        split(keys[i], a, "\t"); o = a[1] "\t" a[2] "\t" a[3]
        m = split(f[o], lines, "\n")
        for (j = 1; j < m; j++) print a[4] "\t" ver[keys[i]] "\t" lic[keys[i]] "\t" pl[keys[i]] "\t" a[1] "/" a[2] "\t" a[3] "\t" lines[j]
      }
    }' /in/packages.tsv /work/filesums | LC_ALL=C sort
} > /out/MANIFEST.tsv

npkg=$(cut -f1 /in/packages.tsv | sort -u | wc -l)
norig=$(wc -l < /work/origins)
ndist=$(find /out/distfiles -type f | wc -l)
ncrate=$(find /out -path '/out/crates/*' -type f | wc -l)
nlic=$(find /out/licenses -type f | wc -l)
{
  echo '# Corresponding source'
  echo
  echo "Corresponding source of the Alpine Linux packages in the RdestStream Server image \`$(cat /in/ref)\`, built by \`scripts/image-sources.sh\`, per platform with the image ID:"
  echo
  awk -F'\t' '{ printf "- `%s`: `%s`\n", $1, $2 }' /in/images
  echo
  echo "Alpine Linux $RELEASE. $npkg packages from $norig recipes."
  echo
  echo '- `recipes/<repository>/<origin>/<commit>/`: the aports directory each package was built from, for every package.'
  echo "- \`distfiles/\`: $ndist upstream source files referenced by the recipes of all packages, each verified against its recipe's \`sha512sums\` by \`abuild verify\`. To build a package: copy its recipe directory into an aports checkout, put \`distfiles/\` in \`SRCDEST\`, run \`abuild -r\`."
  if [ "$ncrate" -gt 0 ]; then
    echo "- \`crates/\`: $ncrate Rust crates from crates.io, for the recipes whose \`prepare()\` runs \`cargo fetch\`: every crate their \`Cargo.lock\` names, a superset of the crates compiled in, dev, build and other-platform crates included (MANIFEST.tsv lists them under the packages of the recipe), each checked against the lock's sha256. \`abuild -r\` fetches them again by that lock."
  fi
  echo "- \`licenses/<origin>/<archive>/\`: $nlic licence, notice and patent files found at any depth of the upstream archives of every package that has such files and of the crates in \`crates/\`. A released image carries the same files in \`/licenses/packages/\`; its \`/licenses/texts/notices/<origin>/\` holds notices taken from the source files of packages whose archives have no such file, kept in the repository's \`licenses/notices/\`."
  echo '- `MANIFEST.tsv`: every package with version, licence of its files, architectures, recipe, and each of its files with kind and sha512.'
  echo '- `SHA512SUMS`: every file of the bundle (`sha512sum -c SHA512SUMS`).'
  if [ -s /work/crates-nolicence ]; then
    echo
    echo 'Crates without any licence, notice or patent file (their licence is the `license` field of their `Cargo.toml`):'
    echo
    LC_ALL=C sort -u /work/crates-nolicence | awk -F'\t' '{ printf "- `%s` (%s)\n", $2, $1 }'
  fi
  if [ -n "$NO_NOTICE" ]; then
    echo
    echo 'Packages under a licence whose text is the package'"'"'s own notice, for which no notice exists in any of their sources:'
    echo
    printf '%s\n' "$NO_NOTICE" | awk -F'|' 'NF > 1 { printf "- %s: %s.\n", $1, $2 }'
  fi
} > /out/README.md
(cd /out && find . -type f | sed 's|^\./||' | LC_ALL=C sort | while IFS= read -r x; do sha512sum "$x"; done > /work/SHA512SUMS)
cp /work/SHA512SUMS /out/SHA512SUMS
chown -R "$HOST_UID:$HOST_GID" /out
echo "image-sources: $npkg packages, $norig recipes, $ndist distfiles, $ncrate crates, $nlic licence files" >&2
EOF

# The bundle is built in the Alpine image of the Dockerfile's runtime stage,
# pinned by digest, when the image is of the same release (as in the release
# workflow); ALPINE_IMAGE names another; otherwise alpine:<release> by tag.
builder=${ALPINE_IMAGE:-}
if [ -z "$builder" ]; then
  builder=$(sed -n 's/^FROM \(alpine:[^ @]*@sha256:[0-9a-f]\{64\}\)$/\1/p' "$(dirname "$0")/../Dockerfile")
  case $builder in
    "alpine:$release@sha256:"*) ;;
    *)
      builder=alpine:$release
      echo "image-sources: warning: the Dockerfile pins no alpine:$release; using the tag (ALPINE_IMAGE=alpine:$release@sha256:... pins it)" >&2 ;;
  esac
fi
echo "image-sources: building the bundle in $builder" >&2
docker run --rm -v "$out:/out" -v "$TMP/in:/in:ro" -e LC_ALL=C \
  -e RELEASE="$release" -e NET_REVIEWED="$NET_REVIEWED" -e NO_NOTICE="$NO_NOTICE" -e HOST_UID="$(id -u)" -e HOST_GID="$(id -g)" \
  "$builder" sh -c "$(cat "$TMP/sources.sh")"
echo "image-sources: $(du -sk "$out" | cut -f1) KiB in $out" >&2
