package handlers

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"songloft/internal/models"
	"songloft/internal/services"
)

func fixtureCoverPNG(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(writeTestPNG(t, 2, 2))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestSongCoverRejectsLocalCoverTargets(t *testing.T) {
	artwork := fixtureCoverPNG(t)
	var coverCalls atomic.Int32
	// This origin returns fixture data. It never calls a Songloft handler recursively.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect.png" {
			http.Redirect(w, r, "/music/api/v1/playlists/7/cover", http.StatusFound)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/v1/jsplugin/fixture/") && r.URL.Query().Get("access_token") == "fixture" {
			w.Header().Set("Content-Type", "image/png")
			fmt.Fprint(w, artwork)
			return
		}
		coverCalls.Add(1)
		fmt.Fprint(w, "unexpected fetch")
	}))
	defer upstream.Close()
	repo := newTestSongRepo(t)
	service := services.NewSongService(repo, nil, nil, nil, nil, nil)
	h := NewSongHandler(service, nil, nil, nil, nil, nil)
	resolver := services.NewInternalURLResolver(upstream.Listener.Addr().(*net.TCPAddr).Port, "fixture", "/music")
	h.SetURLResolver(resolver)

	for _, tc := range []struct {
		name, source string
		status       int
	}{
		{"relative", "/api/v1/songs/9/cover?v=1", http.StatusNotFound},
		{"local absolute with base path", upstream.URL + "/music/api/v1/songs/9/cover?v=1", http.StatusNotFound},
		{"incoming host", upstream.URL + "/api/v1/playlists/7/cover", http.StatusNotFound},
		{"redirect", upstream.URL + "/redirect.png", http.StatusNotFound},
		{"plugin image", "/api/v1/jsplugin/fixture/image?id=9", http.StatusOK},
		{"plugin nested path", "/api/v1/jsplugin/fixture/proxy/api/v1/songs/9/cover", http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := seedSong(t, repo, &models.Song{Title: tc.name, URL: "https://example.com/audio", Type: models.TypeRadio, CoverURL: tc.source})
			requestURL := "https://songloft.test/api/v1/songs/cover"
			if tc.name == "incoming host" {
				requestURL = upstream.URL + "/api/v1/songs/cover"
				h.SetURLResolver(nil)
				t.Cleanup(func() { h.SetURLResolver(resolver) })
			}
			w := httptest.NewRecorder()
			h.GetSongCover(w, newRouteRequest(http.MethodGet, requestURL, nil, map[string]string{"id": strconv.FormatInt(id, 10)}))
			if w.Code != tc.status {
				t.Errorf("status=%d, want %d: %s", w.Code, tc.status, w.Body.String())
			}
			if tc.status == http.StatusOK && w.Body.String() != artwork {
				t.Errorf("plugin image body = %q", w.Body.String())
			}
		})
	}
	if got := coverCalls.Load(); got != 0 {
		t.Errorf("cover endpoints received %d requests, want 0", got)
	}
}

func TestRemoteCoverCachesRepeatedFailureByURL(t *testing.T) {
	artwork := fixtureCoverPNG(t)
	var requests atomic.Int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Query().Get("variant") == "good" {
			w.Header().Set("Content-Type", "image/png")
			fmt.Fprint(w, artwork)
			return
		}
		http.NotFound(w, r)
	}))
	defer origin.Close()
	coverURL := origin.URL + "/image.png?variant=missing"
	for range 2 {
		w := httptest.NewRecorder()
		proxyRemoteCover(w, httptest.NewRequest(http.MethodGet, "/", nil), nil, coverURL, false)
		if w.Code != http.StatusNotFound {
			t.Fatalf("missing status = %d", w.Code)
		}
	}
	if requests.Load() != 1 {
		t.Fatalf("upstream requests = %d, want 1", requests.Load())
	}
	w := httptest.NewRecorder()
	if proxyRemoteCover(w, httptest.NewRequest(http.MethodGet, "/", nil), nil, coverURL, true) || w.Body.Len() != 0 {
		t.Fatalf("cached failure should leave the fallback response unwritten: %s", w.Body.String())
	}
	proxyRemoteCover(w, httptest.NewRequest(http.MethodGet, "/", nil), nil, origin.URL+"/image.png?variant=good", false)
	if w.Code != http.StatusOK || w.Body.String() != artwork || requests.Load() != 2 {
		t.Fatalf("other URL variant: %d %q, requests=%d", w.Code, w.Body.String(), requests.Load())
	}
}

