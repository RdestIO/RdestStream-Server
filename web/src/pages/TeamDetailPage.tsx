import { useCallback, useEffect, useRef, useState } from 'react';
import type { FormEvent } from 'react';
import { Link, useNavigate, useParams } from 'react-router-dom';
import { api, ApiError } from '../api/client';
import type {
  AdminStream,
  AdminUser,
  DirectoryStatus,
  MemberRole,
  TeamDetail,
  TeamMember,
} from '../api/types';
import AppHeader from '../components/AppHeader';
import CardMenu from '../components/CardMenu';
import ConfirmModal from '../components/ConfirmModal';
import NameModal from '../components/NameModal';
import TeamColorModal from '../components/TeamColorModal';
import { t, formatLastSeen } from '../i18n/strings';

function memberLabel(m: TeamMember): string {
  return m.display_name || m.user_sub;
}

function userLabel(u: AdminUser): string {
  return u.display_name || u.username || u.sub;
}

export default function TeamDetailPage() {
  const { id } = useParams<{ id: string }>();
  const navigate = useNavigate();

  const [detail, setDetail] = useState<TeamDetail | null>(null);
  const [notFound, setNotFound] = useState(false);
  const [loadError, setLoadError] = useState(false);
  const [adminStreams, setAdminStreams] = useState<AdminStream[]>([]);
  const [actionError, setActionError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [memberToRemove, setMemberToRemove] = useState<TeamMember | null>(null);
  const [removeBusy, setRemoveBusy] = useState(false);
  const [renameOpen, setRenameOpen] = useState(false);
  const [colorOpen, setColorOpen] = useState(false);
  const [colorBusy, setColorBusy] = useState(false);
  const noticeTimer = useRef<number | undefined>(undefined);

  const load = useCallback(async () => {
    if (!id) return;
    try {
      const [d, adm] = await Promise.all([api.teamDetail(id), api.adminStreams()]);
      setDetail(d);
      setAdminStreams(adm.streams);
      setLoadError(false);
    } catch (err) {
      if (err instanceof ApiError && err.status === 404) setNotFound(true);
      else setLoadError(true);
    }
  }, [id]);

  useEffect(() => {
    void load();
  }, [load]);

  // Auto-hide the success notice.
  useEffect(() => {
    if (!notice) return;
    window.clearTimeout(noticeTimer.current);
    noticeTimer.current = window.setTimeout(() => setNotice(null), 4000);
    return () => window.clearTimeout(noticeTimer.current);
  }, [notice]);

  async function run(action: () => Promise<unknown>) {
    try {
      await action();
      await load();
    } catch (err) {
      const msg = err instanceof ApiError ? err.message : t.common.serverError;
      setActionError(`${t.streams.actionError}: ${msg}`);
    }
  }

  async function onRemoveConfirmed() {
    if (!id || !memberToRemove || removeBusy) return;
    setRemoveBusy(true);
    await run(() => api.removeTeamMember(id, memberToRemove.user_sub));
    setRemoveBusy(false);
    setMemberToRemove(null);
  }

  async function onRoleToggle(member: TeamMember) {
    if (!id) return;
    const nextRole: MemberRole = member.role === 'lead' ? 'member' : 'lead';
    try {
      await api.setTeamMemberRole(id, member.user_sub, nextRole);
      await load();
      setNotice(t.teamDetail.roleChanged);
    } catch (err) {
      const msg = err instanceof ApiError ? err.message : t.common.serverError;
      setActionError(`${t.streams.actionError}: ${msg}`);
    }
  }

  async function onColorSubmit(color: string) {
    if (!id || colorBusy) return;
    setColorBusy(true);
    try {
      await api.setTeamColor(id, color);
      await load();
      setColorOpen(false);
    } catch (err) {
      const msg = err instanceof ApiError ? err.message : t.common.serverError;
      setActionError(`${t.streams.actionError}: ${msg}`);
    } finally {
      setColorBusy(false);
    }
  }

  return (
    <div className="page">
      <AppHeader active="teams" />

      <main className="content">
        <div className="detail-head">
          <Link className="btn" to="/teams">
            &larr; {t.teamDetail.back}
          </Link>
          <h1>
            {detail?.team.color && (
              <span
                className="team-color-dot"
                style={{ background: detail.team.color }}
              />
            )}
            {detail?.team.name ?? (notFound ? t.teamDetail.notFound : '')}
          </h1>
          {detail && (
            <span style={{ marginLeft: 'auto' }}>
              <CardMenu
                items={[
                  { label: t.teamDetail.menuRename, onClick: () => setRenameOpen(true) },
                  { label: t.teamDetail.menuColor, onClick: () => setColorOpen(true) },
                ]}
              />
            </span>
          )}
        </div>

        {notFound && (
          <p className="muted">
            {t.teamDetail.notFound}{' '}
            <button className="link-btn" onClick={() => navigate('/teams')}>
              {t.teamDetail.back}
            </button>
          </p>
        )}
        {loadError && <p className="error-text">{t.teamDetail.loadError}</p>}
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
        {detail === null && !notFound && !loadError && (
          <p className="muted">{t.common.loading}</p>
        )}

        {detail && id && (
          <>
            <MembersSection
              teamId={id}
              members={detail.members}
              onAdded={async (ok, err) => {
                await load();
                setNotice(ok);
                setActionError(err);
              }}
              onRemove={setMemberToRemove}
              onRoleToggle={(m) => void onRoleToggle(m)}
            />
            <StreamsSection
              teamId={id}
              detail={detail}
              adminStreams={adminStreams}
              onAssign={(sid) => run(() => api.setStreamTeam(sid, id))}
              onUnassign={(sid) => run(() => api.setStreamTeam(sid, null))}
            />
          </>
        )}
      </main>

      {memberToRemove && (
        <ConfirmModal
          message={t.teamDetail.confirmRemoveMember(memberLabel(memberToRemove))}
          confirmLabel={t.teamDetail.removeMember}
          danger
          busy={removeBusy}
          onConfirm={() => void onRemoveConfirmed()}
          onCancel={() => setMemberToRemove(null)}
        />
      )}

      {renameOpen && detail && (
        <NameModal
          title={t.teamDetail.renameTitle(detail.team.name)}
          label={t.teamDetail.renameLabel}
          placeholder={t.teams.newTeamPlaceholder}
          submitLabel={t.teamDetail.renameSave}
          maxLength={100}
          initialValue={detail.team.name}
          errorFor={(err) => {
            if (err instanceof ApiError) {
              if (err.code === 'team_exists') return t.teams.exists;
              if (err.code === 'invalid_name') return t.teams.invalidName;
              return err.message;
            }
            return t.common.serverError;
          }}
          onSubmit={async (name) => {
            if (!id) return;
            await api.renameTeam(id, name);
            setRenameOpen(false);
            await load();
          }}
          onClose={() => setRenameOpen(false)}
        />
      )}

      {colorOpen && detail && (
        <TeamColorModal
          teamName={detail.team.name}
          initialColor={detail.team.color}
          busy={colorBusy}
          onSubmit={(color) => void onColorSubmit(color)}
          onClose={() => setColorOpen(false)}
        />
      )}
    </div>
  );
}

function MembersSection({
  teamId,
  members,
  onAdded,
  onRemove,
  onRoleToggle,
}: {
  teamId: string;
  members: TeamMember[];
  onAdded(notice: string | null, error: string | null): Promise<void>;
  onRemove(member: TeamMember): void;
  onRoleToggle(member: TeamMember): void;
}) {
  const [pickerOpen, setPickerOpen] = useState(false);

  return (
    <section className="section card">
      <div className="section-head">
        <h2>{t.teamDetail.membersTitle}</h2>
        <button
          className="btn primary"
          onClick={() => setPickerOpen((o) => !o)}
          aria-expanded={pickerOpen}
        >
          {t.teamDetail.addMember}
        </button>
      </div>

      {members.length === 0 && (
        <p className="muted">{t.teamDetail.membersEmpty}</p>
      )}
      <ul className="list">
        {members.map((m) => (
          <li
            className="list-row"
            key={m.user_sub}
            title={t.teamDetail.addedTooltip(formatLastSeen(m.added_at), m.added_by ?? '')}
          >
            <div className="row-main">
              <span>
                {memberLabel(m)}
                {m.role === 'lead' && (
                  <span className="admin-badge user-row-badge">{t.teamDetail.roleLead}</span>
                )}
                {m.state === 'deleted' && (
                  <span className="error-text small user-row-badge">{t.teamDetail.stateDeletedChip}</span>
                )}
                {m.state === 'inactive' && (
                  <span className="muted small user-row-badge">{t.teamDetail.stateInactiveChip}</span>
                )}
                {!m.state && (
                  <span className="muted small user-row-badge">{t.teamDetail.stateUnknownChip}</span>
                )}
              </span>
              {m.email && <span className="muted small">{m.email}</span>}
            </div>
            <div className="user-row-end">
              <button className="btn" onClick={() => onRemove(m)}>
                {t.teamDetail.removeMember}
              </button>
              <CardMenu
                items={[
                  {
                    label: m.role === 'lead' ? t.teamDetail.menuMakeMember : t.teamDetail.menuMakeLead,
                    onClick: () => onRoleToggle(m),
                  },
                ]}
              />
            </div>
          </li>
        ))}
      </ul>

      {pickerOpen && (
        <UserPicker key={teamId} memberSubs={members.map((m) => m.user_sub)} onAdded={onAdded} />
      )}
    </section>
  );
}

function UserPicker({
  memberSubs,
  onAdded,
}: {
  memberSubs: string[];
  onAdded(notice: string | null, error: string | null): Promise<void>;
}) {
  const { id } = useParams<{ id: string }>();
  const [users, setUsers] = useState<AdminUser[] | null>(null);
  const [directory, setDirectory] = useState<DirectoryStatus | null>(null);
  const [fetchFailed, setFetchFailed] = useState(false);
  const [filter, setFilter] = useState('');
  const [selected, setSelected] = useState<Set<string>>(new Set());
  const [manualSub, setManualSub] = useState('');
  const [busy, setBusy] = useState(false);
  const debounceRef = useRef<number | undefined>(undefined);
  const genRef = useRef(0);

  const load = useCallback(async (q: string) => {
    const gen = ++genRef.current;
    try {
      const res = await api.adminUsers({ q: q || undefined, limit: 50 });
      if (gen !== genRef.current) return;
      setUsers(res.users);
      setDirectory(res.directory);
      setFetchFailed(false);
    } catch {
      if (gen !== genRef.current) return;
      setFetchFailed(true);
    }
  }, []);

  useEffect(() => {
    window.clearTimeout(debounceRef.current);
    debounceRef.current = window.setTimeout(() => void load(filter), 300);
    return () => window.clearTimeout(debounceRef.current);
  }, [filter, load]);

  const memberSet = new Set(memberSubs);
  const degraded = directory !== null && (!directory.configured || directory.degraded);

  function toggle(sub: string) {
    setSelected((prev) => {
      const next = new Set(prev);
      if (next.has(sub)) next.delete(sub);
      else next.add(sub);
      return next;
    });
  }

  async function addSelected() {
    if (!id || busy || selected.size === 0) return;
    setBusy(true);
    try {
      const res = await api.addTeamMembers(id, [...selected]);
      const err = res.failed.length > 0 ? t.teamDetail.addFailed(res.failed.map((f) => f.user_sub).join(', ')) : null;
      const ok = res.added.length > 0 ? t.teamDetail.addSuccess(res.added.length) : null;
      setSelected(new Set());
      await onAdded(ok, err);
    } catch (e) {
      const msg = e instanceof ApiError ? e.message : t.common.serverError;
      await onAdded(null, `${t.streams.actionError}: ${msg}`);
    } finally {
      setBusy(false);
    }
  }

  async function submitManual(e: FormEvent) {
    e.preventDefault();
    const sub = manualSub.trim();
    if (!id || !sub || busy) return;
    setBusy(true);
    try {
      await api.addTeamMember(id, sub, { force: true });
      setManualSub('');
      await onAdded(t.teamDetail.addSuccess(1), null);
    } catch (e) {
      const msg = e instanceof ApiError ? e.message : t.common.serverError;
      await onAdded(null, `${t.streams.actionError}: ${msg}`);
    } finally {
      setBusy(false);
    }
  }

  if (fetchFailed) {
    return (
      <div className="user-picker">
        <p className="notice">{t.teamDetail.usersUnavailable}</p>
        <button className="btn" onClick={() => void load(filter)}>{t.teamDetail.directoryRetry}</button>
      </div>
    );
  }
  if (users === null) return <p className="muted">{t.teamDetail.usersLoading}</p>;

  return (
    <div className="user-picker">
      <input
        placeholder={t.teamDetail.userSearchPlaceholder}
        value={filter}
        onChange={(e) => setFilter(e.target.value)}
      />
      {users.length === 0 && <p className="muted small">{t.teamDetail.userSearchEmpty}</p>}
      <ul className="list picker-list">
        {users.map((u) => {
          const isMember = memberSet.has(u.sub);
          return (
            <li className="list-row" key={u.sub}>
              <label className="row-main picker-row">
                <input
                  type="checkbox"
                  disabled={isMember || u.state === 'deleted'}
                  checked={selected.has(u.sub)}
                  onChange={() => toggle(u.sub)}
                />
                <span>{userLabel(u)}</span>
                {u.email && <span className="muted small">{u.email}</span>}
                {isMember && <span className="muted small">{t.teamDetail.alreadyMember}</span>}
              </label>
            </li>
          );
        })}
      </ul>
      <button className="btn primary" disabled={busy || selected.size === 0} onClick={() => void addSelected()}>
        {t.teamDetail.addSelected(selected.size)}
      </button>

      {degraded && (
        <>
          <p className="notice">
            {directory && !directory.configured ? t.teamDetail.usersPatMissing : t.teamDetail.forceAddHint}
          </p>
          <form className="manual-add" onSubmit={(e) => void submitManual(e)}>
            <label htmlFor="manual-sub">{t.teamDetail.manualSubLabel}</label>
            <div className="manual-add-row">
              <input
                id="manual-sub"
                placeholder={t.teamDetail.manualSubPlaceholder}
                value={manualSub}
                onChange={(e) => setManualSub(e.target.value)}
              />
              <button className="btn primary" type="submit" disabled={busy || manualSub.trim() === ''}>
                {t.teamDetail.add}
              </button>
            </div>
          </form>
        </>
      )}
    </div>
  );
}

function StreamsSection({
  teamId,
  detail,
  adminStreams,
  onAssign,
  onUnassign,
}: {
  teamId: string;
  detail: TeamDetail;
  adminStreams: AdminStream[];
  onAssign(streamId: string): Promise<void>;
  onUnassign(streamId: string): Promise<void>;
}) {
  const [selected, setSelected] = useState('');
  const [busy, setBusy] = useState(false);
  const [stealTarget, setStealTarget] = useState<AdminStream | null>(null);

  const assignable = adminStreams.filter((s) => s.team?.id !== teamId);

  async function withBusy(action: () => Promise<void>) {
    if (busy) return;
    setBusy(true);
    await action();
    setBusy(false);
  }

  return (
    <section className="section card">
      <div className="section-head">
        <h2>{t.teamDetail.streamsTitle}</h2>
      </div>

      {detail.streams.length === 0 && (
        <p className="muted">{t.teamDetail.streamsEmpty}</p>
      )}
      <ul className="list">
        {detail.streams.map((s) => (
          <li className="list-row" key={s.id}>
            <div className="row-main">
              <span>{s.name}</span>
              <span className="muted small">{s.path}</span>
            </div>
            <button
              className="btn"
              disabled={busy}
              onClick={() => void withBusy(() => onUnassign(s.id))}
            >
              {t.teamDetail.unassign}
            </button>
          </li>
        ))}
      </ul>

      <div className="assign-row">
        <label htmlFor="assign-stream-select">{t.teamDetail.assignStream}</label>
        {assignable.length === 0 ? (
          <p className="muted small">{t.teamDetail.noAssignable}</p>
        ) : (
          <div className="manual-add-row">
            <select
              id="assign-stream-select"
              value={selected}
              onChange={(e) => setSelected(e.target.value)}
            >
              <option value="">{t.teamDetail.assignSelectPlaceholder}</option>
              {assignable.map((s) => (
                <option key={s.id} value={s.id}>
                  {s.name}
                  {s.team ? ` (${t.teamDetail.inTeam(s.team.name)})` : ''}
                </option>
              ))}
            </select>
            <button
              className="btn primary"
              disabled={busy || selected === ''}
              onClick={() => {
                const s = adminStreams.find((x) => x.id === selected);
                if (s?.team && s.team.id !== teamId) setStealTarget(s);
                else
                  void withBusy(async () => {
                    await onAssign(selected);
                    setSelected('');
                  });
              }}
            >
              {t.teamDetail.assign}
            </button>
          </div>
        )}
      </div>

      {stealTarget && (
        <ConfirmModal
          message={t.teamDetail.confirmSteal(stealTarget.name, stealTarget.team?.name ?? '')}
          confirmLabel={t.teamDetail.assign}
          busy={busy}
          onConfirm={() =>
            void withBusy(async () => {
              await onAssign(stealTarget.id);
              setStealTarget(null);
              setSelected('');
            })
          }
          onCancel={() => setStealTarget(null)}
        />
      )}
    </section>
  );
}
