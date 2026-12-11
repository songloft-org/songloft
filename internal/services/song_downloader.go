package services

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"songloft/internal/fileutil"
	"songloft/internal/httputil"
	"songloft/internal/models"
)

// AutoDownloadRule 自动下载时应用的格式转换规则（由插件通过 bridge API 注册）。
// sources 命中歌曲源格式时使用 target/quality；顺序即优先级。
type AutoDownloadRule struct {
	Sources []string `json:"sources"`
	Target  string   `json:"target"`
	Quality string   `json:"quality"`
}

// AutoDownloadConfig 自动下载配置（由插件通过 bridge API 注册）
type AutoDownloadConfig struct {
	Enabled       bool               `json:"enabled"`
	PathTemplate  string             `json:"path_template"`
	EmbedMetadata bool               `json:"embed_metadata"`
	ConvertRules  []AutoDownloadRule `json:"convert_rules"`
}

// SongDownloadOptions 下载选项
type SongDownloadOptions struct {
	TargetDir     string `json:"target_dir"`
	PathTemplate  string `json:"path_template"`
	EmbedMetadata bool   `json:"embed_metadata"`
	// Format 目标音频格式（mp3/m4a/ogg/flac/wav）。空=不转码，保留源格式。
	// 典型用途：B 站等下载源产出 .mov 视频容器，无法刮削歌词，指定 mp3 转码为标准音频容器。
	Format string `json:"format"`
	// Quality 目标码率（128/192/320）。空/其他=默认最高质量。Format 为空时忽略。
	Quality string `json:"quality"`
	// AutoDownload 标记本次下载来自缓存完成后的自动下载。此时 Format 为空会在
	// 读取到最新歌曲记录后按插件下发的 convert_rules 匹配，而不是使用调用方快照。
	AutoDownload bool `json:"-"`
}

// SongDownloadResult 下载结果
type SongDownloadResult struct {
	Path   string `json:"path"`
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
}

// SongDownloader 歌曲下载服务（将远程歌曲下载到本地音乐库）
type SongDownloader struct {
	songService    *SongService
	cacheService   *CacheService
	configService  *ConfigService
	getMusicPath   func() string
	lyricFetcher   *LyricFetcher
	downloadClient *http.Client
	activity       *DownloadActivity // 下载活动闸门，供后台探测让路（issue #265）

	autoDownloadMu     sync.RWMutex
	autoDownloadConfig *AutoDownloadConfig
}

// NewSongDownloader 创建下载服务
func NewSongDownloader(
	songService *SongService,
	cacheService *CacheService,
	configService *ConfigService,
	getMusicPath func() string,
	lyricFetcher *LyricFetcher,
	activity *DownloadActivity,
) *SongDownloader {
	return &SongDownloader{
		songService:    songService,
		cacheService:   cacheService,
		configService:  configService,
		getMusicPath:   getMusicPath,
		lyricFetcher:   lyricFetcher,
		activity:       activity,
		downloadClient: httputil.NewClient(120 * time.Second),
	}
}

