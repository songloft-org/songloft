-- +goose Up
ALTER TABLE playlists ADD COLUMN parent_id INTEGER REFERENCES playlists(id) ON DELETE SET NULL;
CREATE INDEX idx_playlists_parent_position ON playlists(parent_id, position);

-- +goose Down
DROP INDEX idx_playlists_parent_position;
ALTER TABLE playlists DROP COLUMN parent_id;
