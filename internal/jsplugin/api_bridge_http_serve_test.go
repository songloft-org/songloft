package jsplugin

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

// respondInPoster 在 http_request 事件里同步完成响应，模拟 JS 侧
// respond() → write()* → end() 的调用序列。
func respondInPoster(t *testing.T, h *BridgeHandler, status int, headers map[string]string, chunks [][]byte) func(string, string, string) error {
	t.Helper()
	return func(eventType, id, data string) error {
		if eventType != "http_request" {
			return nil
		}
		var info struct {
			RequestID string `json:"requestId"`
		}
		if err := json.Unmarshal([]byte(data), &info); err != nil {
			t.Errorf("decode http_request: %v", err)
			return nil
		}
		respond, _ := json.Marshal(map[string]any{
			"requestId": info.RequestID,
			"status":    status,
			"headers":   headers,
		})
		if _, err := h.netHTTPRespond(string(respond)); err != nil {
			t.Errorf("netHTTPRespond: %v", err)
		}
		for _, chunk := range chunks {
			write, _ := json.Marshal(map[string]any{
				"requestId": info.RequestID,
				"data":      base64.StdEncoding.EncodeToString(chunk),
			})
			if _, err := h.netHTTPWrite(string(write)); err != nil {
				t.Errorf("netHTTPWrite: %v", err)
			}
		}
		if _, err := h.netHTTPFinish(fmt.Sprintf(`{"requestId":%q}`, info.RequestID)); err != nil {
			t.Errorf("netHTTPFinish: %v", err)
		}
		return nil
	}
}

func serveOnLoopback(t *testing.T, h *BridgeHandler, serverID, options string) string {
	t.Helper()
	request := fmt.Sprintf(`{"serverId":%q,"address":"127.0.0.1:0"%s}`, serverID, options)
	result, err := h.netHTTPServe(request)
	if err != nil {
		t.Fatalf("netHTTPServe: %v", err)
	}
	var info struct {
		LocalAddr string `json:"localAddr"`
	}
	if err := json.Unmarshal([]byte(result), &info); err != nil {
		t.Fatalf("decode serve result: %v", err)
	}
	return info.LocalAddr
}

func TestHTTPServeStreamsChunkedResponse(t *testing.T) {
	h := newTestBridgeHandlerWithPermissions(t, []string{PermNet, PermNetListen})
	t.Cleanup(h.Cleanup)
	h.eventPoster = respondInPoster(t, h, http.StatusOK,
		map[string]string{"Content-Type": "audio/mpeg"},
		[][]byte{[]byte("abc"), []byte("def")})

	addr := serveOnLoopback(t, h, "s1", "")
	response, err := http.Get("http://" + addr + "/live/stream.mp3")
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", response.StatusCode)
	}
	if string(body) != "abcdef" {
		t.Fatalf("body = %q, want abcdef", body)
	}
	if got := response.Header.Get("Content-Type"); got != "audio/mpeg" {
		t.Fatalf("Content-Type = %q", got)
	}
	if len(response.TransferEncoding) == 0 || response.TransferEncoding[0] != "chunked" {
		t.Fatalf("TransferEncoding = %v, want chunked", response.TransferEncoding)
	}
}

