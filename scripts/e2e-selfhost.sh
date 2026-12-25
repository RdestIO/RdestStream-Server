#!/bin/sh
# End-to-end check of the self-hosted stack: builds the image from this
# checkout, starts compose.yaml + compose.build.yaml + compose.local.yaml with
# the bundled Zitadel on one machine (Caddy's internal CA, *.127.0.0.1.sslip.io
# answered locally), runs the checks below in order, and removes everything
# it created. Exits non-zero at the first failed check, naming it, followed by
# the tail of the relevant service logs with secrets redacted.
#
#   sh scripts/e2e-selfhost.sh
#
# Needs Docker with Compose v2, a POSIX shell and curl; Node, Chromium and
# openssl run in the image built from scripts/e2e. Host ports 80, 443, 8322,
# 8004/udp, 8005/udp and E2E_WEBRTC_ICE_PORT (default 28189, tcp+udp) must be
# free; when one is taken, the script prints what holds it (port_holder) and
# waits for one held by something other than a container (PORT_PROBES), and
# projects of other runs of this script are listed with the command that
# removes a leftover. With E2E_LOG_DIR set, a failed or interrupted run
# writes the logs it has there, redacted.
#
# shellcheck disable=SC2016 # '$VAR' in single quotes is expanded by the container's shell
set -eu
set +x # tokens and passwords pass through variables and arguments
# The script's own stdout and stderr, for cleanup: bash runs a trap inside
# the redirections of the function it interrupts (dc ... > /dev/null).
exec 8>&1 9>&2

REPO=$(cd "$(dirname "$0")/.." && pwd)

# Compose must read only the generated .env: exported variables of the
# caller's shell would override it.
for v in $(grep -ho '\${[A-Za-z_][A-Za-z0-9_]*' "$REPO"/compose.yaml "$REPO"/compose.build.yaml "$REPO"/compose.local.yaml | sed 's/^\${//' | sort -u) \
  COMPOSE_FILE COMPOSE_PROFILES COMPOSE_PROJECT_NAME COMPOSE_ENV_FILES; do
  unset "$v"
done

RAND=$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')
PROJECT=rdest-e2e-$RAND
IMAGE=ghcr.io/rdestio/rdeststream-server:e2e-$RAND
TOOLS=rdest-e2e-tools:$RAND
PUBLISHER=$PROJECT-publisher
READER=$PROJECT-reader
D=127.0.0.1.sslip.io
PANEL=panel.$D
PANEL2=panel2.$D
RTC=rtc.$D
AUTH=auth.$D
ADMIN_EMAIL=admin@example.com
USER_EMAIL=user@example.com
LEAD_EMAIL=lead@example.com
ICE_PORT=${E2E_WEBRTC_ICE_PORT:-28189}
T0=$(date +%s)

umask 077
TMP=$(mktemp -d "${TMPDIR:-/tmp}/rdest-e2e.XXXXXX")
ENVF=$TMP/.env
: > "$TMP/secrets"

dc() {
  docker compose --project-directory "$REPO" -p "$PROJECT" --env-file "$ENVF" \
    -f "$REPO/compose.yaml" -f "$REPO/compose.build.yaml" -f "$REPO/compose.local.yaml" "$@"
}

elapsed() { echo $(($(date +%s) - T0)); }
ok() { printf 'ok   %4ss  %s\n' "$(elapsed)" "$1"; }
note() { printf '            %s\n' "$1"; }

# secret VALUE: redacted from every log this script prints or writes.
secret() {
  printf '%s\n' "$1" >> "$TMP/secrets"
  if [ "${GITHUB_ACTIONS:-}" = true ]; then printf '::add-mask::%s\n' "$1"; fi
}

# redact: stdin to stdout with every registered secret value, JWT-shaped
# string, URL credential and Zitadel template "Code" argument (one-time
# codes) replaced. Without a readable secrets list it prints a notice
# instead of the input.
redact() {
  awk -v f="$TMP/secrets" '
    BEGIN {
      while ((r = (getline s < f)) > 0) if (length(s) >= 6) sec[++n] = s
      if (r < 0) { print "[output withheld: the list of secret values is unreadable]"; withheld = 1 }
    }
    withheld { next }
    {
      line = $0
      for (i = 1; i <= n; i++) {
        out = ""
        while ((p = index(line, sec[i])) > 0) {
          out = out substr(line, 1, p - 1) "[redacted]"
          line = substr(line, p + length(sec[i]))
        }
        line = out line
      }
      print line
    }' | sed -E \
    -e 's/eyJ[A-Za-z0-9_-]+(\.[A-Za-z0-9_-]*)+/[redacted-token]/g' \
    -e 's#(rtsps?|rtmps?|srt)://[^/@[:space:]]+@#\1://[redacted]@#g' \
    -e 's/((^|[^A-Za-z])Code"?[:=] *"?)[A-Za-z0-9]+/\1[redacted]/g'
}

# fail ASSERTION [SERVICE...]
fail() {
  printf 'FAIL %4ss  %s\n' "$(elapsed)" "$1" >&2
  shift
  for svc in "$@"; do
    printf -- '--- last 60 log lines of %s (redacted)\n' "$svc" >&2
    dc logs --no-color --tail 60 "$svc" 2>&1 | redact >&2 || true
  done
  exit 1
}

# show_file FILE: prints a captured output file, redacted, to stderr.
show_file() {
  printf -- '--- %s (redacted)\n' "$(basename "$1")" >&2
  tail -n 40 "$1" 2>/dev/null | redact >&2 || true
}

# project_left: number of containers, volumes and networks labelled with the project.
project_left() {
  echo $(($(docker ps -aq --filter "label=com.docker.compose.project=$PROJECT" | wc -l) +
    $(docker volume ls -q --filter "label=com.docker.compose.project=$PROJECT" | wc -l) +
    $(docker network ls -q --filter "label=com.docker.compose.project=$PROJECT" | wc -l)))
}

cleanup() {
  status=$?
  # A second signal must not cut the teardown short.
  trap '' INT TERM HUP
  trap - EXIT
  exec 1>&8 2>&9 < /dev/null
  set +e
  if docker inspect "$PUBLISHER" > /dev/null 2>&1; then
    docker logs "$PUBLISHER" > "$TMP/publisher.log" 2>&1
    docker rm -f "$PUBLISHER" > /dev/null 2>&1
  fi
  if docker inspect "$READER" > /dev/null 2>&1; then
    docker logs "$READER" > "$TMP/reader.log" 2>&1
    docker rm -f "$READER" > /dev/null 2>&1
  fi
  if [ "$status" -ne 0 ] && [ -n "${E2E_LOG_DIR:-}" ]; then
    mkdir -p "$E2E_LOG_DIR"
    if [ -s "$ENVF" ]; then
      for svc in $(dc ps -a --format '{{.Service}}' 2>/dev/null | sort -u); do
        dc logs --no-color --timestamps "$svc" 2>&1 | redact > "$E2E_LOG_DIR/$svc.log"
      done
    fi
    for f in build.log up.log bootstrap.out bootstrap.err unlock.out unlock.err login.err hosted.err publisher.log reader.log curl.err; do
      if [ -f "$TMP/$f" ]; then redact < "$TMP/$f" > "$E2E_LOG_DIR/$f"; fi
    done
    echo "redacted logs written to $E2E_LOG_DIR" >&2
  fi
  if [ -s "$ENVF" ]; then
    dc down -v --remove-orphans --timeout 10 > "$TMP/down.log" 2>&1 || show_file "$TMP/down.log"
  fi
  # Whatever compose could not remove (a failed start, an interrupted down).
  for _try in 1 2 3; do
    [ "$(project_left)" != 0 ] || break
    docker ps -aq --filter "label=com.docker.compose.project=$PROJECT" | xargs docker rm -f > /dev/null 2>&1
    docker volume ls -q --filter "label=com.docker.compose.project=$PROJECT" | xargs docker volume rm > /dev/null 2>&1
    docker network ls -q --filter "label=com.docker.compose.project=$PROJECT" | xargs docker network rm > /dev/null 2>&1
  done
  docker image rm "$IMAGE" "$TOOLS" > /dev/null 2>&1
  left_c=$(docker ps -aq --filter "label=com.docker.compose.project=$PROJECT" | wc -l | tr -d ' ')
  left_v=$(docker volume ls -q --filter "label=com.docker.compose.project=$PROJECT" | wc -l | tr -d ' ')
  left_n=$(docker network ls -q --filter "label=com.docker.compose.project=$PROJECT" | wc -l | tr -d ' ')
  rm -rf "$TMP"
  if [ "$left_c$left_v$left_n" = 000 ]; then
    ok "teardown: project $PROJECT has 0 containers, 0 volumes, 0 networks"
  else
    printf 'FAIL %4ss  teardown: project %s still has %s containers, %s volumes, %s networks\n' \
      "$(elapsed)" "$PROJECT" "$left_c" "$left_v" "$left_n" >&2
    [ "$status" -ne 0 ] || status=1
  fi
  if [ "$status" -eq 0 ]; then echo "PASS in $(elapsed)s"; else echo "FAILED after $(elapsed)s" >&2; fi
  exit "$status"
}
trap cleanup EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

hcurl() {
  curl -q -sS --noproxy '*' --max-time 30 --cacert "$TMP/ca/root.crt" \
    --resolve "$PANEL:443:127.0.0.1" --resolve "$PANEL2:443:127.0.0.1" \
    --resolve "$AUTH:443:127.0.0.1" --resolve "$RTC:443:127.0.0.1" "$@"
}

# api CURLRC|- METHOD URL [CURL-ARGS...]: body to $TMP/body, prints the status.
api() {
  _rc=$1 _method=$2 _url=$3
  shift 3
  if [ "$_rc" = - ]; then
    hcurl -X "$_method" -o "$TMP/body" -w '%{http_code}' "$@" "$_url" 2> "$TMP/curl.err" || true
  else
    hcurl -K "$_rc" -X "$_method" -o "$TMP/body" -w '%{http_code}' "$@" "$_url" 2> "$TMP/curl.err" || true
  fi
}

# json EXPR [FILE]: see scripts/e2e/json.mjs. Its error messages can quote
# the input, so they are redacted.
json() {
  _st=0
  docker run --rm -i "$TOOLS" node json.mjs "$1" < "${2:-$TMP/body}" 2> "$TMP/json.err" || _st=$?
  redact < "$TMP/json.err" >&2
  return "$_st"
}

# bearer_rc NAME TOKEN: curl config file sending the token.
bearer_rc() {
  printf 'header = "Authorization: Bearer %s"\n' "$2" > "$TMP/$1.curlrc"
  echo "$TMP/$1.curlrc"
}

# caddy_net: "<network> <caddy's address on it>", for helpers that must reach
# the auth domain from inside the stack.
caddy_net() {
  docker inspect -f '{{range $n, $e := .NetworkSettings.Networks}}{{$n}} {{$e.IPAddress}}{{"\n"}}{{end}}' \
    "$(dc ps -q caddy)" | sed -n '1p'
}

# login_admin REDIRECT_URI [CLIENT_ID]: scripts/e2e/login-api.mjs, output in
# $TMP/login.out; the client is the panel's unless named.
login_admin() {
  # shellcheck disable=SC2046 # caddy_net prints two words
  set -- "$1" "${2:-$CLIENT_ID}" $(caddy_net)
  E2E_PASSWORD=$ADMIN_PASSWORD E2E_LOGIN_CLIENT_PAT=$LOGIN_PAT docker run --rm \
    --network "$3" --add-host "$AUTH:$4" -v "$TMP/ca:/ca:ro" -e NODE_EXTRA_CA_CERTS=/ca/root.crt \
    -e E2E_ISSUER="https://$AUTH" -e E2E_CLIENT_ID="$2" -e E2E_REDIRECT_URI="$1" \
    -e E2E_LOGIN_NAME="$ADMIN_EMAIL" -e E2E_PASSWORD -e E2E_LOGIN_CLIENT_PAT \
    "$TOOLS" node login-api.mjs > "$TMP/login.out" 2> "$TMP/login.err"
}

# driver_secrets FILE: registers the values a login driver reported (see
# scripts/e2e/oidc.mjs), whether or not it succeeded.
driver_secrets() {
  while IFS= read -r _l; do
    case $_l in "secret "?* | "token "?*) secret "${_l#* }" ;; esac
  done < "$1"
}

token_of() { sed -n 's/^token //p' "$1"; }

# bootstrap_run: exit code of the latest bootstrap run; its stdout in
# $TMP/bootstrap.out, its stderr in $TMP/bootstrap.err (one container keeps
# every run's output).
bootstrap_run() {
  _id=$(dc ps -a -q bootstrap) && [ -n "$_id" ] || return 1
  _since=$(docker inspect -f '{{.State.StartedAt}}' "$_id") || return 1
  docker logs --since "$_since" "$_id" > "$TMP/bootstrap.out" 2> "$TMP/bootstrap.err" || return 1
  docker inspect -f '{{.State.ExitCode}}' "$_id"
}

