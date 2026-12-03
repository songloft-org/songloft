package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"songloft/internal/database"
	"songloft/internal/models"
)

// 智能歌单规则：{match:"all"|"any", conditions:[{field,op,value}]}
// field 白名单与 SongFilter 支持的分面/区间维度对齐；op 限定 eq/ne/contains/gte/lte/gt/lt。
type SmartRuleCondition struct {
	Field string `json:"field"`
	Op    string `json:"op"`
	Value any    `json:"value"`
}

type SmartPlaylistRule struct {
	Match      string               `json:"match"`
	Conditions []SmartRuleCondition `json:"conditions"`
}

type ruleFieldKind int

const (
	ruleFieldText ruleFieldKind = iota
	ruleFieldNumber
	ruleFieldTime
	ruleFieldTag
)

var smartRuleFields = map[string]ruleFieldKind{
	"title": ruleFieldText, "artist": ruleFieldText, "album": ruleFieldText,
	"genre": ruleFieldText, "language": ruleFieldText, "style": ruleFieldText,
	"type": ruleFieldText,
	"id":   ruleFieldNumber, "year": ruleFieldNumber, "rating": ruleFieldNumber,
	"duration": ruleFieldNumber,
	"added_at": ruleFieldTime,
	"tag_id":   ruleFieldTag,
}

var smartRuleOps = map[string]struct{}{
	"eq": {}, "ne": {}, "contains": {}, "gte": {}, "lte": {}, "gt": {}, "lt": {},
}

// IsSmartRuleField 供 handler/桥接层复用同一份字段白名单。
func IsSmartRuleField(field string) bool {
	_, ok := smartRuleFields[field]
	return ok
}

// ParseSmartRule 解析并校验规则 JSON。任何不合法输入都返回明确错误，绝不静默忽略。
func ParseSmartRule(raw string) (*SmartPlaylistRule, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, errors.New("规则 JSON 不能为空")
	}
	var rule SmartPlaylistRule
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&rule); err != nil {
		return nil, fmt.Errorf("规则 JSON 解析失败: %w", err)
	}
	if rule.Match == "" {
		rule.Match = "all"
	}
	if rule.Match != "all" && rule.Match != "any" {
		return nil, fmt.Errorf("不支持的 match: %q（仅 all/any）", rule.Match)
	}
	if len(rule.Conditions) == 0 {
		return nil, errors.New("规则至少要有一个 condition")
	}
	if len(rule.Conditions) > 100 {
		return nil, errors.New("规则条件不能超过 100 条")
	}
	for i, cond := range rule.Conditions {
		kind, ok := smartRuleFields[cond.Field]
		if !ok {
			return nil, fmt.Errorf("第 %d 条条件字段 %q 不在白名单", i+1, cond.Field)
		}
		if _, ok := smartRuleOps[cond.Op]; !ok {
			return nil, fmt.Errorf("第 %d 条条件操作 %q 不支持", i+1, cond.Op)
		}
		if cond.Op == "contains" && kind != ruleFieldText {
			return nil, fmt.Errorf("第 %d 条条件: contains 只可用于文本字段", i+1)
		}
		if kind == ruleFieldTag && cond.Op != "eq" && cond.Op != "ne" {
			return nil, fmt.Errorf("第 %d 条条件: tag_id 只支持 eq/ne", i+1)
		}
		if (cond.Op == "gte" || cond.Op == "lte" || cond.Op == "gt" || cond.Op == "lt") &&
			kind != ruleFieldNumber && kind != ruleFieldTime {
			return nil, fmt.Errorf("第 %d 条条件: 大小比较只可用于数值/时间字段", i+1)
		}
		if _, err := coerceRuleValue(kind, cond.Field, cond.Value); err != nil {
			return nil, fmt.Errorf("第 %d 条条件: %w", i+1, err)
		}
	}
	return &rule, nil
}

