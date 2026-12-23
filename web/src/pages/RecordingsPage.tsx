import { useCallback, useEffect, useRef, useState } from 'react';
import { Link, useLocation, useParams } from 'react-router-dom';
import { api, ApiError, recordingMediaUrl } from '../api/client';
import type { Recording } from '../api/types';
import { useAuth } from '../auth/AuthContext';
import ConfirmModal from '../components/ConfirmModal';
import NameModal from '../components/NameModal';
import { formatBytes, formatDate, formatDuration, formatTime, t } from '../i18n/strings';

/** Stable list key: upload id for app recordings, start time for server ones. */
function recordingKey(rec: Recording): string {
  return rec.source === 'app' ? `app:${rec.id}` : `server:${rec.start}`;
}

/** Source marker and device name of an app-uploaded recording. */
function AppMark({ rec }: { rec: Recording }) {
  return (
    <>
      <span className="rec-source">{t.recordings.fromApp}</span>
      {rec.device_name && (
        <span className="muted small"> {rec.device_name}</span>
      )}
    </>
  );
}

/** Recordings of one stream, grouped by day, with an inline player. */
export default function RecordingsPage() {
  const { id } = useParams<{ id: string }>();
  const location = useLocation();
  const { session } = useAuth();
  const isAdmin = session?.isAdmin ?? false;
  const stateName =
    typeof (location.state as { name?: unknown } | null)?.name === 'string'
      ? (location.state as { name: string }).name
      : null;

  const [name, setName] = useState<string | null>(stateName);
  const [recordings, setRecordings] = useState<Recording[] | null>(null);
  // Errors as t.recordings keys, translated while rendering.
  const [error, setError] = useState<'notFound' | 'forbidden' | 'unavailable' | 'loadError' | null>(
    null,
  );
  const [recordEnabled, setRecordEnabled] = useState<boolean | null>(null);
  const [selected, setSelected] = useState<Recording | null>(null);
  const [actionError, setActionError] = useState<'deleteError' | 'downloadError' | null>(null);
  const [renameTarget, setRenameTarget] = useState<Recording | null>(null);
  const [deleteTarget, setDeleteTarget] = useState<Recording | null>(null);
  const [deleteBusy, setDeleteBusy] = useState(false);

  // Recordings list (also reloaded after a rename).
  const load = useCallback(async () => {
    if (!id) return;
    try {
      const res = await api.recordings(id);
      setRecordings(res.recordings);
      // The player plays a URL of the list it was opened from; close it when
      // its recording is no longer listed.
      setSelected((sel) =>
        sel && res.recordings.some((r) => recordingKey(r) === recordingKey(sel)) ? sel : null,
      );
      setError(null);
    } catch (err) {
      if (err instanceof ApiError && err.status === 404) {
        setError('notFound');
      } else if (err instanceof ApiError && err.status === 403) {
        setError('forbidden');
      } else if (err instanceof ApiError && err.code === 'playback_unavailable') {
        setError('unavailable');
      } else {
        setError('loadError');
      }
    }
  }, [id]);

  useEffect(() => {
    void load();
  }, [load]);

  // Stream name for the header (deep links) — and, for admins, whether
  // recording is currently enabled (for the empty-state hint).
  useEffect(() => {
    if (!id || !session) return;
    let cancelled = false;
    if (name === null) {
      void api
        .streams()
        .then((res) => {
          if (cancelled) return;
          const found = res.streams.find((s) => s.id === id);
          if (found) setName(found.name);
        })
        .catch(() => {});
    }
    if (isAdmin) {
      void api
        .adminStreams()
        .then((res) => {
          if (cancelled) return;
          const found = res.streams.find((s) => s.id === id);
          if (found) setRecordEnabled(found.record_enabled);
        })
        .catch(() => {});
    }
    return () => {
      cancelled = true;
    };
  }, [id, name, session, isAdmin]);

  async function doDelete() {
    if (!id || !deleteTarget || deleteBusy) return;
    setDeleteBusy(true);
    try {
      if (deleteTarget.source === 'app' && deleteTarget.id) {
        await api.deleteUpload(id, deleteTarget.id);
      } else {
        await api.deleteRecording(id, deleteTarget.start, deleteTarget.end);
      }
      if (selected && recordingKey(selected) === recordingKey(deleteTarget)) {
        setSelected(null);
      }
      setDeleteTarget(null);
      setActionError((e) => (e === 'deleteError' ? null : e));
      await load();
    } catch (err) {
      // Part of a recording may be gone: its URL no longer holds, and the
      // list shows what is left. recording_changed: the recording changed
      // since the list was loaded and nothing was deleted; the reload shows
      // it as it is now.
      if (selected && recordingKey(selected) === recordingKey(deleteTarget)) {
        setSelected(null);
      }
      setDeleteTarget(null);
      if (!(err instanceof ApiError && err.status === 409 && err.code === 'recording_changed')) {
        setActionError('deleteError');
      }
      await load();
    } finally {
      setDeleteBusy(false);
    }
  }

  async function download(recording: Recording) {
    if (!id) return;
    try {
      const creds = await api.playback(id);
      const a = document.createElement('a');
      a.href = recordingMediaUrl(id, recording, creds.password);
      a.download = `${name ?? t.recordings.defaultFileName} ${formatTime(recording.start)}.mp4`;
      document.body.appendChild(a);
      a.click();
      a.remove();
    } catch {
      setActionError('downloadError');
    }
  }

  const days = groupByDay(recordings ?? []);
  // The listed state of the recording in the player, from the latest list.
  const playing =
    selected && recordings?.find((r) => recordingKey(r) === recordingKey(selected));

  return (
    <div className="page">
      <header className="topbar">
        <div className="topbar-title">
          <Link className="btn" to="/">
            &larr; {t.recordings.back}
          </Link>
          <h1>
            {t.recordings.title}
            {name ? ` — ${name}` : ''}
          </h1>
        </div>
      </header>

      <main className="content">
        {error && <p className="error-text">{t.recordings[error]}</p>}
        {actionError && (
          <div className="notice error-notice">
            <span>{t.recordings[actionError]}</span>
            <button
              className="btn icon"
              aria-label={t.common.dismissAria}
              onClick={() => setActionError(null)}
            >
              &times;
            </button>
          </div>
        )}
        {recordings === null && !error && (
          <p className="muted">{t.common.loading}</p>
        )}

        {recordings !== null && recordings.length === 0 && (
          <>
            <p className="muted">{t.recordings.empty}</p>
            {isAdmin && recordEnabled === false && (
              <p className="muted small">{t.recordings.disabledHint}</p>
            )}
          </>
        )}

        {id && selected && (
          <RecordingPlayer
            streamId={id}
            recording={selected}
            inProgress={(playing ?? selected).in_progress === true}
            onClose={() => setSelected(null)}
            onStale={() => {
              setSelected(null);
              void load();
            }}
          />
        )}

        {days.map((day) => (
          <section className="section" key={day.label}>
            <h2 className="rec-day-title">{day.label}</h2>
            <ul className="list">
              {day.recordings.map((rec) => (
                <li className="list-row" key={recordingKey(rec)}>
                  <button
                    className={`rec-row-btn${selected && recordingKey(selected) === recordingKey(rec) ? ' active' : ''}`}
                    onClick={() => setSelected(rec)}
                  >
                    {rec.name ? (
                      <span className="rec-row-label">
                        <strong>{rec.name}</strong>
                        <span className="muted small">
                          {timeRange(rec)} · {formatDuration(rec.duration_seconds)}
                          {pieceCount(rec)}
                          {rec.size_bytes !== null &&
                            ` · ${formatBytes(rec.size_bytes)}`}
                        </span>
                        {rec.source === 'app' && (
                          <span className="rec-row-app">
                            <AppMark rec={rec} />
                          </span>
                        )}
                      </span>
                    ) : (
                      <>
                        {timeRange(rec)} · {formatDuration(rec.duration_seconds)}
                        {pieceCount(rec)}
                        {rec.size_bytes !== null && (
                          <span className="muted">
                            {' '}
                            · {formatBytes(rec.size_bytes)}
                          </span>
                        )}
                        {rec.source === 'app' && <AppMark rec={rec} />}
                      </>
                    )}
                  </button>
                  {isAdmin && (
                    <button
                      className="btn icon"
                      aria-label={t.recordings.rename}
                      title={t.recordings.rename}
                      onClick={() => setRenameTarget(rec)}
                    >
                      &#9998;
                    </button>
                  )}
                  {isAdmin && (
                    <button
                      className="btn icon danger"
                      aria-label={t.recordings.delete}
                      title={t.recordings.delete}
                      disabled={rec.in_progress === true}
                      onClick={() => setDeleteTarget(rec)}
                    >
                      &#128465;
                    </button>
                  )}
                  <button className="btn" onClick={() => void download(rec)}>
                    {t.recordings.download}
                  </button>
                </li>
              ))}
            </ul>
          </section>
        ))}
      </main>

      {deleteTarget && (
        <ConfirmModal
          message={t.recordings.confirmDelete(
            deleteTarget.name
              ? t.recordings.namedRecording(deleteTarget.name, timeRange(deleteTarget))
              : timeRange(deleteTarget),
          )}
          confirmLabel={t.recordings.delete}
          danger
          busy={deleteBusy}
          onConfirm={() => void doDelete()}
          onCancel={() => setDeleteTarget(null)}
        />
      )}

      {id && renameTarget && (
        <NameModal
          title={t.recordings.renameTitle}
          label={t.recordings.renameLabel}
          placeholder={t.recordings.renamePlaceholder}
          submitLabel={t.recordings.renameSave}
          maxLength={100}
          initialValue={renameTarget.name ?? ''}
          allowEmpty
          errorFor={(err) =>
            err instanceof ApiError ? err.message : t.common.serverError
          }
          onSubmit={async (newName) => {
            if (renameTarget.source === 'app' && renameTarget.id) {
              await api.setUploadLabel(id, renameTarget.id, newName);
            } else {
              await api.setRecordingLabel(id, renameTarget.start, newName);
            }
            setRenameTarget(null);
            await load();
          }}
          onClose={() => setRenameTarget(null)}
        />
      )}
    </div>
  );
}