# login_redirect: the default redirect URI of the instance's login policy,
# then the one of the login settings Zitadel gives for the users of the
# RdestStream organization ($ORG_ID), which the login UI reads:
# "<instance> <users>", "none" for an empty one.
login_redirect() {
  [ "$(api "$ZADMIN" GET "https://$AUTH/admin/v1/policies/login")" = 200 ] || return 1
  _inst=$(json 'o.policy.defaultRedirectUri || "none"') || return 1
  [ "$(api "$ZADMIN" GET "https://$AUTH/v2/settings/login?ctx.orgId=$ORG_ID")" = 200 ] || return 1
  _users=$(json 'o.settings.defaultRedirectUri || "none"') || return 1
  echo "$_inst $_users"
}

# redirect_is URI WHEN: fails unless both of login_redirect are URI.
redirect_is() {
  _got=$(login_redirect) && [ "$_got" = "$1 $1" ] ||
    fail "$2: the login policy's default redirect URI is $1, also in the login settings of the organization's users (got ${_got:-unreadable})" bootstrap zitadel
}

# The fields of a login policy answer that an update does not take, as in
# internal/bootstrap/zitadel.go (loginPolicyReadOnly).
POLICY_RO='["details", "isDefault", "secondFactors", "multiFactors", "idps"]'
# Zitadel's answers leave out a field that holds its zero value (proto-JSON:
# false, "", a zero duration "0s", an empty list), where an update body can
# name it: POLICY_NORM, a JavaScript function, drops those fields and
# details, and sorts the keys, so that two policies compare as strings.
POLICY_NORM='(p) => JSON.stringify(Object.fromEntries(Object.entries(p).filter(([k, v]) => k !== "details" && v !== false && v !== "" && v !== "0s" && v !== null && !(Array.isArray(v) && v.length === 0)).sort(([a], [b]) => (a < b ? -1 : 1))))'

# update_body FILE [CHANGES]: the update body for the login policy answer
# in FILE (without the fields an update does not take), with the fields of
# the JavaScript object CHANGES set.
update_body() {
  json "JSON.stringify(Object.assign(Object.fromEntries(Object.entries(o.policy).filter(([k]) => !$POLICY_RO.includes(k))), ${2:-"{}"}))" "$1"
}

# policy_norm FILE [CHANGES]: the login policy of FILE (an answer's policy,
# or an update body) with CHANGES set, normalised by POLICY_NORM.
policy_norm() { json "($POLICY_NORM)(Object.assign({}, o.policy || o, ${2:-"{}"}))" "$1"; }

# update_norm FILE: policy_norm without the fields an update does not take.
update_norm() { json "($POLICY_NORM)(Object.fromEntries(Object.entries(o.policy || o).filter(([k]) => !$POLICY_RO.includes(k))))" "$1"; }

# settled CMD...: runs CMD until it succeeds, up to 10 times a second
# apart. GET /admin/v1/policies/login reads a projection that can trail an
# update just made (Zitadel v4.23.2's DefaultLoginPolicy triggers none).
settled() {
  _settle=1
  until "$@"; do
    [ "$_settle" -lt 10 ] || return 1
    _settle=$((_settle + 1))
    sleep 1
  done
}

# policy_equals FILE [CHANGES]: the instance's login policy, read now and
# normalised, is that of FILE with CHANGES; $_got and $_want hold both.
policy_equals() {
  [ "$(api "$ZADMIN" GET "https://$AUTH/admin/v1/policies/login")" = 200 ] &&
    _got=$(policy_norm "$TMP/body") && _want=$(policy_norm "$1" "${2:-"{}"}") && [ "$_got" = "$_want" ]
}

# update_held FILE: the instance's login policy, read now, holds the update
# body in FILE (both by update_norm); $_got and $_want hold both.
update_held() {
  [ "$(api "$ZADMIN" GET "https://$AUTH/admin/v1/policies/login")" = 200 ] &&
    _got=$(update_norm "$TMP/body") && _want=$(update_norm "$1") && [ "$_got" = "$_want" ]
}

# login_changes SKIP: for each change event of the instance's login policy
# after the first SKIP, oldest first, the fields it names, sorted and
# comma-separated, the events separated by ";" ("none" without one).
# Zitadel's change event names exactly the fields an update changed
# (internal/command/instance_policy_login_model.go, NewChangedEvent).
login_changes() {
  [ "$(api "$ZADMIN" POST "https://$AUTH/admin/v1/events/_search" -H 'Content-Type: application/json' \
    -d '{"limit":1000,"asc":true,"event_types":["instance.policy.login.changed"]}')" = 200 ] &&
    json "(o.events || []).slice($1).map((e) => Object.keys(e.payload || {}).sort().join(',')).join(';') || 'none'"
}
login_change_count() { login_changes 0 > /dev/null && json '(o.events || []).length'; }

show_bootstrap() { show_file "$TMP/bootstrap.out"; show_file "$TMP/bootstrap.err"; }

# bootstrap_lines WORDS: bootstrap's stderr is empty; its stdout is at least
# the 10 step lines, then one "bootstrap file /…" and one "sync PAT cleanup"
# line, every line ending in ": <one of WORDS>" (a|b|c).
bootstrap_lines() {
  [ ! -s "$TMP/bootstrap.err" ] || { echo "  bootstrap wrote to stderr:" >&2; show_file "$TMP/bootstrap.err"; return 1; }
  _st=0
  awk -v w="$1" '
    $0 !~ (": (" w ")$") { bad = 1; print "  unexpected line: " $0 }
    /^bootstrap file \// { file++; next }
    /^sync PAT cleanup: / { cleanup++; next }
    { steps++ }
    END {
      if (steps < 10 || file != 1 || cleanup != 1) {
        bad = 1
        printf "  %d step lines (want at least 10), %d \"bootstrap file\" and %d \"sync PAT cleanup\" lines (want 1 each)\n", steps, file, cleanup
      }
      exit bad
    }' "$TMP/bootstrap.out" > "$TMP/lines.err" || _st=$?
  redact < "$TMP/lines.err" >&2
  return "$_st"
}

# wait_healthy SECONDS: every running container with a healthcheck reports
# healthy; prints the services still waiting when the time is up.
wait_healthy() {
  _end=$(($(date +%s) + $1))
  while :; do
    _ids=$(dc ps -q) && [ -n "$_ids" ] || { echo "(docker compose ps failed or listed nothing)"; return 1; }
    _pending=$(for c in $_ids; do
      docker inspect -f '{{if .State.Health}}{{.State.Health.Status}}{{end}} {{index .Config.Labels "com.docker.compose.service"}}' "$c" ||
        echo "starting $c"
    done | awk '$1 == "starting" || $1 == "unhealthy" { printf "%s ", $2 }')
    [ -n "$_pending" ] || return 0
    [ "$(date +%s)" -lt "$_end" ] || { echo "$_pending"; return 1; }
    sleep 1
  done
}

# project_ids FILE: the project's container IDs, sorted; fails when compose
# fails or lists none.
project_ids() { dc ps -a -q > "$1.raw" && sort "$1.raw" > "$1" && [ -s "$1" ]; }

# long_running FILE: "<name> <start time>" of the containers that keep
# running; fails when compose or docker inspect fails or none is listed.
long_running() {
  project_ids "$1.ids" || return 1
  : > "$1.raw"
  while IFS= read -r c; do
    docker inspect -f '{{.HostConfig.RestartPolicy.Name}} {{.Name}} {{.State.StartedAt}}' "$c" >> "$1.raw" || return 1
  done < "$1.ids"
  awk '$1 != "no" { print $2, $3 }' "$1.raw" | sort > "$1"
  [ -s "$1" ]
}

bootstrap_sha() { dc exec -T server sh -c 'sha256sum "$BOOTSTRAP_FILE"' | cut -d' ' -f1; }

# urlenc TEXT: TEXT percent-encoded for a query value.
urlenc() {
  printf '%s' "$1" | od -An -tx1 -v | awk '
    function byte(h) { return index("0123456789abcdef", substr(h, 1, 1)) * 16 + index("0123456789abcdef", substr(h, 2, 1)) - 17 }
    { for (i = 1; i <= NF; i++) { n = byte($i); c = n < 128 ? sprintf("%c", n) : ""; if (c ~ /^[A-Za-z0-9._~-]$/) printf "%s", c; else printf "%%%s", toupper($i) } }'
}

# authorize CLIENT_ID REDIRECT_URI: status of a code-flow request to
# Zitadel's authorization endpoint; body in $TMP/body, headers in
# $TMP/headers.
authorize() {
  api - GET "https://$AUTH/oauth/v2/authorize?client_id=$(urlenc "$1")&redirect_uri=$(urlenc "$2")&response_type=code&scope=openid&code_challenge=e2eAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA&code_challenge_method=S256" \
    -D "$TMP/headers"
}

# location: the Location header of $TMP/headers without its query.
location() { tr -d '\r' < "$TMP/headers" | sed -n 's/^[Ll]ocation: *//p' | cut -d'?' -f1; }

# refused_redirect REDIRECT_URI: Zitadel refuses the Android app's client
# with this redirect URI; prints "<status> <error>: <error_description>".
refused_redirect() {
  _st=$(authorize "$APP_CLIENT_ID" "$1")
  _why=$(json 'o.error + ": " + o.error_description' 2> /dev/null) || _why="(no JSON error)"
  echo "$_st $_why"
  [ "$_st" = 400 ] && case $_why in "invalid_request: "*redirect_uri*) true ;; *) false ;; esac
}

# list_native_app: the answer of ListApplications for the Android app's
# application in $TMP/body.
list_native_app() {
  _st=$(api "$ZADMIN" POST "https://$AUTH/zitadel.application.v2.ApplicationService/ListApplications" \
    -H 'Content-Type: application/json' \
    --data "{\"filters\":[{\"projectIdFilter\":{\"projectId\":\"$PROJECT_ID\"}},{\"nameFilter\":{\"name\":\"RdestStream Android\",\"method\":\"TEXT_FILTER_METHOD_EQUALS\"}}]}")
  [ "$_st" = 200 ] || { echo "ListApplications answered $_st"; return 1; }
}

# native_app_config: the Android app's application as Zitadel holds it, a
# JSON object with its sorted redirect ("r") and post-logout ("l") URIs,
# development mode ("d") and client ID ("c").
native_app_config() {
  list_native_app || return 1
  json '(o.applications ?? []).length !== 1 ? "applications: " + (o.applications ?? []).length : JSON.stringify((c => ({
    r: [...(c.redirectUris ?? [])].sort(), l: [...(c.postLogoutRedirectUris ?? [])].sort(),
    d: c.developmentMode ?? false, c: c.clientId }))(o.applications[0].oidcConfiguration ?? {}))'
}

# native_app_want URI...: native_app_config of the Android app's client with
# these redirect URIs, given in sorted order.
native_app_want() {
  _r=$(printf '"%s",' "$@")
  printf '{"r":[%s],"l":["pl.rdest.screenstream.dev:/auth/logout","pl.rdest.screenstream:/auth/logout"],"d":false,"c":"%s"}\n' "${_r%,}" "$APP_CLIENT_ID"
}

# native_app_keyed HOST: native_app_want of the client keyed on HOST.
native_app_keyed() { native_app_want "pl.rdest.screenstream.dev:/auth/callback/$1" "pl.rdest.screenstream:/auth/callback/$1"; }

# native_app_store URI...: the Android app's client with these redirect
# URIs and otherwise the configuration bootstrap gives it, written through
# Zitadel's API; prints the status and Zitadel's answer when that is not 200.
native_app_store() {
  list_native_app || return 1
  _id=$(json 'o.applications[0].applicationId') || { echo "no application ID in ListApplications"; return 1; }
  _r=$(printf '"%s",' "$@")
  _st=$(api "$ZADMIN" POST "https://$AUTH/zitadel.application.v2.ApplicationService/UpdateApplication" \
    -H 'Content-Type: application/json' \
    --data "{\"projectId\":\"$PROJECT_ID\",\"applicationId\":\"$_id\",\"oidcConfiguration\":{\"redirectUris\":[${_r%,}],\"postLogoutRedirectUris\":[\"pl.rdest.screenstream.dev:/auth/logout\",\"pl.rdest.screenstream:/auth/logout\"],\"responseTypes\":[\"OIDC_RESPONSE_TYPE_CODE\"],\"grantTypes\":[\"OIDC_GRANT_TYPE_AUTHORIZATION_CODE\",\"OIDC_GRANT_TYPE_REFRESH_TOKEN\"],\"applicationType\":\"OIDC_APP_TYPE_NATIVE\",\"authMethodType\":\"OIDC_AUTH_METHOD_TYPE_NONE\",\"accessTokenType\":\"OIDC_TOKEN_TYPE_JWT\",\"accessTokenRoleAssertion\":true,\"developmentMode\":false}}")
  [ "$_st" = 200 ] || { echo "UpdateApplication answered $_st: $(head -c 300 "$TMP/body")"; return 1; }
}

# native_login_checks HOST OTHER_HOST: Zitadel holds the Android app's
# client with exactly HOST's keyed redirect URIs, starts a login on each and
# refuses the bare :/auth, OTHER_HOST's key and URIs that extend HOST's key.
native_login_checks() {
  _got=$(native_app_config) || fail "the Android app's application readable through Zitadel's API: $_got" zitadel
  [ "$_got" = "$(native_app_keyed "$1")" ] || fail "Zitadel holds the Android app's client with exactly the keyed URIs for $1, development mode off (got $_got)" bootstrap zitadel
  for scheme in pl.rdest.screenstream pl.rdest.screenstream.dev; do
    st=$(authorize "$APP_CLIENT_ID" "$scheme:/auth/callback/$1")
    case $st in 302 | 303) ;; *) fail "authorization request with $scheme:/auth/callback/$1 redirects to the login UI (got $st: $(head -c 300 "$TMP/body"))" zitadel ;; esac
    loc=$(location)
    case $loc in "https://$AUTH/ui/v2/login/"* | /ui/v2/login/*) ;; *) fail "authorization request with $scheme:/auth/callback/$1 redirects to the login UI (got $st to $loc)" zitadel ;; esac
    tr -d '\r' < "$TMP/headers" | grep -qi '^location: .*[?&]authRequest=' || fail "the login UI redirect carries an authRequest" zitadel
  done
  refused='' first=''
  for r in pl.rdest.screenstream:/auth pl.rdest.screenstream.dev:/auth "pl.rdest.screenstream:/auth/callback/$2" \
    "pl.rdest.screenstream:/auth/callback/$1.evil.example" "pl.rdest.screenstream:/auth/callback/$1/x" \
    pl.rdest.screenstream:/auth/callback/ "pl.rdest.screenstream://auth/callback/$1"; do
    why=$(refused_redirect "$r") || fail "Zitadel refuses the Android app's client with $r: 400 invalid_request naming redirect_uri (got $why)" zitadel
    [ -n "$first" ] || first=$why
    [ "$why" = "$first" ] || fail "Zitadel answers every refused redirect URI alike (got \"$first\", then for $r \"$why\")" zitadel
    refused="$refused, $r"
  done
  note "keyed URIs: $st to $loc; each of ${refused#, }: $first"
}

pw() { printf '%s-%sAa1!' "$1" "$(od -An -N12 -tx1 /dev/urandom | tr -d ' \n')"; }

# leftover_hint: names the projects of other runs of this script (still
# running, or left behind by a killed run) and the command that removes a
# leftover.
leftover_hint() {
  _left=$( {
    docker ps -a --filter label=com.docker.compose.project --format '{{.Label "com.docker.compose.project"}}'
    docker volume ls --filter label=com.docker.compose.project --format '{{.Label "com.docker.compose.project"}}'
    docker network ls --filter label=com.docker.compose.project --format '{{.Label "com.docker.compose.project"}}'
  } 2> /dev/null | grep '^rdest-e2e-' | grep -vx "$PROJECT" | sort -u)
  [ -n "$_left" ] || return 0
  echo "--- other runs of this script hold projects (still running, or left by a killed run); a leftover is removed with:" >&2
  for _p in $_left; do echo "  docker compose -p $_p down -v --remove-orphans" >&2; done
}

# port_holder PORT/PROTO: prints what holds the host port: the listening
# sockets on it (ss, through sudo -n where that works, so that the process
# shows; Linux only) and the containers publishing it.
port_holder() {
  if command -v ss > /dev/null 2>&1; then
    case ${1#*/} in udp) _ss='ss -lunp' ;; *) _ss='ss -ltnp' ;; esac
    if command -v sudo > /dev/null 2>&1 && sudo -n true 2> /dev/null; then _ss="sudo -n $_ss"; fi
    $_ss "sport = :${1%/*}" 2> /dev/null | sed -n '2,$s/^/  socket: /p'
  else
    echo "  socket: not listed (no ss on this host)"
  fi
  docker ps --filter "publish=$1" --format 'container: {{.Names}} ({{.Image}}) {{.Ports}}' | sed 's/^/  /'
}

# Probes of a held host port that no container publishes, PORT_WAIT seconds
# apart: such a listener (a process of the host) may go away by itself.
PORT_PROBES=6
PORT_WAIT=10

# port_free PORT/PROTO: whether Docker can publish the host port.
port_free() { docker run --rm -p "${1%/*}:$1" --entrypoint /bin/true "$IMAGE" > "$TMP/port.err" 2>&1; }

# --- Preconditions -----------------------------------------------------------

command -v docker > /dev/null || { echo "docker is required" >&2; exit 2; }
command -v curl > /dev/null || { echo "curl is required" >&2; exit 2; }
docker compose version > /dev/null 2>&1 || { echo "Docker Compose v2 (docker compose) is required" >&2; exit 2; }

echo "project $PROJECT, image $IMAGE, scratch $TMP"

docker build -t "$IMAGE" "$REPO" > "$TMP/build.log" 2>&1 || { show_file "$TMP/build.log"; fail "docker build of the server image"; }
docker build -t "$TOOLS" "$REPO/scripts/e2e" >> "$TMP/build.log" 2>&1 || { show_file "$TMP/build.log"; fail "docker build of scripts/e2e"; }
ok "images built"

# A release build passes LICENSE_GATE=strict and fails on any finding of
# scripts/image-licenses.sh; this build only warns. The image records the
# result, which a cached build does not print again.
licence=$(docker run --rm --entrypoint sed "$IMAGE" -n 's/^.*Licence check: \([^.]*\)\..*$/\1/p' /licenses/alpine-packages.md 2>&1) || :
if [ "$licence" != passed ]; then
  if grep -q 'image-licenses: ' "$TMP/build.log"; then
    grep 'image-licenses: ' "$TMP/build.log" | redact >&2
  else
    echo "the build reused a cached layer; docker build --no-cache . prints the findings" >&2
  fi
  fail "licence check of the image: ${licence:-no result in /licenses/alpine-packages.md}; a release build fails on it (scripts/image-licenses.sh, licenses/README.md)"
fi
ok "licence check of the image passed, as a release build needs"

for p in 80/tcp 443/tcp 443/udp 8322/tcp 8004/udp 8005/udp "$ICE_PORT/tcp" "$ICE_PORT/udp"; do
  probe=1
  until port_free "$p"; do
    show_file "$TMP/port.err"
    port_holder "$p" > "$TMP/port.holder"
    echo "--- what holds host port $p" >&2
    if [ -s "$TMP/port.holder" ]; then cat "$TMP/port.holder" >&2; fi
    if grep -q '^  container: ' "$TMP/port.holder" || [ "$probe" -ge "$PORT_PROBES" ]; then
      leftover_hint
      fail "host port $p is free (probe $probe of $PORT_PROBES; set E2E_WEBRTC_ICE_PORT for the ICE port; the others are fixed in compose.yaml)"
    fi
    note "host port $p is held, by no container: probe $((probe + 1)) of $PORT_PROBES in $PORT_WAIT s"
    sleep "$PORT_WAIT"
    probe=$((probe + 1))
  done
  [ "$probe" = 1 ] || note "host port $p free at probe $probe of $PORT_PROBES"
