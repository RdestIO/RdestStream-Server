-- +goose Up
-- A view can be shared with whole teams; recipients get read-only access.
CREATE TABLE view_teams (
    view_id   uuid NOT NULL REFERENCES views (id) ON DELETE CASCADE,
    team_id   uuid NOT NULL REFERENCES teams (id) ON DELETE CASCADE,
    shared_at timestamptz NOT NULL DEFAULT now(),
    shared_by text NOT NULL DEFAULT '',
    PRIMARY KEY (view_id, team_id)
);
CREATE INDEX view_teams_team_idx ON view_teams (team_id);
-- +goose Down
DROP TABLE view_teams;
