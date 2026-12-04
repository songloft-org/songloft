package jsplugin

import (
	"archive/zip"
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
)

// HTTP framing and cookies are host-owned, while plugin redirects are preserved.
func TestApplyPluginResponseHeaders(t *testing.T) {
	rec := httptest.NewRecorder()
	applyPluginResponseHeaders(rec, map[string]string{
		"Content-Type":                "text/html; charset=utf-8",
		"Cache-Control":               "no-store",
		"Set-Cookie":                  "session=evil",
		"Location":                    "static/index.html",
		"Content-Length":              "999",
		"Transfer-Encoding":           "chunked",
		"Access-Control-Allow-Origin": "*",
	})

	h := rec.Header()
	if got := h.Get("Content-Type"); got != "text/html; charset=utf-8" {
		t.Errorf("Content-Type: got %q", got)
	}
	if got := h.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control: got %q", got)
	}
	if got := h.Get("Location"); got != "static/index.html" {
		t.Errorf("Location: got %q", got)
	}
	for _, key := range []string{"Set-Cookie", "Content-Length", "Transfer-Encoding", "Access-Control-Allow-Origin"} {
		if got := h.Get(key); got != "" {
			t.Errorf("%s should be filtered, got %q", key, got)
		}
	}
}

func TestPluginRedirectRetainsLocation(t *testing.T) {
	pluginsDir, dataDir, repo, _ := setupTestEnv(t)
	const entryPath = "redirect-test"
	const js = `globalThis.onHTTPRequest = () => ({
		statusCode: 302,
		headers: {Location: "static/index.html"},
		body: ""
	});`
	pkg := NewPackageManager(pluginsDir, dataDir, repo)
	if _, _, err := pkg.InstallFromUpload(createTestPluginZip(t, testManifest(entryPath), js)); err != nil {
		t.Fatal(err)
	}
	manager := NewManager(repo, pluginsDir, dataDir, "", nil, nil)
	t.Cleanup(func() { _ = manager.Close() })
	router := chi.NewRouter()
	manager.RegisterAPIRoutes(router)

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/jsplugin/"+entryPath+"/settings", nil))
	if location := rec.Header().Get("Location"); rec.Code != http.StatusFound || location != "static/index.html" {
		t.Fatalf("redirect returned HTTP %d with Location %q", rec.Code, location)
	}
}

func TestReadLimitedZipEntry(t *testing.T) {
	buf := new(bytes.Buffer)
	zw := zip.NewWriter(buf)
	w, err := zw.Create("test.txt")
	if err != nil {
		t.Fatalf("create zip entry: %v", err)
	}
	if _, err := w.Write([]byte("hello world")); err != nil {
		t.Fatalf("write zip entry: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}

	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatalf("open zip: %v", err)
	}
	if _, err := readLimitedZipEntry(zr.File[0], 5); err == nil {
		t.Error("oversized entry should be rejected")
	}
	data, err := readLimitedZipEntry(zr.File[0], 32)
	if err != nil || string(data) != "hello world" {
		t.Errorf("normal entry: data=%q err=%v", data, err)
	}
}

// TestWebSocketCheckOrigin 跨站页面不能连上插件 WebSocket。
func TestWebSocketCheckOrigin(t *testing.T) {
	check := inboundWebSocketUpgrader.CheckOrigin
	cases := []struct {
		host   string
		origin string
		want   bool
	}{
		{"192.168.1.1:8080", "", true},
		{"192.168.1.1:8080", "http://192.168.1.1:8080", true},
		{"192.168.1.1:8080", "https://192.168.1.1:8080", true},
		{"192.168.1.1:8080", "http://evil.example", false},
		{"192.168.1.1:8080", "http://192.168.1.1.evil.example", false},
		{"nas.example:80", "http://nas.example", true},
		{"nas.example:443", "https://nas.example", true},
		{"[::1]", "https://[::1]:443", true},
		{"nas.example:8080", "https://nas.example", false},
	}
	for _, tc := range cases {
		r := httptest.NewRequest("GET", "http://"+tc.host+"/ws", nil)
		r.Header.Set("Origin", tc.origin)
		if got := check(r); got != tc.want {
			t.Errorf("origin %q for host %q: got %v want %v", tc.origin, tc.host, got, tc.want)
		}
	}
}
