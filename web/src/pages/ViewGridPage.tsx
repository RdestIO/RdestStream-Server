import { useCallback, useEffect, useEffectEvent, useRef, useState } from 'react';
import { Link, useParams } from 'react-router-dom';
import { api, ApiError } from '../api/client';
import type { StreamStats, ViewDetail, ViewStreamInfo } from '../api/types';
import { useAuth } from '../auth/AuthContext';
import ConfirmModal from '../components/ConfirmModal';
import { StreamKindIcon } from '../components/StreamKindIcon';
import { formatBitrate, formatUptime, t } from '../i18n/strings';
import {
  frozenDetail,
  stopReasonDetail,
  stopReasonText,
  visibleReason,
} from '../player/stopReason';
import { useEndedSessions } from '../player/useEndedSessions';
import { startWhep, WhepError } from '../player/whep';
import type { WhepSession } from '../player/whep';
import { STALL_FIRST_POLL_MS, startStallWatchdog } from '../player/watchdog';
import type { WatchdogHandle } from '../player/watchdog';
import { MAX_VIEW_STREAMS, ViewEditorModal } from './ViewsPage';

// Short enough that a stream resuming after a pause reappears within ~5 s;
// the endpoint is a cheap DB + MediaMTX status read.
const POLL_INTERVAL_MS = 5_000;
const MAX_AUTO_RETRIES = 3;
/** Redial interval while MediaMTX still answers 404 (publisher not up yet). */
const NO_PUBLISHER_RETRY_MS = 2_000;
/** How often a live tile refreshes its stats (bitrate/resolution/uptime). */
const STATS_POLL_MS = 5_000;

/**
 * Grid of live WHEP tiles for one saved view.
 *
 * Every rendered tile owns exactly one RTCPeerConnection (created in its
 * effect, closed in the effect cleanup). Focus mode renders only the focused
 * tile, so React unmounts the others and their connections are torn down —
 * the same mechanism releases everything when the page unmounts. The view is
 * re-polled every 5 s so tiles react to online/accessible changes; offline
 * tiles hold a placeholder and dial automatically once `online` flips.
 */
