-- +goose Up
-- Free-form short description an admin can set per stream (shown on the stream
-- cards and view tiles). Empty string = no comment.
ALTER TABLE streams
    ADD COLUMN comment text NOT NULL DEFAULT ''
    CHECK (char_length(comment) <= 200);

-- +goose Down
ALTER TABLE streams DROP COLUMN comment;
