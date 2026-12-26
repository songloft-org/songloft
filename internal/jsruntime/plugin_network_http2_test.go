package jsruntime

import (
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestPluginNetworkRestrictionNegotiatesHTTP2(t *testing.T) {
	var hits atomic.Int32
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	upstream.EnableHTTP2 = true
	upstream.StartTLS()
	defer upstream.Close()

	var network PluginNetwork
	_, local, err := net.ParseCIDR("127.0.0.1/32")
	if err != nil {
		t.Fatal(err)
	}
	network.SetRestriction(true, []*net.IPNet{local})
	defer network.SetRestriction(false, nil)

	// Trust only this fixture, after the policy has cloned the normal transport.
	tr := network.currentPolicy().verified
	if tr.TLSClientConfig == nil {
		tr.TLSClientConfig = &tls.Config{}
	}
	roots := x509.NewCertPool()
	roots.AddCert(upstream.Certificate())
	tr.TLSClientConfig.RootCAs = roots

	client := &http.Client{Timeout: 5 * time.Second}
	get := func() (*http.Response, error) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, upstream.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		return network.doHTTP(client, req, false)
	}
	resp, err := get()
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.ProtoMajor != 2 || resp.StatusCode != http.StatusNoContent || len(resp.TLS.VerifiedChains) == 0 {
		t.Fatalf("response = %v %v, want certificate-verified HTTP/2 204", resp.Proto, resp.Status)
	}
	network.SetRestriction(true, nil)
	resp, err = get()
	if resp != nil {
		resp.Body.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "outside the private allowlist") {
		t.Fatalf("after revoking loopback: %v, want private allowlist rejection", err)
	}
	if n := hits.Load(); n != 1 {
		t.Fatalf("upstream got %d requests, want exactly 1", n)
	}
}
