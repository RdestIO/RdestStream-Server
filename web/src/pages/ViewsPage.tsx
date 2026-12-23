import { useCallback, useEffect, useRef, useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { api, ApiError } from '../api/client';
import type {
  MyTeam,
  PublicViewLinkState,
  SharedViewSummary,
  TeamRef,
  ViewSummary,
  ViewerStream,
} from '../api/types';
import { useAuth } from '../auth/AuthContext';
import AppHeader from '../components/AppHeader';
import CardMenu from '../components/CardMenu';
import type { MenuItem } from '../components/CardMenu';
import ConfirmModal from '../components/ConfirmModal';
import CopyField from '../components/CopyField';
import Modal from '../components/Modal';
import { t } from '../i18n/strings';
import { teamChipStyle } from '../teamColor';

export const MAX_VIEW_STREAMS = 16;

type LinkOwner = { isAdmin: boolean; publicLinkAdmin: boolean; teams: MyTeam[] };

/** Whether a public link of a view owned by `owner` shows a stream of
 *  `team`: every stream while the server records the owner as an admin
 *  (publicLinkAdmin), otherwise only streams of teams the owner leads
 *  (server: publicViewOwnerAdmin, publicStreamAccessible). */
export function publicLinkShows(team: TeamRef | null | undefined, owner: LinkOwner): boolean {
  if (owner.publicLinkAdmin) return true;
  return !!team && owner.teams.some((tm) => tm.id === team.id && tm.role === 'lead');
}

/** Whether `owner` may publish a view but its link would hide some streams. */
function marksPublicLink(owner: LinkOwner | null | undefined): boolean {
  return (
    !!owner &&
    !owner.publicLinkAdmin &&
    (owner.isAdmin || owner.teams.some((tm) => tm.role === 'lead'))
  );
}

export default function ViewsPage() {
  const navigate = useNavigate();
  const { session, refreshMe } = useAuth();
  // Publishing a public link is gated server-side to admins and team leads
  // (an ordinary member who owns a view still cannot expose it publicly);
  // hiding the menu item for everyone else here is purely a UX nicety — the
  // server re-checks this on every publish/unpublish call regardless.
  const canPublish =
    session?.isAdmin || (session?.teams.some((tm) => tm.role === 'lead') ?? false);
  const [views, setViews] = useState<ViewSummary[] | null>(null);
  const [shared, setShared] = useState<SharedViewSummary[]>([]);
  const [loadError, setLoadError] = useState(false);
  const [actionError, setActionError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [editorOpen, setEditorOpen] = useState(false);
  const [editing, setEditing] = useState<ViewSummary | null>(null);
  const [sharing, setSharing] = useState<ViewSummary | null>(null);
  const [publicLinkFor, setPublicLinkFor] = useState<ViewSummary | null>(null);
  const [toDelete, setToDelete] = useState<ViewSummary | null>(null);
  const [deleteBusy, setDeleteBusy] = useState(false);
  const noticeTimer = useRef<number | undefined>(undefined);

  const load = useCallback(async () => {
    try {
      const res = await api.views();
      setViews(res.views);
      setShared(res.shared);
      setLoadError(false);
    } catch {
      setLoadError(true);
    }
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  // The marks of streams a public link hides follow the server's record of
  // the owner (public_link_admin), which a directory sync can change.
  useEffect(() => {
    void refreshMe();
  }, [refreshMe]);

  useEffect(() => {
    if (!notice) return;
    window.clearTimeout(noticeTimer.current);
    noticeTimer.current = window.setTimeout(() => setNotice(null), 4000);
    return () => window.clearTimeout(noticeTimer.current);
  }, [notice]);

  async function onDeleteConfirmed() {
    if (!toDelete || deleteBusy) return;
    setDeleteBusy(true);
    try {
      await api.deleteView(toDelete.id);
      await load();
    } catch (err) {
      const msg = err instanceof ApiError ? err.message : t.common.serverError;
      setActionError(`${t.streams.actionError}: ${msg}`);
    } finally {
      setDeleteBusy(false);
      setToDelete(null);
    }
  }

  function viewMenuItems(view: ViewSummary): MenuItem[] {
    const items: MenuItem[] = [
      {
        label: t.views.menuEdit,
        onClick: () => {
          setEditing(view);
          setEditorOpen(true);
        },
      },
      {
        label: t.views.menuShare,
        onClick: () => setSharing(view),
      },
    ];
    if (canPublish) {
      items.push({
        label: t.views.menuPublicLink,
        onClick: () => setPublicLinkFor(view),
      });
    }
    items.push({
      label: t.views.menuDelete,
      danger: true,
      onClick: () => setToDelete(view),
    });
    return items;
  }

  return (
    <div className="page">
      <AppHeader
        active="views"
        actions={
          <button
            className="btn primary"
            onClick={() => {
              setEditing(null);
              setEditorOpen(true);
            }}
          >
            {t.views.newView}
          </button>
        }
      />

      <main className="content">
        {loadError && <p className="error-text">{t.views.loadError}</p>}
        {notice && <div className="notice success-notice">{notice}</div>}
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
        {views === null && !loadError && (
          <p className="muted">{t.common.loading}</p>
        )}
        {views !== null && views.length === 0 && (
          <p className="muted">{t.views.empty}</p>
        )}

        <div className="cards">
          {views?.map((view) => (
            <div
              className="card team-card"
              key={view.id}
              role="link"
              tabIndex={0}
              onClick={() => navigate(`/views/${view.id}`)}
              onKeyDown={(e) => {
                if (e.key === 'Enter') navigate(`/views/${view.id}`);
              }}
            >
              <div className="stream-card-head">
                <h2 className="stream-name">{view.name}</h2>
                <CardMenu items={viewMenuItems(view)} />
              </div>
              <p className="muted">{t.views.summary(view.stream_count)}</p>
            </div>
          ))}
        </div>

        {shared.length > 0 && (
          <section className="section">
            <div className="section-head">
              <h2>{t.views.sharedSectionTitle}</h2>
            </div>
            <div className="cards">
              {shared.map((view) => (
                <div
                  className="card team-card"
                  key={view.id}
                  role="link"
                  tabIndex={0}
                  onClick={() => navigate(`/views/${view.id}`)}
                  onKeyDown={(e) => {
                    if (e.key === 'Enter') navigate(`/views/${view.id}`);
                  }}
                >
                  <h2 className="stream-name">{view.name}</h2>
                  <p className="muted small">{t.views.sharedBy(view.owner_name)}</p>
                  <p className="muted">{t.views.summary(view.stream_count)}</p>
                  <div className="stream-badges">
                    {view.teams.map((team) => (
                      <span
                        key={team.id}
                        className="team-chip"
                        style={teamChipStyle(team.color)}
                        title={team.name}
                      >
                        {team.name}
                      </span>
                    ))}
                  </div>
                </div>
              ))}
            </div>
          </section>
        )}
      </main>

      {editorOpen && (
        <ViewEditorModal
          view={editing}
          onDone={async () => {
            setEditorOpen(false);
            setEditing(null);
            await load();
          }}
          onClose={() => {
            setEditorOpen(false);
            setEditing(null);
          }}
        />
      )}

      {sharing && (
        <ShareViewModal
          view={sharing}
          onClose={() => setSharing(null)}
          onSaved={() => {
            setSharing(null);
            setNotice(t.views.shareSaved);
          }}
        />
      )}

      {publicLinkFor && (
        <PublicLinkModal
          view={publicLinkFor}
          onClose={() => setPublicLinkFor(null)}
        />
      )}

      {toDelete && (
        <ConfirmModal
          message={t.views.confirmDelete(toDelete.name)}
          confirmLabel={t.views.menuDelete}
          danger
          busy={deleteBusy}
          onConfirm={() => void onDeleteConfirmed()}
          onCancel={() => setToDelete(null)}
        />
      )}
    </div>
  );
}

/** Maps a rejected create/update to a user-facing message. */
export function viewErrorFor(err: unknown): string {
  if (err instanceof ApiError) {
    if (err.code === 'invalid_name') return t.views.invalidName;
    if (err.code === 'invalid_streams') return t.views.invalidStreams;
    if (err.code === 'stream_not_visible') return t.views.streamNotVisible;
    return err.message;
  }
  return t.common.serverError;
}

/** Maps a rejected PUT /views/{id}/shares to a user-facing message. */
function shareErrorFor(err: unknown): string {
  if (err instanceof ApiError) {
    if (err.code === 'not_team_member') return t.views.shareNotTeamMember;
    if (err.code === 'team_not_found') return t.views.shareTeamNotFound;
    if (err.code === 'invalid_team_id') return t.views.shareInvalidTeam;
    if (err.code === 'view_not_found') return t.views.notFound;
    return err.message;
  }
  return t.common.serverError;
}

/**
 * Share modal for one of the caller's own views: a checkbox list of teams
 * (candidates: the full team directory for admins, the caller's own
 * memberships otherwise — matching the server's PUT validation for newly
 * ADDED teams), preselected from the current share set. A team the view is
 * already shared with but that isn't among the candidates (the owner has
 * since left it) is appended to the list too, marked as stale — the server
 * always allows keeping or dropping an existing share regardless of current
 * membership, so it must stay visible and manageable rather than silently
 * riding along in the selection. Save replaces the full set.
 */
function ShareViewModal({
  view,
  onClose,
  onSaved,
}: {
  view: ViewSummary;
  onClose(): void;
  onSaved(): void;
}) {
  const { session } = useAuth();
  const isAdmin = session?.isAdmin ?? false;
  const [candidates, setCandidates] = useState<TeamRef[] | null>(null);
  const [staleIds, setStaleIds] = useState<Set<string>>(new Set());
  const [selected, setSelected] = useState<Set<string>>(new Set());
  const [loadFailed, setLoadFailed] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    let cancelled = false;
    void (async () => {
      try {
        const myTeams: TeamRef[] = isAdmin
          ? (await api.teams()).teams.map((tm) => ({
              id: tm.id,
              name: tm.name,
              color: tm.color,
            }))
          : (session?.teams ?? []).map((tm) => ({
              id: tm.id,
              name: tm.name,
              color: tm.color,
            }));
        const current = await api.viewShares(view.id);
        if (cancelled) return;
        const known = new Set(myTeams.map((tm) => tm.id));
        const stale = current.teams.filter((tm) => !known.has(tm.id));
        setCandidates([...myTeams, ...stale]);
        setStaleIds(new Set(stale.map((tm) => tm.id)));
        setSelected(new Set(current.teams.map((tm) => tm.id)));
      } catch {
        if (!cancelled) setLoadFailed(true);
      }
    })();
    return () => {
      cancelled = true;
    };
  }, [view.id, isAdmin, session]);

  function toggle(id: string) {
    setSelected((cur) => {
      const next = new Set(cur);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  }

  async function save() {
    if (busy || candidates === null) return;
    setBusy(true);
    setError(null);
    try {
      await api.setViewShares(view.id, [...selected]);
      onSaved();
    } catch (err) {
      setError(shareErrorFor(err));
      setBusy(false);
    }
  }

  return (
    <Modal onClose={onClose}>
      <h2>{t.views.shareTitle(view.name)}</h2>
      {loadFailed && <p className="error-text">{t.views.shareLoadError}</p>}
      {candidates === null && !loadFailed && (
        <p className="muted">{t.common.loading}</p>
      )}
      {candidates !== null && (
        <div className="modal-form">
          <label>{t.views.shareTeamsLabel}</label>
          {candidates.length === 0 ? (
            <p className="muted small">{t.views.shareNoTeams}</p>
          ) : (
            <ul className="list picker-list">
              {candidates.map((team) => (
                <li className="list-row" key={team.id}>
                  <label className="row-main picker-row">
                    <input
                      type="checkbox"
                      checked={selected.has(team.id)}
                      onChange={() => toggle(team.id)}
                    />
                    {team.color && (
                      <span
                        className="team-color-dot"
                        style={{ background: team.color }}
                      />
                    )}
                    <span>{team.name}</span>
                    {staleIds.has(team.id) && (
                      <span className="muted small">
                        {' '}
                        {t.views.shareStaleTeam}
                      </span>
                    )}
                  </label>
                </li>
              ))}
            </ul>
          )}

          {error && <p className="error-text">{error}</p>}
          <div className="modal-actions">
            <button className="btn" onClick={onClose} disabled={busy}>
              {t.common.cancel}
            </button>
            <button
              className="btn primary"
              onClick={() => void save()}
              disabled={busy}
            >
              {t.views.shareSave}
            </button>
          </div>
        </div>
      )}
    </Modal>
  );
}

/** Maps a rejected PUT/DELETE .../public to a user-facing message. */
function publicLinkErrorFor(err: unknown): string {
  if (err instanceof ApiError) {
    if (err.code === 'invalid_password') return t.views.publicLinkInvalidPassword;
    if (err.code === 'not_publisher') return t.views.publicLinkNotPublisher;
    if (err.code === 'view_not_found') return t.views.notFound;
    return err.message;
  }
  return t.common.serverError;
}

/**
 * Publish/rotate/unpublish modal for one of the caller's own views. Loads
 * the current state from GET .../public; an unpublished view shows just a
 * password field, a published one additionally shows the full URL (copy
 * button) plus a password field relabeled as a rotate action (publishing
 * again immediately invalidates the previous slug — the hint below the URL
 * says so) and a danger "disable" button behind a confirm.
 */
export function PublicLinkModal({
  view,
  onClose,
}: {
  view: ViewSummary;
  onClose(): void;
}) {
  const { session } = useAuth();
  // null: a stream the owner cannot see, named while rendering.
  const [hidden, setHidden] = useState<(string | null)[]>([]);
  const [state, setState] = useState<PublicViewLinkState | null>(null);
  const [loadFailed, setLoadFailed] = useState(false);
  const [password, setPassword] = useState('');
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [confirmingDisable, setConfirmingDisable] = useState(false);
  const [disableBusy, setDisableBusy] = useState(false);

  const load = useCallback(async () => {
    try {
      const res = await api.viewPublicState(view.id);
      setState(res);
      setLoadFailed(false);
    } catch {
      setLoadFailed(true);
    }
  }, [view.id]);

  useEffect(() => {
    void load();
  }, [load]);

  // Streams of the view the link will not show; without the lists, no note.
  useEffect(() => {
    if (!session || !marksPublicLink(session)) return;
    let cancelled = false;
    void (async () => {
      try {
        const [detail, visible] = await Promise.all([api.viewDetail(view.id), api.streams()]);
        if (cancelled) return;
        const byId = new Map(visible.streams.map((s) => [s.id, s]));
        setHidden(
          detail.streams
            .map((d) => byId.get(d.id))
            .filter((s) => !s || !publicLinkShows(s.team, session))
            .map((s) => s?.name ?? null),
        );
      } catch {
        /* the note is optional */
      }
    })();
    return () => {
      cancelled = true;
    };
  }, [view.id, session]);

  async function publish() {
    if (busy || password.length < 8) return;
    setBusy(true);
    setError(null);
    setNotice(null);
    const wasPublished = state?.published ?? false;
    try {
      await api.setViewPublic(view.id, password);
      setPassword('');
      setNotice(wasPublished ? t.views.publicLinkRotated : t.views.publicLinkPublished);
      await load();
    } catch (err) {
      setError(publicLinkErrorFor(err));
    } finally {
      setBusy(false);
    }
  }

  async function disable() {
    if (disableBusy) return;
    setDisableBusy(true);
    try {
      await api.deleteViewPublic(view.id);
      setConfirmingDisable(false);
      setNotice(t.views.publicLinkDisabled);
      await load();
    } catch (err) {
      setConfirmingDisable(false);
      setError(publicLinkErrorFor(err));
    } finally {
      setDisableBusy(false);
    }
  }

  const fullUrl =
    state?.published && state.url ? window.location.origin + state.url : '';

  return (
    <>
      <Modal onClose={onClose}>
        <h2>{t.views.publicLinkTitle(view.name)}</h2>
        {loadFailed && <p className="error-text">{t.views.publicLinkLoadError}</p>}
        {state === null && !loadFailed && (
          <p className="muted">{t.common.loading}</p>
        )}
        {state !== null && (
          <div className="modal-form">
            <p className="muted small">{t.views.publicLinkIntro}</p>
            {hidden.length > 0 && (
              <p className="error-text">
                {t.views.publicLinkHiddenStreams(
                  hidden.map((name) => name ?? t.viewGrid.unavailableName),
                )}
              </p>
            )}

            {state.published && (
              <>
                <CopyField label={t.views.publicLinkUrlLabel} value={fullUrl} />
                <p className="muted small">{t.views.publicLinkRotateHint}</p>
              </>
            )}

            <label htmlFor="pv-publish-password">
              {state.published
                ? t.views.publicLinkRotateLabel
                : t.views.publicLinkPasswordLabel}
            </label>
            <input
              id="pv-publish-password"
              type="password"
              autoComplete="off"
              placeholder={t.views.publicLinkPasswordPlaceholder}
              value={password}
              onChange={(e) => setPassword(e.target.value)}
            />

            {notice && <p className="muted small">{notice}</p>}
            {error && <p className="error-text">{error}</p>}

            <div className="modal-actions">
              {state.published && (
                <button
                  className="btn danger"
                  onClick={() => setConfirmingDisable(true)}
                  disabled={busy}
                >
                  {t.views.publicLinkDisable}
                </button>
              )}
              <button className="btn" onClick={onClose} disabled={busy}>
                {t.common.close}
              </button>
              <button
                className="btn primary"
                onClick={() => void publish()}
                disabled={busy || password.length < 8}
              >
                {state.published ? t.views.publicLinkRotate : t.views.publicLinkPublish}
              </button>
            </div>
          </div>
        )}
      </Modal>

      {confirmingDisable && (
        <ConfirmModal
          message={t.views.publicLinkConfirmDisable}
          confirmLabel={t.views.publicLinkDisable}
          danger
          busy={disableBusy}
          onConfirm={() => void disable()}
          onCancel={() => setConfirmingDisable(false)}
        />
      )}
    </>
  );
}

/**
 * Create/edit modal: name + checkbox list of the caller's visible streams
 * (team chip + online dot). Selection order = tile order in the grid.
 * Pass view={id,name} to edit (streams are prefetched from the view detail).
 */
export function ViewEditorModal({
  view,
  onDone,
  onClose,
}: {
  view: { id: string; name: string } | null;
  onDone(): Promise<void> | void;
  onClose(): void;
}) {
  const { session } = useAuth();
  const marks = marksPublicLink(session);
  const [name, setName] = useState(view?.name ?? '');
  const [streams, setStreams] = useState<ViewerStream[] | null>(null);
  const [selected, setSelected] = useState<string[]>([]);
  const [loadFailed, setLoadFailed] = useState(false);
  const [prefillReady, setPrefillReady] = useState(view === null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  // Picker filters. They only narrow the LIST — already-selected streams stay
  // selected (and counted) even when the filter hides them.
  const [teamFilter, setTeamFilter] = useState<string>(''); // '' = all
  const [onlyOnline, setOnlyOnline] = useState(false);

  useEffect(() => {
    let cancelled = false;
    void (async () => {
      try {
        const res = await api.streams();
        if (cancelled) return;
        setStreams(res.streams);
        if (view) {
          // Prefill from the saved view; drop streams no longer visible
          // (they would fail server-side validation anyway).
          const detail = await api.viewDetail(view.id);
          if (cancelled) return;
          const visible = new Set(res.streams.map((s) => s.id));
          setSelected(
            detail.streams.map((s) => s.id).filter((id) => visible.has(id)),
          );
          setName(detail.name);
          setPrefillReady(true);
        }
      } catch {
        if (!cancelled) setLoadFailed(true);
      }
    })();
    return () => {
      cancelled = true;
    };
  }, [view]);

  function toggle(id: string) {
    setSelected((cur) =>
      cur.includes(id)
        ? cur.filter((x) => x !== id)
        : cur.length >= MAX_VIEW_STREAMS
          ? cur
          : [...cur, id],
    );
  }

  const valid =
    name.trim() !== '' &&
    selected.length >= 1 &&
    selected.length <= MAX_VIEW_STREAMS;

  async function save() {
    if (!valid || busy || !prefillReady) return;
    setBusy(true);
    setError(null);
    try {
      if (view) {
        await api.updateView(view.id, {
          name: name.trim(),
          stream_ids: selected,
        });
      } else {
        await api.createView(name.trim(), selected);
      }
      await onDone();
    } catch (err) {
      setError(viewErrorFor(err));
      setBusy(false);
    }
  }

  return (
    <Modal onClose={onClose} wide>
      <h2>{view ? t.views.editViewTitle(view.name) : t.views.newViewTitle}</h2>
      {loadFailed && <p className="error-text">{t.views.streamsLoadError}</p>}
      {(streams === null || !prefillReady) && !loadFailed && (
        <p className="muted">{t.common.loading}</p>
      )}
      {streams !== null && prefillReady && (
        <div className="modal-form">
          <label htmlFor="view-name-input">{t.views.nameLabel}</label>
          <input
            id="view-name-input"
            autoFocus
            placeholder={t.views.namePlaceholder}
            value={name}
            maxLength={100}
            onChange={(e) => setName(e.target.value)}
          />

          <label>{t.views.streamsLabel}</label>
          {streams.length === 0 ? (
            <p className="muted">{t.views.noStreams}</p>
          ) : (
            <>
              <p className="muted small">
                {t.views.streamsHint(MAX_VIEW_STREAMS)}{' '}
                {t.views.streamsCount(selected.length, MAX_VIEW_STREAMS)}
              </p>
              <div className="picker-filters">
                <select
                  aria-label={t.views.filterTeamAria}
                  value={teamFilter}
                  onChange={(e) => setTeamFilter(e.target.value)}
                >
                  <option value="">{t.views.filterAllTeams}</option>
                  <option value="__none__">{t.streams.noTeamOption}</option>
                  {[...new Map(
                    streams
                      .filter((s) => s.team)
                      .map((s) => [s.team!.id, s.team!.name]),
                  ).entries()].map(([id, teamName]) => (
                    <option key={id} value={id}>
                      {teamName}
                    </option>
                  ))}
                </select>
                <label className="filter-online">
                  <input
                    type="checkbox"
                    checked={onlyOnline}
                    onChange={(e) => setOnlyOnline(e.target.checked)}
                  />
                  {t.views.filterOnlyOnline}
                </label>
              </div>
              <div className="picker-list stream-picker">
                {(() => {
                  const visible = streams.filter(
                    (s) =>
                      (teamFilter === '' ||
                        (teamFilter === '__none__'
                          ? s.team === null
                          : s.team?.id === teamFilter)) &&
                      (!onlyOnline || s.online),
                  );
                  if (visible.length === 0) {
                    return (
                      <p className="muted small">{t.views.filterNoMatch}</p>
                    );
                  }
                  return visible.map((stream) => {
                  const checked = selected.includes(stream.id);
                  const full =
                    !checked && selected.length >= MAX_VIEW_STREAMS;
                  return (
                    <label
                      key={stream.id}
                      className={`stream-pick-row${full ? ' disabled' : ''}`}
                    >
                      <input
                        type="checkbox"
                        checked={checked}
                        disabled={full}
                        onChange={() => toggle(stream.id)}
                      />
                      <span
                        className={`pick-dot${stream.online ? ' online' : ''}`}
                        title={
                          stream.online ? t.streams.live : t.streams.offline
                        }
                      />
                      <span className="pick-name">{stream.name}</span>
                      {stream.team && (
                        <span
                          className="team-chip"
                          style={teamChipStyle(stream.team.color)}
                          title={stream.team.name}
                        >
                          {stream.team.name}
                        </span>
                      )}
                      {marks && session && !publicLinkShows(stream.team, session) && (
                        <span className="muted small" title={t.views.notInPublicLinkHint}>
                          {t.views.notInPublicLink}
                        </span>
                      )}
                    </label>
                  );
                  });
                })()}
              </div>
            </>
          )}

          {error && <p className="error-text">{error}</p>}
          <div className="modal-actions">
            <button className="btn" onClick={onClose} disabled={busy}>
              {t.common.cancel}
            </button>
            <button
              className="btn primary"
              onClick={() => void save()}
              disabled={busy || !valid}
            >
              {view ? t.views.save : t.views.create}
            </button>
          </div>
        </div>
      )}
    </Modal>
  );
}
