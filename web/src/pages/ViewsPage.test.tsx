import { act, render, screen, waitFor, within } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import type { PublicViewLinkState, ViewDetail, ViewerStream } from '../api/types';
import { pl } from '../i18n/pl';
import { setLanguage, t, useLanguage } from '../i18n/strings';
import ViewsPage, { PublicLinkModal, ViewEditorModal } from './ViewsPage';

const api = vi.hoisted(() => ({
  streams: vi.fn<() => Promise<{ streams: ViewerStream[] }>>(),
  viewDetail: vi.fn<() => Promise<ViewDetail>>(),
  viewPublicState: vi.fn<() => Promise<PublicViewLinkState>>(),
  views: vi.fn<() => Promise<{ views: []; shared: [] }>>(),
}));

vi.mock('../api/client', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../api/client')>()),
  api,
}));

const auth = vi.hoisted(() => ({
  isAdmin: false,
  publicLinkAdmin: false,
  refreshMe: vi.fn<() => Promise<void>>(),
}));

vi.mock('../auth/AuthContext', () => ({
  useAuth: () => ({
    session: {
      token: 'x',
      isAdmin: auth.isAdmin,
      publicLinkAdmin: auth.publicLinkAdmin,
      teams: [
        { id: 't1', name: 'Lead team', color: '', role: 'lead' },
        { id: 't2', name: 'Member team', color: '', role: 'member' },
      ],
      mode: 'dev',
      displayName: null,
    },
    logout: () => {},
    emailEnabled: true,
    refreshMe: auth.refreshMe,
  }),
}));

function stream(id: string, name: string, team: { id: string; name: string } | null): ViewerStream {
  return {
    id,
    name,
    path: 's-' + id,
    kind: 'device',
    comment: '',
    online: false,
    stop_reason: null,
    stop_reason_at: null,
    device: null,
    team: team && { ...team, color: '' },
  } as ViewerStream;
}

beforeEach(() => {
  auth.isAdmin = false;
  auth.publicLinkAdmin = false;
  api.streams.mockResolvedValue({
    streams: [
      stream('a', 'Lead camera', { id: 't1', name: 'Lead team' }),
      stream('b', 'Member camera', { id: 't2', name: 'Member team' }),
      stream('c', 'Teamless camera', null),
    ],
  });
  api.viewDetail.mockResolvedValue({
    id: 'v1',
    name: 'Wall',
    editable: true,
    owner_name: '',
    streams: ['a', 'b', 'c'].map((id) => ({
      id,
      name: id,
      online: false,
      stop_reason: null,
      stop_reason_at: null,
      accessible: true,
    })),
  });
  api.viewPublicState.mockResolvedValue({ published: false, slug: '', url: '' });
  api.views.mockResolvedValue({ views: [], shared: [] });
  auth.refreshMe.mockReset();
  auth.refreshMe.mockResolvedValue();
});

describe('ViewsPage', () => {
  // The marks below follow public_link_admin from /me, which a directory
  // sync since the sign-in can have changed.
  it('reads /me again when it opens', async () => {
    render(
      <MemoryRouter>
        <ViewsPage />
      </MemoryRouter>,
    );
    await waitFor(() => expect(auth.refreshMe).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(api.views).toHaveBeenCalled());
  });
});

describe('streams a public link will not show', () => {
  it('are marked in the view editor for a lead', async () => {
    render(<ViewEditorModal view={null} onDone={() => {}} onClose={() => {}} />);
    const lead = (await screen.findByText('Lead camera')).closest('label')!;
    expect(within(lead).queryByText(t.views.notInPublicLink)).toBeNull();
    for (const name of ['Member camera', 'Teamless camera']) {
      const row = screen.getByText(name).closest('label')!;
      expect(within(row).getByText(t.views.notInPublicLink).getAttribute('title')).toBe(
        t.views.notInPublicLinkHint,
      );
    }
  });

  it('are not marked for an admin', async () => {
    auth.isAdmin = true;
    auth.publicLinkAdmin = true;
    render(<ViewEditorModal view={null} onDone={() => {}} onClose={() => {}} />);
    await screen.findByText('Member camera');
    expect(screen.queryByText(t.views.notInPublicLink)).toBeNull();
  });

  it('are marked for an admin the server does not record as one', async () => {
    auth.isAdmin = true;
    render(<ViewEditorModal view={null} onDone={() => {}} onClose={() => {}} />);
    await screen.findByText('Lead camera');
    expect(screen.getAllByText(t.views.notInPublicLink)).toHaveLength(2);
  });

  it('are named in the publish dialog', async () => {
    render(
      <PublicLinkModal
        view={{ id: 'v1', name: 'Wall', stream_count: 3, created_at: '2026-12-01T10:00:00Z' }}
        onClose={() => {}}
      />,
    );
    expect(
      await screen.findByText(t.views.publicLinkHiddenStreams(['Member camera', 'Teamless camera'])),
    ).toBeTruthy();
  });

  it('include streams the owner cannot see', async () => {
    const detail = await api.viewDetail();
    api.viewDetail.mockResolvedValue({
      ...detail,
      streams: [
        ...detail.streams,
        { id: 'd', name: '', online: false, stop_reason: null, stop_reason_at: null, accessible: false },
      ],
    });
    render(
      <PublicLinkModal
        view={{ id: 'v1', name: 'Wall', stream_count: 4, created_at: '2026-12-01T10:00:00Z' }}
        onClose={() => {}}
      />,
    );
    expect(
      await screen.findByText(
        t.views.publicLinkHiddenStreams(['Member camera', 'Teamless camera', t.viewGrid.unavailableName]),
      ),
    ).toBeTruthy();
  });

  // As in App.tsx: a language change re-renders the dialog in place.
  it('name a stream the owner cannot see in the language shown', async () => {
    const detail = await api.viewDetail();
    api.viewDetail.mockResolvedValue({
      ...detail,
      streams: [
        ...detail.streams,
        { id: 'd', name: '', online: false, stop_reason: null, stop_reason_at: null, accessible: false },
      ],
    });
    function Page() {
      useLanguage();
      return (
        <PublicLinkModal
          view={{ id: 'v1', name: 'Wall', stream_count: 4, created_at: '2026-12-01T10:00:00Z' }}
          onClose={() => {}}
        />
      );
    }
    render(<Page />);
    await screen.findByText(
      t.views.publicLinkHiddenStreams(['Member camera', 'Teamless camera', t.viewGrid.unavailableName]),
    );

    act(() => setLanguage('pl'));

    expect(
      screen.getByText(
        pl.views.publicLinkHiddenStreams(['Member camera', 'Teamless camera', pl.viewGrid.unavailableName]),
      ),
    ).toBeTruthy();
  });
});
