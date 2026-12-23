-- +goose Up
CREATE TABLE teams (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name       text NOT NULL UNIQUE,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE team_members (
    team_id  uuid NOT NULL REFERENCES teams (id) ON DELETE CASCADE,
    user_sub text NOT NULL,
    added_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (team_id, user_sub)
);

CREATE INDEX team_members_user_sub_idx ON team_members (user_sub);

ALTER TABLE streams ADD COLUMN team_id uuid REFERENCES teams (id) ON DELETE SET NULL;

CREATE INDEX streams_team_id_idx ON streams (team_id);

-- +goose Down
ALTER TABLE streams DROP COLUMN team_id;
DROP TABLE team_members;
DROP TABLE teams;
