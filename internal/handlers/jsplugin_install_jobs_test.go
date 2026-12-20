package handlers

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"songloft/internal/database/testutil"
	"songloft/internal/jsplugin"
)

const installJobRoute = "/api/v1/jsplugins/registry/install"

func registryTestZIP(t *testing.T, author, version string) []byte {
	t.Helper()
	const code = "function onInit() {}"
	manifest := jsplugin.PluginManifest{
		Name: "Registry test", EntryPath: "registry-test", Main: "main.js",
		Author: author, Version: version, Permissions: []string{"storage"},
		EntryHash: fmt.Sprintf("%x", sha256.Sum256([]byte(code))),
	}
	build := func() []byte {
		data, err := json.Marshal(manifest)
		if err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		writer := zip.NewWriter(&buf)
		for name, content := range map[string][]byte{"main.js": []byte(code), "plugin.json": data, "static/index.html": []byte(version)} {
			file, err := writer.Create(name)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := file.Write(content); err != nil {
				t.Fatal(err)
			}
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	var err error
	manifest.ZipHash, err = jsplugin.ComputeCanonicalZipHash(build())
	if err != nil {
		t.Fatal(err)
	}
	return build()
}

func newInstallJobTestHandler(t *testing.T) (*JSPluginHandler, http.Handler) {
	t.Helper()
	db := testutil.OpenMemoryDB(t)
	repo := db.JSPluginRepository()
	dir := t.TempDir()
	h := NewJSPluginHandler(jsplugin.NewPackageManager(filepath.Join(dir, "packages"), filepath.Join(dir, "data"), repo), repo, nil, nil, nil, db)
	router := chi.NewRouter()
	h.RegisterRoutes(router)
	return h, router
}

func installJobRequest(router http.Handler, method, route, body string) *httptest.ResponseRecorder {
	out := httptest.NewRecorder()
	router.ServeHTTP(out, httptest.NewRequest(method, route, strings.NewReader(body)))
	return out
}

func awaitInstallJob(t *testing.T, router http.Handler, id string) registryInstallResult {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		resp := installJobRequest(router, http.MethodGet, installJobRoute+"/progress?job_id="+id, "")
		var result registryInstallResult
		if err := json.Unmarshal(resp.Body.Bytes(), &result); err != nil || resp.Code != http.StatusOK {
			t.Fatalf("poll: %d %s, %v", resp.Code, resp.Body, err)
		}
		if result.Status != 0 {
			return result
		}
		if time.Now().After(deadline) {
			t.Fatalf("task did not finish: %+v", result)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestRegistryInstallJobLifecycle(t *testing.T) {
	h, router := newInstallJobTestHandler(t)
	release := make(chan struct{})
	downloads := make(chan struct{}, 2)
	var initialRequests atomic.Int32
	initial := registryTestZIP(t, "Alice", "1.0.0")
	conflicting := registryTestZIP(t, "Bob", "2.0.0")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/initial.zip":
			initialRequests.Add(1)
			_, _ = w.Write(initial[:32])
			w.(http.Flusher).Flush()
			downloads <- struct{}{}
			select {
			case <-release:
				_, _ = w.Write(initial[32:])
			case <-r.Context().Done():
			}
		case "/conflict.zip":
			_, _ = w.Write(conflicting)
		case "/invalid.zip":
			_, _ = w.Write([]byte("invalid"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	defer h.CloseInstallJobs()

	const id = "registry-install-test-1"
	initialBody := fmt.Sprintf(`{"download_url":%q,"request_id":%q}`, upstream.URL+"/initial.zip", id)
	api := httptest.NewServer(router)
	defer api.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, api.URL+installJobRoute+"-async", strings.NewReader(initialBody))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := api.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("submit: %d", resp.StatusCode)
	}
	// Lose the response body after the server accepted the request.
	cancel()
	_ = resp.Body.Close()
	select {
	case <-downloads:
	case <-time.After(5 * time.Second):
		t.Fatal("download never started")
	}

	poll := installJobRequest(router, http.MethodGet, installJobRoute+"/progress?job_id="+id, "")
	if poll.Code != http.StatusOK || !strings.Contains(poll.Body.String(), "downloading") || poll.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("expected downloading: %d %s", poll.Code, poll.Body)
	}
	if repeat := installJobRequest(router, http.MethodPost, installJobRoute+"-async", initialBody); repeat.Code != http.StatusAccepted || !strings.Contains(repeat.Body.String(), id) {
		t.Fatalf("retry: %d %s", repeat.Code, repeat.Body)
	}
	if reuse := installJobRequest(router, http.MethodPost, installJobRoute+"-async", strings.Replace(initialBody, "/initial.zip", "/conflict.zip", 1)); reuse.Code != http.StatusConflict {
		t.Fatalf("reuse with changed parameters: %d %s", reuse.Code, reuse.Body)
	}
	close(release)
	result := awaitInstallJob(t, router, id)
	if result.State != "done" || result.Status != http.StatusCreated || result.Body == nil || result.Body.Success != 1 || initialRequests.Load() != 1 {
		t.Fatalf("finished install: %+v, downloads %d", result, initialRequests.Load())
	}

	for _, step := range []struct {
		id, filename, state string
		overwrite           bool
		status              int
	}{
		{"registry-install-test-2", "conflict.zip", "conflict", false, http.StatusConflict},
		{"registry-install-test-3", "conflict.zip", "done", true, http.StatusOK},
		{"registry-install-test-4", "invalid.zip", "failed", false, http.StatusOK},
		{"registry-install-test-5", "missing.zip", "failed", false, http.StatusInternalServerError},
	} {
		body := fmt.Sprintf(`{"download_url":%q,"request_id":%q,"overwrite":%t}`, upstream.URL+"/"+step.filename, step.id, step.overwrite)
		resp := installJobRequest(router, http.MethodPost, installJobRoute+"-async", body)
		if resp.Code != http.StatusAccepted {
			t.Fatalf("submit %s: %d %s", step.id, resp.Code, resp.Body)
		}
		out := awaitInstallJob(t, router, step.id)
		if out.State != step.state || out.Status != step.status {
			t.Fatalf("%s: %+v", step.id, out)
		}
		if step.state == "conflict" {
			plugin, err := h.repo.GetByEntryPath(context.Background(), "registry-test")
			if err != nil || plugin.Author != "Alice" {
				t.Fatalf("conflict changed the installed plugin: %+v, %v", plugin, err)
			}
		}
	}
	plugin, err := h.repo.GetByEntryPath(context.Background(), "registry-test")
	if err != nil || plugin.Author != "Bob" || plugin.Version != "2.0.0" {
		t.Fatalf("overwrite did not install new plugin: %+v, %v", plugin, err)
	}

	h.installJobs.mu.Lock()
	h.installJobs.jobs[id].finishedAt = time.Now().Add(-registryInstallJobTTL)
	h.installJobs.mu.Unlock()
	if expired := installJobRequest(router, http.MethodGet, installJobRoute+"/progress?job_id="+id, ""); expired.Code != http.StatusNotFound {
		t.Fatalf("expired task returned %d: %s", expired.Code, expired.Body)
	}
	if synchronous := installJobRequest(router, http.MethodPost, installJobRoute, strings.Replace(initialBody, "/initial.zip", "/conflict.zip", 1)); synchronous.Code != http.StatusOK {
		t.Fatalf("synchronous install returned %d: %s", synchronous.Code, synchronous.Body)
	}
}

func TestRegistryInstallJobCapacityAndShutdown(t *testing.T) {
	h, router := newInstallJobTestHandler(t)
	started := make(chan struct{}, registryInstallMaxRunning)
	cancelled := make(chan struct{}, registryInstallMaxRunning)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		<-r.Context().Done()
		cancelled <- struct{}{}
	}))
	defer upstream.Close()
	defer h.CloseInstallJobs()
	body := fmt.Sprintf(`{"download_url":%q}`, upstream.URL)
	for i := 0; i < registryInstallMaxRunning; i++ {
		resp := installJobRequest(router, http.MethodPost, installJobRoute+"-async", body)
		if resp.Code != http.StatusAccepted {
			t.Fatalf("submit %d: %d %s", i, resp.Code, resp.Body)
		}
	}
	if resp := installJobRequest(router, http.MethodPost, installJobRoute+"-async", body); resp.Code != http.StatusTooManyRequests {
		t.Fatalf("capacity: %d %s", resp.Code, resp.Body)
	}
	for i := 0; i < registryInstallMaxRunning; i++ {
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("download never started")
		}
	}
	h.CloseInstallJobs()
	for i := 0; i < registryInstallMaxRunning; i++ {
		select {
		case <-cancelled:
		case <-time.After(5 * time.Second):
			t.Fatal("upstream request was not cancelled")
		}
	}
	if resp := installJobRequest(router, http.MethodPost, installJobRoute+"-async", body); resp.Code != http.StatusServiceUnavailable {
		t.Fatalf("submit after close: %d %s", resp.Code, resp.Body)
	}
}

func TestRegistryInstallJobDeadline(t *testing.T) {
	h, router := newInstallJobTestHandler(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer upstream.Close()
	defer h.CloseInstallJobs()

	// Shorten the worker's budget via its parent so this test need not wait three minutes.
	ctx, cancel := context.WithTimeout(h.installJobs.ctx, time.Second)
	defer cancel()
	h.installJobs.ctx = ctx
	const id = "registry-install-deadline"
	body := fmt.Sprintf(`{"download_url":%q,"request_id":%q}`, upstream.URL, id)
	if resp := installJobRequest(router, http.MethodPost, installJobRoute+"-async", body); resp.Code != http.StatusAccepted {
		t.Fatalf("submit: %d %s", resp.Code, resp.Body)
	}
	result := awaitInstallJob(t, router, id)
	if result.State != "failed" || result.Status != http.StatusGatewayTimeout {
		t.Fatalf("expected terminal timeout: %+v", result)
	}
}
