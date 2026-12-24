# RdestStream Server — API Contract (v1)

All endpoints are JSON over HTTP, prefixed with `/api/v1`.
Timestamps are RFC 3339 UTC. Errors use body `{"error": "<machine_code>", "message": "<human readable>"}`.

## Authentication

| Caller | Scheme |
|---|---|
| User (viewer) | `Authorization: Bearer <Zitadel JWT>` (RS256 access token; ID tokens are refused, see below) |
| Admin | `Authorization: Bearer <Zitadel JWT>` with project role `admin`, **or** `Authorization: Bearer <ADMIN_TOKEN>` (static fallback, active while `ADMIN_TOKEN` is non-empty) |
| Device | `Authorization: Bearer <device_token>` (issued at pairing) |
| MediaMTX auth hook | none (network-internal; answers only allow/deny) |

### Zitadel JWTs (Stage 2)

Access tokens are validated against the JWKS at `ZITADEL_ISSUER/oauth/v2/keys`
(keys cached; unknown `kid` triggers a rate-limited refresh). Checks:

- RS256 signature, `iss == ZITADEL_ISSUER`, `exp`/`iat`/`nbf` (30 s skew).
- Token kind: access tokens only. The token must carry `jti` and `nbf` and
  none of `at_hash`, `c_hash`, `nonce`, `auth_time`, `azp`, `sid`, `amr`;
  the `typ` header is not consulted (Zitadel sets `JWT` on ID tokens too).
  An ID token, or a token without `jti`/`nbf`, gets `401 invalid_token` and
  the log line `jwt rejected` with
  `err="token is not an access token: <claim> present"` (or `missing`).
- Audience: `aud` must contain one of the non-empty values of
  `ZITADEL_CLIENT_ID` (web panel), `ZITADEL_APP_CLIENT_ID` (Android app) and
  `ZITADEL_PROJECT_ID`; otherwise the log line `jwt rejected` says
  `token audience [...] does not include an accepted client or project id`.
  With `ZITADEL_ISSUER` set, the server requires `ZITADEL_CLIENT_ID` and
  `ZITADEL_PROJECT_ID` unless `DEV_MODE=true`; only then can all three be
  empty, which skips the audience check.
- Client: with `ZITADEL_PROJECT_ID` set, a `client_id` claim, when present,
  must equal `ZITADEL_CLIENT_ID` or `ZITADEL_APP_CLIENT_ID`; otherwise
  `401 invalid_token` and the log line
  `err="token client_id is not an accepted client"`.
- Roles: with `ZITADEL_PROJECT_ID` set, only the project-keyed claim
  `urn:zitadel:iam:org:project:<ZITADEL_PROJECT_ID>:roles` counts; a role
  granted in another project of the same instance never applies. The flat
  claim `urn:zitadel:iam:org:project:roles` is read only when
  `ZITADEL_PROJECT_ID` is empty (`DEV_MODE`). Either claim is a map keyed by
  role name; the caller is admin iff it contains the key `admin`.

Auth tiers:

- **requireUser** — any valid JWT (roles not required), or the static
  `ADMIN_TOKEN` (admin implies user).
- **requireAdmin** — valid JWT containing role `admin` (else `403 forbidden`),
  or the static `ADMIN_TOKEN`. Missing/invalid token → `401 invalid_token`.
- **Denylist (Phase 3)** — on top of both tiers, every authenticated request
  is checked against the local `blocked` denylist: a blocked sub gets
  `401 account_blocked` on **every** `requireUser`/`requireAdmin` endpoint,
  checked right after the token itself validates (before the role check).
  The static `ADMIN_TOKEN` identity (`static-admin`) is never denylisted —
  see "Account lifecycle & roles (Phase 3)" below for how the denylist gets
  populated and how fast a block takes effect. A JWT whose `sub` is
  `static-admin` is refused (`401 invalid_token`), so no token can pass
  for the static identity.
