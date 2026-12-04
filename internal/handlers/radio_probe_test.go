package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"songloft/internal/database"
	"songloft/internal/database/testutil"
	"songloft/internal/models"
	"songloft/internal/services"
)

func TestAutoRadioModeUsesProbedContainer(t *testing.T) {
	var hits atomic.Int32
	var failFLV atomic.Bool
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch r.URL.Path {
		case "/station.php":
			http.Redirect(w, r, "/playlist", http.StatusFound)
		case "/playlist":
			w.Header().Set("Content-Type", "application/octet-stream")
			io.WriteString(w, "#EXTM3U\n#EXT-X-VERSION:3\n")
		case "/stream":
			if failFLV.Load() {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			io.WriteString(w, "FLV\x01"+strings.Repeat("x", 128))
		default:
			http.NotFound(w, r)
		}
	}))
	defer origin.Close()
	db := testutil.OpenMemoryDB(t)
	repo := db.SongRepository()
	service := services.NewSongService(repo, db, nil, nil, nil, nil)
	service.SetRadioSourceProbe(services.NewRadioSourceProbe(func() []string { return []string{"127.0.0.1"} }))
	h := NewSongHandler(service, nil, nil, nil, nil, nil)
	router := chi.NewRouter()
	router.Post("/api/v1/songs/radio", h.AddRadios)
	router.Put("/api/v1/songs/{id}", h.UpdateSong)
	router.Post("/api/v1/songs/batch-radio-mode", h.BatchUpdateRadioMode)
	router.Get("/api/v1/songs/{id}/play.m3u8", h.GetSongPlay)
	router.Get("/api/v1/songs/{id}/play.flv", h.GetSongPlay)
	request := func(method, path, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		if w.Code != status {
			t.Fatalf("%s %s = %d, want %d: %s", method, path, w.Code, status, w.Body.String())
		}
		return w
	}
	added := request(http.MethodPost, "/api/v1/songs/radio", fmt.Sprintf(`[{"url":%q,"title":"HLS"},{"url":%q,"title":"FLV"}]`, origin.URL+"/station.php", origin.URL+"/stream"), http.StatusCreated)
	var result struct{ Songs []models.Song }
	if err := json.Unmarshal(added.Body.Bytes(), &result); err != nil || len(result.Songs) != 2 {
		t.Fatalf("add result: %s, %v", added.Body.String(), err)
	}
	for i, suffix := range []string{".m3u8", ".flv"} {
		song := result.Songs[i]
		if !strings.HasSuffix(song.URL, suffix) || song.RadioMode != models.RadioModeAuto {
			t.Fatalf("automatic song %d: %+v", i, song)
		}
	}
	before := hits.Load()
	hls := result.Songs[0]
	flv := result.Songs[1]
	listed, err := repo.ListByIDs(t.Context(), []int64{hls.ID, flv.ID})
	if err != nil || len(listed) != 2 || !listed[0].IsHLSStream() || !listed[1].IsFLVStream() || hits.Load() != before {
		t.Fatalf("list should use persisted detections: %v, %v", listed, err)
	}
	playlist := db.PlaylistSongRepository()
	if err := playlist.AddSong(t.Context(), 2, hls.ID, 1); err != nil {
		t.Fatal(err)
	}
	members, err := playlist.GetSongsFiltered(t.Context(), 2, database.PlaylistSongFilter{Limit: 10})
	if err != nil || len(members) != 1 || !members[0].IsHLSStream() || hits.Load() != before {
		t.Fatalf("playlist should use the persisted detection: %v, %v", members, err)
	}
	if got := request(http.MethodGet, hls.URL, "", http.StatusFound).Header().Get("Location"); got != origin.URL+"/station.php" {
		t.Errorf("HLS redirect location = %q", got)
	}
	if got := request(http.MethodGet, flv.URL, "", http.StatusOK).Header().Get("Content-Type"); got != "video/x-flv" {
		t.Errorf("FLV content type = %q", got)
	}
	songPath := fmt.Sprintf("/api/v1/songs/%d", hls.ID)
	before = hits.Load()
	request(http.MethodPut, songPath, `{"title":"Explicit","radio_mode":"flv"}`, http.StatusOK)
	if hits.Load() != before {
		t.Fatal("manual mode should skip the probe")
	}
	request(http.MethodPost, "/api/v1/songs/batch-radio-mode", fmt.Sprintf(`{"ids":[%d],"radio_mode":""}`, hls.ID), http.StatusOK)
	updated, err := repo.GetByID(t.Context(), hls.ID)
	if err != nil || !updated.IsHLSStream() || updated.RadioMode != models.RadioModeAuto {
		t.Fatalf("reset to automatic: %v, %v", updated, err)
	}
	req := request(http.MethodPut, songPath, fmt.Sprintf(`{"title":"Changed","url":%q}`, origin.URL+"/stream"), http.StatusOK)
	if !strings.Contains(req.Body.String(), `/play.flv"`) {
		t.Fatalf("source change response: %s", req.Body.String())
	}
	if saved, err := repo.UpdateRadioDetectedMode(t.Context(), hls.ID, origin.URL+"/station.php", models.RadioModeHLS); err != nil || saved {
		t.Fatalf("accepted stale detection for old source: %t, %v", saved, err)
	}
	// A transient error on the unchanged source must not erase its last result.
	failFLV.Store(true)
	request(http.MethodPut, songPath, `{"title":"Explicit","radio_mode":"hls"}`, http.StatusOK)
	req = request(http.MethodPut, songPath, `{"title":"Automatic again","radio_mode":""}`, http.StatusOK)
	if !strings.Contains(req.Body.String(), `/play.flv"`) {
		t.Fatalf("lost the last detected container: %s", req.Body.String())
	}
}

