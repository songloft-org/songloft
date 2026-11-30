package jsplugin

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/go-chi/chi/v5"

	"songloft/internal/mediaplayer"
)

func TestMediaPlayerProviderBridge(t *testing.T) {
	pluginsDir, dataDir, repo, _ := setupTestEnv(t)
	ctx := context.Background()
	const entry = "test-media-provider"
	manifest := testManifest(entry)
	blob := createTestPluginZip(t, manifest, `
globalThis.onInit = async () => { await songloft.mediaPlayers.registerProvider(); };
globalThis.onHTTPRequest = (req) => {
    if (req.path === "/_host/media-players/list") {
        return { statusCode: 200, body: JSON.stringify({ devices: [{
            id: "test-speaker", type: "speaker", name: "Speaker", available: true,
            playback_state: "paused", capabilities: ["play"]
        }] }) };
    }
    if (req.path === "/_host/media-players/action") {
        const input = JSON.parse(req.body);
        return { statusCode: input.id === "test-speaker" && input.action === "play" ? 204 : 409, body: "" };
    }
    return { statusCode: 404, body: "" };
};
`)
	zipName := entry + ".jsplugin.zip"
	if err := os.WriteFile(filepath.Join(pluginsDir, zipName), blob, 0o644); err != nil {
		t.Fatal(err)
	}
	plugin := &JSPlugin{
		Name: manifest.Name, Version: manifest.Version, Description: manifest.Description,
		Author: manifest.Author, EntryPath: entry, Main: manifest.Main,
		Permissions: manifest.Permissions, Status: JSPluginStatusActive, FilePath: zipName,
	}
	if err := repo.Create(ctx, plugin); err != nil {
		t.Fatal(err)
	}
	manager := NewManager(repo, pluginsDir, dataDir, "", nil, nil)
	t.Cleanup(func() { _ = manager.Close() })
	if err := manager.LoadPlugin(ctx, plugin); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(manager.MediaPlayerProviders(ctx), entry) {
		t.Fatal("provider did not register during onInit")
	}
	if err := manager.UnloadPlugin(ctx, entry); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(manager.MediaPlayerProviders(ctx), entry) {
		t.Fatal("idle eviction cleared the provider")
	}
	devices, err := manager.ListMediaPlayers(ctx, entry)
	if err != nil || len(devices) != 1 || devices[0].ID != "test-speaker" {
		t.Fatalf("provider snapshot: %+v, %v", devices, err)
	}
	if err := manager.ControlMediaPlayer(ctx, entry, devices[0].ID, mediaplayer.Action{Action: "play"}); err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	manager.RegisterAPIRoutes(router)
	for _, path := range []string{"/_host/media-players/list", "/api/_host/media-players/list"} {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest("GET", "/api/v1/jsplugin/"+entry+path, nil))
		if response.Code != 404 {
			t.Fatalf("internal route %s was exposed: %d", path, response.Code)
		}
	}
	if err := manager.DisablePlugin(ctx, plugin.ID); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(manager.MediaPlayerProviders(ctx), entry) {
		t.Fatal("disabled plugin remains registered")
	}
}