// Download 下载远程歌曲到本地。
//
// 流程：
//  1. 获取歌曲信息并验证为 remote 类型
//  2. 确定目标目录（opts.TargetDir 或 music_path）
//  3. 获取音频文件（缓存命中则 copy，否则同步下载）
//  4. 按路径模板生成目标路径并移入
//  5. 可选嵌入元数据
//  6. 更新 DB：type=local, file_path=目标路径
func (d *SongDownloader) Download(ctx context.Context, songID int64, opts SongDownloadOptions) (*SongDownloadResult, error) {
	// 标记下载进行中，让后台元数据探测让路（issue #265：探测与下载撞车打满 CPU）。
	d.activity.Begin()
	defer d.activity.End()

	song, err := d.songService.GetByID(ctx, songID)
	if err != nil {
		return nil, fmt.Errorf("song not found: %w", err)
	}
	if song.Type != models.TypeRemote {
		return nil, fmt.Errorf("only remote songs can be downloaded, got type=%s", song.Type)
	}

	targetDir, err := d.resolveTargetDir(opts.TargetDir)
	if err != nil {
		return nil, err
	}

	tplStr := opts.PathTemplate
	if tplStr == "" {
		tplStr = defaultPathTemplate
	}
	tpl, err := ParsePathTemplate(tplStr)
	if err != nil {
		return nil, fmt.Errorf("invalid path template: %w", err)
	}

	srcPath, err := d.acquireAudio(ctx, song)
	if err != nil {
		return nil, fmt.Errorf("acquire audio: %w", err)
	}
	if song.BypassCache {
		defer os.Remove(srcPath)
	}

	ext := filepath.Ext(srcPath)
	if opts.AutoDownload && opts.Format == "" {
		source := songSourceFormat(song)
		if source == "" {
			// 后台探测尚未回填时，使用实际取得的缓存文件扩展名。
			source = normalizeAudioFormat(ext)
		}
		opts.Format, opts.Quality = matchAutoDownloadRule(source, d.GetAutoDownloadConfig().ConvertRules)
	}

	// 可选转码：Format 非空时把源文件转成目标格式（复用播放路径的 GetOrTranscode，
	// 内部含同格式短路、缓存命中、inflight 去重、LRU、并发串行化）。ffmpeg 缺失或
	// 转码失败时优雅降级——仅告警并保留源格式，绝不阻塞下载（如 Bundle/移动端无 ffmpeg）。
	if opts.Format != "" {
		bitrate := ParseBitrate(opts.Quality) // 仅认 128/192/320，其余为 0（默认最高质量）
		// 自动下载由缓存完成回调触发，回调只给 60s；转码排队很容易耗尽它。转码使用
		// 脱离回调期限的独立预算，超时后仍保留足够时间回退原格式并完成写库。
		tcCtx := ctx
		if opts.AutoDownload {
			var cancel context.CancelFunc
			tcCtx, cancel = context.WithTimeout(context.WithoutCancel(ctx), autoDownloadTranscodeTimeout)
			defer cancel()
		}
		tcPath, terr := d.cacheService.GetOrTranscode(tcCtx, srcPath, song, opts.Format, bitrate, -1, false)
		if terr != nil {
			slog.Warn("download: transcode failed, keeping original format",
				"songId", songID, "format", opts.Format, "error", terr)
		} else if tcPath != srcPath {
			if song.BypassCache {
				defer os.Remove(tcPath)
			}
			srcPath = tcPath
			ext = filepath.Ext(srcPath)
			song.Format = normalizeAudioFormat(ext)
			song.IsVideo = false
		} else if strings.EqualFold(ext, ".mp4") && NormalizeFormat(opts.Format) == "m4a" {
			// GetOrTranscode 已确认是可直接复制的纯音频 MP4。
			ext = ".m4a"
			song.Format = "m4a"
			song.IsVideo = false
		}
	}

	rendered := tpl.Render(song)
	relPath := filepath.FromSlash(rendered) + ext
	destPath := filepath.Join(targetDir, relPath)

	if err := os.MkdirAll(filepath.Dir(destPath), 0755); err != nil {
		return nil, fmt.Errorf("mkdir: %w", err)
	}

	destPath, err = copyDownloadFile(srcPath, destPath)
	if err != nil {
		return nil, fmt.Errorf("copy to target: %w", err)
	}

	if opts.EmbedMetadata {
		// URL 歌词：下载时拉取并写入文件，同时缓存到 DB
		if song.LyricSource == models.LyricSourceURL && song.LyricRemoteURL != "" && d.lyricFetcher != nil {
			payload, err := d.lyricFetcher.Fetch(ctx, song.LyricRemoteURL)
			if err != nil {
				slog.Warn("download: fetch url lyrics failed, skipping",
					"songId", songID, "url", song.LyricRemoteURL, "error", err)
			} else if payload.Lyric != "" {
				song.Lyric = payload.MarshalString()
				song.LyricSource = models.LyricSourceEmbedded
				song.LyricRemoteURL = ""
			}
		}

		status := WriteCacheSongTags(destPath, song, d.downloadClient)
		slog.Debug("download: metadata embed", "songId", songID, "status", status)
	}

	// 写库与转码使用各自的独立预算：转码超时后原格式文件已经写出，若复用同一个
	// 已到期的 context，Update 会失败并留下「文件在音乐库、曲库仍是 remote」的
	// 不一致状态。写库失败时删除本次写出的文件，保证文件与记录原子一致。
	persistCtx := ctx
	if opts.AutoDownload {
		var cancel context.CancelFunc
		persistCtx, cancel = context.WithTimeout(context.WithoutCancel(ctx), autoDownloadPersistTimeout)
		defer cancel()
	}
	if err := d.commitDownload(persistCtx, song, destPath); err != nil {
		return nil, err
	}

	return &SongDownloadResult{
		Path:   destPath,
		Status: "ok",
	}, nil
}

// commitDownload 把下载结果写回曲库（type=local + 目标路径）。
// 写库失败时删除本次写出的文件，避免文件已落盘但曲库仍是 remote。
func (d *SongDownloader) commitDownload(ctx context.Context, song *models.Song, destPath string) error {
	song.Type = models.TypeLocal
	song.FilePath = destPath
	song.URL = ""
	song.SourceData = ""
	song.CachePath = ""
	song.BypassCache = false
	if err := d.songService.Update(ctx, song); err != nil {
		if rmErr := os.Remove(destPath); rmErr != nil && !os.IsNotExist(rmErr) {
			slog.Warn("download: remove file after db update failed",
				"songId", song.ID, "path", destPath, "error", rmErr)
		}
		return fmt.Errorf("update song: %w", err)
	}
	return nil
}

