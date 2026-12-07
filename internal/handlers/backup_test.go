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
	"path/filepath"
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

func TestBackupHTTPMovedLocalSongs(t *testing.T) {
	ctx := context.Background()
	source := testutil.OpenMemoryDB(t)
	target := testutil.OpenMemoryDB(t)
	sourceRoot := filepath.Join(t.TempDir(), "old-music")
	root := filepath.Join(t.TempDir(), "music")
	playlist := &models.Playlist{Name: "Moved library", Type: models.PlaylistTypeNormal}
	if err := source.PlaylistRepository().Create(ctx, playlist); err != nil {
		t.Fatal(err)
	}
	tagID, err := source.SongTagRepository().Create(ctx, "restored tag", "#ff0000")
	if err != nil {
		t.Fatal(err)
	}

	var targetIDs []int64
	for i, track := range []struct{ sourcePath, targetPath string }{
		{"Band/Album/02 Song.flac", "Band/Album/02 Song.flac"},
		{"01 Intro.flac", "01 Intro.flac"},
		{"Missing/Album/03 Finale.flac", "Album/03 Finale.flac"},
	} {
		original := models.Song{Type: models.TypeLocal, Title: "Track", FilePath: filepath.Join(sourceRoot, filepath.FromSlash(track.sourcePath)), Duration: 120.5, FileSize: 1000}
		destination := original
		destination.FilePath = filepath.Join(root, filepath.FromSlash(track.targetPath))
		destination.Duration = 120
		if err := source.SongRepository().Create(ctx, &original); err != nil {
			t.Fatal(err)
		}
		if err := target.SongRepository().Create(ctx, &destination); err != nil {
			t.Fatal(err)
		}
		if err := source.PlaylistSongRepository().AddSong(ctx, playlist.ID, original.ID, i+1); err != nil {
			t.Fatal(err)
		}
		if err := source.SongTagRepository().LinkSongTag(ctx, original.ID, tagID); err != nil {
			t.Fatal(err)
		}
		targetIDs = append(targetIDs, destination.ID)
	}

	exported := httptest.NewRecorder()
	sourceService := services.NewBackupService(source)
	sourceService.SetMusicPathProvider(func() string { return sourceRoot })
	NewBackupHandler(sourceService, 8192).ExportPlaylists(exported, httptest.NewRequest(http.MethodGet, "/playlists/export", nil))
	if exported.Code != http.StatusOK {
		t.Fatalf("export status %d: %s", exported.Code, exported.Body)
	}

	service := services.NewBackupService(target)
	service.SetMusicPathProvider(func() string { return root })
	handler := NewBackupHandler(service, 8192)
	for _, wantSkipped := range []int{1, 3} {
		imported := httptest.NewRecorder()
		handler.ImportPlaylists(imported, backupUpload(t, exported.Body.String()))
		var result models.ImportResult
		if err := json.Unmarshal(imported.Body.Bytes(), &result); err != nil || imported.Code != http.StatusOK {
			t.Fatalf("import status %d: %s, error %v", imported.Code, imported.Body, err)
		}
		if result.SongsMatched != 2 || result.SongsSkipped != wantSkipped {
			t.Errorf("import result %+v, want 2 matched and %d skipped", result, wantSkipped)
		}
	}

	restored, err := target.PlaylistRepository().FindByName(ctx, playlist.Name)
	if err != nil {
		t.Fatal(err)
	}
	songs, err := target.PlaylistSongRepository().GetSongs(ctx, restored.ID)
	if err != nil || len(songs) != 2 || songs[0].ID != targetIDs[0] || songs[1].ID != targetIDs[1] {
		t.Errorf("expected the two moved songs in export order, got %d songs, error %v", len(songs), err)
	}
	for i, id := range targetIDs {
		tags, err := target.SongTagRepository().GetBySongID(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if i < 2 && (len(tags) != 1 || tags[0].Name != "restored tag") {
			t.Errorf("moved song %d tags = %+v, want restored tag", id, tags)
		}
		if i == 2 && len(tags) != 0 {
			t.Errorf("unrelated song %d acquired tags %+v", id, tags)
		}
	}
}

func TestBackupHTTPLegacySourceMusicPath(t *testing.T) {
	db := testutil.OpenMemoryDB(t)
	root := t.TempDir()
	song := models.Song{
		Type: models.TypeLocal, FilePath: filepath.Join(root, "Album", "track.flac"),
		FileSize: 1000, Duration: 120,
	}
	if err := db.SongRepository().Create(context.Background(), &song); err != nil {
		t.Fatal(err)
	}
	service := services.NewBackupService(db)
	service.SetMusicPathProvider(func() string { return root })
	handler := NewBackupHandler(service, 8192)
	payload := `{"version":1,"playlists":[{"name":"legacy moved","type":"normal","songs":[` +
		`{"type":"local","file_path":"D:\\Music\\Album\\track.flac","file_size":1000,"duration":120}]}]}`

	for _, tc := range []struct {
		root, name, filePath         string
		wantStatus, matched, skipped int
	}{
		{name: "absent", wantStatus: http.StatusOK, skipped: 1},
		{name: "wrong root", root: `D:\Mus`, wantStatus: http.StatusOK, skipped: 1},
		{name: "invalid drive-relative root", root: "D:Music", wantStatus: http.StatusBadRequest},
		{name: "mapped", root: `D:\Music\`, wantStatus: http.StatusOK, matched: 1},
		{name: "relative library root", root: "./music", filePath: "music/Album/track.flac", wantStatus: http.StatusOK, matched: 1},
		{name: "current directory root", root: "./", filePath: "Album/track.flac", wantStatus: http.StatusOK, matched: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := strings.Replace(payload, "legacy moved", tc.name, 1)
			if tc.filePath != "" {
				fixture = strings.Replace(fixture, `D:\\Music\\Album\\track.flac`, tc.filePath, 1)
			}
			request := backupUpload(t, fixture)
			params := request.URL.Query()
			if tc.root != "" {
				params.Set("source_music_path", tc.root)
			}
			request.URL.RawQuery = params.Encode()
			imported := httptest.NewRecorder()
			handler.ImportPlaylists(imported, request)
			if imported.Code != tc.wantStatus {
				t.Fatalf("import status %d: %s", imported.Code, imported.Body)
			}
			if imported.Code == http.StatusOK {
				var result models.ImportResult
				if err := json.Unmarshal(imported.Body.Bytes(), &result); err != nil {
					t.Fatal(err)
				}
				if result.SongsMatched != tc.matched || result.SongsSkipped != tc.skipped {
					t.Errorf("import result %+v, want %d matched and %d skipped", result, tc.matched, tc.skipped)
				}
			}
		})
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
