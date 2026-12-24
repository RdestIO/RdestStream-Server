# Security notes

Operational security posture of the RdestStream stack and the assumptions
behind it. Running the stack: [self-hosting.md](self-hosting.md). Reporting
a vulnerability: [SECURITY.md](../SECURITY.md).

## Transport encryption

- **Panel + API + WHIP/WHEP signaling + Zitadel**: TLS via Caddy
  (Let's Encrypt by default, `ACME_CA` otherwise). Caddy reaches the server,
  MediaMTX's signalling and Zitadel over the compose networks in plain HTTP;
  none of them is published on the host.
- **WebRTC media**: DTLS-SRTP, encrypted end to end regardless of Caddy, so
  MediaMTX's `webrtcEncryption` stays `no`.
- **RTSP ingest**: RTSPS only by default (`rtspEncryption: strict`, port
  8322, SRTP on 8004/8005 udp; the API's `rtsps_url`). `rtsp_url` stays in API
  responses for compatibility but is not served. The RTSPS certificate is
  Caddy's certificate for `RTC_DOMAIN`, which `certsync` copies to MediaMTX
  and keeps current; until Caddy has one, a self-signed placeholder is
  served.
- **Plain ingest** (RTSP 8554, RTMP 1935, SRT 8890) is opened only by the
  overlay `compose.plain-ingest.yaml`. It sends publish credentials and video
  in cleartext.
- **MediaMTX auth hook** (`POST /api/v1/mediamtx/auth`): MediaMTX calls it
  over the compose network, and Caddy answers `403` for it on
  `PANEL_DOMAIN`. With `MEDIAMTX_HOOK_SECRET` set (`gen-env` generates it)
  the hook answers only requests that carry it as HTTP Basic
  `mediamtx:<secret>`, which MediaMTX sends from the userinfo of
  `authHTTPAddress`; unset, any container on the compose network can call it
  and the server warns at start. MediaMTX's log shows a failed hook call
  without the secret (masked as `***`, or not at all). A secret with a
  character Go's URL parser refuses in userinfo would make MediaMTX log the
  whole hook URL, secret included, at every hook call: the server refuses
  anything but letters and digits at start (not with `DEV_MODE`), and
  MediaMTX starts only once the server is healthy, unless it is started on
  its own (`--no-deps`). Whoever can run `docker compose logs` (root, the
  `docker` group) reads MediaMTX's log, which also lies in the container's
  log files under `/var/lib/docker/containers` (root only).
- **MediaMTX's HTTP servers** (control API 9997, recordings playback 9996,
  metrics, pprof) are not published, and on the compose network they ask the
  hook too (`authHTTPExclude: []`): the hook accepts for them only the
  server's own credential, user `server` and a password derived from
  `PLAYBACK_SECRET` (HKDF-SHA256, own label), compared in constant time
  without a database lookup. Every other container, Caddy, Zitadel and a
  compromised one included, gets `401`. The server's own reads for
  thumbnails and resolution probes use a playback token minted per run for
  that one path (1 minute), so no long-lived credential that can read every
  stream exists.
- **Zitadel**: Caddy answers `404` for `/debug/*` on `AUTH_DOMAIN`.
  Self-registration is off at instance creation.

## Authentication & authorization

- Admin/user access: Zitadel OIDC (RS256 JWT verified against JWKS; iss, exp,
  audience checked). Only access tokens are accepted: `jti` and `nbf` are
  required and an ID-token claim (`at_hash`, `c_hash`, `nonce`, `auth_time`,
  `azp`, `sid`, `amr`) refuses the token. With `ZITADEL_PROJECT_ID` set
  (required with `ZITADEL_ISSUER` outside `DEV_MODE`), a token's
  `client_id`, when present, must be `ZITADEL_CLIENT_ID` (web panel) or
  `ZITADEL_APP_CLIENT_ID` (Android app): `aud` cannot tell the clients
  apart, because Zitadel puts every client ID of the project and the
  project ID into every token. A token without `client_id` passes this
  rule. Roles are read only from
  `urn:zitadel:iam:org:project:<ZITADEL_PROJECT_ID>:roles`; the flat
  `urn:zitadel:iam:org:project:roles` claim, which does not name the project
  that granted the role, is ignored, so a role granted in another project of
  the same Zitadel instance never applies. Without a project ID (dev) the
  flat claim is read and `client_id` is not checked. The panel's logout sends
  `id_token_hint`, so Zitadel ends the session without an account picker; the
  ID token that this puts into the logout URL, and so into browser history,
  is refused as a Bearer. The Android app logs out without the hint and lands
  on Zitadel's account picker. The static `ADMIN_TOKEN` is
  optional and off by default — it is an all-powerful, non-rotatable bearer,
  so prod should rely on OIDC.
- The Android app's application (`RdestStream Android`, created by
  `bootstrap`) has one login redirect URI per build of the app, keyed on
  the panel's host: `pl.rdest.screenstream:/auth/callback/<host>` (release)
  and `pl.rdest.screenstream.dev:/auth/callback/<host>` (debug), where
  `<host>` is `PANEL_DOMAIN`'s host in lower case, without the port and a
  trailing dot (`redirectKeyOfHost`, `internal/bootstrap/ensure.go`); the
  post-logout URIs are `…:/auth/logout`. The app computes the key from the
  address it logs in to and takes a code only on it, so the Zitadel of
  another deployment, which does not hold this server's key, cannot
  complete a login started for this server (OAuth mix-up). Zitadel v4.23.2
  matches these URIs as exact strings: `scripts/e2e-selfhost.sh` checks that
  it refuses the bare `:/auth`, another host's key and extensions of the
  key. Development mode stays off, so Zitadel accepts no redirect URI
  pattern. Any app on a phone
  can claim either scheme and receive the code of a sign-in started on that
  phone; the app sends a PKCE challenge, so the code is useless without the
  verifier, which stays in the app that started the sign-in. The `.dev`
  pair stays registered for that reason, and a release build never accepts
  the `.dev` scheme. `bootstrap` restores the configuration on every `up`
  and removes redirect URIs added in the console, keys of other names of
  the server included. To drop the `.dev` pair, remove it from
  `nativeAppSchemes` in `internal/bootstrap/ensure.go` and rebuild the
  server image; with an external Zitadel, leave it out when creating the
  application ([zitadel-app-login.md](zitadel-app-login.md)). `bootstrap`
  refuses a `PANEL_DOMAIN` whose host the app cannot log in to (not ASCII,
  outside the host grammar of Android's `java.net.URI`, or a number that is
  not a canonical IPv4 address), except an IPv6 address, which has no key:
  the application's only redirect URI is then
  `pl.rdest.screenstream:/auth/unused`, outside `/auth/callback/`, so the
  app never takes a login return on it. It replaces the keys of an earlier
  panel host (Zitadel keeps the list when an update sends an empty one),
  and `bootstrap` says so in a warning on every run.
