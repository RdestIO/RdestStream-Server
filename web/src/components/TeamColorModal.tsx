import { useState } from 'react';
import Modal from './Modal';
import { t } from '../i18n/strings';
import { TEAM_COLOR_PALETTE } from '../teamColor';

interface Props {
  teamName: string;
  /** Current color ('#rrggbb') or '' when none. */
  initialColor: string;
  busy?: boolean;
  onSubmit(color: string): void;
  onClose(): void;
}

/** Palette picker for the team display color; '' = no color (default look). */
export default function TeamColorModal({
  teamName,
  initialColor,
  busy,
  onSubmit,
  onClose,
}: Props) {
  const [selected, setSelected] = useState(initialColor);

  return (
    <Modal onClose={onClose}>
      <h2>{t.teams.colorTitle(teamName)}</h2>
      <p className="muted small">{t.teams.colorHint}</p>
      <div className="color-palette">
        <button
          type="button"
          className={`color-swatch none${selected === '' ? ' selected' : ''}`}
          title={t.teams.colorNone}
          aria-label={t.teams.colorNone}
          aria-pressed={selected === ''}
          onClick={() => setSelected('')}
        />
        {TEAM_COLOR_PALETTE.map((color) => (
          <button
            key={color}
            type="button"
            className={`color-swatch${selected === color ? ' selected' : ''}`}
            style={{ background: color }}
            title={color}
            aria-label={color}
            aria-pressed={selected === color}
            onClick={() => setSelected(color)}
          />
        ))}
      </div>
      <div className="modal-actions">
        <button className="btn" onClick={onClose} disabled={busy}>
          {t.common.cancel}
        </button>
        <button
          className="btn primary"
          onClick={() => onSubmit(selected)}
          disabled={busy || selected === initialColor}
        >
          {t.streams.save}
        </button>
      </div>
    </Modal>
  );
}
