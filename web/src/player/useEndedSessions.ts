// Page-level bookkeeping for grid tiles whose WHEP session the server ended:
// when each stream's session ended, one ended-poll burst per page, a re-render
// when a no_signal grace window runs out, and a guard against a stale
// `online: true` in the lists fetched right after the end.

import { useCallback, useEffect, useRef, useState } from 'react';
import type { ViewStreamInfo } from '../api/types';
import { NO_SIGNAL_GRACE_MS, scheduleEndedPolls } from './stopReason';

/**
 * A list requested before or this soon after a tile's session ended may still
 * report that stream `online`: the server caches its liveness sample for 1 s
 * (`livenessSampleTTL`). Same window as WatchPage.
 */
const STALE_ONLINE_AFTER_END_MS = 1000;

export interface EndedSessions {
  /** Stream id → when its tile saw the server end the WHEP session. */
  endedAt: ReadonlyMap<string, number>;
  /** Records the end and (re)starts the page's single ended-poll burst. */
  sessionEnded(id: string, poll: () => void): void;
  /** The stream's tile is live again: forget its end. */
  sessionLive(id: string): void;
  /**
   * Returns `next` (a list requested at `issuedAt`) with every stream that
   * the request may have seen before its session ended, and that it reports
   * online, kept offline with the stop fields it has in `prev`. Pure.
   */
  reconcile(
    prev: readonly ViewStreamInfo[] | undefined,
    next: ViewStreamInfo[],
    issuedAt: number,
  ): ViewStreamInfo[];
  /** Cancels the burst and forgets every end. */
  reset(): void;
}

export function useEndedSessions(): EndedSessions {
  // The ref is the source of truth for reconcile (read when a response is
  // applied); the state mirrors it for rendering.
  const endedRef = useRef<ReadonlyMap<string, number>>(new Map());
  const [endedAt, setEndedAt] = useState(endedRef.current);
  const cancelBurstRef = useRef<(() => void) | null>(null);

  const commit = useCallback((next: ReadonlyMap<string, number>) => {
    endedRef.current = next;
    setEndedAt(next);
  }, []);

  const cancelBurst = useCallback(() => {
    cancelBurstRef.current?.();
    cancelBurstRef.current = null;
  }, []);

  const sessionEnded = useCallback(
    (id: string, poll: () => void) => {
      commit(new Map(endedRef.current).set(id, Date.now()));
      cancelBurst();
      cancelBurstRef.current = scheduleEndedPolls(poll);
    },
    [commit, cancelBurst],
  );

  const sessionLive = useCallback(
    (id: string) => {
      if (!endedRef.current.has(id)) return;
      const next = new Map(endedRef.current);
      next.delete(id);
      commit(next);
    },
    [commit],
  );

  const reset = useCallback(() => {
    cancelBurst();
    if (endedRef.current.size > 0) commit(new Map());
  }, [commit, cancelBurst]);

  const reconcile = useCallback(
    (
      prev: readonly ViewStreamInfo[] | undefined,
      next: ViewStreamInfo[],
      issuedAt: number,
    ): ViewStreamInfo[] => {
      const ended = endedRef.current;
      if (ended.size === 0) return next;
      return next.map((s) => {
        const at = ended.get(s.id);
        if (!s.online || at === undefined || issuedAt >= at + STALE_ONLINE_AFTER_END_MS) {
          return s;
        }
        const old = prev?.find((p) => p.id === s.id);
        return {
          ...s,
          online: false,
          stop_reason: old?.stop_reason ?? null,
          stop_reason_at: old?.stop_reason_at ?? null,
        };
      });
    },
    [],
  );

  // Re-render when the earliest grace window still running passes; the tick
  // re-arms the timer for the next one.
  const [graceTick, setGraceTick] = useState(0);
  useEffect(() => {
    const now = Date.now();
    let due = Infinity;
    for (const at of endedAt.values()) {
      const end = at + NO_SIGNAL_GRACE_MS;
      if (end > now && end < due) due = end;
    }
    if (due === Infinity) return;
    const timer = window.setTimeout(() => setGraceTick((n) => n + 1), due - now);
    return () => window.clearTimeout(timer);
  }, [endedAt, graceTick]);

  useEffect(() => cancelBurst, [cancelBurst]);

  return { endedAt, sessionEnded, sessionLive, reconcile, reset };
}
