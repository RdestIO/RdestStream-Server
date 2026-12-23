# External Zitadel: manual setup of the Android app login

Sections 1–4 set up the application by hand on an existing Zitadel, after
[docs/zitadel.md](zitadel.md). With the bundled Zitadel
([docs/self-hosting.md](self-hosting.md)), `bootstrap` creates it, and only
the check in section 5 applies, which [docs/zitadel.md](zitadel.md),
section 9, runs after every Zitadel upgrade.

Console labels as of Zitadel v4.21.0; older console names in parentheses.

## 1. Requirements

- Project `RdestStream` (the same as the application `RdestStream Web`), a new
  application of type **Native**, name `RdestStream Android`.
- **Authentication Method**: **PKCE** (no secret).
- **Redirect URIs**: exactly `pl.rdest.screenstream.dev:/auth/callback/<host>`
  and `pl.rdest.screenstream:/auth/callback/<host>` for `PANEL_DOMAIN`, plus
  one such pair for each other name of this server that users type (see
  below). `<host>` is the host in lower case, without the port and without
  a trailing dot: `stream.example.com` for `Stream.Example.com:8443`; an
  internationalized name as its A-label (`xn--…`), never in Unicode; an
  IPv4 address as four decimal numbers without leading zeros. The app
  computes the same string from the address it logs in to and takes a code
  only there, so the Zitadel of another deployment, which does not hold
  this server's key, cannot complete a login started for this server
  (OAuth mix-up).
- No other redirect URI: remove `pl.rdest.screenstream:/auth` and
  `pl.rdest.screenstream.dev:/auth`, which app releases before 1.15.0 used.
  App releases from 1.15.0 log in only to a server whose Zitadel holds the
  keyed URIs; earlier releases cannot log in once the bare `:/auth` is gone.