/**
 * One console line per media error: what the browser reports and what the
 * player does about it. Never the URL (it carries the playback token).
 */
function logMediaError(
  video: HTMLVideoElement,
  retry: number,
  outcome: 'retry' | 'skip' | 'end' | 'error-shown' | 'closed',
  skip?: { from: number; to: number },
) {
  console.warn('[recording-player]', {
    code: video.error?.code,
    message: video.error?.message,
    at: video.currentTime,
    networkState: video.networkState,
    readyState: video.readyState,
    size: `${video.videoWidth}x${video.videoHeight}`,
    retry,
    outcome,
    ...skip,
  });
}

/** Seconds playback must go on past a failure before a retry is armed again. */
const RETRY_REARM_PROGRESS = 2;
/** Most retries per opened recording per minute. */
const RETRY_CAP = 3;
/** MediaError.MEDIA_ERR_DECODE: frames the decoder refuses (damaged by packet loss). */
const MEDIA_ERR_DECODE = 3;
/** A damaged spot is skipped in 1 s steps, up to this many seconds past its first failure. */
const DECODE_SKIP_MAX = 10;
/** Most skip steps per opened recording. */
const DECODE_SKIP_CAP = 60;
/**
 * A decode error this far before a damaged spot's first failure (the browser
 * decodes from the keyframe before a target) still belongs to that spot.
 */
