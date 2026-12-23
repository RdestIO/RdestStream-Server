# Integrating with RdestStream

This document is for developers who write their own app (Android, iOS, desktop or any other) that works like the official RdestStream Android app: it pairs with a server by QR code or PIN, receives publishing credentials and sends video to the server. It describes the public **integration contract v1**. The fields, error codes and URLs described here change only in backward-compatible ways (see [Compatibility and versioning](#compatibility-and-versioning)). Every server instance serves this document publicly at `https://<panel address>/docs/integration`, and the raw Markdown at `https://<panel address>/docs/integration.md`. The official Android app is the reference implementation: where this document is unclear, its behaviour is binding.

In the examples, `https://panel.example.com` is your instance's panel address and `https://rtc.example.com` its WebRTC domain.

## Two ways to integrate

**A. Pairing by QR code or PIN (this document).** Your app behaves like the official RdestStream app:

- it gets its own device token (`device_token`),
- the panel shows it as the stream's device, with its name and the time it was last seen,
- it can be stopped remotely from the panel ("Stop stream"),
- it fetches its current configuration itself, so a change of addresses on the server side needs no new pairing.

This path works with streams of the type **"Phone (RdestStream app)"** (`kind: "device"`).

**B. Direct publishing from "Source settings".** No pairing and no device token. For IP cameras, hardware encoders, OBS or ffmpeg. The operator creates a stream of the type **"Other app (ffmpeg, IP camera, OBS…)"** (`kind: "external"`), opens "Source settings" from the card's menu and copies the ready-made addresses and credentials into the source. Such a source cannot be stopped from the panel, because no device polls the server. Video is published the same way in both cases, so [Step 4: publishing video](#step-4-publishing-video) applies to case B too.

## Step 1: stream and QR code in the panel

1. An administrator creates the stream in the **"Streams"** tab, a team lead in the **"My team"** tab (the "New stream" button). The source must be **"Phone (RdestStream app)"**. Only streams of this type have "Generate PIN" in their menu.
2. In the stream card's menu (the "More options" icon), choose **"Generate PIN"**. The "Pairing PIN" dialog opens with a QR code, a six-digit PIN, a countdown to its expiry, and this server's address (the panel's origin, the `server` value of the QR code) in a field with a copy button.
3. The PIN:
   - is valid for **10 minutes** after it is generated,
   - is **single-use**: it stops working after a successful pairing,
   - stops working when a new PIN is generated for the stream, as does every other unused PIN of the stream.

   When the PIN expires, the dialog hides the QR code and its payload (item 4) and asks for a new PIN; the server address stays.
4. Below the QR code the dialog also shows the code's raw content (payload) with a copy button, so the parser and the pairing can be tested without a camera: paste the payload into your app or into the script of [End-to-end example without writing code](#end-to-end-example-without-writing-code).

The user can also type the PIN by hand. The app then needs the server address as well, typed into a text field from the dialog's "Server address" field; the reference app adds `https://` when the input has no scheme.

## Step 2: QR code format

The QR code holds one URI:

```text
rdeststream://pair?server=<panel origin, URL-encoded>&pin=<6 digits>
```

The panel builds it as `rdeststream://pair?server=${encodeURIComponent(window.location.origin)}&pin=${pin}`. The `server` value is therefore the panel's origin (scheme, host and port, if any), without a path and without a trailing `/`.

| Part | Value | Notes |
|---|---|---|
| scheme | `rdeststream` | case-insensitive |
| host | `pair` | case-insensitive |
| `server` parameter | e.g. `https%3A%2F%2Fpanel.example.com` | must start with `https://` once decoded |
| `pin` parameter | e.g. `483920` | exactly 6 ASCII digits `0-9` |
| other parameters | any | ignore them |

### Validation rules (as in the reference app)

1. Trim whitespace from both ends of the whole scanned content.
2. The scheme must equal `rdeststream` and the host `pair` (both case-insensitive). Otherwise reject the code: it belongs to something else.
3. Read the `server` and `pin` parameters (percent-decoded) and trim whitespace from both ends of each.
4. `server` must start with `https://` (case-insensitive). **Reject `http://`** and anything else: a QR code must not downgrade the token exchange to an unencrypted connection.
5. `pin` must have exactly 6 characters, each in `0-9`.
6. Ignore unknown parameters. Any other deviation from these rules rejects the code.

Forward compatibility: future panel versions may add parameters to the URI. Your parser **must not** reject them and **must not** require anything beyond `server` and `pin`.

The API base URL is `<server>/api/v1`, e.g. `https://panel.example.com/api/v1`. Remove any trailing `/` from `server` before appending `/api/v1`. Before it sends the PIN, the reference app asks the user to confirm the server's host. Do the same.

### Example payloads

| Payload | Result |
|---|---|
| `rdeststream://pair?server=https%3A%2F%2Fpanel.example.com&pin=483920` | valid: server `https://panel.example.com`, pin `483920` |
| `RdestStream://PAIR?pin=483920&server=https%3A%2F%2Fpanel.example.com&v=2` | valid (case and order do not matter, `v` is ignored) |
| `rdeststream://pair?server=http%3A%2F%2Fpanel.example.com&pin=483920` | rejected: `server` is not `https://` |
| `rdeststream://pair?server=https%3A%2F%2Fpanel.example.com&pin=48392` | rejected: the PIN has 5 digits |

### Kotlin (Android)

This parser matches the reference `parsePairingQr`:

```kotlin
import android.net.Uri

data class QrPairingPayload(val serverBaseUrl: String, val pin: String)

fun parsePairingQr(contents: String): QrPairingPayload? {
    val uri = runCatching { Uri.parse(contents.trim()) }.getOrNull() ?: return null
    if (uri.scheme?.equals("rdeststream", ignoreCase = true) != true) return null
    if (uri.host?.equals("pair", ignoreCase = true) != true) return null
    val server = runCatching { uri.getQueryParameter("server") }.getOrNull()?.trim().orEmpty()
    val pin = runCatching { uri.getQueryParameter("pin") }.getOrNull()?.trim().orEmpty()
    if (!server.startsWith("https://", ignoreCase = true)) return null
    if (pin.length != 6 || pin.any { it !in '0'..'9' }) return null
    return QrPairingPayload(server, pin)
}
```

### Swift (iOS)

```swift
import Foundation

struct QrPairingPayload { let serverBaseUrl: String; let pin: String }

func parsePairingQr(_ contents: String) -> QrPairingPayload? {
    let text = contents.trimmingCharacters(in: .whitespacesAndNewlines)
    guard let comps = URLComponents(string: text),
          comps.scheme?.lowercased() == "rdeststream",
          comps.host?.lowercased() == "pair" else { return nil }
    // queryItems returns values that are already percent-decoded.
    func param(_ name: String) -> String {
        (comps.queryItems?.first { $0.name == name }?.value ?? "")
            .trimmingCharacters(in: .whitespacesAndNewlines)
    }
    let server = param("server")
    let pin = param("pin")
    guard server.lowercased().hasPrefix("https://") else { return nil }
    guard pin.count == 6, pin.allSatisfy({ ("0"..."9").contains($0) }) else { return nil }
    return QrPairingPayload(serverBaseUrl: server, pin: pin)
}
```

### JavaScript / TypeScript

For a scheme that is not one of the URL Standard's special schemes, `new URL()` parses `//pair` as the authority, so `url.host` is `"pair"` and `url.protocol` is `"rdeststream:"`.

```javascript
function parsePairingQr(contents) {
  let url;
  try {
    url = new URL(contents.trim());
  } catch {
    return null;
  }
  if (url.protocol.toLowerCase() !== 'rdeststream:') return null;
  if (url.host.toLowerCase() !== 'pair') return null;
  const server = (url.searchParams.get('server') ?? '').trim();
  const pin = (url.searchParams.get('pin') ?? '').trim();
  if (!server.toLowerCase().startsWith('https://')) return null;
  if (!/^[0-9]{6}$/.test(pin)) return null;
  return { serverBaseUrl: server, pin };
}
```

## Step 3: pairing — POST /api/v1/devices/pair

Exchanges the single-use PIN for a permanent device token and the stream's configuration. The endpoint is public: it needs no `Authorization` header.

```http
POST /api/v1/devices/pair HTTP/1.1
Host: panel.example.com
Content-Type: application/json

{ "pin": "483920", "device_name": "MyApp · Pixel 8" }
```

| Request field | Type | Required | Description |
|---|---|---|---|
| `pin` | string | yes | exactly 6 digits `0-9` |
| `device_name` | string | no | the device's name shown in the panel, see below |

Optional headers of every later request, not of this one: [App identification](#app-identification-optional).

Response `200 OK`:

```json
{
  "device_token": "DEVICE_TOKEN",
  "stream": {
    "id": "1e8e7c3a-5b1f-4c2e-9a77-0d3b2f6a9c10",
    "name": "Desk 1",
    "path": "s-7f3a2b",
    "kind": "device",
    "comment": "",
    "rtsp_url": "rtsp://s-7f3a2b:PASSWORD@stream.example.com:8554/s-7f3a2b",
    "rtsps_url": "rtsps://s-7f3a2b:PASSWORD@stream.example.com:8322/s-7f3a2b",
    "whip_url": "https://rtc.example.com/s-7f3a2b/whip",
    "rtmp_url": "rtmp://stream.example.com:1935/s-7f3a2b?user=s-7f3a2b&pass=PASSWORD",
    "srt_url": "srt://stream.example.com:8890?streamid=publish:s-7f3a2b:s-7f3a2b:PASSWORD",
    "publish_username": "s-7f3a2b",
    "publish_password": "PASSWORD",
    "record_enabled": false
  }
}
```

`device_token` is 48 random alphanumeric characters. The server returns it **only once**, in this response, and stores only its SHA-256 hash. A lost token cannot be recovered: the device has to pair again.

### The `stream` object

`GET /api/v1/devices/me/config` returns the same object (see [Step 5](#step-5-lifecycle-after-pairing)).

| Field | Type | Description |
|---|---|---|
| `id` | string (UUID) | the stream's identifier |
| `name` | string | the stream's name given in the panel, e.g. to show to the user |
| `path` | string | the path on the media server, of the form `s-<12 hex characters>` (streams created by earlier server versions: `s-<6 hex characters>`); treat it as an opaque string |
| `kind` | string | `"device"` or `"external"`; for paired devices, in practice `"device"` |
| `comment` | string | a short description of the stream from the panel, may be empty |
| `rtsp_url` | string | `rtsp://<user>:<pass>@<host>:<port>/<path>`, unencrypted RTSP with the credentials in the URL (default port `8554`); for third-party publishers on an instance with plain ingest, not used by the reference app ([Choosing a protocol](#choosing-a-protocol)) |
| `rtsps_url` | string | `rtsps://<user>:<pass>@<host>:<port>/<path>`, RTSP over TLS (default port `8322`); an **empty string** when the instance does not offer RTSPS; the certificate rules of the reference app: [RTSP / RTSPS](#rtsp--rtsps) |
| `whip_url` | string | `<WebRTC base>/<path>/whip`, the WHIP (WebRTC) endpoint; `https://` in production |
| `rtmp_url` | string | `rtmp://<host>:<port>/<path>?user=<user>&pass=<pass>` (default port `1935`); an **empty string** when the instance does not offer RTMP |
| `srt_url` | string | `srt://<host>:<port>?streamid=publish:<path>:<user>:<pass>` (default port `8890`); an **empty string** when the instance does not offer SRT |
| `publish_username` | string | the publishing user name (currently equal to `path`; do not rely on that) |
| `publish_password` | string | the publishing password, 24 alphanumeric characters |
| `record_enabled` | bool | whether the server records this stream; changed in the panel or by the device (`PUT /devices/me/recording`); `false` while the server has paused recording for lack of disk space |

Always take the ingest addresses from the server's response. Do not build them from `path` and do not hard-code hosts or ports: every instance can have different ones.

### Errors

Every error has the body `{ "error": "<code>", "message": "<description for humans>" }`. Handle errors by the `error` field, not by `message`.

| Status | `error` | Meaning | What to do |
|---|---|---|---|
| `400` | `invalid_json` | the body is not valid JSON | client bug |
| `400` | `invalid_pin_format` | the PIN is not exactly 6 digits | ask for a correct PIN |
| `404` | `pin_not_found` | the PIN does not exist or has been used | ask for a new PIN from the panel |
| `410` | `pin_expired` | the PIN existed, but its 10 minutes are over (once any new PIN has been generated on the server, an expired PIN answers `404 pin_not_found` instead) | ask for a new PIN from the panel |
| `410` | `pin_expired` | the PIN is valid, but during its validity the server received 30 pairing attempts that paired no device (answered `404` or `410`), from any addresses and with any values; requests refused with `400`, `429` or `503` do not count (`message`: "pin is no longer valid after too many attempts, request a new one") | ask for a new PIN from the panel |
| `429` | `rate_limited` | more than 10 pairing requests per minute from this address (`Retry-After: 60`) | wait `Retry-After` seconds and try again |
| `429` | `rate_limited` | 10 failed pairing attempts (`404`, `410`) from this address within 15 minutes (`message`: "too many failed pairing attempts from this address, try again later"; `Retry-After` up to 900 s) | wait `Retry-After` seconds |
| `500` | `internal_error` | server error | try again later |
| `503` | `busy` | the server is not accepting pairings at the moment (`Retry-After: 1`) | try again after `Retry-After` seconds |

If a response carries no recognisable `error` (because a proxy or a captive portal answered, for one), the reference app maps the status alone: `400` → `invalid_pin_format`, `401` → `invalid_token`, `404` → `pin_not_found`, `410` → `pin_expired`, `429` → `rate_limited`. Any other status is an unexpected error to it. Every request of the reference app has a 10-second timeout (connecting, reading, the whole request).

### Limits

An "address" here is an IPv4 address or a whole IPv6 /64 network.

- **10 requests per minute per address** for `POST /devices/pair`, successful attempts included (sliding window).
- **10 failed pairing attempts per address per 15 minutes** (sliding window). After that, requests from that address get `429 rate_limited` until the oldest of those attempts is 15 minutes old (`Retry-After` gives the seconds left).
- **30 failed attempts per PIN.** Every attempt that reached the database and paired no device (answered `404` or `410`) counts against every PIN valid on the server at that moment, whatever value it sent and whatever address it came from. Requests refused earlier (`400`, `429`, `503`) do not count. After 30 such attempts a PIN answers `410 pin_expired` even to its correct value, and a new one has to be generated. Successful pairings do not count.
- A global limit of requests per address for the whole server, set by the instance's administrator (default 1500 per minute). Beyond it the server answers `429 rate_limited` with `Retry-After: 60`.
- A request body may not exceed 1 MiB. Exception: a chunk of an uploaded recording (`PUT /devices/me/uploads/{id}/chunk`) may have up to `chunk_max_bytes` bytes, see [Uploading recordings](#uploading-recordings-optional).

### Effects of a successful pairing

- The PIN is marked as used.
- **A stream has one device.** A device paired earlier with the same stream is removed and its token stops working: its next call to `/devices/me/*` gets `401 invalid_token`.
- The panel shows the new device's name on the stream.
- **The stream gets a new publishing password.** The response carries it in `publish_password` and in the ingest addresses. The media server refuses the previous credentials from the next connection attempt on, and the server cuts off a publication opened before the pairing within a few seconds. After pairing, publish only with the credentials of this response (or of `GET /devices/me/config`).
- If the stream is publishing at that moment, the server records the stop reason `unpaired` (the replaced device can no longer report its stop) and ends the current streaming session in the administrator's statistics with that reason. The next publication clears the reason. The statistics open the new device's session as soon as the publisher's byte counter grows again, also when publishing goes on over the same connection.

### `device_name`

- Free text. The server trims whitespace from both ends and cuts the value to **64 characters** (Unicode characters, not bytes). A longer name is cut without an error.
- The field is optional, but do not leave it out: the operator recognises the device in the panel by this name and by the time it was last seen.
- Recommended format: `<app name> · <device model>`, e.g. `MyApp · iPhone 15`. It tells your app apart from the official one, which sends only the model, e.g. `Pixel 8`. Let the user edit the name before pairing.

### Storing the token

Store `device_token`, the server's base URL and the `stream` object in the system's secure storage: Android Keystore / EncryptedSharedPreferences, the iOS Keychain, the system's credential manager on desktop. Exclude them from cloud backups and from transfer to another device, as the reference app does. Details: [Security](#security).

## Step 4: publishing video

Publishing does not go through the panel's API: it goes straight to the media server (MediaMTX). On every publishing attempt the media server asks the RdestStream server whether the given user name and password match the stream's path. Only the stream's `publish_username` and `publish_password` are accepted, whatever the protocol. The device token is **not** used for publishing.

### Choosing a protocol

| Protocol | Field | Default port (production) | Authentication | When to use |
|---|---|---|---|---|
| WebRTC (WHIP) | `whip_url` | `443/tcp` (HTTPS, signalling); `8189/udp` and `8189/tcp` (ICE, media) | HTTP Basic `publish_username:publish_password` or `Authorization: Bearer <publish_username>:<publish_password>` | lowest latency, mobile apps; the reference app's only protocol when `rtsps_url` is empty (with its "Debug options" on) |
| RTSP | `rtsp_url` | `8554/tcp` (UDP RTP/RTCP: `8000`/`8001`) | credentials in the URL | cameras, encoders and other third-party publishers, on an instance with the plain-ingest overlay; **unencrypted**; not used by the reference app |
| RTSPS | `rtsps_url` | `8322/tcp` (UDP SRTP/SRTCP: `8004`/`8005`) | credentials in the URL | RTSP with TLS encryption; the reference app's protocol from 1.15.0, over TCP only, so it needs only `8322/tcp` (`8004`/`8005` serve other RTSPS clients); only when the field is not empty |
| RTMP | `rtmp_url` | `1935/tcp` | `?user=…&pass=…` in the URL | encoders and cameras that support only RTMP; **unencrypted**; only when the field is not empty |
| SRT | `srt_url` | `8890/udp` | credentials in `streamid` | IP cameras and poor links; Caller mode; only when the field is not empty |

The ports and hosts are defaults. An instance can use others, so always use the URLs the server returns.

From 1.15.0 the reference app publishes to `rtsps_url`; when `rtsps_url` is empty, only over WHIP, with its "Debug options" on. Over plain RTSP it never sends the credentials to a server that asks for Basic authentication, which MediaMTX with `authMethod: http` always does, so `rtsp_url` with its credentials is for cameras and encoders.

### WebRTC (WHIP)

Flow (RFC 9725, WHIP):

1. Gather the ICE candidates (or use trickle ICE, see step 3) and send the local SDP offer:

   ```http
   POST /s-7f3a2b/whip HTTP/1.1
   Host: rtc.example.com
   Content-Type: application/sdp
   Authorization: Basic cy03ZjNhMmI6UEFTU1dPUkQ=

   v=0
   o=- ...
   ```

2. The `201 Created` response carries the SDP answer in its body and a `Location` header with the URL of the created session. Resolve a relative `Location` against `whip_url`.
3. Optional: send further ICE candidates in `PATCH` requests to the `Location` URL (trickle ICE). The reference app does not use trickle ICE: it sends the offer once every candidate is gathered.
4. To end publishing, send `DELETE` to the `Location` URL with the same `Authorization` header.

The `Authorization` header has one of two equivalent forms:

- `Authorization: Basic base64(<publish_username>:<publish_password>)`, as the reference app sends it,
- `Authorization: Bearer <publish_username>:<publish_password>`: literally the user name, a colon and the password, without base64. This form is for WHIP clients that have only a "Bearer Token" field (OBS, for one). The panel shows it in "Source settings" as "Bearer token".

Media flows over ICE on port `8189` (UDP, with TCP as a fallback for networks that block UDP). WHIP signalling goes over HTTPS through the instance's WebRTC domain.

### RTSP / RTSPS

- Publish (`ANNOUNCE`/`RECORD`) straight to `rtsp_url` or `rtsps_url`. The user name and password are in the URL, so the RTSP client must take its credentials from the URL.
- The recommended transport is **TCP (interleaved)**: it works behind NAT and firewalls without extra ports. UDP is available too and has lower latency on lossy links. The reference app publishes RTSPS over TCP only (interleaved in the TLS connection; it has no SRTP), so it needs only the RTSPS TCP port; the SRTP UDP ports `8004`/`8005` serve other RTSPS clients.
- `rtsps_url` is empty when the instance does not offer RTSPS. That leaves `rtsp_url`, which is **not encrypted** (credentials and video travel in cleartext). For encryption, choose WHIP (HTTPS + DTLS/SRTP) or RTSPS.
- The reference app accepts an RTSPS certificate only if it names the URL's host among its subject alternative names: a dNSName for a host name (a wildcard only as the whole left-most label), an iPAddress for an IP address. The common name is not read, and SNI goes only with host names. A server that hands out an `rtsps_url` with an IP address needs a certificate with that address among its subject alternative names.
- On an instance that requires encrypted ingest (`rtspEncryption: strict`), the unencrypted `rtsp_url` is not served, although the field stays filled for backward compatibility. Publish to `rtsps_url` there.

### RTMP

Publish to `rtmp_url` as it is. The media server reads the user name and password from the `user` and `pass` query parameters. If the client splits the address into a server and a stream key, the key is everything after the last `/`, i.e. `<path>?user=…&pass=…`.

### SRT

Publish to `srt_url` in **Caller** mode. The user name and password are in `streamid`, in the form `publish:<path>:<user>:<pass>`. Do not add a separate `passphrase`: the instance does not require one.

### Codecs

The media server **does not transcode**. What you send reaches the viewers, who watch the stream in the panel in a browser (WebRTC/WHEP), unchanged. Recommendations:

- **Video: H.264**, Constrained Baseline or Main profile, `yuv420p`, **no B-frames**, a keyframe every 1–2 s. The reference app publishes this codec, and every browser plays it over WebRTC.
- **Audio (optional): Opus.** Over WebRTC a browser plays only Opus (and possibly G.711). AAC audio is accepted over RTSP, RTMP and SRT and can be recorded, but the panel plays the stream silent. That is why the reference app prefers Opus to AAC over RTSP too. Over RTMP your client may not offer Opus; AAC is acceptable then, with that limitation.
- Other codecs the media server accepts on a protocol (e.g. H.265, VP8, VP9, AV1) are accepted, but whether the panel plays them depends on the viewer's browser. They are not part of this contract.

### When a stream is online

The panel shows a stream as "LIVE" (`online: true`) when the media server reports its path as ready **and** the byte counter of the data received from the publisher has grown within the last **5 s**. The counter is the publisher session's `bytesReceived`, or, for source types without a session list, the path's own `bytesReceived`. A publisher that has stopped sending data is offline after 5 s, even while its session lasts. The server reads this state from the media server in the background every second, and the panel refreshes it every few seconds. The online state does not depend on the device token, only on whether publishing is going on.

The viewer responses that carry `online` (stream list, views, public view, embed page) also carry `stop_reason` (a code or `null`) and `stop_reason_at` (RFC 3339 in UTC, or `null`). Both fields are always present:

| Stream state | `stop_reason` | `stop_reason_at` |
|---|---|---|
| `online: true`, or the media server unreachable | `null` | `null` |
| a recorded reason: from a [stop report](#stop-report-post-apiv1devicesmestopped), or `unpaired` recorded by the server | the reason's code | the moment of the stop |
| no recorded reason, last publication more than 10 s ago | `no_signal` | the moment of the publisher's last data (±1 s); `null` when unknown (no data since the server restarted, older than 24 h, or from before the last publication) |
| no recorded reason, a publication within the last 10 s (the path does not count as live yet) | `null` | `null` |
| the stream has never published | `null` | `null` |

Every new publication clears a recorded reason.

## Step 5: lifecycle after pairing

Every endpoint below requires the header `Authorization: Bearer <device_token>` and updates the device's `last_seen_at`, from which the panel shows when the device was last seen. Exception: a stop report with `elapsed_ms > 600000` does not change `last_seen_at`.

### Refreshing the configuration: `GET /api/v1/devices/me/config`

- `200 OK` returns `{ "stream": { ... } }`, the same object as the pairing. Overwrite the stored configuration with it.
- `401 invalid_token` means the token is unknown or revoked.

Recommended behaviour (as in the reference app):

- Refresh the configuration when the app starts or the paired device's screen opens.
- When a refresh fails (no network), work from the stored configuration and retry when connectivity returns or the app comes back to the foreground.
- Do not refresh more often than **every 5 seconds**, whatever triggers the refresh. Measure that interval with a monotonic clock, not with wall-clock time.
- Do not repeat a successful refresh on every network change.

### State and remote stop: `GET /api/v1/devices/me/state`

```json
{ "stop_requested_at": "2026-09-30T12:34:56.123456789Z", "record_enabled": false }
```

`record_enabled` is the stream's current recording state on the server; it is `false` also while the server has paused recording for lack of disk space. A client can set its recording switch from it (see [Recording from the phone](#recording-from-the-phone-put-apiv1devicesmerecording)).

`stop_requested_at` is the time of the last "Stop stream" command given in the panel (RFC 3339 with nanoseconds, UTC), or `null` if there never was one. **The server never clears it.** After the first stop the value stays set for good, so a value alone is not a command.

Rules:

- Poll **about every 10 seconds, and only while publishing**. Outside publishing, read the state only once per occasion: once when the stream screen comes back to the foreground, and once after the network returns (to show `record_enabled`, for one).
- When publishing starts, remember the current value as the **baseline** and do nothing with it.
- Stop publishing **exactly once** when a later successful response carries a **value** different from the remembered one. Then take the new value as the baseline.
- Compare the values as strings, not as times. That comparison is immune to clock skew between the device and the server.
- Network errors and timeouts **never** stop publishing and never change the remembered value.
- Keep the remembered value for the whole lifetime of the process, not only for one publishing session. Then a command given while the device was offline is detected when the network returns, and a command that has already stopped one session does not stop the next.

A remote stop takes about one polling interval. The server does not disconnect the publisher by force: publishing ends when the app stops it.

```text
lastMarker = <none>; observedOnce = false      // kept for the whole process

while publishing, every ~10 s:
    resp = GET /devices/me/state
    if network error/timeout:  continue        // change nothing
    if 401 invalid_token:      see "Handling 401"
    m = resp.stop_requested_at                 // string or null
    stop = observedOnce and m != null and m != lastMarker
    lastMarker = m; observedOnce = true
    if stop: stop publishing (once) and end the loop
```

While publishing, the polls may carry two optional parameters, e.g. `GET /api/v1/devices/me/state?source=screen&local_recording=0`:

- `source`: `screen` or `usb_grabber`. Leave the parameter out for any other video source.
- `local_recording`: `1` when the device records the publication locally, otherwise `0`. A session counts as recorded locally if at least one poll during it had `1`. Polls from before the session opened (while publishing is still connecting) count too, if no gap between them, or between the last of them and the session's opening, exceeds 2 minutes.

Either parameter can be left out independently of the other; without them, the session's video source and local recording are unknown in the administrator's statistics. The server skips an unknown value, and the response does not depend on the parameters. Send the single reads outside publishing without parameters. An older server ignores them.

### Stop report: `POST /api/v1/devices/me/stopped`

When publishing ends, send the stop reason. Viewers of the offline stream see it in the panel and on the embed page.

```json
{ "reason": "device_stop", "elapsed_ms": 140 }
```

| `reason` | When |
|---|---|
| `device_stop` | the user stopped publishing on the device, also by unpairing in the app (send the report before you delete the token) |
| `panel_stop` | a command from the panel stopped publishing (a change of `stop_requested_at`) |
| `system_stop` | the system ended the screen capture |
| `usb_grabber_lost` | the USB grabber that was the video source was disconnected |
| `device_error` | an error on the device interrupted publishing |

`elapsed_ms` is the number of milliseconds from the stop to sending this attempt, measured with the device's monotonic clock and computed anew for every attempt: an integer ≥ 0; a missing field means `0`. The server takes `now − elapsed_ms` as the moment of the stop, so the device's wall clock does not matter.

Responses:

- `204 No Content` — accepted. Also when the server did not record the report: it is older than 10 minutes (`elapsed_ms > 600000`), or the moment of the stop falls less than 2 s after the stream's last publication. The server attributes such a report to the previous session (a quick stop and start); the 2 s margin covers the time the report takes through the network.
- `400` with `invalid_json`, `invalid_reason` or `invalid_elapsed` (a negative or non-integer `elapsed_ms`) — do not retry.
- `401 invalid_token` — do not retry, see [Handling 401](#handling-401-invalid_token).

Rules:

- Report only the end of a session that was publishing. A failed start and a restart of publishing (a stop and an immediate start, e.g. after a change of settings) are not a stop.
- Sending must not delay the end of publishing: send the report in the background.
- On a network error, a timeout or a `5xx`, retry at growing intervals (e.g. 2, 5, 10 and 30 s, then every 60 s), for at most 10 minutes from the stop. Keep only the newest event: a new stop replaces an older unsent one.
- `404` means a server without this endpoint. Drop the report.
- Do not report a stop after `401 invalid_token`. The server records the reason `unpaired` itself (unpairing in the panel, pairing the stream again during publishing); a client cannot send it.
- Every new publication clears a recorded reason.

### Recording from the phone: `PUT /api/v1/devices/me/recording`

An **optional** endpoint. A server without it answers `404` or `405`; the client then hides its switch.

```json
{ "enabled": true }
```

- `200 OK` returns `{ "record_enabled": true }` (the state after the change; `false` while the server has paused recording for lack of disk space).
- `400 invalid_json`: the body is not JSON, or `enabled` is not a boolean.
- `400 invalid_request`: `enabled` is missing.
- `401 invalid_token`: the token is unknown or revoked (also when the stream has been deleted).
- `409 recording_paused`: switching on while the server has paused recording for lack of disk space. The server does not refuse switching off.
- `409 recording_limit_reached`: switching on when the stream's team already has as many recording streams as the server's limit allows.
- `429 rate_limited`: with the header `Retry-After: 60`.

On either `409` the reference app shows "Could not change recording on the server" and leaves the switch as it was.

The effects are those of the switch in the panel; the change goes to the audit log as `stream.record` with the actor `device:<device id>`.

### Uploading recordings (optional)

Resumable upload of recordings made on the device; an uploaded recording appears in the panel in the stream's list of recordings. The feature is **optional**: a server without it answers `POST /api/v1/devices/me/uploads` with `404` or `405`. Hide uploading then.

An upload belongs to the token's **stream**, not to the device: after pairing again with the same stream, the new device sees and finishes the uploads of the previous one. An upload of another stream, one that does not exist, one the server deleted (eviction, cleanup, rejection by `complete`) and an `{id}` that is not a UUID all get the same `404 upload_not_found`. Send a `POST` with the same `client_id` then; it creates a new upload (`201`).

Every endpoint can also answer `401 invalid_token`, `429 rate_limited` with `Retry-After: 60` (the global limit per address: wait and resume from a `GET`) and `500 internal_error` (transient).

After a `401` with the body `{"error": "invalid_token"}`, the reference app stops its upload queue until the pairing changes and shows a notification; it deletes neither the pairing nor the files. A `401` without that body is retried like a transient error.

| Endpoint (under `/api/v1/devices/me`) | Body | Success | Errors |
|---|---|---|---|
| `POST /uploads` | `{"client_id": str, "filename": str, "size_bytes": int, "start": "RFC 3339 with offset", "duration_ms": int}` | `201` new / `200` existing: `{"id": uuid, "status": "uploading"\|"complete", "received_bytes": int, "chunk_max_bytes": 8388608}` | `400 invalid_json`, `invalid_client_id`, `invalid_filename`, `invalid_size`, `invalid_start`, `invalid_duration`; `413 file_too_large`; `507 insufficient_storage` |
| `GET /uploads/{id}` | – | `200 {"id", "status", "received_bytes", "size_bytes"}` | `404 upload_not_found` |
| `PUT /uploads/{id}/chunk?offset=N` | raw bytes (any `Content-Type`, `Content-Length` recommended) | `200 {"received_bytes": int}` | `400 invalid_offset`; `404 upload_not_found`; `409 offset_mismatch` with `received_bytes`; `413 chunk_too_large`; `507 insufficient_storage` |
| `POST /uploads/{id}/complete` | `{"sha256": "64 hex characters"}` | `200 {"id", "status": "complete"}` | `400 invalid_json`, `invalid_sha256`; `404 upload_not_found`; `409 offset_mismatch` with `received_bytes`; `422 checksum_mismatch`, `invalid_media`; `507 insufficient_storage` |
| `DELETE /uploads/{id}` | – | `204` | `404 upload_not_found`; `409 upload_complete` |

Rules:

- You choose `client_id`, constant for the file.
- `POST`: `client_id` 1–128 characters, `filename` 1–255 characters (Unicode characters, not trimmed, valid UTF-8 without NUL); `size_bytes` > 0, at most 2147483648 (2 GiB; more → `413 file_too_large`); `start` required, RFC 3339 with `Z` or an offset (no zone → `invalid_start`); `duration_ms` ≥ 0, missing = 0. A non-integer number or a field of the wrong type → `invalid_json`.
- A `POST` with a `client_id` known for the stream: a completed upload → `200`, `status: "complete"`, `received_bytes == size_bytes`; an unfinished one with the same `size_bytes` → `200` with the current `received_bytes`; an unfinished one with another `size_bytes` → the old one is deleted, `201` with a new `id`.
- A stream has at most 3 unfinished uploads. A `POST` that would create a fourth deletes the one whose last chunk is the oldest.
- `chunk` appends only when `offset == received_bytes`. Otherwise it answers `409` with the body `{"error": "offset_mismatch", "message": "…", "received_bytes": N}`: continue from `N`. Always take the next `offset` from a response (`200`, `409`) or from `GET`, never from your own counter.
- A body longer than `min(chunk_max_bytes, size_bytes − received_bytes)` → `413 chunk_too_large`, and nothing is appended.
- When the connection breaks during a chunk, or no byte arrives for 60 s, the server keeps the bytes received until then. A retried chunk waits until the earlier request of the same upload has ended, and may then get `409` with a new `received_bytes`.
- `chunk` on a completed upload → `409` with `received_bytes == size_bytes`; call `complete`.
- `complete` computes the SHA-256 of the whole file during the request (up to about a minute for 2 GiB): set the response timeout to at least 120 s. The case of `sha256` does not matter. `received_bytes < size_bytes` → `409 offset_mismatch`.
- The file must be a plain MP4 with a video track: `ftyp` at the start, at most 1024 top-level boxes, one `moov` of at most 64 MiB (67108864 B, before or after `mdat`), a non-zero duration in `mvhd`. A fragmented MP4, audio only or a truncated file → `422 invalid_media`. The server takes the recording's duration from the file; the `duration_ms` of the `POST` only goes to the log.
- `422 checksum_mismatch` and `422 invalid_media` delete the upload; a retry starts from `POST`.
- `complete` again on a completed upload: the same checksum → `200`, another one → `422 checksum_mismatch`, without deleting. The result is stored also when you disconnect while the checksum is being computed, so after a broken connection retry `complete`.
- `DELETE` cancels an unfinished upload. The device cannot delete a completed one (`409 upload_complete`).
- `507 insufficient_storage`: the server has too little free space or cannot write.
- Do not retry `413`, `422` and `507` automatically.

### Handling `401 invalid_token`

A `401` whose `error` field is `invalid_token`, from any `/devices/me/*` endpoint, means this device no longer exists on the server. Possible causes:

- the operator unpaired the device in the panel ("Unpair device"),
- another device paired with the same stream and replaced this one,
- the stream was deleted (the server deletes a stream's devices and PINs with it).

Then delete the token, the server address and the stored publishing credentials, and show the pairing screen again. The token does not become valid again.

The reference app is more careful while publishing: it treats a single `401` as a transient error and ends publishing and deletes the pairing only after **two consecutive** `401` responses (at least 10 s apart). That protects against stray `401`s from intermediaries such as a captive portal. We recommend the same. In addition, treat as a revoked token only a response with a JSON body that carries `error: "invalid_token"`. The reference app does so for recording uploads. In its other `/devices/me/*` calls it counts a `401` without a body as `invalid_token` too: a configuration refresh outside publishing then deletes the pairing at once, and during publishing the rule of two consecutive responses applies. Reading and changing `record_enabled` never delete the pairing.

### Pairing again

The user can pair the device again at any time with a new PIN, also with another stream. A new pairing gives a new token. The previous token of the same stream (on this or another device) stops working. When moving to another stream, delete the old publishing configuration.

### Logging in on the server (reference app)

The reference app logs in to the server's Zitadel to show its streams (`app_client_id` of `GET /api/v1/config`, described in `docs/api.md`). From 1.15.0 its redirect URI is `pl.rdest.screenstream:/auth/callback/<host>` (`pl.rdest.screenstream.dev:` for debug builds), where `<host>` is the host of the address the user typed, in lower case, without the port and without one trailing dot, an IPv4 address as four decimal numbers without leading zeros. The key ties the code to the server the login started with, so the identity provider of another deployment cannot complete it (OAuth mix-up). The server registers exactly these two URIs for `PANEL_DOMAIN`'s host on its native client, `RdestStream Android`; the bare `…:/auth` of earlier releases is gone, so the app's releases from 1.15.0 need a server with this change and earlier ones cannot log in to it. A login through another name of the server fails at the identity provider. To a server given by an IPv6 address the app does not log in: a URI path cannot carry the address's brackets.

The client stays one native client per server, without development mode or redirect URI patterns, and never holds another server's key. A Zitadel not managed by the server's `bootstrap` needs the two keyed URIs added by hand and the bare `…:/auth` removed; on the bundled Zitadel, URIs added by hand for other names of the server vanish at the next `bootstrap` run (`docs/zitadel-app-login.md` in the server repository). An app of your own logs in through its own native client with its own redirect URIs, which the operator registers.

### App identification (optional)

Since version 1.11.0 the reference app sends six headers with its requests to `/api/v1/devices/*` (recording uploads included) and to `/api/v1/app*` (the APK download included). Since 1.15.0 it sends them only to the server it is paired with: not with the pairing request, not to another host, and not after a redirect to another host. The server uses them only for the usage statistics the instance's administrator sees. Without them the statistics do not count the client as an installation: its activity, version and model do not show, its streaming sessions have no installation, and its APK download counts as `other`.

| Header | Example | Rule |
|---|---|---|
| `X-Rdest-App-Version` | `1.11.0` | 1–32 characters `[0-9A-Za-z.+-]` |
| `X-Rdest-App-Version-Code` | `41` | a decimal number 1…2147483647 |
| `X-Rdest-Install-Id` | `3f1c2a9e-8b7d-4e21-9c5a-0d6e4b2f7a13` | a UUID in 8-4-4-4-12 form, any case |
| `X-Rdest-Android-Sdk` | `30` | a decimal number 1…999 |
| `X-Rdest-Android-Release` | `11` | percent-encoded; 1–16 characters once decoded, no control characters |
| `X-Rdest-Device-Model` | `Cat S62 Pro` | percent-encoded; 1–64 characters once decoded, no control characters |

Rules:

- Send `X-Rdest-Android-Release` and `X-Rdest-Device-Model` as UTF-8 in which every byte outside 0x20–0x7E, and the `%` character itself, is written as `%XX` (a space stays a space). The server does not turn `+` into a space, so form encoding (`application/x-www-form-urlencoded`) corrupts the value. The raw header may have at most 192 (release) / 768 (model) bytes; the limits of 16 / 64 apply to the value after decoding and trimming whitespace from both ends, counted in Unicode characters. The server skips a value with a control character, a tab or a line end at either end included.
- The reference app builds the model from `Build.MANUFACTURER` and `Build.MODEL`, separated by a space, and sends `Build.MODEL` alone when it starts with the manufacturer's name. The server does not rebuild the model.
- Send them only to the server the app is paired with, and not with the pairing request.
- Do not send a header with an empty or invalid value.
- `X-Rdest-Install-Id` is a random UUID (version 4) of the installation: generate it at the first start, store it and send it in canonical form, in lowercase. Do not derive it from hardware identifiers (IMEI, `ANDROID_ID`, serial number) or from an account. The reference app excludes it from backups and from transfer to another device. Do the same.
- Do not send the `X-Rdest-Android-*` headers from another operating system.
- A server without this feature ignores the headers.

## End-to-end example without writing code

It needs `curl`, `jq` and `ffmpeg` (with `libx264`). Replace `panel.example.com` with your panel's address.

1. In the panel, create a stream of the type "Phone (RdestStream app)", choose "Generate PIN" and copy the payload below the QR code, e.g. `rdeststream://pair?server=https%3A%2F%2Fpanel.example.com&pin=483920`.

2. Pair:

   ```sh
   SERVER=https://panel.example.com
   PIN=483920

   curl -sS -X POST "$SERVER/api/v1/devices/pair" \
     -H 'Content-Type: application/json' \
     -d "{\"pin\":\"$PIN\",\"device_name\":\"curl · test\"}" \
     | tee pair.json | jq '{device_token, stream: (.stream | {name, path})}'

   TOKEN=$(jq -r .device_token pair.json)
   RTSP_URL=$(jq -r .stream.rtsp_url pair.json)
   ```

   The panel shows the device "curl · test" on the stream. `pair.json` holds secrets: delete it after the test.

3. Send a test picture over RTSP (TCP):

   ```sh
   ffmpeg -re -f lavfi -i testsrc=size=1280x720:rate=30 \
     -c:v libx264 -preset ultrafast -tune zerolatency -pix_fmt yuv420p -g 60 \
     -f rtsp -rtsp_transport tcp "$RTSP_URL"
   ```

   After a few seconds the panel shows the stream as "LIVE", and it can be watched. For audio in a format the panel plays, add `-f lavfi -i sine=frequency=440` (as the second input, before `-c:v`) and `-c:a libopus -ar 48000 -ac 2`.

4. In a second terminal, read the device's state:

   ```sh
   curl -sS "$SERVER/api/v1/devices/me/state" -H "Authorization: Bearer $TOKEN"
   # {"stop_requested_at":null}   (or an earlier time: that is the baseline)
   ```

5. In the panel, choose "Stop stream" and repeat the request:

   ```sh
   curl -sS "$SERVER/api/v1/devices/me/state" -H "Authorization: Bearer $TOKEN"
   # {"stop_requested_at":"2026-09-30T12:34:56.123456789Z"}
   ```

   The value has changed. A real app ends publishing at this point. Here, stop `ffmpeg` by hand (Ctrl+C) and report the stop reason:

   ```sh
   curl -sS -i -X POST "$SERVER/api/v1/devices/me/stopped" \
     -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
     -d '{"reason":"panel_stop","elapsed_ms":0}'
   # HTTP/2 204
   ```

   The panel shows "Stopped from the panel" on the stream.

6. Refresh the configuration, then unpair the device in the panel and check that the token no longer works:

   ```sh
   curl -sS "$SERVER/api/v1/devices/me/config" -H "Authorization: Bearer $TOKEN" | jq .stream.name
   # after "Unpair device":
   curl -sS -i "$SERVER/api/v1/devices/me/config" -H "Authorization: Bearer $TOKEN"
   # HTTP/2 401 ... {"error":"invalid_token","message":"missing or invalid device token"}
   ```

## Receiving a stream outside the panel

This section is about receiving video, not publishing it. An administrator or the team's lead switches on "Restream" for the stream (in the stream card's menu, three dots). The dialog shows ready-made addresses with one read key for the stream (in the examples, `KEY` and the path `s-7f3a2b`):

- **A web page (iframe).** Paste the code copied from the dialog into your page. The WebRTC player runs in the browser, without signing in and without the panel's header:

  ```html
  <iframe src="https://panel.example.com/embed/s-7f3a2b?key=KEY" width="640" height="360" style="border:0" allow="autoplay; fullscreen; picture-in-picture" allowfullscreen></iframe>
  ```

  The embed page exchanges the key for a 5-minute playback token through `POST /api/v1/public/restream/{path}/playback` (described in `docs/api.md`, section "Restream"); a player of your own passes the returned `username` (`embed`) and `password` to WHEP. The video starts muted. The response also carries the stream's `kind` (`device` or `external`).

  While the stream is offline, and also during playback (every ~3 s, about 20 requests per minute per open, visible page), the page polls `POST /api/v1/public/restream/{path}/status` (the same body `{"key"}`, the answer `{"kind","online","stop_reason","stop_reason_at"}`). This endpoint has its own limit of 600/min per address (IPv4, or an IPv6 /64 network; enough for about 30 embeds playing at once from one address), separate from the playback limit, and does not count towards the global limit of requests per address. To a request with a key under which it has read an answer for the stream, the server answers without reading the database while that read is less than 1 s old, so a disabled or changed key, a deleted stream and a changed stop reason show here up to 1 s later. `online` comes from the shared snapshot of MediaMTX's state, which can be up to 3 s old when the answer is read, so a change of it shows later still. Like `…/playback`, the endpoint tells a good key from a wrong one, so it is a second way to check a key; at 600 attempts per minute a random 24-character key (~143 bits) cannot be guessed.

  The root element of the embed page carries attributes for the host page's own styles or scripts: `data-state` (`connecting`, `live`, `offline`, `inactive`, `error`) and `data-reason`, set in the `offline` state to the code of the stop reason (`device_stop`, `panel_stop`, `system_stop`, `usb_grabber_lost`, `device_error`, `unpaired`, `no_signal`); without a known reason the attribute is absent.

- **VLC and other players.** Open the network URL `rtsps://restream:KEY@stream.example.com:8322/s-7f3a2b` (encrypted, if the instance offers RTSPS) or `rtsp://restream:KEY@stream.example.com:8554/s-7f3a2b` (unencrypted; not available on an instance that requires encryption). The dialog also lists SRT and RTMP read addresses, if the instance offers them.

- **A WebRTC player of your own (WHEP).** Send an SDP offer (`POST`, `Content-Type: application/sdp`) to `https://rtc.example.com/s-7f3a2b/whep` with an HTTP Basic header: user `restream`, password the key. The server answers `201` with the SDP answer; `404` means the stream is offline at the moment.

Caveats:

- The key gives access only to the live video of this one stream. It opens no recordings and does not allow publishing.
- Whoever knows the key or the link can watch the stream. Treat them like a password.
- Disabling the key, or "Generate new key", invalidates the existing links and addresses at once, also for an embed page that is already open (its token is signed with a secret derived from the current key), and ends playback with the old key (RTSP/RTSPS, WebRTC and, where they are enabled, RTMP and SRT; the media server does not offer HLS): playback going on at the change, right after it (while the media server's API fails, the server retries every 0.5 s for at most 30 s), and playback authenticated with the old key just before the change that joins the stream within 15 s after it (30 s while the media server's API fails), within 3 s of joining. The server does not end a later join.

## Security

- **HTTPS only.** Call the pairing and the `/devices/me/*` endpoints over `https://` only. Reject QR codes whose `server` is not `https://`. If the user may type the address and gives a bare host without a scheme, prepend `https://`, as the reference app does. Its release builds refuse `http://` for every request, WHIP included.
- **Certificates name the host.** The reference app accepts a certificate, for HTTPS (the panel and API address, the WHIP and WHEP host, the identity provider's issuer) and for RTSPS, only if its subject alternative names hold the host of the address: a dNSName for a host name (a wildcard only as the whole left-most label), an iPAddress for an IP address. It does not read the common name.
- **One host.** The reference app sends the API calls, recording uploads and the update download (`/api/v1/app/download`) to the host of the paired address. It follows a redirect to another host only when that host's certificate also names the paired host, so a server serves these from that host: a redirect of the APK to a CDN breaks the in-app update.
- **The token is a secret.** `device_token` gives access to the stream's configuration, the publishing password included. Keep it in the system's secure storage (Android Keystore / EncryptedSharedPreferences, the iOS Keychain) and exclude it from cloud backups.
- **The publishing password is a secret.** It is in `publish_password` and embedded in `rtsp_url`, `rtsps_url`, `rtmp_url` and `srt_url`. Whoever knows any of these fields can publish to the stream.
- **Do not log secrets.** Do not write tokens, passwords or full ingest URLs to logs, crash reports, analytics or diagnostic dumps. In logs, mask the `user:pass@` part and the `user`, `pass` and `streamid` parameters.
- **A stream has one device.** Do not copy the token between devices or installations: every device pairs on its own. A second pairing of the same stream invalidates the first.
- **After `401 invalid_token`, delete the data.** Delete the token and the publishing credentials and return to the pairing screen (see [Handling 401](#handling-401-invalid_token)). Do not keep retrying requests with a revoked token.
- Prefer the encrypted publishing protocols (WHIP, RTSPS). `rtsp_url` and `rtmp_url` send credentials and video in cleartext.

## Compatibility and versioning

Rules of contract v1:

- The server changes contract v1 **only by adding**. It does not remove fields, error codes or parameters and does not change their meaning. An incompatible change would mean a new version (`/api/v2`) and a new version of this document.
- A client **must ignore unknown JSON fields** in responses and **unknown parameters** in the QR code.
- New fields with ingest addresses (new protocols) may appear in the `stream` object. A client that does not know them skips them.
- **An empty string means "this instance does not offer it"** (e.g. `rtsps_url` with RTSPS switched off). Do not try to build the address yourself then.
- `rtmp_url` and `srt_url` are empty strings when the instance does not offer RTMP or SRT (both are off by default). The exception is `rtsp_url`: it stays filled also on an instance that requires encrypted ingest (`rtspEncryption: strict`) and does not serve that address. Publish to `rtsps_url` there.
- The error codes of this document are stable: `invalid_json`, `invalid_pin_format`, `pin_not_found`, `pin_expired`, `rate_limited`, `invalid_token`, `invalid_request`, `invalid_reason`, `invalid_elapsed`, `internal_error`, and, for recording uploads, also `invalid_client_id`, `invalid_filename`, `invalid_size`, `invalid_start`, `invalid_duration`, `invalid_offset`, `invalid_sha256`, `upload_not_found`, `upload_complete`, `offset_mismatch`, `file_too_large`, `chunk_too_large`, `checksum_mismatch`, `invalid_media`, `insufficient_storage`. The `message` field is for diagnostics only and may change.
- The intervals (10 s between state polls, at least 5 s between refreshes) are recommendations. The limits (the PIN's lifetime, the rate limits) can be changed by the instance's administrator or by a future server version. A client handles `429` whatever the numbers.

For integration problems, or behaviour that differs from this document, contact the instance's administrator.

## References

- `docs/api.md` in the server repository: the full API contract, in particular the section "Device endpoints (used by the Android app)".
- The reference app (the RdestStream Android app's repository):
  - `app/src/main/java/info/dvkr/screenstream/pairing/PairingScreen.kt`: `parsePairingQr`, the QR code parser,
  - `app/src/main/java/info/dvkr/screenstream/pairing/PairingApi.kt`: the client of the pairing and of `/devices/me/*`, error mapping, timeouts,
  - `app/src/main/java/info/dvkr/screenstream/pairing/PairingViewModel.kt`: configuration refresh, handling of `401`, storing the publishing settings,
  - `app/src/main/java/info/dvkr/screenstream/remote/RemoteStopController.kt`: state polling while publishing,
  - `app/src/main/java/info/dvkr/screenstream/remote/ServerRecordingController.kt`: reading and changing `record_enabled`,
  - `app/src/main/java/info/dvkr/screenstream/upload/UploadApi.kt`, `UploadApiError.kt`, `UploadTransfer.kt`: the recording upload client, error mapping, resuming from `received_bytes`,
  - `common/src/main/java/info/dvkr/screenstream/common/remote/RemoteStopMarkerTracker.kt`: comparing the remote stop marker,
  - `common/src/main/java/info/dvkr/screenstream/common/remote/PairingRefreshPolicy.kt`: the minimum interval between refreshes,
  - `webrtc/src/main/java/info/dvkr/screenstream/webrtc/internal/WhipClient.kt`: the WHIP client.
