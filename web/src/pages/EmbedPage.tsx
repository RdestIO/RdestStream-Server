import { useEffect, useRef, useState } from 'react';
import { useParams, useSearchParams } from 'react-router-dom';
import { ApiError, publicRestreamPlayback, publicRestreamStatus } from '../api/client';
import type { PublicRestreamPlayback, StreamKind } from '../api/types';
import { t } from '../i18n/strings';
import {
  ENDED_POLL_OFFSETS_MS,
  NO_SIGNAL_GRACE_MS,
  frozenDetail,
  scheduleEndedPolls,
  stopReasonDetail,
  stopReasonText,
  visibleReason,
} from '../player/stopReason';
import { foldVerdict } from '../player/serverVerdict';
import type { VerdictState } from '../player/serverVerdict';
import { startWhep, WhepError } from '../player/whep';
import type { WhepSession } from '../player/whep';
import { STALL_FIRST_POLL_MS, startStallWatchdog } from '../player/watchdog';
import type { WatchdogHandle } from '../player/watchdog';

/** Delay before a redial after an error. */
const RETRY_MS = 5_000;
/** Status poll cadence for the first OFFLINE_FAST_WINDOW_MS offline. */
const OFFLINE_POLL_FAST_MS = 5_000;
/** Status poll cadence after that. */
const OFFLINE_POLL_SLOW_MS = 15_000;
const OFFLINE_FAST_WINDOW_MS = 60_000;
/** Status poll cadence while live (server verdict). */
const LIVE_POLL_MS = 3_000;
/**
 * Delay of the poll confirming a first counted `online: false` while live:
 * long enough for the server to take a newer liveness sample (every 1 s).
 */
const LIVE_CONFIRM_POLL_MS = 1_500;
/** Status poll delays are spread by ±this fraction. */
const POLL_JITTER = 0.2;
/** Refetch the playback token once less than this is left before expires_at. */
const TOKEN_REFRESH_MARGIN_MS = 30_000;
/**
 * Back-off after the token or status endpoint answers 429 (jittered for the
 * status poll). ApiError carries no response headers, so this mirrors the
 * server's fixed `Retry-After: 60`.
 */
const RATE_LIMIT_RETRY_MS = 60_000;
/** Back-off after MediaMTX refuses a freshly fetched token too (401/403 twice). */
const AUTH_REJECTED_RETRY_MS = 60_000;
/**
 * A status poll issued this soon after the WHEP session ended ignores
 * `online: true`: the server caches its liveness sample for 1 s
 * (`livenessSampleTTL`), so it may still describe the publisher that just
 * left. Same window as WatchPage.
 */
const STALE_ONLINE_AFTER_END_MS = 1000;

type EmbedStatus = 'connecting' | 'live' | 'offline' | 'inactive' | 'error';

/** ms spread uniformly by ±POLL_JITTER, so embeds behind one IP drift apart. */
const jittered = (ms: number) =>
  Math.round(ms * (1 - POLL_JITTER + Math.random() * 2 * POLL_JITTER));

/**
 * Standalone restream player for `/embed/:path?key=…`, meant to sit
 * in an <iframe> on any website. Rendered outside AuthProvider (App.tsx):
 * no panel header, no login, no sessionStorage, no Authorization header.
 * The only credential is the restream key, traded for a 5-minute live-only
 * WHEP token by POST /public/restream/{path}/playback.
 *
 * The token is cached and refetched only when it is about to expire, never
 * per dial: one website may embed many players behind one IP and the
 * server allows 60 token requests per minute per IP. A 404 from that
 * endpoint, or from the status endpoint outside the live state (bad link,
 * disabled, rotated key, deleted stream), is final: "inactive", no more
 * retries.
 *
 * Media flow follows WatchPage. While "offline" (WHEP 404, media stall,
 * server-reported stall, dropped connection, session ended by the server)
 * the player polls the cheap POST /public/restream/{path}/status
 * (600/min/IP, separate budget) instead of redialing WHEP, shows the stop
 * reason it reports, and dials a fresh peer connection once it reports
 * `online`. The poll runs every 5 s for the first 60 s offline, then every
 * 15 s, each delay ±20 %; a 429 waits 60 s ±20 %. The 60 s window runs from
 * the start of the offline period (a poll → dial → WHEP 404 bounce does not
 * restart it) and restarts at a session end. A freshly fetched token
 * reporting offline skips the dial. The first poll runs at once after a
 * WHEP 404 (unless that dial came from a poll reporting `online`) and after
 * a server-reported stall, after STALL_FIRST_POLL_MS (exact) after a
 * watchdog stall, one cadence step after a drop or an offline token, and on
 * ENDED_POLL_OFFSETS_MS (exact) after a session end.
 *
 * While "live" the status is polled every 3 s ±20 % for the server's
 * verdict (foldVerdict): two counted `online: false` answers with no
 * `online: true` between them end the session. The first one is confirmed
 * by a poll 1.5 s ±20 % later; any other answer keeps the 3 s cadence. Only
 * an `online: false` that carries a stop reason counts: the endpoint answers
 * `online: false` without one while MediaMTX is unreachable. Failed polls
 * (404 and 503 included) are skipped; a 429 waits 60 s ±20 %. None of these
 * resets the streak. While the page is hidden no live poll is scheduled;
 * on becoming visible it polls at once (a pending 429 back-off or confirm
 * delay is still waited out) and resumes the cadence.
 */
