import { useCallback, useEffect, useEffectEvent, useRef, useState } from 'react';
import type { FormEvent } from 'react';
import { useParams } from 'react-router-dom';
import {
  ApiError,
  publicViewDetail,
  publicViewPlayback,
  publicViewSession,
} from '../api/client';
import type { PublicViewDetail, ViewStreamInfo } from '../api/types';
import LanguageSwitch from '../components/LanguageSwitch';
import { StreamKindIcon } from '../components/StreamKindIcon';
import { t } from '../i18n/strings';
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

// Mirrors ViewGridPage's poll cadence — cheap DB + MediaMTX status read.
const POLL_INTERVAL_MS = 5_000;
const MAX_AUTO_RETRIES = 3;
const NO_PUBLISHER_RETRY_MS = 2_000;
// Defensive cap matching the server's per-view stream limit.
const MAX_TILES = 16;

type Phase = 'loading' | 'password' | 'grid' | 'notFound' | 'error';

/**
 * Standalone public page for `/p/:slug` — no Zitadel account, no
 * Authorization header anywhere on this page: `publicViewDetail` /
 * `publicViewSession` / `publicViewPlayback` are plain-`fetch` calls that
 * rely solely on the `pv_session_<slug>` HttpOnly cookie the session
 * endpoint sets. Deliberately does not import AuthContext/useAuth — an
 * anonymous visitor has no session to read, and this page must never pick up
 * an admin's Bearer token from the same browser.
 *
 * State machine: try `publicViewDetail` → 401 shows the password form → a
 * successful `publicViewSession` re-fetches the detail → grid of tiles.
 * Clicking a tile focuses it: like ViewGridPage, focus mode renders only the
 * focused tile (keyed by stream id, so its own WHEP session survives the
 * switch) and React unmounts the others, tearing down their connections. The
 * same detail call is re-polled every 5 s while the grid is showing (same
 * cadence as ViewGridPage) so tiles react to online/accessible flips and a
 * lapsed/rotated session drops back to the password form.
 */
