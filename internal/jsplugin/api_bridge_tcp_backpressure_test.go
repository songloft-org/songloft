package jsplugin

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"songloft/internal/database/testutil"
	"songloft/internal/jsruntime"
	"songloft/internal/models"
)

// newTestBridgeHandlerWithPermissions 构造指定权限的 BridgeHandler（无 jsManager，
// 因此只能测 listener / accept 侧，出站 tcpConnect 需要真实运行时）。
func newTestBridgeHandlerWithPermissions(t *testing.T, permissions []string) *BridgeHandler {
	t.Helper()
	db := testutil.OpenMemoryDB(t)
	plugin := &models.JSPlugin{
		EntryPath:   "test-net-plugin",
		Permissions: permissions,
	}
	scheduler := NewServiceScheduler(1)
	t.Cleanup(func() { scheduler.Close() })

	svc := &JSService{plugin: plugin, scheduler: scheduler}
	if err := scheduler.RegisterService(plugin.EntryPath, &discardHandler{}, 64); err != nil {
		t.Fatalf("RegisterService: %v", err)
	}
	return NewBridgeHandler(svc, t.TempDir(), db, nil, nil, nil, nil, nil, "", "", "")
}

// listenOnLoopback 建一个 listener 并返回它的本地地址。
func listenOnLoopback(t *testing.T, h *BridgeHandler, id string) string {
	t.Helper()
	result, err := h.netTCPListen(fmt.Sprintf(`{"listenerId":%q,"address":"127.0.0.1:0"}`, id))
	if err != nil {
		t.Fatalf("netTCPListen(%s): %v", id, err)
	}
	var info struct {
		LocalAddr string `json:"localAddr"`
	}
	if err := json.Unmarshal([]byte(result), &info); err != nil {
		t.Fatalf("decode listen result: %v", err)
	}
	return info.LocalAddr
}

// hostEventRecorder 收集投递到 JS 的宿主事件。
type hostEventRecorder struct {
	mu     sync.Mutex
	events []hostEventRecord
}

type hostEventRecord struct {
	Type string
	ID   string
	Data string
}

func (r *hostEventRecorder) poster(eventType, id, data string) error {
	r.mu.Lock()
	r.events = append(r.events, hostEventRecord{Type: eventType, ID: id, Data: data})
	r.mu.Unlock()
	return nil
}

func (r *hostEventRecorder) find(eventType string) []hostEventRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	var matched []hostEventRecord
	for _, event := range r.events {
		if event.Type == eventType {
			matched = append(matched, event)
		}
	}
	return matched
}

