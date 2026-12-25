package jsplugin

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// 妙播式链路：handler 立即返回流句柄，定时器在 handler 返回之后继续写，
// 期间插件的其他请求仍能正常响应（证明插件 worker 没有被流占住）。
const responseStreamJSCode = `
globalThis.onInit = async function() {};
globalThis.onDeinit = async function() {};
globalThis.__closeReasons = [];

globalThis.onHTTPRequest = async function(req) {
    if (req.path === '/live/throws-after-open.mp3') {
        // 响应头已发出后 handler 抛错：宿主不能叠加错误响应（会二次写头并污染已发出的流）。
        var throwStream = req.createStream();
        await throwStream.respond({ status: 200, headers: { 'Content-Type': 'audio/mpeg' } });
        throw new Error('boom after respond');
    }
    if (req.path === '/live/hold.mp3') {
        // 只开流不写也不结束：用于验证并发配额。
        var holdStream = req.createStream();
        await holdStream.respond({ status: 200, headers: { 'Content-Type': 'audio/mpeg' } });
        return holdStream;
    }
    if (req.path === '/live/until-disconnect.mp3') {
        // 持续写直到失败：客户端断开后小数据量写只会进内核缓冲区，
        // 必须写满发送缓冲才能可靠拿到 EPIPE / 写超时。
        var disconnectStream = req.createStream({ writeTimeoutMs: 2000 });
        disconnectStream.onClose(function(e) { globalThis.__closeReasons.push(e.reason); });
        await disconnectStream.respond({ status: 200, headers: { 'Content-Type': 'audio/mpeg' } });
        var filler = 'A'.repeat(65536);
        setTimeout(async function() {
            try {
                for (var i = 0; i < 500; i++) {
                    await disconnectStream.write(filler, { base64: true });
                }
                await disconnectStream.end();
            } catch (e) {
                globalThis.__closeReasons.push('write-error');
            }
        }, 50);
        return disconnectStream;
    }
    if (req.path === '/live/stream.mp3' || req.path === '/live/quick.mp3') {
        var delay = req.path === '/live/quick.mp3' ? 50 : 300;
        var stream = req.createStream({ writeTimeoutMs: 5000 });
        stream.onClose(function(e) { globalThis.__closeReasons.push(e.reason); });
        await stream.respond({ status: 200, headers: { 'Content-Type': 'audio/mpeg' } });
        // handler 返回之后继续写：验证不占 worker、也不被调用超时掐断。
        setTimeout(async function() {
            try {
                await stream.write('AQID', { base64: true });
                await stream.write(new Uint8Array([4, 5]));
                await stream.end();
            } catch (e) {
                globalThis.__closeReasons.push('write-error');
            }
        }, delay);
        return stream;
    }
    if (req.path === '/api/ping') {
        return {
            statusCode: 200,
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ ok: true, closes: globalThis.__closeReasons })
        };
    }
    return { statusCode: 404, body: 'not found' };
};
`

func responseStreamRouter(t *testing.T) *httptest.Server {
	t.Helper()
	router := loadHostCapPlugin(t, "resp-stream", responseStreamJSCode, nil, "")
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)
	return server
}

