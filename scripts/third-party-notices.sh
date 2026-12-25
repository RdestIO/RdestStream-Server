#!/bin/sh
# Generates THIRD-PARTY-NOTICES.md: the third-party code compiled into the
# server binary and bundled into the web panel, with licences, what the
# runtime image adds and where its package list and source are, and the
# images the compose stack pulls. Components are named without versions,
# so that a version bump alone leaves the file unchanged unless a licence
# or its text changes; one that ships in two versions keeps them, so that
# the two entries can be told apart.
# Everything runs in Docker, from the images the Dockerfile names; the host
# needs a POSIX shell, Docker and network access to the Go module proxy,
# the npm registry and raw.githubusercontent.com.
#
#   sh scripts/third-party-notices.sh           rewrite THIRD-PARTY-NOTICES.md
#   sh scripts/third-party-notices.sh --check   exit 1 when the committed file
#                                               differs from a fresh generation
#
# The output depends only on go.sum, web/package-lock.json, the Dockerfile,
# the workflows and compose files, and licence files at fixed upstream tags.
# The Alpine packages of an image are listed inside the image instead, by
# scripts/image-licenses.sh.
#
# The script fails, naming the dependency, when a licence cannot be
# determined or is not on the allow-list below.
set -eu

GO_LICENSES=github.com/google/go-licenses/v2@v2.0.1

# Licences allowed for code compiled into the server binary or bundled into
# the panel: permissive and weak copyleft.
LINKED_ALLOW='0BSD Apache-2.0 BlueOak-1.0.0 BSD-2-Clause BSD-3-Clause CC0-1.0 ISC MIT MPL-2.0 OFL-1.1 Unlicense Zlib'

die() {
  echo "third-party-notices: $*" >&2
  exit 1
}

case ${1-} in
  '') mode=generate ;;
  --check) mode=check ;;
  *) echo "usage: sh scripts/third-party-notices.sh [--check]" >&2; exit 2 ;;
