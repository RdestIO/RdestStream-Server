-- +goose Up
-- "Streamuj dalej" (restream): one read key per stream for playback outside
-- the panel (iframe embed, VLC, WHEP). '' = disabled. Stored in clear like
-- publish_pass so the panel can show it again; never part of the stream
-- list queries.
ALTER TABLE streams ADD COLUMN restream_key text NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE streams DROP COLUMN restream_key;
