import { fireEvent, render, screen, within } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { ApiError } from '../api/client';
import type { LeadTeamDetail, ViewerStream } from '../api/types';
import { t } from '../i18n/strings';
import MyTeamsPage from './MyTeamsPage';

const api = vi.hoisted(() => ({
  leadTeamDetail: vi.fn<() => Promise<LeadTeamDetail>>(),
  streams: vi.fn<() => Promise<{ streams: ViewerStream[] }>>(),
  leadInviteUser: vi.fn<() => Promise<{ email: string; invite_sent: boolean; member_added: boolean }>>(),
  leadUnpairDevice: vi.fn<(teamId: string, streamId: string) => Promise<void>>(),
  leadCreateStream: vi.fn<() => Promise<never>>(),
}));

vi.mock('../api/client', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../api/client')>()),
  api,
}));

const auth = vi.hoisted(() => ({ emailEnabled: true }));

vi.mock('../auth/AuthContext', () => ({
  useAuth: () => ({
    session: {
      token: 'x',
      isAdmin: false,
      publicLinkAdmin: false,
      teams: [{ id: 't1', name: 'Team A', color: '', role: 'lead' }],
      mode: 'dev',
      displayName: null,
    },
    logout: () => {},
    emailEnabled: auth.emailEnabled,
  }),
}));

beforeEach(() => {
  auth.emailEnabled = true;
  api.leadTeamDetail.mockResolvedValue({
    team: { id: 't1', name: 'Team A', color: '', created_at: '2026-12-01T10:00:00Z' },
    members: [{ user_sub: 'lead-1', display_name: 'Lena Lead', role: 'lead', added_at: '2026-12-01T10:00:00Z', state: 'active' }],
  });
  api.streams.mockResolvedValue({ streams: [] });
  api.leadInviteUser.mockReset();
  api.leadUnpairDevice.mockReset();
  api.leadCreateStream.mockReset();
});

function renderPage() {
  render(
    <MemoryRouter>
      <MyTeamsPage />
    </MemoryRouter>,
  );
}

describe('MyTeamsPage invite button', () => {
  it('is disabled with the stated reason when e-mail is off', async () => {
    auth.emailEnabled = false;
    renderPage();
    const button = await screen.findByRole<HTMLButtonElement>('button', {
      name: t.myTeam.inviteNew,
      description: t.common.emailUnavailable,
    });
    expect(button.disabled).toBe(true);
    expect(button.title).toBe(t.common.emailUnavailable);
    const noteId = button.getAttribute('aria-describedby');
    expect(noteId && document.getElementById(noteId)?.textContent).toBe(t.common.emailUnavailable);
    expect(screen.getByText(t.common.emailUnavailable)).toBeTruthy();
  });

  it('is enabled when e-mail is on', async () => {
    renderPage();
    const button = await screen.findByRole<HTMLButtonElement>('button', { name: t.myTeam.inviteNew });
    expect(button.disabled).toBe(false);
    expect(screen.queryByText(t.common.emailUnavailable)).toBeNull();
  });

  it('shows the e-mail copy when the server refuses the invite', async () => {
    api.leadInviteUser.mockRejectedValue(new ApiError(503, 'email_unavailable', 'e-mail is not configured on this server'));
    renderPage();
    fireEvent.click(await screen.findByRole('button', { name: t.myTeam.inviteNew }));
    const dialog = screen.getByRole('dialog');
    fireEvent.change(within(dialog).getByLabelText(t.users.inviteEmailLabel), {
      target: { value: 'new@example.com' },
    });
    fireEvent.click(within(dialog).getByRole('button', { name: t.myTeam.inviteSubmit }));
    expect(await within(dialog).findByText(t.common.emailUnavailable)).toBeTruthy();
  });
});

function deviceStream(device: ViewerStream['device']): ViewerStream {
  return {
    id: 's1',
    name: 'Checkout 1',
    path: 's-aaa111',
    kind: 'device',
    comment: '',
    online: false,
    stop_reason: null,
    stop_reason_at: null,
    device,
    team: { id: 't1', name: 'Team A', color: '' },
  };
}

async function openStreamMenu() {
  const row = (await screen.findByText('s-aaa111')).closest('li') as HTMLElement;
  fireEvent.click(within(row).getByRole('button', { name: t.common.menuAria }));
  return within(row).getByRole('menuitem', { name: t.streams.menuUnpair }) as HTMLButtonElement;
}

describe('MyTeamsPage lead unpair', () => {
  it('unpairs the device of a team stream after confirmation', async () => {
    api.streams.mockResolvedValue({ streams: [deviceStream({ name: 'Pixel 8', last_seen_at: null })] });
    api.leadUnpairDevice.mockResolvedValue(undefined);
    renderPage();
    const item = await openStreamMenu();
    expect(item.disabled).toBe(false);
    fireEvent.click(item);
    const dialog = screen.getByRole('dialog');
    expect(within(dialog).getByText(t.streams.confirmUnpair('Pixel 8'))).toBeTruthy();
    fireEvent.click(within(dialog).getByRole('button', { name: t.streams.menuUnpair }));
    await vi.waitFor(() => expect(api.leadUnpairDevice).toHaveBeenCalledWith('t1', 's1'));
    await vi.waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
  });

  it('is disabled without a paired device', async () => {
    api.streams.mockResolvedValue({ streams: [deviceStream(null)] });
    renderPage();
    expect((await openStreamMenu()).disabled).toBe(true);
  });

  it('says the device is gone on 404 device_not_found', async () => {
    api.streams.mockResolvedValue({ streams: [deviceStream({ name: 'Pixel 8', last_seen_at: null })] });
    api.leadUnpairDevice.mockRejectedValue(new ApiError(404, 'device_not_found', 'stream has no paired device'));
    renderPage();
    fireEvent.click(await openStreamMenu());
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: t.streams.menuUnpair }));
    expect(await screen.findByText(t.myTeam.deviceGone)).toBeTruthy();
  });
});

describe('MyTeamsPage limits', () => {
  it('shows the stream limit message', async () => {
    api.leadCreateStream.mockRejectedValue(new ApiError(409, 'stream_limit_reached', 'the team has reached its stream limit'));
    renderPage();
    fireEvent.click(await screen.findByRole('button', { name: t.streams.newStream }));
    const dialog = screen.getByRole('dialog');
    fireEvent.change(within(dialog).getByLabelText(t.streams.newStreamLabel), { target: { value: 'Checkout 2' } });
    fireEvent.click(within(dialog).getByRole('button', { name: t.streams.create }));
    expect(await within(dialog).findByText(t.streams.streamLimitReached)).toBeTruthy();
  });

  it('shows the invite limit message', async () => {
    api.leadInviteUser.mockRejectedValue(new ApiError(429, 'rate_limited', 'too many invitations, try again later'));
    renderPage();
    fireEvent.click(await screen.findByRole('button', { name: t.myTeam.inviteNew }));
    const dialog = screen.getByRole('dialog');
    fireEvent.change(within(dialog).getByLabelText(t.users.inviteEmailLabel), { target: { value: 'new@example.com' } });
    fireEvent.click(within(dialog).getByRole('button', { name: t.myTeam.inviteSubmit }));
    expect(await within(dialog).findByText(t.myTeam.inviteRateLimited)).toBeTruthy();
  });
});