func coerceRuleValue(kind ruleFieldKind, field string, value any) (any, error) {
	switch kind {
	case ruleFieldText:
		s, ok := value.(string)
		if !ok {
			return nil, fmt.Errorf("字段 %q 的值必须是字符串", field)
		}
		return s, nil
	case ruleFieldNumber:
		f, err := ruleNumber(value)
		if err != nil {
			return nil, fmt.Errorf("字段 %q 的值必须是数字: %w", field, err)
		}
		switch field {
		case "rating":
			if f < 0 || f > 100 || f != float64(int(f)) {
				return nil, fmt.Errorf("字段 rating 的值须为 0-100 的整数")
			}
		case "year":
			if f < 0 || f > 9999 || f != float64(int(f)) {
				return nil, fmt.Errorf("字段 year 的值须为 0-9999 的整数")
			}
		case "tag_id":
			if f <= 0 || f != float64(int64(f)) {
				return nil, fmt.Errorf("字段 tag_id 的值须为正整数")
			}
		case "duration":
			if f < 0 {
				return nil, fmt.Errorf("字段 duration 的值不能为负数")
			}
		case "id":
			if f <= 0 || f != float64(int64(f)) {
				return nil, fmt.Errorf("字段 id 的值须为正整数")
			}
		}
		return f, nil
	case ruleFieldTime:
		s, ok := value.(string)
		if !ok {
			return nil, fmt.Errorf("字段 %q 的值须为时间字符串", field)
		}
		t, err := parseRuleTime(s)
		if err != nil {
			return nil, fmt.Errorf("字段 %q 的时间格式无效: %w", field, err)
		}
		return t, nil
	case ruleFieldTag:
		f, err := ruleNumber(value)
		if err != nil || f <= 0 || f != float64(int64(f)) {
			return nil, fmt.Errorf("字段 tag_id 的值须为正整数")
		}
		return int64(f), nil
	}
	return nil, fmt.Errorf("未知字段类型")
}

func ruleNumber(value any) (float64, error) {
	switch v := value.(type) {
	case float64:
		return v, nil
	case json.Number:
		return strconv.ParseFloat(string(v), 64)
	case int64:
		return float64(v), nil
	case int:
		return float64(v), nil
	case string:
		return strconv.ParseFloat(v, 64)
	default:
		return 0, fmt.Errorf("无法转换为数字")
	}
}

func parseRuleTime(s string) (time.Time, error) {
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05", "2006-01-02", "2006-01-02 15:04:05"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("须为 RFC3339 或 YYYY-MM-DD[ HH:MM:SS]")
}

// Matches 判断一首歌是否满足该规则。tagIDs 为该歌曲携带的 tag ID 集合（可为 nil）。
func (r *SmartPlaylistRule) Matches(song *models.Song, tagIDs map[int64]bool) bool {
	if r == nil || len(r.Conditions) == 0 {
		return false
	}
	all := r.Match == "all"
	for _, cond := range r.Conditions {
		kind := smartRuleFields[cond.Field]
		want, err := coerceRuleValue(kind, cond.Field, cond.Value)
		if err != nil {
			return false
		}
		hit := matchCondition(song, kind, cond.Field, cond.Op, want, tagIDs)
		if all && !hit {
			return false
		}
		if !all && hit {
			return true
		}
	}
	return all
}

func matchCondition(song *models.Song, kind ruleFieldKind, field, op string, want any, tagIDs map[int64]bool) bool {
	if kind == ruleFieldTag {
		id := want.(int64)
		has := tagIDs[id]
		if op == "eq" {
			return has
		}
		return !has
	}

	var text string
	var num float64
	var when time.Time
	switch kind {
	case ruleFieldText:
		switch field {
		case "title":
			text = song.Title
		case "artist":
			text = song.Artist
		case "album":
			text = song.Album
		case "genre":
			text = song.Genre
		case "language":
			text = song.Language
		case "style":
			text = song.Style
		case "type":
			text = song.Type
		}
	case ruleFieldNumber:
		switch field {
		case "id":
			num = float64(song.ID)
		case "year":
			num = float64(song.Year)
		case "rating":
			num = float64(song.Rating)
		case "duration":
			num = song.Duration
		}
	case ruleFieldTime:
		when = song.AddedAt
	}

	switch op {
	case "contains":
		return strings.Contains(strings.ToLower(text), strings.ToLower(want.(string)))
	case "eq", "ne":
		var equal bool
		switch kind {
		case ruleFieldText:
			equal = strings.EqualFold(text, want.(string))
		case ruleFieldNumber:
			equal = num == want.(float64)
		case ruleFieldTime:
			equal = when.Equal(want.(time.Time))
		}
		if op == "ne" {
			return !equal
		}
		return equal
	case "gte", "gt", "lte", "lt":
		var cmp int
		switch kind {
		case ruleFieldNumber:
			other := want.(float64)
			switch {
			case num < other:
				cmp = -1
			case num > other:
				cmp = 1
			}
		case ruleFieldTime:
			switch {
			case when.Before(want.(time.Time)):
				cmp = -1
			case when.After(want.(time.Time)):
				cmp = 1
			}
		}
		switch op {
		case "gte":
			return cmp >= 0
		case "gt":
			return cmp > 0
		case "lte":
			return cmp <= 0
		case "lt":
			return cmp < 0
		}
	}
	return false
}

// SmartRuleStore 智能规则存储接口。
type SmartRuleStore interface {
	Get(ctx context.Context, playlistID int64) (*database.SmartRuleRecord, error)
	Set(ctx context.Context, playlistID int64, ruleJSON string, autoRefresh bool) error
	Delete(ctx context.Context, playlistID int64) error
	MarkRefreshed(ctx context.Context, playlistID int64, at time.Time) error
}

