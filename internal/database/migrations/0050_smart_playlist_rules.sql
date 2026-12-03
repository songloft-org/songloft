-- +goose Up
CREATE TABLE smart_playlist_rules (
    playlist_id INTEGER PRIMARY KEY REFERENCES playlists(id) ON DELETE CASCADE,
    rule_json TEXT NOT NULL,
    auto_refresh INTEGER NOT NULL DEFAULT 1,
    last_refreshed_at DATETIME,
    version INTEGER NOT NULL DEFAULT 1
);

-- +goose Down
DROP TABLE smart_playlist_rules;
