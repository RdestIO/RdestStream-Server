import { render, screen, within } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import type { OrgInvite, TeamSummary } from '../api/types';
import { t } from '../i18n/strings';
import TeamsPage from './TeamsPage';

const api = vi.hoisted(() => ({
  teams: vi.fn<() => Promise<{ teams: TeamSummary[] }>>(),
  listInvites: vi.fn<() => Promise<{ invites: OrgInvite[] }>>(),
  createInvite: vi.fn<() => Promise<OrgInvite>>(),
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

const pending: OrgInvite = {
  id: 'aaaaaaaa-0000-0000-0000-000000000001',
  note: 'Company X',
  status: 'pending',
  token: 'AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA',
  created_by: '1000000001',
  created_by_name: 'Admin One',
  created_at: '2026-12-20T10:00:00Z',
  expires_at: '2026-12-21T10:00:00Z',
  used_at: null,
  used_by_sub: '',
  team: null,
};

beforeEach(() => {
  auth.emailEnabled = true;
  api.teams.mockResolvedValue({ teams: [] });
  api.listInvites.mockResolvedValue({ invites: [pending] });
  api.createInvite.mockReset();
});

function renderPage() {
  render(
    <MemoryRouter>
      <TeamsPage />
    </MemoryRouter>,
  );
}

describe('TeamsPage organization invites', () => {
  // Invite links send no e-mail: the button stays without SMTP.
  it('enables creating invites when e-mail is off', async () => {
    auth.emailEnabled = false;
    renderPage();
    const button = screen.getByRole<HTMLButtonElement>('button', { name: t.teams.invites.button });
    expect(button.disabled).toBe(false);
    expect(screen.queryByText(t.common.emailUnavailable)).toBeNull();
    expect(await screen.findByText('Company X')).toBeTruthy();
  });

  it('says why the link of a pending invite cannot be copied', async () => {
    api.listInvites.mockResolvedValue({ invites: [{ ...pending, token: '' }] });
    renderPage();
    const row = (await screen.findByText('Company X')).closest('li')!;
    expect(within(row).queryByRole('button', { name: t.teams.invites.copyLink })).toBeNull();
    expect(within(row).getByText(t.teams.invites.linkUnreadable)).toBeTruthy();
    expect(within(row).getByRole('button', { name: t.teams.invites.revoke })).toBeTruthy();
  });
});
