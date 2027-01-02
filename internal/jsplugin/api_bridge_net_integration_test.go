package jsplugin

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

const udpDuringHTTPRequestJSCode = `
globalThis.onInit = async function() {};
globalThis.onDeinit = async function() {};
globalThis.onHTTPRequest = async function(req) {
    var received = [];
    var bind = await songloft.net.udpBind({ address: "127.0.0.1:0" });
    songloft.net.onData(bind.socketId, function(event) {
        received.push(atob(event.data));
    });
    await songloft.net.udpSend(bind.socketId, "hello", bind.localAddr);
    await new Promise(function(resolve) { setTimeout(resolve, 300); });
    await songloft.net.udpClose(bind.socketId);
    return {
        statusCode: 200,
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ received: received })
    };
};
`

func loadNetIntegrationTestPlugin(t *testing.T, entryPath string) (*Manager, http.Handler) {
	return loadNetIntegrationTestPluginWithCode(t, entryPath, udpDuringHTTPRequestJSCode)
}

func loadNetIntegrationTestPluginWithCode(t *testing.T, entryPath, jsCode string) (*Manager, http.Handler) {
	return loadNetIntegrationTestPluginWithPermissions(t, entryPath, jsCode, []string{PermNet})
}

func loadNetIntegrationTestPluginWithPermissions(t *testing.T, entryPath, jsCode string, permissions []string, binPrograms ...string) (*Manager, http.Handler) {
	t.Helper()

	pluginsDir, dataDir, repo, _ := setupTestEnv(t)
	ctx := context.Background()

	manifest := testManifest(entryPath)
	manifest.Permissions = permissions
	zipData := createTestPluginZip(t, manifest, jsCode)

	zipFileName := entryPath + ".jsplugin.zip"
	if err := os.WriteFile(filepath.Join(pluginsDir, zipFileName), zipData, 0o644); err != nil {
		t.Fatalf("write zip: %v", err)
	}

	plugin := &JSPlugin{
		Name:        manifest.Name,
		Version:     manifest.Version,
		Description: manifest.Description,
		Author:      manifest.Author,
		EntryPath:   manifest.EntryPath,
		Main:        manifest.Main,
		Permissions: manifest.Permissions,
		Status:      JSPluginStatusActive,
		FilePath:    zipFileName,
	}
	if err := repo.Create(ctx, plugin); err != nil {
		t.Fatalf("create plugin record: %v", err)
	}

	manager := NewManager(repo, pluginsDir, dataDir, "", nil, nil)
	t.Cleanup(func() { manager.Close() })

	if err := manager.LoadPlugin(ctx, plugin); err != nil {
		t.Skipf("LoadPlugin failed (may need QuickJS runtime): %v", err)
	}

	// command.spawn 只接受插件 bin/ 内的程序，测试需要先安装系统工具。
	for _, name := range binPrograms {
		installBinExecutable(t, filepath.Join(dataDir, entryPath, "bin"), name)
	}

	router := chi.NewRouter()
	manager.RegisterAPIRoutes(router)
	return manager, router
}

