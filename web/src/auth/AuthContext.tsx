import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useRef,
  useState,
} from 'react';
import type { ReactNode } from 'react';
import { UserManager, WebStorageStateStore } from 'oidc-client-ts';
import type { User } from 'oidc-client-ts';
import { ApiError, configureApi, fetchConfig, fetchMe } from '../api/client';
import type { AppConfig, MyTeam } from '../api/types';
import { returnPathFromState, safeReturnPath } from './returnTo';
import type { SigninReturnState } from './returnTo';

const DEV_TOKEN_KEY = 'rdeststream.devToken';

export type AuthMode = 'oidc' | 'dev';

export interface AuthSession {
  token: string;
  isAdmin: boolean;
  /** GET /api/v1/me public_link_admin: the server's view for public links. */
  publicLinkAdmin: boolean;
  teams: MyTeam[];
  mode: AuthMode;
  displayName: string | null;
}

interface AuthContextValue {
  /** Initial config fetch + session restore finished. */
  ready: boolean;
  config: AppConfig | null;
  configError: boolean;
  /** config.email_enabled; true while the config is unknown (the server
   *  still answers 503 email_unavailable). */
  emailEnabled: boolean;
  session: AuthSession | null;
  reloadConfig(): void;
  /** returnTo: the panel path to open after the callback. */
  loginOidc(returnTo: string): Promise<void>;
  /** Throws Error('invalid_token') when the server rejects the token. */
  loginDev(token: string): Promise<void>;
  logout(): void;
  /** Resolves to the panel path passed to loginOidc ('/' when unsafe). */
  completeOidcCallback(): Promise<string>;
  /** Reads GET /api/v1/me again into the session (roles, teams, public
   *  link admin); a failure leaves the session as it is. */
  refreshMe(): Promise<void>;
}

const AuthContext = createContext<AuthContextValue | null>(null);

function buildUserManager(config: AppConfig): UserManager {
  return new UserManager({
    authority: config.issuer,
    client_id: config.client_id,
    redirect_uri: `${window.location.origin}/auth/callback`,
    post_logout_redirect_uri: `${window.location.origin}/`,
    scope: 'openid profile email offline_access',
    userStore: new WebStorageStateStore({ store: window.sessionStorage }),
    automaticSilentRenew: true,
  });
}

/** Builds an OIDC session; role/team data comes from GET /api/v1/me. */
async function sessionFromUser(user: User): Promise<AuthSession> {
  const me = await fetchMe(user.access_token);
  const p = user.profile;
  const name = p.preferred_username ?? p.name ?? p.email ?? null;
  return {
    token: user.access_token,
    isAdmin: me.is_admin,
    publicLinkAdmin: me.public_link_admin,
    teams: me.teams,
    mode: 'oidc',
    displayName: typeof name === 'string' ? name : null,
  };
}