esac
[ $# -le 1 ] || { echo "usage: sh scripts/third-party-notices.sh [--check]" >&2; exit 2; }

REPO=$(cd "$(dirname "$0")/.." && pwd)
OUT=$REPO/THIRD-PARTY-NOTICES.md

# Inputs taken from the Dockerfile and the release workflow. Images are
# run by their full reference (tag and digest); the text names them
# without either.
stage_image() { sed -n "s/^FROM \(--platform=[^ ]* \)\{0,1\}\([^ ]*\) AS $1\$/\2/p" "$REPO/Dockerfile"; }
NODE_IMAGE=$(stage_image webbuild)
GO_IMAGE=$(stage_image build)
RUNTIME_IMAGE=$(sed -n 's/^FROM \([^ ]*\)$/\1/p' "$REPO/Dockerfile" | tail -n 1)
# The runtime image's name, without tag and digest.
RUNTIME_NAME=${RUNTIME_IMAGE%@*}
case ${RUNTIME_NAME##*:} in */*) ;; *) RUNTIME_NAME=${RUNTIME_NAME%:*} ;; esac
# "apk add --no-cache <packages>", preceded by "apk upgrade --no-cache &&"
# when the Dockerfile upgrades the base image's packages first.
APK_COMMAND=$(sed -n 's/^RUN \(\(apk upgrade --no-cache && \)\{0,1\}apk add --no-cache [a-z0-9 ._+-]*[a-z0-9._+-]\) *&&.*/\1/p' "$REPO/Dockerfile")
APK_PACKAGES=${APK_COMMAND##*apk add --no-cache }
LABEL_LICENSES=$(sed -n 's/.*org\.opencontainers\.image\.licenses="\([^"]*\)".*/\1/p' "$REPO/Dockerfile")
PLATFORMS=$(sed -n 's/^ *PLATFORMS: *\([^ ]*\)$/\1/p' "$REPO/.github/workflows/release-image.yml" | tr ',' ' ')
RELEASE_IMAGE=$(sed -n 's/^ *IMAGE: *\([^ ]*\)$/\1/p' "$REPO/.github/workflows/release-image.yml")
[ -n "$NODE_IMAGE" ] || die "Dockerfile: no 'FROM <image> AS webbuild'"
[ -n "$GO_IMAGE" ] || die "Dockerfile: no 'FROM <image> AS build'"
[ -n "$RUNTIME_IMAGE" ] || die "Dockerfile: no final 'FROM <image>'"
[ -n "$APK_PACKAGES" ] || die "Dockerfile: no 'RUN apk add --no-cache <packages> &&'"
[ -n "$LABEL_LICENSES" ] || die "Dockerfile: no org.opencontainers.image.licenses label"
[ -n "$PLATFORMS" ] || die "release-image.yml: no 'PLATFORMS: <platform>,...'"
[ -n "$RELEASE_IMAGE" ] || die "release-image.yml: no 'IMAGE: <name>'"

TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT
trap 'exit 1' HUP INT TERM

# What the runtime image section says the release workflow does, each as
# the line of release-image.yml it rests on (comment lines do not count):
# the strict licence gate, the existence check before the first push, the
# licence layer with an SBOM, and the -sources tag.
grep -v '^[[:space:]]*#' "$REPO/.github/workflows/release-image.yml" > "$TMP/release.yml"
# shellcheck disable=SC2016 # the workflow's own variables, matched literally
for line in '--build-arg LICENSE_GATE=strict' 'image-tags-absent.sh --first' 'COPY . /licenses/packages/' '--tag "$IMAGE:$VERSION-sources"'; do
  grep -qF -e "$line" "$TMP/release.yml" || die "release-image.yml: no '$line', which THIRD-PARTY-NOTICES.md describes"
done
awk '/^ *- name:/ { layer = 0 } /COPY \. \/licenses\/packages\// { layer = 1 } layer && /--sbom=/ { sbom = 1 } END { exit !sbom }' "$TMP/release.yml" ||
  die "release-image.yml: the step that adds /licenses/packages/ builds without --sbom=, and THIRD-PARTY-NOTICES.md says released images carry an SBOM attestation"

# ---------------------------------------------------------------------------
# Go: modules compiled into ./cmd/server, and code incorporated into the
# main module under its own licence file (a LICENSE.<name> next to it).
cat > "$TMP/go.sh" <<'EOF'
set -eu
die() { echo "third-party-notices: $*" >&2; exit 1; }
# Prints a file verbatim in a code block whose fence is longer than any run
# of backticks that starts a line of the file.
fence() {
  f=$(sed -n 's/^\(`*\).*/\1/p' "$1" | awk '{ if (length($0) > m) m = length($0) }
    END { n = m < 3 ? 3 : m + 1; while (i++ < n) printf "`" }')
  printf '%stext\n' "$f"
  cat "$1"
  if [ -n "$(tail -c 1 "$1")" ]; then echo; fi
  printf '%s\n\n' "$f"
}
main=$(go list -m)
go install "$GO_LICENSES" >/dev/null 2>/tmp/install.err || { cat /tmp/install.err >&2; die "cannot install $GO_LICENSES"; }
printf '%s\n' '{{range .}}{{.Name}}|{{.Version}}|{{.LicenseName}}|{{.LicensePath}}' '{{end}}' > /tmp/report.tmpl
: > /tmp/report
: > /tmp/golist
for p in $PLATFORMS; do
  os=${p%%/*} arch=${p#*/}
  GOOS=$os GOARCH=$arch go-licenses report --template /tmp/report.tmpl ./cmd/server >> /tmp/report 2>/tmp/err ||
    { cat /tmp/err >&2; die "go-licenses failed for $p"; }
  GOOS=$os GOARCH=$arch go list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}}|{{.Version}}{{end}}{{end}}' ./cmd/server >> /tmp/golist
done
sort -u /tmp/report | grep . > /tmp/rows || die "go-licenses reported nothing"
sort -u /tmp/golist | grep . > /tmp/mods || die "go list reported no modules"

# Every row needs an identified licence and a licence file.
while IFS='|' read -r name version lic path; do
  case $lic in '' | Unknown) die "Go: no licence identified for $name $version" ;; esac
  [ -f "$path" ] || die "Go: licence file of $name missing ($path)"
done < /tmp/rows

# The main module itself must be Apache-2.0 (LICENSE at the root).
awk -F'|' -v m="$main" '$1 == m' /tmp/rows > /tmp/self
[ "$(cut -d'|' -f3,4 /tmp/self)" = "Apache-2.0|/src/LICENSE" ] || die "Go: main module licence is not Apache-2.0 in LICENSE: $(cat /tmp/self)"

# Third-party rows: map each to the longest module path that prefixes it,
# then compare the module set with go list -deps.
awk -F'|' -v m="$main" '$1 != m && index($1, m "/") != 1' /tmp/rows > /tmp/deps
awk -F'|' 'NR == FNR { mod[$1] = $2; next }
  { best = ""; for (p in mod) if (($1 == p || index($1, p "/") == 1) && length(p) > length(best)) best = p
    if (best == "") { print "UNMAPPED|" $0; next }
    print best "|" mod[best] "|" $0 }' /tmp/mods /tmp/deps | LC_ALL=C sort > /tmp/mapped
if grep -q '^UNMAPPED|' /tmp/mapped; then die "Go: rows without a module: $(grep '^UNMAPPED|' /tmp/mapped)"; fi
cut -d'|' -f1,2 /tmp/mapped | sort -u > /tmp/reported
cmp -s /tmp/reported /tmp/mods || { diff /tmp/mods /tmp/reported >&2 || true; die "Go: go-licenses and go list -deps disagree on the modules"; }
awk -F'|' '$2 != $4' /tmp/mapped | grep . >&2 && die "Go: go-licenses and go list -deps disagree on versions"

# Allow-list.
while IFS='|' read -r mod version _ _ lic _; do
  case " $LINKED_ALLOW " in *" $lic "*) ;; *) die "Go: $mod $version is $lic, not on the allow-list" ;; esac
