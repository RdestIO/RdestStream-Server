import type { StreamKind } from '../api/types';
import { t } from '../i18n/strings';

/** Phone (device) or camera (external) glyph shown next to a stream name.
 *  Shared by the admin stream cards, the lead's "My team" stream rows, the
 *  watch page and the view grid. */
export function StreamKindIcon({ kind }: { kind: StreamKind }) {
  if (kind === 'external') {
    return (
      <svg
        className="kind-icon"
        viewBox="0 0 24 24"
        width="18"
        height="18"
        fill="currentColor"
        role="img"
        aria-label={t.streams.kindExternalIconTitle}
      >
        <title>{t.streams.kindExternalIconTitle}</title>
        <path d="M17 10.5V7c0-.55-.45-1-1-1H4c-.55 0-1 .45-1 1v10c0 .55.45 1 1 1h12c.55 0 1-.45 1-1v-3.5l4 4v-11l-4 4z" />
      </svg>
    );
  }
  return (
    <svg
      className="kind-icon"
      viewBox="0 0 24 24"
      width="18"
      height="18"
      fill="currentColor"
      role="img"
      aria-label={t.streams.kindDeviceIconTitle}
    >
      <title>{t.streams.kindDeviceIconTitle}</title>
      <path d="M17 1.01 7 1c-1.1 0-2 .9-2 2v18c0 1.1.9 2 2 2h10c1.1 0 2-.9 2-2V3c0-1.1-.9-1.99-2-1.99zM17 19H7V5h10v14z" />
    </svg>
  );
}
