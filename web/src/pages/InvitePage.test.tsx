import { fireEvent, render, screen } from '@testing-library/react';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { ApiError } from '../api/client';
import type { AppConfig, InviteRegisterResponse, PublicInviteDetail } from '../api/types';
import { t } from '../i18n/strings';
import InvitePage from './InvitePage';

const client = vi.hoisted(() => ({
  publicInviteDetail: vi.fn<() => Promise<PublicInviteDetail>>(),
  publicInviteRegister: vi.fn<() => Promise<InviteRegisterResponse>>(),
  fetchConfig: vi.fn<() => Promise<AppConfig>>(),
}));

vi.mock('../api/client', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../api/client')>()),
  ...client,
}));

const TOKEN = 'AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA';
beforeEach(() => {
  client.publicInviteDetail.mockReset();
  client.publicInviteRegister.mockReset();
  client.fetchConfig.mockReset();
  client.fetchConfig.mockResolvedValue({ issuer: '', client_id: '', email_enabled: true });
});

function fillAndSubmit() {
  const s = t.invitePage;
  return (async () => {
    fireEvent.change(await screen.findByLabelText(s.displayNameLabel), { target: { value: 'Anna Lead' } });
    fireEvent.change(screen.getByLabelText(s.emailLabel), { target: { value: 'lead@example.com' } });
    fireEvent.change(screen.getByLabelText(s.passwordLabel), { target: { value: 'Secret123!' } });
    fireEvent.change(screen.getByLabelText(s.password2Label), { target: { value: 'Secret123!' } });
    fireEvent.change(screen.getByLabelText(s.teamNameLabel), { target: { value: 'Company X' } });
    fireEvent.click(screen.getByRole('button', { name: s.submit }));
  })();
}

const registered: InviteRegisterResponse = {
  email: 'lead@example.com',
  display_name: 'Anna Lead',
  team_id: 't1',
  team_name: 'Company X',
};

function renderPage() {
  render(
    <MemoryRouter initialEntries={[`/invite/${TOKEN}`]}>
      <Routes>
        <Route path="/invite/:token" element={<InvitePage />} />
      </Routes>
    </MemoryRouter>,
  );
}

describe('InvitePage success copy', () => {
  // Whether the login asks for a code depends on the login, not on
  // email_enabled: the copy is the same either way.
  for (const emailEnabled of [false, true]) {
    it(`gives the same sign-in copy with email_enabled ${emailEnabled}`, async () => {
      client.fetchConfig.mockResolvedValue({ issuer: '', client_id: '', email_enabled: emailEnabled });
      client.publicInviteDetail.mockResolvedValue({ expires_at: '2026-12-21T10:00:00Z' });
      client.publicInviteRegister.mockResolvedValue(registered);
      renderPage();
      await fillAndSubmit();
      expect(await screen.findByText(t.invitePage.successBody('lead@example.com'))).toBeTruthy();
    });
  }
});

describe('InvitePage attempt limit', () => {
  it('keeps the form and shows the limit message', async () => {
    client.publicInviteDetail.mockResolvedValue({ expires_at: '2026-12-21T10:00:00Z' });
    client.publicInviteRegister.mockRejectedValue(
      new ApiError(429, 'email_attempts_exhausted', 'this invite has had too many attempts'),
    );
    renderPage();
    const s = t.invitePage;
    fireEvent.change(await screen.findByLabelText(s.displayNameLabel), { target: { value: 'Anna Lead' } });
    fireEvent.change(screen.getByLabelText(s.emailLabel), { target: { value: 'lead@example.com' } });
    fireEvent.change(screen.getByLabelText(s.passwordLabel), { target: { value: 'Secret123!' } });
    fireEvent.change(screen.getByLabelText(s.password2Label), { target: { value: 'Secret123!' } });
    fireEvent.change(screen.getByLabelText(s.teamNameLabel), { target: { value: 'Company X' } });
    fireEvent.click(screen.getByRole('button', { name: s.submit }));
    expect(await screen.findByText(s.emailAttemptsExhausted)).toBeTruthy();
    expect(screen.getByRole('button', { name: s.submit })).toBeTruthy();
  });
});
