import { useState } from 'react';
import { t } from '../i18n/strings';

/** Labeled read-only value with a copy-to-clipboard button, used by the
 *  source-config dialog (admin and team-lead). */
export default function CopyField({ label, value }: { label: string; value: string }) {
  const [copied, setCopied] = useState(false);
  return (
    <div className="copy-field">
      <span className="muted small">{label}</span>
      <div className="copy-row">
        <code className="copy-value">{value}</code>
        <button
          className="btn small"
          onClick={() => {
            void navigator.clipboard.writeText(value).then(() => {
              setCopied(true);
              window.setTimeout(() => setCopied(false), 1500);
            });
          }}
        >
          {copied ? t.sourceConfig.copied : t.sourceConfig.copy}
        </button>
      </div>
    </div>
  );
}
