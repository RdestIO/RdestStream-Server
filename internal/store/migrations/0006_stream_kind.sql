-- +goose Up
-- Stream source kind: 'device' = paired phone (RdestStream app), 'external' =
-- any other publisher (ffmpeg, IP camera, OBS...) pushing with the stream's
-- publish credentials. Existing streams are all device streams.
ALTER TABLE streams
    ADD COLUMN kind text NOT NULL DEFAULT 'device'
    CHECK (kind IN ('device', 'external'));

-- +goose Down
ALTER TABLE streams DROP COLUMN kind;
