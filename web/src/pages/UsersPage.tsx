import { useCallback, useEffect, useRef, useState } from 'react';
import type { FormEvent } from 'react';
import { api, ApiError } from '../api/client';
import type { AdminUser, AdminUsersResponse, UserState } from '../api/types';
import { useAuth } from '../auth/AuthContext';
import AppHeader from '../components/AppHeader';
import CardMenu from '../components/CardMenu';
import type { MenuItem } from '../components/CardMenu';
import ConfirmModal from '../components/ConfirmModal';
import Modal from '../components/Modal';
import { t, formatLastSeen } from '../i18n/strings';
import { teamChipStyle } from '../teamColor';

const PAGE_SIZE = 50;
const PASSWORD_CHARS =
  'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789!@#$%';

type StateFilter = '' | UserState | 'no_team';
type CreateMode = 'invite' | 'password';

function userLabel(u: AdminUser): string {
  return u.display_name || u.username || u.sub;
}

/** Maps the account-lifecycle guard/availability error codes to UI text. */
function mapActionError(err: unknown): string {
  if (err instanceof ApiError) {
    if (err.code === 'cannot_target_self') return t.users.cannotTargetSelf;
    if (err.code === 'last_admin') return t.users.lastAdmin;
    if (err.code === 'not_deleted') return t.users.notDeleted;
    if (err.code === 'user_not_locked') return t.users.notLocked;
    if (err.code === 'zitadel_write_unavailable') return t.users.writeUnavailable;
    return err.message;
  }
  return t.common.serverError;
}

