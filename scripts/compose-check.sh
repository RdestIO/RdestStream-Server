#!/bin/sh
# Checks the compose files without starting anything:
#
#   sh scripts/compose-check.sh            every file combination the docs
#                                          name renders, with and without the
#                                          zitadel profile; every service
#                                          keeps the hardening below, except
#                                          in compose.dev.yaml (development
#                                          stack), whose images are checked
#                                          for digest pins only
#   sh scripts/compose-check.sh --images   prints the third-party images of
#                                          all combinations, one per line
#
# It also fails when compose.yaml's ${ZITADEL_VERSION:-...} defaults differ
# from the FROM lines of deploy/zitadel/Dockerfile, where Dependabot is to
# move them, when they name two releases, or when .env.example or
# docs/self-hosting.md names another one.
#
# Hardening each service must keep: mem_limit, pids_limit, a rotated
# json-file log and no-new-privileges; a third-party image pinned by digest;
# a user other than root, or a place in the lists below. The values come
# from a dummy .env, never from the checkout's own .env. Needs Docker with
# Compose 2.24.4 or later; the JSON is read in the Node image of the
# Dockerfile.
set -eu
REPO=$(cd "$(dirname "$0")/.." && pwd)
cd "$REPO"
unset COMPOSE_FILE COMPOSE_PROFILES COMPOSE_PROJECT_NAME

# Run as root on purpose: one-shots that chown volumes, with only the
# capabilities that needs and no network.
ROOT_ONESHOTS='zitadel-volumes media-volumes'
# No user: key, because their image sets a non-root user: this project's
# image (10001), zitadel (zitadel, 1000), zitadel-login (nextjs, 1001).
IMAGE_USER='server bootstrap certsync zitadel zitadel-login'
# Services with network_mode: none.
NO_NETWORK='certsync preflight zitadel-volumes media-volumes'
# The image this project builds and releases by version tag.
OWN_IMAGE=ghcr.io/rdestio/rdeststream-server

COMBOS='compose.yaml
compose.yaml:compose.build.yaml
compose.yaml:compose.build.yaml:compose.local.yaml
compose.yaml:compose.build.yaml:compose.plain-ingest.yaml
compose.dev.yaml
compose.dev.yaml:compose.build.yaml'

TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT
trap 'exit 2' HUP INT TERM
cat > "$TMP/env" <<'EOF'
PANEL_DOMAIN=panel.example.org
RTC_DOMAIN=rtc.example.org
AUTH_DOMAIN=auth.example.org
ACME_EMAIL=admin@example.org
PUBLIC_IP=192.0.2.10
RDESTSTREAM_VERSION=0.0.0
POSTGRES_PASSWORD=dummy
ZITADEL_DB_PASSWORD=dummy
EOF

# dc FILES PROFILE ARGS...: docker compose over FILES (colon-separated).
dc() {
  _files=$1 _profile=$2
  shift 2
  # Last file first: each -f goes in front, and the first file must be first.
  for _f in $(echo "$_files" | tr ':' '\n' | sed -n '1!G;h;$p'); do set -- -f "$_f" "$@"; done
  set -- --env-file "$TMP/env" --project-directory "$REPO" "$@"
  if [ -n "$_profile" ]; then
    COMPOSE_PROFILES=$_profile docker compose "$@"
  else
    docker compose "$@"
  fi
}

if [ "${1:-}" = --images ]; then
  # A combination that does not render fails the run, so a scan of the
  # images cannot skip that combination's images unnoticed.
  for c in $COMBOS; do
    dc "$c" zitadel config --images >> "$TMP/images" 2> "$TMP/err" || {
      echo "compose-check: $c (profile zitadel) does not render:" >&2
      sed 's/^/  /' "$TMP/err" >&2
      exit 1
    }
  done
  grep -v "^${OWN_IMAGE}[:@]" "$TMP/images" | grep -v '^rdeststream[-_]' | sort -u
  exit 0
