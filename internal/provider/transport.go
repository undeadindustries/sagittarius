package provider

import (
	"net"
	"net/http"
	"time"
)

const (
	providerDialTimeout         = 15 * time.Second
	providerTCPKeepAlive        = 15 * time.Second
	providerHappyEyeballsDelay  = 300 * time.Millisecond
	providerTLSHandshakeTimeout = 10 * time.Second
	providerIdleConnTimeout     = 45 * time.Second
	providerH2SendPingTimeout   = 15 * time.Second
	providerH2PingTimeout       = 10 * time.Second
)

// newProviderTransport builds a dedicated HTTP/1.1 + HTTP/2 transport tuned for
// long-lived streaming LLM sessions across VPN, Wi-Fi, and dual-stack IPv6/IPv4
// transitions:
//   - RFC 6555 Happy Eyeballs (300ms FallbackDelay) falls over from broken IPv6
//     routes to IPv4 on fresh dials.
//   - stdlib HTTP2Config SendPingTimeout + PingTimeout probes pooled multiplexed
//     connections with PING frames so silently blackholed pre-VPN sockets fail
//     over in ~15s instead of waiting for FirstTokenTimeout (300s).
//   - Dedicated per-generator transport isolation lets CloseIdleConnections
//     evict stale sockets on pre-output transport retries without disturbing
//     unrelated HTTP clients in the process.
func newProviderTransport() *http.Transport {
	var tr *http.Transport
	if base, ok := http.DefaultTransport.(*http.Transport); ok && base != nil {
		tr = base.Clone()
	} else {
		tr = &http.Transport{
			Proxy:             http.ProxyFromEnvironment,
			ForceAttemptHTTP2: true,
			MaxIdleConns:      100,
		}
	}
	dialer := &net.Dialer{
		Timeout:       providerDialTimeout,
		KeepAlive:     providerTCPKeepAlive,
		FallbackDelay: providerHappyEyeballsDelay,
	}
	tr.DialContext = dialer.DialContext
	tr.TLSHandshakeTimeout = providerTLSHandshakeTimeout
	tr.IdleConnTimeout = providerIdleConnTimeout
	tr.ForceAttemptHTTP2 = true
	tr.HTTP2 = &http.HTTP2Config{
		SendPingTimeout: providerH2SendPingTimeout,
		PingTimeout:     providerH2PingTimeout,
	}
	return tr
}

func newProviderHTTPClient() *http.Client {
	return &http.Client{
		Transport: newProviderTransport(),
	}
}

func closeIdleConnections(c *http.Client) {
	if c != nil {
		c.CloseIdleConnections()
	}
}
