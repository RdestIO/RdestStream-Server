import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import type { FormEvent } from 'react';
import { useAuth } from '../auth/AuthContext';
import { api, ApiError } from '../api/client';
import type { MyTeam, TeamMember, ViewerStream } from '../api/types';
import AppHeader from '../components/AppHeader';
import CardMenu from '../components/CardMenu';
import ConfirmModal from '../components/ConfirmModal';
import Modal from '../components/Modal';
import NewStreamModal from '../components/NewStreamModal';
import PinModal, { type PinModalData } from '../components/PinModal';
import SourceConfigModal from '../components/SourceConfigModal';
import RestreamModal from '../components/RestreamModal';
import { t, formatLastSeen } from '../i18n/strings';
import { teamChipStyle } from '../teamColor';

function memberLabel(m: TeamMember): string {
  return m.display_name || m.user_sub;
}

/** Maps the lead-scoped team-membership error codes to UI text. */
function mapLeadError(err: unknown): string {
  if (err instanceof ApiError) {
    if (err.code === 'not_team_lead') return t.myTeam.forbidden;
    if (err.code === 'unknown_user') return t.myTeam.unknownUser;
    if (err.code === 'cannot_remove_lead') return t.myTeam.cannotRemoveLead;
    return err.message;
  }
  return t.common.serverError;
}

/** Maps the lead-scoped new-user-invite error codes to UI text.
 *  `zitadel_write_unavailable` reuses the same wording as the admin invite
 *  modal (identical cause: PAT lacks write access / project unconfigured);
 *  `not_team_lead` reuses the generic membership-guard string. */
function mapInviteError(err: unknown): string {
  if (err instanceof ApiError) {
    if (err.code === 'email_taken') return t.myTeam.inviteEmailTaken;
    if (err.code === 'invalid_email') return t.myTeam.inviteInvalidEmail;
    if (err.code === 'zitadel_write_unavailable') return t.users.writeUnavailable;
    if (err.code === 'not_team_lead') return t.myTeam.forbidden;
    if (err.code === 'email_unavailable') return t.common.emailUnavailable;
    if (err.code === 'rate_limited') return t.myTeam.inviteRateLimited;
    return err.message;
  }
  return t.common.serverError;
}

/** Maps the lead-scoped stream-management error codes to UI text. `no_device`
 *  reuses the same "no paired device" wording shown inline on a stream's card. */
function mapStreamError(err: unknown): string {
  if (err instanceof ApiError) {
    if (err.code === 'not_team_lead') return t.myTeam.forbidden;
    if (err.code === 'no_device') return t.streams.noDevice;
    if (err.code === 'stream_not_found') return t.myTeam.streamGone;
    if (err.code === 'device_not_found') return t.myTeam.deviceGone;
    if (err.code === 'recording_limit_reached') return t.streams.recordingLimitReached;
    if (err.code === 'recording_paused') return t.stats.recordingPaused;
    return err.message;
  }
  return t.common.serverError;
}

/** Lead-facing "My team" page: single team goes straight to detail, several
 *  show a color-chip picker first. Route is gated on session.teams having a
 *  'lead' entry (see App.tsx RequireLead). */
export default function MyTeamsPage() {
  const { session } = useAuth();
  const leadTeams = useMemo(
    () => (session?.teams ?? []).filter((tm) => tm.role === 'lead'),
    [session],
  );
  const [selectedId, setSelectedId] = useState<string | null>(null);

  useEffect(() => {
    if (leadTeams.length === 1) setSelectedId(leadTeams[0].id);
  }, [leadTeams]);

  const selected = leadTeams.find((tm) => tm.id === selectedId) ?? null;

  return (
    <div className="page">
      <AppHeader active="myTeam" />
      <main className="content">
        <h1>{leadTeams.length > 1 ? t.myTeam.titleMany : t.myTeam.title}</h1>

        {leadTeams.length > 1 && (
          <>
            <p className="muted small">{t.myTeam.pickTeam}</p>
            <div className="team-picker">
              {leadTeams.map((tm) => (
                <button
                  key={tm.id}
                  className={`team-chip team-chip-btn${tm.id === selectedId ? ' active' : ''}`}
                  style={teamChipStyle(tm.color)}
                  onClick={() => setSelectedId(tm.id)}
                >
                  {tm.name}
                </button>
              ))}
            </div>
          </>
        )}

        {selected && <LeadTeamDetail key={selected.id} team={selected} />}
      </main>
    </div>
  );
}

