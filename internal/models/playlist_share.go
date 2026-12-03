package models

import "time"

// PlaylistShare 公开链接的管理信息，不含 token 原文或哈希。
type PlaylistShare struct {
	ID         string     `json:"id"`
	PlaylistID int64      `json:"playlist_id"`
	Prefix     string     `json:"prefix"`
	Scope      string     `json:"scope"`
	CreatedAt  time.Time  `json:"created_at"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	RevokedAt  *time.Time `json:"revoked_at,omitempty"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	ViewCount  int64      `json:"view_count"`
}

// CreatePlaylistShareRequest 创建分享链接请求。
type CreatePlaylistShareRequest struct {
	Scope     string     `json:"scope" example:"read"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
}

// PlaylistShareListResponse 分享链接列表。
type PlaylistShareListResponse struct {
	Shares []PlaylistShare `json:"shares"`
	Total  int64           `json:"total"`
}

// PublicPlaylist 公开端点返回的歌单信息（裁剪内部字段）。
type PublicPlaylist struct {
	ID          int64     `json:"id"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	CoverURL    string    `json:"cover_url,omitempty"`
	Labels      []string  `json:"labels"`
	SongCount   int       `json:"song_count"`
	CreatedAt   time.Time `json:"created_at"`
}

// PublicSong 公开端点返回的歌曲信息（裁剪 file_path/source_url 等内部字段）。
type PublicSong struct {
	ID       int64   `json:"id"`
	Title    string  `json:"title"`
	Artist   string  `json:"artist"`
	Album    string  `json:"album"`
	Duration float64 `json:"duration"`
	CoverURL string  `json:"cover_url,omitempty"`
	Year     int     `json:"year,omitempty"`
	Genre    string  `json:"genre,omitempty"`
	Track    string  `json:"track,omitempty"`
	Disc     string  `json:"disc,omitempty"`
}

// PublicSongListResponse 公开歌单歌曲列表。
type PublicSongListResponse struct {
	Songs []PublicSong `json:"songs"`
	Total int          `json:"total"`
}

// PlaylistTreeNode 歌单树节点。
type PlaylistTreeNode struct {
	ID       int64              `json:"id"`
	Name     string             `json:"name"`
	ParentID *int64             `json:"parent_id"`
	Position int                `json:"position"`
	Children []PlaylistTreeNode `json:"children"`
}
