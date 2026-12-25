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

// broadcastIntegrationJS 三路流 + 一次 broadcast：验证一次 bridge 往返写多路，
// 以及返回值 { written, failed }。
const broadcastIntegrationJS = `
globalThis.onInit = async function() {};
globalThis.onDeinit = async function() {};
globalThis.__bcast = [];
globalThis.__bcastResult = null;

globalThis.onHTTPRequest = async function(req) {
    if (req.path === '/live/broadcast.mp3') {
        var s = req.createStream({ writeTimeoutMs: 5000 });
        await s.respond({ status: 200, headers: { 'Content-Type': 'audio/mpeg' } });
        globalThis.__bcast.push(s);
        if (globalThis.__bcast.length === 3) {
            setTimeout(async function() {
                try {
                    globalThis.__bcastResult = await globalThis.__bcast[0].broadcast(
                        globalThis.__bcast, 'AQID', { base64: true });
                } catch (e) {
                    globalThis.__bcastResult = { error: String(e && e.message ? e.message : e) };
                }
                for (var i = 0; i < globalThis.__bcast.length; i++) {
                    await globalThis.__bcast[i].end();
                }
            }, 50);
        }
        return s;
    }
    if (req.path === '/api/bcast-result') {
        return {
            statusCode: 200,
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ result: globalThis.__bcastResult })
        };
    }
    return { statusCode: 404, body: 'not found' };
};
`

func TestResponseStreamBroadcastFromQuickJS(t *testing.T) {
	router := loadHostCapPlugin(t, "resp-bcast", broadcastIntegrationJS, nil, "")
	server := httptest.NewServer(router)
	defer server.Close()

	client := &http.Client{Timeout: 20 * time.Second}
	var wg sync.WaitGroup
	bodies := make([][]byte, 3)
	errs := make([]error, 3)
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			resp, err := client.Get(server.URL + "/api/v1/jsplugin/resp-bcast/live/broadcast.mp3")
			if err != nil {
				errs[i] = err
				return
			}
			defer resp.Body.Close()
			bodies[i], errs[i] = io.ReadAll(resp.Body)
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("fan %d: %v", i, err)
		}
		got := bodies[i]
		if len(got) != 3 || got[0] != 1 || got[1] != 2 || got[2] != 3 {
			t.Fatalf("fan %d body = %v, want [1 2 3]", i, got)
		}
	}

	resp, err := client.Get(server.URL + "/api/v1/jsplugin/resp-bcast/api/bcast-result")
	if err != nil {
		t.Fatalf("GET result: %v", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read result: %v", err)
	}
	var payload struct {
		Result struct {
			Written   int      `json:"written"`
			Failed    int      `json:"failed"`
			FailedIDs []string `json:"failedIds"`
			Error     string   `json:"error"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode %q: %v", raw, err)
	}
	if payload.Result.Error != "" {
		t.Fatalf("broadcast threw: %s", payload.Result.Error)
	}
	if payload.Result.Written != 3 || payload.Result.Failed != 0 {
		t.Fatalf("result = %+v, want written=3 failed=0", payload.Result)
	}
}
