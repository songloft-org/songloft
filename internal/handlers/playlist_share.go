package handlers

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"songloft/internal/database"
	"songloft/internal/models"
	"songloft/internal/services"

	"github.com/go-chi/chi/v5"
)

// PlaylistShareHandler 歌单分享管理与公开只读端点。
type PlaylistShareHandler struct {
	shares    *services.PlaylistShareService
	playlists *services.PlaylistService
}

func NewPlaylistShareHandler(shares *services.PlaylistShareService, playlists *services.PlaylistService) *PlaylistShareHandler {
	return &PlaylistShareHandler{shares: shares, playlists: playlists}
}

// CreateShare 创建歌单公开链接（登录态）。
func (h *PlaylistShareHandler) CreateShare(w http.ResponseWriter, r *http.Request) {
	playlistID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || playlistID <= 0 {
		respondError(w, http.StatusBadRequest, "无效的歌单ID", err)
		return
	}
	var req models.CreatePlaylistShareRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, "无效的请求数据", err)
		return
	}
	share, token, err := h.shares.Create(r.Context(), playlistID, req.Scope, req.ExpiresAt)
	if err != nil {
		switch {
		case errors.Is(err, services.ErrPlaylistShareScope):
			respondError(w, http.StatusBadRequest, "scope 仅支持 read 或 read_songs", err)
		case errors.Is(err, database.ErrNotFound):
			respondError(w, http.StatusNotFound, "歌单不存在", err)
		default:
			respondError(w, http.StatusInternalServerError, "创建分享失败", err)
		}
		return
	}
	respondJSON(w, http.StatusCreated, map[string]any{"share": share, "token": token})
}

// ListShares 列出歌单的分享链接（登录态）。
func (h *PlaylistShareHandler) ListShares(w http.ResponseWriter, r *http.Request) {
	playlistID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || playlistID <= 0 {
		respondError(w, http.StatusBadRequest, "无效的歌单ID", err)
		return
	}
	shares, err := h.shares.List(r.Context(), playlistID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "获取分享列表失败", err)
		return
	}
	respondJSON(w, http.StatusOK, models.PlaylistShareListResponse{
		Shares: shares, Total: int64(len(shares)),
	})
}

// RevokeShare 撤销分享链接（登录态）。
func (h *PlaylistShareHandler) RevokeShare(w http.ResponseWriter, r *http.Request) {
	if err := h.shares.Revoke(r.Context(), chi.URLParam(r, "id")); err != nil {
		if errors.Is(err, services.ErrPlaylistShareNotFound) {
			respondError(w, http.StatusNotFound, "分享链接不存在", err)
			return
		}
		respondError(w, http.StatusInternalServerError, "撤销分享失败", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// PublicPlaylist 公开读取歌单元数据。过期/撤销/隐藏歌单一律 404。
func (h *PlaylistShareHandler) PublicPlaylist(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	share, playlistID, ok := h.verifyPublic(w, r)
	if !ok {
		return
	}
	_ = share // read 与 read_songs 都允许读取歌单信息
	playlist, err := h.playlists.GetByID(r.Context(), playlistID)
	if err != nil {
		respondError(w, http.StatusNotFound, "歌单不存在", err)
		return
	}
	respondJSON(w, http.StatusOK, toPublicPlaylist(playlist))
}

// PublicSongs 公开读取歌单歌曲。仅 scope=read_songs 可用。
func (h *PlaylistShareHandler) PublicSongs(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	share, playlistID, ok := h.verifyPublic(w, r)
	if !ok {
		return
	}
	if share.Scope != "read_songs" {
		respondError(w, http.StatusForbidden, "该分享链接不允许读取歌曲", nil)
		return
	}
	songs, err := h.playlists.GetSongs(r.Context(), playlistID, database.PlaylistSongFilter{Limit: 1000})
	if err != nil {
		respondError(w, http.StatusInternalServerError, "获取歌曲失败", err)
		return
	}
	public := make([]models.PublicSong, 0, len(songs))
	for _, song := range songs {
		public = append(public, toPublicSong(song))
	}
	respondJSON(w, http.StatusOK, models.PublicSongListResponse{Songs: public, Total: len(public)})
}

// verifyPublic 只做 token 校验，失败时统一返回 404（不区分不存在/撤销/过期/隐藏）。
func (h *PlaylistShareHandler) verifyPublic(w http.ResponseWriter, r *http.Request) (*models.PlaylistShare, int64, bool) {
	share, err := h.shares.Verify(r.Context(), chi.URLParam(r, "token"))
	if err != nil {
		if errors.Is(err, services.ErrPlaylistShareNotFound) {
			respondError(w, http.StatusNotFound, "分享链接不存在或已失效", err)
		} else {
			respondError(w, http.StatusInternalServerError, "校验分享链接失败", err)
		}
		return nil, 0, false
	}
	return share, share.PlaylistID, true
}

func toPublicPlaylist(p *models.Playlist) *models.PublicPlaylist {
	labels := append([]string{}, p.Labels...)
	return &models.PublicPlaylist{
		ID: p.ID, Name: p.Name, Description: p.Description, CoverURL: p.CoverURL,
		Labels: labels, SongCount: p.SongCount, CreatedAt: p.CreatedAt,
	}
}

// toPublicSong 是字段裁剪白名单：只输出可安全公开的字段。
// 不输出 FilePath/CachePath/SourceURL/SourceData/Lyric/Fingerprint 等内部或敏感字段。
func toPublicSong(s *models.Song) models.PublicSong {
	return models.PublicSong{
		ID: s.ID, Title: s.Title, Artist: s.Artist, Album: s.Album,
		Duration: s.Duration, CoverURL: s.CoverURLPath(), Year: s.Year,
		Genre: s.Genre, Track: s.Track, Disc: s.Disc,
	}
}