done < /tmp/mapped

goroot=$(go env GOROOT)
if ! { grep -q 'Redistribution and use in source and binary forms' "$goroot/LICENSE" &&
  grep -q 'Neither the name of Google' "$goroot/LICENSE"; }; then die "Go: $goroot/LICENSE is not the expected BSD-3-Clause text"; fi

# Incorporated code: main-module rows with their own licence file.
awk -F'|' -v m="$main" 'index($1, m "/") == 1' /tmp/rows | LC_ALL=C sort > /tmp/incorporated
{
  echo '## Code incorporated into this repository'
  echo
  [ -s /tmp/incorporated ] || { echo 'None.'; echo; }
  while IFS='|' read -r name version lic path; do
    case " $LINKED_ALLOW " in *" $lic "*) ;; *) die "Go: $name is $lic, not on the allow-list" ;; esac
    dir=${path%/*}
    file=${path##*/}
    echo "### ${dir#/src/}"
    echo
    echo "License: $lic (\`${path#/src/}\`)"
    echo
    echo 'Files and their origin, as the first line of each states:'
    echo
    grep -l -F "$file" "$dir"/*.go | LC_ALL=C sort | while read -r f; do
      echo "- \`${f#/src/}\`: $(head -n 1 "$f" | sed 's|^// *||')"
    done
    echo
    fence "$path"
  done < /tmp/incorporated

  echo '## Go modules compiled into the server binary'
  echo
  echo "The modules of the packages that \`./cmd/server\` imports (\`go list -deps\`, without tests) for $(echo "$PLATFORMS" | sed 's/ / and /g'), and the Go standard library. Licences identified by go-licenses ($GO_LICENSES) from each module's licence file."
  echo
  echo "### Go standard library"
  echo
  echo 'License: BSD-3-Clause'
  echo
  fence "$goroot/LICENSE"
  # A module in two versions keeps its version in both headings, so that
  # the two can be told apart.
  cut -d'|' -f1,2 /tmp/mapped | sort -u | cut -d'|' -f1 | uniq -d > /tmp/twice
  last=
  while IFS='|' read -r mod version _ _ lic path; do
    if [ "$mod|$version" != "$last" ]; then
      if grep -qxF "$mod" /tmp/twice; then echo "### $mod $version"; else echo "### $mod"; fi
      echo
      last="$mod|$version"
    fi
    echo "License: $lic (\`${path#/go/pkg/mod/*@*/}\`)"
    echo
    fence "$path"
  done < /tmp/mapped
} > /tmp/go.md
cat /tmp/go.md
EOF

echo "third-party-notices: Go modules ($GO_IMAGE)" >&2
docker run --rm -v "$REPO:/src:ro" -w /src -e LC_ALL=C -e GOFLAGS=-buildvcs=false -e CGO_ENABLED=0 \
  -e GO_LICENSES="$GO_LICENSES" -e LINKED_ALLOW="$LINKED_ALLOW" -e PLATFORMS="$PLATFORMS" \
  "$GO_IMAGE" sh -c "$(cat "$TMP/go.sh")" > "$TMP/go.md"

# ---------------------------------------------------------------------------
# npm: packages whose code (source maps) or files (emitted assets) are in
# the panel's production build.
cat > "$TMP/npm.js" <<'EOF'
const fs = require('fs');
const path = require('path');
const crypto = require('crypto');
const [work, out] = process.argv.slice(1);
const die = (m) => { process.stderr.write('third-party-notices: npm: ' + m + '\n'); process.exit(1); };
const allow = new Set(process.env.LINKED_ALLOW.split(' '));
const NM = '/node_modules/';

const walk = (dir) => fs.readdirSync(dir, { withFileTypes: true }).flatMap((e) => {
  const p = path.join(dir, e.name);
  if (e.isSymbolicLink()) return [];
  return e.isDirectory() ? walk(p) : [p];
});
const pkgRoot = (file) => {
  const i = file.lastIndexOf(NM);
  if (i < 0) return null;
  const rest = file.slice(i + NM.length).split('/');
  return file.slice(0, i + NM.length) + rest.slice(0, rest[0].startsWith('@') ? 2 : 1).join('/');
};
const sha = (p) => crypto.createHash('sha256').update(fs.readFileSync(p)).digest('hex');

const roots = new Map();
const add = (root, kind) => {
  if (!roots.has(root)) roots.set(root, new Set());
  roots.get(root).add(kind);
};

const built = walk(out).sort();
for (const f of built.filter((f) => f.endsWith('.map'))) {
  const map = JSON.parse(fs.readFileSync(f, 'utf8'));
  for (const s of map.sources) {
    const root = pkgRoot(path.resolve(path.dirname(f), map.sourceRoot || '', s));
    if (root) add(root, 'code');
  }
}

const bySize = new Map();
for (const f of walk(path.join(work, 'node_modules'))) {
  const size = fs.statSync(f).size;
  if (!bySize.has(size)) bySize.set(size, []);
  bySize.get(size).push(f);
}
for (const f of built) {
  if (/\.(js|css|map|html)$/.test(f)) continue;
  const rel = path.relative(out, f);
  const own = path.join(work, 'public', rel);
  if (fs.existsSync(own) && sha(own) === sha(f)) continue;
  const h = sha(f);
  const owners = [...new Set((bySize.get(fs.statSync(f).size) || []).filter((c) => sha(c) === h).map(pkgRoot))];
  if (owners.length !== 1) die(`emitted file ${rel} matches ${owners.length} packages`);
  add(owners[0], 'file' + path.extname(f).toLowerCase());
}

const pkgs = [];
for (const [root, kinds] of roots) {
  const pj = JSON.parse(fs.readFileSync(path.join(root, 'package.json'), 'utf8'));
  const id = `${pj.name} ${pj.version}`;
  if (typeof pj.license !== 'string' || !pj.license) die(`${id}: no licence in package.json`);
  const ids = pj.license.replace(/[()]/g, ' ').split(/\s+/).filter((t) => t && !['AND', 'OR', 'WITH'].includes(t));
  const bad = ids.filter((t) => !allow.has(t));
  if (bad.length) die(`${id} is ${pj.license}, not on the allow-list`);
  const files = fs.readdirSync(root).filter((n) => /^(licen[cs]e|copying)(\.(md|txt|markdown))?$/i.test(n)).sort();
  if (!files.length) die(`${id}: no licence file`);
  const font = [...kinds].some((k) => /^file\.(woff2?|ttf|otf|eot)$/.test(k));
  if (font && kinds.has('code')) die(`${id}: both code and font files`);
  pkgs.push({ name: pj.name, version: pj.version, license: pj.license, root, files, font });
}
pkgs.sort((a, b) => (a.name < b.name ? -1 : a.name > b.name ? 1 : a.version < b.version ? -1 : a.version > b.version ? 1 : 0));

const lines = [];
// The file verbatim in a code block whose fence is longer than any run of
// backticks that starts a line of the file.
const fence = (file) => {
  let text = fs.readFileSync(file, 'utf8');
  const longest = Math.max(0, ...(text.match(/^`+/gm) || []).map((s) => s.length));
  const f = '`'.repeat(Math.max(3, longest + 1));
  if (!text.endsWith('\n')) text += '\n';
  lines.push(f + 'text', text + f, '');
};
// A package in two versions keeps its version in both headings, so that
// the two can be told apart; one installed twice at one version does not.
const twice = new Set(pkgs.filter((p) => pkgs.some((q) => q.name === p.name && q.version !== p.version)).map((p) => p.name));
const section = (font) => {
  for (const p of pkgs.filter((p) => p.font === font)) {
    lines.push(twice.has(p.name) ? `### ${p.name} ${p.version}` : `### ${p.name}`, '');
    lines.push(`License: ${p.license}`, '');
    for (const f of p.files) {
      const file = path.join(p.root, f);
      if (font) {
        const copyright = fs.readFileSync(file, 'utf8').split('\n').filter((l) => /^Copyright (\(c\) )?[0-9]{4}/i.test(l));
        if (!copyright.length) die(`${p.name}: no copyright line in ${f}`);
        lines.push(`Copyright, as \`${f}\` of the package states it:`, '');
        for (const c of copyright) lines.push('    ' + c.replace(/\s+$/, ''));
        lines.push('');
      }
      lines.push(`\`${f}\`:`, '');
      fence(file);
    }
  }
};
lines.push('## npm packages bundled into the web panel', '');
lines.push('Packages with code in the production build of the panel (`web/dist`, embedded into the server binary), read from the build\'s source maps. Packages that only re-export others or whose code is removed by tree-shaking are not in the build and not listed.', '');
section(false);
lines.push('## Fonts bundled into the web panel', '');
lines.push('Packages whose font files are emitted into the production build of the panel, matched by content to the package files.', '');
section(true);
process.stdout.write(lines.join('\n') + '\n');
EOF

