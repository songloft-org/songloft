package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	sq "github.com/Masterminds/squirrel"

	"songloft/internal/database/sqlc"
	"songloft/internal/models"
)

// TokenRepository 认证令牌仓储。
// 固定 SQL 走 sqlc.Queries，动态过滤/排序的 ListActive 走 squirrel。
type TokenRepository struct {
	db      sqlc.DBTX
	queries *sqlc.Queries
}

// NewTokenRepository 用 *sql.DB 或 *sql.Tx 构造仓储。
func NewTokenRepository(db sqlc.DBTX) *TokenRepository {
	return &TokenRepository{db: db, queries: sqlc.New(db)}
}

// Create 写入新令牌并回填自增 ID。
func (r *TokenRepository) Create(ctx context.Context, token *models.AuthToken) error {
	var revokedAt sql.NullTime
	if !token.RevokedAt.IsZero() {
		revokedAt = sql.NullTime{Time: token.RevokedAt, Valid: true}
	}
	id, err := r.queries.CreateToken(ctx, sqlc.CreateTokenParams{
		TokenID:       token.TokenID,
		TokenType:     token.TokenType,
		ClientInfo:    token.ClientInfo,
		ExpiresAt:     token.ExpiresAt,
		RevokedAt:     revokedAt,
		RevokedBy:     token.RevokedBy,
		CreatedAt:     token.CreatedAt,
		RevokedReason: token.RevokedReason,
	})
	if err != nil {
		return fmt.Errorf("create token: %w", err)
	}
	token.ID = id
	return nil
}

// GetByID 按 token_id 取记录，找不到返回 ErrNotFound。
func (r *TokenRepository) GetByID(ctx context.Context, tokenID string) (*models.AuthToken, error) {
	row, err := r.queries.GetTokenByID(ctx, tokenID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("get token: %w", err)
	}
	return tokenRowToModel(row.ID, row.TokenID, row.TokenType, row.ClientInfo,
		row.ExpiresAt, row.RevokedAt, row.RevokedBy, row.CreatedAt, row.RevokedReason), nil
}

// Revoke 把指定令牌标记为已撤销，找不到返回 ErrNotFound。
func (r *TokenRepository) Revoke(ctx context.Context, tokenID, revokedBy, reason string) error {
	rows, err := r.queries.RevokeToken(ctx, sqlc.RevokeTokenParams{
		RevokedAt:     sql.NullTime{Time: time.Now(), Valid: true},
		RevokedBy:     revokedBy,
		RevokedReason: reason,
		TokenID:       tokenID,
	})
	if err != nil {
		return fmt.Errorf("revoke token: %w", err)
	}
	if rows == 0 {
		return ErrNotFound
	}
	return nil
}

// ConsumeRefresh marks a refresh token as used only while it is still active.
func (r *TokenRepository) ConsumeRefresh(ctx context.Context, tokenID string) error {
	rows, err := r.queries.ConsumeRefreshToken(ctx, sqlc.ConsumeRefreshTokenParams{
		ConsumedAt: sql.NullTime{Time: time.Now(), Valid: true},
		TokenID:    tokenID,
	})
	if err != nil {
		return fmt.Errorf("consume refresh token: %w", err)
	}
	if rows == 0 {
		return ErrNotFound
	}
	return nil
}

func activeTokensQuery(query sq.SelectBuilder, filter *TokenFilter, now time.Time) sq.SelectBuilder {
	query = query.From("auth_tokens").
		Where(sq.Eq{"revoked_at": nil}).
		Where(sq.Gt{"expires_at": now})
	if filter != nil && filter.TokenType != "" {
		query = query.Where(sq.Eq{"token_type": filter.TokenType})
	}
	return query
}

