package jsplugin

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hanxi/tag"

	"songloft/internal/database"
	"songloft/internal/database/testutil"
	"songloft/internal/models"
	"songloft/internal/services"
)

func TestPluginWriteAudioTagsAndScan(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	db := testutil.OpenMemoryDB(t)
	base := t.TempDir()
	library := filepath.Join(base, "music")
	if err := os.MkdirAll(filepath.Join(library, "fetch"), 0755); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(library, "fetch", "download.mp3")
	sample, err := os.ReadFile(filepath.Join("..", "..", "pkg", "tag", "testdata", "without_tags", "sample.mp3"))
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.Create(source)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i <= maxFSFileSize/len(sample); i++ {
		if _, err := file.Write(sample); err != nil {
			_ = file.Close()
			t.Fatal(err)
		}
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	img.Set(0, 0, color.White)
	var cover bytes.Buffer
	if err := png.Encode(&cover, img); err != nil {
		t.Fatal(err)
	}
	if err := tag.WriteTag(source, tag.WriteOptions{Title: "Before", Artist: "Original artist",
		Picture: &tag.Picture{MIMEType: "image/png", Data: cover.Bytes()}}); err != nil {
		t.Fatal(err)
	}
	payload := mp3PayloadHash(t, source)
	if err := db.ConfigRepository().Set(ctx, &models.Config{Key: "music_path", Value: library}); err != nil {
		t.Fatal(err)
	}
	scanner := services.NewScanner(&services.ScanConfig{MusicPath: library, SupportedFormats: []string{"mp3"}})
	extractor := services.NewMetadataExtractor(&services.MetadataConfig{CoverStoragePath: filepath.Join(base, "covers")})
	songs := services.NewSongService(db.SongRepository(), db, extractor, scanner, nil, nil)

	manifest := testManifest("audio-tags")
	manifest.Permissions = []string{PermFSMusic}
	zipName := manifest.EntryPath + ".jsplugin.zip"
	const code = `
globalThis.onHTTPRequest = async function () {
    if (typeof songloft.fs.writeAudioTags !== "function") {
        return { statusCode: 500, headers: {}, body: "fs.writeAudioTags is unavailable" };
    }
    var source = "music://fetch/download.mp3";
    try {
        await songloft.fs.readFile(source, { encoding: "base64" });
        throw new Error("expected the whole-file read to reject");
    } catch (err) {
        if (err.message !== "fs.readFile: file exceeds 10MB limit") throw err;
    }
    var result = await songloft.fs.writeAudioTags(
        source, { title: "新标题", album: "唱片集", publisher: "发行商" },
        { targetPath: "music://tagged.mp3" }
    );
    return { statusCode: 200, headers: {}, body: JSON.stringify(result) };
};
`
	if err := os.WriteFile(filepath.Join(base, zipName), createTestPluginZip(t, manifest, code), 0644); err != nil {
		t.Fatal(err)
	}
	repo := db.JSPluginRepository()
	plugin := &JSPlugin{Name: manifest.Name, Version: manifest.Version, EntryPath: manifest.EntryPath,
		Main: manifest.Main, Permissions: manifest.Permissions, Status: JSPluginStatusActive, FilePath: zipName}
	if err := repo.Create(ctx, plugin); err != nil {
		t.Fatal(err)
	}
	manager := NewManager(repo, base, filepath.Join(base, "data"), "", nil, db)
	t.Cleanup(func() { _ = manager.Close() })
	manager.SetServices(songs, nil, nil)
	if err := manager.LoadPlugin(ctx, plugin); err != nil {
		t.Fatal(err)
	}
	status, _, body, err := manager.InvokeHTTP(ctx, plugin.EntryPath, http.MethodPost, "/write", nil, nil)
	if err != nil || status != http.StatusOK {
		t.Fatalf("plugin returned %d, %q, %v", status, body, err)
	}
	var result services.LocalAudioMoveResult
	if err := json.Unmarshal(body, &result); err != nil || result.State != "moved" ||
		result.Path != "music://tagged.mp3" || result.ScanReadyAt == nil {
		t.Fatalf("unexpected result: %s, %v", body, err)
	}
	if _, err := os.Stat(source); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("source still present: %v", err)
	}
	target := filepath.Join(library, "tagged.mp3")
	if mp3PayloadHash(t, target) != payload {
		t.Fatal("the MPEG audio payload changed")
	}
	file, err = os.Open(target)
	if err != nil {
		t.Fatal(err)
	}
	metadata, err := tag.ReadFrom(file)
	_ = file.Close()
	if err != nil || metadata.Artist() != "Original artist" || metadata.Raw()["TPUB"] != "发行商" ||
		metadata.Picture() == nil || !bytes.Equal(metadata.Picture().Data, cover.Bytes()) {
		t.Fatalf("publisher, artist or cover mismatch: %v", err)
	}
	if rows, err := db.SongRepository().List(ctx, &database.SongFilter{Type: models.TypeLocal}); err != nil || len(rows) != 0 {
		t.Fatalf("rows before scan: %v, %v", rows, err)
	}
	timer := time.NewTimer(time.Until(*result.ScanReadyAt))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case <-timer.C:
	}
	if err := songs.ScanAndImportAsync(false, nil); err != nil {
		t.Fatal(err)
	}
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		progress := songs.GetScanProgress()
		if progress.Status == services.ScanStatusCompleted {
			break
		}
		if progress.Status == services.ScanStatusFailed {
			t.Fatalf("scan failed: %+v", progress)
		}
		select {
		case <-ctx.Done():
			t.Fatalf("scan timed out: %+v", progress)
		case <-ticker.C:
		}
	}
	rows, err := db.SongRepository().List(ctx, &database.SongFilter{Type: models.TypeLocal})
	if err != nil || len(rows) != 1 || rows[0].FilePath != target || rows[0].Title != "新标题" || rows[0].Album != "唱片集" {
		t.Fatalf("rows after one scan: %+v, %v", rows, err)
	}
}

func TestWriteAudioTagsBridgeRequiresMusicPermission(t *testing.T) {
	h := newTestBridgeHandler(t, []string{PermFS, PermFSExternal}, "audio-tags")
	_, err := h.HandleBridgeCall("fs.writeAudioTags", `{"path":"music://fetch/song.mp3","targetPath":"music://song.mp3","tags":{"publisher":"Publisher"}}`)
	if err == nil || !strings.Contains(err.Error(), "requires fs:music") {
		t.Fatalf("expected fs:music permission check, got %v", err)
	}
}

func mp3PayloadHash(t *testing.T, path string) [32]byte {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var header [10]byte
	if _, err := io.ReadFull(file, header[:]); err != nil || string(header[:3]) != "ID3" {
		t.Fatalf("expected an ID3 header: %q, %v", header, err)
	}
	var offset int64
	for _, b := range header[6:] {
		offset = offset<<7 | int64(b)
	}
	if _, err := file.Seek(offset, io.SeekCurrent); err != nil {
		t.Fatal(err)
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		t.Fatal(err)
	}
	return [32]byte(hash.Sum(nil))
}
