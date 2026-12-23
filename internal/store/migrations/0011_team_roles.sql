-- +goose Up
ALTER TABLE team_members ADD COLUMN role text NOT NULL DEFAULT 'member';
ALTER TABLE team_members ADD COLUMN added_by text NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE team_members DROP COLUMN added_by;
ALTER TABLE team_members DROP COLUMN role;
