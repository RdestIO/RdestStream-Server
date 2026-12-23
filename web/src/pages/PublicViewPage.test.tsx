import { fireEvent, render, screen } from '@testing-library/react';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { t } from '../i18n/strings';
import PublicViewPage from './PublicViewPage';

const VIEW = '/api/v1/public/views/wall-1';

/** The answer to the password check. */
let sessionResponse: () => Response;

beforeEach(() => {
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url === VIEW) {
        return new Response(JSON.stringify({ error: 'session_required' }), { status: 401 });
      }
      if (url === `${VIEW}/session` && init?.method === 'POST') return sessionResponse();
      return new Response(JSON.stringify({ error: 'not_found' }), { status: 404 });
    }),
  );
});

async function submitPassword() {
  render(
    <MemoryRouter initialEntries={['/p/wall-1']}>
      <Routes>
        <Route path="/p/:slug" element={<PublicViewPage />} />
      </Routes>
    </MemoryRouter>,
  );
  fireEvent.change(await screen.findByLabelText(t.publicView.passwordLabel), {
    target: { value: 'secret' },
  });
  fireEvent.click(screen.getByRole('button', { name: t.publicView.submit }));
}

describe('password check failing on the server side', () => {
  it('shows the server error for a 5xx with an error body', async () => {
    sessionResponse = () =>
      new Response(JSON.stringify({ error: 'internal', message: 'internal error' }), { status: 500 });
    await submitPassword();
    expect(await screen.findByText(t.common.serverError)).toBeTruthy();
    expect(screen.queryByText('internal error')).toBeNull();
  });

  it('shows the server error for a proxy page without a JSON body', async () => {
    sessionResponse = () => new Response('<html>Bad Gateway</html>', { status: 502 });
    await submitPassword();
    expect(await screen.findByText(t.common.serverError)).toBeTruthy();
    expect(screen.queryByText('HTTP 502')).toBeNull();
  });

  it('shows the server error for a 4xx without a JSON body', async () => {
    sessionResponse = () => new Response('<html>Request Entity Too Large</html>', { status: 413 });
    await submitPassword();
    expect(await screen.findByText(t.common.serverError)).toBeTruthy();
  });

  it('keeps the message of a 4xx the panel does not translate', async () => {
    sessionResponse = () =>
      new Response(JSON.stringify({ error: 'invalid_request', message: 'password too long' }), {
        status: 400,
      });
    await submitPassword();
    expect(await screen.findByText('password too long')).toBeTruthy();
  });
});