done
ok "host ports free: 80, 443, 8322, 8004/udp, 8005/udp, $ICE_PORT"

# --- Configuration -----------------------------------------------------------

mkdir "$TMP/ca" "$TMP/apk"
chmod 755 "$TMP/ca" "$TMP/apk"
cat > "$ENVF" << EOF
PANEL_DOMAIN=$PANEL
RTC_DOMAIN=$RTC
AUTH_DOMAIN=$AUTH
PUBLIC_IP=127.0.0.1
ACME_EMAIL=e2e@example.com
ADMIN_EMAIL=$ADMIN_EMAIL
RDESTSTREAM_VERSION=e2e-$RAND
COMPOSE_PROFILES=zitadel
WEBRTC_ICE_PORT=$ICE_PORT
APK_DIR=$TMP/apk
EOF
docker run --rm "$IMAGE" gen-env --new > "$TMP/gen-env.out" 2> "$TMP/gen-env.err" || { show_file "$TMP/gen-env.err"; fail "gen-env --new exits 0"; }
cat "$TMP/gen-env.out" >> "$ENVF"
keys=$(sed -n 's/^\([A-Z][A-Z0-9_]*\)=..*$/\1/p' "$TMP/gen-env.out" | sort | tr '\n' ' ')
want="ADMIN_INITIAL_PASSWORD MEDIAMTX_HOOK_SECRET PLAYBACK_SECRET POSTGRES_PASSWORD ZITADEL_DB_PASSWORD ZITADEL_LOGIN_COOKIE_SECRET ZITADEL_MASTERKEY "
[ "$keys" = "$want" ] || fail "gen-env --new writes non-empty $want(got: $keys)"
sed -n 's/^[A-Z][A-Z0-9_]*=\(..*\)$/\1/p' "$TMP/gen-env.out" > "$TMP/gen-env.values"
while IFS= read -r v; do secret "$v"; done < "$TMP/gen-env.values"
ADMIN_PASSWORD=$(sed -n 's/^ADMIN_INITIAL_PASSWORD=//p' "$ENVF")
docker run --rm -i "$IMAGE" gen-env < "$ENVF" > "$TMP/gen-env.again" 2>&1 || { show_file "$TMP/gen-env.again"; fail "gen-env on the filled .env exits 0"; }
[ ! -s "$TMP/gen-env.again" ] || fail "gen-env on the filled .env adds nothing ($(wc -c < "$TMP/gen-env.again" | tr -d ' ') bytes)"
ok "gen-env fills the env: $want"

# --- First start -------------------------------------------------------------

dc up -d --build > "$TMP/up.log" 2>&1 || { show_file "$TMP/up.log"; fail "docker compose up -d --build" bootstrap zitadel server; }
for svc in caddy postgres zitadel zitadel-login localca certsync server mediamtx; do
  [ "$(dc ps --status running -q "$svc")" != "" ] || fail "service $svc is running" "$svc"
done
# shellcheck disable=SC2086 # one word per service
pending=$(wait_healthy 120) || fail "every service with a healthcheck is healthy within 120 s (waiting: $pending)" $pending
ok "up -d --build: every service running, those with a healthcheck healthy"

code=$(bootstrap_run) || fail "bootstrap container and its log readable" bootstrap
[ "$code" = 0 ] || { show_bootstrap; fail "bootstrap exits 0 (exit $code)"; }
redact < "$TMP/bootstrap.out" | sed 's/^/            bootstrap: /'
bootstrap_lines 'created|updated|unchanged|skipped' || fail "bootstrap prints the step, file and cleanup lines, none failed, nothing on stderr"
cp "$TMP/bootstrap.out" "$TMP/bootstrap.first"
ok "bootstrap exited 0, stderr empty"

# Zitadel's IAM_OWNER PAT, redacted and sent to Zitadel's API through
# $ZADMIN, and the sync PAT in the bootstrap file, read only to redact it.
vol=$(docker volume ls -q --filter "label=com.docker.compose.project=$PROJECT" --filter label=com.docker.compose.volume=zitadel-admin-pat)
[ -n "$vol" ] || fail "the project's zitadel-admin-pat volume exists"
v=$(docker run --rm --network none --user 0 -v "$vol:/p:ro" --entrypoint cat "$IMAGE" /p/admin.pat) ||
  fail "admin PAT readable from its volume"
[ -n "$v" ] || fail "admin PAT file not empty"
secret "$v"
ZADMIN=$(bearer_rc zitadel-admin "$v")
dc exec -T server sh -c 'cat "$BOOTSTRAP_FILE"' > "$TMP/bootstrap.json" || fail "bootstrap file readable in the server container" server
v=$(json 'o.sync_pat' "$TMP/bootstrap.json") || fail "bootstrap file has sync_pat"
secret "$v"

dc cp caddy:/data/caddy/pki/authorities/local/root.crt "$TMP/ca/root.crt" > /dev/null 2>&1 || fail "Caddy's local root exists" caddy
chmod 644 "$TMP/ca/root.crt"

st=$(api - GET "https://$AUTH/.well-known/openid-configuration")
[ "$st" = 200 ] || { show_file "$TMP/curl.err"; fail "discovery document on https://$AUTH answers 200 (got $st)" caddy zitadel; }
[ "$(json 'o.issuer')" = "https://$AUTH" ] || fail "discovery issuer is https://$AUTH" zitadel
# Zitadel takes the instance's host from Forwarded and X-Zitadel-Forwarded
# (a foreign one: "Instance not found"); the auth site drops both
# (deploy/Caddyfile).
st=$(api - GET "https://$AUTH/.well-known/openid-configuration" \
  -H 'Forwarded: host=evil.example;proto=http' -H 'X-Zitadel-Forwarded: host=evil.example;proto=http')
[ "$st" = 200 ] && [ "$(json 'o.issuer')" = "https://$AUTH" ] ||
  fail "with a forged Forwarded and X-Zitadel-Forwarded, the discovery document still answers 200 with issuer https://$AUTH (got $st)" caddy zitadel
ok "discovery document served on the auth domain, issuer https://$AUTH, also with forged Forwarded and X-Zitadel-Forwarded"

# The login policy's default redirect URI, where the login UI sends a user
# it holds no auth request for: bootstrap sets the panel's root in the
# instance's policy, which the organization follows, and keeps the policy's
# other fields.
st=$(api "$ZADMIN" GET "https://$AUTH/management/v1/orgs/me")
ORG_ID=$(json 'o.org.id') && [ "$st" = 200 ] && [ -n "$ORG_ID" ] || fail "the ID of Zitadel's organization readable (got $st)" zitadel
grep -qx 'login policy: updated' "$TMP/bootstrap.first" || fail "the first bootstrap reports 'login policy: updated'" bootstrap
st=$(api "$ZADMIN" GET "https://$AUTH/admin/v1/policies/login")
if [ "$st" != 200 ] || [ "$(json 'o.policy.allowUsernamePassword === true && o.policy.forceMfa !== true && (o.policy.secondFactors || []).length > 0')" != true ]; then
  fail "the instance's login policy still allows passwords, offers second factors and forces none (got $st)" zitadel
fi
redirect_is "https://$PANEL/" "after the first bootstrap"
# Zitadel creates the instance's login policy at its first start, which
# the first bootstrap follows within the same up -d; the policy as created
# is therefore compared through Zitadel's change events: the first
# bootstrap's update is the only one, and it changed defaultRedirectUri
# alone.
_got=$(login_changes 0) && [ "$_got" = defaultRedirectURI ] ||
  fail "after the first bootstrap, the login policy's only change event names defaultRedirectURI alone, every other field as Zitadel created it (got ${_got:-unreadable})" bootstrap zitadel
ok "first bootstrap: login policy updated, its default redirect URI https://$PANEL/ (instance, and the login settings of the organization's users), its only change event names that field alone"