fi
[ $# -eq 0 ] || { echo "usage: sh scripts/compose-check.sh [--images]" >&2; exit 2; }

NODE_IMAGE=$(sed -n 's/^FROM \(--platform=[^ ]* \)\{0,1\}\(node:[^ ]*\) AS webbuild$/\2/p' Dockerfile)
[ -n "$NODE_IMAGE" ] || { echo "compose-check: no node image in the Dockerfile" >&2; exit 2; }

fail=0
n=0
for c in $COMBOS; do
  for p in '' zitadel; do
    n=$((n + 1))
    if ! dc "$c" "$p" config --format json > "$TMP/$n.json" 2> "$TMP/$n.err"; then
      echo "compose-check: $c${p:+ (profile $p)} does not render:" >&2
      sed 's/^/  /' "$TMP/$n.err" >&2
      fail=1
      continue
    fi
    { printf '### %s\n' "$c${p:+ (profile $p)}"; cat "$TMP/$n.json"; echo; } >> "$TMP/all"
  done
done
ztag=
for z in zitadel zitadel-login; do
  pin=$(sed -n 's|^FROM ghcr.io/zitadel/'"$z"':\([^ ]*\) AS '"$z"'$|\1|p' deploy/zitadel/Dockerfile)
  def=$(sed -n 's|^ *image: ghcr.io/zitadel/'"$z"':[$]{ZITADEL_VERSION:-\([^}]*\)}$|\1|p' compose.yaml)
  if [ -z "$pin" ] || [ "$pin" != "$def" ]; then
    echo "compose-check: compose.yaml's default for ghcr.io/zitadel/$z is '${def:-none}', deploy/zitadel/Dockerfile pins '${pin:-none}': give compose.yaml the Dockerfile's tag and digest" >&2
    fail=1
  fi
  # One ZITADEL_VERSION sets both tags, so both defaults name one release.
  if [ -z "$ztag" ]; then
    ztag=${def%%@*}
  elif [ "${def%%@*}" != "$ztag" ]; then
    echo "compose-check: compose.yaml's defaults name ghcr.io/zitadel/zitadel '$ztag' and ghcr.io/zitadel/zitadel-login '${def%%@*}': ZITADEL_VERSION sets both, give them one release" >&2
    fail=1
  fi
done
# The version the operator docs name.
if [ -n "$ztag" ]; then
  if ! grep -qF "compose.yaml pins $ztag by tag and digest" .env.example || ! grep -qxF "#ZITADEL_VERSION=$ztag" .env.example; then
    echo "compose-check: .env.example's ZITADEL_VERSION comment and example do not both name compose.yaml's $ztag" >&2
    fail=1
  fi
  if ! grep -qF "| \`ZITADEL_VERSION\` | \`$ztag\` and its digest |" docs/self-hosting.md; then
    echo "compose-check: the ZITADEL_VERSION row of docs/self-hosting.md does not name compose.yaml's $ztag" >&2
    fail=1
  fi
fi
[ "$fail" = 0 ] || exit 1

# The renderings reach Node on its standard input: "### <combination>"
# lines, each followed by that rendering's JSON.
JS=$(cat << 'EOF'
const fs = require("fs");
const words = (v) => v.split(/\s+/).filter(Boolean);
const rootOneshots = words(process.env.ROOT_ONESHOTS);
const imageUser = words(process.env.IMAGE_USER);
const noNetwork = words(process.env.NO_NETWORK);
const own = process.env.OWN_IMAGE;
const problems = [];
let checked = 0;
const renderings = fs.readFileSync(0, "utf8").split(/^### /m).filter(Boolean);
for (const r of renderings) {
  const nl = r.indexOf("\n");
  const combo = r.slice(0, nl);
  const cfg = JSON.parse(r.slice(nl + 1));
  for (const [name, s] of Object.entries(cfg.services || {})) {
    checked++;
    const bad = (what) => problems.push(`${combo}: ${name}: ${what}`);
    const dev = combo.startsWith("compose.dev.yaml");
    const image = s.image || "";
    if (!s.build && !image.startsWith(own + ":") && !/@sha256:[0-9a-f]{64}$/.test(image)) bad(`image ${image} is not pinned by digest`);
    if (dev) continue; // the development stack: pins only
    if (!(Number(s.mem_limit) > 0)) bad("no mem_limit");
    if (!(Number(s.pids_limit) > 0)) bad("no pids_limit");
    const log = s.logging || {};
    const opt = log.options || {};
    if (log.driver !== "json-file" || !opt["max-size"] || !opt["max-file"]) bad("log not rotated (logging: json-file with max-size and max-file)");
    if (!(s.security_opt || []).includes("no-new-privileges:true")) bad("no security_opt no-new-privileges:true");
    const user = s.user === undefined ? "" : String(s.user);
    const caps = s.cap_add || [];
    if (rootOneshots.includes(name)) {
      if (!/^0(:0)?$/.test(user)) bad(`listed as a root one-shot but user is "${user}"`);
      if (s.network_mode !== "none") bad("a root one-shot must have network_mode: none");
      if (s.restart && s.restart !== "no") bad("a root one-shot must not restart");
      if (!(s.cap_drop || []).includes("ALL")) bad("a root one-shot must drop all capabilities");
      for (const c of caps) if (!["CHOWN", "DAC_READ_SEARCH"].includes(c)) bad(`a root one-shot adds ${c}`);
    } else {
      if (user === "") {
        if (!imageUser.includes(name)) bad("no user: (and its image is not listed as setting a non-root user)");
      } else if (/^(0|root)(:|$)/.test(user)) bad(`runs as root (user: ${user})`);
      if (caps.length) bad(`adds capabilities ${caps.join(", ")}`);
      if (!(s.cap_drop || []).includes("ALL")) bad("does not drop all capabilities (cap_drop: [ALL])");
    }
    if (noNetwork.includes(name) && s.network_mode !== "none") bad("listed without network but network_mode is not none");
  }
}
if (problems.length) {
  for (const p of problems) console.error("compose-check: " + p);
  process.exit(1);
}
console.error(`compose-check: ${checked} services in ${renderings.length} renderings checked`);
EOF
)
docker run --rm -i -e LC_ALL=C \
  -e ROOT_ONESHOTS="$ROOT_ONESHOTS" -e IMAGE_USER="$IMAGE_USER" -e NO_NETWORK="$NO_NETWORK" \
  -e OWN_IMAGE="$OWN_IMAGE" "$NODE_IMAGE" node -e "$JS" < "$TMP/all"
