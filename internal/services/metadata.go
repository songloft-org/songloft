package services

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/hanxi/tag"

	"songloft/internal/httputil"
	"songloft/internal/mediaexec"
	"songloft/internal/models"
)

// MetadataConfig 元数据提取配置
type MetadataConfig struct {
	FFProbePath      string       // ffprobe 可执行文件路径
	FFMpegPath       string       // ffmpeg 可执行文件路径（可选，用于从远程 URL 提取封面）
	CoverStoragePath string       // 封面存储根目录
	TitleSource      string       // "tag"(默认): tag 优先; "filename": 始终用文件名
	HTTPClient       *http.Client // HTTP 客户端（可选，用于 tag 库远程探测）
}

// MetadataExtractor 元数据提取器
type MetadataExtractor struct {
	config atomic.Pointer[MetadataConfig]
}

// RemoteProbeResult 远程 URL 元数据探测结果
type RemoteProbeResult struct {
	Duration   float64
	BitRate    int
	SampleRate int
	Format     string
	Title      string
	Artist     string
	Album      string
	CoverPath  string // tag 库提取封面后保存的路径（可能为空）
}

// Metadata 音频元数据
type Metadata struct {
	FileMetadataRead bool     // A container reader successfully read the local file.
	Title            string   // 标题
	Artist           string   // 艺术家（单值显示串，可能合并多值为无分隔串，优先用 Artists）
	Artists          []string // 多值艺术家列表（结构化，来自 tag 多值字段；为空时回退 Artist）
	AlbumArtists     []string // 多值专辑艺术家列表
	Album            string   // 专辑
	Duration         float64  // 时长（秒）
	Format           string   // 格式
	BitRate          int      // 比特率（kbps）
	SampleRate       int      // 采样率（Hz）
	HasCover         bool     // 是否有封面
	Lyric            string   // 歌词内容
	LyricSource      string   // 歌词来源：file/embedded
	CoverPath        string   // 封面文件存储路径（分层目录）
	CoverData        []byte   // 封面图片数据（用于保存）
	CoverExt         string   // 封面图片扩展名
	ISRC             string   // ISRC（国际标准录音编码）
	Track            string   // 音轨号（"3" 或 "3/12"）
	Disc             string   // 碟号（"1" 或 "1/2"）
	Year             int      // 发行年份
	Genre            string   // 流派
	Language         string   // 语种
	Style            string   // 风格
	IsVideo          bool     // 是否含真实视频轨（ffprobe 探测，排除封面 attached_pic）
	SongloftTags     string   // SONGLOFT_TAGS 自定义标签字段（逗号分隔）
}

// FFProbeOutput ffprobe 输出结构
type FFProbeOutput struct {
	Format  FFProbeFormat   `json:"format"`
	Streams []FFProbeStream `json:"streams"`
}

// FFProbeFormat 格式信息
type FFProbeFormat struct {
	Duration   string            `json:"duration"`
	FormatName string            `json:"format_name"`
	BitRate    string            `json:"bit_rate"`
	Tags       map[string]string `json:"tags"`
}

// FFProbeStream 流信息
type FFProbeStream struct {
	CodecType    string            `json:"codec_type"`
	CodecName    string            `json:"codec_name"`
	SampleRate   string            `json:"sample_rate"`
	NbFrames     string            `json:"nb_frames"`      // 帧数；封面图通常缺省或为 1，连续视频 > 1
	AvgFrameRate string            `json:"avg_frame_rate"` // 平均帧率（如 "25/1"）；静态图多为 "0/0"
	RFrameRate   string            `json:"r_frame_rate"`   // 基础帧率；静态图多为 "0/0"
	Tags         map[string]string `json:"tags"`
	Disposition  map[string]int    `json:"disposition"` // 流处置标志，attached_pic=1 表示封面图而非真实视频轨
}

// safeLookPath finds an executable by name in PATH using os.Stat.
// Unlike exec.LookPath, it avoids the faccessat2 syscall which triggers
// SIGSYS on platforms with restrictive seccomp filters (e.g., Termux on Android).
func safeLookPath(name string) (string, error) {
	if mediaexec.Native && name != "" {
		return name, nil
	}
	exts := pathExts()

	if strings.Contains(name, string(filepath.Separator)) {
		if fi, err := os.Stat(name); err == nil && isExecutable(fi) {
			return name, nil
		}
		for _, ext := range exts {
			if fi, err := os.Stat(name + ext); err == nil && isExecutable(fi) {
				return name + ext, nil
			}
		}
		return "", fmt.Errorf("%s: not found", name)
	}

	pathEnv := os.Getenv("PATH")
	for _, dir := range filepath.SplitList(pathEnv) {
		if dir == "" {
			dir = "."
		}
		path := filepath.Join(dir, name)
		if fi, err := os.Stat(path); err == nil && isExecutable(fi) {
			return path, nil
		}
		for _, ext := range exts {
			p := filepath.Join(dir, name+ext)
			if fi, err := os.Stat(p); err == nil && isExecutable(fi) {
				return p, nil
			}
		}
	}
	return "", fmt.Errorf("%s: not found in PATH", name)
}

// isExecutable checks whether a FileInfo represents an executable file.
// On Windows any non-directory file is considered executable (PATHEXT governs discovery).
// On Unix it checks that at least one execute bit is set in the permission mode,
// avoiding the faccessat2 syscall that triggers SIGSYS on Termux.
func isExecutable(fi os.FileInfo) bool {
	if fi.IsDir() {
		return false
	}
	if runtime.GOOS == "windows" {
		return true
	}
	return fi.Mode().Perm()&0111 != 0
}

// pathExts returns the list of executable file extensions to try on Windows
// (from the PATHEXT environment variable). Returns nil on non-Windows platforms.
func pathExts() []string {
	if runtime.GOOS != "windows" {
		return nil
	}
	ext := os.Getenv("PATHEXT")
	if ext == "" {
		return []string{".com", ".exe", ".bat", ".cmd"}
	}
	var exts []string
	for _, e := range strings.Split(strings.ToLower(ext), ";") {
		if e != "" {
			exts = append(exts, e)
		}
	}
	return exts
}

