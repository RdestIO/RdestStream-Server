import { useEffect, useState } from 'react';
import { api, ApiError } from '../api/client';
import type { RestreamInfo, RestreamScope } from '../api/types';
import ConfirmModal from './ConfirmModal';
import CopyField from './CopyField';
import Modal from './Modal';
import { t } from '../i18n/strings';

type PendingAction = 'rotate' | 'disable';

function errorText(err: unknown): string {
  return err instanceof ApiError ? err.message : t.common.serverError;
}

/** Turns the primitive scope key back into a RestreamScope. */
function scopeFromKey(scopeKey: string): RestreamScope {
  return scopeKey === 'admin' ? 'admin' : { teamId: scopeKey };
}

/**
 * Restream dialog: enables / disables the stream's restream read
 * key and lists ready-to-copy outputs (iframe code, embed link, RTSP/RTSPS,
 * WHEP + login/password, SRT, RTMP). Shared by the admin streams page
 * (scope 'admin') and the team-lead page (scope { teamId }). The embed link
 * and iframe code are built here from window.location.origin — the server
 * never returns them. Rotating and disabling go through a ConfirmModal
 * because both break every link handed out so far.
 */
export default function RestreamModal({
  scope,
  streamId,
  streamName,
  onClose,
}: {
  scope: RestreamScope;
  streamId: string;
  streamName: string;
  onClose(): void;
}) {
  // Primitive dependency: the lead page passes a fresh { teamId } object on
  // every render, which must not re-trigger the fetch.
  const scopeKey = scope === 'admin' ? 'admin' : scope.teamId;
  const [info, setInfo] = useState<RestreamInfo | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [pending, setPending] = useState<PendingAction | null>(null);

  useEffect(() => {
    let cancelled = false;
    api
      .getRestream(scopeFromKey(scopeKey), streamId)
      .then((res) => {
        if (!cancelled) setInfo(res);
      })
      .catch((err) => {
        if (!cancelled) setError(errorText(err));
      });
    return () => {
      cancelled = true;
    };
  }, [scopeKey, streamId]);

  async function run(action: () => Promise<RestreamInfo>) {
    setBusy(true);
    try {
      setInfo(await action());
      setError(null);
    } catch (err) {
      if (err instanceof ApiError && err.code === 'restream_disabled') {
        // Disabled elsewhere in the meantime (e.g. by an admin): show the
        // real state instead of an error.
        try {
          setInfo(await api.getRestream(scopeFromKey(scopeKey), streamId));
          setError(null);
        } catch (reloadErr) {
          setError(errorText(reloadErr));
        }
      } else {
        setError(errorText(err));
      }
    } finally {
      setBusy(false);
      setPending(null);
    }
  }

  const embedUrl = info?.enabled
    ? `${window.location.origin}/embed/${encodeURIComponent(info.path)}?key=${encodeURIComponent(info.key)}`
    : '';
  const iframeCode = embedUrl
    ? `<iframe src="${embedUrl}" width="640" height="360" style="border:0" allow="autoplay; fullscreen; picture-in-picture" allowfullscreen></iframe>`
    : '';

  return (
    <>
      <Modal onClose={onClose} wide>
        <h2>{t.restream.title}</h2>
        <p className="muted">{t.restream.forStream(streamName)}</p>
        {error && <p className="error-text">{error}</p>}
        {!info && !error && <p className="muted">{t.common.loading}</p>}
        {info && !info.enabled && (
          <p className="muted small">{t.restream.disabledIntro}</p>
        )}
        {info && info.enabled && (
          <div className="modal-form">
            <CopyField label={t.restream.iframeLabel} value={iframeCode} />
            <CopyField label={t.restream.linkLabel} value={embedUrl} />
            {info.rtsps_url && (
              <CopyField label={t.restream.rtspsLabel} value={info.rtsps_url} />
            )}
            <CopyField label={t.restream.rtspLabel} value={info.rtsp_url} />
            <CopyField label={t.restream.whepLabel} value={info.whep_url} />
            <CopyField label={t.restream.userLabel} value={info.username} />
            <CopyField label={t.restream.passLabel} value={info.key} />
            {info.srt_url && (
              <CopyField label={t.restream.srtLabel} value={info.srt_url} />
            )}
            {info.rtmp_url && (
              <CopyField label={t.restream.rtmpLabel} value={info.rtmp_url} />
            )}
          </div>
        )}
        <div className="modal-actions">
          {info && !info.enabled && (
            <button
              className="btn primary"
              disabled={busy}
              onClick={() =>
                void run(() =>
                  api.setRestream(scopeFromKey(scopeKey), streamId, true),
                )
              }
            >
              {t.restream.enable}
            </button>
          )}
          {info?.enabled && (
            <>
              <button
                className="btn"
                disabled={busy}
                onClick={() => setPending('rotate')}
              >
                {t.restream.rotate}
              </button>
              <button
                className="btn danger"
                disabled={busy}
                onClick={() => setPending('disable')}
              >
                {t.restream.disable}
              </button>
            </>
          )}
          <button className="btn" onClick={onClose}>
            {t.common.close}
          </button>
        </div>
      </Modal>
      {pending && (
        <ConfirmModal
          message={
            pending === 'rotate'
              ? t.restream.confirmRotate
              : t.restream.confirmDisable
          }
          confirmLabel={
            pending === 'rotate' ? t.restream.rotate : t.restream.disable
          }
          danger
          busy={busy}
          onConfirm={() =>
            void run(() =>
              pending === 'rotate'
                ? api.rotateRestream(scopeFromKey(scopeKey), streamId)
                : api.setRestream(scopeFromKey(scopeKey), streamId, false),
            )
          }
          onCancel={() => setPending(null)}
        />
      )}
    </>
  );
}