- The login policy's default redirect URI, where Zitadel's login UI sends a
  user it holds no sign-in request for (from v4.23.2 also after a mail link
  opened in another browser or after an hour), is `https://<PANEL_DOMAIN>/`:
  `bootstrap` sets it on every run in the instance's default policy and in
  the RdestStream organization's own policy, if any, and replaces a value
  set in the console; the policy's other fields keep their values
  (`scripts/e2e-selfhost.sh` checks the instance's whole policy after the
  first run and after runs over values an operator set; the
  organization's own policy goes through the same update). It is built from
  `PANEL_DOMAIN` alone, like the panel's redirect URIs, never from a
  request. Zitadel v4.23.2 accepts an `http` or `https` default only with
  a host, and the login UI follows it only with a scheme it does not block
  (`javascript:`, `data:`, `file:` and the like). A `DEFAULT_REDIRECT_URI`
  on `zitadel-login` would take precedence; `compose.yaml` sets none.
- Revocation before a token expires: every request with a Zitadel token
  reads the caller's row of the local users table (one primary-key lookup
  per request) and gets `401 account_blocked` when the row is blocked or
  its state is not active. A deactivation or deletion through the panel
  applies at once. A deactivation made in Zitadel's console applies at the
  directory sync's next pass: within 10 minutes plus one pass (a pass gives
  up after 30 s), at once with the panel's "Sync". A deletion there
  applies 10 to 20 minutes after the later of the deletion and the moment
  the account's row turns 10 minutes old, plus up to two passes and the
  time Zitadel takes to drop the account from its listing. The sync counts
  an account as deleted only when two complete listings lack it (every page
  reporting the same total, no account repeated, the rows read matching
  that total), taken by passes that started at least 10 minutes apart
  (passes in between count nothing; passes never run at once, a manual
  sync waits for the running one), and the account's row is 10 minutes
  old. The sync's own passes run every 10 minutes whatever other passes
  run in between. The others are the panel's "Sync" and passes the
  server starts after it creates an account (admin, invitation link, lead
  invitation) and, when the last pass is over a minute old, when an admin
  lists the users or a token carries an admin role the server no longer
  records. A manual sync marks the account as soon as 10 minutes have
  passed since the first pass that missed it, so it shortens the wait only
  when that first pass was not one of the sync's own. The 10 minutes count
  from the start of that first pass, whose listing can take up to 30 s, so
  the account can be marked up to 30 s less than 10 minutes after the
  deletion. The bound holds while the passes succeed and list completely:
  a failed pass counts nothing and is retried after 2 s, the wait doubling
  up to 64 s. The passes and the 10-minute spacing of two misses run on the
  monotonic clock of the server process, so a step of the server's clock
  moves neither. A restart of the server starts the cadence again (a pass
  at once, then every 10 minutes) and counts from the server's clock
  again, but from no earlier than the latest first miss recorded. An
  account missed before a restart is therefore marked at the latest by the
  restarted server's second own pass, 10 minutes after its first pass plus
  up to two passes (a kicked or manual pass that holds the slot when the
  own pass falls due counts nothing and delays it by up to 30 s), which can
  be more than 20 minutes after the deletion. If, between the start of the
  previous server process and the restart, the server's clock went forward
  by S, net, or the host was suspended or the VM paused for S without the
  monotonic clock counting it (it never counts a suspend; for a VM pause
  it depends on the hypervisor), two misses 10 minutes − S apart can
  count. The row's age compares the server's clock with the row's creation
  time, which comes from the database's clock: a step of S moves the
  moment a row counts as 10 minutes old by S (later for a backward step,
  earlier for a forward one), which matters only for a row created within
  10 minutes + S of the step. A Zitadel users projection that stays partial
  across two such passes still marks the accounts it lacks; the next complete listing that
  shows them restores them. It keeps a state or
  admin flag the panel wrote for 10 minutes, so a console change made in
  that time applies after them. While the sync fails, a state it wrote last
  keeps applying, also to an account restored in Zitadel's console. A
  purged account's subject stays refused for 30 days (`revoked_subjects`,
  checked when the caller has no row): a token issued before the deletion
  gets `401 account_blocked` until it expires, provided Zitadel issues
  tokens for less than 30 days (its default is 12 h). A purge accepts any
  row in state `deleted`, so it also refuses, for those 30 days, an account
  that still exists in Zitadel (a row the sync marked deleted by mistake,
  or a panel deletion of a row already `deleted`, which does not reach
  Zitadel) and an account created in Zitadel later with the same ID
  (Zitadel's API accepts an ID chosen by the caller). The sync does not
  recreate its row and the panel cannot lift the refusal; the operator
  lifts it in the database with
  `DELETE FROM revoked_subjects WHERE sub = '<sub>'`
  ([self-hosting.md](self-hosting.md), "Operations", purged accounts, gives
  the command). A JWT with the
  subject `static-admin` is refused, so it can never pass for the static
  token's identity.
  An `admin` role in the token counts only while the row does not say
  otherwise: once the directory sync (with a successful grants listing) or
  a panel revoke has recorded the account as not an administrator, the
  token's role is ignored (`403` on admin routes) and a directory sync is
  started if the last one is over a minute old. An account without a row
  (not synced yet), or whose admin flag no sync has confirmed, is judged by
  its token. Access tokens keep their lifetime (Zitadel's default 12 h);
  only these checks shorten it.
- Return after login: a guarded panel route opened without a session shows
  the login screen at its own address, and that screen drops the history
  entry's state (the stream name passed from the streams list). An OIDC
  login passes the path as the sign-in state of oidc-client-ts: stored in
  `localStorage` under the random `state` of that one request, removed when
  the callback reads it; an abandoned entry is purged by the library at the
  next sign-in or sign-out once older than 15 minutes. Only the random value
  goes to Zitadel. The path is used only as a same-origin panel path, both
  when stored and in the callback: at most 2048 characters, a single leading
  `/`, no backslash or control characters, same origin once resolved, no `//`
  in the pathname, not `/auth/callback`, and the re-serialised value must
  pass the same checks unchanged; anything else becomes `/`
  (`web/src/auth/returnTo.ts`).
- Devices: 48-char tokens, stored only as SHA-256. Stream paths are `s-`
  and 12 random hex digits (48 bits); streams created by earlier releases
  keep their 6 (24 bits). Pairing PINs are
  one-time and live 10 minutes. Every redemption that reaches the database
  and does not pair (unknown, used, expired or exhausted PIN) counts against
  every PIN open at that moment; a request refused before it (malformed body
  or PIN, `429`, `503 busy`) does not. After 30 of them a PIN is
  refused even with the right value (`410 pin_expired`). A guesser thus gets
  at most 30 guesses per PIN (a hit chance of at most 3·10⁻⁵ against 10⁶
  values) from any number of addresses. The count is stored in the PIN's row
  and redemptions are serialized by a Postgres advisory lock, so it holds
  across restarts and replicas. Per client bucket (an IPv4 address or an
  IPv6 /64): 10 pairing requests per minute, and after 10 failed redemptions
  within 15 minutes `429` until the oldest one ages out; both are kept in
  memory per process, so a restart resets them. One bucket therefore cannot
  exhaust a PIN. Three buckets exhaust every open PIN once, and about 45
  (450 failed attempts per 15 minutes) keep exhausting each new PIN; a
  single routed IPv6 /56 holds 256 buckets. The legitimate user then gets
  `410` and needs a new PIN; no guess pairs.
- Re-pairing and unpairing: each pairing, and each unpairing by an admin
  (`DELETE /admin/devices/{id}`) or a team lead
  (`DELETE /teams/{id}/streams/{sid}/device`), gives the stream a new
  publish password in the same transaction. After each of them the server
  watches the path for 15 s, and up to 30 s while
  MediaMTX does not confirm, and kicks every publisher session created
  before that moment, including one that authenticated just before the
  change and becomes the path's publisher only afterwards. The old password
  is refused at the next connection attempt. A session that authenticated
  before the change and becomes the publisher more than 15 s later, which
  needs a client that holds the old password and keeps its RTSP session
  alive without recording, is not kicked.
- Playback: short-lived (5 min) HMAC tokens scoped to a single stream path,
  signed with `PLAYBACK_SECRET`. Public view sessions (the
  `pv_session_<slug>` cookie, 12 h) are signed with a key derived from it
  (HKDF-SHA256, own label), so neither kind verifies as the other. A session
  signed with `PLAYBACK_SECRET` itself by an earlier release stays valid
  until its own expiry, at most 12 h after the server starts.
- Restream: one read key per stream (24 alphanumerics,
  same generator as publish passwords, stored encrypted so the panel can show
  it again, "Credentials at rest" below), enabled per stream by an admin or
  that team's lead. MediaMTX
  accepts it for `read` only, with the fixed user `restream`; it never
  publishes and never opens recordings (the recordings proxy requires an
  `all`-scope token). The public `POST /public/restream/{path}/playback`
  trades it for a 5-minute `live` token; it answers one identical `404` for
  a malformed path, an unknown path, a disabled stream and a wrong key, and
  is limited to 60/min per client bucket. There is deliberately no per-path
  lockout: the path is public in every embedding page, so a lockout would
  let anyone cut off a stream's viewers, and a 24-character random key (~143
  bits) cannot be guessed within the per-bucket limit. The embed's status
  poll (`POST /public/restream/{path}/status`) verifies the key the same way,
  so it is a second key oracle: it sits outside the global limiter and has
  its own 600/min per client bucket, still far too slow to guess a ~143-bit
  key. It answers a path's poll from a key and a state read less than 1 s
  before the request arrived: a key disabled or rotated, a stream deleted or
  a change of the stop fields shows there up to 1 s later, and the old key
  is answered for that long; `online` comes from the shared MediaMTX
  snapshot, which may be up to 3 s old when the answer is read. Any
  other key is looked up in the database, so a wrong key and an unknown
  path cost the same. Disabling or rotating the key stops new
  connections at once, including reconnects from an embed page that already
  holds a token: embed tokens (user `embed`) are signed with a secret derived
  from the current key (`auth.RestreamPlaybackSecret`), so they stop
  verifying the moment the key changes. The change also ends the sessions
  already reading: once the new key is stored, the server kicks every
  reader of the path whose MediaMTX session authenticated as `restream` or
  `embed` before that, over RTSP/RTSPS, WebRTC and, where the plain-ingest
  overlay enables them, RTMP and SRT; MediaMTX's other read protocols, HLS
  and MoQ, are off. Readers present at the change go in the first round,
  right after it; while MediaMTX's API fails, the server retries every
  0.5 s for up to 30 s, then logs an error and leaves them. A reader that authenticated with the old key just before
  the change and joins the path afterwards goes within 3 s of joining, if
  it joins within 15 s of the change (30 s while MediaMTX's API fails); one
  that joins later is not kicked. Panel viewers (user `web`) stay.
- Per-stream team visibility enforced on every viewer endpoint
  (`checkStreamVisibleToCaller`). Views are owner-scoped in SQL. A view
  entry for a stream its reader may not watch carries its id,
  `accessible: false`, an empty name, `online: false` and null stop fields
  (and null width, height and fps on the authenticated read), whatever the
  stream's state: no kind, comment or path.
- Team leads: a lead adds to their team only accounts they invited
  themselves (`invited_by`), and the lead's team detail omits `added_by`.
- Public view links show a stream only while the view's owner is an
  administrator (as the users cache records it; an `admin` role in the
  token without such a row does not count) or the lead of the stream's
  team; plain membership is not enough. A link published with `ADMIN_TOKEN` serves only while
  `ADMIN_TOKEN` is set.
- Publish credentials are returned only on demand
  (`GET /admin/streams/{id}/credentials`), never in the polled list.
- Reverse-proxy trust: `X-Forwarded-For` is read only when the direct peer
  is listed in `TRUSTED_PROXIES`: comma-separated IP addresses, CIDR
  prefixes or host names. Unset, it is `caddy`, the compose service; set
  but empty, no peer is trusted and every request counts under its direct
  peer. An entry that is neither an address, a prefix nor a host name stops
  the server at start, also with `DEV_MODE=true`. A host name is resolved as a rooted name at start and again, at
  most every 5 s, when an unlisted private or loopback peer sends the
  header; while it does not resolve it trusts no address. The server logs
  once that it waits for the name (Caddy starts after it) and once when the
  name resolves. Behind a trusted peer the client is the rightmost address
  of the header that is not itself trusted; a malformed entry falls back to
  the direct peer. Caddy's `reverse_proxy` replaces the header with the
  address it accepted the connection from, so a client cannot insert a hop;
  Caddy keeps the header only from the proxies in front of it listed in
  `CADDY_TRUSTED_PROXIES` (empty by default; [self-hosting.md](self-hosting.md),
  "Behind another reverse proxy"). Whoever connects from a listed address
  names the client, so only an HTTP proxy that sets the header itself, from
  addresses no visitor shares, qualifies: never a TCP or TLS pass-through,
  never the compose network's gateway, a CDN shared with other customers
  only on the condition self-hosting.md gives. Behind a proxy that
  `TRUSTED_PROXIES` does not name, every client shares the proxy's bucket
  for every limit below.

## Anti-abuse

- Login is delegated to Zitadel (OIDC redirect); the panel has no password
  form. It shows a form for the static `ADMIN_TOKEN` only while that is set,
  which `GET /api/v1/config` tells anyone as `admin_token_enabled` (the
  fact, never the value). With the bundled Zitadel, `bootstrap` sets Zitadel's lockout policy
  on every `up`, for the instance and for the RdestStream organization: the
  10th consecutive wrong password (`ZITADEL_LOCKOUT_PASSWORD_ATTEMPTS`) or the
  5th wrong one-time code of a second factor (`ZITADEL_LOCKOUT_OTP_ATTEMPTS`)
  locks the account until an administrator unlocks it, in the panel (through
  the user-sync PAT) or in Zitadel; a correct password and an unlock reset
  the count, a password reset does not unlock. The panel marks a locked
  account after its next directory sync; the lock refuses new sign-ins only
  and ends no running session.
  A lower count set in Zitadel's console is kept. Zitadel's own default
  locks no account out. An online guesser thus gets at most 10 wrong
  passwords between two successful sign-ins of the account, or between two
  unlocks; in exchange, anyone who knows a login name can lock that account
  ([self-hosting.md](self-hosting.md), Operations, for the response to
  repeated lockouts). A locked
  first administrator does not stop the stack: `bootstrap` warns, and
  `docker compose run --rm -e BOOTSTRAP_UNLOCK_ADMIN=true bootstrap` unlocks
  it with the PAT of Zitadel's service user, which no password check locks.
  The stack adds no rate limit and no CAPTCHA to sign-in attempts (Caddy's
  standard build has no rate limiter). Second factors (authenticator apps,
  security keys, passkeys) are available to every user and, by default,
  required of none. `ZITADEL_FORCE_MFA=true` makes `bootstrap` set
  `forceMfa` in the instance's login policy and in the organization's own
  policy, if any, for every user: Zitadel's login policy cannot require a
  second factor of administrators only. The login UI enforces it and
  caches the policy, so it can go on using the old one for 15 minutes or
  longer; a restart of `zitadel-login` applies a change at once. Zitadel's
  API does not enforce it: PATs and service users' keys are not affected,
  and neither is a sign-in made before the change while the panel or the
  app renews it with its refresh token (Zitadel's defaults: 30 days without
  use, 90 days in all). Unset or `false`, `bootstrap` leaves `forceMfa` as
  it is. A first administrator who lost its second factor gets
  back in with its password after
  `docker compose run --rm -e BOOTSTRAP_RESET_ADMIN_MFA=true bootstrap`,
  which removes every second factor and passkey of that account.
- The `AUTH_DOMAIN` site drops `X-Zitadel-Public-Host`,
  `X-Zitadel-Forward-Host`, `X-Zitadel-Instance-Host`, `Forwarded` and
  `X-Zitadel-Forwarded` from every request and sets `X-Forwarded-Host` to
  `AUTH_DOMAIN`, `X-Forwarded-Proto` to `https` and `X-Forwarded-For` to
  Caddy's `client_ip`, also for a proxy in `CADDY_TRUSTED_PROXIES`. The
  login UI takes the host of the links in Zitadel's e-mails (password reset,
  verification) from those headers, and Zitadel takes the instance's host
  from `Forwarded` and `X-Zitadel-Forwarded`, so a request cannot point links at
  another host or scheme (`scripts/e2e-selfhost.sh` requests resets with
  forged headers and checks the stored link, and the discovery document
  with forged `Forwarded` headers). Before this change, Zitadel v4.22.1
  stored no reset at all for such a request rather than one with a foreign
  link, and answered a foreign host in `Forwarded` with "Instance not
  found"; it does store any host that an administrator's PAT gives it in an
  API call's link template.
  With an external Zitadel, its own lockout policy applies
  ([zitadel.md](zitadel.md), section 10).
- A global rate limiter per client bucket (an IPv4 address or an IPv6 /64;
  `RATE_LIMIT_PER_MIN`, default 1500/min) throttles the whole SPA + API
  surface to blunt bots, scrapers and scanners; it returns 429 with
  `Retry-After`. The health check and the internal MediaMTX auth hook are
  exempt, and so is the embed status poll, which has its own 600/min per
  bucket. Pairing has its own limits (Devices, above). Every limiter counts
  in memory, per process; those per client (all but the per-lead invitation
  limit) key IPv4 clients by address and IPv6 clients by /64. Every
  limiter, the invitation limiters included, logs a refused request (`rate
  limited`, with the limiter's name) once per limiter, client bucket and
  minute.
- Client addresses are resolved from `X-Forwarded-For` only behind a trusted
  proxy (see above), so the limiters cannot be evaded by spoofing the header.
- Public view links: failed passwords are counted per link, per client
  bucket and across all clients, each in a 15-minute window that opens at
  its first failure. From 20 failures of one bucket, or 500 of all, the link
  answers `429` (`Retry-After: 900`) until that window closes; then the count
  starts over. A correct password clears only the caller's own count. One
  client thus locks only itself out of a link; locking the link for everyone
  takes 25 client buckets (a routed IPv6 /59 holds 32). A distributed guesser
  gets about 500 guesses per link and window against a bcrypt-hashed password
  of at least 8 characters: up to twice that across the end of one window
  and the start of the next, plus the attempts already past the check when
  the cap is reached (the cap is checked before the bcrypt comparison).
- Requests that need no account use the database within gates sized
  against the connection pool's maximum P (`DB_URL`'s `pool_max_conns`, at
  least 5; default 4 × max(5, CPUs), at most 40) and C = max(4, CPUs), the
  pool maximum before these gates, which one flood could take whole: the
  hook's restream key lookups P/8; the public restream routes' database
  calls P/8; PIN redemptions 1; the MediaMTX auth hook's publish lookups
  max(P/4, C), at most what the other gates leave once max(4, P/4)
  connections are kept outside every gate for authenticated work (panel,
  device token lookups, usage writes, the directory sync, the reconciler,
  session records, the publish stamp), which the ungated routes listed
  below share; every gate has at least one slot. The hook's checks of
  MediaMTX's own API, playback, metrics and pprof requests compare the
  server's credential and use no connection. From `pool_max_conns` 8 on,
  which includes every default, the gates leave the whole reserve; at 5–7
  they leave P − 4. With the default P:

  | CPUs | restream key and route gates, each | publish gate | reserve |
  |---|---|---|---|
  | up to 5 | 2 | 5 | 5 |
  | 6–9 | CPUs/2, rounded down | CPUs | CPUs |
  | 10–19 | 5 | CPUs | 10 |
  | 20 and more | 5 | 19 | 10 |

  The publish gate therefore has at least C slots up to 19 CPUs. The
  restream key and route gates always have fewer than C: saturating one
  takes fewer concurrent lookups than saturating the old pool did, and
  denies only that kind. A larger `pool_max_conns` raises the restream key
  and route gates, which reach C slots from P = 8C, and the reserve; the
  publish gate has at least C slots from P = 2C + 3 at the latest; PIN
  redemptions keep one slot. One public client address (IPv4, or IPv6 /64)
  holds at most half of a gate's slots, at least one: with `pool_max_conns`
  5–15 the restream key and route gates have one slot, and at 5–8 so does
  the publish gate, which one address then holds whole.
  Clients sharing a public address (carrier or office NAT) share its half,
  so one of them can starve the rest with that many concurrent lookups. A
  private, loopback, link-local or carrier-grade NAT address, usually a
  proxy that many clients share, is not limited on its own, so for it the
  whole gate is the bound. For the hook the address is the one MediaMTX
  reports: Caddy's for every WHIP and WHEP request; for RTSP, RTMP and SRT
  the client's, except IPv6 clients that docker-proxy relays, which arrive
  from the bridge gateway, a private address. The hook refuses a publish
  attempt without a user or a password, and a read that the token check
  refused when its password is empty or its user is neither `restream` nor
  `embed`, before any lookup (an RTSP client's first request
  carries no credentials). It holds a slot for the lookup only. The public
  restream routes check their per-bucket limit before taking a slot and hold
  none while they wait for MediaMTX. A request waits at most 2 s for its
  slot and is then refused: the HTTP routes with `503 busy`, the hook with a
  denial of that one connection attempt, which the reference app retries.
  HTTP requests never take a hook slot; media connection attempts with
  well-formed wrong credentials from many sources still compete with
  publishers for the publish slots. Not gated, and limited only per client
  bucket: the public view routes (one lookup per password attempt), the
  organization invite routes, the token lookups of `/api/v1/devices/*` and
  the usage writes of `/api/v1/app*`. A flood on those from many buckets can
  still hold the whole pool.
- The health check pings Postgres on every call from loopback (the compose
  healthcheck); every other caller, Caddy forwarding the internet included,
  shares one ping per 5 s.
- HTTP server timeouts: request headers within 10 s; a whole request,
  body included, within 30 s, except upload chunks, whose body may take
  longer as long as no read waits more than the upload stall bound (60 s);
  idle keep-alive connections are closed after 3 min (longer than Caddy's
  2 min, so Caddy closes first). There is no write timeout: recording and
  APK downloads take as long as the client needs.
- Organization invite links: 256-bit random token (`crypto/rand`, base64url),
  single-use (row lock + `used_at`), 24 h TTL, revocable by an admin; the
  public register endpoint has its own 5/min per-bucket throttle on top of the
  global limiter. The token is looked up by its SHA-256 and stored encrypted
  besides, so a pending link can be re-copied ("Credentials at rest" below);
  it only ever creates one new, empty team. The admin's note is never exposed on the public endpoints.
  The register endpoint says truthfully when an address already has an
  account (`409 email_taken`), at most 5 times per invite, counted in the
  database across all addresses; then the invite refuses registration
  (`429 email_attempts_exhausted`) until an admin issues a new one. A lead's
  e-mail invitations answer `email_taken` too and are limited per lead (next
  item). Links work without e-mail: the server asks Zitadel to mail a
  verification code, but nothing waits for it unless the login asks for
  it (the bundled login does only with `SMTP_HOST` set). Without that, the
  holder of a link registers with any address and display name and signs
  in; the address stays unverified in Zitadel, and nothing proves it
  belongs to the account's user.
- Team leads' self-service is limited per team and per lead, admins are
  not: `LEAD_MAX_STREAMS_PER_TEAM` streams (default 50), switching on
  recording while the team has `LEAD_MAX_RECORDING_STREAMS_PER_TEAM`
  recording streams (default 50), and `LEAD_INVITES_PER_DAY` invitations per
  lead in any 24 hours (default 100, in memory, every attempt that reaches
  Zitadel counts); 0 lifts a limit. The two team limits are counted under
  the team's row lock. A paired phone switching recording of its own team
  stream on counts against the recording limit too (the pairing does not
  record whether an admin or a lead issued the PIN).
- Recordings disk floor: below `RECORDINGS_MIN_FREE_MB` free on the
  recordings volume (default 1024, also for a server upgraded from a version
  without the floor), checked every 10 s, the server switches recording off
  on every path and logs a warning; the admin stats report
  `recording_paused`, devices and leads read `record_enabled: false` and
  cannot switch recording on (`409 recording_paused`). Recording resumes at
  1.5 times the floor. Uploads from the app keep their own 20 GiB floor.
- Names chosen by users (streams, views, teams, recording labels) are at
  most 100 characters, also in the database.
- Recording playback with seeking builds an MP4 layout per request range.
  A build stops when its request is cancelled, and a failed build is
  answered from a 10 s cache instead of being rebuilt; MediaMTX's `/list` is
  not asked for a range in that cache either. Without `whole=1` a range past
  the end of the recording is cut to the end of its publisher session (the
  layout is built only for a time MediaMTX lists as recorded); with
  `whole=1`, which the panel sends, it is `404 recording_not_found`. A range
  that ends more than 1 minute after the server's clock is refused without
  a lookup. The server runs two builds at once, at most one per public
  client address (IPv4, or IPv6 /64); a private address, usually a proxy,
  is not limited on its own. One user with several addresses can still hold
  both. A build without `whole=1` covers at most one publisher session; one
  with `whole=1` covers every piece of the joined recording, however many
  sessions it spans.

## Containers

- Every container runs with `no-new-privileges` and drops every
  capability; only the one-shots below add one back. The project's own
  containers (`server`, `bootstrap`, `certsync`, `preflight`, the one-shots
  below, `localca` in the local trial) have a read-only root filesystem.
- No long-running container runs as root: `server` as 10001, `caddy`,
  `certsync` and `mediamtx` as 10002, `zitadel` as 1000, `zitadel-login` as
  1001, `postgres` and `preflight` as the Postgres image's `postgres` user
  (70), so Postgres's entrypoint never runs `gosu`. Caddy binds 80 and 443 through
  `net.ipv4.ip_unprivileged_port_start=80` in its own network namespace. The
  one-shots `zitadel-volumes` and `media-volumes` run as root with only
  `CHOWN` (and `DAC_READ_SEARCH` for `media-volumes`), without a network, to
  give the volumes to those users.
- `certsync`, `preflight` and both one-shots have no network. `zitadel`,
  `zitadel-login` and `bootstrap` are only on the `idp` network, which does
  not reach MediaMTX at all.
- Every container has a memory limit and a limit of processes and threads
  (1024; the server, which runs ffmpeg, 4096), and its log rotates at 10 MB,
  five files kept ([self-hosting.md](self-hosting.md), Settings).
- ffmpeg and ffprobe decode media a publisher controls (thumbnails,
  resolution probes). They run with an environment of `PATH` and the TLS
  trust variables only, one decoding and one filter thread, and at most
  `THUMBNAIL_MAX_CONCURRENT` (8) thumbnail captures and 4 probes at once.
  The playback token of a run (1 minute, one path) is in its command line,
  which every user of the host can read (`ps`, `/proc/<pid>/cmdline`) while
  the run lasts; within the server's container, so can ffmpeg and ffprobe.
  The
  server process makes itself non-dumpable at start (`PR_SET_DUMPABLE`), so
  its `/proc/<pid>/environ` and memory are refused to them although they run
  as the same user. Not isolated: they share the server's container,
  network and user, and can reach the compose network (Postgres without its
  password, MediaMTX's servers without the server's credential, the hook
  without `MEDIAMTX_HOOK_SECRET`) and read the server's mounts: the
  recordings, the uploads (writable) and the bootstrap result, which holds
  the user-sync PAT (an administrator's equivalent, "Known accepted risks"
  below). A separate thumbnail container without them is not built.
- Third-party images are pinned by tag and digest
  ([self-hosting.md](self-hosting.md), "Third-party images").
- `scripts/compose-check.sh` (CI job `lint`) fails when a service of any
  documented combination of `compose.yaml` with its overlays loses its
  memory or process limit, log rotation, `no-new-privileges`, dropped
  capabilities, non-root user or digest pin; in `compose.dev.yaml` it checks
  the digest pins only.

## Browser hardening

Caddy sets CSP, HSTS, `X-Content-Type-Options`, `Referrer-Policy` and
`X-Frame-Options` on the panel. Caddy's access log of the panel replaces the
values of `token` (recording media), `key` (embed player) and `code` (OIDC
callback) in the query, and the organization-invite token in `/invite/…` and
`/api/v1/public/invites/…`; in the Referer it replaces the invite token and
drops the query. The auth domain's access log drops the query from the URI,
the Referer and the `Location` header. Caddy's other logs, the error log
included, drop the whole query and replace the invite token, in the URI and
in the Referer. The Go access log records the URL path only, never the
query, with the invite token cut to its first 6 characters.

The one framing exception is `/embed/*`, the restream player meant
for `<iframe>`s on other websites: it gets no `X-Frame-Options` and a CSP
with `frame-ancestors *` (and without the Zitadel origin, since it never
logs in). Everything else keeps `X-Frame-Options: DENY` and
`frame-ancestors 'none'`. The embed page has no actions to clickjack and
never reads the panel session (the SPA renders it outside its auth
provider, so it does not touch `sessionStorage`).

## Secrets on the Android device

The device token and publish credentials are excluded from cloud backup and
device-transfer. The release APK is signed in RdestStream-Android's release
workflow, with the keystore and its passwords held only as secrets of that
repository's `release` environment; the Gradle build reads them as
`RELEASE_KEYSTORE`, `RELEASE_KEYSTORE_PASSWORD`, `RELEASE_KEY_ALIAS` and
`RELEASE_KEY_PASSWORD` and refuses a release build without all four. The
workflow fails unless the signing certificate's SHA-256 equals the
repository variable `RELEASE_CERT_SHA256`. No keystore is committed; debug
builds (`pl.rdest.screenstream.dev`) are signed with the default debug key
of whoever builds them.

## Usage statistics

The server records app usage for the admin "App usage" tab (rules in
`api.md`: "App identification headers", `GET /api/v1/admin/app-stats`).
Fields:

- `app_activity_daily`, one row per installation and calendar day in
  `STATS_TZ`: `day`, `install_id`, `app_version`, `app_version_code`,
  `android_sdk`, `android_release`, `device_model`, `paired`, `team_id`,
  `first_at`, `last_at`.
- `stream_sessions`: `id` (random), `stream_id`, `team_id`, `stream_kind`,
  `protocol`, `started_at`, `last_alive_at`, `ended_at`, `end_reason`,
  `install_id`, `app_version`, `app_version_code`, `source`,
  `local_recording`.
- `app_downloads_daily`: `day`, `app_version`, `app_version_code`, `client`
  (`app` / `other`), `count`.
- `devices` gains `install_id`, `app_version`, `app_version_code`,
  `android_sdk`, `android_release`, `device_model`.

None of the three statistics tables holds an IP address, a device or stream
name, an e-mail address or a hardware identifier (IMEI, `ANDROID_ID`, serial
number). Statistics rows link to a stream through `stream_sessions.stream_id`
(a foreign key until the stream is deleted), to a team through the `team_id`
copies (no foreign key), and to a paired device through `install_id`, which
its `devices` row holds next to the device name.

`install_id` is a random UUID the app generates on first start and keeps in
its own file (`install_id` DataStore), which is outside the backup and
device-transfer rules: restoring a backup or moving to another phone gives a
new id, as do clearing the app's data and reinstalling.

Retention: with `RETENTION_DAYS` above 0, a daily pass deletes rows of the
three tables (and of `audit_log`) older than that many days: daily rows by
their `STATS_TZ` day, sessions by their end (sessions still open stay),
audit entries by their time. The default, 0, deletes nothing, also on an
upgraded instance. Unpairing and deleting a stream or a team leave the rows;
a deleted stream's sessions keep `stream_id` = NULL. The `devices` columns
go with the device row.

Access: admins only, through `GET /api/v1/admin/app-stats`, which returns
counts and no installation ids.

## Supply chain and releases

- Pinned: the Dockerfile's base images and syntax frontend, the compose
  files' third-party images, the Playwright image of `scripts/e2e`, and the
  images the workflows and `scripts/ci/lint.sh` run (linters, Trivy,
  BuildKit, binfmt, the SBOM scanner), each by tag and digest; actions by
  commit SHA with the version in a comment. The scripts run the Dockerfile's own images (Go, Node,
  Alpine), read from it with their digests; `scripts/image-sources.sh` falls
  back to `alpine:<release>` by tag, with a warning, only for an image of
  another Alpine release than the Dockerfile's.