// NewMetadataExtractor 创建新的元数据提取器
func NewMetadataExtractor(config *MetadataConfig) *MetadataExtractor {
	if config.FFProbePath != "" {
		if resolved, err := safeLookPath(config.FFProbePath); err == nil {
			config.FFProbePath = resolved
		} else {
			slog.Warn("ffprobe not found, metadata extraction will rely on tag library only", "path", config.FFProbePath, "error", err)
			config.FFProbePath = ""
		}
	}
	m := &MetadataExtractor{}
	m.config.Store(config)
	return m
}

// SetTitleSource 更新标题来源配置（配置变更时调用）
func (m *MetadataExtractor) SetTitleSource(titleSource string) {
	old := m.config.Load()
	cp := *old
	cp.TitleSource = titleSource
	m.config.Store(&cp)
}

// SetFFMpegPath 更新 ffmpeg 路径配置（配置变更时调用）
func (m *MetadataExtractor) SetFFMpegPath(path string) {
	old := m.config.Load()
	cp := *old
	if path != "" {
		if resolved, err := safeLookPath(path); err == nil {
			cp.FFMpegPath = resolved
		} else {
			slog.Warn("ffmpeg not found", "path", path, "error", err)
			cp.FFMpegPath = ""
		}
	} else {
		cp.FFMpegPath = ""
	}
	m.config.Store(&cp)
}

// SetHTTPClient 注入 HTTP 客户端（用于 tag 库远程探测 Range 请求）
func (m *MetadataExtractor) SetHTTPClient(client *http.Client) {
	old := m.config.Load()
	cp := *old
	cp.HTTPClient = client
	m.config.Store(&cp)
}

// CoverStoragePath 返回封面存储根目录路径。
func (m *MetadataExtractor) CoverStoragePath() string {
	return m.config.Load().CoverStoragePath
}

