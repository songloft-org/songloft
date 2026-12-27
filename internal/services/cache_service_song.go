package services

import (
	"bufio"
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"songloft/internal/fileutil"
	"songloft/internal/httputil"
	"songloft/internal/models"
	"songloft/internal/services/source"

	"github.com/hanxi/tag"
)

// CacheSongFetcher 抽象 SourceOrchestrator,由 app.go 注入。
// 解耦 cache_service 与 source 包的具体类型,便于后续替换或单测 mock。
type CacheSongFetcher interface {
	Fetch(ctx context.Context, song *source.SongInfo, mode source.FetchMode) (*source.FetchResult, error)
	ResolveURL(ctx context.Context, song *source.SongInfo) (*source.ResolvedURL, error)
}

// songCacheDownload 标识全量下载是否复用了播放请求已解析的 URL。
type songCacheDownload struct {
	inflightDownload
	supplemental bool
}

type songMediaVersion struct {
	id, revision int64
}

// 全局唯一(per process)的转码状态。
type songCacheState struct {
	transcodeInflightMu sync.Mutex
	transcodeInflight   map[string]*inflightDownload // "tc_{songID}_{format}" → 同步等待 channel
}

var (
	songStateOnce sync.Once
	songState     *songCacheState
)

func getSongState() *songCacheState {
	songStateOnce.Do(func() {
		songState = &songCacheState{
			transcodeInflight: make(map[string]*inflightDownload),
		}
	})
	return songState
}

// SetOrchestrator 注入下载编排器,使 CacheService 能在 cache miss 时拉取音频。
// 不强制要求 —— 未注入时 Get 会返回 ErrNoOrchestrator(用于一些纯本地化测试)。
func (c *CacheService) SetOrchestrator(o CacheSongFetcher) {
	c.orchestrator = o
}

// ErrNoOrchestrator orchestrator 未注入
var ErrNoOrchestrator = errors.New("source orchestrator not configured")

// getCachePath 计算 song 对应的缓存文件路径(不含扩展名,扩展名由命中 / 写入时确定)。
//
// 布局:cache_dir/<id/100%1000>/<id/10000%100>/<id>.<key>
//
//	例如 id=1234, key="subsonic_srv1_550109760" → cache_dir/12/0/1234.subsonic_srv1_550109760
//
// key 用于绑定"该文件属于哪首具体的歌"(取自 plugin_entry_path + dedup_key 或 URL md5),
// 防止跨 DB 重建后旧 cache 与新 song.ID 偶然碰撞被误命中。key 为空时退化为旧形态
// `<id>`,只用于 EvictSong 这类不需要严格匹配的场景。
func (c *CacheService) getCachePath(songID int64, key string) (dir string, base string) {
	first := songID / 100 % 1000   // 第一层目录
	second := songID / 10000 % 100 // 第二层目录,大致使每个目录文件数可控
	dir = filepath.Join(c.getCacheDir(), strconv.FormatInt(first, 10), strconv.FormatInt(second, 10))
	idStr := strconv.FormatInt(songID, 10)
	if key == "" {
		base = idStr
	} else {
		base = idStr + "." + key
	}
	return dir, base
}

// cacheKeyOf 计算 song 的 cache 指纹 key。
//   - 插件来源(有 plugin_entry_path + dedup_key):key = sanitize(plugin + "_" + dedup_key)
//   - 纯外链(仅 URL):key = "u" + md5(URL)[:12]
//   - 都没有:返回 "",调用方应避免走 cache 路径
func cacheKeyOf(song *models.Song) string {
	if song == nil {
		return ""
	}
	var key string
	switch {
	case song.PluginEntryPath != "" && song.DedupKey != "":
		key = sanitizeCacheKey(song.PluginEntryPath + "_" + song.DedupKey)
	case song.URL != "":
		sum := md5.Sum([]byte(song.URL))
		key = "u" + hex.EncodeToString(sum[:])[:12]
	}
	if song.MediaRevision != 0 && key != "" {
		key = fmt.Sprintf("v%d_%s", song.MediaRevision, key)
	}
	return key
}

// sanitizeCacheKey 过滤文件名不安全字符,把非 [a-zA-Z0-9._-] 一律替换为 _。
// 截断到 64 字节,避免极端长 dedup_key 撞 filesystem 上限。
func sanitizeCacheKey(s string) string {
	const maxLen = 64
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9',
			r >= 'a' && r <= 'z',
			r >= 'A' && r <= 'Z',
			r == '.', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteRune('_')
		}
	}
	out := b.String()
	if len(out) > maxLen {
		out = out[:maxLen]
	}
	return out
}

