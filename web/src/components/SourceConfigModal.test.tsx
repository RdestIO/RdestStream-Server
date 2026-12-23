import { render, screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import type { StreamBody } from '../api/types';
import { t } from '../i18n/strings';
import SourceConfigModal from './SourceConfigModal';

const RTMP = 'rtmp://stream.example.com:1935/s-7f3a2b?user=s-7f3a2b&pass=PASSWORD';
const SRT = 'srt://stream.example.com:8890?streamid=publish:s-7f3a2b:s-7f3a2b:PASSWORD';

function creds(over: Partial<StreamBody>): StreamBody {
  return {
    id: '1e8e7c3a-5b1f-4c2e-9a77-0d3b2f6a9c10',
    name: 'Checkout 1',
    path: 's-7f3a2b',
    kind: 'external',
    comment: '',
    rtsp_url: 'rtsp://s-7f3a2b:PASSWORD@stream.example.com:8554/s-7f3a2b',
    rtsps_url: '',
    whip_url: 'https://rtc.example.com/s-7f3a2b/whip',
    rtmp_url: RTMP,
    srt_url: SRT,
    publish_username: 's-7f3a2b',
    publish_password: 'PASSWORD',
    record_enabled: false,
    ...over,
  };
}

async function open(body: StreamBody) {
  render(
    <SourceConfigModal
      streamId={body.id}
      streamName={body.name}
      loadCredentials={() => Promise.resolve(body)}
      onClose={() => {}}
    />,
  );
  await screen.findByText(t.sourceConfig.rtspLabel);
}

const RTSPS = 'rtsps://s-7f3a2b:PASSWORD@stream.example.com:8322/s-7f3a2b';

function copyValue(label: string): string {
  return screen.getByText(label).closest('.copy-field')?.querySelector('code')?.textContent ?? '';
}

describe('SourceConfigModal', () => {
  it('builds the ffmpeg example on rtsps_url and lists RTSPS first', async () => {
    await open(creds({ rtsps_url: RTSPS }));
    expect(copyValue(t.sourceConfig.ffmpegLabel)).toContain(`"${RTSPS}"`);
    const rtsps = screen.getByText(t.sourceConfig.rtspsLabel);
    const rtsp = screen.getByText(t.sourceConfig.rtspLabel);
    expect(rtsps.compareDocumentPosition(rtsp) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(screen.getByText(t.sourceConfig.rtspPlainHint)).toBeTruthy();
  });

  it('falls back to rtsp_url without RTSPS', async () => {
    await open(creds({ rtsps_url: '' }));
    expect(copyValue(t.sourceConfig.ffmpegLabel)).toContain('"rtsp://s-7f3a2b:PASSWORD@stream.example.com:8554/s-7f3a2b"');
    expect(screen.queryByText(t.sourceConfig.rtspsLabel)).toBeNull();
    expect(screen.queryByText(t.sourceConfig.rtspPlainHint)).toBeNull();
  });

  it('omits the SRT and RTMP fields the instance does not serve', async () => {
    await open(creds({ rtmp_url: '', srt_url: '' }));
    expect(screen.queryByText(t.sourceConfig.srtLabel)).toBeNull();
    expect(screen.queryByText(t.sourceConfig.srtHint)).toBeNull();
    expect(screen.queryByText(t.sourceConfig.rtmpLabel)).toBeNull();
    expect(screen.getByText(t.sourceConfig.whipLabel)).toBeTruthy();
  });

  it('shows the SRT and RTMP addresses when present', async () => {
    await open(creds({}));
    expect(screen.getByText(t.sourceConfig.srtLabel)).toBeTruthy();
    expect(screen.getByText(t.sourceConfig.srtHint)).toBeTruthy();
    expect(screen.getByText(SRT)).toBeTruthy();
    expect(screen.getByText(t.sourceConfig.rtmpLabel)).toBeTruthy();
    expect(screen.getByText(RTMP)).toBeTruthy();
  });
});