export default function ViewGridPage() {
  const { id } = useParams<{ id: string }>();
  const { session } = useAuth();
  const isAdmin = session?.isAdmin ?? false;
  const [detail, setDetail] = useState<ViewDetail | null>(null);
  const [notFound, setNotFound] = useState(false);
  const [loadError, setLoadError] = useState(false);
  const [focusedId, setFocusedId] = useState<string | null>(null);
  const [editorOpen, setEditorOpen] = useState(false);
  // Audio is exclusive: at most one tile plays sound at a time (a grid of
  // several unmuted streams would just be noise). null = all muted.
  const [unmutedId, setUnmutedId] = useState<string | null>(null);
  const toggleMuted = (id: string) =>
    setUnmutedId((cur) => (cur === id ? null : id));
  // Admin-only per-stream recording state (id -> record_enabled), so the tiles
  // can show and toggle a REC control.
  const [recById, setRecById] = useState<ReadonlyMap<string, boolean>>(
    new Map(),
  );
  // Admin-only remote stop: a page-level confirm targeting one tile's stream.
  const [stopTarget, setStopTarget] = useState<{ id: string; name: string } | null>(
    null,
  );
  const [stopBusy, setStopBusy] = useState(false);
  // Removing a stream from THIS view (tile X), without opening the editor.
  // name: null for a stream the viewer cannot see, named while rendering.
  const [removeTarget, setRemoveTarget] = useState<{ id: string; name: string | null } | null>(
    null,
  );
  const [removeBusy, setRemoveBusy] = useState(false);
  const [actionError, setActionError] = useState<string | null>(null);
  const { endedAt, sessionEnded, sessionLive, reconcile, reset } = useEndedSessions();
  // View detail requests in flight; `poll` skips while any is.
  const inFlightRef = useRef(0);

  const load = useCallback(async () => {
    if (!id) return;
    const issuedAt = Date.now();
    inFlightRef.current += 1;
    try {
      const res = await api.viewDetail(id);
      setDetail((prev) => ({
        ...res,
        streams: reconcile(prev?.streams, res.streams, issuedAt),
      }));
      setLoadError(false);
      setNotFound(false);
    } catch (err) {
      if (err instanceof ApiError && err.status === 404) {
        setNotFound(true);
      } else {
        setLoadError(true);
      }
    } finally {
      inFlightRef.current -= 1;
    }
  }, [id, reconcile]);

  // The regular cycle and the ended-poll burst; explicit reloads use `load`.
  const poll = useCallback(() => {
    if (inFlightRef.current === 0) void load();
  }, [load]);

  const handleSessionEnded = useCallback(
    (streamId: string) => sessionEnded(streamId, poll),
    [sessionEnded, poll],
  );

  useEffect(() => reset, [id, reset]);

  const loadRecording = useCallback(async () => {
    if (!isAdmin) return;
    try {
      const adm = await api.adminStreams();
      setRecById(new Map(adm.streams.map((s) => [s.id, s.record_enabled])));
    } catch {
      // Leave the last known state; the REC control just won't update.
    }
  }, [isAdmin]);

  const toggleRecording = useCallback(
    async (streamId: string) => {
      const enabled = recById.get(streamId) ?? false;
      // Optimistic flip so the icon reacts instantly.
      setRecById((m) => new Map(m).set(streamId, !enabled));
      try {
        await api.setStreamRecording(streamId, !enabled);
      } finally {
        await loadRecording();
      }
    },
    [recById, loadRecording],
  );

  async function doStopStream() {
    if (!stopTarget || stopBusy) return;
    setStopBusy(true);
    try {
      await api.stopStream(stopTarget.id);
      setStopTarget(null);
    } catch {
      // Leave the dialog open so the admin can retry.
    } finally {
      setStopBusy(false);
    }
  }

  async function doRemoveFromView() {
    if (!removeTarget || removeBusy || !detail) return;
    setRemoveBusy(true);
    try {
      await api.updateView(detail.id, {
        stream_ids: detail.streams
          .map((s) => s.id)
          .filter((sid) => sid !== removeTarget.id),
      });
      setRemoveTarget(null);
      setActionError(null);
      await load();
    } catch (err) {
      setRemoveTarget(null);
      setActionError(err instanceof ApiError ? err.message : t.common.serverError);
    } finally {
      setRemoveBusy(false);
    }
  }

  useEffect(() => {
    void load();
    void loadRecording();
    const timer = window.setInterval(() => {
      poll();
      void loadRecording();
    }, POLL_INTERVAL_MS);
    return () => window.clearInterval(timer);
  }, [load, poll, loadRecording]);

  // Cap defensively; the server already limits views to 16 streams.
  const streams = (detail?.streams ?? []).slice(0, MAX_VIEW_STREAMS);
  const focused = focusedId
    ? (streams.find((s) => s.id === focusedId) ?? null)
    : null;

  const n = streams.length;
  const cols = Math.max(1, Math.ceil(Math.sqrt(n)));
  const rows = Math.max(1, Math.ceil(n / cols));

  // Drop a focus that no longer resolves (stream removed from the view), so
  // re-adding that stream later cannot silently throw the viewer back into
  // focus mode.
  useEffect(() => {
    if (focusedId && !focused) setFocusedId(null);
  }, [focusedId, focused]);

  return (
    <div className="grid-page">
      <header className="topbar">
        <div className="topbar-title">
          <Link className="btn" to="/views">
            &larr; {t.viewGrid.back}
          </Link>
          <h1>{detail?.name ?? t.appName}</h1>
          {detail && !detail.editable && (
            <span className="muted small view-owner-tag">
              {t.views.sharedBy(detail.owner_name)}
            </span>
          )}
        </div>
        <div className="topbar-actions">
          {focused && (
            <button className="btn" onClick={() => setFocusedId(null)}>
              {t.viewGrid.backToGrid}
            </button>
          )}
          {detail && detail.editable && (
            <button className="btn" onClick={() => setEditorOpen(true)}>
              {t.viewGrid.edit}
            </button>
          )}
        </div>
      </header>

      <div className="grid-area">
        {actionError && (
          <p className="grid-message error-text">{actionError}</p>
        )}
        {notFound && (
          <p className="grid-message error-text">{t.views.notFound}</p>
        )}
        {loadError && detail === null && (
          <p className="grid-message error-text">{t.viewGrid.loadError}</p>
        )}
        {detail === null && !notFound && !loadError && (
          <p className="grid-message muted">{t.common.loading}</p>
        )}
        {detail !== null && n === 0 && (
          <p className="grid-message muted">{t.viewGrid.empty}</p>
        )}

        {focused ? (
          // Focus mode: one tile fills the area; the rest are unmounted,
          // which closes their peer connections.
          <div className="view-grid" style={{ gridTemplateColumns: '1fr' }}>
            <StreamTile
              key={focused.id}
              stream={focused}
              recording={isAdmin ? (recById.get(focused.id) ?? false) : null}
              onToggleRecording={() => void toggleRecording(focused.id)}
              onStopStream={
                isAdmin && focused.kind === 'device'
                  ? () => setStopTarget({ id: focused.id, name: focused.name })
                  : null
              }
              muted={unmutedId !== focused.id}
              onToggleMute={() => toggleMuted(focused.id)}
              endedAt={endedAt.get(focused.id) ?? null}
              onSessionEnded={() => handleSessionEnded(focused.id)}
              onStalled={poll}
              onLive={() => sessionLive(focused.id)}
              onRemoveFromView={null}
              onClick={() => setFocusedId(null)}
            />
          </div>
        ) : (
          n > 0 && (
            <div
              className="view-grid"
              style={{
                gridTemplateColumns: `repeat(${cols}, 1fr)`,
                gridTemplateRows: `repeat(${rows}, 1fr)`,
              }}
            >
              {streams.map((stream) => (
                <StreamTile
                  key={stream.id}
                  stream={stream}
                  recording={isAdmin ? (recById.get(stream.id) ?? false) : null}
                  onToggleRecording={() => void toggleRecording(stream.id)}
                  onStopStream={
                    isAdmin && stream.kind === 'device'
                      ? () => setStopTarget({ id: stream.id, name: stream.name })
                      : null
                  }
                  muted={unmutedId !== stream.id}
                  onToggleMute={() => toggleMuted(stream.id)}
                  endedAt={endedAt.get(stream.id) ?? null}
                  onSessionEnded={() => handleSessionEnded(stream.id)}
                  onStalled={poll}
                  onLive={() => sessionLive(stream.id)}
                  onRemoveFromView={
                    // A view must keep >= 1 stream, so the last tile has no X.
                    // Shared recipients never get the control (read-only).
                    detail?.editable && n > 1
                      ? () =>
                          setRemoveTarget({
                            id: stream.id,
                            name: stream.accessible ? stream.name : null,
                          })
                      : null
                  }
                  onClick={() => setFocusedId(stream.id)}
                />
              ))}
            </div>
          )
        )}
      </div>

      {editorOpen && detail && (
        <ViewEditorModal
          view={{ id: detail.id, name: detail.name }}
          onDone={async () => {
            setEditorOpen(false);
            await load();
          }}
          onClose={() => setEditorOpen(false)}
        />
      )}

      {stopTarget && (
        <ConfirmModal
          message={t.streams.confirmStop(stopTarget.name)}
          confirmLabel={t.streams.menuStop}
          danger
          busy={stopBusy}
          onConfirm={() => void doStopStream()}
          onCancel={() => setStopTarget(null)}
        />
      )}

      {removeTarget && (
        <ConfirmModal
          message={t.viewGrid.confirmRemove(removeTarget.name ?? t.viewGrid.unavailableName)}
          confirmLabel={t.viewGrid.removeTitle}
          danger
          busy={removeBusy}
          onConfirm={() => void doRemoveFromView()}
          onCancel={() => setRemoveTarget(null)}
        />
      )}
    </div>
  );
}