- The runtime image runs `apk upgrade` before `apk add ffmpeg`, so every
  build takes Alpine's fixed packages even before the base image's tag
  moves.
- Dependabot (`.github/dependabot.yml`) proposes updates weekly for Go
  modules, both npm lockfiles, the two Dockerfiles, the compose files
  (Postgres major versions excluded), the Zitadel pin file and the actions,
  each version update once the release has been public for 7 days
  (`cooldown`), except `playwright-core` (below); security updates are not
  delayed. On 2026-12-23 the npm
  entries held the cooldown (vite 8.4.5 and `playwright-core` 1.66.1, under
  7 days old, were not proposed), the Go entry proposed only releases older
  than 7 days, and the docker entries did not hold it: the Zitadel v4.23.2
  pull request came 22 hours after the release, the Playwright image's 5.6
  days after its build. A maintainer merges a docker pull request once its
  image is 7 days old, sooner for a security fix. Dependabot does not see
  the images run with `docker run` in workflows and scripts; those are
  moved by hand. compose.yaml's Zitadel tags sit inside
  `${ZITADEL_VERSION:-…}`, where Dependabot may not find them, so
  `deploy/zitadel/Dockerfile` repeats them as `FROM` lines, and
  `scripts/compose-check.sh` fails while the two differ, while they name two
  releases, or while `.env.example` or `docs/self-hosting.md` names another
  one: a new Zitadel release arrives as a pull request whose checks fail
  until a maintainer copies its tag and digest into `compose.yaml` and its
  tag into those two files (the first such pull request, for v4.23.2, came
  on 2026-12-23). That pull request is the only automated sign of a Zitadel
  release, also while `.trivyignore.yaml` lists Zitadel's findings; whether
  a release fixes a security issue is read in its release notes and
  Zitadel's security advisories. `playwright-core`
  (`scripts/e2e/package.json`) and the Playwright image of
  `scripts/e2e/Dockerfile` are configured as one multi-ecosystem group in
  `dependabot.yml`, which GitHub documents as giving one pull request. The
  first one, on 2026-12-24, carried the image alone: the docker entry did
  not hold its cooldown, the npm entry held it for `playwright-core`
  1.66.1. `playwright-core` is therefore excluded from the cooldown, as the
  options reference documents `exclude` (leaving the cooldown out would
  apply a default of 3 days; whether that default spares an excluded
  package is not documented and shows on the next Playwright release); a compromised release of it can be
  proposed at once, but it runs only in the end-to-end test, is never
  shipped, and the group pull request is merged once both halves are 7
  days old. GitHub documents no version alignment within a group: when
  the two versions differ after the pull request, the end-to-end job
  fails and a maintainer lands both at one version.
  Dependabot's pull requests are exempt from the DCO check.
  `THIRD-PARTY-NOTICES.md` names components without versions, so the
  notices check passes on a version bump and fails only on one that adds
  or removes a component, changes a licence or licence text (for a
  compose image, the SHA-256 of its licence file at the new tag) or bumps
  a component shipped in two versions, until a maintainer pushes a
  regenerated file, which makes someone read the change. After that push Dependabot no longer
  rebases the pull request: a conflict is resolved by hand, or the comment
  `@dependabot recreate` rebuilds the pull request without that commit,
  which is then pushed again.
