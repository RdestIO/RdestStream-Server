import { useCallback, useEffect, useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { api, ApiError } from '../api/client';
import type { OrgInvite, TeamSummary } from '../api/types';
import AppHeader from '../components/AppHeader';
import CardMenu from '../components/CardMenu';
import ConfirmModal from '../components/ConfirmModal';
import InviteOrgModal, { inviteLink } from '../components/InviteOrgModal';
import NameModal from '../components/NameModal';
import TeamColorModal from '../components/TeamColorModal';
import { formatDate, t } from '../i18n/strings';

export default function TeamsPage() {
  const navigate = useNavigate();
  const [teams, setTeams] = useState<TeamSummary[] | null>(null);
  const [loadError, setLoadError] = useState(false);
  const [actionError, setActionError] = useState<string | null>(null);
  const [newTeamOpen, setNewTeamOpen] = useState(false);
  const [toDelete, setToDelete] = useState<TeamSummary | null>(null);
  const [deleteBusy, setDeleteBusy] = useState(false);
  const [colorTeam, setColorTeam] = useState<TeamSummary | null>(null);
  const [colorBusy, setColorBusy] = useState(false);
  const [invites, setInvites] = useState<OrgInvite[] | null>(null);
  const [invitesError, setInvitesError] = useState(false);
  const [inviteOpen, setInviteOpen] = useState(false);
  const [toRevoke, setToRevoke] = useState<OrgInvite | null>(null);
  const [revokeBusy, setRevokeBusy] = useState(false);
  const [copiedId, setCopiedId] = useState<string | null>(null);

  const load = useCallback(async () => {
    try {
      const res = await api.teams();
      setTeams(res.teams);
      setLoadError(false);
    } catch {
      setLoadError(true);
    }
  }, []);

  const loadInvites = useCallback(async () => {
    try {
      const res = await api.listInvites();
      setInvites(res.invites);
      setInvitesError(false);
    } catch {
      setInvitesError(true);
    }
  }, []);

  useEffect(() => {
    void load();
    void loadInvites();
  }, [load, loadInvites]);

  async function onColorSubmit(color: string) {
    if (!colorTeam || colorBusy) return;
    setColorBusy(true);
    try {
      await api.setTeamColor(colorTeam.id, color);
      await load();
      setColorTeam(null);
    } catch (err) {
      const msg = err instanceof ApiError ? err.message : t.common.serverError;
      setActionError(`${t.streams.actionError}: ${msg}`);
    } finally {
      setColorBusy(false);
    }
  }

  async function onDeleteConfirmed() {
    if (!toDelete || deleteBusy) return;
    setDeleteBusy(true);
    try {
      await api.deleteTeam(toDelete.id);
      await load();
    } catch (err) {
      const msg = err instanceof ApiError ? err.message : t.common.serverError;
      setActionError(`${t.streams.actionError}: ${msg}`);
    } finally {
      setDeleteBusy(false);
      setToDelete(null);
    }
  }

  async function onRevokeConfirmed() {
    if (!toRevoke || revokeBusy) return;
    setRevokeBusy(true);
    try {
      await api.revokeInvite(toRevoke.id);
      await loadInvites();
    } catch (err) {
      const msg = err instanceof ApiError ? err.message : t.common.serverError;
      setActionError(`${t.streams.actionError}: ${msg}`);
      void loadInvites();
    } finally {
      setRevokeBusy(false);
      setToRevoke(null);
    }
  }

  function copyInvite(id: string, token: string) {
    const link = inviteLink(token);
    const clip = navigator.clipboard;
    if (!clip) {
      setActionError(`${t.streams.actionError}: ${t.teams.invites.copyFailed}`);
      return;
    }
    clip.writeText(link).then(
      () => {
        setCopiedId(id);
        window.setTimeout(() => setCopiedId(null), 1500);
      },
      () => setActionError(`${t.streams.actionError}: ${t.teams.invites.copyFailed}`),
    );
  }

  const fmtDate = (iso: string) => formatDate(iso);

  return (
    <div className="page">
      <AppHeader
        active="teams"
        actions={
          <>
            <button className="btn" onClick={() => setInviteOpen(true)}>
              {t.teams.invites.button}
            </button>
            <button className="btn primary" onClick={() => setNewTeamOpen(true)}>
              {t.teams.newTeam}
            </button>
          </>
        }
      />

      <main className="content">
        {loadError && <p className="error-text">{t.teams.loadError}</p>}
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
        {teams === null && !loadError && (
          <p className="muted">{t.common.loading}</p>
        )}
        {teams !== null && teams.length === 0 && (
          <p className="muted">{t.teams.empty}</p>
        )}

        <div className="cards">
          {teams?.map((team) => (
            <div
              className="card team-card"
              key={team.id}
              role="link"
              tabIndex={0}
              onClick={() => navigate(`/teams/${team.id}`)}
              onKeyDown={(e) => {
                if (e.key === 'Enter') navigate(`/teams/${team.id}`);
              }}
            >
              <div className="stream-card-head">
                <h2 className="stream-name">
                  {team.color && (
                    <span
                      className="team-color-dot"
                      style={{ background: team.color }}
                    />
                  )}
                  {team.name}
                </h2>
                <CardMenu
                  items={[
                    {
                      label: t.teams.menuColor,
                      onClick: () => setColorTeam(team),
                    },
                    {
                      label: t.teams.menuDelete,
                      danger: true,
                      onClick: () => setToDelete(team),
                    },
                  ]}
                />
              </div>
              <p className="muted">
                {t.teams.summary(team.member_count, team.stream_count)}
              </p>
            </div>
          ))}
        </div>

        <section className="section invites-section">
          <div className="section-head">
            <h2>{t.teams.invites.sectionTitle}</h2>
          </div>
          {invitesError && <p className="error-text">{t.teams.invites.loadError}</p>}
          {invites !== null && invites.length === 0 && (
            <p className="muted">{t.teams.invites.empty}</p>
          )}
          {invites && invites.length > 0 && (
            <ul className="list">
              {invites.map((inv) => {
                const team = inv.team;
                const token = inv.token;
                return (
                  <li className="list-row" key={inv.id}>
                    <div className="row-main">
                      <span>
                        <span className={`badge invite-status ${inv.status}`}>
                          {t.teams.invites.status[inv.status]}
                        </span>{' '}
                        {inv.note || <span className="muted">{t.teams.invites.noNote}</span>}
                      </span>
                      <span className="muted small">
                        {t.teams.invites.by(inv.created_by_name || inv.created_by)} ·{' '}
                        {inv.status === 'used'
                          ? team
                            ? t.teams.invites.usedBy(team.name)
                            : t.teams.invites.teamDeleted
                          : t.teams.invites.expires(fmtDate(inv.expires_at))}
                      </span>
                    </div>
                    {inv.status === 'pending' && (
                      <div className="stream-actions">
                        {token ? (
                          <button className="btn small" onClick={() => copyInvite(inv.id, token)}>
                            {copiedId === inv.id ? t.teams.invites.copied : t.teams.invites.copyLink}
                          </button>
                        ) : (
                          <span className="muted small">{t.teams.invites.linkUnreadable}</span>
                        )}
                        <button className="btn small danger" onClick={() => setToRevoke(inv)}>
                          {t.teams.invites.revoke}
                        </button>
                      </div>
                    )}
                    {inv.status === 'used' && team && (
                      <div className="stream-actions">
                        <button className="btn small" onClick={() => navigate(`/teams/${team.id}`)}>
                          {team.name}
                        </button>
                      </div>
                    )}
                  </li>
                );
              })}
            </ul>
          )}
        </section>
      </main>

      {newTeamOpen && (
        <NameModal
          title={t.teams.newTeamTitle}
          label={t.teams.newTeamLabel}
          placeholder={t.teams.newTeamPlaceholder}
          submitLabel={t.teams.create}
          maxLength={100}
          errorFor={(err) => {
            if (err instanceof ApiError) {
              if (err.code === 'team_exists') return t.teams.exists;
              if (err.code === 'invalid_name') return t.teams.invalidName;
              return err.message;
            }
            return t.common.serverError;
          }}
          onSubmit={async (name) => {
            const created = await api.createTeam(name);
            setNewTeamOpen(false);
            navigate(`/teams/${created.id}`);
          }}
          onClose={() => setNewTeamOpen(false)}
        />
      )}

      {colorTeam && (
        <TeamColorModal
          teamName={colorTeam.name}
          initialColor={colorTeam.color}
          busy={colorBusy}
          onSubmit={(color) => void onColorSubmit(color)}
          onClose={() => setColorTeam(null)}
        />
      )}

      {toDelete && (
        <ConfirmModal
          message={t.teams.confirmDelete(toDelete.name)}
          confirmLabel={t.teams.menuDelete}
          danger
          busy={deleteBusy}
          onConfirm={() => void onDeleteConfirmed()}
          onCancel={() => setToDelete(null)}
        />
      )}

      {inviteOpen && (
        <InviteOrgModal
          onCreated={() => void loadInvites()}
          onClose={() => setInviteOpen(false)}
        />
      )}

      {toRevoke && (
        <ConfirmModal
          message={t.teams.invites.confirmRevoke(toRevoke.note)}
          confirmLabel={t.teams.invites.revoke}
          danger
          busy={revokeBusy}
          onConfirm={() => void onRevokeConfirmed()}
          onCancel={() => setToRevoke(null)}
        />
      )}
    </div>
  );
}
