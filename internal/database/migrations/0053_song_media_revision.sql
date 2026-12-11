-- +goose Up
ALTER TABLE songs ADD COLUMN media_revision INTEGER NOT NULL DEFAULT 0;
UPDATE songs SET media_revision = 1, cache_path = '' WHERE bypass_cache = 1;

-- +goose StatementBegin
CREATE TRIGGER songs_rotate_media_revision
AFTER UPDATE OF bypass_cache, url ON songs
WHEN NEW.type = 'remote' AND (
    OLD.bypass_cache != NEW.bypass_cache OR
    (OLD.media_revision != 0 AND OLD.url != NEW.url)
)
BEGIN
    UPDATE songs SET
        media_revision = OLD.media_revision + 1,
        cache_path = '',
        duration = 0,
        format = '',
        bit_rate = 0,
        sample_rate = 0,
        file_size = 0
    WHERE id = NEW.id;
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER songs_rotate_media_revision;
ALTER TABLE songs DROP COLUMN media_revision;
