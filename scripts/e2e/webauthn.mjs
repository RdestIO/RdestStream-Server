// node webauthn.mjs < options.json
// Registers a credential with a virtual authenticator of headless Chromium,
// as a security key or passkey would: reads the answer of Zitadel's
// POST /v2/users/{id}/u2f or /passkeys on stdin, calls
// navigator.credentials.create with its publicKeyCredentialCreationOptions
// on a page of E2E_ORIGIN (the relying party), and prints the credential as
// the JSON object Zitadel's verify call takes as publicKeyCredential.
//
//   E2E_ORIGIN   https://<AUTH_DOMAIN>
//
// WebAuthn refuses a page with a certificate error, and Caddy's local CA is
// not in Chromium's store: the keys of the certificates the origin presents
// are trusted by their SPKI hashes instead (the calling script verifies the
// stack's certificates against Caddy's root).
import { createHash, X509Certificate } from 'node:crypto';
import { connect } from 'node:tls';
import { chromium } from 'playwright-core';
import { env, fail } from './oidc.mjs';

const origin = env('E2E_ORIGIN');
const { hostname, port } = new URL(origin);
const chain = await new Promise((resolve, reject) => {
  const s = connect({ host: hostname, port: Number(port) || 443, servername: hostname, rejectUnauthorized: false }, () => {
    const certs = [];
    for (let c = s.getPeerCertificate(true); c && c.raw && !certs.includes(c); c = c.issuerCertificate) certs.push(c);
    s.end();
    resolve(certs);
  });
  s.on('error', reject);
});
const spki = chain
  .map((c) => createHash('sha256').update(new X509Certificate(c.raw).publicKey.export({ type: 'spki', format: 'der' })).digest('base64'))
  .join(',');

let input = '';
for await (const chunk of process.stdin) input += chunk;
const options = JSON.parse(input).publicKeyCredentialCreationOptions;
if (!options || !options.publicKey) fail('webauthn: no publicKeyCredentialCreationOptions.publicKey on stdin');

const browser = await chromium.launch({ args: [`--ignore-certificate-errors-spki-list=${spki}`] });
try {
  const page = await browser.newPage();
  await page.goto(`${origin}/.well-known/openid-configuration`);
  const cdp = await page.context().newCDPSession(page);
  await cdp.send('WebAuthn.enable');
  await cdp.send('WebAuthn.addVirtualAuthenticator', {
    options: { protocol: 'ctap2', transport: 'usb', hasResidentKey: true, hasUserVerification: true, isUserVerified: true },
  });
  const credential = await page.evaluate(async (pk) => {
    const bytes = (s) => Uint8Array.from(atob(s.replace(/-/g, '+').replace(/_/g, '/').padEnd(Math.ceil(s.length / 4) * 4, '=')), (c) => c.charCodeAt(0));
    const b64url = (buf) => btoa(String.fromCharCode(...new Uint8Array(buf))).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
    const publicKey = { ...pk, challenge: bytes(pk.challenge), user: { ...pk.user, id: bytes(pk.user.id) } };
    if (pk.excludeCredentials) publicKey.excludeCredentials = pk.excludeCredentials.map((c) => ({ ...c, id: bytes(c.id) }));
    const c = await navigator.credentials.create({ publicKey });
    return {
      id: c.id,
      rawId: b64url(c.rawId),
      type: c.type,
      response: { attestationObject: b64url(c.response.attestationObject), clientDataJSON: b64url(c.response.clientDataJSON) },
    };
  }, options.publicKey);
  process.stdout.write(`${JSON.stringify(credential)}\n`);
} catch (err) {
  fail(`webauthn: ${err.message.split('\n')[0]}`);
} finally {
  await browser.close();
}
