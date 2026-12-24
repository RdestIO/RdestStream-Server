# External Zitadel: manual setup

With the bundled Zitadel ([docs/self-hosting.md](self-hosting.md)),
`bootstrap` creates everything below on every `docker compose up`; this guide
is for an existing Zitadel instance (`COMPOSE_PROFILES` without `zitadel`,
see [External Zitadel](self-hosting.md#external-zitadel)). It also explains
the permissions behind the panel's account features, which apply to both.

The server validates Zitadel-issued JWT access tokens (keys from
`https://auth.example.com/oauth/v2/keys`) and refuses ID tokens; **Auth Token
Type** `JWT` is required for every application. The panel logs in with OIDC
Authorization Code + PKCE.

## 1. Project and role

1. Zitadel Console → **Projects** → **Create New Project**, name: `RdestStream`.
2. In the project → **Roles** → **New**: key `admin`, display name `Administrator`.
3. In the project → **General**, enable **Assert Roles on Authentication**
   (roles land in tokens).

## 2. Application (panel)

1. In the project → **Applications** → **New**.
2. Name: `RdestStream Web`, type: **Web**, authentication method: **PKCE** (no
   client secret).
3. Redirect URI: `https://stream.example.com/auth/callback` (your
   `PANEL_DOMAIN`). For the development stack add
   `http://localhost:8080/auth/callback` and enable **Development Mode** on
   the application (plain `http://`).
4. Post-logout redirect URI: `https://stream.example.com/` (development:
   `http://localhost:8080/`).
5. After creation, open the application:
   - **Settings**: grant types **Authorization Code** and **Refresh Token**
     (section 7);
   - **Token Settings**: **Auth Token Type** `JWT` (opaque tokens cannot be
     verified with the keys), and enable **Add user roles to the access token**.

In the console (Default settings, Login behaviour and security), set
**Default Redirect URI** to `https://stream.example.com/`, and in an
organization with login settings of its own there as well. The login UI
sends a user there when it holds no sign-in request for the browser, as
after a password-reset link opened in another browser than the one that
asked for it or after an hour (Zitadel v4.23.2,
[E-mail](self-hosting.md#e-mail)); without one, the user stays on the
login UI's signed-in page. `bootstrap` sets it with the bundled Zitadel.

Login in the Android app (Native application `RdestStream Android`,
`ZITADEL_APP_CLIENT_ID`): [docs/zitadel-app-login.md](zitadel-app-login.md).

## 3. Grant the admin role

Project → **Authorizations** → **New** → pick your user → assign role `admin`.
Users without the role can still log in and watch the streams of their teams;
only `admin` can create and delete streams, generate PINs and revoke devices.

## 4. Wire it into the server

In `.env`:

```ini
ZITADEL_ISSUER=https://auth.example.com
ZITADEL_CLIENT_ID=<the application's Client ID>
ZITADEL_PROJECT_ID=<the project's Resource ID>
```

Then `docker compose up -d`. The server refuses to start when
`ZITADEL_ISSUER` is set without `ZITADEL_CLIENT_ID` or `ZITADEL_PROJECT_ID`
(except with `DEV_MODE=true`, which only `compose.dev.yaml` sets).
The panel reads the issuer and the client ID from `GET /api/v1/config`.

The server reads roles only from the claim
`urn:zitadel:iam:org:project:<ZITADEL_PROJECT_ID>:roles`; a role granted in
another project of the same instance never applies. A token's `client_id`
claim, when present, must be `ZITADEL_CLIENT_ID` or `ZITADEL_APP_CLIENT_ID`.
A wrong `ZITADEL_PROJECT_ID` removes admin rights from everyone, without an
error.

The static `ADMIN_TOKEN` keeps working as a break-glass credential for curl;
leave it empty to enforce Zitadel-only access. Its synthetic identity
`static-admin` is never on the account-blocking denylist (section 6), so
`ADMIN_TOKEN` keeps working even if someone deactivated the account of every
administrator through the panel.

**Before you empty `ADMIN_TOKEN`**, confirm that the `is_admin` mirror runs
(section 5). Without it the last-admin guard ([docs/api.md](api.md),
"Guards: `cannot_target_self` / `last_admin`") is inactive: every mirrored
`is_admin` reads `false`, so deactivate, delete and admin revoke can strip
every administrator without the guard firing, and `ADMIN_TOKEN` becomes the
only way back in.

## 5. Service user for user sync

The panel's user list and team member picker come from the server's local
copy of Zitadel's users, which a service user keeps in sync through the
Zitadel **User Service v2** (`POST https://auth.example.com/v2/users`) and
the Management API (`POST /management/v1/users/grants/_search`, the project's
`admin` grants for the `is_admin` mirror). One-time setup:

1. Zitadel Console → **Users** → tab **Service Users** → **New**.
   - User Name: `rdeststream-sync`, Name: `RdestStream user sync`.
   - Access Token Type can stay `Bearer`.
2. Open the service user → **Personal Access Tokens** → **New**. Set an
   **expiration date** (for example one year ahead, with a reminder to rotate
   it) and copy the token; it is shown only once.
3. Organization → **Members** → **Add member** → pick `rdeststream-sync` and
   assign the organization role **Org User Manager** (`ORG_USER_MANAGER`).
   This one role covers reading users and grants and every account operation
   of section 6; the service user needs no project role. Without an
   organization membership the API answers `403` and the server logs
   "PAT invalid, expired, or the service user lacks a role that can read users".
4. Put the PAT into `.env`:

   ```ini
   ZITADEL_PAT=<token from step 2>
   ```

   and run `docker compose up -d` again.

While `ZITADEL_PAT` is empty the server runs degraded: the local user copy
stays empty or stale, `POST /api/v1/admin/users/sync` answers
`503 zitadel_pat_missing`, and team members are shown by their raw `sub`.
`GET /api/v1/admin/users` still answers `200` (it only reads the local copy,
see [docs/api.md](api.md)); teams, streams and playback keep working.

If the grants search is denied, each sync pass logs
`zitadel admin grants unavailable; is_admin mirror not updated` and skips
`is_admin` for that pass; names, e-mail addresses, states and teams keep
syncing.

## 6. Account operations

Creating accounts (`POST /api/v1/admin/users`), deactivating, reactivating
and deleting them, and granting or revoking the `admin` role
(`POST`/`DELETE /api/v1/admin/users/{sub}/admin`) use the same service user
and need:

1. **Org User Manager** on the service user (section 5, step 3). Without it
   Zitadel answers `401`/`403`, which the server maps to
   `503 zitadel_write_unavailable`.
2. **`ZITADEL_PROJECT_ID`** (section 4), for granting and revoking `admin`.
3. **E-mail** for the invitations Zitadel mails (`"mode": "invite"`, team
   invitations by a lead): an SMTP provider configured in Zitadel
   (Console → instance **Settings** → **SMTP Provider**), and
   `EMAIL_ENABLED=true` in the RdestStream server's `.env`, which offers
   these features only then ([E-mail](self-hosting.md#e-mail)). The server
   cannot see this instance's SMTP settings; left empty, `EMAIL_ENABLED`
   follows `SMTP_HOST`. Without it they answer `503 email_unavailable`. If
   Zitadel fails to send an invitation, the account is still created: the
   answer is `201` with `invite_sent: false`, and the server logs
   `invite e-mail not sent`. Organization invite links need no e-mail from
   the server (section 8).

Without these permissions the panel keeps working: login, watching, teams
and reading the user list (section 5) do not depend on them. Only the account
operations answer `503 zitadel_write_unavailable` ([docs/api.md](api.md),
"Account lifecycle & roles (Phase 3)"), with a message pointing here.
`502 zitadel_unavailable` means something else: Zitadel was unreachable or
answered with an unexpected error.

## 7. Refresh tokens (silent renew) and token lifetime

- **Silent renew**: for the panel to refresh its session in the background,
  the application needs the **Refresh Token** grant type, and the OIDC
  request includes the `offline_access` scope. Without both, the user is sent
  back to the login screen when the access token expires.
- **Access Token Lifetime**: Zitadel's default is 12 hours. The server
  reads its users cache on every request, so a deactivation, deletion or
  `admin` revoke made in the panel applies at once. A deactivation or
  `admin` revoke made in Zitadel's console applies at the next directory
  sync (within 10 minutes plus one pass, section 5; at once with a manual
  sync). A deletion there applies at the second complete listing without
  the account, taken at least 10 minutes after the first: 10 to 20 minutes
  after the deletion (or after the account's row turns 10 minutes old, if
  later), plus up to two passes of at most 30 s each and this instance's
  delay in dropping the account from its listing, while every pass
  succeeds; the lower end can be up to 30 s less. A manual sync shortens it
  only when the first pass that missed the account was not one of the
  sync's own 10-minute passes, and a restart of the server can postpone it
  to 10 minutes plus two passes after the restarted server's first pass
  ([security.md](security.md), "Revocation before a token expires", has
  the rule, clock steps and host suspends included). A leaked token of an
  active account stays usable until it
  expires, so a lifetime of **10–15 minutes** is recommended (Console →
  instance/org → **Settings** → **Tokens**, **Access Token Lifetime**).
  With silent renew the panel refreshes well before expiry.
  Keep it below 30 days: a purged account's tokens are refused for 30
  days after the purge.

## 8. Organization invitations (registration from a link)

`POST /api/v1/public/invites/{token}/register` creates the account with the
same service user as `POST /admin/users`; no further role is needed. The
account gets the **password the user chose** (`changeRequired: false`) and an
**unverified e-mail address** with an explicit `sendCode`, so Zitadel sends a
verification code at once.

First login: the password from the form, the code from the e-mail if the
login asks for it, then the panel, whose navigation shows "My team" (the
`lead` role comes from `GET /me`). The bundled stack asks for the code only
when `SMTP_HOST` is set: its login UI then runs with
`EMAIL_VERIFICATION=true`, and without the code the user does not get in.
Without `SMTP_HOST` the login does not ask for the code, and the address
stays unverified. With an external Zitadel it depends on that instance's login;
Zitadel's login UI v2 (`zitadel-login`) asks only when it runs with
`EMAIL_VERIFICATION=true`.

The server sends no e-mail for this flow, so invite links work whatever
`EMAIL_ENABLED` says. The panel's success page cannot tell whether the
login will ask for the code: it says to sign in with the address and
password, and that a code the login asks for comes by e-mail. Should the
login ask for the code while Zitadel
sends none (SMTP provider missing or failing), the account and the team are
still created, but the user cannot complete the first login; an
administrator can verify the e-mail address in the Zitadel console (Users →
the user → E-mail → "Verified").

**Stuck registration.** If Zitadel created the account but the registration
request failed (the server logs `orphan zitadel account` with the account's
`sub`, or the invitee gets "An account with this address already exists." on every
attempt while the invitation is still pending), an administrator deletes
that user in the Zitadel console (or on the panel's users page, if the user
appeared there after a sync), and the same, still pending invitation works
again. A used invitation cannot be reused; issue a new one.

## 9. After a Zitadel upgrade

The server tells access tokens from ID tokens by claim names
([docs/security.md](security.md)), measured on Zitadel's tokens of
2026-12-09. After every Zitadel upgrade, and after adding or changing an
Action, log in to the panel once and stay logged in past one silent renew
(one access token lifetime, section 7), and log in with the app client as in
section 5 of [docs/zitadel-app-login.md](zitadel-app-login.md), where 5.8 and
5.9 check that `GET /api/v1/me` answers `200` with the access token and with
a refreshed one. A `401` logged as `jwt rejected` with
`token is not an access token: <claim> present` or `<claim> missing` means
the access tokens changed shape: every login is refused until the rule in
`internal/auth/tokenkind.go` is updated. The **Token Exchange** grant type
stays off on every application of the project: exchanging an ID token gives a
JWT access token that can pass this rule.

## 10. Lockout policy

With the bundled Zitadel, `bootstrap` sets the lockout policy
([Operations](self-hosting.md#operations), "Locked accounts"). An external
Zitadel keeps its own: Zitadel's default locks no account out, however many
wrong passwords are tried. Set one for the instance in the console or
through the admin API:

```sh
curl -fsS -X PUT https://auth.example.com/admin/v1/policies/password/lockout \
  -H "Authorization: Bearer $IAM_OWNER_PAT" -H 'Content-Type: application/json' \
  -d '{"maxPasswordAttempts":10,"maxOtpAttempts":5}'
```

An organization's own lockout policy overrides the instance's for its users.
A locked user stays locked until an administrator unlocks it: in the panel's
user list ("Unlock sign-in", which needs the sync PAT's Org User Manager
role, like deactivating) or through `POST /v2/users/{id}/unlock`; a password
reset does not unlock it.

Second factors: with the bundled Zitadel, `ZITADEL_FORCE_MFA=true` makes
`bootstrap` require one of every user ([Operations](self-hosting.md#operations),
"Second factors"). An external Zitadel requires one when its login policy
has `forceMfa` set: in the console (Default settings, Login behaviour and
security) or with `PUT /admin/v1/policies/login`. Zitadel sets a field left
out of that body to `false`; the body `bootstrap` sends, tested with
v4.23.2, is the `policy` object of `GET /admin/v1/policies/login` without
`details`, `isDefault`, `secondFactors`, `multiFactors` and `idps`, with
`forceMfa` and `defaultRedirectUri` set. Second factors are added with
`POST /admin/v1/policies/login/second_factors`. A user who lost its second
factor gets back in once an administrator removes it (console, or
`DELETE /v2/users/{id}/totp`, `/u2f/{id}`, `/otp_sms`, `/otp_email`,
`/passkeys/{id}`); with the bundled Zitadel,
`BOOTSTRAP_RESET_ADMIN_MFA=true` does that for the first administrator
([Operations](self-hosting.md#operations), "Second factors").