// Extract 提取音频文件的元数据
// 优先使用 tag 库提取所有信息（标签、时长、封面等），仅在 tag 库无法获取时长时回退到 ffprobe。
func (m *MetadataExtractor) Extract(ctx context.Context, filePath string) (*Metadata, error) {
	if _, err := os.Stat(filePath); os.IsNotExist(err) {
		return nil, fmt.Errorf("file does not exist: %s", filePath)
	}

	metadata := &Metadata{}

	var sourceInfo os.FileInfo

	// 优先使用 tag 库提取元数据
	file, err := os.Open(filePath)
	if err == nil {
		defer file.Close()
		sourceInfo, _ = file.Stat()

		tagMeta, tagErr := tag.ReadFrom(file)
		if tagErr != nil {
			slog.Debug("tag 库读取失败，将回退到 ffprobe", "filePath", filePath, "error", tagErr)
		}
		if tagErr == nil {
			metadata.FileMetadataRead = true
			metadata.BitRate = tagMeta.BitRate()
			metadata.SampleRate = tagMeta.SampleRate()
			metadata.Title = tagMeta.Title()
			metadata.Artist = tagMeta.Artist()
			metadata.Artists = tagMeta.Artists()
			metadata.AlbumArtists = tagMeta.AlbumArtists()
			metadata.Album = tagMeta.Album()
			metadata.Format = NormalizeFormat(strings.TrimPrefix(filepath.Ext(filePath), "."))

			if picture := tagMeta.Picture(); picture != nil {
				metadata.HasCover = true
				metadata.CoverData = picture.Data
				metadata.CoverExt = picture.Ext
			}

			if lyrics := tagMeta.Lyrics(); lyrics != "" {
				metadata.Lyric = lyrics
				metadata.LyricSource = models.LyricSourceEmbedded
			}

			metadata.ISRC = extractISRC(tagMeta.Raw())
			metadata.Disc = canonicalTrack(tagMeta.Disc())
			if num, total := tagMeta.Track(); num > 0 {
				if total > 0 {
					metadata.Track = strconv.Itoa(num) + "/" + strconv.Itoa(total)
				} else {
					metadata.Track = strconv.Itoa(num)
				}
			}

			// 标签分类维度：流派/年份为标准字段，语种/风格来自 pkg/tag 扩展（部分格式尽力读，读不到为空）
			metadata.Year = tagMeta.Year()
			metadata.Genre = tagMeta.Genre()
			metadata.Language = tagMeta.Language()
			metadata.Style = tagMeta.Style()
			metadata.SongloftTags = extractRawString(tagMeta.Raw(), "SONGLOFT_TAGS")

			// 从 tag 库提取时长
			if duration := tagMeta.Duration(); duration > 0 {
				metadata.Duration = duration.Seconds()
			}
		}
	}

	// 智能合并文件名和刮削标题
	rawFileName := strings.TrimSuffix(filepath.Base(filePath), filepath.Ext(filePath))
	fileName := tag.FixEncoding([]byte(rawFileName))
	slog.Info("Extract title", "fileName", fileName, "title", metadata.Title)

	// 仅在 tag 库未能获取时长时，回退到 ffprobe 补充技术参数
	cfg := m.config.Load()
	var probe *FFProbeOutput
	if (metadata.Duration == 0 || metadata.BitRate == 0 || metadata.SampleRate == 0) && cfg.FFProbePath != "" {
		probeOutput, err := m.runFFProbe(ctx, filePath)
		if err != nil {
			slog.Warn("ffprobe failed, continuing without probe data", "filePath", filePath, "err", err)
		} else {
			probe = probeOutput
			if metadata.Duration == 0 && probeOutput.Format.Duration != "" {
				if duration, err := parseDuration(probeOutput.Format.Duration); err == nil {
					metadata.Duration = duration
				}
			}

			if metadata.BitRate == 0 && probeOutput.Format.BitRate != "" {
				if bitRate, err := parseInteger(probeOutput.Format.BitRate); err == nil {
					metadata.BitRate = bitRate / 1000
				}
			}

			for _, stream := range probeOutput.Streams {
				if metadata.SampleRate == 0 && stream.CodecType == "audio" && stream.SampleRate != "" {
					if sampleRate, err := parseInteger(stream.SampleRate); err == nil {
						metadata.SampleRate = sampleRate
						break
					}
				}
			}

			if metadata.Format == "" && probeOutput.Format.FormatName != "" {
				metadata.Format = probeFormatName(filePath, probeOutput)
			}

			// 当 tag 库未能解析出标签时（如 WMA/APE 等 tag 库不原生支持的格式），从 ffprobe 标签兜底补齐
			if tags := mergeFFProbeTags(probeOutput); len(tags) > 0 {
				if metadata.Title == "" {
					metadata.Title = pickTag(tags, "title", "TITLE")
				}
				if metadata.Artist == "" {
					metadata.Artist = pickTag(tags, "artist", "ARTIST", "album_artist", "ALBUM_ARTIST")
				}
				if metadata.Album == "" {
					metadata.Album = pickTag(tags, "album", "ALBUM")
				}
				if metadata.Lyric == "" {
					if lyric := pickTag(tags, "lyrics", "LYRICS", "unsynced_lyrics"); lyric != "" {
						metadata.Lyric = lyric
						metadata.LyricSource = models.LyricSourceEmbedded
					}
				}
				// 标签分类维度兜底（tag 库不支持的格式如 WMA/APE 走这里）
				if metadata.Genre == "" {
					metadata.Genre = pickTag(tags, "genre", "GENRE")
				}
				if metadata.Language == "" {
					metadata.Language = pickTag(tags, "language", "LANGUAGE")
				}
				if metadata.Year == 0 {
					if y := parseYear(pickTag(tags, "date", "DATE", "year", "YEAR", "TYER")); y > 0 {
						metadata.Year = y
					}
				}
			}
			slog.Info("Extract format", "format", metadata.Format, "bitRate", metadata.BitRate, "sampleRate", metadata.SampleRate, "duration", metadata.Duration)
		}
	}

	// .mka（Matroska 音频容器，songloft-org/songloft#297）：ffprobe 报告 format_name 为
	// "matroska,webm"，取首段会得到 "matroska"，与 mkv 视频容器无法区分；tag 库虽已能原生读取
	// Matroska 标签（走 tag 成功分支时 Format 由扩展名归一化本就是 "mka"），此处仍统一按扩展名兜底，
	// 确保无论走 tag 成功分支还是 ffprobe 兜底分支，.mka 的 Format 最终都为 "mka"，供前端转码判定
	// （Web/移动端不原生支持 → 服务端转 mp3 播放）。
	if strings.EqualFold(filepath.Ext(filePath), ".mka") {
		metadata.Format = "mka"
	}

	// .mpg（MPEG Program Stream 视频容器）：ffprobe 报告 format_name 为 "mpeg"，
	// 与 MP3 音频的 "mpeg" 编码格式名冲突（NormalizeFormat("mpeg") → "mp3"）；
	// 统一按扩展名覆盖为 "mpg"，确保转码判定不会误认为 MP3 而跳过音频抽取。
	if strings.EqualFold(filepath.Ext(filePath), ".mpg") {
		metadata.Format = "mpg"
	}

	// .mpeg 同 .mpg，ffprobe 同样报告 "mpeg"；统一存为 "mpg" 避免与 MP3 冲突。
	if strings.EqualFold(filepath.Ext(filePath), ".mpeg") {
		metadata.Format = "mpg"
	}

	// .wmv（Windows Media Video）：ffprobe 报告 format_name 为 "asf"，
	// 与 WMA 音频共用同一容器格式名（NormalizeFormat("asf") → "wma"）；
	// 按扩展名覆盖为 "wmv"，防止被误认为纯音频而跳过视频探测/音轨抽取。
	if strings.EqualFold(filepath.Ext(filePath), ".wmv") {
		metadata.Format = "wmv"
	}

	// ADTS AAC 与 MP4 中的 AAC 编码共用旧归一化规则。保留裸流容器标识。
	if strings.EqualFold(filepath.Ext(filePath), ".aac") {
		metadata.Format = "aac"
	}

	// .dts 可能被 ffprobe 识别为 dts 或 dtshd；统一保留曲库的扩展名格式。
	if strings.EqualFold(filepath.Ext(filePath), ".dts") {
		metadata.Format = "dts"
	}

	// 视频轨探测：对可能含视频画面的容器（mp4/mov/mkv/webm/avi/ts 等）用 ffprobe 判定是否含真实视频流。
	// 注意：含视频轨的 mp4/mov 会被 tag 库成功读取（拿到时长），不会进入上面的 ffprobe 分支，
	// 故这里必须对视频容器候选独立探测；已探测过（mkv 等无 tag 的容器）则复用 probe，避免重复调用。
	if cfg.FFProbePath != "" && isVideoContainerCandidate(filePath) {
		if probe == nil {
			if p, err := m.runFFProbe(ctx, filePath); err == nil {
				probe = p
			} else {
				slog.Debug("ffprobe video-track probe failed", "filePath", filePath, "err", err)
			}
		}
		if probe != nil {
			metadata.IsVideo = hasRealVideoStream(probe)
		}
	}

	// .mp4 是 ISO-BMFF 通用扩展名：NormalizeFormat 会把它归一成 m4a（纯音频容器），
	// 但带真实视频轨的 mp4 应保留容器语义。标签库成功分支先按扩展名填了 m4a，
	// 这里在视频轨探测后覆盖，保证本地扫描与下载临时文件的格式判定一致。
	if metadata.IsVideo && strings.EqualFold(filepath.Ext(filePath), ".mp4") {
		metadata.Format = "mp4"
	}

	// ffprobe 回退可能补齐了 title，需要在标签提取完成后再进行智能合并
	if cfg.TitleSource == "filename" {
		metadata.Title = fileName
	} else {
		metadata.Title = mergeTitle(fileName, metadata.Title)
	}
	slog.Info("mergeTitle title", "fileName", fileName, "title", metadata.Title, "duration", metadata.Duration)

	// 提取歌词（优先从 .lrc 文件覆盖内嵌歌词）
	if lrc := ReadSidecarLyric(filePath); lrc != "" {
		metadata.Lyric = lrc
		metadata.LyricSource = models.LyricSourceFile
	}

	if metadata.FileMetadataRead {
		current, err := os.Stat(filePath)
		metadata.FileMetadataRead = err == nil && sourceInfo != nil && os.SameFile(sourceInfo, current) &&
			sourceInfo.Size() == current.Size() && sourceInfo.ModTime().Equal(current.ModTime())
	}

	return metadata, nil
}

// AudioInfo 下载文件校验所需的精简探测结果。
// 与 Metadata 的区别:不读取封面/歌词/标签,只关心格式与时长等技术指标。
//
// 实现了 source.AudioInfoLike 接口(GetDuration / GetSize),
// 可直接传给 source.Validate 做校验,避免跨包数据结构转换。
type AudioInfo struct {
	Duration   float64 // 实测时长(秒)
	Format     string  // mp3 / flac / ...
	BitRate    int     // kbps(可能为 0)
	SampleRate int     // Hz(可能为 0)
	Size       int64   // 文件字节数
}