function LeadTeamDetail({ team }: { team: MyTeam }) {
  const { emailEnabled } = useAuth();
  const [detail, setDetail] = useState<{
    team: { id: string; name: string; color: string; created_at: string };
    members: TeamMember[];
  } | null>(null);
  const [loadError, setLoadError] = useState(false);
  const [notice, setNotice] = useState<string | null>(null);
  const [actionError, setActionError] = useState<string | null>(null);
  const [memberToRemove, setMemberToRemove] = useState<TeamMember | null>(null);
  const [removeBusy, setRemoveBusy] = useState(false);
  const [pickerOpen, setPickerOpen] = useState(false);
  const [inviteOpen, setInviteOpen] = useState(false);
  const noticeTimer = useRef<number | undefined>(undefined);

  const load = useCallback(async () => {
    try {
      const d = await api.leadTeamDetail(team.id);
      setDetail(d);
      setLoadError(false);
    } catch {
      setLoadError(true);
    }
  }, [team.id]);

  useEffect(() => {
    void load();
  }, [load]);

  useEffect(() => {
    if (!notice) return;
    window.clearTimeout(noticeTimer.current);
    noticeTimer.current = window.setTimeout(() => setNotice(null), 4000);
    return () => window.clearTimeout(noticeTimer.current);
  }, [notice]);

  async function onRemoveConfirmed() {
    if (!memberToRemove || removeBusy) return;
    setRemoveBusy(true);
    try {
      await api.leadRemoveMember(team.id, memberToRemove.user_sub);
      await load();
      setNotice(t.myTeam.removed);
    } catch (err) {
      setActionError(mapLeadError(err));
    } finally {
      setRemoveBusy(false);
      setMemberToRemove(null);
    }
  }

  function onInvited(result: { email: string; invite_sent: boolean; member_added: boolean }) {
    setInviteOpen(false);
    const parts = [t.myTeam.inviteCreated(result.email)];
    if (!result.invite_sent) parts.push(t.users.inviteNotSent);
    if (!result.member_added) parts.push(t.myTeam.inviteNotAttached);
    setNotice(parts.join(' '));
    void load();
  }

  return (
    <section className="section card">
      <div className="detail-head">
        <h2>
          {detail?.team.color && (
            <span className="team-color-dot" style={{ background: detail.team.color }} />
          )}
          {detail?.team.name ?? team.name}
        </h2>
      </div>

      {loadError && <p className="error-text">{t.myTeam.loadError}</p>}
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
      {detail === null && !loadError && <p className="muted">{t.common.loading}</p>}

      {detail && (
        <>
          <div className="section-head">
            <h3>{t.myTeam.membersTitle}</h3>
            <div className="section-head-actions">
              <button
                className="btn"
                onClick={() => setInviteOpen(true)}
                disabled={!emailEnabled}
                title={emailEnabled ? undefined : t.common.emailUnavailable}
                aria-describedby={emailEnabled ? undefined : 'lead-invite-email-off'}
              >
                {t.myTeam.inviteNew}
              </button>
              <button
                className="btn primary"
                onClick={() => setPickerOpen((o) => !o)}
                aria-expanded={pickerOpen}
              >
                {t.myTeam.addMember}
              </button>
            </div>
          </div>
          {!emailEnabled && (
            <p id="lead-invite-email-off" className="muted small">
              {t.common.emailUnavailable}
            </p>
          )}

          <ul className="list">
            {detail.members.map((m) => (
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
                      <span className="error-text small user-row-badge">
                        {t.teamDetail.stateDeletedChip}
                      </span>
                    )}
                    {m.state === 'inactive' && (
                      <span className="muted small user-row-badge">
                        {t.teamDetail.stateInactiveChip}
                      </span>
                    )}
                    {!m.state && (
                      <span className="muted small user-row-badge">
                        {t.teamDetail.stateUnknownChip}
                      </span>
                    )}
                  </span>
                  {m.email && <span className="muted small">{m.email}</span>}
                </div>
                {m.role === 'member' && (
                  <button className="btn" onClick={() => setMemberToRemove(m)}>
                    {t.myTeam.removeMember}
                  </button>
                )}
              </li>
            ))}
          </ul>

          {pickerOpen && (
            <LeadUserPicker
              key={team.id}
              teamId={team.id}
              memberSubs={detail.members.map((m) => m.user_sub)}
              onAdded={async (ok, err) => {
                await load();
                if (ok) setNotice(ok);
                if (err) setActionError(err);
              }}
            />
          )}

          <LeadStreamsSection
            teamId={team.id}
            onNotice={setNotice}
            onError={setActionError}
          />
        </>
      )}

      {memberToRemove && (
        <ConfirmModal
          message={t.myTeam.confirmRemove(memberLabel(memberToRemove))}
          confirmLabel={t.myTeam.removeMember}
          danger
          busy={removeBusy}
          onConfirm={() => void onRemoveConfirmed()}
          onCancel={() => setMemberToRemove(null)}
        />
      )}

      {inviteOpen && (
        <LeadInviteModal teamId={team.id} onInvited={onInvited} onClose={() => setInviteOpen(false)} />
      )}
    </section>
  );
}