- Every pull request and push to `main` (`ci.yml`, whose Go, Web and Lint
  jobs run the scripts in `scripts/ci/`): `go vet`, `gofmt`, `go test`,
  `govulncheck`; the panel's tests, build and `npm audit --omit=dev`;
  staticcheck and gosec, where a finding not in
  `scripts/go-lint-baseline.tsv` (each line with its reason) fails and every
  `#nosec` must name its rule and reason; shellcheck, hadolint, actionlint,
  zizmor (the workflows and `dependabot.yml`); `scripts/compose-check.sh`; the notices and DCO checks; the
  end-to-end run.
- Weekly and on demand (`security-scan.yml`): `govulncheck`, `npm audit` of
  the panel and of `scripts/e2e` with development dependencies, and Trivy.
  A HIGH or CRITICAL vulnerability with a fix in a fresh build of the server
  image fails the run. In a third-party image it fails the run too, unless
  `.trivyignore.yaml` lists it for that binary or package with the reason
  and an expiry date (2027-03-20 for the findings below); a listed finding
  fails again once its entry expires. Such findings are fixed by moving the
  pin once upstream publishes a fixed tag. GitHub notifies a failed
  scheduled run to the user who created the workflow, or, after a change to
  its `cron` line, to whoever made that change last, or to whoever enabled
  the workflow again after it was disabled; only if that user's
  notification settings send it. GitHub stops scheduled runs after 60 days
  without activity in the repository.