// resolveTargetDir 解析目标目录并验证安全性。
func (d *SongDownloader) resolveTargetDir(targetDir string) (string, error) {
	musicPath := ""
	if d.getMusicPath != nil {
		musicPath = d.getMusicPath()
	}

	if targetDir == "" {
		if musicPath == "" {
			return "", errors.New("music_path not configured and no target_dir specified")
		}
		return musicPath, nil
	}

	absTarget, err := filepath.Abs(targetDir)
	if err != nil {
		return "", fmt.Errorf("invalid target dir: %w", err)
	}

	if musicPath != "" {
		absMusicPath, _ := filepath.Abs(musicPath)
		if !strings.HasPrefix(absTarget+string(filepath.Separator), absMusicPath+string(filepath.Separator)) &&
			absTarget != absMusicPath {
			return "", fmt.Errorf("target_dir must be under music_path (%s)", absMusicPath)
		}
	}

	return absTarget, nil
}

// downloadAcquireTimeout 是下载路径「获取音频」整体预算,仅作极端情况的总时长兜底。
// 主要意义是给 music/url 解析腾出等待空间——issue #265 里解析走 ytdlp 插件唯一 worker，
// 与导入探测撞车时会排队；bridge 用的是无 deadline 的 background ctx，若不显式放宽，
// InvokeHTTP 会落到调度器默认 30s 而被判死。
//
// 音频拉取本身的防线是 StallReader 停滞检测(持续推进即不掐),而非固定总超时;
// 故此处放得很宽(30min),避免慢速梯子下的大文件在下载完成前被整体预算掐断。(issue #265)
const downloadAcquireTimeout = 30 * time.Minute

// autoDownloadTranscodeTimeout 自动下载转码的独立预算。
// 缓存完成回调只给 60s，大文件转码与转码排队经常超出；使用脱离回调期限的预算，
// 让转码超时后仍能为原格式回退和写库保留时间。
var autoDownloadTranscodeTimeout = 15 * time.Minute

// autoDownloadPersistTimeout 自动下载写库的独立预算，和转码预算分离，
// 避免转码超时后文件已写出、写库却因 context 到期而失败。
const autoDownloadPersistTimeout = 30 * time.Second

// acquireAudio 获取音频文件路径（缓存命中或同步下载）。
func (d *SongDownloader) acquireAudio(ctx context.Context, song *models.Song) (string, error) {
	if p, ok := d.cacheService.FindCachedFileBySong(song); ok {
		return p, nil
	}
	ctx, cancel := context.WithTimeout(ctx, downloadAcquireTimeout)
	defer cancel()
	if song.BypassCache {
		path, err := d.cacheService.FetchUncachedSong(ctx, song, 0)
		if err != nil {
			return "", err
		}
		if err := d.cacheService.validateAudioFile(ctx, song, path, false); err != nil {
			_ = os.Remove(path)
			return "", err
		}
		return path, nil
	}
	return d.cacheService.Get(ctx, song)
}

// SetAutoDownloadConfig 设置自动下载配置（由插件通过 bridge API 调用）。
func (d *SongDownloader) SetAutoDownloadConfig(config *AutoDownloadConfig) {
	d.autoDownloadMu.Lock()
	defer d.autoDownloadMu.Unlock()
	d.autoDownloadConfig = config
	slog.Info("auto-download config updated", "enabled", config.Enabled,
		"pathTemplate", config.PathTemplate, "embedMetadata", config.EmbedMetadata)
}

// GetAutoDownloadConfig 获取当前自动下载配置。
func (d *SongDownloader) GetAutoDownloadConfig() AutoDownloadConfig {
	d.autoDownloadMu.RLock()
	defer d.autoDownloadMu.RUnlock()
	if d.autoDownloadConfig == nil {
		return AutoDownloadConfig{}
	}
	return *d.autoDownloadConfig
}

// TryAutoDownload 在缓存完成后尝试自动下载（由 onCacheComplete 回调调用）。
// 仅当自动下载已开启且歌曲来自插件源时才执行。
func (d *SongDownloader) TryAutoDownload(ctx context.Context, song *models.Song) {
	config := d.GetAutoDownloadConfig()
	if !config.Enabled {
		return
	}
	if song.PluginEntryPath == "" {
		return
	}
	if song.Type != models.TypeRemote {
		return
	}

	// 规则匹配放到 Download 内、读取最新歌曲记录之后：缓存完成时的元数据回填
	// 可能刚刚补写 song.Format，调用方手里的 song 仍是回填前快照。
	result, err := d.Download(ctx, song.ID, SongDownloadOptions{
		PathTemplate:  config.PathTemplate,
		EmbedMetadata: config.EmbedMetadata,
		AutoDownload:  true,
	})
	if err != nil {
		slog.Warn("auto-download failed", "songID", song.ID, "title", song.Title, "error", err)
		return
	}
	slog.Info("auto-download completed", "songID", song.ID, "title", song.Title, "path", result.Path)
}

// copyDownloadFile atomically claims a distinct library path for each download.
func copyDownloadFile(src, dst string) (string, error) {
	in, err := os.Open(src)
	if err != nil {
		return "", err
	}
	defer in.Close()

	ext := filepath.Ext(dst)
	base := strings.TrimSuffix(dst, ext)
	candidate := dst
	for n := 2; ; n++ {
		err := fileutil.CopyReaderExclusive(in, candidate, 0666)
		if err == nil {
			return candidate, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return "", err
		}
		candidate = fmt.Sprintf("%s (%d)%s", base, n, ext)
	}
}
