package handlers

import (
	"bufio"
	"bytes"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	// 注册常见封面格式的解码器（jpeg 已随 image/jpeg 注册，这里补 png/gif）。
	_ "image/gif"
	_ "image/png"

	"golang.org/x/image/draw"
	"songloft/internal/httputil"
	"songloft/internal/services"
)

// coverThumbMaxWidth 是 ?w= 允许的最大目标宽度（物理像素）。
// 超大值会退化成"按原图服务"，避免被恶意放大耗 CPU/内存。封面显示场景 1024 足够。
const coverThumbMaxWidth = 1024

// coverThumbJPEGQuality 缩略图 JPEG 编码质量。封面为装饰性小图，85 在体积/画质间平衡。
const coverThumbJPEGQuality = 85

// coverThumbSem 限制并发缩略图解码+缩放操作数。每个操作需将原图全尺寸解码为 RGBA
// （如 3000×3000 = 36MB），不限并发在弱设备上会 OOM（songloft-org/songloft#389）。
var coverThumbSem = make(chan struct{}, coverThumbWorkers())

const invalidCoverReference = "封面地址不能指向本服务的歌曲或歌单封面接口"

const (
	remoteCoverFailureTTL   = 30 * time.Second
	remoteCoverFailureLimit = 1024
)

var (
	localCoverEndpoint  = regexp.MustCompile(`^/api/v1/(?:songs|playlists)/[+-]?[0-9]+/cover$`)
	remoteCoverSlots    = make(chan struct{}, 32)
	remoteCoverFailures = coverFailureCache{entries: make(map[[sha256.Size]byte]coverFailure)}
)

type coverFailure struct {
	status  int
	expires time.Time
}

type coverFailureCache struct {
	mu      sync.Mutex
	entries map[[sha256.Size]byte]coverFailure
}

func (c *coverFailureCache) status(key [sha256.Size]byte, now time.Time) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	failure, ok := c.entries[key]
	if ok && now.Before(failure.expires) {
		return failure.status
	}
	delete(c.entries, key)
	return 0
}

func (c *coverFailureCache) remember(key [sha256.Size]byte, status int, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.entries[key]; !exists && len(c.entries) >= remoteCoverFailureLimit {
		var oldestKey [sha256.Size]byte
		var oldest time.Time
		for k, failure := range c.entries {
			if oldest.IsZero() || failure.expires.Before(oldest) {
				oldestKey, oldest = k, failure.expires
			}
		}
		delete(c.entries, oldestKey)
	}
	c.entries[key] = coverFailure{status: status, expires: now.Add(remoteCoverFailureTTL)}
}

func referencesLocalCover(r *http.Request, resolver *services.InternalURLResolver, rawURL string) bool {
	target, err := url.Parse(rawURL)
	return err == nil && isLocalCoverEndpoint(r, resolver, target)
}

func isLocalCoverEndpoint(r *http.Request, resolver *services.InternalURLResolver, target *url.URL) bool {
	cleanPath := path.Clean(target.Path)
	if !localCoverEndpoint.MatchString(cleanPath) && !localCoverEndpoint.MatchString(resolver.WithoutBasePath(cleanPath)) {
		return false
	}
	if target.Host == "" || resolver.TargetsInternalListener(target) {
		return true
	}
	// Proxies may terminate TLS before forwarding the original Host to this app.
	defaultPort := ":80"
	if target.Scheme == "https" {
		defaultPort = ":443"
	}
	return strings.EqualFold(strings.TrimSuffix(target.Host, defaultPort), strings.TrimSuffix(r.Host, defaultPort))
}

func acceptCoverResponse(resp *http.Response) bool {
	// 封面代理只发起无条件 GET，304 没有可用于验证或回写的图片。
	if resp.StatusCode != http.StatusOK || resp.ContentLength == 0 {
		return false
	}
	reader := bufio.NewReader(resp.Body)
	prefix, err := reader.Peek(512)
	if len(prefix) == 0 || (err != nil && err != io.EOF) {
		return false
	}
	detected := http.DetectContentType(prefix)
	if !strings.HasPrefix(detected, "image/") {
		// net/http 尚未识别 AVIF、HEIF 的文件类型标记。
		if len(prefix) < 12 || string(prefix[4:8]) != "ftyp" {
			return false
		}
		switch string(prefix[8:12]) {
		case "avif", "avis":
			detected = "image/avif"
		case "heic", "heix", "hevc", "hevx":
			detected = "image/heic"
		case "mif1", "msf1":
			detected = "image/heif"
		default:
			return false
		}
	}
	resp.Header.Set("Content-Type", detected)
	resp.Body = io.NopCloser(reader) // tryServeRemoteResource 已 defer 关闭原始响应体。
	return true
}

