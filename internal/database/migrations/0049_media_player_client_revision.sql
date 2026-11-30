-- +goose Up
ALTER TABLE media_player_clients ADD COLUMN revision INTEGER NOT NULL DEFAULT 0;
ALTER TABLE media_player_clients ADD COLUMN enabled INTEGER NOT NULL DEFAULT 1;

-- +goose Down
DELETE FROM media_player_clients WHERE enabled = 0;
ALTER TABLE media_player_clients DROP COLUMN enabled;
ALTER TABLE media_player_clients DROP COLUMN revision;