- **Post Logout URIs**: `pl.rdest.screenstream.dev:/auth/logout`, `pl.rdest.screenstream:/auth/logout`.
- The addresses literally, with a single slash after the colon (`:/`, not `://`).
  The `pl.rdest.screenstream.dev` pair serves debug builds of the app; an
  instance used only with release builds can leave it out
  ([security.md](security.md), the Android app's application).
- Logging in through a name without its pair fails at Zitadel. With an
  external Zitadel, add the pair of each other name of this server that
  users type; on the bundled Zitadel, `bootstrap` removes such additions at
  its next run. Never add the key of another server: one native client
  serves one server. `PANEL_DOMAIN` given as an IPv6 address has no key:
  the app has no login there, and `bootstrap` gives the application the
  single redirect URI `pl.rdest.screenstream:/auth/unused`, on which the
  app accepts no login.
- **Development Mode** off, and no wildcard redirect URIs: development mode
  makes Zitadel accept redirect URI patterns.
- **Auth Token Type**: **JWT**.
- **Add user roles to the access token** checked; in the project,
  **Return user roles during authentication** (**Assert Roles on Authentication**) checked.
- **Grant Types**: **Authorization Code** and **Refresh Token**.

## 2. Console steps

Console: `https://auth.example.com/ui/console`.

1. **Projects** → `RdestStream` → **General**. On the **Settings** card,
   **Return user roles during authentication** (**Assert Roles on Authentication**)
   must be checked (the panel relies on it); if it is not, check it and **Save**.
2. In the same view, in the **Applications** section: **New**.
3. Step **Name and Type**: **Name** `RdestStream Android`, type **Native** → **Continue**.
4. Step **Authentication Method**: **PKCE** → **Continue**.
5. Step **Redirect URIs**:
   - **Development Mode** off;
   - in **Redirect URIs** enter `pl.rdest.screenstream.dev:/auth/callback/<host>`, confirm with `+`, then `pl.rdest.screenstream:/auth/callback/<host>`, `+` (section 1);
   - in **Post Logout URIs** likewise `pl.rdest.screenstream.dev:/auth/logout` and `pl.rdest.screenstream:/auth/logout`;
   - **Continue**.
6. Step **Overview**: **Application Type** `Native`, **Grant Types**
   `Authorization Code`, **Authentication Method** `None`, **Development Mode**
   `Disabled`, both addresses in each list → **Create**.
7. Dialog **Client Details** (**Client Secret**): copy the value after
   `ClientId:` (section 3) → **Close**. The console opens the application's page.
8. **Settings** (**Configuration**), card **OIDC Settings** (**OIDC Configuration**):
   check **Refresh Token** → **Save**. **Grant Types** then shows
   `Authorization Code, Refresh Token`.
9. **Token Settings**, card **AuthToken Options**:
   - **Auth Token Type**: **JWT**;
   - check **Add user roles to the access token**;
   - **Save**.
10. The application's page shows no **OIDC Compliance** block.

An application created for app releases before 1.15.0: on its page, under
**Redirect Settings**, add the two keyed URIs, remove
`pl.rdest.screenstream.dev:/auth` and `pl.rdest.screenstream:/auth`, and
**Save**.

## 3. Client ID

The value from the dialog after creation; later on the application's page in
the top row as **Client Id** (not **Application ID** / **ID**), or under
**Settings** (**Configuration**) in the **Client ID** field.

Put it into `.env` next to the other `ZITADEL_*` values:

```ini
ZITADEL_APP_CLIENT_ID=<Client Id>
```

Production stack, then check the public configuration:

```sh
docker compose up -d
curl -s https://stream.example.com/api/v1/config | jq -r '.app_client_id | length > 0'
```

Development stack (`compose.dev.yaml` reads the `ZITADEL_*` values from `.env`):

```sh
docker compose -f compose.dev.yaml up -d
curl -s localhost:8080/api/v1/config | jq -r '.app_client_id | length > 0'
```

Expected: `true`. `app_client_id` stays empty while `ZITADEL_ISSUER` is empty.

## 4. Symptoms of a wrong setup

| Symptom | Setting |
|---|---|
| After opening the login address, the browser shows JSON with `error` = `invalid_request` and `error_description` = `The requested redirect_uri is missing in the client configuration. …`; in the app the browser stays on that page | the address differs from the **Redirect URIs** entry (typo, `://` instead of `:/`, a key other than `PANEL_DOMAIN`'s host, the bare `:/auth` of an app before 1.15.0), the app was given another name of the server, or `ZITADEL_APP_CLIENT_ID` names another application |
| As above, with `error_description` = `This client's redirect_uri is using a custom schema and is not allowed. …` | the application's type is not **Native**; delete it and create it again |
| `401` after login, server log `jwt rejected` with `token invalid` | **Auth Token Type** = **Bearer Token** |
| `401`, server log `jwt rejected` with `token is not an access token: <claim> present` or `<claim> missing` | the app sends an ID token instead of an access token, or Zitadel issues access tokens of another shape (after an upgrade, or through an Action that adds an ID-token claim); the check after an upgrade: [docs/zitadel.md](zitadel.md), section 9 |
| `401`, server log `jwt rejected` with `does not include an accepted client or project id` | the application was created outside the project `ZITADEL_PROJECT_ID` names, or `ZITADEL_CLIENT_ID` is wrong and the token was issued for another client than the current `ZITADEL_APP_CLIENT_ID` |
| `401`, server log `jwt rejected` with `token client_id is not an accepted client` | the token's `client_id` is neither `ZITADEL_CLIENT_ID` nor `ZITADEL_APP_CLIENT_ID` |
| An administrator sees only their teams' streams in the app (all of them in the panel) | no roles in the access token: **Add user roles to the access token** or **Return user roles during authentication** (**Assert Roles on Authentication**) unchecked |
| Logged out when the access token expires | **Refresh Token** missing from **Grant Types** |
| `app_client_id` empty | `ZITADEL_APP_CLIENT_ID` missing from `.env`, the server not recreated (`docker compose up -d`), or `ZITADEL_ISSUER` empty |

## 5. Check without the app

A server whose `GET /api/v1/config` returns a non-empty `app_client_id`
(section 3, or the bundled `bootstrap`); `curl`, `jq`, `python3`, Chrome. A separate terminal window (zsh or bash). Paste the blocks
one at a time.

### 5.1 Working directory and endpoints

`SERVER` is the panel's origin, `HOST` its key (section 1), `PROJECT_ID`
the value of `ZITADEL_PROJECT_ID` (with the bundled Zitadel, the
**Resource ID** of the project `RdestStream` in the console):

```sh
umask 077
d=$(mktemp -d) && cd "$d"
SERVER=https://stream.example.com
HOST=stream.example.com
REDIRECT=pl.rdest.screenstream.dev:/auth/callback/$HOST
PROJECT_ID=<ZITADEL_PROJECT_ID>
CLIENT_ID=$(curl -s "$SERVER/api/v1/config" | jq -r .app_client_id)
curl -s https://auth.example.com/.well-known/openid-configuration > oidc.json
AUTH_EP=$(jq -r .authorization_endpoint oidc.json)
TOKEN_EP=$(jq -r .token_endpoint oidc.json)
END_EP=$(jq -r .end_session_endpoint oidc.json)
REVOKE_EP=$(jq -r .revocation_endpoint oidc.json)
```

### 5.2 PKCE pair (S256), `state` and the login address generator

```sh
python3 - <<'EOF'
import base64, hashlib, secrets
v = secrets.token_urlsafe(48)
open('cv', 'w').write(v)
open('cc', 'w').write(base64.urlsafe_b64encode(hashlib.sha256(v.encode()).digest()).decode().rstrip('='))
open('state', 'w').write(secrets.token_urlsafe(16))
EOF
cat > authurl.py <<'EOF'
import sys, urllib.parse
endpoint, client_id, redirect_uri = sys.argv[1:4]
query = {
    'client_id': client_id,
    'redirect_uri': redirect_uri,
    'response_type': 'code',
    'scope': 'openid profile email offline_access',
    'code_challenge': open('cc').read(),
    'code_challenge_method': 'S256',
    'state': open('state').read(),
}
print(endpoint + '?' + urllib.parse.urlencode(query, quote_via=urllib.parse.quote))
EOF
```

### 5.3 Redirect addresses without logging in

```sh
for r in "$REDIRECT" "pl.rdest.screenstream:/auth/callback/$HOST" pl.rdest.screenstream:/auth \
  pl.rdest.screenstream:/auth/callback/other.example.com "pl.rdest.screenstream:/auth/callback/$HOST.other.example.com"; do
  printf '%s ' "$r"
  curl -s -o /dev/null -w '%{http_code} %{redirect_url}\n' "$(python3 authurl.py "$AUTH_EP" "$CLIENT_ID" "$r")" | cut -d'?' -f1
done
```

Expected: the first two `302 https://auth.example.com/ui/…` (the login UI),
the other three `400` without an address. Zitadel v4.22.1 compares a
custom-scheme redirect URI as an exact string.

### 5.4 Login in Chrome

```sh
python3 authurl.py "$AUTH_EP" "$CLIENT_ID" "$REDIRECT"
```

In a Chrome incognito window (`end_session` in 5.10 ends the browser's
Zitadel session, the console's included) open DevTools (**Console**;
**Network** with **Preserve log**), then the printed address. Log in with an
account whose role in the panel you know. The code is in the console message
`Failed to launch 'pl.rdest.screenstream.dev:/auth/callback/stream.example.com?code=…&state=…'` or in the
`Location` header of the last redirect in **Network**. Copy the whole address
`pl.rdest.screenstream.dev:/auth/callback/stream.example.com?code=…&state=…`.

### 5.5 Pasting the address (no echo) and checking `state`

```sh
printf 'Redirect address: '; read -rs cb; printf '%s' "$cb" > cb; unset cb
```

Paste the address, Enter. Then:

```sh
python3 - <<'EOF'
import urllib.parse
q = urllib.parse.parse_qs(urllib.parse.urlsplit(open('cb').read().strip()).query)
print('state matches:', q.get('state', [''])[0] == open('state').read())
open('code', 'w').write(q.get('code', [''])[0])
EOF
```

Expected: `state matches: True`.

### 5.6 Code exchange

```sh
curl -s -o tok.json -w '%{http_code}\n' "$TOKEN_EP" \
  -d grant_type=authorization_code \
  --data-urlencode "client_id=$CLIENT_ID" \
  --data-urlencode "redirect_uri=$REDIRECT" \
  --data-urlencode code@code \
  --data-urlencode code_verifier@cv
```

Expected: `200`.

### 5.7 Token contents

The server reads roles only from the claim keyed by the project ID:

```sh
cat > claims.py <<'EOF'
import base64, json, sys
client_id, project_id = sys.argv[1:3]
t = json.load(open(sys.argv[3]))
at = t.get('access_token', '')
parts = at.split('.')
print('access_token segments:', len(parts))
if len(parts) == 3:
    p = json.loads(base64.urlsafe_b64decode(parts[1] + '=' * (-len(parts[1]) % 4)))
    aud = p.get('aud', [])
    aud = aud if isinstance(aud, list) else [aud]
    print('iss:', p.get('iss'))
    print('aud contains Client ID:', client_id in aud)
    print('client_id matches:', p.get('client_id') == client_id)
    print('exp - iat:', p.get('exp', 0) - p.get('iat', 0))
    print('roles:', sorted(p.get('urn:zitadel:iam:org:project:' + project_id + ':roles', {})))
print('refresh_token:', bool(t.get('refresh_token')), '| id_token:', bool(t.get('id_token')))
open('at', 'w').write(at)
if t.get('refresh_token'):
    open('rt', 'w').write(t['refresh_token'])
if t.get('id_token'):
    open('idt', 'w').write(t['id_token'])
open('auth.hdr', 'w').write('Authorization: Bearer ' + at + '\n')
EOF
python3 claims.py "$CLIENT_ID" "$PROJECT_ID" tok.json
```

| Line | Expected |
|---|---|
| `access_token segments` | `3` |
| `iss` | `https://auth.example.com` |
| `aud contains Client ID` | `True` |
| `client_id matches` | `True` |
| `exp - iat` | note it |
| `roles` | contains `'admin'` for an administrator account |
| `refresh_token`, `id_token` | `True`, `True` |

### 5.8 Server with this token

```sh
curl -s -o me.json -w '%{http_code}\n' -H @auth.hdr "$SERVER/api/v1/me"
jq .is_admin me.json
```

Expected: `200`; `is_admin` as the panel shows it for this account.

### 5.9 Refresh

```sh
cp rt rt.old
curl -s -o tok2.json -w '%{http_code}\n' "$TOKEN_EP" \
  -d grant_type=refresh_token \
  --data-urlencode "client_id=$CLIENT_ID" \
  --data-urlencode refresh_token@rt
python3 claims.py "$CLIENT_ID" "$PROJECT_ID" tok2.json
cmp -s rt rt.old && echo 'refresh_token: unchanged' || echo 'refresh_token: new'
curl -s -o /dev/null -w '%{http_code}\n' -H @auth.hdr "$SERVER/api/v1/me"
```

Expected: `200`, the lines as in 5.7, the `refresh_token: …` line noted, `200`.

### 5.10 Logout (`end_session`)

```sh
curl -s -o /dev/null -D end.hdr -w '%{http_code}\n' -G "$END_EP" \
  --data-urlencode id_token_hint@idt \
  --data-urlencode post_logout_redirect_uri=pl.rdest.screenstream.dev:/auth/logout
grep -i '^location:' end.hdr
```

Expected: `302` and `location: pl.rdest.screenstream.dev:/auth/logout`.
`curl`'s `%{redirect_url}` would show this address wrongly as
`pl.rdest.screenstream.dev://auth/logout`.

### 5.11 Revoking the refresh token and trying to refresh

```sh
curl -s -o /dev/null -w '%{http_code}\n' "$REVOKE_EP" \
  --data-urlencode "client_id=$CLIENT_ID" \
  --data-urlencode token@rt \
  -d token_type_hint=refresh_token
curl -s -o tok3.json -w '%{http_code}\n' "$TOKEN_EP" \
  -d grant_type=refresh_token \
  --data-urlencode "client_id=$CLIENT_ID" \
  --data-urlencode refresh_token@rt
jq -r .error tok3.json
```

Expected: `200`, then `400` and an error code to note.

### 5.12 Cleanup

```sh
cd && rm -rf "$d"
```
