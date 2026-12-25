package jsplugin

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// maxResponseStreamsPerPlugin 每插件并发的 router 流式响应上限。
	// 妙播场景下它等于同时拉流的音箱数；超限在 open 阶段直接报错，宿主回 503。
	maxResponseStreamsPerPlugin = 8
	// defaultResponseStreamWriteTimeout 单次 write 的慢客户端超时。
	defaultResponseStreamWriteTimeout = 10 * time.Second
	// defaultResponseStreamRespondTimeout open 之后迟迟不 respond() 的兜底；
	// respond 之后不再设总时长上限（直播流可以跑几小时）。
	defaultResponseStreamRespondTimeout = 30 * time.Second
	// maxResponseStreamWriteBytes 单次 write 的响应体分块上限。
	maxResponseStreamWriteBytes = 1 << 20
	// responseStreamOpenWait 路由层等 streamOpen 落定的上限。createStream 的
	// streamOpen 是异步 bridge 往返，handler 可以立即返回句柄而 open 稍后才完成。
	responseStreamOpenWait = 5 * time.Second
)

// managedResponseStream 是 /api/v1/jsplugin/{entry}/* 路由上的一条流式响应。
//
// 与 httpServe 的分工：httpServe 开独立端口（必须新端口的场景），这里复用宿主
// 已有监听与路由（publicPaths 免 JWT、basePath、access log 全部现成）。宿主在
// handler 返回后保留 ResponseWriter，插件在别处（转码读循环、TCP 回调）继续写，
// 因此不会占住插件 worker，也不会被 scheduler 的 30s 调用超时掐断。
type managedResponseStream struct {
	resp   *managedHTTPResponse
	opened atomic.Bool

	// openDone 在 streamOpen 落定（成功或失败）时关闭，供路由层等待。
	openDone chan struct{}
	openOnce sync.Once

	timerMu sync.Mutex
	timer   *time.Timer

	openErrMu sync.Mutex
	openErr   string
}

// markOpenDone 放行等待 open 落定的路由层，可重复调用。
func (s *managedResponseStream) markOpenDone() {
	s.openOnce.Do(func() {
		if s.openDone != nil {
			close(s.openDone)
		}
	})
}

// setOpenErr 记录开流失败原因：插件 handler 可能因此抛错并返回普通 500 响应，
// 路由层据此把它改写成 503（流不可用），而不是让插件看到误导性的 500。
func (s *managedResponseStream) setOpenErr(message string) {
	s.openErrMu.Lock()
	s.openErr = message
	s.openErrMu.Unlock()
}

func (s *managedResponseStream) openError() string {
	s.openErrMu.Lock()
	defer s.openErrMu.Unlock()
	return s.openErr
}

// nextResponseStreamID 分配请求级唯一 ID；routes 层在调用 handler 之前预分配。
func (h *BridgeHandler) nextResponseStreamID() string {
	return fmt.Sprintf("%s-sreq-%d", h.service.plugin.EntryPath, h.responseStreamSeq.Add(1))
}

// registerPendingResponseStream 为请求预留流式槽位。未 open 之前不占配额，
// 普通响应路径用完即弃，不会影响老插件。
func (h *BridgeHandler) registerPendingResponseStream(id string, w http.ResponseWriter) *managedResponseStream {
	h.responseStreamMu.Lock()
	defer h.responseStreamMu.Unlock()
	if h.responseStreamsClosed {
		return nil
	}
	stream := &managedResponseStream{
		resp: &managedHTTPResponse{
			id:   id,
			w:    w,
			rc:   http.NewResponseController(w),
			done: make(chan struct{}),
		},
		openDone: make(chan struct{}),
	}
	h.responseStreams.Store(id, stream)
	return stream
}

// finalizeResponseStream 由路由层在 handler 返回时调用（defer）。
//
// 未开流的槽位直接丢弃（普通响应路径）；已开流但路由层没有接管（handler 抛错 /
// 返回普通响应 / 客户端已断开）必须显式结束，否则配额槽位与 respond 兜底定时器
// 会指向一条已经没人管的死流。
func (h *BridgeHandler) finalizeResponseStream(id string) {
	h.responseStreamMu.Lock()
	value, ok := h.responseStreams.Load(id)
	if !ok {
		h.responseStreamMu.Unlock()
		return
	}
	stream := value.(*managedResponseStream)
	// 放行路由层：它可能已经拿到句柄在等 open 落定。未 open 的槽位直接丢弃，
	// 但等待方不能被漏在这里。
	stream.markOpenDone()
	if !stream.opened.Load() {
		h.responseStreams.Delete(id)
		h.responseStreamMu.Unlock()
		return
	}
	h.responseStreamMu.Unlock()
	h.closeResponseStream(id, "handler did not return the stream")
}

