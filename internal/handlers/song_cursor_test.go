package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"

	"songloft/internal/database/testutil"
	"songloft/internal/models"
	"songloft/internal/services"
)

func TestListSongsCursor(t *testing.T) {
	ctx := context.Background()
	db := testutil.OpenMemoryDB(t)
	repo := db.SongRepository()
	handler := NewSongHandler(services.NewSongService(repo, nil, nil, nil, nil, nil), nil, nil, nil, nil, nil)

	seed := func(title, songType, timestamp string) int64 {
		t.Helper()
		id := seedSong(t, repo, &models.Song{Type: songType, Title: title, Album: "Album"})
		if _, err := db.DB().ExecContext(ctx, "UPDATE songs SET added_at = ? WHERE id = ?", timestamp, id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	const recent = "2026-12-13 10:11:12"
	oldest := seed("Track old", models.TypeLocal, "2026-12-12 12:00:00")
	first := seed("Track one", models.TypeLocal, recent)
	second := seed("Track two", models.TypeRemote, recent)
	hidden := seed("Track hidden", models.TypeLocal, recent)
	third := seed("Track three", models.TypeLocal, recent)
	newest := seed("Track new", models.TypeLocal, "2026-12-13 10:11:12.123456")
	seed("Other", models.TypeLocal, recent)
	seed("Track radio", models.TypeRadio, recent)

	playlist := &models.Playlist{Type: models.PlaylistTypeNormal, Name: "Hidden", Labels: []string{models.PlaylistLabelHidden}}
	if err := db.PlaylistRepository().Create(ctx, playlist); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.PlaylistSongRepository().AddSongsBatch(ctx, playlist.ID, 0, []int64{hidden}); err != nil {
		t.Fatal(err)
	}

	type page struct {
		Songs      []models.Song `json:"songs"`
		Total      *int64        `json:"total"`
		HasMore    *bool         `json:"has_more"`
		NextCursor string        `json:"next_cursor"`
		Limit      int           `json:"limit"`
		Offset     *int          `json:"offset"`
	}
	const base = "/api/v1/songs?type=local,remote&keyword=Track&album=Album"
	readPage := func(query string, wantIDs []int64, wantMore bool, wantTotal *int64) page {
		t.Helper()
		rr := httptest.NewRecorder()
		handler.ListSongs(rr, httptest.NewRequest(http.MethodGet, base+query, nil))
		if rr.Code != http.StatusOK {
			t.Fatalf("status %d: %s", rr.Code, rr.Body.String())
		}
		var got page
		if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		var ids []int64
		for _, song := range got.Songs {
			ids = append(ids, song.ID)
		}
		if got.Songs == nil || !slices.Equal(ids, wantIDs) || got.Offset != nil ||
			got.HasMore == nil || *got.HasMore != wantMore || (got.NextCursor != "") != wantMore ||
			(wantTotal == nil) != (got.Total == nil) || (wantTotal != nil && *got.Total != *wantTotal) {
			t.Fatalf("expected ids=%v, has_more=%t and total=%v: %s", wantIDs, wantMore, wantTotal, rr.Body.String())
		}
		return got
	}

	t.Run("descending across equal timestamps", func(t *testing.T) {
		p := readPage("&limit=2&after=", []int64{newest, first}, true, nil)
		if p.Limit != 2 {
			t.Fatalf("limit = %d, want 2", p.Limit)
		}
		p = readPage("&limit=2&after="+url.QueryEscape(p.NextCursor), []int64{second, third}, true, nil)
		total := int64(5)
		readPage("&limit=1&include_total=true&after="+url.QueryEscape(p.NextCursor), []int64{oldest}, false, &total)
	})
	t.Run("ascending and fractional timestamp", func(t *testing.T) {
		p := readPage("&limit=4&order=asc&after=", []int64{oldest, third, second, first}, true, nil)
		readPage("&limit=2&order=asc&after="+url.QueryEscape(p.NextCursor), []int64{newest}, false, nil)
		p = readPage("&limit=1&after=", []int64{newest}, true, nil)
		readPage("&limit=1&after="+url.QueryEscape(p.NextCursor), []int64{first}, true, nil)
	})
	t.Run("insertion and deleted boundary", func(t *testing.T) {
		p := readPage("&limit=2&after=", []int64{newest, first}, true, nil)
		seed("Track newer", models.TypeLocal, "2026-12-14 00:00:00")
		if err := repo.Delete(ctx, first); err != nil {
			t.Fatal(err)
		}
		readPage("&limit=3&after="+url.QueryEscape(p.NextCursor), []int64{second, third, oldest}, false, nil)
	})
	t.Run("past end", func(t *testing.T) {
		readPage("&after=2026-12-11T12:00:00Z,1", nil, false, nil)
	})
	t.Run("invalid parameters", func(t *testing.T) {
		for _, query := range []string{
			"&after=invalid",
			"&after=2026-12-13T10:11:12Z,0",
			"&after=not-a-time,1",
			"&after=2026-12-13T10:11:12Z,9223372036854775808",
			"&after=&after=",
			"&after=&offset=0",
			"&after=&sort=track",
			"&after=&order=unknown",
		} {
			rr := httptest.NewRecorder()
			handler.ListSongs(rr, httptest.NewRequest(http.MethodGet, base+query, nil))
			if rr.Code != http.StatusBadRequest {
				t.Errorf("%s returned %d, want 400", query, rr.Code)
			}
		}
	})
}
