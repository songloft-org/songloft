package jsplugin

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"songloft/internal/database/testutil"
	"songloft/internal/models"
	"songloft/internal/services"
)

// newTestTranscodeHandler 构造带 CacheService 的 BridgeHandler（transcode.* 需要它）。
func newTestTranscodeHandler(t *testing.T, permissions []string, ffmpegPath string) *BridgeHandler {
	t.Helper()
	db := testutil.OpenMemoryDB(t)
	plugin := &models.JSPlugin{
		EntryPath:   "test-transcode-plugin",
		Permissions: permissions,
	}
	scheduler := NewServiceScheduler(1)
	t.Cleanup(func() { scheduler.Close() })

	svc := &JSService{plugin: plugin, scheduler: scheduler}
	if err := scheduler.RegisterService(plugin.EntryPath, &discardHandler{}, 64); err != nil {
		t.Fatalf("RegisterService: %v", err)
	}
	h := NewBridgeHandler(svc, t.TempDir(), db, nil, nil, nil, nil, nil, "", "", "")
	cache := services.NewCacheService(t.TempDir(), services.NewConfigService(db.ConfigRepository()))
	if ffmpegPath != "" {
		cache.SetFFmpegPath(ffmpegPath)
	}
	h.SetCacheService(cache)
	return h
}

// writeFakeFFmpeg 写一个把 stdin 原样吐到 stdout 的假 FFmpeg，用于确定性单测。
func writeFakeFFmpeg(t *testing.T, script string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fake-ffmpeg")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake ffmpeg: %v", err)
	}
	return path
}

func openTranscode(t *testing.T, h *BridgeHandler, request string) string {
	t.Helper()
	result, err := h.transcodeOpen(request)
	if err != nil {
		t.Fatalf("transcodeOpen(%s): %v", request, err)
	}
	var info struct {
		StreamID string   `json:"streamId"`
		Presets  []string `json:"presets"`
	}
	if err := json.Unmarshal([]byte(result), &info); err != nil {
		t.Fatalf("decode open result: %v", err)
	}
	if info.StreamID == "" {
		t.Fatal("open result missing streamId")
	}
	if len(info.Presets) == 0 {
		t.Fatal("open result missing preset list")
	}
	return info.StreamID
}

func writeTranscode(t *testing.T, h *BridgeHandler, streamID string, payload []byte) {
	t.Helper()
	request, _ := json.Marshal(map[string]string{
		"streamId": streamID,
		"data":     base64.StdEncoding.EncodeToString(payload),
	})
	if _, err := h.transcodeWrite(string(request)); err != nil {
		t.Fatalf("transcodeWrite: %v", err)
	}
}

func readTranscodeChunk(h *BridgeHandler, streamID string) ([]byte, error) {
	result, err := h.transcodeRead(`{"streamId":"` + streamID + `"}`)
	if err != nil {
		return nil, err
	}
	var chunk struct {
		Done bool   `json:"done"`
		Data string `json:"data"`
	}
	if err := json.Unmarshal([]byte(result), &chunk); err != nil {
		return nil, err
	}
	if chunk.Done {
		return nil, io.EOF
	}
	return base64.StdEncoding.DecodeString(chunk.Data)
}

func readAllTranscode(t *testing.T, h *BridgeHandler, streamID string) []byte {
	t.Helper()
	var output []byte
	for {
		decoded, err := readTranscodeChunk(h, streamID)
		if err == io.EOF {
			return output
		}
		if err != nil {
			t.Fatalf("transcodeRead: %v", err)
		}
		output = append(output, decoded...)
	}
}

func TestTranscodeRoundTripWithFakeFFmpeg(t *testing.T) {
	h := newTestTranscodeHandler(t, []string{PermTranscode}, writeFakeFFmpeg(t, "#!/bin/sh\nexec cat\n"))
	t.Cleanup(h.Cleanup)

	streamID := openTranscode(t, h, `{"input":{"format":"auto"},"output":{"preset":"mp3-192k"}}`)
	writeTranscode(t, h, streamID, []byte("hello transcode"))
	if _, err := h.transcodeCloseInput(`{"streamId":"` + streamID + `"}`); err != nil {
		t.Fatalf("transcodeCloseInput: %v", err)
	}

	if output := readAllTranscode(t, h, streamID); string(output) != "hello transcode" {
		t.Fatalf("output = %q, want round-tripped input", output)
	}

	result, err := h.transcodeResult(`{"streamId":"` + streamID + `"}`)
	if err != nil {
		t.Fatalf("transcodeResult: %v", err)
	}
	var waited struct {
		ExitCode int    `json:"exitCode"`
		Stderr   string `json:"stderr"`
		Error    string `json:"error"`
	}
	if err := json.Unmarshal([]byte(result), &waited); err != nil {
		t.Fatalf("decode result: %v", err)
	}
	if waited.ExitCode != 0 || waited.Error != "" {
		t.Fatalf("result = %+v, want clean exit", waited)
	}
}

