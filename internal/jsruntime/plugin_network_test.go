package jsruntime

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestPluginNetworkRestrictionHTTP(t *testing.T) {
	var destinationHits atomic.Int32
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		destinationHits.Add(1)
		_, _ = w.Write([]byte("destination"))
	}))
	defer destination.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, strings.Replace(destination.URL, "127.0.0.1", "127.0.0.2", 1), http.StatusFound)
	}))
	defer source.Close()

	manager := NewJSEnvManager()
	t.Cleanup(func() { _ = manager.Close() })
	if err := manager.CreateEnv("http-egress", "", 1); err != nil {
		t.Fatal(err)
	}
	fetch := func(target string) string {
		t.Helper()
		code := "fetch(" + strconv.Quote(target) + ").then(r => r.text()).catch(e => String(e))"
		result, err := manager.ExecuteJS(context.Background(), "http-egress", code, 5000)
		if err != nil {
			t.Fatal(err)
		}
		return result.Result
	}
	if got := fetch(destination.URL); got != "destination" {
		t.Fatalf("default fetch = %q", got)
	}

	network := manager.PluginNetwork()
	network.SetRestriction(true, nil)
	if got := fetch(destination.URL); !strings.Contains(got, "outside the private allowlist") {
		t.Fatalf("fetch with an empty allowlist = %q", got)
	}
	stream := NewHTTPStream(context.Background(), network, destination.URL, http.MethodGet, "", "", false)
	defer stream.Close()
	if _, _, err := stream.Headers(); err == nil || !strings.Contains(err.Error(), "outside the private allowlist") {
		t.Fatalf("HTTP stream with an empty allowlist = %v", err)
	}

	_, localhost, _ := net.ParseCIDR("127.0.0.1/32")
	network.SetRestriction(true, []*net.IPNet{localhost})
	if got := fetch(destination.URL); got != "destination" {
		t.Fatalf("allowlisted fetch = %q", got)
	}
	if got := fetch(source.URL); !strings.Contains(got, "outside the private allowlist") {
		t.Fatalf("redirect to an unlisted address = %q", got)
	}
	active := NewHTTPStream(context.Background(), network, destination.URL, http.MethodGet, "", "", false)
	defer active.Close()
	if status, _, err := active.Headers(); err != nil || status != http.StatusOK {
		t.Fatalf("allowlisted stream: status=%d error=%v", status, err)
	}
	network.SetRestriction(true, nil)
	chunk, err := active.Read()
	if err != nil || string(chunk) != "destination" {
		t.Fatalf("existing stream after allowlist update: chunk=%q error=%v", chunk, err)
	}
	if got := destinationHits.Load(); got != 3 {
		t.Fatalf("destination got %d requests, want 3", got)
	}
}

func TestPluginNetworkRestrictionPreservesTLSChecks(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("tls-fixture"))
	}))
	defer server.Close()

	_, localhost, _ := net.ParseCIDR("127.0.0.1/32")
	var network PluginNetwork
	network.SetRestriction(true, []*net.IPNet{localhost})
	defer network.SetRestriction(false, nil)
	const insecureHeader = `{"X-Fetch-Insecure":"1"}`
	if got := doHTTPRequest(&network, server.URL, http.MethodGet, insecureHeader, "", false); !strings.Contains(got, "certificate") {
		t.Fatalf("unprivileged fetch should validate the certificate: %s", got)
	}
	if got := doHTTPRequest(&network, server.URL, http.MethodGet, insecureHeader, "", true); !strings.Contains(got, "tls-fixture") {
		t.Fatalf("privileged TLS fetch = %s", got)
	}
}

func TestPluginNetworkRestrictionKeepsDialDeadline(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	_, localhost, _ := net.ParseCIDR("127.0.0.1/32")
	var network PluginNetwork
	network.SetRestriction(true, []*net.IPNet{localhost})
	defer network.SetRestriction(false, nil)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	deadline, _ := ctx.Deadline()
	observed := make(chan time.Time, 1)
	transport := network.currentPolicy().verified
	dial := transport.DialContext
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		deadline, _ := ctx.Value(pluginDialDeadlineKey{}).(time.Time)
		observed <- deadline
		return dial(ctx, network, address)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := network.doHTTP(http.DefaultClient, req, false)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if got := <-observed; !got.Equal(deadline) {
		t.Fatalf("dial deadline = %v, want %v", got, deadline)
	}
}

func TestPluginNetworkRestrictionPreservesProxyWhenDisabled(t *testing.T) {
	proxy, hits := newFetchTestProxy(t, "proxy-result")
	setFetchTestProxy(t, proxy.URL)
	var network PluginNetwork
	if got := doHTTPRequest(&network, proxyTestURL, http.MethodGet, "{}", "", false); !strings.Contains(got, "proxy-result") {
		t.Fatalf("default proxied fetch = %q", got)
	}
	network.SetRestriction(true, nil)
	defer network.SetRestriction(false, nil)
	if got := doHTTPRequest(&network, proxyTestURL, http.MethodGet, "{}", "", false); !strings.Contains(got, "cannot verify destination through an HTTP proxy") {
		t.Fatalf("restricted proxied fetch = %q", got)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("proxy got %d requests, want 1", got)
	}
}

func TestPluginNetworkRestrictionAddressClasses(t *testing.T) {
	_, allowed, _ := net.ParseCIDR("fd00:1::/64")
	policy := pluginNetworkPolicy{allowlist: []*net.IPNet{allowed}}
	for _, ip := range []string{"192.168.5.5", "::1", "169.254.2.3", "fe80::7", "100.64.1.2", "198.18.0.2"} {
		if policy.allowsIP(net.ParseIP(ip)) {
			t.Errorf("unlisted address %s should be restricted", ip)
		}
	}
	for _, ip := range []string{"8.8.8.8", "2001:4860:4860::8888", "fd00:1::2"} {
		if !policy.allowsIP(net.ParseIP(ip)) {
			t.Errorf("address %s should be allowed", ip)
		}
	}
}