// ListActivePage returns the page and total using the same cutoff and snapshot.
// The repository must be bound to a transaction.
func (r *TokenRepository) ListActivePage(ctx context.Context, filter *TokenFilter) ([]*models.AuthToken, int64, error) {
	now := time.Now()
	tokens, err := r.listActive(ctx, filter, now)
	if err != nil {
		return nil, 0, err
	}
	query, args, err := activeTokensQuery(sq.Select("COUNT(*)"), filter, now).ToSql()
	if err != nil {
		return nil, 0, fmt.Errorf("build count tokens sql: %w", err)
	}
	var total int64
	if err := r.db.QueryRowContext(ctx, query, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count active tokens: %w", err)
	}
	return tokens, total, nil
}

// ListActive 列出未撤销且未过期的令牌，支持按类型筛选 + 白名单排序 + 分页。
func (r *TokenRepository) ListActive(ctx context.Context, filter *TokenFilter) ([]*models.AuthToken, error) {
	return r.listActive(ctx, filter, time.Now())
}

func (r *TokenRepository) listActive(ctx context.Context, filter *TokenFilter, now time.Time) ([]*models.AuthToken, error) {
	if filter == nil {
		filter = &TokenFilter{}
	}
	sb := activeTokensQuery(sq.Select("id", "token_id", "token_type", "client_info", "expires_at",
		"revoked_at", "revoked_by", "created_at", "revoked_reason"), filter, now)

	sb = applyOrder(sb, filter.OrderBy, filter.Order, "created_at DESC", tokenOrderWhitelist, "")
	sb = applyPagination(sb, filter.Limit, filter.Offset)

	query, args, err := sb.ToSql()
	if err != nil {
		return nil, fmt.Errorf("build list tokens sql: %w", err)
	}

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list active tokens: %w", err)
	}
	defer rows.Close()

	tokens := []*models.AuthToken{}
	for rows.Next() {
		var (
			id                             int64
			tokenID, tokenType, clientInfo string
			expiresAt, createdAt           time.Time
			revokedAt                      sql.NullTime
			revokedBy, revokedReason       string
		)
		if err := rows.Scan(&id, &tokenID, &tokenType, &clientInfo,
			&expiresAt, &revokedAt, &revokedBy, &createdAt, &revokedReason); err != nil {
			return nil, fmt.Errorf("scan token: %w", err)
		}
		tokens = append(tokens, tokenRowToModel(id, tokenID, tokenType, clientInfo,
			expiresAt, revokedAt, revokedBy, createdAt, revokedReason))
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate tokens: %w", err)
	}
	return tokens, nil
}

// CleanExpired 删除所有已过期记录，返回删除条数。
func (r *TokenRepository) CleanExpired(ctx context.Context) (int64, error) {
	n, err := r.queries.CleanExpiredTokens(ctx, time.Now())
	if err != nil {
		return 0, fmt.Errorf("clean expired tokens: %w", err)
	}
	return n, nil
}

// IsRevoked 判断令牌是否被撤销或已过期。
func (r *TokenRepository) IsRevoked(ctx context.Context, tokenID string) (bool, error) {
	revoked, err := r.queries.IsTokenRevoked(ctx, sqlc.IsTokenRevokedParams{
		TokenID:   tokenID,
		ExpiresAt: time.Now(),
	})
	if err != nil {
		return false, fmt.Errorf("check token revoked: %w", err)
	}
	return revoked, nil
}

func tokenRowToModel(id int64, tokenID, tokenType, clientInfo string,
	expiresAt time.Time, revokedAt sql.NullTime, revokedBy string, createdAt time.Time, revokedReason string) *models.AuthToken {
	t := &models.AuthToken{
		ID:            id,
		TokenID:       tokenID,
		TokenType:     tokenType,
		ClientInfo:    clientInfo,
		ExpiresAt:     expiresAt,
		RevokedBy:     revokedBy,
		CreatedAt:     createdAt,
		RevokedReason: revokedReason,
	}
	if revokedAt.Valid {
		t.RevokedAt = revokedAt.Time
	}
	return t
}
