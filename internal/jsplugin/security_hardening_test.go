package jsplugin

import (
	"archive/zip"
	"bytes"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// TestApplyPluginResponseHeaders 插件不能覆盖会话/跳转/长度类响应头。
func TestApplyPluginResponseHeaders(t *testing.T) {
	rec := httptest.NewRecorder()
	applyPluginResponseHeaders(rec, map[string]string{
		"Content-Type":                "text/html; charset=utf-8",
		"Cache-Control":               "no-store",
		"Set-Cookie":                  "session=evil",
		"Location":                    "https://evil.example",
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
	for _, key := range []string{"Set-Cookie", "Location", "Content-Length", "Transfer-Encoding", "Access-Control-Allow-Origin"} {
		if got := h.Get(key); got != "" {
			t.Errorf("%s should be filtered, got %q", key, got)
		}
	}
}

// TestIsPathInsideDir 解压路径必须真正位于目标目录内，字符串前缀会被 ../ 绕过。
func TestIsPathInsideDir(t *testing.T) {
	base := filepath.Join(string(os.PathSeparator), "tmp", "plugin-data")
	cases := []struct {
		path string
		want bool
	}{
		{filepath.Join(base, "static", "a.js"), true},
		{filepath.Join(base, "bin", "tool"), true},
		{filepath.Join(base, "..", "static-evil", "a.js"), false},
		{base + "-evil/a.js", false},
	}
	for _, tc := range cases {
		if got := isPathInsideDir(tc.path, base); got != tc.want {
			t.Errorf("isPathInsideDir(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}

// TestResolvePrivateHost 只解析一次并拒绝公网地址，避免 DNS 重绑定绕过内网限制。
func TestResolvePrivateHost(t *testing.T) {
	ips, err := resolvePrivateHost("127.0.0.1")
	if err != nil || len(ips) == 0 || !ips[0].IsLoopback() {
		t.Fatalf("loopback literal: ips=%v err=%v", ips, err)
	}
	if _, err := resolvePrivateHost("8.8.8.8"); err == nil {
		t.Error("public address must be rejected")
	}
	if !isPrivateHostAllowed("10.0.0.1") {
		t.Error("private address should be allowed")
	}
}

// TestReadLimitedZipEntry 即使 zip 头声明尺寸不可信，实际读取也不能超过上限。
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
		origin string
		want   bool
	}{
		{"", true}, // 非浏览器客户端
		{"http://192.168.1.1:8080", true},
		{"https://192.168.1.1:8080", true},
		{"http://evil.example", false},
		{"http://192.168.1.1.evil.example", false},
	}
	for _, tc := range cases {
		r := httptest.NewRequest("GET", "http://192.168.1.1:8080/ws", nil)
		r.Header.Set("Origin", tc.origin)
		if got := check(r); got != tc.want {
			t.Errorf("origin %q: got %v want %v", tc.origin, got, tc.want)
		}
	}
}