func (r *hostEventRecorder) waitFor(t *testing.T, eventType string, timeout time.Duration) []hostEventRecord {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if matched := r.find(eventType); len(matched) > 0 {
			return matched
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("no %s event within %s", eventType, timeout)
	return nil
}

func TestTCPListenerQuotaIsIndependentOfConnectionQuota(t *testing.T) {
	h := newTestBridgeHandlerWithPermissions(t, []string{PermNet, PermNetListen})
	t.Cleanup(h.Cleanup)
	recorder := &hostEventRecorder{}
	h.eventPoster = recorder.poster

	// listener 配额独立：可以开满 maxTCPListenersPerPlugin 个。
	addr := ""
	for i := 0; i < maxTCPListenersPerPlugin; i++ {
		addr = listenOnLoopback(t, h, fmt.Sprintf("l%d", i))
	}
	if _, err := h.netTCPListen(`{"listenerId":"overflow","address":"127.0.0.1:0"}`); err == nil {
		t.Fatal("listener beyond quota was accepted")
	}

	// listener 不占连接名额：仍可接受满额连接。
	var conns []net.Conn
	defer func() {
		for _, conn := range conns {
			_ = conn.Close()
		}
	}()
	for i := 0; i < maxSocketsPerPlugin; i++ {
		conn, err := net.DialTimeout("tcp4", addr, 2*time.Second)
		if err != nil {
			t.Fatalf("dial %d: %v", i, err)
		}
		conns = append(conns, conn)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if len(recorder.find("tcp_accept")) >= maxSocketsPerPlugin {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	accepted := recorder.find("tcp_accept")
	if len(accepted) < maxSocketsPerPlugin {
		t.Fatalf("accepted %d connections, want %d", len(accepted), maxSocketsPerPlugin)
	}

	// 第 9 个连接被拒，并且必须通知插件（否则插件无法提示「音箱数超限」）。
	extra, err := net.DialTimeout("tcp4", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial beyond quota: %v", err)
	}
	defer extra.Close()
	rejected := recorder.waitFor(t, "tcp_accept_rejected", 2*time.Second)
	if len(rejected) == 0 {
		t.Fatal("no tcp_accept_rejected event")
	}
	if !strings.Contains(rejected[0].Data, "connection limit reached") {
		t.Fatalf("rejected event = %s", rejected[0].Data)
	}
}

func TestTCPDataDeliveryRetriesInsteadOfDropping(t *testing.T) {
	h := newTestBridgeHandlerWithPermissions(t, []string{PermNet, PermNetListen})
	t.Cleanup(h.Cleanup)

	var mu sync.Mutex
	attempts := 0
	var delivered []string
	h.eventPoster = func(eventType, id, data string) error {
		if eventType != "tcp_data" {
			return nil
		}
		mu.Lock()
		defer mu.Unlock()
		attempts++
		if attempts <= 3 {
			// 模拟 JS 消费慢导致宿主事件队列满。
			return jsruntime.ErrHostEventQueueFull
		}
		delivered = append(delivered, data)
		return nil
	}

	addr := listenOnLoopback(t, h, "backpressure")
	conn, err := net.DialTimeout("tcp4", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()

	// 等待 accept 后拿到 socketId，再显式开始读取（与 JS 侧 _deliverTCPConnection 一致）。
	var socketID string
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		h.tcpSockets.Range(func(key, _ any) bool {
			socketID = key.(string)
			return false
		})
		if socketID != "" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if socketID == "" {
		t.Fatal("accepted socket not tracked")
	}
	if _, err := h.netTCPStartRead(fmt.Sprintf(`{"socketId":%q}`, socketID)); err != nil {
		t.Fatalf("netTCPStartRead: %v", err)
	}

	payload := []byte("ping-payload")
	if _, err := conn.Write(payload); err != nil {
		t.Fatalf("write: %v", err)
	}

	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		count := len(delivered)
		mu.Unlock()
		if count > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	mu.Lock()
	defer mu.Unlock()
	if attempts < 4 {
		t.Fatalf("delivery attempts = %d, want retries before success", attempts)
	}
	if len(delivered) == 0 {
		t.Fatal("data was dropped instead of retried")
	}
	var event struct {
		SocketID string `json:"socketId"`
		Data     string `json:"data"`
	}
	if err := json.Unmarshal([]byte(delivered[0]), &event); err != nil {
		t.Fatalf("decode tcp_data event: %v", err)
	}
	decoded, err := base64.StdEncoding.DecodeString(event.Data)
	if err != nil {
		t.Fatalf("decode delivered chunk: %v", err)
	}
	if string(decoded) != string(payload) {
		t.Fatalf("delivered = %q, want %q", decoded, payload)
	}
}

func TestTCPDataDeliveryAbandonsAfterStallBudget(t *testing.T) {
	h := newTestBridgeHandlerWithPermissions(t, []string{PermNet, PermNetListen})
	t.Cleanup(h.Cleanup)

	recorder := &hostEventRecorder{}
	h.eventStallTimeout = 150 * time.Millisecond
	h.eventPoster = func(eventType, id, data string) error {
		if eventType == "tcp_data" {
			// 插件永久不消费：超出预算后宿主必须放弃并关闭连接，而不是无限挂住。
			return jsruntime.ErrHostEventQueueFull
		}
		return recorder.poster(eventType, id, data)
	}

	addr := listenOnLoopback(t, h, "stall")
	conn, err := net.DialTimeout("tcp4", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()

	var socketID string
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		h.tcpSockets.Range(func(key, _ any) bool {
			socketID = key.(string)
			return false
		})
		if socketID != "" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if socketID == "" {
		t.Fatal("accepted socket not tracked")
	}
	if _, err := h.netTCPStartRead(fmt.Sprintf(`{"socketId":%q}`, socketID)); err != nil {
		t.Fatalf("netTCPStartRead: %v", err)
	}
	if _, err := conn.Write([]byte("stalled")); err != nil {
		t.Fatalf("write: %v", err)
	}

	closes := recorder.waitFor(t, "tcp_close", 3*time.Second)
	var payload struct {
		SocketID string `json:"socketId"`
		Dropped  int64  `json:"dropped"`
	}
	if err := json.Unmarshal([]byte(closes[0].Data), &payload); err != nil {
		t.Fatalf("decode tcp_close: %v", err)
	}
	if payload.Dropped <= 0 {
		t.Fatalf("tcp_close dropped = %d, want > 0", payload.Dropped)
	}
}

func TestTCPSendRejectsOversizedChunkAndAcceptsWriteTimeout(t *testing.T) {
	h := newTestBridgeHandlerWithPermissions(t, []string{PermNet, PermNetListen})
	t.Cleanup(h.Cleanup)
	h.eventPoster = (&hostEventRecorder{}).poster

	addr := listenOnLoopback(t, h, "send")
	conn, err := net.DialTimeout("tcp4", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()

	var socketID string
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		h.tcpSockets.Range(func(key, _ any) bool {
			socketID = key.(string)
			return false
		})
		if socketID != "" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if socketID == "" {
		t.Fatal("accepted socket not tracked")
	}

	oversized, _ := json.Marshal(map[string]any{
		"socketId": socketID,
		"data":     base64.StdEncoding.EncodeToString(make([]byte, maxTCPSendBytes+1)),
	})
	if _, err := h.netTCPSend(string(oversized)); err == nil {
		t.Fatal("oversized send was accepted")
	}

	// writeTimeout 参数被接受，并正常把字节送到对端。
	request, _ := json.Marshal(map[string]any{
		"socketId":     socketID,
		"data":         base64.StdEncoding.EncodeToString([]byte("hello")),
		"writeTimeout": 2000,
	})
	if _, err := h.netTCPSend(string(request)); err != nil {
		t.Fatalf("netTCPSend: %v", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 5)
	if _, err := readFull(conn, buf); err != nil {
		t.Fatalf("read echoed payload: %v", err)
	}
	if string(buf) != "hello" {
		t.Fatalf("peer received %q, want hello", buf)
	}
}

func readFull(conn net.Conn, buf []byte) (int, error) {
	read := 0
	for read < len(buf) {
		n, err := conn.Read(buf[read:])
		read += n
		if err != nil {
			return read, err
		}
	}
	return read, nil
}

func TestTCPListenRequiresNetListenPermission(t *testing.T) {
	h := newTestBridgeHandlerWithPermissions(t, []string{PermNet})
	t.Cleanup(h.Cleanup)

	_, err := h.HandleBridgeCall("net.tcpListen", `{"listenerId":"l","address":"127.0.0.1:0"}`)
	if err == nil {
		t.Fatal("tcpListen succeeded without net:listen permission")
	}
	if !strings.Contains(err.Error(), PermNetListen) {
		t.Fatalf("error = %v, want permission %s", err, PermNetListen)
	}
}

func TestTCPListenRejectsWildcardAndPublicAddresses(t *testing.T) {
	h := newTestBridgeHandlerWithPermissions(t, []string{PermNet, PermNetListen})
	t.Cleanup(h.Cleanup)

	for _, address := range []string{"0.0.0.0:0", "8.8.8.8:0", "[::]:0"} {
		if _, err := h.netTCPListen(fmt.Sprintf(`{"listenerId":"l","address":%q}`, address)); err == nil {
			t.Fatalf("listen on %s was accepted", address)
		}
	}
}
