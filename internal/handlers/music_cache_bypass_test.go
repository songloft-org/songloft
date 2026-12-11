package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"songloft/internal/database/testutil"
	"songloft/internal/models"
	"songloft/internal/services"
)

func TestFixedURLSongBypassesMediaCache(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg required for M4A and transcode fixtures")
	}
	makeAudio := func(duration string) []byte {
		path := filepath.Join(t.TempDir(), "audio.m4a")
		if out, err := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i",
			"sine=frequency=440:sample_rate=44100", "-t", duration, "-c:a", "aac", path).CombinedOutput(); err != nil {
			t.Fatalf("ffmpeg: %v: %s", err, out)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	old, current := makeAudio("32"), makeAudio("41")
	var media atomic.Pointer[[]byte]
	media.Store(&old)
	var upstreamRequests atomic.Int32
	var upstreamGETs atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamRequests.Add(1)
		if r.Method == http.MethodGet {
			upstreamGETs.Add(1)
		}
		w.Header().Set("Content-Type", "audio/mp4")
		if media.Load() == &old {
			w.Header().Set("Cache-Control", "no-store")
		} else {
			w.Header().Set("Cache-Control", "public, max-age=3600")
		}
		http.ServeContent(w, r, "current.m4a", time.Time{}, bytes.NewReader(*media.Load()))
	}))
	defer upstream.Close()

	db := testutil.OpenMemoryDB(t)
	repo := db.SongRepository()
	cacheDir := t.TempDir()
	cache := services.NewCacheService(cacheDir, services.NewConfigService(db.ConfigRepository()))
	defer cache.Shutdown()
	cache.SetCachePathCallbacks(repo.UpdateCachePathForRevision, repo.ClearCachePathIfCurrent, repo.ClearAllCachePaths, repo.ListSongsWithCache)
	handler := NewSongHandler(services.NewSongService(repo, nil, nil, nil, nil, nil), cache, nil, nil, nil, nil)
	router := chi.NewRouter()
	router.Put("/songs/{id}", handler.UpdateSong)
	router.Post("/songs/remote", handler.AddRemoteSongs)
	router.Get("/songs/{id}/play", handler.GetSongPlay)
	router.Head("/songs/{id}/play", handler.GetSongPlay)
	router.Get("/songs/{id}/play/v{revision}", handler.GetVersionedSongPlay)
	router.Head("/songs/{id}/play/v{revision}", handler.GetVersionedSongPlay)
	router.Get("/songs/{id}/playback-duration", handler.GetSongPlaybackDuration)

	song := &models.Song{Type: models.TypeRemote, Title: "Daily audio", URL: upstream.URL, Duration: 32, Format: "m4a"}
	id := seedSong(t, repo, song)
	playlistSongs := db.PlaylistSongRepository()
	if err := playlistSongs.AddSong(t.Context(), 1, id, 0); err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/songs/%d", id)
	request := func(method, suffix, body, byteRange string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path+suffix, strings.NewReader(body))
		r.Header.Set("Range", byteRange)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}
	complete := make(chan string, 1)
	cache.SetCacheCompleteCallback(func(_ context.Context, _ *models.Song, path string) {
		select {
		case complete <- path:
		default:
		}
	})
	if w := request(http.MethodGet, "/play", "", ""); w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), old) {
		t.Fatalf("initial playback: %d, %d bytes", w.Code, w.Body.Len())
	}
	var oldPath string
	select {
	case oldPath = <-complete:
	case <-time.After(5 * time.Second):
		t.Fatal("initial playback did not populate the default cache")
	}
	if _, err := cache.GetOrTranscode(t.Context(), oldPath, song, "mp3", 128, -1, false); err != nil {
		t.Fatal(err)
	}
	media.Store(&current)
	if w := request(http.MethodPut, "", `{"title":"Daily audio","bypass_cache":true}`, ""); w.Code != http.StatusOK ||
		!strings.Contains(w.Body.String(), "/play/v1") {
		t.Fatalf("enable bypass: %d %s", w.Code, w.Body)
	}
	if err := repo.UpdateDuration(t.Context(), id, 32); err != nil {
		t.Fatal(err)
	}
	w := request(http.MethodGet, "/play/v1", "", "")
	if w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), current) {
		t.Fatalf("expected updated source bytes, got status %d and %d bytes (old=%d, current=%d)", w.Code, w.Body.Len(), len(old), len(current))
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("cache control: %v", w.Header())
	}
	stored, err := repo.GetByID(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if data, _ := json.Marshal(stored); stored.Duration != 0 || !bytes.Contains(data, []byte(`"bypass_cache":true`)) {
		t.Fatalf("dynamic song should omit stale duration: %s", data)
	}
	members, err := playlistSongs.GetSongsPaginated(t.Context(), 1, 10, 0)
	if err != nil || len(members) != 1 || members[0].ID != id || members[0].Duration != 0 {
		t.Fatalf("playlist should use the same song ID with no stale duration: %v, %v", members, err)
	}
	if data, _ := json.Marshal(members); !bytes.Contains(data, []byte(`"bypass_cache":true`)) {
		t.Fatalf("playlist did not carry cache bypass to the player: %s", data)
	}
	w = request(http.MethodGet, "/playback-duration", "", "")
	var probe playbackDurationResponse
	if err := json.Unmarshal(w.Body.Bytes(), &probe); w.Code != http.StatusOK || err != nil || probe.Duration < 40 || probe.Duration > 42 ||
		w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("current duration probe: %d %v %s", w.Code, err, w.Body)
	}
	beforePrefetch := upstreamRequests.Load()
	if w = request(http.MethodGet, "/play?prefetch=1&format=mp3", "", ""); w.Code != http.StatusAccepted || upstreamRequests.Load() != beforePrefetch {
		t.Fatalf("prefetch: %d, upstream requests %d → %d", w.Code, beforePrefetch, upstreamRequests.Load())
	}
	w = request(http.MethodGet, "/play/v1", "", "bytes=20-39")
	if w.Code != http.StatusPartialContent || !bytes.Equal(w.Body.Bytes(), current[20:40]) ||
		w.Header().Get("Content-Range") != fmt.Sprintf("bytes 20-39/%d", len(current)) {
		t.Fatalf("updated source range: %d %v %x", w.Code, w.Header(), w.Body)
	}
	w = request(http.MethodHead, "/play/v1", "", "")
	if w.Code != http.StatusOK || w.Body.Len() != 0 || w.Header().Get("Content-Length") != fmt.Sprint(len(current)) {
		t.Fatalf("updated source HEAD: %d %v (%d bytes)", w.Code, w.Header(), w.Body.Len())
	}
	transcode := "/play/v1?format=mp3&quality=128"
	beforeTranscode := upstreamGETs.Load()
	w = request(http.MethodHead, transcode+"&play_session=check-head", "", "")
	if w.Code != http.StatusOK || w.Header().Get("Content-Length") != "" || upstreamGETs.Load() != beforeTranscode {
		t.Fatalf("transcode HEAD started downloading or advertised the source size: %d %v", w.Code, w.Header())
	}
	w = request(http.MethodGet, transcode, "", "")
	if w.Code != http.StatusTemporaryRedirect || upstreamGETs.Load() != beforeTranscode {
		t.Fatalf("legacy transcode client should be redirected to a session before downloading: %d %v", w.Code, w.Header())
	}
	session := "/play/v1" + w.Header().Get("Location")
	w = request(http.MethodGet, session, "", "")
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "audio/mpeg" ||
		w.Header().Get("Cache-Control") != "no-store" || w.Body.Len() < 640000 {
		t.Fatalf("expected fresh 41s MP3 at 128 kbps, got %d %v (%d bytes)", w.Code, w.Header(), w.Body.Len())
	}
	full := w.Body.Bytes()
	etag := w.Header().Get("ETag")
	media.Store(&old)
	w = request(http.MethodGet, session, "", "bytes=100-199")
	if w.Code != http.StatusPartialContent || !bytes.Equal(w.Body.Bytes(), full[100:200]) ||
		etag == "" || w.Header().Get("ETag") != etag || upstreamGETs.Load() != beforeTranscode+1 {
		t.Fatalf("fresh MP3 range: %d %v (%d bytes)", w.Code, w.Header(), w.Body.Len())
	}
	w = request(http.MethodHead, session, "", "")
	if w.Code != http.StatusOK || w.Header().Get("ETag") != etag ||
		w.Header().Get("Content-Length") != fmt.Sprint(len(full)) || upstreamGETs.Load() != beforeTranscode+1 {
		t.Fatalf("HEAD should describe the prepared representation: %d %v", w.Code, w.Header())
	}
	w = request(http.MethodGet, transcode+"&play_session=next-play", "", "")
	if w.Code != http.StatusOK || w.Body.Len() >= len(full) || upstreamGETs.Load() != beforeTranscode+2 {
		t.Fatalf("another playback should fetch the updated source: %d (%d bytes)", w.Code, w.Body.Len())
	}
	media.Store(&current)
	if cached, err := os.ReadFile(oldPath); err != nil || !bytes.Equal(cached, old) {
		t.Fatalf("playback overwrote the old disk cache or removed it: %v", err)
	}
	select {
	case newPath := <-complete:
		t.Fatalf("bypass wrote a cache file: %s", newPath)
	default:
	}

	w = request(http.MethodPut, "", `{"title":"Daily audio","bypass_cache":false}`, "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "/play/v2") {
		t.Fatalf("disable bypass: %d %s", w.Code, w.Body)
	}
	if updated, err := repo.UpdateCachePathForRevision(t.Context(), id, song.MediaRevision, oldPath); err != nil || updated {
		t.Fatalf("older background download updated the current cache path: %v %v", updated, err)
	}
	if w := request(http.MethodGet, "/play/v1", "", ""); w.Code != http.StatusConflict {
		t.Fatalf("previous URL should be rejected: %d %s", w.Code, w.Body)
	}
	// A delayed request may have written to disk before noticing its version
	// became stale. The current revision must ignore that file, too.
	if _, ok := cache.FindCachedFileBySong(&models.Song{ID: id, Type: models.TypeRemote, URL: upstream.URL, MediaRevision: 2}); ok {
		t.Fatal("found pre-bypass audio in the current revision")
	}
	beforeDefault := upstreamGETs.Load()
	w = request(http.MethodGet, "/play/v2", "", "")
	if w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), current) || upstreamGETs.Load() != beforeDefault+1 {
		t.Fatalf("restoring the default must refill from the source: %d (%d bytes)", w.Code, w.Body.Len())
	}
	select {
	case <-complete:
	case <-time.After(5 * time.Second):
		t.Fatal("new cache generation did not finish")
	}

	add := httptest.NewRecorder()
	router.ServeHTTP(add, httptest.NewRequest(http.MethodPost, "/songs/remote",
		strings.NewReader(fmt.Sprintf(`[{"title":"Another fixed link","url":%q,"bypass_cache":true,"duration":55}]`, upstream.URL))))
	if add.Code != http.StatusCreated || !strings.Contains(add.Body.String(), `"bypass_cache":true`) ||
		!strings.Contains(add.Body.String(), `"duration":0`) {
		t.Fatalf("create with bypass: %d %s", add.Code, add.Body)
	}
}
