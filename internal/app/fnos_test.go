package app

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFNOSLiveGrantsOverrideStartupPaths(t *testing.T) {
	root := t.TempDir()
	music := filepath.Join(root, "music")
	if err := os.Mkdir(music, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TRIM_APPNAME", "songloft-native")
	t.Setenv("TRIM_API_TOKEN", "test-token")
	t.Setenv("TRIM_DATA_ACCESSIBLE_PATHS", music)
	socketDir, err := os.MkdirTemp("", "fnos-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })
	listener, err := net.Listen("unix", filepath.Join(socketDir, "auth.sock"))
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/trimapp" || r.Header.Get("Authorization") != "Bearer test-token" {
			t.Error("unexpected fnOS authorization request")
		}
		var req map[string]any
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil ||
			req["appName"] != "songloft-native" || req["req"] != "trim.file.getSharedAccessibleFolders" {
			t.Errorf("unexpected authorization body: %v (%v)", req, err)
		}
		_, _ = w.Write([]byte(`{"code":0,"data":{"paths":[]}}`))
	})}
	go server.Serve(listener)
	t.Cleanup(func() { _ = server.Close() })
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", listener.Addr().String())
	}}
	oldClient := fnosClient
	fnosClient = &http.Client{Transport: transport, Timeout: time.Second}
	t.Cleanup(func() { fnosClient = oldClient; transport.CloseIdleConnections() })

	if err := validateFNOSMusicPath(context.Background(), music); err == nil || !strings.Contains(err.Error(), "授权此目录") {
		t.Fatalf("revoked directory should not be accepted from the startup environment: %v", err)
	}
	if err := server.Close(); err != nil {
		t.Fatal(err)
	}
	if err := validateFNOSMusicPath(context.Background(), music); err == nil || !strings.Contains(err.Error(), "无法读取") {
		t.Fatalf("unavailable API should not fall back to stale grants: %v", err)
	}
	t.Setenv("TRIM_API_TOKEN", "")
	if err := validateFNOSMusicPath(context.Background(), music); err != nil {
		t.Fatalf("systems without the live API should use the startup grants: %v", err)
	}
}
