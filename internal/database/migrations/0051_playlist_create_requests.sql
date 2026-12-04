-- +goose Up
CREATE TABLE playlist_create_requests (
    request_id TEXT PRIMARY KEY NOT NULL,
    request_hash TEXT NOT NULL,
    playlist_id INTEGER REFERENCES playlists(id) ON DELETE SET NULL
);
CREATE INDEX idx_playlist_create_requests_playlist_id ON playlist_create_requests (playlist_id);

-- +goose Down
DROP TABLE playlist_create_requests;