- Releases (`release-image.yml`) run only for `v*` tags, in the `release`
  environment, one at a time. `scripts/image-tags-absent.sh` asks the
  registry's API whether the version's tags exist and stops the run on any
  answer but "no such tag" (or "no such repository" before the first
  release), so a published version is never rebuilt or retagged. The image
  is built with the strict licence gate, provenance and an SBOM, pushed by
  digest and tagged only after its source bundle is published.
- Workflows use no secret but the automatic `GITHUB_TOKEN`; every job may
  only read the repository, and the release job may also write packages.

State on 2026-12-20: `govulncheck` reports nothing; `npm audit` reports
nothing for the panel and `scripts/e2e`, development dependencies included;
Trivy finds no HIGH or CRITICAL vulnerability in the server image. The
third-party images, at their newest tags, carry HIGH vulnerabilities, all
but one with fixes upstream; `.trivyignore.yaml` lists each one that has a
fix:

- Caddy 2.11.9: in its Go binary, `net/http` and `x/net` denial-of-service
  findings (CVE-2026-97044, -97047, -97048, -97049, -97050, -97053,
  CVE-2026-78661), zstd (CVE-2026-116591) and go-jose (CVE-2026-116587, no
  fix yet); Caddy parses HTTP from the internet, so these may be reachable.
  OpenSSL's QUIC findings (CVE-2026-107494, CVE-2026-124709) and busybox's
  (CVE-2026-124747 wget, CVE-2026-140044 httpd, CVE-2026-38754 shell) are in
  packages Caddy does not use: its binary does not link OpenSSL and runs no
  busybox applet. These entries have no paths and so cover every image;
  their reasons hold for each (no process uses OpenSSL's QUIC, none runs
  wget or httpd, the shells run fixed scripts).