export default function UsersPage() {
  const [data, setData] = useState<AdminUsersResponse | null>(null);
  const [loadError, setLoadError] = useState(false);
  const [q, setQ] = useState('');
  const [filter, setFilter] = useState<StateFilter>('');
  const [page, setPage] = useState(0);
  const [syncBusy, setSyncBusy] = useState(false);
  const [syncError, setSyncError] = useState(false);
  const debounceRef = useRef<number | undefined>(undefined);

  const [inviteOpen, setInviteOpen] = useState(false);
  const [notice, setNotice] = useState<string | null>(null);
  const [actionError, setActionError] = useState<string | null>(null);
  const [actionBusy, setActionBusy] = useState(false);
  const [deactivateTarget, setDeactivateTarget] = useState<AdminUser | null>(null);
  const [revokeTarget, setRevokeTarget] = useState<AdminUser | null>(null);
  const [deleteTarget, setDeleteTarget] = useState<AdminUser | null>(null);
  const [purgeTarget, setPurgeTarget] = useState<AdminUser | null>(null);
  const noticeTimer = useRef<number | undefined>(undefined);

  const load = useCallback(async (query: string, f: StateFilter, p: number) => {
    try {
      const res = await api.adminUsers({
        q: query || undefined,
        state: f !== '' && f !== 'no_team' ? f : undefined,
        noTeam: f === 'no_team',
        limit: PAGE_SIZE,
        offset: p * PAGE_SIZE,
      });
      setData(res);
      setLoadError(false);
    } catch {
      setLoadError(true);
    }
  }, []);

  // Debounced reload on q; instant on filter/page.
  useEffect(() => {
    window.clearTimeout(debounceRef.current);
    debounceRef.current = window.setTimeout(() => void load(q, filter, page), 300);
    return () => window.clearTimeout(debounceRef.current);
  }, [q, filter, page, load]);

  // Auto-hide the success notice.
  useEffect(() => {
    if (!notice) return;
    window.clearTimeout(noticeTimer.current);
    noticeTimer.current = window.setTimeout(() => setNotice(null), 4000);
    return () => window.clearTimeout(noticeTimer.current);
  }, [notice]);

  async function onSync() {
    if (syncBusy) return;
    setSyncBusy(true);
    setSyncError(false);
    try {
      await api.syncUsers();
      await load(q, filter, page);
    } catch {
      setSyncError(true);
    } finally {
      setSyncBusy(false);
    }
  }

  /** Runs one account-lifecycle action; reloads the list; maps errors. */
  async function runAction(action: () => Promise<unknown>) {
    if (actionBusy) return;
    setActionBusy(true);
    try {
      await action();
      await load(q, filter, page);
      setNotice(t.users.actionDone);
    } catch (err) {
      setActionError(mapActionError(err));
    } finally {
      setActionBusy(false);
    }
  }

  async function onDeactivateConfirmed() {
    if (!deactivateTarget) return;
    const target = deactivateTarget;
    await runAction(() => api.deactivateUser(target.sub));
    setDeactivateTarget(null);
  }

  async function onRevokeConfirmed() {
    if (!revokeTarget) return;
    const target = revokeTarget;
    await runAction(() => api.revokeAdmin(target.sub));
    setRevokeTarget(null);
  }

  async function onDeleteConfirmed() {
    if (!deleteTarget) return;
    const target = deleteTarget;
    await runAction(() => api.deleteUser(target.sub));
    setDeleteTarget(null);
  }

  async function onPurgeConfirmed() {
    if (!purgeTarget) return;
    const target = purgeTarget;
    await runAction(() => api.purgeUser(target.sub));
    setPurgeTarget(null);
  }

  function onInviteCreated(result: { email: string; invite_sent: boolean; mode: CreateMode }) {
    setInviteOpen(false);
    const parts = [t.users.inviteCreated(result.email)];
    if (result.mode === 'invite' && !result.invite_sent) parts.push(t.users.inviteNotSent);
    setNotice(parts.join(' '));
    void load(q, filter, page);
  }

  const dir = data?.directory;
  const total = data?.total ?? 0;
  const from = total === 0 ? 0 : page * PAGE_SIZE + 1;
  const to = Math.min(total, (page + 1) * PAGE_SIZE);
  const banner = !dir
    ? null
    : !dir.configured
      ? t.users.notConfiguredBanner
      : dir.degraded
        ? t.users.degradedBanner
        : null;

  return (
    <div className="page">
      <AppHeader
        active="users"
        actions={
          <>
            {dir?.configured && (
              <button className="btn primary" onClick={() => setInviteOpen(true)}>
                {t.users.invite}
              </button>
            )}
            <button className="btn" onClick={() => void onSync()} disabled={syncBusy || !dir?.configured}>
              {syncBusy ? t.users.syncBusy : t.users.sync}
            </button>
          </>
        }
      />

      <main className="content">
        {banner && <div className="notice">{banner}</div>}
        {syncError && <p className="error-text">{t.users.syncError}</p>}
        {loadError && <p className="error-text">{t.users.loadError}</p>}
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

        <div className="users-toolbar">
          <input
            placeholder={t.users.searchPlaceholder}
            value={q}
            onChange={(e) => {
              setQ(e.target.value);
              setPage(0);
            }}
          />
          <select
            value={filter}
            onChange={(e) => {
              setFilter(e.target.value as StateFilter);
              setPage(0);
            }}
          >
            <option value="">{t.users.filterAll}</option>
            <option value="active">{t.users.filterActive}</option>
            <option value="inactive">{t.users.filterInactive}</option>
            <option value="deleted">{t.users.filterDeleted}</option>
            <option value="no_team">{t.users.filterNoTeam}</option>
          </select>
          <span className="muted small">
            {dir?.last_sync_at ? t.users.syncedAt(formatLastSeen(dir.last_sync_at)) : t.users.syncNever}
          </span>
        </div>

        {data === null && !loadError && <p className="muted">{t.common.loading}</p>}
        {data !== null && data.users.length === 0 && <p className="muted">{t.users.empty}</p>}

        <ul className="list">
          {data?.users.map((u) => {
            // Deleted rows are ghost remains (deleted in Zitadel, or locally
            // marked so already) — only a repeat/local-cleanup delete makes
            // sense; deactivate/reactivate/grant/revoke would all act on an
            // account that no longer exists upstream.
            const menuItems: MenuItem[] = [];
            if (u.state === 'deleted') {
              menuItems.push({
                label: t.users.menuPurge,
                danger: true,
                onClick: () => setPurgeTarget(u),
                disabled: actionBusy,
              });
            } else {
              if (u.state === 'active') {
                menuItems.push({
                  label: t.users.menuDeactivate,
                  onClick: () => setDeactivateTarget(u),
                  disabled: actionBusy,
                });
              }
              if (u.state === 'inactive') {
                menuItems.push({
                  label: t.users.menuReactivate,
                  onClick: () => void runAction(() => api.reactivateUser(u.sub)),
                  disabled: actionBusy,
                });
              }
              if (u.locked) {
                menuItems.push({
                  label: t.users.menuUnlock,
                  onClick: () => void runAction(() => api.unlockUser(u.sub)),
                  disabled: actionBusy,
                });
              }
              if (u.is_admin) {
                menuItems.push({
                  label: t.users.menuRevokeAdmin,
                  onClick: () => setRevokeTarget(u),
                  disabled: actionBusy,
                });
              } else {
                menuItems.push({
                  label: t.users.menuGrantAdmin,
                  onClick: () => void runAction(() => api.grantAdmin(u.sub)),
                  disabled: actionBusy,
                });
              }
              menuItems.push({
                label: t.users.menuDelete,
                danger: true,
                onClick: () => setDeleteTarget(u),
                disabled: actionBusy,
              });
            }

            return (
              <li className="list-row" key={u.sub}>
                <div className="row-main">
                  <span>
                    {u.display_name || u.sub}
                    {u.is_admin && (
                      <span className="admin-badge user-row-badge">{t.users.adminBadge}</span>
                    )}
                    {u.state === 'inactive' && (
                      <span className="muted small user-row-badge">{t.users.stateInactive}</span>
                    )}
                    {u.state === 'deleted' && (
                      <span className="error-text small user-row-badge">{t.users.stateDeleted}</span>
                    )}
                    {u.blocked && (
                      <span className="error-text small user-row-badge">{t.users.blockedBadge}</span>
                    )}
                    {u.locked && (
                      <span className="error-text small user-row-badge">{t.users.lockedBadge}</span>
                    )}
                  </span>
                  <span className="muted small">{u.email || u.username || u.sub}</span>
                </div>
                <div className="user-row-end">
                  <div className="user-row-teams">
                    {u.teams.length === 0 ? (
                      <span className="muted small">{t.users.noTeams}</span>
                    ) : (
                      u.teams.map((tm) => (
                        <span key={tm.id} className="team-chip" style={teamChipStyle(tm.color)}>
                          {tm.name}
                          {tm.role === 'lead' ? ' ★' : ''}
                        </span>
                      ))
                    )}
                  </div>
                  <CardMenu items={menuItems} />
                </div>
              </li>
            );
          })}
        </ul>

        {total > PAGE_SIZE && (
          <div className="users-pager">
            <button className="btn" disabled={page === 0} onClick={() => setPage((p) => p - 1)}>
              {t.users.prevPage}
            </button>
            <span className="muted small">{t.users.pageInfo(from, to, total)}</span>
            <button className="btn" disabled={to >= total} onClick={() => setPage((p) => p + 1)}>
              {t.users.nextPage}
            </button>
          </div>
        )}
      </main>

      {inviteOpen && (
        <InviteUserModal onCreated={onInviteCreated} onClose={() => setInviteOpen(false)} />
      )}

      {deactivateTarget && (
        <ConfirmModal
          message={t.users.confirmDeactivate(userLabel(deactivateTarget))}
          confirmLabel={t.users.menuDeactivate}
          danger
          busy={actionBusy}
          onConfirm={() => void onDeactivateConfirmed()}
          onCancel={() => setDeactivateTarget(null)}
        />
      )}

      {revokeTarget && (
        <ConfirmModal
          message={t.users.confirmRevokeAdmin(userLabel(revokeTarget))}
          confirmLabel={t.users.menuRevokeAdmin}
          danger
          busy={actionBusy}
          onConfirm={() => void onRevokeConfirmed()}
          onCancel={() => setRevokeTarget(null)}
        />
      )}

      {deleteTarget && (
        <ConfirmModal
          message={t.users.confirmDelete(userLabel(deleteTarget))}
          confirmLabel={t.users.menuDelete}
          danger
          busy={actionBusy}
          onConfirm={() => void onDeleteConfirmed()}
          onCancel={() => setDeleteTarget(null)}
        />
      )}

      {purgeTarget && (
        <ConfirmModal
          message={t.users.confirmPurge(userLabel(purgeTarget))}
          confirmLabel={t.users.menuPurge}
          danger
          busy={actionBusy}
          onConfirm={() => void onPurgeConfirmed()}
          onCancel={() => setPurgeTarget(null)}
        />
      )}
    </div>
  );
}

