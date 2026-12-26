package jsruntime

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"sync/atomic"
	"time"
)

// PluginNetwork owns the outbound policy and connection pools for one plugin manager.
// Its zero value allows the existing HTTP and TCP paths to operate unrestricted.
type PluginNetwork struct {
	policy atomic.Pointer[pluginNetworkPolicy]
}

type pluginNetworkPolicy struct {
	allowlist []*net.IPNet
	verified  *http.Transport
	insecure  *http.Transport
}

type pluginDialDeadlineKey struct{}

var (
	sharedAddressRange = netip.MustParsePrefix("100.64.0.0/10")
	benchmarkRange     = netip.MustParsePrefix("198.18.0.0/15")
)

// SetRestriction changes the policy for new HTTP requests and TCP connections.
func (n *PluginNetwork) SetRestriction(enabled bool, allowlist []*net.IPNet) {
	var next *pluginNetworkPolicy
	if enabled {
		next = &pluginNetworkPolicy{allowlist: allowlist}
		next.verified = next.restrictTransport(sharedTransport)
		// Clone can retain h2 in ALPN. Opt the verified transport back into
		// HTTP/2 after installing the address-checking DialContext.
		next.verified.ForceAttemptHTTP2 = true
		next.insecure = next.restrictTransport(insecureTransport)
	}
	if old := n.policy.Swap(next); old != nil {
		old.verified.CloseIdleConnections()
		old.insecure.CloseIdleConnections()
	}
}

func (n *PluginNetwork) currentPolicy() *pluginNetworkPolicy {
	if n == nil {
		return nil
	}
	return n.policy.Load()
}

func (n *PluginNetwork) doHTTP(base *http.Client, req *http.Request, insecure bool) (*http.Response, error) {
	policy := n.currentPolicy()
	if policy == nil {
		return base.Do(req)
	}
	client := *base
	client.Transport = policy.verified
	if insecure {
		client.Transport = policy.insecure
	}
	// Transport detaches the dial context's deadline but retains its values.
	if deadline, ok := req.Context().Deadline(); ok {
		req = req.WithContext(context.WithValue(req.Context(), pluginDialDeadlineKey{}, deadline))
	}
	return client.Do(req)
}

func (p *pluginNetworkPolicy) restrictTransport(base *http.Transport) *http.Transport {
	transport := base.Clone()
	transport.DialContext = p.dialContext
	transport.Proxy = func(req *http.Request) (*url.URL, error) {
		proxy, err := pluginHTTPProxy(req)
		if err != nil {
			return nil, err
		}
		if proxy != nil {
			return nil, errors.New("plugin network restriction: cannot verify destination through an HTTP proxy")
		}
		return nil, nil
	}
	return transport
}

// DialContext uses the same policy for raw TCP and HTTP connection establishment.
func (n *PluginNetwork) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	if policy := n.currentPolicy(); policy != nil {
		return policy.dialContext(ctx, network, address)
	}
	return (&net.Dialer{}).DialContext(ctx, network, address)
}

func (p *pluginNetworkPolicy) allowsIP(ip net.IP) bool {
	if addr, ok := netip.AddrFromSlice(ip); ok {
		addr = addr.Unmap()
		if addr.IsGlobalUnicast() && !addr.IsPrivate() &&
			!sharedAddressRange.Contains(addr) && !benchmarkRange.Contains(addr) {
			return true
		}
	}
	for _, subnet := range p.allowlist {
		if subnet.Contains(ip) {
			return true
		}
	}
	return false
}

func (p *pluginNetworkPolicy) dialContext(ctx context.Context, network, address string) (net.Conn, error) {
	if deadline, ok := ctx.Value(pluginDialDeadlineKey{}).(time.Time); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline)
		defer cancel()
	}
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	if host == "" {
		return nil, errors.New("plugin network restriction: missing destination host")
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	allowed := make([]net.IPAddr, 0, len(ips))
	for _, ip := range ips {
		if p.allowsIP(ip.IP) {
			allowed = append(allowed, ip)
		}
	}
	if len(allowed) == 0 {
		return nil, fmt.Errorf("plugin network restriction: destination %q is outside the private allowlist", host)
	}

	// Dial only checked addresses. Dividing the time budget lets a later
	// address succeed when an earlier one cannot be reached.
	deadline, bounded := ctx.Deadline()
	for i, ip := range allowed {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		dialer := net.Dialer{}
		if bounded {
			dialer.Timeout = time.Until(deadline) / time.Duration(len(allowed)-i)
		}
		conn, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if dialErr == nil {
			return conn, nil
		}
		err = dialErr
	}
	return nil, fmt.Errorf("dial %q: %w", host, err)
}
