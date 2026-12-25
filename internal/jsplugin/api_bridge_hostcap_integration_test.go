package jsplugin

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"songloft/internal/database/testutil"
	"songloft/internal/services"
)

// loadHostCapPlugin 加载一个带宿主能力（transcode / httpServe）的测试插件。
func loadHostCapPlugin(t *testing.T, entryPath, jsCode string, permissions []string, ffmpegPath string) http.Handler {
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

	if ffmpegPath != "" {
		db := testutil.OpenMemoryDB(t)
		cache := services.NewCacheService(t.TempDir(), services.NewConfigService(db.ConfigRepository()))
		cache.SetFFmpegPath(ffmpegPath)
		manager.SetCacheService(cache)
	}

	if err := manager.LoadPlugin(ctx, plugin); err != nil {
		t.Skipf("LoadPlugin failed (may need QuickJS runtime): %v", err)
	}

	router := chi.NewRouter()
	manager.RegisterAPIRoutes(router)
	return router
}

const transcodeJSCode = `
globalThis.onInit = async function() {};
globalThis.onDeinit = async function() {};
globalThis.onHTTPRequest = async function(req) {
    var stream = await songloft.transcode.openStream({
        input: { format: 'auto' },
        output: { preset: 'mp3-128k' }
    });
    await stream.write(new Uint8Array([1, 2, 3, 250]));
    await stream.closeInput();
    var total = 0, chunks = 0;
    for (var chunk; (chunk = await stream.read()) !== null;) {
        total += chunk.length;
        chunks++;
    }
    var result = await stream.result();
    await stream.cancel();
    return {
        statusCode: 200,
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ total: total, chunks: chunks, exitCode: result.exitCode, presets: stream.presets })
    };
};
`

func TestTranscodeAPIWorksFromQuickJS(t *testing.T) {
	router := loadHostCapPlugin(t, "transcode-integration", transcodeJSCode,
		[]string{PermTranscode}, writeFakeFFmpeg(t, "#!/bin/sh\nexec cat\n"))
	server := httptest.NewServer(router)
	defer server.Close()

	response, err := http.Get(server.URL + "/api/v1/jsplugin/transcode-integration/api/run")
	if err != nil {
		t.Fatalf("invoke transcode plugin: %v", err)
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
		Total    int      `json:"total"`
		Chunks   int      `json:"chunks"`
		ExitCode int      `json:"exitCode"`
		Presets  []string `json:"presets"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode body %s: %v", body, err)
	}
	if payload.Total != 4 {
		t.Fatalf("total = %d, want 4 (round-tripped input)", payload.Total)
	}
	if payload.ExitCode != 0 {
		t.Fatalf("exitCode = %d, want 0", payload.ExitCode)
	}
	if len(payload.Presets) == 0 {
		t.Fatal("presets list missing from open result")
	}
}

const httpServeJSCode = `
globalThis.onInit = async function() {};
globalThis.onDeinit = async function() {};
globalThis.onHTTPRequest = async function(req) {
    if (req.path === '/api/start') {
        var server = await songloft.net.httpServe('127.0.0.1:0', async function(request) {
            await request.respond({ status: 200, headers: { 'Content-Type': 'audio/mpeg' } });
            await request.write(new Uint8Array([1, 2, 3]));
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

func TestHTTPServeAPIWorksFromQuickJS(t *testing.T) {
	router := loadHostCapPlugin(t, "httpserve-integration", httpServeJSCode,
		[]string{PermNet, PermNetListen}, "")
	server := httptest.NewServer(router)
	defer server.Close()

	response, err := http.Get(server.URL + "/api/v1/jsplugin/httpserve-integration/api/start")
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
	if got := stream.Header.Get("Content-Type"); got != "audio/mpeg" {
		t.Fatalf("Content-Type = %q", got)
	}
}
