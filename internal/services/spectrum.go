package services

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"songloft/internal/mediaexec"
)

// SpectrumService 把本地音频分析成 SPC1 频谱文件，按 song id 存储。
// 文件是派生产物：音频变了可重算，不进数据库，不参与备份。
type SpectrumService struct {
	dir        string
	ffmpegPath func() string
	mu         sync.Mutex              // 同一首歌不重复计算
	inFlight   map[int64]chan struct{} // 同一首歌的生成任务，值为完成信号
}

// NewSpectrumService 创建频谱服务。dir 为存储目录（通常是 <dataDir>/spectra）。
func NewSpectrumService(dir string) *SpectrumService {
	return &SpectrumService{
		dir:      dir,
		inFlight: make(map[int64]chan struct{}),
		ffmpegPath: func() string {
			if v := configuredFFmpegPath.Load(); v != nil && v.(string) != "" {
				return v.(string)
			}
			return "ffmpeg"
		},
	}
}

// Path 返回某首歌的频谱文件路径。
func (s *SpectrumService) Path(songID int64) string {
	return filepath.Join(s.dir, strconv.FormatInt(songID, 10)+".spc")
}

// Exists 判断频谱文件是否已生成。
func (s *SpectrumService) Exists(songID int64) bool {
	st, err := os.Stat(s.Path(songID))
	return err == nil && st.Size() > spectrumHeaderSize
}

// Read 读取频谱二进制。
func (s *SpectrumService) Read(songID int64) ([]byte, error) {
	return os.ReadFile(s.Path(songID))
}

// Generate 为单曲生成频谱。sourcePath 是本地音频绝对路径；
// startSeconds/endSeconds 用于 CUE 轨截取（都传 0 表示整首）。
// 已存在且 force=false 时跳过。
func (s *SpectrumService) Generate(ctx context.Context, songID int64, sourcePath string, startSeconds, endSeconds float64, force bool) error {
	if !force && s.Exists(songID) {
		return nil
	}
	s.mu.Lock()
	if ch, ok := s.inFlight[songID]; ok {
		s.mu.Unlock()
		// 已在算：等待发起方完成，避免调用方立刻 Read 到还没写完的文件。
		select {
		case <-ch:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	done := make(chan struct{})
	s.inFlight[songID] = done
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.inFlight, songID)
		close(done)
		s.mu.Unlock()
	}()

	if sourcePath == "" {
		return fmt.Errorf("spectrum: empty source path for song %d", songID)
	}
	if _, err := os.Stat(sourcePath); err != nil {
		return fmt.Errorf("spectrum: source missing: %w", err)
	}

	pcm, err := s.extractPCM(ctx, sourcePath, startSeconds, endSeconds)
	if err != nil {
		return err
	}
	if len(pcm) < spectrumFFTSize*2 {
		return fmt.Errorf("spectrum: audio too short (%d bytes)", len(pcm))
	}

	data := analyzePCM(pcm)
	if len(data.frames) == 0 {
		return fmt.Errorf("spectrum: no frames produced")
	}

	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return fmt.Errorf("spectrum: mkdir: %w", err)
	}
	tmp := s.Path(songID) + ".tmp"
	if err := os.WriteFile(tmp, data.encode(), 0o644); err != nil {
		return fmt.Errorf("spectrum: write: %w", err)
	}
	if err := os.Rename(tmp, s.Path(songID)); err != nil {
		return fmt.Errorf("spectrum: rename: %w", err)
	}
	slog.Debug("spectrum generated", "song", songID, "frames", len(data.frames))
	return nil
}

// extractPCM 用 ffmpeg 把音频降采样成 8kHz 单声道 s16le，直接读 stdout。
func (s *SpectrumService) extractPCM(ctx context.Context, sourcePath string, startSeconds, endSeconds float64) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()

	args := make([]string, 0, 14)
	if startSeconds > 0 {
		args = append(args, "-ss", strconv.FormatFloat(startSeconds, 'f', 3, 64))
	}
	args = append(args, "-i", sourcePath, "-map", "0:a:0", "-vn", "-ac", "1",
		"-ar", strconv.Itoa(spectrumSampleRate))
	if endSeconds > startSeconds {
		dur := endSeconds - startSeconds
		// -t 是输出选项，放在 -i 之后、输出 "-" 之前（CUE 轨不越界）。
		args = append(args, "-t", strconv.FormatFloat(dur, 'f', 3, 64))
	}
	args = append(args, "-f", "s16le", "-acodec", "pcm_s16le", "-")

	cmd := mediaexec.FFmpeg(ctx, s.ffmpegPath(), args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("spectrum ffmpeg: %w (%s)", err, tailString(stderr.String(), 300))
	}
	// 用 ReadAll 语义确保完整读取（stdout 已是 buffer）。
	data, err := io.ReadAll(bytes.NewReader(stdout.Bytes()))
	if err != nil {
		return nil, fmt.Errorf("spectrum read pcm: %w", err)
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("spectrum ffmpeg returned empty pcm")
	}
	return data, nil
}

// Prune 删除不与 validIDs 对应的频谱文件（含残留 .tmp）。
// 曲库删除歌曲后，派生的 .spc 不会自动消失，调用方可在批量生成结束时清理。
// 返回删除的文件数。
func (s *SpectrumService) Prune(validIDs map[int64]bool) (int, error) {
	entries, err := os.ReadDir(s.dir)
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	removed := 0
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		isTmp := strings.HasSuffix(name, ".tmp")
		base := name
		if isTmp {
			base = strings.TrimSuffix(base, ".tmp")
		}
		if !strings.HasSuffix(base, ".spc") {
			continue
		}
		base = strings.TrimSuffix(base, ".spc")
		id, err := strconv.ParseInt(base, 10, 64)
		if err != nil {
			continue
		}
		if !isTmp && validIDs[id] {
			continue
		}
		if err := os.Remove(filepath.Join(s.dir, name)); err != nil && !os.IsNotExist(err) {
			return removed, err
		}
		removed++
	}
	return removed, nil
}

// Delete 删除某首歌的频谱文件。
func (s *SpectrumService) Delete(songID int64) error {
	err := os.Remove(s.Path(songID))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

func tailString(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}
