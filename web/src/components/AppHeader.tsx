import type { ReactNode } from 'react';
import { Link, useNavigate } from 'react-router-dom';
import { useAuth } from '../auth/AuthContext';
import { t } from '../i18n/strings';
import { teamChipStyle } from '../teamColor';
import LanguageSwitch from './LanguageSwitch';

interface Props {
  active:
    | 'streams'
    | 'views'
    | 'myTeam'
    | 'teams'
    | 'users'
    | 'stats'
    | 'appStats'
    | 'audit';
  /** Page-specific action buttons, rendered before the logout button. */
  actions?: ReactNode;
}

/** Shared top bar: app name, section nav (Teams is admin-only, My team is
 *  lead-only), session info, language switch. */
export default function AppHeader({ active, actions }: Props) {
  const { session, logout } = useAuth();
  const navigate = useNavigate();
  const isAdmin = session?.isAdmin ?? false;
  const isLead = session?.teams.some((tm) => tm.role === 'lead') ?? false;

  return (
    <header className="topbar app-header">
      <div className="topbar-title">
        <h1 className="brand">{t.appName}</h1>
        <nav className="nav">
          <Link
            className={`nav-link${active === 'streams' ? ' active' : ''}`}
            to="/"
          >
            {t.nav.streams}
          </Link>
          <Link
            className={`nav-link${active === 'views' ? ' active' : ''}`}
            to="/views"
          >
            {t.nav.views}
          </Link>
          {isLead && (
            <Link
              className={`nav-link${active === 'myTeam' ? ' active' : ''}`}
              to="/my-team"
            >
              {t.nav.myTeam}
            </Link>
          )}
          {isAdmin && (
            <Link
              className={`nav-link${active === 'teams' ? ' active' : ''}`}
              to="/teams"
            >
              {t.nav.teams}
            </Link>
          )}
          {isAdmin && (
            <Link className={`nav-link${active === 'users' ? ' active' : ''}`} to="/users">
              {t.nav.users}
            </Link>
          )}
          {isAdmin && (
            <Link
              className={`nav-link${active === 'audit' ? ' active' : ''}`}
              to="/audit"
            >
              {t.nav.audit}
            </Link>
          )}
          {isAdmin && (
            <Link
              className={`nav-link${active === 'stats' ? ' active' : ''}`}
              to="/stats"
            >
              {t.nav.stats}
            </Link>
          )}
          {isAdmin && (
            <Link
              className={`nav-link${active === 'appStats' ? ' active' : ''}`}
              to="/app-stats"
            >
              {t.nav.appStats}
            </Link>
          )}
        </nav>
      </div>
      <div className="topbar-actions">
        {session?.mode === 'dev' && (
          <span className="dev-badge" title={t.header.devBadgeTitle}>
            {t.header.devBadge}
          </span>
        )}
        {session && session.teams.length > 0 && (
          <span className="header-teams">
            {session.teams.map((tm) => (
              <span key={tm.id} className="team-chip" style={teamChipStyle(tm.color)}>
                {tm.name}
              </span>
            ))}
          </span>
        )}
        {isAdmin && (
          <span className="admin-badge" title={t.streams.adminBadge}>
            {t.streams.adminBadge}
          </span>
        )}
        {session?.displayName && (
          <span className="muted">{session.displayName}</span>
        )}
        <span className="topbar-buttons">
          {actions}
          <LanguageSwitch />
          <button
            className="btn"
            onClick={() => {
              // Leave the page first: a guarded page would show the login
              // form at its address and the next login would return to it.
              navigate('/', { replace: true });
              logout();
            }}
          >
            {t.common.logout}
          </button>
        </span>
      </div>
    </header>
  );
}
