// Helpers for showing why a stream stopped.

import type { StreamKind } from '../api/types';
import { formatDate, formatTime, t } from '../i18n/strings';

/** Poll offsets after the WHEP session ended, before the normal cycle. */
export const ENDED_POLL_OFFSETS_MS = [0, 300, 700, 1200, 2000, 3000, 4000, 5000];

/** For this long after a session ended, 'no_signal' is treated as no reason. */
export const NO_SIGNAL_GRACE_MS = 5000;

export function visibleReason(
  reason: string | null,
  endedAt: number | null,
  now: number,
): string | null {
  if (reason === 'no_signal' && endedAt !== null && now - endedAt < NO_SIGNAL_GRACE_MS) {
    return null;
  }
  return reason;
}

export function stopReasonText(reason: string | null, kind: StreamKind | null): string | null {
  switch (reason) {
    case 'device_stop':
    case 'panel_stop':
    case 'system_stop':
    case 'usb_grabber_lost':
    case 'device_error':
    case 'unpaired':
      return t.stopReason[reason];
    case 'no_signal':
      return kind === 'external' ? t.stopReason.no_signal_external : t.stopReason.no_signal;
    default:
      return null;
  }
}

/**
 * Time of day in the UI locale ("14:05", "2:05 PM"; with seconds on
 * request), the day and month before it when not today.
 */
function stamp(d: Date, now: Date, seconds: boolean): string {
  const time = formatTime(d, seconds);
  const sameDay =
    d.getFullYear() === now.getFullYear() &&
    d.getMonth() === now.getMonth() &&
    d.getDate() === now.getDate();
  return sameDay ? time : `${formatDate(d, { day: 'numeric', month: '2-digit' })} ${time}`;
}

/**
 * "<time> · waiting to resume…"; for no_signal "last data <time with
 * seconds> · waiting to resume…". Without a valid `at`, only the waiting
 * part.
 */
export function stopReasonDetail(
  at: string | null,
  now: Date = new Date(),
  reason: string | null = null,
): string {
  const waiting = t.stopReason.waiting;
  if (!at) return waiting;
  const d = new Date(at);
  if (Number.isNaN(d.getTime())) return waiting;
  if (reason === 'no_signal') {
    return `${t.stopReason.lastDataAt(stamp(d, now, true))} · ${waiting}`;
  }
  return `${stamp(d, now, false)} · ${waiting}`;
}

/** "last frame <time with seconds> · waiting to resume…" for a frozen picture. */
export function frozenDetail(lastFrameAt: number, now: Date = new Date()): string {
  return `${t.stopReason.lastFrameAt(stamp(new Date(lastFrameAt), now, true))} · ${t.stopReason.waiting}`;
}

/** Runs poll at each ENDED_POLL_OFFSETS_MS offset; returns a canceller. */
export function scheduleEndedPolls(poll: () => void): () => void {
  const timers = ENDED_POLL_OFFSETS_MS.map((ms) => window.setTimeout(poll, ms));
  return () => timers.forEach((id) => window.clearTimeout(id));
}
