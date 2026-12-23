import { useEffect, useRef, useState } from 'react';
import { Link, useNavigate } from 'react-router-dom';
import { useAuth } from '../auth/AuthContext';
import { t } from '../i18n/strings';

export default function CallbackPage() {
  const { ready, completeOidcCallback } = useAuth();
  const navigate = useNavigate();
  const [failed, setFailed] = useState(false);
  const startedRef = useRef(false);

  useEffect(() => {
    if (!ready || startedRef.current) return;
    startedRef.current = true; // the code exchange is one-time
    completeOidcCallback()
      .then((returnTo) => navigate(returnTo, { replace: true }))
      .catch(() => setFailed(true));
  }, [ready, completeOidcCallback, navigate]);

  return (
    <div className="center-screen">
      <div className="card login-card">
        <h1 className="login-title">{t.appName}</h1>
        {failed ? (
          <>
            <p className="error-text">{t.callback.error}</p>
            <Link className="btn primary" to="/">
              {t.callback.back}
            </Link>
          </>
        ) : (
          <p className="muted">{t.callback.working}</p>
        )}
      </div>
    </div>
  );
}
