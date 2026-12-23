-- +goose Up
-- revoked_subjects: subjects whose users row was purged. Their access tokens
-- stay valid until they expire, so the denylist keeps refusing them for
-- store.RevokedSubjectHold after the purge; older rows are pruned.
CREATE TABLE revoked_subjects (
    sub        text PRIMARY KEY,
    revoked_at timestamptz NOT NULL DEFAULT now()
);

-- missed_passes: consecutive complete directory listings without the
-- account; the sync marks it deleted only at two.
-- state_set_at / admin_set_at: the last write of state / is_admin by the
-- panel; the directory sync leaves that field alone for a while after it.
ALTER TABLE users
    ADD COLUMN missed_passes integer NOT NULL DEFAULT 0,
    ADD COLUMN state_set_at timestamptz,
    ADD COLUMN admin_set_at timestamptz;

-- +goose Down
ALTER TABLE users DROP COLUMN admin_set_at, DROP COLUMN state_set_at, DROP COLUMN missed_passes;
DROP TABLE revoked_subjects;
