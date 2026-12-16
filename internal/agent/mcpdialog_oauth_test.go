package agent

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/credentials"
	"github.com/undeadindustries/sagittarius/internal/mcp"
	"github.com/undeadindustries/sagittarius/internal/ui/mcpdialog"
)

// errInjectedSet is the failure credFaults returns from Set on a faulted
// service, standing in for a locked or full keychain.
var errInjectedSet = errors.New("injected credential store failure")

// credFaults makes Set fail for selected credential services once armed, so a
// test can build fixtures with a healthy store and then exercise failure.
type credFaults struct {
	mu       sync.Mutex
	services map[string]bool
}

func (f *credFaults) failSetFor(service string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.services == nil {
		f.services = map[string]bool{}
	}
	f.services[service] = true
}

func (f *credFaults) failing(service string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.services[service]
}

func (f *credFaults) wrap(service string, store *memoryCredStore) credentials.Store {
	return &faultableCredStore{memoryCredStore: store, service: service, faults: f}
}

type faultableCredStore struct {
	*memoryCredStore
	service string
	faults  *credFaults
}

func (s *faultableCredStore) Set(ctx context.Context, account, value string) error {
	if s.faults.failing(s.service) {
		return errInjectedSet
	}
	return s.memoryCredStore.Set(ctx, account, value)
}

func mustNormalizeEndpoint(t *testing.T, raw string) string {
	t.Helper()
	ep, err := mcp.NormalizeEndpointURL(raw)
	if err != nil {
		t.Fatalf("NormalizeEndpointURL(%q): %v", raw, err)
	}
	return ep
}

func hasStoredOAuthToken(ctx context.Context, t *testing.T, name string) bool {
	t.Helper()
	rec, err := credentials.ResolveMCPServerOAuth(ctx, name)
	if err != nil {
		t.Fatalf("ResolveMCPServerOAuth(%q): %v", name, err)
	}
	return rec != nil
}

func storedOAuthClientSecret(ctx context.Context, t *testing.T, name string) string {
	t.Helper()
	sec, err := credentials.ResolveMCPServerOAuthClientSecret(ctx, name)
	if err != nil {
		t.Fatalf("ResolveMCPServerOAuthClientSecret(%q): %v", name, err)
	}
	return sec
}

