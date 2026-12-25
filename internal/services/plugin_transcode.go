package services

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"

	"songloft/internal/mediaexec"
)

// 插件转码流（songloft.transcode.openStream）的实现。
//
// 与 StreamTranscodedURL / StreamSeekedMP3 的区别：输入不是 URL 或本地文件，而是插件
// 逐块推入的字节（手机投放的 MPEG-TS/AAC），输出由插件逐块读走做多音箱 fanout。
// 因此 FFmpeg 路径、命令参数与并发预算全部由宿主管理，插件拿不到任意参数，
// 也就不需要（也不允许）自己 command.spawn 一个 FFmpeg。

const (
	// PluginTranscodeMaxWriteBytes 单次 write() 的输入上限。
	PluginTranscodeMaxWriteBytes = 64 << 10
	// PluginTranscodeChunkBytes 单次 read() 的输出分块上限。
	PluginTranscodeChunkBytes = 16 << 10
	// PluginTranscodeStderrBytes 保留的 FFmpeg stderr 尾部字节数，用于诊断。
	PluginTranscodeStderrBytes = 64 << 10
	// pluginTranscodeWaitDelay 进程退出后等待管道收尾的宽限，避免管道残留挂住 Wait。
	pluginTranscodeWaitDelay = 2 * time.Second
)

// ErrPluginTranscodeUnavailable 表示转码流无法开始（FFmpeg 未配置 / 不支持流式输入 /
// 并发已满 / 参数不在白名单内）。调用方拿到此错误时会话尚未创建，可直接向插件报错。
var ErrPluginTranscodeUnavailable = errors.New("plugin transcode unavailable")

// pluginTranscodePresets 输出预设白名单：名字 → MP3 CBR 码率（kbps）。
//
// 只暴露具名预设而不暴露 format/profile 组合，是为了不让插件拼出任意 FFmpeg 参数：
// 输出固定为 libmp3lame CBR + 48kHz 立体声 + 关闭 Xing/ID3 头 + 逐包 flush，
// 与 miplay-receiver v0.2.0 实机验证过的参数保持一致（pipe 不可 seek，音箱靠
// 「首帧码率 × 字节数」估算时长，VBR 会让估算偏差 7%+）。
var pluginTranscodePresets = map[string]int{
	"mp3-128k": 128,
	"mp3-192k": 192,
	"mp3-320k": 320,
}

// pluginTranscodeInputFormats 输入容器白名单。auto 交给 FFmpeg 自行探测。
var pluginTranscodeInputFormats = map[string]bool{
	"auto":   true,
	"mpegts": true,
	"adts":   true,
	"mp3":    true,
	"wav":    true,
	"flac":   true,
	"ogg":    true,
}

// pluginTranscodeInputCodecs 输入编码白名单（空表示由 FFmpeg 自行识别）。
var pluginTranscodeInputCodecs = map[string]bool{
	"":          true,
	"aac":       true,
	"mp3":       true,
	"opus":      true,
	"flac":      true,
	"pcm_s16le": true,
	"pcm_s24le": true,
}

// PluginTranscodeOptions 插件转码流参数。三个字段都必须在白名单内。
type PluginTranscodeOptions struct {
	// InputFormat 输入容器，见 pluginTranscodeInputFormats。
	InputFormat string
	// InputCodec 输入音频编码提示，见 pluginTranscodeInputCodecs；空表示自动识别。
	InputCodec string
	// Preset 输出预设，见 pluginTranscodePresets。
	Preset string
}

// PluginTranscodeResult 会话收尾信息，用于插件诊断 FFmpeg 失败原因。
type PluginTranscodeResult struct {
	ExitCode int
	Stderr   string
	Err      error
}

// PluginTranscodeSession 一个带背压的流式转码会话。
//
// 生命周期：Write 推入输入 → CloseInput 声明 EOF → Read 读到 io.EOF 表示输出已 flush 完
// → Result 取退出码与 stderr。任何时刻 Cancel 可立即终止进程。
//
// 背压：stdin 写满时 Write 阻塞（FFmpeg 消费不过来自然反压到插件）；
// stdout 只缓冲一个分块，插件不读时读循环阻塞，FFmpeg 随之阻塞。
type PluginTranscodeSession struct {
	cmd    *mediaexec.Command
	cancel context.CancelFunc

	stdin      io.WriteCloser
	stdoutPipe io.ReadCloser
	stdout     chan []byte
	stdoutDone chan struct{}
	waitDone   chan struct{}
	stopCh     chan struct{}
	stopOnce   sync.Once

	releaseOnce sync.Once

	stdinMu     sync.Mutex
	stdinClosed bool
	readMu      sync.Mutex

	stderrMu sync.Mutex
	stderr   []byte

	exitMu   sync.Mutex
	exitCode int
	exitErr  error
}

// PluginTranscodePresets 返回可用输出预设名（供文档与错误提示使用）。
func PluginTranscodePresets() []string {
	names := make([]string, 0, len(pluginTranscodePresets))
	for name := range pluginTranscodePresets {
		names = append(names, name)
	}
	return names
}

