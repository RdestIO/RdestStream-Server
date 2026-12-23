-- +goose Up
-- is_admin_known: is_admin was written by a directory sync with a successful
-- grants listing or by a panel grant/revoke. Only then does a false is_admin
-- take the admin role away from a token that still carries it.
ALTER TABLE users ADD COLUMN is_admin_known boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE users DROP COLUMN is_admin_known;