export default function PublicViewPage() {
  const { slug } = useParams<{ slug: string }>();
  const [phase, setPhase] = useState<Phase>('loading');
  const [detail, setDetail] = useState<PublicViewDetail | null>(null);
  const [password, setPassword] = useState('');
  // The rejection itself, translated while rendering (passwordErrorFor).
  const [formError, setFormError] = useState<{ cause: unknown } | null>(null);
  const [busy, setBusy] = useState(false);
  // Audio is exclusive across the grid, same convention as ViewGridPage.
  const [unmutedId, setUnmutedId] = useState<string | null>(null);
  // Click-to-focus, same convention as ViewGridPage: the focused tile fills
  // the area and the others are unmounted, which closes their peer connections.
  const [focusedId, setFocusedId] = useState<string | null>(null);

  // Mirrors `detail !== null` for `load`, which must not depend on the state
  // it sets (a new `load` identity would restart the poll interval every tick).
  const hasDetailRef = useRef(false);
  const { endedAt, sessionEnded, sessionLive, reconcile, reset } = useEndedSessions();
  // View detail requests in flight; `poll` skips while any is.
  const inFlightRef = useRef(0);

  const load = useCallback(async () => {
    if (!slug) return;
    const issuedAt = Date.now();
    inFlightRef.current += 1;
    try {
      const res = await publicViewDetail(slug);
      hasDetailRef.current = true;
      setDetail((prev) => ({
        ...res,
        streams: reconcile(prev?.streams, res.streams, issuedAt),
      }));
      setPhase('grid');
    } catch (err) {
      if (err instanceof ApiError && err.status === 401) {
        setPhase('password');
      } else if (err instanceof ApiError && err.status === 404) {
        hasDetailRef.current = false;
        setDetail(null);
        setPhase('notFound');
      } else if (hasDetailRef.current) {
        // Transient failure (network blip, server restart) with a grid already
        // up: keep the tiles playing and let the next poll recover. Leaving
        // `phase` on 'grid' is what keeps that poll alive — the same reason
        // ViewGridPage only surfaces a load error when it has no data at all.
      } else {
        setPhase('error');
      }
    } finally {
      inFlightRef.current -= 1;
    }
  }, [slug, reconcile]);

  // The regular cycle and the ended-poll burst; explicit reloads use `load`.
  const poll = useCallback(() => {
    if (inFlightRef.current === 0) void load();
  }, [load]);

  const handleSessionEnded = useCallback(
    (streamId: string) => sessionEnded(streamId, poll),
    [sessionEnded, poll],
  );

  useEffect(() => {
    void load();
  }, [load]);

  useEffect(() => {
    if (phase !== 'grid') return;
    const timer = window.setInterval(poll, POLL_INTERVAL_MS);
    return () => {
      window.clearInterval(timer);
      // Leaving the grid (lapsed session, link gone) unmounts every tile.
      reset();
    };
  }, [phase, poll, reset]);

  async function submitPassword(e: FormEvent) {
    e.preventDefault();
    if (!slug || busy || password === '') return;
    setBusy(true);
    setFormError(null);
    try {
      await publicViewSession(slug, password);
      setPassword('');
      await load();
    } catch (err) {
      if (err instanceof ApiError && err.status === 404) {
        // The link itself vanished (unpublished/rotated) between the initial
        // 401 and this submit — the whole page is stale, not just the form.
        setDetail(null);
        setPhase('notFound');
      } else {
        setFormError({ cause: err });
      }
    } finally {
      setBusy(false);
    }
  }

  const streams = (detail?.streams ?? []).slice(0, MAX_TILES);
  // Resolved from the freshly polled list, so a stream dropped from the view
  // falls back to the grid on its own. A lapsed session is handled one level
  // up instead: `phase` leaves 'grid', which unmounts every tile (and hides
  // the back button), and re-auth returns to the same focused stream.
  const focused = focusedId
    ? (streams.find((s) => s.id === focusedId) ?? null)
    : null;
  const n = streams.length;

  // Drop a focus that no longer resolves (stream removed from the view, link
  // unpublished), so re-adding that stream later cannot silently throw the
  // visitor back into focus mode.
  useEffect(() => {
    if (focusedId && !focused) setFocusedId(null);
  }, [focusedId, focused]);
  const cols = Math.max(1, Math.ceil(Math.sqrt(n)));
  const rows = Math.max(1, Math.ceil(n / cols));

  return (
    <div className="grid-page">
      <header className="topbar">
        <div className="topbar-title">
          <h1 className="brand">{t.appName}</h1>
          {detail && (
            <span className="muted small view-owner-tag">{detail.name}</span>
          )}
        </div>
        <div className="topbar-actions">
          {phase === 'grid' && focused && (
            <button className="btn" onClick={() => setFocusedId(null)}>
              {t.viewGrid.backToGrid}
            </button>
          )}
          <LanguageSwitch />
        </div>
      </header>

      <div className="grid-area">
        {phase === 'loading' && (
          <p className="grid-message muted">{t.common.loading}</p>
        )}
        {phase === 'notFound' && (
          <p className="grid-message error-text">{t.publicView.notFound}</p>
        )}
        {phase === 'error' && (
          <p className="grid-message error-text">{t.publicView.loadError}</p>
        )}

        {phase === 'password' && (
          <div className="grid-message">
            <div className="card login-card">
              <h1 className="login-title brand">{t.appName}</h1>
              {detail?.name && <p className="muted">{detail.name}</p>}
              <form className="modal-form" onSubmit={(e) => void submitPassword(e)}>
                <label htmlFor="pv-password">{t.publicView.passwordLabel}</label>
                <input
                  id="pv-password"
                  type="password"
                  autoFocus
                  autoComplete="off"
                  value={password}
                  onChange={(e) => setPassword(e.target.value)}
                />
                {formError && <p className="error-text">{passwordErrorFor(formError.cause)}</p>}
                <button
                  className="btn primary wide"
                  type="submit"
                  disabled={busy || password === ''}
                >
                  {t.publicView.submit}
                </button>
              </form>
            </div>
          </div>
        )}

        {phase === 'grid' &&
          detail &&
          (n === 0 ? (
            <p className="grid-message muted">{t.viewGrid.empty}</p>
          ) : focused ? (
            // Focus mode: one tile fills the area; the rest are unmounted,
            // which closes their peer connections.
            <div className="view-grid" style={{ gridTemplateColumns: '1fr' }}>
              <PublicStreamTile
                key={focused.id}
                slug={slug!}
                stream={focused}
                muted={unmutedId !== focused.id}
                onToggleMute={() =>
                  setUnmutedId((cur) => (cur === focused.id ? null : focused.id))
                }
                endedAt={endedAt.get(focused.id) ?? null}
                onSessionEnded={() => handleSessionEnded(focused.id)}
                onStalled={poll}
                onLive={() => sessionLive(focused.id)}
                onClick={() => setFocusedId(null)}
              />
            </div>
          ) : (
            <div
              className="view-grid"
              style={{
                gridTemplateColumns: `repeat(${cols}, 1fr)`,
                gridTemplateRows: `repeat(${rows}, 1fr)`,
              }}
            >
              {streams.map((stream) => (
                <PublicStreamTile
                  key={stream.id}
                  slug={slug!}
                  stream={stream}
                  muted={unmutedId !== stream.id}
                  onToggleMute={() =>
                    setUnmutedId((cur) => (cur === stream.id ? null : stream.id))
                  }
                  endedAt={endedAt.get(stream.id) ?? null}
                  onSessionEnded={() => handleSessionEnded(stream.id)}
                  onStalled={poll}
                  onLive={() => sessionLive(stream.id)}
                  onClick={() => setFocusedId(stream.id)}
                />
              ))}
            </div>
          ))}
      </div>
    </div>
  );
}

