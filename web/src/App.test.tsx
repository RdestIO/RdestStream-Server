import { act, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import App from './App';
import { api } from './api/client';
import { en } from './i18n/en';
import { pl } from './i18n/pl';
import { t } from './i18n/strings';

const oidc = vi.hoisted(() => ({
  signinRedirect: vi.fn<(args?: unknown) => Promise<void>>(),
  signinRedirectCallback: vi.fn<() => Promise<unknown>>(),
  getUser: vi.fn<() => Promise<unknown>>(),
  removeUser: vi.fn<() => Promise<void>>(),
  signoutRedirect: vi.fn<() => Promise<void>>(),
}));

vi.mock('oidc-client-ts', () => ({
  UserManager: class {
    events = { addUserLoaded() {}, unload() {} };
    stopSilentRenew() {}
    signinRedirect(args?: unknown) {
      return oidc.signinRedirect(args);
    }
    signinRedirectCallback() {
      return oidc.signinRedirectCallback();
    }
    getUser() {
      return oidc.getUser();
    }
    removeUser() {
      return oidc.removeUser();
    }
    signoutRedirect() {
      return oidc.signoutRedirect();
    }
    signinSilent() {
      return Promise.resolve(null);
    }
  },
  WebStorageStateStore: class {},
}));

vi.mock('./pages/StreamsPage', () => import('./test/pageStub').then((m) => m.pageStub('StreamsPage')));
vi.mock('./pages/WatchPage', () => import('./test/pageStub').then((m) => m.pageStub('WatchPage', false)));
vi.mock('./pages/RecordingsPage', () => import('./test/pageStub').then((m) => m.pageStub('RecordingsPage', false)));
vi.mock('./pages/ViewsPage', () => import('./test/pageStub').then((m) => m.pageStub('ViewsPage')));
vi.mock('./pages/ViewGridPage', () => import('./test/pageStub').then((m) => m.pageStub('ViewGridPage', false)));
vi.mock('./pages/MyTeamsPage', () => import('./test/pageStub').then((m) => m.pageStub('MyTeamsPage')));
vi.mock('./pages/StatsPage', () => import('./test/pageStub').then((m) => m.pageStub('StatsPage')));
vi.mock('./pages/AppStatsPage', () => import('./test/pageStub').then((m) => m.pageStub('AppStatsPage')));
vi.mock('./pages/TeamsPage', () => import('./test/pageStub').then((m) => m.pageStub('TeamsPage')));
vi.mock('./pages/TeamDetailPage', () => import('./test/pageStub').then((m) => m.pageStub('TeamDetailPage')));
vi.mock('./pages/UsersPage', () => import('./test/pageStub').then((m) => m.pageStub('UsersPage')));
vi.mock('./pages/AuditPage', () => import('./test/pageStub').then((m) => m.pageStub('AuditPage')));
vi.mock('./pages/PublicViewPage', () => import('./test/pageStub').then((m) => m.pageStub('PublicViewPage', false)));
vi.mock('./pages/InvitePage', () => import('./test/pageStub').then((m) => m.pageStub('InvitePage', false)));
vi.mock('./pages/EmbedPage', () => import('./test/pageStub').then((m) => m.pageStub('EmbedPage', false)));

interface Me {
  is_admin: boolean;
  teams: { id: string; name: string; color: string; role: 'member' | 'lead' }[];
}

const USERS: Record<string, Me> = {
  'admin-token': { is_admin: true, teams: [{ id: 't1', name: 'A', color: '', role: 'lead' }] },
  'viewer-token': { is_admin: false, teams: [{ id: 't1', name: 'A', color: '', role: 'member' }] },
};

let oidcEnabled = false;
let adminTokenEnabled = true;

function json(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

async function fakeFetch(input: RequestInfo | URL, init?: RequestInit): Promise<Response> {
  const url = String(input);
  if (url === '/api/v1/config') {
    return json({
      ...(oidcEnabled
        ? { issuer: 'https://idp.example', client_id: 'panel' }
        : { issuer: '', client_id: '' }),
      admin_token_enabled: adminTokenEnabled,
    });
  }
  if (url === '/api/v1/me') {
    const token = (new Headers(init?.headers).get('Authorization') ?? '').replace(/^Bearer /, '');
    const me = USERS[token];
    return me ? json({ sub: token, ...me }) : json({ error: 'unauthorized' }, 401);
  }
  if (url === '/api/v1/streams') {
    // Used by sessionEnds(): the server rejects the current token.
    return json({ error: 'unauthorized' }, 401);
  }
  return json({ error: 'not_found' }, 404);
}

const TARGET = '/recordings/3f0c1d2e-aaaa-4bbb-8ccc-123456789abc?from=2026-12-01#t=42';
/** A guarded page whose real component has AppHeader (logout). */
const WITH_HEADER = '/views?sort=name#v2';

function openAt(url: string) {
  window.history.replaceState(null, '', url);
  return render(<App />);
}

function here(): string {
  const l = window.location;
  return l.pathname + l.search + l.hash;
}

async function devLogin(token: string) {
  fireEvent.change(await screen.findByLabelText(t.login.devLabel), {
    target: { value: token },
  });
  fireEvent.click(screen.getByRole('button', { name: t.login.devSubmit }));
}

/** Clicks the OIDC login button on url; returns the state passed to signinRedirect. */
async function oidcLoginFrom(url: string): Promise<unknown> {
  const view = openAt(url);
  const before = oidc.signinRedirect.mock.calls.length;
  fireEvent.click(await screen.findByRole('button', { name: t.login.zitadelButton }));
  await waitFor(() => expect(oidc.signinRedirect.mock.calls.length).toBe(before + 1));
  const args = oidc.signinRedirect.mock.calls[before][0] as { state?: unknown } | undefined;
  view.unmount();
  return args?.state;
}

/** Opens /auth/callback as the identity provider's redirect would; the
 *  library hands back the state given to signinRedirect as user.state. */
function oidcCallback(state: unknown, token = 'admin-token') {
  oidc.signinRedirectCallback.mockResolvedValueOnce({
    access_token: token,
    expired: false,
    profile: { preferred_username: 'user' },
    state,
  });
  return openAt('/auth/callback?code=c&state=s');
}

beforeEach(() => {
  sessionStorage.clear();
  localStorage.clear();
  vi.clearAllMocks();
  oidc.signinRedirect.mockResolvedValue(undefined);
  oidc.signinRedirectCallback.mockRejectedValue(new Error('no pending sign-in'));
  oidc.getUser.mockResolvedValue(null);
  oidc.removeUser.mockResolvedValue(undefined);
  oidc.signoutRedirect.mockResolvedValue(undefined);
  oidcEnabled = false;
  adminTokenEnabled = true;
  vi.stubGlobal('fetch', vi.fn(fakeFetch));
});

describe('guarded deep link, dev token', () => {
  it('lands on the requested page with its query and hash', async () => {
    openAt(TARGET);
    await devLogin('admin-token');
    await screen.findByText('RecordingsPage');
    expect(here()).toBe(TARGET);
  });

  it.each([
    ['/watch/s1', 'WatchPage'],
    ['/views', 'ViewsPage'],
    ['/views/v1?focus=s2', 'ViewGridPage'],
    ['/my-team', 'MyTeamsPage'],
    ['/stats', 'StatsPage'],
    ['/app-stats', 'AppStatsPage'],
    ['/teams', 'TeamsPage'],
    ['/teams/t1', 'TeamDetailPage'],
    ['/users', 'UsersPage'],
    ['/audit', 'AuditPage'],
  ])('%s lands on %s', async (path, page) => {
    openAt(path);
    await devLogin('admin-token');
    await screen.findByText(page);
    expect(here()).toBe(path);
  });

  it.each(['/stats', '/teams/t1', '/users', '/my-team'])(
    '%s without the role lands on /',
    async (path) => {
      openAt(path);
      await devLogin('viewer-token');
      await screen.findByText('StreamsPage');
      expect(here()).toBe('/');
    },
  );

  it('login on / lands on /', async () => {
    openAt('/');
    await devLogin('admin-token');
    await screen.findByText('StreamsPage');
    expect(here()).toBe('/');
  });

  it('logout on the page drops it: the next login lands on /', async () => {
    openAt(WITH_HEADER);
    await devLogin('admin-token');
    await screen.findByText('ViewsPage');
    expect(here()).toBe(WITH_HEADER);
    fireEvent.click(screen.getByRole('button', { name: t.common.logout }));
    await screen.findByLabelText(t.login.devLabel);
    expect(here()).toBe('/');
    await devLogin('admin-token');
    await screen.findByText('StreamsPage');
    expect(here()).toBe('/');
  });
});

describe('guarded deep link, OIDC', () => {
  beforeEach(() => {
    oidcEnabled = true;
  });

  it('carries the requested page through the sign-in state and lands on it', async () => {
    const state = await oidcLoginFrom(TARGET);
    expect(state).toEqual({ returnTo: TARGET });
    oidcCallback(state);
    await screen.findByText('RecordingsPage');
    expect(here()).toBe(TARGET);
  });

  it('login on / carries / and lands on /', async () => {
    const state = await oidcLoginFrom('/');
    expect(state).toEqual({ returnTo: '/' });
    oidcCallback(state);
    await screen.findByText('StreamsPage');
    expect(here()).toBe('/');
  });

  it('a target over 2048 characters is carried as /', async () => {
    expect(await oidcLoginFrom(`/views?q=${'a'.repeat(3000)}`)).toEqual({ returnTo: '/' });
  });

  it('an admin page for a user without the role lands on /', async () => {
    const state = await oidcLoginFrom('/users');
    oidcCallback(state, 'viewer-token');
    await screen.findByText('StreamsPage');
    expect(here()).toBe('/');
  });

  it.each([
    ['protocol-relative', '//evil.example/x'],
    ['triple slash', '///evil.example'],
    ['absolute URL', 'https://evil.example/recordings/x'],
    ['backslash', '/\\evil.example'],
    ['tab', '/\t/evil.example'],
    ['javascript URL', 'javascript:alert(1)'],
    ['relative path', 'recordings/x'],
    ['callback', '/auth/callback'],
    ['callback with query', '/auth/callback?code=x&state=y'],
    ['callback, other case and slash', '/Auth/Callback/'],
    ['callback, encoded', '/%61uth/callback'],
    ['number', 42],
    ['missing', undefined],
  ])('rejects a %s target from the sign-in state', async (_name, returnTo) => {
    oidcCallback(returnTo === undefined ? undefined : { returnTo });
    await screen.findByText('StreamsPage');
    expect(here()).toBe('/');
  });

  it('after landing, logout and the next login carry /', async () => {
    const state = await oidcLoginFrom(WITH_HEADER);
    const view = oidcCallback(state);
    await screen.findByText('ViewsPage');
    expect(here()).toBe(WITH_HEADER);
    fireEvent.click(screen.getByRole('button', { name: t.common.logout }));
    await waitFor(() => expect(oidc.signoutRedirect).toHaveBeenCalled());
    expect(here()).toBe('/');
    view.unmount();
    expect(await oidcLoginFrom(here())).toEqual({ returnTo: '/' });
  });

  it('a restored session does not redirect on a stored state', async () => {
    oidc.getUser.mockResolvedValue({
      access_token: 'admin-token',
      expired: false,
      profile: { preferred_username: 'user' },
      state: { returnTo: TARGET },
    });
    openAt('/');
    await screen.findByText('StreamsPage');
    expect(here()).toBe('/');
  });
});

describe('session ending on a guarded page', () => {
  /** Opens TARGET as an entry pushed from the streams list (stream name in its state). */
  function openWithStreamState() {
    window.history.replaceState(
      { usr: { name: 'Checkout 1', kind: 'device' }, key: 'k1', idx: 0 },
      '',
      TARGET,
    );
    return render(<App />);
  }

  /** An API call answered 401, as for an expired or revoked token. */
  async function sessionEnds() {
    await act(async () => {
      await api.streams().catch(() => {});
    });
  }

  function entryState(): unknown {
    return (window.history.state as { usr?: unknown } | null)?.usr ?? null;
  }

  it('dev token: 401 shows the login form at the same address; login returns there', async () => {
    sessionStorage.setItem('rdeststream.devToken', 'admin-token');
    openWithStreamState();
    await screen.findByText('RecordingsPage');
    expect(entryState()).toEqual({ name: 'Checkout 1', kind: 'device' });
    await sessionEnds();
    await screen.findByLabelText(t.login.devLabel);
    expect(screen.queryByText('RecordingsPage')).toBeNull();
    expect(here()).toBe(TARGET);
    await waitFor(() => expect(entryState()).toBeNull());
    await devLogin('admin-token');
    await screen.findByText('RecordingsPage');
    expect(here()).toBe(TARGET);
  });

  it('OIDC: failed silent renew shows the login form at the same address; login carries it', async () => {
    oidcEnabled = true;
    oidc.getUser.mockResolvedValue({
      access_token: 'admin-token',
      expired: false,
      profile: { preferred_username: 'user' },
    });
    openWithStreamState();
    await screen.findByText('RecordingsPage');
    await sessionEnds();
    fireEvent.click(await screen.findByRole('button', { name: t.login.zitadelButton }));
    expect(screen.queryByText('RecordingsPage')).toBeNull();
    expect(here()).toBe(TARGET);
    await waitFor(() => expect(entryState()).toBeNull());
    await waitFor(() =>
      expect(oidc.signinRedirect).toHaveBeenCalledWith({ state: { returnTo: TARGET } }),
    );
    expect(oidc.removeUser).toHaveBeenCalled();
  });
});

describe('unguarded routes', () => {
  it.each([
    ['/p/abc', 'PublicViewPage'],
    ['/invite/tok', 'InvitePage'],
    ['/embed/s-abc?key=k', 'EmbedPage'],
  ])('%s renders %s without a session', async (path, page) => {
    openAt(path);
    await screen.findByText(page);
    expect(here()).toBe(path);
  });
});

describe('login page without ADMIN_TOKEN', () => {
  it('offers no token form when Zitadel is not configured either', async () => {
    adminTokenEnabled = false;
    openAt('/');
    expect(await screen.findByText(t.login.zitadelMissing)).toBeTruthy();
    expect(screen.queryByLabelText(t.login.devLabel)).toBeNull();
    expect(screen.queryByRole('button', { name: t.login.devLink })).toBeNull();
  });

  it('offers no token form next to Zitadel', async () => {
    adminTokenEnabled = false;
    oidcEnabled = true;
    openAt('/');
    await screen.findByRole('button', { name: t.login.zitadelButton });
    expect(screen.queryByRole('button', { name: t.login.devLink })).toBeNull();
    expect(screen.queryByLabelText(t.login.devLabel)).toBeNull();
  });

  it('offers the token link next to Zitadel when ADMIN_TOKEN is set', async () => {
    oidcEnabled = true;
    openAt('/');
    fireEvent.click(await screen.findByRole('button', { name: t.login.devLink }));
    expect(screen.getByLabelText(t.login.devLabel)).toBeTruthy();
  });
});

describe('language switch', () => {
  it('re-renders a signed-in page in Polish and keeps the session and the address', async () => {
    openAt(WITH_HEADER);
    await devLogin('admin-token');
    await screen.findByText('ViewsPage');
    fireEvent.change(screen.getByRole('combobox', { name: en.common.language }), {
      target: { value: 'pl' },
    });
    expect(await screen.findByRole('button', { name: pl.common.logout })).toBeTruthy();
    expect(screen.getByText('ViewsPage')).toBeTruthy();
    expect(here()).toBe(WITH_HEADER);
    expect(document.documentElement.lang).toBe('pl');
  });

  it('switches the login page', async () => {
    openAt('/');
    await screen.findByLabelText(en.login.devLabel);
    fireEvent.change(screen.getByRole('combobox', { name: en.common.language }), {
      target: { value: 'pl' },
    });
    expect(await screen.findByLabelText(pl.login.devLabel)).toBeTruthy();
  });
});
