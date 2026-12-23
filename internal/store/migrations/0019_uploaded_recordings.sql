-- +goose Up
-- Recordings uploaded from the Android app. Owned by the stream (not the
-- device row), so a re-paired phone can resume an unfinished upload. client_id
-- is the phone's idempotency key. duration_ms holds the phone's value until
-- the upload completes, then the duration read from the file's moov box.
CREATE TABLE uploaded_recordings (
    id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    stream_id      uuid NOT NULL REFERENCES streams (id) ON DELETE CASCADE,
    device_id      uuid NULL REFERENCES devices (id) ON DELETE SET NULL,
    device_name    text NOT NULL DEFAULT '',
    client_id      text NOT NULL,
    filename       text NOT NULL,
    name           text NULL,
    size_bytes     bigint NOT NULL CHECK (size_bytes > 0),
    received_bytes bigint NOT NULL DEFAULT 0 CHECK (received_bytes >= 0 AND received_bytes <= size_bytes),
    sha256         text NULL,
    start_ts       timestamptz NOT NULL,
    duration_ms    bigint NOT NULL DEFAULT 0 CHECK (duration_ms >= 0),
    status         text NOT NULL DEFAULT 'uploading' CHECK (status IN ('uploading', 'complete')),
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now(),
    completed_at   timestamptz NULL,
    UNIQUE (stream_id, client_id)
);
CREATE INDEX uploaded_recordings_status_idx ON uploaded_recordings (status, updated_at);

-- +goose Down
DROP TABLE uploaded_recordings;
