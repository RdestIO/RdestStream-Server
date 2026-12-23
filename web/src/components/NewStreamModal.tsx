import { useState } from 'react';
import { ApiError } from '../api/client';
import type { StreamBody, StreamKind } from '../api/types';
import Modal from './Modal';
import { StreamKindIcon } from './StreamKindIcon';
import { t } from '../i18n/strings';

/**
 * Name + kind picker for a new stream. Shared by the admin and team-lead
 * screens; the caller supplies `onCreate` so the dialog stays agnostic of
 * which endpoint (admin vs a specific team-lead's team) performs the create.
 * `onCreated` runs after a successful create, while the modal is still open
 * (the caller decides what to do next — e.g. show a PIN or source-config
 * dialog — and is responsible for closing this one).
 */
export default function NewStreamModal({
  onCreate,
  onCreated,
  onClose,
}: {
  onCreate(name: string, kind: StreamKind): Promise<StreamBody>;
  onCreated(stream: StreamBody): Promise<void>;
  onClose(): void;
}) {
  const [name, setName] = useState('');
  const [kind, setKind] = useState<StreamKind>('device');
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  async function create() {
    const trimmed = name.trim();
    if (!trimmed || busy) return;
    setBusy(true);
    setError(null);
    try {
      const stream = await onCreate(trimmed, kind);
      await onCreated(stream);
    } catch (err) {
      setError(
        err instanceof ApiError
          ? err.code === 'stream_limit_reached'
            ? t.streams.streamLimitReached
            : err.message
          : t.common.serverError,
      );
      setBusy(false);
    }
  }

  return (
    <Modal onClose={onClose}>
      <h2>{t.streams.newStreamTitle}</h2>
      <div className="modal-form">
        <label htmlFor="new-stream-name">{t.streams.newStreamLabel}</label>
        <input
          id="new-stream-name"
          autoFocus
          value={name}
          maxLength={100}
          placeholder={t.streams.newStreamPlaceholder}
          onChange={(e) => setName(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === 'Enter') void create();
          }}
        />
        <span className="muted small">{t.streams.kindLabel}</span>
        <label className="kind-option">
          <input
            type="radio"
            name="stream-kind"
            checked={kind === 'device'}
            onChange={() => setKind('device')}
          />
          <span>
            <StreamKindIcon kind="device" /> {t.streams.kindDevice}
            <span className="muted small kind-hint">
              {t.streams.kindDeviceHint}
            </span>
          </span>
        </label>
        <label className="kind-option">
          <input
            type="radio"
            name="stream-kind"
            checked={kind === 'external'}
            onChange={() => setKind('external')}
          />
          <span>
            <StreamKindIcon kind="external" /> {t.streams.kindExternal}
            <span className="muted small kind-hint">
              {t.streams.kindExternalHint}
            </span>
          </span>
        </label>
        {error && <p className="error-text">{error}</p>}
        <div className="modal-actions">
          <button className="btn" onClick={onClose} disabled={busy}>
            {t.common.cancel}
          </button>
          <button
            className="btn primary"
            onClick={() => void create()}
            disabled={busy || !name.trim()}
          >
            {t.streams.create}
          </button>
        </div>
      </div>
    </Modal>
  );
}