/**
 * Maps a rejected POST /public/views/{slug}/session to a message. A 5xx, or
 * a response without the API's JSON error (a proxy's page), gets the
 * panel's own text instead of its English message or "HTTP <status>".
 */
function passwordErrorFor(err: unknown): string {
  if (err instanceof ApiError) {
    if (err.code === 'invalid_password') return t.publicView.invalidPassword;
    if (err.code === 'rate_limited') return t.publicView.rateLimited;
    if (err.status >= 500 || err.code === 'unknown_error') return t.common.serverError;
    return err.message;
  }
  return t.common.serverError;
}

type TileStatus = 'idle' | 'connecting' | 'live' | 'error';

/**
 * Lean read-only counterpart of ViewGridPage's StreamTile: same WHEP +
 * watchdog reconnect loop and the same auto-grid tile chrome, minus every
 * owner/admin affordance (no REC toggle, no remote stop, no remove-from-view,
 * no live stats poll — there is no public stats endpoint). Click-to-focus IS
 * offered, same as the authed grid. Credentials come from
 * `publicViewPlayback`, not the authed `api.playback`.
 */
function PublicStreamTile({
  slug,
  stream,
  muted,
  onToggleMute,
  endedAt,
  onSessionEnded,
  onStalled,
  onLive,
  onClick,
}: {
  slug: string;
  stream: ViewStreamInfo;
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
  /** Enters focus mode from the grid, or leaves it when already focused. */
  onClick(): void;
}) {
  const { id, accessible, online } = stream;
  const name = accessible ? stream.name : t.viewGrid.unavailableName;
  const shouldPlay = accessible && online;
  const [status, setStatus] = useState<TileStatus>('idle');
  const [retryNonce, setRetryNonce] = useState(0);
  // Last-progress time of a stalled picture, shown until the page list gives
  // a reason or the tile is live again.
  const [frozenAt, setFrozenAt] = useState<number | null>(null);
  const videoRef = useRef<HTMLVideoElement>(null);
  // Latest page callbacks for the WHEP callbacks, without re-running the effect.
  const reportEnded = useEffectEvent(() => onSessionEnded());
  const reportStalled = useEffectEvent(() => onStalled());
  const reportLive = useEffectEvent(() => onLive());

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
        // Fresh short-lived, "live"-scoped playback credentials on every
        // (re)dial — same convention as the authed grid.
        const creds = await publicViewPlayback(slug, id);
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
        if (err instanceof ApiError && err.status === 404) {
          // Stream left the view or access was revoked; the next 5 s poll
          // updates the tile to its placeholder state.
          setFrozenAt(null);
          setStatus('error');
          return;
        }
        if (err instanceof WhepError && err.status === 404) {
          // `online` is stale (publisher not fully up yet, or just left):
          // redial on a short fixed interval instead of backing off.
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
  }, [id, slug, shouldPlay, retryNonce]);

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
    ? t.publicView.noAccess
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

  return (
    <div
      className="grid-tile"
      onClick={onClick}
      // The tile advertises itself as a button, so it must answer Enter/Space.
      // Guarded on the tile itself: a key press on the mute/retry button inside
      // bubbles up here and must not toggle focus as well.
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
      <div className="tile-overlay">
        <div className="tile-overlay-head">
          <span className="tile-name">
            {stream.kind && <StreamKindIcon kind={stream.kind} />}
            {name}
          </span>
          <span className={statusClassName}>{statusLabel}</span>
        </div>
        {stream.comment && <span className="tile-comment">{stream.comment}</span>}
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