// TestMCPSaveServerOAuthCredentialBinding covers how a save treats the stored
// OAuth token and client secret: tokens stay bound to the endpoint they were
// issued for (dropped, never migrated, on a URL change), and a rename never
// deletes the original credential unless its copy succeeded.
func TestMCPSaveServerOAuthCredentialBinding(t *testing.T) {
	const (
		urlA       = "https://mcp.example.com/mcp"
		urlB       = "https://other.example.com/mcp"
		testSecret = "client-secret-value"
	)
	tests := []struct {
		name         string
		env          map[string]string
		setupURL     string
		recordURL    string // raw URL whose normalized form the record is bound to
		setupSecret  string
		newName      string // "" keeps the original name "srv"
		newURL       string
		failSetFor   string // server name whose OAuth service rejects Set
		wantErr      bool
		wantTokenIn  []string
		wantNoToken  []string
		wantSecretIn []string
		wantNoSecret []string
	}{
		{
			name:         "url_change_drops_token_keeps_secret",
			setupURL:     urlA,
			recordURL:    urlA,
			setupSecret:  testSecret,
			newURL:       urlB,
			wantNoToken:  []string{"srv"},
			wantSecretIn: []string{"srv"},
		},
		{
			name:        "normalized_equivalent_url_keeps_token",
			setupURL:    urlA,
			recordURL:   urlA,
			newURL:      "HTTPS://mcp.example.com/mcp#section",
			wantTokenIn: []string{"srv"},
		},
		{
			name:         "rename_same_url_migrates_token_and_secret",
			setupURL:     urlA,
			recordURL:    urlA,
			setupSecret:  testSecret,
			newName:      "srv2",
			newURL:       urlA,
			wantTokenIn:  []string{"srv2"},
			wantNoToken:  []string{"srv"},
			wantSecretIn: []string{"srv2"},
			wantNoSecret: []string{"srv"},
		},
		{
			name:         "rename_and_url_change_does_not_migrate_token",
			setupURL:     urlA,
			recordURL:    urlA,
			setupSecret:  testSecret,
			newName:      "srv2",
			newURL:       urlB,
			wantNoToken:  []string{"srv", "srv2"},
			wantSecretIn: []string{"srv2"},
			wantNoSecret: []string{"srv"},
		},
		{
			name:        "rename_token_copy_failure_keeps_original",
			setupURL:    urlA,
			recordURL:   urlA,
			newName:     "srv2",
			newURL:      urlA,
			failSetFor:  "srv2",
			wantErr:     true,
			wantTokenIn: []string{"srv"},
			wantNoToken: []string{"srv2"},
		},
		{
			name:         "rename_secret_copy_failure_keeps_originals",
			setupURL:     urlA,
			recordURL:    urlA,
			setupSecret:  testSecret,
			newName:      "srv2",
			newURL:       urlA,
			failSetFor:   "srv2",
			wantErr:      true,
			wantTokenIn:  []string{"srv"},
			wantSecretIn: []string{"srv"},
			wantNoSecret: []string{"srv2"},
		},
		{
			name:        "env_expanded_url_matches_record",
			env:         map[string]string{"SAGITTARIUS_TEST_MCP_HOST": "mcp.example.com"},
			setupURL:    "https://${SAGITTARIUS_TEST_MCP_HOST}/mcp",
			recordURL:   urlA,
			newURL:      "https://${SAGITTARIUS_TEST_MCP_HOST}/mcp",
			wantTokenIn: []string{"srv"},
		},
		{
			name:        "env_expanded_url_change_drops_token",
			env:         map[string]string{"SAGITTARIUS_TEST_MCP_HOST": "other.example.com"},
			setupURL:    urlA,
			recordURL:   urlA,
			newURL:      "https://${SAGITTARIUS_TEST_MCP_HOST}/mcp",
			wantNoToken: []string{"srv"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			faults := &credFaults{}
			deps, _, _ := testMCPDialogDepsWithStores(t, faults.wrap)
			ctx := testContext(t)
			clientID := "cid"

			if err := deps.SaveServer(ctx, "", mcpdialog.ServerForm{
				Name:              "srv",
				Transport:         mcpdialog.TransportHTTP,
				URL:               tc.setupURL,
				OAuthClientID:     &clientID,
				OAuthClientSecret: tc.setupSecret,
			}, config.ScopeGlobal); err != nil {
				t.Fatalf("SaveServer(setup): %v", err)
			}
			if err := credentials.SetMCPServerOAuth(ctx, "srv", credentials.MCPOAuthRecord{
				ServerURL:   mustNormalizeEndpoint(t, tc.recordURL),
				TokenURL:    "https://auth.example.com/token",
				ClientID:    clientID,
				AccessToken: "at-original",
			}); err != nil {
				t.Fatalf("SetMCPServerOAuth(setup): %v", err)
			}
			if tc.failSetFor != "" {
				faults.failSetFor(credentials.MCPServerOAuthServiceName(tc.failSetFor))
			}

			newName := tc.newName
			if newName == "" {
				newName = "srv"
			}
			err := deps.SaveServer(ctx, "srv", mcpdialog.ServerForm{
				Name:      newName,
				Transport: mcpdialog.TransportHTTP,
				URL:       tc.newURL,
			}, config.ScopeGlobal)
			if tc.wantErr {
				if !errors.Is(err, errInjectedSet) {
					t.Fatalf("SaveServer error = %v, want wrapped injected failure", err)
				}
			} else if err != nil {
				t.Fatalf("SaveServer: %v", err)
			}

			for _, n := range tc.wantTokenIn {
				if !hasStoredOAuthToken(ctx, t, n) {
					t.Errorf("expected OAuth token stored under %q", n)
				}
			}
			for _, n := range tc.wantNoToken {
				if hasStoredOAuthToken(ctx, t, n) {
					t.Errorf("expected no OAuth token under %q", n)
				}
			}
			for _, n := range tc.wantSecretIn {
				if got := storedOAuthClientSecret(ctx, t, n); got != testSecret {
					t.Errorf("client secret under %q = %q, want %q", n, got, testSecret)
				}
			}
			for _, n := range tc.wantNoSecret {
				if got := storedOAuthClientSecret(ctx, t, n); got != "" {
					t.Errorf("client secret under %q = %q, want none", n, got)
				}
			}
		})
	}
}