export function AuthProvider({ children }: { children: ReactNode }) {
  const [ready, setReady] = useState(false);
  const [config, setConfig] = useState<AppConfig | null>(null);
  const [configError, setConfigError] = useState(false);
  const [session, setSession] = useState<AuthSession | null>(null);
  const [configNonce, setConfigNonce] = useState(0);
  const umRef = useRef<UserManager | null>(null);
  const sessionRef = useRef<AuthSession | null>(null);
  const renewingRef = useRef(false);
  sessionRef.current = session;

  // Wire the API client: token injection + global 401 handling.
  useEffect(() => {
    configureApi({
      getToken: () => sessionRef.current?.token ?? null,
      onUnauthorized: () => {
        const cur = sessionRef.current;
        const um = umRef.current;
        if (cur?.mode === 'oidc' && um && !renewingRef.current) {
          renewingRef.current = true;
          um.signinSilent()
            .then((user) => {
              if (!user) throw new Error('silent_renew_failed');
              setSession({ ...cur, token: user.access_token });
            })
            .catch(() => {
              void um.removeUser();
              setSession(null);
            })
            .finally(() => {
              renewingRef.current = false;
            });
          return;
        }
        sessionStorage.removeItem(DEV_TOKEN_KEY);
        if (um) void um.removeUser();
        setSession(null);
      },
    });
  }, []);

  // Load /api/v1/config and restore a stored session (dev token or OIDC).
  useEffect(() => {
    let cancelled = false;
    void (async () => {
      setReady(false);
      setConfigError(false);
      let cfg: AppConfig;
      try {
        cfg = await fetchConfig();
      } catch {
        if (!cancelled) {
          setConfigError(true);
          setReady(true);
        }
        return;
      }
      if (cancelled) return;
      setConfig(cfg);
      if (cfg.issuer && cfg.client_id) {
        if (umRef.current) {
          umRef.current.stopSilentRenew();
          umRef.current.events.unload();
        }
        umRef.current = buildUserManager(cfg);
        umRef.current.events.addUserLoaded((user) => {
          const cur = sessionRef.current;
          if (cur?.mode === 'oidc') {
            setSession({ ...cur, token: user.access_token });
          }
        });
      }

      const devToken = sessionStorage.getItem(DEV_TOKEN_KEY);
      if (devToken) {
        try {
          const me = await fetchMe(devToken);
          if (!cancelled) {
            setSession({
              token: devToken,
              isAdmin: me.is_admin,
              publicLinkAdmin: me.public_link_admin,
              teams: me.teams,
              mode: 'dev',
              displayName: null,
            });
          }
        } catch (err) {
          // Rejected token → forget it; server unreachable → stay logged out.
          if (err instanceof ApiError && err.status === 401) {
            sessionStorage.removeItem(DEV_TOKEN_KEY);
          }
        }
      } else if (umRef.current) {
        try {
          const user = await umRef.current.getUser();
          if (user && !user.expired) {
            const restored = await sessionFromUser(user);
            if (!cancelled) setSession(restored);
          }
        } catch {
          // Corrupt stored state or /me rejected the token — stay logged out.
          void umRef.current.removeUser();
        }
      }
      if (!cancelled) setReady(true);
    })();
    return () => {
      cancelled = true;
    };
  }, [configNonce]);

  const reloadConfig = useCallback(() => setConfigNonce((n) => n + 1), []);

  const loginOidc = useCallback(async (returnTo: string) => {
    if (!umRef.current) return;
    // Kept by oidc-client-ts with this one sign-in request and handed back
    // once, as user.state, by signinRedirectCallback.
    const state: SigninReturnState = { returnTo: safeReturnPath(returnTo) };
    await umRef.current.signinRedirect({ state });
  }, []);

  const loginDev = useCallback(async (token: string) => {
    let me;
    try {
      me = await fetchMe(token);
    } catch (err) {
      if (err instanceof ApiError && err.status === 401) {
        throw new Error('invalid_token');
      }
      throw err;
    }
    sessionStorage.setItem(DEV_TOKEN_KEY, token);
    setSession({
      token,
      isAdmin: me.is_admin,
      publicLinkAdmin: me.public_link_admin,
      teams: me.teams,
      mode: 'dev',
      displayName: null,
    });
  }, []);

  const logout = useCallback(() => {
    sessionStorage.removeItem(DEV_TOKEN_KEY);
    const wasOidc = sessionRef.current?.mode === 'oidc';
    setSession(null);
    if (wasOidc && umRef.current) {
      const um = umRef.current;
      void um.signoutRedirect().catch(() => um.removeUser());
    }
  }, []);

  const completeOidcCallback = useCallback(async () => {
    if (!umRef.current) throw new Error('oidc_not_configured');
    const user = await umRef.current.signinRedirectCallback();
    try {
      setSession(await sessionFromUser(user));
    } catch (err) {
      // /me rejected the fresh token — treat as failed login.
      void umRef.current.removeUser();
      throw err;
    }
    return returnPathFromState(user.state);
  }, []);

  const refreshMe = useCallback(async () => {
    const cur = sessionRef.current;
    if (!cur) return;
    let me;
    try {
      me = await fetchMe(cur.token);
    } catch {
      return;
    }
    setSession((s) =>
      s && s.token === cur.token
        ? { ...s, isAdmin: me.is_admin, publicLinkAdmin: me.public_link_admin, teams: me.teams }
        : s,
    );
  }, []);

  return (
    <AuthContext.Provider
      value={{
        ready,
        config,
        configError,
        emailEnabled: config?.email_enabled !== false,
        session,
        reloadConfig,
        loginOidc,
        loginDev,
        logout,
        completeOidcCallback,
        refreshMe,
      }}
    >
      {children}
    </AuthContext.Provider>
  );
}

export function useAuth(): AuthContextValue {
  const ctx = useContext(AuthContext);
  if (!ctx) throw new Error('useAuth must be used within AuthProvider');
  return ctx;
}
