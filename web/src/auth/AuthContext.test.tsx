import { fireEvent, render, screen } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { AuthProvider, useAuth } from './AuthContext';

let configBody: Record<string, unknown> = {};
let meBodies: Record<string, unknown>[] = [];

function Probe() {
  const { ready, emailEnabled } = useAuth();
  return ready ? <span>email:{String(emailEnabled)}</span> : null;
}

beforeEach(() => {
  sessionStorage.clear();
  // No issuer: no UserManager is built and no session is restored.
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url === '/api/v1/config') {
        return new Response(JSON.stringify({ issuer: '', client_id: '', ...configBody }), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        });
      }
      if (url === '/api/v1/me' && meBodies.length > 0) {
        return new Response(JSON.stringify(meBodies.shift()), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        });
      }
      return new Response('{}', { status: 404 });
    }),
  );
});

afterEach(() => {
  vi.unstubAllGlobals();
});

describe('AuthProvider emailEnabled', () => {
  it.each([
    ['false', { email_enabled: false }, 'email:false'],
    ['true', { email_enabled: true }, 'email:true'],
    ['missing', {}, 'email:true'],
  ])('follows email_enabled from /api/v1/config (%s)', async (_name, body, want) => {
    configBody = body;
    render(
      <AuthProvider>
        <Probe />
      </AuthProvider>,
    );
    expect(await screen.findByText(want)).toBeTruthy();
  });
});

function SessionProbe() {
  const { ready, session, refreshMe } = useAuth();
  if (!ready) return null;
  return (
    <>
      <span>{session ? `admin:${session.isAdmin} link:${session.publicLinkAdmin}` : 'no session'}</span>
      <button onClick={() => void refreshMe()}>refresh</button>
    </>
  );
}

describe('AuthProvider refreshMe', () => {
  it('takes roles from a new read of /me and keeps the session when it fails', async () => {
    sessionStorage.setItem('rdeststream.devToken', 'admin-token');
    meBodies = [
      { sub: 'admin', is_admin: true, public_link_admin: false, teams: [] },
      { sub: 'admin', is_admin: true, public_link_admin: true, teams: [] },
    ];
    render(
      <AuthProvider>
        <SessionProbe />
      </AuthProvider>,
    );
    expect(await screen.findByText('admin:true link:false')).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'refresh' }));
    expect(await screen.findByText('admin:true link:true')).toBeTruthy();
    // The next /me answers 404: the session stays.
    fireEvent.click(screen.getByRole('button', { name: 'refresh' }));
    await new Promise((r) => setTimeout(r, 20));
    expect(screen.getByText('admin:true link:true')).toBeTruthy();
  });
});
