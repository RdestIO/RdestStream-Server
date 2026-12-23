// Asks Zitadel's hosted login (/ui/v2/login) for a password-reset link, in
// headless Chromium, the way a client in front of Caddy could: the request
// the reset button makes carries the extra headers in E2E_HEADERS (a JSON
// object, e.g. a forged X-Zitadel-Public-Host); the pages before it do not.
// Starts an OIDC authorization request, enters the login name and presses
// the password page's reset button. The caller reads the link template the
// login sent from Zitadel's events.
//
//   E2E_ISSUER, E2E_CLIENT_ID, E2E_REDIRECT_URI, E2E_LOGIN_NAME, E2E_HEADERS
//
// Exits 0 once the login confirmed the request; otherwise fails naming the
// page and its text. The pages visited go to stderr.
import { chromium } from 'playwright-core';
import { env, fail, newAuthRequest } from './oidc.mjs';

const issuer = env('E2E_ISSUER');
const clientId = env('E2E_CLIENT_ID');
const redirectUri = env('E2E_REDIRECT_URI');
const loginName = env('E2E_LOGIN_NAME');
const headers = JSON.parse(env('E2E_HEADERS'));

const loginBase = '/ui/v2/login';
const req = newAuthRequest({ issuer, clientId, redirectUri });

const browser = await chromium.launch({
  args: [`--host-resolver-rules=MAP ${new URL(redirectUri).hostname} ~NOTFOUND`],
});
// English login pages: the button and error texts below are matched in English.
const context = await browser.newContext({ ignoreHTTPSErrors: true, locale: 'en-US' });
const page = await context.newPage();
page.setDefaultTimeout(20000);

const journey = [];
const pagePath = () => {
  const u = new URL(page.url());
  return u.pathname.startsWith(loginBase) ? u.pathname.slice(loginBase.length) || '/' : `${u.origin}${u.pathname}`;
};
async function stop(msg) {
  const text = await page.locator('body').innerText().catch(() => '');
  await browser.close();
  fail(`reset link: ${msg}\n  pages: ${journey.join(' -> ')}\n  page text: ${text.replace(/\s+/g, ' ').slice(0, 300)}`);
}

await page.goto(req.url).catch((err) => stop(`authorize: ${err.message.split('\n')[0]}`));
await page.waitForLoadState('networkidle').catch(() => {});
journey.push(pagePath());
if (pagePath() !== '/loginname') await stop(`expected the login name page, got ${pagePath()}`);
await page.locator('input[name=loginName]').fill(loginName);
await page.getByRole('button', { name: 'Continue', exact: true }).click();
await page.waitForURL((u) => u.pathname === `${loginBase}/password`).catch(() => stop('no password page after the login name'));
await page.waitForLoadState('networkidle').catch(() => {});
journey.push(pagePath());
const reset = page.getByRole('button', { name: /reset/i });
if ((await reset.count()) === 0) await stop('no reset button on the password page');
await page.setExtraHTTPHeaders(headers);
await reset.first().click();
// The login answers on the same page; the request is done once the network
// is idle again and no error is shown.
await page.waitForLoadState('networkidle').catch(() => {});
await page.waitForTimeout(1500);
const text = await page.locator('body').innerText().catch(() => '');
journey.push(pagePath());
if (/could not|error|not allowed/i.test(text)) await stop('the login reported an error after the reset button');
process.stderr.write(`reset link pages: ${journey.join(' -> ')}; page text: ${text.replace(/\s+/g, ' ').slice(0, 200)}\n`);
await browser.close();
