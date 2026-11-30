-- +goose Up
CREATE TABLE media_player_clients (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    platform TEXT NOT NULL
);

-- +goose Down
DROP TABLE media_player_clients;
