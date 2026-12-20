package web

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestParsePrompt(t *testing.T) {
	prompt := "Check out https://example.com and http://test.org/path?q=1 as well as ftp://bad.com and malformed://url"
	valid, errs := ParsePrompt(prompt)
	if len(valid) != 2 {
		t.Fatalf("expected 2 valid URLs, got %d", len(valid))
	}
	if valid[0] != "https://example.com" || valid[1] != "http://test.org/path?q=1" {
		t.Errorf("unexpected valid urls: %v", valid)
	}
	if len(errs) != 2 {
		t.Errorf("expected 2 errors, got %d", len(errs))
	}
}

func TestNormalizeURL(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{"https://EXAMPLE.com/", "https://example.com/"},
		{"http://example.com:80/path/", "http://example.com/path"},
		{"https://example.com:443/path/to/dir/", "https://example.com/path/to/dir"},
		{"https://example.com:8443/", "https://example.com:8443/"},
		{"https://example.com", "https://example.com"},
		{"http://[2001:db8::1]:80/path/", "http://[2001:db8::1]/path"},
		{"https://[2001:DB8::1]:443/dir/", "https://[2001:db8::1]/dir"},
		{"https://[2001:DB8::1]:8443/", "https://[2001:db8::1]:8443/"},
	}

	for _, tt := range tests {
		got := NormalizeURL(tt.input)
		if got != tt.expected {
			t.Errorf("NormalizeURL(%q) = %q; want %q", tt.input, got, tt.expected)
		}
	}
}

func TestGitHubBlobToRaw(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{
			"https://github.com/undeadindustries/sagittarius/blob/main/README.md",
			"https://raw.githubusercontent.com/undeadindustries/sagittarius/main/README.md",
		},
		{
			"https://github.com/undeadindustries/sagittarius/tree/main/internal",
			"https://github.com/undeadindustries/sagittarius/tree/main/internal", // unchanged
		},
		{
			"https://example.com/blob/main/file.txt",
			"https://example.com/blob/main/file.txt",
		},
	}

	for _, tt := range tests {
		got := GitHubBlobToRaw(tt.input)
		if got != tt.expected {
			t.Errorf("GitHubBlobToRaw(%q) = %q; want %q", tt.input, got, tt.expected)
		}
	}
}

func TestIsPrivateHost(t *testing.T) {
	if !IsPrivateHost("localhost") {
		t.Error("localhost should be private")
	}
	if !IsPrivateHost("127.0.0.1") {
		t.Error("127.0.0.1 should be private")
	}
	if !IsPrivateHost("10.0.0.1") {
		t.Error("10.0.0.1 should be private")
	}
	if !IsPrivateHost("192.168.1.1") {
		t.Error("192.168.1.1 should be private")
	}
	if !IsPrivateHost("198.18.0.5") {
		t.Error("198.18.0.5 should be private")
	}
	// public IPs
	if IsPrivateHost("8.8.8.8") {
		t.Error("8.8.8.8 should be public")
	}
	if IsPrivateHost("example.com") {
		t.Error("example.com should be public")
	}
}

func TestIsPrivateIP(t *testing.T) {
	t.Parallel()

	tests := []struct {
		ip   string
		want bool
	}{
		// CGNAT / Tailscale (100.64.0.0/10) and IPv4-mapped IPv6 form
		{"100.64.0.1", true},
		{"100.100.100.100", true},
		{"100.127.255.254", true},
		{"::ffff:100.64.0.1", true},
		// RFC 1122 "this network" (0.0.0.0/8)
		{"0.0.0.0", true},
		{"0.1.2.3", true},
		{"::ffff:0.1.2.3", true},
		// Benchmark testing (198.18.0.0/15)
		{"198.18.0.1", true},
		{"198.19.255.254", true},
		// Multicast (IPv4 and IPv6)
		{"224.0.0.1", true},
		{"239.255.255.250", true},
		{"ff02::1", true},
		{"ff05::1", true},
		// Loopback, RFC1918, link-local
		{"127.0.0.1", true},
		{"::1", true},
		{"10.0.0.1", true},
		{"169.254.169.254", true},
		{"::", true},
		// Reserved / special-purpose IPv4 & IPv6-embedded translation prefixes
		{"192.0.0.1", true},
		{"240.0.0.1", true},
		{"255.255.255.255", true},
		{"::a9fe:a9fe", true},
		{"64:ff9b::a9fe:a9fe", true},
		{"64:ff9b:1::a9fe:a9fe", true},
		{"2002:a9fe:a9fe::1", true},
		{"fec0::1", true},
		// Public addresses (including boundaries around blocked ranges)
		{"8.8.8.8", false},
		{"100.63.255.255", false},
		{"100.128.0.0", false},
		{"198.17.255.255", false},
		{"198.20.0.0", false},
		{"2606:4700:4700::1111", false},
	}

	for _, tc := range tests {
		t.Run(tc.ip, func(t *testing.T) {
			t.Parallel()
			ip := net.ParseIP(tc.ip)
			if ip == nil {
				t.Fatalf("net.ParseIP(%q) returned nil", tc.ip)
			}
			if got := isPrivateIP(ip); got != tc.want {
				t.Errorf("isPrivateIP(%s) = %v, want %v", tc.ip, got, tc.want)
			}
		})
	}
}

