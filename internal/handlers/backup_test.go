package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"songloft/internal/database"
	"songloft/internal/database/testutil"
	"songloft/internal/models"
	"songloft/internal/services"
)

func backupUpload(t *testing.T, payload string) *http.Request {
	t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part, err := form.CreateFormFile("file", "backup.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write([]byte(payload)); err != nil {
		t.Fatal(err)
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/playlists/import", &body)
	request.Header.Set("Content-Type", form.FormDataContentType())
	return request
}

func TestBackupHTTPRoundTrip(t *testing.T) {
	source := testutil.OpenMemoryDB(t)
	h := NewBackupHandler(services.NewBackupService(source), 4096)
	// A v1 backup can put the version after the playlists.
	payload := `{"playlists":[{"name":"legacy","type":"normal","songs":[{"type":"remote","title":"track","url":"https://example.test/track.mp3"}]}],"version":1}`
	imported := httptest.NewRecorder()
	h.ImportPlaylists(imported, backupUpload(t, payload))
	if imported.Code != http.StatusOK {
		t.Fatalf("v1 import status %d: %s", imported.Code, imported.Body)
	}

	ctx := context.Background()
	tagID, err := source.SongTagRepository().Create(ctx, "shared", "#ff0000")
	if err != nil {
		t.Fatal(err)
	}
	playlist, err := source.PlaylistRepository().FindByName(ctx, "legacy")
	if err != nil {
		t.Fatal(err)
	}
	if err := source.SongTagRepository().SetPlaylistTags(ctx, playlist.ID, []int64{tagID}); err != nil {
		t.Fatal(err)
	}

	exported := httptest.NewRecorder()
	h.ExportPlaylists(exported, httptest.NewRequest(http.MethodGet, "/playlists/export", nil))
	var backup models.BackupData
	if err := json.Unmarshal(exported.Body.Bytes(), &backup); err != nil || exported.Code != http.StatusOK || backup.Version != 2 {
		t.Fatalf("invalid export: status %d, error %v", exported.Code, err)
	}

	target := testutil.OpenMemoryDB(t)
	h = NewBackupHandler(services.NewBackupService(target), 4096)
	if _, err := target.SongTagRepository().Create(ctx, "existing", "#000000"); err != nil {
		t.Fatal(err)
	}
	imported = httptest.NewRecorder()
	h.ImportPlaylists(imported, backupUpload(t, exported.Body.String()))
	if imported.Code != http.StatusOK {
		t.Fatalf("import status %d: %s", imported.Code, imported.Body)
	}
	restored, err := target.PlaylistRepository().FindByName(ctx, "legacy")
	if err != nil {
		t.Fatal(err)
	}
	songs, err := target.PlaylistSongRepository().GetSongs(ctx, restored.ID)
	if err != nil || len(songs) != 1 || songs[0].Title != "track" || songs[0].URL != "https://example.test/track.mp3" {
		t.Fatalf("restored songs %+v, error %v", songs, err)
	}
	tags, err := target.SongTagRepository().GetByPlaylistID(ctx, restored.ID)
	if err != nil || len(tags) != 1 || tags[0].Name != "shared" || tags[0].ID == tagID {
		t.Fatalf("restored tags %+v, error %v", tags, err)
	}
}

func TestBackupHTTPLimitsAndCleanup(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("TMP", tmp)
	t.Setenv("TEMP", tmp)
	db := testutil.OpenMemoryDB(t)
	service := services.NewBackupService(db)
	payload := `{"version":2,"playlists":[{"name":"limit test","type":"normal","songs":[]}]}`

	for _, tc := range []struct {
		name    string
		payload string
		limit   int64
		status  int
	}{
		{"over", payload, int64(len(payload) - 1), http.StatusRequestEntityTooLarge},
		{"trailing JSON", payload + "{}", 4096, http.StatusBadRequest},
		{"exact", payload, int64(len(payload)), http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := NewBackupHandler(service, tc.limit)
			response := httptest.NewRecorder()
			h.ImportPlaylists(response, backupUpload(t, tc.payload))
			if response.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", response.Code, tc.status, response.Body)
			}
			if tc.status != http.StatusOK {
				if _, err := db.PlaylistRepository().FindByName(context.Background(), "limit test"); !errors.Is(err, database.ErrNotFound) {
					t.Fatalf("unexpected playlist state after invalid import: %v", err)
				}
			}
		})
	}

	request := httptest.NewRequest(http.MethodGet, "/playlists/export", nil)
	response := httptest.NewRecorder()
	NewBackupHandler(service, 12).ExportPlaylists(response, request)
	if response.Code != http.StatusRequestEntityTooLarge || response.Header().Get("Content-Disposition") != "" {
		t.Fatalf("oversized export returned a download: %d %v", response.Code, response.Header())
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	NewBackupHandler(service, 4096).ExportPlaylists(httptest.NewRecorder(), request.WithContext(ctx))
	entries, err := os.ReadDir(tmp)
	if err != nil || len(entries) != 0 {
		t.Fatalf("temporary exports remain: %v, error %v", entries, err)
	}
}

func TestDecodeBackupKeepsSongsAndFieldOrder(t *testing.T) {
	data, err := decodePlaylistBackup(strings.NewReader(`{
		"playlists":[{"songs":[{"title":"track","tag_ids":[7]}],"name":"legacy"}],
		"tags":[{"id":7,"name":"tag"}],"version":2
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(data.Playlists) != 1 || len(data.Playlists[0].Songs) != 1 ||
		data.Playlists[0].Songs[0].Title != "track" || len(data.Tags) != 1 {
		t.Fatalf("unexpected decoded backup: %+v", data)
	}
}

type unexpectedBackupRead struct{}

func (unexpectedBackupRead) Read([]byte) (int, error) {
	return 0, errors.New("read beyond final multipart boundary")
}

func TestBackupUploadStopsAtMultipartBoundary(t *testing.T) {
	handler := NewBackupHandler(services.NewBackupService(testutil.OpenMemoryDB(t)), 4096)
	request := backupUpload(t, `{"future":{"nested":[1e1000,{"name":"extension"}]},"version":2,"playlists":[]}`)
	request.Body = io.NopCloser(io.MultiReader(request.Body, unexpectedBackupRead{}))
	request.ContentLength = -1
	response := httptest.NewRecorder()
	handler.ImportPlaylists(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status %d: %s", response.Code, response.Body)
	}
}