func TestHTTPServeHEADResponseHasNoBody(t *testing.T) {
	h := newTestBridgeHandlerWithPermissions(t, []string{PermNet, PermNetListen})
	t.Cleanup(h.Cleanup)
	h.eventPoster = respondInPoster(t, h, http.StatusOK,
		map[string]string{"Content-Type": "audio/mpeg"},
		[][]byte{[]byte("should-not-be-sent")})

	addr := serveOnLoopback(t, h, "s-head", "")
	request, err := http.NewRequest(http.MethodHead, "http://"+addr+"/live/stream.mp3", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("HEAD: %v", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if len(body) != 0 {
		t.Fatalf("HEAD body = %q, want empty", body)
	}
}

func TestHTTPServeRequiresNetListenPermissionAndPrivateAddress(t *testing.T) {
	h := newTestBridgeHandlerWithPermissions(t, []string{PermNet})
	t.Cleanup(h.Cleanup)

	if _, err := h.HandleBridgeCall("net.httpServe", `{"serverId":"s","address":"127.0.0.1:0"}`); err == nil ||
		!strings.Contains(err.Error(), PermNetListen) {
		t.Fatalf("error = %v, want permission %s", err, PermNetListen)
	}

	allowed := newTestBridgeHandlerWithPermissions(t, []string{PermNet, PermNetListen})
	t.Cleanup(allowed.Cleanup)
	for _, address := range []string{"0.0.0.0:0", "8.8.8.8:0"} {
		if _, err := allowed.netHTTPServe(fmt.Sprintf(`{"serverId":"s","address":%q}`, address)); err == nil {
			t.Fatalf("httpServe on %s was accepted", address)
		}
	}
}

func TestHTTPServeRejectsConnectionsBeyondLimit(t *testing.T) {
	h := newTestBridgeHandlerWithPermissions(t, []string{PermNet, PermNetListen})
	t.Cleanup(h.Cleanup)

	recorder := &hostEventRecorder{}
	h.eventPoster = func(eventType, id, data string) error {
		if eventType == "http_request" {
			// 不响应：让连接保持占用。
			return nil
		}
		return recorder.poster(eventType, id, data)
	}

	addr := serveOnLoopback(t, h, "s-limit", `,"maxConnections":1`)
	// 第一个连接占用名额（保持打开）。
	first, err := net.DialTimeout("tcp4", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial first: %v", err)
	}
	defer first.Close()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := net.DialTimeout("tcp4", addr, 500*time.Millisecond); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	rejected := recorder.waitFor(t, "http_conn_rejected", 3*time.Second)
	if !strings.Contains(rejected[0].Data, "connection limit reached") {
		t.Fatalf("rejected event = %s", rejected[0].Data)
	}
}

func TestHTTPServeEnforcesRespondBeforeWriteAndSingleRespond(t *testing.T) {
	h := newTestBridgeHandlerWithPermissions(t, []string{PermNet, PermNetListen})
	t.Cleanup(h.Cleanup)

	var (
		writeBeforeRespondErr error
		doubleRespondErr      error
		writeAfterEndErr      error
	)
	h.eventPoster = func(eventType, id, data string) error {
		if eventType != "http_request" {
			return nil
		}
		var info struct {
			RequestID string `json:"requestId"`
		}
		if err := json.Unmarshal([]byte(data), &info); err != nil {
			return nil
		}
		write, _ := json.Marshal(map[string]any{
			"requestId": info.RequestID,
			"data":      base64.StdEncoding.EncodeToString([]byte("x")),
		})
		_, writeBeforeRespondErr = h.netHTTPWrite(string(write))

		respond, _ := json.Marshal(map[string]any{
			"requestId": info.RequestID,
			"status":    http.StatusOK,
			"headers":   map[string]string{},
		})
		if _, err := h.netHTTPRespond(string(respond)); err != nil {
			t.Errorf("first respond: %v", err)
		}
		_, doubleRespondErr = h.netHTTPRespond(string(respond))

		if _, err := h.netHTTPFinish(fmt.Sprintf(`{"requestId":%q}`, info.RequestID)); err != nil {
			t.Errorf("finish: %v", err)
		}
		_, writeAfterEndErr = h.netHTTPWrite(string(write))
		return nil
	}

	addr := serveOnLoopback(t, h, "s-order", "")
	response, err := http.Get("http://" + addr + "/x")
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer response.Body.Close()
	_, _ = io.ReadAll(response.Body)

	if writeBeforeRespondErr == nil {
		t.Fatal("write before respond was accepted")
	}
	if doubleRespondErr == nil {
		t.Fatal("second respond was accepted")
	}
	if writeAfterEndErr == nil {
		t.Fatal("write after end was accepted")
	}
}

func TestHTTPServeTimesOutWhenPluginNeverResponds(t *testing.T) {
	h := newTestBridgeHandlerWithPermissions(t, []string{PermNet, PermNetListen})
	t.Cleanup(h.Cleanup)
	h.eventPoster = func(string, string, string) error { return nil }

	addr := serveOnLoopback(t, h, "s-timeout", `,"responseTimeoutMs":150`)
	response, err := http.Get("http://" + addr + "/never")
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer response.Body.Close()
	_, _ = io.ReadAll(response.Body)
	if response.StatusCode != http.StatusGatewayTimeout {
		t.Fatalf("status = %d, want 504", response.StatusCode)
	}
}

func TestHTTPServeCleanupClosesServer(t *testing.T) {
	h := newTestBridgeHandlerWithPermissions(t, []string{PermNet, PermNetListen})
	h.eventPoster = respondInPoster(t, h, http.StatusOK, map[string]string{}, [][]byte{[]byte("ok")})

	addr := serveOnLoopback(t, h, "s-cleanup", "")
	h.Cleanup()

	if _, err := net.DialTimeout("tcp4", addr, 500*time.Millisecond); err == nil {
		t.Fatal("server still accepts connections after cleanup")
	}
}

func TestHTTPServeReportsRequestMetadata(t *testing.T) {
	h := newTestBridgeHandlerWithPermissions(t, []string{PermNet, PermNetListen})
	t.Cleanup(h.Cleanup)

	recorder := &hostEventRecorder{}
	h.eventPoster = func(eventType, id, data string) error {
		if eventType != "http_request" {
			return recorder.poster(eventType, id, data)
		}
		recorder.poster(eventType, id, data)
		var info struct {
			RequestID string `json:"requestId"`
		}
		if err := json.Unmarshal([]byte(data), &info); err != nil {
			return nil
		}
		respond, _ := json.Marshal(map[string]any{
			"requestId": info.RequestID,
			"status":    http.StatusNoContent,
			"headers":   map[string]string{},
		})
		_, _ = h.netHTTPRespond(string(respond))
		_, _ = h.netHTTPFinish(fmt.Sprintf(`{"requestId":%q}`, info.RequestID))
		return nil
	}

	addr := serveOnLoopback(t, h, "s-meta", "")
	request, _ := http.NewRequest(http.MethodGet, "http://"+addr+"/live/abc.mp3?x=1", nil)
	request.Header.Set("X-Test", "value")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer response.Body.Close()
	_, _ = io.ReadAll(response.Body)

	events := recorder.waitFor(t, "http_request", 2*time.Second)
	var payload struct {
		Method  string            `json:"method"`
		Path    string            `json:"path"`
		Query   string            `json:"query"`
		Headers map[string]string `json:"headers"`
	}
	if err := json.Unmarshal([]byte(events[0].Data), &payload); err != nil {
		t.Fatalf("decode http_request: %v", err)
	}
	if payload.Method != http.MethodGet || payload.Path != "/live/abc.mp3" || payload.Query != "x=1" {
		t.Fatalf("request metadata = %+v", payload)
	}
	if payload.Headers["X-Test"] != "value" {
		t.Fatalf("headers = %+v, want X-Test", payload.Headers)
	}
}