- **Users cache check** — after the denylist, a JWT caller's row of the local
  users cache is read on every request: state `inactive` or `deleted` (as
  the directory sync last saw it) also gives `401 account_blocked`, and so
  does a caller without a row whose `sub` was purged
  (`POST /admin/users/{sub}/purge`) less than 30 days ago. The sync marks an
  account `deleted` only when two complete listings lack it,
  taken by passes that started at least 10 minutes apart (a pass in between
  counts nothing; passes never overlap, `POST /admin/users/sync` waits for
  a running one), and never within 10 minutes of the account's cache row being created
  (Zitadel's search may not list an account created moments ago). A
  listing is complete when every page reports the same total, no account
  repeats and the rows read match that total; after an incomplete one
  nothing is marked (a warning is logged with the total and the rows read).
  A state or admin flag written by this API (deactivate, reactivate,
  delete, admin grant or revoke) is kept for 10 minutes even when the
  listing still shows the old one; a change made in Zitadel's console
  within those 10 minutes is applied by the first sync pass after them. A JWT
  `admin` role is ignored (so `403 forbidden` on requireAdmin routes) once
  the cache records the account as not an admin from a directory sync with
  a successful grants listing or a panel revoke; such a request also starts
  a directory sync when the last one is over a minute old. A caller without
  a cache row, or whose admin flag no such sync or revoke has written, is
  judged by the token alone.

### GET /api/v1/config

Public. OIDC settings for the web panel and the Android app, whether
Zitadel sends mail, and whether the static admin token is set:

```json
{ "issuer": "https://auth.example.com", "client_id": "123456789012345678@rdeststream", "app_client_id": "123456789012345679@rdeststream", "email_enabled": true, "admin_token_enabled": false }
```

`app_client_id` is always present. It is `""` when `ZITADEL_APP_CLIENT_ID` or
`ZITADEL_ISSUER` is empty; the app then offers no login. Servers older than
this field do not return it. It is the client of the Android app's
application, whose redirect URIs are exactly
`pl.rdest.screenstream:/auth/callback/<host>` and
`pl.rdest.screenstream.dev:/auth/callback/<host>`, `<host>` being the key
of `PANEL_DOMAIN`'s host (section 1 of `docs/zitadel-app-login.md`); with
`PANEL_DOMAIN` given as an IPv6 address, only
`pl.rdest.screenstream:/auth/unused`, on which the app accepts no login.
The app keys its login on the address it logs in to, so the identity
provider of another deployment cannot complete it (OAuth mix-up); a login
through another name of the server fails at the identity provider, and to
a server given by an IPv6 address the app does not log in. App releases
from 1.15.0 need a server that registers the keyed URIs; earlier releases
use the bare `pl.rdest.screenstream:/auth` and
`pl.rdest.screenstream.dev:/auth`, which `bootstrap` removes when it
upgrades an installation. A Zitadel not managed by `bootstrap` needs the
two keyed URIs added by hand and the bare ones removed; on the bundled
Zitadel, URIs added by hand for other names vanish at the next `bootstrap`
run. The client is one native client
per server, without development mode or redirect URI patterns.

`email_enabled` (boolean) is `EMAIL_ENABLED` when that is `true` or
`false`, otherwise `true` exactly when `SMTP_HOST` is set. Without mail,
Zitadel accepts the calls that make it send an invitation and never
delivers it, so while `email_enabled` is `false` those calls answer
`503 email_unavailable`, message `e-mail is not configured on this server`:

- `POST /admin/users` with `"mode": "invite"` (password mode is unaffected)
- `POST /teams/{id}/invites`

Authentication and authorization keep precedence (`401`/`403`, and the
`404`/`403` team guards of `POST /teams/{id}/invites`); the `503` comes before
input validation (in `POST /admin/users` right after the body is decoded,
because the mode decides), any store write and any Zitadel call.
Organization invites (`/admin/invites`, `/public/invites/…`) do not depend on
it. Servers older than this field do not return it.

`admin_token_enabled` (boolean) is `true` when `ADMIN_TOKEN` is set; the
panel shows its token form only then. It tells anyone that the static
token is accepted, not its value. Servers older than this field do not
return it.

### GET /api/v1/app

Public. Metadata for the Android build offered for download, and what the installed app polls to
decide whether to offer an in-app update:

```json
{ "available": true, "version": "1.5.0", "version_code": 30, "size_bytes": 38391350, "sha256": "57da44…" }
```

`{ "available": false }` when no APK is configured.

### GET /api/v1/app/download

Public. The APK itself, as an attachment. GET only.

A response counts as one started download (`app_downloads_daily`, on the day
in `STATS_TZ` the request started) when its status is `200` or `206` and the
request has no `Range` header or its first range starts at byte 0
(`bytes=0-…`); later ranges and other statuses are not counted. An
interrupted download and every repeat from the same client count again (no
addresses are stored). The download is counted under the `version` and
`version_code` that `GET /app` reports at that moment (a code that cannot be
read from the APK is stored as 0 and reported as `null` by
`GET /admin/app-stats`), with `client` = `app` when the request carries a
valid `X-Rdest-Install-Id` and `other` otherwise (browsers, apps before
1.11.0); see "App identification headers" below.

### GET /api/v1/app/changelog

Public. Release notes the installed app shows as "what changes if I update". Newest first; the client
keeps the entries above its own `version_code` and picks a language from `notes`:

```json
{
  "entries": [
    {
      "version": "1.5.0",
      "version_code": 30,
      "date": "2026-09-23",
      "notes": { "pl": ["Przy dostępnej aktualizacji doszedł przycisk \"Pokaż zmiany\"."], "en": ["An available update now has a \"Show changes\" button."] }
    }
  ]
}
```

`404 changelog_unavailable` when no notes are published, which is also what every server older than
this endpoint answers; the app renders that as "this server publishes no change list", not an error.

The file is `CHANGELOG_PATH`, defaulting to `changelog.json` beside `APK_PATH` — the directory a
release is uploaded into. It is generated from the app repo's `CHANGELOG.md` by
`tools/changelog-json.py`. Entries without a positive `version_code` or without notes are dropped,
duplicate codes collapse to the first, and the list is capped at 50 entries. A file that fails to
parse leaves the previously served notes in place rather than emptying the list.

### GET /docs/integration, GET /docs/integration.md

Public. The third-party integration guide (contract v1 for apps that pair by
QR/PIN like the Android app), embedded from `docs/integration.md`:
`/docs/integration` renders it as HTML, `/docs/integration.md` returns the raw
Markdown (`text/markdown`). Both `Cache-Control: public, max-age=300`. GET only.

## Teams (Stage 3)

Teams are app-side: admins group streams into teams and add members by their
Zitadel user id (the JWT `sub`). Visibility rule, applied to `GET /streams`
and `POST /streams/{id}/playback`:

- **admin** (role or static token) — sees and can watch every stream;
- **non-admin** — sees/watches only streams whose `team_id` is one of their
  teams; streams with `team_id = NULL` are admin-only.

Membership grants viewing regardless of role. There is one per-team role,
`lead` (see "Team lead (requireUser)" below): a lead can manage their own
team's membership (add/remove plain members) and, since Phase 5, create,
launch (PIN + publish credentials), stop and toggle recording for their own
team's streams — without the global `admin` role. A lead still cannot touch
other teams, delete a stream, reassign a stream between teams, or
promote/demote leads — that stays admin-only via
`PATCH /api/v1/admin/teams/{id}/members/{sub}` and the `admin/streams`
endpoints below.

## Viewer endpoints (requireUser)

### GET /api/v1/me

Identity of the caller, for the SPA:

```json
{ "sub": "100000000000000001", "is_admin": false, "public_link_admin": false,
  "teams": [ { "id": "7c9e...", "name": "Team A", "color": "#3b82f6", "role": "member" } ] }
```

`teams` is always an array (possibly empty; the static `ADMIN_TOKEN` maps to
`{"sub": "static-admin", "is_admin": true, "public_link_admin": true, "teams": []}`).
`public_link_admin` is what the caller's public view links go by: `true`
only while the users cache records the caller as an administrator (or for
`ADMIN_TOKEN`). An `admin` role in the token without such a row (not
synced yet, or `ZITADEL_PROJECT_ID` unset, so no sync records the role)
gives `is_admin: true` and `public_link_admin: false`: the link then shows
only streams of teams the caller leads.

### GET /api/v1/streams

Stream list for viewers — **no publish credentials**, filtered by team
visibility (see above):

```json
{ "streams": [ {
  "id": "1e8e7c3a-....",
  "name": "Desk 1",
  "path": "s-7f3a2b",
  "online": false,
  "stop_reason": "device_stop",
  "stop_reason_at": "2026-07-22T12:34:50Z",
  "device": { "name": "Pixel 8", "last_seen_at": "2026-07-22T12:34:56Z" },
  "team": { "id": "7c9e...", "name": "Team A" }
} ] }
```

`online` is `true` when the path is live: MediaMTX reports it ready **and**
the publisher's byte counter advanced within the last 5 s. The counter is the
`bytesReceived` of the publisher session (from the session list matching the
path's `source.type`), or the path's own `bytesReceived` for source types
without a session list. A ready path whose publisher stopped sending goes
offline after 5 s. The sample (`MEDIAMTX_API_URL/v3/paths/list` plus the
needed session lists) is taken by a background loop every second, so the 5 s
are counted from the publisher's last growth, and is shared by every endpoint
that reports `online`; an endpoint samples on demand only when the last sample is
3 s old or more. A sample fails as a whole when the paths list or any session
list it needs cannot be fetched. After a failed sample the endpoint keeps
serving the last good one while it is at most 3 s old. Once the MediaMTX API has been unreachable
longer than that, the endpoint still returns `200` with all streams
`online: false` and `stop_reason: null` (the error is logged). `device` is `null` for unpaired
streams; `team` is `null` for unassigned streams (visible to admins only).

`stop_reason` (string or `null`) and `stop_reason_at` (RFC 3339 UTC, possibly
with fractional seconds, or `null`) tell why an offline stream is offline.
Both keys are always present:

- `online: true`, or MediaMTX unreachable → both `null`;
- a stored reason → that code and the time of the stop. Stored codes:
  `device_stop`, `panel_stop`, `system_stop`, `usb_grabber_lost`,
  `device_error` (reported by the device, see `POST /devices/me/stopped`) and
  `unpaired` (written by the server when the device is unpaired or replaced
  by a new pairing while publishing; a new pairing of an offline stream
  clears a stored `unpaired`);
- no stored reason, and the last publish is more than 10 s old →
  `"no_signal"`, `stop_reason_at` = when the server last saw the publisher's
  byte counter grow (sampled every second, so ±1 s), or `null` when unknown
  (no data since the server started, the last data is older than 24 h, or it
  predates the last publish);
- no stored reason and a publish within the last 10 s (the path is not yet
  counted live), or never published → both `null`.

Every authorized publish clears the stored reason. Clients should treat an
unknown code like `null`.

### POST /api/v1/streams/{id}/playback

Issues short-lived playback credentials (TTL 5 minutes):

```json
{
  "whep_url": "https://rtc.example.com/s-7f3a2b/whep",
  "username": "web",
  "password": "<unix expiry>.<signature>",
  "expires_at": "2026-07-22T12:39:56Z"
}
```

- `whep_url` = `PUBLIC_WHEP_BASE` + `/<path>/whep` (WHEP endpoint on MediaMTX).
- `password` is a stateless token: `<unix expiry>.<base64url
  HMAC-SHA256(PLAYBACK_SECRET, "<path>|<scope>|<unix expiry>")>`. Tokens
  carry a **scope**, `"all"` or `"live"` — this endpoint always issues
  `"all"` (the caller is an authenticated, team-visibility-checked viewer).
  `"all"` unlocks both live playback (the MediaMTX read hook) and the
  recordings media endpoint below; the public-view playback endpoint issues the
  narrower `"live"` scope instead (see "Public view links"), which unlocks
  live playback only. **The signed input changed to include the scope** —
  tokens issued before this change stop verifying at deploy, which is
  harmless given the 5-minute TTL.
- The pair is presented as HTTP Basic auth on the WHEP request; MediaMTX
  forwards it to the auth hook. The token is scoped to one path but works for
  **any** read protocol (WHEP, RTSP/RTSPS, and RTMP or SRT where enabled)
  until expiry.
- `404 stream_not_found` for unknown ids.
- `403 not_team_member` when a non-admin requests a stream outside their
  teams (including streams with no team).

### GET /api/v1/streams/{id}/thumbnail

requireUser + the same team-visibility rule as playback (`403
not_team_member`). Returns a single current frame of a **live** stream as
`image/jpeg` (~480 px wide, 16:9 of the source), captured server-side with
ffmpeg from the internal MediaMTX RTSP endpoint (`MEDIAMTX_RTSP_URL`,
default `rtsp://mediamtx:8554`, read as `web` with a playback token the
server mints for that path for each run).

- Frames are cached in memory per stream for ~8 s and captures are
  singleflighted — concurrent requests share one ffmpeg run (≤ 4 s exec
  timeout). At most `THUMBNAIL_MAX_CONCURRENT` (default 8) captures run at
  once across streams; a capture that finds no free slot within 4 s
  answers with the stream's last frame when it is under a minute old.
  A failed capture, or one that found no slot, is answered from memory for
  5 s. At most 32 requests per capture slot wait for captures; further
  ones get that last frame or `404` at once. A request whose client
  disconnects stops waiting; its capture still runs for the others. The
  server drops a stream's cached frame once nobody has asked for it for 5
  minutes (checked every 5 minutes, so within 10), unless a capture runs.
  Poll every ~10 s.
- `404 thumbnail_unavailable` — the stream is not live (`online: false`
  under the liveness rule of `GET /streams`), the frame grab failed, or no
  capture slot freed up in time (or too many requests wait) and there is no
  recent frame.
- `404 stream_not_found` for unknown ids.
- The response is `Cache-Control: no-store`; auth is the normal `Bearer`
  header (fetch it via JS and display through a Blob/object URL).

### GET /api/v1/streams/{id}/stats

requireUser + the same team-visibility rule as playback (`403
not_team_member`). Live metrics of one stream:

```json
{ "online": true, "uptime_seconds": 4312, "bitrate_kbps": 2481.7,
  "resolution": "1280x720", "viewers": 2, "tracks": ["H264"], "fps": 30 }
```

- `online` — the stream is live under the liveness rule of `GET /streams`
  (ready, and the publisher's counter advanced within 5 s), taken from the
  liveness snapshot alone. When `false` every other field is `null`. When the
  MediaMTX path lookup fails (or the path is not ready in it) while the
  snapshot says live, `online` stays `true` and every other field is `null`.
- `uptime_seconds` — now − `readyTime` from `/v3/paths/get/{path}`.
- `bitrate_kbps` — ingest rate derived from the `bytesReceived` delta
  between this call and the previous one (the server keeps one sample per
  path in memory). `null` on the first call after the stream comes up or
  after a publisher reconnect; poll twice to get a value.
- `resolution` — `WxH` of the first video track (size before rotation
  metadata), probed with ffprobe over the internal RTSP endpoint and cached
  per publisher for ~60 s, 15 s after a failed probe (shared with the
  thumbnail capture's RTSP source). The call never waits for ffprobe: `null`
  until the first probe of the current publisher has finished (a publisher
  reconnect drops the previous value), and after a failed probe. A size
  change without a reconnect shows after the next probe, up to 60 s later.
  At most 4 probes run at once per server; with more streams coming up
  together the later ones wait for a slot (each probe gives up after 4 s).
- `viewers` — number of MediaMTX readers on the path.
- `tracks` — track codecs from MediaMTX, e.g. `["H264"]`.
- `fps` — frame rate from the same probe: `avg_frame_rate` when it lies in
  1–120, else `r_frame_rate` in 1–120, else `null`; `null` whenever
  `resolution` is. A number, not rounded (`59.94005994005994` for
  60000/1001). Neither field is a frame count: a variable-rate libx264 test
  stream sending about 13 frames a second had `avg_frame_rate` 30/1.
- `404 stream_not_found` for unknown ids.
- `503 mtx_unavailable` — no liveness sample usable (the paths list or a
  needed session list cannot be fetched and the last good sample is older
  than 3 s); `online` is unknown, so no body with `online: false` is sent.

### GET /api/v1/streams/stats

requireUser. The same stats for every stream visible to the caller (the
`GET /streams` visibility rule), in one response keyed by stream id; the
streams list polls it instead of one request per card:

```json
{ "stats": { "7c9e...": { "online": true, "uptime_seconds": 4312, "bitrate_kbps": 2481.7,
                          "resolution": "1280x720", "viewers": 2, "tracks": ["H264"],
                          "fps": 30 } } }
```

- Every visible stream has an entry; the fields are as in
  `GET /streams/{id}/stats`. The details come from one MediaMTX path list;
  when it fails, live streams answer `online: true` with every other field
  `null`.
- `503 mtx_unavailable` — as in `GET /streams/{id}/stats`.

## Team lead (requireUser)

Self-service endpoints for **team leads** — members with `role: "lead"` in a
given team (set via `PATCH /api/v1/admin/teams/{id}/members/{sub}`, below).
Leadership is per-team and is **not** implied by the global `admin` role: an
admin who is not recorded as a lead of a team gets `403 not_team_lead` on
these endpoints for that team, exactly like any other authenticated user.
Every endpoint re-checks the caller's role in the specific `{id}` team; being
lead of one team grants nothing on another.

The stream-management endpoints below (`POST .../streams`,
`GET .../credentials`, `POST .../pins`, `POST .../stop`,
`DELETE .../streams/{sid}/device`, `PATCH .../streams/{sid}`,
`DELETE .../streams/{sid}`) additionally re-check
that `{sid}` is a stream whose `team_id` equals `{id}` — a stream that exists
but belongs to a **different** team answers `404 stream_not_found`, identical
to an unknown `sid`, so a lead can never learn whether a given id belongs to
another team. Both `{id}` and `{sid}` are validated as UUIDs first
(malformed → `404`). Reassigning a stream to a different team stays
admin-only (`PATCH /api/v1/admin/streams/{id}`).

### GET /api/v1/teams/{id}

Same response shape as `GET /api/v1/admin/teams/{id}`, minus `streams` and
minus each member's `added_by`:

```json
{
  "team": { "id": "7c9e...", "name": "Team A", "color": "#3b82f6", "created_at": "..." },
  "members": [ { "user_sub": "3089...", "display_name": "John Doe", "email": "john@example.com",
                 "role": "member", "added_at": "2026-08-01T09:00:00Z", "state": "active" } ]
}
```

- `404 team_not_found` — unknown/malformed team id.
- `403 not_team_lead` — caller is not a `lead` of this team.

### PUT /api/v1/teams/{id}/members

Adds one member. Request: `{ "user_sub": "<zitadel user id>" }` → `204`.

- The added role is **always** `"member"` — any `"role"` field in the body is
  ignored (a lead cannot mint another lead this way; use the admin PATCH
  endpoint below for that).
- `user_sub` must be an account in the local cache that is not deleted and
  that the caller invited (`invited_by` = the caller's sub, the same scope
  as `GET /api/v1/users` below); anything else is `404 unknown_user`. Unlike
  the admin add-member endpoint, there is **no `force` escape hatch** for
  leads, even if the body sets `"force": true`.
- `400 invalid_user_sub` — `user_sub` empty.
- `404 team_not_found`, `403 not_team_lead` (checked before the body is even
  validated).

### DELETE /api/v1/teams/{id}/members/{sub}

`204`. Removes a member.

- Removing a **non-member** is idempotent: `204`, and — unlike a real removal
  — **no audit entry is written** (nothing was mutated).
- Removing the team's **lead** (including the caller themselves) is refused:
  `403 cannot_remove_lead`. Leads can only be demoted via the admin PATCH
  endpoint.
- `404 team_not_found`, `403 not_team_lead`.

### GET /api/v1/users?q=&limit=

A minimal user picker for leads assembling a member list — **not** the admin
directory search. Gated on the caller leading **any** team (not necessarily
the one they're about to add to):

```json
{ "users": [ { "sub": "3089...", "display_name": "New Person", "email": "new@x" } ] }
```

- Only `state = "active"` users are ever returned (no inactive/deleted).
- Scoped to accounts the caller **personally invited**: only rows whose
  `invited_by` equals the caller's sub are returned. `invited_by` is set once,
  at account-creation time, on the two endpoints that create a brand-new
  account (`POST /admin/users` and `POST /teams/{id}/invites`) — see either
  for details. A lead never sees the whole directory here — not accounts a
  different lead invited, not accounts an admin created, and not
  legacy/synced-only accounts (`invited_by == ''`).
- Each entry carries **only** `sub`/`display_name`/`email` — no `state`,
  `is_admin`, `blocked`, `teams`, `username`, `synced_at` or `invited_by`.
- `limit` clamps to `[1, 50]`, default `20`.
- `403 not_team_lead` — caller does not lead any team.

### POST /api/v1/teams/{id}/invites

Invites a **brand-new** user straight into `{id}` — e-mail invite only,
unlike the admin `POST /admin/users` (no `mode`, no `password` field).
Request: `{ "email": "...", "display_name": "..." }` (`display_name`
optional). `201`:

```json
{ "sub": "100000000000000001", "email": "new@example.com", "display_name": "New Person",
  "invite_sent": true, "member_added": true }
```

- `400 invalid_email` — not a valid address (checked before the directory is
  ever called).
- `404 team_not_found`, `403 not_team_lead` — same guard order as every
  other lead endpoint.
- `503 email_unavailable` — `email_enabled` is `false` (see `GET /config`);
  answered right after the two guards above, before the body is read.
- `503 zitadel_write_unavailable` — no directory configured, or the
  service-user PAT lacks write access.
- The new account's local-cache `invited_by` is recorded as the inviting
  lead's sub — this is exactly what scopes it into that lead's own picker
  (`GET /api/v1/users` above).
- `409 email_taken`, `502 zitadel_unavailable` — same Zitadel error mapping
  as `POST /admin/users`.
- `429 rate_limited` — the caller has sent `LEAD_INVITES_PER_DAY` invitations
  (default 100) in the last 24 hours, whatever their outcome (`email_taken`
  included); counted in memory per lead, checked after the e-mail is
  validated and before the directory is called. `0` lifts the limit.
- `"invite_sent": false` — Zitadel refused the invite-code request; the
  account exists regardless and a warning is logged server-side, same as the
  admin endpoint. `true` only means Zitadel accepted that request: delivery
  is asynchronous and not confirmed.
- Zitadel account creation is the point of no return: if adding the new user
  to `{id}` then fails (e.g. the team was deleted concurrently), the request
  still answers `201` with `"member_added": false` — the account exists
  either way, only the membership write didn't land.
- Audited as **two** entries, in order: `user.invite` (details `{email,
  invite_sent, team_id}`) and — only when the membership write succeeded —
  `team.member.add` (details `{team_id, "role": "member"}`).

### POST /api/v1/teams/{id}/streams

Creates a stream **already assigned** to `{id}`. Same validation as
`POST /admin/streams` (`name` required, `kind` is `"device"` (default) or
`"external"`), and the same path/publish-credential generation (retried on
the rare collision). `201` with the full stream object **plus** `"team":
{"id", "name", "color"}` (same shape as the admin `PATCH` response):

```json
{ "id": "1e8e...", "name": "Desk 1", "path": "s-7f3a2b", "kind": "device",
  "publish_username": "s-7f3a2b", "publish_password": "...", "rtsp_url": "...",
  "record_enabled": false,
  "team": { "id": "7c9e...", "name": "Team A", "color": "#3b82f6" } }
```

- `400 invalid_name`, `400 invalid_kind` — same rules as the admin endpoint.
- `404 team_not_found`, `403 not_team_lead`.
- `409 stream_limit_reached` — the team already has
  `LEAD_MAX_STREAMS_PER_TEAM` streams (default 50; every stream of the team
  counts, also those an admin assigned). Admins are not limited. `0` lifts
  the limit.
- Audited as `stream.create` (see the catalogue below) — same action as the
  admin endpoint, with `team_id` added to `details`.

### GET /api/v1/teams/{id}/streams/{sid}/credentials

Parity with `GET /admin/streams/{id}/credentials`: the full stream object
including publish credentials and ingest URLs. Not audited (reads never are).

- `404 team_not_found`, `403 not_team_lead`, `404 stream_not_found` (unknown
  `sid`, or one belonging to a different team).

### POST /api/v1/teams/{id}/streams/{sid}/pins

Parity with `POST /admin/streams/{id}/pins`: generates a new one-time PIN,
TTL 10 minutes. `201` → `{ "pin": "483920", "expires_at": "..." }`.
Audited as `pin.create`.

### POST /api/v1/teams/{id}/streams/{sid}/stop

Parity with `POST /admin/streams/{id}/stop`: stamps the paired device's
`stop_requested_at`. `204`; `409 no_device` when the stream has no paired
device to stop. Audited as `stream.stop` (only on the `204` path — a `409`
mutates nothing).

### DELETE /api/v1/teams/{id}/streams/{sid}/device

Parity with `DELETE /admin/devices/{id}`, addressed by stream: in one
transaction the stream's paired device is deleted (its token gets `401` on
the next request), the stream's publish password rotated and its stop
reason set to `unpaired`; the stream's open session is closed with
`end_reason` = `unpaired`. The publisher session created before the call is
kicked in the background, as after `POST /devices/pair`. `204`.

- `404 team_not_found`, `403 not_team_lead`, `404 stream_not_found` (unknown
  `sid`, or one belonging to a different team).
- `404 device_not_found` — the stream has no paired device; nothing changes.
- Audited as `device.unpair` (target = device id).

### PATCH /api/v1/teams/{id}/streams/{sid}

Toggles recording — the **only** field a lead may change here (unlike the
admin `PATCH`, there is no `team_id` or `comment`). Request:
`{ "record_enabled": true | false }`; the field is required —
`400 invalid_request` if absent. `200` with the full stream object plus
`"team"`, same shape as the create endpoint above. The change is pushed to
MediaMTX through the reconciler, same as the admin toggle. Audited as
`stream.record`.

- `409 recording_limit_reached` — switching on, while the team already has
  `LEAD_MAX_RECORDING_STREAMS_PER_TEAM` streams with recording on (default
  50). Switching off, and a stream already recording, are never refused;
  the admin `PATCH` is not limited, the device's `PUT
  /devices/me/recording` is limited the same way. `0` lifts the limit.
- `409 recording_paused` — switching on while the server keeps recording
  off because the recordings volume has less than `RECORDINGS_MIN_FREE_MB`
  free.

While that pause lasts, the stream objects of the lead endpoints (create,
credentials, this `PATCH`) carry `record_enabled: false`; the admin
endpoints carry the stored flag, and `GET /admin/stats` reports the pause.

### DELETE /api/v1/teams/{id}/streams/{sid}

Parity with `DELETE /admin/streams/{id}`: same cascade (pins, devices and
recording labels of the stream are deleted) and the same MediaMTX reconcile
kick (drops the stream's recording path config, if any). `204`.

- `404 team_not_found`, `403 not_team_lead`, `404 stream_not_found` (unknown
  `sid`, or one belonging to a different team — same guard order and
  indistinguishability as every other endpoint in this section).
- Audited as `stream.delete` (see the catalogue below), same shape as the
  admin endpoint.
- Same effect on usage statistics as the admin endpoint (`stream_deleted`).

## Views (Stage 4, requireUser)

Saved multi-stream grid views. A view's **write access is private to its
owner**: the owner is the JWT `sub` (the static `ADMIN_TOKEN` owns its views
under the synthetic sub `static-admin`). `PUT`/`DELETE /views/{id}` and the
shares endpoints are owner-scoped — someone else's view (even for admins)
answers `404 view_not_found`, never 403; there is **no admin override**,
sharing (like ownership) is entirely explicit.

A view can additionally be **shared read-only with whole teams** (Stage 6):
the owner picks teams via `PUT /views/{id}/shares`, and every member of a
sharing team can then `GET /views/{id}` (never write it). This is the only
way another user's view becomes visible to you — admins get no automatic
visibility into other people's saved views.

A view stores an ordered list of stream ids (`position` = order of
`stream_ids` in the request). Playback stays per-stream via
`POST /streams/{id}/playback` (which keeps enforcing team access).

### GET /api/v1/views

The caller's own views, plus views shared to them:

```json
{ "views": [ { "id": "f0a1...", "name": "All desks",
  "stream_count": 4, "created_at": "2026-07-23T10:00:00Z" } ],
  "shared": [ { "id": "a1b2...", "name": "Team B", "stream_count": 3,
    "created_at": "2026-07-20T09:00:00Z", "owner_name": "John Kirby",
    "teams": [ { "id": "9c1e...", "name": "Team B", "color": "#3b82f6" } ] } ] }
```

- `views` — unchanged: the caller's own views, as before.
- `shared` — views owned by someone else and shared to at least one team
  the caller belongs to. `owner_name` comes from the users cache (`''` if
  unknown). `teams` lists only the sharing teams **the caller belongs to**
  (not every team the view happens to be shared with) — a view shared via
  two of the caller's teams still appears once, with both teams listed.

### POST /api/v1/views

Request: `{ "name": "All desks", "stream_ids": ["<uuid>", ...] }` →
`201` with the view object (`{id, name, stream_count, created_at}`).

Validation:

- `400 invalid_name` — empty (or whitespace-only) name or longer than 100
  characters (after trimming);
- `400 invalid_streams` — fewer than 1 or more than 16 stream ids,
  malformed uuids, or duplicates;
- `400 stream_not_visible` — a stream does not exist or is not visible to
  the caller under the team rules (admin: all streams; member: streams of
  their teams; unassigned streams are admin-only). The message names the
  offending id.

### GET /api/v1/views/{id}

Accessible to the owner, or to any member of a team the view is shared
with (read-only):

```json
{ "id": "f0a1...", "name": "All desks",
  "editable": true, "owner_name": "",
  "streams": [
    { "id": "1e8e...", "name": "Desk 1", "kind": "device", "comment": "", "path": "s-7f3a2b",
      "online": true, "stop_reason": null, "stop_reason_at": null,
      "accessible": true, "width": 1920, "height": 1080, "fps": 30 },
    { "id": "9b2c...", "name": "", "online": false,
      "stop_reason": null, "stop_reason_at": null, "accessible": false,
      "width": null, "height": null, "fps": null }
  ] }
```

- `editable` — `true` only for the owner; a shared recipient always gets
  `false` (the view stays read-only for them; `PUT`/`DELETE` still 404).
- `owner_name` — the owner's display name from the users cache (`''` if
  unknown or unset). Populated for the owner too (their own name, or `''`).
- `streams` come back in position order.
- `accessible: false` (with `name` empty, `kind`, `comment` and `path`
  omitted, `online: false` and both stop fields `null`, whatever the
  stream's state) marks
  streams the **caller's own** team access no longer covers — e.g. the
  stream moved to a team the caller does not belong to, independent of
  view sharing. This is what makes a shared recipient see only the
  streams their own teams can reach, even inside someone else's view.
  Deleted streams drop out of the view entirely (cascade).
- `online`, `stop_reason` and `stop_reason_at` work like in `GET /streams`
  (liveness; MediaMTX API errors degrade to `false` and `null`).
- `width`, `height`, `fps` — set only on an entry with `accessible: true`
  and `online: true`: the two numbers of `resolution` and the `fps` of
  `GET /streams/{id}/stats`, from the same ffprobe cache. The read never
  waits for ffprobe: each is `null` until the first probe of the stream's
  current publisher has finished, and after a failed probe; the read that
  finds no current probe starts one in the background. Every other entry has all three
  `null`, and its read starts no probe.
- `404 view_not_found` — unknown id, a view owned by someone else that
  isn't shared with any of the caller's teams, or a view that was shared
  but has since been unshared.

### PUT /api/v1/views/{id}

Owner only. Request: `{ "name": "...", "stream_ids": [...] }` — both fields
optional; omitted fields stay unchanged. Same validation as create. `200`
with the updated view object (`{id, name, stream_count, created_at}`).
`404 view_not_found` as above (a shared recipient gets 404 here too — read
access does not imply write access).

### DELETE /api/v1/views/{id}

Owner only. `204`. The stream links are deleted with the view; streams
themselves are untouched. `404 view_not_found` as above.

### GET /api/v1/views/{id}/shares

Owner only → `404 view_not_found` for anyone else (a recipient checks
their own access via `GET /views/{id}` instead).

```json
{ "teams": [ { "id": "9c1e...", "name": "Team B", "color": "#3b82f6" } ] }
```

### PUT /api/v1/views/{id}/shares

Owner only. Request: `{ "team_ids": ["<uuid>", ...] }` — **replaces** the
full share set (an empty array unshares the view from everyone). `200`
with the state after, same shape as the GET above.

Validation:

- `400 invalid_team_id` — a `team_ids` entry is not a well-formed uuid;
- `403 not_team_member` — a non-admin caller is *adding* a team they are
  not themselves a member of. The membership check only applies to newly
  added ids: keeping (or dropping) a team already in the current share set
  is always allowed, even one the caller has since left — so an owner who
  left a team the view was shared to can still manage that view's sharing
  (they just can't newly add teams they don't belong to). Admins may add
  any existing team;
- `404 team_not_found` — a referenced team does not exist;
- `404 view_not_found` — unknown id, or a view owned by someone else (no
  admin override, matching `PUT`/`DELETE /views/{id}`).

No audit entry is written for share changes — this is an end-user action
on the caller's own view, not an admin mutation.

## Public view links

A view's owner may additionally publish it as a **password-protected public
link**: an unguessable slug (`GET /p/{slug}` in the SPA) that anonymous
visitors — no Zitadel account, no bearer token — can open after entering the
password. This is separate from team sharing above (which is read-only but
still requires a Zitadel identity); a public link needs neither.

**Publishing is role-gated**, unlike every other `/views/{id}` endpoint:
the caller must both **own** the view (checked first — a non-owner always
gets `404 view_not_found`, never `403`, so the id's existence is never
leaked) **and** hold the admin role or lead at least one team
(`claims.IsAdmin() || IsLeadOfAnyTeam`). An ordinary member who owns a saved
view cannot expose it publicly, even to themself.

A view has **at most one** public link. Publishing again rotates it — a
fresh random slug and a re-hashed password — and the previous slug stops
resolving immediately (existing visitor sessions for it lapse the next time
they hit a session-gated endpoint).

Public links are **live-only**: there is no public recordings endpoint, and
no audit entries are written for public reads or sessions (only publish and
unpublish, both admin-style mutations on the owner's side, are audited).
This is also enforced at the token level, not just by omission: the
playback token this feature issues is scope `"live"` and is rejected by the
recordings media endpoint even if presented there directly (see "scope" under `POST
/streams/{id}/playback` above).

A link stops working — `404 view_not_found`, identical to an unpublished
one — the moment its **owner** is no longer a live, active account
(deactivated, deleted, or blocked). This is checked on every session-gated
request, not just at publish time, so disabling an account immediately cuts
off anything they had published, without needing a separate cleanup step. A
link published with the static `ADMIN_TOKEN` (owner `static-admin`) works
only while `ADMIN_TOKEN` is set.

### PUT /api/v1/views/{id}/public (requireUser)

Request: `{ "password": "..." }`. Response `200`:

```json
{ "slug": "aZ3f...32 chars...", "url": "/p/aZ3f..." }
```

- `400 invalid_password` — shorter than 8 characters, or longer than 72
  bytes (bcrypt's hard input limit — rejected explicitly here instead of
  failing with a 500 once it hits `bcrypt.GenerateFromPassword`);
- `404 view_not_found` — unknown id, or the caller does not own the view;
- `403 not_publisher` — the caller owns the view but is neither an admin nor
  a lead of any team (checked *after* ownership, so this can only ever be
  seen by the actual owner);
- audit `view.publish` (target = view id, `{"name"}`).

The password is hashed with bcrypt (`DefaultCost`) before storage; the slug
is 32 random URL-safe characters (`auth.NewPublicSlug`), generated fresh on
every publish/rotate.

### GET /api/v1/views/{id}/public (requireUser)

Owner-only (`404 view_not_found` otherwise), **no role gate** — checking
whether your own view happens to be published needs no special privilege.

```json
{ "published": true, "slug": "aZ3f...", "url": "/p/aZ3f..." }
```

`published: false` comes with `slug`/`url` both `""`.

### DELETE /api/v1/views/{id}/public (requireUser)

Owner + role gate, same as `PUT` above. `204` on success; `404
view_not_found` when the view has no link, does not exist, or is not the
caller's. Audit `view.unpublish` (target = view id, `{"name"}`).

### POST /api/v1/public/views/{slug}/session (no auth)

The password check. Request: `{ "password": "..." }`.

Brute-force guards, all answering `429 rate_limited` with a `Retry-After`
matching the guard's own window. A client bucket is an IPv4 address or an
IPv6 /64 (`TRUSTED_PROXIES`, below, decides what the client address is):

- more than 10 attempts/minute from the same client bucket (a limiter
  dedicated to this endpoint, independent of the global throttle, which
  still also applies) — `Retry-After: 60`;
- after 20 **wrong-password** attempts against the same slug from the same
  client bucket, that bucket is refused for this slug — `Retry-After: 900`;
- after 500 wrong-password attempts against the same slug from all clients
  together, every client is refused for this slug — `Retry-After: 900`.

Each count runs in a 15-minute window that opens at its first failure and
then starts over, so across the end of one window and the start of the next
up to twice as many attempts get checked within a short time. The caps are
checked before the password, so attempts already past the check when a cap
is reached are still checked.

The slug circulates by design, so a per-slug cap alone would let anyone who
saw the link lock its audience out; per client bucket that takes 25
buckets, and the per-slug ceiling still bounds a distributed guesser. Only
failed password checks count (an unknown slug or a malformed request body
does not); a correct password clears the caller's own per-bucket count,
never the per-slug one.

Then:
- `404 view_not_found` — unknown or unpublished slug;
- `401 invalid_password` — wrong password;
- `204` on success, with `Set-Cookie: pv_session_<slug>=<token>` —
  `HttpOnly`, `Secure`, `SameSite=Lax`, `Path=/api/v1/public/views/<slug>`,
  `Max-Age` 12 hours. The token is an HMAC over the slug and an expiry,
  keyed with a key derived from `PLAYBACK_SECRET` (HKDF-SHA256, see
  `internal/auth/publicview.go`), so it never verifies as a playback token
  and no server-side session state is kept; the cookie *is* the session and
  simply stops verifying after 12 hours. A cookie keyed with
  `PLAYBACK_SECRET` itself, issued by an earlier release, is accepted until
  its own expiry if that falls within 12 hours of the server's start.

Every other public endpoint below requires this cookie (`401
session_required` when missing, malformed, expired, or issued for a slug
that has since been unpublished/rotated).

### GET /api/v1/public/views/{slug} (session-gated)

```json
{ "name": "All desks",
  "streams": [
    { "id": "1e8e...", "name": "Desk 1", "kind": "device", "comment": "",
      "path": "s-7f3a2b", "online": false, "stop_reason": "no_signal",
      "stop_reason_at": null, "accessible": true },
    { "id": "9b2c...", "name": "",
      "online": false, "stop_reason": null, "stop_reason_at": null,
      "accessible": false }
  ] }
```

Same per-stream shape as the authenticated `GET /views/{id}`, without
`width`, `height` and `fps` — **and** `accessible` is computed against the
**view owner's** team access, not the (anonymous) visitor's: a stream is
accessible when the owner is an admin (from the local users cache; an owner
with no cache row counts as non-admin), or otherwise when the owner is the
**lead** of the stream's team (plain membership is not enough). An
inaccessible entry has the shape it has in `GET /views/{id}` without the
width, height and fps fields: its id, `accessible: false`, `name: ""`,
`online: false` and null stop fields.
`owner_name`, `editable` and team ids are never exposed to public visitors.

### POST /api/v1/public/views/{slug}/streams/{sid}/playback (session-gated)

Issues the same short-lived (5 min) WHEP playback credentials as the
authenticated `POST /streams/{id}/playback` — identical response shape
(`whep_url`, `username`, `password`, `expires_at`). `404 stream_not_found`
when `sid` is not part of the view, or fails the owner-access check above
(the two cases are indistinguishable on purpose, same convention as every
other stream-visibility check in this API).

## Restream

One **read key per stream** lets anyone holding it watch that stream
**live** outside the panel: an `<iframe>` on any website
(`/embed/{path}?key=<key>` in the SPA), VLC (RTSP/RTSPS), a custom WebRTC
player (WHEP with HTTP Basic auth), SRT or RTMP. No HLS. The key **never**
opens recordings and **never** allows publishing.

- The key is 24 alphanumerics (same generator as publish passwords),
  stored encrypted (the panel shows it again; `docs/security.md`,
  "Credentials at rest"). `""` = disabled. The read username is the constant
  `restream`, shared by every stream; embed pages read as `embed`.
- Disabling or rotating takes effect for **new** connections at once, and
  the server kicks the sessions that read with the previous key (users
  `restream` and `embed`; bounds under `POST …/restream/rotate`); panel
  viewers (`web`) keep playing. An embed page that is already open cannot reconnect: its token
  is signed with a secret derived from the current key.
- The SPA builds the embed link and the `<iframe>` code from
  `window.location.origin`; the server does not return them.

Restream object (admin and team-lead endpoints):

```json
{
  "enabled": true,
  "path": "s-7f3a2b",
  "username": "restream",
  "key": "KEY",
  "rtsp_url": "rtsp://restream:KEY@stream.example.com:8554/s-7f3a2b",
  "rtsps_url": "rtsps://restream:KEY@stream.example.com:8322/s-7f3a2b",
  "whep_url": "https://rtc.example.com/s-7f3a2b/whep",
  "srt_url": "srt://stream.example.com:8890?streamid=read:s-7f3a2b:restream:KEY",
  "rtmp_url": "rtmp://stream.example.com:1935/s-7f3a2b?user=restream&pass=KEY"
}
```

With `enabled: false` every field except `enabled` and `path` is `""`.
`rtsps_url` is also `""` when the instance offers no RTSPS
(`PUBLIC_RTSP_TLS=false`), and `srt_url` / `rtmp_url` when the instance does
not serve SRT / RTMP (`PUBLIC_SRT_ENABLED` / `PUBLIC_RTMP_ENABLED`, default
`false`). `whep_url` uses `PUBLIC_WHEP_BASE`; RTSP/SRT/RTMP
hosts and ports come from the same settings as the stream object.

### GET /api/v1/admin/streams/{id}/restream (requireAdmin)

`200` restream object; `404 stream_not_found`. Not audited.

### PUT /api/v1/admin/streams/{id}/restream (requireAdmin)

Body `{"enabled": true|false}`. `200` restream object.

- Enabling a disabled stream generates a new key (`stream.restream.enable`).
- Disabling clears the key (`stream.restream.disable`).
- Asking for the current state changes nothing (same key) and is **not**
  audited.
- `400 invalid_json` (not JSON, or `enabled` missing, `null` or not a
  boolean), `404 stream_not_found`.

### POST /api/v1/admin/streams/{id}/restream/rotate (requireAdmin)

`200` restream object with a new key (`stream.restream.rotate`).
`409 restream_disabled` when restream is off, `404 stream_not_found`.

Rotating and disabling end the sessions reading with the previous key: in
the background, once the new key is stored, the server kicks every reader of
the path that authenticated as `restream` or `embed` before that, over
RTSP/RTSPS, WebRTC, RTMP and SRT (HLS and MoQ are off in MediaMTX). Readers
present at the change go in the first round, right after it (while
MediaMTX's API fails, retried every 0.5 s for up to 30 s, then logged as an
error and left); one that
authenticated with the old key just before the change and joins the path
within 15 s of it (30 s while MediaMTX's API fails) goes within 3 s of
joining; later ones are not kicked. Panel viewers (`web`) are not touched.

### GET|PUT /api/v1/teams/{id}/streams/{sid}/restream, POST …/restream/rotate (requireUser, team lead)

Parity with the three admin endpoints: same bodies, codes and audit actions
(actor = the lead), plus the shared team-lead fence: `404 team_not_found`,
`403 not_team_lead` (also for admins without the lead role in that team) and
`404 stream_not_found` (unknown `sid`, or a stream of another team).

### POST /api/v1/public/restream/{path}/playback (no auth)

Used by the embed page. Body `{"key": "KEY"}` — the key travels in the body,
never in the URL, so it does not reach access logs. Surrounding whitespace
around the key is ignored.

`200`:

```json
{ "name": "Desk 1", "kind": "device", "online": true,
  "stop_reason": null, "stop_reason_at": null,
  "whep_url": "https://rtc.example.com/s-7f3a2b/whep",
  "username": "embed", "password": "<live token, 5 min>",
  "expires_at": "2026-10-01T12:39:56Z" }
```

Present `username` and `password` as returned. `username` was `"web"`
before the restream key change started ending embed sessions; a client
that sent the fixed `"web"` with such a token gets `401` at the WHEP
request.

The token is a `"live"`-scope playback token (5 min TTL) like the one the
public-view player gets, but it is signed with
`auth.RestreamPlaybackSecret(PLAYBACK_SECRET, key)` instead of
`PLAYBACK_SECRET`, so it stops verifying as soon as the key is disabled or
rotated; `online`, `stop_reason` and `stop_reason_at` work like in
`GET /streams` (MediaMTX unreachable → `false` and `null`). `kind` is the
stream kind, `"device"` or `"external"`.

- `404 stream_not_found` — **identical** for a path that does not match
  `^s-(?:[0-9a-f]{6}|[0-9a-f]{12})$` (checked before the DB; new streams get
  12 hex digits, earlier ones keep 6), an unknown path, a disabled
  stream and a wrong key. The key comparison is constant-time.
- `400 invalid_json`.
- `429 rate_limited` — 60 requests/min per client bucket (an IPv4 address
  or an IPv6 /64; `Retry-After: 60`), checked before anything else. There is
  deliberately no per-path lockout: the path is public in every embedding
  page, so a lockout would let anyone cut off a stream's viewers, and the
  24-character random key cannot be guessed within the per-bucket limit.
- `503 busy` (`Retry-After: 1`) — no database slot of the public restream
  routes freed up within 2 s, or the stop state read took longer than 5 s
  (slot wait included; logged as a warning with its cause). One public
  client address holds at most half of the slots (at least one, so with a
  one-slot gate it holds the whole gate); private addresses (usually a
  proxy) share them all. No slot is held while the server waits for
  MediaMTX.
- Not audited.

### POST /api/v1/public/restream/{path}/status (no auth)

Lightweight poll for the embed page. Same body (`{"key": "KEY"}`) and same
path/key verification as `…/playback`, but no token is issued. The embed
polls it while the stream is offline and also while it plays (server
verdict, every 3 s ±20 %, about 20 requests/min per live embed in a visible
tab), so the 600/min per-bucket limit below covers about 30 live embeds per
client bucket.

A request with the key a path's answer was read under is answered without
the database while that key was read less than 1 s before the request
arrived: a key disabled or rotated, a deleted stream or a change of the
stop fields shows up to 1 s later, and the old key is answered for that
long. `online` comes from the shared MediaMTX snapshot, which may be up to
3 s old when the answer is read, so a change of it can show later than
that. A new key and any other key are checked against the database at
once.

`200`:

```json
{ "kind": "device", "online": false,
  "stop_reason": "device_stop", "stop_reason_at": "2026-11-25T12:34:56Z" }
```

`stop_reason` and `stop_reason_at` follow `GET /streams` (`online: true` or
MediaMTX unreachable → both `null`); `kind` as in `…/playback`.

- `404 stream_not_found` — byte-identical to the `…/playback` 404.
- `400 invalid_json`.
- `429 rate_limited` — 600 requests/min per client bucket (`Retry-After:
  60`), shared by the offline and the live poll, a limiter separate from the
  60/min on `…/playback`: polling never consumes the playback token budget.
  This route is outside the global limiter (`RATE_LIMIT_PER_MIN`), so many
  embeds behind one address do not throttle the rest of the panel; its own
  600/min is its only limit.
- Like `…/playback`, it tells a right key from a wrong one, so it is a second
  key oracle at 600/min per client bucket. The 24-character random key
  (~143 bits) stays unguessable at that rate.
- `503 busy` — as in `…/playback`.
- Not audited.

## Organization invites

An admin issues a **single-use link valid for 24 h**; its holder registers an
account (own password; the bundled stack's login asks for the e-mailed
verification code at the first login only while `SMTP_HOST` is set, an
external Zitadel's login decides for itself, see `docs/zitadel.md` §8) and a
brand-new team they immediately lead (`team_members.role = 'lead'`,
`added_by` = the issuing admin). "Organization" is just a team — there is
one Zitadel organization for the whole instance.

The server sends no e-mail for these endpoints, so they work whatever
`email_enabled` says. Registration asks Zitadel to mail a verification
code; without an SMTP provider none arrives, and the bundled stack's login
does not ask for it (no `SMTP_HOST`).

Invite object (admin endpoints):

```json
{
  "id": "…", "note": "Company X", "status": "pending",
  "token": "…",
  "created_by": "3089…", "created_by_name": "John Kirby",
  "created_at": "…", "expires_at": "…",
  "used_at": null, "used_by_sub": "",
  "team": null
}
```

- `status`: `pending` | `used` | `expired` | `revoked` (derived: `used_at`
  set → used; else `revoked_at` set → revoked; else `expires_at` passed →
  expired; else pending).
- `token` is present **only while `status == "pending"`** (the link can still
  be copied) and its stored copy opens with the current `PLAYBACK_SECRET`.
  After a change of that secret a pending invite has no `token`, and its
  link still registers until it is revoked or expires. The SPA builds the
  link as `<origin>/invite/<token>`.
- `team` is `{"id", "name"}` once redeemed and `null` again if that team was
  deleted (`used` status is kept as history).
- `created_by_name` comes from the local users cache (`""` when unknown).

### POST /api/v1/admin/invites

Body `{"note": ""}` — optional label for the admin's own list (trimmed, at
most 120 characters → `400 invalid_note`); an empty body is fine. `201` with
the invite object (incl. `token`). `expires_at = now + 24h`. Audit
`invite.create` (target = invite id, `{"note", "expires_at"}`).

### GET /api/v1/admin/invites

`200 {"invites": [...]}` — newest first, at most 100.

### DELETE /api/v1/admin/invites/{id}

Revokes a **pending** invite (`revoked_at = now`) → `200` with the object
(`status: "revoked"`, no `token`). `404 invite_not_found` (unknown or
non-UUID id), `409 invite_not_pending` for used/expired/revoked ones — those
stay listed as history. Audit `invite.revoke` (target = invite id, `{}`).

### GET /api/v1/public/invites/{token} (no auth)

For the registration page. `200 {"expires_at": "…"}` while pending — the note is **not** exposed.
Otherwise `410 invite_expired` / `410 invite_used` /
`410 invite_revoked`; `404 invite_not_found` for an unknown or malformed
token (must match `^[A-Za-z0-9_-]{43}$`).

### POST /api/v1/public/invites/{token}/register (no auth)

Throttle: 5 attempts / minute per client bucket (an IPv4 address or an IPv6
/64; `429 rate_limited`, `Retry-After: 60`), on top of the global limiter.

Request:

```json
{"email": "…", "display_name": "…", "password": "…", "team_name": "…", "team_color": "#3b82f6"}
```

Validation, in order (after `TrimSpace`): invite status as in `GET` above;
`400 invalid_email`; `400 invalid_display_name` (1–80 chars);
`400 invalid_password` (< 8 chars — Zitadel's policy is the real gate);
`400 invalid_team_name` (1–80 chars); `400 invalid_team_color` (`#rrggbb`,
required; stored lower-case); then `503 zitadel_write_unavailable` when the
directory is not configured; then `429 email_attempts_exhausted` when this
invite has already answered `409 email_taken` 5 times (counted in the
database, from any address; an attempt in flight holds one of the 5 until
Zitadel answers, and any answer but `email_taken` gives it back, also when
the 15 s redemption deadline passed; a server stopped in the middle of an
attempt, or a release the database fails (logged), keeps the slot). The invite stays pending; only a new invite
helps.

Execution is one DB transaction (`store.RedeemOrgInvite`): lock the invite
(`FOR UPDATE`, so a second concurrent use gets `410 invite_used`), insert the
team (`409 team_name_taken` **before** any Zitadel call), create the Zitadel
account (`POST /v2/users/human` with the user's own password,
`changeRequired: false`, and `email.sendCode: {}` so Zitadel mails the
verification code), insert the lead membership, mark the invite used,
commit. Any Zitadel failure rolls the team back: `409 email_taken`,
`400 password_policy` (Zitadel's message), `503 zitadel_write_unavailable`,
`502 zitadel_unavailable`. The only non-atomic case is a DB failure *after*
the account was created: `500 internal_error` plus a server log line
`orphan zitadel account` with the sub, for manual repair.

Success `201`:

```json
{"email": "…", "display_name": "…", "team_id": "…", "team_name": "…"}
```

After the commit the users cache gets the row (`invited_by` = the issuing
admin, best-effort) and two audit entries are written with **the new user's
sub as actor**: `invite.redeem` (target = invite id, `{"email", "team_id",
"team_name"}`) and `team.create` (target = team id, `{"name", "invite_id"}`).
The password is never logged or audited. The user then logs in at the
normal login page. On the bundled stack, whose login UI runs with
`EMAIL_VERIFICATION=true` while `SMTP_HOST` is set, that first login asks
for the e-mailed code; with an external Zitadel it depends on that
instance's login (`docs/zitadel.md` §8).

## Recordings (Stage 5)

Per-stream recording is an admin toggle (`record_enabled`, default off) —
see `PATCH /admin/streams/{id}`. Recording itself happens in MediaMTX
(fMP4 segments under the `recordings` volume, segment length 1 h, retention
30 days / `recordDeleteAfter: 720h`). The server keeps MediaMTX's per-path
configs in sync through its control API (`/v3/config/paths/add|patch|delete`)
— on every toggle, on startup and periodically, because those API changes
live only in MediaMTX's memory. The MediaMTX playback server (`:9996`) is
**not** exposed; the listing proxies it, and the media endpoint uses it only as a fallback.

### GET /api/v1/streams/{id}/recordings

requireUser + the same team-visibility rule as live playback (`403
not_team_member`). Recordings of the stream, newest first:

```json
{ "recordings": [
  { "source": "server", "start": "2026-07-23T13:36:25.506595Z", "duration_seconds": 1817.04,
    "name": "Morning test", "size_bytes": 148897792,
    "piece_count": 3, "end": "2026-07-23T14:08:02.120313Z", "in_progress": false },
  { "source": "app", "id": "<upload uuid>", "device_name": "Pixel 8",
    "start": "2026-07-23T11:00:00Z", "duration_seconds": 600.021,
    "name": null, "size_bytes": 512345678 }
] }
```

- `source` is `"server"` for a recording made by MediaMTX and `"app"` for
  a file uploaded by the Android app (see "Device endpoints"). Only complete
  uploads are listed. App items add `id` (the upload id, used by the media,
  label and delete endpoints below) and `device_name` (the name of the
  device that sent it, `""` when unknown); server items have neither key,
  and app items have none of `piece_count`, `end` and `in_progress`.
  For an app item `start` is the recording start sent by the app in UTC,
  `duration_seconds` the duration read from the file, `size_bytes` the file
  size (never `null`) and `name` the label set by
  `PUT /admin/streams/{id}/uploads/{uid}/label`. Server and app items are
  sorted together by `start`, newest first.

- A server item is one recording: consecutive pieces of the stream joined
  together. A piece is one entry of the MediaMTX playback `/list` (one
  publisher session, possibly several segment files). The next piece joins
  the recording when all of these hold:
  - the gap from the end of the previous piece to its start is at most
    `RECORDING_JOIN_MAX_GAP` (default `10m`; a negative gap counts as 0);
  - no switch-off of recording (`record_enabled` set to false, logged by the
    server since migration 0021) lies after the previous piece's start and
    at or before its start;
  - it has the same tracks (count, IDs, time scales, codecs) as the
    recording's first piece, and under `RECORDING_JOIN_PARAMS=identical`
    also byte-identical codec parameters; under `same-codec` (the default)
    the parameters of video tracks (picture size) may differ, those of
    other tracks may not;
  - the recording stays within 3840 MiB of files and 200 pieces.

  A piece without a video sample is left out: not listed, in no recording,
  and the pieces around it join as if it were not there; its files stay
  until the retention deletes them. A piece whose files cannot be read
  is a recording of its own. `RECORDING_JOIN_MAX_GAP=0` means no joining:
  every piece is its own item; pieces without a video sample stay hidden,
  durations come from the files and sizes are sums of the files.
- `start` is the start of the first piece, RFC 3339 UTC (fractional seconds
  preserved — pass it back verbatim to the media, label and delete
  endpoints).
- `duration_seconds` is the playable length: the sum of the pieces' lengths
  read from the files (per piece the latest track end, video by
  presentation time). While the recording is in progress its last piece
  counts up to the earliest next DTS over its tracks, so a media request
  with this value returns the same bytes while the file grows. A piece
  whose files cannot be read counts with its `/list` duration.
- `size_bytes` is the sum of the sizes of the recording's files in the
  `recordings` volume (mounted read-only into the server at
  `RECORDINGS_DIR`, default `/recordings`). Files are assigned to pieces
  by name (`%Y-%m-%d_%H-%M-%S-%f.mp4`, µs precision): a piece's first file
  is named after its start, the next files continue its publisher session.
- `piece_count` is the number of pieces; `end` the RFC 3339 UTC wall-clock
  end of the last piece (its start plus its length), which with gaps
  between pieces is later than `start` + `duration_seconds`.
- `in_progress` is `true` while the recording's last piece is being
  written. Only the piece holding the stream's newest file counts, whatever
  its name (the clock that names files can step back): that file changed
  less than 15 s ago, or the stream publishes with recording on and the
  file changed after the current publisher session became ready (MediaMTX
  `readyTime`) or recording was last switched on, whichever is later, also
  while the publisher sends nothing. So once its file has been quiet for
  15 s, a recording is closed while a new session, or recording switched
  back on, has not written a file yet. A piece
  without a video sample yet that would join marks the recording too. No
  piece joins a recording in progress. Such a recording cannot be deleted.
- Without files on disk (`RECORDINGS_DIR` absent, or no file named after a
  piece's start) every `/list` entry is a recording of its own:
  `duration_seconds` from `/list`, `size_bytes: null`, `piece_count: 1`.
- `name` is the admin-set label (see
  `PUT /admin/streams/{id}/recordings/label`), stored under the start of
  every file; an item shows the label of its earliest labelled piece,
  `null` when none. As a side effect the endpoint opportunistically prunes
  labels older than 31 days and logged switch-offs older than 720 h (the
  files are gone by then — MediaMTX retention is 30 days).
- A stream that has recording disabled but still has stored recordings
  keeps listing them (history). No recordings → `{"recordings": []}`, `200`.
- `404 stream_not_found`; `502 playback_unavailable` when the MediaMTX
  playback server is unreachable.

### GET /api/v1/streams/{id}/recordings/media?start=&duration=&token=

Streams a recording (`whole=1`) or a span of one publisher session as MP4 —
made for the HTML5 `<video>` element,
which cannot send an `Authorization` header, so there is **no** bearer auth:

- `token` — a playback token from `POST /streams/{id}/playback`, **scope
  `"all"` required** (that endpoint enforces team access; the token is
  HMAC-bound to this stream's path and its scope). A `"live"`-scoped token —
  the kind issued by the public-view playback endpoint to anonymous visitors
  (see "Public view links") — is syntactically a valid, unexpired playback
  token but is rejected here just the same as a garbage one: scoping is what
  stops a public link's viewers from also being able to pull that stream's
  historical recordings. Invalid/expired/wrong-scope/other-stream token →
  `401 invalid_token`.
  The 5-minute TTL only gates the **start** of a download: a running
  response keeps streaming after expiry, but a later request (e.g. a seek)
  gets 401 — the frontend then transparently fetches a fresh token and
  reloads the source at the same position.
- `start` — RFC 3339 timestamp from the recordings list (`400
  invalid_start`); `duration` — positive seconds, at least 1 ns and below
  2^63 ns; `NaN` and `Inf` are rejected too (`400 invalid_duration`).
- `whole=1` — the whole recording that starts at `start`: every piece in
  order in one MP4, without the gaps between them (each piece starts at the
  latest track end of the previous one). Pass the item's `start` and its
  `duration_seconds` as `duration`; the MP4 is cut at `duration`, so one
  URL returns the same bytes while the recording grows; what was added
  since needs a URL from a fresh list. Without `whole=1` the MP4 covers
  `duration` seconds from `start` within one publisher session: the server
  asks MediaMTX's `/list` for the session that holds `start` and cuts
  `duration` at that session's end. `start` outside every listed session is
  handled like files that are unavailable (proxied to MediaMTX, below), and
  a `/list` failure is `502 playback_unavailable`. A span whose MP4 layout
  is still cached (used in the last 10 minutes) is served without asking
  `/list`, and so is a span whose build failed less than 10 s ago, under
  the `duration` asked for as well as under the one it was cut to; a
  `start` outside every listed session is remembered the same way for 10 s.
- A span that starts after the server's clock or ends more than 1 minute
  after it is `404 recording_not_found`, with and without `whole=1`, without
  a lookup or a build.
- A build that fails is not retried for 10 s, with and without `whole=1`:
  a request for the same span in that time gets the same answer. A build
  stops when its request is cancelled. The server runs at most two builds
  at once, one per public client address (IPv4, or IPv6 /64); private
  addresses, usually a proxy, share both. A request waiting for its
  address's build slot holds neither its span nor its recording's build
  turn, so requests from other addresses, for the same span too, do not
  wait for it.
- The server assembles the MP4 from the `recordings` volume (the same
  file MediaMTX `/get?format=mp4` produces) and fully supports `Range`: `206` with
  `Content-Range`, `Accept-Ranges: bytes` and `Content-Length`; a
  range that lies beyond the end gets `416` with `Content-Range: bytes */<size>`
  and a syntactically invalid `Range` gets `416` without it; neither carries
  `Accept-Ranges`. When the files of a single piece are unavailable
  (volume not mounted, segment unreadable) the request is proxied to
  MediaMTX instead, without `Range` support (`Accept-Ranges: none`, chunked
  `200`). A recording of several pieces is never proxied (MediaMTX would
  return one piece).
- An MP4 above 4 GiB is refused with `500 internal_error`, with and without
  `whole=1`, and never proxied.
- `404 stream_not_found` / `404 recording_not_found`, `502
  playback_unavailable`. With `whole=1`: `404 recording_not_found` when no
  recording starts at `start` or it is now shorter than `duration` (pieces
  deleted or expired); for a recording of several pieces also `404
  recording_not_found` when one of its files is gone, `409
  recording_changed` when a piece no longer matches the recording's first
  piece and `500 internal_error` on any other failure. A part that does not
  parse in the middle of a file (the list reads only each file's headers
  and last parts) gives one `500`; the server then holds that file
  unreadable until it changes, so the next list shows its piece as a
  recording of its own and the pieces around it play.

### GET /api/v1/streams/{id}/uploads/{uid}/media?token=

Streams a complete app upload (`id` of an `"source": "app"` item of the
recordings list) as `video/mp4`. Like the endpoint above there is no bearer
auth: `token` is a playback token from `POST /streams/{id}/playback` with
scope `"all"` for this stream's path, otherwise `401 invalid_token`.

- `Range` is fully supported (`206`, `Content-Range`, `Accept-Ranges: bytes`,
  `416` for an unsatisfiable range).
- `404 stream_not_found`; `404 recording_not_found` for a `uid` that is not
  a UUID, unknown, of another stream, still uploading, or whose file is
  gone.

## Device endpoints (used by the Android app)

The pairing QR code shown by the panel's PIN dialog, next to the PIN and the
panel's origin in a copy field, encodes
`rdeststream://pair?server=<https origin, URL-encoded>&pin=<6 digits>`;
clients must reject a non-`https://` `server` and ignore unknown parameters.
`device_name` is trimmed and capped at 64 characters (runes), longer values
are silently truncated. Integration guide for third-party apps:
[docs/integration.md](integration.md), served publicly at `GET /docs/integration`.

### App identification headers

The app (1.11.0 and later) sends six headers on its requests to
`/api/v1/app*` (including `GET /app/download`) and `/api/v1/devices/*`
(including the uploads), leaving out one whose value would break its rule,
and the install id when it cannot keep one. From 1.15.0 it sends them only to
the server it is paired with: not on `POST /devices/pair`, not to another
host, and not after a redirect to another host; 1.11.0–1.14.1 also send them
on `POST /devices/pair`. They are optional. Each is validated on its own: a missing header or a value outside
its rule leaves that field empty, no value is shortened to fit, and the
response never depends on them.

| Header | Example | Rule |
|---|---|---|
| `X-Rdest-App-Version` | `1.11.0` | 1–32 characters `[0-9A-Za-z.+-]` |
| `X-Rdest-App-Version-Code` | `41` | decimal digits, 1…2147483647 (2^31−1) |
| `X-Rdest-Install-Id` | `3f1c2a9e-8b7d-4e21-9c5a-0d6e4b2f7a13` | UUID in the hyphenated 8-4-4-4-12 hex form, any letter case; stored lower case |
| `X-Rdest-Android-Sdk` | `30` | decimal digits, 1…999 |
| `X-Rdest-Android-Release` | `11` | percent-encoded; 1–16 characters after decoding, no control characters |
| `X-Rdest-Device-Model` | `Cat S62 Pro` | percent-encoded; 1–64 characters after decoding, no control characters |

`X-Rdest-Android-Release` and `X-Rdest-Device-Model` carry UTF-8 with every
byte outside 0x20–0x7E, and `%` itself, written as `%XX`. A raw value longer
than 192 (release) / 768 (model) bytes is dropped. The server decodes with
`url.PathUnescape` (`+` stays a plus sign); an invalid escape, invalid UTF-8
or a control character anywhere in the decoded value (a leading tab or a
trailing line feed included) drops the value. The limits of 16 / 64 apply to
the decoded value with surrounding whitespace trimmed, counted in Unicode
code points. The app builds the model as
`<Build.MANUFACTURER> <Build.MODEL>`, or `Build.MODEL` alone when it already
starts with the manufacturer; the server does not rebuild it.

A request without a valid `X-Rdest-Install-Id` writes no activity and no
device fields (APK downloads are still counted, as `other`). With one, it
records after the response of a request that reaches its route, whatever
the status; nothing is recorded for the `429` of the server-wide rate
limit (`RATE_LIMIT_PER_MIN`), a `404`/`405` for a path or method without a
route, or a handler panic:

- **Activity** (`app_activity_daily`, one row per installation and calendar
  day in `STATS_TZ`): a write replaces the day's version, version code, SDK,
  Android release and model with the request's (a missing one as NULL) and
  sets `paired` and `team_id`. At most one write per installation every 10
  minutes (process memory, empty after a restart), except when the day,
  `X-Rdest-App-Version`, `X-Rdest-App-Version-Code`, `paired` or `team_id`
  changed since the last write. `paired` becomes true once a `/devices/me/*`
  request of that day has its device token found, and stays true until the
  day ends; `team_id` is the team of that token's stream, from the latest
  such request. `POST /devices/pair` counts as not paired.
- **Activity cap:** requests without a valid device token create activity
  rows for at most 2000 distinct installations per calendar day across the
  server; further installations are not recorded that day (one warning in the
  log per day and server process), while the counted ones keep updating
  their rows. Requests with a valid device token are not capped. The count
  is kept in process memory; at start the server reads it back from the
  day's unpaired activity rows.
- **Device row** (`devices`: `install_id`, `app_version`, `app_version_code`,
  `android_sdk`, `android_release`, `device_model`): written on every request
  whose device token the server looks up and finds, and on a successful
  `POST /devices/pair` for the new device row, when the values differ from
  the stored ones. Stream sessions copy `install_id`, version and code from
  this row when they start.

Writes are queued off the request path (queue of 1024, 5 s per write); a
failed or dropped activity or device write is logged and retried by the
installation's next request, a failed or dropped download count is logged
and lost.

### POST /api/v1/devices/pair

Exchange a one-time 6-digit PIN for a persistent device token + stream config.

Request:
```json
{ "pin": "483920", "device_name": "Pixel 8" }
```

Responses:
- `200 OK`
```json
{
  "device_token": "DEVICE_TOKEN",
  "stream": {
    "id": "1e8e7c3a-....",
    "name": "Desk 1",
    "path": "s-7f3a2b",
    "rtsp_url": "rtsp://s-7f3a2b:PASSWORD@stream.example.com:8554/s-7f3a2b",
    "whip_url": "https://rtc.example.com/s-7f3a2b/whip",
    "publish_username": "s-7f3a2b",
    "publish_password": "PASSWORD"
  }
}
```

- `rtsp_url` — legacy RTSP push ingest (credentials embedded in the URL).
- `whip_url` = `WEBRTC_PUBLIC_BASE` + `/<path>/whip` — the MediaMTX WHIP
  endpoint for WebRTC ingest. The device publishes by `POST`ing an SDP offer
  here (→ `201` + answer + `Location`; `PATCH` for trickle ICE; `DELETE` to
  stop). Authentication uses the **same** `publish_username` /
  `publish_password` presented as HTTP Basic on the WHIP request; MediaMTX
  forwards them to the auth hook as an `action: publish`, `protocol: webrtc`
  check (no separate credential). `WEBRTC_PUBLIC_BASE` falls back to
  `PUBLIC_WHEP_BASE` (WHIP and WHEP share MediaMTX `:8889`).

- `400 invalid_pin_format` — PIN is not exactly 6 digits
- `404 pin_not_found` — unknown or already-used PIN
- `410 pin_expired` — PIN existed but TTL (10 min) passed, or 30
  redemptions that did not pair (from anyone, naming any value: answered
  `404` or `410`) were made while it was open (`message`: `pin is no longer
  valid after too many attempts, request a new one`); requests refused with
  `400`, `429` or `503` do not count. Either way a new PIN is needed. Creating any PIN
  deletes every expired one, after which an expired PIN answers `404
  pin_not_found`
- `429 rate_limited` — more than 10 requests/min from the client bucket (an
  IPv4 address or an IPv6 /64; `Retry-After: 60`), or 10 failed redemptions
  (`404`/`410`) from the client bucket within 15 min (`Retry-After`: seconds
  until the oldest of them is 15 min old, at most 900)
- `503 busy` — the server's pairing slot stayed taken for 2 s
  (`Retry-After: 1`)

Side effects: PIN is marked used. Any device previously paired to the same stream is **deleted** (its token becomes invalid → old device gets 401 on next refresh). The raw `device_token` is returned exactly once; the server stores only its SHA-256 hash.
If the stream is live at that moment, its stop reason becomes `unpaired`
(the replaced device can no longer report its own stop); the next publish
clears it. Its open session ends then with `end_reason` = `unpaired` at its
`last_alive_at`, and the next sample in which the publisher's counter grew
opens a session of the new device, also on a connection that kept
publishing (after a stop report or unpairing, such a connection opens no
session until it reconnects). Every pairing gives the stream a new publish
password, returned in this response's `stream` (also in `rtsp_url`,
`rtsps_url`, `rtmp_url` and `srt_url`): the previous credentials are refused
from the next connection attempt on. In the background the server kicks the
publisher session created before the pairing; it watches the path for 15 s,
and up to 30 s while MediaMTX does not confirm the kick, which it then logs
as an error. Only a connection that outlives that keeps publishing; the
server cannot tell a re-paired phone on it from a replaced one, so its
broadcast is counted under the new device. A replaced phone also stops on
the `401` its state poll (about every 10 s) now gets: the reference app
stops after two `401`s at least 10 s apart. A new phone that starts publishing before the path has been silent
for 60 s continues that same session. The session copies the app fields from
the device row when it opens and keeps them empty when the row has none yet:
the pair request's headers are written after its response, and without them
(the app from 1.15.0 sends none on it) the row waits for a later request of
the new device that carries them. An
offline stream keeps its stop reason.

### GET /api/v1/devices/me/config

Refresh the stream config. Header: `Authorization: Bearer <device_token>`.

- `200 OK` → `{ "stream": { ...same stream object as above... } }`
- `401 invalid_token` — token unknown/revoked → the app clears pairing state and returns to the PIN screen.

Side effect: updates the device's `last_seen_at`.

### GET /api/v1/devices/me/state

Polled by the app every ~10s **while streaming** to pick up a remote stop
command. Outside streaming the app reads it only once when its stream screen
comes to the foreground and once when the network returns, to show
`record_enabled`. Header: `Authorization: Bearer <device_token>`.

- `200 OK` → `{ "stop_requested_at": "<RFC3339Nano>" | null, "record_enabled": <bool> }`
  — `record_enabled` is the stream's current server-side recording flag,
  `false` while the server keeps recording off for lack of disk space
  (`RECORDINGS_MIN_FREE_MB`). The stream object of the pair and config
  responses carries the same value.
- `401 invalid_token` — token unknown/revoked.

The app captures the current `stop_requested_at` as a baseline when a stream
starts (and does **not** act on it). On a later poll, if the value differs from
the baseline it stops the stream once and adopts the new value as the baseline.
Comparing values (not timestamps) makes this immune to phone/server clock skew.
Network errors never stop the stream — only a fresh, changed marker does.

Side effect: updates the device's `last_seen_at`.

**Source report.** While publishing, the app (1.11.0 and later) appends
`?source=screen|usb_grabber&local_recording=0|1` to these polls; single reads
outside publishing carry neither. Each parameter is optional and independent,
an unknown value is ignored, and the response is the same with or without
them. A report from a found token goes to the stream's open session:
`source` takes the latest reported value, and `local_recording` becomes
`true` once a report says `1` and stays so for the session (`0` before any
`1` gives `false`). Without an open session (the publish is still connecting)
reports are merged the same way and held until 2 minutes after the latest
one; a session opening within that time takes them. Older servers ignore
both parameters.

### PUT /api/v1/devices/me/recording

Switches server-side recording of the device's stream. Header:
`Authorization: Bearer <device_token>`.

Request:
```json
{ "enabled": true }
```

- `200 OK` → `{ "record_enabled": <bool after the change> }` (`false` while
  the server keeps recording off for lack of disk space).
- `400 invalid_json` — body is not JSON, or `enabled` is not a boolean.
- `400 invalid_request` — `enabled` missing.
- `401 invalid_token` — token unknown/revoked (also when the stream no longer exists).
- `409 recording_paused` — switching on while the server keeps recording
  off because the recordings volume has less than `RECORDINGS_MIN_FREE_MB`
  free. Switching off is never refused.
- `409 recording_limit_reached` — switching on while the stream's team
  already has `LEAD_MAX_RECORDING_STREAMS_PER_TEAM` streams with recording
  on (default 50; `0` lifts the limit). The pairing does not record whether
  an admin or a lead created the PIN, so every device of a team stream is
  limited; streams without a team are not.
- `429 rate_limited` — global limit per client bucket; `Retry-After: 60`.

The reference app shows "Could not change recording on the server" for
either `409` and leaves its switch as it was.

Same effects as the panel toggle: the MediaMTX recording config is reconciled
and an audit entry `stream.record` is written (target = stream id, actor
`device:<device id>`, details `{"enabled": <bool>, "device_name": "<name>"}`).
Every accepted call is audited, also one that changes nothing; a refused
one is not. Updates the device's `last_seen_at`.

### POST /api/v1/devices/me/stopped

Reports why the device's stream stopped, so viewers of the offline stream see
the reason. Header: `Authorization: Bearer <device_token>`.

Request:
```json
{ "reason": "device_stop", "elapsed_ms": 140 }
```

- `reason` — one of `device_stop`, `panel_stop`, `system_stop`,
  `usb_grabber_lost`, `device_error`. `unpaired` is written only by the
  server; `no_signal` is never stored.
- `elapsed_ms` — milliseconds between the stop and this attempt, measured on
  the device's monotonic clock and recomputed for every retry. Integer ≥ 0;
  omitted = `0`. The server takes `stopped_at = now − elapsed_ms`, so the
  device's wall clock does not matter.

Responses:
- `204 No Content` — stored, or acknowledged without storing:
  - `elapsed_ms > 600000` (report older than 10 min),
  - `stopped_at` is less than 2 s after the stream's last authorized publish
    (the report is about a previous session that a quick restart already
    replaced; the 2 s margin absorbs the report's transit delay, which
    pushes `stopped_at` past the new publish).
- `400 invalid_json`, `400 invalid_reason`, `400 invalid_elapsed` (negative or
  not an integer).
- `401 invalid_token` — token unknown/revoked.

Stored reports set the stream's stop reason with `stop_reason_at = stopped_at`.
Every authorized publish clears it (see "MediaMTX auth hook" below).
No audit entry.

Side effect: updates the device's `last_seen_at`. A report older than 10 min
is answered `204` without a token lookup and does not touch `last_seen_at`.

Stream session (see "GET /api/v1/admin/app-stats" below): a report of a
found token at most 10 min old closes the stream's open session at once with
`end_reason` = `reason` and `ended_at` = the earlier of `stopped_at` and the
session's `last_alive_at`; the next publish opens a new session even within
60 s. A report dated before the session started, or less than 2 s after the
first sample of the session's current publisher, is about the previous
session (the margin above, counted from that sample): the open session stays
open with its publisher. After a re-pair of a live stream that sample is the
growing one that reopened the session, about a second after the pair while
the phone keeps publishing, so a report dated less than about 3 s after the
re-pair counts as the previous session's: while the reopened session is
open, it changes nothing, and a session reopened for a phone that did stop
ends as `no_signal` after 60 s of silence.
Such a report, and one without an open session, replaces `end_reason`
`no_signal` on the stream's last session (by start)
when that session started at or before `stopped_at`; while a session is
open, that is the open one and nothing changes. The "never stored" above
concerns the stream's stop reason; sessions do store `no_signal`.

### Recording uploads: /api/v1/devices/me/uploads

Resumable upload of recordings the app made locally. Header:
`Authorization: Bearer <device_token>`; every call updates the device's
`last_seen_at`. An upload belongs to the token's **stream**, not to the device
row: after re-pairing with the same stream the new device sees and finishes
the uploads the old one started. An upload of another stream, an unknown one,
one the server deleted (evicted, cleaned up, rejected by `complete`) and an
`{id}` that is not a UUID all answer the same `404 upload_not_found`; the
client then `POST`s again with the same `client_id` and gets a new upload
(`201`).

A server without upload support (older or third-party) answers `POST
/uploads` with `404` or `405`, and the app hides the feature.

Files: `<UPLOADS_DIR>/<stream id>/<upload id>.mp4`, `<upload id>.mp4.part`
while receiving. `filename` and `client_id` never take part in a path.

Every endpoint can also answer `401 invalid_token`, `429 rate_limited` with
`Retry-After: 60` (global limit per client bucket: wait, then resume from `GET`) and
`500 internal_error` (transient).

| Endpoint (under `/api/v1/devices/me`) | Body | Success | Errors |
|---|---|---|---|
| `POST /uploads` | `{"client_id": str, "filename": str, "size_bytes": int, "start": "RFC 3339 with offset", "duration_ms": int}` | `201` new / `200` existing: `{"id": uuid, "status": "uploading"\|"complete", "received_bytes": int, "chunk_max_bytes": 8388608}` | `400 invalid_json`, `invalid_client_id`, `invalid_filename`, `invalid_size`, `invalid_start`, `invalid_duration`; `413 file_too_large`; `507 insufficient_storage` |
| `GET /uploads/{id}` | – | `200 {"id", "status", "received_bytes", "size_bytes"}` | `404 upload_not_found` |
| `PUT /uploads/{id}/chunk?offset=N` | raw bytes (any `Content-Type`, `Content-Length` recommended) | `200 {"received_bytes": int}` | `400 invalid_offset`; `404 upload_not_found`; `409 offset_mismatch` with `received_bytes`; `413 chunk_too_large`; `507 insufficient_storage` |
| `POST /uploads/{id}/complete` | `{"sha256": "64 hex characters"}` | `200 {"id", "status": "complete"}` | `400 invalid_json`, `invalid_sha256`; `404 upload_not_found`; `409 offset_mismatch` with `received_bytes`; `422 checksum_mismatch`, `invalid_media`; `507 insufficient_storage` |
| `DELETE /uploads/{id}` | – | `204` | `404 upload_not_found`; `409 upload_complete` |

`409 offset_mismatch` carries the byte count to continue from:
`{"error": "offset_mismatch", "message": "…", "received_bytes": N}`. The
client takes the next `offset` only from a response (`200`, `409`) or from
`GET`, never from its own count.

`507 insufficient_storage`: less than 20 GiB free on `UPLOADS_DIR`, the
directory is missing, or the server cannot write to it. The free-space check
runs on every `POST` and every chunk; `complete` answers `507` only when it
cannot open the `.part` file because the volume is unwritable.

#### POST /api/v1/devices/me/uploads

Registers a file, or returns the stream's upload with the same `client_id`.

- `client_id`: 1–128 characters (runes); `filename`: 1–255 runes, not
  trimmed. Both must be valid UTF-8 without NUL.
- `size_bytes`: ≤ 0 → `invalid_size`; more than 2147483648 (2 GiB) →
  `413 file_too_large`.
- `start`: required, RFC 3339 with `Z` or an offset (`time.RFC3339Nano`);
  without a zone → `invalid_start`.
- `duration_ms`: ≥ 0, omitted = 0; negative → `invalid_duration`.
  `complete` replaces it with the duration read from the file and only logs
  the app's value.
- A non-integer number or a field of the wrong type → `invalid_json`.
- Order: token → JSON → validation → `507` → write.

A known `client_id` of the token's stream:
- complete → `200`, `"status": "complete"`, `received_bytes == size_bytes`;
- unfinished, same `size_bytes` → `200` with the current `received_bytes`
  (no field of the upload changes);
- unfinished, other `size_bytes` → the old upload and its file are deleted,
  `201` with a new `id`.

A stream keeps at most 3 unfinished uploads. A `POST` that would create a
4th deletes the one whose last chunk is oldest (row and file) and goes ahead.

#### GET /api/v1/devices/me/uploads/{id}

`200 {"id", "status", "received_bytes", "size_bytes"}`; `received_bytes`
equals `size_bytes` once the upload is complete. Resume from here after any
interruption.

#### PUT /api/v1/devices/me/uploads/{id}/chunk?offset=N

Appends the body at `offset`, which must equal `received_bytes` (decimal
integer ≥ 0, else `400 invalid_offset`). After the `{id}` and `offset`
checks, in order: complete upload (`409` with `received_bytes ==
size_bytes`; the client calls `complete`) → `offset != received_bytes`
(`409`) → size (`413`) → `507`.

- The route is exempt from the 1 MiB body cap of the rest of the API. A body
  longer than `min(chunk_max_bytes, size_bytes − received_bytes)` →
  `413 chunk_too_large` and nothing is appended; without `Content-Length` the
  server reads up to that limit plus one byte.
- Received bytes are `fsync`ed before `received_bytes` is updated. When the
  connection breaks mid-body, or no byte arrives for 60 s, the server keeps
  and confirms the bytes received so far; the stalled request ends and
  releases the upload.
- `chunk`, `complete` and `DELETE` of one upload run one at a time. A
  retried chunk waits while an earlier request for the same upload is still
  receiving (until 60 s after its last byte), then gets `409` if that request
  kept bytes.
- The database is the record of confirmed bytes: unconfirmed bytes in the
  `.part` file are cut off, and a `.part` file shorter than `received_bytes`
  lowers it (the next chunk then gets `409` with the new value).
- `.part` file gone → the upload is deleted, `404`.

#### POST /api/v1/devices/me/uploads/{id}/complete

`sha256` is case-insensitive (stored lower case). Steps:

1. `received_bytes < size_bytes` → `409 offset_mismatch`.
2. SHA-256 of the whole file, synchronously: about a minute for 2 GiB, so
   use a response timeout of at least 120 s. Mismatch →
   `422 checksum_mismatch`.
3. The file must be a plain MP4: `ftyp` first, at most 1024 top-level boxes
   covering the file, exactly one `moov` of at most 64 MiB (67108864 bytes,
   before or after `mdat`) with a video track and a non-zero `mvhd`
   duration. Fragmented MP4, audio-only, truncated files → `422 invalid_media`.
4. `.part` becomes `.mp4`; the upload is complete with the `mvhd` duration.

Both `422` delete the upload (row and file); a retry starts with `POST`. The
outcome is stored even if the client disconnects during hashing, so a retried
`complete` of a complete upload answers `200` for the same sum, or
`422 checksum_mismatch` for another one, which deletes nothing.

#### DELETE /api/v1/devices/me/uploads/{id}

Cancels an unfinished upload: `204`, row and file deleted. A complete upload
answers `409 upload_complete`.

## Admin endpoints (requireAdmin)

### POST /api/v1/admin/streams
Request: `{ "name": "Desk 1" }` → `201` with the full stream object (path + publish credentials are generated server-side).
`400 invalid_name` when the trimmed name is empty or longer than 100
characters (the limit on every user-chosen name: streams, views, teams,
recording and upload labels).
Stream objects include `record_enabled` (bool, default `false`).
Credential-bearing stream objects also carry `rtmp_url`
(`rtmp://host:1935/<path>?user=&pass=`) and `srt_url`
(`srt://host:8890?streamid=publish:<path>:<user>:<pass>`) for IP cameras /
encoders that push RTMP or SRT (MediaMTX ingest; auth via the same hook).
Each is `""` when the instance does not serve that protocol
(`PUBLIC_RTMP_ENABLED` / `PUBLIC_SRT_ENABLED`, default `false`).

### GET /api/v1/admin/streams
`200` → `{ "streams": [ { ...stream, "device": { "id", "name", "last_seen_at" } | null, "team": { "id", "name" } | null } ] }`

The list omits publish credentials and the credential-bearing ingest URLs
(`rtsp_url`, `rtsps_url`, `whip_url`, `rtmp_url`, `srt_url`,
`publish_username`, `publish_password`) — the SPA polls this endpoint every
few seconds, so secrets are fetched separately, on demand.

### GET /api/v1/admin/streams/{id}/credentials

The full stream object **including** publish credentials and ingest URLs
(same shape as `POST /admin/streams`: `rtsp_url`, `rtsps_url`, `whip_url`,
`rtmp_url`, `srt_url`, `publish_username`, `publish_password`,
`record_enabled`). Split out of the list endpoint above so secrets are sent
only when an admin explicitly opens the source-config / PIN dialog.
`404 stream_not_found`.

### PATCH /api/v1/admin/streams/{id}

Partial update; only the fields present in the body change:

- `"team_id": "<uuid>" | null` — assign / unassign a team;
- `"record_enabled": true | false` — toggle recording (Stage 5). The change
  is persisted and pushed to MediaMTX (see *Recordings* below); it applies
  immediately, **also to an already-live publisher** (verified: MediaMTX
  hot-reloads the path config without disconnecting the publisher).

`200` → the full stream object plus `"team": { "id", "name" } | null`.
Errors: `400 invalid_request` (no known field present), `400 invalid_team_id`
(malformed uuid), `404 stream_not_found`, `404 team_not_found`.

### PUT /api/v1/admin/streams/{id}/recordings/label

Names a recording; viewers see the label as `name` in
`GET /streams/{id}/recordings`. Renaming is admin-only.

Request: `{ "start": "2026-07-23T13:36:25.506595Z", "name": "Morning test" }`
→ `204`.

- `start` — the exact `start` of an item of the recordings list. The label
  is stored under the start of every file of every piece of that recording
  (`recording_labels`, cascade on stream delete), so it outlives the expiry
  of the first piece and of a piece's first file. Pieces and files that
  join the recording later carry no label row. When the recordings cannot
  be listed (MediaMTX playback server unreachable, or the switch-off log
  unreadable) or no recording starts at `start`, the label is stored under
  `start` alone; other pieces keep their rows.
- An empty or whitespace-only `name` deletes the label under every file of
  every piece (the recording falls back to its default display); setting
  again overwrites.
- Audit: `recording.label`, target = stream id, details `{"start", "name",
  "pieces"}` (`pieces` = number of pieces; 1 when `start` alone was used).
- Errors: `400 invalid_json`, `400 invalid_start` (unparsable timestamp),
  `400 invalid_name` (longer than 100 characters), `404 stream_not_found`.

### DELETE /api/v1/admin/streams/{id}/recordings?start=...&end=...

Permanently deletes the recording that starts at `start` (the exact `start`
of an item of the recordings list): every file of every piece, newest
first, through the MediaMTX control API (`deletesegment`, one file per
call), and the labels of its pieces. A file no longer on disk counts as
deleted whatever MediaMTX answers. `204`.

- `end` (optional, sent by the panel) — the item's `end` from the list the
  admin saw. When the recording that starts at `start` no longer ends there
  (a session joined it since, or it lost pieces), `409 recording_changed`
  and nothing is deleted; reload the list. Without `end` the recording is
  deleted as it is grouped at the time of the request. `400 invalid_end`
  for an unparsable value.

- `404 recording_not_found` when no recording starts at `start`; nothing is
  deleted. `404 stream_not_found`.
- `409 recording_in_progress` while the recording is in progress
  (`in_progress` in the list), also when a joinable piece appeared after
  the list was read, and for the recording holding the stream's newest file
  while recording is on and the server's view of MediaMTX's paths is older
  than 3 s; nothing is deleted.
- `502 recording_delete_incomplete` when, after at least one file went, a
  file named in the `/list` span of one of the recording's pieces (from the
  piece's start to the next entry's start) is still on disk: one MediaMTX
  did not delete, or one no piece held. The directory is read again after
  the deletes to decide this. The pieces left stay listed and keep their
  labels.
- `502 playback_unavailable` when MediaMTX is unreachable or deleted no
  file.
- A recording without files on disk is deleted with one call at its start,
  which deletes one file; when `/list` then shows an entry inside its span
  (the session's next file), `502 recording_delete_incomplete`. MediaMTX
  `404` → `404 recording_not_found`, any other non-2xx → `502
  playback_unavailable` (MediaMTX 1.22.1 answers `400` for a file that is
  gone).
- Audit (when at least one file went): `recording.delete`, target = stream
  id, details `{"start", "path", "pieces", "complete"}` (`complete: false`
  with `recording_delete_incomplete`).

### PUT /api/v1/admin/streams/{id}/uploads/{uid}/label

Names an app upload; viewers see it as `name` of the `"source": "app"` item
in `GET /streams/{id}/recordings`. Request: `{ "name": "Morning" }` → `204`. An
empty or whitespace-only `name` clears the label. Errors: `400 invalid_json`,
`400 invalid_name` (longer than 100 characters), `404 stream_not_found`,
`404 recording_not_found` (`uid` not a UUID, unknown, or of another stream;
an unfinished upload can be named too). Audit:
`recording.label`, target = stream id, details `{"source": "app",
"upload_id", "name"}`.

### DELETE /api/v1/admin/streams/{id}/uploads/{uid}

Permanently deletes an app upload in any status: the row first, then its
files, while no chunk or `complete` of that upload is running. `204`;
`404 stream_not_found`, `404 recording_not_found`. Audit: `recording.delete`,
target = stream id, details `{"source": "app", "upload_id", "filename"}`.

**Retention of app recordings.** An hourly cleanup deletes a finished upload
30 days after `completed_at` and an unfinished one 7 days after its last
activity, together with their files; files without a row older than 1 h are
removed as well.

### GET /api/v1/admin/stats

One snapshot for the admin "Stats" tab:

```json
{
  "sampled_at": "2026-07-28T11:00:00Z",
  "disk": { "total_bytes": 0, "free_bytes": 0, "used_bytes": 0, "recordings_bytes": 0, "uploads_bytes": 0,
            "recording_paused": false },
  "streams": { "paths": 0, "online": 0, "viewers": 0, "bytes_in_total": 0, "bytes_out_total": 0 },
  "system": { "load1": 0, "load5": 0, "load15": 0, "cpus": 0, "mem_total_bytes": 0, "mem_available_bytes": 0, "uptime_seconds": 0 }
}
```

`bytes_*_total` are MediaMTX cumulative counters — the SPA derives IN/OUT
rates from deltas between consecutive samples. Disk numbers are a statfs of
the recordings volume; `uploads_bytes` is the sum of received bytes of all app
uploads, unfinished ones included. `recording_paused` is `true` while the
server keeps recording off because the recordings volume has less than
`RECORDINGS_MIN_FREE_MB` free. System numbers come from /proc (zeros when absent).

### GET /api/v1/admin/app-stats

App usage history for the admin "App usage" tab, over the last `days`
calendar days in `STATS_TZ`, today included. Days are `YYYY-MM-DD` in
`STATS_TZ`, not RFC 3339.

- `?days=7`, `30` or `90`; absent or empty = `30`. Any other value, `07`
  included → `400 invalid_request`.
- `200` with the body below; `500 internal_error` when a read fails.

Example (`per_day` always has `days` entries; the other lists are cut short):

```json
{
  "days": 30, "since": "2026-11-09", "collecting_since": "2026-11-20",
  "totals": {
    "active_installs": 42, "paired_installs": 37, "streaming_installs": 29,
    "active_teams": 9, "active_streams": 31,
    "sessions": 318, "stream_seconds": 507600, "median_session_seconds": 1260
  },
  "per_day": [{"day": "2026-12-08", "active_installs": 18, "sessions": 12, "stream_seconds": 21400}],
  "versions": [{"app_version": "1.11.0", "app_version_code": 41, "installs": 23}],
  "versions_per_day": [{"day": "2026-12-08", "app_version": "1.11.0", "installs": 14}],
  "android": [{"sdk": 30, "release": "11", "installs": 13}],
  "models": [{"model": "Cat S62 Pro", "installs": 6}],
  "downloads": [{"app_version": "1.11.0", "app_version_code": 41, "app": 20, "other": 11}],
  "protocols": [{"protocol": "rtsp", "sessions": 222}],
  "stream_kinds": [{"kind": "device", "sessions": 301}, {"kind": "external", "sessions": 17}],
  "sources": [{"source": "screen", "sessions": 180}, {"source": null, "sessions": 98}, {"source": "usb_grabber", "sessions": 40}],
  "local_recording": {"yes": 61, "no": 159, "unknown": 98},
  "end_reasons": [{"reason": "device_stop", "sessions": 250}, {"reason": "open", "sessions": 3}],
  "frequency": [{"bucket": "1", "installs": 6}, {"bucket": "2-5", "installs": 11}, {"bucket": "6-20", "installs": 9}, {"bucket": "21+", "installs": 3}]
}
```

Counting:

- Activity and download rows belong to the period by their day, sessions by
  the day of `started_at` in `STATS_TZ`; a session's whole duration counts on
  its start day.
- `since`: first day of the period. `collecting_since`: the earliest day of
  any statistics row (a session by its start day); `null` while all tables
  are empty.
- `active_installs`: installations with activity in the period.
  `paired_installs`: those with a paired row on any day of the period.
  `streaming_installs`: installations with at least one session.
- `active_teams`, `active_streams`: distinct teams and streams of the
  period's sessions. A session of a deleted stream counts for its team, not
  as a stream.
- `stream_seconds`: sum of session durations (`ended_at − started_at`; an
  open session up to `last_alive_at`; never below 0), truncated to whole
  seconds. `median_session_seconds`: median of closed sessions (mean of the
  two middle values for an even count), rounded; `null` without a closed
  session.
- `per_day`: every day of the period, oldest first, zeros on days without
  data.
- `versions`, `android`, `models`: each installation once, with the values of
  its last active day in the period. `models` lists the 15 largest and, when
  more remain, appends `{"model": "other"}` with their sum as the 16th entry.
- `versions_per_day`: installations active on each day, by `app_version`.
- `downloads`: started downloads by served version, split by `client` (see
  `GET /api/v1/app/download`).
- `protocols`: `rtsp`, `rtsps`, `webrtc`, `rtmp`, `rtmps`, `srt` or `other`,
  from the publisher's MediaMTX source type when the session started.
- `stream_kinds`: `device` or `external`.
- `sources`, `local_recording`: from the app's source report (see
  `GET /api/v1/devices/me/state`); `null` / `unknown` without one.
- `end_reasons`: `device_stop`, `panel_stop`, `system_stop`,
  `usb_grabber_lost`, `device_error` (stop report), `unpaired`, `no_signal`,
  `stream_deleted`, and `open` for sessions still running.
- `frequency`: installations by their number of sessions in the period;
  always the four buckets `1`, `2-5`, `6-20`, `21+` in this order.
- Sessions without `install_id` (`external` streams, devices that send no
  `X-Rdest-Install-Id`, such as apps before 1.11.0, and a session opened right
  after a re-pair, before the pair request's app fields reach the new device
  row) count in `sessions`,
  `active_teams` and `active_streams`, not in the installation numbers or
  `frequency`.
- `null` stands for unknown in `app_version`, `app_version_code`, `sdk`,
  `release`, `model` (header missing or invalid; in `downloads`: not
  readable from the APK) and `source`.

The other lists are ordered by count descending, then by key: version code
and SDK descending, other keys ascending as strings ignoring letter case
(`"1.10.0"` before `"1.9.0"`, `"motorola …"` before `"Samsung …"`), `null`
last. `downloads` ranks by `app + other`;
`versions_per_day` is ordered by day first.

Where sessions come from (`stream_sessions`):

- The liveness loop samples MediaMTX every second. A session starts when a
  path of an existing stream is alive (ready, counter advanced within 5 s)
  and its byte counter grew since the previous successful sample, and the
  stream has no open session. The first sample after a server restart starts
  nothing; a live path without a stream opens nothing.
- At start a `device` session copies `install_id`, `app_version` and
  `app_version_code` from the stream's device row (see "App identification
  headers"); `external` sessions have none.
- `last_alive_at` moves to each sample in which the path is alive and its
  counter grew. An open session stores it once it is 30 s or more ahead of
  the stored value, so the stored one lags by up to 30 s.
- A path not alive through 60 s of successful samples closes the session as
  `no_signal` with `ended_at` = `last_alive_at`; coming back earlier continues
  the same session. Failed samples stop the clock: they neither count towards
  the 60 s nor close anything.
- Stop reports, unpairing, re-pairing a live stream and stream deletion: see
  `POST /devices/me/stopped`, `DELETE /admin/devices/{id}`,
  `POST /devices/pair`, `DELETE /admin/streams/{id}`.
- At server start, open sessions with `last_alive_at` older than 60 s are
  closed as `no_signal` at `last_alive_at`, and open sessions of deleted
  streams as `stream_deleted`; the others continue if their path is alive
  again, else they close after 60 s of silence.
- Store writes run off the sampling loop, each bounded to 5 s; after a
  failed write the rows wait 10 s and are written again.

### DELETE /api/v1/admin/streams/{id}
`204`. Cascades: pins, devices, recording labels and the rows of app uploads
of the stream are deleted. The upload files stay on disk until the hourly
cleanup removes them as orphans (files older than 1 h without a row).
Usage statistics stay: the stream's open session is closed with `end_reason`
= `stream_deleted` at its `last_alive_at`, and all its sessions keep their
rows with `stream_id` = NULL (team kept).

### POST /api/v1/admin/streams/{id}/pins
Generates a new one-time PIN, TTL 10 minutes. Any prior **unused** PINs for the stream are invalidated.
`201` → `{ "pin": "483920", "expires_at": "2026-07-22T12:34:56Z" }`

### POST /api/v1/admin/streams/{id}/stop

Remotely stop a running stream. Stamps the paired device's `stop_requested_at`;
the phone picks it up on its next `GET /devices/me/state` poll and gracefully
ends its session (MediaProjection off, screen capture stops). No MediaMTX kick —
the media ends when the phone stops publishing, so there is no reconnect fight.
Latency ≈ the poll interval (~10s).

- `204 No Content` — command recorded.
- `409 no_device` — the stream has no paired device to stop (e.g. `external` kind).
- `404 stream_not_found`.

### DELETE /api/v1/admin/devices/{id}
Revokes the device token (device gets 401 on next refresh). `204`.
In the same transaction the stream's publish password is rotated and its stop
reason becomes `unpaired`; only then is the live publisher, if any, kicked.
The stream's open session is closed with `end_reason` = `unpaired` at its
`last_alive_at`; usage statistics stay (the device row's app fields go with
the row).

### GET /api/v1/admin/users

Searchable, paginated view of the **local users cache** (a mirror of the
Zitadel directory, kept in sync by a background loop and by
`POST /admin/users/sync` — see below). This endpoint never calls Zitadel
directly; it only opportunistically kicks a background refresh when the
cache looks stale (last sync attempt older than 60 s). Because it reads the
cache, **a missing `ZITADEL_PAT` no longer makes it answer 503** — it just
serves whatever the cache has (possibly empty, or stale) and reports that
degradation via `directory` in the response.

Query params (all optional):

| Param | Meaning |
|---|---|
| `q` | case-insensitive substring match against `display_name`, `email`, `username`; the `sub` match is case-sensitive (subs are numeric in practice) |
| `state` | `active`, `inactive` or `deleted`; omit for all states. `400 invalid_state` for any other value |
| `no_team` | `"true"` — only users with no team membership |
| `limit` | page size, default `50`, clamped to `1..200` |
| `offset` | page offset, default `0` |

```json
{
  "users": [ {
    "sub": "100000000000000001",
    "email": "john@example.com",
    "display_name": "John Doe",
    "username": "jdoe",
    "state": "active",
    "is_admin": false,
    "blocked": false,
    "locked": false,
    "teams": [ { "id": "7c9e...", "name": "Team A", "color": "#3b82f6", "role": "member" } ],
    "synced_at": "2026-08-30T09:00:00Z"
  } ],
  "total": 1,
  "directory": { "configured": true, "degraded": false, "last_sync_at": "2026-08-30T09:00:00Z" }
}
```

- `state` — `active` | `inactive` | `deleted` (Zitadel account state, mirrored
  as-is; `deleted` means the user disappeared from the last successful
  directory listing, not that the row was purged — deleted users stay
  searchable for history/audit).
- `is_admin` — mirrored from the Zitadel project's `admin` role grants (best
  effort; see `directory.degraded` and `docs/zitadel.md` for when this can go
  stale). `blocked` is a **local** denylist column, never sourced from
  Zitadel or touched by the directory sync — it is set/cleared entirely by
  the server's own admin actions (phase 3).
- `locked` — Zitadel locked the account after too many wrong passwords or
  one-time codes (Zitadel state `USER_STATE_LOCKED`), mirrored by the
  directory sync. Such a user has `state: "active"`: a lockout refuses new
  sign-ins only and ends no session. `POST /admin/users/{sub}/unlock` clears
  it.
- `teams[].role` — the user's role in that team (`member` | `lead`).
- `synced_at` — `null` if the user was never seen by a directory sync.
- `directory.configured` — `false` when `ZITADEL_PAT`/`ZITADEL_ISSUER` is not
  set (the cache then only ever has whatever was synced previously, i.e.
  usually nothing).
- `directory.degraded` — `true` when directory sync is configured but the
  most recent pass failed (PAT invalid/expired, Zitadel unreachable, etc.);
  the cache still serves its last known data.
- `directory.last_sync_at` — timestamp of the last **successful** sync pass,
  `null` if none yet.

### POST /api/v1/admin/users/sync

Forces one synchronous directory sync pass (list users from Zitadel,
best-effort refresh the `is_admin` mirror from project role grants, upsert
the cache, mark accounts that two complete listings by passes started at
least 10 minutes apart lack `deleted`), after waiting for a pass already
running. Used by the "Sync" action in the users panel. The
background loop runs its own pass every 10 minutes on the server process's
monotonic clock (a restart starts it again with a pass), whatever other
passes run in between; the server starts extra ones after
it creates an account and, when the last pass is over a minute old, when
`GET /admin/users` is called or a token carries an admin role the users
cache no longer records. A manual pass applies a console deactivation at once;
it marks a console deletion only once 10 minutes have passed since the
first pass that missed the account started: with or without it the
deletion takes from 10 minutes less one listing (at most 30 s) to 20
minutes plus two passes, shorter than with the loop alone only when that
first pass was not one of the loop's own (`docs/security.md`, "Revocation
before a token expires", has the bound, restarts and clock steps
included).

- `200 OK` → `{ "synced": 42, "marked_deleted": 0, "last_sync_at": "2026-08-30T09:00:00Z" }`
  — `synced` is the number of users upserted this pass, `marked_deleted` the
  number of cached users this pass marked `deleted` (absent from this and
  the previous complete listing; 0 after an incomplete listing). Every
  call fetches the listing anew.
- `503 zitadel_pat_missing` — `ZITADEL_PAT` (or `ZITADEL_ISSUER`) is not
  configured; the rest of the API keeps working.
- `502 zitadel_unavailable` — Zitadel rejected the PAT or is unreachable
  (details in server logs).

### Account lifecycle & roles (Phase 3)

Account create/deactivate/delete and admin-role grant/revoke are **write**
operations against Zitadel — distinct from the read-only directory sync
above. They all need a service-user PAT with **write** permissions (see
`docs/zitadel.md`, "Account operations"); a PAT that only has
read access (Stage 3 setup) makes every endpoint below answer
`503 zitadel_write_unavailable` while the rest of the panel keeps working.

Common error mapping (every endpoint on this page **except** `POST
/admin/users/{sub}/purge`, which never calls Zitadel at all and has its own
error codes documented in its own section below):

| Status | Code | When |
|---|---|---|
| `503` | `zitadel_write_unavailable` | `ZITADEL_PAT` not configured, the service user lacks write access, or (grant/revoke only) `ZITADEL_PROJECT_ID` is unset |
| `503` | `email_unavailable` | `POST /admin/users` in invite mode only: `email_enabled` is `false` (see `GET /config`) |
| `502` | `zitadel_unavailable` | Zitadel is unreachable or returned an unexpected error (details in server logs) |
| `404` | `user_not_found` | the target `sub` does not exist in Zitadel (deactivate/reactivate/grant/revoke only — `POST /admin/users` creates a new sub, so it never hits this; `DELETE /admin/users/{sub}` is the one exception, see below — it tolerates a missing Zitadel user instead of 404ing) |

### POST /api/v1/admin/users

Creates a new Zitadel human user (account creation, not an invite to an
existing one).

Request: `{ "email": "...", "display_name": "...", "mode": "invite" | "password", "password": "..." }`

- `mode: "invite"` — account is created without credentials; `password` must
  be absent/empty. While `email_enabled` is `false` (`GET /config`) the request
  answers `503 email_unavailable` right after the body is decoded, before
  any other validation. Otherwise Zitadel is asked to send an invite-code
  e-mail — a refused request is **not** a request failure, it just comes
  back as `"invite_sent": false` (and a server-side warning log); the account
  exists either way and the admin can resend/reset from the Zitadel console.
  `"invite_sent": true` only means Zitadel accepted the request; delivery is
  asynchronous.
- `mode: "password"` — `password` is required, minimum 8 characters, set with
  `changeRequired: true` (the user must change it at first login). No invite
  e-mail is sent in this mode; `invite_sent` is always `false`. The e-mail
  address is not verified: on the bundled stack with `SMTP_HOST` set, the
  first login also asks for the verification code Zitadel mails.

`201`:

```json
{ "sub": "100000000000000001", "email": "new@example.com", "display_name": "New Person", "invite_sent": true }
```

The new account also lands in the local users cache immediately (best-effort
upsert) so it shows up in `GET /admin/users` without waiting for the next
directory sync pass, and a background sync is kicked to reconcile fully. The
cache row's `invited_by` is recorded as the creating admin's sub (same
mechanism as `POST /teams/{id}/invites`'s lead-invite path, above) — a
background directory sync never touches this column once set, same as
`blocked`.

Errors: `400 invalid_email` (not a valid address), `400 invalid_mode` (not
`invite`/`password`), `400 invalid_password` (password mode: missing or
under 8 characters; invite mode: password present), `400 password_policy`
(Zitadel rejected the password against its complexity policy — message
passed through), `409 email_taken`, `503 email_unavailable` (invite mode
while `email_enabled` is `false`), plus the common mapping above.

### POST /api/v1/admin/users/{sub}/deactivate

`204`. Deactivates the account in Zitadel, then mirrors `state = "inactive"`
and `blocked = true` locally and **immediately refreshes the denylist** — see
"Denylist & immediacy" below. Guards (checked before the Zitadel call):
`400 cannot_target_self`, `409 last_admin`.

### POST /api/v1/admin/users/{sub}/reactivate

`204`. No guards — reactivating an account only restores access, so it can
never remove the last admin or lock the caller out. Reactivates in Zitadel,
mirrors `state = "active"` and `blocked = false`, refreshes the denylist
(access is restored on the very next request, mid-token-lifetime).

### POST /api/v1/admin/users/{sub}/unlock

`204`. Unlocks the account in Zitadel (`POST /v2/users/{id}/unlock`) and
mirrors `locked = false`; directory syncs within the next minute keep that
mirror even if their listing still shows the lock, later ones mirror
Zitadel again. No guards.
Audit action `user.unlock`. Errors as for `reactivate`: a refusal for
lack of permission is `503 zitadel_write_unavailable`, an unknown account
`404 user_not_found`. When Zitadel refuses the unlock otherwise, the
server reads the account's state (`GET /v2/users/{id}`) and answers by it;
Zitadel refuses an account that is not locked with a 4xx:

| State in Zitadel | Answer |
|---|---|
| `ACTIVE` (not locked any more) | `204`, audited, mirror cleared |
| `INACTIVE`, after a 4xx | `409 user_not_locked`, "the account is not locked: it is deactivated" |
| `INITIAL`, after a 4xx | `409 user_not_locked`, "the account is not locked: it has not completed its first sign-in" |
| `DELETED`, after a 4xx | `404 user_not_found` |
| any other state, a refusal other than a 4xx, or the state cannot be read | `502 zitadel_unavailable` |

A `409` writes no audit entry and leaves the mirror as it was.

### DELETE /api/v1/admin/users/{sub}

`204`. Permanently deletes the account in Zitadel, then mirrors
`state = "deleted"` and `blocked = true` locally, removes every team
membership of the sub and every saved view they own (both cascades — a
deleted user leaves no dangling references), and refreshes the denylist.
Guards (before the Zitadel call): `400 cannot_target_self`, `409 last_admin`.

**Ghost-tolerant, unlike every other endpoint on this page** — this is the
one place a missing Zitadel user is not an error:

- If the local cache row is already `state = "deleted"` (e.g. a previous
  delete's Zitadel leg succeeded but the process died before the local
  cleanup ran), the Zitadel call is **skipped entirely** — there is nothing
  left to delete upstream — and the handler goes straight to the local
  cleanup below.
- Otherwise, if Zitadel answers with "user not found" (deleted directly from
  the Zitadel console, bypassing this API), the server logs a warning and
  **proceeds with the local cleanup** instead of returning `404
  user_not_found`. The account is gone upstream either way, so refusing the
  local cleanup would leave the cache row, its memberships and its views
  stuck forever with no way to purge them (the admin UI hides every other
  action on a `deleted` row, so a 404 here was a dead end).
- Every other Zitadel error (unreachable, forbidden, etc.) still maps
  normally via the common table above and aborts before any local mutation.

Audit `details` records `memberships_removed`/`views_removed` counts, plus
`zitadel_missing: true` on the two tolerant paths above (`false` on a normal
delete) — see the action catalogue below.

The cache row this leaves behind (`state = "deleted"`) is a tombstone: as
long as it exists, an admin can still resolve the sub of any past audit
entry about this user (the audit log's `target` column is always the raw
sub — never joined to a name, see the action catalogue below) back to a
name/e-mail by searching the users list for it. `POST
/admin/users/{sub}/purge` below clears that tombstone out for good — after
that, this cross-reference is gone (unless the entry's own `details` happen
to carry an e-mail, e.g. `user.create`/`user.delete`/`user.purge`).

### POST /api/v1/admin/users/{sub}/purge

`204`. Permanently removes a deleted-user **tombstone** row from the local
users cache — not an account deletion (the account is already gone, handled
by `DELETE /admin/users/{sub}` above, or was already a ghost); this just
clears the leftover cache row so it stops cluttering the users list. Also
removes any team memberships/saved views still hanging off the sub (normally
none, since `DELETE .../users/{sub}` already did that, but harmless to repeat
for a ghost tombstone that skipped it).

Only a row in `state = "deleted"` is eligible:

- `404 user_not_found` — no such sub in the cache.
- `409 not_deleted` — the sub exists but is not a tombstone (`active` or
  `inactive`); purge only ever targets already-deleted rows.

Unlike every other endpoint on this page, **no Zitadel call is made at
all** — there is nothing left upstream to touch. In the same statement the
sub is recorded as revoked for 30 days (table `revoked_subjects`): a token
issued before the deletion that has not expired yet still gets
`401 account_blocked`, the denylist keeps the sub, and a directory listing
that still shows it does not recreate its row. 30 days exceed any access
token lifetime Zitadel issues by default (12 h); an instance configured for
longer-lived tokens keeps them usable after that hold. Revocations older
than 30 days are removed by later purges. The revocation does not check
Zitadel: it also refuses an account that still exists there (a row the
sync marked `deleted` by mistake, or one deleted here while already
`deleted`, which skips Zitadel) and an account created in Zitadel later
with the same ID. No endpoint lifts it; the operator deletes the sub from
`revoked_subjects` ([self-hosting.md](self-hosting.md), "Operations",
purged accounts).

Audit `details` records `email`/`display_name` (the tombstone's last-known
identity, captured from the row right before it is deleted — see the action
catalogue below) plus `memberships_removed`/`views_removed` counts.

**Note:** once purged, older audit entries that targeted this sub (e.g. a
prior `user.delete`) are no longer resolvable to a name via the users
list — they showed only the raw sub to begin with, and the tombstone row
that let an admin look that sub up is now gone too.

### POST /api/v1/admin/users/{sub}/admin

Grants the `admin` project role. `204`. Idempotent (already-admin is a
no-op success). No guards — granting never removes anyone's access.
Additionally answers `503 zitadel_write_unavailable` if `ZITADEL_PROJECT_ID`
is unset (grants are project-scoped; see `docs/zitadel.md`).

### DELETE /api/v1/admin/users/{sub}/admin

Revokes the `admin` project role. `204`. Idempotent (no existing grant is a
no-op success). Guards (before the Zitadel call): `400 cannot_target_self`,
`409 last_admin`. Same `ZITADEL_PROJECT_ID` requirement as the grant above.

### Guards: `cannot_target_self` / `last_admin`

Applied by deactivate, delete and admin-revoke — never by create,
reactivate or admin-grant:

- **`400 cannot_target_self`** — the target `{sub}` equals the caller's own
  JWT `sub` (or `static-admin` for the static token). You cannot deactivate,
  delete or self-revoke-admin your own account through this API — do it as
  another admin, or via the Zitadel console.
- **`409 last_admin`** — the target is currently a *usable* active admin
  (`is_admin && state == "active" && !blocked` in the local mirror) **and**
  it is the only one (`CountActiveAdmins() <= 1`). The check runs against the
  mirror, not a live Zitadel call, so it can only be as fresh as the last
  sync/write. If the target is already inactive, blocked or not an admin,
  this guard never fires even though the operation is otherwise destructive
  — there is no "last admin" to protect.

Both guards run **before** the Zitadel call, so a blocked request never
touches Zitadel at all.

The `last_admin` guard relies entirely on the locally mirrored `is_admin`
flag, which is only ever populated by the grants sync — when
`ZITADEL_PROJECT_ID` is unset that sync never runs (see `docs/zitadel.md`),
so every mirrored `is_admin` stays `false`, `CountActiveAdmins()` reads `0`,
and the guard never fires; keep `ADMIN_TOKEN` configured in that mode as the
only remaining lockout recovery.

### Denylist & immediacy

The denylist is the in-memory set of subs with `blocked = true` in the local
users cache and of subs purged less than 30 days ago (`revoked_subjects`,
`POST /admin/users/{sub}/purge`) — see "Denylist (Phase 3)" in Authentication above for the
`401 account_blocked` behavior it triggers. Two different sources set
`blocked`, with very different latency:

- **Panel-initiated** (deactivate/delete through this API) — `blocked` is
  set locally and the denylist is refreshed **synchronously**, in the same
  request. A blocked user's very next API call, even with a JWT that is
  still cryptographically valid and unexpired, gets `401 account_blocked`.
- **Zitadel-console-initiated** (an admin deactivates/deletes the user
  directly in the Zitadel console, bypassing this API entirely) — the
  directory sync mirrors the Zitadel `state` field, but **never touches
  `blocked`** (`blocked` is a purely local column, owned only by this API's
  own write endpoints). A console-side deactivation takes effect once the
  directory sync (every 10 min, or `POST /admin/users/sync`) has mirrored the
  new `state`: from then on the users cache check (Authentication above)
  answers `401 account_blocked`. An admin role revoked in the console takes
  effect the same way. A console-side deletion takes effect at the second
  complete listing without the account, taken at least 10 minutes after
  the first: from 10 minutes less one listing (at most 30 s) to 20 minutes
  plus two passes after the deletion, while the passes succeed and the
  server is not restarted. `POST /admin/users/sync` counts as such a
  listing once 10 minutes have passed since the first missing pass
  started, so it never makes the delay shorter than that
  (`docs/security.md`, "Revocation before a token expires", has the bound
  in full).

A background loop also refreshes the denylist every 15 s regardless (covers
multi-replica deployments where the write landed on a different instance).

Two more edge cases worth knowing:

- **Console-side reactivation does not clear a panel-side block.** If an
  admin deactivated the account through this API (`blocked = true`) and then
  someone reactivates it directly in the Zitadel console, the state sync
  mirrors `state = "active"` but, as above, never touches `blocked` — the
  user stays `401 account_blocked` here. There is no direct "unblock"
  action; the fix is to run this API's deactivate then reactivate on the
  account (`blocked` gets set then cleared as a pair), which also re-syncs
  `state`.
- **Already-issued playback tokens are unaffected by a block.** A playback
  token minted before the block keeps working for the rest of its ≤5-minute
  TTL — blocking only stops *new* `requireUser`/`requireAdmin` calls (and
  therefore new token issuance); it does not revoke tokens already handed
  out.

### POST /api/v1/admin/teams
Request: `{ "name": "Team A" }` → `201` `{ "id", "name", "created_at" }`.
Errors: `400 invalid_name` (empty or longer than 100 characters),
`409 team_exists` (name is unique).

### GET /api/v1/admin/teams
`200` → `{ "teams": [ { "id", "name", "color", "created_at", "member_count", "stream_count" } ] }`

Team objects everywhere (including the `team` ref attached to streams and
`GET /me`) carry `"color"`: `'#rrggbb'` or `''` (no color). The panel uses it
as the background of team chips/badges.

### PATCH /api/v1/admin/teams/{id}

Partial update; only the fields present in the body change:

- `"name": "Team B"` — trimmed, 1–100 characters (`400 invalid_name`);
  `409 team_exists` if another team already has that name.
- `"color": "#3b82f6"` — lowercased/validated `#rrggbb`; `""` clears it
  (`400 invalid_color` otherwise).

`200` → the full team object. Errors: `400 invalid_color`, `400 invalid_name`,
`400 invalid_request` (no known field present), `409 team_exists`,
`404 team_not_found`.

### GET /api/v1/admin/teams/{id}

`200` →

```json
{
  "team": { "id": "7c9e...", "name": "Team A", "color": "#3b82f6", "created_at": "..." },
  "members": [ {
    "user_sub": "3089...",
    "display_name": "John Doe",
    "email": "john@example.com",
    "role": "member",
    "added_at": "2026-08-01T09:00:00Z",
    "added_by": "1122...",
    "state": "active"
  } ],
  "streams": [ { "id": "1e8e...", "name": "Desk 1", "path": "s-7f3a2b" } ]
}
```

- `display_name`/`email` are resolved best-effort from the local users cache
  (LEFT JOIN, not a live Zitadel call) and omitted when unknown (e.g. the
  user was never synced).
- `role` — `member` | `lead`, always present.
- `added_at` — RFC 3339, always present.
- `added_by` — `sub` of the admin who added the member; omitted when unknown
  (e.g. rows predating this field).
- `state` — the member's cached account state (`active`/`inactive`/`deleted`);
  omitted when the user is not in the local cache at all.
- `404 team_not_found`.

### DELETE /api/v1/admin/teams/{id}
`204`. Memberships are deleted; assigned streams get `team_id = NULL`
(they are **not** deleted). `404 team_not_found`.

Organization invites (`/admin/invites`) are documented in "Organization invites" above.

### PUT /api/v1/admin/teams/{id}/members

Two request shapes, single and batch, distinguished by the presence of
`members`.

**Single** — `{ "user_sub": "<zitadel user id>", "role": "member", "force": false }`
→ `204` (idempotent add). `role` defaults to `"member"` when omitted; the
only other value is `"lead"`. Re-adding an already-member user is a no-op
that **keeps their existing role** — `role` is silently ignored in that case
(`ON CONFLICT DO NOTHING`); to change an **existing** member's role, use
`PATCH /api/v1/admin/teams/{id}/members/{sub}` below.

- `400 invalid_user_sub` — `user_sub` empty.
- `400 invalid_role` — `role` not `member`/`lead`.
- `404 unknown_user` — `user_sub` is not a known **active** user in the local
  cache (deleted or never-synced users are rejected); pass `force: true` to
  add anyway (e.g. a user not yet caught by a directory sync).
- `404 team_not_found`.

**Batch** — `{ "members": [ { "user_sub": "...", "role": "member" }, ... ], "force": false }`
→ `200`:

```json
{ "added": ["3089..."], "failed": [ { "user_sub": "9999...", "error": "unknown_user" } ] }
```

- Per-member validation errors (`invalid_user_sub`, `invalid_role`,
  `unknown_user`, `internal_error`) land in `failed`, one entry per member;
  valid members are still added even if others in the same request fail.
  `force` applies to the whole batch (skips the `unknown_user` check for all
  members).
- `404 team_not_found` — the team itself does not exist (checked once,
  before processing any member).

### DELETE /api/v1/admin/teams/{id}/members/{user_sub}
`204` (idempotent). `404 team_not_found` for an unknown team.

### PATCH /api/v1/admin/teams/{id}/members/{sub}

Promotes or demotes an existing team member — this is how a `lead` gets
appointed (the `PUT` add-member endpoint above cannot set `lead` on an
already-existing row). Request: `{ "role": "member" | "lead" }` → `200` the
updated member object, same shape as one entry of `GET
/api/v1/admin/teams/{id}`'s `members` array (enriched from the local users
cache).

- `400 invalid_role` — `role` not `member`/`lead`.
- `404 team_not_found` — unknown/malformed team id.
- `404 member_not_found` — `sub` is not currently a member of this team.

### GET /api/v1/admin/audit

Audit trail of admin mutations (Phase 2), newest first, filterable and
cursor-paginated.

Query params (all optional):

| Param | Meaning |
|---|---|
| `limit` | page size, default `50`, clamped to `1..200` |
| `before` | cursor: only entries with `id` less than this value (from the previous page's `next_before`) |
| `actor` | case-insensitive substring match against the actor's `sub` or cached display name |
| `action` | prefix match against `action` (e.g. `team` matches every `team.*` action) |
| `target` | case-insensitive substring match against `target` |
| `from` / `to` | RFC 3339 timestamp bounds (inclusive) on `at`; `400 invalid_time` if unparsable |

```json
{
  "entries": [ {
    "id": 42,
    "at": "2026-09-03T09:00:00Z",
    "actor_sub": "100000000000000001",
    "actor_name": "John Doe",
    "action": "team.rename",
    "target": "7c9e...",
    "details": { "name": "Team B" }
  } ],
  "next_before": 42
}
```

- `actor_name` is resolved best-effort from the local users cache (LEFT JOIN)
  and omitted when unknown.
- `next_before` — pass as `before` to fetch the next page; `null` on the last
  page (fewer entries than `limit` were returned).
- `400 invalid_before` — `before` is not a positive integer.
- `400 invalid_time` — `from`/`to` is not a valid RFC 3339 timestamp.

An entry is written after a mutation has **already succeeded**, in a separate
best-effort step (a failed append is logged server-side but never fails the
request that triggered it — the mutation itself already went through). The
actor is the JWT `sub`, or `static-admin` when the caller authenticated with
`ADMIN_TOKEN`.

Full action catalogue:

| Action | Target | Details |
|---|---|---|
| `team.create` | team id | `{"name"}` (+ `"invite_id"` and actor = the new user's sub when created through `POST /public/invites/{token}/register`) |
| `team.rename` | team id | `{"name"}` (new name) |
| `team.recolor` | team id | `{"color"}` |
| `team.delete` | team id | `{"name"}` (name before deletion) |
| `team.member.add` | user sub | `{"team_id", "role"}` (+ `"force": true` when the add bypassed the known-user check) |
| `team.member.remove` | user sub | `{"team_id"}` |
| `team.member.role` | user sub | `{"team_id", "role"}` (new role, via admin `PATCH .../members/{sub}`) |
| `stream.create` | stream id | `{"name", "kind", "path"}` (+ `"team_id"` when created by a team lead via `POST /teams/{id}/streams`) |
| `stream.assign` | stream id | `{"team_id"}` |
| `stream.unassign` | stream id | `{}` |
| `stream.record` | stream id | `{"enabled"}` (admin `PATCH /admin/streams/{id}` or team-lead `PATCH /teams/{id}/streams/{sid}`) |
| `stream.stop` | stream id | `{}` (admin or team-lead endpoint) |
| `stream.delete` | stream id | `{"name", "path"}` (admin or team-lead endpoint) |
| `stream.restream.enable` | stream id | `{}` (admin or team-lead endpoint; the key is never logged) |
| `stream.restream.disable` | stream id | `{}` (admin or team-lead endpoint) |
| `stream.restream.rotate` | stream id | `{}` (admin or team-lead endpoint; the key is never logged) |
| `recording.label` | stream id | `{"start", "name", "pieces"}` (`name: ""` means the label was cleared; `pieces` = number of pieces named) |
| `recording.delete` | stream id | `{"start", "path", "pieces", "complete"}` (`complete: false` after `502 recording_delete_incomplete`) |
| `device.unpair` | device id | `{"path"}` (admin, `DELETE /admin/devices/{id}`); `{"path", "stream_id", "team_id"}` (team lead, `DELETE /teams/{id}/streams/{sid}/device`) |
| `view.publish` | view id | `{"name"}` (public link created or rotated, via `PUT /views/{id}/public`) |
| `view.unpublish` | view id | `{"name"}` (public link removed, via `DELETE /views/{id}/public`) |
| `pin.create` | stream id | `{}` (admin or team-lead endpoint) |
| `invite.create` | invite id | `{"note", "expires_at"}` |
| `invite.revoke` | invite id | `{}` |
| `invite.redeem` | invite id | `{"email", "team_id", "team_name"}` — actor is the **newly registered user's sub** |
| `user.create` | user sub | `{"email", "invite_sent": false}` |
| `user.invite` | user sub | `{"email", "invite_sent"}` (+ `"team_id"` when invited by a team lead via `POST /teams/{id}/invites`, immediately followed by a `team.member.add` entry unless the membership write failed) |
| `user.deactivate` | user sub | `{}` |
| `user.reactivate` | user sub | `{}` |
| `user.delete` | user sub | `{"email", "memberships_removed", "views_removed", "zitadel_missing"}` (`zitadel_missing: true` when the Zitadel leg was skipped/tolerated — ghost cleanup, see `DELETE /admin/users/{sub}` above) |
| `user.purge` | user sub | `{"email", "display_name", "memberships_removed", "views_removed"}` (identity captured from the tombstone row right before it is deleted — see `POST /admin/users/{sub}/purge` above) |
| `user.admin_grant` | user sub | `{}` |
| `user.admin_revoke` | user sub | `{}` |

`user.*` details never include `password`, regardless of the account's
creation mode — see "Account lifecycle & roles (Phase 3)" above.

Not audited: the `comment` field of `PATCH /admin/streams/{id}` (cosmetic),
`POST /admin/users/sync`, a restream `PUT` that asks for the state the stream
is already in, `POST /public/restream/{path}/playback`, and all read-only
(`GET`) endpoints.

### GET /api/v1/healthz
No auth. `200` `{"status":"ok"}` when HTTP + DB are up. Used by the compose healthcheck.

## MediaMTX auth hook

### POST /api/v1/mediamtx/auth

Called by MediaMTX (`authMethod: http`). Request body (from MediaMTX):
```json
{ "user": "...", "password": "...", "ip": "...", "action": "publish|read|...",
  "path": "...", "protocol": "rtsp", "id": "...", "query": "..." }
```

For WHEP the browser sends HTTP Basic auth; MediaMTX passes it through as
`user`/`password` with `protocol: "webrtc"`.

With `MEDIAMTX_HOOK_SECRET` set, a request without HTTP Basic
`mediamtx:<MEDIAMTX_HOOK_SECRET>` is answered `401` before its body is read;
MediaMTX sends it from the userinfo of `authHTTPAddress`. The server logs
such a refusal, and its access log line, once per caller address and
minute.

Decision:
- `action` `api`, `playback`, `metrics` or `pprof` (MediaMTX's own HTTP
  servers, `authHTTPExclude: []`) → `200` iff `user == "server"` and
  `password` is the server's MediaMTX credential (derived from
  `PLAYBACK_SECRET`; constant-time compare, no database lookup). A `200`
  here is not written to the access log.
- `action == "publish"` → `200` iff a stream exists with `path == path` **and** `user/password` match its publish credentials (constant-time compare). Else `401`.
  On `200` the stream's `last_publish_at` is set to now and its stop reason
  is cleared. A failure of that write is logged and does not change the
  answer.
- `action == "read"` → `200` iff **one of**
  - `user == "web"` and `password` is an unexpired playback token whose HMAC
    matches the requested `path`, **scope `"live"` or `"all"`** — issued by
    `POST /streams/{id}/playback` (`"all"`) or the public-view playback
    endpoint (`"live"`), or minted by the server for its own thumbnail and
    probe reads (`"live"`, 1 minute). Both scopes work here: live viewing is
    exactly what those links are for. Only the recordings media endpoint
    (`GET .../recordings/media`, above) draws the line at `"all"` only, **or**
  - `user == "embed"` and `password` is an unexpired `"live"` token from
    `POST /public/restream/{path}/playback`, signed with a secret derived
    from the stream's current non-empty restream key, **or**
  - `user == "restream"` and `password` equals the stream's non-empty
    restream key (RTSP/RTSPS, SRT `streamid=read:<path>:restream:<key>`,
    RTMP `?user=restream&pass=<key>`, WHEP Basic auth). An empty key
    (disabled) never matches, not even an empty password. The key is looked
    up only after the `web` check failed.
  Else `401`. All comparisons are constant-time. The `publish` branch never
  consults the restream key. The static `READ_USER`/`READ_PASS` reader of
  earlier releases is gone.
- any other action → `401`.

A publish without a user or a password, and a read that the `web` token
check refused when its password is empty or its user is neither `embed`
nor `restream`, are answered `401` without a database lookup (an RTSP
client's first request carries no credentials). The lookups run within
database slots per kind (publish, restream read), at most half of them (at
least one) per public client address as MediaMTX reports it in `ip`; a
private address shares them all: Caddy's for every WHIP and WHEP request,
and the bridge gateway's for IPv6 clients of RTSP, RTMP and SRT that
docker-proxy relays. When none frees up within 2 s the answer is `503`,
which MediaMTX treats as a denial of that attempt.

A denial is logged at Warn as `mediamtx auth denied` with ip, action, path
and protocol (never the password), with its access log line, once per
caller address (IPv6 by /64) and minute; further denials from that address
within the minute are not logged. WHIP and WHEP requests all carry Caddy's
address, so their denials share one line a minute. An RTSP request without
a user and a password (a client's first) is refused without a Warn line or
an access log line (Debug only).

## Environment variables

| Var | Meaning |
|---|---|
| `LISTEN_ADDR` | HTTP listen address, default `:8080` |
| `DB_URL` | Postgres DSN. `pool_max_conns` in its query sets the connection pool's maximum (at least 5, otherwise the server does not start); default 4 × max(5, CPUs), at most 40. Of this maximum P, an eighth each serves the MediaMTX auth hook's restream read lookups and the public restream routes, one connection PIN redemptions, and the hook's publish lookups get max(P/4, max(4, CPUs)), at most what the others leave once max(4, P/4) connections are reserved for authenticated work (at least one slot each; from `pool_max_conns` 8 the whole reserve stays free, at 5–7 P − 4). With the default P the publish gate has at least max(4, CPUs) slots up to 19 CPUs (19 above), the other two 2 slots up to 5 CPUs, CPUs/2 on 6–9 and 5 from 10, and the reserve is 5, the CPU count and 10 respectively. A larger `pool_max_conns` raises the restream read and route gates, which reach max(4, CPUs) slots from P = 8 × max(4, CPUs), and the reserve; the publish gate has at least max(4, CPUs) slots from P = 2 × max(4, CPUs) + 3 at the latest; PIN redemptions keep one |
| `ADMIN_TOKEN` | static admin bearer token (fallback; also satisfies requireUser) |
| `PUBLIC_RTSP_HOST` / `PUBLIC_RTSP_PORT` | public host:port used to compose `rtsp_url` for devices (default port 8554) |
| `PUBLIC_RTSP_TLS` / `PUBLIC_RTSP_TLS_PORT` | `true` fills `rtsps_url` (`rtsps://…@PUBLIC_RTSP_HOST:PUBLIC_RTSP_TLS_PORT/<path>`) in the stream and restream objects; default `false`, port `8322` |
| `PUBLIC_RTMP_PORT` / `PUBLIC_SRT_PORT` | ports in `rtmp_url` and `srt_url`, default `1935` and `8890` |
| `PUBLIC_RTMP_ENABLED` | the instance serves RTMP: fills `rtmp_url` in the stream object (publishing) and in the restream object (reading); default `false`, both `""` |
| `PUBLIC_SRT_ENABLED` | the instance serves SRT: fills `srt_url` in the stream object (publishing) and in the restream object (reading); default `false`, both `""` |
| `MEDIAMTX_HOOK_SECRET` | secret MediaMTX presents to the auth hook as HTTP Basic `mediamtx:<secret>`; empty (default) answers any caller. Without `DEV_MODE`, a non-empty value must be 32 or more letters and digits (`A–Z`, `a–z`, `0–9`) and not a placeholder |
| `THUMBNAIL_MAX_CONCURRENT` | most thumbnail captures (ffmpeg) running at once across streams, default `8`; below 1 or not a number stops the server at startup |
| `DEV_MODE` | local development only: `true` skips the strict checks at startup (`PLAYBACK_SECRET`, or a non-empty `ADMIN_TOKEN` or `MEDIAMTX_HOOK_SECRET`, that is a placeholder or shorter than 32 characters, a `MEDIAMTX_HOOK_SECRET` with anything but letters and digits, a `DB_URL` that cannot be parsed or has a placeholder password, `ZITADEL_ISSUER` without `ZITADEL_CLIENT_ID` or `ZITADEL_PROJECT_ID`); default `false` |
| `EMAIL_ENABLED` | whether Zitadel sends mail: `true` or `false` (case and surrounding spaces ignored) sets `email_enabled` in `GET /config` and with it user and team invitations by e-mail; empty follows `SMTP_HOST`; any other value stops the server at startup. Organization invite links do not depend on it; default empty |
| `SMTP_HOST` | with `EMAIL_ENABLED` empty, any non-empty value means Zitadel sends mail (the server sends none itself); default empty |
| `BOOTSTRAP_FILE` | result of the bundled `bootstrap` (issuer, client IDs, project ID, sync PAT), default `/bootstrap/rdeststream.json`; it fills the `ZITADEL_*` values the environment leaves empty, and is ignored as a whole when `ZITADEL_ISSUER` names another issuer; read at startup only |
| `BOOTSTRAP_REQUIRED` | `true` (`compose.yaml` sets it when `AUTH_DOMAIN` is set): with `ZITADEL_ISSUER` empty, a missing bootstrap file stops the server with `bootstrap result <BOOTSTRAP_FILE> missing; see "docker compose logs bootstrap"`, whatever `ADMIN_TOKEN` holds; default `false`, where a missing file is no error (a malformed one stops the server either way) |
| `ZITADEL_ISSUER` | OIDC issuer, e.g. `https://auth.example.com`; empty disables JWT auth |
| `ZITADEL_CLIENT_ID` | client id of the web app; accepted `aud` and `client_id`; required with `ZITADEL_ISSUER` unless `DEV_MODE=true` |
| `ZITADEL_APP_CLIENT_ID` | client id of the Native application from `docs/zitadel-app-login.md` (redirect URIs keyed on `PANEL_DOMAIN`'s host); accepted `aud` and `client_id`; served as `app_client_id` by `GET /api/v1/config` (optional; empty = no in-app login) |
| `ZITADEL_PROJECT_ID` | Zitadel project id; also accepted `aud`; names the only roles claim that counts (`urn:zitadel:iam:org:project:<id>:roles`); required with `ZITADEL_ISSUER` unless `DEV_MODE=true`. Also gates the `is_admin` mirror: when unset, the directory sync never queries project role grants and leaves every cached user's `is_admin` as-is (no error logged) — see `docs/zitadel.md` |
| `ZITADEL_PAT` | PAT of the `rdeststream-sync` service user; powers the directory sync behind `GET /admin/users`/`POST /admin/users/sync` and member-name resolution (optional — empty degrades `POST /admin/users/sync` to 503 and leaves the local users cache stale, but `GET /admin/users` keeps serving whatever the cache has) |
| `PLAYBACK_SECRET` | HMAC-SHA256 key for playback tokens (required); also derives the server's credential at MediaMTX's HTTP servers and the key that encrypts publish passwords, restream keys and invite tokens in the database (a changed value leaves those undecryptable; the server logs their number at each start) |
| `MEDIAMTX_API_URL` | MediaMTX control API, default `http://mediamtx:9997` |
| `PUBLIC_WHEP_BASE` | public WebRTC base URL for browser WHEP playback (`whep_url`), default `http://localhost:8889`; `compose.yaml` sets `https://${RTC_DOMAIN}`. Release builds of the Android app refuse `http://` URLs, `whep_url` and `whip_url` included |
| `WEBRTC_PUBLIC_BASE` | public WebRTC base URL for device WHIP ingest (`whip_url`); defaults to `PUBLIC_WHEP_BASE` (same MediaMTX `:8889`); `compose.yaml` sets `https://${RTC_DOMAIN}` |
| `MEDIAMTX_PLAYBACK_URL` | MediaMTX playback server (recordings), default `http://mediamtx:9996` (compose-internal) |
| `MEDIAMTX_RTSP_URL` | internal MediaMTX RTSP endpoint used by ffmpeg/ffprobe for thumbnails, stream stats and view reads (as `web` with a per-run playback token), default `rtsp://mediamtx:8554` |
| `RECORDINGS_DIR` | MediaMTX recordings directory (read-only mount), default `/recordings`: piece files, lengths and `size_bytes` of the recordings list and the source of the seekable MP4 served by `recordings/media`; an absent dir degrades the list to one recording per `/list` entry with `null` sizes and the media endpoint to the MediaMTX proxy (no seeking) |
| `RECORDING_JOIN_PARAMS` | which pieces join besides the gap: `same-codec` (default) — the same tracks and codecs, picture parameters (e.g. size) may differ; `identical` — also byte-identical codec parameters. A different track set or codec always splits. The list and the joined MP4 use the same value. Joined recordings whose picture size changes play and seek in Chrome and Firefox; Safari/iOS is unverified for them. An invalid value stops the server at startup |
| `RECORDING_JOIN_MAX_GAP` | largest gap between publisher sessions of a stream joined into one recording, Go duration (`10m`, `90s`), default `10m`; `0` = no joining: every session is its own recording, sessions without a video sample stay hidden, durations come from the files and sizes are sums of the files; an unparseable or negative value stops the server at startup |
| `RATE_LIMIT_PER_MIN` | requests per client bucket (an IPv4 address or an IPv6 /64) and minute across the SPA and API (`429 rate_limited` with `Retry-After`), default `1500`; `0` disables the limit; the health check, the MediaMTX auth hook and the embed status poll do not count |
| `TRUSTED_PROXIES` | comma-separated IP addresses, CIDR prefixes and host names of the reverse proxies whose `X-Forwarded-For` names the client; unset: `caddy` (the bundled proxy); set but empty: no peer is trusted and every limit counts the direct peer, so behind a proxy all clients share one bucket. A host name is resolved through DNS as a rooted name at start and again (at most every 5 s) when an unlisted private or loopback peer sends the header; while it does not resolve, the server logs once that it waits and trusts none of its addresses. An invalid entry stops the server at startup, also with `DEV_MODE=true` |
| `LEAD_MAX_STREAMS_PER_TEAM` | streams a team may have when a lead creates one (`409 stream_limit_reached`), default `50`; `0` = no limit; admins are not limited |
| `LEAD_MAX_RECORDING_STREAMS_PER_TEAM` | streams of a team with recording on, above which a lead cannot switch recording on (`409 recording_limit_reached`), default `50`; `0` = no limit |
| `LEAD_INVITES_PER_DAY` | e-mail invitations per lead in any 24 hours (`POST /teams/{id}/invites`, `429 rate_limited`), counted in memory, default `100`; `0` = no limit |
| `RECORDINGS_MIN_FREE_MB` | free space on `RECORDINGS_DIR`, in MiB, below which the server switches recording off on every path (checked every 10 s; back on at 1.5 times the value; `recording_paused` in `GET /admin/stats`; devices and leads read `record_enabled: false` and get `409 recording_paused` when switching on), default `1024`; `0` = never. The default also applies to a server upgraded from a version without this floor: with less than 1024 MiB free, recording stops at the first check after the upgrade |
| `RETENTION_DAYS` | above 0, a daily pass deletes audit entries, ended stream sessions and daily app activity and download rows older than that many days; default `0`: nothing is deleted |
| `APK_PATH` | Android APK offered by `GET /api/v1/app` and `GET /api/v1/app/download` (`compose.yaml`: `/apk/rdeststream.apk`); empty or no file: `available: false` and `404 apk_unavailable` |
| `APP_VERSION` | replaces the APK's `versionName` in `version` of `GET /api/v1/app` and in the download's file name; `version_code` always comes from the APK; default empty |
| `CHANGELOG_PATH` | release notes served by `GET /api/v1/app/changelog`; default `changelog.json` next to `APK_PATH` |
| `UPLOADS_DIR` | writable directory for recordings uploaded by the Android app (`<stream id>/<upload id>.mp4`), default `/uploads`; uploads answer `507 insufficient_storage` while it has less than 20 GiB free, and when it is missing or the server cannot write to it |
| `STATS_TZ` | IANA time zone whose calendar days the app usage statistics use (activity and download rows, session days, the `GET /admin/app-stats` period), default `UTC`; the zone database is compiled into the binary; an unknown zone stops the server at startup |
