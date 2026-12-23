-- +goose Up
-- Remote stop-stream command marker. An admin action sets this to now(); the
-- paired phone polls GET /devices/me/state while streaming and stops its session
-- when the value changes vs the baseline captured at session start. NULL = no
-- pending command. One column = at most one pending command, which is all the
-- "forgotten phone" scenario needs.
ALTER TABLE devices ADD COLUMN stop_requested_at timestamptz;

-- +goose Down
ALTER TABLE devices DROP COLUMN stop_requested_at;
