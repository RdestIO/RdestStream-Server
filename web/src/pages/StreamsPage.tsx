import { useCallback, useEffect, useEffectEvent, useRef, useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { api, ApiError, fetchThumbnail } from '../api/client';
import type {
  AdminStream,
  AppInfo,
  StreamStats,
  TeamSummary,
  ViewerStream,
} from '../api/types';
import { useAuth } from '../auth/AuthContext';
import AppHeader from '../components/AppHeader';
import CardMenu from '../components/CardMenu';
import ConfirmModal from '../components/ConfirmModal';
import Modal from '../components/Modal';
import NameModal from '../components/NameModal';
import NewStreamModal from '../components/NewStreamModal';
import PinModal, { type PinModalData } from '../components/PinModal';
import SourceConfigModal from '../components/SourceConfigModal';
import RestreamModal from '../components/RestreamModal';
import { StreamKindIcon } from '../components/StreamKindIcon';
import {
  formatBitrate,
  formatLastSeen,
  formatUptime,
  t,
} from '../i18n/strings';
import { teamChipStyle } from '../teamColor';
import { stopReasonDetail, stopReasonText } from '../player/stopReason';

const POLL_INTERVAL_MS = 10_000;
/** Live stream parameters (uptime/bitrate/resolution) refresh near real-time. */
const STATS_POLL_MS = 1_000;
/**
 * A card going offline in the stats poll refreshes the list after each of
 * these delays: soon, so its badge and a stored reason follow within ~1–2 s
 * instead of the 10 s cycle, and once more for a stop report that lands a
 * moment late (or a list that still said online the first time).
 */
const OFFLINE_REFRESH_DELAYS_MS = [500, 2_000];
/** The refresh whose applied response ends the card's no_signal hold. */
const HOLD_RELEASE_SLOT = 1;
/** The card shows no_signal at the latest this long after going offline. */
const NO_SIGNAL_HOLD_MAX_MS = 4_000;
/** Minimum gap between two refreshes of the same slot; a later flip waits it out. */
const OFFLINE_REFRESH_MIN_GAP_MS = 2_000;

/** One of OFFLINE_REFRESH_DELAYS_MS: its pending timer, last run and latest due time. */
interface RefreshSlot {
  timer: number | undefined;
  lastAt: number;
  want: number;
}

/** The copy is read while rendering, so a language switch translates an open dialog. */
interface ConfirmState {
  message(): string;
  confirmLabel(): string;
  action(): Promise<unknown>;
}

export default function StreamsPage() {
  const { session } = useAuth();
  const navigate = useNavigate();
  const isAdmin = session?.isAdmin ?? false;

  const [streams, setStreams] = useState<ViewerStream[] | null>(null);
  const [adminById, setAdminById] = useState<ReadonlyMap<string, AdminStream>>(
    new Map(),
  );
  const [loadError, setLoadError] = useState(false);
  const [actionError, setActionError] = useState<string | null>(null);
  const [pinModal, setPinModal] = useState<PinModalData | null>(null);
  const [sourceConfigStream, setSourceConfigStream] = useState<{
    id: string;
    name: string;
  } | null>(null);
  const [restreamStream, setRestreamStream] = useState<{
    id: string;
    name: string;
  } | null>(null);
  const [commentStream, setCommentStream] = useState<ViewerStream | null>(null);
  const [newStreamOpen, setNewStreamOpen] = useState(false);
  const [assignStream, setAssignStream] = useState<ViewerStream | null>(null);
  const [confirm, setConfirm] = useState<ConfirmState | null>(null);
  const [confirmBusy, setConfirmBusy] = useState(false);
  const [appInfo, setAppInfo] = useState<AppInfo | null>(null);
  const [statsById, setStatsById] = useState<ReadonlyMap<string, StreamStats>>(
    new Map(),
  );

  // Stream id → when its card went offline in the stats poll and until when
  // no_signal stays hidden on it. The HOLD_RELEASE_SLOT refresh serving that
  // flip removes the entry once its list is applied; `until` is the cap.
  const [noSignalHold, setNoSignalHold] = useState<
    ReadonlyMap<string, { flipAt: number; until: number }>
  >(new Map());
  // Re-render when the earliest running cap passes; the tick re-arms the
  // timer for the next one.
  const [holdTick, setHoldTick] = useState(0);
  useEffect(() => {
    const now = Date.now();
    let due = Infinity;
    for (const { until } of noSignalHold.values()) {
      if (until > now && until < due) due = until;
    }
    if (due === Infinity) return;
    const timer = window.setTimeout(() => setHoldTick((n) => n + 1), due - now);
    return () => window.clearTimeout(timer);
  }, [noSignalHold, holdTick]);

  // Flip-triggered list refreshes, one slot per OFFLINE_REFRESH_DELAYS_MS.
  const refreshSlotsRef = useRef<RefreshSlot[]>(
    OFFLINE_REFRESH_DELAYS_MS.map(() => ({ timer: undefined, lastAt: 0, want: 0 })),
  );

  // A card's stats-derived `online` (the one it renders) went true → false:
  // hold its no_signal and ask every slot for a refresh at its delay. A slot
  // with a refresh pending keeps it and, if this flip wants a later one,
  // runs again after it (never twice within OFFLINE_REFRESH_MIN_GAP_MS).
  const onStats = useEffectEvent(
    (
      prev: ReadonlyMap<string, StreamStats>,
      next: ReadonlyMap<string, StreamStats>,
    ) => {
      const flipped = (streams ?? [])
        .filter(
          (s) =>
            (prev.get(s.id)?.online ?? s.online) &&
            !(next.get(s.id)?.online ?? s.online),
        )
        .map((s) => s.id);
      if (flipped.length === 0) return;
      const now = Date.now();
      setNoSignalHold((m) => {
        const n = new Map(m);
        for (const id of flipped) {
          n.set(id, { flipAt: now, until: now + NO_SIGNAL_HOLD_MAX_MS });
        }
        return n;
      });
      // Ends the hold of every flip at or before `cutoff`.
      const releaseHolds = (cutoff: number) =>
        setNoSignalHold((m) => {
          let n: Map<string, { flipAt: number; until: number }> | null = null;
          for (const [id, h] of m) {
            if (h.flipAt <= cutoff) {
              n ??= new Map(m);
              n.delete(id);
            }
          }
          return n ?? m;
        });
      const arm = (slot: RefreshSlot, i: number) => {
        const at = Math.max(slot.want, slot.lastAt + OFFLINE_REFRESH_MIN_GAP_MS);
        slot.timer = window.setTimeout(() => {
          slot.timer = undefined;
          // Serves every flip whose delay ends by now.
          const served = Math.max(at, Date.now());
          slot.lastAt = served;
          void load(
            i === HOLD_RELEASE_SLOT
              ? () => releaseHolds(served - OFFLINE_REFRESH_DELAYS_MS[i])
              : undefined,
          );
          if (slot.want > served) arm(slot, i);
        }, Math.max(0, at - Date.now()));
      };
      OFFLINE_REFRESH_DELAYS_MS.forEach((delayMs, i) => {
        const slot = refreshSlotsRef.current[i];
        slot.want = Math.max(slot.want, now + delayMs);
        if (slot.timer === undefined) arm(slot, i);
      });
    },
  );

  // Live parameters poll on their own fast cadence (one batch request for all
  // cards), independent of the 10 s list/thumbnail refresh.
  useEffect(() => {
    let cancelled = false;
    let prev: ReadonlyMap<string, StreamStats> = new Map();
    const tick = async () => {
      if (document.visibilityState !== 'visible') return;
      try {
        const res = await api.streamsStats();
        if (cancelled) return;
        const next = new Map(Object.entries(res.stats));
        onStats(prev, next);
        prev = next;
        setStatsById(next);
      } catch (err) {
        // Liveness unknown (503): cards fall back to the list's `online`.
        // Any other failure keeps the last values.
        if (cancelled) return;
        if (err instanceof ApiError && err.status === 503) {
          prev = new Map();
          setStatsById(new Map());
        }
      }
    };
    void tick();
    const timer = window.setInterval(() => void tick(), STATS_POLL_MS);
    const onVisible = () => {
      if (document.visibilityState === 'visible') void tick();
    };
    document.addEventListener('visibilitychange', onVisible);
    return () => {
      cancelled = true;
      window.clearInterval(timer);
      document.removeEventListener('visibilitychange', onVisible);
      for (const slot of refreshSlotsRef.current) {
        window.clearTimeout(slot.timer);
        slot.timer = undefined;
      }
    };
  }, []);

  useEffect(() => {
    let cancelled = false;
    api
      .appInfo()
      .then((info) => {
        if (!cancelled) setAppInfo(info);
      })
      .catch(() => {});
    return () => {
      cancelled = true;
    };
  }, []);

  // Overlapping loads (10 s cycle, offline refreshes, actions) can resolve
  // out of order: each load takes a sequence number and a response older than
  // the newest applied one is dropped.
  const loadSeqRef = useRef(0);
  const appliedListSeqRef = useRef(0);
  const appliedAdminSeqRef = useRef(0);

  // `onApplied` runs right after a fetched list is set (same render batch),
  // or when the list is dropped because a newer one is already shown.
  const load = useCallback(async (onApplied?: () => void) => {
    const seq = ++loadSeqRef.current;
    try {
      const res = await api.streams();
      if (seq > appliedListSeqRef.current) {
        appliedListSeqRef.current = seq;
        setStreams(res.streams);
        setLoadError(false);
      }
      onApplied?.();
      if (isAdmin) {
        const adm = await api.adminStreams();
        if (seq > appliedAdminSeqRef.current) {
          appliedAdminSeqRef.current = seq;
          setAdminById(new Map(adm.streams.map((s) => [s.id, s])));
        }
      }
    } catch {
      // A failure older than the newest applied list says nothing new.
      if (seq >= appliedListSeqRef.current) setLoadError(true);
    }
  }, [isAdmin]);

  useEffect(() => {
    void load();
    const timer = window.setInterval(() => void load(), POLL_INTERVAL_MS);
    return () => window.clearInterval(timer);
  }, [load]);

  async function run(action: () => Promise<unknown>) {
    try {
      await action();
      await load();
    } catch (err) {
      const msg = err instanceof ApiError ? err.message : t.common.serverError;
      setActionError(`${t.streams.actionError}: ${msg}`);
    }
  }

  function onGeneratePin(stream: ViewerStream) {
    void run(async () => {
      const res = await api.createPin(stream.id);
      setPinModal({
        streamName: stream.name,
        pin: res.pin,
        expiresAt: res.expires_at,
      });
    });
  }

  function onUnpair(stream: ViewerStream) {
    const device = adminById.get(stream.id)?.device;
    if (!device) return;
    setConfirm({
      message: () => t.streams.confirmUnpair(device.name),
      confirmLabel: () => t.streams.menuUnpair,
      action: () => api.deleteDevice(device.id),
    });
  }

  function onToggleRecording(stream: ViewerStream) {
    const enabled = adminById.get(stream.id)?.record_enabled ?? false;
    void run(() => api.setStreamRecording(stream.id, !enabled));
  }

  function onStop(stream: ViewerStream) {
    setConfirm({
      message: () => t.streams.confirmStop(stream.name),
      confirmLabel: () => t.streams.menuStop,
      action: async () => {
        await api.stopStream(stream.id);
        setActionError(null);
      },
    });
  }

  function onDelete(stream: ViewerStream) {
    setConfirm({
      message: () => t.streams.confirmDelete(stream.name),
      confirmLabel: () => t.streams.menuDelete,
      action: () => api.deleteStream(stream.id),
    });
  }

  async function onConfirm() {
    if (!confirm || confirmBusy) return;
    setConfirmBusy(true);
    await run(confirm.action);
    setConfirmBusy(false);
    setConfirm(null);
  }

  return (
    <div className="page">
      <AppHeader
        active="streams"
        actions={
          <>
            {appInfo?.available && (
              <a className="btn" href="/api/v1/app/download">
                {appInfo.version
                  ? t.streams.downloadAppVersion(appInfo.version)
                  : t.streams.downloadApp}
              </a>
            )}
            {isAdmin && (
              <button
                className="btn primary"
                onClick={() => setNewStreamOpen(true)}
              >
                {t.streams.newStream}
              </button>
            )}
          </>
        }
      />

      <main className="content wide">
        {loadError && <p className="error-text">{t.streams.loadError}</p>}
        {actionError && (
          <div className="notice error-notice">
            <span>{actionError}</span>
            <button
              className="btn icon"
              aria-label={t.common.dismissAria}
              onClick={() => setActionError(null)}
            >
              &times;
            </button>
          </div>
        )}
        {streams === null && !loadError && (
          <p className="muted">{t.common.loading}</p>
        )}
        {streams !== null && streams.length === 0 && (
          <p className="muted">
            {isAdmin ? t.streams.emptyAdmin : t.streams.emptyViewer}
          </p>
        )}

        <div className="cards">
          {streams?.map((stream) => {
            const stats = statsById.get(stream.id);
            // Prefer the fast stats poll for online state so the tile reacts in
            // ~1 s; fall back to the slower list until the first stats arrive.
            const online = stats?.online ?? stream.online;
            return (
            <div className="card stream-card" key={stream.id}>
              <StreamThumb id={stream.id} online={online} />
              {online && stats && stats.uptime_seconds !== null && (
                <p className="muted small card-stats">
                  {formatUptime(stats.uptime_seconds)}
                  {stats.bitrate_kbps !== null &&
                    ` · ${formatBitrate(stats.bitrate_kbps)}`}
                  {stats.resolution && ` · ${stats.resolution}`}
                </p>
              )}
              <div className="stream-card-head">
                <h2 className="stream-name">
                  <StreamKindIcon kind={stream.kind} />
                  {stream.name}
                </h2>
                {isAdmin && (
                  <CardMenu
                    items={[
                      ...(stream.kind === 'device'
                        ? [
                            {
                              label: t.streams.menuPin,
                              onClick: () => onGeneratePin(stream),
                            },
                          ]
                        : [
                            {
                              label: t.streams.menuSourceConfig,
                              onClick: () =>
                                setSourceConfigStream({
                                  id: stream.id,
                                  name: stream.name,
                                }),
                            },
                          ]),
                      {
                        label: t.streams.menuRestream,
                        onClick: () =>
                          setRestreamStream({
                            id: stream.id,
                            name: stream.name,
                          }),
                      },
                      {
                        label: t.streams.menuComment,
                        onClick: () => setCommentStream(stream),
                      },
                      {
                        label: t.streams.menuAssignTeam,
                        onClick: () => setAssignStream(stream),
                      },
                      {
                        label: adminById.get(stream.id)?.record_enabled
                          ? t.streams.menuRecordingDisable
                          : t.streams.menuRecordingEnable,
                        onClick: () => onToggleRecording(stream),
                      },
                      ...(stream.kind === 'device' && online
                        ? [
                            {
                              label: t.streams.menuStop,
                              onClick: () => onStop(stream),
                            },
                          ]
                        : []),
                      ...(stream.kind === 'device'
                        ? [
                            {
                              label: t.streams.menuUnpair,
                              disabled: !adminById.get(stream.id)?.device,
                              onClick: () => onUnpair(stream),
                            },
                          ]
                        : []),
                      {
                        label: t.streams.menuDelete,
                        danger: true,
                        onClick: () => onDelete(stream),
                      },
                    ]}
                  />
                )}
              </div>

              <div className="stream-badges">
                <span className={`badge ${stream.online ? 'live' : 'offline'}`}>
                  <span className="dot" />
                  {stream.online ? t.streams.live : t.streams.offline}
                </span>
                {isAdmin &&
                  (() => {
                    const recording =
                      adminById.get(stream.id)?.record_enabled ?? false;
                    return (
                      <button
                        type="button"
                        className={`rec-toggle${recording ? ' on' : ''}`}
                        title={
                          recording
                            ? t.viewGrid.recStop
                            : t.viewGrid.recStart
                        }
                        aria-label={
                          recording
                            ? t.viewGrid.recStop
                            : t.viewGrid.recStart
                        }
                        aria-pressed={recording}
                        onClick={() => onToggleRecording(stream)}
                      >
                        <span className="rec-dot" />
                        REC
                      </button>
                    );
                  })()}
                {stream.team && (
                  <span
                    className="team-chip"
                    style={teamChipStyle(stream.team.color)}
                    title={stream.team.name}
                  >
                    {stream.team.name}
                  </span>
                )}
              </div>

              {!online &&
                (() => {
                  const hold = noSignalHold.get(stream.id);
                  const held =
                    stream.stop_reason === 'no_signal' &&
                    hold !== undefined &&
                    Date.now() < hold.until;
                  const reason = stopReasonText(
                    held ? null : stream.stop_reason,
                    stream.kind,
                  );
                  return reason ? (
                    <p className="muted small stop-reason">
                      {reason}
                      <br />
                      {stopReasonDetail(stream.stop_reason_at, undefined, stream.stop_reason)}
                    </p>
                  ) : null;
                })()}

              {stream.comment && (
                <p className="stream-comment">{stream.comment}</p>
              )}
              {stream.kind === 'device' && (
                <p className="muted device-line">
                  {stream.device
                    ? `${stream.device.name} · ${formatLastSeen(stream.device.last_seen_at)}`
                    : t.streams.noDevice}
                </p>
              )}
              {stream.kind === 'external' && !stream.comment && (
                <p className="muted device-line">
                  {t.streams.kindExternalIconTitle}
                </p>
              )}

              <div className="stream-actions">
                <button
                  className="btn primary"
                  onClick={() =>
                    navigate(`/watch/${stream.id}`, {
                      state: { name: stream.name, kind: stream.kind },
                    })
                  }
                >
                  {t.streams.watch}
                </button>
                <button
                  className="btn"
                  onClick={() =>
                    navigate(`/recordings/${stream.id}`, {
                      state: { name: stream.name },
                    })
                  }
                >
                  {t.streams.recordings}
                </button>
              </div>
            </div>
            );
          })}
        </div>
      </main>

      {pinModal && <PinModal data={pinModal} onClose={() => setPinModal(null)} />}

      {sourceConfigStream && (
        <SourceConfigModal
          streamId={sourceConfigStream.id}
          streamName={sourceConfigStream.name}
          loadCredentials={api.streamCredentials}
          onClose={() => setSourceConfigStream(null)}
        />
      )}

      {restreamStream && (
        <RestreamModal
          scope="admin"
          streamId={restreamStream.id}
          streamName={restreamStream.name}
          onClose={() => setRestreamStream(null)}
        />
      )}

      {commentStream && (
        <NameModal
          title={t.streams.commentTitle}
          label={t.streams.commentLabel}
          placeholder={t.streams.commentPlaceholder}
          submitLabel={t.streams.commentSave}
          initialValue={commentStream.comment}
          allowEmpty
          errorFor={(err) =>
            err instanceof ApiError ? err.message : t.common.serverError
          }
          onSubmit={async (comment) => {
            await api.setStreamComment(commentStream.id, comment);
            setCommentStream(null);
            await load();
          }}
          onClose={() => setCommentStream(null)}
        />
      )}

      {newStreamOpen && (
        <NewStreamModal
          onCreate={(name, kind) => api.createStream(name, kind)}
          onCreated={async (stream) => {
            setNewStreamOpen(false);
            await load();
            if (stream.kind === 'external') {
              setSourceConfigStream({ id: stream.id, name: stream.name });
            } else {
              // Device stream: go straight to a pairing PIN + QR code.
              try {
                const res = await api.createPin(stream.id);
                setPinModal({
                  streamName: stream.name,
                  pin: res.pin,
                  expiresAt: res.expires_at,
                });
              } catch (err) {
                const msg =
                  err instanceof ApiError ? err.message : t.common.serverError;
                setActionError(`${t.streams.actionError}: ${msg}`);
              }
            }
          }}
          onClose={() => setNewStreamOpen(false)}
        />
      )}

      {assignStream && (
        <AssignTeamModal
          stream={assignStream}
          onDone={async () => {
            setAssignStream(null);
            await load();
          }}
          onClose={() => setAssignStream(null)}
        />
      )}

      {confirm && (
        <ConfirmModal
          message={confirm.message()}
          confirmLabel={confirm.confirmLabel()}
          danger
          busy={confirmBusy}
          onConfirm={() => void onConfirm()}
          onCancel={() => setConfirm(null)}
        />
      )}
    </div>
  );
}

/**
 * Live thumbnail + compact stats (uptime, bitrate) of an online stream.
 * ONE combined effect per card: both requests go out together every 10 s
 * while the tab is visible — no separate pollers, no request storms.
 * The JPEG needs the Authorization header, so it is fetched as a Blob and
 * shown through an object URL (the previous one is revoked). The thumbnail
 * area hides entirely when no frame is available (404 / capture failure).
 */
/**
 * Fixed 16:9 tile at the top of a stream card. While the stream is online it
 * shows a live thumbnail refreshed every 10 s (the JPEG needs the auth header,
 * so it's fetched as a Blob and shown via an object URL). Offline — or online
 * but with no frame yet — it shows a same-sized placeholder instead of
 * collapsing, so the card layout stays stable.
 */
function StreamThumb({ id, online }: { id: string; online: boolean }) {
  const [src, setSrc] = useState<string | null>(null);
  const srcRef = useRef<string | null>(null);

  useEffect(() => {
    const swap = (url: string | null) => {
      if (srcRef.current) URL.revokeObjectURL(srcRef.current);
      srcRef.current = url;
      setSrc(url);
    };
    if (!online) {
      swap(null);
      return;
    }
    let cancelled = false;
    const tick = async () => {
      if (document.visibilityState !== 'visible') return;
      try {
        const blob = await fetchThumbnail(id);
        if (!cancelled) swap(URL.createObjectURL(blob));
      } catch {
        if (!cancelled) swap(null);
      }
    };
    void tick();
    const timer = window.setInterval(() => void tick(), POLL_INTERVAL_MS);
    const onVisible = () => {
      if (document.visibilityState === 'visible') void tick();
    };
    document.addEventListener('visibilitychange', onVisible);
    return () => {
      cancelled = true;
      window.clearInterval(timer);
      document.removeEventListener('visibilitychange', onVisible);
      if (srcRef.current) URL.revokeObjectURL(srcRef.current);
      srcRef.current = null;
    };
  }, [id, online]);

  if (online && src) return <img className="stream-thumb" src={src} alt="" />;
  return (
    <div className="stream-thumb-placeholder">
      <span>{online ? t.streams.connecting : t.streams.offline}</span>
    </div>
  );
}

function AssignTeamModal({
  stream,
  onDone,
  onClose,
}: {
  stream: ViewerStream;
  onDone(): Promise<void>;
  onClose(): void;
}) {
  const [teams, setTeams] = useState<TeamSummary[] | null>(null);
  const [loadFailed, setLoadFailed] = useState(false);
  const [selected, setSelected] = useState<string>(stream.team?.id ?? '');
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    let cancelled = false;
    api
      .teams()
      .then((res) => {
        if (!cancelled) setTeams(res.teams);
      })
      .catch(() => {
        if (!cancelled) setLoadFailed(true);
      });
    return () => {
      cancelled = true;
    };
  }, []);

  async function save() {
    if (busy) return;
    setBusy(true);
    setError(null);
    try {
      await api.setStreamTeam(stream.id, selected === '' ? null : selected);
      await onDone();
    } catch (err) {
      setError(err instanceof ApiError ? err.message : t.common.serverError);
      setBusy(false);
    }
  }

  return (
    <Modal onClose={onClose}>
      <h2>{t.streams.assignTeamTitle(stream.name)}</h2>
      {loadFailed && <p className="error-text">{t.streams.teamsLoadError}</p>}
      {teams === null && !loadFailed && (
        <p className="muted">{t.common.loading}</p>
      )}
      {teams !== null && (
        <div className="modal-form">
          <label htmlFor="assign-team-select">{t.streams.assignTeamLabel}</label>
          <select
            id="assign-team-select"
            value={selected}
            onChange={(e) => setSelected(e.target.value)}
          >
            <option value="">{t.streams.noTeamOption}</option>
            {teams.map((team) => (
              <option key={team.id} value={team.id}>
                {team.name}
              </option>
            ))}
          </select>
          {error && <p className="error-text">{error}</p>}
          <div className="modal-actions">
            <button className="btn" onClick={onClose} disabled={busy}>
              {t.common.cancel}
            </button>
            <button className="btn primary" onClick={() => void save()} disabled={busy}>
              {t.streams.save}
            </button>
          </div>
        </div>
      )}
    </Modal>
  );
}