func TestAutoRadioClearsDetectionWhenSourceSwitchesToDirectAudio(t *testing.T) {
	const (
		flvStream = iota
		truncatedStream
		mp3Stream
	)
	var stream atomic.Int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch stream.Load() {
		case mp3Stream:
			w.Header().Set("Content-Type", "audio/mpeg")
			io.WriteString(w, "ID3"+strings.Repeat("\x00", 64))
		case truncatedStream:
			w.Header().Set("Content-Type", "audio/mpeg")
			w.Header().Set("Content-Length", "128")
			io.WriteString(w, "\x00\x01\x02\x03")
		case flvStream:
			w.Header().Set("Content-Type", "video/x-flv")
			io.WriteString(w, "FLV\x01"+strings.Repeat("\x00", 64))
		}
	}))
	defer origin.Close()

	db := testutil.OpenMemoryDB(t)
	repo := db.SongRepository()
	service := services.NewSongService(repo, db, nil, nil, nil, nil)
	service.SetRadioSourceProbe(services.NewRadioSourceProbe(func() []string { return []string{"127.0.0.1"} }))
	handler := NewSongHandler(service, nil, nil, nil, nil, nil)
	router := chi.NewRouter()
	router.Post("/songs/radio", handler.AddRadios)
	router.Post("/songs/batch-radio-mode", handler.BatchUpdateRadioMode)
	router.Get("/songs/{id}/play", handler.GetSongPlay)
	send := func(method, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		res := httptest.NewRecorder()
		router.ServeHTTP(res, httptest.NewRequest(method, path, strings.NewReader(body)))
		if res.Code != want {
			t.Fatalf("%s %s = %d, want %d: %s", method, path, res.Code, want, res.Body)
		}
		return res
	}

	added := send("POST", "/songs/radio", fmt.Sprintf(`[{"url":%q,"title":"Switching formats"}]`, origin.URL+"/stream"), http.StatusCreated)
	var result struct{ Songs []models.Song }
	if err := json.Unmarshal(added.Body.Bytes(), &result); err != nil || len(result.Songs) != 1 {
		t.Fatalf("add result: %s, %v", added.Body, err)
	}
	station := result.Songs[0]
	if !strings.HasSuffix(station.URL, "/play.flv") {
		t.Fatalf("initial URL = %q", station.URL)
	}
	send("POST", "/songs/batch-radio-mode", fmt.Sprintf(`{"ids":[%d],"radio_mode":"audio_only"}`, station.ID), http.StatusOK)
	stream.Store(truncatedStream)
	send("POST", "/songs/batch-radio-mode", fmt.Sprintf(`{"ids":[%d],"radio_mode":""}`, station.ID), http.StatusOK)
	retained, err := repo.GetByID(t.Context(), station.ID)
	if err != nil || retained.RadioDetectedMode != models.RadioModeFLV {
		t.Fatalf("incomplete response should preserve FLV detection: %+v, %v", retained, err)
	}
	stream.Store(mp3Stream)
	send("POST", "/songs/batch-radio-mode", fmt.Sprintf(`{"ids":[%d],"radio_mode":""}`, station.ID), http.StatusOK)
	saved, err := repo.GetByID(t.Context(), station.ID)
	if err != nil || saved.RadioMode != models.RadioModeAuto || saved.RadioDetectedMode != models.RadioModeAuto {
		t.Fatalf("expected direct audio, got %+v, %v", saved, err)
	}
	played := send("GET", fmt.Sprintf("/songs/%d/play", station.ID), "", http.StatusOK)
	if played.Header().Get("Content-Type") != "audio/mpeg" || !strings.HasPrefix(played.Body.String(), "ID3") {
		t.Fatalf("wrong direct stream: %v", played.Header())
	}
}

