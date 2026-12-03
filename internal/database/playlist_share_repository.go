package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"songloft/internal/database/sqlc"
	"songloft/internal/models"
)

// PlaylistShareRepository 歌单分享链接存储。
// 鉴权方式与 personal_tokens 相同：只存 SHA256 哈希，明文 token 仅在创建时返回一次。
type PlaylistShareRepository struct {
	db sqlc.DBTX
}

func NewPlaylistShareRepository(db sqlc.DBTX) *PlaylistShareRepository {
	return &PlaylistShareRepository{db: db}
}

const playlistShareColumns = `id, playlist_id, prefix, scope, created_at, expires_at, revoked_at, last_used_at, view_count`

// Create 插入一条分享记录。
func (r *PlaylistShareRepository) Create(ctx context.Context, share models.PlaylistShare, tokenHash string) error {
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO playlist_shares
			(id, playlist_id, token_hash, prefix, scope, created_at, expires_at, view_count)
		VALUES (?, ?, ?, ?, ?, ?, ?, 0)`,
		share.ID, share.PlaylistID, tokenHash, share.Prefix, share.Scope,
		share.CreatedAt, nullTime(share.ExpiresAt))
	if err != nil {
		return fmt.Errorf("insert playlist share: %w", err)
	}
	return nil
}

// GetByHash 按 token 哈希读取记录，不做任何缓存（保证撤销即时生效）。
func (r *PlaylistShareRepository) GetByHash(ctx context.Context, tokenHash string) (*models.PlaylistShare, error) {
	return r.scanOne(ctx, `SELECT `+playlistShareColumns+` FROM playlist_shares WHERE token_hash = ?`, tokenHash)
}

// GetByID 按 ID 读取记录。
func (r *PlaylistShareRepository) GetByID(ctx context.Context, id string) (*models.PlaylistShare, error) {
	return r.scanOne(ctx, `SELECT `+playlistShareColumns+` FROM playlist_shares WHERE id = ?`, id)
}

func (r *PlaylistShareRepository) scanOne(ctx context.Context, query string, args ...any) (*models.PlaylistShare, error) {
	var share models.PlaylistShare
	var expiresAt, revokedAt, lastUsedAt sql.NullTime
	err := r.db.QueryRowContext(ctx, query, args...).Scan(
		&share.ID, &share.PlaylistID, &share.Prefix, &share.Scope, &share.CreatedAt,
		&expiresAt, &revokedAt, &lastUsedAt, &share.ViewCount)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get playlist share: %w", err)
	}
	if expiresAt.Valid {
		share.ExpiresAt = &expiresAt.Time
	}
	if revokedAt.Valid {
		share.RevokedAt = &revokedAt.Time
	}
	if lastUsedAt.Valid {
		share.LastUsedAt = &lastUsedAt.Time
	}
	return &share, nil
}

// ListByPlaylist 按歌单列出分享记录（含已撤销/过期，供管理端展示）。
func (r *PlaylistShareRepository) ListByPlaylist(ctx context.Context, playlistID int64) ([]models.PlaylistShare, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT `+playlistShareColumns+` FROM playlist_shares
		WHERE playlist_id = ? ORDER BY created_at DESC, id DESC`, playlistID)
	if err != nil {
		return nil, fmt.Errorf("list playlist shares: %w", err)
	}
	defer rows.Close()

	shares := []models.PlaylistShare{}
	for rows.Next() {
		var share models.PlaylistShare
		var expiresAt, revokedAt, lastUsedAt sql.NullTime
		if err := rows.Scan(
			&share.ID, &share.PlaylistID, &share.Prefix, &share.Scope, &share.CreatedAt,
			&expiresAt, &revokedAt, &lastUsedAt, &share.ViewCount); err != nil {
			return nil, fmt.Errorf("scan playlist share: %w", err)
		}
		if expiresAt.Valid {
			share.ExpiresAt = &expiresAt.Time
		}
		if revokedAt.Valid {
			share.RevokedAt = &revokedAt.Time
		}
		if lastUsedAt.Valid {
			share.LastUsedAt = &lastUsedAt.Time
		}
		shares = append(shares, share)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate playlist shares: %w", err)
	}
	return shares, nil
}

// Revoke 撤销分享；已撤销时保持首次撤销时间不变。
func (r *PlaylistShareRepository) Revoke(ctx context.Context, id string, revokedAt time.Time) error {
	result, err := r.db.ExecContext(ctx, `
		UPDATE playlist_shares SET revoked_at = COALESCE(revoked_at, ?) WHERE id = ?`, revokedAt, id)
	if err != nil {
		return fmt.Errorf("revoke playlist share: %w", err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("revoke playlist share rows: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// RecordUse 更新最近使用时间并递增访问计数（每次公开访问都更新，不缓存）。
func (r *PlaylistShareRepository) RecordUse(ctx context.Context, id string, at time.Time) error {
	_, err := r.db.ExecContext(ctx, `
		UPDATE playlist_shares SET last_used_at = ?, view_count = view_count + 1 WHERE id = ?`, at, id)
	if err != nil {
		return fmt.Errorf("record playlist share use: %w", err)
	}
	return nil
}

func nullTime(t *time.Time) any {
	if t == nil {
		return nil
	}
	return *t
}
