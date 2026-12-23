-- +goose Up
-- Mirror of Zitadel's lockout (USER_STATE_LOCKED) for the panel's user list.
-- It decides nothing: a locked account keeps state 'active', so a lockout
-- ends no running session. locked_set_at is the panel's last unlock, which
-- the directory sync leaves alone for store.LockedWriteHold.
ALTER TABLE users ADD COLUMN locked boolean NOT NULL DEFAULT false;
ALTER TABLE users ADD COLUMN locked_set_at timestamptz;

-- +goose Down
ALTER TABLE users DROP COLUMN locked_set_at;
ALTER TABLE users DROP COLUMN locked;
