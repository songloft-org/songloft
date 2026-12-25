package jsplugin

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync/atomic"

	"songloft/internal/services"
)

const (
	// maxTranscodeStreamsPerPlugin 单插件并发转码流上限。
	//
	// 插件侧再叠一层上限（全局还有 seekStreamSem cap=4）：妙播这类场景每条流
	// 对应一次手机投放，插件自己再做多音箱 fanout，不应靠堆并发解决。
	maxTranscodeStreamsPerPlugin = 2
	// maxTranscodeInflight 同时在飞的 read 调用上限，防止插件并发读堆 goroutine。
	maxTranscodeInflight = 4
)

type managedTranscodeStream struct {
	id string
	// session 在 transcodeOpen 放锁之后才落定，active() / transcodeStream() 与
	// open / cancel / cleanup 并发读写，必须用原子指针而不是裸字段。
	session atomic.Pointer[services.PluginTranscodeSession]
}

// active 判断该流是否仍占用插件配额（会话未建立或已退出都不算）。
func (s *managedTranscodeStream) active() bool {
	session := s.session.Load()
	return session == nil || !session.Exited()
}

func (h *BridgeHandler) handleTranscode(action, data string) (string, error) {
	switch action {
	case "transcode.open":
		return h.transcodeOpen(data)
	case "transcode.write":
		return h.transcodeWrite(data)
	case "transcode.read":
		return h.transcodeRead(data)
	case "transcode.closeInput":
		return h.transcodeCloseInput(data)
	case "transcode.cancel":
		return h.transcodeCancel(data)
	case "transcode.result":
		return h.transcodeResult(data)
	default:
		return "", fmt.Errorf("unknown transcode action: %s", action)
	}
}

func (h *BridgeHandler) transcodeOpen(data string) (string, error) {
	var req struct {
		Input struct {
			Format string `json:"format"`
			Codec  string `json:"codec"`
		} `json:"input"`
		Output struct {
			Preset string `json:"preset"`
		} `json:"output"`
	}
	if err := json.Unmarshal([]byte(data), &req); err != nil {
		return "", fmt.Errorf("transcodeOpen: %w", err)
	}
	if h.cacheService == nil {
		return "", fmt.Errorf("transcodeOpen: transcode service unavailable")
	}

	// 先占位再启动：并发 open 不能同时通过配额检查。
	h.transcodeMu.Lock()
	if h.transcodeClosed {
		h.transcodeMu.Unlock()
		return "", fmt.Errorf("transcodeOpen: bridge closed")
	}
	active := 0
	h.transcodeStreams.Range(func(_, value any) bool {
		if value.(*managedTranscodeStream).active() {
			active++
		}
		return active < maxTranscodeStreamsPerPlugin
	})
	if active >= maxTranscodeStreamsPerPlugin {
		h.transcodeMu.Unlock()
		return "", fmt.Errorf("transcodeOpen: max %d transcode streams per plugin", maxTranscodeStreamsPerPlugin)
	}
	id := fmt.Sprintf("transcode-%d", h.transcodeSeq.Add(1))
	entry := &managedTranscodeStream{id: id}
	h.transcodeStreams.Store(id, entry)
	h.transcodeMu.Unlock()

	session, err := h.cacheService.OpenPluginTranscodeStream(context.Background(), services.PluginTranscodeOptions{
		InputFormat: req.Input.Format,
		InputCodec:  req.Input.Codec,
		Preset:      req.Output.Preset,
	})
	if err != nil {
		h.transcodeStreams.Delete(id)
		return "", fmt.Errorf("transcodeOpen: %w", err)
	}
	entry.session.Store(session)

	slog.Info("jsplugin: transcode stream opened",
		"plugin", h.service.plugin.EntryPath,
		"streamId", id,
		"inputFormat", req.Input.Format,
		"inputCodec", req.Input.Codec,
		"preset", req.Output.Preset)

	result, _ := json.Marshal(map[string]any{
		"streamId": id,
		"presets":  services.PluginTranscodePresets(),
	})
	return string(result), nil
}

func (h *BridgeHandler) transcodeStream(data string) (*managedTranscodeStream, error) {
	var req struct {
		StreamID string `json:"streamId"`
	}
	if err := json.Unmarshal([]byte(data), &req); err != nil {
		return nil, fmt.Errorf("transcode: %w", err)
	}
	return h.transcodeStreamByID(req.StreamID)
}

// transcodeStreamByID 按已解析的 streamId 取流：transcodeWrite 已经在自己的分支里
// 解析过 params（含整块 base64），不能再解析第二遍。
func (h *BridgeHandler) transcodeStreamByID(id string) (*managedTranscodeStream, error) {
	value, ok := h.transcodeStreams.Load(id)
	if !ok {
		return nil, fmt.Errorf("transcode: stream %q not found", id)
	}
	entry := value.(*managedTranscodeStream)
	if entry.session.Load() == nil {
		return nil, fmt.Errorf("transcode: stream %q is not ready", id)
	}
	return entry, nil
}