# Registration: the pages that would offer a form, next to pages that do.
# The texts are the login's English ones, asked for with Accept-Language.
for check in "/ui/login/register:Registration is not allowed:0" "/ui/v2/login/register:Registration disabled:0" \
  "/ui/login/loginname::1" "/ui/v2/login/loginname::1"; do
  path=${check%%:*} rest=${check#*:}
  text=${rest%:*} forms=${rest##*:}
  st=$(api - GET "https://$AUTH$path" -H 'Accept-Language: en')
  [ "$st" = 200 ] || fail "$path answers 200 (got $st)" zitadel zitadel-login
  n=$(grep -o '<form' "$TMP/body" | wc -l | tr -d ' ')
  [ "$n" = "$forms" ] || fail "$path has $forms form(s) (got $n)" zitadel zitadel-login
  if [ -n "$text" ]; then grep -q "$text" "$TMP/body" || fail "$path says \"$text\"" zitadel zitadel-login; fi
done
ok "self-registration off: /ui/login/register and /ui/v2/login/register offer no form (the login pages do)"

st=$(api - GET "https://$PANEL/api/v1/config")
[ "$st" = 200 ] || fail "GET /api/v1/config answers 200 (got $st)" server caddy
cp "$TMP/body" "$TMP/config.json"
CLIENT_ID=$(json 'o.client_id') || fail "/api/v1/config has client_id" server
[ "$(json 'o.issuer')" = "https://$AUTH" ] || fail "/api/v1/config issuer is https://$AUTH" server

LOGIN_PAT=$(dc exec -T zitadel-login sh -c 'cat "$ZITADEL_SERVICE_USER_TOKEN_FILE"') || fail "login client PAT readable" zitadel-login
secret "$LOGIN_PAT"
login_admin "https://$PANEL/auth/callback" || { driver_secrets "$TMP/login.out"; show_file "$TMP/login.err"; fail "admin logs in (OIDC code flow, ADMIN_EMAIL + ADMIN_INITIAL_PASSWORD)" zitadel; }
driver_secrets "$TMP/login.out"
ADMIN_ACCESS_TOKEN=$(token_of "$TMP/login.out")
[ -n "$ADMIN_ACCESS_TOKEN" ] || fail "admin login driver printed a token"
ADMIN=$(bearer_rc admin "$ADMIN_ACCESS_TOKEN")
st=$(api "$ADMIN" GET "https://$PANEL/api/v1/me")
[ "$st" = 200 ] || fail "GET /api/v1/me with the admin token answers 200 (got $st)" server
[ "$(json 'o.is_admin')" = true ] || fail "GET /api/v1/me reports is_admin:true" server
ok "admin logged in through the OIDC code flow; /api/v1/me is_admin:true"

# --- The Android app's login -------------------------------------------------

APP_CLIENT_ID=$(json 'o.app_client_id' "$TMP/config.json") && [ -n "$APP_CLIENT_ID" ] || fail "/api/v1/config has app_client_id" server
PROJECT_ID=$(json 'o.project_id' "$TMP/bootstrap.json") || fail "bootstrap file has project_id"
native_login_checks "$PANEL" "$PANEL2"
login_admin "pl.rdest.screenstream:/auth/callback/$PANEL" "$APP_CLIENT_ID" ||
  { driver_secrets "$TMP/login.out"; show_file "$TMP/login.err"; fail "admin logs in through the Android app's client with its keyed redirect URI" zitadel; }
driver_secrets "$TMP/login.out"
v=$(token_of "$TMP/login.out")
[ -n "$v" ] || fail "Android app login driver printed a token"
st=$(api "$(bearer_rc app "$v")" GET "https://$PANEL/api/v1/me")
if [ "$st" != 200 ] || [ "$(json 'o.is_admin')" != true ]; then
  fail "GET /api/v1/me with the Android app client's token reports is_admin:true (got $st)" server
fi
ok "Android app's client: Zitadel holds exactly pl.rdest.screenstream[.dev]:/auth/callback/$PANEL, development mode off; both start a login, the code comes back on that URI and its token passes /api/v1/me; the bare :/auth, $PANEL2's key and extensions of the key are refused"

# An upgraded deployment: an earlier bootstrap registered the bare :/auth
# on the Android app's client; this bootstrap replaces it with the keyed
# URIs.
why=$(native_app_store pl.rdest.screenstream.dev:/auth pl.rdest.screenstream:/auth) ||
  fail "the Android app's client stored with the bare :/auth of an earlier release ($why)" zitadel
_got=$(native_app_config) && [ "$_got" = "$(native_app_want pl.rdest.screenstream.dev:/auth pl.rdest.screenstream:/auth)" ] ||
  fail "Zitadel holds the Android app's client with the bare :/auth (got $_got)" zitadel
dc run --rm --no-deps -T bootstrap > "$TMP/bootstrap.out" 2> "$TMP/bootstrap.err" || { show_bootstrap; fail "bootstrap over the bare :/auth exits 0"; }
if ! grep -qx 'app RdestStream Android: updated' "$TMP/bootstrap.out" || grep -q '^bootstrap: ' "$TMP/bootstrap.err"; then
  show_bootstrap
  fail "bootstrap over the bare :/auth reports the Android app updated, without a warning"
fi
native_login_checks "$PANEL" "$PANEL2"
ok "upgrade from the bare :/auth: bootstrap replaces it on the Android app's client with exactly $PANEL's keyed URIs, which start a login, and Zitadel then refuses the bare :/auth"

# A panel on an IPv6 address has no key: bootstrap replaces the keyed URIs
# with the one placeholder, outside /auth/callback/, and warns once; Zitadel
# then refuses the former key. A second run changes nothing, and a run with
# the stack's PANEL_DOMAIN restores the keys.
ipv6_warning="bootstrap: warning: app RdestStream Android: PANEL_DOMAIN is an IPv6 address, which the app's login redirect URI cannot carry; the app cannot log in to this server, and the application's only redirect URI is pl.rdest.screenstream:/auth/unused, on which the app accepts no login"
# ipv6_bootstrap RESULT: a bootstrap run with PANEL_DOMAIN=[2001:db8::1]
# reports the Android app, the web app and the login policy RESULT, writes
# the one warning, leaves the placeholder alone on the Android app's client
# and https://[2001:db8::1]/ as the default redirect URI.
ipv6_bootstrap() {
  dc run --rm --no-deps -T -e 'PANEL_DOMAIN=[2001:db8::1]' bootstrap > "$TMP/bootstrap.out" 2> "$TMP/bootstrap.err" ||
    { show_bootstrap; fail "bootstrap with PANEL_DOMAIN=[2001:db8::1] exits 0"; }
  if ! grep -qx "app RdestStream Android: $1" "$TMP/bootstrap.out" || ! grep -qx "app RdestStream Web: $1" "$TMP/bootstrap.out" ||
    ! grep -qx "login policy: $1" "$TMP/bootstrap.out"; then
    show_bootstrap
    fail "bootstrap with PANEL_DOMAIN=[2001:db8::1] reports the Android app, the web app and the login policy $1"
  fi
  if [ "$(grep -c '^bootstrap: ' "$TMP/bootstrap.err")" != 1 ] || ! grep -qxF "$ipv6_warning" "$TMP/bootstrap.err"; then
    show_bootstrap
    fail "bootstrap with PANEL_DOMAIN=[2001:db8::1] writes the one warning about the IPv6 address and the placeholder"
  fi
  _got=$(native_app_config) && [ "$_got" = "$(native_app_want pl.rdest.screenstream:/auth/unused)" ] ||
    fail "with PANEL_DOMAIN=[2001:db8::1] the Android app's client holds only pl.rdest.screenstream:/auth/unused (got $_got)" bootstrap zitadel
  redirect_is "https://[2001:db8::1]/" "with PANEL_DOMAIN=[2001:db8::1]"
}
ipv6_bootstrap updated
why=$(refused_redirect "pl.rdest.screenstream:/auth/callback/$PANEL") ||
  fail "with PANEL_DOMAIN=[2001:db8::1] Zitadel refuses the Android app's client with $PANEL's former key (got $why)" zitadel
ipv6_bootstrap unchanged
dc run --rm --no-deps -T bootstrap > "$TMP/bootstrap.out" 2> "$TMP/bootstrap.err" || { show_bootstrap; fail "bootstrap with PANEL_DOMAIN=$PANEL again exits 0"; }
if ! grep -qx 'app RdestStream Android: updated' "$TMP/bootstrap.out" || ! grep -qx 'app RdestStream Web: updated' "$TMP/bootstrap.out" ||
  ! grep -qx 'login policy: updated' "$TMP/bootstrap.out" || grep -q '^bootstrap: ' "$TMP/bootstrap.err"; then
  show_bootstrap
  fail "bootstrap with PANEL_DOMAIN=$PANEL again: both apps and the login policy updated, no warning"
fi
_got=$(native_app_config) && [ "$_got" = "$(native_app_keyed "$PANEL")" ] || fail "a run with PANEL_DOMAIN=$PANEL restores the Android app's keyed URIs (got $_got)" bootstrap zitadel
redirect_is "https://$PANEL/" "after a run with PANEL_DOMAIN=$PANEL again"
note "IPv6 panel: ${ipv6_warning#bootstrap: }"
ok "PANEL_DOMAIN=[2001:db8::1]: bootstrap replaces the Android app's keyed URIs with only pl.rdest.screenstream:/auth/unused and warns once, after which $PANEL's key is refused, and sets the default redirect URI https://[2001:db8::1]/; a second run changes nothing; a run with $PANEL restores the keys and https://$PANEL/"

# --- Stream, pairing, publishing ---------------------------------------------

st=$(api "$ADMIN" POST "https://$PANEL/api/v1/admin/streams" -H 'Content-Type: application/json' -d '{"name":"e2e"}')
[ "$st" = 201 ] || fail "POST /api/v1/admin/streams answers 201 (got $st)" server
v=$(json 'o.publish_password') || fail "stream answer has publish_password" server
secret "$v"
STREAM_ID=$(json 'o.id') || fail "stream answer has an id" server
[ "$(json 'o.rtmp_url === "" && o.srt_url === ""')" = true ] || fail "stream rtmp_url and srt_url are empty strings" server
ok "stream created ($STREAM_ID); rtmp_url and srt_url empty"

st=$(api "$ADMIN" POST "https://$PANEL/api/v1/admin/streams/$STREAM_ID/pins")
[ "$st" = 201 ] || fail "POST /api/v1/admin/streams/{id}/pins answers 201 (got $st)" server
PIN=$(json 'o.pin') || fail "PIN answer has a pin" server
ok "PIN created"

printf '{"pin":"%s","device_name":"e2e"}' "$PIN" > "$TMP/pair.json"
st=$(api - POST "https://$PANEL/api/v1/devices/pair" -H 'Content-Type: application/json' --data-binary "@$TMP/pair.json")
[ "$st" = 200 ] || fail "POST /api/v1/devices/pair answers 200 (got $st)" server
DEVICE_TOKEN=$(json 'o.device_token') || fail "pairing answer has device_token" server
secret "$DEVICE_TOKEN"
[ "$(json 'o.stream.id')" = "$STREAM_ID" ] || fail "pairing returns the stream" server
[ "$(json 'o.stream.rtmp_url === "" && o.stream.srt_url === ""')" = true ] || fail "paired stream rtmp_url and srt_url are empty strings" server
[ "$(json "o.stream.rtsps_url.startsWith('rtsps://') && o.stream.rtsps_url.includes('@$RTC:8322/')")" = true ] ||
  fail "paired stream rtsps_url is rtsps://…@$RTC:8322/…" server
RTSPS_URL=$(json 'o.stream.rtsps_url') || fail "pairing answer has stream.rtsps_url" server
ok "device paired; rtsps_url on $RTC:8322, rtmp_url and srt_url empty"

i=0
while :; do
  docker run --rm --add-host "$RTC:host-gateway" -v "$TMP/ca:/ca:ro" "$TOOLS" sh -c \
    'openssl s_client -connect "$0:8322" -servername "$0" -verify_hostname "$0" -CAfile /ca/root.crt -verify_return_error < /dev/null 2>&1' \
    "$RTC" > "$TMP/s_client.out" || true
  if grep -q 'Verify return code: 0 (ok)' "$TMP/s_client.out" && grep -q '^issuer=.*Caddy Local Authority' "$TMP/s_client.out"; then break; fi
  i=$((i + 1))
  [ "$i" -lt 45 ] || { show_file "$TMP/s_client.out"; fail "RTSPS on host port 8322 serves Caddy's certificate for $RTC (verified against Caddy's root)" certsync mediamtx; }
  sleep 2
done
ok "host port 8322 serves Caddy's certificate for $RTC ($(sed -n 's/^issuer=//p' "$TMP/s_client.out"), verify 0; $i earlier attempt(s) 2 s apart)"

# Playback credentials and the WHEP offer are ready before publishing starts,
# so the WHEP request falls well inside the 10 s.
st=$(api "$ADMIN" POST "https://$PANEL/api/v1/streams/$STREAM_ID/playback")
[ "$st" = 200 ] || fail "POST /api/v1/streams/{id}/playback answers 200 (got $st)" server
WHEP_URL=$(json 'o.whep_url') || fail "playback answer has whep_url" server
[ "$(json "o.whep_url.startsWith('https://$RTC/') && o.whep_url.endsWith('/whep')")" = true ] || fail "whep_url is https://$RTC/…/whep" server
playback_user=$(json 'o.username') || fail "playback answer has username" server
playback_password=$(json 'o.password') || fail "playback answer has password" server
secret "$playback_password"
printf 'user = "%s:%s"\n' "$playback_user" "$playback_password" > "$TMP/whep.curlrc"
printf '%s\r\n' 'v=0' 'o=- 1 1 IN IP4 127.0.0.1' 's=-' 't=0 0' 'a=group:BUNDLE 0' \
  'm=video 9 UDP/TLS/RTP/SAVPF 96 97' 'c=IN IP4 0.0.0.0' 'a=rtcp:9 IN IP4 0.0.0.0' \
  'a=ice-ufrag:e2eT' 'a=ice-pwd:e2eofferpasswordforwhep0' \
  'a=fingerprint:sha-256 4A:AD:B9:B1:3F:82:18:3B:54:02:12:DF:3E:5D:49:6B:19:E5:7C:AB:3D:24:3C:6E:2D:C2:8E:F9:D1:4C:1B:22' \
  'a=setup:actpass' 'a=mid:0' 'a=recvonly' 'a=rtcp-mux' \
  'a=rtpmap:96 H264/90000' 'a=fmtp:96 level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f' \
  'a=rtpmap:97 H264/90000' 'a=fmtp:97 level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=640c1f' \
  > "$TMP/offer.sdp"

export RTSPS_URL
dc run -d --no-deps --name "$PUBLISHER" -e RTSPS_URL --entrypoint sh server -c \
  'exec ffmpeg -hide_banner -nostats -loglevel warning -re -f lavfi -i testsrc2=size=640x360:rate=15 -t 10 -c:v libx264 -preset ultrafast -tune zerolatency -pix_fmt yuv420p -g 15 -f rtsp -rtsp_transport tcp "$RTSPS_URL"' \
  > "$TMP/publisher.run" 2>&1 || { show_file "$TMP/publisher.run"; fail "publisher starts"; }
unset RTSPS_URL
note "publishing 10 s of testsrc2 640x360 15 fps H.264 to the paired rtsps_url (ffmpeg from the server image)"

i=0
while :; do
  st=$(api "$ADMIN" GET "https://$PANEL/api/v1/streams")
  if [ "$st" = 200 ] && [ "$(json "o.streams.find((s) => s.id === '$STREAM_ID')?.online === true")" = true ]; then break; fi
  i=$((i + 1))
  [ "$i" -lt 8 ] || { docker logs "$PUBLISHER" > "$TMP/publisher.log" 2>&1; show_file "$TMP/publisher.log"; fail "stream shows online:true while publishing" mediamtx server; }
  sleep 1
done
ok "stream online"

whep=$(hcurl -K "$TMP/whep.curlrc" -H 'Content-Type: application/sdp' --data-binary "@$TMP/offer.sdp" \
  -o "$TMP/answer.sdp" -w '%{http_code} %{content_type}' "$WHEP_URL" 2> "$TMP/curl.err" || true)
[ "$whep" = "201 application/sdp" ] || { show_file "$TMP/curl.err"; show_file "$TMP/answer.sdp"; fail "WHEP POST answers 201 application/sdp (got $whep)" mediamtx caddy; }
if ! head -n 1 "$TMP/answer.sdp" | grep -q '^v=0' || ! grep -q '^m=video ' "$TMP/answer.sdp" ||
  ! grep -q '^a=rtpmap:[0-9]* H264/90000' "$TMP/answer.sdp"; then
  fail "WHEP answer is an SDP with an H264 video section" mediamtx
fi
ok "WHEP POST 201 with an SDP answer (H264 video)"

pub_exit=$(docker wait "$PUBLISHER")
docker logs "$PUBLISHER" > "$TMP/publisher.log" 2>&1
docker rm "$PUBLISHER" > /dev/null
[ "$pub_exit" = 0 ] || { show_file "$TMP/publisher.log"; fail "publisher (ffmpeg) exits 0 after 10 s (exit $pub_exit)" mediamtx; }
ok "publisher finished, ffmpeg exit 0"

# --- MediaMTX's servers, credentials at rest, restream ------------------------

# Another container on the compose network: MediaMTX's control API and
# playback server and the server's auth hook refuse it (the server itself
# reaches the API, or no stream would have shown online).
for url in http://mediamtx:9997/v3/paths/list "http://mediamtx:9996/list?path=x"; do
  st=$(docker run --rm --network "${PROJECT}_default" "$TOOLS" curl -q -sS --noproxy '*' --max-time 10 -o /dev/null -w '%{http_code}' \
    "$url" 2> "$TMP/curl.err" || true)
  [ "$st" = 401 ] || { show_file "$TMP/curl.err"; fail "GET $url from another container on the compose network answers 401 (got $st)" mediamtx; }
done
# A wrong credential reaches the hook, and MediaMTX logs its refusal (a
# request without one is answered 401 without a log line).
st=$(docker run --rm --network "${PROJECT}_default" "$TOOLS" curl -q -sS --noproxy '*' --max-time 10 -o /dev/null -w '%{http_code}' \
  -u server:wrong-password http://mediamtx:9997/v3/paths/list 2> "$TMP/curl.err" || true) # gitleaks:allow
[ "$st" = 401 ] || { show_file "$TMP/curl.err"; fail "MediaMTX's API answers 401 to a wrong server credential (got $st)" mediamtx; }
# A read the hook would allow for MediaMTX (the panel's playback token for
# the stream's path) is refused without MEDIAMTX_HOOK_SECRET, allowed with it.
p=${WHEP_URL#"https://$RTC/"}
p=${p%/whep}
printf '{"user":"%s","password":"%s","ip":"172.16.0.9","action":"read","path":"%s","protocol":"rtsp","id":"","query":""}' \
  "$playback_user" "$playback_password" "$p" > "$TMP/hook.json"
HOOK_USER=mediamtx:$(sed -n 's/^MEDIAMTX_HOOK_SECRET=//p' "$ENVF")
for auth in none secret; do
  st=$(HOOK_USER=$HOOK_USER AUTH=$auth docker run --rm -i --network "${PROJECT}_default" -e HOOK_USER -e AUTH "$TOOLS" sh -c \
    'if [ "$AUTH" = secret ]; then set -- -u "$HOOK_USER"; fi; curl -q -sS --noproxy "*" --max-time 10 -o /dev/null -w "%{http_code}" "$@" -H "Content-Type: application/json" --data-binary @- http://server:8080/api/v1/mediamtx/auth' \
    < "$TMP/hook.json" 2> "$TMP/curl.err" || true)
  want=401
  [ "$auth" = none ] || want=200
  [ "$st" = "$want" ] || { show_file "$TMP/curl.err"; fail "the auth hook answers $want to a valid playback read from another container with hook credentials: $auth (got $st)" server; }
done
# MediaMTX logged the hook's refusals above without the hook secret.
dc logs --no-color mediamtx > "$TMP/mediamtx.log" 2>&1
grep -q 'failed to authenticate: server replied with code 401' "$TMP/mediamtx.log" ||
  fail "MediaMTX logs the hook's refusal of the requests to its API" mediamtx
if grep -qF -- "${HOOK_USER#mediamtx:}" "$TMP/mediamtx.log"; then fail "MediaMTX's log does not contain MEDIAMTX_HOOK_SECRET"; fi
unset HOOK_USER
# HLS is off: nothing listens on 8888.
st=$(docker run --rm --network "${PROJECT}_default" "$TOOLS" curl -q -sS --noproxy '*' --max-time 10 -o /dev/null -w '%{http_code}' \
  http://mediamtx:8888/ 2> /dev/null || true)
[ "$st" = 000 ] || fail "MediaMTX serves no HLS: no answer on mediamtx:8888 (got $st)" mediamtx
ok "another container on the compose network gets 401 from MediaMTX's API (9997) and playback server (9996), and from the auth hook for a valid playback read without MEDIAMTX_HOOK_SECRET (200 with it); MediaMTX's log of the refusals lacks the secret; no HLS on 8888"

# appdb SQL: runs SQL in the application database, prints the result rows.
appdb() { dc exec -T postgres psql -U rdeststream -d rdeststream -v ON_ERROR_STOP=1 -Atq -c "$1"; }

DEVICE=$(bearer_rc device "$DEVICE_TOKEN")
st=$(api "$DEVICE" GET "https://$PANEL/api/v1/devices/me/config")
[ "$st" = 200 ] || fail "GET /api/v1/devices/me/config with the device token answers 200 (got $st)" server
PUBLISH_PASSWORD=$(json 'o.stream.publish_password') || fail "device config has stream.publish_password" server
secret "$PUBLISH_PASSWORD"
STREAM_PATH=$(json 'o.stream.path') || fail "device config has stream.path" server
echo "$STREAM_PATH" | grep -Eq '^s-[0-9a-f]{12}$' || fail "the new stream's path is s- and 12 hex digits (got $STREAM_PATH)" server
pp=$(appdb "SELECT publish_pass FROM streams WHERE id = '$STREAM_ID'") || fail "streams.publish_pass readable" postgres
case $pp in enc1:*) ;; *) fail "streams.publish_pass of the paired stream is stored encrypted (enc1:…)" server ;; esac
# A row as an earlier release left it: the same password in clear.
printf "UPDATE streams SET publish_pass = '%s' WHERE id = '%s';\n" "$PUBLISH_PASSWORD" "$STREAM_ID" |
  dc exec -T postgres psql -U rdeststream -d rdeststream -v ON_ERROR_STOP=1 -q > "$TMP/psql.out" 2>&1 ||
  { show_file "$TMP/psql.out"; fail "publish password written in clear" postgres; }
dc restart server > "$TMP/restart.log" 2>&1 || { show_file "$TMP/restart.log"; fail "docker compose restart server" server; }
pending=$(wait_healthy 60) || fail "server healthy again within 60 s after the restart (waiting: $pending)" server
dc logs --no-color server 2>&1 | grep -q 'msg="stored credentials encrypted" count=1' ||
  fail "the restarted server logs 'stored credentials encrypted' count=1" server
pp=$(appdb "SELECT publish_pass FROM streams WHERE id = '$STREAM_ID'") || fail "streams.publish_pass readable" postgres
case $pp in enc1:*) ;; *) fail "the restart encrypted the publish password written in clear" server ;; esac
st=$(api "$DEVICE" GET "https://$PANEL/api/v1/devices/me/config")
[ "$st" = 200 ] || fail "device config after the restart answers 200 (got $st)" server
[ "$(json "o.stream.publish_password === '$PUBLISH_PASSWORD'")" = true ] || fail "the conversion kept the publish password" server
RTSPS_URL=$(json 'o.stream.rtsps_url') || fail "device config has stream.rtsps_url" server
ok "publish password stored encrypted; one written in clear is encrypted by the next start, unchanged for the device; new path $STREAM_PATH"

st=$(api "$DEVICE" PUT "https://$PANEL/api/v1/devices/me/recording" -H 'Content-Type: application/json' -d '{"enabled":true}')
[ "$st" = 200 ] && [ "$(json 'o.record_enabled')" = true ] ||
  fail "PUT /api/v1/devices/me/recording enabled:true answers 200 with record_enabled true (got $st)" server

export RTSPS_URL
dc run -d --no-deps --name "$PUBLISHER" -e RTSPS_URL --entrypoint sh server -c \
  'exec ffmpeg -hide_banner -nostats -loglevel warning -re -f lavfi -i testsrc2=size=640x360:rate=15 -t 120 -c:v libx264 -preset ultrafast -tune zerolatency -pix_fmt yuv420p -g 15 -f rtsp -rtsp_transport tcp "$RTSPS_URL"' \
  > "$TMP/publisher.run" 2>&1 || { show_file "$TMP/publisher.run"; fail "publisher starts after the conversion"; }
unset RTSPS_URL
note "publishing testsrc2 with the converted password (stopped below, at most 120 s)"
i=0
while :; do
  st=$(api "$ADMIN" GET "https://$PANEL/api/v1/streams")
  if [ "$st" = 200 ] && [ "$(json "o.streams.find((s) => s.id === '$STREAM_ID')?.online === true")" = true ]; then break; fi
  i=$((i + 1))
  [ "$i" -lt 8 ] || { docker logs "$PUBLISHER" > "$TMP/publisher.log" 2>&1; show_file "$TMP/publisher.log"; fail "stream online with the converted password" mediamtx server; }
  sleep 1
done
ok "publishing works with the converted password"

# The server reads the stream for thumbnails with a token it mints per run.
i=0
while :; do
  thumb=$(hcurl -K "$ADMIN" -o "$TMP/thumb.jpg" -w '%{http_code} %{content_type}' "https://$PANEL/api/v1/streams/$STREAM_ID/thumbnail" 2> "$TMP/curl.err" || true)
  [ "$thumb" = "200 image/jpeg" ] && break
  i=$((i + 1))
  # 12 tries: a failed capture is answered from memory for 5 s.
  [ "$i" -lt 12 ] || { show_file "$TMP/curl.err"; fail "GET /api/v1/streams/{id}/thumbnail answers 200 image/jpeg (got $thumb)" server mediamtx; }
  sleep 1
done
[ "$(od -An -N2 -tx1 "$TMP/thumb.jpg" | tr -d ' \n')" = ffd8 ] || fail "the thumbnail is a JPEG" server
ok "thumbnail 200 image/jpeg"

st=$(api "$ADMIN" PUT "https://$PANEL/api/v1/admin/streams/$STREAM_ID/restream" -H 'Content-Type: application/json' -d '{"enabled":true}')
[ "$st" = 200 ] || fail "PUT /api/v1/admin/streams/{id}/restream enabled:true answers 200 (got $st)" server
OLD_KEY=$(json 'o.key') || fail "restream answer has key" server
secret "$OLD_KEY"
READ_URL=$(json 'o.rtsps_url') || fail "restream answer has rtsps_url" server
printf '{"key":"%s"}' "$OLD_KEY" > "$TMP/key.json"
st=$(api - POST "https://$PANEL/api/v1/public/restream/$STREAM_PATH/playback" -H 'Content-Type: application/json' --data-binary "@$TMP/key.json")
[ "$st" = 200 ] || fail "POST /api/v1/public/restream/{path}/playback with the key answers 200 (got $st)" server
[ "$(json 'o.username')" = embed ] || fail "the embed playback answer has username embed" server
v=$(json 'o.password') || fail "embed playback answer has password" server
secret "$v"
printf 'user = "embed:%s"\n' "$v" > "$TMP/embed.curlrc"
whep=$(hcurl -K "$TMP/embed.curlrc" -H 'Content-Type: application/sdp' --data-binary "@$TMP/offer.sdp" \
  -o "$TMP/answer.sdp" -w '%{http_code}' "https://$RTC/$STREAM_PATH/whep" 2> "$TMP/curl.err" || true)
[ "$whep" = 201 ] || { show_file "$TMP/curl.err"; fail "WHEP with the embed credentials answers 201 (got $whep)" mediamtx server; }
export READ_URL
dc run -d --no-deps --name "$READER" -e READ_URL --entrypoint sh server -c \
  'exec ffmpeg -hide_banner -nostats -loglevel warning -rtsp_transport tcp -i "$READ_URL" -f null -' \
  > "$TMP/reader.run" 2>&1 || { show_file "$TMP/reader.run"; fail "restream reader starts"; }
unset READ_URL
sleep 4
[ "$(docker inspect -f '{{.State.Running}}' "$READER")" = true ] ||
  { docker logs "$READER" > "$TMP/reader.log" 2>&1; show_file "$TMP/reader.log"; fail "the restream reader (RTSPS, user restream) is reading" mediamtx server; }
st=$(api "$ADMIN" POST "https://$PANEL/api/v1/admin/streams/$STREAM_ID/restream/rotate")
[ "$st" = 200 ] || fail "POST /api/v1/admin/streams/{id}/restream/rotate answers 200 (got $st)" server
v=$(json 'o.key') || fail "rotate answer has key" server
secret "$v"
i=0
while [ "$(docker inspect -f '{{.State.Running}}' "$READER")" = true ]; do
  i=$((i + 1))
  [ "$i" -lt 20 ] || fail "the reader with the old key is disconnected within 10 s of the rotation" server mediamtx
  sleep 0.5
done
docker rm "$READER" > /dev/null
st=$(api - POST "https://$PANEL/api/v1/public/restream/$STREAM_PATH/playback" -H 'Content-Type: application/json' --data-binary "@$TMP/key.json")
[ "$st" = 404 ] || fail "the old key answers 404 after the rotation (got $st)" server
# The kicks go on for 15 s after the rotation; the publisher outlives them.
sleep 16
[ "$(docker inspect -f '{{.State.Running}}' "$PUBLISHER")" = true ] ||
  { docker logs "$PUBLISHER" > "$TMP/publisher.log" 2>&1; show_file "$TMP/publisher.log"; fail "the publisher is still publishing 16 s after the rotation" mediamtx server; }
st=$(api "$ADMIN" GET "https://$PANEL/api/v1/streams")
[ "$st" = 200 ] && [ "$(json "o.streams.find((s) => s.id === '$STREAM_ID')?.online === true")" = true ] ||
  fail "the stream is still online 16 s after the rotation" mediamtx server
docker rm -f "$PUBLISHER" > /dev/null
ok "restream: embed credentials play (WHEP 201, user embed); rotating the key disconnected the RTSPS reader within $(((i + 2) / 2)) s, refused the old key, left the publisher online"

# That publication was recorded. The list asks MediaMTX's playback server
# with the server's credential; the media is built from the recordings
# volume.
i=0
while :; do
  st=$(api "$ADMIN" GET "https://$PANEL/api/v1/streams/$STREAM_ID/recordings")
  if [ "$st" = 200 ] && [ "$(json "o.recordings.some((r) => r.source === 'server' && r.duration_seconds >= 10)")" = true ]; then break; fi
  i=$((i + 1))
  [ "$i" -lt 10 ] || { show_file "$TMP/body"; fail "GET /api/v1/streams/{id}/recordings lists a server recording of at least 10 s (got $st)" server mediamtx; }
  sleep 1
done
rec_start=$(json "o.recordings.find((r) => r.source === 'server').start") || fail "the recording has a start" server
rec_dur=$(json "o.recordings.find((r) => r.source === 'server').duration_seconds") || fail "the recording has a duration" server
st=$(api "$ADMIN" POST "https://$PANEL/api/v1/streams/$STREAM_ID/playback")
[ "$st" = 200 ] || fail "POST /api/v1/streams/{id}/playback answers 200 (got $st)" server
v=$(json 'o.password') || fail "playback answer has password" server
secret "$v"
got=$(hcurl -G -o "$TMP/rec.mp4" -w '%{http_code} %{content_type}' --data-urlencode "start=$rec_start" \
  --data-urlencode "duration=$rec_dur" -d whole=1 --data-urlencode "token=$v" \
  "https://$PANEL/api/v1/streams/$STREAM_ID/recordings/media" 2> "$TMP/curl.err" || true)
[ "$got" = "200 video/mp4" ] || { show_file "$TMP/curl.err"; fail "GET /api/v1/streams/{id}/recordings/media whole=1 answers 200 video/mp4 (got $got)" server; }
frames=$(docker run --rm -i --entrypoint sh "$IMAGE" -c \
  'cat > /tmp/rec.mp4 && exec ffprobe -v error -count_frames -select_streams v:0 -show_entries stream=nb_read_frames -of csv=p=0 /tmp/rec.mp4' \
  < "$TMP/rec.mp4" 2> "$TMP/ffprobe.err" || true)
case $frames in '' | *[!0-9]*) frames=0 ;; esac
[ "$frames" -ge 150 ] || { show_file "$TMP/ffprobe.err"; fail "the recording's MP4 decodes to at least 150 video frames (got $frames)" server; }
ok "recording: listed through MediaMTX's playback server ($rec_dur s), its MP4 decodes ($frames video frames)"

