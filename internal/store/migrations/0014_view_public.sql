-- +goose Up
-- One optional public link per view: unguessable slug + bcrypt password.
-- No separate index on slug: the UNIQUE constraint already creates one
-- (Postgres backs every UNIQUE column with a btree index), so a dedicated
-- CREATE INDEX would just be a redundant duplicate.
CREATE TABLE view_public_links (
    view_id       uuid PRIMARY KEY REFERENCES views (id) ON DELETE CASCADE,
    slug          text NOT NULL UNIQUE,
    password_hash text NOT NULL,
    created_by    text NOT NULL DEFAULT '',
    created_at    timestamptz NOT NULL DEFAULT now()
);
-- +goose Down
DROP TABLE view_public_links;