// GetDuration 实现 source.AudioInfoLike
func (a *AudioInfo) GetDuration() float64 { return a.Duration }

// GetSize 实现 source.AudioInfoLike
func (a *AudioInfo) GetSize() int64 { return a.Size }

// GetFormat 实现 source.AudioInfoLike
func (a *AudioInfo) GetFormat() string { return a.Format }

// ProbeForValidation 探测下载文件的关键技术指标,供下载完整性校验使用。
//
// 与 Extract 的区别:不读取封面/歌词/标签元数据,只关心格式相关指标。
// 与 ExtractDuration 的区别:一次性返回多个维度(duration/format/bitrate/sample_rate/size),
// 避免下游(SourceFetcher、SourceMetrics)再独立调用一次 ffprobe。
//
// 策略:
//   - tag.ReadFrom 优先:能拿到 duration + format 时就用它(快、无需 ffprobe)
//   - tag 拿不全的字段(bitrate / sample_rate / 或者 tag 解析失败)→ 回退 runFFProbe
//   - os.Stat 拿 size
//
// 若 ffprobe 也失败,返回 error,调用方应将其作为"无法校验"处理(reason=probe_failed)。
func (m *MetadataExtractor) ProbeForValidation(ctx context.Context, filePath string) (*AudioInfo, error) {
	stat, err := os.Stat(filePath)
	if err != nil {
		return nil, fmt.Errorf("stat file: %w", err)
	}

	info := &AudioInfo{Size: stat.Size()}

	// 优先用 tag 库(快)
	if file, err := os.Open(filePath); err == nil {
		defer file.Close()
		if tagMeta, err := tag.ReadFrom(file); err == nil {
			info.Format = NormalizeFormat(string(tagMeta.FileType()))
			if info.Format == "" {
				info.Format = NormalizeFormat(strings.TrimPrefix(filepath.Ext(filePath), "."))
			}
			if d := tagMeta.Duration(); d > 0 {
				info.Duration = d.Seconds()
			}
			if br := tagMeta.BitRate(); br > 0 {
				info.BitRate = br
			}
			if sr := tagMeta.SampleRate(); sr > 0 {
				info.SampleRate = sr
			}
		}
	}

	// duration / bitrate / sample_rate 任一缺失就回退 ffprobe。
	// .mp4 扩展名还需强制探测：tag 库对非 M4A 品牌只给出 UnknownFileType，
	// 扩展名归一化会把带视频的 mp4 误填成 m4a，必须用轨道信息收敛容器格式。
	needProbe := info.Duration == 0 || info.BitRate == 0 || info.SampleRate == 0 || info.Format == "" ||
		strings.EqualFold(filepath.Ext(filePath), ".mp4")
	if needProbe {
		probe, err := m.runFFProbe(ctx, filePath)
		if err != nil {
			// tag 已拿到 duration 时容忍 ffprobe 失败
			if info.Duration > 0 {
				return info, nil
			}
			return nil, fmt.Errorf("ffprobe: %w", err)
		}

		if info.Duration == 0 && probe.Format.Duration != "" {
			if d, err := parseDuration(probe.Format.Duration); err == nil {
				info.Duration = d
			}
		}
		if info.BitRate == 0 && probe.Format.BitRate != "" {
			if br, err := parseInteger(probe.Format.BitRate); err == nil {
				info.BitRate = br / 1000
			}
		}
		if info.SampleRate == 0 {
			for _, stream := range probe.Streams {
				if stream.CodecType == "audio" && stream.SampleRate != "" {
					if sr, err := parseInteger(stream.SampleRate); err == nil {
						info.SampleRate = sr
						break
					}
				}
			}
		}
		if probe.Format.FormatName != "" {
			// .mp4 扩展名的 tag 格式已被扩展名归一化污染（mp4 → m4a），需用探测结果覆盖；
			// 其余格式仅在缺失时回填。
			if info.Format == "" || strings.EqualFold(filepath.Ext(filePath), ".mp4") {
				info.Format = probeFormatName(filePath, probe)
				// ISO-BMFF 已收敛为最终容器（mp4/m4a/mov/m4v）；再走 NormalizeFormat 会把
				// mp4 映射回 m4a，导致带视频的容器丢失扩展名语义。
				if !isISOBBMFFormatName(probe.Format.FormatName) {
					info.Format = NormalizeFormat(info.Format)
				}
			}
		}
	}

	return info, nil
}

// probeFormatName 把 ffprobe 的 format_name 转换为库内格式标识。
//
// ffprobe 对 ISO-BMFF 家族统一返回别名列表 "mov,mp4,m4a,3gp,3g2,mj2"，
// 直接取首段会把 m4a/mp4 误判成 mov（典型：下载到无扩展名的临时文件时，
// tag 库拿不到品牌，回退 ffprobe 后落盘成 .mov）。该家族需结合
// ftyp major brand 与真实视频轨再收敛。
func probeFormatName(filePath string, probe *FFProbeOutput) string {
	if probe == nil || probe.Format.FormatName == "" {
		return ""
	}
	formats := strings.Split(probe.Format.FormatName, ",")
	if len(formats) == 0 {
		return ""
	}
	if isISOBBMFFormatName(probe.Format.FormatName) {
		return resolveISOBBMFFormat(filePath, probe)
	}
	return formats[0]
}

// isISOBBMFFormatName 判断 ffprobe 的 format_name 是否属于 ISO-BMFF 家族。
// 该家族的 format_name 是别名列表（mov,mp4,m4a,3gp,3g2,mj2），不能按首段取值。
func isISOBBMFFormatName(formatName string) bool {
	for _, f := range strings.Split(formatName, ",") {
		if NormalizeFormat(f) == "mov" {
			return true
		}
	}
	return false
}

