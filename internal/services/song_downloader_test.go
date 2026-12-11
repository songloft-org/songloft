package services

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"songloft/internal/database"
	"songloft/internal/database/testutil"
	"songloft/internal/models"
)

// 自动下载回归测试：从缓存完成（元数据回填）一路走到音乐库文件与数据库落地。
// 真实 ffmpeg/ffprobe + SQLite（:memory:），缺少可执行文件时跳过。

type autoDownloadTestEnv struct {
	db       *database.SQLiteDB
	cfg      *ConfigService
	cache    *CacheService
	songs    *SongService
	dl       *SongDownloader
	musicDir string
	cacheDir string
	ffmpeg   string
	ffprobe  string
}

func newAutoDownloadTestEnv(t *testing.T) *autoDownloadTestEnv {
	t.Helper()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg 不可用，跳过真实转码回归测试")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe 不可用，跳过真实转码回归测试")
	}

	db := testutil.OpenMemoryDB(t)
	cfg := NewConfigService(db.ConfigRepository())
	// 关闭源文件校验：测试样本时长很短，且这里只关心格式/转码/落库。
	if err := cfg.Set("source_validation", `{"enabled":false}`); err != nil {
		t.Fatalf("disable source validation: %v", err)
	}

	musicDir := t.TempDir()
	cacheDir := t.TempDir()
	cache := NewCacheService(cacheDir, cfg)
	repo := db.SongRepository()
	cache.SetCachePathCallbacks(repo.UpdateCachePathForRevision, repo.ClearCachePathIfCurrent, repo.ClearAllCachePaths, repo.ListSongsWithCache)
	cache.SetFFmpegPath(ffmpeg)
	t.Cleanup(cache.Shutdown)

	songs := NewSongService(repo, db, nil, nil, cfg, nil)
	dl := NewSongDownloader(songs, cache, cfg, func() string { return musicDir }, nil, &DownloadActivity{})

	return &autoDownloadTestEnv{
		db:       db,
		cfg:      cfg,
		cache:    cache,
		songs:    songs,
		dl:       dl,
		musicDir: musicDir,
		cacheDir: cacheDir,
		ffmpeg:   ffmpeg,
		ffprobe:  ffprobe,
	}
}

// createRemoteSong 插入一首只保存音源 ID 的 remote 歌曲，并绑定缓存文件。
// URL 与 SourceData 都不带扩展名，模拟首次回填前无法从快照推断格式的场景。
func (e *autoDownloadTestEnv) createRemoteSong(t *testing.T, dedupKey, cachePath string) *models.Song {
	t.Helper()
	ctx := context.Background()
	song := &models.Song{
		Type:            models.TypeRemote,
		Title:           "测试歌曲",
		URL:             "https://example.invalid/video/" + dedupKey,
		PluginEntryPath: "open.downloader",
		SourceData:      `{"id":"` + dedupKey + `"}`,
		DedupKey:        "test:" + dedupKey,
		Duration:        2,
	}
	if err := e.db.SongRepository().Create(ctx, song); err != nil {
		t.Fatalf("create song: %v", err)
	}
	if cachePath != "" {
		if err := e.db.SongRepository().UpdateCachePath(ctx, song.ID, cachePath); err != nil {
			t.Fatalf("set cache path: %v", err)
		}
		song.CachePath = cachePath
	}
	return song
}

// backfillFormat 模拟缓存完成后 RefreshSongFromFile 把探测到的格式写回数据库。
func (e *autoDownloadTestEnv) backfillFormat(t *testing.T, song *models.Song, format string) {
	t.Helper()
	song.Format = format
	if err := e.db.SongRepository().Update(context.Background(), song); err != nil {
		t.Fatalf("backfill format: %v", err)
	}
}

func (e *autoDownloadTestEnv) reloadSong(t *testing.T, id int64) *models.Song {
	t.Helper()
	song, err := e.db.SongRepository().GetByID(context.Background(), id)
	if err != nil {
		t.Fatalf("reload song: %v", err)
	}
	return song
}

