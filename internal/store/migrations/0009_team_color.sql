-- +goose Up
-- Admin-picked team color (hex, e.g. '#3b82f6'). Shown as the background of
-- team chips/badges across the panel. Empty string = default (no color).
ALTER TABLE teams ADD COLUMN color text NOT NULL DEFAULT ''
    CHECK (color = '' OR color ~* '^#[0-9a-f]{6}$');

-- +goose Down
ALTER TABLE teams DROP COLUMN color;