func TestUDPHostEventDeliveredDuringHTTPRequest(t *testing.T) {
	_, router := loadNetIntegrationTestPlugin(t, "udp-during-http")
	server := httptest.NewServer(router)
	defer server.Close()

	resp, err := http.Get(server.URL + "/api/v1/jsplugin/udp-during-http/api/scan")
	if err != nil {
		t.Fatalf("GET plugin route: %v", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, body = %s", resp.StatusCode, string(body))
	}

	var payload struct {
		Received []string `json:"received"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("unmarshal body %s: %v", string(body), err)
	}
	if len(payload.Received) != 1 || payload.Received[0] != "hello" {
		t.Fatalf("received = %#v, want [hello]", payload.Received)
	}
}

// tcpEchoJSCodeTemplate 建立 TCP 连接、send 含多字节 UTF-8 的文本、通过 onData
// 收回 echo 数据并解码。%d 由测试填入 echo server 端口。验证完整链路：
// JS tcpConnect → bridge → Go dial/readLoop → postHostEvent("tcp_data") →
// __dispatchHostEvent → sock.onData，且 base64 通道对多字节 UTF-8 二进制安全。
// 文本 → 字节串用 unescape(encodeURIComponent)，字节串 → 文本用 decodeURIComponent(escape)。
const tcpEchoJSCodeTemplate = `
globalThis.onInit = async function() {};
globalThis.onDeinit = async function() {};
globalThis.onHTTPRequest = async function(req) {
    var text = "状态:播放中♪ end";
    var received = "";
    var sock = await songloft.net.tcpConnect("127.0.0.1", %d, { timeout: 2000 });
    sock.onData(function(data) { received += atob(data); }); // 累积原始字节串
    await sock.send(unescape(encodeURIComponent(text)));      // UTF-8 文本 → 字节串
    await new Promise(function(resolve) { setTimeout(resolve, 300); });
    await sock.close();
    return {
        statusCode: 200,
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ text: decodeURIComponent(escape(received)) })
    };
};
`

func TestTCPHostEventDeliveredDuringHTTPRequest(t *testing.T) {
	port, stop := startEchoServer(t)
	defer stop()

	jsCode := fmt.Sprintf(tcpEchoJSCodeTemplate, port)
	_, router := loadNetIntegrationTestPluginWithCode(t, "tcp-during-http", jsCode)
	server := httptest.NewServer(router)
	defer server.Close()

	resp, err := http.Get(server.URL + "/api/v1/jsplugin/tcp-during-http/api/scan")
	if err != nil {
		t.Fatalf("GET plugin route: %v", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, body = %s", resp.StatusCode, string(body))
	}

	var payload struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("unmarshal body %s: %v", string(body), err)
	}
	// 多字节 UTF-8 经 TCP base64 往返应完好还原（raw string 方案会损坏为 U+FFFD）
	if want := "状态:播放中♪ end"; payload.Text != want {
		t.Fatalf("text = %q, want %q", payload.Text, want)
	}
}

const tcpListenJSCode = `
var acceptedText = '';
var listener;
globalThis.onInit = async function() {};
globalThis.onDeinit = async function() { if (listener) await listener.close(); };
globalThis.onHTTPRequest = async function(req) {
    if (req.path === '/api/start') {
        listener = await songloft.net.tcpListen('127.0.0.1:0', function(socket) {
            socket.onData(function(data) {
                acceptedText += atob(data);
                socket.send(new Uint8Array([0, 127, 128, 255])).then(function() { return socket.close(); });
            });
        });
        return { statusCode: 200, headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ address: listener.localAddr }) };
    }
    if (req.path === '/api/result') {
        return { statusCode: 200, headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ received: acceptedText }) };
    }
    return { statusCode: 404, body: 'not found' };
};
`

func TestTCPListenerAcceptsAndDeliversDataToQuickJS(t *testing.T) {
	_, router := loadNetIntegrationTestPluginWithPermissions(t, "tcp-listen-integration", tcpListenJSCode,
		[]string{PermNet, PermNetListen})
	server := httptest.NewServer(router)
	defer server.Close()

	response, err := http.Get(server.URL + "/api/v1/jsplugin/tcp-listen-integration/api/start")
	if err != nil {
		t.Fatalf("start listener: %v", err)
	}
	var started struct {
		Address string `json:"address"`
	}
	if err := json.NewDecoder(response.Body).Decode(&started); err != nil {
		response.Body.Close()
		t.Fatalf("decode listener address: %v", err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("start status = %d", response.StatusCode)
	}

	connection, err := net.DialTimeout("tcp4", started.Address, 2*time.Second)
	if err != nil {
		t.Fatalf("dial plugin listener %q: %v", started.Address, err)
	}
	defer connection.Close()
	_ = connection.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := connection.Write([]byte("ping")); err != nil {
		t.Fatalf("write to listener: %v", err)
	}
	ack := make([]byte, 4)
	if _, err := io.ReadFull(connection, ack); err != nil {
		t.Fatalf("read listener reply: %v", err)
	}
	if !slices.Equal(ack, []byte{0, 127, 128, 255}) {
		t.Fatalf("listener reply = %v, want [0 127 128 255]", ack)
	}

	result, err := http.Get(server.URL + "/api/v1/jsplugin/tcp-listen-integration/api/result")
	if err != nil {
		t.Fatalf("read plugin result: %v", err)
	}
	defer result.Body.Close()
	var payload struct {
		Received string `json:"received"`
	}
	if err := json.NewDecoder(result.Body).Decode(&payload); err != nil {
		t.Fatalf("decode plugin result: %v", err)
	}
	if result.StatusCode != http.StatusOK || payload.Received != "ping" {
		t.Fatalf("result status=%d received=%q, want 200 and ping", result.StatusCode, payload.Received)
	}
}

const commandStreamJSCode = `
globalThis.onInit = async function() {};
globalThis.onDeinit = async function() {};
globalThis.onHTTPRequest = async function(req) {
    var process = await songloft.command.spawn('cat');
    await process.write(new Uint8Array([0, 1, 127, 128, 255, 115, 108]));
    await process.closeStdin();
    var output = [];
    for (var chunk; (chunk = await process.readStdout()) !== null;) {
        for (var i = 0; i < chunk.length; i++) output.push(chunk[i]);
    }
    var result = await process.wait();
    await process.close();
    return { statusCode: 200, headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ output: output, exitCode: result.exitCode }) };
};
`

func TestCommandStreamAPIWorksFromQuickJS(t *testing.T) {
	if _, err := exec.LookPath("cat"); err != nil {
		t.Skip("cat executable is unavailable")
	}
	_, router := loadNetIntegrationTestPluginWithPermissions(t, "command-stream-integration", commandStreamJSCode, []string{PermCommand}, "cat")
	server := httptest.NewServer(router)
	defer server.Close()

	response, err := http.Get(server.URL + "/api/v1/jsplugin/command-stream-integration/api/stream")
	if err != nil {
		t.Fatalf("invoke command stream plugin: %v", err)
	}
	defer response.Body.Close()
	var payload struct {
		Output   []int `json:"output"`
		ExitCode int   `json:"exitCode"`
	}
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		t.Fatalf("decode command stream response: %v", err)
	}
	wantInts := []int{0, 1, 127, 128, 255, 115, 108}
	if response.StatusCode != http.StatusOK || payload.ExitCode != 0 || !slices.Equal(payload.Output, wantInts) {
		t.Fatalf("status=%d output=%v exitCode=%d, want output=%v and exitCode 0", response.StatusCode, payload.Output, payload.ExitCode, wantInts)
	}
}

const commandStreamConcurrentJSCode = `
globalThis.onInit = async function() {};
globalThis.onDeinit = async function() {};
globalThis.onHTTPRequest = async function(req) {
    var process = await songloft.command.spawn('cat');
    var outputBytes = 0;
    var reader = (async function() {
        for (var chunk; (chunk = await process.readStdout()) !== null;) outputBytes += chunk.length;
    })();
    for (var i = 0; i < 24; i++) await process.write(new Uint8Array(16384));
    await process.closeStdin();
    await reader;
    var result = await process.wait();
    await process.close();
    return { statusCode: 200, headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ outputBytes: outputBytes, exitCode: result.exitCode }) };
};
`

func TestCommandStreamAppliesBackpressureDuringConcurrentReadWrite(t *testing.T) {
	if _, err := exec.LookPath("cat"); err != nil {
		t.Skip("cat executable is unavailable")
	}
	_, router := loadNetIntegrationTestPluginWithPermissions(t, "command-stream-backpressure", commandStreamConcurrentJSCode, []string{PermCommand}, "cat")
	server := httptest.NewServer(router)
	defer server.Close()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/api/v1/jsplugin/command-stream-backpressure/api/stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Timeout: 10 * time.Second}
	// -race also instruments the Go implementation of QuickJS. The same 384 KiB
	// round trip can then take over a minute. Keep the ordinary deadline and
	// use the host's bounded long-call path only for instrumented builds.
	if info, ok := debug.ReadBuildInfo(); ok && slices.Contains(info.Settings, debug.BuildSetting{Key: "-race", Value: "true"}) {
		req.Header.Set("X-Plugin-Timeout-Ms", strconv.FormatInt(maxCallTimeout.Milliseconds(), 10))
		client.Timeout = maxCallTimeout + 10*time.Second
	}
	response, err := client.Do(req)
	if err != nil {
		t.Fatalf("invoke command stream plugin: %v", err)
	}
	defer response.Body.Close()
	var payload struct {
		OutputBytes int `json:"outputBytes"`
		ExitCode    int `json:"exitCode"`
	}
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		t.Fatalf("decode command stream response: %v", err)
	}
	if response.StatusCode != http.StatusOK || payload.OutputBytes != 24*16384 || payload.ExitCode != 0 {
		t.Fatalf("status=%d outputBytes=%d exitCode=%d", response.StatusCode, payload.OutputBytes, payload.ExitCode)
	}
}