func TestTranscodeRoundTripWithRealFFmpeg(t *testing.T) {
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg unavailable")
	}
	if out, err := exec.Command(ffmpegPath, "-hide_banner", "-encoders").Output(); err != nil ||
		!strings.Contains(string(out), "libmp3lame") {
		t.Skip("ffmpeg lacks libmp3lame")
	}

	// 低码率的 AAC 静音流能暴露 FFmpeg 等待更多探测数据的问题。
	source := filepath.Join(t.TempDir(), "input.ts")
	generate := exec.Command(ffmpegPath, "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "anullsrc=r=48000:cl=stereo", "-t", "2",
		"-c:a", "aac", "-muxdelay", "0", "-f", "mpegts", source)
	if out, err := generate.CombinedOutput(); err != nil {
		t.Skipf("generate mpegts input failed: %v (%s)", err, out)
	}
	input, err := os.ReadFile(source)
	if err != nil {
		t.Fatalf("read generated input: %v", err)
	}

	h := newTestTranscodeHandler(t, []string{PermTranscode}, ffmpegPath)
	t.Cleanup(h.Cleanup)

	streamID := openTranscode(t, h, `{"input":{"format":"mpegts","codec":"aac"},"output":{"preset":"mp3-192k"}}`)
	for offset := 0; offset < len(input); offset += services.PluginTranscodeMaxWriteBytes {
		end := min(offset+services.PluginTranscodeMaxWriteBytes, len(input))
		writeTranscode(t, h, streamID, input[offset:end])
	}
	// 直播不会先关闭输入。先等到首个 MP3 块，再发 EOF 并排空剩余输出。
	var first []byte
	var readErr error
	received := make(chan struct{})
	go func() {
		first, readErr = readTranscodeChunk(h, streamID)
		close(received)
	}()
	select {
	case <-received:
		if readErr != nil {
			t.Fatalf("read before closing input: %v", readErr)
		}
		if len(first) == 0 {
			t.Fatal("empty MP3 chunk before closing input")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no MP3 output while MPEG-TS/AAC input remained open")
	}
	if _, err := h.transcodeCloseInput(`{"streamId":"` + streamID + `"}`); err != nil {
		t.Fatalf("transcodeCloseInput: %v", err)
	}

	output := append(first, readAllTranscode(t, h, streamID)...)
	if len(output) < 2 {
		t.Fatalf("ffmpeg produced only %d bytes", len(output))
	}
	// MP3 帧同步字：0xFF 后跟高 3 位为 1 的字节。
	if output[0] != 0xFF || output[1]&0xE0 != 0xE0 {
		t.Fatalf("output does not start with an MPEG audio frame sync: % x", output[:2])
	}

	result, err := h.transcodeResult(`{"streamId":"` + streamID + `"}`)
	if err != nil {
		t.Fatalf("transcodeResult: %v", err)
	}
	var waited struct {
		ExitCode int    `json:"exitCode"`
		Stderr   string `json:"stderr"`
		Error    string `json:"error"`
	}
	if err := json.Unmarshal([]byte(result), &waited); err != nil {
		t.Fatalf("decode result: %v", err)
	}
	if waited.ExitCode != 0 {
		t.Fatalf("ffmpeg exitCode = %d, stderr = %q, error = %q", waited.ExitCode, waited.Stderr, waited.Error)
	}
}

func TestTranscodeRejectsUnknownFormatCodecAndPreset(t *testing.T) {
	h := newTestTranscodeHandler(t, []string{PermTranscode}, writeFakeFFmpeg(t, "#!/bin/sh\nexec cat\n"))
	t.Cleanup(h.Cleanup)

	cases := []string{
		`{"input":{"format":"matroska"},"output":{"preset":"mp3-192k"}}`,
		`{"input":{"format":"mpegts","codec":"ac3"},"output":{"preset":"mp3-192k"}}`,
		`{"input":{"format":"mpegts"},"output":{"preset":"flac-lossless"}}`,
	}
	for _, request := range cases {
		if _, err := h.transcodeOpen(request); err == nil {
			t.Fatalf("open(%s) was accepted", request)
		}
	}

	// 未知字段被忽略而不是透传给 FFmpeg：插件拿不到任意参数。
	streamID := openTranscode(t, h,
		`{"input":{"format":"auto"},"output":{"preset":"mp3-128k"},"extra":"-vf scale"}`)
	if _, err := h.transcodeCancel(`{"streamId":"` + streamID + `"}`); err != nil {
		t.Fatalf("transcodeCancel: %v", err)
	}
}

func TestTranscodePerPluginQuota(t *testing.T) {
	h := newTestTranscodeHandler(t, []string{PermTranscode}, writeFakeFFmpeg(t, "#!/bin/sh\nexec cat\n"))
	t.Cleanup(h.Cleanup)

	for i := 0; i < maxTranscodeStreamsPerPlugin; i++ {
		openTranscode(t, h, `{"input":{"format":"auto"},"output":{"preset":"mp3-128k"}}`)
	}
	if _, err := h.transcodeOpen(`{"input":{"format":"auto"},"output":{"preset":"mp3-128k"}}`); err == nil {
		t.Fatal("open beyond per-plugin quota was accepted")
	}
}