func TestRemoteCoverFailureCacheExpiresAndStaysBounded(t *testing.T) {
	cache := coverFailureCache{entries: make(map[[sha256.Size]byte]coverFailure)}
	start := time.Now()
	old := sha256.Sum256([]byte("0"))
	for i := range remoteCoverFailureLimit + 1 {
		cache.remember(sha256.Sum256([]byte(strconv.Itoa(i))), http.StatusNotFound, start.Add(time.Duration(i)*time.Nanosecond))
	}
	if len(cache.entries) != remoteCoverFailureLimit || cache.status(old, start) != 0 {
		t.Fatal("the oldest entry should be evicted at capacity")
	}
	key := sha256.Sum256([]byte(strconv.Itoa(remoteCoverFailureLimit)))
	if cache.status(key, start.Add(time.Second)) != http.StatusNotFound || cache.status(key, start.Add(remoteCoverFailureTTL+time.Second)) != 0 {
		t.Fatal("the saved status should disappear after its TTL")
	}
}

func TestUpdateSongRejectsLocalCoverReference(t *testing.T) {
	repo := newTestSongRepo(t)
	h := NewSongHandler(services.NewSongService(repo, nil, nil, nil, nil, nil), nil, nil, nil, nil, nil)
	const previousCover = "https://example.com/cover.jpg"
	id := seedSong(t, repo, &models.Song{Title: "radio", Type: models.TypeRadio, URL: "https://example.com/live", CoverURL: previousCover})
	body := fmt.Sprintf(`{"title":"radio","cover_url":"/api/v1/songs/%d/cover"}`, id)
	w := httptest.NewRecorder()
	h.UpdateSong(w, newRouteRequest(http.MethodPut, "/", []byte(body), map[string]string{"id": strconv.FormatInt(id, 10)}))
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "封面") {
		t.Errorf("update = %d %s", w.Code, w.Body.String())
	}
	song, err := repo.GetByID(t.Context(), id)
	if err != nil || song.CoverURL != previousCover {
		t.Fatalf("cover update must leave previous data intact: %v, %v", song, err)
	}
}

func TestPlaylistCoverSkipsLocalCoverReference(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		fmt.Fprint(w, "unexpected remote cover")
	}))
	defer upstream.Close()
	env := newPlaylistHandlerEnv(t)
	service := env.newService()
	playlist := createTestPlaylist(t, service, &models.Playlist{
		Type: models.PlaylistTypeNormal, Name: "fallback", CoverURL: "/api/v1/songs/9/cover",
	})
	coverPath := filepath.Join(t.TempDir(), "cover.png")
	if err := os.WriteFile(coverPath, []byte("local member image"), 0600); err != nil {
		t.Fatal(err)
	}
	id := seedSong(t, env.songs, &models.Song{Type: models.TypeRemote, Title: "member", URL: "https://example.com/music", CoverPath: coverPath})
	if err := env.playlistSongs.AddSong(t.Context(), playlist.ID, id, 1); err != nil {
		t.Fatal(err)
	}
	h := NewPlaylistHandler(service, nil)
	h.SetURLResolver(services.NewInternalURLResolver(upstream.Listener.Addr().(*net.TCPAddr).Port, "fixture", ""))
	w := httptest.NewRecorder()
	h.GetPlaylistCover(w, newRouteRequest(http.MethodGet, "/api/v1/playlists/cover", nil, map[string]string{"id": strconv.FormatInt(playlist.ID, 10)}))
	if w.Code != http.StatusOK || w.Body.String() != "local member image" || calls.Load() != 0 {
		t.Fatalf("fallback = %d %q, outbound requests = %d", w.Code, w.Body.String(), calls.Load())
	}
}

func TestRemoteCoverDoesNotWaitForAFreeSlot(t *testing.T) {
	for range cap(remoteCoverSlots) {
		remoteCoverSlots <- struct{}{}
	}
	t.Cleanup(func() {
		for range cap(remoteCoverSlots) {
			<-remoteCoverSlots
		}
	})
	request := httptest.NewRequest(http.MethodGet, "/api/v1/songs/1/cover", nil)
	const remote = "https://example.invalid/image.png"
	for _, allowFallback := range []bool{false, true} {
		w := httptest.NewRecorder()
		if proxyRemoteCover(w, request, nil, remote, allowFallback) {
			t.Fatal("proxy unexpectedly handled a request while busy")
		}
		if allowFallback {
			if w.Body.Len() != 0 || len(w.Header()) != 0 {
				t.Fatalf("fallback response was already written: %s", w.Body.String())
			}
		} else if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("busy status = %d", w.Code)
		}
	}
}

type fixtureCoverSearcher struct {
	onSearch func()
	url      string
	calls    int
}

func (s *fixtureCoverSearcher) SearchCover(_ context.Context, _, _, _, _, _ string) (string, error) {
	s.calls++
	if s.onSearch != nil {
		s.onSearch()
	}
	return s.url, nil
}