// SmartSongLister 只需歌曲列表能力。
type SmartSongLister interface {
	List(ctx context.Context, filter *database.SongFilter) ([]*models.Song, error)
}

// SmartTagLister 只需全量歌曲标签映射能力。
type SmartTagLister interface {
	ListAllSongTagIDs(ctx context.Context) (map[int64][]int64, error)
}

// SmartPlaylistAPI 智能歌单服务对歌单服务的最小依赖。
type SmartPlaylistAPI interface {
	GetByID(ctx context.Context, id int64) (*models.Playlist, error)
	Update(ctx context.Context, playlist *models.Playlist) error
	ReplaceSongs(ctx context.Context, playlistID int64, songIDs []int64) error
}

type SmartPlaylistService struct {
	rules     SmartRuleStore
	songs     SmartSongLister
	tags      SmartTagLister
	playlists SmartPlaylistAPI
}

func NewSmartPlaylistService(rules SmartRuleStore, songs SmartSongLister, tags SmartTagLister, playlists SmartPlaylistAPI) *SmartPlaylistService {
	return &SmartPlaylistService{rules: rules, songs: songs, tags: tags, playlists: playlists}
}

// GetRule 返回规则原文，歌单未配置规则时返回空字符串。
func (s *SmartPlaylistService) GetRule(ctx context.Context, playlistID int64) (string, error) {
	rec, err := s.rules.Get(ctx, playlistID)
	if errors.Is(err, database.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return rec.RuleJSON, nil
}

// SetRule 先校验规则再落库，并保证歌单带上 smart 标签。
func (s *SmartPlaylistService) SetRule(ctx context.Context, playlistID int64, raw string, autoRefresh bool) error {
	rule, err := ParseSmartRule(raw)
	if err != nil {
		return err
	}
	canonical, err := json.Marshal(rule)
	if err != nil {
		return fmt.Errorf("序列化规则失败: %w", err)
	}
	if err := s.rules.Set(ctx, playlistID, string(canonical), autoRefresh); err != nil {
		return err
	}
	playlist, err := s.playlists.GetByID(ctx, playlistID)
	if err != nil {
		return err
	}
	if !playlist.HasLabel(models.PlaylistLabelSmart) {
		playlist.Labels = append(playlist.Labels, models.PlaylistLabelSmart)
		if err := s.playlists.Update(ctx, playlist); err != nil {
			return err
		}
	}
	return nil
}

// DeleteRule 删除规则并移除 smart 标签。
func (s *SmartPlaylistService) DeleteRule(ctx context.Context, playlistID int64) error {
	if err := s.rules.Delete(ctx, playlistID); err != nil {
		return err
	}
	playlist, err := s.playlists.GetByID(ctx, playlistID)
	if err != nil {
		return err
	}
	labels := playlist.Labels[:0]
	for _, label := range playlist.Labels {
		if label != models.PlaylistLabelSmart {
			labels = append(labels, label)
		}
	}
	playlist.Labels = labels
	return s.playlists.Update(ctx, playlist)
}

// Refresh 按规则重新计算歌曲集合，并通过 ReplaceSongs 原子重写歌单。
// 返回写入的歌曲数。规则无效或歌单没有规则时返回明确错误。
func (s *SmartPlaylistService) Refresh(ctx context.Context, playlistID int64) (int, error) {
	rec, err := s.rules.Get(ctx, playlistID)
	if errors.Is(err, database.ErrNotFound) {
		return 0, fmt.Errorf("歌单 %d 没有智能规则", playlistID)
	}
	if err != nil {
		return 0, err
	}
	rule, err := ParseSmartRule(rec.RuleJSON)
	if err != nil {
		return 0, err
	}
	playlist, err := s.playlists.GetByID(ctx, playlistID)
	if err != nil {
		return 0, err
	}
	if playlist.IsBuiltIn() {
		return 0, fmt.Errorf("不能刷新内置歌单")
	}

	songs, err := s.songs.List(ctx, &database.SongFilter{})
	if err != nil {
		return 0, err
	}
	tagRows, err := s.tags.ListAllSongTagIDs(ctx)
	if err != nil {
		return 0, err
	}

	ids := make([]int64, 0, len(songs))
	for _, song := range songs {
		if !playlist.CanAddSong(song.Type) {
			continue
		}
		tagSet := make(map[int64]bool, len(tagRows[song.ID]))
		for _, id := range tagRows[song.ID] {
			tagSet[id] = true
		}
		if rule.Matches(song, tagSet) {
			ids = append(ids, song.ID)
		}
	}
	if err := s.playlists.ReplaceSongs(ctx, playlistID, ids); err != nil {
		return 0, err
	}
	if err := s.rules.MarkRefreshed(ctx, playlistID, time.Now().UTC()); err != nil {
		return 0, err
	}
	return len(ids), nil
}
