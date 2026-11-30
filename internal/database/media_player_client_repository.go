package database

import (
	"context"

	"songloft/internal/database/sqlc"
)

type MediaPlayerClientRepository struct {
	queries *sqlc.Queries
}

func (s *SQLiteDB) MediaPlayerClientRepository() *MediaPlayerClientRepository {
	return &MediaPlayerClientRepository{queries: s.queries}
}

func (r *MediaPlayerClientRepository) List(ctx context.Context) ([]sqlc.ListMediaPlayerClientsRow, error) {
	return r.queries.ListMediaPlayerClients(ctx)
}

func (r *MediaPlayerClientRepository) Upsert(ctx context.Context, id, name, platform string, revision int64) (bool, error) {
	rows, err := r.queries.UpsertMediaPlayerClient(ctx, sqlc.UpsertMediaPlayerClientParams{
		ID: id, Name: name, Platform: platform, Revision: revision,
	})
	return rows > 0, err
}

func (r *MediaPlayerClientRepository) Disable(ctx context.Context, id string, revision int64) (bool, error) {
	rows, err := r.queries.DisableMediaPlayerClient(ctx, sqlc.DisableMediaPlayerClientParams{ID: id, Revision: revision})
	return rows > 0, err
}
