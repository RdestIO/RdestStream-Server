import { useEffect, useState } from 'react';
import type { FormEvent, InputHTMLAttributes } from 'react';
import { useNavigate, useParams } from 'react-router-dom';
import { ApiError, publicInviteDetail, publicInviteRegister } from '../api/client';
import type { InviteRegisterResponse } from '../api/types';
import { formatDate, lookup, t } from '../i18n/strings';
import LanguageSwitch from '../components/LanguageSwitch';
import { TEAM_COLOR_PALETTE } from '../teamColor';

type Phase = 'loading' | 'invalid' | 'error' | 'form' | 'success';

const EMAIL_RE = /^[^@\s]+@[^@\s]+\.[^@\s]+$/;

/**
 * A field or form error as its t.invitePage key (or Zitadel's password
 * policy message), translated while rendering, so a language switch
 * translates an error already shown.
 */
type InviteError =
  | 'required'
  | 'nameTooLong'
  | 'invalidEmail'
  | 'passwordShort'
  | 'passwordMismatch'
  | 'emailTaken'
  | 'teamNameTaken'
  | 'invalidColor'
  | 'rateLimited'
  | 'emailAttemptsExhausted'
  | 'unavailable'
  | 'serverError'
  | { passwordPolicy: string };

function inviteErrorText(e: InviteError): string {
  if (typeof e === 'object') return t.invitePage.passwordPolicy(e.passwordPolicy);
  if (e === 'serverError') return t.common.serverError;
  return t.invitePage[e];
}

/**
 * Anonymous registration from an organization invite link. Deliberately does
 * not import AuthContext/useAuth: the visitor has no session, and an admin
 * previewing a link must not register under their own token either.
 * Phases: loading → invalid (410/404 invite_* reason) | error (network/5xx/429,
 * the link may still be fine) | form → success. The success copy does not
 * depend on email_enabled: whether the login asks for the verification code
 * is the login's setting, which the server does not know.
 */
