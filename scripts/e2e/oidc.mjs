// Shared by the login drivers. Inputs come from E2E_* environment variables.
// stdout carries "secret <value>" for every secret value the driver handled
// (inputs, PKCE verifier, session token, code, tokens), so the calling script
// can redact them, and on success "token <access token>". Messages on stderr
// name the step and the HTTP status; known secrets are replaced before
// printing.
import { createHash, randomBytes } from 'node:crypto';

const secrets = new Set();

export function env(name, { secret = false } = {}) {
  const v = process.env[name];
  if (!v) fail(`environment variable ${name} is empty`);
  if (secret) secrets.add(v);
  return v;
}

export function addSecret(v) {
  if (v) secrets.add(v);
}

export function scrub(text) {
  let out = String(text);
  for (const s of secrets) out = out.split(s).join('[redacted]');
  return out.replace(/eyJ[\w-]+\.[\w-]+\.[\w-]*/g, '[redacted-jwt]');
}

function writeSecrets() {
  for (const s of secrets) process.stdout.write(`secret ${s}\n`);
}

export function fail(msg) {
  process.stderr.write(`${scrub(msg)}\n`);
  writeSecrets();
  process.exit(1);
}

// Errors outside fail() (a Playwright timeout, a rejected await) end the same
// way: scrubbed message, secret values on stdout, exit 1.
for (const ev of ['uncaughtException', 'unhandledRejection']) {
  process.on(ev, (err) => fail(`unexpected error: ${err?.stack ?? err}`));
}

export function emit(token) {
  writeSecrets();
  process.stdout.write(`token ${token}\n`);
}

const b64url = (buf) => buf.toString('base64url');

export function newAuthRequest({ issuer, clientId, redirectUri }) {
  const verifier = b64url(randomBytes(32));
  const challenge = b64url(createHash('sha256').update(verifier).digest());
  const state = b64url(randomBytes(12));
  const url = new URL('/oauth/v2/authorize', issuer);
  url.search = new URLSearchParams({
    client_id: clientId,
    redirect_uri: redirectUri,
    response_type: 'code',
    scope: 'openid profile email offline_access',
    code_challenge: challenge,
    code_challenge_method: 'S256',
    state,
  }).toString();
  addSecret(verifier);
  return { url: url.href, verifier, state };
}

// codeFrom checks that callbackUrl is redirectUri carrying our state and
// returns the authorization code. The comparison is on the text before the
// query: a custom-scheme URL such as the Android app's has the origin "null".
export function codeFrom(callbackUrl, redirectUri, state) {
  const u = new URL(callbackUrl);
  const target = callbackUrl.split(/[?#]/)[0];
  if (target !== redirectUri) fail(`callback goes to ${target}, want ${redirectUri}`);
  if (u.searchParams.get('error')) fail(`callback carries error ${u.searchParams.get('error')}: ${u.searchParams.get('error_description')}`);
  if (u.searchParams.get('state') !== state) fail('callback state differs from the request');
  const code = u.searchParams.get('code');
  if (!code) fail('callback has no code');
  addSecret(code);
  return code;
}

export async function call(step, url, init = {}) {
  let res;
  try {
    res = await fetch(url, { redirect: 'manual', ...init });
  } catch (err) {
    fail(`${step}: ${err.cause?.message ?? err.message}`);
  }
  return res;
}

export async function expectStatus(step, res, ...want) {
  if (want.includes(res.status)) return;
  const body = (await res.text()).slice(0, 400);
  fail(`${step}: HTTP ${res.status}, want ${want.join(' or ')}: ${body}`);
}

export async function exchangeCode({ issuer, clientId, redirectUri, code, verifier }) {
  const res = await call('token', new URL('/oauth/v2/token', issuer), {
    method: 'POST',
    headers: { 'Content-Type': 'application/x-www-form-urlencoded' },
    body: new URLSearchParams({
      grant_type: 'authorization_code',
      client_id: clientId,
      redirect_uri: redirectUri,
      code,
      code_verifier: verifier,
    }),
  });
  await expectStatus('token', res, 200);
  const body = await res.json();
  if (!body.access_token) fail('token: answer has no access_token');
  addSecret(body.access_token);
  addSecret(body.refresh_token);
  addSecret(body.id_token);
  return body.access_token;
}