func proxyRemoteCover(w http.ResponseWriter, r *http.Request, resolver *services.InternalURLResolver, rawURL string, allowFallback bool) bool {
	served, _ := tryRemoteCover(w, r, resolver, rawURL, allowFallback)
	return served
}

type coverFetchFailure int

const (
	coverUnavailable coverFetchFailure = iota
	coverBusy
	coverMissing
)

func tryRemoteCover(w http.ResponseWriter, r *http.Request, resolver *services.InternalURLResolver, rawURL string, allowFallback bool) (served bool, failure coverFetchFailure) {
	if referencesLocalCover(r, resolver, rawURL) {
		if !allowFallback {
			respondError(w, http.StatusNotFound, "封面不存在", nil)
		}
		return false, coverUnavailable
	}
	resolvedURL := resolver.Resolve(rawURL)
	key := sha256.Sum256([]byte(resolvedURL + "\x00" + r.Header.Get("Accept") + "\x00" + httputil.GetGlobalProxy()))
	if status := remoteCoverFailures.status(key, time.Now()); status != 0 {
		if !allowFallback {
			respondError(w, status, "cover fetch failed", nil)
		}
		return false, coverUnavailable
	}
	// Do not queue a fetch while holding an outer cover request open. A proxy
	// alias we cannot recognize can otherwise make requests wait on one another.
	select {
	case remoteCoverSlots <- struct{}{}:
		defer func() { <-remoteCoverSlots }()
	default:
		if !allowFallback {
			respondError(w, http.StatusServiceUnavailable, "封面请求繁忙", nil)
		}
		return false, coverBusy
	}
	served = tryServeRemoteResource(w, requestWithoutCoverRange(r), resolvedURL, RemoteResourceOptions{
		AllowFallback: allowFallback,
		AcceptResponse: func(resp *http.Response) bool {
			// 只将原站实际返回的缺失状态作为写回依据。缓存的 404 也可能来自连接失败。
			if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone {
				failure = coverMissing
			}
			return acceptCoverResponse(resp)
		},
		Timeout:      songCoverProxyTimeout,
		ErrorStatus:  http.StatusNotFound,
		ErrorMessage: "cover fetch failed",
		RejectURL:    func(target *url.URL) bool { return isLocalCoverEndpoint(r, resolver, target) },
		OnFailure:    func(status int) { remoteCoverFailures.remember(key, status, time.Now()) },
	})
	return served, failure
}

func coverThumbWorkers() int {
	n := runtime.GOMAXPROCS(0) / 2
	if n < 1 {
		return 1
	}
	if n > 4 {
		return 4
	}
	return n
}