- MediaMTX 1.22.1 and Zitadel v4.23.2 (Zitadel rescanned 2026-12-23): the
  same Go `net/http` and `x/net` findings (Zitadel also CVE-2026-78661,
  CVE-2026-116591); both are reached through Caddy, so these may be
  reachable.
- Zitadel login v4.23.2 (rescanned 2026-12-23): node-tar (CVE-2026-140118 to
  CVE-2026-140252) only in npm's own copy
  (`/usr/local/lib/node_modules/npm`), which the login server does not run;
  busybox CVE-2026-124747 (wget), not run.
- Postgres 18.7: Go 1.24.6 in `gosu` (CVE-2025-68121 CRITICAL and 30
  HIGH), not executed: only the image's entrypoint calls it, as root;
  `postgres` and `preflight` start as `postgres`, and the root one-shots
  replace the entrypoint; busybox CVE-2026-124747 (wget), not run.

## Known accepted risks / follow-ups

- **Credentials at rest.** Publish passwords, restream keys and the tokens
  of pending organization invitations are shown again by the panel or the
  app, so they are stored encrypted, not hashed: AES-256-GCM with a key
  derived from `PLAYBACK_SECRET` (HKDF-SHA256, own label), a random nonce per
  value, the column's name as associated data, and a version prefix
  (`enc1:`) that leaves room for another key. Invitations are looked up by
  the token's SHA-256. Device tokens stay SHA-256 only. The first start of a
  release with this change encrypts the values an earlier release stored in
  clear, row by row, without changing any credential. This protects
  database dumps, backups of the `pgdata` volume and read access to the
  database without `.env`. It does not protect against anyone who has
  `PLAYBACK_SECRET` (`.env`, a backup's `.env`, the server's environment) or
  runs code in the server, and the MediaMTX hook still compares the
  decrypted password. A changed or lost `PLAYBACK_SECRET` leaves every
  stored credential undecryptable: the server logs their number at each
  start, the affected phones, external sources and restream links stop
  working until the old value is back, and otherwise they have to be paired,
  created or issued again ([self-hosting.md](self-hosting.md), Changing
  settings). Pending invitations, found by the hash, keep registering; only
  the panel's copy of their links is lost. After a leak, revoke them
  ([self-hosting.md](self-hosting.md), Operations, "Pending invitations").