# --- Accounts without SMTP ---------------------------------------------------

[ "$(json 'o.email_enabled' "$TMP/config.json")" = false ] || fail "GET /api/v1/config has email_enabled:false" server
ok "/api/v1/config email_enabled:false"

st=$(api "$ADMIN" POST "https://$PANEL/api/v1/admin/users" -H 'Content-Type: application/json' -d '{"email":"invitee@example.com","mode":"invite"}')
if [ "$st" != 503 ] || [ "$(json 'o.error')" != email_unavailable ]; then
  fail "invite-mode user creation answers 503 email_unavailable (got $st)" server
fi
ok "invite mode without SMTP: 503 email_unavailable"

USER_PASSWORD=$(pw Init)
USER_NEW_PASSWORD=$(pw Changed)
secret "$USER_PASSWORD"
secret "$USER_NEW_PASSWORD"
printf '{"email":"%s","display_name":"E2E User","mode":"password","password":"%s"}' "$USER_EMAIL" "$USER_PASSWORD" > "$TMP/user.json"
st=$(api "$ADMIN" POST "https://$PANEL/api/v1/admin/users" -H 'Content-Type: application/json' --data-binary "@$TMP/user.json")
[ "$st" = 201 ] || fail "password-mode user creation answers 201 (got $st)" server
USER_SUB=$(json 'o.sub') || fail "user creation answer has sub" server
ok "password-mode user created ($USER_SUB)"

# shellcheck disable=SC2046 # caddy_net prints two words
set -- $(caddy_net)
E2E_PASSWORD=$USER_PASSWORD E2E_NEW_PASSWORD=$USER_NEW_PASSWORD docker run --rm \
  --network "$1" --add-host "$AUTH:$2" -v "$TMP/ca:/ca:ro" -e NODE_EXTRA_CA_CERTS=/ca/root.crt \
  -e E2E_ISSUER="https://$AUTH" -e E2E_CLIENT_ID="$CLIENT_ID" -e E2E_REDIRECT_URI="https://$PANEL/auth/callback" \
  -e E2E_LOGIN_NAME="$USER_EMAIL" -e E2E_PASSWORD -e E2E_NEW_PASSWORD \
  "$TOOLS" node login-hosted.mjs > "$TMP/hosted.out" 2> "$TMP/hosted.err" ||
  { driver_secrets "$TMP/hosted.out"; show_file "$TMP/hosted.err"; fail "the new user completes a first login through the hosted login without e-mail" zitadel-login zitadel; }
driver_secrets "$TMP/hosted.out"
USER_TOKEN=$(token_of "$TMP/hosted.out")
[ -n "$USER_TOKEN" ] || fail "hosted login driver printed a token"
USER_RC=$(bearer_rc user "$USER_TOKEN")
st=$(api "$USER_RC" GET "https://$PANEL/api/v1/me")
[ "$st" = 200 ] || fail "GET /api/v1/me with the new user's token answers 200 (got $st)" server
if [ "$(json 'o.sub')" != "$USER_SUB" ] || [ "$(json 'o.is_admin')" != false ]; then
  fail "GET /api/v1/me reports the new user, not admin" server
fi
ok "new user's first login through the hosted login, no e-mail step; /api/v1/me 200 as that user"
note "$(redact < "$TMP/hosted.err")"

# An organization invite link without SMTP: created, opened, registered
# through, and the new lead's first login has no e-mail step.
st=$(api "$ADMIN" POST "https://$PANEL/api/v1/admin/invites" -H 'Content-Type: application/json' -d '{"note":"E2E"}')
[ "$st" = 201 ] || fail "POST /api/v1/admin/invites answers 201 without SMTP (got $st)" server
ORG_INVITE=$(json 'o.token') && [ "${#ORG_INVITE}" = 43 ] || fail "invite answer has a 43-character token" server
secret "$ORG_INVITE"
st=$(api - GET "https://$PANEL/api/v1/public/invites/$ORG_INVITE")
[ "$st" = 200 ] || fail "GET /api/v1/public/invites/{token} answers 200 without SMTP (got $st)" server
LEAD_PASSWORD=$(pw Lead)
secret "$LEAD_PASSWORD"
printf '{"email":"%s","display_name":"E2E Lead","password":"%s","team_name":"E2E Team","team_color":"#3b82f6"}' "$LEAD_EMAIL" "$LEAD_PASSWORD" > "$TMP/lead.json"
st=$(api - POST "https://$PANEL/api/v1/public/invites/$ORG_INVITE/register" -H 'Content-Type: application/json' --data-binary "@$TMP/lead.json")
[ "$st" = 201 ] || { show_file "$TMP/body"; fail "POST /api/v1/public/invites/{token}/register answers 201 without SMTP (got $st)" server zitadel; }
LEAD_TEAM=$(json 'o.team_id') && [ -n "$LEAD_TEAM" ] || fail "registration answer has the team id" server
# shellcheck disable=SC2046 # caddy_net prints two words
set -- $(caddy_net)
E2E_PASSWORD=$LEAD_PASSWORD E2E_NEW_PASSWORD=$(pw Unused) docker run --rm \
  --network "$1" --add-host "$AUTH:$2" -v "$TMP/ca:/ca:ro" -e NODE_EXTRA_CA_CERTS=/ca/root.crt \
  -e E2E_ISSUER="https://$AUTH" -e E2E_CLIENT_ID="$CLIENT_ID" -e E2E_REDIRECT_URI="https://$PANEL/auth/callback" \
  -e E2E_LOGIN_NAME="$LEAD_EMAIL" -e E2E_PASSWORD -e E2E_NEW_PASSWORD \
  "$TOOLS" node login-hosted.mjs > "$TMP/hosted-lead.out" 2> "$TMP/hosted-lead.err" ||
  { driver_secrets "$TMP/hosted-lead.out"; show_file "$TMP/hosted-lead.err"; fail "the invited lead completes a first login through the hosted login without e-mail" zitadel-login zitadel; }
driver_secrets "$TMP/hosted-lead.out"
LEAD_TOKEN=$(token_of "$TMP/hosted-lead.out")
[ -n "$LEAD_TOKEN" ] || fail "hosted login driver printed the lead's token"
st=$(api "$(bearer_rc lead "$LEAD_TOKEN")" GET "https://$PANEL/api/v1/me")
[ "$st" = 200 ] || fail "GET /api/v1/me with the lead's token answers 200 (got $st)" server
[ "$(json "o.teams.length === 1 && o.teams[0].id === '$LEAD_TEAM' && o.teams[0].role === 'lead'")" = true ] ||
  fail "GET /api/v1/me reports the lead of the team created at registration" server
ok "organization invite link without SMTP: created, opened, registered through; the lead's first login has no e-mail step"
note "$(redact < "$TMP/hosted-lead.err")"

# --- Second start --------------------------------------------------------------

