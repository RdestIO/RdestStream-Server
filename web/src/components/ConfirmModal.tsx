import Modal from './Modal';
import { t } from '../i18n/strings';

interface Props {
  message: string;
  confirmLabel?: string;
  danger?: boolean;
  busy?: boolean;
  onConfirm(): void;
  onCancel(): void;
}

/** In-app replacement for window.confirm (unavailable in this UI). */
export default function ConfirmModal({
  message,
  confirmLabel,
  danger,
  busy,
  onConfirm,
  onCancel,
}: Props) {
  return (
    <Modal onClose={onCancel}>
      <p className="confirm-message">{message}</p>
      <div className="modal-actions">
        <button className="btn" onClick={onCancel} disabled={busy}>
          {t.common.cancel}
        </button>
        <button
          className={`btn ${danger ? 'danger' : 'primary'}`}
          onClick={onConfirm}
          disabled={busy}
        >
          {confirmLabel ?? t.common.confirm}
        </button>
      </div>
    </Modal>
  );
}