func TestTranscodeCancelReleasesQuota(t *testing.T) {
	h := newTestTranscodeHandler(t, []string{PermTranscode}, writeFakeFFmpeg(t, "#!/bin/sh\nexec cat\n"))
	t.Cleanup(h.Cleanup)

	streamID := openTranscode(t, h, `{"input":{"format":"auto"},"output":{"preset":"mp3-128k"}}`)
	if _, err := h.transcodeCancel(`{"streamId":"` + streamID + `"}`); err != nil {
		t.Fatalf("transcodeCancel: %v", err)
	}
	// cancel 后流已注销。
	if _, err := h.transcodeRead(`{"streamId":"` + streamID + `"}`); err == nil {
		t.Fatal("read after cancel was accepted")
	}
	// 配额已归还：可以开满 maxTranscodeStreamsPerPlugin 个。
	for i := 0; i < maxTranscodeStreamsPerPlugin; i++ {
		openTranscode(t, h, `{"input":{"format":"auto"},"output":{"preset":"mp3-128k"}}`)
	}
}

func TestTranscodeRequiresConfiguredFFmpeg(t *testing.T) {
	h := newTestTranscodeHandler(t, []string{PermTranscode}, "")
	t.Cleanup(h.Cleanup)

	if _, err := h.transcodeOpen(`{"input":{"format":"auto"},"output":{"preset":"mp3-192k"}}`); err == nil {
		t.Fatal("open succeeded without configured ffmpeg")
	}
}

func TestTranscodeRequiresPermission(t *testing.T) {
	h := newTestTranscodeHandler(t, []string{PermNet}, writeFakeFFmpeg(t, "#!/bin/sh\nexec cat\n"))
	t.Cleanup(h.Cleanup)

	_, err := h.HandleBridgeCall("transcode.open", `{"input":{"format":"auto"},"output":{"preset":"mp3-192k"}}`)
	if err == nil || !strings.Contains(err.Error(), PermTranscode) {
		t.Fatalf("error = %v, want permission %s", err, PermTranscode)
	}
}

func TestTranscodeWriteChunkLimit(t *testing.T) {
	h := newTestTranscodeHandler(t, []string{PermTranscode}, writeFakeFFmpeg(t, "#!/bin/sh\nexec cat\n"))
	t.Cleanup(h.Cleanup)

	streamID := openTranscode(t, h, `{"input":{"format":"auto"},"output":{"preset":"mp3-128k"}}`)
	request, _ := json.Marshal(map[string]string{
		"streamId": streamID,
		"data":     base64.StdEncoding.EncodeToString(make([]byte, services.PluginTranscodeMaxWriteBytes+1)),
	})
	if _, err := h.transcodeWrite(string(request)); err == nil {
		t.Fatal("oversized transcode write was accepted")
	}
}

func TestTranscodeResultReportsFFmpegStderr(t *testing.T) {
	h := newTestTranscodeHandler(t, []string{PermTranscode},
		writeFakeFFmpeg(t, "#!/bin/sh\necho 'encoder not found' >&2\nexec cat\n"))
	t.Cleanup(h.Cleanup)

	streamID := openTranscode(t, h, `{"input":{"format":"auto"},"output":{"preset":"mp3-128k"}}`)
	if _, err := h.transcodeCloseInput(`{"streamId":"` + streamID + `"}`); err != nil {
		t.Fatalf("transcodeCloseInput: %v", err)
	}
	_ = readAllTranscode(t, h, streamID)

	result, err := h.transcodeResult(`{"streamId":"` + streamID + `"}`)
	if err != nil {
		t.Fatalf("transcodeResult: %v", err)
	}
	var waited struct {
		Stderr string `json:"stderr"`
	}
	if err := json.Unmarshal([]byte(result), &waited); err != nil {
		t.Fatalf("decode result: %v", err)
	}
	if !strings.Contains(waited.Stderr, "encoder not found") {
		t.Fatalf("stderr = %q, want ffmpeg diagnostic", waited.Stderr)
	}
}

func TestTranscodeReadInflightIsBounded(t *testing.T) {
	h := newTestTranscodeHandler(t, []string{PermTranscode}, writeFakeFFmpeg(t, "#!/bin/sh\nexec cat\n"))
	t.Cleanup(h.Cleanup)

	streamID := openTranscode(t, h, `{"input":{"format":"auto"},"output":{"preset":"mp3-128k"}}`)

	// cat 不产出数据：read 会阻塞，inflight 上限必须拦住多余调用。
	blocked := make(chan struct{}, maxTranscodeInflight)
	for i := 0; i < maxTranscodeInflight; i++ {
		go func() {
			_, _ = h.transcodeRead(`{"streamId":"` + streamID + `"}`)
			blocked <- struct{}{}
		}()
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if h.transcodeInflight.Load() >= maxTranscodeInflight {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	if _, err := h.transcodeRead(`{"streamId":"` + streamID + `"}`); err == nil ||
		!strings.Contains(err.Error(), "too many concurrent") {
		t.Fatalf("error = %v, want inflight limit error", err)
	}
}
