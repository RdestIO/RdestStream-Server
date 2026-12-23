#!/bin/sh
# Release guard: exits 0 only when the registry says that the tag of every
# image reference given does not exist, 1 when one of them exists, and 2
# when it cannot tell (the registry is unreachable, refuses the credentials,
# or answers anything else). release-image.yml runs it before it builds and
# again before it sets tags, so that a published version and its source are
# never replaced.
#
#   REGISTRY_USER=... REGISTRY_PASSWORD=... sh scripts/image-tags-absent.sh [--first] REGISTRY/NAME:TAG...
#
# It asks the registry's HTTP API (GET /v2/<name>/manifests/<tag>) and goes
# by the answer: 200 is a tag that exists, 404 with the error code
# MANIFEST_UNKNOWN a tag that does not (registry 3.1 gives this code also
# for a repository that does not exist). 404 with NAME_UNKNOWN, a
# repository that does not exist, counts as absent only with --first: the
# first release creates the package, while later checks run after the image
# was pushed by digest, when the repository must exist. Every other answer,
# 401 and 403 included, is "cannot tell". A Bearer challenge is answered with
# a token for pull and push on the repository, requested with
# REGISTRY_USER and REGISTRY_PASSWORD (anonymous, pull only, when they are
# unset); a Basic challenge with the two directly. The credentials reach
# curl through a file only this process can read, never on a command line.
# REGISTRY_SCHEME=http is for a local registry in tests.
set -eu

usage() {
  echo "usage: sh scripts/image-tags-absent.sh [--first] REGISTRY/NAME:TAG..." >&2
  exit 2
}
first=no
if [ "${1:-}" = --first ]; then
  first=yes
  shift
fi
[ $# -ge 1 ] || usage
scheme=${REGISTRY_SCHEME:-https}
case $scheme in http | https) ;; *) usage ;; esac

umask 077
TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT
trap 'exit 2' HUP INT TERM

ACCEPT='application/vnd.oci.image.index.v1+json, application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.docker.distribution.manifest.v2+json'

# req CONFIG URL [CURL-ARGS...]: GET with the curl config file CONFIG
# (credentials, headers); body to $TMP/body, headers to $TMP/headers;
# prints the HTTP status (000: no answer).
req() {
  _cfg=$1 _url=$2
  shift 2
  curl -q -sS --proto '=http,https' --max-time 30 --retry 3 -K "$_cfg" \
    -o "$TMP/body" -D "$TMP/headers" -w '%{http_code}' "$@" "$_url" 2> "$TMP/curl.err" || true
}

# quote S: S as a double-quoted curl config value.
quote() { printf '"%s"' "$(printf '%s' "$1" | sed 's/[\\"]/\\&/g')"; }

# json_field NAME: the first string value of "NAME" in $TMP/body.
json_field() { tr -d '\n' < "$TMP/body" | sed -n -e "s/^[^\"]*\"$1\" *: *\"\\([^\"]*\\)\".*/\\1/p" -e t -e "s/.*[{,] *\"$1\" *: *\"\\([^\"]*\\)\".*/\\1/p"; }

# show: the registry's answer, sanitised, for the log.
show() {
  { head -c 600 "$TMP/body" 2> /dev/null; echo; cat "$TMP/curl.err" 2> /dev/null; } |
    LC_ALL=C tr -d '\001-\011\013-\037\177' | sed '/^$/d; s/^/  | /' >&2
}

# auth REGISTRY NAME: writes $TMP/auth, the curl config that authenticates
# a request for NAME; returns 1 when the registry cannot be authenticated to.
auth() {
  : > "$TMP/auth"
  : > "$TMP/none"
  _st=$(req "$TMP/none" "$scheme://$1/v2/")
  case $_st in
    200) return 0 ;;
    401) ;;
    *) echo "image-tags-absent: $scheme://$1/v2/ answered $_st" >&2; show; return 1 ;;
  esac
  _ch=$(sed -n 's/^[Ww][Ww][Ww]-[Aa]uthenticate: *//p' "$TMP/headers" | tr -d '\r' | head -n 1)
  case $_ch in
    [Bb]earer\ *)
      _realm=$(printf '%s' "$_ch" | sed -n 's/.*realm="\([^"]*\)".*/\1/p')
      _service=$(printf '%s' "$_ch" | sed -n 's/.*service="\([^"]*\)".*/\1/p')
      case $_realm in https://* | http://*) ;; *) echo "image-tags-absent: unusable Bearer challenge from $1: $_ch" >&2; return 1 ;; esac
      if [ -n "${REGISTRY_USER:-}" ]; then
        _scope="repository:$2:pull,push"
        printf 'user = %s\n' "$(quote "$REGISTRY_USER:${REGISTRY_PASSWORD:-}")" > "$TMP/cred"
      else
        _scope="repository:$2:pull"
        : > "$TMP/cred"
      fi
      _st=$(req "$TMP/cred" "$_realm" -G --data-urlencode "service=$_service" --data-urlencode "scope=$_scope")
      rm -f "$TMP/cred"
      [ "$_st" = 200 ] || { echo "image-tags-absent: the token endpoint $_realm answered $_st for $_scope" >&2; show; return 1; }
      _tok=$(json_field token)
      [ -n "$_tok" ] || _tok=$(json_field access_token)
      [ -n "$_tok" ] || { echo "image-tags-absent: no token in the answer of $_realm" >&2; return 1; }
      printf 'header = %s\n' "$(quote "Authorization: Bearer $_tok")" > "$TMP/auth"
      ;;
    [Bb]asic | [Bb]asic\ *)
      [ -n "${REGISTRY_USER:-}" ] || { echo "image-tags-absent: $1 wants Basic credentials; set REGISTRY_USER and REGISTRY_PASSWORD" >&2; return 1; }
      printf 'user = %s\n' "$(quote "$REGISTRY_USER:${REGISTRY_PASSWORD:-}")" > "$TMP/auth"
      ;;
    *) echo "image-tags-absent: unknown challenge from $1: $_ch" >&2; return 1 ;;
  esac
}

for ref in "$@"; do
  case $ref in *@* | *[!A-Za-z0-9._:/-]*) usage ;; esac
  registry=${ref%%/*} rest=${ref#*/}
  name=${rest%:*} tag=${rest##*:}
  case $registry in '' | *[!A-Za-z0-9.:-]*) usage ;; esac
  case $name in '' | /* | */ | *//* | *[!a-z0-9._/-]*) usage ;; esac
  case $tag in '' | *[!A-Za-z0-9._-]*) usage ;; esac
  [ "$registry/$name:$tag" = "$ref" ] || usage

  auth "$registry" "$name" || { echo "image-tags-absent: cannot tell whether $ref exists" >&2; exit 2; }
  printf 'header = %s\n' "$(quote "Accept: $ACCEPT")" >> "$TMP/auth"
  st=$(req "$TMP/auth" "$scheme://$registry/v2/$name/manifests/$tag")
  code=$(json_field code)
  case $st:$code in
    200:*)
      echo "image-tags-absent: $ref exists" >&2
      exit 1 ;;
    404:MANIFEST_UNKNOWN)
      echo "image-tags-absent: $ref: no such tag" >&2 ;;
    404:NAME_UNKNOWN)
      if [ "$first" = yes ]; then
        echo "image-tags-absent: $ref: no such repository yet" >&2
      else
        echo "image-tags-absent: $ref: no such repository, which must exist by now" >&2
        exit 2
      fi ;;
    *)
      show
      echo "image-tags-absent: cannot tell whether $ref exists (HTTP $st${code:+, $code})" >&2
      exit 2 ;;
  esac
done
