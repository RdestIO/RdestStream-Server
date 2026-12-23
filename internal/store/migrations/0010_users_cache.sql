-- +goose Up
-- Local cache-mirror of the Zitadel user directory. Zitadel stays the source
-- of truth for identity; rows here survive PAT loss and user deletion (state
-- 'deleted') so member lists keep showing last-known names.
CREATE TABLE users (
    sub          text PRIMARY KEY,
    email        text NOT NULL DEFAULT '',
    display_name text NOT NULL DEFAULT '',
    username     text NOT NULL DEFAULT '',
    state        text NOT NULL DEFAULT 'active',
    is_admin     boolean NOT NULL DEFAULT false,
    blocked      boolean NOT NULL DEFAULT false,
    synced_at    timestamptz,
    created_at   timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX users_state_idx ON users (state);
CREATE INDEX users_email_lower_idx ON users (lower(email));
CREATE INDEX users_display_name_lower_idx ON users (lower(display_name));

-- +goose Down
DROP TABLE users;
