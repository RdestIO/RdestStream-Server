import { act, fireEvent, render, screen, within } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import App from './App';
import { en } from './i18n/en';
import { pl } from './i18n/pl';
import { setLanguage } from './i18n/strings';

// A language change re-renders the real pages in place: nothing is fetched
// again, typed input and open dialogs stay (App.tsx).

const TOKEN = 'AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA';
const INVITE = `/api/v1/public/invites/${TOKEN}`;
const PUBLIC_VIEW = '/api/v1/public/views/wall-1';

let registered = false;
/** What GET /streams and /admin/streams list. */
let streamList: unknown[] = [];

const ONLINE_DEVICE_STREAM = {
  id: 's1',
  name: 'Checkout 1',
  path: 's-1',
  kind: 'device',
  comment: '',
  online: true,
  stop_reason: null,
  stop_reason_at: null,
  device: null,
  team: null,
  record_enabled: false,
};

/** An editable view of two streams the viewer cannot see. */
const VIEW = {
  id: 'v1',
  name: 'Wall',
  editable: true,
  owner_name: '',
  streams: ['x1', 'x2'].map((id) => ({
    id,
    name: '',
    online: false,
    stop_reason: null,
    stop_reason_at: null,
    accessible: false,
  })),
};

function json(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

async function fakeFetch(input: RequestInfo | URL, init?: RequestInit): Promise<Response> {
  const url = String(input);
  const method = init?.method ?? 'GET';
  if (url === '/api/v1/config') {
    return json({ issuer: '', client_id: '', admin_token_enabled: true, email_enabled: true });
  }
  if (url === '/api/v1/me') {
    const auth = new Headers(init?.headers).get('Authorization');
    return auth === 'Bearer admin-token'
      ? json({ sub: 'admin-token', is_admin: true, teams: [] })
      : json({ error: 'unauthorized' }, 401);
  }
  if (url === PUBLIC_VIEW) return json({ error: 'session_required' }, 401);
  if (url === `${PUBLIC_VIEW}/session` && method === 'POST') {
    return json({ error: 'invalid_password', message: 'invalid password' }, 401);
  }
  if (url === INVITE && method === 'GET') {
    // As the server does: a registered invite is gone.
    return registered
      ? json({ error: 'invite_used', message: 'invite already used' }, 410)
      : json({ expires_at: '2026-12-31T10:00:00Z' });
  }
  if (url === `${INVITE}/register` && method === 'POST') {
    registered = true;
    return json({
      email: 'lead@example.com',
      display_name: 'Anna Lead',
      team_id: 't1',
      team_name: 'Company X',
    });
  }
  if (url === '/api/v1/streams' || url === '/api/v1/admin/streams') return json({ streams: streamList });
  if (url === '/api/v1/views/v1' && method === 'GET') return json(VIEW);
  if (url === '/api/v1/streams/stats') return json({ stats: {} });
  if (url === '/api/v1/app') return json({ available: false });
  return json({ error: 'not_found' }, 404);
}

const fetchMock = vi.fn(fakeFetch);

/** Requests so far, as "METHOD url", without the 1 s stats poll. */
function requests(): string[] {
  return fetchMock.mock.calls
    .map(([input, init]) => `${init?.method ?? 'GET'} ${String(input)}`)
    .filter((r) => r !== 'GET /api/v1/streams/stats');
}

function openAt(url: string) {
  window.history.replaceState(null, '', url);
  render(<App />);
}

async function signInAsAdmin() {
  fireEvent.change(await screen.findByLabelText(en.login.devLabel), {
    target: { value: 'admin-token' },
  });
  fireEvent.click(screen.getByRole('button', { name: en.login.devSubmit }));
}

function switchToPolish() {
  fireEvent.change(screen.getByRole('combobox', { name: en.common.language }), {
    target: { value: 'pl' },
  });
}

/** Lets pending responses and the effects they trigger settle. */
async function settle() {
  await act(async () => {
    await new Promise((resolve) => setTimeout(resolve, 50));
  });
}

beforeEach(() => {
  sessionStorage.clear();
  registered = false;
  streamList = [];
  fetchMock.mockClear();
  vi.stubGlobal('fetch', fetchMock);
});

describe('language switch keeps the page', () => {
  it('keeps the invite success screen and does not fetch the used invite again', async () => {
    openAt(`/invite/${TOKEN}`);
    const s = en.invitePage;
    fireEvent.change(await screen.findByLabelText(s.displayNameLabel), { target: { value: 'Anna Lead' } });
    fireEvent.change(screen.getByLabelText(s.emailLabel), { target: { value: 'lead@example.com' } });
    fireEvent.change(screen.getByLabelText(s.passwordLabel), { target: { value: 'Secret123!' } });
    fireEvent.change(screen.getByLabelText(s.password2Label), { target: { value: 'Secret123!' } });
    fireEvent.change(screen.getByLabelText(s.teamNameLabel), { target: { value: 'Company X' } });
    fireEvent.click(screen.getByRole('button', { name: s.submit }));
    await screen.findByText(s.successTitle);

    switchToPolish();
    await settle();

    expect(screen.getByText(pl.invitePage.successTitle)).toBeTruthy();
    expect(screen.getByText(pl.invitePage.successBody('lead@example.com'))).toBeTruthy();
    expect(screen.queryByText(pl.invitePage.invalid.invite_used)).toBeNull();
    expect(requests().filter((r) => r === `GET ${INVITE}`)).toHaveLength(1);
  });

  it('keeps a half-filled invite form', async () => {
    openAt(`/invite/${TOKEN}`);
    const s = en.invitePage;
    fireEvent.change(await screen.findByLabelText(s.displayNameLabel), { target: { value: 'Anna Lead' } });
    fireEvent.change(screen.getByLabelText(s.emailLabel), { target: { value: 'lead@example.com' } });
    fireEvent.change(screen.getByLabelText(s.passwordLabel), { target: { value: 'Secret123!' } });

    switchToPolish();
    await settle();

    const p = pl.invitePage;
    expect((screen.getByLabelText(p.displayNameLabel) as HTMLInputElement).value).toBe('Anna Lead');
    expect((screen.getByLabelText(p.emailLabel) as HTMLInputElement).value).toBe('lead@example.com');
    expect((screen.getByLabelText(p.passwordLabel) as HTMLInputElement).value).toBe('Secret123!');
    expect(requests().filter((r) => r === `GET ${INVITE}`)).toHaveLength(1);
  });

  it('keeps an open dialog with its input on a signed-in page and sends no request', async () => {
    openAt('/');
    fireEvent.change(await screen.findByLabelText(en.login.devLabel), {
      target: { value: 'admin-token' },
    });
    fireEvent.click(screen.getByRole('button', { name: en.login.devSubmit }));
    fireEvent.click(await screen.findByRole('button', { name: en.streams.newStream }));
    fireEvent.change(screen.getByLabelText(en.streams.newStreamLabel), {
      target: { value: 'Checkout 3' },
    });
    await settle();
    const before = requests();

    switchToPolish();
    await settle();

    const dialog = screen.getByRole('dialog');
    expect(dialog.textContent).toContain(pl.streams.newStreamTitle);
    expect((screen.getByLabelText(pl.streams.newStreamLabel) as HTMLInputElement).value).toBe(
      'Checkout 3',
    );
    expect(requests()).toEqual(before);
  });

  it('keeps the stop confirmation and translates it', async () => {
    streamList = [ONLINE_DEVICE_STREAM];
    openAt('/');
    await signInAsAdmin();
    const card = (await screen.findByText('Checkout 1')).closest('.stream-card') as HTMLElement;
    fireEvent.click(within(card).getByRole('button', { name: en.common.menuAria }));
    fireEvent.click(within(card).getByRole('menuitem', { name: en.streams.menuStop }));
    expect(screen.getByRole('dialog').textContent).toContain(en.streams.confirmStop('Checkout 1'));

    switchToPolish();
    await settle();

    expect(screen.getByRole('dialog').textContent).toContain(pl.streams.confirmStop('Checkout 1'));
  });

  it('keeps the confirmation of removing a stream from a view and translates its name', async () => {
    openAt('/views/v1');
    await signInAsAdmin();
    const [remove] = await screen.findAllByRole('button', { name: en.viewGrid.removeTitle });
    fireEvent.click(remove);
    expect(screen.getByRole('dialog').textContent).toContain(
      en.viewGrid.confirmRemove(en.viewGrid.unavailableName),
    );

    // The grid page has no switch of its own: setLanguage stands in for one
    // (AGENTS.md, Language, rule 2).
    act(() => setLanguage('pl'));
    await settle();

    expect(screen.getByRole('dialog').textContent).toContain(
      pl.viewGrid.confirmRemove(pl.viewGrid.unavailableName),
    );
  });
});

describe('language switch translates an error already shown', () => {
  it('on the invite form', async () => {
    openAt(`/invite/${TOKEN}`);
    fireEvent.click(await screen.findByRole('button', { name: en.invitePage.submit }));
    expect(screen.getAllByText(en.invitePage.required).length).toBeGreaterThan(0);

    switchToPolish();

    expect(screen.getAllByText(pl.invitePage.required).length).toBeGreaterThan(0);
    expect(screen.queryByText(en.invitePage.required)).toBeNull();
  });

  it('on the login page', async () => {
    openAt('/');
    fireEvent.change(await screen.findByLabelText(en.login.devLabel), {
      target: { value: 'wrong-token' },
    });
    fireEvent.click(screen.getByRole('button', { name: en.login.devSubmit }));
    await screen.findByText(en.login.devInvalid);

    switchToPolish();

    expect(screen.getByText(pl.login.devInvalid)).toBeTruthy();
  });

  it('on a public view', async () => {
    openAt('/p/wall-1');
    fireEvent.change(await screen.findByLabelText(en.publicView.passwordLabel), {
      target: { value: 'wrong password' },
    });
    fireEvent.click(screen.getByRole('button', { name: en.publicView.submit }));
    await screen.findByText(en.publicView.invalidPassword);

    switchToPolish();

    expect(screen.getByText(pl.publicView.invalidPassword)).toBeTruthy();
  });
});
