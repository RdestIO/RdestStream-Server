-- +goose Up
-- Admin-issued, single-use organization invites: the link holder registers
-- an account and a brand-new team they lead. Status is derived, not stored
-- (used_at / revoked_at / expires_at). The token is kept in clear like
-- pairing PINs and public-view slugs so an admin can re-copy a pending link.
CREATE TABLE org_invites (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    token       text NOT NULL UNIQUE,
    note        text NOT NULL DEFAULT '',
    created_by  text NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz NOT NULL,
    used_at     timestamptz,
    used_by_sub text NOT NULL DEFAULT '',
    team_id     uuid REFERENCES teams (id) ON DELETE SET NULL,
    revoked_at  timestamptz
);

CREATE INDEX org_invites_created_at_idx ON org_invites (created_at DESC);

-- +goose Down
DROP TABLE org_invites;