- **Postgres `sslmode=disable`**: acceptable because Postgres is reachable only
  on the single-host compose bridge network and is never published. If the
  database ever moves to another host, switch to `verify-full`.
- **The user-sync PAT is equivalent to a panel administrator.** Its service
  user has the organization role Org User Manager, and the server uses the
  PAT to create password users and to grant the project's `admin` role
  (`POST /admin/users`, `POST /admin/users/{sub}/admin`): whoever holds it
  can make any account an administrator. The bundled
  `bootstrap` issues it, keeps only the newest and stores it in the
  `bootstrap` volume; with an external Zitadel it is `ZITADEL_PAT` in `.env`,
  to be rotated by hand ([zitadel.md](zitadel.md), section 5). Protect the
  `bootstrap` volume, `.env` and every backup that contains them
  (`bootstrap.tar.gz`, `backup/.env`) as you would an administrator's
  credentials. Without the PAT the user list degrades to the local copy.
- **Forged installations in the usage statistics.** `/api/v1/app*` needs no
  token and the `/api/v1/devices/*` routes record activity also when they
  reject the token, so anyone can add activity under invented `install_id`s
  with any version and model. Bounded by the global per-bucket rate limit and by
  the cap of 2000 new installations per day from requests without a valid
  device token (counted in memory, read back from the day's rows at start).
  The in-memory write throttle holds at most 50000 installations;
  installations beyond it are written unthrottled.
