import { render, screen, within } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';
import type { AppStats } from '../api/types';
import { setLanguage, t } from '../i18n/strings';
import AppStatsPage from './AppStatsPage';

const api = vi.hoisted(() => ({
  adminAppStats: vi.fn<() => Promise<AppStats>>(),
}));

vi.mock('../api/client', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../api/client')>()),
  api,
}));

vi.mock('../components/AppHeader', () => ({ default: () => null }));

const stats: AppStats = {
  days: 30,
  since: '2026-11-22',
  collecting_since: '2026-11-01',
  totals: {
    active_installs: 8,
    paired_installs: 8,
    streaming_installs: 4,
    active_teams: 2,
    active_streams: 3,
    sessions: 12,
    stream_seconds: 7200,
    median_session_seconds: 600,
  },
  per_day: [{ day: '2026-12-20', active_installs: 8, sessions: 12, stream_seconds: 7200 }],
  versions: [{ app_version: '1.14.0', app_version_code: 46, installs: 8 }],
  versions_per_day: [{ day: '2026-12-20', app_version: '1.14.0', installs: 8 }],
  android: [{ sdk: 34, release: '14', installs: 8 }],
  // The server's bucket of the models past the 15th comes last as "other".
  models: [
    { model: 'Pixel 8', installs: 5 },
    { model: 'other', installs: 3 },
  ],
  downloads: [],
  protocols: [{ protocol: 'rtsps', sessions: 12 }],
  stream_kinds: [{ kind: 'device', sessions: 12 }],
  sources: [{ source: 'screen', sessions: 12 }],
  local_recording: { yes: 0, no: 8, unknown: 0 },
  end_reasons: [{ reason: 'device_stop', sessions: 12 }],
  frequency: [{ bucket: '2-5', installs: 8 }],
};

/** Label of each model row; a dimmed row (the server's bucket) is marked "(dim)". */
async function modelRows(): Promise<string[]> {
  api.adminAppStats.mockResolvedValue(stats);
  render(<AppStatsPage />);
  const section = (await screen.findByRole('heading', { name: t.appStats.modelsTitle })).closest('section')!;
  return within(section)
    .getAllByRole('listitem')
    .map(
      (li) =>
        (li.querySelector('.hbar-label')!.textContent ?? '') +
        (li.classList.contains('dim') ? ' (dim)' : ''),
    );
}

describe('AppStatsPage models', () => {
  it('labels the server bucket of the other models in English', async () => {
    expect(await modelRows()).toEqual(['Pixel 8', 'other (dim)']);
  });

  it('labels it in Polish', async () => {
    setLanguage('pl');
    expect(await modelRows()).toEqual(['Pixel 8', 'inne (dim)']);
  });
});