// serveCoverFile 统一的本地封面文件服务。
//
// 无 ?w=（或非法）时：直接服务完整原图（保留条件请求，不使用 Range）。
//
// 有 ?w=N 时：把封面等比缩放到目标宽度 N（物理像素，绝不放大）后以 JPEG 返回。
// 这是 songloft-org/songloft#309 的服务端配合：Web 端封面改回浏览器原生 <img>
// （ImageRenderMethodForWeb.HtmlImage）路径以规避 HttpGet + flutter_cache_manager
// web 内存管线的"滚回/队列重建时静默 stall"重显示 bug；而 <img> 会按图片"固有尺寸"
// 上传 GPU 纹理、memCacheWidth 在该路径不生效，故改由服务端把封面缩到显示尺寸，
// 既拿回浏览器缓存的稳健重显示，又保住移动端小纹理（不再顶爆 WebGL 显存变黑）。
//
// 缓存：命中 If-None-Match 直接 304（不解码，最省）；磁盘缓存命中直接返回文件（不解码）；
// 否则按需解码+缩放+编码并写入磁盘缓存。max-age=1 年，浏览器侧每张缩略图基本只请求一次。
// 诊断信息（是否缩放、原始/目标尺寸、回退原因、耗时）全部打进 slog，便于排查。
func serveCoverFile(w http.ResponseWriter, r *http.Request, path string, thumbCache *services.CoverThumbCache) {
	widthStr := strings.TrimSpace(r.URL.Query().Get("w"))
	if widthStr == "" {
		// 无缩略请求：直接服务原图。封面是完整的图片资源，不参与字节范围传输。
		// 浏览器可能在缓存校验时发送单字节 Range 请求。若把它交给
		// http.ServeFile，响应会成为只含一个字节的 206，图片解码器无法显示。
		// 保留 If-Modified-Since 等完整资源的条件请求，单独移除 Range。
		w.Header().Set("Cache-Control", "public, max-age=31536000")
		serveCoverOriginal(w, r, path)
		return
	}

	width, err := strconv.Atoi(widthStr)
	if err != nil || width <= 0 {
		slog.Debug("封面缩略参数非法，回退原图", "path", path, "w", widthStr, "error", err)
		w.Header().Set("Cache-Control", "public, max-age=31536000")
		serveCoverOriginal(w, r, path)
		return
	}
	if width > coverThumbMaxWidth {
		slog.Debug("封面缩略宽度超限，收敛到上限", "path", path, "requested", width, "max", coverThumbMaxWidth)
		width = coverThumbMaxWidth
	}

	info, err := os.Stat(path)
	if err != nil {
		slog.Warn("封面文件不可读，返回 404", "path", path, "error", err)
		respondError(w, http.StatusNotFound, "cover not found", nil)
		return
	}

	// ETag 只依赖 路径+修改时间+大小+目标宽度，不需解码即可算——命中 If-None-Match 时
	// 直接 304，跳过解码/缩放/编码这条最贵的路径。
	etag := coverThumbETag(path, info, width)
	hashHex := coverThumbHashHex(path, info, width)
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "public, max-age=31536000")
	if match := r.Header.Get("If-None-Match"); match != "" && etagMatches(match, etag) {
		slog.Debug("封面缩略 ETag 命中，返回 304", "path", path, "w", width)
		w.WriteHeader(http.StatusNotModified)
		return
	}

	// 磁盘缓存：命中则直接返回缓存文件，跳过解码+缩放（最大收益点）。
	if thumbCache != nil {
		if cached, ok := thumbCache.Get(hashHex); ok {
			serveCachedThumb(w, cached, etag)
			return
		}
	}

	select {
	case coverThumbSem <- struct{}{}:
		defer func() { <-coverThumbSem }()
	case <-r.Context().Done():
		return
	}

	// 二次检查：并发请求可能在等信号量期间已由另一请求写入缓存。
	if thumbCache != nil {
		if cached, ok := thumbCache.Get(hashHex); ok {
			serveCachedThumb(w, cached, etag)
			return
		}
	}

	start := time.Now()
	data, srcW, srcH, dstW, dstH, resized, err := decodeAndResizeCover(path, width)
	if err != nil {
		// 解码失败（如 webp 等未注册解码器、损坏文件）：优雅降级为原图直出，不阻塞显示。
		slog.Warn("封面解码/缩放失败，回退原图直出",
			"path", path, "w", width, "error", err)
		// 已写过 ETag，但原图直出用 ServeFile 会自带自己的校验，这里删掉避免语义冲突。
		w.Header().Del("ETag")
		serveCoverOriginal(w, r, path)
		return
	}

	// 写入磁盘缓存（异步淘汰，不阻塞响应）。
	if thumbCache != nil {
		if _, err := thumbCache.Put(hashHex, data); err != nil {
			slog.Debug("缩略图缓存写入失败", "path", path, "error", err)
		}
	}

	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	if resized {
		slog.Debug("封面缩略已生成",
			"path", path, "src", fmt.Sprintf("%dx%d", srcW, srcH),
			"dst", fmt.Sprintf("%dx%d", dstW, dstH), "bytes", len(data),
			"dur_ms", float64(time.Since(start).Microseconds())/1000.0)
	} else {
		slog.Debug("封面原图不大于目标宽度，重编码直出（未放大）",
			"path", path, "src", fmt.Sprintf("%dx%d", srcW, srcH), "w", width,
			"bytes", len(data), "dur_ms", float64(time.Since(start).Microseconds())/1000.0)
	}
	if _, err := w.Write(data); err != nil {
		slog.Debug("封面缩略写出失败（客户端可能已断开）", "path", path, "error", err)
	}
}

