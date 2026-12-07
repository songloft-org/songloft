package handlers

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"time"

	"songloft/internal/config"
	"songloft/internal/models"
	"songloft/internal/services"
)

// BackupHandler 歌单备份还原处理器
type BackupHandler struct {
	backupService *services.BackupService
	maxBytes      int64
}

const backupMultipartOverhead = 1 << 20

var errBackupTooLarge = errors.New("backup exceeds the JSON byte limit")

// NewBackupHandler 创建备份处理器
func NewBackupHandler(backupService *services.BackupService, maxBytes int64) *BackupHandler {
	if maxBytes <= 0 {
		maxBytes = config.DefaultPlaylistBackupMaxBytes
	}
	return &BackupHandler{backupService: backupService, maxBytes: maxBytes}
}

// ExportPlaylists 导出所有歌单数据为 JSON 文件
// @Summary 导出歌单备份
// @Description 导出所有歌单、曲目关联和共享标签为 v2 JSON 文件。标签引用使用备份内 ID。当前曲库内的独立本地曲目附带 relative_path。响应头携带 Content-Disposition 触发下载。
// @Tags 数据备份
// @Produce json
// @Success 200 {file} binary "歌单备份 JSON 文件"
// @Failure 413 {object} map[string]string "备份超过配置的 JSON 字节上限（默认 256 MiB）"
// @Failure 500 {object} map[string]string "导出失败"
// @Security BearerAuth
// @Router /playlists/export [get]
func (h *BackupHandler) ExportPlaylists(w http.ResponseWriter, r *http.Request) {
	file, err := os.CreateTemp("", "songloft-playlist-export-*")
	if err != nil {
		respondError(w, http.StatusInternalServerError, "创建导出文件失败", err)
		return
	}
	defer os.Remove(file.Name())
	defer file.Close()

	output := backupOutput{ctx: r.Context(), dst: file, remaining: h.maxBytes}
	buffer := bufio.NewWriter(&output)
	err = h.backupService.WriteExport(r.Context(), buffer)
	if err == nil {
		err = buffer.Flush()
	}
	if err != nil {
		if errors.Is(err, errBackupTooLarge) {
			h.respondTooLarge(w)
		} else {
			respondError(w, http.StatusInternalServerError, "导出歌单数据失败", err)
		}
		return
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		respondError(w, http.StatusInternalServerError, "读取导出文件失败", err)
		return
	}
	filename := fmt.Sprintf("songloft-backup-%s.json", time.Now().Format("20060102"))
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.Header().Set("Content-Length", strconv.FormatInt(h.maxBytes-output.remaining, 10))
	_, _ = io.Copy(w, file)
}

type backupOutput struct {
	ctx       context.Context
	dst       io.Writer
	remaining int64
}

func (b *backupOutput) Write(p []byte) (int, error) {
	if err := b.ctx.Err(); err != nil {
		return 0, err
	}
	if int64(len(p)) > b.remaining {
		return 0, errBackupTooLarge
	}
	n, err := b.dst.Write(p)
	b.remaining -= int64(n)
	return n, err
}

func (h *BackupHandler) respondTooLarge(w http.ResponseWriter) {
	message := fmt.Sprintf("歌单备份超过 %d MiB 上限", h.maxBytes>>20)
	respondError(w, http.StatusRequestEntityTooLarge, message, nil)
}

// ImportPlaylists 从 JSON 文件导入歌单数据
// @Summary 导入歌单备份
// @Description 从 multipart/form-data 上传的 v1/v2 JSON 备份还原歌单。已有歌单按名称合并。本地曲目优先按原路径匹配。路径变化时，根据备份记录的完整曲库相对路径或明确提供的旧根目录定位唯一曲目，并核对文件大小与时长。未能匹配的本地曲目及已在歌单中的重复曲目计入 songs_skipped。v2 标签按名称匹配并重映射 ID，保留已有绑定与系统标记。
// @Tags 数据备份
// @Accept multipart/form-data
// @Produce json
// @Param file formData file true "歌单备份 JSON 文件"
// @Param source_music_path query string false "旧曲库根目录，沿用备份中 file_path 的路径写法。用于从原路径提取相对路径，并覆盖备份记录的相对路径"
// @Success 200 {object} models.ImportResult "导入结果（新建/合并歌单数、新建/匹配/跳过曲目数）"
// @Failure 400 {object} map[string]string "请求格式错误或文件无效"
// @Failure 413 {object} map[string]string "备份或上传请求超过配置上限"
// @Failure 500 {object} map[string]string "导入失败"
// @Security BearerAuth
// @Router /playlists/import [post]
func (h *BackupHandler) ImportPlaylists(w http.ResponseWriter, r *http.Request) {
	requestLimit := h.maxBytes + backupMultipartOverhead
	if r.ContentLength > requestLimit {
		h.respondTooLarge(w)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, requestLimit)
	data, err := h.readUpload(r)
	if err != nil {
		var sizeErr *http.MaxBytesError
		if errors.Is(err, errBackupTooLarge) || errors.As(err, &sizeErr) {
			h.respondTooLarge(w)
		} else {
			respondError(w, http.StatusBadRequest, "无效的备份文件或上传格式", err)
		}
		return
	}

	result, err := h.backupService.ImportFromMusicPath(r.Context(), data, r.URL.Query().Get("source_music_path"))
	if errors.Is(err, services.ErrInvalidBackupMusicPath) {
		respondError(w, http.StatusBadRequest, "无效的旧曲库目录", err)
		return
	}
	if err != nil {
		respondError(w, http.StatusInternalServerError, "导入失败", err)
		return
	}

	respondJSON(w, http.StatusOK, result)
}

// readUpload finishes reading the bounded multipart request before any database writes.
func (h *BackupHandler) readUpload(r *http.Request) (*models.BackupData, error) {
	form, err := r.MultipartReader()
	if err != nil {
		return nil, err
	}

	var data *models.BackupData
	for {
		part, err := form.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if data != nil || part.FormName() != "file" || part.FileName() == "" {
			continue
		}

		file := &io.LimitedReader{R: part, N: h.maxBytes + 1}
		data, err = decodePlaylistBackup(file)
		if file.N == 0 {
			return nil, errBackupTooLarge
		}
		if err != nil {
			return nil, err
		}
	}
	if data == nil {
		return nil, errors.New("缺少备份文件")
	}
	return data, nil
}
