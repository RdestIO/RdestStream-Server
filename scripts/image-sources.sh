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
#       every package whose licence requires the source to be available or
#       is not known to be permissive (any identifier outside PERMISSIVE),
#       and for the other packages when their archives have no licence file
#       at the top; every file verified against the recipe's sha512sums by
#       abuild;
#   licenses/<origin>/<archive>/  the licence, notice and patent files found
#       at any depth of the upstream archives of every package, readable by
#       anyone; the release workflow adds this directory to the released
#       image as /licenses/packages/;
#   MANIFEST.tsv  package, version, licence, architectures, source required,
#       origin, commit, kind and path of every file, with its sha512;
#   SHA512SUMS, README.md.
#
# The script fails when a recipe or a source cannot be obtained, a checksum
# differs, or a recipe's version is not the package's. Everything runs in
# Docker; network access to gitlab.alpinelinux.org, distfiles.alpinelinux.org
# and the upstream download sites is needed.
set -eu

# Licence identifiers that require neither the source nor anything beyond
# the licence's own notice. Everything else (GPL, LGPL, MPL, custom, ...)
# puts the package's source into the bundle.
PERMISSIVE='0BSD AFL-2.1 Apache-2.0 Beerware BSD-2-Clause BSD-3-Clause BSD-3-Clause-Clear bzip2-1.0.6 FTL IJG ISC Libpng MIT Public-Domain WTFPL X11 XFree86-1.1 Zlib'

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
mkdir -p "$srcdest" /work/tmp /out/recipes /out/distfiles /out/licenses

# One line per package and platform: name version licence origin commit repo arch.
# Origins: repo origin commit archs required
awk -F'\t' -v permissive=" $PERMISSIVE " '
  {
    key = $6 "\t" $4 "\t" $5
    if (!(key in archs)) { order[++n] = key; archs[key] = $7 }
    else if (index("," archs[key] ",", "," $7 ",") == 0) archs[key] = archs[key] "," $7
    lic = $3 " " $8; gsub(/Public Domain/, "Public-Domain", lic); gsub(/[()]/, " ", lic)
    m = split(lic, ids, " ")
    for (i = 1; i <= m; i++) {
      if (ids[i] == "AND" || ids[i] == "OR" || ids[i] == "WITH") continue
      if (index(permissive, " " ids[i] " ") == 0) req[key] = "yes"
    }
  }
  END { for (i = 1; i <= n; i++) print order[i] "\t" archs[order[i]] "\t" (req[order[i]] == "yes" ? "yes" : "no") }
' /in/packages.tsv | LC_ALL=C sort > /work/origins

: > /work/files
: > /work/kept
: > /work/nolicence
while IFS="$(printf '\t')" read -r repo origin commit archs required; do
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
  for arch in $(echo "$archs" | tr ',' ' '); do
    if ! (cd "$dir" && SRCDEST=$srcdest DISTFILES_MIRROR=$mirror CHOST=$arch abuild -F fetch verify) < /dev/null > /work/tmp/abuild.log 2>&1; then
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
    rm -rf "$dir/src"
  done
done < /work/origins

# Distfiles of packages that need their source are kept as they are. Every
# archive gives up its licence, notice and patent files, at any depth (third-
# party code inside a package has its own). A package that needs no source
# and has no such file at the top of any of its archives keeps the archives.
licence_re='(^|/)((copying|copyright|licen[cs]e|notice|patents|unlicense)([._-][^/]*)?|licenses/[^/]+)$'
top_re='^(\./)?([^/]+/)?((copying|copyright|licen[cs]e|notice|patents|unlicense)([._-][^/]*)?|licenses/[^/]+)$'
sort -u /work/files > /work/files.u
: > /work/toplicence
while IFS="$(printf '\t')" read -r repo origin commit _ name; do
  required=$(awk -F'\t' -v r="$repo" -v o="$origin" -v c="$commit" '$1 == r && $2 == o && $3 == c { print $5 }' /work/origins)
  if [ "$required" = yes ]; then
    printf '%s\t%s\t%s\tsource\tdistfiles/%s\n' "$repo" "$origin" "$commit" "$name" >> /work/kept
  fi
  f=$srcdest/$name
  case $name in
    *.zip) unzip -Z1 "$f" > /work/tmp/list 2>/dev/null || : > /work/tmp/list ;;
    *) tar -tf "$f" > /work/tmp/list 2>/dev/null || : > /work/tmp/list ;;
  esac
  grep -iE "$licence_re" /work/tmp/list | grep -v '/$' > /work/tmp/sel || true
  if grep -iqE "$top_re" /work/tmp/sel; then
    printf '%s\t%s\t%s\n' "$repo" "$origin" "$commit" >> /work/toplicence
  elif [ "$required" != yes ]; then
    printf '%s\t%s\t%s\tlicence-file-not-found\t%s\n' "$repo" "$origin" "$commit" "$name" >> /work/nolicence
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
# A package that needs no source and has no licence file at the top of any
# of its archives keeps all its archives.
if [ -s /work/nolicence ]; then
  cut -f1-3 /work/nolicence | sort -u | while IFS="$(printf '\t')" read -r repo origin commit; do
    if ! grep -qxF -e "$(printf '%s\t%s\t%s' "$repo" "$origin" "$commit")" /work/toplicence; then
      awk -F'\t' -v r="$repo" -v o="$origin" -v c="$commit" '$1 == r && $2 == o && $3 == c { print $5 }' /work/files.u | while read -r name; do
        printf '%s\t%s\t%s\tsource\tdistfiles/%s\n' "$repo" "$origin" "$commit" "$name" >> /work/kept
      done
    fi
  done