func TestResponseStreamFromQuickJSAfterHandlerReturns(t *testing.T) {
	server := responseStreamRouter(t)

	client := &http.Client{Timeout: 15 * time.Second}
	response, err := client.Get(server.URL + "/api/v1/jsplugin/resp-stream/live/quick.mp3")
	if err != nil {
		t.Fatalf("GET stream: %v", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", response.StatusCode)
	}
	if got := response.Header.Get("Content-Type"); got != "audio/mpeg" {
		t.Fatalf("Content-Type = %q", got)
	}
	if len(response.TransferEncoding) == 0 || response.TransferEncoding[0] != "chunked" {
		t.Fatalf("TransferEncoding = %v, want chunked", response.TransferEncoding)
	}
	if len(body) != 5 || body[0] != 1 || body[1] != 2 || body[2] != 3 || body[3] != 4 || body[4] != 5 {
		t.Fatalf("body = %v, want [1 2 3 4 5]", body)
	}
}

func TestResponseStreamDoesNotBlockOtherRequests(t *testing.T) {
	server := responseStreamRouter(t)

	client := &http.Client{Timeout: 15 * time.Second}
	stream, err := client.Get(server.URL + "/api/v1/jsplugin/resp-stream/live/stream.mp3")
	if err != nil {
		t.Fatalf("GET stream: %v", err)
	}
	defer stream.Body.Close()

	// 流还没结束（插件 300ms 后才写第一块），此时另一个请求必须立刻得到响应。
	ping, err := client.Get(server.URL + "/api/v1/jsplugin/resp-stream/api/ping")
	if err != nil {
		t.Fatalf("GET ping while streaming: %v", err)
	}
	defer ping.Body.Close()
	if ping.StatusCode != http.StatusOK {
		t.Fatalf("ping status = %d, want 200 while stream is open", ping.StatusCode)
	}

	body, err := io.ReadAll(stream.Body)
	if err != nil {
		t.Fatalf("read stream body: %v", err)
	}
	if len(body) != 5 {
		t.Fatalf("stream body = %v, want 5 bytes", body)
	}
}

func TestResponseStreamClientDisconnectNotifiesPlugin(t *testing.T) {
	server := responseStreamRouter(t)

	client := &http.Client{Timeout: 15 * time.Second}
	stream, err := client.Get(server.URL + "/api/v1/jsplugin/resp-stream/live/until-disconnect.mp3")
	if err != nil {
		t.Fatalf("GET stream: %v", err)
	}
	// 不读 body 直接断开：宿主必须结束流并把原因推给插件，插件据此清理订阅者集合。
	stream.Body.Close()

	var reasons []string
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		ping, err := client.Get(server.URL + "/api/v1/jsplugin/resp-stream/api/ping")
		if err != nil {
			t.Fatalf("GET ping: %v", err)
		}
		var payload struct {
			Closes []string `json:"closes"`
		}
		decodeErr := json.NewDecoder(ping.Body).Decode(&payload)
		ping.Body.Close()
		if decodeErr != nil {
			t.Fatalf("decode ping: %v", decodeErr)
		}
		reasons = payload.Closes
		if containsReason(reasons, "client disconnected") {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if len(reasons) == 0 {
		t.Fatal("plugin never received a close event after client disconnect")
	}
	// 插件自己的 write 失败也会记一笔（'write-error'），所以只看是否包含宿主推的原因。
	if !containsReason(reasons, "client disconnected") {
		t.Fatalf("close reasons = %v, want to include client disconnected", reasons)
	}
}

func containsReason(reasons []string, want string) bool {
	for _, reason := range reasons {
		if reason == want {
			return true
		}
	}
	return false
}

func TestResponseStreamHEADHasNoBody(t *testing.T) {
	server := responseStreamRouter(t)

	request, err := http.NewRequest(http.MethodHead, server.URL+"/api/v1/jsplugin/resp-stream/live/quick.mp3", nil)
	if err != nil {
		t.Fatalf("new HEAD request: %v", err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("HEAD: %v", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read HEAD body: %v", err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", response.StatusCode)
	}
	if len(body) != 0 {
		t.Fatalf("HEAD body = %q, want empty", body)
	}
}

func TestResponseStreamQuotaExceededReturns503(t *testing.T) {
	server := responseStreamRouter(t)
	client := &http.Client{Timeout: 15 * time.Second}

	var mu sync.Mutex
	var opened []*http.Response
	var wg sync.WaitGroup
	for i := 0; i < maxResponseStreamsPerPlugin; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := client.Get(server.URL + "/api/v1/jsplugin/resp-stream/live/hold.mp3")
			if err != nil {
				t.Errorf("GET hold stream: %v", err)
				return
			}
			mu.Lock()
			opened = append(opened, resp)
			mu.Unlock()
		}()
	}
	wg.Wait()
	t.Cleanup(func() {
		for _, resp := range opened {
			resp.Body.Close()
		}
	})
	if len(opened) != maxResponseStreamsPerPlugin {
		t.Fatalf("opened %d streams, want %d", len(opened), maxResponseStreamsPerPlugin)
	}
	for _, resp := range opened {
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("held stream status = %d, want 200", resp.StatusCode)
		}
	}

	extra, err := client.Get(server.URL + "/api/v1/jsplugin/resp-stream/live/hold.mp3")
	if err != nil {
		t.Fatalf("GET beyond quota: %v", err)
	}
	defer extra.Body.Close()
	if extra.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status beyond quota = %d, want 503", extra.StatusCode)
	}
}

func TestResponseStreamHandlerThrowsAfterRespond(t *testing.T) {
	server := responseStreamRouter(t)

	client := &http.Client{Timeout: 15 * time.Second}
	response, err := client.Get(server.URL + "/api/v1/jsplugin/resp-stream/live/throws-after-open.mp3")
	if err != nil {
		t.Fatalf("GET stream: %v", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	// 响应头已经发出：客户端必须看到 200 + audio/mpeg，宿主不能再叠加 500/502 错误体。
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 (headers were already flushed)", response.StatusCode)
	}
	if got := response.Header.Get("Content-Type"); got != "audio/mpeg" {
		t.Fatalf("Content-Type = %q, want audio/mpeg", got)
	}
	if len(body) != 0 {
		t.Fatalf("body = %q, want empty (host must not append an error body)", body)
	}

	// 配额必须已经归还，插件后续请求正常工作。
	ping, err := client.Get(server.URL + "/api/v1/jsplugin/resp-stream/api/ping")
	if err != nil {
		t.Fatalf("GET ping: %v", err)
	}
	defer ping.Body.Close()
	if ping.StatusCode != http.StatusOK {
		t.Fatalf("ping status = %d, want 200", ping.StatusCode)
	}
}

func TestResponseStreamOrdinaryResponseUnaffected(t *testing.T) {
	server := responseStreamRouter(t)

	response, err := http.Get(server.URL + "/api/v1/jsplugin/resp-stream/api/ping")
	if err != nil {
		t.Fatalf("GET ping: %v", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", response.StatusCode)
	}
	var payload struct {
		OK bool `json:"ok"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode body %s: %v", body, err)
	}
	if !payload.OK {
		t.Fatalf("ordinary response body = %s", body)
	}

	missing, err := http.Get(server.URL + "/api/v1/jsplugin/resp-stream/api/nope")
	if err != nil {
		t.Fatalf("GET missing: %v", err)
	}
	defer missing.Body.Close()
	if missing.StatusCode != http.StatusNotFound {
		t.Fatalf("missing status = %d, want 404", missing.StatusCode)
	}
}
