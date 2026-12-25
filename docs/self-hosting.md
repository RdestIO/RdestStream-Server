# Self-hosting RdestStream

One Linux host runs the whole instance with Docker Compose: the panel and API
(`server`), MediaMTX, Postgres, Caddy (TLS for every HTTPS name, certificates
from Let's Encrypt) and, unless you use an existing one, Zitadel as the
identity provider. Commands run in the checkout directory, where `.env` lives.

Contents: [Requirements](#requirements) · [Firewall](#firewall) ·
[Install](#install) · [Trial on one machine without DNS](#trial-on-one-machine-without-dns) ·
[Settings](#settings) · [E-mail](#e-mail) · [Android app](#android-app) ·
[Plain RTSP, RTMP and SRT ingest](#plain-rtsp-rtmp-and-srt-ingest) ·
[External Zitadel](#external-zitadel) · [Operations](#operations) ·
[Upgrade](#upgrade) · [Backup and restore](#backup-and-restore) ·
[Troubleshooting](#troubleshooting)

## Requirements

- A Linux host with a public IPv4 address. The server image builds for amd64
  and arm64.
- Docker Engine 25 or newer and Docker Compose 2.24 or newer
  (`docker version`, `docker compose version`).
- Three DNS names with A records (AAAA too if the host has IPv6) pointing
  straight at the host, not through a DNS provider's proxy:

  | Variable | Example | Serves |
  |---|---|---|
  | `PANEL_DOMAIN` | `stream.example.com` | panel and API |
  | `RTC_DOMAIN` | `rtc.example.com` | WebRTC signalling (WHIP/WHEP) and RTSPS ingest |
  | `AUTH_DOMAIN` | `auth.example.com` | login (bundled Zitadel) |
  | `APP_DOMAIN` (optional) | `app.example.com` | APK download |

  They must resolve before the first start: Caddy obtains each certificate
  itself (HTTP-01 on port 80 or TLS-ALPN on 443), and Zitadel creates its
  instance for `AUTH_DOMAIN`.
- One instance per host: the host ports 80, 443, 8322, 8004/udp and 8005/udp
  are fixed in `compose.yaml`.
- Disk for recordings (kept 30 days by default, `RECORDING_DELETE_AFTER`).
  Recording uploads from the app are refused with `507` while the `uploads`
  volume has less than 20 GiB free.

## Firewall

Ports published by `compose.yaml` (from `docker compose config`), and
whether they must be reachable from the internet:

| Port | Protocol | Service | Use | From the internet |
|---|---|---|---|---|
| 80 | TCP | caddy | ACME HTTP-01 challenge, redirect to HTTPS | required |
| 443 | TCP | caddy | HTTPS: panel and API, WHIP/WHEP signalling, Zitadel, APK download | required |
| 443 | UDP | caddy | HTTP/3 | optional; browsers fall back to TCP |
| 8322 | TCP | mediamtx | RTSPS | required for RTSPS publishing and playback |
| 8004 | UDP | mediamtx | SRTP (RTSPS over UDP) | optional; only RTSPS clients that use UDP transport, not the Android app, which publishes RTSPS over TCP only |
| 8005 | UDP | mediamtx | SRTCP | optional, together with 8004 |
| 8189 (`WEBRTC_ICE_PORT`) | UDP | mediamtx | WebRTC media | required for WebRTC (viewers, WHIP publishers) |
| 8189 (`WEBRTC_ICE_PORT`) | TCP | mediamtx | WebRTC media over TCP | recommended, for clients on networks that block UDP |

The server reaches MediaMTX and Zitadel over the compose networks, so none of
these ports has to be reachable from the host itself.

`compose.plain-ingest.yaml` ([plain ingest](#plain-rtsp-rtmp-and-srt-ingest))
adds:

| Port | Protocol | Use |
|---|---|---|
| 8554 | TCP | RTSP |
| 8000 | UDP | RTP (RTSP over UDP) |
| 8001 | UDP | RTCP |
| 1935 | TCP | RTMP |
| 8890 | UDP | SRT |

Do not publish or open anything else. Postgres (5432), the server's port
8080, MediaMTX's API (9997), playback server (9996) and WebRTC signalling
(8889), and Zitadel are reachable only on the compose networks (MediaMTX's
HLS is off); the
panel, signalling and Zitadel are served through Caddy on 443. On those
networks MediaMTX's API, playback server, metrics and pprof answer only the
server ([Security](security.md)). Open the
plain-ingest ports only together with that overlay.

## Install

1. Clone the repository:

   ```sh
   git clone https://github.com/RdestIO/RdestStream-Server.git
   cd RdestStream-Server
   ```

2. Create `.env` (it will hold every secret):

   ```sh
   cp .env.example .env
   chmod 600 .env
   ```

3. Set the six required values in `.env`:

   ```ini
   PANEL_DOMAIN=stream.example.com
   RTC_DOMAIN=rtc.example.com
   AUTH_DOMAIN=auth.example.com
   PUBLIC_IP=203.0.113.10
   ACME_EMAIL=ops@example.com
   ADMIN_EMAIL=admin@example.com
   ```

   `ADMIN_EMAIL` becomes the login name of the first administrator.
   `AUTH_DOMAIN` and `ADMIN_EMAIL` are applied when Zitadel creates its
   instance at the first start; see [Changing settings](#changing-settings)
   before changing them later.

   No server image is published yet; the first release will change this
   step and the next. Add this line, so that Compose builds the image from
   the checkout (`compose.build.yaml`):

   ```ini
   COMPOSE_FILE=compose.yaml:compose.build.yaml
   ```

   `COMPOSE_FILE` is the complete list of compose files, separated by `:`.
   Keep `compose.build.yaml` in it while no image is published. To add an
   overlay (the trial, plain ingest), extend this one line: a second
   `COMPOSE_FILE=` line replaces the first.

4. Build the server image. The tag must equal `RDESTSTREAM_VERSION` in `.env`
   (`0.1.0` in `.env.example`):

   ```sh
   docker build -t ghcr.io/rdestio/rdeststream-server:0.1.0 .
   ```

5. Append the generated secrets:

   ```sh
   docker run --rm -i ghcr.io/rdestio/rdeststream-server:0.1.0 gen-env < .env >> .env
   ```

   `gen-env` reads `.env` on stdin and prints only the keys that are missing
   or empty: `POSTGRES_PASSWORD`, `ZITADEL_DB_PASSWORD`, `PLAYBACK_SECRET`,
   `MEDIAMTX_HOOK_SECRET`, `ZITADEL_LOGIN_COOKIE_SECRET`, `ZITADEL_MASTERKEY`,
   `ADMIN_INITIAL_PASSWORD`. A second run appends nothing. Without `-i` it
   writes nothing and exits 2.

   Never append the output of `gen-env --new` (a full set, stdin not read) to
   an existing `.env`: Compose uses the last occurrence of a key, so the new
   values would replace `ZITADEL_MASTERKEY` and the database passwords.

   Copy `.env` to a safe place now. Zitadel encrypts the secrets in its
   database with `ZITADEL_MASTERKEY`, which can never be changed; without it
   a database backup is useless.

6. Check the configuration:

   ```sh
   docker compose config --quiet
   ```

   No output means every value Compose checks is set. Otherwise each missing
   value is named, for example
   `required variable PANEL_DOMAIN is missing a value: set PANEL_DOMAIN in .env`.
   Other values are checked only at the start: `AUTH_DOMAIN`, `ADMIN_EMAIL`,
   `ZITADEL_MASTERKEY`, `ZITADEL_LOGIN_COOKIE_SECRET` and
   `ADMIN_INITIAL_PASSWORD` by the `preflight` service, `PLAYBACK_SECRET`
   (and a non-empty `ADMIN_TOKEN` or `MEDIAMTX_HOOK_SECRET`) by the server
   ([Troubleshooting](#troubleshooting)).

7. Start the stack:

   ```sh
   docker compose up -d
   ```

8. Check it:

   ```sh
   docker compose ps -a
   docker compose logs bootstrap
   ```

   Every service is `Up`, those with a health check `(healthy)`; the
   one-shots `preflight`, `zitadel-volumes`, `media-volumes` and `bootstrap`
   are `Exited (0)`. `bootstrap` provisions Zitadel on every `up` and prints
   one line per step. The first run:

   ```
   project RdestStream: created
   role admin: created
   app RdestStream Web: created
   app RdestStream Android: created
   machine user rdeststream-sync: created
   org role ORG_USER_MANAGER: created
   admin grant: created
   admin unlock: unchanged
   admin second factors: skipped
   lockout policy: updated
   login policy: updated
   smtp provider: skipped
   smtp password: skipped
   sync PAT: created
   bootstrap file /bootstrap/rdeststream.json: created
   sync PAT cleanup: unchanged
   ```

   A later `up` with nothing changed prints only `unchanged` and `skipped`.

9. Log in. Open `https://<PANEL_DOMAIN>`, choose "Sign in" (the panel is in
   Polish when the browser prefers Polish, otherwise in English; the switch
   on the login page changes it) and sign in with `ADMIN_EMAIL` and the
   initial password:

   ```sh
   grep '^ADMIN_INITIAL_PASSWORD=' .env
   ```

   Zitadel requires a new password at this first login. `ADMIN_INITIAL_PASSWORD`
   is read only when the instance is created; the line stays in `.env`
   because `preflight` requires it.

10. Caddy requests the certificates during the first start
    (`docker compose logs caddy`). Once it has them, check from outside:

    ```sh
    curl -fsS https://stream.example.com/api/v1/healthz
    curl -s -o /dev/null -w '%{http_code}\n' -X POST https://stream.example.com/api/v1/mediamtx/auth
    curl -sI https://stream.example.com/ | grep -ioE "x-frame-options: *[a-z]+|frame-ancestors [^;]*"
    curl -sI https://stream.example.com/embed/x | grep -ioE "x-frame-options: *[a-z]+|frame-ancestors [^;]*"
    echo | openssl s_client -connect rtc.example.com:8322 -servername rtc.example.com 2>/dev/null | openssl x509 -noout -issuer -enddate
    ```

    Expected, line by line: `{"status":"ok"}`; `403` (Caddy refuses the
    MediaMTX auth hook from outside); `frame-ancestors 'none'` and
    `x-frame-options: DENY` for the panel; only `frame-ancestors *` for the
    embed player; the issuer and expiry of the RTSPS certificate. An issuer
    equal to `CN=rtc.example.com` is the self-signed placeholder that RTSPS
    serves until Caddy has the certificate ([Troubleshooting](#troubleshooting)).

## Trial on one machine without DNS

`compose.local.yaml` replaces the public CA with Caddy's internal CA and
makes the server trust it. Not for production. These values replace the
three names, the IP and the `COMPOSE_FILE` line of [Install](#install), step 3;
`ACME_EMAIL` and `ADMIN_EMAIL` stay required:

```ini
PANEL_DOMAIN=panel.127.0.0.1.sslip.io
RTC_DOMAIN=rtc.127.0.0.1.sslip.io
AUTH_DOMAIN=auth.127.0.0.1.sslip.io
PUBLIC_IP=127.0.0.1
COMPOSE_FILE=compose.yaml:compose.build.yaml:compose.local.yaml
```

The `*.127.0.0.1.sslip.io` names resolve to 127.0.0.1 through public DNS,
so with these values only this machine reaches the stack. `ACME_CA` is
ignored in this mode. Browsers and other clients outside the stack accept
the certificates only after they trust Caddy's root.

A phone needs the machine's LAN address in the three names and in
`PUBLIC_IP` (for 192.168.1.20: `panel.192.168.1.20.sslip.io`,
`rtc.192.168.1.20.sslip.io`, `auth.192.168.1.20.sslip.io`,
`PUBLIC_IP=192.168.1.20`), the ports of [Firewall](#firewall) open to the
LAN, a debug build of the app (package `pl.rdest.screenstream.dev`, built
as the
[RdestStream-Android README](https://github.com/RdestIO/RdestStream-Android#readme)
describes; the release APK trusts only the certificate authorities that
come with Android), and Caddy's root installed on it as a user certificate.
Set these before the first start; on a running trial,
`docker compose down -v` and start again. A router with DNS rebinding
protection must allow `sslip.io`, or the phone uses another resolver
(Private DNS).

Copy Caddy's root out of the stack:

```sh
docker compose cp caddy:/data/caddy/pki/authorities/local/root.crt .
```

The checks of [Install](#install), step 10, then run with the trial's names
and `--cacert root.crt` on each `curl`.

The `localca` service of this mode runs the server image, which is not
published, so `docker compose pull --ignore-buildable` ([Upgrade](#upgrade))
fails on it with `denied`. Pull with the production file list instead:

```sh
COMPOSE_FILE=compose.yaml:compose.build.yaml docker compose pull --ignore-buildable
```

## Settings

Every variable that `compose.yaml` and its overlays read from `.env`. Values
derived from these (`DB_URL`, `PUBLIC_WHEP_BASE`, the issuer URL and others)
are set in `compose.yaml` itself.

Required:

| Variable | Default | Meaning |
|---|---|---|
| `PANEL_DOMAIN` | — | panel and API host name, ASCII only (an internationalized name in its A-label form, `xn--…`); `bootstrap` refuses a host the Android app cannot log in to, except an IPv6 address; the app logs in only through this name ([Android app](#android-app)) |
| `RTC_DOMAIN` | — | WebRTC signalling and RTSPS host name; the RTSPS certificate is Caddy's certificate for this name |
| `AUTH_DOMAIN` | empty | bundled Zitadel's host name; required with `COMPOSE_PROFILES=zitadel` (the `preflight` service stops the stack when it is empty), empty with an external Zitadel |
| `PUBLIC_IP` | — | public IP address of the host, offered to WebRTC clients as the ICE candidate |
| `ACME_EMAIL` | — | e-mail address of the ACME account |
| `ADMIN_EMAIL` | — | login name and e-mail address of the first administrator; required with `COMPOSE_PROFILES=zitadel` (the `preflight` service stops the stack when it is empty), unused with an external Zitadel |
| `RDESTSTREAM_VERSION` | `0.1.0` in `.env.example` | tag of the server image (`server`, `bootstrap`, `certsync`) |
| `COMPOSE_PROFILES` | `zitadel` in `.env.example` | `zitadel` runs the bundled Zitadel (`preflight`, `zitadel-volumes`, `zitadel`, `zitadel-login`, `bootstrap`); remove it for an external Zitadel |

Generated by `gen-env` (letters and digits, except `ADMIN_INITIAL_PASSWORD`):

| Variable | Meaning |
|---|---|
| `POSTGRES_PASSWORD` | password of the Postgres user `rdeststream` (application database) |
| `ZITADEL_DB_PASSWORD` | password of the Postgres user `zitadel` |
| `PLAYBACK_SECRET` | key of the short-lived playback tokens, of the server's credential at MediaMTX's control API, and of the encryption of the publish passwords, restream keys and invite links in the database ([Security](security.md), "Credentials at rest"). Replace it only as described in [Changing settings](#changing-settings), "Change with care" |
| `MEDIAMTX_HOOK_SECRET` | secret MediaMTX presents to the server's auth hook; empty leaves the hook open to every container on the compose network (the server warns at start) |
| `ZITADEL_LOGIN_COOKIE_SECRET` | session cookie secret of the login UI (`zitadel-login`) |
| `ZITADEL_MASTERKEY` | Zitadel's master key, 32 characters |
| `ADMIN_INITIAL_PASSWORD` | first administrator's initial password |

The server refuses to start when `PLAYBACK_SECRET`, or a non-empty
`ADMIN_TOKEN` or `MEDIAMTX_HOOK_SECRET`, is shorter than 32 characters or a
placeholder from an example file, and when `MEDIAMTX_HOOK_SECRET` holds
anything but letters and digits (it goes into a URL unescaped). `READ_USER`
and `READ_PASS` of earlier releases are no longer read. Database passwords
chosen by hand: letters and digits only (they go into connection URLs);
Compose interpolates `$` in every `.env` value.

Optional:

| Variable | Default | Meaning |
|---|---|---|
| `COMPOSE_FILE` | `compose.yaml` | overlays, separated by `:`: `compose.build.yaml` (build the server image), `compose.plain-ingest.yaml`, `compose.local.yaml` |
| `COMPOSE_PROJECT_NAME` | `rdeststream` | prefix of container, volume and network names; the checkout directory's name plays no part |
| `APP_DOMAIN` | empty (off) | host name on which every path downloads the APK |
| `APK_DIR` | `./apk` | directory with `rdeststream.apk` and `changelog.json`, mounted read-only |
| `SMTP_HOST`, `SMTP_PORT`, `SMTP_USER`, `SMTP_PASSWORD`, `SMTP_FROM`, `SMTP_FROM_NAME`, `SMTP_TLS` | empty | [E-mail](#e-mail) |
| `EMAIL_ENABLED` | empty (follows `SMTP_HOST`) | [E-mail](#e-mail) |
| `STATS_TZ` | `UTC` | IANA time zone of the calendar days in the app usage statistics |
| `RATE_LIMIT_PER_MIN` | `1500` | requests per client IPv4 address or IPv6 /64 and minute to the panel and API, `0` = no limit; the panel's own polling counts, the health check and the MediaMTX auth hook do not |
| `TRUSTED_PROXIES` | `caddy` | peers whose `X-Forwarded-For` names the client, comma-separated: IP addresses, CIDR prefixes, host names; set but empty = none, every client then counts as Caddy; an invalid entry stops the server at startup. Behind another reverse proxy: [Behind another reverse proxy](#behind-another-reverse-proxy) |
| `CADDY_TRUSTED_PROXIES` | empty | reverse proxies in front of Caddy whose `X-Forwarded-For` Caddy keeps, space-separated IP addresses or CIDR prefixes; empty = Caddy replaces the header with the client's address |
| `LEAD_MAX_STREAMS_PER_TEAM` | `50` | streams a team lead can have in their team; `0` = no limit; admins are not limited |
| `LEAD_MAX_RECORDING_STREAMS_PER_TEAM` | `50` | streams of a team with recording on, above which its lead cannot switch recording on; `0` = no limit |
| `LEAD_INVITES_PER_DAY` | `100` | e-mail invitations per team lead in 24 hours; `0` = no limit |
| `RECORDINGS_MIN_FREE_MB` | `1024` | MiB free on the recordings volume below which recording stops on every stream, until 1.5 times as much is free; `0` = never |
| `RETENTION_DAYS` | `0` | above 0, audit entries, ended stream sessions and daily app statistics older than this many days are deleted once a day; `0` keeps everything |
| `WEBRTC_ICE_PORT` | `8189` | WebRTC media port, UDP and TCP, the same on the host and in the container |
| `MTX_RTSPENCRYPTION`, `PUBLIC_RTMP_ENABLED`, `PUBLIC_SRT_ENABLED` | `optional`, `true`, `true` | read only with `compose.plain-ingest.yaml` ([plain ingest](#plain-rtsp-rtmp-and-srt-ingest)) |
| `RECORDING_DELETE_AFTER` | `720h` | recordings older than this are deleted |
| `RECORDING_JOIN_MAX_GAP` | `10m` | largest gap between publisher sessions that are listed as one recording; `0` = no joining |
| `RECORDING_JOIN_PARAMS` | `same-codec` | `same-codec` joins sessions whose picture size differs, `identical` only identical codec parameters |
| `CERTSYNC_INTERVAL` | `1h` | time between checks of Caddy's certificate for `RTC_DOMAIN` |
| `CERTSYNC_PENDING_INTERVAL` | `30s` (at most `CERTSYNC_INTERVAL`) | time between checks while RTSPS serves the self-signed placeholder |
| `ACME_CA` | empty | Caddy's certificate issuer: empty = the default public CAs (Let's Encrypt, ZeroSSL), `internal` = Caddy's own CA, `acme <directory URL>` = another ACME CA, e.g. `acme https://acme-staging-v02.api.letsencrypt.org/directory`; `certsync` gives RTSPS a staging certificate only when Caddy holds no other for `RTC_DOMAIN` |
| `ZITADEL_VERSION` | `v4.23.2` and its digest | image tag of `zitadel` and `zitadel-login`; a value set here replaces the tag and the digest ([Upgrade](#upgrade)) |
| `ZITADEL_LOCKOUT_PASSWORD_ATTEMPTS` | `10` | consecutive wrong passwords after which the bundled Zitadel locks the account ([Operations](#operations), "Locked accounts"); `0` leaves Zitadel's setting as it is |
| `ZITADEL_LOCKOUT_OTP_ATTEMPTS` | `5` | the same for wrong one-time codes of a second factor; `0` leaves Zitadel's setting as it is |
| `ZITADEL_FORCE_MFA` | `false` | `true`: the bundled Zitadel asks every user, administrators and others alike, to set up and use a second factor at sign-in ([Operations](#operations), "Second factors"); `false` leaves Zitadel's setting as it is |
| `CADDY_MEM_LIMIT`, `POSTGRES_MEM_LIMIT`, `ZITADEL_MEM_LIMIT`, `ZITADEL_LOGIN_MEM_LIMIT`, `SERVER_MEM_LIMIT`, `MEDIAMTX_MEM_LIMIT` | `256m`, `1g`, `1g`, `512m`, `2g`, `512m` | memory limit of the service; above it the kernel kills the process and Docker restarts the container. Sized from the peaks in `scripts/e2e-selfhost.sh` (`E2E_MEMORY_REPORT=1`: caddy 22 MiB, postgres 232 MiB, zitadel 256 MiB, zitadel-login 155 MiB, server 20 MiB, mediamtx 35 MiB) and, for MediaMTX, about 35 MiB of process memory with six 720p publishers recording, six RTSP readers and three HLS viewers (measured before HLS was switched off). The server also runs ffmpeg: a thumbnail of a 1080p stream takes about 43 MiB and 23 threads, and at most `THUMBNAIL_MAX_CONCURRENT` captures run at once (eight: 325 MiB, 156 threads on 16 CPUs) |
| `PIDS_LIMIT` | `1024` | most processes and threads per container except the server (the peak was 38) |
| `SERVER_PIDS_LIMIT` | `4096` | the same for the server, whose ffmpeg runs use about 23 threads each |
| `THUMBNAIL_MAX_CONCURRENT` | `8` | most thumbnail captures (ffmpeg) running at once across streams, at least 1; a request that waits 4 s for a free one gets the stream's last frame if it is under a minute old, otherwise `404 thumbnail_unavailable` |
| `LOG_MAX_SIZE`, `LOG_MAX_FILE` | `10m`, `5` | size of a container log file and number of files kept (Docker's `json-file` driver, set on every service; it replaces a log driver set in Docker's `daemon.json`, see [Operations](#operations), "Logs") |
| `ADMIN_TOKEN` | empty (off) | static bearer token with full admin rights that bypasses Zitadel; at least 32 characters (`openssl rand -hex 32`) |
| `BOOTSTRAP_TIMEOUT` | `5m` | how long `bootstrap` waits for Zitadel to answer (a Go duration such as `10m`); then it exits 1 with `wait for zitadel: not ready before the timeout (BOOTSTRAP_TIMEOUT); …` |

External Zitadel ([External Zitadel](#external-zitadel)); each value set here
overrides the bundled bootstrap's result:

| Variable | Meaning |
|---|---|
| `ZITADEL_ISSUER` | issuer URL, e.g. `https://id.example.net` |
| `ZITADEL_CLIENT_ID` | client ID of the panel's web application; required with `ZITADEL_ISSUER` |
| `ZITADEL_PROJECT_ID` | project ID; required with `ZITADEL_ISSUER` |
| `ZITADEL_APP_CLIENT_ID` | client ID of the Android app's native application; empty = no login in the app |
| `ZITADEL_PAT` | PAT of the user-sync service user; empty = no user sync |

### Changing settings

Apply a changed `.env` with `docker compose up -d`, which recreates the
services whose configuration changed. `docker compose restart` does not read
`.env`.

Safe to change after the first start:

| Variable | Effect |
|---|---|
| `PANEL_DOMAIN` | `bootstrap` updates the redirect URIs of the panel's application, the Android app's URIs keyed on the name and the login policy's default redirect URI ([E-mail](#e-mail)), whose old value the login UI can go on using for 15 minutes or longer (`docker compose restart zitadel-login` applies the new one at once); Caddy obtains a certificate for the new name and stops serving the old one, so paired apps and links that use the old name stop working, and the app logs in only through the new name |
| `RTC_DOMAIN` | Caddy obtains a certificate for the new name; RTSPS serves the old name's certificate until then |
| `PUBLIC_IP`, `WEBRTC_ICE_PORT`, `ACME_EMAIL`, `ACME_CA`, `APP_DOMAIN`, `APK_DIR`, `STATS_TZ`, `RATE_LIMIT_PER_MIN`, `TRUSTED_PROXIES`, `LEAD_*`, `RECORDINGS_MIN_FREE_MB`, `RETENTION_DAYS`, `CADDY_TRUSTED_PROXIES`, `RECORDING_*`, `CERTSYNC_*`, `BOOTSTRAP_TIMEOUT`, `*_MEM_LIMIT`, `PIDS_LIMIT`, `SERVER_PIDS_LIMIT`, `THUMBNAIL_MAX_CONCURRENT`, `LOG_MAX_*` | applied by the recreated services |
| `MEDIAMTX_HOOK_SECRET` | `server` and `mediamtx` are recreated together; publishing and playback pause for the few seconds both take to start. An instance upgraded from a release without it runs with the hook open until it is set: run `gen-env` again (it appends only what is missing), then `docker compose up -d` |
| `ZITADEL_LOCKOUT_*` | `bootstrap` lowers Zitadel's counts to the new values and never raises them: a count is raised only in the console (Default settings, Lockout) together with the same value here, or with `0` here; otherwise the next `bootstrap` lowers it again ([Operations](#operations), "Locked accounts") |
| `ZITADEL_FORCE_MFA` | `true`: `bootstrap` turns forced second factors on, then `docker compose restart zitadel-login` (the login UI caches the policy and can go on using the old one for 15 minutes or longer); `false` leaves them on, they are turned off in the console (Default settings, Login behaviour and security); a first administrator who lost its second factor: [Operations](#operations), "Second factors" |
| `SMTP_*` | `bootstrap` creates or updates Zitadel's SMTP provider (description `rdeststream`) and activates it, which deactivates a provider you activated in the console; the login asks for the e-mail verification code while `SMTP_HOST` is set; with `EMAIL_ENABLED` empty, `SMTP_HOST` also decides whether the panel offers the invitations Zitadel mails ([E-mail](#e-mail)). Removing `SMTP_HOST` leaves the provider active in Zitadel, which keeps sending its own e-mails (password reset); deactivate it in the console (instance settings, SMTP). |
| `EMAIL_ENABLED` | the server is recreated; the panel offers or hides the invitations Zitadel mails accordingly ([E-mail](#e-mail)) |
| `ADMIN_TOKEN` | the server is recreated with the new value; empty switches it off |
| `COMPOSE_FILE` | overlays are added or removed |

Change with care:

| Variable | Procedure and effect |
|---|---|
| `AUTH_DOMAIN` | point the new name's DNS at the host first (Caddy obtains its certificate during `up -d`), then `docker compose up -d`, then `docker compose restart server` (the server reads the issuer from the bootstrap result only when it starts). Every signed-in user has to sign in again, and Caddy no longer serves the old name. Zitadel adds the new name to its instance and keeps the first one as its primary domain. Not checked: which name the links in Zitadel's e-mails use, and whether passkeys or second factors registered under the old name keep working. |
| `ZITADEL_VERSION` | a different tag upgrades Zitadel, and its database migrations cannot be undone: take the full [backup](#backup) and follow [Upgrade](#upgrade) |
| `PLAYBACK_SECRET` | the database stores publish passwords, restream keys and the links of pending invitations encrypted with a key derived from it. With a new value the server cannot decrypt them and logs `stored credentials cannot be decrypted with this PLAYBACK_SECRET` with their number at every start: paired phones and external sources stop publishing, restream links and embeds stop playing. Pending invitation links keep registering (the server finds them by their hash); the panel still lists those invitations but can no longer copy their links; revoke those you cannot hand out again (Operations, "Pending invitations"). Put the old value back to undo it; otherwise pair every phone again (pairing sets a new publish password); an external source needs a new publish password too, which only pairing sets (`POST /api/v1/admin/streams/{id}/pins`, then `POST /api/v1/devices/pair`, [API](api.md); the panel offers no pairing for external streams), or a new stream with a new path; issue new restream keys. Playback tokens and public view sessions issued before the change end as well, and signed-in users are unaffected |

Fixed when the instance is created (first start of Zitadel or Postgres):

| Variable | Why |
|---|---|
| `ADMIN_EMAIL` | the first administrator's account is created with it, and `bootstrap` looks that account up by it on every `up`. A changed value creates no new administrator: while another administrator is active, `bootstrap` only warns. A wrong address is corrected in place ([Troubleshooting](#troubleshooting)) |
| `ADMIN_INITIAL_PASSWORD` | read only when the instance is created |
| `ZITADEL_MASTERKEY` | encrypts Zitadel's secrets; can never be changed |
| `POSTGRES_PASSWORD`, `ZITADEL_DB_PASSWORD` | Postgres sets them only when the `pgdata` volume is created; a changed value in `.env` no longer matches the database |
| `COMPOSE_PROJECT_NAME` | volume names start with it; another value starts with empty volumes |

### Behind another reverse proxy

With a CDN or another reverse proxy in front of Caddy, Caddy and the server
see that proxy as the client: by default Caddy replaces the
`X-Forwarded-For` it receives with the proxy's address, so every visitor
shares the proxy's rate-limit bucket and Caddy's access log names the proxy.
Listing the proxy in `.env` changes that, and whoever connects from a listed
address can then name any visitor: choose a rate-limit bucket and the
`client_ip` of Caddy's log. List a proxy only if both hold:

- it terminates HTTP and sets or appends `X-Forwarded-For` itself, with the
  address its visitor connected from;
- Caddy sees its connections come from addresses that no visitor connects
  from.

A CDN shared with other customers reaches the host from ranges their
traffic uses too: list its ranges only if it sets or appends
`X-Forwarded-For` on every request it sends to the host, those made by
other customers' edge code included, or if it reaches the host from
ranges reserved for this account.

Not supported; list nothing, and all its visitors share one bucket:

- a TCP or TLS pass-through (HAProxy in TCP mode, nginx `stream`, a load
  balancer that forwards connections): it adds no header, so each visitor
  would write its own;
- a proxy whose connections arrive from the compose network's gateway
  (`docker network inspect <COMPOSE_PROJECT_NAME>_default`, `Gateway`), which
  clients on the Docker host share ([Operations](#operations), "Rate
  limits"): a reverse proxy that runs on the Docker host outside a
  container, and one that reaches the host over IPv6 (the compose network is
  IPv4-only; not verified on a Linux host). Never list the gateway or a
  prefix that contains it. An IPv6 address in the list never matches.

A proxy elsewhere (a CDN, a load balancer on another host) that reaches the
host's public IPv4 address from addresses of its own: name those twice in
`.env`, then `docker compose up -d`:

```sh
# Caddy keeps the header from these, space-separated IPv4 addresses or CIDR prefixes:
CADDY_TRUSTED_PROXIES=203.0.113.0/24
# the server: Caddy and the same proxy, comma-separated:
TRUSTED_PROXIES=caddy,203.0.113.0/24
```

A proxy on the same host runs as a container on the compose network with a
fixed address, set in an overlay added to `COMPOSE_FILE`, e.g.
`compose.proxy.yaml`:

```yaml
networks:
  default:
    ipam:
      config:
        - subnet: 172.30.250.0/24   # a private subnet no other network uses
services:
  proxy:
    image: …                        # your proxy; it forwards to caddy
    networks:
      default:
        ipv4_address: 172.30.250.10
```

with `CADDY_TRUSTED_PROXIES=172.30.250.10` and
`TRUSTED_PROXIES=caddy,172.30.250.10`. Apply a new or changed subnet with
`docker compose down`, then `docker compose up -d`: `up -d` alone (Compose
5.5.1) recreates the network but reattaches the running containers without
their service names, and they no longer find each other. Which of the two
publishes ports 80 and 443, and how Caddy then obtains certificates, is not
covered here.

Caddy then keeps the listed proxy's `X-Forwarded-For` and appends the
proxy's address; the server takes the rightmost address that is neither
Caddy nor a listed proxy as the client, and so does Caddy's access log
(`client_ip`). `TRUSTED_PROXIES` alone changes nothing while Caddy replaces
the header. Caddy keeps a listed proxy's `X-Forwarded-Host` and
`X-Forwarded-Proto` too. The server reads neither; the `AUTH_DOMAIN` site
sets them to `AUTH_DOMAIN` and `https`, drops `X-Zitadel-Public-Host`,
`X-Zitadel-Forward-Host`, `X-Zitadel-Instance-Host`, `Forwarded` and
`X-Zitadel-Forwarded`, and passes `client_ip` as `X-Forwarded-For`. The
login UI builds the links in Zitadel's e-mails (password reset,
verification) from those headers, so neither a visitor nor a listed proxy
can point them at another host or scheme. An address from Caddy's log is then
blocked on the proxy ([Operations](#operations), "Accounts locked again
right after each unlock").

## E-mail

| Variable | Default | Meaning |
|---|---|---|
| `SMTP_HOST` | empty | SMTP server host name, without a port; empty = no e-mail |
| `SMTP_PORT` | — | required with `SMTP_HOST` |
| `SMTP_USER` | empty | empty = no SMTP authentication |
| `SMTP_PASSWORD` | — | required with `SMTP_USER` |
| `SMTP_FROM` | — | sender address; required with `SMTP_HOST` |
| `SMTP_FROM_NAME` | `RdestStream` | sender name |
| `SMTP_TLS` | `true` | TLS to the SMTP server |
| `EMAIL_ENABLED` | empty | whether Zitadel sends mail: `true` or `false` (case and surrounding spaces ignored); empty = `true` when `SMTP_HOST` is set. Any other value stops the server at start |

`bootstrap` configures the `SMTP_*` values as Zitadel's SMTP provider
(description `rdeststream`) on every `up`. A missing required value stops
`bootstrap` with `bootstrap: invalid environment:` and one line per variable.

With an external Zitadel `bootstrap` does not run: configure the SMTP
provider in that Zitadel and set `EMAIL_ENABLED=true`, which the server
cannot find out by itself. Of the `SMTP_*` variables only `SMTP_HOST`
reaches the server, and only to stand in for an empty `EMAIL_ENABLED`.
`EMAIL_ENABLED=true` with a Zitadel that sends no mail makes the server
report invitations as sent that never arrive.

While `email_enabled` is false (`EMAIL_ENABLED=false`, or empty with no
`SMTP_HOST`), the invitations Zitadel mails (user invitations, team
invitations by a lead) are hidden in the panel, and their API calls answer
`503 email_unavailable`. Organization invite links and accounts an
administrator creates with an initial password work either way: the server
sends no mail for them.

The bundled stack's login follows `SMTP_HOST`, not `EMAIL_ENABLED`:

- With `SMTP_HOST`, the login UI (`zitadel-login`, `EMAIL_VERIFICATION=true`)
  asks every user whose e-mail address is not verified for the code Zitadel
  mails, at the first login: accounts registered through an organization
  invite link and accounts an administrator created with an initial
  password. The first administrator's address is created verified.
- Without `SMTP_HOST`, it asks for no code: those users sign in with the
  address and the password (an initial password is changed at the first
  login), and their addresses stay unverified. Password reset on Zitadel's
  login page sends mail only through an SMTP provider active in Zitadel,
  such as one `bootstrap` set up before `SMTP_HOST` was removed (`SMTP_*`
  above); without one, an administrator sets a new password in the Zitadel
  console (`https://<AUTH_DOMAIN>/ui/console`).

With an external Zitadel, whether its login asks for the code depends on
that instance. The panel's page after an invite-link registration says to
sign in with the address and password, and that a code the login asks for
comes by e-mail.

A link from Zitadel's e-mails continues the sign-in that the panel or the
app started only in the browser that asked for the mail, and within an
hour (Zitadel v4.23.2); otherwise the login UI completes the link's step
without that sign-in. It can then send the browser to the login policy's
default redirect URI, which `bootstrap` sets to `https://<PANEL_DOMAIN>/`
on every run, in the instance's default policy and in the RdestStream
organization's own policy if it has one, replacing a value set in the
console. In the v4.23.2 login:

- a password-reset link sets the password and opens the panel
  (`scripts/e2e-selfhost.sh` checks it in a browser without the sign-in);
- an e-mail-verification link opened in a browser that holds no Zitadel
  session ends on the login UI's page that confirms the verification,
  without a link to the panel; in a browser that holds one, it opens the
  panel (read in the login source, not run);
- invitation and one-time-code links were not checked.

A `DEFAULT_REDIRECT_URI` set on `zitadel-login` takes precedence over the
login policy; `compose.yaml` sets none.

Zitadel writes one-time codes (invitation, e-mail verification) into its
log in "missing translation" warnings: treat the
output of `docker compose logs zitadel` as sensitive.

## Android app

The app is in English, and in Polish where the device or the app language
setting is Polish.

Pairing by QR code works with any instance: the panel's "Generate PIN" shows a
QR code that carries the server address (`rdeststream://pair?server=…&pin=…`,
see [docs/integration.md](integration.md)), and the address itself in a
copy field for typing it into the app with the PIN. The release app trusts
only the certificate authorities that come with Android; a certificate from
a private CA, such as the
[local trial](#trial-on-one-machine-without-dns)'s, works only with a debug
build of the app, which also trusts user-installed ones.

`bootstrap` creates the native application `RdestStream Android` for login
in the app; `GET /api/v1/config` returns its client ID as `app_client_id`.
Its redirect URIs are exactly `pl.rdest.screenstream:/auth/callback/<host>`
and `pl.rdest.screenstream.dev:/auth/callback/<host>` (debug builds), with
`<host>` the key of `PANEL_DOMAIN`'s host
([zitadel-app-login.md](zitadel-app-login.md), section 1). The app keys its
login on the address it logs in to, so that a code from the
identity provider of another deployment never completes a login meant for
this server (OAuth mix-up). Consequences:

- The app logs in only through `PANEL_DOMAIN`'s name: through another name
  of the server Zitadel refuses the login, and to an address given as IPv6
  the app does not log in. Redirect URIs added in the console for other
  names vanish at the next `bootstrap` run.
- App releases from 1.15.0 need a server with these URIs; releases before
  1.15.0 return to the bare `…:/auth`, which `bootstrap` no longer
  registers, and cannot log in (pairing and streaming are not affected).
- With `PANEL_DOMAIN` given as an IPv6 address the app has no login:
  `bootstrap` sets the application's redirect URIs to the single
  `pl.rdest.screenstream:/auth/unused`, on which the app accepts no login,
  in place of any keyed or bare URIs, and says so in a warning on every
  run. Any other host the app cannot log in to is refused.
- The application stays one native client of this server, in Zitadel's
  production mode: no development mode, no redirect URI patterns, no key of
  another server. With an external Zitadel, set it up by hand
  ([zitadel-app-login.md](zitadel-app-login.md)).

The app's connections:

- Release builds accept only `https://` server addresses, for every request.
- Every HTTPS address the app reaches (`PANEL_DOMAIN`, `RTC_DOMAIN` for
  WebRTC, the issuer) and the RTSPS port need a certificate whose subject
  alternative names hold the host of the address: a DNS name for a host
  name (a wildcard only as the whole left-most label), an IP address for an
  IP address. The common name is not read, and the app sends SNI only for
  host names. Caddy's certificates meet this; a certificate of your own for
  an `rtsps_url` with an IP address needs that address among its subject
  alternative names.
- The app publishes over RTSPS (`rtsps_url`), over TCP only (interleaved
  in the TLS connection; it has no SRTP): it needs only the RTSPS TCP port
  8322, and the SRTP UDP ports 8004/8005 serve other RTSPS clients. To an
  instance whose `rtsps_url` is empty it publishes only over WebRTC, with
  the app's "Debug options" on. It never sends credentials over plain RTSP to a server
  that asks for Basic authentication, which MediaMTX with
  `authMethod: http` always does.
- The API, recording uploads and the update download go to the host of the
  paired address. The app follows a redirect to another host only when
  that host's certificate also names the paired host, so serve
  `/api/v1/app/download` from the instance itself: a redirect to a CDN
  breaks the in-app update.

The APK (`rdeststream.apk`, package `pl.rdest.screenstream`, with no server
address built in) and its `changelog.json` are published as
[GitHub releases of RdestStream-Android](https://github.com/RdestIO/RdestStream-Android/releases).
To offer the APK from the instance, put it into `APK_DIR` (default `./apk`)
as `rdeststream.apk`, optionally with `changelog.json`; no restart is needed. It is then served at
`https://<PANEL_DOMAIN>/api/v1/app/download`, described at `/api/v1/app`
and, with `APP_DOMAIN` set, at
every path of `https://<APP_DOMAIN>/` (GET with ranges, `Cache-Control: no-store`;
the app statistics count these downloads as `other`). Without an APK that
host answers `404` with `No app available for download.`

## Plain RTSP, RTMP and SRT ingest

By default MediaMTX accepts only RTSPS (port 8322) and WebRTC. The API still
returns `rtsp_url` for compatibility with existing clients, but this instance
does not serve it; clients publish to `rtsps_url`. `rtmp_url` and `srt_url`
are empty strings.

For cameras and encoders without RTSPS, add the overlay in `.env`:

```ini
COMPOSE_FILE=compose.yaml:compose.build.yaml:compose.plain-ingest.yaml
```

and run `docker compose up -d`. It publishes 8554/tcp, 8000-8001/udp,
1935/tcp and 8890/udp, accepts plain RTSP next to RTSPS, enables RTMP and SRT,
and makes the API fill `rtmp_url` and `srt_url`. Publish credentials and video
cross the network in cleartext on these ports. Single protocols are switched
off again in `.env`: `MTX_RTSPENCRYPTION=strict` (RTSPS only),
`PUBLIC_RTMP_ENABLED=false`, `PUBLIC_SRT_ENABLED=false`. The Android app
does not use plain RTSP ([Android app](#android-app)).

## External Zitadel

To use an existing Zitadel instead of the bundled one:

- remove `COMPOSE_PROFILES=zitadel` and leave `AUTH_DOMAIN` empty;
- set `ZITADEL_ISSUER`, `ZITADEL_CLIENT_ID`, `ZITADEL_PROJECT_ID` and, as
  needed, `ZITADEL_APP_CLIENT_ID` and `ZITADEL_PAT`;
- `ADMIN_EMAIL` can stay empty. Of the bundled Zitadel's values Compose
  still requires `ZITADEL_DB_PASSWORD`, which `gen-env` writes: Postgres
  creates the `zitadel` role with it at its first start.

The manual setup of the project, the applications and the sync service user:
[docs/zitadel.md](zitadel.md) and [docs/zitadel-app-login.md](zitadel-app-login.md).
The Android app's application needs exactly the two redirect URIs keyed on
`PANEL_DOMAIN`'s host, added by hand, and not the bare
`pl.rdest.screenstream:/auth` ([Android app](#android-app)).

The server reads roles only from the claim
`urn:zitadel:iam:org:project:<ZITADEL_PROJECT_ID>:roles`, and a token's
`client_id` claim, when present, must be `ZITADEL_CLIENT_ID` or
`ZITADEL_APP_CLIENT_ID`. A wrong
`ZITADEL_PROJECT_ID` removes admin rights from everyone, without an error.

With the bundled Zitadel, leave `ZITADEL_PAT` empty: `bootstrap` issues the
sync user's PAT itself and revokes every other PAT of that user.

## Operations

- Logs: `docker compose logs <service>`. Zitadel's log can contain one-time
  codes ([E-mail](#e-mail)). Every service logs to Docker's `json-file`
  driver with rotation (`LOG_MAX_SIZE`, `LOG_MAX_FILE`), also when Docker's
  `daemon.json` sets another driver (journald, fluentd, …). To keep the
  daemon's driver, add an overlay to `COMPOSE_FILE` that resets `logging`
  for each service that `docker compose config --services` lists:

  ```yaml
  services:
    caddy:
      logging: !reset null
    # … the same for every other service
  ```
- The first administrator also administers Zitadel itself, in the console at
  `https://<AUTH_DOMAIN>/ui/console`.
- Self-registration and public organization registration on Zitadel's login
  page are switched off when the instance is created; accounts are created
  through the panel or the API. To allow Zitadel's own sign-up, enable it in
  the console.
- Locked accounts: `bootstrap` sets Zitadel's lockout policy, so the
  `ZITADEL_LOCKOUT_PASSWORD_ATTEMPTS`-th (10) consecutive wrong password
  locks an account, and so does the `ZITADEL_LOCKOUT_OTP_ATTEMPTS`-th (5)
  wrong one-time code; a correct password resets the count, and so does an
  unlock. A locked account
  stays locked until an administrator unlocks it: Zitadel unlocks no account
  by itself, and a password reset does not unlock it either. Anyone who knows
  an account's login name can therefore lock it. The panel's user list marks
  a locked user "Sign-in locked" (after the next directory sync,
  within 10 minutes plus one pass, or "Sync"; within a minute of an
  unlock in the panel, from the first sync after that minute), and
  "Unlock sign-in" in
  the row's menu unlocks it (`POST /api/v1/admin/users/{sub}/unlock`, [API](api.md));
  an administrator of Zitadel can also unlock a user in the console or
  through Zitadel's API (`POST /v2/users/{id}/unlock`). A lockout ends no
  running session: the user's panel and app keep working until the token
  expires. A locked first administrator does not stop
  the stack: `bootstrap` prints
  `bootstrap: warning: admin unlock: the first admin "<ADMIN_EMAIL>" is locked …`
  and the unlock command, which runs `bootstrap` with the PAT of Zitadel's
  own service user:

  ```sh
  docker compose run --rm -e BOOTSTRAP_UNLOCK_ADMIN=true bootstrap
  ```

  It prints `admin unlock: updated`. The policy applies to the instance and
  to the RdestStream organization; a lower count set in the console is
  kept, and a count of 0 in `.env` leaves that setting to the console.
  Sign-ins with a password are not otherwise rate limited: Caddy has no rate
  limiter in its standard build.
- Accounts locked again right after each unlock: Caddy's access log
  (`docker compose logs caddy`) lists every request to `AUTH_DOMAIN`, the
  sign-in steps under `/ui/v2/login/` and `/v2/sessions` included, with the
  client's address as `client_ip`; block that address in the host's
  firewall (for the ports Docker publishes, in the `DOCKER-USER` chain).
  Behind another reverse proxy ([Behind another reverse
  proxy](#behind-another-reverse-proxy)) that address never connects to
  this host: block it on the proxy; blocking the proxy's own address blocks
  every visitor. If
  the attack comes from too many addresses, switch the lockout off: `0` for
  both `ZITADEL_LOCKOUT_*` in `.env` and `docker compose up -d`, then 0 for
  both counts in the console (Default settings, Lockout), then unlock the
  accounts. With `ADMIN_TOKEN` set in `.env` (then `docker compose up -d`),
  the panel's login page signs in with its value under "Sign in with a
  developer token", without Zitadel.
- Second factors: Zitadel's default login policy allows authenticator apps
  (TOTP) and security keys as second factors and passkeys, and requires none
  (`forceMfa` false); users register them in Zitadel's console. With
  `ZITADEL_FORCE_MFA=true`, `bootstrap` sets `forceMfa` in the instance's
  default policy and in the RdestStream organization's own policy if it has
  one, and first offers authenticator apps in a policy that offers no second
  factor; it prints `login policy: updated`. Zitadel's login UI caches the
  policy and can go on using the old one for 15 minutes or longer:
  `docker compose restart zitadel-login` applies it at once, also after a
  change in the console. Every user then sets up a
  second factor at the next sign-in through Zitadel's login; a sign-in made
  before is not asked again while the panel or the app renews it with its
  refresh token, by Zitadel's defaults for up to 30 days without use and 90
  days in all. The login UI enforces the policy, Zitadel's API does not:
  PATs and keys of service users are not affected. Zitadel's policy cannot
  require it of administrators only. `false` (the default) leaves
  `forceMfa` as it is, so MFA forced in the console stays forced; the
  default redirect URI is set either way ([E-mail](#e-mail)). A first
  administrator who lost its second factor (authenticator app, security key
  or passkey) gets back in with its password after

  ```sh
  docker compose run --rm -e BOOTSTRAP_RESET_ADMIN_MFA=true bootstrap
  ```

  which removes every second factor and passkey of that account with the
  PAT of Zitadel's service user and prints `admin second factors: updated`;
  with forced second factors, the login then asks it to set up a new one.
- Access tokens live for Zitadel's default of 12 hours; the stack does not
  change it. [docs/zitadel.md](zitadel.md) section 7 recommends 10–15 minutes
  and says where the console sets it. A deactivation or admin revoke made
  in Zitadel's console applies at the next directory sync (within 10
  minutes plus one pass, at once with "Sync"). A deletion there
  applies at the second complete listing without the account taken at
  least 10 minutes after the first: 10 to 20 minutes after the deletion
  (or after the account's row turns 10 minutes old, if later), plus up to
  two passes of at most 30 s each and Zitadel's own delay in dropping it
  from its listing, while every pass succeeds; the lower end can be up to
  30 s less. "Sync" shortens it only when the first pass that
  missed the account was not one of the sync's own 10-minute passes, and a
  restart of the server can postpone it to 10 minutes plus two passes
  after the restarted server's first pass ([security.md](security.md),
  "Revocation before a token expires", has the rule, clock steps and host
  suspends included). One made in the panel applies at once.
- Purged accounts: "Remove from list" on a deleted user
  (`POST /api/v1/admin/users/{sub}/purge`) refuses that subject for 30
  days, whatever Zitadel holds: also an account that still exists there (a
  row the directory sync marked deleted while Zitadel's listing lacked it,
  or a panel deletion of a row already deleted, which does not reach
  Zitadel) and an account created in Zitadel later with the same ID. Its
  requests get `401 account_blocked`, the sync does not bring its row back,
  and the panel has no way to undo it. The subject is the target of the
  `user.purge` entry in the panel's audit log, or

  ```sh
  docker compose exec -T postgres psql -U rdeststream -d rdeststream -c "SELECT sub, revoked_at FROM revoked_subjects ORDER BY revoked_at DESC"
  ```

  To lift the refusal:

  ```sh
  docker compose exec -T postgres psql -U rdeststream -d rdeststream -v ON_ERROR_STOP=1 -c "DELETE FROM revoked_subjects WHERE sub = '<sub>'"
  ```

  It prints `DELETE 1`. The account's requests pass within 15 s (the
  denylist refresh), and the next directory sync that lists it creates its
  row again; the team memberships and views the purge removed do not come
  back.
- `ADMIN_TOKEN` is an all-powerful bearer token that bypasses Zitadel. Leave
  it empty unless automation cannot use OIDC.
- Rate limits count per client address as Caddy received the connection
  (`TRUSTED_PROXIES`; behind another proxy, see [Behind another reverse
  proxy](#behind-another-reverse-proxy)); the server logs the first refused request of a
  client and minute as `rate limited` with the address as `remote`. Clients
  on the Docker host itself appear as the gateway of the compose network
  (`172.x.0.1`). If outside visitors appear with that address too, they
  share one bucket; this can happen to IPv6 visitors when Docker forwards
  IPv6 connections to the IPv4-only compose network through its userland
  proxy.
- On `SIGTERM` the server takes up to 17 s (running requests, statistics
  flush, database close), within its `stop_grace_period` of 20 s. A
  `docker compose stop -t` below 17 s can kill it before the statistics are
  written.
- After a server start, the first recordings list of a stream reads its
  recording files once (measured: 70–120 ms per recorded hour on a cold disk,
  so several seconds for 100 hours); later lists read only new files.
- Pending invitations: a link registers one organization until it is used,
  revoked or expires (24 h), also after a `PLAYBACK_SECRET` change, after
  which the panel lists the invitation with "This link can’t be copied"
  instead of "Copy link". Revoke one
  with "Revoke" under "Organization invites" on the panel's Teams page,
  or with `DELETE /api/v1/admin/invites/{id}` ([API](api.md)). After a leak
  of the database, a backup or the links, revoke every pending invitation
  at once:

  ```sh
  docker compose exec -T postgres psql -U rdeststream -d rdeststream -v ON_ERROR_STOP=1 -c "UPDATE org_invites SET revoked_at = now() WHERE used_at IS NULL AND revoked_at IS NULL AND expires_at > now()"
  ```

  It prints `UPDATE` and the number revoked, applies at once and writes no
  audit entry.
- The server's database pool holds up to 4 × max(5, CPUs) connections, at
  most 40, unless `pool_max_conns` in `DB_URL` sets another maximum (at
  least 5). The bundled Postgres allows 100 connections, shared with
  Zitadel; a larger `pool_max_conns` needs room that Zitadel's pool leaves
  (not measured here), or a higher `max_connections`. The server's role is
  the bundled cluster's superuser, so it may also take the 3 connections
  Postgres reserves for superusers. How the server divides its pool:
  [Security](security.md), "Requests that need no account".
- Rotating the user-sync PAT: delete the bootstrap result and run `up`;
  `bootstrap` issues a new PAT and revokes the others. The server reads the
  file only when it starts, so restart it:

  ```sh
  docker compose run --rm --no-deps --entrypoint rm bootstrap /bootstrap/rdeststream.json
  docker compose up -d
  docker compose logs --tail 12 bootstrap
  docker compose restart server
  ```

  The log ends with `sync PAT: created`,
  `bootstrap file /bootstrap/rdeststream.json: created` and
  `sync PAT cleanup: updated`.

## Upgrade

Take the full [backup](#backup) first: [Restore](#restore) is the way back,
and it needs every file of it. Then check out the new version and set
`RDESTSTREAM_VERSION` in `.env` to it.

An installation whose Android application still has the redirect URIs
`pl.rdest.screenstream:/auth` and `pl.rdest.screenstream.dev:/auth`: the
first `up -d` of this version replaces them with the URIs keyed on
`PANEL_DOMAIN`'s host, or with `PANEL_DOMAIN` given as an IPv6 address
with the placeholder `pl.rdest.screenstream:/auth/unused`
([Android app](#android-app)). App releases from 1.15.0 log in only after
that; releases before 1.15.0 lose their login. Upgrade the server before
the app. With an external Zitadel, change the redirect URIs by hand
([zitadel-app-login.md](zitadel-app-login.md)).

`RECORDINGS_MIN_FREE_MB` defaults to 1024 also on an upgraded installation:
with less than 1024 MiB free on the recordings volume, recording stops on
every stream at the first check after the upgrade. Set it in `.env` before
`up -d` (`0` = never) when that volume is small or nearly full.

Before `up -d`, compare the running Postgres with the one the new
`compose.yaml` pins:

```sh
docker compose images postgres
grep -n 'image: postgres:' compose.yaml
```

The first command shows the running tag, the second the tags of the new file
(the `postgres` service, and the one-shots `preflight`, `zitadel-volumes`
and `media-volumes`, which use the same image). If the
major version differs, do not run `up -d`: Postgres would start an empty
cluster on the same volume. Instead stop every service and start only
Postgres again, in its existing container with the old image (`up -d
postgres` would recreate it with the new one):

```sh
docker compose stop
docker compose start postgres
until docker compose exec -T postgres pg_isready -h 127.0.0.1 -U rdeststream; do sleep 1; done
```

Move the first backup aside, so that the second one does not overwrite it:

```sh
mv backup "backup.$(date -u +%Y%m%dT%H%M%SZ)"
```

Then take the backup again without its `docker compose stop server` and
`docker compose start server` lines: nothing runs that could write after the
dumps and archives (Zitadel, MediaMTX and Caddy included). Check that every
file of it is there and reads to its end, and that each archive lists
exactly the files of its volume (Postgres alone runs; the volumes are read
through the stopped containers):

```sh
CHECK='set -o pipefail; a=/backup/$1; shift; cd /; case $a in *.gz) z=z ;; *) z= ;; esac; tar -t${z}f "$a" | sed "s,/\$,," | sort > /tmp/archive; find "$@" | sort > /tmp/volume; cmp -s /tmp/archive /tmp/volume || { echo "$a: does not list the files of $*"; exit 1; }; [ -n "$z" ] || tar -xOf "$a" > /dev/null' &&
test -s backup/.env &&
docker compose exec -T postgres pg_restore -f /dev/null < backup/rdeststream.dump &&
docker compose exec -T postgres pg_restore -f /dev/null < backup/zitadel.dump &&
docker run --rm --volumes-from "$(docker compose ps -aq server)" -v "$PWD/backup:/backup:ro" alpine:3.25.0 sh -ec "$CHECK" check uploads.tar.gz uploads &&
docker run --rm --volumes-from "$(docker compose ps -aq bootstrap)" -v "$PWD/backup:/backup:ro" alpine:3.25.0 sh -ec "$CHECK" check bootstrap.tar.gz bootstrap &&
docker run --rm --volumes-from "$(docker compose ps -aq zitadel)" -v "$PWD/backup:/backup:ro" alpine:3.25.0 sh -ec "$CHECK" check zitadel-pats.tar.gz zitadel/admin-pat zitadel/login-pat &&
docker run --rm --volumes-from "$(docker compose ps -aq caddy)" -v "$PWD/backup:/backup:ro" alpine:3.25.0 sh -ec "$CHECK" check caddy_data.tar.gz data &&
docker run --rm --volumes-from "$(docker compose ps -aq mediamtx)" -v "$PWD/backup:/backup:ro" alpine:3.25.0 sh -ec "$CHECK" check recordings.tar recordings &&
echo backup verified
```

With an external Zitadel, leave out the `zitadel.dump`, `bootstrap.tar.gz`
and `zitadel-pats.tar.gz` lines.

If the output does not end with `backup verified`, stop here and do not
run `down -v`: take the backup again and check it again. `pg_restore -l`
does not notice a truncated dump, and `tar -tf` does not notice an archive
cut between two of its files, hence the full `pg_restore` and the
comparison with the volume. Build the
server image under the new tag (Install, step 4) and fetch the third-party
images of the new `compose.yaml` (`docker compose pull --ignore-buildable`).
Only then run `docker compose down -v`, which deletes every volume of the
project, the databases included, and follow [Restore](#restore) with the new
checkout and that backup. After its first line (`cp backup/.env .env`), set
`RDESTSTREAM_VERSION` to the new version again. Upstream background:
[PostgreSQL: Upgrading a PostgreSQL Cluster](https://www.postgresql.org/docs/current/upgrading.html).

Otherwise:

```sh
docker compose pull --ignore-buildable
docker compose build
docker compose run --rm --no-deps server check-config
```

`pull` fetches the third-party images that the new `compose.yaml` pins,
`build` builds the server image under the new tag, and `check-config` runs
the new server's start-up checks against `.env` without starting anything
(list below): it prints `check-config: ok`, or what would stop the server,
one variable per line, and exits 1. Correct `.env` until it prints `ok`,
then:

```sh
docker compose up -d
```

which recreates what changed. The server applies database migrations when it starts, and
`bootstrap` runs again. From this release on it also stores publish
passwords, restream keys and invitation links encrypted (log line `stored
credentials encrypted` on the first start); a release from before cannot
read them, so the way back is [Restore](#restore), not an older image.
MediaMTX's control API and playback server answer only the server from
this release on: anything else that called them on the compose network
(monitoring, scripts) gets `401`. So does a player that reads with
`READ_USER` and `READ_PASS`: give it a restream key (user `restream`)
instead. `READ_USER` and `READ_PASS` can be removed from `.env`; `gen-env`
adds `MEDIAMTX_HOOK_SECRET` (Changing settings). An embed player of your
own that sends the user `web` with the token of
`POST /api/v1/public/restream/{path}/playback` gets `401`: send that
answer's `username` (`embed`). MediaMTX no longer serves HLS, which was
reachable only on the compose network (and on `127.0.0.1:8888` with
`compose.dev.yaml`). Do not upgrade while a `pg_dump` runs: a migration
that alters a table waits for the dump's locks, and the panel, the app API
and new publish or play sessions stay down until the dump ends.

Upgrading from a release before 2026-12 also brings:

- Start-up checks that stop the server (outside `DEV_MODE`), with
  `unsafe configuration:` and one line per variable in
  `docker compose logs server`:
  - `PLAYBACK_SECRET` shorter than 32 characters, or starting, in any case,
    with `change-me-admin`, `change-me-viewer`,
    `change-me-playback-secret` or `CHANGE-ME`;
  - `ADMIN_TOKEN`, when set, the same; leave it empty to switch the static
    token off;
  - `MEDIAMTX_HOOK_SECRET`, when set, the same, or with anything but
    letters and digits;
  - `POSTGRES_PASSWORD` (from which `compose.yaml` builds `DB_URL`)
    starting with one of those placeholders (`DB_URL: placeholder
    password`), or making `DB_URL` unparseable (`DB_URL: cannot be parsed`);
  - `ZITADEL_ISSUER` set without `ZITADEL_CLIENT_ID` or without
    `ZITADEL_PROJECT_ID` (an external Zitadel; the bundled one fills all
    three from the bootstrap file);
  - `TRUSTED_PROXIES` with an entry that is neither an address, a prefix
    nor a host name (also with `DEV_MODE`).

  `EMAIL_ENABLED` other than `true`, `false` (in any case) or empty stops
  it as well.
  `check-config` above reports all of them before `up -d`; the values
  `gen-env` (Install) generates pass.
- E-mail: user and team invitations by e-mail answer
  `503 email_unavailable` unless `EMAIL_ENABLED=true`, or `EMAIL_ENABLED`
  is empty and `SMTP_HOST` is set. With an external Zitadel that sends mail,
  set `EMAIL_ENABLED=true` before `up -d`. Organization invite links work
  without either, as before ([E-mail](#e-mail)).
- Database migrations 0030 and 0035–0041 run at the first start. 0037 cuts
  every user-chosen name over 100 characters to its first 100 (streams,
  views, recording labels, uploaded recordings); a team name over 100
  characters becomes its first 100, or, when another team's name starts
  with the same 100, its first 63 characters, a space and the team's id.
  The old names are lost; the way back is [Restore](#restore).
- `rtmp_url` and `srt_url` in the API are empty strings unless
  `PUBLIC_RTMP_ENABLED` and `PUBLIC_SRT_ENABLED` are `true`, which
  `compose.plain-ingest.yaml` sets ([Plain RTSP, RTMP and SRT
  ingest](#plain-rtsp-rtmp-and-srt-ingest)); the release before filled them
  always. Publishing over RTMP or SRT to a MediaMTX that accepts it works
  as before.
- Team leads add to their team only accounts they invited, no longer see
  who added a member, and are limited per team to `LEAD_MAX_STREAMS_PER_TEAM`
  streams (50) and `LEAD_MAX_RECORDING_STREAMS_PER_TEAM` recording streams
  (50), and to `LEAD_INVITES_PER_DAY` invitations a day (100); a team above
  a limit keeps what it has and cannot add more ([security.md](security.md),
  "Team leads' self-service").
- A public view link shows a stream only while the view's owner is an
  administrator or the lead of the stream's team: a link whose owner only
  belongs to that team shows fewer streams than before.

After an upgrade that changes the MediaMTX pin in `compose.yaml`, check in
the new MediaMTX's source and release notes that the re-pair kick
([security.md](security.md), "Re-pairing and unpairing") still holds: a
session's `created` time is set before the auth call that admits it (the
WebRTC and RTSP sessions, the RTMP and SRT connections), the session and
connection types the server kicks (`sourceKickPath` in
`internal/api/kick.go`: `rtspSession`, `rtspsSession`, `webRTCSession`,
`rtmpConn`, `rtmpsConn`, `srtConn`) are still those of MediaMTX's control
API, and an RTSP client's first request still reaches the hook without a
user and password. Then run `scripts/e2e-selfhost.sh` against the new pin.

`deploy/Caddyfile` and `deploy/mediamtx.yml` are mounted as single files; a
running container keeps the content the file had when the container was
created. When an upgrade changes either, recreate the service (live streams
drop briefly):

```sh
docker compose up -d --force-recreate --no-deps caddy mediamtx
```

Zitadel and the login UI run the image tag pinned by `ZITADEL_VERSION`
(default in `compose.yaml`). A different tag is a Zitadel upgrade whose
database migrations cannot be undone: take the full backup, then follow
Zitadel's [Update and Scale ZITADEL](https://zitadel.com/docs/self-hosting/manage/updating_scaling)
guide and the [release notes](https://github.com/zitadel/zitadel/releases) of
every version in between; this guide has no procedure of its own. After a
Zitadel upgrade, run the token check in [docs/zitadel.md](zitadel.md)
section 9.

This version moves the default from v4.22.1 to v4.23.2, which fixes three
high-severity advisories (GHSA-g7q4-vwjg-vxcq, GHSA-96c5-qgp8-vc5r,
GHSA-p245-g2qx-8h8p). A `ZITADEL_VERSION` in `.env` that names an older
release keeps both containers on it, without these fixes, until it is
changed or removed. From v4.23.2, according to its release notes, a link
from Zitadel's e-mails (password reset, e-mail verification, invitation,
one-time code) opened in another browser than the one that asked for the
mail, or after an hour, completes its step and continues to the login
policy's default redirect URI instead of the panel or the app. `bootstrap`
sets it to `https://<PANEL_DOMAIN>/`, also on the `up -d` of this upgrade:
a password-reset link then opens the panel, and an e-mail-verification
link opened in a browser without a Zitadel session ends on the login UI's
verification success page ([E-mail](#e-mail)). A code typed in the
sign-in window is not affected. This concerns only an installation whose
Zitadel sends mail. Not exercised for this
version: the upgrade of an existing v4.22.1 database (the end-to-end test
starts a new one) and the refreshed-token half of the token check in
section 9. Take the full [backup](#backup) first and run that check after
`up -d`.

### Third-party images

`compose.yaml` pins Caddy, Postgres, MediaMTX, Zitadel and the login UI by
tag and digest. New pins come with a new version of this repository, and an
upgrade applies them. To check the running images for known vulnerabilities
between versions (Trivy, in Docker):

```sh
for i in $(docker compose config --images | sort -u); do
  docker run --rm -v /var/run/docker.sock:/var/run/docker.sock aquasec/trivy:0.77.0@sha256:6c905f47039ccead7e05e9c452b9a880e02d5a410d7eb6b70fa71fd9f7f54a36 image --quiet --scanners vuln --severity HIGH,CRITICAL "$i"
done
```

To move a pin before a release does, replace the tag and the digest in
`compose.yaml` (the digest of a tag: `docker buildx imagetools inspect <image>:<tag>`,
line `Digest:`) and run `docker compose pull` and `docker compose up -d`.
A changed major version of Postgres or a changed Zitadel version follows
the procedures above. `ZITADEL_VERSION` in `.env` replaces the tag and the
digest of both Zitadel images.

### Container users

Since 2026-12 no long-running container runs as root: Zitadel as its image's
user (1000), Caddy, `certsync` and MediaMTX as 10002, the server as 10001,
the login UI as its image's user, Postgres (entrypoint included) as its
image's `postgres` user (70), which already owns the cluster files of
earlier versions. Before each start the one-shots
`zitadel-volumes` and `media-volumes` give the volumes those services write
to their users; the first start after the upgrade changes the owner of every
file in `caddy_data`, `caddy_config`, `certs`, `recordings` and the two PAT
volumes, and in the local trial `localca`; later starts change nothing. The
files mounted from the checkout (`deploy/Caddyfile`, `deploy/mediamtx.yml`,
`deploy/postgres-init/`) must be readable by those users, as a checkout made
with the usual umask 022 is; with a stricter umask, run
`chmod -R a+rX deploy`.

`media-volumes` hands over only what is mounted under its `/v`. A volume
that an overlay of your own replaced with a host directory (for instance
`./certs` or a recordings directory kept from an earlier compose file)
stays as it is, and Caddy, certsync or MediaMTX cannot write it. Declare the
named volume as that directory instead, so that every service mounts it,
`media-volumes` included. At every start `media-volumes` then gives every
file and directory in it to 10002:10002 and keeps no record of the earlier
owners: use a directory that belongs to this stack alone, never one another
service writes.

```yaml
volumes:
  recordings:
    driver: local
    driver_opts:
      type: none
      o: bind
      device: /srv/rdeststream/recordings
```

If the named volume exists already, `docker compose` asks
`Volume "…_recordings" exists but doesn't match configuration in compose file. Recreate (data will be lost)?`;
what is lost is the named volume's content, not the directory's, so copy
that content into the directory first if you need it. Not verified on a
Linux host: the change of owner in such a directory (Docker Desktop does
not pass owners through to the host).

A file `media-volumes` cannot hand over, or a directory it cannot read,
stops the start: it exits 1 with
`media-volumes: could not give every file under /v to 10002:10002 (errors above).`
after the `chown` or `find` errors, and the services that wait for it do
not start. On NFS with `root_squash`, where root in the container acts as
`nobody`, chown the files to 10002:10002 on the NFS server and leave the
directories readable and searchable by others; `media-volumes` then finds
nothing to change. This holds for `certs` and `recordings`, not for
`caddy_data` and `caddy_config`: Caddy creates its directories readable by
itself only (0700), so the next start stops again; keep those two on local
disk. Not verified on a Linux host with NFS, nor which modes MediaMTX gives
the directories it creates; the message and the second case were checked in
Docker by dropping `CHOWN` and `DAC_READ_SEARCH`. Every start reads the
owner of every file in these volumes; on a large recordings tree that
delays each start, the first after the upgrade most, since it also changes
them.

Postgres runs as uid 70, which owns every cluster this `compose.yaml`
created. A cluster made by the Debian-based image (`postgres:<version>`
without `-alpine`) belongs to uid 999, and Postgres then restarts again and
again with
`initdb: error: could not access directory "/var/lib/postgresql/18/docker": Permission denied`;
the cluster is left untouched. Do not chown it: the Debian image sorts text
with glibc, the Alpine image with musl, so text indexes built by one are not
valid for the other. Start Postgres alone with the image that made it,
through an overlay of your own added to `COMPOSE_FILE` (`user: postgres`
names that image's own user, 999):

```yaml
services:
  postgres:
    image: postgres:18.7   # the tag that made the cluster
```

```sh
docker compose stop
docker compose up -d postgres
until docker compose exec -T postgres pg_isready -h 127.0.0.1 -U rdeststream; do sleep 1; done
```

Move an earlier backup aside, so that this one does not overwrite it:

```sh
[ ! -e backup ] || mv backup "backup.$(date -u +%Y%m%dT%H%M%SZ)"
```

Take the [backup](#backup) without its `docker compose stop server` and
`docker compose start server` lines, so that nothing writes after the dumps
and archives, and check it with the commands under [Upgrade](#upgrade)
that end in `echo backup verified`. If they do not print
`backup verified`, stop and do not run `down -v`: take the backup again
and check it again. Build the
server image (Install, step 4), remove the overlay and fetch the
third-party images (`docker compose pull --ignore-buildable`). Only then run
`docker compose down -v` and follow [Restore](#restore) with that backup.
Checked in Docker with
`postgres:18.7` and this `compose.yaml` (Postgres alone): the restarts and
the message, then the dumps, `down -v` and the Postgres part of Restore,
after which the Alpine image serves every row. The backup and the check,
both variants, were run as written in a stand-in project with the same
services and volumes: the check accepts a complete backup and refuses a
missing or empty file, a truncated dump, every archive cut at a 512-byte
boundary that loses a file or part of one (also recompressed into a
complete gzip stream) and cuts of the compressed files; a failing step
stops the backup before `backup written`. Not verified on a Linux host.

A release from before 2026-12 runs these services as root without
capabilities and cannot read the files so changed. Before going back to one,
give them back to root: after `docker compose down`, with the current files,

```sh
docker compose run --rm --no-deps --entrypoint find media-volumes /v -mindepth 1 -exec chown -h 0:0 {} +
docker compose run --rm --no-deps --entrypoint chown zitadel-volumes -R 0:0 /zitadel/admin-pat /zitadel/login-pat
```

(the second line only with the bundled Zitadel), then check out the earlier
release and start it. Without this step the earlier Caddy cannot read its
certificates (`permission denied` in its log, no HTTPS), and certsync and
MediaMTX cannot read or write theirs. This covers file ownership only: the
databases follow [Backup and restore](#backup-and-restore) and
[Upgrade](#upgrade), since their migrations cannot be undone.

## Backup and restore

| What | Where | Needed because |
|---|---|---|
| `.env` | checkout | `ZITADEL_MASTERKEY` and the database passwords |
| database `rdeststream` | volume `pgdata` | streams, devices, teams, views, invites, statistics |
| database `zitadel` | volume `pgdata` | accounts, applications, signing keys |
| `uploads` | volume, `/uploads` in `server` | recordings uploaded from the app; must come from the same backup as the database, which references the files |
| `bootstrap` | volume, `/bootstrap` in `bootstrap` | provisioned IDs and the sync PAT; without it `bootstrap` issues a new PAT |
| `zitadel-admin-pat`, `zitadel-login-pat` | volumes, `/zitadel/admin-pat` and `/zitadel/login-pat` in `zitadel` | written only at Zitadel's first start; without them `bootstrap` and the login UI fail |
| `caddy_data` | volume, `/data` in `caddy` | certificates and the ACME account |
| `recordings` | volume, `/recordings` in `mediamtx` | MediaMTX's recordings |

`caddy_config`, `certs` and (in the local trial) `localca` are rebuilt on
start.

### Backup

This is also the backup to take before an upgrade. The panel, the API and
new publish or play sessions are unavailable from `stop` to `start`, so that
the database and `uploads` match. With an external Zitadel, skip the
`zitadel.dump`, `bootstrap.tar.gz` and `zitadel-pats.tar.gz` lines: they
belong to the bundled Zitadel. Back up the external one where it runs.

```sh
mkdir -p -m 700 backup &&
cp .env backup/ &&
docker compose stop server &&
docker compose exec -T postgres pg_dump -U rdeststream -Fc rdeststream > backup/rdeststream.dump &&
docker compose exec -T postgres pg_dump -U rdeststream -Fc zitadel > backup/zitadel.dump &&
docker run --rm --volumes-from "$(docker compose ps -aq server)" -v "$PWD/backup:/backup" alpine:3.25.0 tar -C / -czf /backup/uploads.tar.gz uploads &&
docker run --rm --volumes-from "$(docker compose ps -aq bootstrap)" -v "$PWD/backup:/backup" alpine:3.25.0 tar -C / -czf /backup/bootstrap.tar.gz bootstrap &&
docker run --rm --volumes-from "$(docker compose ps -aq zitadel)" -v "$PWD/backup:/backup" alpine:3.25.0 tar -C / -czf /backup/zitadel-pats.tar.gz zitadel/admin-pat zitadel/login-pat &&
docker run --rm --volumes-from "$(docker compose ps -aq caddy)" -v "$PWD/backup:/backup" alpine:3.25.0 tar -C / -czf /backup/caddy_data.tar.gz data &&
docker run --rm --volumes-from "$(docker compose ps -aq mediamtx)" -v "$PWD/backup:/backup" alpine:3.25.0 tar -C / -cf /backup/recordings.tar recordings &&
echo backup written
docker compose start server
```

Each line up to `echo backup written` runs only if the one before it
succeeded; the last line starts the server either way. If the output does
not end with `backup written` (before the server's start), a step failed
and the backup is incomplete: take it again once the error it printed is
fixed.

Every file in `backup/` is secret: `.env`, the dumps, the PATs, the sync PAT
and the certificate keys. The publish passwords, restream keys and invitation
links in `rdeststream.dump` are encrypted with a key derived from
`PLAYBACK_SECRET`: restore the dump together with the `.env` of the same
backup. Move `backup/` off the host. While it, or a `backup.<time>/` copy
that [Upgrade](#upgrade) and [Container users](#container-users) move
aside, is in the checkout, `.dockerignore` keeps it out of the Docker build
context and `.gitignore` out of Git. The archives keep numeric owners and modes (the
server runs as uid 10001).

### Restore

Into an empty stack: the checkout of the backed-up version (or of the new
version after a Postgres major change, see [Upgrade](#upgrade)) with the same
`COMPOSE_FILE`, the server image built (Install, step 4), and `backup/` in the
checkout directory (move it out again afterwards). On a host where the stack
still exists, `docker compose down -v` empties it first; it deletes every
volume of the project, the databases included. With an external Zitadel, skip
the `bootstrap.tar.gz`, `zitadel-pats.tar.gz` and `zitadel.dump` lines.

```sh
cp backup/.env .env
docker compose create
docker run --rm --volumes-from "$(docker compose ps -aq server)" -v "$PWD/backup:/backup" alpine:3.25.0 tar -C / -xzf /backup/uploads.tar.gz
docker run --rm --volumes-from "$(docker compose ps -aq bootstrap)" -v "$PWD/backup:/backup" alpine:3.25.0 tar -C / -xzf /backup/bootstrap.tar.gz
docker run --rm --volumes-from "$(docker compose ps -aq zitadel)" -v "$PWD/backup:/backup" alpine:3.25.0 tar -C / -xzf /backup/zitadel-pats.tar.gz
docker run --rm --volumes-from "$(docker compose ps -aq caddy)" -v "$PWD/backup:/backup" alpine:3.25.0 tar -C / -xzf /backup/caddy_data.tar.gz
docker run --rm --volumes-from "$(docker compose ps -aq mediamtx)" -v "$PWD/backup:/backup" alpine:3.25.0 tar -C / -xf /backup/recordings.tar
docker compose up -d postgres
until docker compose exec -T postgres pg_isready -h 127.0.0.1 -U rdeststream; do sleep 1; done
docker compose exec -T postgres pg_restore -U rdeststream -d rdeststream < backup/rdeststream.dump
docker compose exec -T postgres pg_restore -U rdeststream -d zitadel < backup/zitadel.dump
docker compose up -d
```

The order matters: Postgres creates the empty databases and the `zitadel`
role on its first start (`deploy/postgres-init`), both dumps go in before
Zitadel starts, and `pg_isready` over TCP answers only after that
initialisation has finished. `docker compose logs bootstrap` then shows only
`unchanged` and `skipped`, and the accounts log in with their current
passwords.

## Troubleshooting

Keyed by the message. `docker compose logs <service>` shows a service's
messages.

**`required variable X is missing a value: set X in .env`** or
**`… run gen-env to add X to .env`** (from any `docker compose` command):
set the value in `.env`, or run step 5 of [Install](#install).

**`gen-env: no .env content on stdin.`**: `-i` is missing from `docker run`,
or `.env` is empty. Nothing was written.

**`gen-env: line N: unsupported .env syntax (multi-line quoted value); nothing was generated`**
or **`… (more than one assignment on a line) …`**: `gen-env` refuses the whole
file; simplify line N.

**`service "preflight" didn't complete successfully: exit 1`**, with one line
such as
`AUTH_DOMAIN is empty; set it in .env for the bundled Zitadel (COMPOSE_PROFILES=zitadel).`
per empty value (`AUTH_DOMAIN`, `ADMIN_EMAIL`, `ZITADEL_MASTERKEY`,
`ZITADEL_LOGIN_COOKIE_SECRET`, `ADMIN_INITIAL_PASSWORD`) in
`docker compose logs preflight`: set the named values (step 5 of
[Install](#install) writes the generated ones) and run `docker compose up -d`
again. Zitadel has not been started.

**Zitadel's first initialisation failed** (on the first start `zitadel` keeps
restarting or never becomes healthy; `docker compose logs zitadel` shows the
error): the initialisation cannot be repeated in place. Correct `.env` and
start again from empty volumes. This deletes every volume of the project,
including the certificates Caddy has obtained so far:

```sh
docker compose down -v
docker compose up -d
```

**The first administrator was created with a wrong `ADMIN_EMAIL`**: no new
start is needed. Log in to the Zitadel console
(`https://<AUTH_DOMAIN>/ui/console`) with that address, set the account's user name and verified e-mail address to the
right address (Users), then correct `ADMIN_EMAIL` in `.env` and run
`docker compose up -d`. If the account already has the right address and only
`.env` is wrong, correcting `.env` is enough; until then `bootstrap` warns
`admin grant: the first admin for ADMIN_EMAIL … was not found or does not qualify; the instance already has an active administrator, so nothing was granted`.

**The instance was created with a wrong `AUTH_DOMAIN`**: change it as in
[Changing settings](#changing-settings).

**`Bind for 0.0.0.0:80 failed: port is already allocated`** (or another
port): another process or a second instance holds a fixed host port.

**`optional dependency "bootstrap" didn't complete successfully: exit 1`**
(`exit 2` for `bootstrap: invalid environment:`), a warning of
`docker compose up -d`: the server's dependency on `bootstrap` is
`required: false`, so the server is started anyway. With the result of an
earlier successful run it starts with that result; on the first start there
is none, and it exits with
``bootstrap result /bootstrap/rdeststream.json missing; see "docker compose logs bootstrap"``
(next entry). The last line of `docker compose logs bootstrap` names the
step:

- `bootstrap: admin grant: no account qualifies as the first admin for ADMIN_EMAIL …`:
  the first administrator's account no longer matches `ADMIN_EMAIL` (renamed,
  e-mail changed, deactivated) and no other active administrator exists. The
  message ends with the remedy: reactivate that account in Zitadel, or set its
  user name and its verified e-mail address to `ADMIN_EMAIL`. A warning
  `admin grant: the first admin for ADMIN_EMAIL … was not found or does not qualify; the instance already has an active administrator`
  with exit 0 needs no action.
- `bootstrap: organization: admin PAT file /zitadel-admin-pat/admin.pat is missing or empty. …`:
  the `zitadel-admin-pat` volume is empty, for example after a restore
  without it. The login page does not load either: `docker compose logs zitadel-login`
  ends with `ZITADEL_SERVICE_USER_TOKEN_FILE=/zitadel/login-pat/login-client.pat is set. Awaiting file and reading token.`
  Restore both PAT volumes from the backup (the `zitadel-pats.tar.gz` line of
  [Restore](#restore)) and run `docker compose up -d`. Zitadel writes them only
  at its first start, so without a backup only a new Zitadel database (all
  accounts lost) brings them back.
- `bootstrap: smtp provider: 2 SMTP providers described "rdeststream"; want at most one`:
  delete one of them in the Zitadel console (instance settings, SMTP), or
  remove `SMTP_HOST`.
- `bootstrap: invalid environment:` followed by `VARIABLE: problem` lines,
  for example
  `SMTP_HOST: want a host name without port (the port goes in SMTP_PORT), got "mail.example.com:25"`:
  correct those variables in `.env` and run `docker compose up -d`.

**`dependency failed to start: container rdeststream-server-1 is unhealthy`**,
and `docker compose logs server` shows:

- **``bootstrap result /bootstrap/rdeststream.json missing; see "docker compose logs bootstrap"``**:
  with the bundled Zitadel (`AUTH_DOMAIN` set), `bootstrap` has not completed
  yet; its error is in `docker compose logs bootstrap` (previous entry). The
  server keeps restarting, also when `ADMIN_TOKEN` is set, and starts with
  the result once a `docker compose up -d` has run `bootstrap` successfully.
- **`no authentication configured: set ZITADEL_ISSUER (recommended) and/or ADMIN_TOKEN`**:
  `AUTH_DOMAIN`, `ZITADEL_ISSUER` and `ADMIN_TOKEN` are all empty. With an
  external Zitadel, `ZITADEL_ISSUER` is missing from `.env`.
- **`unsafe configuration:`** followed by lines such as
  `ADMIN_TOKEN: placeholder value; leave it empty to disable the static token`
  or `PLAYBACK_SECRET: shorter than 32 characters`, or
  **`missing required environment variables: …`**, or a single line such as
  `invalid STATS_TZ …`, `invalid RECORDING_JOIN_MAX_GAP …`,
  `invalid RECORDING_JOIN_PARAMS …` or `invalid THUMBNAIL_MAX_CONCURRENT …`:
  correct the named variables in `.env`
  and run `docker compose up -d`.

**`Instance not found. Make sure you got the domain right.`** from
`https://<AUTH_DOMAIN>`: Zitadel runs with another `AUTH_DOMAIN` than Caddy,
for example after `.env` was changed and only `caddy` was recreated. Run
`docker compose up -d`, then `docker compose restart server`; the `AUTH_DOMAIN`
row of [Changing settings](#changing-settings) says what a changed value
does.

**A viewer or a WebRTC publisher stays on "Connecting…"**: WebRTC media goes
directly to `PUBLIC_IP` on `WEBRTC_ICE_PORT` (UDP, or TCP as fallback).
`PUBLIC_IP` is wrong, or the port is closed in a firewall.

**RTSPS clients reject the certificate shortly after the first start, and
thumbnails and stream statistics fail**: `docker compose logs certsync` shows
`msg="certificate written"` with `source=placeholder`. Until Caddy has a certificate for
`RTC_DOMAIN`, `certsync` serves a self-signed placeholder and checks again
every `CERTSYNC_PENDING_INTERVAL` (30 s); the next line names the issuer
directory as `source`. If it stays on the placeholder, `docker compose logs caddy`
shows why the certificate was not issued (DNS not yet pointing at the host,
port 80 or 443 closed). A real certificate that expired or belongs to another
host name stays in place until Caddy issues a usable one.

**`503` with `"error": "email_unavailable"`**, or the panel shows "Email is
not configured on this server.", on a user or team
invitation: `EMAIL_ENABLED=false`, or `EMAIL_ENABLED` empty and `SMTP_HOST`
not set ([E-mail](#e-mail)).

**`zitadel admin grants unavailable; is_admin mirror not updated`** with
`status 401` in `docker compose logs server`, after `bootstrap` printed
`sync PAT: created`: the running server still holds the revoked PAT;
`docker compose restart server`.

**A newly created user is listed as `deleted`**: if this happens, the user list
cache has not caught up yet; it refreshes within 60 seconds.