/** "Invite new user" modal on the lead's team page: creates a brand-new
 *  Zitadel account by e-mail and adds it to this team in one request — no
 *  mode choice, no password field (unlike the admin invite modal on
 *  UsersPage, which also covers existing-account start-password creation). */
function LeadInviteModal({
  teamId,
  onInvited,
  onClose,
}: {
  teamId: string;
  onInvited(result: { email: string; invite_sent: boolean; member_added: boolean }): void;
  onClose(): void;
}) {
  const [email, setEmail] = useState('');
  const [displayName, setDisplayName] = useState('');
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  const trimmedEmail = email.trim();
  const canSubmit = trimmedEmail !== '';

  async function submit(e: FormEvent) {
    e.preventDefault();
    if (!canSubmit || busy) return;
    setBusy(true);
    setError(null);
    try {
      const res = await api.leadInviteUser(teamId, {
        email: trimmedEmail,
        display_name: displayName.trim() || undefined,
      });
      onInvited(res);
    } catch (err) {
      setError(mapInviteError(err));
      setBusy(false);
    }
  }

  return (
    <Modal onClose={onClose}>
      <h2>{t.myTeam.inviteModalTitle}</h2>
      <form className="modal-form" onSubmit={(e) => void submit(e)}>
        <label htmlFor="lead-invite-email">{t.users.inviteEmailLabel}</label>
        <input
          id="lead-invite-email"
          type="email"
          autoFocus
          value={email}
          onChange={(e) => setEmail(e.target.value)}
        />

        <label htmlFor="lead-invite-name">{t.users.inviteNameLabel}</label>
        <input
          id="lead-invite-name"
          value={displayName}
          onChange={(e) => setDisplayName(e.target.value)}
        />

        {error && <p className="error-text">{error}</p>}
        <div className="modal-actions">
          <button className="btn" type="button" onClick={onClose} disabled={busy}>
            {t.common.cancel}
          </button>
          <button className="btn primary" type="submit" disabled={busy || !canSubmit}>
            {t.myTeam.inviteSubmit}
          </button>
        </div>
      </form>
    </Modal>
  );
}

