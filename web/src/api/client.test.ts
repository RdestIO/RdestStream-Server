import { afterEach, describe, expect, it, vi } from 'vitest';
import { api, recordingMediaUrl } from './client';
import type { Recording } from './types';

const server: Recording = {
  source: 'server',
  start: '2026-12-16T09:00:00.123456Z',
  end: '2026-12-16T09:42:00Z',
  duration_seconds: 2400.016666666,
  name: null,
  size_bytes: 1000,
  piece_count: 3,
  in_progress: false,
};

describe('recordingMediaUrl', () => {
  it('builds a whole-recording URL for server items', () => {
    const url = new URL(recordingMediaUrl('s1', server, 'tok'), 'http://panel');
    expect(url.pathname).toBe('/api/v1/streams/s1/recordings/media');
    expect(url.searchParams.get('start')).toBe(server.start);
    expect(url.searchParams.get('duration')).toBe('2400.016666666');
    expect(url.searchParams.get('whole')).toBe('1');
    expect(url.searchParams.get('token')).toBe('tok');

    const app: Recording = {
      source: 'app',
      id: 'u1',
      device_name: 'Pixel 8',
      start: '2026-12-16T08:00:00Z',
      duration_seconds: 600,
      name: null,
      size_bytes: 1234,
    };
    const appUrl = new URL(recordingMediaUrl('s1', app, 'tok'), 'http://panel');
    expect(appUrl.pathname).toBe('/api/v1/streams/s1/uploads/u1/media');
    expect(appUrl.searchParams.has('whole')).toBe(false);
    expect(appUrl.searchParams.get('token')).toBe('tok');
  });
});

describe('api.deleteRecording', () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it('sends the end the list showed', async () => {
    const fetchMock = vi.fn(async () => new Response(null, { status: 204 }));
    vi.stubGlobal('fetch', fetchMock);
    await api.deleteRecording('s1', server.start, server.end);
    const url = new URL(String((fetchMock.mock.calls[0] as unknown[])[0]), 'http://panel');
    expect(url.pathname).toBe('/api/v1/admin/streams/s1/recordings');
    expect(url.searchParams.get('start')).toBe(server.start);
    expect(url.searchParams.get('end')).toBe(server.end);
    expect((fetchMock.mock.calls[0] as unknown[])[1]).toMatchObject({ method: 'DELETE' });
  });
});