// resolveISOBBMFFormat 把 ISO-BMFF 家族收敛为真实容器格式：
//   - QuickTime 品牌（qt 或无 ftyp 的 legacy QuickTime）→ mov
//   - M4A/M4B 品牌 → m4a，M4V 品牌 → m4v
//   - 3GP/3G2 品牌 → 3gp/3g2（保留移动设备容器的扩展名语义）
//   - 其余品牌（isom/mp42/dash 等）：含真实视频轨 → mp4，纯音频 → m4a
func resolveISOBBMFFormat(filePath string, probe *FFProbeOutput) string {
	brand := ""
	if probe != nil && probe.Format.Tags != nil {
		brand = probe.Format.Tags["major_brand"]
	}
	if brand == "" {
		brand = isoBMFFMajorBrand(filePath)
	}
	switch {
	case brand == "qt  ":
		return "mov"
	case brand == "M4A " || brand == "M4B ":
		return "m4a"
	case brand == "M4V ":
		return "m4v"
	case strings.HasPrefix(brand, "3gp"):
		return "3gp"
	case strings.HasPrefix(brand, "3g2"):
		return "3g2"
	}
	if brand == "" {
		// 无 ftyp（legacy QuickTime）或品牌不可读：保持 mov，避免把可能带画面的
		// QuickTime 容器错标成纯音频容器。
		return "mov"
	}
	if hasRealVideoStream(probe) {
		return "mp4"
	}
	return "m4a"
}

// isoBMFFMajorBrand 从文件头读取 ftyp major brand（第 8-12 字节）。
// 非 ftyp 布局（legacy QuickTime）或读取失败时返回空串。
func isoBMFFMajorBrand(filePath string) string {
	if filePath == "" {
		return ""
	}
	f, err := os.Open(filePath)
	if err != nil {
		return ""
	}
	defer f.Close()
	var header [12]byte
	if _, err := io.ReadFull(f, header[:]); err != nil {
		return ""
	}
	if string(header[4:8]) != "ftyp" {
		return ""
	}
	return string(header[8:12])
}

// ExtractDuration 提取音频文件时长（秒）
// 优先使用 tag 库，失败时回退到 ffprobe。
func (m *MetadataExtractor) ExtractDuration(ctx context.Context, filePath string) (float64, error) {
	if _, err := os.Stat(filePath); os.IsNotExist(err) {
		return 0, fmt.Errorf("file does not exist: %s", filePath)
	}

	// 优先使用 tag 库提取时长
	file, err := os.Open(filePath)
	if err == nil {
		defer file.Close()

		tagMeta, err := tag.ReadFrom(file)
		if err == nil {
			if duration := tagMeta.Duration(); duration > 0 {
				return duration.Seconds(), nil
			}
		}
	}

	// tag 库无法获取时长，回退到 ffprobe
	probeOutput, err := m.runFFProbe(ctx, filePath)
	if err != nil {
		return 0, fmt.Errorf("failed to run ffprobe: %w", err)
	}

	if probeOutput.Format.Duration != "" {
		return parseDuration(probeOutput.Format.Duration)
	}

	return 0, nil
}

// ProbeMetadataFromURL 探测远程 URL 的音频元数据。
// 优先通过 HTTP Range + tag 库提取（更准确、含封面），tag 库失败或关键字段缺失时 fallback 到 ffprobe。
// headers 为自定义请求头（如 Authorization），nil 表示无额外头。
func (m *MetadataExtractor) ProbeMetadataFromURL(ctx context.Context, rawURL string, headers map[string]string) (*RemoteProbeResult, error) {
	result := &RemoteProbeResult{}

	// 阶段 1：tag 库优先
	cfg := m.config.Load()
	if cfg.HTTPClient != nil {
		if err := m.probeWithTagLib(ctx, rawURL, headers, result); err != nil {
			slog.Debug("tag lib probe failed, will fallback to ffprobe", "url", rawURL, "error", err)
		}
	}

	// 阶段 2：ffprobe 兜底（tag 库整体失败或关键字段缺失）
	needProbe := result.Duration == 0 || result.BitRate == 0 || result.SampleRate == 0
	if needProbe {
		if err := m.probeWithFFProbe(ctx, rawURL, headers, result); err != nil {
			if result.Title == "" && result.Duration == 0 {
				return nil, fmt.Errorf("both tag lib and ffprobe failed: %w", err)
			}
			slog.Debug("ffprobe fallback also failed", "url", rawURL, "error", err)
		}
	}

	return result, nil
}

// probeWithTagLib 通过 HTTP Range + tag 库提取元数据。
func (m *MetadataExtractor) probeWithTagLib(ctx context.Context, rawURL string, headers map[string]string, result *RemoteProbeResult) error {
	reader, err := httputil.NewHTTPReadSeekerWithContext(ctx, m.config.Load().HTTPClient, rawURL, headers)
	if err != nil {
		return fmt.Errorf("create http reader: %w", err)
	}

	tagMeta, err := tag.ReadFrom(reader)
	if err != nil {
		return fmt.Errorf("tag.ReadFrom: %w", err)
	}

	result.Title = tagMeta.Title()
	result.Artist = tagMeta.Artist()
	result.Album = tagMeta.Album()
	result.Format = NormalizeFormat(string(tagMeta.FileType()))

	if d := tagMeta.Duration(); d > 0 {
		result.Duration = d.Seconds()
	}
	if br := tagMeta.BitRate(); br > 0 {
		result.BitRate = br
	}
	if sr := tagMeta.SampleRate(); sr > 0 {
		result.SampleRate = sr
	}

	// 提取封面
	if picture := tagMeta.Picture(); picture != nil && len(picture.Data) > 0 {
		if coverPath, err := m.SaveCoverData(picture.Data, picture.Ext); err == nil {
			result.CoverPath = coverPath
		}
	}

	return nil
}

// ProbeDurationFromURL measures the current source without writing tags, covers, or media.
func (m *MetadataExtractor) ProbeDurationFromURL(ctx context.Context, rawURL string) float64 {
	headers := map[string]string{"Cache-Control": "no-cache"}
	client := m.config.Load().HTTPClient
	if client == nil {
		client = httputil.NewClient(5 * time.Second)
	}
	if reader, err := httputil.NewHTTPReadSeekerWithContext(ctx, client, rawURL, headers); err == nil {
		if metadata, err := tag.ReadFrom(reader); err == nil && metadata.Duration() > 0 {
			return metadata.Duration().Seconds()
		}
	}
	if ctx.Err() == nil {
		var result RemoteProbeResult
		if m.probeWithFFProbe(ctx, rawURL, headers, &result) == nil {
			return result.Duration
		}
	}
	return 0
}

