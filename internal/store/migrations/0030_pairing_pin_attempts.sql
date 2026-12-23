-- +goose Up
ALTER TABLE pairing_pins ADD COLUMN attempts integer NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE pairing_pins DROP COLUMN attempts;
