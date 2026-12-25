package jsplugin

import (
	"encoding/json"
	"net"
	"strings"
	"testing"

	"songloft/internal/database/testutil"
	"songloft/internal/jsruntime"
	"songloft/internal/services"
)

func newTestTCPHandler() *BridgeHandler {
	h := &BridgeHandler{
		service: &JSService{
			plugin: &JSPlugin{EntryPath: "test-tcp-plugin"},
		},
	}
	// HasActiveTCPSockets 通过 service.bridgeHandler 反查 socket，补上反向引用
	h.service.bridgeHandler = h
	return h
}

// startEchoServer 在 127.0.0.1 上起一个 TCP echo server，返回其端口和关闭函数。
func startEchoServer(t *testing.T) (int, func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				buf := make([]byte, 1024)
				for {
					n, err := c.Read(buf)
					if err != nil {
						return
					}
					_, _ = c.Write(buf[:n])
				}
			}(conn)
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port, func() { _ = ln.Close() }
}

func TestNetTCPConnectSendClose(t *testing.T) {
	port, stop := startEchoServer(t)
	defer stop()

	h := newTestTCPHandler()

	// connect
	connReq, _ := json.Marshal(map[string]any{"host": "127.0.0.1", "port": port, "timeout": 2000})
	result, err := h.netTCPConnect(string(connReq))
	if err != nil {
		t.Fatalf("netTCPConnect failed: %v", err)
	}
	var resp struct {
		SocketID   string `json:"socketId"`
		RemoteAddr string `json:"remoteAddr"`
	}
	if err := json.Unmarshal([]byte(result), &resp); err != nil {
		t.Fatalf("unmarshal connect response: %v", err)
	}
	if resp.SocketID == "" {
		t.Fatal("expected non-empty socketId")
	}

	// 连接期间应有活跃 TCP socket（用于阻止空闲休眠）
	if !h.service.HasActiveTCPSockets() {
		t.Error("expected active TCP socket while connected")
	}

	// send
	sendReq, _ := json.Marshal(map[string]string{"socketId": resp.SocketID, "data": "PING\n"})
	if _, err := h.netTCPSend(string(sendReq)); err != nil {
		t.Fatalf("netTCPSend failed: %v", err)
	}

	// close
	closeReq, _ := json.Marshal(map[string]string{"socketId": resp.SocketID})
	if _, err := h.netTCPClose(string(closeReq)); err != nil {
		t.Fatalf("netTCPClose failed: %v", err)
	}

	// 关闭后应无活跃 TCP socket
	if h.service.HasActiveTCPSockets() {
		t.Error("expected no active TCP socket after close")
	}
}

func TestNetTCPConnectAppliesCurrentNetworkRestriction(t *testing.T) {
	port, stop := startEchoServer(t)
	t.Cleanup(stop)
	h := newTestTCPHandler()
	manager := &Manager{jsManager: jsruntime.NewJSEnvManager()}
	cfg := services.NewConfigService(testutil.OpenMemoryDB(t).ConfigRepository())
	manager.SetConfigService(cfg)
	h.service.jsManager = manager.jsManager
	t.Cleanup(func() { _ = h.service.jsManager.Close() })
	t.Cleanup(h.cleanupTCPSockets)
	req, _ := json.Marshal(map[string]any{"host": "localhost", "port": port, "timeout": 2000})
	if _, err := h.netTCPConnect(string(req)); err != nil {
		t.Fatalf("default TCP: %v", err)
	}

	if err := cfg.SetJSON(services.PluginNetworkRestrictionKey, true); err != nil {
		t.Fatal(err)
	}
	manager.RefreshNetworkRestriction()
	if _, err := h.netTCPConnect(string(req)); err == nil || !strings.Contains(err.Error(), "outside the private allowlist") {
		t.Fatalf("restricted TCP: got %v, want private allowlist rejection", err)
	}
	if !h.service.HasActiveTCPSockets() {
		t.Fatal("updating the restriction closed the existing socket")
	}

	if err := cfg.SetJSON(services.ProxyPrivateAllowlistConfigKey, []string{"127.0.0.1"}); err != nil {
		t.Fatal(err)
	}
	manager.RefreshNetworkRestriction()
	if _, err := h.netTCPConnect(string(req)); err != nil {
		t.Fatalf("allowlisted TCP: %v", err)
	}
}

func TestNetTCPConnectFallsBackToIPv4(t *testing.T) {
	port, stop := startEchoServer(t)
	defer stop()
	h := newTestTCPHandler()
	t.Cleanup(h.cleanupTCPSockets)

	req, err := json.Marshal(map[string]any{"host": "localhost", "port": port, "timeout": 2000})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.netTCPConnect(string(req)); err != nil {
		t.Fatalf("connect via localhost to an IPv4-only listener: %v", err)
	}
}

func TestNetTCPSocketQuota(t *testing.T) {
	port, stop := startEchoServer(t)
	defer stop()

	h := newTestTCPHandler()
	connReq, _ := json.Marshal(map[string]any{"host": "127.0.0.1", "port": port})

	var ids []string
	for i := range maxSocketsPerPlugin {
		result, err := h.netTCPConnect(string(connReq))
		if err != nil {
			t.Fatalf("connect %d failed: %v", i, err)
		}
		var r struct {
			SocketID string `json:"socketId"`
		}
		_ = json.Unmarshal([]byte(result), &r)
		ids = append(ids, r.SocketID)
	}
	// 第 9 个应超配额被拒
	if _, err := h.netTCPConnect(string(connReq)); err == nil {
		t.Fatalf("expected quota error after %d sockets", maxSocketsPerPlugin)
	}

	// 清理
	for _, id := range ids {
		closeReq, _ := json.Marshal(map[string]string{"socketId": id})
		_, _ = h.netTCPClose(string(closeReq))
	}
}

func TestNetTCPListenAddressValidationAndClose(t *testing.T) {
	h := newTestTCPHandler()
	t.Cleanup(h.cleanupTCPSockets)

	for _, address := range []string{"0.0.0.0:0", "8.8.8.8:0", ":0", "127.0.0.1"} {
		request, _ := json.Marshal(map[string]string{"listenerId": "invalid", "address": address})
		if _, err := h.netTCPListen(string(request)); err == nil {
			t.Errorf("netTCPListen(%q) unexpectedly succeeded", address)
		}
	}

	request, _ := json.Marshal(map[string]string{"listenerId": "loopback-test", "address": "127.0.0.1:0"})
	result, err := h.netTCPListen(string(request))
	if err != nil {
		t.Fatalf("netTCPListen: %v", err)
	}
	var response struct {
		ListenerID string `json:"listenerId"`
		LocalAddr  string `json:"localAddr"`
	}
	if err := json.Unmarshal([]byte(result), &response); err != nil {
		t.Fatalf("unmarshal listener: %v", err)
	}
	if response.ListenerID != "loopback-test" || response.LocalAddr == "" {
		t.Fatalf("listener response = %#v", response)
	}
	if !h.service.HasActiveTCPSockets() {
		t.Fatal("active listener did not prevent idle eviction")
	}
	closeRequest, _ := json.Marshal(map[string]string{"listenerId": response.ListenerID})
	if _, err := h.netTCPListenClose(string(closeRequest)); err != nil {
		t.Fatalf("netTCPListenClose: %v", err)
	}
	if h.service.HasActiveTCPSockets() {
		t.Fatal("closed listener still prevents idle eviction")
	}
}