echo "third-party-notices: npm packages ($NODE_IMAGE)" >&2
docker run --rm -v "$REPO/web:/src:ro" -e LC_ALL=C -e NPM_CONFIG_UPDATE_NOTIFIER=false \
  -e LINKED_ALLOW="$LINKED_ALLOW" -e NPM_JS="$(cat "$TMP/npm.js")" \
  "$NODE_IMAGE" sh -euc '
    mkdir /work
    tar -C /src --exclude=./node_modules --exclude=./dist -cf - . | tar -C /work -xf -
    cd /work
    npm ci --no-audit --no-fund --loglevel=error >/dev/null
    npx --no-install vite build --sourcemap --outDir /tmp/out --emptyOutDir --logLevel error >/dev/null
    node -e "$NPM_JS" /work /tmp/out' > "$TMP/npm.md"

# ---------------------------------------------------------------------------
# Runtime image: what the Dockerfile adds, and where an image lists its
# Alpine packages and their source. The package list itself depends on the
# Alpine repositories at build time, so scripts/image-licenses.sh writes it
# into each image instead of this file.
{
  echo '## Programs and libraries in the runtime image'
  echo
  echo "The runtime image is \`$RUNTIME_NAME\` (tag and digest in the Dockerfile) with \`$APK_COMMAND\`, built for $(echo "$PLATFORMS" | sed 's/ / and /g'). The RdestStream server in it is licensed under the Apache License 2.0 and runs \`ffmpeg\` and \`ffprobe\` as separate processes; it is a static binary and does not link any Alpine package."
  echo
  echo "Which packages, versions and licences an image contains depends on what the Alpine repositories served when it was built, so each image lists them itself: \`/licenses/alpine-packages.md\` and \`/licenses/alpine-packages.tsv\`, written during the build by \`scripts/image-licenses.sh\`, which also checks the licences and fails release builds on a finding. Released images also carry an SBOM attestation. The licence texts are in \`/licenses/texts/\`, copied from \`licenses/\` in this repository; \`/licenses/texts/notices/<origin>/\` holds notices copied from the source files of packages whose upstream archives contain no licence, notice or patent file."
  echo
  echo "Released images also carry the licence, notice and patent files found at any depth of the upstream archives of every package that has such files and of the crates in the source bundle, in \`/licenses/packages/<origin>/<archive>/\`: the release workflow adds them from the source bundle as the image's top layer. The crates are every crate the \`Cargo.lock\` of a Rust package's recipe names, a superset of the crates compiled in, dev, build and other-platform crates included. Images built otherwise from this repository do not have that directory; \`scripts/image-sources.sh\` of the same commit extracts the same files for them."
  echo
  echo "Corresponding source: for a released image \`$RELEASE_IMAGE:<version>\`, the release workflow publishes \`$RELEASE_IMAGE:<version>-sources\`, built by \`scripts/image-sources.sh\` from that image's own package list, and never replaces a published version or its source. It holds, for every package, the Alpine build recipe (APKBUILD and patches from aports at the commit the package was built from) and the upstream source archives the recipe references, verified against the recipe's checksums; for a recipe whose \`prepare()\` runs \`cargo fetch\`, every Rust crate its \`Cargo.lock\` names, checked against the lock's sha256, which includes crates that are not compiled in; the licence, notice and patent files of those archives and crates; and \`MANIFEST.tsv\`, which maps each package, version and licence to its files. To copy it out (the bundle is the same for every platform):"
  echo
  echo '```sh'
  echo "docker create --platform linux/amd64 --name sources $RELEASE_IMAGE:<version>-sources none"
  echo 'docker cp sources:/sources ./sources'
  echo 'docker rm sources'
  echo '```'
  echo
} > "$TMP/image.md"

