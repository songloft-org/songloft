package handlers

import (
	"context"
	"encoding/base64"
	"net/http"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"songloft/internal/database"
	"songloft/internal/models"
	"songloft/internal/services"
)

// SpectrumHandler 频谱数据的读取与生成。
type SpectrumHandler struct {
	spectrum  *services.SpectrumService
	songs     *services.SongService
	musicPath func() string

	// 批量任务状态
	mu       sync.Mutex
	job      spectrumJob
	cancelFn context.CancelFunc
	jobSeq   uint64 // 每次启动递增，防止旧任务的 defer 覆盖新任务状态
}

type spectrumJob struct {
	Status   string `json:"status"` // idle/running/done/cancelled
	Total    int    `json:"total"`
	Computed int    `json:"computed"`
	Failed   int    `json:"failed"`
}

func NewSpectrumHandler(spectrum *services.SpectrumService, songs *services.SongService, musicPath func() string) *SpectrumHandler {
	return &SpectrumHandler{
		spectrum:  spectrum,
		songs:     songs,
		musicPath: musicPath,
		job:       spectrumJob{Status: "idle"},
	}
}

// resolveSource 得到歌曲的本地音频绝对路径（CUE 轨返回整轨镜像路径+曲目区间）。
func (h *SpectrumHandler) resolveSource(song *models.Song) (string, float64, float64) {
	path := song.FilePath
	if h.musicPath != nil && path != "" && !filepath.IsAbs(path) {
		path = filepath.Join(h.musicPath(), path)
	}
	// CUE 轨的 FilePath 指向整轨镜像，必须用曲目自身的起止秒数截取对应片段。
	// 这里不能用 CachePath：那是整轨的转码缓存，不是当前曲目，套用会得到整轨频谱。
	if song.CueSourcePath != "" {
		return path, song.CueStartSeconds, song.CueEndSeconds
	}
	if song.CachePath != "" {
		path = song.CachePath
	}
	return path, 0, 0
}

// spectrumBytes 确保频谱已生成并返回二进制。
func (h *SpectrumHandler) spectrumBytes(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		respondError(w, http.StatusBadRequest, "invalid song id", err)
		return nil, false
	}
	if !h.spectrum.Exists(id) {
		song, err := h.songs.GetByID(r.Context(), id)
		if err != nil || song == nil {
			respondError(w, http.StatusNotFound, "song not found", err)
			return nil, false
		}
		path, start, end := h.resolveSource(song)
		if err := h.spectrum.Generate(r.Context(), id, path, start, end, false); err != nil {
			respondError(w, http.StatusNotFound, "spectrum unavailable", err)
			return nil, false
		}
	}
	buf, err := h.spectrum.Read(id)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "read spectrum failed", err)
		return nil, false
	}
	return buf, true
}

// GetSpectrum GET /api/v1/songs/{id}/spectrum — 返回 SPC1 二进制。
func (h *SpectrumHandler) GetSpectrum(w http.ResponseWriter, r *http.Request) {
	buf, ok := h.spectrumBytes(w, r)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf)
}

// GetSpectrumJSON GET /api/v1/songs/{id}/spectrum.json — base64 编码的 SPC1。
// 给只能处理文本响应的客户端（Lynx transport body 为 string）使用。
func (h *SpectrumHandler) GetSpectrumJSON(w http.ResponseWriter, r *http.Request) {
	buf, ok := h.spectrumBytes(w, r)
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=86400")
	respondJSON(w, http.StatusOK, map[string]string{
		"format": "spc1",
		"data":   base64.StdEncoding.EncodeToString(buf),
	})
}

// GetSpectrumStatus GET /api/v1/spectra/status
func (h *SpectrumHandler) GetSpectrumStatus(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	job := h.job
	h.mu.Unlock()
	respondJSON(w, http.StatusOK, job)
}

// StartSpectra POST /api/v1/spectra/generate — 全库批量生成（异步）。
func (h *SpectrumHandler) StartSpectra(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	if h.job.Status == "running" {
		h.mu.Unlock()
		respondJSON(w, http.StatusOK, map[string]bool{"started": false})
		return
	}
	h.jobSeq++
	seq := h.jobSeq
	ctx, cancel := context.WithCancel(context.Background())
	h.cancelFn = cancel
	h.job = spectrumJob{Status: "running"}
	h.mu.Unlock()

	go h.runBatch(ctx, seq)
	respondJSON(w, http.StatusOK, map[string]bool{"started": true})
}

// CancelSpectra POST /api/v1/spectra/cancel
func (h *SpectrumHandler) CancelSpectra(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	cancelled := false
	if h.job.Status == "running" && h.cancelFn != nil {
		h.cancelFn()
		h.job.Status = "cancelled"
		cancelled = true
	}
	h.mu.Unlock()
	respondJSON(w, http.StatusOK, map[string]bool{"cancelled": cancelled})
}

func (h *SpectrumHandler) runBatch(ctx context.Context, seq uint64) {
	defer func() {
		h.mu.Lock()
		// 只有当前任务才能收尾；旧任务被取消后重启时，不能把新任务状态改错。
		if h.jobSeq == seq {
			if h.job.Status == "running" {
				h.job.Status = "done"
			}
			h.cancelFn = nil
		}
		h.mu.Unlock()
	}()

	songs, err := h.songs.List(ctx, &database.SongFilter{Type: models.TypeLocal})
	if err != nil {
		return
	}
	if err := ctx.Err(); err != nil {
		return
	}
	h.mu.Lock()
	if h.jobSeq == seq {
		h.job.Total = len(songs)
	}
	h.mu.Unlock()

	for _, song := range songs {
		select {
		case <-ctx.Done():
			return
		default:
		}
		path, start, end := h.resolveSource(song)
		if err := h.spectrum.Generate(ctx, song.ID, path, start, end, false); err != nil {
			h.mu.Lock()
			if h.jobSeq == seq {
				h.job.Failed++
			}
			h.mu.Unlock()
			continue
		}
		h.mu.Lock()
		if h.jobSeq == seq {
			h.job.Computed++
		}
		h.mu.Unlock()
		// 让出 CPU，避免长时间占满 NAS
		time.Sleep(20 * time.Millisecond)
	}
	// 正常跑完才清理：取消时只跑了一半，不能把剩余歌曲的频谱当孤立文件删。
	if ctx.Err() != nil {
		return
	}
	allIDs, err := h.songs.ListIDs(context.Background(), nil)
	if err != nil {
		return
	}
	valid := make(map[int64]bool, len(allIDs))
	for _, id := range allIDs {
		valid[id] = true
	}
	_, _ = h.spectrum.Prune(valid)
}