// probeWithFFProbe 通过 ffprobe 补充缺失的元数据字段。
//
// 默认给 ffprobe 注入开放区间「Range: bytes=0-」请求头：
//   - 支持 Range 的源（embed=1 直链）返回
//     206 + 真实总大小（Content-Range），ffmpeg 按需读取 analyzeduration/probesize
//     内的数据即退出，客户端断开使服务器侧传输终止——避免触发个别「无 Range 就
//     整曲预下载再回吐」的代理端点把整曲拉进内存；同时 ffmpeg 获知可 seek，
//     m4a 尾部 moov 可按 Range 跳读，元数据更完整；
//   - 忽略 Range 返回 200 全量的源，行为与旧版一致（ffmpeg 读够即断开）。
//
// 极少数对 Range 处理异常（返回 4xx）的源：去掉注入头按旧行为重试一次。
func (m *MetadataExtractor) probeWithFFProbe(ctx context.Context, rawURL string, headers map[string]string, result *RemoteProbeResult) error {
	err := m.runFFProbeOnURL(ctx, rawURL, headers, result, true)
	if err == nil {
		return nil
	}
	if _, hasRange := headers["Range"]; hasRange {
		// 调用方自带 Range 头，失败与注入无关，不重试
		return err
	}
	slog.Debug("ffprobe with Range probe header failed, retrying without it", "url", rawURL, "error", err)
	return m.runFFProbeOnURL(ctx, rawURL, headers, result, false)
}

// ffprobeHeaders 组装 ffprobe 的请求头：withRange 时注入开放区间
// 「Range: bytes=0-」（复制后注入，不修改调用方传入的 map——同一 headers
// 还会传给 taglib 阶段与重试路径）。调用方自带 Range 时不覆盖。
func ffprobeHeaders(headers map[string]string, withRange bool) map[string]string {
	if !withRange {
		return headers
	}
	merged := make(map[string]string, len(headers)+1)
	for k, v := range headers {
		merged[k] = v
	}
	if _, ok := merged["Range"]; !ok {
		merged["Range"] = "bytes=0-"
	}
	return merged
}

// runFFProbeOnURL 执行一次 ffprobe 远程探测；withRange 时注入「Range: bytes=0-」。
// result 只在本次成功解析后才被更新，失败重试不会残留脏数据。
func (m *MetadataExtractor) runFFProbeOnURL(ctx context.Context, rawURL string, headers map[string]string, result *RemoteProbeResult, withRange bool) error {
	cfg := m.config.Load()
	if cfg.FFProbePath == "" {
		return fmt.Errorf("ffprobe not configured")
	}
	args := []string{"-v", "quiet", "-print_format", "json", "-show_format", "-show_streams", "-analyzeduration", "10000000"}
	probeHeaders := ffprobeHeaders(headers, withRange)
	if h := httputil.FormatFFmpegHeaders(probeHeaders); h != "" {
		args = append(args, "-headers", h)
	}
	args = append(args, rawURL)
	cmd := mediaexec.FFprobe(ctx, cfg.FFProbePath, args...)
	output, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("ffprobe url: %w", err)
	}
	var probe FFProbeOutput
	if err := json.Unmarshal(output, &probe); err != nil {
		return fmt.Errorf("parse ffprobe output: %w", err)
	}

	if result.Duration == 0 && probe.Format.Duration != "" {
		if d, err := parseDuration(probe.Format.Duration); err == nil {
			result.Duration = d
		}
	}
	if result.BitRate == 0 && probe.Format.BitRate != "" {
		if br, err := parseInteger(probe.Format.BitRate); err == nil {
			result.BitRate = br / 1000
		}
	}
	if result.Format == "" && probe.Format.FormatName != "" {
		result.Format = probeFormatName("", &probe)
	}
	if result.SampleRate == 0 {
		for _, stream := range probe.Streams {
			if stream.CodecType == "audio" && stream.SampleRate != "" {
				if sr, err := parseInteger(stream.SampleRate); err == nil {
					result.SampleRate = sr
					break
				}
			}
		}
	}

	if tags := mergeFFProbeTags(&probe); len(tags) > 0 {
		if result.Title == "" {
			result.Title = pickTag(tags, "title", "TITLE")
		}
		if result.Artist == "" {
			result.Artist = pickTag(tags, "artist", "ARTIST", "album_artist", "ALBUM_ARTIST")
		}
		if result.Album == "" {
			result.Album = pickTag(tags, "album", "ALBUM")
		}
	}

	return nil
}

// ExtractCoverFromURL 通过 ffmpeg 从远程 URL 提取嵌入封面（best-effort）。
// 仅在 FFMpegPath 已配置时可用，失败不应阻塞主流程。
// headers 为自定义请求头，nil 表示无额外头。
func (m *MetadataExtractor) ExtractCoverFromURL(ctx context.Context, url string, headers map[string]string) (string, error) {
	cfg := m.config.Load()
	if cfg.FFMpegPath == "" {
		return "", fmt.Errorf("ffmpeg not configured")
	}

	coverCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	args := make([]string, 0, 12)
	if h := httputil.FormatFFmpegHeaders(headers); h != "" {
		args = append(args, "-headers", h)
	}
	args = append(args, "-i", url, "-an", "-vcodec", "copy", "-f", "image2pipe", "pipe:1")
	cmd := mediaexec.FFmpeg(coverCtx, cfg.FFMpegPath, args...)

	var buf bytes.Buffer
	cmd.Stdout = &limitedWriter{w: &buf, limit: maxCoverSize}
	cmd.Stderr = nil

	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("ffmpeg extract cover: %w", err)
	}
	if buf.Len() == 0 {
		return "", fmt.Errorf("no cover data extracted")
	}

	return m.SaveCoverData(buf.Bytes(), "jpg")
}

// ExtractCoverFromVideoFile 从本地视频文件抽一帧作为封面（best-effort）。
// 仅在 FFMpegPath 已配置时可用；失败/零字节返回空字符串或错误，不应阻塞主流程。
// duration<=0 或 seek 位置过小时用 0 秒；否则取 duration*0.10。
// 输出短边不超过 720 的 JPEG，交由 SaveCoverData 走内容哈希去重。
func (m *MetadataExtractor) ExtractCoverFromVideoFile(ctx context.Context, filePath string, duration float64) (string, error) {
	cfg := m.config.Load()
	if cfg.FFMpegPath == "" {
		return "", fmt.Errorf("ffmpeg not configured")
	}

	frameCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	// -ss 放在 -i 前：走关键帧快速定位，牺牲少许精度换低耗时。
	// -an/-sn/-dn 关掉音频/字幕/数据轨；scale 保证输出高度为偶数（-2）避免 mjpeg 编码奇数高报错。
	seek := duration * 0.10
	if seek < 0.5 {
		seek = 0
	}
	args := make([]string, 0, 16)
	if seek > 0 {
		args = append(args, "-ss", strconv.FormatFloat(seek, 'f', 3, 64))
	}
	args = append(args,
		"-i", filePath,
		"-an", "-sn", "-dn",
		"-frames:v", "1",
		"-vsync", "vfr",
		"-vf", "scale='min(720,iw)':-2",
		"-q:v", "5",
		"-f", "image2pipe",
		"-vcodec", "mjpeg",
		"pipe:1",
	)
	cmd := mediaexec.FFmpeg(frameCtx, cfg.FFMpegPath, args...)

	var buf bytes.Buffer
	cmd.Stdout = &limitedWriter{w: &buf, limit: maxCoverSize}
	cmd.Stderr = nil

	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("ffmpeg extract video frame: %w", err)
	}
	if buf.Len() == 0 {
		return "", fmt.Errorf("no frame data extracted")
	}

	return m.SaveCoverData(buf.Bytes(), "jpg")
}

