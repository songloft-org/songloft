package jsplugin

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// base64 透传覆盖：TCP onData → transcode.write → transcode.read → HTTP/TCP 写，
// 全链路都能直接转发 base64 字符串，不必 atob + btoa 往返。

const transcodeBase64JSCode = `
globalThis.onInit = async function() {};
globalThis.onDeinit = async function() {};
globalThis.onHTTPRequest = async function(req) {
    var stream = await songloft.transcode.openStream({
        input: { format: 'auto' },
        output: { preset: 'mp3-128k' }
    });
    var typeError = '';
    try {
        await stream.write(new Uint8Array([1]), { base64: true });
    } catch (e) {
        typeError = String(e && e.message ? e.message : e);
    }
    await stream.write('AQID+g==', { base64: true });
    await stream.closeInput();
    var out = '';
    for (var chunk; (chunk = await stream.read({ base64: true })) !== null;) {
        if (typeof chunk !== 'string') { out = 'NOT_STRING'; break; }
        out += chunk;
    }
    var result = await stream.result();
    await stream.cancel();
    return {
        statusCode: 200,
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ out: out, exitCode: result.exitCode, typeError: typeError })
    };
};
`

func TestTranscodeBase64PassthroughFromQuickJS(t *testing.T) {
	router := loadHostCapPlugin(t, "transcode-base64", transcodeBase64JSCode,
		[]string{PermTranscode}, writeFakeFFmpeg(t, "#!/bin/sh\nexec cat\n"))
	server := httptest.NewServer(router)
	defer server.Close()

	response, err := http.Get(server.URL + "/api/v1/jsplugin/transcode-base64/api/run")
	if err != nil {
		t.Fatalf("invoke plugin: %v", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.StatusCode, body)
	}
	var payload struct {
		Out       string `json:"out"`
		ExitCode  int    `json:"exitCode"`
		TypeError string `json:"typeError"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode body %s: %v", body, err)
	}
	if payload.Out != "AQID+g==" {
		t.Fatalf("base64 read output = %q, want %q (fake ffmpeg echoes input)", payload.Out, "AQID+g==")
	}
	if payload.ExitCode != 0 {
		t.Fatalf("exitCode = %d, want 0", payload.ExitCode)
	}
	if !strings.Contains(payload.TypeError, "must be a string") {
		t.Fatalf("typeError = %q, want base64 type guard message", payload.TypeError)
	}
}

func TestTCPSendBase64FromQuickJS(t *testing.T) {
	port, stop := startEchoServer(t)
	defer stop()

	js := fmt.Sprintf(`
globalThis.onInit = async function() {};
globalThis.onDeinit = async function() {};
globalThis.onHTTPRequest = async function(req) {
    var sock = await songloft.net.tcpConnect('127.0.0.1', %d, { timeout: 5000 });
    var received = '';
    var finish;
    var done = new Promise(function(resolve) { finish = resolve; });
    sock.onData(function(b64) {
        received += b64;
        finish();
    });
    var typeError = '';
    try {
        await sock.send(new Uint8Array([1]), { base64: true });
    } catch (e) {
        typeError = String(e && e.message ? e.message : e);
    }
    await sock.send('aGVsbG8=', { base64: true });
    await done;
    await sock.close();
    return {
        statusCode: 200,
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ received: received, typeError: typeError })
    };
};
`, port)

	router := loadHostCapPlugin(t, "tcp-base64", js, []string{PermNet}, "")
	server := httptest.NewServer(router)
	defer server.Close()

	response, err := http.Get(server.URL + "/api/v1/jsplugin/tcp-base64/api/run")
	if err != nil {
		t.Fatalf("invoke plugin: %v", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.StatusCode, body)
	}
	var payload struct {
		Received  string `json:"received"`
		TypeError string `json:"typeError"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode body %s: %v", body, err)
	}
	if payload.Received != "aGVsbG8=" {
		t.Fatalf("echoed base64 = %q, want %q", payload.Received, "aGVsbG8=")
	}
	if !strings.Contains(payload.TypeError, "must be a string") {
		t.Fatalf("typeError = %q, want base64 type guard message", payload.TypeError)
	}
}

const httpServeBase64JSCode = `
globalThis.onInit = async function() {};
globalThis.onDeinit = async function() {};
globalThis.onHTTPRequest = async function(req) {
    if (req.path === '/api/start') {
        var server = await songloft.net.httpServe('127.0.0.1:0', async function(request) {
            await request.respond({ status: 200, headers: { 'Content-Type': 'audio/mpeg' } });
            await request.write('AQID', { base64: true });
            await request.end();
        });
        return {
            statusCode: 200,
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ address: server.localAddr })
        };
    }
    return { statusCode: 404, body: 'not found' };
};
`

func TestHTTPServeWriteBase64FromQuickJS(t *testing.T) {
	router := loadHostCapPlugin(t, "httpserve-base64", httpServeBase64JSCode,
		[]string{PermNet, PermNetListen}, "")
	server := httptest.NewServer(router)
	defer server.Close()

	response, err := http.Get(server.URL + "/api/v1/jsplugin/httpserve-base64/api/start")
	if err != nil {
		t.Fatalf("start http server: %v", err)
	}
	var started struct {
		Address string `json:"address"`
	}
	if err := json.NewDecoder(response.Body).Decode(&started); err != nil {
		response.Body.Close()
		t.Fatalf("decode start response: %v", err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusOK || started.Address == "" {
		t.Fatalf("start status=%d address=%q", response.StatusCode, started.Address)
	}

	client := &http.Client{Timeout: 10 * time.Second}
	stream, err := client.Get("http://" + started.Address + "/live/stream.mp3")
	if err != nil {
		t.Fatalf("GET plugin HTTP server: %v", err)
	}
	defer stream.Body.Close()
	body, err := io.ReadAll(stream.Body)
	if err != nil {
		t.Fatalf("read stream body: %v", err)
	}
	if stream.StatusCode != http.StatusOK {
		t.Fatalf("stream status = %d", stream.StatusCode)
	}
	if len(body) != 3 || body[0] != 1 || body[1] != 2 || body[2] != 3 {
		t.Fatalf("stream body = %v, want [1 2 3]", body)
	}
}