// FindCachedFileBySong 查找歌曲的缓存文件。
// 优先从 song.CachePath（DB 存储的路径）查找；fallback 到旧格式哈希分桶目录。
// 命中须通过 source_validation；无效文件连同转码衍生文件淘汰并清理 cache_path。
func (c *CacheService) FindCachedFileBySong(song *models.Song) (string, bool) {
	ctx := c.shutdownCtx
	if ctx == nil {
		ctx = context.Background()
	}
	return c.findValidatedCache(ctx, song)
}

func (c *CacheService) findCachedFileBySong(song *models.Song) (string, bool) {
	if song == nil || song.BypassCache {
		return "", false
	}

	// 优先：DB 中记录的结构化缓存路径
	if song.CachePath != "" {
		if _, err := os.Stat(song.CachePath); err == nil {
			return song.CachePath, true
		}
		// 文件不存在，惰性清理
		if c.clearCachePath != nil {
			_ = c.clearCachePath(context.Background(), song.ID, song.CachePath)
		}
	}

	// fallback：旧格式哈希分桶（兼容升级期间的旧缓存文件）
	key := cacheKeyOf(song)
	if key == "" {
		return "", false
	}
	dir, base := c.getCachePath(song.ID, key)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", false
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasPrefix(name, base) || strings.HasSuffix(name, ".tmp") {
			continue
		}
		// 派生文件必须通过指定格式、码率等参数的转码缓存查找来匹配。
		if strings.HasPrefix(name, base+transcodeCacheMarker) {
			continue
		}
		if name == base || (len(name) > len(base) && name[len(base)] == '.') {
			p := filepath.Join(dir, name)
			return p, true
		}
	}
	return "", false
}

// EvictSong 删除指定歌曲的所有缓存文件。
// 先从 cachePath (DB 存储的结构化路径) 删除，再 fallback 到旧格式哈希分桶清理。
func (c *CacheService) EvictSong(songID int64, cachePath string) error {
	return c.evictSongFiles(songID, cachePath, "")
}

func (c *CacheService) evictSongFiles(songID int64, cachePath, key string) error {
	// 新格式：从 DB cache_path 删除
	if cachePath != "" {
		if err := c.removeCachedFile(cachePath); err != nil && !os.IsNotExist(err) {
			slog.Warn("cache: remove structured file failed", "path", cachePath, "error", err)
		}
		cleanEmptyParentDirs(filepath.Dir(cachePath), c.getCacheDir())
		if c.clearCachePath != nil {
			_ = c.clearCachePath(context.Background(), songID, cachePath)
		}
	}

	// 旧格式 fallback
	dir, base := c.getCachePath(songID, key)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasPrefix(name, base) {
			continue
		}
		if name == base || (len(name) > len(base) && name[len(base)] == '.') {
			if err := c.removeCachedFile(filepath.Join(dir, name)); err != nil && !os.IsNotExist(err) {
				slog.Warn("cache: remove file failed", "path", name, "error", err)
			}
		}
	}
	return nil
}

// Get 是 cache handler 的统一入口:
//   - 命中本地缓存 → 校验通过后返回路径；无效缓存淘汰后重新拉取
//   - 未命中且 song 为插件来源 → 调 Orchestrator(Strict) 拉到临时文件 → 移入缓存目录 → 返回
//   - 未命中且 song 为纯外链 → 简化下载路径(httpClient.Get)
//   - 同 song.ID 的并发请求通过 inflight 去重
//
// 严格模式(ModeStrict)保证 cache HTTP 路径不被长 fallback 阻塞;失败时调用方应触发
// Orchestrator.AsyncReassign 在后台静默切源。
func (c *CacheService) Get(ctx context.Context, song *models.Song) (string, error) {
	if song == nil {
		return "", errors.New("song is nil")
	}
	if song.BypassCache {
		return "", errors.New("song bypasses the media cache")
	}

	version := songMediaVersion{song.ID, song.MediaRevision}
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		dl, started := c.startSongDownload(version, false)
		if started {
			defer c.finishSongDownload(version, dl)
			path, err := c.getOrDownloadSong(ctx, song)
			dl.err = err
			return path, err
		}

		select {
		case <-dl.done:
		case <-ctx.Done():
			return "", ctx.Err()
		}

		// 补缓存沿用音箱请求已解析的 URL，可能已经过期。重新进入 Get 的缓存
		// 检查，仍未命中时用常规流程解析音源，保留获取新地址和重试的机会。
		if dl.supplemental {
			continue
		}
		if dl.err != nil {
			if errors.Is(dl.err, context.Canceled) || errors.Is(dl.err, context.DeadlineExceeded) {
				// 首请求被自己的 ctx 取消，不算"真错误"，本等待者重新尝试占位下载
				slog.Debug("cache inflight: prior request canceled, retrying as new downloader",
					"songId", song.ID, "err", dl.err)
				continue
			}
			return "", dl.err
		}
		// 首请求成功，去 cache 取
		if p, ok := c.findValidatedCache(ctx, song); ok {
			return p, nil
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		return "", fmt.Errorf("cache file not found after wait")
	}
}

