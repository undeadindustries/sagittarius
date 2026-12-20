package mcp

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/oauthex"
)

func TestNewMCPStreamTransportLeavesClientTimeoutZero(t *testing.T) {
	t.Parallel()
	tr := newMCPStreamTransport(45 * time.Second)
	if tr.ResponseHeaderTimeout != 45*time.Second {
		t.Fatalf("ResponseHeaderTimeout = %v, want 45s", tr.ResponseHeaderTimeout)
	}
	if tr.TLSHandshakeTimeout != mcpTLSHandshakeTimeout {
		t.Fatalf("TLSHandshakeTimeout = %v, want %v", tr.TLSHandshakeTimeout, mcpTLSHandshakeTimeout)
	}
}

func TestNewOAuthHTTPClientBlocksPrivateIPForRemoteServer(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("secret"))
	}))
	defer srv.Close()

	// Public remote MCP server -> OAuth client must block dialing loopback/metadata IPs.
	remoteClient := newOAuthHTTPClient("https://mcp.example.com/sse", nil)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	if resp, err := remoteClient.Do(req); !errors.Is(err, errOAuthSSRFBlocked) {
		if resp != nil {
			_ = resp.Body.Close()
		}
		t.Fatalf("remote OAuth client Do(loopback) err = %v, want errOAuthSSRFBlocked", err)
	} else if resp != nil {
		_ = resp.Body.Close()
	}

	// Localhost MCP server -> OAuth client allows dialing localhost.
	localClient := newOAuthHTTPClient(srv.URL, nil)
	resp, err := localClient.Do(req)
	if err != nil {
		t.Fatalf("local OAuth client Do(loopback) err = %v, want nil", err)
	}
	_ = resp.Body.Close()

	// Dynamic client registration against a loopback endpoint for a remote HTTPS
	// MCP server must be blocked by the SSRF-guarded OAuth client.
	_, _, _, regErr := resolveOAuthClient(
		context.Background(),
		remoteClient,
		ServerConfig{Name: "remote-mcp", URL: "https://mcp.example.com/sse"},
		&oauthex.AuthServerMeta{RegistrationEndpoint: srv.URL + "/register"},
		"http://127.0.0.1:12345/callback",
	)
	if !errors.Is(regErr, errOAuthSSRFBlocked) {
		t.Fatalf("resolveOAuthClient(loopback registration_endpoint) err = %v, want errOAuthSSRFBlocked", regErr)
	}
}
