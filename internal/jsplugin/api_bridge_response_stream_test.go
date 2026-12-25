package jsplugin

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func openResponseStreamForTest(t *testing.T, h *BridgeHandler, id string) {
	t.Helper()
	if _, err := h.handleResponseStream("response.streamOpen", fmt.Sprintf(`{"requestId":%q}`, id)); err != nil {
		t.Fatalf("open %s: %v", id, err)
	}
}

func waitForResponseStream(t *testing.T, timeout time.Duration, cond func() bool) bool {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return false
}

// closeReasonRecorder 捕获 response_stream_close 事件里的 reason。
func closeReasonRecorder(h *BridgeHandler) func() []string {
	var mu sync.Mutex
	var reasons []string
	h.eventPoster = func(eventType, _, data string) error {
		if eventType != "response_stream_close" {
			return nil
		}
		var payload struct {
			Reason string `json:"reason"`
		}
		_ = json.Unmarshal([]byte(data), &payload)
		mu.Lock()
		reasons = append(reasons, payload.Reason)
		mu.Unlock()
		return nil
	}
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), reasons...)
	}
}

func TestResponseStreamLifecycle(t *testing.T) {
	h := newTestBridgeHandlerWithPermissions(t, nil)
	t.Cleanup(h.Cleanup)

	recorder := httptest.NewRecorder()
	id := h.nextResponseStreamID()
	if stream := h.registerPendingResponseStream(id, recorder); stream == nil {
		t.Fatal("register returned nil")
	}

	// 未 open 时任何写操作都必须报错（pending 槽位不能被误用）。
	for _, action := range []string{"response.streamRespond", "response.streamWrite", "response.streamEnd"} {
		payload := fmt.Sprintf(`{"requestId":%q,"status":200,"data":""}`, id)
		if _, err := h.handleResponseStream(action, payload); err == nil {
			t.Fatalf("%s before open should fail", action)
		}
	}

	openResponseStreamForTest(t, h, id)
	if got := h.activeResponseStreams.Load(); got != 1 {
		t.Fatalf("active streams = %d, want 1", got)
	}
	if _, err := h.handleResponseStream("response.streamOpen", fmt.Sprintf(`{"requestId":%q}`, id)); err == nil {
		t.Fatal("double open should fail")
	}

	writePayload := fmt.Sprintf(`{"requestId":%q,"data":%q}`, id, base64.StdEncoding.EncodeToString([]byte("abc")))
	if _, err := h.handleResponseStream("response.streamWrite", writePayload); err == nil {
		t.Fatal("write before respond should fail")
	}

	respond := fmt.Sprintf(`{"requestId":%q,"status":200,"headers":{"Content-Type":"audio/mpeg"}}`, id)
	if _, err := h.handleResponseStream("response.streamRespond", respond); err != nil {
		t.Fatalf("respond: %v", err)
	}
	if _, err := h.handleResponseStream("response.streamRespond", respond); err == nil {
		t.Fatal("double respond should fail")
	}
	if _, err := h.handleResponseStream("response.streamWrite", writePayload); err != nil {
		t.Fatalf("write: %v", err)
	}
	if _, err := h.handleResponseStream("response.streamEnd", fmt.Sprintf(`{"requestId":%q}`, id)); err != nil {
		t.Fatalf("end: %v", err)
	}

	if got := h.activeResponseStreams.Load(); got != 0 {
		t.Fatalf("active streams after end = %d, want 0", got)
	}
	if _, err := h.handleResponseStream("response.streamWrite", writePayload); err == nil {
		t.Fatal("write after end should fail")
	}
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	if body := recorder.Body.String(); body != "abc" {
		t.Fatalf("body = %q, want abc", body)
	}
	if got := recorder.Header().Get("Content-Type"); got != "audio/mpeg" {
		t.Fatalf("Content-Type = %q", got)
	}
}

