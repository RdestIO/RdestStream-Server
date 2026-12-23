// OIDC code flow for a user with a known password, without a browser: with
// the login client's PAT it makes the session API calls Zitadel's login app
// makes (session from login name and password, then finalize the auth
// request). The login UI is skipped, and with it any forced password change.
//
//   E2E_ISSUER, E2E_CLIENT_ID, E2E_REDIRECT_URI, E2E_LOGIN_NAME,
//   E2E_PASSWORD, E2E_LOGIN_CLIENT_PAT
//
// Output: see oidc.mjs.
import { addSecret, call, codeFrom, emit, env, exchangeCode, expectStatus, fail, newAuthRequest } from './oidc.mjs';

const issuer = env('E2E_ISSUER');
const clientId = env('E2E_CLIENT_ID');
const redirectUri = env('E2E_REDIRECT_URI');
const loginName = env('E2E_LOGIN_NAME');
const password = env('E2E_PASSWORD', { secret: true });
const pat = env('E2E_LOGIN_CLIENT_PAT', { secret: true });

const req = newAuthRequest({ issuer, clientId, redirectUri });

const auth = await call('authorize', req.url);
await expectStatus('authorize', auth, 302, 303);
const loginUrl = new URL(auth.headers.get('location'), issuer);
const authRequest = loginUrl.searchParams.get('authRequest');
if (!authRequest) fail(`authorize: redirect to ${loginUrl.origin}${loginUrl.pathname} has no authRequest`);

const withPAT = { Authorization: `Bearer ${pat}`, 'Content-Type': 'application/json' };

const sess = await call('create session', new URL('/v2/sessions', issuer), {
  method: 'POST',
  headers: withPAT,
  body: JSON.stringify({ checks: { user: { loginName }, password: { password } } }),
});
await expectStatus('create session', sess, 200, 201);
const { sessionId, sessionToken } = await sess.json();
if (!sessionId || !sessionToken) fail('create session: answer lacks sessionId or sessionToken');
addSecret(sessionToken);

const fin = await call('finalize auth request', new URL(`/v2/oidc/auth_requests/${encodeURIComponent(authRequest)}`, issuer), {
  method: 'POST',
  headers: withPAT,
  body: JSON.stringify({ session: { sessionId, sessionToken } }),
});
await expectStatus('finalize auth request', fin, 200);
const { callbackUrl } = await fin.json();
if (!callbackUrl) fail('finalize auth request: answer has no callbackUrl');

const code = codeFrom(callbackUrl, redirectUri, req.state);
const token = await exchangeCode({ issuer, clientId, redirectUri, code, verifier: req.verifier });
emit(token);
