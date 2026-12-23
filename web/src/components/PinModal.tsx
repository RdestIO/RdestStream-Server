import { useEffect, useState } from 'react';
import QRCode from 'qrcode';
import Modal from './Modal';
import CopyField from './CopyField';
import { t } from '../i18n/strings';

export interface PinModalData {
  streamName: string;
  pin: string;
  expiresAt: string;
}

/** The server address the app pairs with: this panel's origin. */
function serverAddress(): string {
  return window.location.origin;
}

/**
 * Pairing payload encoded in the QR code. The Android app parses this URI
 * (its QR pairing screen) and pairs automatically: the server is this
 * panel's origin, the PIN the freshly generated one.
 */
function pairingQrPayload(pin: string): string {
  return `rdeststream://pair?server=${encodeURIComponent(serverAddress())}&pin=${pin}`;
}

/** Pairing PIN + QR code with a live countdown, used by both the admin and
 *  the team-lead stream management screens. */
export default function PinModal({ data, onClose }: { data: PinModalData; onClose(): void }) {
  const [now, setNow] = useState(() => Date.now());
  const [qrUrl, setQrUrl] = useState<string | null>(null);

  useEffect(() => {
    const timer = window.setInterval(() => setNow(Date.now()), 500);
    return () => window.clearInterval(timer);
  }, []);

  useEffect(() => {
    let cancelled = false;
    QRCode.toDataURL(pairingQrPayload(data.pin), {
      errorCorrectionLevel: 'M',
      margin: 2,
      width: 240,
      color: { dark: '#04070d', light: '#f5f7fa' },
    })
      .then((url) => {
        if (!cancelled) setQrUrl(url);
      })
      .catch(() => {
        if (!cancelled) setQrUrl(null);
      });
    return () => {
      cancelled = true;
    };
  }, [data.pin]);

  const remainingMs = new Date(data.expiresAt).getTime() - now;
  const expired = remainingMs <= 0;
  const totalSec = Math.max(0, Math.floor(remainingMs / 1000));
  const mm = String(Math.floor(totalSec / 60)).padStart(2, '0');
  const ss = String(totalSec % 60).padStart(2, '0');

  return (
    <Modal onClose={onClose}>
      <h2>{t.pin.title}</h2>
      <p className="muted">{t.pin.forStream(data.streamName)}</p>
      {qrUrl && !expired && (
        <img className="pairing-qr" src={qrUrl} alt={t.pin.title} />
      )}
      <div className={`pin-digits${expired ? ' expired' : ''}`}>{data.pin}</div>
      <p className={expired ? 'error-text' : 'muted'}>
        {expired ? t.pin.expired : t.pin.expiresIn(`${mm}:${ss}`)}
      </p>
      <p className="muted small">{t.pin.hint}</p>
      <CopyField label={t.pin.serverLabel} value={serverAddress()} />
      {!expired && <CopyField label={t.pin.payloadLabel} value={pairingQrPayload(data.pin)} />}
      <p className="muted small">
        <a href="/docs/integration" target="_blank" rel="noopener noreferrer">
          {t.pin.integrationDocs}
        </a>
      </p>
      <button className="btn primary" onClick={onClose}>
        {t.common.close}
      </button>
    </Modal>
  );
}