func (c *CacheService) startSongDownload(version songMediaVersion, supplemental bool) (*songCacheDownload, bool) {
	task := &songCacheDownload{
		inflightDownload: inflightDownload{done: make(chan struct{})},
		supplemental:     supplemental,
	}
	current, loaded := c.songDownloads.LoadOrStore(version, task)
	return current.(*songCacheDownload), !loaded
}

func (c *CacheService) finishSongDownload(version songMediaVersion, task *songCacheDownload) {
	c.songDownloads.Delete(version)
	close(task.done)
}

func (c *CacheService) getOrDownloadSong(ctx context.Context, song *models.Song) (string, error) {
	if path, ok := c.findValidatedCache(ctx, song); ok {
		return path, nil
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}

	var tmpPath, ext string
	switch {
	case song.IsPluginSourced():
		if c.orchestrator == nil {
			return "", ErrNoOrchestrator
		}
		res, err := c.orchestrator.Fetch(ctx, songInfoOf(song), source.ModeStrict)
		if err != nil {
			return "", err
		}
		tmpPath = res.TempPath
		ext = extensionFromFormat(res.Info)
	case song.URL != "":
		// 纯外链:简化下载,无 fallback
		var err error
		tmpPath, ext, err = c.downloadExternalToTemp(ctx, song.URL, nil)
		if err != nil {
			return "", err
		}
	default:
		return "", errors.New("song has no playable source")
	}

	finalPath, err := c.moveToCache(ctx, song, tmpPath, ext)
	if err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	// 触发 LRU 淘汰
	go c.EvictLRU()
	return finalPath, nil
}

// moveToCache 统一执行 source_validation，再把临时文件移入缓存，返回最终路径。
func (c *CacheService) moveToCache(ctx context.Context, song *models.Song, tmpPath, ext string) (string, error) {
	if err := c.validateAudioFile(ctx, song, tmpPath, false); err != nil {
		c.reportInvalidAudio(song, err)
		return "", err
	}
	key := cacheKeyOf(song)
	dir, base := c.getCachePath(song.ID, key)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", fmt.Errorf("mkdir cache dir: %w", err)
	}
	finalPath := filepath.Join(dir, base+ext)
	if _, err := os.Stat(finalPath); err == nil {
		_ = os.Remove(finalPath)
	}
	if err := fileutil.MoveFile(tmpPath, finalPath); err != nil {
		return "", fmt.Errorf("move to cache: %w", err)
	}
	c.touchLRUCache(finalPath)
	return finalPath, nil
}

