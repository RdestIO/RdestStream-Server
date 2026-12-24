// Opens a password-reset link of Zitadel's hosted login (/ui/v2/login) in a
// new headless Chromium, which holds no session and no auth request, as
// another browser than the one that asked for the mail would: sets the new
// password on the page the link opens (its code field filled from the link)
// and reports where the login then sends the browser. The panel host does
// not resolve in the browser: a navigation to it is read from its request.
//
//   E2E_LINK (carries the code), E2E_NEW_PASSWORD, E2E_PANEL (the panel's
//   origin and "/")
//
// Output: "landed <URL>" after a navigation to the panel's origin, else
// "landed <page>" (the login page's path after /ui/v2/login, or another
// origin and path); the pages visited go to stderr.
import { chromium } from 'playwright-core';
import { env, fail, scrub } from './oidc.mjs';

const link = env('E2E_LINK', { secret: true });
const newPassword = env('E2E_NEW_PASSWORD', { secret: true });
const panel = new URL(env('E2E_PANEL'));

const loginBase = '/ui/v2/login';

const browser = await chromium.launch({
  args: [`--host-resolver-rules=MAP ${panel.hostname} ~NOTFOUND`],
});
// English login pages, as in the other drivers.
const page = await (await browser.newContext({ ignoreHTTPSErrors: true, locale: 'en-US' })).newPage();
page.setDefaultTimeout(20000);

let landed = null;
page.on('request', (r) => {
  if (!landed && r.isNavigationRequest() && new URL(r.url()).origin === panel.origin) landed = r.url();
});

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

await page.goto(link).catch((err) => stop(`open the link: ${err.message.split('\n')[0]}`));
await page.waitForLoadState('networkidle').catch(() => {});
journey.push(pagePath());
if (pagePath() !== '/password/set') await stop(`expected the set-password page, got ${pagePath()}`);
await page.locator('input[name=password]').fill(newPassword);
await page.locator('input[name=confirmPassword]').fill(newPassword);
await page.locator('[data-testid=submit-button]').click();
// The form waits 2 s after the password is set before it signs in.
try {
  await page.waitForURL((u) => landed || !u.pathname.startsWith(`${loginBase}/password/set`), { timeout: 30000 });
} catch {
  if (!landed) await stop('the set-password page did not move on after submitting');
}
if (!landed) await page.waitForLoadState('networkidle').catch(() => {});
const where = landed ?? pagePath();
journey.push(where);
await browser.close();

process.stderr.write(`reset link pages: ${scrub(journey.join(' -> '))}\n`);
process.stdout.write(`landed ${scrub(where)}\n`);