function LeadUserPicker({
  teamId,
  memberSubs,
  onAdded,
}: {
  teamId: string;
  memberSubs: string[];
  onAdded(notice: string | null, error: string | null): Promise<void>;
}) {
  const [q, setQ] = useState('');
  const [users, setUsers] = useState<{ sub: string; display_name: string; email: string }[] | null>(
    null,
  );
  const [fetchFailed, setFetchFailed] = useState(false);
  const [busySub, setBusySub] = useState<string | null>(null);
  const debounceRef = useRef<number | undefined>(undefined);
  const genRef = useRef(0);

  const load = useCallback(async (query: string) => {
    const gen = ++genRef.current;
    try {
      const res = await api.leadSearchUsers(query);
      if (gen !== genRef.current) return;
      setUsers(res.users);
      setFetchFailed(false);
    } catch {
      if (gen !== genRef.current) return;
      setFetchFailed(true);
    }
  }, []);

  useEffect(() => {
    window.clearTimeout(debounceRef.current);
    debounceRef.current = window.setTimeout(() => void load(q), 300);
    return () => window.clearTimeout(debounceRef.current);
  }, [q, load]);

  const memberSet = new Set(memberSubs);

  async function add(sub: string) {
    if (busySub) return;
    setBusySub(sub);
    try {
      await api.leadAddMember(teamId, sub);
      await onAdded(t.myTeam.added, null);
    } catch (err) {
      await onAdded(null, mapLeadError(err));
    } finally {
      setBusySub(null);
    }
  }

  if (fetchFailed) {
    return (
      <div className="user-picker">
        <p className="notice">{t.teamDetail.usersUnavailable}</p>
        <button className="btn" onClick={() => void load(q)}>
          {t.teamDetail.directoryRetry}
        </button>
      </div>
    );
  }

  return (
    <div className="user-picker">
      <p className="muted small">{t.myTeam.pickerScopeHint}</p>
      <input
        placeholder={t.myTeam.searchPlaceholder}
        value={q}
        onChange={(e) => setQ(e.target.value)}
      />
      {users === null && <p className="muted small">{t.teamDetail.usersLoading}</p>}
      {users !== null && users.length === 0 && (
        <p className="muted small">{t.myTeam.searchEmpty}</p>
      )}
      <ul className="list picker-list">
        {users?.map((u) => {
          const isMember = memberSet.has(u.sub);
          return (
            <li className="list-row" key={u.sub}>
              <div className="row-main">
                <span>{u.display_name || u.sub}</span>
                {u.email && <span className="muted small">{u.email}</span>}
              </div>
              {isMember ? (
                <span className="muted small">{t.myTeam.alreadyMember}</span>
              ) : (
                <button
                  className="btn primary"
                  disabled={busySub === u.sub}
                  onClick={() => void add(u.sub)}
                >
                  {t.myTeam.add}
                </button>
              )}
            </li>
          );
        })}
      </ul>
    </div>
  );
}

/**
 * "Streams" section of the lead's team page: create/launch/stop/record, no
 * delete. The team-lead detail endpoint doesn't carry streams, so the list
 * comes from the viewer endpoint (api.streams(), team-visibility filtered
 * server-side already) and is narrowed here to this team — online status
 * comes for free that way.
 *
 * That viewer list has no `record_enabled` (it's deliberately excluded from
 * the polled list, same as admin's credential fields), so the REC chip and
 * the enable/disable menu label reflect only what this session has already
 * learned about a stream (from a create, a credentials fetch, or a toggle),
 * defaulting to "not recording" until then — the same graceful-degradation
 * fallback the admin page already uses for its own `adminById` map.
 */