// OpenPluginTranscodeStream 启动一个插件转码流会话。
//
// 并发预算与 URL 转码 / seek / 均衡流共享 seekStreamSem（cap=4）：都是长存活全解码
// FFmpeg 进程，统一 CPU 上限。满了直接报错而不排队——排队意味着音箱干等。
func (c *CacheService) OpenPluginTranscodeStream(ctx context.Context, opts PluginTranscodeOptions) (*PluginTranscodeSession, error) {
	format := strings.ToLower(strings.TrimSpace(opts.InputFormat))
	if format == "" {
		format = "auto"
	}
	codec := strings.ToLower(strings.TrimSpace(opts.InputCodec))
	preset := strings.ToLower(strings.TrimSpace(opts.Preset))
	if preset == "" {
		preset = "mp3-192k"
	}
	if !pluginTranscodeInputFormats[format] {
		return nil, fmt.Errorf("%w: unsupported input format %q", ErrPluginTranscodeUnavailable, opts.InputFormat)
	}
	if !pluginTranscodeInputCodecs[codec] {
		return nil, fmt.Errorf("%w: unsupported input codec %q", ErrPluginTranscodeUnavailable, opts.InputCodec)
	}
	bitrate, ok := pluginTranscodePresets[preset]
	if !ok {
		return nil, fmt.Errorf("%w: unsupported output preset %q", ErrPluginTranscodeUnavailable, opts.Preset)
	}

	ffmpegPath := c.getFFmpegPath()
	if ffmpegPath == "" {
		return nil, fmt.Errorf("%w: ffmpeg not configured", ErrPluginTranscodeUnavailable)
	}
	if mediaexec.Native {
		// iOS Bundle 链接的是原生 FFmpeg 库，没有 stdin 管道可用。
		return nil, fmt.Errorf("%w: native FFmpeg build cannot stream from stdin", ErrPluginTranscodeUnavailable)
	}

	select {
	case seekStreamSem <- struct{}{}:
	default:
		return nil, fmt.Errorf("%w: %d concurrent transcode streams already running",
			ErrPluginTranscodeUnavailable, seekStreamMaxConcurrent)
	}

	runCtx, cancel := context.WithCancel(ctx)
	cmd := mediaexec.FFmpeg(runCtx, ffmpegPath, pluginTranscodeArgs(format, codec, bitrate)...)
	cmd.WaitDelay = pluginTranscodeWaitDelay

	session := &PluginTranscodeSession{
		cmd:        cmd,
		cancel:     cancel,
		stdout:     make(chan []byte, 1),
		stdoutDone: make(chan struct{}),
		waitDone:   make(chan struct{}),
		stopCh:     make(chan struct{}),
	}
	// stderr 直接接到会话的环形缓冲：不需要 pipe，也就不会因为没人读 stderr 卡住进程。
	cmd.Stderr = session

	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		session.releaseSlot()
		return nil, fmt.Errorf("%w: stdin pipe: %v", ErrPluginTranscodeUnavailable, err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		_ = stdin.Close()
		session.releaseSlot()
		return nil, fmt.Errorf("%w: stdout pipe: %v", ErrPluginTranscodeUnavailable, err)
	}
	session.stdin = stdin
	session.stdoutPipe = stdout

	if err := cmd.Start(); err != nil {
		cancel()
		_ = stdin.Close()
		_ = stdout.Close()
		session.releaseSlot()
		return nil, fmt.Errorf("%w: start: %v", ErrPluginTranscodeUnavailable, err)
	}

	go session.readStdout()
	go session.wait()
	return session, nil
}

// pluginTranscodeArgs 组装 FFmpeg 参数。
//
// 声明了具体容器时启用实时流参数。auto 保留 FFmpeg 默认探测窗口。
func pluginTranscodeArgs(format, codec string, bitrate int) []string {
	args := []string{"-hide_banner", "-loglevel", "error", "-nostdin"}
	if format != "auto" {
		args = append(args, "-f", format)
	}
	if codec != "" {
		args = append(args, "-c:a", codec)
	}
	if format != "auto" {
		analyzeDuration := "0"
		if format == "mpegts" && codec == "aac" {
			// 0 让 FFmpeg 自选分析时长，低码率直播可能一直等到 EOF 才出首帧。
			// 容器和编码都已明确，使用最短正值（微秒）以便尽早开始转码。
			analyzeDuration = "1"
		}
		args = append(args, "-flags", "low_delay", "-probesize", "4096", "-analyzeduration", analyzeDuration)
	}
	return append(args,
		"-i", "pipe:0",
		"-map", "0:a:0", "-vn",
		"-c:a", "libmp3lame", "-b:a", fmt.Sprintf("%dk", bitrate),
		"-ar", "48000", "-ac", "2",
		"-write_xing", "0", "-id3v2_version", "0", "-flush_packets", "1",
		"-f", "mp3", "pipe:1",
	)
}