// EnsureCachedFormat 对已落盘的基础缓存文件按配置的「缓存转码格式」原地转码。
//   - 未配置格式 / 缺 ffmpeg / 源已是目标格式且无码率要求 → 原样返回 cachedPath（保留原格式）
//   - 需要转码 → runFFmpeg 转到临时文件 → moveToCache 覆盖为 {id}.{key}.{fmt} → 删除原码 → 返回新路径
//   - 转码失败 → 仅告警并返回原 cachedPath（优雅降级，等同未开启该功能）
//
// 仅供播放侧缓存产出点调用（FinalizeCache 与 prefetch 预热），不影响 songs.download
// 的显式格式处理。srcFmt 直接取文件真实扩展名，比可能过期的 song.Format 可靠。
func (c *CacheService) EnsureCachedFormat(ctx context.Context, song *models.Song, cachedPath string) string {
	if song == nil || cachedPath == "" {
		return cachedPath
	}
	fmtName, bitrate := c.cacheTranscodeSettings()
	if fmtName == "" || c.getFFmpegPath() == "" {
		return cachedPath
	}
	srcFmt := NormalizeFormat(strings.TrimPrefix(filepath.Ext(cachedPath), "."))
	if !NeedsTranscode(srcFmt, fmtName) && bitrate <= 0 {
		// 防御：扩展名与目标一致但文件内容实际不匹配（如 WebM 被错误地存为 .mp3）。
		// 检查文件头 magic bytes，不匹配时仍走转码修正。
		if !matchesFormatMagic(cachedPath, srcFmt) {
			slog.Info("cache format mismatch detected, will re-transcode",
				"songId", song.ID, "ext", srcFmt, "path", cachedPath)
		} else {
			return cachedPath
		}
	}

	// 兜底转码超时：调用方 ctx（FinalizeCache / prefetch 预热）多为 context.Background()
	// 派生、无 deadline，若 ffmpeg 卡死会永久占用 transcodeSem（size=1）阻塞后续所有转码。
	tctx, cancel := context.WithTimeout(ctx, cacheTranscodeTimeout)
	defer cancel()

	dir := filepath.Dir(cachedPath)
	tmp, err := os.CreateTemp(dir, "cachetc-*.tmp")
	if err != nil {
		slog.Warn("cache transcode: create temp failed", "songId", song.ID, "error", err)
		return cachedPath
	}
	tmpPath := tmp.Name()
	tmp.Close()

	if err := c.runFFmpeg(tctx, cachedPath, tmpPath, song, fmtName, bitrate, -1, false); err != nil {
		slog.Warn("cache transcode failed, keeping original format",
			"songId", song.ID, "format", fmtName, "bitrate", bitrate, "srcPath", cachedPath, "error", err)
		os.Remove(tmpPath)
		return cachedPath
	}

	newPath, err := c.moveToCache(ctx, song, tmpPath, "."+fmtName)
	if err != nil {
		slog.Warn("cache transcode: move failed, keeping original format", "songId", song.ID, "error", err)
		os.Remove(tmpPath)
		return cachedPath
	}
	// 删除原码基础缓存（newPath 与 cachedPath 扩展名不同则为两个文件；相同则 moveToCache 已覆盖）
	if newPath != cachedPath {
		if err := c.removeCachedFile(cachedPath); err != nil && !os.IsNotExist(err) {
			slog.Warn("cache transcode: remove original failed", "songId", song.ID, "path", cachedPath, "error", err)
		}
	}
	slog.Info("cache transcoded", "songId", song.ID, "format", fmtName, "bitrate", bitrate, "path", newPath)
	return newPath
}

// FinalizeCache 校验临时文件后移入结构化缓存目录并写入元数据。
// 由流式代理完成回调在 goroutine 中调用；失败返回分类错误并清理临时文件。
func (c *CacheService) FinalizeCache(ctx context.Context, song *models.Song, tmpPath, ext string) error {
	defer func() {
		if _, err := os.Stat(tmpPath); err == nil {
			os.Remove(tmpPath)
		}
	}()

	if song == nil {
		return errors.New("song is nil")
	}
	if song.BypassCache {
		return nil
	}
	finalPath, err := c.moveToCache(ctx, song, tmpPath, ext)
	if err != nil {
		slog.Warn("finalize cache: move failed", "songId", song.ID, "error", err)
		return err
	}

	// 按配置的缓存转码格式统一落盘格式（如 mp3），失败时保留原码。
	finalPath = c.EnsureCachedFormat(ctx, song, finalPath)

	if c.updateCachePath != nil {
		updated, err := c.updateCachePath(ctx, song.ID, song.MediaRevision, finalPath)
		if err != nil {
			slog.Warn("finalize cache: update cache_path failed", "songId", song.ID, "error", err)
		} else if !updated {
			_ = c.removeCachedFile(finalPath)
			return nil
		}
	}

	if c.onCacheComplete != nil {
		songCopy := *song
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			c.onCacheComplete(ctx, &songCopy, finalPath)
		}()
	}

	c.EvictLRU()
	return nil
}

