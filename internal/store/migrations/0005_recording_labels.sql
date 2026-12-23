-- +goose Up
CREATE TABLE recording_labels (
    stream_id uuid NOT NULL REFERENCES streams (id) ON DELETE CASCADE,
    start_ts  timestamptz NOT NULL,
    name      text NOT NULL,
    PRIMARY KEY (stream_id, start_ts)
);

-- +goose Down
DROP TABLE recording_labels;