// takeResponseStream 原子摘除条目并归还配额：所有结束路径都走这里，
// 配额计数的归属点唯一，不会因为 close/finish 并发而双重扣减或泄漏。
func (h *BridgeHandler) takeResponseStream(id string) (*managedResponseStream, bool) {
	h.responseStreamMu.Lock()
	defer h.responseStreamMu.Unlock()
	value, ok := h.responseStreams.LoadAndDelete(id)
	if !ok {
		return nil, false
	}
	stream := value.(*managedResponseStream)
	if stream.opened.Load() {
		h.activeResponseStreams.Add(-1)
	}
	return stream, true
}

// openResponseStream 把 pending 槽位转成活跃流：配额检查 + respond 兜底定时器。
func (h *BridgeHandler) openResponseStream(id string, writeTimeoutMS int) (string, error) {
	h.responseStreamMu.Lock()
	if h.responseStreamsClosed {
		h.responseStreamMu.Unlock()
		return "", fmt.Errorf("response stream: bridge closed")
	}
	value, ok := h.responseStreams.Load(id)
	if !ok {
		h.responseStreamMu.Unlock()
		return "", fmt.Errorf("response stream: request %q not found", id)
	}
	stream := value.(*managedResponseStream)
	// 无论成功失败都要放行路由层的等待：它可能已经拿到句柄在等 open 落定。
	defer stream.markOpenDone()
	if stream.opened.Load() {
		h.responseStreamMu.Unlock()
		return "", fmt.Errorf("response stream: request %q already opened", id)
	}
	if h.activeResponseStreams.Add(1) > maxResponseStreamsPerPlugin {
		h.activeResponseStreams.Add(-1)
		h.responseStreamMu.Unlock()
		err := fmt.Errorf("response stream: max %d concurrent streams per plugin", maxResponseStreamsPerPlugin)
		stream.setOpenErr(err.Error())
		return "", err
	}
	// 写超时必须在 opened 之前落定：write() 在另一把锁（resp.mu）下读它，
	// 靠 opened 这个 atomic 的 happens-before 保证可见。
	stream.resp.writeTimeout = clampHTTPTimeout(writeTimeoutMS, defaultResponseStreamWriteTimeout)
	stream.opened.Store(true)
	h.responseStreamMu.Unlock()

	respondTimeout := h.responseStreamRespondTimeout
	if respondTimeout <= 0 {
		respondTimeout = defaultResponseStreamRespondTimeout
	}
	stream.startRespondTimer(h, respondTimeout)
	return id, nil
}

// startRespondTimer 在 open 之后兜底：插件迟迟不 respond() 就回 504 并结束流。
func (s *managedResponseStream) startRespondTimer(h *BridgeHandler, timeout time.Duration) {
	s.timerMu.Lock()
	defer s.timerMu.Unlock()
	s.timer = time.AfterFunc(timeout, func() {
		if s.resp.hasResponded() {
			return
		}
		slog.Warn("jsplugin: response stream timed out waiting for respond()",
			"plugin", h.service.plugin.EntryPath, "streamId", s.resp.id)
		s.resp.fail(http.StatusGatewayTimeout, "plugin did not respond in time")
		h.closeResponseStream(s.resp.id, "response timeout")
	})
}

func (s *managedResponseStream) stopRespondTimer() {
	s.timerMu.Lock()
	defer s.timerMu.Unlock()
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
}

// closeResponseStream 由宿主侧结束流（客户端断开 / respond 超时 / 插件卸载 /
// 路由层未接管），并把原因推给插件，让插件清理自己的订阅者集合。
func (h *BridgeHandler) closeResponseStream(id, reason string) {
	stream, ok := h.takeResponseStream(id)
	if !ok {
		return
	}
	// open 可能还在飞（bridge 已关闭 / 条目已被摘除），放行路由层的等待，
	// 免得它白等到 responseStreamOpenWait。
	stream.markOpenDone()
	stream.stopRespondTimer()
	stream.resp.finish()
	h.emitResponseStreamClose(id, reason)
}

func (h *BridgeHandler) emitResponseStreamClose(id, reason string) {
	event, _ := json.Marshal(map[string]any{"streamId": id, "reason": reason})
	if err := h.deliverHostEvent("response_stream_close", id, string(event)); err != nil {
		slog.Debug("jsplugin: response stream close event push failed",
			"plugin", h.service.plugin.EntryPath, "streamId", id, "error", err)
	}
}