project_ids "$TMP/ids.before" || fail "docker compose ps lists the project's containers before the second up -d"
long_running "$TMP/running.before" || fail "long-running containers inspectable before the second up -d"
sha_before=$(bootstrap_sha)
[ "${#sha_before}" = 64 ] || fail "sha256 of the bootstrap file readable in the server container" server
dc up -d > "$TMP/up.log" 2>&1 || { show_file "$TMP/up.log"; fail "second docker compose up -d" bootstrap; }
project_ids "$TMP/ids.after" || fail "docker compose ps lists the project's containers after the second up -d"
long_running "$TMP/running.after" || fail "long-running containers inspectable after the second up -d"
cmp -s "$TMP/ids.before" "$TMP/ids.after" || { show_file "$TMP/up.log"; fail "second up -d recreates no container"; }
cmp -s "$TMP/running.before" "$TMP/running.after" || { show_file "$TMP/up.log"; fail "second up -d restarts no long-running container"; }
code=$(bootstrap_run) || fail "bootstrap container and its log readable" bootstrap
[ "$code" = 0 ] || { show_bootstrap; fail "second bootstrap exits 0 (exit $code)"; }
bootstrap_lines 'unchanged|skipped' || fail "second bootstrap: every line unchanged or skipped, nothing on stderr"
grep -qx 'login policy: unchanged' "$TMP/bootstrap.out" || { show_bootstrap; fail "second bootstrap reports 'login policy: unchanged'"; }
redirect_is "https://$PANEL/" "after the second up -d"
sed 's/: [a-z]*$//' "$TMP/bootstrap.first" > "$TMP/steps.first"
sed 's/: [a-z]*$//' "$TMP/bootstrap.out" > "$TMP/steps.second"
cmp -s "$TMP/steps.first" "$TMP/steps.second" || fail "second bootstrap prints the same steps as the first" bootstrap
[ "$(bootstrap_sha)" = "$sha_before" ] || fail "bootstrap file byte-identical after the second run" bootstrap
ok "second up -d: no container recreated or restarted (except the one-shots), bootstrap exit 0 with $(wc -l < "$TMP/bootstrap.out" | tr -d ' ') lines all unchanged/skipped and stderr empty (login policy unchanged, default redirect URI https://$PANEL/), bootstrap file sha256 identical"

# --- Login protection ----------------------------------------------------------

# Bootstrap's lockout policy: nine wrong passwords leave an account active,
# the tenth locks it, and then the right password is refused too. An
# administrator unlocks a user in the panel;
# the first admin is unlocked by the bootstrap command docs/self-hosting.md
# gives, after a normal up -d reported it locked without failing.
LOGINRC=$(bearer_rc loginclient "$LOGIN_PAT")

# session LOGIN-NAME PASSWORD: status of a session API password check, as
# the login UI makes it.
session() {
  printf '{"checks":{"user":{"loginName":"%s"},"password":{"password":"%s"}}}' "$1" "$2" > "$TMP/session.json"
  api "$LOGINRC" POST "https://$AUTH/v2/sessions" -H 'Content-Type: application/json' --data-binary "@$TMP/session.json"
}

# user_state USER-ID: prints Zitadel's state of the user.
user_state() {
  [ "$(api "$ZADMIN" GET "https://$AUTH/v2/users/$1")" = 200 ] && json 'o.user.state'
}

# lock_out LOGIN-NAME USER-ID PASSWORD: the counts above; fails naming the
# attempt that went otherwise.
lock_out() {
  _i=0
  while [ "$_i" -lt 10 ]; do
    _i=$((_i + 1))
    _st=$(session "$1" "wrong-password-$_i")
    [ "$_st" = 400 ] || { echo "  wrong password $_i answered $_st, want 400" >&2; return 1; }
    _want=USER_STATE_ACTIVE
    [ "$_i" -lt 10 ] || _want=USER_STATE_LOCKED
    _state=$(user_state "$2")
    [ "$_state" = "$_want" ] || { echo "  after $_i wrong passwords the state is $_state, want $_want" >&2; return 1; }
  done
  _st=$(session "$1" "$3")
  if [ "$_st" != 400 ] || ! grep -q 'SESSION-Gj4ko' "$TMP/body"; then
    echo "  the right password on the locked account answered $_st, want 400 Errors.User.NotActive (SESSION-Gj4ko)" >&2
    return 1
  fi
}

# wrong_n LOGIN-NAME USER-ID N: N wrong passwords; fails unless the user is
# still active after them.
wrong_n() {
  _i=0
  while [ "$_i" -lt "$3" ]; do
    _i=$((_i + 1))
    _st=$(session "$1" "wrong-again-$_i")
    [ "$_st" = 400 ] || { echo "  wrong password $_i answered $_st, want 400" >&2; return 1; }
  done
  _state=$(user_state "$2")
  [ "$_state" = USER_STATE_ACTIVE ] || { echo "  after $3 more wrong passwords the state is $_state, want USER_STATE_ACTIVE" >&2; return 1; }
}

# panel_locked: the panel's "locked" of the user after a directory sync.
panel_locked() {
  [ "$(api "$ADMIN" POST "https://$PANEL/api/v1/admin/users/sync")" = 200 ] || return 1
  [ "$(api "$ADMIN" GET "https://$PANEL/api/v1/admin/users?q=$USER_EMAIL")" = 200 ] || return 1
  json "(() => { const u = o.users.find((x) => x.sub === '$USER_SUB'); return u ? u.state + ' ' + u.locked : 'missing'; })()"
}

lock_out "$USER_EMAIL" "$USER_SUB" "$USER_NEW_PASSWORD" || fail "the user is locked by the tenth wrong password, and the right one is then refused" zitadel
# Zitadel's user listing can lag behind the user itself.
i=0
while :; do
  v=$(panel_locked) || fail "directory sync and user list answer 200" server zitadel
  [ "$v" = "active true" ] && break
  i=$((i + 1))
  [ "$i" -lt 10 ] || fail "within 10 s a directory sync makes the panel list the locked user as active and locked (got $v)" server
  sleep 1
done
st=$(api "$ADMIN" POST "https://$PANEL/api/v1/admin/users/$USER_SUB/unlock")
[ "$st" = 204 ] || fail "an administrator unlocks the user in the panel: POST /api/v1/admin/users/{sub}/unlock answers 204 (got $st)" server zitadel
[ "$(user_state "$USER_SUB")" = USER_STATE_ACTIVE ] || fail "the panel's unlock leaves the user active in Zitadel" zitadel
v=$(panel_locked) || fail "directory sync and user list answer 200 after the unlock" server zitadel
[ "$v" = "active false" ] || fail "after the unlock the panel lists the user as not locked (got $v)" server
st=$(api "$ADMIN" POST "https://$PANEL/api/v1/admin/users/$USER_SUB/unlock")
[ "$st" = 204 ] || fail "unlocking a user that is not locked answers 204 (got $st)" server zitadel
# The count is of consecutive wrong passwords: the unlock reset it (nine
# more leave the user active), and so does the right password.
wrong_n "$USER_EMAIL" "$USER_SUB" 9 || fail "the unlock resets the count of wrong passwords" zitadel
st=$(session "$USER_EMAIL" "$USER_NEW_PASSWORD")
[ "$st" = 201 ] || fail "the unlocked user's password is accepted (got $st)" zitadel
wrong_n "$USER_EMAIL" "$USER_SUB" 9 || fail "the right password resets the count of wrong passwords" zitadel
st=$(session "$USER_EMAIL" "$USER_NEW_PASSWORD")
[ "$st" = 201 ] || fail "the user's password is accepted after nine more wrong ones (got $st)" zitadel
dc logs --no-color caddy 2>&1 | grep -F '/v2/sessions' | grep -q '"client_ip"' ||
  fail "Caddy's access log records the session requests on $AUTH with client_ip" caddy
ok "lockout: 9 wrong passwords leave the user active, the 10th locks it, the right one is then refused; the panel lists it locked and unlocks it (204, again 204), it has 9 more tries, signs in, has 9 more again; Caddy logged the attempts with client_ip"

printf '{"queries":[{"loginNameQuery":{"loginName":"%s","method":"TEXT_QUERY_METHOD_EQUALS"}}]}' "$ADMIN_EMAIL" > "$TMP/q.json"
st=$(api "$ZADMIN" POST "https://$AUTH/v2/users" -H 'Content-Type: application/json' --data-binary "@$TMP/q.json")
ADMIN_ID=$(json 'o.result.length === 1 ? o.result[0].userId : ""') && [ -n "$ADMIN_ID" ] || fail "the first admin's ID (got $st)" zitadel
lock_out "$ADMIN_EMAIL" "$ADMIN_ID" "$ADMIN_PASSWORD" || fail "the first admin is locked by the tenth wrong password" zitadel
dc up -d > "$TMP/up.log" 2>&1 || { show_file "$TMP/up.log"; fail "up -d with the first admin locked" bootstrap; }
code=$(bootstrap_run) || fail "bootstrap container and its log readable" bootstrap
[ "$code" = 0 ] || { show_bootstrap; fail "bootstrap exits 0 with the first admin locked (exit $code)"; }
grep -qx 'admin unlock: unchanged' "$TMP/bootstrap.out" || { show_bootstrap; fail "bootstrap reports 'admin unlock: unchanged'"; }
if [ "$(wc -l < "$TMP/bootstrap.err" | tr -d ' ')" != 1 ] || ! grep -q '^bootstrap: warning: admin unlock: .*docker compose run --rm -e BOOTSTRAP_UNLOCK_ADMIN=true bootstrap$' "$TMP/bootstrap.err"; then
  show_bootstrap
  fail "bootstrap warns once, naming the unlock command"
fi
[ "$(api - GET "https://$PANEL/api/v1/healthz")" = 200 ] || fail "the panel answers with the first admin locked" server caddy
dc run --rm -T -e BOOTSTRAP_UNLOCK_ADMIN=true bootstrap > "$TMP/unlock.out" 2> "$TMP/unlock.err" ||
  { show_file "$TMP/unlock.out"; show_file "$TMP/unlock.err"; fail "docker compose run --rm -e BOOTSTRAP_UNLOCK_ADMIN=true bootstrap exits 0" bootstrap; }
grep -qx 'admin unlock: updated' "$TMP/unlock.out" || { show_file "$TMP/unlock.out"; fail "the unlock run reports 'admin unlock: updated'"; }
[ "$(user_state "$ADMIN_ID")" = USER_STATE_ACTIVE ] || fail "the first admin is active after the unlock run" zitadel
login_admin "https://$PANEL/auth/callback" || { driver_secrets "$TMP/login.out"; show_file "$TMP/login.err"; fail "the unlocked first admin logs in" zitadel; }
driver_secrets "$TMP/login.out"
ok "first admin locked: up -d still starts everything, bootstrap warns with the unlock command; the command unlocks it and it logs in"

# ZITADEL_FORCE_MFA=true: bootstrap forces a second factor in the instance's
# login policy and keeps its other fields, a second run changes nothing, and
# the hosted login then stops the user at a page that sets one up. The login
# UI caches the login policy (15 minutes by default), so it is restarted
# after each change. Then the policy is put back through Zitadel's API:
# bootstrap never turns it off.
# hosted_user: the user's hosted login, output in $TMP/hosted.out and .err.
hosted_user() {
  # shellcheck disable=SC2046 # caddy_net prints two words
  set -- $(caddy_net)
  E2E_PASSWORD=$USER_NEW_PASSWORD E2E_NEW_PASSWORD=$(pw Unused) docker run --rm \
    --network "$1" --add-host "$AUTH:$2" -v "$TMP/ca:/ca:ro" -e NODE_EXTRA_CA_CERTS=/ca/root.crt \
    -e E2E_ISSUER="https://$AUTH" -e E2E_CLIENT_ID="$CLIENT_ID" -e E2E_REDIRECT_URI="https://$PANEL/auth/callback" \
    -e E2E_LOGIN_NAME="$USER_EMAIL" -e E2E_PASSWORD -e E2E_NEW_PASSWORD \
    "$TOOLS" node login-hosted.mjs > "$TMP/hosted.out" 2> "$TMP/hosted.err"
  _st=$?
  driver_secrets "$TMP/hosted.out"
  return "$_st"
}
restart_login() {
  dc restart zitadel-login > "$TMP/restart.log" 2>&1 || { show_file "$TMP/restart.log"; fail "zitadel-login restarts" zitadel-login; }
  _pending=$(wait_healthy 90) || fail "zitadel-login healthy after its restart (waiting: $_pending)" zitadel-login
}
dc run --rm -T -e ZITADEL_FORCE_MFA=true bootstrap > "$TMP/mfa.out" 2> "$TMP/mfa.err" ||
  { show_file "$TMP/mfa.out"; show_file "$TMP/mfa.err"; fail "bootstrap with ZITADEL_FORCE_MFA=true exits 0" bootstrap; }
grep -qx 'login policy: updated' "$TMP/mfa.out" || { show_file "$TMP/mfa.out"; fail "bootstrap with ZITADEL_FORCE_MFA=true reports 'login policy: updated'"; }
dc run --rm -T -e ZITADEL_FORCE_MFA=true bootstrap > "$TMP/mfa.out" 2> "$TMP/mfa.err" ||
  { show_file "$TMP/mfa.out"; show_file "$TMP/mfa.err"; fail "second bootstrap with ZITADEL_FORCE_MFA=true exits 0" bootstrap; }
grep -qx 'login policy: unchanged' "$TMP/mfa.out" || { show_file "$TMP/mfa.out"; fail "second bootstrap with ZITADEL_FORCE_MFA=true reports 'login policy: unchanged'"; }
st=$(api "$ZADMIN" GET "https://$AUTH/admin/v1/policies/login")
if [ "$st" != 200 ] || [ "$(json "o.policy.forceMfa === true && o.policy.allowUsernamePassword === true && (o.policy.secondFactors || []).length > 0 && o.policy.defaultRedirectUri === 'https://$PANEL/'")" != true ]; then
  fail "Zitadel's login policy forces MFA, offers a second factor, still allows passwords and keeps the default redirect URI https://$PANEL/ (got $st)" zitadel
fi
update_body "$TMP/body" '{ forceMfa: false }' > "$TMP/policy.json" || fail "login policy readable" zitadel
restart_login
if hosted_user; then fail "with MFA forced, the hosted login does not complete without a second factor"; fi
mfa_page=$(sed -n 's/.*no step for page \(\/[a-z0-9/_-]*\).*/\1/p' "$TMP/hosted.err" | head -n 1)
case $mfa_page in
  /mfa*|/otp*|/u2f*|/passkey*) ;;
  *) show_file "$TMP/hosted.err"; fail "with MFA forced, the hosted login stops at a page that sets up a second factor (stopped at '${mfa_page:-?}')" zitadel-login ;;
esac
st=$(api "$ZADMIN" PUT "https://$AUTH/admin/v1/policies/login" -H 'Content-Type: application/json' --data-binary "@$TMP/policy.json")
[ "$st" = 200 ] || fail "the login policy is put back (got $st)" zitadel
# The same login completes once forceMfa is off again: the stop was the policy.
restart_login
hosted_user || { show_file "$TMP/hosted.err"; fail "with forceMfa off again, the same hosted login completes" zitadel-login; }
ok "ZITADEL_FORCE_MFA=true: bootstrap forced MFA (updated, then unchanged), passwords and the default redirect URI kept; the hosted login stopped the user at $mfa_page after the password, and completed once forceMfa was off again"

# The whole login policy: bootstrap's update sends the policy back as read,
# so the fields it does not manage keep what an operator set. Through
# Zitadel's API, as the console would, the operator turns on each such
# field that Zitadel creates as false, turns two that are on off, and
# changes the lifetimes and the default redirect URI (the first
# bootstrap's check covers the fields as created). Bootstrap then runs
# without and with ZITADEL_FORCE_MFA, then without it again over the
# operator's forceMfa: true: after each run the whole policy equals the
# operator's except the one field bootstrap sets, and the run's one change
# event names that field alone. Then the policy is put back and the login
# UI restarted.
OPERATOR_POLICY="{ allowRegister: true, allowExternalIdp: false, forceMfaLocalOnly: true, hidePasswordReset: true,
  ignoreUnknownUsernames: true, allowDomainDiscovery: false, disableLoginWithEmail: true, disableLoginWithPhone: true,
  passwordCheckLifetime: '432000s', externalLoginCheckLifetime: '432000s',
  mfaInitSkipLifetime: '0s', secondFactorCheckLifetime: '32400s', multiFactorCheckLifetime: '21600s',
  defaultRedirectUri: 'https://portal.example.test/start' }"
# whole_policy WHEN RESULT CHANGES FIELD [ENV]: a bootstrap run (with the
# environment variable ENV) reports the login policy RESULT; its change
# event names FIELD alone, and the whole policy is the operator's
# ($TMP/policy.changed.json) with CHANGES.
whole_policy() {
  _n=$(login_change_count) || fail "$1: the login policy's change events readable" zitadel
  if [ -n "${5:-}" ]; then
    dc run --rm --no-deps -T -e "$5" bootstrap > "$TMP/bootstrap.out" 2> "$TMP/bootstrap.err" || { show_bootstrap; fail "$1: bootstrap exits 0"; }
  else
    dc run --rm --no-deps -T bootstrap > "$TMP/bootstrap.out" 2> "$TMP/bootstrap.err" || { show_bootstrap; fail "$1: bootstrap exits 0"; }
  fi
  grep -qx "login policy: $2" "$TMP/bootstrap.out" || { show_bootstrap; fail "$1: bootstrap reports 'login policy: $2'"; }
  settled policy_equals "$TMP/policy.changed.json" "$3" ||
    fail "$1: the whole login policy is the operator's with $3
  got:  $_got
  want: $_want" bootstrap zitadel
  _got=$(login_changes "$_n") && [ "$_got" = "$4" ] ||
    fail "$1: the run's change event of the login policy names $4 alone (got ${_got:-unreadable})" bootstrap zitadel
}
st=$(api "$ZADMIN" GET "https://$AUTH/admin/v1/policies/login")
[ "$st" = 200 ] || fail "login policy readable (got $st)" zitadel
cp "$TMP/body" "$TMP/policy.orig.json"
update_body "$TMP/policy.orig.json" "$OPERATOR_POLICY" > "$TMP/policy.operator.json" || fail "login policy readable" zitadel
st=$(api "$ZADMIN" PUT "https://$AUTH/admin/v1/policies/login" -H 'Content-Type: application/json' --data-binary "@$TMP/policy.operator.json")
[ "$st" = 200 ] || { show_file "$TMP/body"; fail "Zitadel takes the operator's login policy (got $st)" zitadel; }
settled update_held "$TMP/policy.operator.json" ||
  fail "Zitadel holds the operator's login policy as sent
  got:  $_got
  want: $_want" zitadel
cp "$TMP/body" "$TMP/policy.changed.json"
whole_policy "bootstrap over the operator's login policy" updated "{ defaultRedirectUri: 'https://$PANEL/' }" defaultRedirectURI
whole_policy "bootstrap with ZITADEL_FORCE_MFA=true over the operator's login policy" updated \
  "{ defaultRedirectUri: 'https://$PANEL/', forceMfa: true }" forceMFA ZITADEL_FORCE_MFA=true
# forceMfa: true from the operator, with the other default redirect URI
# again: bootstrap without ZITADEL_FORCE_MFA replaces only the URI.
st=$(api "$ZADMIN" GET "https://$AUTH/admin/v1/policies/login")
[ "$st" = 200 ] || fail "login policy readable (got $st)" zitadel
update_body "$TMP/body" "{ defaultRedirectUri: 'https://portal.example.test/start' }" > "$TMP/policy.json" ||
  fail "login policy readable" zitadel
st=$(api "$ZADMIN" PUT "https://$AUTH/admin/v1/policies/login" -H 'Content-Type: application/json' --data-binary "@$TMP/policy.json")
[ "$st" = 200 ] || { show_file "$TMP/body"; fail "Zitadel takes the operator's login policy with forceMfa: true (got $st)" zitadel; }
settled policy_equals "$TMP/policy.changed.json" "{ forceMfa: true }" ||
  fail "Zitadel holds the operator's login policy with forceMfa: true
  got:  $_got
  want: $_want" zitadel
whole_policy "bootstrap without ZITADEL_FORCE_MFA over the operator's forceMfa: true" updated \
  "{ defaultRedirectUri: 'https://$PANEL/', forceMfa: true }" defaultRedirectURI
update_body "$TMP/policy.orig.json" > "$TMP/policy.json" || fail "login policy readable" zitadel
st=$(api "$ZADMIN" PUT "https://$AUTH/admin/v1/policies/login" -H 'Content-Type: application/json' --data-binary "@$TMP/policy.json")
[ "$st" = 200 ] || fail "the login policy is put back (got $st)" zitadel
settled policy_equals "$TMP/policy.orig.json" || fail "the login policy is as before the operator's change
  got:  $_got
  want: $_want" zitadel
restart_login
ok "whole login policy: an operator's values in 13 fields bootstrap does not manage (lifetimes, one of them 0s, registration, password reset, unknown user names, domain discovery, external IdPs, MFA for local users only, e-mail and phone login) and another default redirect URI; bootstrap replaced only the redirect URI (updated, one change event naming defaultRedirectURI), with ZITADEL_FORCE_MFA=true only forceMfa (forceMFA), and without it over the operator's forceMfa: true again only the redirect URI, forceMfa kept; the policy is then put back"

# BOOTSTRAP_RESET_ADMIN_MFA: the first admin registers an authenticator app
# and a security key (with a virtual authenticator, scripts/e2e/webauthn.mjs):
# its hosted login, after the password, stops at a second-factor page. It
# also registers a passkey, then loses all three. The command
# docs/self-hosting.md gives removes them; Zitadel then lists only the
# admin's password, a second run changes nothing, and the same hosted login
# completes with the password.
admin_methods() {
  [ "$(api "$ZADMIN" GET "https://$AUTH/v2/users/$ADMIN_ID/authentication_methods")" = 200 ] &&
    json '(o.authMethodTypes || []).slice().sort().join(",")'
}
# webauthn_register KIND ID-FIELD NAME-FIELD: KIND u2f or passkeys.
webauthn_register() {
  st=$(api "$ZADMIN" POST "https://$AUTH/v2/users/$ADMIN_ID/$1" -H 'Content-Type: application/json' -d "{\"domain\":\"$AUTH\"}")
  [ "$st" = 200 ] || fail "the first admin starts registering $1 (got $st)" zitadel
  _id=$(json "o.$2") || fail "the $1 registration answer has $2" zitadel
  # shellcheck disable=SC2046 # caddy_net prints two words
  set -- "$1" "$3" $(caddy_net)
  docker run --rm -i --network "$3" --add-host "$AUTH:$4" -e E2E_ORIGIN="https://$AUTH" \
    "$TOOLS" node webauthn.mjs < "$TMP/body" > "$TMP/cred.json" 2> "$TMP/webauthn.err" ||
    { show_file "$TMP/webauthn.err"; fail "a virtual authenticator creates the $1 credential"; }
  json "JSON.stringify({ publicKeyCredential: o, $2: 'e2e' })" "$TMP/cred.json" > "$TMP/verify.json" || fail "the $1 credential is JSON"
  st=$(api "$ZADMIN" POST "https://$AUTH/v2/users/$ADMIN_ID/$1/$_id" -H 'Content-Type: application/json' --data-binary "@$TMP/verify.json")
  [ "$st" = 200 ] || fail "Zitadel verifies the first admin's $1 registration (got $st)" zitadel
}
# hosted_admin: the first admin's hosted login, as hosted_user; a forced
# password change sets ADMIN_PASSWORD to the new one.
hosted_admin() {
  # shellcheck disable=SC2046 # caddy_net prints two words
  set -- $(caddy_net)
  _new=$(pw AdminNew)
  secret "$_new"
  _st=0
  E2E_PASSWORD=$ADMIN_PASSWORD E2E_NEW_PASSWORD=$_new docker run --rm \
    --network "$1" --add-host "$AUTH:$2" -v "$TMP/ca:/ca:ro" -e NODE_EXTRA_CA_CERTS=/ca/root.crt \
    -e E2E_ISSUER="https://$AUTH" -e E2E_CLIENT_ID="$CLIENT_ID" -e E2E_REDIRECT_URI="https://$PANEL/auth/callback" \
    -e E2E_LOGIN_NAME="$ADMIN_EMAIL" -e E2E_PASSWORD -e E2E_NEW_PASSWORD \
    "$TOOLS" node login-hosted.mjs > "$TMP/hosted.out" 2> "$TMP/hosted.err" || _st=$?
  driver_secrets "$TMP/hosted.out"
  if grep -q '/password/change' "$TMP/hosted.err"; then ADMIN_PASSWORD=$_new; fi
  return "$_st"
}
st=$(api "$ZADMIN" POST "https://$AUTH/v2/users/$ADMIN_ID/totp" -H 'Content-Type: application/json' -d '{}')
[ "$st" = 200 ] || fail "the first admin starts registering an authenticator app (got $st)" zitadel
TOTP_SECRET=$(json 'o.secret') || fail "the TOTP registration answer has a secret" zitadel
secret "$TOTP_SECRET"
cp "$TMP/body" "$TMP/totp.json"
for _try in 1 2; do
  code=$(docker run --rm -i "$TOOLS" node totp.mjs < "$TMP/totp.json") || fail "TOTP code computed"
  st=$(api "$ZADMIN" POST "https://$AUTH/v2/users/$ADMIN_ID/totp/verify" -H 'Content-Type: application/json' -d "{\"code\":\"$code\"}")
  [ "$st" != 200 ] || break
  sleep 2
done
[ "$st" = 200 ] || fail "the first admin's authenticator app is verified (got $st)" zitadel
webauthn_register u2f u2fId tokenName
if hosted_admin; then fail "with its second factors registered, the first admin's hosted login does not complete with the password alone"; fi
factor_page=$(sed -n 's/.*no step for page \(\/[a-z0-9/_-]*\).*/\1/p' "$TMP/hosted.err" | head -n 1)
if ! grep -q -- '-> /password' "$TMP/hosted.err"; then
  show_file "$TMP/hosted.err"; fail "the first admin's hosted login asks for the password before the second factor" zitadel-login
fi
case $factor_page in
  /mfa*|/otp*|/u2f*) ;;
  *) show_file "$TMP/hosted.err"; fail "after the password, the first admin's hosted login stops at a second-factor page (stopped at '${factor_page:-?}')" zitadel-login ;;
