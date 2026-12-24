# RdestStream Server

Backend for RdestStream: pairs Android publisher devices via one-time PINs,
stores stream configuration in Postgres and acts as the authentication
authority for [MediaMTX](https://github.com/bluenviron/mediamtx) (RTSP, WebRTC, RTMP, SRT).
The Android publisher app, a fork of
[ScreenStream](https://github.com/dkrivoruchko/ScreenStream) (MIT), lives in
[RdestIO/RdestStream-Android](https://github.com/RdestIO/RdestStream-Android).

Full API contract: [docs/api.md](docs/api.md).

Running an instance (Docker Compose with Caddy, Let's Encrypt and a bundled
Zitadel): [docs/self-hosting.md](docs/self-hosting.md). Developing: see
[Development](#development); the curl examples below target the development
stack (`http://localhost:8080`, `ADMIN_TOKEN=dev-admin-token`).

## Authentication

Two mechanisms coexist (see [docs/api.md](docs/api.md) for details):

- **Zitadel OIDC (Stage 2)** — API users send RS256 JWT access tokens issued
  by `ZITADEL_ISSUER` (e.g. `https://auth.example.com`); the server validates
  them against the issuer's JWKS. Any valid user may list streams and request
  playback credentials; the Zitadel project role `admin` unlocks the
  `/api/v1/admin/*` endpoints. The production stack provisions its own
  Zitadel ([docs/self-hosting.md](docs/self-hosting.md)); an external Zitadel
  is set up by hand ([docs/zitadel.md](docs/zitadel.md)).
- **Static `ADMIN_TOKEN` fallback** — while `ADMIN_TOKEN` is non-empty,
  `Authorization: Bearer $ADMIN_TOKEN` still grants admin (and user) access,
  so curl workflows and CI keep working without a Zitadel account. Unset it
  to enforce Zitadel-only access.

Devices keep their own pairing tokens; MediaMTX keeps delegating
publish/read decisions to the auth hook.

## Teams (Stage 3)

Admins group streams into **teams** and add members by their Zitadel user id
(`sub`). Non-admin users only see and watch streams assigned to one of their
teams; streams without a team stay admin-only. Membership grants viewing
regardless of role. There is one per-team role, `lead` (Stage 4): a lead
manages the plain members of their own team from the panel ("My team") and
the dedicated `/api/v1/teams/*` self-service endpoints — add/remove members,
but not promote/demote leads, touch other teams, or manage streams. The
global `admin` role still owns role changes (who is a `lead`) and stream
assignment. Full contract: [docs/api.md](docs/api.md).

```sh
# Create a team, add a member, assign a stream
curl -s -X POST localhost:8080/api/v1/admin/teams \
  -H "Authorization: Bearer $ADMIN_TOKEN" -d '{"name":"Team A"}'
curl -s -X PUT localhost:8080/api/v1/admin/teams/<team_id>/members \
  -H "Authorization: Bearer $ADMIN_TOKEN" -d '{"user_sub":"<zitadel user id>"}'
curl -s -X PATCH localhost:8080/api/v1/admin/streams/<stream_id> \
  -H "Authorization: Bearer $ADMIN_TOKEN" -d '{"team_id":"<team_id>"}'
```

The member picker in the UI is fed by `GET /api/v1/admin/users`, which reads
the server's local copy of the Zitadel user directory. A service user keeps
that copy in sync: the bundled Zitadel's `bootstrap` sets it up, an external
Zitadel needs a PAT in `ZITADEL_PAT` ([docs/zitadel.md](docs/zitadel.md),
section 5). Without it `POST /api/v1/admin/users/sync` answers
`503 zitadel_pat_missing`, `GET /api/v1/admin/users` keeps serving the local
copy, and everything else keeps working. Full contract: [docs/api.md](docs/api.md).

## Views (Stage 4)

Every user can save **grid views** — named sets of up to 16 streams watched
simultaneously in one auto-layouted grid ("Views" in the UI). Views are
private to their owner (the JWT `sub`; the static `ADMIN_TOKEN` owns its
views as `static-admin`) and may only contain streams the owner can see
under the team rules. If a stream later moves to another team, the grid
keeps the tile but marks it "No access: stream outside your teams" (`accessible: false`); deleted
streams drop out of the view automatically.

```sh
# Save a view, list mine, watch state, rename, delete
curl -s -X POST localhost:8080/api/v1/views \
  -H "Authorization: Bearer $ADMIN_TOKEN" \
  -d '{"name":"All desks","stream_ids":["<id1>","<id2>"]}'
curl -s localhost:8080/api/v1/views -H "Authorization: Bearer $ADMIN_TOKEN"
curl -s localhost:8080/api/v1/views/<view_id> -H "Authorization: Bearer $ADMIN_TOKEN"
curl -s -X PUT localhost:8080/api/v1/views/<view_id> \
  -H "Authorization: Bearer $ADMIN_TOKEN" -d '{"name":"New name"}'
curl -s -X DELETE localhost:8080/api/v1/views/<view_id> \
  -H "Authorization: Bearer $ADMIN_TOKEN"
```

In the grid every tile is an independent muted WHEP player with its own
short-lived playback credentials; clicking a tile focuses it (the other
connections are torn down to save bandwidth), clicking again returns to the
grid. Offline tiles show a placeholder and reconnect automatically (the SPA
re-polls the view every 15 s). Full contract: [docs/api.md](docs/api.md).

## Recordings (Stage 5)

Admins can enable **recording per stream** ("Turn recording on" / "Turn recording off" in
the stream's ⋯ menu; default off, `REC` chip on the card when on). What it
does:

- The server flips `record_enabled` in Postgres and mirrors it to MediaMTX
  through the control API (an explicit path config with `record: true`).
  MediaMTX applies it on the fly — an already-live publisher starts being
  recorded without reconnecting. Because those API changes are in-memory
  only, a reconciler re-applies them on server startup (with retries) and
  every minute, so MediaMTX restarts are tolerated.
- MediaMTX writes fMP4 segments (1 h per segment, finalized when the
  publisher disconnects) to the named `recordings` volume mounted at
  `/recordings`. **Retention is 30 days** by default
  (`RECORDING_DELETE_AFTER=720h` in production, `recordDeleteAfter` in
  [deploy/mediamtx.dev.yml](deploy/mediamtx.dev.yml)); segments older than
  that are deleted automatically.
- **One recording across reconnects.** MediaMTX finalizes a segment every
  time the publisher disconnects, and the Android app reconnects
  automatically after a network outage (`overridePublisher: yes` lets the
  fresh publisher take over). The server lists consecutive publisher
  sessions of a stream as one recording while the gap between them is at
  most `RECORDING_JOIN_MAX_GAP` (default `10m`), recording was not switched
  off in between, and their tracks and codecs match the recording's first
  session; a recording holds at most 3840 MiB of files and 200 sessions.
  `RECORDING_JOIN_PARAMS` decides about picture parameters: `same-codec`
  (default) joins sessions whose picture size differs, `identical` joins
  only identical parameters. A different track set or codec always splits.
  Recordings whose picture size changes play and seek in Chrome and
  Firefox; Safari/iOS is unverified for them. Playback and download join the sessions into one MP4
  without the gaps; the files on disk stay as MediaMTX wrote them. Sessions
  without a video frame are not listed. Name and delete act on the whole
  recording; a recording still being written cannot be deleted.
  `RECORDING_JOIN_MAX_GAP=0` means no joining: every session is its own
  recording, sessions without a video frame stay hidden, durations come
  from the files and sizes are sums of the files.
- Everyone who can watch a stream can browse and play its recordings —
  "Recordings" on the stream card, grouped by day, with an inline MP4 player
  and a download link. Disabling recording keeps the already-stored history
  browsable.
- The MediaMTX playback server (`:9996`) stays internal to the compose
  network; the Go server proxies the listing
  (`GET /api/v1/streams/{id}/recordings`) and serves the media itself from
  the recordings volume, with seeking (`GET /api/v1/streams/{id}/recordings/media`,
  proxied from MediaMTX only as a fallback; authorized by the same
  short-lived HMAC playback tokens as live playback — the `<video>` tag
  cannot send an Authorization header).

```sh
# Enable recording, list recordings, download one
curl -s -X PATCH localhost:8080/api/v1/admin/streams/<id> \
  -H "Authorization: Bearer $ADMIN_TOKEN" -d '{"record_enabled":true}'
curl -s localhost:8080/api/v1/streams/<id>/recordings \
  -H "Authorization: Bearer $ADMIN_TOKEN"
TOKEN=$(curl -s -X POST localhost:8080/api/v1/streams/<id>/playback \
  -H "Authorization: Bearer $ADMIN_TOKEN" | jq -r .password)
curl -s -o rec.mp4 "localhost:8080/api/v1/streams/<id>/recordings/media?start=<start>&duration=<duration_seconds>&whole=1&token=$TOKEN"
```

### Watching a stream (playback credentials)

`POST /api/v1/streams/{id}/playback` returns a WHEP URL plus short-lived
credentials (`username: web`, password = HMAC token, TTL 5 min):

```sh
curl -s -X POST localhost:8080/api/v1/streams/<id>/playback \
  -H "Authorization: Bearer <jwt-or-admin-token>"
# → { "whep_url": "http://localhost:8889/s-xxxxxx/whep",
#     "username": "web", "password": "<expiry>.<sig>", "expires_at": "..." }
```

The browser plays via WHEP (WebRTC) using Basic auth on the `whep_url`. The
token is scoped to one stream path but is accepted for any read protocol, so
it also works for a quick check over RTSP:

```sh
ffplay "rtsp://web:<token>@localhost:8554/s-xxxxxx"
```

The development stack binds every port to 127.0.0.1 and offers only
127.0.0.1 as ICE candidate (`webrtcAdditionalHosts` in
[deploy/mediamtx.dev.yml](deploy/mediamtx.dev.yml)), so it plays on the
same machine only. The production stack offers `PUBLIC_IP`.

## Integration with other apps

Third-party apps (Android, iOS, desktop) can pair with a stream by QR code / PIN
exactly like the official Android app. The public integration contract (v1) is
[docs/integration.md](docs/integration.md). Every instance also serves it at
`https://<panel>/docs/integration` (HTML) and `/docs/integration.md` (raw).

## Stack

- Go (chi, pgx v5, goose migrations embedded in the binary)
- Postgres 18
- MediaMTX 1.22.1 (`authMethod: http` pointed at this server)
- Caddy 2.11 and Zitadel v4.23 in the production stack
- Everything runs in Docker via `docker compose`

## Quickstart

Operators: [docs/self-hosting.md](docs/self-hosting.md).

Developers, with the development stack `compose.dev.yaml` (plain HTTP and
RTSP/RTMP/SRT, every port on 127.0.0.1, no Zitadel unless the `ZITADEL_*`
variables are set in `.env`):

```sh
docker compose -f compose.dev.yaml up -d --build
curl -fsS localhost:8080/api/v1/healthz
```

## Web UI

The React SPA (Vite + TypeScript, sources in `web/`) is built in the
Dockerfile's node stage and embedded into the server binary
(`web/embed.go`), so the development stack serves it at
`http://localhost:8080/`. Any non-`/api` route falls back to `index.html`
(client-side routing survives refreshes).

- **Dev-token login** — on the login screen choose "Sign in with a
  developer token" and paste the `ADMIN_TOKEN` value (`dev-admin-token` in
  `compose.dev.yaml`). The token is
  kept in `sessionStorage` and sent as a Bearer token; the UI calls
  `GET /api/v1/me` once to read `is_admin` and decide whether to show admin
  controls.
- **Zitadel login** — with an issuer configured (the production stack's
  bundled Zitadel, or the `ZITADEL_*` variables for an external one), the
  "Sign in" button performs OIDC Authorization Code + PKCE. The SPA reads
  the issuer and client id from `GET /api/v1/config`, so no frontend rebuild
  is needed per environment.

Frontend tooling runs in Docker only, in the Node image of the
`Dockerfile` — e.g. to refresh the lockfile:

```sh
NODE_IMAGE=$(sed -n 's/^FROM \(--platform=[^ ]* \)\{0,1\}\(node:[^ ]*\) AS webbuild$/\2/p' Dockerfile)
docker run --rm --user "$(id -u):$(id -g)" -e HOME=/tmp -v "$PWD/web":/src -w /src "$NODE_IMAGE" \
  npm install --package-lock-only
```

### Admin: create a stream and a pairing PIN

```sh
ADMIN_TOKEN=dev-admin-token

# Create a stream (path + publish credentials are generated)
curl -s -X POST localhost:8080/api/v1/admin/streams \
  -H "Authorization: Bearer $ADMIN_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"name":"Desk 1"}'

# Generate a one-time PIN (TTL 10 min) for stream <id>
curl -s -X POST localhost:8080/api/v1/admin/streams/<id>/pins \
  -H "Authorization: Bearer $ADMIN_TOKEN"

# List streams with paired devices
curl -s localhost:8080/api/v1/admin/streams -H "Authorization: Bearer $ADMIN_TOKEN"
```

### Device: pair and refresh config

```sh
curl -s -X POST localhost:8080/api/v1/devices/pair \
  -H 'Content-Type: application/json' \
  -d '{"pin":"483920","device_name":"Pixel 8"}'
# → { "device_token": "...", "stream": { ..., "rtsp_url": "rtsp://user:pass@localhost:8554/s-xxxxxx" } }

curl -s localhost:8080/api/v1/devices/me/config \
  -H "Authorization: Bearer <device_token>"
```

### Publish / play

Publish (e.g. from ffmpeg) to the `rtsp_url` returned at pairing; the
production stack serves only the `rtsps_url`. The development stack has no
TLS (plain RTSP, RTMP and SRT; WHIP and WHEP over `http://`) and an empty
`rtsps_url`, so the Android app, which does not publish over plain RTSP,
publishes to it only over WebRTC (`whip_url`, with the app's "Debug
options" on; debug builds only, release builds refuse `http://`). For RTSPS, run the production stack with
`compose.local.yaml`
([docs/self-hosting.md](docs/self-hosting.md#trial-on-one-machine-without-dns)):
the panel, WHIP and WHEP over HTTPS on 443 and RTSPS on 8322, with
certificates from Caddy's internal CA, which a debug build accepts once
Caddy's root is installed on the phone as a user certificate.

To play outside the panel, switch on "Restream" for the stream (admin API:
`PUT /api/v1/admin/streams/{id}/restream` with `{"enabled":true}`) and use
the returned `rtsp_url`:

```sh
ffplay "rtsp://restream:<key>@localhost:8554/s-xxxxxxxxxxxx"
```

## Development

Builds, tests and linters run in Docker only. Each CI job is one command
that runs the same way on a workstation; [AGENTS.md](AGENTS.md#build-and-test)
lists them and holds the rules for changes.

Migrations live in `internal/store/migrations` and are applied automatically
at server startup (goose).

Contributing: [CONTRIBUTING.md](CONTRIBUTING.md). Reporting a vulnerability:
[SECURITY.md](SECURITY.md).

## License

Apache License 2.0: [LICENSE](LICENSE) and [NOTICE](NOTICE). Third-party
components, their versions and licences, and where the source of the
image's packages is published:
[THIRD-PARTY-NOTICES.md](THIRD-PARTY-NOTICES.md). The logo files are under
the Apache License too; it grants no rights to the names "Rdest" and
"RdestStream" or the Rdest logo as trademarks:
[TRADEMARKS.md](TRADEMARKS.md).