# ---------------------------------------------------------------------------
# Images pulled by the compose stack, each licence read from the upstream
# licence file at the image's tag. The row records the file's SHA-256, so
# that a change of its text changes this file.
cat > "$TMP/compose.sh" <<'EOF'
set -eu
die() { echo "third-party-notices: $*" >&2; exit 1; }
fetch() {
  n=0
  until wget -q -T 60 -O "$2" "$1"; do
    n=$((n + 1))
    [ "$n" -lt 3 ] || die "cannot fetch $1"
    sleep 5
  done
}
echo '## Images pulled by Docker Compose'
echo
echo 'Not distributed by this project; pulled by Docker Compose from their publishers. Each licence was read from the licence file named, in the repository linked, at the version of the image tag in the compose file, whose SHA-256 the last column gives; every image also contains the packages of its own base image under their own licences.'
echo
echo '| Image | Licence | Licence file | SHA-256 of the licence file |'
echo '|---|---|---|---|'
# The ${VAR:-default} in single quotes is compose syntax, replaced by its
# default; the digest after the tag is dropped.
# shellcheck disable=SC2016
sed -n 's/^ *image: *//p' /src/compose*.yaml | sed -e 's/\${[A-Z_]*:-\([^}]*\)}/\1/g' -e 's/@sha256:[0-9a-f]*$//' | grep -vF "$RELEASE_IMAGE:" | LC_ALL=C sort -u > /tmp/images
[ -s /tmp/images ] || die "no images found in compose*.yaml"
# An image in two tags keeps its tag in both rows, so that the two can be
# told apart.
sed 's/:[^:/]*$//' /tmp/images | uniq -d > /tmp/twice
while read -r ref; do
  case $ref in *'$'*) die "compose image without a default tag: $ref" ;; esac
  repo=${ref%:*} tag=${ref##*:}
  case $repo in
    caddy)
      v=v${tag%-alpine}; lic=Apache-2.0; gh=caddyserver/caddy; file=LICENSE; phrase='Version 2.0, January 2004' ;;
    bluenviron/mediamtx)
      v=v$tag; lic=MIT; gh=bluenviron/mediamtx; file=LICENSE; phrase='Permission is hereby granted, free of charge' ;;
    postgres)
      v=REL_$(echo "${tag%-alpine}" | tr . _); lic=PostgreSQL; gh=postgres/postgres; file=COPYRIGHT; phrase='Permission to use, copy, modify, and distribute this software and its' ;;
    ghcr.io/zitadel/zitadel)
      v=$tag; lic=AGPL-3.0-only; gh=zitadel/zitadel; file=LICENSING.md; phrase='(AGPL-3.0-only)' ;;
    ghcr.io/zitadel/zitadel-login)
      v=$tag; lic=MIT; gh=zitadel/zitadel; file=apps/login/LICENSE; phrase='Permission is hereby granted, free of charge' ;;
    *) die "no licence recorded in this script for image $ref" ;;
  esac
  fetch "https://raw.githubusercontent.com/$gh/$v/$file" /tmp/upstream
  grep -qF "$phrase" /tmp/upstream || die "$ref: $file at $v no longer reads as $lic"
  sum=$(sha256sum /tmp/upstream | cut -d' ' -f1)
  name=$repo
  if grep -qxF "$repo" /tmp/twice; then name=$ref; fi
  echo "| \`$name\` | $lic | \`$file\` in https://github.com/$gh | \`$sum\` |"