func TestBatchAutoRadioProbesEachStation(t *testing.T) {
	const stationCount = 10
	var active atomic.Int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		current := active.Add(1)
		defer active.Add(-1)
		if current > 4 {
			t.Errorf("concurrent probes = %d, want at most 4", current)
		}
		select {
		case <-r.Context().Done():
		case <-time.After(1650 * time.Millisecond):
			io.WriteString(w, "FLV fixture")
		}
	}))
	defer origin.Close()
	db := testutil.OpenMemoryDB(t)
	repo := db.SongRepository()
	service := services.NewSongService(repo, db, nil, nil, nil, nil)
	service.SetRadioSourceProbe(services.NewRadioSourceProbe(func() []string { return []string{"127.0.0.1"} }))
	ids := make([]int64, 0, stationCount)
	for i := range stationCount {
		song := &models.Song{Title: fmt.Sprintf("station %d", i), Type: models.TypeRadio,
			URL: fmt.Sprintf("%s/station/%d", origin.URL, i), RadioMode: models.RadioModeFLV}
		seedSong(t, repo, song)
		ids = append(ids, song.ID)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	if updated, err := service.UpdateRadioModeBatch(ctx, ids, models.RadioModeAuto, nil); err != nil || updated != stationCount {
		t.Fatalf("batch update count = %d, error = %v", updated, err)
	}
	songs, err := repo.ListByIDs(ctx, ids)
	if err != nil || len(songs) != stationCount {
		t.Fatalf("get batch: %d stations, error = %v", len(songs), err)
	}
	for _, song := range songs {
		if song.RadioMode != models.RadioModeAuto || song.RadioDetectedMode != models.RadioModeFLV {
			t.Errorf("station %d mode = %q, detected = %q", song.ID, song.RadioMode, song.RadioDetectedMode)
		}
	}
}