type limitedWriter struct {
	w     *bytes.Buffer
	limit int
}

func (lw *limitedWriter) Write(p []byte) (int, error) {
	if lw.w.Len()+len(p) > lw.limit {
		return 0, fmt.Errorf("cover data exceeds %d bytes", lw.limit)
	}
	return lw.w.Write(p)
}

// runFFProbe 执行 ffprobe 并解析 JSON 输出
func (m *MetadataExtractor) runFFProbe(ctx context.Context, filePath string) (*FFProbeOutput, error) {
	cmd := m.buildFFProbeCommandContext(ctx, filePath)
	output, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("ffprobe execution failed: %w", err)
	}

	var probeOutput FFProbeOutput
	if err := json.Unmarshal(output, &probeOutput); err != nil {
		return nil, fmt.Errorf("failed to parse ffprobe output: %w", err)
	}

	return &probeOutput, nil
}

// videoContainerExts 可能含视频画面的容器扩展名。
// mp4/mov/m4v 属 ISO-BMFF，既可能纯音频（m4a 同族）也可能带画面，需 ffprobe 实探；
// mkv/webm/avi/ts 是典型视频容器。webm 亦可纯音频，故一律以实探结果为准。
var videoContainerExts = map[string]bool{
	".mp4": true, ".mov": true, ".m4v": true,
	".mkv": true, ".webm": true, ".avi": true, ".ts": true,
	".mpg": true, ".mpeg": true,
	".flv": true, ".wmv": true, ".rm": true, ".rmvb": true, ".3gp": true, ".3g2": true,
}

// isVideoContainerCandidate 判断扩展名是否可能含视频画面（需进一步 ffprobe 实探）。
func isVideoContainerCandidate(filePath string) bool {
	return videoContainerExts[strings.ToLower(filepath.Ext(filePath))]
}

// hasRealVideoStream 判断 ffprobe 结果是否含"真实"视频流。
// 排除仅作封面的 attached_pic 流（音频文件内嵌封面会以 codec_type=video + disposition.attached_pic=1 出现）。
func hasRealVideoStream(probe *FFProbeOutput) bool {
	if probe == nil {
		return false
	}
	for _, s := range probe.Streams {
		if s.CodecType != "video" {
			continue
		}
		if s.Disposition["attached_pic"] == 1 {
			continue // 封面图，非视频画面
		}
		// 静态图/MJPEG 封面即便无 attached_pic 标志也可能以 video 流出现；
		// 但 MJPEG/png 等编码同样可以承载连续视频（如 isom 品牌的 Motion JPEG），
		// 不能只看编码名，需结合帧数/帧率轨道信息区分。
		if isStillImageVideoStream(s) {
			continue
		}
		return true
	}
	return false
}

// isStillImageVideoStream 判断单条视频流是否为静态图片（封面）而非连续视频。
// 仅图像类编解码器可能被误当视频；此时用轨道信息（帧数/帧率）区分：
//   - nb_frames == 1 或帧率无有效正值 → 静态图
//   - nb_frames > 1，或帧数未知但帧率为正 → 连续视频
func isStillImageVideoStream(s FFProbeStream) bool {
	switch strings.ToLower(s.CodecName) {
	case "mjpeg", "png", "bmp", "gif", "webp":
	default:
		return false
	}
	// nb_frames == 0/缺省视为未知（部分容器不填），继续用帧率判断。
	if frames, err := strconv.Atoi(s.NbFrames); err == nil && frames > 0 {
		return frames <= 1
	}
	return frameRateValue(s.AvgFrameRate) <= 0 && frameRateValue(s.RFrameRate) <= 0
}

// frameRateValue 把 ffprobe 的帧率字符串（"25/1"、"0/0" 或 "25"）解析为浮点数。
// 非法、分母为 0 或无有效正值时返回 0。
func frameRateValue(rate string) float64 {
	rate = strings.TrimSpace(rate)
	if rate == "" {
		return 0
	}
	if num, den, ok := strings.Cut(rate, "/"); ok {
		n, errN := strconv.ParseFloat(num, 64)
		d, errD := strconv.ParseFloat(den, 64)
		if errN != nil || errD != nil || d == 0 {
			return 0
		}
		v := n / d
		if v <= 0 {
			return 0
		}
		return v
	}
	v, err := strconv.ParseFloat(rate, 64)
	if err != nil || v <= 0 {
		return 0
	}
	return v
}

// SaveCover 保存封面图片到分层目录
// 使用 Metadata 中已提取的封面数据，无需再次解析文件
// 返回封面存储路径（绝对路径），如果没有封面则返回空字符串
func (m *MetadataExtractor) SaveCover(songID int64, metadata *Metadata) (string, error) {
	if !metadata.HasCover || metadata.CoverData == nil {
		return "", nil
	}
	return m.SaveCoverData(metadata.CoverData, metadata.CoverExt)
}

// SaveCoverData 保存任意来源的封面数据到分层目录，按内容哈希自动去重。
// ext 不含点（如 "jpg"），为空时按 generateCoverPath 默认走 jpg。
// data 为空时返回空字符串，不报错。
func (m *MetadataExtractor) SaveCoverData(data []byte, ext string) (string, error) {
	if len(data) == 0 {
		return "", nil
	}

	coverPath := m.generateCoverPath(data, ext)

	if err := os.MkdirAll(filepath.Dir(coverPath), 0755); err != nil {
		return "", fmt.Errorf("failed to create output directory: %w", err)
	}

	if err := os.WriteFile(coverPath, data, 0644); err != nil {
		return "", fmt.Errorf("failed to write cover image: %w", err)
	}

	return coverPath, nil
}