func makeAudioFile(t *testing.T, ffmpeg, dest, ext string) string {
	t.Helper()
	out, err := exec.Command(ffmpeg,
		"-v", "error",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=2",
		"-c:a", "aac",
		"-y", dest,
	).CombinedOutput()
	if err != nil {
		t.Fatalf("generate %s sample: %v\n%s", ext, err, out)
	}
	return dest
}

func makeVideoFile(t *testing.T, ffmpeg, dest string) string {
	t.Helper()
	out, err := exec.Command(ffmpeg,
		"-v", "error",
		"-f", "lavfi", "-i", "color=c=black:s=64x64:d=2",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=2",
		"-c:v", "mpeg4", "-c:a", "aac", "-shortest",
		"-y", dest,
	).CombinedOutput()
	if err != nil {
		t.Fatalf("generate mp4 sample: %v\n%s", err, out)
	}
	return dest
}

// probeStreamCounts 统计真实流数量（忽略内嵌封面图）。
func probeStreamCounts(t *testing.T, ffprobe, file string) map[string]int {
	t.Helper()
	out, err := exec.Command(ffprobe,
		"-v", "quiet", "-print_format", "json", "-show_streams", file,
	).Output()
	if err != nil {
		t.Fatalf("ffprobe %s: %v", file, err)
	}
	var parsed struct {
		Streams []struct {
			CodecType   string         `json:"codec_type"`
			Disposition map[string]int `json:"disposition"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(out, &parsed); err != nil {
		t.Fatalf("parse ffprobe output: %v", err)
	}
	counts := make(map[string]int)
	for _, s := range parsed.Streams {
		if s.CodecType == "video" && s.Disposition["attached_pic"] == 1 {
			continue
		}
		counts[s.CodecType]++
	}
	return counts
}

func assertLocalFile(t *testing.T, song *models.Song, wantExt string) {
	t.Helper()
	if song.Type != models.TypeLocal {
		t.Fatalf("song type = %q, want local", song.Type)
	}
	if got := filepath.Ext(song.FilePath); got != wantExt {
		t.Fatalf("file path = %q (ext %q), want ext %q", song.FilePath, got, wantExt)
	}
	if _, err := os.Stat(song.FilePath); err != nil {
		t.Fatalf("downloaded file not found: %v", err)
	}
}

// TestAutoDownloadUsesBackfilledFormat 覆盖首次回填：
// TryAutoDownload 拿到的快照没有 Format，但 Download 必须读取落库后的最新记录匹配规则。
func TestAutoDownloadUsesBackfilledFormat(t *testing.T) {
	env := newAutoDownloadTestEnv(t)
	movPath := makeAudioFile(t, env.ffmpeg, filepath.Join(env.cacheDir, "song.mov"), "mov")
	song := env.createRemoteSong(t, "BV1", movPath)

	// 回填前快照：Format 为空，URL/SourceData 也不带扩展名。
	stale := *song
	// 缓存完成回调把格式写回数据库，之后才触发自动下载。
	env.backfillFormat(t, song, "mov")

	env.dl.SetAutoDownloadConfig(&AutoDownloadConfig{
		Enabled:      true,
		PathTemplate: "{title}",
		ConvertRules: []AutoDownloadRule{{Sources: []string{"mov"}, Target: "m4a"}},
	})
	env.dl.TryAutoDownload(context.Background(), &stale)

	assertLocalFile(t, env.reloadSong(t, song.ID), ".m4a")
}

// TestAutoDownloadKeepsOriginalFormatWithoutConvertRules 覆盖旧插件省略 convert_rules：
// 没有规则时保留源格式（.mov），不能被默认转码。
func TestAutoDownloadKeepsOriginalFormatWithoutConvertRules(t *testing.T) {
	env := newAutoDownloadTestEnv(t)
	movPath := makeAudioFile(t, env.ffmpeg, filepath.Join(env.cacheDir, "song.mov"), "mov")
	song := env.createRemoteSong(t, "BV2", movPath)
	stale := *song
	env.backfillFormat(t, song, "mov")

	// 旧插件下发的配置没有 convert_rules 字段（反序列化为 nil）。
	env.dl.SetAutoDownloadConfig(&AutoDownloadConfig{
		Enabled:      true,
		PathTemplate: "{title}",
	})
	env.dl.TryAutoDownload(context.Background(), &stale)

	assertLocalFile(t, env.reloadSong(t, song.ID), ".mov")
}

// TestAutoDownloadTranscodeTimeoutFallsBackAndPersists 覆盖转码超时：
// 转码耗尽自己的预算后回退原格式，写库仍要成功，且音乐库里只留下数据库指向的文件。
func TestAutoDownloadTranscodeTimeoutFallsBackAndPersists(t *testing.T) {
	env := newAutoDownloadTestEnv(t)
	movPath := makeAudioFile(t, env.ffmpeg, filepath.Join(env.cacheDir, "song.mov"), "mov")
	song := env.createRemoteSong(t, "BV3", movPath)
	stale := *song
	env.backfillFormat(t, song, "mov")

	// 用一个只会阻塞的假 ffmpeg，把转码预算压到极短，模拟排队/转码耗尽预算。
	oldTimeout := autoDownloadTranscodeTimeout
	autoDownloadTranscodeTimeout = 80 * time.Millisecond
	t.Cleanup(func() { autoDownloadTranscodeTimeout = oldTimeout })

	marker := filepath.Join(t.TempDir(), "ffmpeg-called")
	script := "#!/bin/sh\ntouch '" + marker + "'\nexec sleep 30\n"
	fakeFFmpeg := filepath.Join(t.TempDir(), "ffmpeg")
	if err := os.WriteFile(fakeFFmpeg, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake ffmpeg: %v", err)
	}
	env.cache.SetFFmpegPath(fakeFFmpeg)

	env.dl.SetAutoDownloadConfig(&AutoDownloadConfig{
		Enabled:      true,
		PathTemplate: "{title}",
		ConvertRules: []AutoDownloadRule{{Sources: []string{"mov"}, Target: "mp3"}},
	})

	// 回调期限很短：旧实现会在转码超时后连带写库一起超时。
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	env.dl.TryAutoDownload(ctx, &stale)

	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("transcode was not attempted: %v", err)
	}
	got := env.reloadSong(t, song.ID)
	assertLocalFile(t, got, ".mov")

	// 文件与数据库一致：音乐库里不能残留未被数据库指向的孤儿文件。
	entries, err := os.ReadDir(env.musicDir)
	if err != nil {
		t.Fatalf("read music dir: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("music dir has %d entries, want 1 (got %v)", len(entries), entries)
	}
	if filepath.Join(env.musicDir, entries[0].Name()) != got.FilePath {
		t.Fatalf("orphan file %q not referenced by db path %q", entries[0].Name(), got.FilePath)
	}
}

// TestAutoDownloadVideoMp4ToM4aStripsVideo 覆盖 mp4→m4a：
// 同一容器名会被同格式短路，必须探测真实视频轨并输出纯音频 .m4a。
func TestAutoDownloadVideoMp4ToM4aStripsVideo(t *testing.T) {
	env := newAutoDownloadTestEnv(t)
	mp4Path := makeVideoFile(t, env.ffmpeg, filepath.Join(env.cacheDir, "song.mp4"))
	song := env.createRemoteSong(t, "BV4", mp4Path)
	song.IsVideo = true
	stale := *song
	env.backfillFormat(t, song, "mp4")

	env.dl.SetAutoDownloadConfig(&AutoDownloadConfig{
		Enabled:      true,
		PathTemplate: "{title}",
		ConvertRules: []AutoDownloadRule{{Sources: []string{"mp4"}, Target: "m4a"}},
	})
	env.dl.TryAutoDownload(context.Background(), &stale)

	got := env.reloadSong(t, song.ID)
	assertLocalFile(t, got, ".m4a")

	if got.IsVideo || got.Format != "m4a" {
		t.Fatalf("audio-only file stored as format=%q, is_video=%v", got.Format, got.IsVideo)
	}
	counts := probeStreamCounts(t, env.ffprobe, got.FilePath)
	if counts["video"] != 0 {
		t.Fatalf("output still has %d video stream(s): %v", counts["video"], counts)
	}
	if counts["audio"] == 0 {
		t.Fatalf("output has no audio stream: %v", counts)
	}
}

// TestCommitDownloadRemovesFileOnUpdateFailure 覆盖写库失败时清理本次写出的文件。
func TestCommitDownloadRemovesFileOnUpdateFailure(t *testing.T) {
	env := newAutoDownloadTestEnv(t)
	song := env.createRemoteSong(t, "BV5", "")
	dest := filepath.Join(env.musicDir, "orphan.m4a")
	if err := os.WriteFile(dest, []byte("audio"), 0o644); err != nil {
		t.Fatalf("write dest: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := env.dl.commitDownload(ctx, song, dest); err == nil {
		t.Fatal("commitDownload() error = nil, want update failure")
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatalf("dest file still exists after update failure: %v", err)
	}
}

func TestDownloadAudioOnlyMP4AsM4A(t *testing.T) {
	env := newAutoDownloadTestEnv(t)
	raw, err := os.ReadFile("../../pkg/tag/testdata/without_tags/sample.m4a")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		http.ServeContent(w, r, "source.mp4", time.Time{}, bytes.NewReader(raw))
	}))
	defer server.Close()
	ctx := context.Background()
	song := &models.Song{Type: models.TypeRemote, Title: "audio", URL: server.URL}
	if err := env.db.SongRepository().Create(ctx, song); err != nil {
		t.Fatal(err)
	}
	if _, err := env.dl.Download(ctx, song.ID, SongDownloadOptions{Format: "m4a"}); err != nil {
		t.Fatal(err)
	}
	got := env.reloadSong(t, song.ID)
	assertLocalFile(t, got, ".m4a")
	content, err := os.ReadFile(got.FilePath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw, content) || got.IsVideo || got.Format != "m4a" {
		t.Fatal("expected byte-identical M4A and audio metadata")
	}
}

func TestAutoDownloadMatchesCacheBeforeFormatBackfill(t *testing.T) {
	env := newAutoDownloadTestEnv(t)
	path := makeAudioFile(t, env.ffmpeg, filepath.Join(env.cacheDir, "source.mov"), "mov")
	song := env.createRemoteSong(t, "id", path)
	env.dl.SetAutoDownloadConfig(&AutoDownloadConfig{Enabled: true, ConvertRules: []AutoDownloadRule{{Sources: []string{"mov"}, Target: "mp3"}}})
	env.dl.TryAutoDownload(context.Background(), song)
	got := env.reloadSong(t, song.ID)
	assertLocalFile(t, got, ".mp3")
}

func TestConcurrentDownloadFileRollback(t *testing.T) {
	env := newAutoDownloadTestEnv(t)
	dst := filepath.Join(env.musicDir, "song.mp3")
	song := env.createRemoteSong(t, "id", "")
	type result struct {
		path string
		err  error
	}
	const count = 8
	results := make(chan result, count)
	start := make(chan struct{})
	for i := range count {
		src := filepath.Join(env.cacheDir, fmt.Sprint(i))
		if err := os.WriteFile(src, []byte{byte(i)}, 0600); err != nil {
			t.Fatal(err)
		}
		go func() {
			<-start
			path, err := copyDownloadFile(src, dst)
			results <- result{path, err}
		}()
	}
	close(start)
	var paths []string
	for range count {
		r := <-results
		if r.err != nil {
			t.Fatal(r.err)
		}
		paths = append(paths, r.path)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := env.dl.commitDownload(cancelled, song, paths[0]); err == nil {
		t.Fatal("expected database update failure")
	}
	if _, err := os.Stat(paths[0]); !os.IsNotExist(err) {
		t.Fatalf("rollback left %q: %v", paths[0], err)
	}
	seen := make(map[byte]bool)
	for _, path := range paths[1:] {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if len(data) != 1 || seen[data[0]] {
			t.Fatalf("overwritten download at %q", path)
		}
		seen[data[0]] = true
	}
}