// Write 实现 io.Writer，把 FFmpeg stderr 收进有界环形缓冲。
func (s *PluginTranscodeSession) Write(data []byte) (int, error) {
	s.stderrMu.Lock()
	defer s.stderrMu.Unlock()
	if len(data) >= PluginTranscodeStderrBytes {
		s.stderr = append(s.stderr[:0], data[len(data)-PluginTranscodeStderrBytes:]...)
		return len(data), nil
	}
	if overflow := len(s.stderr) + len(data) - PluginTranscodeStderrBytes; overflow > 0 {
		copy(s.stderr, s.stderr[overflow:])
		s.stderr = s.stderr[:len(s.stderr)-overflow]
	}
	s.stderr = append(s.stderr, data...)
	return len(data), nil
}

func (s *PluginTranscodeSession) stderrText() string {
	s.stderrMu.Lock()
	defer s.stderrMu.Unlock()
	return string(s.stderr)
}

func (s *PluginTranscodeSession) readStdout() {
	defer close(s.stdoutDone)
	defer close(s.stdout)
	buffer := make([]byte, PluginTranscodeChunkBytes)
	for {
		n, err := s.stdoutPipe.Read(buffer)
		if n > 0 {
			chunk := append([]byte(nil), buffer[:n]...)
			select {
			case s.stdout <- chunk:
			case <-s.stopCh:
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func (s *PluginTranscodeSession) wait() {
	<-s.stdoutDone
	err := s.cmd.Wait()
	s.exitMu.Lock()
	s.exitErr = err
	if state := s.cmd.ProcessState(); state != nil {
		s.exitCode = state.ExitCode()
	} else if err != nil {
		s.exitCode = -1
	}
	s.exitMu.Unlock()
	close(s.waitDone)
	// 进程结束即归还槽位：会话不再占用全局转码预算，即使插件忘记 cancel()。
	s.releaseSlot()
}

func (s *PluginTranscodeSession) releaseSlot() {
	s.releaseOnce.Do(func() { <-seekStreamSem })
}

// WriteInput 把一块输入送入 FFmpeg stdin。FFmpeg 消费不过来时阻塞（背压）。
func (s *PluginTranscodeSession) WriteInput(p []byte) error {
	if len(p) == 0 {
		return nil
	}
	if len(p) > PluginTranscodeMaxWriteBytes {
		return fmt.Errorf("plugin transcode write: chunk exceeds %d bytes", PluginTranscodeMaxWriteBytes)
	}
	s.stdinMu.Lock()
	defer s.stdinMu.Unlock()
	if s.stdinClosed {
		return errors.New("plugin transcode write: input is closed")
	}
	for len(p) > 0 {
		n, err := s.stdin.Write(p)
		if err != nil {
			return fmt.Errorf("plugin transcode write: %w", err)
		}
		p = p[n:]
	}
	return nil
}

// Read 读取一块转码输出。输出已 flush 完时返回 io.EOF。
func (s *PluginTranscodeSession) Read() ([]byte, error) {
	s.readMu.Lock()
	defer s.readMu.Unlock()
	chunk, ok := <-s.stdout
	if !ok {
		return nil, io.EOF
	}
	return chunk, nil
}

// CloseInput 声明输入结束（EOF），FFmpeg 会 flush 剩余输出；之后仍应继续 Read 直到 io.EOF。
func (s *PluginTranscodeSession) CloseInput() error {
	s.stdinMu.Lock()
	defer s.stdinMu.Unlock()
	if s.stdinClosed {
		return nil
	}
	s.stdinClosed = true
	return s.stdin.Close()
}

// Cancel 立即终止 FFmpeg 并释放资源。幂等。
func (s *PluginTranscodeSession) Cancel() {
	s.stopOnce.Do(func() {
		close(s.stopCh)
		s.cancel()
		s.stdinMu.Lock()
		if !s.stdinClosed {
			s.stdinClosed = true
			_ = s.stdin.Close()
		}
		s.stdinMu.Unlock()
		_ = s.stdoutPipe.Close()
	})
	<-s.waitDone
	s.releaseSlot()
}

// Exited 报告 FFmpeg 是否已经退出（用于配额统计：已退出的会话不再占用名额）。
func (s *PluginTranscodeSession) Exited() bool {
	select {
	case <-s.waitDone:
		return true
	default:
		return false
	}
}

// Result 等待 FFmpeg 退出并返回退出码与 stderr 尾部。
func (s *PluginTranscodeSession) Result() PluginTranscodeResult {
	<-s.waitDone
	s.exitMu.Lock()
	exitCode, exitErr := s.exitCode, s.exitErr
	s.exitMu.Unlock()
	return PluginTranscodeResult{ExitCode: exitCode, Stderr: s.stderrText(), Err: exitErr}
}

// LogSessionEnd 记录会话结束信息，便于排查 FFmpeg 失败（缺编码器、输入不可解码等）。
func (s *PluginTranscodeSession) LogSessionEnd(plugin, streamID string) {
	result := s.Result()
	stderr := strings.TrimSpace(result.Stderr)
	if result.Err == nil && stderr == "" {
		return
	}
	slog.Warn("jsplugin: transcode stream ended abnormally",
		"plugin", plugin, "streamId", streamID,
		"exitCode", result.ExitCode, "stderr", stderr, "error", result.Err)
}
