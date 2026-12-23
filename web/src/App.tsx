import { BrowserRouter, Navigate, Route, Routes } from 'react-router-dom';
import type { ReactNode } from 'react';
import { AuthProvider, useAuth } from './auth/AuthContext';
import LoginPage from './pages/LoginPage';
import CallbackPage from './pages/CallbackPage';
import StreamsPage from './pages/StreamsPage';
import WatchPage from './pages/WatchPage';
import RecordingsPage from './pages/RecordingsPage';
import TeamsPage from './pages/TeamsPage';
import TeamDetailPage from './pages/TeamDetailPage';
import MyTeamsPage from './pages/MyTeamsPage';
import UsersPage from './pages/UsersPage';
import ViewsPage from './pages/ViewsPage';
import ViewGridPage from './pages/ViewGridPage';
import PublicViewPage from './pages/PublicViewPage';
import InvitePage from './pages/InvitePage';
import StatsPage from './pages/StatsPage';
import AppStatsPage from './pages/AppStatsPage';
import AuditPage from './pages/AuditPage';
import EmbedPage from './pages/EmbedPage';
import { t, useLanguage } from './i18n/strings';

function Loading() {
  return <div className="center-screen muted">{t.common.loading}</div>;
}

function Home() {
  const { ready, session } = useAuth();
  if (!ready) return <Loading />;
  return session ? <StreamsPage /> : <LoginPage />;
}

// Without a session a guarded route shows the login page at its own address
// (see LoginPage); a session without the role goes to '/'.

function RequireAuth({ children }: { children: ReactNode }) {
  const { ready, session } = useAuth();
  if (!ready) return <Loading />;
  if (!session) return <LoginPage />;
  return <>{children}</>;
}

function RequireAdmin({ children }: { children: ReactNode }) {
  const { ready, session } = useAuth();
  if (!ready) return <Loading />;
  if (!session) return <LoginPage />;
  if (!session.isAdmin) return <Navigate to="/" replace />;
  return <>{children}</>;
}

function RequireLead({ children }: { children: ReactNode }) {
  const { ready, session } = useAuth();
  if (!ready) return <Loading />;
  if (!session) return <LoginPage />;
  if (!session.teams.some((tm) => tm.role === 'lead')) {
    return <Navigate to="/" replace />;
  }
  return <>{children}</>;
}

/** Every panel route; rendered inside AuthProvider. */
function PanelRoutes() {
  return (
    <Routes>
      <Route path="/" element={<Home />} />
      <Route path="/auth/callback" element={<CallbackPage />} />
      <Route path="/p/:slug" element={<PublicViewPage />} />
      <Route path="/invite/:token" element={<InvitePage />} />
      <Route
        path="/watch/:id"
        element={
          <RequireAuth>
            <WatchPage />
          </RequireAuth>
        }
      />
      <Route
        path="/recordings/:id"
        element={
          <RequireAuth>
            <RecordingsPage />
          </RequireAuth>
        }
      />
      <Route
        path="/views"
        element={
          <RequireAuth>
            <ViewsPage />
          </RequireAuth>
        }
      />
      <Route
        path="/views/:id"
        element={
          <RequireAuth>
            <ViewGridPage />
          </RequireAuth>
        }
      />
      <Route
        path="/my-team"
        element={
          <RequireLead>
            <MyTeamsPage />
          </RequireLead>
        }
      />
      <Route
        path="/stats"
        element={
          <RequireAdmin>
            <StatsPage />
          </RequireAdmin>
        }
      />
      <Route
        path="/app-stats"
        element={
          <RequireAdmin>
            <AppStatsPage />
          </RequireAdmin>
        }
      />
      <Route
        path="/teams"
        element={
          <RequireAdmin>
            <TeamsPage />
          </RequireAdmin>
        }
      />
      <Route
        path="/teams/:id"
        element={
          <RequireAdmin>
            <TeamDetailPage />
          </RequireAdmin>
        }
      />
      <Route
        path="/users"
        element={
          <RequireAdmin>
            <UsersPage />
          </RequireAdmin>
        }
      />
      <Route
        path="/audit"
        element={
          <RequireAdmin>
            <AuditPage />
          </RequireAdmin>
        }
      />
      <Route path="*" element={<Navigate to="/" replace />} />
    </Routes>
  );
}

export default function App() {
  // A language change re-renders the whole tree from here; every component
  // reads the live `t` binding while rendering. Nothing remounts, so typed
  // input, open dialogs, players and the session survive, and no effect runs
  // again: no hook dependency may be derived from `t`.
  useLanguage();
  return (
    <BrowserRouter>
      <Routes>
        {/* Restream player, framed on other websites: rendered OUTSIDE
            AuthProvider so it never reads or clears the panel session in
            sessionStorage and never calls /config or /me. */}
        <Route path="/embed/:path" element={<EmbedPage />} />
        <Route
          path="*"
          element={
            <AuthProvider>
              <PanelRoutes />
            </AuthProvider>
          }
        />
      </Routes>
    </BrowserRouter>
  );
}