// TestMCPListServersOAuthTokenRequiresMatchingURL checks the list only claims
// a sign-in when the stored record is bound to the configured endpoint, since
// the token source refuses to send a token minted for another URL.
func TestMCPListServersOAuthTokenRequiresMatchingURL(t *testing.T) {
	const configured = "https://mcp.example.com/mcp"
	tests := []struct {
		name      string
		recordURL string
		token     string
		want      bool
	}{
		{name: "matching_url", recordURL: configured, token: "at", want: true},
		{name: "normalized_match", recordURL: "HTTPS://mcp.example.com/mcp#x", token: "at", want: true},
		{name: "different_url", recordURL: "https://old.example.com/mcp", token: "at", want: false},
		{name: "empty_access_token", recordURL: configured, token: "", want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			deps, _, _ := testMCPDialogDeps(t)
			ctx := testContext(t)
			if err := deps.SaveServer(ctx, "", mcpdialog.ServerForm{
				Name:      "srv",
				Transport: mcpdialog.TransportHTTP,
				URL:       configured,
			}, config.ScopeGlobal); err != nil {
				t.Fatalf("SaveServer: %v", err)
			}
			// Written after the save so saveServer's mismatch cleanup cannot
			// remove it; this models a record left by an earlier config.
			if err := credentials.SetMCPServerOAuth(ctx, "srv", credentials.MCPOAuthRecord{
				ServerURL:    mustNormalizeEndpoint(t, tc.recordURL),
				TokenURL:     "https://auth.example.com/token",
				ClientID:     "cid",
				AccessToken:  tc.token,
				RefreshToken: "rt",
			}); err != nil {
				t.Fatalf("SetMCPServerOAuth: %v", err)
			}
			entries := deps.ListServers()
			if len(entries) != 1 {
				t.Fatalf("ListServers() = %+v, want one entry", entries)
			}
			if entries[0].HasOAuthToken != tc.want {
				t.Fatalf("HasOAuthToken = %v, want %v", entries[0].HasOAuthToken, tc.want)
			}
			endpoints := deps.(*mcpDialogDeps).MCPOAuthEndpoints()
			if got := HasMatchingMCPOAuthToken(ctx, "srv", endpoints["srv"]); got != tc.want {
				t.Fatalf("HasMatchingMCPOAuthToken = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestMCPOAuthEndpointAndIdentity(t *testing.T) {
	t.Parallel()
	env := []string{"MCP_HOST=mcp.example.com"}
	tests := []struct {
		name         string
		cfg          config.MCPServerConfig
		wantEndpoint string
		wantIdentity string
	}{
		{
			name:         "stdio_has_no_endpoint",
			cfg:          config.MCPServerConfig{Command: "demo-mcp"},
			wantEndpoint: "",
			wantIdentity: mcpdialog.TransportStdio,
		},
		{
			name:         "http_url_normalized",
			cfg:          config.MCPServerConfig{Type: "http", HTTPURL: "HTTPS://mcp.example.com/mcp#frag"},
			wantEndpoint: "https://mcp.example.com/mcp",
			wantIdentity: mcpdialog.TransportHTTP + "|https://mcp.example.com/mcp",
		},
		{
			name:         "env_placeholder_expanded",
			cfg:          config.MCPServerConfig{Type: "http", HTTPURL: "https://${MCP_HOST}/mcp"},
			wantEndpoint: "https://mcp.example.com/mcp",
			wantIdentity: mcpdialog.TransportHTTP + "|https://mcp.example.com/mcp",
		},
		{
			name:         "non_https_url_has_raw_identity",
			cfg:          config.MCPServerConfig{Type: "sse", URL: "http://remote.example.com/sse"},
			wantEndpoint: "",
			wantIdentity: mcpdialog.TransportSSE + "|http://remote.example.com/sse",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := mcpOAuthEndpoint(tc.cfg, env); got != tc.wantEndpoint {
				t.Errorf("mcpOAuthEndpoint = %q, want %q", got, tc.wantEndpoint)
			}
			if got := mcpEndpointIdentity(tc.cfg, env); got != tc.wantIdentity {
				t.Errorf("mcpEndpointIdentity = %q, want %q", got, tc.wantIdentity)
			}
		})
	}
}

// newFakeOAuthDiscoveryServer serves just enough RFC 9728 / RFC 8414
// metadata for StartFlow to register a pending flow. No token endpoint is
// needed: these tests only observe whether the pending flow gets cancelled.
func newFakeOAuthDiscoveryServer(t *testing.T) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	writeJSON := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(v); err != nil {
			t.Errorf("encode metadata: %v", err)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	})
	mux.HandleFunc("/.well-known/oauth-protected-resource/mcp", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{
			"resource":              srv.URL + "/mcp",
			"authorization_servers": []string{srv.URL},
		})
	})
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{
			"issuer":                           srv.URL,
			"authorization_endpoint":           srv.URL + "/oauth/authorize",
			"token_endpoint":                   srv.URL + "/oauth/token",
			"response_types_supported":         []string{"code"},
			"code_challenge_methods_supported": []string{"S256"},
		})
	})
	srv = httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// flowStillPendingWait bounds how long a test waits to decide a flow was NOT
