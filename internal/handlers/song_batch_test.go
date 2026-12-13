package handlers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"songloft/internal/models"
	"songloft/internal/services"
)

func TestGetSongsBatch(t *testing.T) {
	repo := newTestSongRepo(t)
	handler := NewSongHandler(services.NewSongService(repo, nil, nil, nil, nil, nil), nil, nil, nil, nil, nil)
	local := seedSong(t, repo, &models.Song{
		Type: models.TypeLocal, Title: "Track", Artist: "Artist", Album: "Album", Duration: 120,
		FilePath: "/music/track.mp3", Format: "mp3", CoverPath: "/music/folder.jpg", Lyric: `{"lrc":"lyrics"}`,
	})
	plugin := seedSong(t, repo, &models.Song{
		Type: models.TypeRemote, Title: "Plugin track", PluginEntryPath: "test-plugin",
		URL: "https://example.com/fallback.m4a", SourceData: `{"payload":"` + strings.Repeat("a", 4096) + `"}`,
	})
	direct := seedSong(t, repo, &models.Song{
		Type: models.TypeRemote, Title: "Direct track", URL: "https://example.com/track.m4a",
		CoverURL: "https://example.com/cover.jpg",
	})
	bypassed := seedSong(t, repo, &models.Song{
		Type: models.TypeRemote, Title: "Bypassed track", URL: "https://example.com/live.m4a",
	})
	bypassedSong, err := repo.GetByID(t.Context(), bypassed)
	if err != nil {
		t.Fatal(err)
	}
	bypassedSong.BypassCache = true
	if err := repo.Update(t.Context(), bypassedSong); err != nil {
		t.Fatal(err)
	}
	radio := seedSong(t, repo, &models.Song{
		Type: models.TypeRadio, Title: "Radio", URL: "https://example.com/live", IsLive: true, IsVideo: true,
		RadioDetectedMode: models.RadioModeHLS,
	})
	const missing = 999999
	batch := fmt.Sprintf(`{"ids":[%d,%d,%d,%d,%d,%d,%d]`, radio, local, missing, plugin, direct, bypassed, radio)

	request := func(body string) map[int64]map[string]json.RawMessage {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/songs/batch", strings.NewReader(body))
		rec := httptest.NewRecorder()
		handler.GetSongsBatch(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", rec.Code, rec.Body)
		}
		var got struct {
			Songs map[int64]map[string]json.RawMessage `json:"songs"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		return got.Songs
	}
	full := request(batch + `,"view":"full"}`)
	playback := request(batch + `}`)
	if len(full) != 5 || len(playback) != 5 {
		t.Fatalf("song counts = %d (full), %d (playback), want 5 each", len(full), len(playback))
	}
	for _, id := range []int64{local, plugin, direct, bypassed, radio} {
		song, err := repo.GetByID(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		encoded, err := json.Marshal(song)
		if err != nil {
			t.Fatal(err)
		}
		var want map[string]json.RawMessage
		if err := json.Unmarshal(encoded, &want); err != nil {
			t.Fatal(err)
		}
		if got := full[id]; len(got) != len(want) {
			t.Fatalf("song %d got %d fields, want %d", id, len(got), len(want))
		}
		for field, value := range want {
			if string(full[id][field]) != string(value) {
				t.Errorf("song %d full field %s differs from single detail", id, field)
			}
		}
		for _, field := range []string{
			"id", "type", "title", "artist", "album", "duration", "url", "cover_url", "lyric_url", "format",
			"is_live", "is_video", "radio_mode", "bypass_cache", "media_revision", "updated_at",
		} {
			if string(playback[id][field]) != string(want[field]) {
				t.Errorf("song %d playback field %s = %s, want %s", id, field, playback[id][field], want[field])
			}
		}
		for _, field := range []string{"source_data", "source_url", "source_cover_url", "file_path", "lyric_remote_url"} {
			if _, exists := playback[id][field]; exists {
				t.Errorf("song %d playback unexpectedly includes %s", id, field)
			}
		}
	}
	for _, view := range []string{"full", "playback"} {
		got := request(fmt.Sprintf(`{"ids":[%d],"view":%q}`, missing, view))
		if got == nil || len(got) != 0 {
			t.Errorf("all missing in %s mode gave %v, want an empty object", view, got)
		}
	}
	ids := strings.Repeat(strconv.FormatInt(local, 10)+",", maxSongBatchIDs-1) + strconv.FormatInt(local, 10)
	if got := request(`{"ids":[` + ids + `]}`); len(got) != 1 {
		t.Errorf("batch at the limit gave %d songs, want 1", len(got))
	}
}

func TestGetSongsBatchRejectsInvalidRequests(t *testing.T) {
	handler := &SongHandler{}
	for _, test := range []struct{ name, body string }{
		{"missing IDs", `{}`},
		{"empty IDs", `{"ids":[]}`},
		{"nonpositive ID", `{"ids":[1,0]}`},
		{"null ID", `{"ids":[null]}`},
		{"fractional ID", `{"ids":[1.5]}`},
		{"out of range ID", `{"ids":[9223372036854775808]}`},
		{"too many IDs", `{"ids":[` + strings.Repeat("1,", maxSongBatchIDs) + `1]}`},
		{"invalid view", `{"ids":[1],"view":"invalid"}`},
		{"trailing JSON", `{"ids":[1]}{}`},
		{"oversized body", `{"ids":[1]}` + strings.Repeat(" ", 16<<10)},
	} {
		t.Run(test.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/songs/batch", strings.NewReader(test.body))
			rec := httptest.NewRecorder()
			handler.GetSongsBatch(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Errorf("status = %d, body = %s", rec.Code, rec.Body)
			}
		})
	}
}