esac
webauthn_register passkeys passkeyId passkeyName
methods=$(admin_methods) || fail "the first admin's authentication methods readable" zitadel
[ "$methods" = AUTHENTICATION_METHOD_TYPE_PASSKEY,AUTHENTICATION_METHOD_TYPE_PASSWORD,AUTHENTICATION_METHOD_TYPE_TOTP,AUTHENTICATION_METHOD_TYPE_U2F ] ||
  fail "the first admin has a password, an authenticator app, a security key and a passkey (got $methods)" zitadel
dc run --rm -T -e BOOTSTRAP_RESET_ADMIN_MFA=true bootstrap > "$TMP/mfareset.out" 2> "$TMP/mfareset.err" ||
  { show_file "$TMP/mfareset.out"; show_file "$TMP/mfareset.err"; fail "bootstrap with BOOTSTRAP_RESET_ADMIN_MFA=true exits 0" bootstrap; }
grep -qx 'admin second factors: updated' "$TMP/mfareset.out" || { show_file "$TMP/mfareset.out"; fail "bootstrap reports 'admin second factors: updated'"; }
methods=$(admin_methods) || fail "the first admin's authentication methods readable" zitadel
[ "$methods" = AUTHENTICATION_METHOD_TYPE_PASSWORD ] || fail "after the reset the first admin has only its password (got $methods)" zitadel
dc run --rm -T -e BOOTSTRAP_RESET_ADMIN_MFA=true bootstrap > "$TMP/mfareset.out" 2> "$TMP/mfareset.err" ||
  { show_file "$TMP/mfareset.out"; show_file "$TMP/mfareset.err"; fail "second bootstrap with BOOTSTRAP_RESET_ADMIN_MFA=true exits 0" bootstrap; }
grep -qx 'admin second factors: unchanged' "$TMP/mfareset.out" || { show_file "$TMP/mfareset.out"; fail "second reset run reports 'admin second factors: unchanged'"; }
hosted_admin || { show_file "$TMP/hosted.err"; fail "after the reset the first admin's hosted login completes with the password" zitadel-login; }
ok "BOOTSTRAP_RESET_ADMIN_MFA=true: the first admin's hosted login stopped at $factor_page after the password; its authenticator app, security key and passkey removed (updated, then unchanged); the hosted login then completed with the password"

# --- PANEL_DOMAIN change -------------------------------------------------------

