package handlers

import (
	"encoding/json"
	"io"
	"net/http"
)

const maxSongBatchIDs = 200

type songBatchRequest struct {
	IDs  []int64 `json:"ids" validate:"required,min=1,max=200" example:"3,1,2"`
	View string  `json:"view,omitempty" enums:"playback,full" default:"playback"`
}

type songBatchResponse struct {
	Songs map[int64]any `json:"songs" binding:"required"`
}

// @Summary 按 ID 批量获取歌曲
// @Description 一次接受 1–200 个正整数歌曲 ID（包含重复项）。songs 对象以歌曲 ID 的十进制字符串为键，缺失 ID 省略，重复 ID 只返回一次。客户端可遍历原 ID 列表恢复顺序。
// @Description 默认 view=playback，返回队列显示及播放所需字段，updated_at 用于客户端缓存校验，支持缓存绕过的直链歌曲始终返回 bypass_cache。传 view=full 获取与单曲详情相同的字段。
// @Tags 歌曲管理
// @Accept json
// @Produce json
// @Param request body songBatchRequest true "歌曲 ID 和响应模式"
// @Success 200 {object} songBatchResponse{songs=map[string]models.SongPlayback} "按 ID 返回歌曲，full 模式返回完整 Song 对象"
// @Failure 400 {object} map[string]string "请求格式、ID 数量、ID 或 view 无效"
// @Failure 500 {object} map[string]string "获取歌曲失败"
// @Security BearerAuth
// @Router /songs/batch [post]
func (h *SongHandler) GetSongsBatch(w http.ResponseWriter, r *http.Request) {
	var req songBatchRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil || decoder.Decode(new(any)) != io.EOF {
		respondError(w, http.StatusBadRequest, "无效的歌曲批量请求", nil)
		return
	}
	if len(req.IDs) == 0 || len(req.IDs) > maxSongBatchIDs {
		respondError(w, http.StatusBadRequest, "每批需要 1–200 个歌曲 ID", nil)
		return
	}
	for _, id := range req.IDs {
		if id <= 0 {
			respondError(w, http.StatusBadRequest, "歌曲 ID 必须为正整数", nil)
			return
		}
	}

	result := songBatchResponse{Songs: make(map[int64]any, len(req.IDs))}
	switch req.View {
	case "full":
		songs, err := h.songService.ListByIDs(r.Context(), req.IDs)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "批量获取歌曲失败", err)
			return
		}
		for _, song := range songs {
			result.Songs[song.ID] = song
		}
	case "", "playback":
		songs, err := h.songService.ListPlaybackByIDs(r.Context(), req.IDs)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "批量获取歌曲失败", err)
			return
		}
		for _, song := range songs {
			result.Songs[song.ID] = song
		}
	default:
		respondError(w, http.StatusBadRequest, "view 必须为 full 或 playback", nil)
		return
	}
	respondJSON(w, http.StatusOK, result)
}