func TestSafeHTTPClientClonesDefaultTransport(t *testing.T) {
	t.Parallel()
	tr, ok := safeHTTPClient.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("safeHTTPClient.Transport = %T, want *http.Transport", safeHTTPClient.Transport)
	}
	if !tr.ForceAttemptHTTP2 {
		t.Error("expected cloned transport to preserve ForceAttemptHTTP2")
	}
	if tr.Proxy != nil {
		t.Error("expected cloned transport to clear Proxy so HTTP(S)_PROXY cannot bypass SSRF checks")
	}
	if tr.TLSHandshakeTimeout == 0 {
		t.Error("expected cloned transport to preserve TLSHandshakeTimeout")
	}
	if tr.DialContext == nil {
		t.Error("expected custom SSRF-safe DialContext")
	}
}

func TestHTMLToText(t *testing.T) {
	html := `<html><head><title>Title</title></head><body><h1>Hello</h1><p>This is <a href="https://example.com">a link</a>.</p><script>alert(1)</script></body></html>`
	expected := "Hello This is a link (https://example.com) ."
	got := HTMLToText([]byte(html), "")
	if got != expected {
		t.Errorf("HTMLToText() = %q; want %q", got, expected)
	}
}

// TestFetchURLBlocksPrivateIP relies on httptest binding to 127.0.0.1: the SSRF
// guard in safeHTTPClient must refuse to dial a loopback address, so a fetch
// against a local test server is expected to fail.
func TestFetchURLBlocksPrivateIP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("hello world"))
	}))
	defer srv.Close()

	start := time.Now()
	_, err := FetchURL(context.Background(), srv.URL, 1024)
	if err == nil {
		t.Fatal("expected fetch to fail due to private IP block, but it succeeded")
	}
	if !errors.Is(err, errPrivateIPBlocked) {
		t.Fatalf("err = %v, want errPrivateIPBlocked", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("FetchURL took %v on private IP block, want immediate fail without retry backoff", elapsed)
	}
}

func TestFetchURLIgnoresEnvProxyForSSRF(t *testing.T) {
	var proxyHits atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("proxied metadata"))
	}))
	defer proxy.Close()

	t.Setenv("HTTP_PROXY", proxy.URL)
	t.Setenv("HTTPS_PROXY", proxy.URL)
	t.Setenv("NO_PROXY", "")

	start := time.Now()
	_, err := FetchURL(context.Background(), "http://169.254.169.254/latest/meta-data/", 1024)
	if err == nil {
		t.Fatal("expected FetchURL to block 169.254.169.254 even when HTTP_PROXY is set")
	}
	if !errors.Is(err, errPrivateIPBlocked) {
		t.Fatalf("err = %v, want errPrivateIPBlocked", err)
	}
	if !strings.Contains(err.Error(), "access to private IP blocked") {
		t.Fatalf("unexpected error %q, want private IP block", err.Error())
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("FetchURL took %v on metadata IP block, want immediate fail without retry backoff", elapsed)
	}
	if got := proxyHits.Load(); got != 0 {
		t.Fatalf("proxy received %d requests, want 0", got)
	}
}

// TestReadCappedZeroBudgetUsesDefault guards the regression where a caller that
// passed maxBytes=0 got io.LimitReader(body, 1) and therefore empty content.
func TestReadCappedZeroBudgetUsesDefault(t *testing.T) {
	body := strings.Repeat("a", 4096)

	for _, tc := range []struct {
		name     string
		maxBytes int
		wantLen  int
	}{
		{name: "zero budget reads up to the default", maxBytes: 0, wantLen: 4096},
		{name: "negative budget reads up to the default", maxBytes: -1, wantLen: 4096},
		{name: "explicit budget truncates", maxBytes: 10, wantLen: 10},
		{name: "budget above body size keeps it whole", maxBytes: 1 << 20, wantLen: 4096},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := readCapped(strings.NewReader(body), tc.maxBytes)
			if err != nil {
				t.Fatalf("readCapped: %v", err)
			}
			if len(got) != tc.wantLen {
				t.Errorf("read %d bytes; want %d", len(got), tc.wantLen)
			}
		})
	}
}

func TestReadCappedTruncatesAtDefault(t *testing.T) {
	got, err := readCapped(strings.NewReader(strings.Repeat("b", DefaultMaxBytes+500)), 0)
	if err != nil {
		t.Fatalf("readCapped: %v", err)
	}
	if len(got) != DefaultMaxBytes {
		t.Errorf("read %d bytes; want the default cap %d", len(got), DefaultMaxBytes)
	}
}