sed "s/^PANEL_DOMAIN=.*/PANEL_DOMAIN=$PANEL2/" "$ENVF" > "$TMP/env.new"
cat "$TMP/env.new" > "$ENVF"
dc up -d > "$TMP/up.log" 2>&1 || { show_file "$TMP/up.log"; fail "up -d after PANEL_DOMAIN=$PANEL2" bootstrap caddy; }
code=$(bootstrap_run) || fail "bootstrap container and its log readable" bootstrap
[ "$code" = 0 ] || { show_bootstrap; fail "bootstrap after the domain change exits 0 (exit $code)"; }
bootstrap_lines 'created|updated|unchanged|skipped' || fail "bootstrap after the domain change prints the step, file and cleanup lines, nothing on stderr"
grep -qx 'app RdestStream Web: updated' "$TMP/bootstrap.out" || { show_bootstrap; fail "bootstrap reports 'app RdestStream Web: updated'"; }
grep -qx 'app RdestStream Android: updated' "$TMP/bootstrap.out" || { show_bootstrap; fail "bootstrap reports 'app RdestStream Android: updated'"; }
grep -qx 'login policy: updated' "$TMP/bootstrap.out" || { show_bootstrap; fail "bootstrap reports 'login policy: updated'"; }
redirect_is "https://$PANEL2/" "after PANEL_DOMAIN=$PANEL2"
i=0
until [ "$(api - GET "https://$PANEL2/api/v1/healthz")" = 200 ]; do
  i=$((i + 1))
  [ "$i" -lt 30 ] || { show_file "$TMP/curl.err"; fail "https://$PANEL2/api/v1/healthz answers 200" caddy; }
  sleep 1
done
native_login_checks "$PANEL2" "$PANEL"
st=$(api - GET "https://$AUTH/oauth/v2/authorize?client_id=$CLIENT_ID&redirect_uri=https%3A%2F%2F$PANEL%2Fauth%2Fcallback&response_type=code&scope=openid&code_challenge=e2eAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA&code_challenge_method=S256")
if [ "$st" != 400 ] || ! grep -q redirect_uri "$TMP/body"; then
  fail "Zitadel refuses the old redirect URI after the change (got $st)" zitadel
fi
login_admin "https://$PANEL2/auth/callback" || { driver_secrets "$TMP/login.out"; show_file "$TMP/login.err"; fail "admin logs in with the redirect URI on $PANEL2" zitadel; }
driver_secrets "$TMP/login.out"
ADMIN2_ACCESS_TOKEN=$(token_of "$TMP/login.out")
[ -n "$ADMIN2_ACCESS_TOKEN" ] || fail "admin login driver printed a token"
st=$(api "$(bearer_rc admin2 "$ADMIN2_ACCESS_TOKEN")" GET "https://$PANEL2/api/v1/me")
if [ "$st" != 200 ] || [ "$(json 'o.is_admin')" != true ]; then
  fail "GET https://$PANEL2/api/v1/me reports is_admin:true (got $st)" server caddy
fi
ok "PANEL_DOMAIN=$PANEL2: bootstrap updated both apps and the default redirect URI (https://$PANEL2/), old redirects refused (the Android app's keyed on $PANEL included), the Android app's client holds exactly $PANEL2's keys, admin login and /api/v1/me work on $PANEL2"

# --- Default redirect URI ------------------------------------------------------

# A password-reset link opened in a browser that holds no auth request for
# it (scripts/e2e/reset-link.mjs): the login UI sets the password, then
# sends the browser to the login policy's default redirect URI, or, without
# one, to its own signed-in page. The code comes from Zitadel's API
# (returnCode) instead of a mail, in the link the login mails, without a
# requestId. First without a default redirect URI, as before this
# bootstrap, then after a bootstrap run, which sets it again. The login UI
# caches the login settings, so it is restarted after each change.
# reset_link PREFIX: the user's password reset through a new link to a new
# password; where the browser landed is in $TMP/reset-link.out.
reset_link() {
  [ "$(api "$ZADMIN" POST "https://$AUTH/v2/users/$USER_SUB/password_reset" -H 'Content-Type: application/json' -d '{"returnCode":{}}')" = 200 ] ||
    { show_file "$TMP/body"; return 1; }
  _code=$(json 'o.verificationCode') && [ -n "$_code" ] || return 1
  secret "$_code"
  USER_NEW_PASSWORD=$(pw "$1")
  secret "$USER_NEW_PASSWORD"
  # shellcheck disable=SC2046 # caddy_net prints two words
  set -- $(caddy_net)
  E2E_LINK="https://$AUTH/ui/v2/login/password/set?code=$_code&userId=$USER_SUB&organization=$ORG_ID" \
    E2E_NEW_PASSWORD=$USER_NEW_PASSWORD docker run --rm \
    --network "$1" --add-host "$AUTH:$2" -v "$TMP/ca:/ca:ro" -e NODE_EXTRA_CA_CERTS=/ca/root.crt \
    -e E2E_LINK -e E2E_NEW_PASSWORD -e E2E_PANEL="https://$PANEL2/" \
    "$TOOLS" node reset-link.mjs > "$TMP/reset-link.out" 2> "$TMP/reset-link.err"
  _st=$?
  driver_secrets "$TMP/reset-link.out"
  return "$_st"
}
landed() { sed -n 's/^landed //p' "$TMP/reset-link.out"; }
st=$(api "$ZADMIN" GET "https://$AUTH/admin/v1/policies/login")
[ "$st" = 200 ] || fail "login policy readable (got $st)" zitadel
update_body "$TMP/body" "{ defaultRedirectUri: '' }" > "$TMP/policy.json" || fail "login policy readable" zitadel
st=$(api "$ZADMIN" PUT "https://$AUTH/admin/v1/policies/login" -H 'Content-Type: application/json' --data-binary "@$TMP/policy.json")
[ "$st" = 200 ] || fail "the login policy's default redirect URI is removed through Zitadel's API (got $st)" zitadel
redirect_is none "after its removal through Zitadel's API"
restart_login
reset_link ResetA || { show_file "$TMP/reset-link.err"; fail "a reset link sets the password without a default redirect URI" zitadel-login zitadel; }
[ "$(landed)" = /signedin ] ||
  { show_file "$TMP/reset-link.err"; fail "without a default redirect URI, the reset link ends on the login UI's /signedin (landed $(landed))" zitadel-login; }
note "$(redact < "$TMP/reset-link.err")"
dc run --rm --no-deps -T bootstrap > "$TMP/bootstrap.out" 2> "$TMP/bootstrap.err" || { show_bootstrap; fail "bootstrap after the removal exits 0"; }
if ! grep -qx 'login policy: updated' "$TMP/bootstrap.out" || grep -q '^bootstrap: ' "$TMP/bootstrap.err"; then
  show_bootstrap
  fail "bootstrap after the removal reports 'login policy: updated', without a warning"
fi
redirect_is "https://$PANEL2/" "after bootstrap over the removal"
restart_login
reset_link ResetB || { show_file "$TMP/reset-link.err"; fail "a reset link sets the password with the default redirect URI" zitadel-login zitadel; }
[ "$(landed)" = "https://$PANEL2/" ] ||
  { show_file "$TMP/reset-link.err"; fail "with the default redirect URI, the reset link ends on https://$PANEL2/ (landed $(landed))" zitadel-login; }
note "$(redact < "$TMP/reset-link.err")"
ok "password-reset link in a browser without its auth request: with no default redirect URI it ends on the login UI's /signedin; bootstrap then sets https://$PANEL2/ (updated), and the next link ends on https://$PANEL2/"

# --- Rate limit per client behind Caddy ----------------------------------------

# Two clients on the compose network, each with its own address, reach Caddy
# directly. Client a sends 1505 requests (RATE_LIMIT_PER_MIN is 1500) with a
# forged X-Forwarded-For. Caddy replaces the header with a's address and the
# server trusts Caddy (TRUSTED_PROXIES=caddy), so the limit applies to a: its
# last requests are refused, the server's "rate limited" line names a's
# address (neither Caddy's nor the forged one), another forged address does
# not give a a new bucket, and client b is still served.
# shellcheck disable=SC2046 # caddy_net prints two words
set -- $(caddy_net)
RL_CADDY=$2
RL_NET=$1
for c in a b; do
  docker run -d --name "$PROJECT-rl-$c" --label "com.docker.compose.project=$PROJECT" \
    --network "$RL_NET" -v "$TMP/ca:/ca:ro" --entrypoint sleep "$TOOLS" 900 > /dev/null ||
    fail "rate-limit client $c starts"
done
RL_A=$(docker inspect -f "{{(index .NetworkSettings.Networks \"$RL_NET\").IPAddress}}" "$PROJECT-rl-a")
RL_B=$(docker inspect -f "{{(index .NetworkSettings.Networks \"$RL_NET\").IPAddress}}" "$PROJECT-rl-b")
# rl_get CLIENT N FORGED: N requests for https://PANEL2/ from CLIENT to
# Caddy at RL_CADDY with X-Forwarded-For: FORGED; prints the status codes,
# one per line.
rl_get() {
  # shellcheck disable=SC2016 # expanded by the client's shell
  docker exec "$PROJECT-rl-$1" sh -c '
    i=0
    while [ "$i" -lt "$1" ]; do printf "url = \"https://%s/\"\noutput = \"/dev/null\"\n" "$0"; i=$((i + 1)); done > /tmp/rl.curlrc
    curl -q -sS --cacert /ca/root.crt --resolve "$0:443:$3" -H "X-Forwarded-For: $2" -w "%{http_code}\n" -K /tmp/rl.curlrc' \
    "$PANEL2" "$2" "$3" "$RL_CADDY" 2> "$TMP/curl.err"
}
rl_get a 1505 203.0.113.7 > "$TMP/rl-a" || true
n429=$(grep -c '^429$' "$TMP/rl-a") || true
nall=$(grep -c . "$TMP/rl-a") || true
if [ "$nall" != 1505 ] || [ "$n429" -lt 5 ] || [ "$(tail -n 1 "$TMP/rl-a")" != 429 ]; then
  show_file "$TMP/curl.err"
  fail "client a: 1505 answers, the last ones 429 (got $nall answers, $n429 of them 429)" server caddy
fi
st=$(rl_get a 1 198.51.100.10)
[ "$st" = 429 ] || fail "client a with another forged X-Forwarded-For is still refused (got $st)" server
st=$(rl_get b 1 203.0.113.7)
[ "$st" = 200 ] || fail "client b ($RL_B) is served while client a is refused (got $st)" server caddy
dc logs --no-color server 2>&1 | grep -F 'rate limited' > "$TMP/rl.log" || true
grep -F "$RL_A" "$TMP/rl.log" | grep -q global || { show_file "$TMP/rl.log"; fail "the server logs 'rate limited' naming client a's address $RL_A" server; }
if grep -F -e "$RL_CADDY" -e 203.0.113.7 -e 198.51.100.10 "$TMP/rl.log" > /dev/null; then
  show_file "$TMP/rl.log"
  fail "no 'rate limited' line names Caddy ($RL_CADDY) or a forged address" server
fi
ok "rate limit per client behind Caddy: client a ($RL_A) refused after $((nall - n429)) of 1505, forged X-Forwarded-For ignored, server logged remote $RL_A (Caddy $RL_CADDY), client b ($RL_B) served"

# With E2E_MEMORY_REPORT set: the peak memory and process count of every
# running container so far (cgroup v2 memory.peak and pids.peak), against
# which the limits in compose.yaml are sized. Never fails the run.
if [ -n "${E2E_MEMORY_REPORT:-}" ]; then
  for id in $(dc ps -q); do
    svc=$(docker inspect -f '{{index .Config.Labels "com.docker.compose.service"}} {{.Id}}' "$id") || continue
    peaks=$(docker run --rm --cgroupns=host -v /sys/fs/cgroup:/cg:ro "$TOOLS" sh -c \
      'for d in "/cg/docker/$1" "/cg/system.slice/docker-$1.scope"; do [ -r "$d/memory.peak" ] && exec cat "$d/memory.peak" "$d/pids.peak"; done; exit 1' \
      sh "${svc#* }" 2> /dev/null | tr '\n' ' ') || peaks=
    # shellcheck disable=SC2086 # two numbers, split on purpose
    set -- $peaks
    if [ $# -eq 2 ]; then note "peak ${svc%% *}: $(($1 / 1048576)) MiB, $2 processes"; else note "peak ${svc%% *}: not readable"; fi
  done
fi

# --- Behind another reverse proxy -----------------------------------------------

# Client a now plays a reverse proxy in front of Caddy, named in both
# CADDY_TRUSTED_PROXIES and TRUSTED_PROXIES (docs/self-hosting.md, "Behind
# another reverse proxy"): Caddy keeps the X-Forwarded-For a sends and
# appends a's address, the server counts the visitor that header names, and
# Caddy's access log names that visitor as client_ip. Client b is no trusted
# proxy: Caddy still replaces its header with b's address.
printf 'CADDY_TRUSTED_PROXIES=%s\nTRUSTED_PROXIES=caddy,%s\n' "$RL_A" "$RL_A" >> "$ENVF"
dc up -d > "$TMP/up.log" 2>&1 || { show_file "$TMP/up.log"; fail "up -d with CADDY_TRUSTED_PROXIES and TRUSTED_PROXIES set" caddy server; }
i=0
until [ "$(api - GET "https://$PANEL2/api/v1/healthz")" = 200 ]; do
  i=$((i + 1))
  [ "$i" -lt 60 ] || { show_file "$TMP/curl.err"; fail "https://$PANEL2/api/v1/healthz answers 200 after the recreation" caddy server; }
  sleep 1
done
# shellcheck disable=SC2046 # caddy_net prints two words
set -- $(caddy_net)
RL_CADDY=$2
rl_get a 1505 203.0.113.7 > "$TMP/rl-p" || true
n429=$(grep -c '^429$' "$TMP/rl-p") || true
nall=$(grep -c . "$TMP/rl-p") || true
if [ "$nall" != 1505 ] || [ "$n429" -lt 5 ] || [ "$(tail -n 1 "$TMP/rl-p")" != 429 ]; then
  show_file "$TMP/curl.err"
  fail "visitor 203.0.113.7 behind proxy a: 1505 answers, the last ones 429 (got $nall answers, $n429 of them 429)" server caddy
fi
st=$(rl_get a 1 198.51.100.10)
[ "$st" = 200 ] || fail "another visitor (198.51.100.10) behind proxy a is served (got $st)" server caddy
st=$(rl_get b 1 203.0.113.7)
[ "$st" = 200 ] || fail "client b, no trusted proxy, naming the refused visitor in X-Forwarded-For is served (got $st)" server caddy
dc logs --no-color server 2>&1 | grep -F 'rate limited' > "$TMP/rl.log" || true
grep -F 203.0.113.7 "$TMP/rl.log" | grep -q global || { show_file "$TMP/rl.log"; fail "the server logs 'rate limited' naming the visitor 203.0.113.7" server; }
if grep -F -e "$RL_A" -e "$RL_CADDY" "$TMP/rl.log" > /dev/null; then
  show_file "$TMP/rl.log"
  fail "no 'rate limited' line names proxy a ($RL_A) or Caddy ($RL_CADDY)" server
fi
dc logs --no-color caddy 2>&1 | grep -q '"client_ip": *"203\.0\.113\.7"' || fail "Caddy's access log names the visitor 203.0.113.7 as client_ip" caddy
# Login links: a, listed, forwards a visitor's X-Forwarded-Host,
# X-Forwarded-Proto and X-Zitadel-Public-Host; b, not listed, sends
# X-Zitadel-Instance-Host, X-Zitadel-Forward-Host, Forwarded and
# X-Zitadel-Forwarded. The auth site drops or replaces them, so each
# password reset the login requests is stored with an https link on AUTH.
last_reset() {
  [ "$(api "$ZADMIN" POST "https://$AUTH/admin/v1/events/_search" -H 'Content-Type: application/json' \
    -d '{"limit":1,"asc":false,"event_types":["user.human.password.code.added"]}')" = 200 ] &&
    json '(o.events || []).length ? o.events[0].creationDate + " " + String((o.events[0].payload || {}).url_template || "").split("?")[0] : "none"'
}
for c in a b; do
  if [ "$c" = a ]; then
    hdrs='{"X-Forwarded-Host":"evil.example","X-Forwarded-Proto":"http","X-Zitadel-Public-Host":"evil.example"}'
  else
    hdrs='{"X-Zitadel-Instance-Host":"evil.example","X-Zitadel-Forward-Host":"evil.example","Forwarded":"host=evil.example;proto=http","X-Zitadel-Forwarded":"host=evil.example;proto=http"}'
  fi
  before=$(last_reset) || fail "Zitadel's password-code events readable" zitadel
  docker exec -w /e2e -e E2E_ISSUER="https://$AUTH" -e E2E_CLIENT_ID="$CLIENT_ID" -e E2E_REDIRECT_URI="https://$PANEL2/auth/callback" \
    -e E2E_LOGIN_NAME="$USER_EMAIL" -e E2E_HEADERS="$hdrs" "$PROJECT-rl-$c" node reset-host.mjs > "$TMP/reset.out" 2> "$TMP/reset.err" ||
    { show_file "$TMP/reset.err"; fail "client $c requests a password reset through the login with forged host headers" zitadel-login; }
  after=$(last_reset) || fail "Zitadel's password-code events readable" zitadel
  [ "$after" != "$before" ] && [ "${after#* }" = "https://$AUTH/ui/v2/login/password/set" ] ||
    fail "client $c's reset is stored with a link on $AUTH (before: $before; after: $after)" zitadel zitadel-login
done
docker rm -f "$PROJECT-rl-a" "$PROJECT-rl-b" > /dev/null
ok "behind another reverse proxy (a, $RL_A, in CADDY_TRUSTED_PROXIES and TRUSTED_PROXIES): visitor 203.0.113.7 refused after $((nall - n429)) of 1505 and logged by the server and as Caddy's client_ip, visitor 198.51.100.10 served; b's X-Forwarded-For still replaced; forged host and scheme headers from a and b leave https reset links on $AUTH"

# --- Caddy's logs --------------------------------------------------------------

# A restream key in an embed URL, and an organization-invite token in a path
# and in the Referer, requested with the server stopped: Caddy writes the
# 502s to its access log and to its error log. The token needs no invite
# behind it. Stopping the server ends the run.
st=$(api "$ADMIN" PUT "https://$PANEL2/api/v1/admin/streams/$STREAM_ID/restream" -H 'Content-Type: application/json' -d '{"enabled":true}')
[ "$st" = 200 ] || fail "PUT /api/v1/admin/streams/{id}/restream answers 200 (got $st)" server
v=$(json 'o.key') && [ -n "$v" ] || fail "restream answer has a key" server
secret "$v"
RESTREAM_KEY=$v
STREAM_PATH=$(json 'o.path') || fail "restream answer has the stream path" server
INVITE_TOKEN=$(od -An -N32 -tx1 /dev/urandom | tr -d ' \n')
secret "$INVITE_TOKEN"
dc stop server > "$TMP/stop.log" 2>&1 || { show_file "$TMP/stop.log"; fail "docker compose stop server"; }
embed=$(api - GET "https://$PANEL2/embed/$STREAM_PATH?key=$RESTREAM_KEY")
invite=$(api - POST "https://$PANEL2/api/v1/public/invites/$INVITE_TOKEN/register" -H "Referer: https://$PANEL2/invite/$INVITE_TOKEN" -H 'Content-Type: application/json' -d '{}')
[ "$embed $invite" = "502 502" ] || fail "with the server stopped, the embed and invite requests answer 502 (got $embed, $invite)" caddy
dc logs --no-color caddy > "$TMP/caddy.log" 2>&1 || fail "caddy log readable"
! grep -qF "$RESTREAM_KEY" "$TMP/caddy.log" || fail "Caddy's logs do not contain the restream key" caddy
! grep -qF "$INVITE_TOKEN" "$TMP/caddy.log" || fail "Caddy's logs do not contain the invite token" caddy
for want in "/embed/$STREAM_PATH?key=REDACTED" "/embed/$STREAM_PATH?REDACTED" "/api/v1/public/invites/REDACTED/register" "https://$PANEL2/invite/REDACTED"; do
  grep -qF "$want" "$TMP/caddy.log" || fail "Caddy's logs contain $want" caddy
done
ok "Caddy's access and error logs: restream key and invite token redacted in path, query and Referer"