func (h *BridgeHandler) transcodeWrite(data string) (string, error) {
	var req struct {
		StreamID string `json:"streamId"`
		Data     string `json:"data"`
	}
	if err := json.Unmarshal([]byte(data), &req); err != nil {
		return "", fmt.Errorf("transcodeWrite: %w", err)
	}
	if len(req.Data) > base64.StdEncoding.EncodedLen(services.PluginTranscodeMaxWriteBytes) {
		return "", fmt.Errorf("transcodeWrite: chunk exceeds %d bytes", services.PluginTranscodeMaxWriteBytes)
	}
	payload, err := base64.StdEncoding.DecodeString(req.Data)
	if err != nil {
		return "", fmt.Errorf("transcodeWrite: invalid base64 data")
	}
	entry, err := h.transcodeStreamByID(req.StreamID)
	if err != nil {
		return "", err
	}
	if err := entry.session.Load().WriteInput(payload); err != nil {
		return "", err
	}
	return "", nil
}

func (h *BridgeHandler) transcodeRead(data string) (string, error) {
	if h.transcodeInflight.Add(1) > maxTranscodeInflight {
		h.transcodeInflight.Add(-1)
		return "", fmt.Errorf("transcodeRead: too many concurrent read calls (max %d)", maxTranscodeInflight)
	}
	defer h.transcodeInflight.Add(-1)

	entry, err := h.transcodeStream(data)
	if err != nil {
		return "", err
	}
	chunk, err := entry.session.Load().Read()
	switch {
	case errors.Is(err, io.EOF):
		return `{"done":true}`, nil
	case err != nil:
		return "", fmt.Errorf("transcodeRead: %w", err)
	}
	// 手写帧而不是 json.Marshal(map)+string()：省掉 map 分配、key 排序和一次整帧
	// 拷贝（实测 576 B 块 2.3×、14 allocs → 3 allocs）。base64 不含需转义字符。
	var sb strings.Builder
	sb.Grow(base64.StdEncoding.EncodedLen(len(chunk)) + 32)
	sb.WriteString(`{"done":false,"data":"`)
	sb.WriteString(base64.StdEncoding.EncodeToString(chunk))
	sb.WriteString(`"}`)
	return sb.String(), nil
}

func (h *BridgeHandler) transcodeCloseInput(data string) (string, error) {
	entry, err := h.transcodeStream(data)
	if err != nil {
		return "", err
	}
	if err := entry.session.Load().CloseInput(); err != nil {
		return "", err
	}
	return "", nil
}

func (h *BridgeHandler) transcodeCancel(data string) (string, error) {
	var req struct {
		StreamID string `json:"streamId"`
	}
	if err := json.Unmarshal([]byte(data), &req); err != nil {
		return "", fmt.Errorf("transcodeCancel: %w", err)
	}
	value, ok := h.transcodeStreams.LoadAndDelete(req.StreamID)
	if !ok {
		// 幂等：result() 之后、重复 cancel、插件已卸载都视作已结束。
		return "", nil
	}
	entry := value.(*managedTranscodeStream)
	if session := entry.session.Load(); session != nil {
		session.Cancel()
	}
	slog.Info("jsplugin: transcode stream cancelled",
		"plugin", h.service.plugin.EntryPath, "streamId", entry.id)
	return "", nil
}

func (h *BridgeHandler) transcodeResult(data string) (string, error) {
	entry, err := h.transcodeStream(data)
	if err != nil {
		return "", err
	}
	session := entry.session.Load()
	result := session.Result()
	session.LogSessionEnd(h.service.plugin.EntryPath, entry.id)
	// result 之后条目不再需要（stderr 环形缓冲等）：摘除避免内存残留；
	// cancel() 幂等，插件后调 cancel() 不会报错。
	h.transcodeStreams.CompareAndDelete(entry.id, entry)
	encoded, _ := json.Marshal(map[string]any{
		"exitCode": result.ExitCode,
		"stderr":   result.Stderr,
		"error":    exitErrString(result.Err),
	})
	return string(encoded), nil
}

func (h *BridgeHandler) cleanupTranscodeStreams() {
	h.transcodeMu.Lock()
	h.transcodeClosed = true
	h.transcodeMu.Unlock()

	h.transcodeStreams.Range(func(key, value any) bool {
		entry := value.(*managedTranscodeStream)
		h.transcodeStreams.Delete(key)
		if session := entry.session.Load(); session != nil {
			session.Cancel()
			slog.Info("jsplugin: cancelled transcode stream on cleanup",
				"plugin", h.service.plugin.EntryPath, "streamId", entry.id)
		}
		return true
	})
}
