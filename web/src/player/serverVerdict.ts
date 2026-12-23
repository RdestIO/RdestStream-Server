// The server's view of a live stream: the player keeps playing while its own
// media watchdog sees progress, but the server's liveness rule may already
// know the publisher went silent (a dead publisher session MediaMTX still
// holds). Two counted `online: false` answers with no `online: true` between
// them end the live state. Answers that are not folded (503, failed polls,
// the embed's reasonless `online: false`, 429 waits) do not reset the streak.

/**
 * `online: false` is ignored this soon after `onConnected`: the server's
 * liveness sample may still describe the silence before the (re)connect.
 */
export const SERVER_VERDICT_GRACE_MS = 3000;

export interface VerdictState {
  /** When the player reached the live state (ms). */
  connectedAt: number;
  /** Counted `online: false` answers since the last `online: true`. */
  offlineStreak: number;
}

/** Folds one `online` answer; `now` is when the request was issued. */
export function foldVerdict(
  s: VerdictState,
  online: boolean,
  now: number,
): { state: VerdictState; stalled: boolean } {
  if (online) {
    return { state: { ...s, offlineStreak: 0 }, stalled: false };
  }
  if (now < s.connectedAt + SERVER_VERDICT_GRACE_MS) {
    return { state: s, stalled: false };
  }
  const offlineStreak = s.offlineStreak + 1;
  return { state: { ...s, offlineStreak }, stalled: offlineStreak >= 2 };
}