func TestResponseStreamQuota(t *testing.T) {
	h := newTestBridgeHandlerWithPermissions(t, nil)
	t.Cleanup(h.Cleanup)

	ids := make([]string, 0, maxResponseStreamsPerPlugin)
	for i := 0; i < maxResponseStreamsPerPlugin; i++ {
		id := h.nextResponseStreamID()
		h.registerPendingResponseStream(id, httptest.NewRecorder())
		openResponseStreamForTest(t, h, id)
		ids = append(ids, id)
	}

	extra := h.nextResponseStreamID()
	h.registerPendingResponseStream(extra, httptest.NewRecorder())
	if _, err := h.handleResponseStream("response.streamOpen", fmt.Sprintf(`{"requestId":%q}`, extra)); err == nil {
		t.Fatalf("open beyond quota (%d) should fail", maxResponseStreamsPerPlugin)
	}
	if got := h.activeResponseStreams.Load(); got != int32(maxResponseStreamsPerPlugin) {
		t.Fatalf("active streams = %d, want %d", got, maxResponseStreamsPerPlugin)
	}

	// 结束一条后名额立即归还。
	if _, err := h.handleResponseStream("response.streamEnd", fmt.Sprintf(`{"requestId":%q}`, ids[0])); err != nil {
		t.Fatalf("end: %v", err)
	}
	openResponseStreamForTest(t, h, extra)
}

func TestResponseStreamRespondTimeout(t *testing.T) {
	h := newTestBridgeHandlerWithPermissions(t, nil)
	t.Cleanup(h.Cleanup)
	h.responseStreamRespondTimeout = 50 * time.Millisecond
	reasons := closeReasonRecorder(h)

	recorder := httptest.NewRecorder()
	id := h.nextResponseStreamID()
	h.registerPendingResponseStream(id, recorder)
	openResponseStreamForTest(t, h, id)

	if !waitForResponseStream(t, 2*time.Second, func() bool {
		return len(reasons()) > 0
	}) {
		t.Fatal("close event not delivered after respond timeout")
	}
	if got := reasons()[0]; got != "response timeout" {
		t.Fatalf("close reason = %q, want response timeout", got)
	}
	if recorder.Code != http.StatusGatewayTimeout {
		t.Fatalf("status = %d, want 504", recorder.Code)
	}
	if got := h.activeResponseStreams.Load(); got != 0 {
		t.Fatalf("active streams = %d, want 0 after timeout", got)
	}
}

func TestResponseStreamCleanupPushesCloseEvent(t *testing.T) {
	h := newTestBridgeHandlerWithPermissions(t, nil)
	reasons := closeReasonRecorder(h)

	id := h.nextResponseStreamID()
	h.registerPendingResponseStream(id, httptest.NewRecorder())
	openResponseStreamForTest(t, h, id)

	h.Cleanup()

	if got := reasons(); len(got) != 1 || got[0] != "plugin unloaded" {
		t.Fatalf("close reasons = %v, want [plugin unloaded]", got)
	}
	if got := h.activeResponseStreams.Load(); got != 0 {
		t.Fatalf("active streams = %d, want 0 after cleanup", got)
	}
	// 清理后不能再开新流。
	late := h.nextResponseStreamID()
	if stream := h.registerPendingResponseStream(late, httptest.NewRecorder()); stream != nil {
		t.Fatal("register after cleanup should return nil")
	}
}

func TestResponseStreamPendingSlotReleasedOnlyWhenNotOpened(t *testing.T) {
	h := newTestBridgeHandlerWithPermissions(t, nil)
	t.Cleanup(h.Cleanup)

	pending := h.nextResponseStreamID()
	h.registerPendingResponseStream(pending, httptest.NewRecorder())
	h.releasePendingResponseStream(pending)
	if _, ok := h.responseStreams.Load(pending); ok {
		t.Fatal("pending slot should be released for ordinary responses")
	}

	opened := h.nextResponseStreamID()
	h.registerPendingResponseStream(opened, httptest.NewRecorder())
	openResponseStreamForTest(t, h, opened)
	h.releasePendingResponseStream(opened)
	if _, ok := h.responseStreams.Load(opened); !ok {
		t.Fatal("opened stream must survive pending release")
	}
}

func TestResponseStreamRejectsOversizedChunk(t *testing.T) {
	h := newTestBridgeHandlerWithPermissions(t, nil)
	t.Cleanup(h.Cleanup)

	id := h.nextResponseStreamID()
	h.registerPendingResponseStream(id, httptest.NewRecorder())
	openResponseStreamForTest(t, h, id)
	if _, err := h.handleResponseStream("response.streamRespond", fmt.Sprintf(`{"requestId":%q,"status":200}`, id)); err != nil {
		t.Fatalf("respond: %v", err)
	}

	oversized := base64.StdEncoding.EncodeToString(make([]byte, maxResponseStreamWriteBytes+1))
	payload := fmt.Sprintf(`{"requestId":%q,"data":%q}`, id, oversized)
	if _, err := h.handleResponseStream("response.streamWrite", payload); err == nil {
		t.Fatalf("chunk beyond %d bytes should fail", maxResponseStreamWriteBytes)
	}
}