done < /tmp/images
echo
EOF

echo "third-party-notices: compose images ($RUNTIME_IMAGE)" >&2
docker run --rm -v "$REPO:/src:ro" -e LC_ALL=C -e RELEASE_IMAGE="$RELEASE_IMAGE" \
  "$RUNTIME_IMAGE" sh -c "$(cat "$TMP/compose.sh")" > "$TMP/compose.md"

{
  echo '## Licence label of the image'
  echo
  echo "The image's \`org.opencontainers.image.licenses\` label is \`$LABEL_LICENSES\`, the licence of the RdestStream server. The Alpine packages in the image keep their own licences, listed per package in \`/licenses/alpine-packages.md\` and in the SBOM attestation of released images."
} > "$TMP/label.md"

# ---------------------------------------------------------------------------
{
  cat <<'EOF'
# Third-party notices

RdestStream Server is licensed under the Apache License 2.0 ([LICENSE](LICENSE)). The server binary contains the third-party code below, each part under its own licence. The container image adds Alpine Linux packages; the section on the runtime image says where an image lists them and where their source is. The images the compose stack pulls from their publishers are listed too, but are not distributed by this project.

This file is generated by `scripts/third-party-notices.sh` from `go.mod`, `web/package-lock.json`, the `Dockerfile`, the release workflow and the compose files. Do not edit it by hand. It names components without their versions (except a component shipped in two versions), so a version bump alone leaves it unchanged unless the new version's licence or licence text differs; run the script after adding or removing a component, changing a licence, or whenever its `--check`, which CI runs, reports a difference.

Contents:

- [Code incorporated into this repository](#code-incorporated-into-this-repository)
- [Go modules compiled into the server binary](#go-modules-compiled-into-the-server-binary)
- [npm packages bundled into the web panel](#npm-packages-bundled-into-the-web-panel)
- [Fonts bundled into the web panel](#fonts-bundled-into-the-web-panel)
- [Programs and libraries in the runtime image](#programs-and-libraries-in-the-runtime-image)
- [Images pulled by Docker Compose](#images-pulled-by-docker-compose)
- [Licence label of the image](#licence-label-of-the-image)

EOF
  cat "$TMP/go.md" "$TMP/npm.md" "$TMP/image.md" "$TMP/compose.md" "$TMP/label.md"
} > "$TMP/notices.md"

if [ "$mode" = check ]; then
  if [ -f "$OUT" ] && cmp -s "$TMP/notices.md" "$OUT"; then
    echo "third-party-notices: THIRD-PARTY-NOTICES.md is current" >&2
    exit 0
  fi
  diff -u "$OUT" "$TMP/notices.md" || true
  die "THIRD-PARTY-NOTICES.md differs from a fresh generation: run sh scripts/third-party-notices.sh"
fi
cp "$TMP/notices.md" "$OUT"
echo "third-party-notices: wrote THIRD-PARTY-NOTICES.md" >&2
