package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"songloft/internal/database/testutil"
	"songloft/internal/middleware"
	"songloft/internal/services"
)

func TestPluginNetworkRestrictionSettings(t *testing.T) {
	db := testutil.OpenMemoryDB(t)
	cfg := services.NewConfigService(db.ConfigRepository())
	auth, err := services.NewAuthService(db.ConfigRepository(), db.TokenRepository(), "admin", "password")
	if err != nil {
		t.Fatal(err)
	}
	login, err := auth.Login(context.Background(), "admin", "password", "browser")
	if err != nil {
		t.Fatal(err)
	}
	plugin, err := auth.GeneratePluginToken(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	plugins := NewJSPluginHandler(nil, nil, nil, nil, cfg, db)
	proxy := NewProxyHandler(cfg)
	configs := NewConfigHandler(cfg, nil)
	r := chi.NewRouter()
	r.Use(middleware.AuthMiddleware(auth))
	const setting = "/settings/plugin-network-restriction"
	const allowlist = "/settings/proxy-private-allowlist"
	r.Get(setting, plugins.GetPluginNetworkRestrictionSetting)
	r.Put(setting, plugins.UpdatePluginNetworkRestrictionSetting)
	r.Put(allowlist, proxy.UpdateProxyAllowlistSetting)
	r.Post("/configs", configs.CreateConfig)
	r.Put("/configs/{key}", configs.UpdateConfig)
	r.Delete("/configs/{key}", configs.DeleteConfig)

	request := func(method, path, token, body string, want int) string {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s returned %d, want %d: %s", method, path, rec.Code, want, rec.Body.String())
		}
		return strings.TrimSpace(rec.Body.String())
	}
	if got := request(http.MethodGet, setting, login.AccessToken, "", http.StatusOK); got != `{"enabled":false}` {
		t.Fatalf("default setting = %s", got)
	}
	request(http.MethodPut, setting, login.AccessToken, `{}`, http.StatusBadRequest)
	request(http.MethodPut, setting, plugin, `{"enabled":true}`, http.StatusForbidden)
	request(http.MethodPut, setting, login.AccessToken, `{"enabled":true}`, http.StatusOK)
	request(http.MethodPut, allowlist, plugin, `{"allowlist":["127.0.0.1"]}`, http.StatusForbidden)
	request(http.MethodPut, allowlist, login.AccessToken, `{"allowlist":["127.0.0.1"]}`, http.StatusOK)
	request(http.MethodPost, "/configs", plugin, `{"key":"plugin_network_restriction","value":"false"}`, http.StatusForbidden)
	request(http.MethodPut, "/configs/plugin_network_restriction", plugin, `{"value":"false"}`, http.StatusForbidden)
	request(http.MethodDelete, "/configs/proxy_private_allowlist", plugin, "", http.StatusForbidden)
	if got := request(http.MethodGet, setting, login.AccessToken, "", http.StatusOK); got != `{"enabled":true}` {
		t.Fatalf("saved setting = %s", got)
	}
}
