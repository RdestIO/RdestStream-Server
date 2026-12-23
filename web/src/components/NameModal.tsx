import { useState } from 'react';
import type { FormEvent } from 'react';
import Modal from './Modal';
import { t } from '../i18n/strings';

interface Props {
  title: string;
  label: string;
  placeholder: string;
  submitLabel: string;
  /** Prefills the input, e.g. when renaming. */
  initialValue?: string;
  /** Permits submitting an empty value (e.g. "clear the name"). */
  allowEmpty?: boolean;
  /** Longest value the input accepts. */
  maxLength?: number;
  /** Maps a rejected submit to a user-facing message. */
  errorFor(err: unknown): string;
  /** Resolves on success (parent closes the modal), rejects to show an error. */
  onSubmit(name: string): Promise<void>;
  onClose(): void;
}

/** In-app replacement for window.prompt: a one-field name form. */
export default function NameModal({
  title,
  label,
  placeholder,
  submitLabel,
  initialValue,
  allowEmpty = false,
  maxLength,
  errorFor,
  onSubmit,
  onClose,
}: Props) {
  const [name, setName] = useState(initialValue ?? '');
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  async function submit(e: FormEvent) {
    e.preventDefault();
    const trimmed = name.trim();
    if ((!trimmed && !allowEmpty) || busy) return;
    setBusy(true);
    setError(null);
    try {
      await onSubmit(trimmed);
    } catch (err) {
      setError(errorFor(err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <Modal onClose={onClose}>
      <h2>{title}</h2>
      <form className="modal-form" onSubmit={submit}>
        <label htmlFor="name-modal-input">{label}</label>
        <input
          id="name-modal-input"
          autoFocus
          placeholder={placeholder}
          value={name}
          maxLength={maxLength}
          onChange={(e) => setName(e.target.value)}
        />
        {error && <p className="error-text">{error}</p>}
        <div className="modal-actions">
          <button className="btn" type="button" onClick={onClose} disabled={busy}>
            {t.common.cancel}
          </button>
          <button
            className="btn primary"
            type="submit"
            disabled={busy || (!allowEmpty && name.trim() === '')}
          >
            {submitLabel}
          </button>
        </div>
      </form>
    </Modal>
  );
}
