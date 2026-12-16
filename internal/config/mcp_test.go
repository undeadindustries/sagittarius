package config

import (
	"encoding/json"
	"testing"
)

func TestMCPServersFromRaw(t *testing.T) {
	t.Parallel()
	raw := map[string]json.RawMessage{
		"mcpServers": json.RawMessage(`{"demo":{"command":"echo","args":["hi"]}}`),
	}
	s := &Settings{Raw: raw}
	servers, err := s.MCPServers()
	if err != nil {
		t.Fatalf("MCPServers() error = %v", err)
	}
	if len(servers) != 1 {
		t.Fatalf("len = %d, want 1", len(servers))
	}
	if servers["demo"].Command != "echo" {
		t.Fatalf("command = %q", servers["demo"].Command)
	}
}

func TestSetMCPServerRoundTrip(t *testing.T) {
	t.Parallel()
	s := &Settings{Raw: map[string]json.RawMessage{}}
	if err := s.SetMCPServer("demo", MCPServerConfig{Command: "echo", Args: []string{"hi"}}); err != nil {
		t.Fatalf("SetMCPServer() error = %v", err)
	}
	servers, err := s.MCPServers()
	if err != nil {
		t.Fatalf("MCPServers() error = %v", err)
	}
	if got := servers["demo"].Command; got != "echo" {
		t.Fatalf("command = %q, want echo", got)
	}

	// Replace existing entry.
	if err := s.SetMCPServer("demo", MCPServerConfig{URL: "http://127.0.0.1:9000", Type: "http"}); err != nil {
		t.Fatalf("SetMCPServer() replace error = %v", err)
	}
	servers, _ = s.MCPServers()
	if got := servers["demo"].URL; got != "http://127.0.0.1:9000" {
		t.Fatalf("url = %q after replace", got)
	}
	if servers["demo"].Command != "" {
		t.Fatalf("command should be cleared after replace, got %q", servers["demo"].Command)
	}
}

func TestSetMCPServerRejectsEmptyName(t *testing.T) {
	t.Parallel()
	s := &Settings{Raw: map[string]json.RawMessage{}}
	if err := s.SetMCPServer("  ", MCPServerConfig{Command: "echo"}); err == nil {
		t.Fatal("expected error for empty server name")
	}
}

func TestSetMCPServerRejectsInlineSecret(t *testing.T) {
	t.Parallel()
	s := &Settings{Raw: map[string]json.RawMessage{}}
	cfg := MCPServerConfig{
		URL:     "http://127.0.0.1:9000",
		Type:    "http",
		Headers: map[string]string{"Authorization": "Bearer sk-live-123"},
	}
	if err := s.SetMCPServer("remote", cfg); err == nil {
		t.Fatal("expected inline-secret rejection")
	}

	// Secret-looking header like CF-Access-Client-Secret is rejected when literal.
	cfg.Headers = map[string]string{"CF-Access-Client-Secret": "cfast_secret123"}
	if err := s.SetMCPServer("remote", cfg); err == nil {
		t.Fatal("expected rejection for literal CF-Access-Client-Secret")
	}

	// Env-var reference is allowed.
	cfg.Headers["Authorization"] = "Bearer ${MCP_TOKEN}"
	cfg.Headers["CF-Access-Client-Secret"] = "${CF_ACCESS_SECRET}"
	if err := s.SetMCPServer("remote", cfg); err != nil {
		t.Fatalf("env-var headers should be allowed, got %v", err)
	}

	// Credentials-store secret reference (${secret:NAME}) is allowed.
	cfg.Headers = map[string]string{
		"CF-Access-Client-Id":     "client-id.access",
		"CF-Access-Client-Secret": "${secret:CF-Access-Client-Secret}",
	}
	if err := s.SetMCPServer("remote", cfg); err != nil {
		t.Fatalf("secret-reference header should be allowed, got %v", err)
	}
}

func TestIsInlineSecretHeader(t *testing.T) {
	t.Parallel()
	cases := []struct {
		key   string
		val   string
		match bool
	}{
		{"Authorization", "Bearer token", true},
		{"authorization", "secret", true},
		{"X-Api-Key", "12345", true},
		{"CF-Access-Client-Secret", "cfast_xyz", true},
		{"X-Auth-Token", "token", true},
		{"X-Custom-Header", "harmless", false},
		{"CF-Access-Client-Id", "harmless-id", false},
		{"CF-Access-Client-Secret", "${secret:CF-Access-Client-Secret}", false},
		{"Authorization", "${MCP_TOKEN}", false},
		{"X-Secret", "", false},
		{"X-Secret", "   ", false},
	}
	for _, tc := range cases {
		if got := IsInlineSecretHeader(tc.key, tc.val); got != tc.match {
			t.Errorf("IsInlineSecretHeader(%q, %q) = %v, want %v", tc.key, tc.val, got, tc.match)
		}
	}
}

