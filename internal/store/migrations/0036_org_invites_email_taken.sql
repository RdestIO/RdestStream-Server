-- +goose Up
-- Registration attempts of an invite that are in flight or were answered
-- email_taken; the API refuses registration once it reaches its cap.
ALTER TABLE org_invites ADD COLUMN email_taken_count integer NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE org_invites DROP COLUMN email_taken_count;
