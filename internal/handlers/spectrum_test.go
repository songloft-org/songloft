package handlers

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/go-chi/chi/v5"

	"songloft/internal/models"
	"songloft/internal/services"
)

func TestSpectrumHandler_GetSpectrumServesFile(t *testing.T) {
	dir := t.TempDir()
	svc := services.NewSpectrumService(dir)

	// 预置一个有效频谱文件
	stub := make([]byte, 14+32)
	copy(stub, "SPC1")
	if err := os.WriteFile(svc.Path(123), stub, 0o644); err != nil {
		t.Fatal(err)
	}

	// SongService 用 nil 也能工作（文件已存在，不会查库）
	h := NewSpectrumHandler(svc, nil, nil)

	r := chi.NewRouter()
	r.Get("/songs/{id}/spectrum", h.GetSpectrum)
	req := httptest.NewRequest(http.MethodGet, "/songs/123/spectrum", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status %d, body %s", w.Code, w.Body.String())
	}
	if w.Body.Len() != len(stub) {
		t.Errorf("body %d bytes, want %d", w.Body.Len(), len(stub))
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/octet-stream" {
		t.Errorf("content-type %q", ct)
	}
}

func TestSpectrumHandler_GetSpectrumJSON(t *testing.T) {
	dir := t.TempDir()
	svc := services.NewSpectrumService(dir)
	stub := make([]byte, 14+32)
	copy(stub, "SPC1")
	for i := 14; i < len(stub); i++ {
		stub[i] = byte(i)
	}
	if err := os.WriteFile(svc.Path(456), stub, 0o644); err != nil {
		t.Fatal(err)
	}
	h := NewSpectrumHandler(svc, nil, nil)
	r := chi.NewRouter()
	r.Get("/songs/{id}/spectrum.json", h.GetSpectrumJSON)
	req := httptest.NewRequest(http.MethodGet, "/songs/456/spectrum.json", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d", w.Code)
	}
	// 解析 JSON 里的 base64，还原后应与原文件一致
	var resp struct {
		Format string `json:"format"`
		Data   string `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("json: %v", err)
	}
	if resp.Format != "spc1" {
		t.Errorf("format %q", resp.Format)
	}
	decoded, err := base64.StdEncoding.DecodeString(resp.Data)
	if err != nil {
		t.Fatalf("base64: %v", err)
	}
	if !bytes.Equal(decoded, stub) {
		t.Errorf("decoded %d bytes, want %d", len(decoded), len(stub))
	}
}

func TestSpectrumHandler_GetSpectrumBadID(t *testing.T) {
	h := NewSpectrumHandler(services.NewSpectrumService(t.TempDir()), nil, nil)
	r := chi.NewRouter()
	r.Get("/songs/{id}/spectrum", h.GetSpectrum)

	for _, path := range []string{"/songs/abc/spectrum", "/songs/-1/spectrum"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", path, w.Code)
		}
	}
}

func TestSpectrumHandler_BatchStatusInitial(t *testing.T) {
	h := NewSpectrumHandler(services.NewSpectrumService(t.TempDir()), nil, nil)
	req := httptest.NewRequest(http.MethodGet, "/spectra/status", nil)
	w := httptest.NewRecorder()
	h.GetSpectrumStatus(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d", w.Code)
	}
	if body := w.Body.String(); !contains(body, `"status":"idle"`) {
		t.Errorf("body %q, want idle status", body)
	}
}

func TestSpectrumService_ResolveSource(t *testing.T) {
	// 验证相对路径按 music_path 拼接
	h := NewSpectrumHandler(nil, nil, func() string { return "/data/music" })
	song := &models.Song{FilePath: "周杰伦/夜曲.mp3"}
	path, start, end := h.resolveSource(song)
	want := filepath.Join("/data/music", "周杰伦/夜曲.mp3")
	if path != want || start != 0 || end != 0 {
		t.Errorf("got %q/%v/%v, want %q/0/0", path, start, end, want)
	}
	// 绝对路径不拼（用平台绝对路径，避免 Windows 上 /mnt 被当相对路径）
	absPath := filepath.Join(os.TempDir(), "song.mp3")
	abs := &models.Song{FilePath: absPath}
	path, _, _ = h.resolveSource(abs)
	if path != absPath {
		t.Errorf("abs path changed: %q, want %q", path, absPath)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

var _ = context.Background