export default function InvitePage() {
  const { token = '' } = useParams<{ token: string }>();
  const navigate = useNavigate();
  const s = t.invitePage;

  const [phase, setPhase] = useState<Phase>('loading');
  const [invalidCode, setInvalidCode] = useState('invite_not_found');
  const [expiresAt, setExpiresAt] = useState('');
  const [displayName, setDisplayName] = useState('');
  const [email, setEmail] = useState('');
  const [password, setPassword] = useState('');
  const [password2, setPassword2] = useState('');
  const [teamName, setTeamName] = useState('');
  const [teamColor, setTeamColor] = useState<string>(TEAM_COLOR_PALETTE[0]);
  const [fieldErrors, setFieldErrors] = useState<Record<string, InviteError>>({});
  const [formError, setFormError] = useState<InviteError | null>(null);
  const [busy, setBusy] = useState(false);
  const [result, setResult] = useState<InviteRegisterResponse | null>(null);

  useEffect(() => {
    let cancelled = false;
    publicInviteDetail(token)
      .then((d) => {
        if (cancelled) return;
        setExpiresAt(d.expires_at);
        setPhase('form');
      })
      .catch((err: unknown) => {
        if (cancelled) return;
        // Only a definitive 404/410 invite_* answer means the link is dead; a
        // network failure, 5xx or 429 must not tell a valid link it is invalid.
        if (
          err instanceof ApiError &&
          (err.status === 404 || err.status === 410) &&
          err.code.startsWith('invite_')
        ) {
          setInvalidCode(lookup(t.invitePage.invalid, err.code) ? err.code : 'invite_not_found');
          setPhase('invalid');
          return;
        }
        setPhase('error');
      });
    return () => {
      cancelled = true;
    };
    // The token only: a language change must not fetch the invite again
    // (a used invite answers 410 and would replace the success screen).
  }, [token]);

  function validate(): Record<string, InviteError> {
    const e: Record<string, InviteError> = {};
    const dn = displayName.trim();
    const tn = teamName.trim();
    if (!dn) e.display_name = 'required';
    else if ([...dn].length > 80) e.display_name = 'nameTooLong';
    if (!EMAIL_RE.test(email.trim())) e.email = 'invalidEmail';
    if (password.length < 8) e.password = 'passwordShort';
    else if (password !== password2) e.password2 = 'passwordMismatch';
    if (!tn) e.team_name = 'required';
    else if ([...tn].length > 80) e.team_name = 'nameTooLong';
    return e;
  }

  async function submit(e: FormEvent) {
    e.preventDefault();
    if (busy) return;
    const errs = validate();
    setFieldErrors(errs);
    setFormError(null);
    if (Object.keys(errs).length > 0) return;
    setBusy(true);
    try {
      const res = await publicInviteRegister(token, {
        email: email.trim(),
        display_name: displayName.trim(),
        password,
        team_name: teamName.trim(),
        team_color: teamColor,
      });
      setResult(res);
      setPhase('success');
    } catch (err) {
      if (!(err instanceof ApiError)) {
        setFormError('serverError');
        return;
      }
      // Only invite_* codes mean the link died (e.g. a 404 user_not_found
      // from Zitadel does not — the invite is still pending).
      if (err.code.startsWith('invite_')) {
        setInvalidCode(lookup(s.invalid, err.code) ? err.code : 'invite_not_found');
        setPhase('invalid');
        return;
      }
      switch (err.code) {
        case 'email_taken':
          setFieldErrors({ email: 'emailTaken' });
          break;
        case 'invalid_email':
          setFieldErrors({ email: 'invalidEmail' });
          break;
        case 'team_name_taken':
          setFieldErrors({ team_name: 'teamNameTaken' });
          break;
        case 'invalid_team_name':
          setFieldErrors({ team_name: 'nameTooLong' });
          break;
        case 'invalid_team_color':
          setFieldErrors({ team_color: 'invalidColor' });
          break;
        case 'invalid_display_name':
          setFieldErrors({ display_name: 'nameTooLong' });
          break;
        case 'password_policy':
          setFieldErrors({ password: { passwordPolicy: err.message } });
          break;
        case 'invalid_password':
          setFieldErrors({ password: 'passwordShort' });
          break;
        case 'rate_limited':
          setFormError('rateLimited');
          break;
        case 'email_attempts_exhausted':
          setFormError('emailAttemptsExhausted');
          break;
        case 'zitadel_write_unavailable':
        case 'zitadel_unavailable':
          setFormError('unavailable');
          break;
        default:
          // Never surface the raw (English) server message.
          setFormError(err.status >= 500 ? 'unavailable' : 'serverError');
      }
    } finally {
      setBusy(false);
    }
  }

  const field = (
    id: string,
    label: string,
    value: string,
    onChange: (v: string) => void,
    type = 'text',
    extra: InputHTMLAttributes<HTMLInputElement> = {},
  ) => (
    <>
      <label htmlFor={`inv-${id}`}>{label}</label>
      <input
        id={`inv-${id}`}
        type={type}
        value={value}
        onChange={(e) => onChange(e.target.value)}
        aria-invalid={fieldErrors[id] ? true : undefined}
        {...extra}
      />
      {fieldErrors[id] && <p className="error-text">{inviteErrorText(fieldErrors[id])}</p>}
    </>
  );

  return (
    <div className="center-screen">
      <div className="card login-card invite-card">
        <h1 className="login-title brand">{t.appName}</h1>
        <p className="muted">{s.subtitle}</p>

        {phase === 'loading' && <p className="muted">{t.common.loading}</p>}

        {phase === 'invalid' && <p className="error-text">{lookup(s.invalid, invalidCode)}</p>}

        {phase === 'error' && <p className="error-text">{t.publicView.loadError}</p>}

        {phase === 'form' && (
          <form className="modal-form invite-form" onSubmit={(e) => void submit(e)}>
            <h2>{s.title}</h2>
            <p className="muted small">{s.expiresHint(formatDate(expiresAt))}</p>
            {field('display_name', s.displayNameLabel, displayName, setDisplayName, 'text', {
              autoFocus: true,
              autoComplete: 'name',
              maxLength: 80,
            })}
            {field('email', s.emailLabel, email, setEmail, 'email', { autoComplete: 'email' })}
            {field('password', s.passwordLabel, password, setPassword, 'password', {
              autoComplete: 'new-password',
            })}
            {field('password2', s.password2Label, password2, setPassword2, 'password', {
              autoComplete: 'new-password',
            })}
            {field('team_name', s.teamNameLabel, teamName, setTeamName, 'text', { maxLength: 80 })}
            <span className="muted small">{s.teamColorLabel}</span>
            <div className="color-palette">
              {TEAM_COLOR_PALETTE.map((color) => (
                <button
                  key={color}
                  type="button"
                  className={`color-swatch${teamColor === color ? ' selected' : ''}`}
                  style={{ background: color }}
                  title={color}
                  aria-label={color}
                  aria-pressed={teamColor === color}
                  onClick={() => setTeamColor(color)}
                />
              ))}
            </div>
            {fieldErrors.team_color && (
              <p className="error-text">{inviteErrorText(fieldErrors.team_color)}</p>
            )}
            {formError && <p className="error-text">{inviteErrorText(formError)}</p>}
            <button className="btn primary wide" type="submit" disabled={busy}>
              {s.submit}
            </button>
          </form>
        )}

        {phase === 'success' && result && (
          <>
            <h2>{s.successTitle}</h2>
            <p>{s.successBody(result.email)}</p>
            <button className="btn primary wide" onClick={() => navigate('/')}>
              {s.goToLogin}
            </button>
          </>
        )}
        <LanguageSwitch />
      </div>
    </div>
  );
}
