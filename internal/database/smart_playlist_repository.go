package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"songloft/internal/database/sqlc"
)

// SmartPlaylistRuleRepository 智能歌单规则存储。
// 新增表的查询未走 sqlc 生成链（本机无 sqlc 工具），这里按现有 repository
// 风格手写等价的 database/sql 查询。
type SmartPlaylistRuleRepository struct {
	db sqlc.DBTX
}

func NewSmartPlaylistRuleRepository(db sqlc.DBTX) *SmartPlaylistRuleRepository {
	return &SmartPlaylistRuleRepository{db: db}
}

// SmartRuleRecord 是智能歌单规则表的完整记录。
type SmartRuleRecord struct {
	PlaylistID      int64
	RuleJSON        string
	AutoRefresh     bool
	LastRefreshedAt *time.Time
	Version         int
}

// Get 读取规则，不存在返回 ErrNotFound。
func (r *SmartPlaylistRuleRepository) Get(ctx context.Context, playlistID int64) (*SmartRuleRecord, error) {
	var rec SmartRuleRecord
	var autoRefresh int
	var lastRefreshed sql.NullTime
	err := r.db.QueryRowContext(ctx, `
		SELECT playlist_id, rule_json, auto_refresh, last_refreshed_at, version
		FROM smart_playlist_rules WHERE playlist_id = ?`, playlistID,
	).Scan(&rec.PlaylistID, &rec.RuleJSON, &autoRefresh, &lastRefreshed, &rec.Version)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get smart playlist rule %d: %w", playlistID, err)
	}
	rec.AutoRefresh = autoRefresh != 0
	if lastRefreshed.Valid {
		rec.LastRefreshedAt = &lastRefreshed.Time
	}
	return &rec, nil
}

// Set 创建或更新规则；每次写入 version 自增，auto_refresh 显式覆盖。
func (r *SmartPlaylistRuleRepository) Set(ctx context.Context, playlistID int64, ruleJSON string, autoRefresh bool) error {
	flag := 0
	if autoRefresh {
		flag = 1
	}
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO smart_playlist_rules (playlist_id, rule_json, auto_refresh, version)
		VALUES (?, ?, ?, 1)
		ON CONFLICT(playlist_id) DO UPDATE SET
			rule_json = excluded.rule_json,
			auto_refresh = excluded.auto_refresh,
			version = smart_playlist_rules.version + 1`, playlistID, ruleJSON, flag)
	if err != nil {
		return fmt.Errorf("set smart playlist rule %d: %w", playlistID, err)
	}
	return nil
}

// Delete 删除规则；不存在时静默成功。
func (r *SmartPlaylistRuleRepository) Delete(ctx context.Context, playlistID int64) error {
	if _, err := r.db.ExecContext(ctx, `DELETE FROM smart_playlist_rules WHERE playlist_id = ?`, playlistID); err != nil {
		return fmt.Errorf("delete smart playlist rule %d: %w", playlistID, err)
	}
	return nil
}

// MarkRefreshed 记录最近一次刷新时间。
func (r *SmartPlaylistRuleRepository) MarkRefreshed(ctx context.Context, playlistID int64, at time.Time) error {
	if _, err := r.db.ExecContext(ctx, `
		UPDATE smart_playlist_rules SET last_refreshed_at = ? WHERE playlist_id = ?`, at, playlistID); err != nil {
		return fmt.Errorf("mark smart playlist rule refreshed %d: %w", playlistID, err)
	}
	return nil
}
