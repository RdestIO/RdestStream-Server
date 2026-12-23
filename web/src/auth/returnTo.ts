/** Custom state the panel passes to signinRedirect; comes back as user.state. */
export interface SigninReturnState {
  returnTo: string;
}

const CALLBACK_PATH = '/auth/callback';

/** Longer targets fall back to '/'; the target is copied into localStorage. */
export const MAX_RETURN_PATH = 2048;

/**
 * Returns value as a same-origin panel path (pathname + search + hash), or
 * '/' for anything else. Accepted: at most MAX_RETURN_PATH characters, a
 * single leading '/', no backslash and no control characters (URL parsing
 * turns '/\host' and '/<TAB>/host' into '//host'), same origin once
 * resolved, no '//' in the pathname, and not the OIDC callback route
 * (matched like the router: any case, repeated or trailing slashes,
 * percent-decoded).
 *
 * The returned value is the re-serialised URL ('/..//host' resolves to
 * '//host'), so it must pass the same checks unchanged.
 */
export function safeReturnPath(value: unknown): string {
  const once = normalize(value);
  return once !== null && normalize(once) === once ? once : '/';
}

function normalize(value: unknown): string | null {
  if (
    typeof value !== 'string' ||
    value.length > MAX_RETURN_PATH ||
    !/^\/(?![/\\])[^\\\u0000-\u001f\u007f]*$/.test(value)
  ) {
    return null;
  }
  let url: URL;
  let decoded: string;
  try {
    url = new URL(value, window.location.origin);
    decoded = decodeURIComponent(url.pathname);
  } catch {
    return null;
  }
  if (url.origin !== window.location.origin) return null;
  if (url.pathname.includes('//')) return null;
  const route = decoded.replace(/\/{2,}/g, '/').replace(/\/+$/, '').toLowerCase();
  if (route === CALLBACK_PATH) return null;
  return url.pathname + url.search + url.hash;
}

/** The panel path to open after the OIDC callback, read from user.state. */
export function returnPathFromState(state: unknown): string {
  if (typeof state !== 'object' || state === null) return '/';
  return safeReturnPath((state as Partial<SigninReturnState>).returnTo);
}
