-- +goose Up
-- first_missed_at: start of the directory sync pass that counted the
-- account's first missed listing (users.missed_passes = 1); a second miss
-- counts only from one sync interval after it.
ALTER TABLE users ADD COLUMN first_missed_at timestamptz;

-- A first miss counted before this column existed has no time: count again.
UPDATE users SET missed_passes = 0 WHERE missed_passes > 0 AND state <> 'deleted';

-- +goose Down
ALTER TABLE users DROP COLUMN first_missed_at;