// generateCoverPath 生成分层目录的封面文件路径
// 使用图片内容的哈希值创建两层子目录，避免单目录文件数过多
// 相同封面图片只会保存一份，实现去重
func (m *MetadataExtractor) generateCoverPath(coverData []byte, ext string) string {
	// 计算图片内容的哈希值
	hash := sha256.Sum256(coverData)
	hashStr := hex.EncodeToString(hash[:])

	// 使用哈希值的前两个字符作为第一层目录
	dir1 := hashStr[0:2]
	// 使用哈希值的第 3-4 个字符作为第二层目录
	dir2 := hashStr[2:4]

	// 确定文件扩展名
	fileExt := ".jpg" // 默认
	if ext != "" {
		fileExt = "." + strings.ToLower(ext)
	}

	// 构建完整路径：/app/data/covers/{hash2}/{hash4}/{content_hash}.{ext}
	// 使用完整的内容哈希作为文件名，相同封面自动去重
	filename := fmt.Sprintf("%s%s", hashStr, fileExt)
	return filepath.Join(m.config.Load().CoverStoragePath, dir1, dir2, filename)
}

// FindLyricFile 查找对应的歌词文件（委托到 FindSidecarLyricFile）
func (m *MetadataExtractor) FindLyricFile(audioFilePath string) (string, error) {
	p, _ := FindSidecarLyricFile(audioFilePath)
	return p, nil
}

// ReadLyricFile 读取歌词文件内容（委托到 ReadSidecarLyric 的底层解码）
func (m *MetadataExtractor) ReadLyricFile(lrcPath string) (string, error) {
	content, err := os.ReadFile(lrcPath)
	if err != nil {
		return "", fmt.Errorf("failed to read lyric file: %w", err)
	}
	return decodeBytes(content), nil
}

// IsFFProbeAvailable 检查 ffprobe 是否可用
func (m *MetadataExtractor) IsFFProbeAvailable() bool {
	return m.config.Load().FFProbePath != ""
}

// buildFFProbeCommandContext 构建带上下文的 ffprobe 命令
func (m *MetadataExtractor) buildFFProbeCommandContext(ctx context.Context, filePath string) *mediaexec.Command {
	return mediaexec.FFprobe(
		ctx,
		m.config.Load().FFProbePath,
		"-v", "quiet",
		"-print_format", "json",
		"-show_format",
		"-show_streams",
		filePath,
	)
}

// parseDuration 解析时长字符串
func parseDuration(duration string) (float64, error) {
	if duration == "" {
		return 0, fmt.Errorf("empty duration")
	}

	value, err := strconv.ParseFloat(duration, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid duration format: %w", err)
	}

	return value, nil
}

// parseInteger 解析整数字符串
func parseInteger(value string) (int, error) {
	if value == "" {
		return 0, fmt.Errorf("empty value")
	}

	intValue, err := strconv.Atoi(value)
	if err != nil {
		return 0, fmt.Errorf("invalid integer format: %w", err)
	}

	return intValue, nil
}

// mergeTitle 决定最终标题:tag 里有标题就用 tag 的,否则用文件名
//
// 历史版本会做"最长公共子串去重 + 拼接",但实测会出现:
//   - "周杰伦 - 晴天.mp3" + tag.Title="晴天"  → "周杰伦 - 晴天"(可以接受,但 tag 信息已经在 Artist 里)
//   - "01.song.mp3"   + tag.Title="Song Name" → "01 - Song Name"(意义不大,反而把前缀带入标题)
//   - 当文件名与 tag 标题没有公共子串时,强行拼成 "文件名 - tag 标题",制造冗余
//
// 大多数情况下,tag 里的标题已经是最准确的;只有 tag 缺失时才退而求其次用文件名。
func mergeTitle(fileName, scrapedTitle string) string {
	if scrapedTitle != "" {
		return scrapedTitle
	}
	return fileName
}

// mergeFFProbeTags 合并 ffprobe 输出中 format.tags 与音频流 tags
// format.tags 优先级更高；仅当 format.tags 未提供某个 key 时才从音频流 tags 补充
func mergeFFProbeTags(probe *FFProbeOutput) map[string]string {
	if probe == nil {
		return nil
	}
	merged := make(map[string]string)
	for k, v := range probe.Format.Tags {
		if v != "" {
			merged[k] = v
		}
	}
	for _, stream := range probe.Streams {
		if stream.CodecType != "audio" {
			continue
		}
		for k, v := range stream.Tags {
			if v == "" {
				continue
			}
			if _, ok := merged[k]; !ok {
				merged[k] = v
			}
		}
	}
	return merged
}

// pickTag 按候选 key 顺序从标签 map 中查找首个非空值
// tags map 的键大小写由 ffprobe 决定（常见为小写），同时容忍大写变体
func pickTag(tags map[string]string, keys ...string) string {
	for _, k := range keys {
		if v, ok := tags[k]; ok && strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// parseYear 从形如 "2005"、"2005-11-01"、"2005/11" 的日期字符串提取 4 位年份，无法解析返回 0。
func parseYear(s string) int {
	s = strings.TrimSpace(s)
	if len(s) < 4 {
		return 0
	}
	if y, err := strconv.Atoi(s[:4]); err == nil && y > 0 {
		return y
	}
	return 0
}

// extractISRC 从 Raw() 标签数据中提取 ISRC。
// ID3v2.3/2.4: "TSRC", ID3v2.2: "TRC", Vorbis/FLAC: "isrc"(vorbis 解析器会 lowercase)
func extractISRC(raw map[string]interface{}) string {
	for _, key := range []string{"TSRC", "TRC", "isrc"} {
		if v, ok := raw[key]; ok {
			if s, ok := v.(string); ok && s != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

// extractRawString 从 Raw() 中按 key（大小写不敏感）提取字符串值。
// TXXX 描述在 Raw() 中以原始 description 为 key（如 "SONGLOFT_TAGS"）；
// Vorbis Comment 的 key 统一小写（如 "songloft_tags"）。
func extractRawString(raw map[string]interface{}, key string) string {
	lower := strings.ToLower(key)
	for k, v := range raw {
		if strings.ToLower(k) == lower {
			if s, ok := v.(string); ok {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}