function generatePassword(): string {
  const values = new Uint32Array(16);
  crypto.getRandomValues(values);
  return Array.from(values, (n) => PASSWORD_CHARS[n % PASSWORD_CHARS.length]).join('');
}

function InviteUserModal({
  onCreated,
  onClose,
}: {
  onCreated(result: { email: string; invite_sent: boolean; mode: CreateMode }): void;
  onClose(): void;
}) {
  const { emailEnabled } = useAuth();
  const [email, setEmail] = useState('');
  const [displayName, setDisplayName] = useState('');
  const [mode, setMode] = useState<CreateMode>(emailEnabled ? 'invite' : 'password');
  const [password, setPassword] = useState('');
  const [copied, setCopied] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [tombstoneHint, setTombstoneHint] = useState(false);
  const tombstoneDebounceRef = useRef<number | undefined>(undefined);

  const trimmedEmail = email.trim();
  const canSubmit = trimmedEmail !== '' && (mode === 'invite' || password.trim().length >= 8);

  // Best-effort, non-blocking hint: does this address belong to a deleted
  // (tombstoned) account? Debounced so it doesn't fire on every keystroke;
  // a lookup failure just means no hint — it must never block submit.
  useEffect(() => {
    window.clearTimeout(tombstoneDebounceRef.current);
    if (!trimmedEmail.includes('@')) {
      setTombstoneHint(false);
      return;
    }
    tombstoneDebounceRef.current = window.setTimeout(() => {
      api
        .adminUsers({ q: trimmedEmail, state: 'deleted', limit: 5 })
        .then((res) => {
          const match = res.users.some((u) => u.email.toLowerCase() === trimmedEmail.toLowerCase());
          setTombstoneHint(match);
        })
        .catch(() => setTombstoneHint(false));
    }, 400);
    return () => window.clearTimeout(tombstoneDebounceRef.current);
  }, [trimmedEmail]);

  async function copyPassword() {
    if (!password) return;
    await navigator.clipboard.writeText(password);
    setCopied(true);
    window.setTimeout(() => setCopied(false), 1500);
  }

  async function submit(e: FormEvent) {
    e.preventDefault();
    if (!canSubmit || busy) return;
    setBusy(true);
    setError(null);
    try {
      const res = await api.createUser({
        email: trimmedEmail,
        display_name: displayName.trim() || undefined,
        mode,
        password: mode === 'password' ? password : undefined,
      });
      onCreated({ email: res.email, invite_sent: res.invite_sent, mode });
    } catch (err) {
      if (err instanceof ApiError) {
        if (err.code === 'email_taken') setError(t.users.inviteEmailTaken);
        else if (err.code === 'password_policy') setError(t.users.invitePasswordPolicy(err.message));
        else if (err.code === 'zitadel_write_unavailable') setError(t.users.writeUnavailable);
        else if (err.code === 'email_unavailable') setError(t.common.emailUnavailable);
        else setError(err.message);
      } else {
        setError(t.common.serverError);
      }
      setBusy(false);
    }
  }

  return (
    <Modal onClose={onClose}>
      <h2>{t.users.inviteTitle}</h2>
      <form className="modal-form" onSubmit={(e) => void submit(e)}>
        <label htmlFor="invite-email">{t.users.inviteEmailLabel}</label>
        <input
          id="invite-email"
          type="email"
          autoFocus
          value={email}
          onChange={(e) => setEmail(e.target.value)}
        />
        {tombstoneHint && <p className="notice">{t.users.tombstoneEmailHint}</p>}

        <label htmlFor="invite-name">{t.users.inviteNameLabel}</label>
        <input
          id="invite-name"
          value={displayName}
          onChange={(e) => setDisplayName(e.target.value)}
        />

        <label
          className="kind-option"
          title={emailEnabled ? undefined : t.common.emailUnavailable}
        >
          <input
            type="radio"
            name="invite-mode"
            checked={mode === 'invite'}
            disabled={!emailEnabled}
            aria-describedby={emailEnabled ? undefined : 'invite-email-off'}
            onChange={() => setMode('invite')}
          />
          <span>{t.users.inviteModeInvite}</span>
        </label>
        {!emailEnabled && (
          <p id="invite-email-off" className="muted small">
            {t.common.emailUnavailable}
          </p>
        )}
        <label className="kind-option">
          <input
            type="radio"
            name="invite-mode"
            checked={mode === 'password'}
            onChange={() => setMode('password')}
          />
          <span>{t.users.inviteModePassword}</span>
        </label>

        {mode === 'password' && (
          <div className="copy-field">
            <label htmlFor="invite-password">{t.users.invitePasswordLabel}</label>
            <div className="copy-row">
              <input
                id="invite-password"
                value={password}
                onChange={(e) => {
                  setPassword(e.target.value);
                  setCopied(false);
                }}
              />
              <button
                type="button"
                className="btn small"
                onClick={() => {
                  setPassword(generatePassword());
                  setCopied(false);
                }}
              >
                {t.users.inviteGenerate}
              </button>
              <button
                type="button"
                className="btn small"
                disabled={!password}
                onClick={() => void copyPassword()}
              >
                {copied ? t.users.inviteCopied : t.users.inviteCopy}
              </button>
            </div>
          </div>
        )}

        {error && <p className="error-text">{error}</p>}
        <div className="modal-actions">
          <button className="btn" type="button" onClick={onClose} disabled={busy}>
            {t.common.cancel}
          </button>
          <button className="btn primary" type="submit" disabled={busy || !canSubmit}>
            {t.users.inviteSubmit}
          </button>
        </div>
      </form>
    </Modal>
  );
}