type TileStatus = 'idle' | 'connecting' | 'live' | 'error';

/**
 * One grid tile = one muted WHEP player with its own short-lived playback
 * credentials. The effect below is keyed on (stream id, shouldPlay): a
 * re-poll that flips `online` or `accessible` restarts or tears down the
 * connection; unmounting always closes it.
 */
function StreamTile({
  stream,
  recording,
  onToggleRecording,
  onStopStream,
  muted,
  onToggleMute,
  endedAt,
  onSessionEnded,
  onStalled,
  onLive,
  onRemoveFromView,
  onClick,
}: {
  stream: ViewStreamInfo;
  /** null = not an admin (no REC control); boolean = record_enabled state. */
  recording: boolean | null;
  onToggleRecording(): void;
  /** null = stop not offered (non-admin or non-device); else opens the confirm. */
  onStopStream: (() => void) | null;
  /** Whether this tile's audio is muted (exclusive across the grid). */
  muted: boolean;
  onToggleMute(): void;
  /** When the server last ended this tile's WHEP session; null when not since live. */
  endedAt: number | null;
  /** The server ended this tile's WHEP session (publisher gone). */
  onSessionEnded(): void;
  /** This tile is redialing after a media stall: refresh the page's list. */
  onStalled(): void;
  /** This tile's WHEP session is connected. */
  onLive(): void;
  /** null = removal not offered (focus mode / last stream); else opens confirm. */
  onRemoveFromView: (() => void) | null;
  onClick(): void;
}) {
  const { id, accessible, online } = stream;
  const name = accessible ? stream.name : t.viewGrid.unavailableName;
  const shouldPlay = accessible && online;
  const [status, setStatus] = useState<TileStatus>('idle');
  const [retryNonce, setRetryNonce] = useState(0);
  const [stats, setStats] = useState<{ data: StreamStats; at: number } | null>(
    null,
  );
  // Last-progress time of a stalled picture, shown until the page list gives
  // a reason or the tile is live again.
  const [frozenAt, setFrozenAt] = useState<number | null>(null);
  const videoRef = useRef<HTMLVideoElement>(null);
  // Latest page callbacks for the WHEP callbacks, without re-running the effect.
  const reportEnded = useEffectEvent(() => onSessionEnded());
  const reportStalled = useEffectEvent(() => onStalled());
  const reportLive = useEffectEvent(() => onLive());

  // Poll the same stats the single watch page shows, but only while this tile
  // is actually live. The 1 s ticker below advances the uptime between polls.
  useEffect(() => {
    if (status !== 'live') {
      setStats(null);
      return;
    }
    let cancelled = false;
    const tick = async () => {
      try {
        const data = await api.streamStats(id);
        if (!cancelled) setStats(data.online ? { data, at: Date.now() } : null);
      } catch {
        if (!cancelled) setStats(null);
      }
    };
    void tick();
    const timer = window.setInterval(() => void tick(), STATS_POLL_MS);
    return () => {
      cancelled = true;
      window.clearInterval(timer);
    };
  }, [id, status]);

  const [, setClockTick] = useState(0);
  useEffect(() => {
    if (status !== 'live') return;
    const timer = window.setInterval(() => setClockTick((n) => n + 1), 1000);
    return () => window.clearInterval(timer);
  }, [status]);

  useEffect(() => {
    if (!shouldPlay) {
      setStatus('idle');
      return;
    }
    // Back online or retried by hand: a frozen picture from before is over.
    setFrozenAt(null);
    let stopped = false;
    let whep: WhepSession | null = null;
    let timer: number | undefined;
    let watchdog: WatchdogHandle | null = null;
    let attempt = 0;
    // Identity of the current dial; cleared by every transition. onDown and
    // onEnded can both fire for one session, possibly before startWhep
    // resolves (so before close() can mute them): only the first acts.
    let dial: object | null = null;

    const stopWatchdog = () => {
      watchdog?.stop();
      watchdog = null;
    };

    const clearVideo = () => {
      const video = videoRef.current;
      if (video) video.srcObject = null;
    };

    const scheduleRetry = () => {
      if (stopped) return;
      dial = null;
      stopWatchdog();
      whep?.close();
      whep = null;
      clearVideo();
      if (attempt >= MAX_AUTO_RETRIES) {
        setFrozenAt(null);
        setStatus('error');
        return;
      }
      const delay = Math.min(15_000, 1000 * 2 ** attempt);
      attempt += 1;
      setStatus('connecting');
      timer = window.setTimeout(() => void connect(), delay);
    };

    // Drops the dead PC; the next dial builds a FRESH peer connection.
    const dropSession = () => {
      dial = null;
      stopWatchdog();
      whep?.close();
      whep = null;
      clearVideo();
      attempt = 0;
      setStatus('connecting');
    };

    // A silent media stall (publisher stopped, ICE still "connected"): wait
    // until the server can have counted the silence, then refresh the page's
    // list and redial at the same moment. A list reporting the stream offline
    // flips `shouldPlay`, which unwinds this loop (and drops a dial still in
    // flight) to the offline placeholder; a publisher that is still there
    // gets a fresh peer connection instead of the frozen one.
    const handleStall = (lastProgressAt: number) => {
      if (stopped) return;
      dropSession();
      setFrozenAt(lastProgressAt);
      timer = window.setTimeout(() => {
        reportStalled();
        void connect();
      }, STALL_FIRST_POLL_MS);
    };

    // The publisher left: redial on the short no-publisher interval, plus
    // the page's dense poll for the stop reason.
    const handleEnded = () => {
      if (stopped) return;
      dropSession();
      setFrozenAt(null);
      timer = window.setTimeout(() => void connect(), NO_PUBLISHER_RETRY_MS);
      reportEnded();
    };

    const connect = async () => {
      if (stopped) return;
      setStatus('connecting');
      try {
        // Fresh per-stream playback credentials on every (re)dial.
        const creds = await api.playback(id);
        if (stopped) return;
        const thisDial = {};
        dial = thisDial;
        const session = await startWhep(creds.whep_url, creds.username, creds.password, {
          onTrack: (mediaStream) => {
            const video = videoRef.current;
            if (video && video.srcObject !== mediaStream) {
              video.srcObject = mediaStream;
            }
          },
          onConnected: () => {
            if (stopped || dial !== thisDial) return;
            attempt = 0;
            setFrozenAt(null);
            setStatus('live');
            reportLive();
            stopWatchdog();
            if (whep) {
              watchdog = startStallWatchdog({
                pc: whep.pc,
                video: videoRef.current,
                onStall: handleStall,
              });
            }
          },
          onDown: () => {
            if (dial === thisDial) scheduleRetry();
          },
          onEnded: () => {
            if (stopped || dial !== thisDial) return;
            handleEnded();
          },
        });
        if (stopped || dial !== thisDial) {
          session.close();
          return;
        }
        whep = session;
      } catch (err) {
        if (stopped) return;
        if (err instanceof ApiError && (err.status === 404 || err.status === 403)) {
          // Stream vanished or access revoked; the next poll updates the
          // tile to its placeholder state.
          setFrozenAt(null);
          setStatus('error');
          return;
        }
        if (err instanceof WhepError && err.status === 404) {
          // `online` is stale (publisher not fully up yet, or just left):
          // redial on a short fixed interval instead of exponential backoff.
          // If the stream is really offline the next poll flips `online` to
          // false and unwinds this loop.
          attempt = 0;
          setStatus('connecting');
          timer = window.setTimeout(() => void connect(), NO_PUBLISHER_RETRY_MS);
          return;
        }
        scheduleRetry();
      }
    };

    void connect();
    return () => {
      stopped = true;
      window.clearTimeout(timer);
      stopWatchdog();
      whep?.close();
      const video = videoRef.current;
      if (video) video.srcObject = null;
    };
  }, [id, shouldPlay, retryNonce]);

  const shownReason =
    accessible && !online ? visibleReason(stream.stop_reason, endedAt, Date.now()) : null;
  const reasonText = stopReasonText(shownReason, stream.kind ?? null);

  // The list's reason ends the frozen state for good. Keyed on the reason,
  // not on its text, which changes with the language.
  const hasReason = reasonText !== null;
  useEffect(() => {
    if (hasReason) setFrozenAt(null);
  }, [hasReason, shownReason, stream.kind]);

  // A stalled picture (offline or redialing) until a reason, live or error.
  const frozen =
    accessible &&
    reasonText === null &&
    frozenAt !== null &&
    (!online || (status !== 'live' && status !== 'error'));

  const statusLabel = !accessible
    ? t.viewGrid.noAccess
    : reasonText !== null
      ? reasonText
      : frozen
        ? t.stopReason.frozen
        : !online
          ? t.viewGrid.offline
          : status === 'live'
            ? t.viewGrid.live
            : status === 'error'
              ? t.viewGrid.error
              : t.viewGrid.connecting;

  const statusClass = !accessible
    ? 'noaccess'
    : !online || frozen
      ? 'offline'
      : status === 'live'
        ? 'live'
        : status === 'error'
          ? 'error'
          : 'connecting';
  const statusClassName = `tile-status ${statusClass}${
    reasonText !== null || frozen ? ' tile-status--reason' : ''
  }`;

  const uptimeSeconds =
    stats && stats.data.uptime_seconds !== null
      ? stats.data.uptime_seconds + (Date.now() - stats.at) / 1000
      : null;
  const statsParts =
    status === 'live' && stats
      ? [
          uptimeSeconds !== null ? formatUptime(uptimeSeconds) : null,
          stats.data.bitrate_kbps !== null
            ? formatBitrate(stats.data.bitrate_kbps)
            : null,
          stats.data.resolution,
        ].filter((p): p is string => Boolean(p))
      : [];

  return (
    <div
      className="grid-tile"
      onClick={onClick}
      // The tile advertises itself as a button, so it must answer Enter/Space.
      // Guarded on the tile itself: a key press on one of the overlay buttons
      // inside bubbles up here and must not toggle focus as well.
      onKeyDown={(e) => {
        if (e.target !== e.currentTarget) return;
        if (e.key === 'Enter' || e.key === ' ') {
          e.preventDefault();
          onClick();
        }
      }}
      role="button"
      tabIndex={0}
    >
      {shouldPlay && <video ref={videoRef} autoPlay playsInline muted={muted} />}
      {onRemoveFromView && (
        <button
          type="button"
          className="remove-toggle--tile"
          title={t.viewGrid.removeTitle}
          aria-label={t.viewGrid.removeTitle}
          onClick={(e) => {
            e.stopPropagation();
            onRemoveFromView();
          }}
        >
          &times;
        </button>
      )}
      {status === 'live' && (
        <button
          type="button"
          className={`mute-toggle--tile${muted ? '' : ' on'}`}
          title={muted ? t.viewGrid.unmute : t.viewGrid.mute}
          aria-label={muted ? t.viewGrid.unmute : t.viewGrid.mute}
          aria-pressed={!muted}
          onClick={(e) => {
            e.stopPropagation();
            onToggleMute();
          }}
        >
          {muted ? <SpeakerMutedIcon /> : <SpeakerIcon />}
        </button>
      )}
      {recording !== null && (
        <button
          type="button"
          className={`rec-toggle rec-toggle--tile${recording ? ' on' : ''}`}
          title={recording ? t.viewGrid.recStop : t.viewGrid.recStart}
          aria-label={recording ? t.viewGrid.recStop : t.viewGrid.recStart}
          aria-pressed={recording}
          onClick={(e) => {
            e.stopPropagation();
            onToggleRecording();
          }}
        >
          <span className="rec-dot" />
          REC
        </button>
      )}
      {onStopStream && status === 'live' && (
        <button
          type="button"
          className="stop-toggle--tile"
          title={t.viewGrid.stopTitle}
          aria-label={t.viewGrid.stopTitle}
          onClick={(e) => {
            e.stopPropagation();
            onStopStream();
          }}
        >
          <span className="stop-square" />
          {t.viewGrid.stop}
        </button>
      )}
      <div className="tile-overlay">
        <div className="tile-overlay-head">
          <span className="tile-name">
            {stream.kind && <StreamKindIcon kind={stream.kind} />}
            {name}
          </span>
          <span className={statusClassName}>{statusLabel}</span>
        </div>
        {stream.comment && <span className="tile-comment">{stream.comment}</span>}
        {statsParts.length > 0 && (
          <span className="tile-stats">{statsParts.join(' · ')}</span>
        )}
      </div>
      {(!shouldPlay || status !== 'live') && (
        <div className="tile-placeholder">
          <span className="tile-placeholder-name">{name}</span>
          <span className={statusClassName}>{statusLabel}</span>
          {reasonText !== null ? (
            <span className="tile-status-detail">
              {stopReasonDetail(stream.stop_reason_at, undefined, shownReason)}
            </span>
          ) : (
            frozen &&
            frozenAt !== null && (
              <span className="tile-status-detail">{frozenDetail(frozenAt)}</span>
            )
          )}
          {shouldPlay && status === 'error' && (
            <button
              className="btn"
              onClick={(e) => {
                e.stopPropagation();
                setRetryNonce((x) => x + 1);
              }}
            >
              {t.viewGrid.retry}
            </button>
          )}
        </div>
      )}
    </div>
  );
}

function SpeakerIcon() {
  return (
    <svg viewBox="0 0 24 24" width="18" height="18" fill="currentColor" aria-hidden="true">
      <path d="M3 10v4h4l5 5V5L7 10H3zm13.5 2A4.5 4.5 0 0 0 14 7.97v8.06A4.5 4.5 0 0 0 16.5 12zM14 3.23v2.06a7 7 0 0 1 0 13.42v2.06a9 9 0 0 0 0-17.54z" />
    </svg>
  );
}

function SpeakerMutedIcon() {
  return (
    <svg viewBox="0 0 24 24" width="18" height="18" fill="currentColor" aria-hidden="true">
      <path d="M3 10v4h4l5 5V5L7 10H3zm16.59 2 2.2-2.2-1.42-1.41L18.17 10.6 16 8.4 14.59 9.8 16.76 12l-2.17 2.2 1.41 1.41L18.17 13.4l2.2 2.2 1.42-1.41L19.59 12z" />
    </svg>
  );
}
