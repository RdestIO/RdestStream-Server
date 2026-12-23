-- +goose Up
ALTER TABLE streams ADD COLUMN record_enabled boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE streams DROP COLUMN record_enabled;