// finishResponseStream 由插件主动结束（end / abort）：不推 close 事件，插件自己知道。
func (h *BridgeHandler) finishResponseStream(id string) error {
	h.responseStreamMu.Lock()
	value, ok := h.responseStreams.Load(id)
	if !ok {
		h.responseStreamMu.Unlock()
		return fmt.Errorf("response stream: %q not found or already finished", id)
	}
	if !value.(*managedResponseStream).opened.Load() {
		h.responseStreamMu.Unlock()
		return fmt.Errorf("response stream: %q not opened", id)
	}
	h.responseStreamMu.Unlock()

	stream, ok := h.takeResponseStream(id)
	if !ok {
		return fmt.Errorf("response stream: %q not found or already finished", id)
	}
	stream.stopRespondTimer()
	stream.resp.finish()
	return nil
}

// responseStreamByID 按已解析的 requestId 取流。调用方都在各自 action 分支里解析过
// params，这里不能再对整份 payload（单块可达 1 MiB base64）做第二次 json.Unmarshal：
// 那会让每块多一次全量扫描加两次数组拷贝，8 路 fanout 下放大成 8 倍。
func (h *BridgeHandler) responseStreamByID(id string) (*managedResponseStream, error) {
	value, ok := h.responseStreams.Load(id)
	if !ok {
		return nil, fmt.Errorf("response stream: %q not found or already finished", id)
	}
	stream := value.(*managedResponseStream)
	if !stream.opened.Load() {
		return nil, fmt.Errorf("response stream: %q not opened", id)
	}
	return stream, nil
}

