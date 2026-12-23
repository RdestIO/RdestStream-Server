-- +goose Up
-- Real changes of streams.record_enabled; a logged switch-off separates
-- recording pieces into different recordings. Pruned after the file retention.
CREATE TABLE stream_record_changes (
    stream_id  uuid        NOT NULL REFERENCES streams (id) ON DELETE CASCADE,
    changed_at timestamptz NOT NULL,
    enabled    boolean     NOT NULL
);
CREATE INDEX stream_record_changes_stream_idx ON stream_record_changes (stream_id, changed_at);

-- +goose Down
DROP TABLE stream_record_changes;