func TestRemoveMCPServer(t *testing.T) {
	t.Parallel()
	s := &Settings{Raw: map[string]json.RawMessage{}}
	if err := s.SetMCPServer("a", MCPServerConfig{Command: "a"}); err != nil {
		t.Fatalf("seed a: %v", err)
	}
	if err := s.SetMCPServer("b", MCPServerConfig{Command: "b"}); err != nil {
		t.Fatalf("seed b: %v", err)
	}
	if err := s.RemoveMCPServer("a"); err != nil {
		t.Fatalf("RemoveMCPServer() error = %v", err)
	}
	servers, _ := s.MCPServers()
	if _, ok := servers["a"]; ok {
		t.Fatal("server a should be removed")
	}
	if _, ok := servers["b"]; !ok {
		t.Fatal("server b should remain")
	}

	// Removing the last server drops the key entirely.
	if err := s.RemoveMCPServer("b"); err != nil {
		t.Fatalf("RemoveMCPServer(b) error = %v", err)
	}
	if _, ok := s.Raw["mcpServers"]; ok {
		t.Fatal("mcpServers key should be removed when empty")
	}

	// Removing an absent server is a no-op.
	if err := s.RemoveMCPServer("missing"); err != nil {
		t.Fatalf("RemoveMCPServer(missing) should be no-op, got %v", err)
	}
}

func TestSetMCPServerDisabledAndToolFilter(t *testing.T) {
	t.Parallel()
	s := &Settings{Raw: map[string]json.RawMessage{}}
	if err := s.SetMCPServer("demo", MCPServerConfig{Command: "echo"}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := s.SetMCPServerDisabled("demo", true); err != nil {
		t.Fatalf("SetMCPServerDisabled() error = %v", err)
	}
	servers, _ := s.MCPServers()
	if servers["demo"].Disabled == nil || !*servers["demo"].Disabled {
		t.Fatal("server should be disabled")
	}

	if err := s.SetMCPServerToolFilter("demo", nil, []string{"danger", "danger", " keep "}); err != nil {
		t.Fatalf("SetMCPServerToolFilter() error = %v", err)
	}
	servers, _ = s.MCPServers()
	got := servers["demo"].ExcludeTools
	want := []string{"danger", "keep"}
	if len(got) != len(want) {
		t.Fatalf("exclude = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("exclude[%d] = %q, want %q", i, got[i], want[i])
		}
	}

	if err := s.SetMCPServerDisabled("missing", true); err == nil {
		t.Fatal("expected error for missing server")
	}
}

// TestSetMCPServerReadOnlyTools covers the allowlist that admits an MCP tool to
// ask mode, plan mode, and the /readonly posture: it must round-trip through
// settings.json, normalize like the other tool lists, and clear cleanly so a
// user can revoke access.
func TestSetMCPServerReadOnlyTools(t *testing.T) {
	t.Parallel()
	s := &Settings{Raw: map[string]json.RawMessage{}}
	if err := s.SetMCPServer("demo", MCPServerConfig{Command: "echo"}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	if err := s.SetMCPServerReadOnlyTools("demo", []string{"evaluate", "evaluate", " convert "}); err != nil {
		t.Fatalf("SetMCPServerReadOnlyTools() error = %v", err)
	}
	servers, _ := s.MCPServers()
	got := servers["demo"].ReadOnlyTools
	want := []string{"convert", "evaluate"}
	if len(got) != len(want) {
		t.Fatalf("readOnlyTools = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("readOnlyTools[%d] = %q, want %q", i, got[i], want[i])
		}
	}

	// Clearing must drop the key entirely rather than persist an empty array,
	// so the server returns to annotation-only admission.
	if err := s.SetMCPServerReadOnlyTools("demo", nil); err != nil {
		t.Fatalf("clear error = %v", err)
	}
	servers, _ = s.MCPServers()
	if len(servers["demo"].ReadOnlyTools) != 0 {
		t.Fatalf("readOnlyTools = %v, want empty after clear", servers["demo"].ReadOnlyTools)
	}

	if err := s.SetMCPServerReadOnlyTools("missing", []string{"x"}); err == nil {
		t.Fatal("expected error for missing server")
	}

	// Valid glob patterns save cleanly; malformed path.Match patterns are rejected.
	if err := s.SetMCPServerReadOnlyTools("demo", []string{"gam_*_get_*", "gam_*_list_*"}); err != nil {
		t.Fatalf("valid globs rejected: %v", err)
	}
	if err := s.SetMCPServerReadOnlyTools("demo", []string{"gam_["}); err == nil {
		t.Fatal("expected error for malformed readOnlyTools glob pattern")
	}
	if err := s.SetMCPServer("bad", MCPServerConfig{Command: "echo", ReadOnlyTools: []string{"bad_["}}); err == nil {
		t.Fatal("expected SetMCPServer error for malformed readOnlyTools glob pattern")
	}
	if err := s.SetMCPServer("bad-port", MCPServerConfig{HTTPURL: "https://mcp.example.com/mcp", OAuth: &MCPOAuthConfig{RedirectPort: 70000}}); err == nil {
		t.Fatal("expected SetMCPServer error for out-of-range oauth.redirectPort")
	}
	if err := s.SetMCPServer("bad-cimd", MCPServerConfig{HTTPURL: "https://mcp.example.com/mcp", OAuth: &MCPOAuthConfig{ClientMetadataURL: "http://example.com/client.json"}}); err == nil {
		t.Fatal("expected SetMCPServer error for non-HTTPS oauth.clientMetadataUrl")
	}
	if err := s.SetMCPServer("ok-oauth", MCPServerConfig{
		HTTPURL: "https://mcp.example.com/mcp",
		OAuth: &MCPOAuthConfig{
			ClientID:          "cid-1",
			ClientMetadataURL: "https://app.example.com/oauth/client.json",
			Scopes:            []string{"read", "write"},
			RedirectPort:      3142,
		},
	}); err != nil {
		t.Fatalf("valid MCPOAuthConfig rejected: %v", err)
	}
}