function LeadStreamsSection({
  teamId,
  onNotice,
  onError,
}: {
  teamId: string;
  onNotice(notice: string): void;
  onError(error: string): void;
}) {
  const [streams, setStreams] = useState<ViewerStream[] | null>(null);
  const [loadError, setLoadError] = useState(false);
  const [recordById, setRecordById] = useState<ReadonlyMap<string, boolean>>(new Map());
  const [pinModal, setPinModal] = useState<PinModalData | null>(null);
  const [sourceConfigStream, setSourceConfigStream] = useState<{
    id: string;
    name: string;
  } | null>(null);
  const [restreamStream, setRestreamStream] = useState<{
    id: string;
    name: string;
  } | null>(null);
  const [newStreamOpen, setNewStreamOpen] = useState(false);
  const [stopTarget, setStopTarget] = useState<ViewerStream | null>(null);
  const [stopBusy, setStopBusy] = useState(false);
  const [deleteTarget, setDeleteTarget] = useState<ViewerStream | null>(null);
  const [deleteBusy, setDeleteBusy] = useState(false);
  const [unpairTarget, setUnpairTarget] = useState<ViewerStream | null>(null);
  const [unpairBusy, setUnpairBusy] = useState(false);

  const load = useCallback(async () => {
    try {
      const res = await api.streams();
      setStreams(res.streams.filter((s) => s.team?.id === teamId));
      setLoadError(false);
    } catch {
      setLoadError(true);
    }
  }, [teamId]);

  useEffect(() => {
    void load();
  }, [load]);

  function noteRecord(id: string, enabled: boolean) {
    setRecordById((prev) => new Map(prev).set(id, enabled));
  }

  // Memoized on teamId only (stable identity): SourceConfigModal re-fetches
  // credentials whenever this function's identity changes, so an inline
  // closure here would re-trigger on every state update it causes — an
  // infinite fetch loop. setRecordById's updater form is stable and reads
  // fresh state regardless, so this is safe to keep to one call per open.
  const loadStreamCredentials = useCallback(
    async (id: string) => {
      const body = await api.leadStreamCredentials(teamId, id);
      setRecordById((prev) => new Map(prev).set(id, body.record_enabled));
      return body;
    },
    [teamId],
  );

  async function onGeneratePin(stream: ViewerStream) {
    try {
      const res = await api.leadCreatePin(teamId, stream.id);
      setPinModal({ streamName: stream.name, pin: res.pin, expiresAt: res.expires_at });
    } catch (err) {
      onError(mapStreamError(err));
    }
  }

  async function onToggleRecording(stream: ViewerStream) {
    const enabled = recordById.get(stream.id) ?? false;
    try {
      const body = await api.leadSetStreamRecording(teamId, stream.id, !enabled);
      noteRecord(stream.id, body.record_enabled);
      await load();
    } catch (err) {
      onError(mapStreamError(err));
    }
  }

  async function onStopConfirmed() {
    if (!stopTarget || stopBusy) return;
    setStopBusy(true);
    try {
      await api.leadStopStream(teamId, stopTarget.id);
      onNotice(t.streams.stopNotice);
      await load();
    } catch (err) {
      onError(mapStreamError(err));
    } finally {
      setStopBusy(false);
      setStopTarget(null);
    }
  }

  async function onUnpairConfirmed() {
    if (!unpairTarget || unpairBusy) return;
    setUnpairBusy(true);
    try {
      await api.leadUnpairDevice(teamId, unpairTarget.id);
    } catch (err) {
      onError(mapStreamError(err));
    } finally {
      setUnpairBusy(false);
      setUnpairTarget(null);
    }
    await load();
  }

  async function onDeleteConfirmed() {
    if (!deleteTarget || deleteBusy) return;
    setDeleteBusy(true);
    try {
      await api.leadDeleteStream(teamId, deleteTarget.id);
      onNotice(t.myTeam.streamDeleted);
      await load();
    } catch (err) {
      onError(mapStreamError(err));
    } finally {
      setDeleteBusy(false);
      setDeleteTarget(null);
    }
  }

  return (
    <section className="section card">
      <div className="section-head">
        <h3>{t.myTeam.streamsTitle}</h3>
        <button className="btn primary" onClick={() => setNewStreamOpen(true)}>
          {t.streams.newStream}
        </button>
      </div>

      {loadError && <p className="error-text">{t.streams.loadError}</p>}
      {streams === null && !loadError && <p className="muted">{t.common.loading}</p>}
      {streams !== null && streams.length === 0 && (
        <p className="muted">{t.myTeam.streamsEmpty}</p>
      )}

      <ul className="list">
        {streams?.map((stream) => {
          const recording = recordById.get(stream.id) ?? false;
          return (
            <li className="list-row" key={stream.id}>
              <div className="row-main">
                <span>
                  {stream.name}
                  {recording && (
                    <span className="rec-chip user-row-badge">{t.streams.recChip}</span>
                  )}
                </span>
                <span className="muted small">{stream.path}</span>
              </div>
              <CardMenu
                items={[
                  stream.kind === 'device'
                    ? { label: t.streams.menuPin, onClick: () => void onGeneratePin(stream) }
                    : {
                        label: t.streams.menuSourceConfig,
                        onClick: () =>
                          setSourceConfigStream({ id: stream.id, name: stream.name }),
                      },
                  {
                    label: t.streams.menuRestream,
                    onClick: () => setRestreamStream({ id: stream.id, name: stream.name }),
                  },
                  {
                    label: recording ? t.streams.menuRecordingDisable : t.streams.menuRecordingEnable,
                    onClick: () => void onToggleRecording(stream),
                  },
                  {
                    label: t.streams.menuStop,
                    onClick: () => setStopTarget(stream),
                  },
                  ...(stream.kind === 'device'
                    ? [
                        {
                          label: t.streams.menuUnpair,
                          disabled: !stream.device,
                          onClick: () => setUnpairTarget(stream),
                        },
                      ]
                    : []),
                  {
                    label: t.streams.menuDelete,
                    danger: true,
                    onClick: () => setDeleteTarget(stream),
                  },
                ]}
              />
            </li>
          );
        })}
      </ul>

      {pinModal && <PinModal data={pinModal} onClose={() => setPinModal(null)} />}

      {sourceConfigStream && (
        <SourceConfigModal
          streamId={sourceConfigStream.id}
          streamName={sourceConfigStream.name}
          loadCredentials={loadStreamCredentials}
          onClose={() => setSourceConfigStream(null)}
        />
      )}

      {restreamStream && (
        <RestreamModal
          scope={{ teamId }}
          streamId={restreamStream.id}
          streamName={restreamStream.name}
          onClose={() => setRestreamStream(null)}
        />
      )}

      {newStreamOpen && (
        <NewStreamModal
          onCreate={(name, kind) => api.leadCreateStream(teamId, name, kind)}
          onCreated={async (stream) => {
            setNewStreamOpen(false);
            noteRecord(stream.id, stream.record_enabled);
            await load();
            if (stream.kind === 'external') {
              setSourceConfigStream({ id: stream.id, name: stream.name });
            } else {
              // Device stream: go straight to a pairing PIN + QR code.
              try {
                const res = await api.leadCreatePin(teamId, stream.id);
                setPinModal({
                  streamName: stream.name,
                  pin: res.pin,
                  expiresAt: res.expires_at,
                });
              } catch (err) {
                onError(mapStreamError(err));
              }
            }
          }}
          onClose={() => setNewStreamOpen(false)}
        />
      )}

      {stopTarget && (
        <ConfirmModal
          message={t.streams.confirmStop(stopTarget.name)}
          confirmLabel={t.streams.menuStop}
          danger
          busy={stopBusy}
          onConfirm={() => void onStopConfirmed()}
          onCancel={() => setStopTarget(null)}
        />
      )}

      {unpairTarget && (
        <ConfirmModal
          message={t.streams.confirmUnpair(unpairTarget.device?.name ?? unpairTarget.name)}
          confirmLabel={t.streams.menuUnpair}
          danger
          busy={unpairBusy}
          onConfirm={() => void onUnpairConfirmed()}
          onCancel={() => setUnpairTarget(null)}
        />
      )}

      {deleteTarget && (
        <ConfirmModal
          message={t.streams.confirmDelete(deleteTarget.name)}
          confirmLabel={t.streams.menuDelete}
          danger
          busy={deleteBusy}
          onConfirm={() => void onDeleteConfirmed()}
          onCancel={() => setDeleteTarget(null)}
        />
      )}
    </section>
  );
}
