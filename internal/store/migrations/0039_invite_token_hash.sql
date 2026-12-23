-- +goose Up
-- Organization invites are looked up by the SHA-256 (hex) of their token.
-- The token column keeps the token only so that the link of a pending
-- invite can be copied again; the server rewrites it to its encrypted form
-- at start (store.ConvertCredentials), so a database dump or backup holds no
-- usable invite link.
ALTER TABLE org_invites ADD COLUMN token_hash text;
UPDATE org_invites SET token_hash = encode(sha256(convert_to(token, 'UTF8')), 'hex');
ALTER TABLE org_invites ALTER COLUMN token_hash SET NOT NULL;
CREATE UNIQUE INDEX org_invites_token_hash_idx ON org_invites (token_hash);

-- +goose Down
DROP INDEX org_invites_token_hash_idx;
ALTER TABLE org_invites DROP COLUMN token_hash;
