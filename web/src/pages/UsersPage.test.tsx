import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { ApiError } from '../api/client';
import type { AdminUsersResponse } from '../api/types';
import { t } from '../i18n/strings';
import UsersPage from './UsersPage';

const api = vi.hoisted(() => ({
  adminUsers: vi.fn<() => Promise<AdminUsersResponse>>(),
  unlockUser: vi.fn<(sub: string) => Promise<void>>(),
  createUser: vi.fn<
    (body: { mode: string }) => Promise<{ sub: string; email: string; display_name: string; invite_sent: boolean }>
  >(),
}));

vi.mock('../api/client', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../api/client')>()),
  api,
}));

const auth = vi.hoisted(() => ({ emailEnabled: true }));

vi.mock('../auth/AuthContext', () => ({
  useAuth: () => ({
    session: { token: 'x', isAdmin: true, publicLinkAdmin: true, teams: [], mode: 'dev', displayName: null },
    logout: () => {},
    emailEnabled: auth.emailEnabled,
  }),
}));

beforeEach(() => {
  auth.emailEnabled = true;
  api.adminUsers.mockResolvedValue({
    users: [],
    total: 0,
    directory: { configured: true, degraded: false, last_sync_at: null },
  });
  api.createUser.mockReset();
  api.unlockUser.mockReset();
});

async function openInviteModal(): Promise<HTMLElement> {
  render(
    <MemoryRouter>
      <UsersPage />
    </MemoryRouter>,
  );
  fireEvent.click(await screen.findByRole('button', { name: t.users.invite }));
  return screen.getByRole('dialog');
}

describe('UsersPage invite modal', () => {
  it('disables the e-mail option and creates with a password when e-mail is off', async () => {
    auth.emailEnabled = false;
    api.createUser.mockResolvedValue({ sub: '1', email: 'new@example.com', display_name: '', invite_sent: false });
    const dialog = await openInviteModal();

    const invite = within(dialog).getByRole<HTMLInputElement>('radio', {
      name: t.users.inviteModeInvite,
      description: t.common.emailUnavailable,
    });
    expect(invite.disabled).toBe(true);
    expect(invite.checked).toBe(false);
    expect(within(dialog).getByRole<HTMLInputElement>('radio', { name: t.users.inviteModePassword }).checked).toBe(true);
    expect(within(dialog).getByText(t.common.emailUnavailable)).toBeTruthy();

    fireEvent.change(within(dialog).getByLabelText(t.users.inviteEmailLabel), {
      target: { value: 'new@example.com' },
    });
    fireEvent.change(within(dialog).getByLabelText(t.users.invitePasswordLabel), {
      target: { value: 'Looooong123!' },
    });
    fireEvent.click(within(dialog).getByRole('button', { name: t.users.inviteSubmit }));
    await waitFor(() => expect(api.createUser).toHaveBeenCalledTimes(1));
    expect(api.createUser.mock.calls[0][0].mode).toBe('password');
  });

  it('keeps the e-mail option as the default when e-mail is on', async () => {
    const dialog = await openInviteModal();
    const invite = within(dialog).getByRole<HTMLInputElement>('radio', { name: t.users.inviteModeInvite });
    expect(invite.disabled).toBe(false);
    expect(invite.checked).toBe(true);
    expect(within(dialog).queryByText(t.common.emailUnavailable)).toBeNull();
  });

  it('shows the e-mail copy when the server refuses the invite', async () => {
    api.createUser.mockRejectedValue(new ApiError(503, 'email_unavailable', 'e-mail is not configured on this server'));
    const dialog = await openInviteModal();
    fireEvent.change(within(dialog).getByLabelText(t.users.inviteEmailLabel), {
      target: { value: 'new@example.com' },
    });
    fireEvent.click(within(dialog).getByRole('button', { name: t.users.inviteSubmit }));
    expect(await within(dialog).findByText(t.common.emailUnavailable)).toBeTruthy();
  });
});

describe('UsersPage locked account', () => {
  it('marks a locked account and unlocks it from the row menu', async () => {
    const user = {
      sub: '2000000001',
      email: 'a@example.com',
      display_name: 'Anna',
      username: 'anna',
      state: 'active' as const,
      locked: true,
      is_admin: false,
      blocked: false,
      teams: [],
      synced_at: null,
    };
    api.adminUsers.mockResolvedValue({
      users: [user],
      total: 1,
      directory: { configured: true, degraded: false, last_sync_at: null },
    });
    api.unlockUser.mockResolvedValue(undefined);
    render(
      <MemoryRouter>
        <UsersPage />
      </MemoryRouter>,
    );
    expect(await screen.findByText(t.users.lockedBadge)).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: t.common.menuAria }));
    fireEvent.click(screen.getByRole('menuitem', { name: t.users.menuUnlock }));
    await waitFor(() => expect(api.unlockUser).toHaveBeenCalledWith('2000000001'));
  });

  it('explains a refused unlock of an account that is not locked', async () => {
    api.adminUsers.mockResolvedValue({
      users: [
        {
          sub: '2000000003',
          email: 'c@example.com',
          display_name: 'Celina',
          username: 'celina',
          state: 'active',
          locked: true,
          is_admin: false,
          blocked: false,
          teams: [],
          synced_at: null,
        },
      ],
      total: 1,
      directory: { configured: true, degraded: false, last_sync_at: null },
    });
    api.unlockUser.mockRejectedValue(
      new ApiError(409, 'user_not_locked', 'the account is not locked: it is deactivated'),
    );
    render(
      <MemoryRouter>
        <UsersPage />
      </MemoryRouter>,
    );
    await screen.findByText(t.users.lockedBadge);
    fireEvent.click(screen.getByRole('button', { name: t.common.menuAria }));
    fireEvent.click(screen.getByRole('menuitem', { name: t.users.menuUnlock }));
    expect(await screen.findByText(t.users.notLocked)).toBeTruthy();
  });

  it('offers no unlock for an account that is not locked', async () => {
    api.adminUsers.mockResolvedValue({
      users: [
        {
          sub: '2000000002',
          email: 'b@example.com',
          display_name: 'Ben',
          username: 'ben',
          state: 'active',
          locked: false,
          is_admin: false,
          blocked: false,
          teams: [],
          synced_at: null,
        },
      ],
      total: 1,
      directory: { configured: true, degraded: false, last_sync_at: null },
    });
    render(
      <MemoryRouter>
        <UsersPage />
      </MemoryRouter>,
    );
    fireEvent.click(await screen.findByRole('button', { name: t.common.menuAria }));
    expect(screen.queryByRole('menuitem', { name: t.users.menuUnlock })).toBeNull();
    expect(screen.queryByText(t.users.lockedBadge)).toBeNull();
  });
});