// serveCoverOriginal 返回完整的本地封面文件。
// 图片请求不需要音频播放那样的 Range seek，禁用 Range 可以避免浏览器缓存校验
// 产生单字节 206，导致图片解码器只拿到不完整的资源。
func serveCoverOriginal(w http.ResponseWriter, r *http.Request, path string) {
	http.ServeFile(w, requestWithoutCoverRange(r), path)
}

// requestWithoutCoverRange 为本地文件和远程代理保持完整图片语义。
// 音频端点仍保留各自的 Range 行为。
func requestWithoutCoverRange(r *http.Request) *http.Request {
	if r.Header.Get("Range") == "" {
		return r
	}
	request := r.Clone(r.Context())
	request.Header.Del("Range")
	request.Header.Del("If-Range")
	return request
}

// serveCachedThumb 从磁盘缓存文件直接返回缩略图。
func serveCachedThumb(w http.ResponseWriter, cachedPath, etag string) {
	f, err := os.Open(cachedPath)
	if err != nil {
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "public, max-age=31536000")
	if _, err := io.Copy(w, f); err != nil {
		slog.Debug("cover thumb copy failed", "error", err)
	}
}

// coverThumbHashHex 返回缩略图缓存键的十六进制字符串（与 ETag 同源，去掉引号格式）。
func coverThumbHashHex(path string, info os.FileInfo, width int) string {
	h := sha1.Sum(fmt.Appendf(nil, "%s|%d|%d|w%d|q%d",
		path, info.ModTime().UnixNano(), info.Size(), width, coverThumbJPEGQuality))
	return hex.EncodeToString(h[:])
}

// decodeAndResizeCover 解码 path 处的封面并等比缩放到宽度 targetW（绝不放大），
// 返回 JPEG 字节及原始/目标尺寸、是否发生了缩放。
func decodeAndResizeCover(path string, targetW int) (data []byte, srcW, srcH, dstW, dstH int, resized bool, err error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, 0, 0, 0, false, fmt.Errorf("打开封面失败：%w", err)
	}
	defer f.Close()

	src, format, err := image.Decode(f)
	if err != nil {
		return nil, 0, 0, 0, 0, false, fmt.Errorf("解码封面失败（格式 %q）：%w", format, err)
	}

	b := src.Bounds()
	srcW, srcH = b.Dx(), b.Dy()
	if srcW <= 0 || srcH <= 0 {
		return nil, srcW, srcH, 0, 0, false, fmt.Errorf("封面尺寸非法：%dx%d", srcW, srcH)
	}

	// 绝不放大：原图不宽于目标就按原尺寸重编码（统一成 JPEG，texture 也就是原尺寸）。
	dstW, dstH = srcW, srcH
	if srcW > targetW {
		dstW = targetW
		dstH = max(int(float64(srcH)*float64(targetW)/float64(srcW)), 1)
		resized = true
	}

	out := src
	if resized {
		dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
		// CatmullRom：高质量缩放，封面小图这点开销可忽略。
		draw.CatmullRom.Scale(dst, dst.Bounds(), src, b, draw.Over, nil)
		out = dst
	}

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, out, &jpeg.Options{Quality: coverThumbJPEGQuality}); err != nil {
		return nil, srcW, srcH, dstW, dstH, resized, fmt.Errorf("编码 JPEG 失败：%w", err)
	}
	return buf.Bytes(), srcW, srcH, dstW, dstH, resized, nil
}

// coverThumbETag 由文件身份（路径+mtime+size）与目标宽度派生一个强 ETag。
func coverThumbETag(path string, info os.FileInfo, width int) string {
	h := sha1.Sum(fmt.Appendf(nil, "%s|%d|%d|w%d|q%d",
		path, info.ModTime().UnixNano(), info.Size(), width, coverThumbJPEGQuality))
	return fmt.Sprintf("\"%x\"", h[:])
}

// etagMatches 判断 If-None-Match 头是否命中给定 etag（支持逗号分隔的多值与 * 通配）。
func etagMatches(header, etag string) bool {
	header = strings.TrimSpace(header)
	if header == "*" {
		return true
	}
	for candidate := range strings.SplitSeq(header, ",") {
		candidate = strings.TrimSpace(candidate)
		// 兼容弱校验前缀 W/。
		candidate = strings.TrimPrefix(candidate, "W/")
		if candidate == etag {
			return true
		}
	}
	return false
}