// AsyncDownloadAndCache 在流式播放后补齐缓存。预取或另一条流已经在下载时直接返回。
func (c *CacheService) AsyncDownloadAndCache(ctx context.Context, song *models.Song, url string, headers map[string]string) {
	if song == nil || song.BypassCache {
		return
	}
	version := songMediaVersion{song.ID, song.MediaRevision}
	task, started := c.startSongDownload(version, true)
	if !started {
		return
	}
	defer c.finishSongDownload(version, task)
	// 206 请求可能在预取完成前启动、完成后才尝试补缓存。
	if _, ok := c.findValidatedCache(ctx, song); ok || ctx.Err() != nil {
		return
	}

	tmpPath, ext, err := c.downloadExternalToTemp(ctx, url, headers)
	if err != nil {
		slog.Warn("async cache download failed", "songId", song.ID, "error", err)
		return
	}
	c.FinalizeCache(ctx, song, tmpPath, ext)
}

// ResolveURL 解析插件歌曲的可下载音频 URL（不下载）。
func (c *CacheService) ResolveURL(ctx context.Context, song *models.Song) (*source.ResolvedURL, error) {
	if c.orchestrator == nil {
		return nil, ErrNoOrchestrator
	}
	return c.orchestrator.ResolveURL(ctx, songInfoOf(song))
}

// externalDownloadStallTimeout 纯外链下载的停滞空闲超时:连续该时长读不到字节才判死。
// 不限制总时长,慢但持续的下载不会被误掐。(issue #265)
const externalDownloadStallTimeout = 120 * time.Second

// cacheTranscodeTimeout 缓存落盘转码（EnsureCachedFormat）的兜底总超时。
// 调用方 ctx 多为 Background 派生、无 deadline，此处限制单次 ffmpeg 转码总时长，
// 防坏源/卡死的 ffmpeg 永久占用 transcodeSem（size=1）。比播放路径的 10min 略宽松，
// 因缓存转码常在后台处理较大的完整文件。
const cacheTranscodeTimeout = 15 * time.Minute

// FetchUncachedSong downloads one representation for a single operation.
// The caller owns the temporary file and removes it after serving or copying it.
func (c *CacheService) FetchUncachedSong(ctx context.Context, song *models.Song, maxBytes int64) (string, error) {
	dlCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	resp, err := c.requestUncachedMedia(dlCtx, song, http.MethodGet, "")
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("source returned HTTP %d", resp.StatusCode)
	}
	if maxBytes > 0 && resp.ContentLength > maxBytes {
		return "", ErrPlaybackMediaTooLarge
	}

	ext := GetExtFromContentType(resp.Header.Get("Content-Type"))
	f, err := os.CreateTemp("", "songloft-uncached-*"+ext)
	if err != nil {
		return "", err
	}
	body := httputil.NewStallReader(resp.Body, cancel, externalDownloadStallTimeout)
	defer body.Stop()
	var input io.Reader = body
	if maxBytes > 0 {
		input = io.LimitReader(input, maxBytes+1)
	}
	size, copyErr := io.Copy(f, input)
	closeErr := f.Close()
	if err := errors.Join(copyErr, closeErr); err != nil {
		_ = os.Remove(f.Name())
		return "", err
	}
	if maxBytes > 0 && size > maxBytes {
		_ = os.Remove(f.Name())
		return "", ErrPlaybackMediaTooLarge
	}
	if size < MinAudioSize {
		_ = os.Remove(f.Name())
		return "", fmt.Errorf("downloaded too small: %d", size)
	}
	return f.Name(), nil
}

func (c *CacheService) requestUncachedMedia(ctx context.Context, song *models.Song, method, byteRange string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, song.URL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Cache-Control", "no-cache")
	if byteRange != "" {
		req.Header.Set("Range", byteRange)
	}
	httputil.ApplyBasicAuthFromURL(req)
	return c.downloadClient.Do(req)
}

// downloadExternalToTemp 分块下载到临时文件；完整性校验统一在 moveToCache 执行。
// 因为纯外链没有"插件源"概念,Orchestrator 也无能为力。
// 分块下载绕过 YouTube googlevideo 等 CDN 对单连接顺序读的限速(issue #305);此路径也用于
// 播放时 206 触发的后台全量缓存(AsyncDownloadAndCache),否则慢网下缓存一首歌要数分钟。
// 核心逻辑见 httputil.ChunkedDownload。
func (c *CacheService) downloadExternalToTemp(ctx context.Context, url string, headers map[string]string) (string, string, error) {
	return c.downloadWithOutput(ctx, url, headers, nil, nil)
}

