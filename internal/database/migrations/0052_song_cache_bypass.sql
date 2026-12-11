-- +goose Up
ALTER TABLE songs ADD COLUMN bypass_cache INTEGER NOT NULL DEFAULT 0 CHECK (bypass_cache IN (0, 1));

-- +goose Down
ALTER TABLE songs DROP COLUMN bypass_cache;