// cancelled; a cancelled flow resolves immediately.
const flowStillPendingWait = 300 * time.Millisecond

// TestMCPOAuthStaleFlowsCancelled verifies operations that invalidate a
// pending sign-in's target (remove, logout, rename, URL or transport change)
// cancel it, so it cannot later persist a token for a server that no longer
// exists in that form, while unrelated edits leave the sign-in running.
func TestMCPOAuthStaleFlowsCancelled(t *testing.T) {
	type op func(ctx context.Context, deps mcpdialog.Deps, url string) error
	saveWith := func(name, transport, url, desc string) op {
		return func(ctx context.Context, deps mcpdialog.Deps, _ string) error {
			return deps.SaveServer(ctx, "srv", mcpdialog.ServerForm{
				Name:        name,
				Transport:   transport,
				URL:         url,
				Description: desc,
			}, config.ScopeGlobal)
		}
	}
	tests := []struct {
		name       string
		op         op
		wantCancel bool
	}{
		{
			name:       "remove_server",
			op:         func(ctx context.Context, deps mcpdialog.Deps, _ string) error { return deps.RemoveServer(ctx, "srv") },
			wantCancel: true,
		},
		{
			name:       "logout",
			op:         func(ctx context.Context, deps mcpdialog.Deps, _ string) error { return deps.LogoutOAuth(ctx, "srv") },
			wantCancel: true,
		},
		{
			name: "save_url_change",
			op: func(ctx context.Context, deps mcpdialog.Deps, url string) error {
				return saveWith("srv", mcpdialog.TransportHTTP, url+"/v2", "")(ctx, deps, url)
			},
			wantCancel: true,
		},
		{
			name: "save_rename",
			op: func(ctx context.Context, deps mcpdialog.Deps, url string) error {
				return saveWith("srv-renamed", mcpdialog.TransportHTTP, url, "")(ctx, deps, url)
			},
			wantCancel: true,
		},
		{
			name: "save_transport_change",
			op: func(ctx context.Context, deps mcpdialog.Deps, url string) error {
				return saveWith("srv", mcpdialog.TransportSSE, url, "")(ctx, deps, url)
			},
			wantCancel: true,
		},
		{
			name: "save_description_only_keeps_flow",
			op: func(ctx context.Context, deps mcpdialog.Deps, url string) error {
				return saveWith("srv", mcpdialog.TransportHTTP, url, "new description")(ctx, deps, url)
			},
			wantCancel: false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := newFakeOAuthDiscoveryServer(t)
			deps, _, _ := testMCPDialogDeps(t)
			ctx := testContext(t)
			endpoint := srv.URL + "/mcp"
			clientID := "pre-registered-client"
			if err := deps.SaveServer(ctx, "", mcpdialog.ServerForm{
				Name:          "srv",
				Transport:     mcpdialog.TransportHTTP,
				URL:           endpoint,
				OAuthClientID: &clientID,
			}, config.ScopeGlobal); err != nil {
				t.Fatalf("SaveServer(setup): %v", err)
			}
			start, err := deps.StartOAuth(ctx, "srv")
			if err != nil {
				t.Fatalf("StartOAuth: %v", err)
			}
			// Release the loopback listener if the op under test leaves the
			// flow pending.
			t.Cleanup(func() { deps.CancelOAuth(start.FlowID) })

			if err := tc.op(ctx, deps, endpoint); err != nil {
				t.Fatalf("op: %v", err)
			}

			waitCtx, cancel := context.WithTimeout(ctx, flowStillPendingWait)
			defer cancel()
			waitErr := deps.WaitOAuth(waitCtx, start.FlowID)
			pending := errors.Is(waitErr, context.DeadlineExceeded)
			if tc.wantCancel && (pending || waitErr == nil) {
				t.Fatalf("WaitOAuth = %v, want the pending flow cancelled", waitErr)
			}
			if !tc.wantCancel && !pending {
				t.Fatalf("WaitOAuth = %v, want the flow still pending", waitErr)
			}
		})
	}
}
