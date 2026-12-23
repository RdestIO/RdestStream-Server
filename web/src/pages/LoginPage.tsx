import { useEffect, useState } from 'react';
import type { FormEvent } from 'react';
import { useLocation, useNavigate } from 'react-router-dom';
import { useAuth } from '../auth/AuthContext';
import { t } from '../i18n/strings';
import LanguageSwitch from '../components/LanguageSwitch';

/**
 * Rendered on '/' and in place of a guarded page without a session, so the
 * address stays the requested page: a dev-token login re-renders that page,
 * an OIDC login carries it through the sign-in state.
 */
export default function LoginPage() {
  const { config, configError, reloadConfig, loginOidc, loginDev } = useAuth();
  const location = useLocation();
  const navigate = useNavigate();
  const hasOidc = Boolean(config?.issuer && config?.client_id);
  // The token form only where the server accepts a static ADMIN_TOKEN.
  const hasDevToken = config?.admin_token_enabled === true;

  // A session that ended on a guarded page leaves that entry's state (the
  // stream name from the streams list) for whoever uses the tab next.
  useEffect(() => {
    if (location.state == null) return;
    const { pathname, search, hash } = location;
    navigate({ pathname, search, hash }, { replace: true, state: null });
  }, [location, navigate]);
  const [showDev, setShowDev] = useState(false);
  const [devToken, setDevToken] = useState('');
  // The cause, translated while rendering: a language switch translates it too.
  const [devError, setDevError] = useState<'invalid' | 'server' | null>(null);
  const [busy, setBusy] = useState(false);

  const devFormVisible = hasDevToken && (!hasOidc || showDev);

  async function submitDev(e: FormEvent) {
    e.preventDefault();
    const token = devToken.trim();
    if (!token || busy) return;
    setBusy(true);
    setDevError(null);
    try {
      await loginDev(token);
    } catch (err) {
      setDevError(err instanceof Error && err.message === 'invalid_token' ? 'invalid' : 'server');
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="center-screen">
      <div className="card login-card">
        <h1 className="login-title brand">{t.appName}</h1>
        <p className="muted">{t.login.subtitle}</p>

        {configError ? (
          <>
            <p className="error-text">{t.login.configError}</p>
            <button className="btn primary" onClick={reloadConfig}>
              {t.common.retry}
            </button>
          </>
        ) : (
          <>
            {hasOidc ? (
              <button
                className="btn primary wide"
                onClick={() =>
                  void loginOidc(location.pathname + location.search + location.hash)
                }
              >
                {t.login.zitadelButton}
              </button>
            ) : (
              <p className="notice">
                {hasDevToken ? t.login.zitadelMissingDev : t.login.zitadelMissing}
              </p>
            )}

            {hasDevToken && !devFormVisible && (
              <button className="link-btn" onClick={() => setShowDev(true)}>
                {t.login.devLink}
              </button>
            )}

            {devFormVisible && (
              <form className="dev-form" onSubmit={submitDev}>
                <label htmlFor="dev-token">{t.login.devLabel}</label>
                <input
                  id="dev-token"
                  type="password"
                  autoComplete="off"
                  placeholder={t.login.devPlaceholder}
                  value={devToken}
                  onChange={(e) => setDevToken(e.target.value)}
                />
                {devError && (
                  <p className="error-text">
                    {devError === 'invalid' ? t.login.devInvalid : t.common.serverError}
                  </p>
                )}
                <button
                  className="btn primary"
                  type="submit"
                  disabled={busy || devToken.trim() === ''}
                >
                  {t.login.devSubmit}
                </button>
              </form>
            )}
          </>
        )}
        <LanguageSwitch />
      </div>
    </div>
  );
}
