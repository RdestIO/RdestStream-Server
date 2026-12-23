import { useEffect, useRef, useState } from 'react';
import { Link, useLocation, useParams } from 'react-router-dom';
import { api, ApiError } from '../api/client';
import type { StreamKind, StreamStats } from '../api/types';
import ConfirmModal from '../components/ConfirmModal';
import { StreamKindIcon } from '../components/StreamKindIcon';
import { useAuth } from '../auth/AuthContext';
import { formatBitrate, formatNumber, formatUptime, t } from '../i18n/strings';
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

const MAX_AUTO_RETRIES = 5;
/** How often to check `online` while the publisher is away. */
const OFFLINE_POLL_MS = 2000;
/**
 * A poll issued this soon after the WHEP session ended ignores `online: true`:
 * the server caches its liveness sample for 1 s (`livenessSampleTTL`), so it
 * may still describe the publisher that just left.
 */
const STALE_ONLINE_AFTER_END_MS = 1000;
/** How often to poll stats while playing (stats bar + server verdict). */
const STATS_POLL_MS = 2000;

type PlayerStatus = 'connecting' | 'live' | 'offline' | 'error';

export default function WatchPage() {
  const { id } = useParams<{ id: string }>();
  const location = useLocation();
  const { session } = useAuth();
  const navState = location.state as {
    name?: unknown;
    kind?: unknown;
  } | null;
  const stateName = typeof navState?.name === 'string' ? navState.name : null;
  const stateKind =
    navState?.kind === 'device' || navState?.kind === 'external'
      ? (navState.kind as StreamKind)
      : null;

  const isAdmin = session?.isAdmin ?? false;

  const [name, setName] = useState<string | null>(stateName);
  const [kind, setKind] = useState<StreamKind | null>(stateKind);
  const [status, setStatus] = useState<PlayerStatus>('connecting');
  // Why playback failed, as a t.watch key; notFound and forbidden offer no retry.
  const [errorKind, setErrorKind] = useState<'error' | 'notFound' | 'forbidden' | null>(null);
  const [muted, setMuted] = useState(true);
  const [retryNonce, setRetryNonce] = useState(0);
  const videoRef = useRef<HTMLVideoElement>(null);

  // Why the stream is offline, from the last stream-list poll.
  const [stopInfo, setStopInfo] = useState<{
    reason: string | null;
    at: string | null;
  }>({ reason: null, at: null });
  // When this page saw the WHEP session end (publisher left); cleared once a
  // session is live again.
  const [endedAt, setEndedAt] = useState<number | null>(null);
  // Last-progress time of a stalled picture, shown until the stream list
  // gives a reason or reports the stream online.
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

  // Stats bar (polled while playing) + a 1 s ticker so the uptime counts
  // locally between polls. `at` is when the sample arrived.
  const [stats, setStats] = useState<{ data: StreamStats; at: number } | null>(
    null,
  );
  const [, setClockTick] = useState(0);
  // Installed by the WHEP effect: folds each stats `online` (with the time
  // the request was issued) into the live state machine.
  const serverVerdictRef = useRef<((online: boolean, askedAt: number) => void) | null>(
    null,
  );

  // Admin-only recording toggle (uses the existing PATCH /admin/streams).
  const [recordEnabled, setRecordEnabled] = useState<boolean | null>(null);
  const [recBusy, setRecBusy] = useState(false);

  // Admin-only remote stop of the streaming phone.
  const [stopOpen, setStopOpen] = useState(false);
  const [stopBusy, setStopBusy] = useState(false);
  const [stopSent, setStopSent] = useState(false);

  // Resolve the stream name/kind when the page was opened directly (deep link).
  useEffect(() => {
    if ((name !== null && kind !== null) || !id || !session) return;
    let cancelled = false;
    void api
      .streams()
      .then((res) => {
        if (cancelled) return;
        const found = res.streams.find((s) => s.id === id);
        if (found) {
          setName(found.name);
          setKind(found.kind);
        }
      })
      .catch(() => {});
    return () => {
      cancelled = true;
    };
  }, [id, name, kind, session]);

  // Initial record_enabled state for the admin toggle.
  useEffect(() => {
    if (!id || !isAdmin) return;
    let cancelled = false;
    void api
      .adminStreams()
      .then((res) => {
        if (cancelled) return;
        const found = res.streams.find((s) => s.id === id);
        if (found) setRecordEnabled(found.record_enabled);
      })
      .catch(() => {});
    return () => {
      cancelled = true;
    };
  }, [id, isAdmin]);

  // Stats poll while playing + local 1 s ticker for the uptime display.
  useEffect(() => {
    if (!id || status !== 'live') {
      setStats(null);
      return;
    }
    let cancelled = false;
    let pollTimer: number | undefined;
    let inFlight = false;
    // Chained, so answers never overlap or arrive out of order. While the
    // page is hidden the chain parks (no next poll); becoming visible polls
    // at once and resumes the cadence. The verdict is kept meanwhile.
    const poll = async () => {
      pollTimer = undefined;
      if (document.hidden) return;
      inFlight = true;
      const askedAt = Date.now();
      try {
        const data = await api.streamStats(id);
        if (cancelled) return;
        setStats({ data, at: Date.now() });
        serverVerdictRef.current?.(data.online, askedAt);
      } catch {
        if (cancelled) return;
        setStats(null);
      }
      inFlight = false;
      if (!document.hidden) {
        pollTimer = window.setTimeout(() => void poll(), STATS_POLL_MS);
      }
    };
    const onVisible = () => {
      if (document.hidden || inFlight) return;
      window.clearTimeout(pollTimer);
      void poll();
    };
    void poll();
    document.addEventListener('visibilitychange', onVisible);
    const clock = window.setInterval(() => setClockTick((n) => n + 1), 1000);
    return () => {
      cancelled = true;
      window.clearTimeout(pollTimer);
      window.clearInterval(clock);
      document.removeEventListener('visibilitychange', onVisible);
    };
  }, [id, status]);

  async function doStopStream() {
    if (!id || stopBusy) return;
    setStopBusy(true);
    try {
      await api.stopStream(id);
      setStopSent(true);
      setStopOpen(false);
    } catch {
      // Leave the dialog open; the admin can retry.
    } finally {
      setStopBusy(false);
    }
  }

  async function toggleRecording() {
    if (!id || recordEnabled === null || recBusy) return;
    setRecBusy(true);
    try {
      const res = await api.setStreamRecording(id, !recordEnabled);
      setRecordEnabled(res.record_enabled);
    } catch {
      // Keep the previous state; the button stays actionable.
    } finally {
      setRecBusy(false);
    }
  }

  // WHEP session with reconnect/backoff, plus an "offline" mode: when the
  // WHEP dial answers 404, the media watchdog stalls, the server reports the
  // live stream offline twice with no `online` between (stats, from
  // SERVER_VERDICT_GRACE_MS after onConnected; a 503 or failed poll does not
  // reset the streak) or the publisher ends the session, the stream list is
  // polled every 2 s and the player redials as soon as `online` flips true.
  // The first poll runs at once after a 404 (unless that dial came from a
  // poll reporting `online`) and after a server-reported stall, after
  // STALL_FIRST_POLL_MS after a watchdog stall, and on ENDED_POLL_OFFSETS_MS
  // after a session end. Every (re)dial
  // requests fresh playback credentials, so credential TTL (5 min) never
  // blocks a retry.
  // An established WebRTC session keeps running after the token expires
  // (MediaMTX authorizes at handshake time only).
  useEffect(() => {
    if (!id) return;
    let stopped = false;
    let whep: WhepSession | null = null;
    let timer: number | undefined;
    let cancelEndedPolls: (() => void) | null = null;
    let watchdog: WatchdogHandle | null = null;
    let attempt = 0;
    // Bumped on every transition: a poll resolving after it is dropped.
    let pollGen = 0;
    // Overlapping ended polls: an older response never overrides a newer one.
    let pollSeq = 0;
    let appliedSeq = 0;
    // The current dial was started by a poll that reported `online`; a WHEP
    // 404 on it waits a full cycle (stale snapshot or online/404 mismatch).
    let redialedFromPoll = false;
    // Effect-local copy of `endedAt` for the stale-online check in pollOnline.
    let sessionEndedAt: number | null = null;
    // Server verdict while live; null outside the live state.
    let verdict: VerdictState | null = null;

    setEndedAt(null);
    setStopInfo({ reason: null, at: null });
    setFrozenAt(null);

    const clearTimers = () => {
      window.clearTimeout(timer);
      timer = undefined;
      cancelEndedPolls?.();
      cancelEndedPolls = null;
      pollGen += 1;
    };

    const stopWatchdog = () => {
      watchdog?.stop();
      watchdog = null;
    };

    const clearVideo = () => {
      const video = videoRef.current;
      if (video) video.srcObject = null;
    };

    // Closing the session and stopping the watchdog suppress their remaining
    // callbacks (whep.ts ignores onDown/onEnded after close()), so whichever
    // of onDown / onEnded / onStall fires first owns the transition.
    const teardown = () => {
      clearTimers();
      stopWatchdog();
      verdict = null;
      whep?.close();
      whep = null;
      clearVideo();
    };

    const scheduleRetry = () => {
      if (stopped) return;
      teardown();
      if (attempt >= MAX_AUTO_RETRIES) {
        setStatus('error');
        setErrorKind('error');
        return;
      }
      const delay = Math.min(15_000, 1000 * 2 ** attempt);
      attempt += 1;
      setStatus('connecting');
      timer = window.setTimeout(() => void connect(), delay);
    };

    // The publisher is away (WHEP 404 or a media stall). That is not an
    // error: instead of burning the exponential-backoff budget, watch the
    // cheap stream list and redial the moment `online` flips back to true.
    // `lastFrameAt` (stall only) is the last-progress time of the picture.
    const enterOffline = (firstPollMs: number, lastFrameAt: number | null) => {
      if (stopped) return;
      teardown();
      attempt = 0;
      setFrozenAt(lastFrameAt);
      setStatus('offline');
      if (firstPollMs === 0) void pollOnline(true);
      else timer = window.setTimeout(() => void pollOnline(true), firstPollMs);
    };

    // The publisher ended the session (receiver transport closed). The stop
    // reason usually lands on the server a moment later, so poll densely
    // first; the regular cycle starts from the last offset.
    const enterEnded = () => {
      if (stopped) return;
      teardown();
      attempt = 0;
      sessionEndedAt = Date.now();
      setEndedAt(sessionEndedAt);
      setFrozenAt(null);
      setStatus('offline');
      let calls = 0;
      cancelEndedPolls = scheduleEndedPolls(() => {
        calls += 1;
        void pollOnline(calls === ENDED_POLL_OFFSETS_MS.length);
      });
    };

    // `chain` schedules the next regular poll; ended-poll offsets other than
    // the last one leave that to the schedule.
    const pollOnline = async (chain: boolean) => {
      if (stopped) return;
      const gen = pollGen;
      const seq = ++pollSeq;
      const staleOnline =
        sessionEndedAt !== null &&
        Date.now() - sessionEndedAt < STALE_ONLINE_AFTER_END_MS;
      try {
        const res = await api.streams();
        if (stopped || gen !== pollGen) return;
        const found = res.streams.find((s) => s.id === id);
        if (!found) {
          // Deleted or access revoked while waiting.
          clearTimers();
          setStatus('error');
          setErrorKind('notFound');
          return;
        }
        // A stale `online` keeps the previous stopInfo and lets the burst go on.
        if (!(found.online && staleOnline) && seq > appliedSeq) {
          appliedSeq = seq;
          setStopInfo({ reason: found.stop_reason, at: found.stop_reason_at });
          if (found.online || found.stop_reason !== null) setFrozenAt(null);
          if (found.online) {
            clearTimers();
            redialedFromPoll = true;
            void connect();
            return;
          }
        }
      } catch {
        // Transient poll failure: keep waiting.
        if (stopped || gen !== pollGen) return;
      }
      if (chain) {
        timer = window.setTimeout(() => void pollOnline(true), OFFLINE_POLL_MS);
      }
    };

    // Two counted `online: false` from the stats poll: the publisher went
    // silent though media may still look alive here. The list already has
    // the no_signal reason with the last-data time, so poll it at once. The
    // overlay stays neutral until then: the watchdog did not see the stall,
    // so its last-progress time is no last-frame time.
    const onServerVerdict = (online: boolean, askedAt: number) => {
      if (stopped || verdict === null) return;
      const folded = foldVerdict(verdict, online, askedAt);
      verdict = folded.state;
      if (folded.stalled) {
        setStopInfo({ reason: null, at: null });
        enterOffline(0, null);
      }
    };
    serverVerdictRef.current = onServerVerdict;

    const connect = async () => {
      if (stopped) return;
      setFrozenAt(null);
      setStatus('connecting');
      try {
        const creds = await api.playback(id);
        if (stopped) return;
        whep = await startWhep(creds.whep_url, creds.username, creds.password, {
          onTrack: (stream) => {
            const video = videoRef.current;
            if (video && video.srcObject !== stream) video.srcObject = stream;
          },
          onConnected: () => {
            if (stopped) return;
            attempt = 0;
            redialedFromPoll = false;
            sessionEndedAt = null;
            setEndedAt(null);
            verdict = { connectedAt: Date.now(), offlineStreak: 0 };
            setStatus('live');
            // (Re)arm a media-flow watchdog on the fresh/recovered connection.
            // A silent stall (publisher stopped, ICE still "connected") is
            // converted into the same offline-poll/redial flow used for 404,
            // which always redials a FRESH peer connection. Its first poll
            // waits STALL_FIRST_POLL_MS: the 3 s stall is shorter than the
            // server's 5 s liveness window, so an earlier poll would redial
            // a silent path.
            stopWatchdog();
            if (whep) {
              watchdog = startStallWatchdog({
                pc: whep.pc,
                video: videoRef.current,
                onStall: (lastProgressAt) =>
                  enterOffline(STALL_FIRST_POLL_MS, lastProgressAt),
              });
            }
          },
          onDown: scheduleRetry,
          onEnded: enterEnded,
        });
        if (stopped) whep.close();
      } catch (err) {
        if (stopped) return;
        if (err instanceof ApiError && err.status === 404) {
          setStatus('error');
          setErrorKind('notFound');
          return;
        }
        if (err instanceof ApiError && err.status === 403) {
          setStatus('error');
          setErrorKind('forbidden');
          return;
        }
        if (err instanceof WhepError && err.status === 404) {
          const firstPollMs = redialedFromPoll ? OFFLINE_POLL_MS : 0;
          redialedFromPoll = false;
          enterOffline(firstPollMs, null);
          return;
        }
        scheduleRetry();
      }
    };

    void connect();
    return () => {
      stopped = true;
      if (serverVerdictRef.current === onServerVerdict) serverVerdictRef.current = null;
      clearTimers();
      stopWatchdog();
      whep?.close();
    };
  }, [id, retryNonce]);

  const showOverlay = status !== 'live';
  const shownReason =
    status === 'offline' ? visibleReason(stopInfo.reason, endedAt, Date.now()) : null;
  const reasonText = stopReasonText(shownReason, kind);

  // Uptime ticks locally between polls: sample value + elapsed wall time.
  const liveStats = status === 'live' && stats?.data.online ? stats : null;
  const uptimeSeconds =
    liveStats && liveStats.data.uptime_seconds !== null
      ? liveStats.data.uptime_seconds + (Date.now() - liveStats.at) / 1000
      : null;

  return (
    <div className="player-page">
      <header className="topbar">
        <div className="topbar-title">
          <Link className="btn" to="/">
            &larr; {t.watch.back}
          </Link>
          <h1>
            {kind && <StreamKindIcon kind={kind} />}
            {name ?? t.appName}
          </h1>
          {status === 'live' && (
            <span className="badge live">
              <span className="dot" />
              {t.streams.live}
            </span>
          )}
          {isAdmin && recordEnabled === true && (
            <span className="rec-chip">{t.streams.recChip}</span>
          )}
        </div>
        <div className="topbar-actions">
          {isAdmin && kind === 'device' && status === 'live' && (
            <button className="btn danger" onClick={() => setStopOpen(true)}>
              {t.streams.menuStop}
            </button>
          )}
          {isAdmin && recordEnabled !== null && (
            <button
              className={`btn${recordEnabled ? ' danger' : ''}`}
              onClick={() => void toggleRecording()}
              disabled={recBusy}
            >
              {recordEnabled ? t.watch.stopRecording : t.watch.record}
            </button>
          )}
          <button className="btn" onClick={() => setMuted((m) => !m)}>
            {muted ? t.watch.unmute : t.watch.mute}
          </button>
        </div>
      </header>

      {stopSent && status === 'live' && (
        <div className="notice">{t.streams.stopNotice}</div>
      )}

      {liveStats && (
        <div className="stats-bar">
          {uptimeSeconds !== null && (
            <span className="stat">
              <span className="stat-value">{formatUptime(uptimeSeconds)}</span>
            </span>
          )}
          <span className="stat">
            {t.watch.statBitrate}:{' '}
            <span className="stat-value">
              {liveStats.data.bitrate_kbps !== null
                ? formatBitrate(liveStats.data.bitrate_kbps)
                : '—'}
            </span>
          </span>
          <span className="stat">
            {t.watch.statResolution}:{' '}
            <span className="stat-value">
              {liveStats.data.resolution ?? '—'}
            </span>
          </span>
          <span className="stat">
            {t.watch.statViewers}:{' '}
            <span className="stat-value">
              {liveStats.data.viewers == null ? '—' : formatNumber(liveStats.data.viewers)}
            </span>
          </span>
        </div>
      )}

      <div className="video-wrap">
        <video ref={videoRef} autoPlay playsInline muted={muted} />
        {showOverlay && (
          <div className="video-overlay">
            {status === 'connecting' && (
              <p className="overlay-text">{t.watch.connecting}</p>
            )}
            {status === 'offline' &&
              (frozenAt !== null ? (
                <div style={{ textAlign: 'center' }}>
                  <p className="overlay-text">{t.stopReason.frozen}</p>
                  <p className="muted small">{frozenDetail(frozenAt)}</p>
                </div>
              ) : reasonText !== null ? (
                <div style={{ textAlign: 'center' }}>
                  <p className="overlay-text">{reasonText}</p>
                  <p className="muted small">
                    {stopReasonDetail(stopInfo.at, undefined, shownReason)}
                  </p>
                </div>
              ) : (
                <p className="overlay-text">{t.watch.offline}</p>
              ))}
            {status === 'error' && (
              <>
                <p className="overlay-text error-text">
                  {t.watch[errorKind ?? 'error']}
                </p>
                {errorKind !== 'notFound' && errorKind !== 'forbidden' && (
                  <button
                    className="btn primary"
                    onClick={() => {
                      setErrorKind(null);
                      setRetryNonce((n) => n + 1);
                    }}
                  >
                    {t.common.retry}
                  </button>
                )}
              </>
            )}
          </div>
        )}
      </div>

      {stopOpen && (
        <ConfirmModal
          message={t.streams.confirmStop(name ?? t.appName)}
          confirmLabel={t.streams.menuStop}
          danger
          busy={stopBusy}
          onConfirm={() => void doStopStream()}
          onCancel={() => setStopOpen(false)}
        />
      )}
    </div>
  );
}
