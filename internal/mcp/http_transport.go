package mcp

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

const (
	mcpDialTimeout         = 15 * time.Second
	mcpTLSHandshakeTimeout = 10 * time.Second
)

var (
	errOAuthSSRFBlocked = errors.New("mcp oauth: access to private/loopback IP blocked for remote server")
	mcpCGNATPrefix      = netip.MustParsePrefix("100.64.0.0/10")
	mcpThisNetPrefix    = netip.MustParsePrefix("0.0.0.0/8")
	mcpReservedIPv4     = netip.MustParsePrefix("240.0.0.0/4")
	mcpNAT64WellKnown   = netip.MustParsePrefix("64:ff9b::/96")
	mcpNAT64Local       = netip.MustParsePrefix("64:ff9b:1::/48")
	mcpSixToFour        = netip.MustParsePrefix("2002::/16")
	mcpSiteLocalV6      = netip.MustParsePrefix("fec0::/10")
	mcpBenchmarkPrefix  = netip.MustParsePrefix("198.18.0.0/15")
	mcpIETFProtoPrefix  = netip.MustParsePrefix("192.0.0.0/24")
	mcpIPv4CompatV6     = netip.MustParsePrefix("::/96")
)

// newMCPStreamTransport returns a cloned *http.Transport tuned for long-lived
// MCP SSE and Streamable HTTP sessions. Dial, TLS, and response-header timeouts
// are bounded on the transport while http.Client.Timeout stays 0 so persistent
// SSE streams are never killed mid-session.
func newMCPStreamTransport(headerTimeout time.Duration) *http.Transport {
	var tr *http.Transport
	if base, ok := http.DefaultTransport.(*http.Transport); ok && base != nil {
		tr = base.Clone()
	} else {
		tr = &http.Transport{
			Proxy:             http.ProxyFromEnvironment,
			ForceAttemptHTTP2: true,
		}
	}
	d := &net.Dialer{
		Timeout:   mcpDialTimeout,
		KeepAlive: 30 * time.Second,
	}
	tr.DialContext = d.DialContext
	tr.TLSHandshakeTimeout = mcpTLSHandshakeTimeout
	if headerTimeout > 0 {
		tr.ResponseHeaderTimeout = headerTimeout
	}
	return tr
}

// newOAuthHTTPClient returns an *http.Client bounded by oauthMetadataTimeout.
// When serverURL points to a public remote host, outbound OAuth metadata,
// registration, and token requests block private/loopback/metadata IP ranges
// (SSRF guard) and disable ambient HTTP(S)_PROXY. Local/private MCP servers
// (such as localhost dev servers or httptest.NewServer) dial normally.
func newOAuthHTTPClient(serverURL string, baseRT http.RoundTripper) *http.Client {
	rt := baseRT
	if !isPrivateServerURL(serverURL) {
		rt = wrapWithSSRFGuard(rt)
	}
	return &http.Client{
		Timeout:   oauthMetadataTimeout,
		Transport: rt,
	}
}

func wrapWithSSRFGuard(rt http.RoundTripper) http.RoundTripper {
	if rt == nil {
		return newSSRFSafeTransport(nil)
	}
	if tr, ok := rt.(*http.Transport); ok {
		return newSSRFSafeTransport(tr)
	}
	if oht, ok := rt.(headerRoundTripper); ok {
		return headerRoundTripper{
			base:    wrapWithSSRFGuard(oht.base),
			headers: oht.headers,
			origin:  oht.origin,
		}
	}
	// Preserve custom test RoundTrippers intact.
	return rt
}

func newSSRFSafeTransport(base *http.Transport) *http.Transport {
	var tr *http.Transport
	if base != nil {
		tr = base.Clone()
	} else if def, ok := http.DefaultTransport.(*http.Transport); ok && def != nil {
		tr = def.Clone()
	} else {
		tr = &http.Transport{ForceAttemptHTTP2: true}
	}
	tr.Proxy = nil
	tr.DialContext = safeOAuthDialContext
	tr.TLSHandshakeTimeout = mcpTLSHandshakeTimeout
	return tr
}

func isPrivateServerURL(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	host := u.Hostname()
	if host == "" {
		return false
	}
	if strings.EqualFold(host, "localhost") || strings.HasSuffix(strings.ToLower(host), ".localhost") {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return isPrivateOAuthIP(ip)
	}
	return false
}

func isPrivateOAuthIP(ip net.IP) bool {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return true
	}
	addr = addr.Unmap()
	if addr.IsLoopback() ||
		addr.IsPrivate() ||
		addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() ||
		addr.IsInterfaceLocalMulticast() ||
		addr.IsMulticast() ||
		addr.IsUnspecified() {
		return true
	}
	return mcpCGNATPrefix.Contains(addr) ||
		mcpThisNetPrefix.Contains(addr) ||
		mcpIETFProtoPrefix.Contains(addr) ||
		mcpBenchmarkPrefix.Contains(addr) ||
		mcpReservedIPv4.Contains(addr) ||
		mcpIPv4CompatV6.Contains(addr) ||
		mcpNAT64WellKnown.Contains(addr) ||
		mcpNAT64Local.Contains(addr) ||
		mcpSixToFour.Contains(addr) ||
		mcpSiteLocalV6.Contains(addr)
}

func safeOAuthDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	if strings.EqualFold(host, "localhost") || strings.HasSuffix(strings.ToLower(host), ".localhost") {
		return nil, fmt.Errorf("%w: %s", errOAuthSSRFBlocked, addr)
	}
	ips, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("mcp oauth: no valid IP for host %s", host)
	}
	for _, ip := range ips {
		if isPrivateOAuthIP(ip) {
			return nil, fmt.Errorf("%w: %s resolves to %s", errOAuthSSRFBlocked, host, ip.String())
		}
	}
	d := net.Dialer{
		Timeout:   mcpDialTimeout,
		KeepAlive: 30 * time.Second,
	}
	var lastErr error
	for _, ip := range ips {
		conn, dialErr := d.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if dialErr == nil {
			return conn, nil
		}
		lastErr = dialErr
	}
	return nil, lastErr
}
