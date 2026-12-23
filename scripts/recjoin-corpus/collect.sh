#!/bin/bash
# collect.sh SET OUT — copies the recordings of path spike<SET> and its
# MediaMTX /list response (list.json) from the running recjoincorpus stack
# into OUT. Set d is the 15 s segment copy of set a (sets.sh a fills both).
set -eu
set=$1 out=$2
here=$(cd "$(dirname "$0")" && pwd)
mkdir -p "$out"
docker compose -f "$here/compose.yml" cp "mediamtx:/recordings/spike$set/." "$out/"
docker run --rm --network recjoincorpus_default curlimages/curl:8.11.1@sha256:c1fe1679c34d9784c1b0d1e5f62ac0a79fca01fb6377cdd33e90473c6f9f9a69 \
  -sf "http://mediamtx:9996/list?path=spike$set" > "$out/list.json"
echo "spike$set: $(ls "$out"/*.mp4 | wc -l) files -> $out"