// CachePlaybackSource keeps the original bytes while optionally feeding a live encoder.
func (c *CacheService) CachePlaybackSource(ctx context.Context, song *models.Song, url string, headers map[string]string, out io.Writer, onSize func(int64)) error {
	path, ext, err := c.downloadWithOutput(ctx, url, headers, out, onSize)
	if err != nil {
		return err
	}
	return c.FinalizeCache(context.WithoutCancel(ctx), song, path, ext)
}

func (c *CacheService) downloadWithOutput(ctx context.Context, url string, headers map[string]string, out io.Writer, onSize func(int64)) (string, string, error) {
	// 先建临时文件(扩展名待首个响应头确定后由 rename 语义无关,直接用无扩展名临时文件承载)。
	tmp, err := os.CreateTemp("", "songloft-extdl-*")
	if err != nil {
		return "", "", fmt.Errorf("create temp: %w", err)
	}
	tmpPath := tmp.Name()

	var dst io.Writer = tmp
	if out != nil {
		dst = io.MultiWriter(tmp, out)
	}
	written, firstHeader, dlErr := httputil.ChunkedDownloadWithSize(ctx, c.downloadClient, url, headers, externalDownloadStallTimeout, dst, onSize)
	closeErr := tmp.Close()
	if dlErr != nil {
		_ = os.Remove(tmpPath)
		return "", "", dlErr
	}
	if closeErr != nil {
		_ = os.Remove(tmpPath)
		return "", "", fmt.Errorf("close temp: %w", closeErr)
	}
	if written < MinAudioSize {
		_ = os.Remove(tmpPath)
		return "", "", fmt.Errorf("downloaded too small: %d", written)
	}

	ext := ""
	if firstHeader != nil {
		ext = GetExtFromContentType(firstHeader.Get("Content-Type"))
	}
	return tmpPath, ext, nil
}

// songInfoOf 把 models.Song 投影成 source.SongInfo(避免 source 包依赖 models)
func songInfoOf(s *models.Song) *source.SongInfo {
	if s == nil {
		return nil
	}
	return &source.SongInfo{
		ID:              s.ID,
		Title:           s.Title,
		Artist:          s.Artist,
		Album:           s.Album,
		Duration:        s.Duration,
		PluginEntryPath: s.PluginEntryPath,
		SourceData:      s.SourceData,
	}
}

// ProbeMP3 checks the first Layer III frame without consuming the stream.
// ID3 can precede other codecs, so the tag alone is insufficient. Large tags
// are left to the seekable file probe instead of buffering unbounded artwork.
func ProbeMP3(r *bufio.Reader) (bool, error) {
	b, err := r.Peek(10)
	if err != nil {
		return false, err
	}
	if string(b[:3]) == "ID3" {
		size := 0
		for _, v := range b[6:10] {
			if v >= 128 {
				return false, nil
			}
			size = size*128 + int(v)
		}
		offset := 10 + size
		if b[3] == 4 && b[5]&0x10 != 0 {
			offset += 10
		}
		b, err = r.Peek(offset + 4)
		if err != nil {
			return false, err
		}
		b = b[offset:]
	}
	// MPEG sync, valid version, Layer III, bitrate and sample rate.
	return b[0] == 0xff && b[1]&0xe6 == 0xe2 && b[1]&0x18 != 0x08 && b[2]&0xf0 != 0xf0 && b[2]&0x0c != 0x0c, nil
}

// matchesFormatMagic 检查文件实际格式是否与声称的扩展名一致。
// MP3 与首播共用帧头判断，其他格式和超长 ID3 标签交给 pkg/tag。
func matchesFormatMagic(path, format string) bool {
	f, err := os.Open(path)
	if err != nil {
		return true
	}
	defer f.Close()
	if NormalizeFormat(format) == "mp3" {
		if ok, err := ProbeMP3(bufio.NewReaderSize(f, 64<<10)); err == nil {
			return ok
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return false
		}
	}
	m, err := tag.ReadFrom(f)
	if err != nil {
		// tag 库无法识别 → 文件不是任何已知音频格式，与声称的格式不符
		return false
	}
	detected := NormalizeFormat(string(m.FileType()))
	return detected == NormalizeFormat(format)
}

// extensionFromFormat 把 AudioInfoCopy 的格式字段映射回扩展名。
// 留空时由调用方根据 Content-Type 兜底。
func extensionFromFormat(info *source.AudioInfoCopy) string {
	if info != nil && info.Format != "" {
		return "." + info.Format
	}
	return ".mp3"
}

// 编译期断言
var _ = slog.Info
