-- +goose Up
CREATE TABLE playlist_shares (
    id TEXT PRIMARY KEY,
    playlist_id INTEGER NOT NULL REFERENCES playlists(id) ON DELETE CASCADE,
    token_hash TEXT NOT NULL UNIQUE,
    prefix TEXT NOT NULL,
    scope TEXT NOT NULL CHECK(scope IN ('read', 'read_songs')),
    created_at DATETIME NOT NULL,
    expires_at DATETIME,
    revoked_at DATETIME,
    last_used_at DATETIME,
    view_count INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX idx_playlist_shares_playlist ON playlist_shares(playlist_id);
CREATE INDEX idx_playlist_shares_token_hash ON playlist_shares(token_hash);

-- +goose Down
DROP INDEX idx_playlist_shares_token_hash;
DROP INDEX idx_playlist_shares_playlist;
DROP TABLE playlist_shares;
