-- +goose Up
CREATE TABLE views (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    owner_sub  text NOT NULL,
    name       text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX views_owner_sub_idx ON views (owner_sub);

CREATE TABLE view_streams (
    view_id   uuid NOT NULL REFERENCES views (id) ON DELETE CASCADE,
    stream_id uuid NOT NULL REFERENCES streams (id) ON DELETE CASCADE,
    position  int NOT NULL,
    PRIMARY KEY (view_id, stream_id)
);

-- +goose Down
DROP TABLE view_streams;
DROP TABLE views;
