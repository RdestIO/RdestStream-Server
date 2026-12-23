import { describe, expect, it } from 'vitest';
import { pl } from '../i18n/pl';
import { setLanguage } from '../i18n/strings';
import { frozenDetail, stopReasonDetail } from './stopReason';

// 22 Dec 2026, 14:05:09 local time, and a minute later.
const at = new Date(2026, 11, 22, 14, 5, 9);
const now = new Date(2026, 11, 22, 14, 6, 9);

describe('stop reason details', () => {
  it('read in English', () => {
    expect(stopReasonDetail(at.toISOString(), now, 'no_signal')).toBe(
      'last data 2:05:09 PM · waiting to resume…',
    );
    expect(frozenDetail(at.getTime(), now)).toBe('last frame 2:05:09 PM · waiting to resume…');
  });

  it('take the time from the Polish dictionary', () => {
    setLanguage('pl');
    expect(stopReasonDetail(at.toISOString(), now, 'no_signal')).toBe(
      `${pl.stopReason.lastDataAt('14:05:09')} · ${pl.stopReason.waiting}`,
    );
    expect(frozenDetail(at.getTime(), now)).toBe(
      `${pl.stopReason.lastFrameAt('14:05:09')} · ${pl.stopReason.waiting}`,
    );
  });
});
