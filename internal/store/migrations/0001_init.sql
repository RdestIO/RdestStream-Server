-- +goose Up
CREATE TABLE streams (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name         text NOT NULL,
    path         text NOT NULL UNIQUE,
    publish_user text NOT NULL,
    publish_pass text NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE pairing_pins (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    pin        text NOT NULL,
    stream_id  uuid NOT NULL REFERENCES streams (id) ON DELETE CASCADE,
    expires_at timestamptz NOT NULL,
    used_at    timestamptz,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX pairing_pins_active_pin_idx ON pairing_pins (pin) WHERE used_at IS NULL;
CREATE INDEX pairing_pins_stream_id_idx ON pairing_pins (stream_id);

CREATE TABLE devices (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    token_hash   text NOT NULL UNIQUE,
    stream_id    uuid NOT NULL REFERENCES streams (id) ON DELETE CASCADE,
    name         text NOT NULL DEFAULT '',
    created_at   timestamptz NOT NULL DEFAULT now(),
    last_seen_at timestamptz
);

CREATE INDEX devices_stream_id_idx ON devices (stream_id);

-- +goose Down
DROP TABLE devices;
DROP TABLE pairing_pins;
DROP TABLE streams;
