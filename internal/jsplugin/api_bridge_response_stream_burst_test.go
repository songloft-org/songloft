package jsplugin

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// burstBackpressureJS 一次发起 400 个数据流 bridge 调用，然后同步阻塞事件循环
// 1.5 秒：asyncResults（cap 256）必然写满。丢弃任一结果都会让 Promise.all 永久
// pending，流永远不会 end，客户端读不到完整 body。
const burstBackpressureJS = `
globalThis.onInit = async function() {};
globalThis.onDeinit = async function() {};

globalThis.onHTTPRequest = async function(req) {
    if (req.path === '/live/burst.mp3') {
        var s = req.createStream({ writeTimeoutMs: 15000 });
        await s.respond({ status: 200, headers: { 'Content-Type': 'audio/mpeg' } });
        setTimeout(async function() {
            var promises = [];
            for (var i = 0; i < 400; i++) {
                promises.push(s.write('AQID', { base64: true }));
            }
            // 同步忙等：期间事件循环不 drain asyncResults，通道必然写满。
            var started = Date.now();
            while (Date.now() - started < 1500) {}
            await Promise.all(promises);
            await s.end();
        }, 10);
        return s;
    }
    return { statusCode: 404, body: 'not found' };
};
`

// TestResponseStreamBurstDoesNotDropBridgeResults 验证数据流 action 的结果在
// asyncResults 写满时不会被丢弃（阻塞投递）：丢弃会让 JS 侧 Promise 永不 settle，
// fanout 循环随之永久挂住（FFmpeg 进程、转码槽位、已开的流全部卡到客户端断开）。
func TestResponseStreamBurstDoesNotDropBridgeResults(t *testing.T) {
	router := loadHostCapPlugin(t, "resp-burst", burstBackpressureJS, nil, "")
	server := httptest.NewServer(router)
	defer server.Close()

	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Get(server.URL + "/api/v1/jsplugin/resp-burst/live/burst.mp3")
	if err != nil {
		t.Fatalf("GET burst: %v", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read burst body: %v", err)
	}
	if len(body) != 400*3 {
		t.Fatalf("body = %d bytes, want %d（丢弃任一 bridge 结果都会让流永远不 end）",
			len(body), 400*3)
	}
}
