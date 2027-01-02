package jsplugin

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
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
	if _, err := manager.PlayMedia(ctx, entry, "test-speaker", mediaplayer.PlayRequest{}); err != mediaplayer.ErrConflict {
		t.Fatalf("v1 provider accepted play: %v", err)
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
	for _, path := range []string{"/_host/media-players/list", "/api/_host/media-players/list", "/_host/media-players/queue", "/api/_host/media-players/play"} {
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

func TestMediaPlayerV2Bridge(t *testing.T) {
	pluginsDir, dataDir, repo, _ := setupTestEnv(t)
	ctx := context.Background()
	const entry = "media-v2"
	manifest := testManifest(entry)
	blob := createTestPluginZip(t, manifest, `
globalThis.onInit = async () => songloft.mediaPlayers.registerProvider({protocol_version:2});
globalThis.onHTTPRequest = async req => {
    const input=JSON.parse(req.body);
    if (input.id !== "room") return {statusCode:404,body:""};
    if (req.path==="/_host/media-players/play" && input.source.song_ids[1]===7 && input.source.start_index===0) {
        await songloft.mediaPlayers.notifyChanged(input.id);
        return {statusCode:200,body:JSON.stringify({session_id:"abc",playback_state:"playing"})};
    }
    if (req.path==="/_host/media-players/queue" && input.session_id==="abc" && input.offset===0) {
        return {statusCode:200,body:JSON.stringify({session_id:"abc",revision:3,total:1,current_index:0,items:[{index:0,song_id:7}]})};
    }
    return {statusCode:409,body:""};
};`)
	name := entry + ".jsplugin.zip"
	if err := os.WriteFile(filepath.Join(pluginsDir, name), blob, 0o644); err != nil {
		t.Fatal(err)
	}
	plugin := &JSPlugin{Name: manifest.Name, Version: manifest.Version, Author: manifest.Author, EntryPath: entry, Main: manifest.Main, Permissions: manifest.Permissions, Status: JSPluginStatusActive, FilePath: name}
	if err := repo.Create(ctx, plugin); err != nil {
		t.Fatal(err)
	}
	manager := NewManager(repo, pluginsDir, dataDir, "", nil, nil)
	t.Cleanup(func() { _ = manager.Close() })
	var updates atomic.Int32
	manager.SetMediaPlayerChangeHandler(func() { updates.Add(1) })
	if err := manager.LoadPlugin(ctx, plugin); err != nil {
		t.Fatal(err)
	}
	if err := manager.UnloadPlugin(ctx, entry); err != nil {
		t.Fatal(err)
	}
	start := 0
	result, err := manager.PlayMedia(ctx, entry, "room", mediaplayer.PlayRequest{RequestID: "req", Source: mediaplayer.Source{Type: "queue", StartIndex: &start, SongIDs: []int64{7, 7}}})
	if err != nil || result.SessionID != "abc" || updates.Load() != 2 {
		t.Fatalf("play=%+v updates=%d err=%v", result, updates.Load(), err)
	}
	page, err := manager.MediaQueue(ctx, entry, "room", mediaplayer.QueueQuery{Limit: 1, SessionID: "abc"})
	if err != nil || len(page.Items) != 1 || page.Items[0].SongID != 7 || page.Revision != 3 {
		t.Fatalf("queue=%+v err=%v", page, err)
	}
	if err := manager.DisablePlugin(ctx, plugin.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.MediaQueue(ctx, entry, "room", mediaplayer.QueueQuery{}); err != mediaplayer.ErrNotFound {
		t.Fatalf("disabled device: %v", err)
	}
}