func TestBatchAutoRadioRejectsOverlapAndDiscardsCanceledBatch(t *testing.T) {
	started := make(chan struct{}, 1)
	finish := make(chan struct{})
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case started <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
		case <-finish:
			io.WriteString(w, "FLV fixture")
		}
	}))
	defer origin.Close()
	db := testutil.OpenMemoryDB(t)
	repo := db.SongRepository()
	service := services.NewSongService(repo, db, nil, nil, nil, nil)
	service.SetRadioSourceProbe(services.NewRadioSourceProbe(func() []string { return []string{"127.0.0.1"} }))
	h := NewSongHandler(service, nil, nil, nil, nil, nil)
	first := seedSong(t, repo, &models.Song{Title: "one", Type: models.TypeRadio, URL: origin.URL + "/one", RadioMode: models.RadioModeFLV, IsVideo: true})
	second := seedSong(t, repo, &models.Song{Title: "two", Type: models.TypeRadio, URL: origin.URL + "/two", RadioMode: models.RadioModeFLV, IsVideo: true})
	request := func(ctx context.Context, id int64) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.BatchUpdateRadioMode(w, httptest.NewRequestWithContext(ctx, http.MethodPost, "/songs/batch-radio-mode",
			strings.NewReader(fmt.Sprintf(`{"ids":[%d],"radio_mode":"","is_video":false}`, id))))
		return w
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- request(ctx, first) }()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("first probe did not reach source")
	}
	overlap, cancelOverlap := context.WithTimeout(t.Context(), time.Second)
	defer cancelOverlap()
	if w := request(overlap, second); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("overlapping request status = %d, body = %s", w.Code, w.Body)
	}
	cancel()
	select {
	case w := <-done:
		if w.Code == http.StatusOK {
			t.Fatalf("canceled request succeeded: %s", w.Body)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("canceled batch did not return")
	}
	for _, id := range []int64{first, second} {
		song, err := repo.GetByID(t.Context(), id)
		if err != nil || song.RadioMode != models.RadioModeFLV || !song.IsVideo || song.RadioDetectedMode != models.RadioModeAuto {
			t.Fatalf("unfinished batch mutated station %d: %+v, %v", id, song, err)
		}
	}
	editCtx, cancelEdit := context.WithCancel(t.Context())
	defer cancelEdit()
	go func() { done <- request(editCtx, first) }()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("retry probe did not reach source")
	}
	if _, err := repo.UpdateRadioModeBatch(t.Context(), []int64{first}, models.RadioModeHLS, nil); err != nil {
		t.Fatal(err)
	}
	close(finish)
	select {
	case w := <-done:
		if w.Code != http.StatusConflict {
			t.Fatalf("batch raced with an edit: status = %d, body = %s", w.Code, w.Body)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("conflicting batch did not return")
	}
	firstSong, err := repo.GetByID(t.Context(), first)
	if err != nil || firstSong.RadioMode != models.RadioModeHLS || !firstSong.IsVideo || firstSong.RadioDetectedMode != models.RadioModeAuto {
		t.Fatalf("batch overwrote manual edit: %+v, %v", firstSong, err)
	}
	if w := request(t.Context(), second); w.Code != http.StatusOK {
		t.Fatalf("retry status = %d, body = %s", w.Code, w.Body)
	}
	song, err := repo.GetByID(t.Context(), second)
	if err != nil || song.RadioMode != models.RadioModeAuto || song.IsVideo || song.RadioDetectedMode != models.RadioModeFLV {
		t.Fatalf("retry did not save mode and detection: %+v, %v", song, err)
	}
}

func TestAutoRadioProbeDeadline(t *testing.T) {
	started := make(chan struct{})
	stopped := make(chan struct{})
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		close(stopped)
	}))
	defer origin.Close()
	repo := newTestSongRepo(t)
	service := services.NewSongService(repo, nil, nil, nil, nil, nil)
	service.SetRadioSourceProbe(services.NewRadioSourceProbe(func() []string { return []string{"127.0.0.1"} }))
	song := &models.Song{Title: "timeout", Type: models.TypeRadio, URL: origin.URL}
	seedSong(t, repo, song)
	ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
	defer cancel()
	service.RefreshRadioModes(ctx, []*models.Song{song})
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("radio probe did not reach upstream")
	}
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("radio probe did not cancel upstream")
	}
	if song.RadioDetectedMode != models.RadioModeAuto {
		t.Fatalf("incomplete response detected as %q", song.RadioDetectedMode)
	}
}

func TestAutoRadioProbeRevalidatesRedirect(t *testing.T) {
	var blocked atomic.Int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/blocked" {
			blocked.Add(1)
			io.WriteString(w, "FLV fixture")
			return
		}
		_, port, _ := net.SplitHostPort(r.Host)
		http.Redirect(w, r, "http://localhost:"+port+"/blocked", http.StatusFound)
	}))
	defer origin.Close()
	repo := newTestSongRepo(t)
	service := services.NewSongService(repo, nil, nil, nil, nil, nil)
	service.SetRadioSourceProbe(services.NewRadioSourceProbe(func() []string { return []string{"127.0.0.1"} }))
	song := &models.Song{Title: "redirected", Type: models.TypeRadio, URL: origin.URL}
	seedSong(t, repo, song)
	service.RefreshRadioModes(t.Context(), []*models.Song{song})
	if blocked.Load() != 0 || song.RadioDetectedMode != models.RadioModeAuto {
		t.Fatalf("blocked redirect was contacted or detected: requests=%d, mode=%s", blocked.Load(), song.RadioDetectedMode)
	}
}
