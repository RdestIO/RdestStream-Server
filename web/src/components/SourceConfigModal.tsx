import { useEffect, useState } from 'react';
import { ApiError } from '../api/client';
import type { StreamBody } from '../api/types';
import Modal from './Modal';
import CopyField from './CopyField';
import { t } from '../i18n/strings';

/**
 * Ingest URLs + publish credentials for one stream, with copy buttons.
 * Shared by the admin and team-lead stream screens; the caller supplies
 * `loadCredentials` so the dialog stays agnostic of which endpoint (admin vs
 * team-lead) fetches them.
 */
export default function SourceConfigModal({
  streamId,
  streamName,
  loadCredentials,
  onClose,
}: {
  streamId: string;
  streamName: string;
  loadCredentials(streamId: string): Promise<StreamBody>;
  onClose(): void;
}) {
  // Publish credentials are fetched on demand (not carried in the polled list),
  // so they leave the server only when this dialog is actually opened.
  const [creds, setCreds] = useState<StreamBody | null>(null);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    let cancelled = false;
    loadCredentials(streamId)
      .then((c) => {
        if (!cancelled) setCreds(c);
      })
      .catch((err) => {
        if (!cancelled)
          setError(err instanceof ApiError ? err.message : t.common.serverError);
      });
    return () => {
      cancelled = true;
    };
  }, [streamId, loadCredentials]);

  // An instance that offers RTSPS serves plain RTSP only with plain ingest.
  const ffmpeg = creds
    ? `ffmpeg -re -f lavfi -i testsrc2=size=1280x720:rate=30 ` +
      `-c:v libx264 -preset veryfast -tune zerolatency -b:v 2M ` +
      `-f rtsp -rtsp_transport tcp "${creds.rtsps_url || creds.rtsp_url}"`
    : '';

  return (
    <Modal onClose={onClose}>
      <h2>{t.sourceConfig.title}</h2>
      <p className="muted">{t.sourceConfig.forStream(streamName)}</p>
      <p className="muted small">{t.sourceConfig.intro}</p>
      {error && <p className="error-text">{error}</p>}
      {!creds && !error && <p className="muted">{t.common.loading}</p>}
      {creds && (
        <div className="modal-form">
          {creds.rtsps_url && (
            <CopyField
              label={t.sourceConfig.rtspsLabel}
              value={creds.rtsps_url}
            />
          )}
          <CopyField label={t.sourceConfig.rtspLabel} value={creds.rtsp_url} />
          {creds.rtsps_url && (
            <p className="muted small">{t.sourceConfig.rtspPlainHint}</p>
          )}
          {creds.srt_url && (
            <>
              <CopyField label={t.sourceConfig.srtLabel} value={creds.srt_url} />
              <p className="muted small">{t.sourceConfig.srtHint}</p>
            </>
          )}
          {creds.rtmp_url && (
            <CopyField label={t.sourceConfig.rtmpLabel} value={creds.rtmp_url} />
          )}
          <CopyField label={t.sourceConfig.whipLabel} value={creds.whip_url} />
          {/* OBS's WHIP output has no user/password fields, only "Bearer Token".
              MediaMTX accepts `Authorization: Bearer user:pass` (verified against
              prod), so we hand out the ready-to-paste token here. */}
          <CopyField
            label={t.sourceConfig.bearerLabel}
            value={`${creds.publish_username}:${creds.publish_password}`}
          />
          <p className="muted small">{t.sourceConfig.bearerHint}</p>
          <CopyField
            label={t.sourceConfig.userLabel}
            value={creds.publish_username}
          />
          <CopyField
            label={t.sourceConfig.passLabel}
            value={creds.publish_password}
          />
          <CopyField label={t.sourceConfig.ffmpegLabel} value={ffmpeg} />
        </div>
      )}
      <div className="modal-actions">
        <button className="btn primary" onClick={onClose}>
          {t.common.close}
        </button>
      </div>
    </Modal>
  );
}
