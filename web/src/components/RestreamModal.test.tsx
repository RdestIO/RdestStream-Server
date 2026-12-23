import { render, screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';
import type { RestreamInfo } from '../api/types';
import { t } from '../i18n/strings';
import RestreamModal from './RestreamModal';

const api = vi.hoisted(() => ({
  getRestream: vi.fn<() => Promise<RestreamInfo>>(),
}));

vi.mock('../api/client', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../api/client')>()),
  api,
}));

const KEY = 'AbCdEfGhIjKlMnOpQrStUvWx';
const SRT = `srt://stream.example.com:8890?streamid=read:s-7f3a2b:restream:${KEY}`;
const RTMP = `rtmp://stream.example.com:1935/s-7f3a2b?user=restream&pass=${KEY}`;

function info(over: Partial<RestreamInfo>): RestreamInfo {
  return {
    enabled: true,
    path: 's-7f3a2b',
    username: 'restream',
    key: KEY,
    rtsp_url: `rtsp://restream:${KEY}@stream.example.com:8554/s-7f3a2b`,
    rtsps_url: '',
    whep_url: 'https://rtc.example.com/s-7f3a2b/whep',
    srt_url: SRT,
    rtmp_url: RTMP,
    ...over,
  };
}

async function open(body: RestreamInfo) {
  api.getRestream.mockResolvedValue(body);
  render(<RestreamModal scope="admin" streamId="1e8e7c3a" streamName="Checkout 1" onClose={() => {}} />);
  await screen.findByText(t.restream.rtspLabel);
}

describe('RestreamModal', () => {
  it('lists RTSPS before RTSP', async () => {
    await open(info({ rtsps_url: `rtsps://restream:${KEY}@stream.example.com:8322/s-7f3a2b` }));
    const rtsps = screen.getByText(t.restream.rtspsLabel);
    const rtsp = screen.getByText(t.restream.rtspLabel);
    expect(rtsps.compareDocumentPosition(rtsp) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  });

  it('omits the SRT and RTMP fields the instance does not serve', async () => {
    await open(info({ srt_url: '', rtmp_url: '' }));
    expect(screen.queryByText(t.restream.srtLabel)).toBeNull();
    expect(screen.queryByText(t.restream.rtmpLabel)).toBeNull();
    expect(screen.getByText(t.restream.whepLabel)).toBeTruthy();
  });

  it('shows the SRT and RTMP addresses when present', async () => {
    await open(info({}));
    expect(screen.getByText(t.restream.srtLabel)).toBeTruthy();
    expect(screen.getByText(SRT)).toBeTruthy();
    expect(screen.getByText(t.restream.rtmpLabel)).toBeTruthy();
    expect(screen.getByText(RTMP)).toBeTruthy();
  });
});