const DECODE_SPOT_BEFORE = 5;

/** What a reload restores: position and playback state. */
interface Resume {
  at: number;
  playing: boolean;
  rate: number;
  volume: number;
  muted: boolean;
}

/**
 * Inline player. Fetches a fresh playback token per recording; when the
 * <video> element errors (typically an expired token on a late seek), it
 * refreshes the token and requests the media again at the same position,
 * once until playback went on past that position. An error before that is
 * final: a recording in progress (inProgress: its state in the latest list)
 * may have been regrouped while it grows (onStale); a closed one shows the
 * player error. A decode error (damaged frames) is skipped instead, see
 * skipDamage. Every reload keeps the position and the playback state.
 */
function RecordingPlayer({
  streamId,
  recording,
  inProgress,
  onClose,
  onStale,
}: {
  streamId: string;
  recording: Recording;
  inProgress: boolean;
  onClose(): void;
  onStale(): void;
}) {
  const videoRef = useRef<HTMLVideoElement>(null);
  const [src, setSrc] = useState<string | null>(null);
  const [failed, setFailed] = useState(false);
  // resumeRef: position and playback state a reloaded source takes on.
  // playingRef: whether the viewer wants it playing (the element autoplays;
  // play and pause events follow the viewer).
  const resumeRef = useRef<Resume | null>(null);
  const playingRef = useRef(true);
  // A damaged spot being skipped: where it first failed and how many 1 s
  // steps past it were tried. skipStepsRef counts the steps of the opened
  // recording (DECODE_SKIP_CAP).
  const spotRef = useRef<{ origin: number; steps: number } | null>(null);
  const skipStepsRef = useRef(0);
  // armedRef: a media error may refresh the token and retry. It is disarmed
  // by a retry and armed again only once playback went on at least
  // RETRY_REARM_PROGRESS s past progressFromRef: the position of the failure,
  // or where the user sought to since. retryTimesRef caps the retries
  // (RETRY_CAP per minute). retriesRef numbers the retried URLs: a token
  // refreshed within the second it was issued is the same string, and the
  // element only requests the media again for another URL (the server
  // ignores "retry").
  const armedRef = useRef(true);
  const progressFromRef = useRef(0);
  const retryTimesRef = useRef<number[]>([]);
  const retriesRef = useRef(0);

  useEffect(() => {
    resumeRef.current = null;
    playingRef.current = true;
    spotRef.current = null;
    skipStepsRef.current = 0;
    armedRef.current = true;
    progressFromRef.current = 0;
    retryTimesRef.current = [];
    retriesRef.current = 0;
    setFailed(false);
    setSrc(null);
    let cancelled = false;
    api
      .playback(streamId)
      .then((creds) => {
        if (!cancelled) {
          setSrc(recordingMediaUrl(streamId, recording, creds.password));
        }
      })
      .catch(() => {
        if (!cancelled) setFailed(true);
      });
    return () => {
      cancelled = true;
    };
  }, [streamId, recording]);

  // The source failed for good: for a recording in progress that can be a
  // regrouping (the list is reloaded and the player closed), otherwise the
  // player error shows.
  function giveUp() {
    if (inProgress) {
      onStale();
    } else {
      setFailed(true);
    }
  }

  // reload loads the media again with a fresh token (and a new URL, see
  // retriesRef), to resume at resume.
  function reload(resume: Resume, n: number) {
    resumeRef.current = resume;
    api
      .playback(streamId)
      .then((creds) =>
        setSrc(`${recordingMediaUrl(streamId, recording, creds.password)}&retry=${n}`),
      )
      .catch(giveUp);
  }

  function snapshot(video: HTMLVideoElement, at: number): Resume {
    return { at, playing: playingRef.current, rate: video.playbackRate, volume: video.volume, muted: video.muted };
  }

  // Damaged frames the decoder refuses: resume 1 s past the spot's first
  // failure, then 2 s, … up to DECODE_SKIP_MAX s (a browser seeks to the
  // keyframe before a target and decodes forward, so the target must get past
  // the next clean keyframe). Playback going on 2 s ends the spot (onTimeUpdate).
  function skipDamage(video: HTMLVideoElement) {
    const at = video.currentTime;
    let spot = spotRef.current;
    if (!spot || at < spot.origin - DECODE_SPOT_BEFORE || at > spot.origin + DECODE_SKIP_MAX + RETRY_REARM_PROGRESS) {
      spot = { origin: at, steps: 0 };
    }
    if (spot.steps >= DECODE_SKIP_MAX || skipStepsRef.current >= DECODE_SKIP_CAP) {
      logMediaError(video, retriesRef.current, inProgress ? 'closed' : 'error-shown');
      spotRef.current = null;
      giveUp();
      return;
    }
    const to = spot.origin + spot.steps + 1;
    const end = Number.isFinite(video.duration) && video.duration > 0 ? video.duration : recording.duration_seconds;
    if (to >= end) {
      // The damage runs to the end of the recording: it ends there.
      logMediaError(video, retriesRef.current, 'end', { from: at, to: end });
      spotRef.current = null;
      return;
    }
    spotRef.current = { origin: spot.origin, steps: spot.steps + 1 };
    skipStepsRef.current++;
    progressFromRef.current = to;
    const n = ++retriesRef.current;
    logMediaError(video, n, 'skip', { from: at, to });
    reload(snapshot(video, to), n);
  }

  function onVideoError() {
    const video = videoRef.current;
    if (!video || !src) return;
    if (video.error?.code === MEDIA_ERR_DECODE) {
      skipDamage(video);
      return;
    }
    // One transparent refresh (an expired token); an error before playback
    // went on past the last failure is not token expiry.
    const now = Date.now();
    const recent = retryTimesRef.current.filter((at) => now - at < 60_000);
    if (!armedRef.current || recent.length >= RETRY_CAP) {
      logMediaError(video, retriesRef.current, inProgress ? 'closed' : 'error-shown');
      giveUp();
      return;
    }
    armedRef.current = false;
    retryTimesRef.current = [...recent, now];
    progressFromRef.current = video.currentTime;
    const n = ++retriesRef.current;
    logMediaError(video, n, 'retry');
    reload(snapshot(video, video.currentTime), n);
  }

  function onSeeking() {
    const video = videoRef.current;
    if (video) progressFromRef.current = video.currentTime;
  }

  function onTimeUpdate() {
    const video = videoRef.current;
    if (
      video &&
      !video.paused &&
      !video.seeking &&
      video.currentTime >= progressFromRef.current + RETRY_REARM_PROGRESS
    ) {
      armedRef.current = true;
      spotRef.current = null;
    }
  }

  // A reloaded source takes on the position and the playback state it had
  // (a reload resets the rate, and the element would autoplay).
  function onLoadedMetadata() {
    const video = videoRef.current;
    const resume = resumeRef.current;
    if (!video || !resume) return;
    resumeRef.current = null;
    video.playbackRate = resume.rate;
    video.volume = resume.volume;
    video.muted = resume.muted;
    if (resume.at > 0) video.currentTime = resume.at;
    if (resume.playing) {
      void video.play().catch(() => {});
    } else {
      video.pause();
    }
  }

  return (
    <section className="card rec-player">
      <div className="section-head">
        <h2>{t.recordings.nowPlaying(timeRange(recording))}</h2>
        <button className="btn" onClick={onClose}>
          {t.recordings.closePlayer}
        </button>
      </div>
      {failed && <p className="error-text">{t.recordings.playerError}</p>}
      {!failed && src === null && <p className="muted">{t.common.loading}</p>}
      {!failed && src !== null && (
        <video
          ref={videoRef}
          src={src}
          controls
          autoPlay
          playsInline
          onError={onVideoError}
          onLoadedMetadata={onLoadedMetadata}
          onSeeking={onSeeking}
          onTimeUpdate={onTimeUpdate}
          onPlay={() => (playingRef.current = true)}
          onPause={() => (playingRef.current = false)}
        />
      )}
    </section>
  );
}

// --- formatting helpers (active UI locale) ---

/**
 * "HH:MM–HH:MM" start–end range of a recording: the end from the list (the
 * wall-clock end of its last piece), else start + duration.
 */
function timeRange(rec: Recording): string {
  const end = rec.end
    ? new Date(rec.end)
    : new Date(new Date(rec.start).getTime() + rec.duration_seconds * 1000);
  return `${formatTime(rec.start)}–${formatTime(end)}`;
}

/** " · n parts" for a recording of more than one piece. */
function pieceCount(rec: Recording): string {
  const n = rec.piece_count ?? 1;
  return n > 1 ? ` · ${t.recordings.pieces(n)}` : '';
}

interface DayGroup {
  label: string;
  recordings: Recording[];
}

/** Groups recordings (already newest-first) by local calendar day. */
function groupByDay(recordings: Recording[]): DayGroup[] {
  const out: DayGroup[] = [];
  for (const rec of recordings) {
    const label = formatDate(rec.start, {
      weekday: 'long',
      day: 'numeric',
      month: 'long',
      year: 'numeric',
    });
    const last = out[out.length - 1];
    if (last && last.label === label) {
      last.recordings.push(rec);
    } else {
      out.push({ label, recordings: [rec] });
    }
  }
  return out;
}
