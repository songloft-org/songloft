-- name: ListMediaPlayerClients :many
SELECT id, name, platform FROM media_player_clients WHERE enabled = 1 ORDER BY id;

-- name: UpsertMediaPlayerClient :execrows
INSERT INTO media_player_clients (id, name, platform, revision, enabled) VALUES (?, ?, ?, ?, 1)
ON CONFLICT(id) DO UPDATE SET name = excluded.name, platform = excluded.platform, revision = excluded.revision, enabled = 1
WHERE excluded.revision > media_player_clients.revision
   OR (excluded.revision = media_player_clients.revision AND media_player_clients.enabled = 1);

-- name: DisableMediaPlayerClient :execrows
INSERT INTO media_player_clients (id, name, platform, revision, enabled)
VALUES (?, '', '', ?, 0)
ON CONFLICT(id) DO UPDATE SET revision = excluded.revision, enabled = 0
WHERE excluded.revision >= media_player_clients.revision;
