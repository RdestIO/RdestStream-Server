// First login of a user through Zitadel's hosted login (/ui/v2/login) in
// headless Chromium: login name, initial password, the forced password
// change, then the redirect to the panel's callback, whose code is exchanged
// for tokens here. The browser never loads the panel: the panel host does not
// resolve in the browser, so the callback request fails after the code has
// been read from its URL.
//
// Fails on any page it has no step for, naming the page and its text; an
// e-mail verification page is reported as such.
//
//   E2E_ISSUER, E2E_CLIENT_ID, E2E_REDIRECT_URI, E2E_LOGIN_NAME,
//   E2E_PASSWORD (initial), E2E_NEW_PASSWORD
//
// Output: see oidc.mjs; the pages visited go to stderr.
import { chromium } from 'playwright-core';
import { codeFrom, emit, env, exchangeCode, fail, newAuthRequest, scrub } from './oidc.mjs';

const issuer = env('E2E_ISSUER');
const clientId = env('E2E_CLIENT_ID');
const redirectUri = env('E2E_REDIRECT_URI');
const loginName = env('E2E_LOGIN_NAME');
const password = env('E2E_PASSWORD', { secret: true });
const newPassword = env('E2E_NEW_PASSWORD', { secret: true });

const loginBase = '/ui/v2/login';
const req = newAuthRequest({ issuer, clientId, redirectUri });

// Caddy's local CA is not in Chromium's store; the stack's certificates are
// verified against Caddy's root by the calling script. The login pages
// follow the browser's language and the steps press its English buttons.
const browser = await chromium.launch({
  args: [`--host-resolver-rules=MAP ${new URL(redirectUri).hostname} ~NOTFOUND`],
});
const page = await (await browser.newContext({ ignoreHTTPSErrors: true, locale: 'en-US' })).newPage();
page.setDefaultTimeout(20000);

let callback = null;
page.on('request', (r) => {
  if (r.url().startsWith(redirectUri)) callback = r.url();
});

const journey = [];
async function stop(msg) {
  const text = await page.locator('body').innerText().catch(() => '');
  await browser.close();
  fail(`hosted login: ${msg}\n  pages: ${journey.join(' -> ')}\n  page text: ${text.replace(/\s+/g, ' ').slice(0, 300)}`);
}

const pagePath = () => {
  const u = new URL(page.url());
  return u.pathname.startsWith(loginBase) ? u.pathname.slice(loginBase.length) || '/' : `${u.origin}${u.pathname}`;
};

async function submit() {
  await page.getByRole('button', { name: 'Continue', exact: true }).click();
}

const steps = {
  '/loginname': async () => {
    await page.locator('input[name=loginName]').fill(loginName);
    await submit();
  },
  '/password': async () => {
    await page.locator('input[name=password]').fill(password);
    await submit();
  },
  '/password/change': async () => {
    await page.locator('input[name=currentPassword]').fill(password);
    await page.locator('input[name=password]').fill(newPassword);
    await page.locator('input[name=confirmPassword]').fill(newPassword);
    await submit();
  },
};

try {
  await page.goto(req.url);
} catch (err) {
  if (!callback) await stop(`authorize: ${err.message.split('\n')[0]}`);
}

for (let i = 0; !callback; i++) {
  await page.waitForLoadState('networkidle').catch(() => {});
  if (callback) break;
  const path = pagePath();
  journey.push(path);
  if (i >= 10) await stop('more than 10 pages without reaching the callback');
  if (path.startsWith('/verify')) await stop(`stopped at the e-mail verification page ${path}`);
  const step = steps[path];
  if (!step) await stop(`no step for page ${path}`);
  const before = page.url();
  await step();
  try {
    await page.waitForURL((u) => callback || u.href !== before, { timeout: 20000 });
  } catch {
    if (!callback) await stop(`page ${path} did not move on after submitting`);
  }
}
journey.push('callback');
await browser.close();

process.stderr.write(`hosted login pages: ${scrub(journey.join(' -> '))}\n`);
const code = codeFrom(callback, redirectUri, req.state);
const token = await exchangeCode({ issuer, clientId, redirectUri, code, verifier: req.verifier });
emit(token);
