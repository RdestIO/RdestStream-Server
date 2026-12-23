-- +goose Up
-- User-chosen names are at most 100 characters (the API refuses longer ones
-- since this release). Longer names written before are shortened first.

UPDATE streams SET name = left(name, 100) WHERE char_length(name) > 100;
UPDATE views SET name = left(name, 100) WHERE char_length(name) > 100;
UPDATE recording_labels SET name = left(name, 100) WHERE char_length(name) > 100;
UPDATE uploaded_recordings SET name = left(name, 100) WHERE char_length(name) > 100;

-- Team names are unique: a long name is cut to its first 100 characters
-- only when no other team's name starts the same way; otherwise it keeps
-- its first 63 characters plus a space and the team id.
UPDATE teams t SET name = left(t.name, 100)
 WHERE char_length(t.name) > 100
   AND NOT EXISTS (SELECT 1 FROM teams o WHERE o.id <> t.id AND left(o.name, 100) = left(t.name, 100));
UPDATE teams SET name = left(name, 63) || ' ' || id::text WHERE char_length(name) > 100;

ALTER TABLE streams ADD CONSTRAINT streams_name_length CHECK (char_length(name) <= 100);
ALTER TABLE views ADD CONSTRAINT views_name_length CHECK (char_length(name) <= 100);
ALTER TABLE teams ADD CONSTRAINT teams_name_length CHECK (char_length(name) <= 100);
ALTER TABLE recording_labels ADD CONSTRAINT recording_labels_name_length CHECK (char_length(name) <= 100);
ALTER TABLE uploaded_recordings ADD CONSTRAINT uploaded_recordings_name_length CHECK (char_length(name) <= 100);

-- +goose Down
ALTER TABLE uploaded_recordings DROP CONSTRAINT uploaded_recordings_name_length;
ALTER TABLE recording_labels DROP CONSTRAINT recording_labels_name_length;
ALTER TABLE teams DROP CONSTRAINT teams_name_length;
ALTER TABLE views DROP CONSTRAINT views_name_length;
ALTER TABLE streams DROP CONSTRAINT streams_name_length;
