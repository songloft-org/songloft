package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"songloft/internal/database/testutil"
	"songloft/internal/models"
	"songloft/internal/services"

	"github.com/go-chi/chi/v5"
)

func TestPublicPlaylistShareClipsFieldsAndHonorsRevocation(t *testing.T) {
	ctx := context.Background()
	db := testutil.OpenMemoryDB(t)
	playlists := services.NewPlaylistService(db.PlaylistRepository(), db.PlaylistSongRepository(), db.SongRepository(), nil)
	shareService := services.NewPlaylistShareService(db.PlaylistShareRepository(), playlists)
	h := NewPlaylistShareHandler(shareService, playlists)

	playlist := &models.Playlist{Type: models.PlaylistTypeNormal, Name: "公开歌单", Description: "描述"}
	if err := playlists.Create(ctx, playlist); err != nil {
		t.Fatalf("create playlist: %v", err)
	}
	song := &models.Song{
		Type: models.TypeLocal, Title: "歌曲", FilePath: "/secret/music.mp3",
		SourceURL: "https://secret.example/stream", Duration: 123,
	}
	if err := db.SongRepository().Create(ctx, song); err != nil {
		t.Fatalf("create song: %v", err)
	}
	if _, _, err := playlists.AddSongs(ctx, playlist.ID, []int64{song.ID}); err != nil {
		t.Fatalf("add song: %v", err)
	}
	share, token, err := shareService.Create(ctx, playlist.ID, "read_songs", nil)
	if err != nil {
		t.Fatalf("create share: %v", err)
	}

	router := chi.NewRouter()
	router.Get("/public/playlists/{token}", h.PublicPlaylist)
	router.Get("/public/playlists/{token}/songs", h.PublicSongs)

	t.Run("playlist metadata", func(t *testing.T) {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/public/playlists/"+token, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("Cache-Control = %q", got)
		}
		var body models.PublicPlaylist
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if body.ID != playlist.ID || body.Name != playlist.Name {
			t.Fatalf("body = %+v", body)
		}
	})

	t.Run("songs clipped", func(t *testing.T) {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/public/playlists/"+token+"/songs", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("Cache-Control = %q", got)
		}
		raw := rec.Body.String()
		for _, forbidden := range []string{"file_path", "source_url", "cache_path", "lyric", "fingerprint", "/secret/music.mp3"} {
			if strings.Contains(raw, forbidden) {
				t.Fatalf("response leaked %q: %s", forbidden, raw)
			}
		}
		var body models.PublicSongListResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if len(body.Songs) != 1 || body.Songs[0].ID != song.ID {
			t.Fatalf("body = %+v", body)
		}
	})

	t.Run("read scope cannot list songs", func(t *testing.T) {
		_, limitedToken, err := shareService.Create(ctx, playlist.ID, "read", nil)
		if err != nil {
			t.Fatalf("create read share: %v", err)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/public/playlists/"+limitedToken+"/songs", nil))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("revoked token returns 404", func(t *testing.T) {
		if err := shareService.Revoke(ctx, share.ID); err != nil {
			t.Fatalf("revoke: %v", err)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/public/playlists/"+token, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("Cache-Control = %q", got)
		}
	})
}
