import { useState } from 'react';
import type { FormEvent } from 'react';
import { api, ApiError } from '../api/client';
import type { OrgInvite } from '../api/types';
import CopyField from './CopyField';
import Modal from './Modal';
import { t } from '../i18n/strings';

interface Props {
  onCreated(invite: OrgInvite): void;
  onClose(): void;
}

/** Link builder: the server only knows the token; the SPA knows its origin. */
export function inviteLink(token: string): string {
  return `${window.location.origin}/invite/${token}`;
}

/** Two-step modal: optional note → "Generate link" → copyable link. */
export default function InviteOrgModal({ onCreated, onClose }: Props) {
  const [note, setNote] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [created, setCreated] = useState<OrgInvite | null>(null);
  const s = t.teams.invites;

  async function submit(e: FormEvent) {
    e.preventDefault();
    if (busy) return;
    if (note.trim().length > 120) {
      setError(s.noteTooLong);
      return;
    }
    setBusy(true);
    setError(null);
    try {
      const inv = await api.createInvite(note.trim());
      setCreated(inv);
      onCreated(inv);
    } catch (err) {
      if (err instanceof ApiError && err.code === 'invalid_note') setError(s.noteTooLong);
      else setError(err instanceof ApiError ? err.message : t.common.serverError);
    } finally {
      setBusy(false);
    }
  }

  return (
    <Modal onClose={onClose}>
      <h2>{s.title}</h2>
      {created?.token ? (
        <>
          <CopyField label={s.linkLabel} value={inviteLink(created.token)} />
          <p className="muted small">{s.linkHint}</p>
          <div className="modal-actions">
            <button className="btn primary" onClick={onClose}>
              {s.done}
            </button>
          </div>
        </>
      ) : (
        <form className="modal-form" onSubmit={(e) => void submit(e)}>
          <p className="muted small">{s.hint}</p>
          <label htmlFor="invite-note">{s.noteLabel}</label>
          <input
            id="invite-note"
            autoFocus
            maxLength={120}
            placeholder={s.notePlaceholder}
            value={note}
            onChange={(e) => setNote(e.target.value)}
          />
          {error && <p className="error-text">{error}</p>}
          <div className="modal-actions">
            <button type="button" className="btn" onClick={onClose} disabled={busy}>
              {t.common.cancel}
            </button>
            <button type="submit" className="btn primary" disabled={busy}>
              {s.generate}
            </button>
          </div>
        </form>
      )}
    </Modal>
  );
}
