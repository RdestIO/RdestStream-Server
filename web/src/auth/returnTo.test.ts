import { matchRoutes, resolvePath } from 'react-router-dom';
import { describe, expect, it } from 'vitest';
import { returnPathFromState, safeReturnPath } from './returnTo';

const KEPT = [
  '/',
  '/recordings/3f0c1d2e-aaaa-4bbb-8ccc-123456789abc',
  '/recordings/abc?from=2026-12-01&to=2026-12-02#t=42',
  '/views/v1?focus=s2',
  '/teams/t1',
  '/watch/s1#x',
];

const REJECTED = [
  '//evil.example',
  '//evil.example/recordings/x',
  '///evil.example',
  '/\\evil.example',
  '\\\\evil.example',
  '/recordings\\..\\..\\x',
  '/\t/evil.example',
  '/\n/evil.example',
  '/\r/evil.example',
  '/\u0000x',
  ' /recordings/x',
  'https://evil.example',
  'http://localhost:3000/recordings/x',
  'javascript:alert(1)',
  'data:text/html,x',
  'recordings/x',
  '',
  '/auth/callback',
  '/auth/callback?code=x&state=y',
  '/auth/callback#x',
  '/auth/callback/',
  '/AUTH/CALLBACK',
  '/%61uth/callback',
  '/auth%2Fcallback',
  '/./auth/callback',
  '/views/../auth/callback',
  '/%E0%A4%A',
  // Dot segments resolve to '//host' only after parsing.
  '/..//evil.example',
  '/%2e%2e//evil.example/x?a#b',
  '/views/..//evil.example',
  '/views/%2E%2E//evil.example',
  // The router collapses repeated slashes into the callback route.
  '/auth//callback',
  '/auth/callback//',
  '//auth/callback',
  '/auth%2F%2Fcallback',
  '/views//v1',
];

const MAX = 2048;

describe('safeReturnPath', () => {
  it.each(KEPT)('keeps %s', (path) => {
    expect(safeReturnPath(path)).toBe(path);
  });

  it('normalizes dot segments', () => {
    expect(safeReturnPath('/views/../recordings/x')).toBe('/recordings/x');
  });

  it.each(REJECTED)('rejects %j', (value) => {
    expect(safeReturnPath(value)).toBe('/');
  });

  it.each([undefined, null, 42, true, {}, ['/views']])('rejects non-string %j', (value) => {
    expect(safeReturnPath(value)).toBe('/');
  });

  it(`keeps a target of ${MAX} characters and rejects a longer one`, () => {
    const atCap = `/views?q=${'a'.repeat(MAX - 9)}`;
    expect(atCap).toHaveLength(MAX);
    expect(safeReturnPath(atCap)).toBe(atCap);
    expect(safeReturnPath(`${atCap}a`)).toBe('/');
  });

  it('rejects a target whose serialised form exceeds the cap', () => {
    // 1001 characters; percent-encoded to more than 6000.
    expect(safeReturnPath(`/${'é'.repeat(1000)}`)).toBe('/');
  });

  it('returns only values that pass the same check unchanged and that the router opens as is', () => {
    const segments = ['', '.', '..', '%2e%2e', 'auth', 'Callback', 'evil.example', '%2f', 'x'];
    const separators = ['/', '//'];
    const inputs: string[] = [...KEPT, ...REJECTED];
    let level = [''];
    for (let depth = 0; depth < 4; depth++) {
      level = level.flatMap((prefix) =>
        separators.flatMap((sep) => segments.map((seg) => prefix + sep + seg)),
      );
      inputs.push(...level);
    }
    for (const suffix of ['?a=1', '#b', '?a=/..//x#/..//y']) {
      inputs.push(...level.slice(0, 2000).map((p) => p + suffix));
    }

    const callbackRoute = [{ path: '/auth/callback' }];
    const bad: string[] = [];
    for (const input of inputs) {
      const out = safeReturnPath(input);
      if (out === '/') continue;
      const resolved = resolvePath(out);
      const ok =
        out.length <= MAX &&
        out.startsWith('/') &&
        !out.startsWith('//') &&
        !resolved.pathname.includes('//') &&
        resolved.pathname + resolved.search + resolved.hash === out &&
        matchRoutes(callbackRoute, out) === null &&
        safeReturnPath(out) === out;
      if (!ok) bad.push(`${JSON.stringify(input)} -> ${JSON.stringify(out)}`);
    }
    expect(inputs.length).toBeGreaterThan(100_000);
    expect(bad).toEqual([]);
  }, 60_000);
});

describe('returnPathFromState', () => {
  it('reads returnTo', () => {
    expect(returnPathFromState({ returnTo: '/views/v1' })).toBe('/views/v1');
  });

  it('sanitizes returnTo', () => {
    expect(returnPathFromState({ returnTo: '//evil.example' })).toBe('/');
    expect(returnPathFromState({ returnTo: '/..//evil.example' })).toBe('/');
  });

  it.each([undefined, null, '/views', 42, {}, { returnTo: 42 }])(
    'falls back to / for %j',
    (state) => {
      expect(returnPathFromState(state)).toBe('/');
    },
  );
});