func TestSongCoverProviderFallback(t *testing.T) {
	artwork := fixtureCoverPNG(t)
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/image":
			w.Header().Set("Content-Type", "image/png")
			fmt.Fprint(w, artwork)
		case "/binary":
			w.Header().Set("Content-Type", "application/octet-stream")
			fmt.Fprint(w, artwork)
		case "/empty":
			w.Header().Set("Content-Type", "image/png")
			w.(http.Flusher).Flush()
		case "/wrong":
			w.Header().Set("Content-Type", "image/png")
			fmt.Fprint(w, "<html>frontend</html>")
		case "/gone":
			w.WriteHeader(http.StatusGone)
		case "/html":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, "<html>frontend</html>")
		default:
			http.NotFound(w, r)
		}
	}))
	defer origin.Close()
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	for _, tc := range []struct {
		name, stored, provider string
		manual                 bool
		status, calls          int
	}{
		{"empty", origin.URL + "/empty", "/image", false, 200, 1},
		{"wrong", origin.URL + "/wrong", "/image", false, 200, 1},
		{"gone", origin.URL + "/gone", "/image", false, 200, 1},
		{"html", origin.URL + "/html", "/image", false, 200, 1},
		{"offline", closed.URL, "/image", false, 200, 1},
		{"missing", origin.URL + "/missing", "/image", false, 200, 1},
		{"binary", origin.URL + "/binary", "/html", false, 200, 0},
		{"working", origin.URL + "/image", "/html", false, 200, 0},
		{"edited", origin.URL + "/missing-edited", "/image", false, 200, 1},
		{"changed", origin.URL + "/missing-changed", "/image", false, 200, 1},
		{"manual", origin.URL + "/missing-manual", "/image", true, 404, 0},
		{"invalid provider", origin.URL + "/missing-invalid", "/html", false, 404, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := newTestSongRepo(t)
			h := NewSongHandler(services.NewSongService(repo, nil, nil, nil, nil, nil), nil, nil, nil, nil, nil)
			search := &fixtureCoverSearcher{url: origin.URL + tc.provider}
			h.SetCoverSearcher(search)
			song := &models.Song{Type: models.TypeRemote, Title: tc.name, CoverURL: tc.stored, PluginEntryPath: "removed"}
			id := seedSong(t, repo, song)
			expected := tc.stored
			switch tc.name {
			case "edited":
				search.onSearch = func() {
					if err := repo.MarkMetadataOverrides(t.Context(), id, models.MetadataOverridePicture, 1); err != nil {
						t.Fatal(err)
					}
				}
			case "changed":
				expected = origin.URL + "/changed"
				search.onSearch = func() {
					if err := repo.UpdateCoverURL(t.Context(), id, expected); err != nil {
						t.Fatal(err)
					}
				}
			}
			if tc.manual {
				if err := repo.MarkMetadataOverrides(t.Context(), id, models.MetadataOverridePicture, 1); err != nil {
					t.Fatal(err)
				}
			}
			w := httptest.NewRecorder()
			h.GetSongCover(w, newRouteRequest(http.MethodGet, "/songs/cover", nil, map[string]string{"id": strconv.FormatInt(id, 10)}))
			if w.Code != tc.status || search.calls != tc.calls || (tc.status == 200 && (w.Body.String() != artwork || w.Header().Get("Content-Type") != "image/png")) {
				t.Fatalf("status=%d calls=%d body=%q", w.Code, search.calls, w.Body.String())
			}

			current, err := repo.GetByID(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			if tc.name == "missing" || tc.name == "gone" {
				expected = search.url
				again := httptest.NewRecorder()
				h.GetSongCover(again, newRouteRequest(http.MethodGet, "/songs/cover", nil, map[string]string{"id": strconv.FormatInt(id, 10)}))
				if again.Body.String() != artwork || search.calls != 1 {
					t.Errorf("repeat request calls=%d", search.calls)
				}
			}
			if current.CoverURL != expected {
				t.Errorf("stored=%q want=%q", current.CoverURL, expected)
			}
		})
	}
}

func TestSongCoverIncompleteProviderDoesNotReplaceURL(t *testing.T) {
	artwork := fixtureCoverPNG(t) + strings.Repeat("x", 1024)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/missing" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Content-Length", strconv.Itoa(len(artwork)+100))
		fmt.Fprint(w, artwork)
	}))
	defer up.Close()
	repo := newTestSongRepo(t)
	h := NewSongHandler(services.NewSongService(repo, nil, nil, nil, nil, nil), nil, nil, nil, nil, nil)
	h.SetCoverSearcher(&fixtureCoverSearcher{url: up.URL + "/partial"})
	original := up.URL + "/missing"
	id := seedSong(t, repo, &models.Song{Type: models.TypeRemote, Title: "partial", CoverURL: original})
	w := httptest.NewRecorder()
	h.GetSongCover(w, newRouteRequest(http.MethodGet, "/songs/cover", nil, map[string]string{"id": strconv.FormatInt(id, 10)}))
	current, err := repo.GetByID(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if w.Body.String() != artwork || current.CoverURL != original {
		t.Fatalf("body length=%d stored=%q", w.Body.Len(), current.CoverURL)
	}
}
