-- +goose Up
-- Who created/invited this account through the panel ('' = unknown/pre-feature
-- or synced-only). Preserved across directory syncs, like blocked.
ALTER TABLE users ADD COLUMN invited_by text NOT NULL DEFAULT '';
-- +goose Down
ALTER TABLE users DROP COLUMN invited_by;