func (h *BridgeHandler) handleResponseStream(action, data string) (string, error) {
	switch action {
	case "response.streamOpen":
		var params struct {
			RequestID      string `json:"requestId"`
			WriteTimeoutMS int    `json:"writeTimeoutMs"`
		}
		if err := json.Unmarshal([]byte(data), &params); err != nil {
			return "", fmt.Errorf("response stream: %w", err)
		}
		id, err := h.openResponseStream(params.RequestID, params.WriteTimeoutMS)
		if err != nil {
			return "", err
		}
		result, _ := json.Marshal(map[string]any{"streamId": id})
		return string(result), nil

	case "response.streamRespond":
		var params struct {
			RequestID string            `json:"requestId"`
			Status    int               `json:"status"`
			Headers   map[string]string `json:"headers"`
		}
		if err := json.Unmarshal([]byte(data), &params); err != nil {
			return "", fmt.Errorf("response stream: %w", err)
		}
		stream, err := h.responseStreamByID(params.RequestID)
		if err != nil {
			return "", err
		}
		if err := stream.resp.respond(params.Status, params.Headers); err != nil {
			return "", err
		}
		// 响应头已发出：此后不再有时长上限，直播流可以一直写。
		stream.stopRespondTimer()
		return "", nil

	case "response.streamWrite":
		var params struct {
			RequestID string `json:"requestId"`
			Data      string `json:"data"`
		}
		if err := json.Unmarshal([]byte(data), &params); err != nil {
			return "", fmt.Errorf("response stream: %w", err)
		}
		if len(params.Data) > base64.StdEncoding.EncodedLen(maxResponseStreamWriteBytes) {
			return "", fmt.Errorf("response stream: chunk exceeds %d bytes", maxResponseStreamWriteBytes)
		}
		payload, err := base64.StdEncoding.DecodeString(params.Data)
		if err != nil {
			return "", fmt.Errorf("response stream: invalid base64 data")
		}
		// base64 长度只能做粗筛（4/3 取整会让边界等长），精确上限按解码后的字节数判定。
		if len(payload) > maxResponseStreamWriteBytes {
			return "", fmt.Errorf("response stream: chunk exceeds %d bytes", maxResponseStreamWriteBytes)
		}
		stream, err := h.responseStreamByID(params.RequestID)
		if err != nil {
			return "", err
		}
		if err := stream.resp.write(payload); err != nil {
			// 响应头写出之后 Go 不再监控连接，写失败是感知客户端断开的唯一途径：
			// 主动结束流并通知插件清理订阅者（协议错误不算，那是插件自己的问题）。
			if !errors.Is(err, errHTTPResponseFinished) && !errors.Is(err, errHTTPResponseNotResponded) {
				reason := "client disconnected"
				if errors.Is(err, os.ErrDeadlineExceeded) {
					// 慢客户端写超时：插件可能想丢帧继续，而不是当成客户端已走。
					reason = "write timeout"
				}
				h.closeResponseStream(params.RequestID, reason)
			}
			return "", err
		}
		return "", nil

	case "response.streamBroadcast":
		var params struct {
			RequestIDs []string `json:"requestIds"`
			Data       string   `json:"data"`
		}
		if err := json.Unmarshal([]byte(data), &params); err != nil {
			return "", fmt.Errorf("response stream: %w", err)
		}
		if len(params.RequestIDs) == 0 {
			return "", fmt.Errorf("response stream: broadcast needs at least one requestId")
		}
		if len(params.RequestIDs) > maxResponseStreamsPerPlugin {
			return "", fmt.Errorf("response stream: broadcast exceeds %d streams", maxResponseStreamsPerPlugin)
		}
		if len(params.Data) > base64.StdEncoding.EncodedLen(maxResponseStreamWriteBytes) {
			return "", fmt.Errorf("response stream: chunk exceeds %d bytes", maxResponseStreamWriteBytes)
		}
		// 关键：base64 只解码一次，所有目标流共享同一份 payload。逐路 write 会把
		// JSON 解析、数组拷贝和解码都乘以 N（实测 8 路 576 B 帧 330 次/s）。
		payload, err := base64.StdEncoding.DecodeString(params.Data)
		if err != nil {
			return "", fmt.Errorf("response stream: invalid base64 data")
		}
		if len(payload) > maxResponseStreamWriteBytes {
			return "", fmt.Errorf("response stream: chunk exceeds %d bytes", maxResponseStreamWriteBytes)
		}

		streams := make([]*managedResponseStream, 0, len(params.RequestIDs))
		ids := make([]string, 0, len(params.RequestIDs))
		failedIDs := make([]string, 0, len(params.RequestIDs))
		seen := make(map[string]struct{}, len(params.RequestIDs))
		for _, id := range params.RequestIDs {
			if _, dup := seen[id]; dup {
				continue
			}
			seen[id] = struct{}{}
			stream, err := h.responseStreamByID(id)
			if err != nil {
				// 目标已结束 / 未 open / 未知 id：跳过并计入 failed，绝不能让一台离线
				// 音箱拖垮整次广播（其余音箱还要继续播）。
				failedIDs = append(failedIDs, id)
				continue
			}
			streams = append(streams, stream)
			ids = append(ids, id)
		}

		// 并发写：每路一把 resp.mu，一台慢音箱不会拖住其他音箱。
		var wg sync.WaitGroup
		failures := make([]string, len(streams))
		for i := range streams {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				err := streams[i].resp.write(payload)
				if err == nil {
					return
				}
				failures[i] = err.Error()
				// 与单路 write 一致：写失败即客户端断开 / 慢客户端超时，结束该流并推
				// close 事件；其他路不受影响（音箱可能只是其中一台离线）。协议错误
				// （未 respond / 已 finished）不算断开。
				if !errors.Is(err, errHTTPResponseFinished) && !errors.Is(err, errHTTPResponseNotResponded) {
					reason := "client disconnected"
					if errors.Is(err, os.ErrDeadlineExceeded) {
						reason = "write timeout"
					}
					h.closeResponseStream(ids[i], reason)
				}
			}(i)
		}
		wg.Wait()

		written := 0
		for i := range streams {
			if failures[i] == "" {
				written++
				continue
			}
			failedIDs = append(failedIDs, ids[i])
		}
		result, _ := json.Marshal(map[string]any{
			"written":   written,
			"failed":    len(failedIDs),
			"failedIds": failedIDs,
		})
		return string(result), nil

	case "response.streamEnd", "response.streamAbort":
		var params struct {
			RequestID string `json:"requestId"`
		}
		if err := json.Unmarshal([]byte(data), &params); err != nil {
			return "", fmt.Errorf("response stream: %w", err)
		}
		if err := h.finishResponseStream(params.RequestID); err != nil {
			return "", err
		}
		return "", nil

	default:
		return "", fmt.Errorf("unknown response stream action: %s", action)
	}
}

// cleanupResponseStreams 在插件卸载 / 禁用时结束所有流并通知插件。
func (h *BridgeHandler) cleanupResponseStreams() {
	h.responseStreamMu.Lock()
	h.responseStreamsClosed = true
	h.responseStreamMu.Unlock()

	// 并发关闭：closeResponseStream → resp.finish() 要拿 resp.mu，而 write 可能正卡在
	// 慢客户端上（writeTimeout 默认 10s）。串行关闭最坏 8 × 10s，并发后是 10s。
	var wg sync.WaitGroup
	h.responseStreams.Range(func(key, _ any) bool {
		id := key.(string)
		wg.Add(1)
		go func() {
			defer wg.Done()
			h.closeResponseStream(id, "plugin unloaded")
		}()
		return true
	})
	wg.Wait()
}