fi
touch /work/kept
awk -F'\t' '$4 == "source" { sub(/^distfiles\//, "", $5); print $5 }' /work/kept | sort -u | while read -r name; do
  cp "$srcdest/$name" "/out/distfiles/$name"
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
  printf '# package\tversion\tlicense\tarchitectures\tsource_required\trepository/origin\taports_commit\tkind\tpath\tsha512\n'
  sort -u /work/kept | while IFS="$(printf '\t')" read -r repo origin commit kind path; do
    printf '%s\t%s\t%s\t%s\t%s\t%s\n' "$repo" "$origin" "$commit" "$kind" "$path" "$(sha512sum "/out/$path" | cut -d' ' -f1)"
  done > /work/filesums
  awk -F'\t' '
    NR == FNR { req[$1 "\t" $2 "\t" $3] = $5; next }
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
        for (j = 1; j < m; j++) print a[4] "\t" ver[keys[i]] "\t" lic[keys[i]] "\t" pl[keys[i]] "\t" req[o] "\t" a[1] "/" a[2] "\t" a[3] "\t" lines[j]
      }
    }' /work/origins /in/packages.tsv /work/filesums | LC_ALL=C sort
} > /out/MANIFEST.tsv

npkg=$(cut -f1 /in/packages.tsv | sort -u | wc -l)
nreq=$(awk -F'\t' '$5 == "yes" { print $1 }' /out/MANIFEST.tsv | sort -u | wc -l)
norig=$(wc -l < /work/origins)
ndist=$(find /out/distfiles -type f | wc -l)
nlic=$(find /out/licenses -type f | wc -l)
{
  echo '# Corresponding source'
  echo
  echo "Corresponding source of the Alpine Linux packages in the RdestStream Server image \`$(cat /in/ref)\`, built by \`scripts/image-sources.sh\`, per platform with the image ID:"
  echo
  awk -F'\t' '{ printf "- `%s`: `%s`\n", $1, $2 }' /in/images
  echo
  echo "Alpine Linux $RELEASE. $npkg packages from $norig recipes; $nreq packages need their source (a licence identifier outside: $PERMISSIVE)."
  echo
  echo '- `recipes/<repository>/<origin>/<commit>/`: the aports directory each package was built from, for every package.'
  echo "- \`distfiles/\`: $ndist upstream source files referenced by the recipes of the packages that need their source, and of packages whose archives hold no licence file at the top; each verified against its recipe's \`sha512sums\` by \`abuild verify\`. To build a package: copy its recipe directory into an aports checkout, put \`distfiles/\` in \`SRCDEST\`, run \`abuild -r\`."
  echo "- \`licenses/<origin>/<archive>/\`: $nlic licence, notice and patent files found at any depth of the upstream archives of every package. A released image carries the same files in \`/licenses/packages/\`."
  echo '- `MANIFEST.tsv`: every package with version, licence of its files, architectures, whether its source is required, recipe, and each of its files with kind and sha512.'
  echo '- `SHA512SUMS`: every file of the bundle (`sha512sum -c SHA512SUMS`).'
} > /out/README.md
(cd /out && find . -type f | sed 's|^\./||' | LC_ALL=C sort | while IFS= read -r x; do sha512sum "$x"; done > /work/SHA512SUMS)
cp /work/SHA512SUMS /out/SHA512SUMS
chown -R "$HOST_UID:$HOST_GID" /out
echo "image-sources: $npkg packages, $norig recipes, $nreq packages with source, $ndist distfiles, $nlic licence files" >&2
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
  -e RELEASE="$release" -e PERMISSIVE="$PERMISSIVE" -e HOST_UID="$(id -u)" -e HOST_GID="$(id -g)" \
  "$builder" sh -c "$(cat "$TMP/sources.sh")"
echo "image-sources: $(du -sk "$out" | cut -f1) KiB in $out" >&2