export default function EmbedPage() {
  const { path = '' } = useParams<{ path: string }>();
  const [params] = useSearchParams();
  // Keys are alphanumeric; trim a link pasted with stray whitespace.
  const key = (params.get('key') ?? '').trim();

  const [status, setStatus] = useState<EmbedStatus>(key ? 'connecting' : 'inactive');
  const [name, setName] = useState<string | null>(null);
  const videoRef = useRef<HTMLVideoElement>(null);

  // Why the stream is offline, from the last token or status response.
  const [stopInfo, setStopInfo] = useState<{
    reason: string | null;
    at: string | null;
  }>({ reason: null, at: null });
  // Stream kind from the last token or status response (no_signal text).
  const [kind, setKind] = useState<StreamKind | null>(null);
  // When this player saw the WHEP session end (publisher left); cleared once
  // a session is live again.
  const [endedAt, setEndedAt] = useState<number | null>(null);
  // Last-progress time of a picture the watchdog saw stall, shown until a
  // status answer gives a reason or reports the stream online.
  const [frozenAt, setFrozenAt] = useState<number | null>(null);
  // Re-render when the no_signal grace window after a session end runs out.
  const [, setGraceTick] = useState(0);
  useEffect(() => {
    if (endedAt === null) return;
    let timer: number | undefined;
    const check = () => {
      const left = endedAt + NO_SIGNAL_GRACE_MS - Date.now();
      if (left > 0) timer = window.setTimeout(check, left);
      else setGraceTick((n) => n + 1);
    };
    check();
    return () => window.clearTimeout(timer);
  }, [endedAt]);

  useEffect(() => {
    setEndedAt(null);
    setStopInfo({ reason: null, at: null });
    setFrozenAt(null);
    setKind(null);
    if (!path || !key) {
      setStatus('inactive');
      return;
    }
    let stopped = false;
    let whep: WhepSession | null = null;
    let watchdog: WatchdogHandle | null = null;
    let timer: number | undefined;
    let cancelEndedPolls: (() => void) | null = null;
    let creds: PublicRestreamPlayback | null = null;
    // True once a WHEP 401/403 made us drop a token; a second consecutive
    // 401/403 (on the fresh token) then backs off instead of refetching.
    let authRejected = false;
    // Bumped on every transition: a status poll resolving after it is dropped.
    let pollGen = 0;
    // Overlapping ended polls: an older response never overrides a newer one.
    let pollSeq = 0;
    let appliedSeq = 0;
    // The next dial is started by a poll that reported `online`; a WHEP 404
    // on it waits a full cycle (stale snapshot or online/404 mismatch).
    let redialedFromPoll = false;
    // Effect-local copy of `endedAt` for the stale-online check in pollStatus.
    let sessionEndedAt: number | null = null;
    // Start of the current offline period (poll cadence window); null until
    // the player first goes offline, and again once a session is live.
    let offlineSince: number | null = null;
    // Server verdict while live; null outside the live state. The live poll
    // has its own timer; bumping liveGen drops an answer still in flight.
    // liveTimer is undefined while the chain is parked (page hidden) or a
    // poll is in flight (liveInFlight); liveNotBefore is the earliest time
    // a poll resumed on becoming visible may run (429 back-off or confirm
    // delay; 0 otherwise).
    let verdict: VerdictState | null = null;
    let liveTimer: number | undefined;
    let liveGen = 0;
    let liveInFlight = false;
    let liveNotBefore = 0;

    // Next regular status poll delay at the current point of the offline period.
    const pollDelay = () => {
      const offlineFor = offlineSince === null ? 0 : Date.now() - offlineSince;
      return jittered(
        offlineFor < OFFLINE_FAST_WINDOW_MS ? OFFLINE_POLL_FAST_MS : OFFLINE_POLL_SLOW_MS,
      );
    };

    const clearTimers = () => {
      window.clearTimeout(timer);
      timer = undefined;
      cancelEndedPolls?.();
      cancelEndedPolls = null;
      pollGen += 1;
    };

    const stopLivePoll = () => {
      window.clearTimeout(liveTimer);
      liveTimer = undefined;
      liveGen += 1;
      liveInFlight = false;
      liveNotBefore = 0;
      verdict = null;
    };

    // Closing the session and stopping the watchdog suppress their remaining
    // callbacks (whep.ts ignores onDown/onEnded after close()), so whichever
    // of onDown / onEnded / onStall fires first owns the transition.
    const teardown = () => {
      clearTimers();
      stopLivePoll();
      watchdog?.stop();
      watchdog = null;
      whep?.close();
      whep = null;
      const video = videoRef.current;
      if (video) video.srcObject = null;
    };

    // Token or WHEP failure other than "publisher away": redial later.
    const retryLater = (delayMs = RETRY_MS) => {
      if (stopped) return;
      teardown();
      setStatus('error');
      timer = window.setTimeout(() => void connect(), delayMs);
    };

    const goInactive = () => {
      if (stopped) return;
      teardown();
      creds = null;
      setStatus('inactive');
    };

    // The publisher is away (WHEP 404, media stall, dropped connection):
    // poll the status endpoint and redial once it reports `online`. A null
    // firstPollMs waits one step of the regular cadence. `lastFrameAt`
    // (watchdog stall only) is the last-progress time of the picture.
    const enterOffline = (firstPollMs: number | null, lastFrameAt: number | null = null) => {
      if (stopped) return;
      teardown();
      offlineSince ??= Date.now();
      setFrozenAt(lastFrameAt);
      setStatus('offline');
      const delay = firstPollMs ?? pollDelay();
      if (delay === 0) void pollStatus(true);
      else timer = window.setTimeout(() => void pollStatus(true), delay);
    };

    // The server ended the session (receiver transport closed). The stop
    // reason usually lands on the server a moment later, so poll densely
    // first; the regular cycle starts from the last offset.
    const enterEnded = () => {
      if (stopped) return;
      teardown();
      sessionEndedAt = Date.now();
      offlineSince = sessionEndedAt;
      setEndedAt(sessionEndedAt);
      setFrozenAt(null);
      setStatus('offline');
      let calls = 0;
      cancelEndedPolls = scheduleEndedPolls(() => {
        calls += 1;
        void pollStatus(calls === ENDED_POLL_OFFSETS_MS.length);
      });
    };

    // `chain` schedules the next regular poll; ended-poll offsets other than
    // the last one leave that to the schedule.
    const pollStatus = async (chain: boolean) => {
      if (stopped) return;
      const gen = pollGen;
      const seq = ++pollSeq;
      const staleOnline =
        sessionEndedAt !== null &&
        Date.now() - sessionEndedAt < STALE_ONLINE_AFTER_END_MS;
      try {
        const res = await publicRestreamStatus(path, key);
        if (stopped || gen !== pollGen) return;
        // A stale `online` keeps the previous stopInfo and lets the burst go on.
        if (!(res.online && staleOnline) && seq > appliedSeq) {
          appliedSeq = seq;
          setStopInfo({ reason: res.stop_reason, at: res.stop_reason_at });
          setKind(res.kind);
          if (res.online || res.stop_reason !== null) setFrozenAt(null);
          if (res.online) {
            clearTimers();
            redialedFromPoll = true;
            setStatus('connecting');
            void connect();
            return;
          }
        }
      } catch (err) {
        if (stopped || gen !== pollGen) return;
        if (err instanceof ApiError && err.status === 404) {
          goInactive();
          return;
        }
        if (err instanceof ApiError && err.status === 429) {
          // Over the per-IP status budget: drop the rest of any burst, stay
          // offline and honour Retry-After.
          clearTimers();
          timer = window.setTimeout(
            () => void pollStatus(true),
            jittered(RATE_LIMIT_RETRY_MS),
          );
          return;
        }
        // Transient poll failure: keep waiting.
      }
      if (chain) {
        timer = window.setTimeout(() => void pollStatus(true), pollDelay());
      }
    };

    // Two counted `online: false` while live: the publisher went
    // silent though media may still look alive here. The status already has
    // the no_signal reason with the last-data time, so poll it at once. The
    // overlay stays neutral until then: the watchdog did not see the stall,
    // so it has no last-frame time.
    const pollLive = async () => {
      liveTimer = undefined;
      if (stopped || verdict === null || document.hidden) return;
      const gen = liveGen;
      const askedAt = Date.now();
      let next = jittered(LIVE_POLL_MS);
      // next is a floor a poll resumed on becoming visible still waits out.
      let floor = false;
      liveInFlight = true;
      try {
        const res = await publicRestreamStatus(path, key);
        if (stopped || gen !== liveGen || verdict === null) return;
        liveInFlight = false;
        // No reason with `online: false`: MediaMTX unreachable, no verdict.
        if (res.online || res.stop_reason !== null) {
          const folded = foldVerdict(verdict, res.online, askedAt);
          const firstCounted =
            !res.online && verdict.offlineStreak === 0 && folded.state.offlineStreak === 1;
          verdict = folded.state;
          if (folded.stalled) {
            setStopInfo({ reason: null, at: null });
            enterOffline(0);
            return;
          }
          if (firstCounted) {
            next = jittered(LIVE_CONFIRM_POLL_MS);
            floor = true;
          }
        }
      } catch (err) {
        if (stopped || gen !== liveGen) return;
        liveInFlight = false;
        if (err instanceof ApiError && err.status === 429) {
          next = jittered(RATE_LIMIT_RETRY_MS);
          floor = true;
        }
      }
      scheduleLive(next, floor);
    };

    // Arms the next live poll in delayMs, or parks the chain while the page
    // is hidden (onVisible resumes it, not before a floor delay is over).
    const scheduleLive = (delayMs: number, floor: boolean) => {
      liveNotBefore = floor ? Date.now() + delayMs : 0;
      liveTimer = document.hidden
        ? undefined
        : window.setTimeout(() => void pollLive(), delayMs);
    };

    // Back to visible while live: poll at once (or when the floor delay is
    // over) unless a poll is in flight, replacing any pending timer.
    const onVisible = () => {
      if (stopped || document.hidden || verdict === null || liveInFlight) return;
      window.clearTimeout(liveTimer);
      const wait = liveNotBefore - Date.now();
      if (wait > 0) {
        liveTimer = window.setTimeout(() => void pollLive(), wait);
      } else {
        void pollLive();
      }
    };

    // `fresh`: fetched by this call, so its `online` is current (a cached
    // token's `online` may be minutes old).
    const credentials = async (): Promise<{
      c: PublicRestreamPlayback;
      fresh: boolean;
    }> => {
      if (
        creds &&
        Date.parse(creds.expires_at) - Date.now() > TOKEN_REFRESH_MARGIN_MS
      ) {
        return { c: creds, fresh: false };
      }
      const fresh = await publicRestreamPlayback(path, key);
      creds = fresh;
      if (!stopped) {
        setName(fresh.name);
        document.title = fresh.name;
        setStopInfo({ reason: fresh.stop_reason, at: fresh.stop_reason_at });
        setKind(fresh.kind);
      }
      return { c: fresh, fresh: true };
    };

    const connect = async () => {
      if (stopped) return;
      setFrozenAt(null);
      const fromPoll = redialedFromPoll;
      redialedFromPoll = false;
      let c: PublicRestreamPlayback;
      let fresh: boolean;
      try {
        ({ c, fresh } = await credentials());
      } catch (err) {
        if (stopped) return;
        if (err instanceof ApiError && err.status === 404) {
          goInactive();
          return;
        }
        if (err instanceof ApiError && err.status === 429) {
          // Rate-limited (60 token requests / min / IP): honour Retry-After.
          retryLater(RATE_LIMIT_RETRY_MS);
          return;
        }
        retryLater();
        return;
      }
      if (stopped) return;
      // The publisher is away: go offline (with the token's stop reason)
      // without dialing; the status poll redials once it reports `online`.
      if (fresh && !c.online) {
        enterOffline(null);
        return;
      }
      try {
        whep = await startWhep(c.whep_url, c.username, c.password, {
          onTrack: (stream) => {
            const video = videoRef.current;
            if (video && video.srcObject !== stream) video.srcObject = stream;
          },
          onConnected: () => {
            if (stopped) return;
            authRejected = false;
            sessionEndedAt = null;
            offlineSince = null;
            setEndedAt(null);
            setStopInfo({ reason: null, at: null });
            setFrozenAt(null);
            setStatus('live');
            // Every (re)connect (ICE recovery included) restarts the verdict
            // and its poll chain.
            stopLivePoll();
            verdict = { connectedAt: Date.now(), offlineStreak: 0 };
            scheduleLive(jittered(LIVE_POLL_MS), false);
            // A silent stall waits STALL_FIRST_POLL_MS before its first
            // poll: the 3 s watchdog is shorter than the server's 5 s
            // liveness window, so an earlier poll would still report the
            // silent path online.
            watchdog?.stop();
            watchdog = null;
            if (whep) {
              watchdog = startStallWatchdog({
                pc: whep.pc,
                video: videoRef.current,
                onStall: (lastProgressAt) =>
                  enterOffline(STALL_FIRST_POLL_MS, lastProgressAt),
              });
            }
          },
          onDown: () => enterOffline(null),
          onEnded: enterEnded,
        });
        if (stopped) whep.close();
      } catch (err) {
        if (stopped) return;
        if (err instanceof WhepError && (err.status === 401 || err.status === 403)) {
          // MediaMTX refused the token (expired early, clock skew): drop it
          // so the next attempt fetches a fresh one; a 404 there means the
          // link is dead. Each fetched token is dropped once; if the fresh
          // one is refused as well, wait before fetching another so a
          // persistent refusal does not burn the per-IP token budget.
          creds = null;
          if (authRejected) {
            retryLater(AUTH_REJECTED_RETRY_MS);
            return;
          }
          authRejected = true;
          retryLater();
          return;
        }
        authRejected = false;
        if (err instanceof WhepError && err.status === 404) {
          enterOffline(fromPoll ? null : 0);
          return;
        }
        retryLater();
      }
    };

    void connect();
    document.addEventListener('visibilitychange', onVisible);
    return () => {
      stopped = true;
      document.removeEventListener('visibilitychange', onVisible);
      teardown();
    };
  }, [path, key]);

  const frozen = status === 'offline' && frozenAt !== null;
  const reason =
    status === 'offline' && !frozen
      ? visibleReason(stopInfo.reason, endedAt, Date.now())
      : null;
  const reasonText = stopReasonText(reason, kind);

  const overlayText =
    status === 'connecting'
      ? t.embed.connecting
      : status === 'offline'
        ? frozen
          ? t.stopReason.frozen
          : (reasonText ?? t.embed.offline)
        : status === 'inactive'
          ? t.embed.inactive
          : status === 'error'
            ? t.embed.error
            : null;

  return (
    <div
      className="embed-page"
      data-state={status}
      data-reason={reasonText !== null ? (reason ?? undefined) : undefined}
    >
      <video
        ref={videoRef}
        className="embed-video"
        autoPlay
        muted
        playsInline
        controls
      />
      {overlayText && (
        <div className="embed-overlay">
          {status === 'connecting' && (
            <span className="embed-spinner" aria-hidden="true" />
          )}
          {status === 'offline' && name && <p className="embed-name">{name}</p>}
          <p className="embed-text">{overlayText}</p>
          {frozen && frozenAt !== null ? (
            <p className="embed-text small">{frozenDetail(frozenAt)}</p>
          ) : (
            reasonText !== null && (
              <p className="embed-text small">
                {stopReasonDetail(stopInfo.at, undefined, reason)}
              </p>
            )
          )}
        </div>
      )}
    </div>
  );
}
