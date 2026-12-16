package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/credentials"
)

type fakeOAuthMCPServer struct {
	srv *httptest.Server

	mu                 sync.Mutex
	registeredClients  map[string][]string // client_id -> redirect_uris
	pendingCodes       map[string]issuedAuthCode
	validAccessTokens  map[string]bool
	validRefreshTokens map[string]string // refresh_token -> next_refresh_token
	rejectRefresh      bool

	dcrCalls     atomic.Int32
	tokenCalls   atomic.Int32
	refreshCalls atomic.Int32
	lastResource atomic.Value
}

type issuedAuthCode struct {
	clientID      string
	redirectURI   string
	codeChallenge string
	resource      string
}

func newFakeOAuthMCPServer(t *testing.T) *fakeOAuthMCPServer {
	t.Helper()

	mcpSrv := sdkmcp.NewServer(&sdkmcp.Implementation{Name: "clickup-mock", Version: "1.0.0"}, nil)
	mcpSrv.AddTool(&sdkmcp.Tool{
		Name:        "get_tasks",
		Description: "Fetch tasks",
		InputSchema: map[string]any{"type": "object"},
	}, func(_ context.Context, _ *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
		return &sdkmcp.CallToolResult{
			Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: "tasks-ok"}},
		}, nil
	})
	mcpHandler := sdkmcp.NewStreamableHTTPHandler(func(*http.Request) *sdkmcp.Server {
		return mcpSrv
	}, &sdkmcp.StreamableHTTPOptions{Stateless: true})

	f := &fakeOAuthMCPServer{
		registeredClients:  make(map[string][]string),
		pendingCodes:       make(map[string]issuedAuthCode),
		validAccessTokens:  make(map[string]bool),
		validRefreshTokens: make(map[string]string),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/oauth-protected-resource/mcp", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"resource":              f.srv.URL + "/mcp",
			"authorization_servers": []string{f.srv.URL},
			"scopes_supported":      []string{"read", "write"},
		})
	})
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// Intentionally omits jwks_uri and "refresh_token" in grant_types_supported,
		// matching ClickUp's live OAuth 2.1 metadata.
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                 f.srv.URL,
			"authorization_endpoint": f.srv.URL + "/oauth/authorize",
			"token_endpoint":         f.srv.URL + "/oauth/token",
			"registration_endpoint":  f.srv.URL + "/oauth/register",
			"response_types_supported": []string{
				"code",
			},
			"grant_types_supported": []string{
				"authorization_code",
				"urn:ietf:params:oauth:grant-type:jwt-bearer",
			},
			"code_challenge_methods_supported": []string{"S256"},
			"token_endpoint_auth_methods_supported": []string{
				"none",
				"client_secret_post",
			},
			"authorization_response_iss_parameter_supported": true,
			"client_id_metadata_document_supported":          true,
		})
	})
	mux.HandleFunc("/oauth/register", func(w http.ResponseWriter, r *http.Request) {
		f.dcrCalls.Add(1)
		var body struct {
			ClientName              string   `json:"client_name"`
			RedirectURIs            []string `json:"redirect_uris"`
			GrantTypes              []string `json:"grant_types"`
			TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		for _, gt := range body.GrantTypes {
			if gt == "refresh_token" {
				http.Error(w, "unsupported grant_type refresh_token", http.StatusBadRequest)
				return
			}
		}
		if body.TokenEndpointAuthMethod != "none" {
			http.Error(w, "expected public client auth method none", http.StatusBadRequest)
			return
		}
		cid := fmt.Sprintf("dcr-client-%d", f.dcrCalls.Load())
		f.mu.Lock()
		f.registeredClients[cid] = body.RedirectURIs
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"client_id":                  cid,
			"client_name":                body.ClientName,
			"redirect_uris":              body.RedirectURIs,
			"grant_types":                body.GrantTypes,
			"response_types":             []string{"code"},
			"token_endpoint_auth_method": "none",
		})
	})
	mux.HandleFunc("/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		grantType := r.FormValue("grant_type")
		switch grantType {
		case "authorization_code":
			f.tokenCalls.Add(1)
			code := r.FormValue("code")
			verifier := r.FormValue("code_verifier")
			f.mu.Lock()
			issued, ok := f.pendingCodes[code]
			delete(f.pendingCodes, code)
			f.mu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant"})
				return
			}
			sum := sha256.Sum256([]byte(verifier))
			gotChallenge := base64.RawURLEncoding.EncodeToString(sum[:])
			if gotChallenge != issued.codeChallenge {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant", "error_description": "pkce mismatch"})
				return
			}
			if r.FormValue("resource") != issued.resource {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_target"})
				return
			}
			at := fmt.Sprintf("at-%d", f.tokenCalls.Load())
			rt := fmt.Sprintf("rt-%d", f.tokenCalls.Load())
			f.mu.Lock()
			f.validAccessTokens[at] = true
			f.validRefreshTokens[rt] = rt + "-rotated"
			f.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  at,
				"token_type":    "Bearer",
				"refresh_token": rt,
				"expires_in":    3600,
			})
		case "refresh_token":
			f.refreshCalls.Add(1)
			f.lastResource.Store(r.FormValue("resource"))
			rt := r.FormValue("refresh_token")
			f.mu.Lock()
			reject := f.rejectRefresh
			nextRT, ok := f.validRefreshTokens[rt]
			if ok && !reject {
				delete(f.validRefreshTokens, rt)
				f.validRefreshTokens[nextRT] = nextRT + "-next"
			}
			f.mu.Unlock()
			if reject || !ok {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]string{
					"error":             "invalid_grant",
					"error_description": "refresh token revoked",
				})
				return
			}
			at := fmt.Sprintf("at-refreshed-%d", f.refreshCalls.Load())
			f.mu.Lock()
			f.validAccessTokens[at] = true
			f.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  at,
				"token_type":    "Bearer",
				"refresh_token": nextRT,
				"expires_in":    3600,
			})
		default:
			http.Error(w, "unsupported grant_type", http.StatusBadRequest)
		}
	})
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		tok := strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
		f.mu.Lock()
		valid := tok != "" && f.validAccessTokens[tok]
		f.mu.Unlock()
		if !valid {
			w.Header().Set(
				"WWW-Authenticate",
				fmt.Sprintf(`Bearer realm="MCP Server", error="invalid_token", resource_metadata="%s/.well-known/oauth-protected-resource/mcp"`, f.srv.URL),
			)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mcpHandler.ServeHTTP(w, r)
	})

	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeOAuthMCPServer) issueAuthorizationCode(t *testing.T, authURL string) (code, state, redirectURI string) {
	t.Helper()
	u, err := url.Parse(authURL)
	if err != nil {
		t.Fatalf("parse authURL: %v", err)
	}
	q := u.Query()
	if got := q.Get("code_challenge_method"); got != "S256" {
		t.Fatalf("code_challenge_method = %q, want S256", got)
	}
	challenge := q.Get("code_challenge")
	if challenge == "" {
		t.Fatal("missing PKCE code_challenge")
	}
	clientID := q.Get("client_id")
	redirectURI = q.Get("redirect_uri")
	state = q.Get("state")
	resource := q.Get("resource")
	code = "auth-code-" + state[:8]

	f.mu.Lock()
	f.pendingCodes[code] = issuedAuthCode{
		clientID:      clientID,
		redirectURI:   redirectURI,
		codeChallenge: challenge,
		resource:      resource,
	}
	f.mu.Unlock()
	return code, state, redirectURI
}

func TestMCPOAuthEndToEndLoopbackAndRefresh(t *testing.T) {
	t.Cleanup(credentials.LockTestGlobals())
	t.Setenv("SAGITTARIUS_HOME", t.TempDir())

	ctx := context.Background()
	fake := newFakeOAuthMCPServer(t)

	servers := map[string]config.MCPServerConfig{
		"clickup": {
			Type: "http",
			URL:  fake.srv.URL + "/mcp",
		},
	}
	mgr := NewManager(ManagerConfig{ClientName: "sagittarius-test", ClientVersion: "1.0.0"})
	t.Cleanup(func() { _ = mgr.Close() })

	// 1. Background Reload without a token enters ServerAuthRequired cleanly without opening a browser.
	if err := mgr.Reload(ctx, servers, false); err != nil {
		t.Fatalf("Reload() error = %v", err)
	}
	states := mgr.States()
	if len(states) != 1 || states[0].Status != ServerAuthRequired {
		t.Fatalf("States() = %+v, want status=%q", states, ServerAuthRequired)
	}

	// 2. Interactive StartFlow + loopback browser callback exchanges PKCE code, saves token, and reloads tools.
	flowMgr := NewOAuthFlowManager(nil)
	t.Cleanup(flowMgr.Close)

	start, err := flowMgr.StartFlow(ctx, FromSettings("clickup", servers["clickup"]), nil, func(rctx context.Context) error {
		return mgr.Reload(rctx, servers, false)
	})
	if err != nil {
		t.Fatalf("StartFlow() error = %v", err)
	}
	if !strings.HasPrefix(start.RedirectURL, "http://127.0.0.1:") {
		t.Fatalf("RedirectURL = %q, want loopback http://127.0.0.1:<port>/callback", start.RedirectURL)
	}

	code, state, redirectURI := fake.issueAuthorizationCode(t, start.AuthURL)
	cbURL := fmt.Sprintf("%s?code=%s&state=%s&iss=%s", redirectURI, url.QueryEscape(code), url.QueryEscape(state), url.QueryEscape(fake.srv.URL))

	resp, err := http.Get(cbURL)
	if err != nil {
		t.Fatalf("GET loopback callback: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("callback HTTP status = %d, want 200", resp.StatusCode)
	}

	waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := flowMgr.WaitFlow(waitCtx, start.FlowID); err != nil {
		t.Fatalf("WaitFlow() error = %v", err)
	}

	states = mgr.States()
	if len(states) != 1 || states[0].Status != ServerConnected || states[0].ToolCount != 1 {
		t.Fatalf("after OAuth States() = %+v, want connected with 1 tool", states)
	}
	tools := mgr.Tools()
	if len(tools) != 1 || tools[0].Name() != "mcp_clickup_get_tasks" {
		t.Fatalf("Tools() = %+v, want mcp_clickup_get_tasks", tools)
	}
	execRes, err := tools[0].Execute(ctx, map[string]any{})
	if err != nil || execRes["result"] != "tasks-ok" {
		t.Fatalf("Execute() = %v, err = %v, want tasks-ok", execRes, err)
	}

	// 3. Expire stored AccessToken -> Reload triggers singleflight refresh_token grant and persists rotated RefreshToken.
	rec, err := credentials.ResolveMCPServerOAuth(ctx, "clickup")
	if err != nil || rec == nil {
		t.Fatalf("ResolveMCPServerOAuth() = %+v, err = %v", rec, err)
	}
	origRT := rec.RefreshToken
	rec.Expiry = time.Now().UTC().Add(-5 * time.Minute)
	if err := credentials.SetMCPServerOAuth(ctx, "clickup", *rec); err != nil {
		t.Fatalf("SetMCPServerOAuth(expired) error = %v", err)
	}

	if err := mgr.Reload(ctx, servers, false); err != nil {
		t.Fatalf("Reload(expired token) error = %v", err)
	}
	if fake.refreshCalls.Load() != 1 {
		t.Fatalf("refreshCalls = %d, want 1", fake.refreshCalls.Load())
	}
	if gotRes, _ := fake.lastResource.Load().(string); gotRes != fake.srv.URL+"/mcp" {
		t.Fatalf("refresh resource param = %q, want %q", gotRes, fake.srv.URL+"/mcp")
	}
	rotated, err := credentials.ResolveMCPServerOAuth(ctx, "clickup")
	if err != nil || rotated == nil || rotated.RefreshToken == origRT {
		t.Fatalf("rotated record = %+v, want rotated refresh token != %q", rotated, origRT)
	}
	if st := mgr.States(); len(st) != 1 || st[0].Status != ServerConnected {
		t.Fatalf("after silent refresh States() = %+v, want connected", st)
	}

	// 4. Revoked refresh token transitions server back to ServerAuthRequired cleanly.
	rotated.Expiry = time.Now().UTC().Add(-5 * time.Minute)
	if err := credentials.SetMCPServerOAuth(ctx, "clickup", *rotated); err != nil {
		t.Fatalf("SetMCPServerOAuth(expired-2) error = %v", err)
	}
	fake.mu.Lock()
	fake.rejectRefresh = true
	fake.mu.Unlock()

	if err := mgr.Reload(ctx, servers, false); err != nil {
		t.Fatalf("Reload(revoked refresh) error = %v", err)
	}
	if st := mgr.States(); len(st) != 1 || st[0].Status != ServerAuthRequired {
		t.Fatalf("after revoked refresh States() = %+v, want auth_required", st)
	}

	// 5. Endpoint URL mismatch refuses to send stored token to a different server.
	otherSrv := newFakeOAuthMCPServer(t)
	// Restore a valid non-expired token bound to fake.srv.URL+"/mcp".
	validRec := *rotated
	validRec.AccessToken = "at-bound-to-first-server"
	validRec.Expiry = time.Now().UTC().Add(time.Hour)
	otherSrv.mu.Lock()
	otherSrv.validAccessTokens[validRec.AccessToken] = true // even if valid on otherSrv, client must NOT send it!
	otherSrv.mu.Unlock()
	if err := credentials.SetMCPServerOAuth(ctx, "clickup", validRec); err != nil {
		t.Fatalf("SetMCPServerOAuth(validRec) error = %v", err)
	}
	mismatchedServers := map[string]config.MCPServerConfig{
		"clickup": {
			Type: "http",
			URL:  otherSrv.srv.URL + "/mcp",
		},
	}
	if err := mgr.Reload(ctx, mismatchedServers, false); err != nil {
		t.Fatalf("Reload(mismatched URL) error = %v", err)
	}
	if st := mgr.States(); len(st) != 1 || st[0].Status != ServerAuthRequired {
		t.Fatalf("mismatched URL States() = %+v, want auth_required (token must not leak across endpoints)", st)
	}
}

func TestMCPOAuthManualPasteAndSecurityChecks(t *testing.T) {
	t.Cleanup(credentials.LockTestGlobals())
	t.Setenv("SAGITTARIUS_HOME", t.TempDir())

	ctx := context.Background()
	fake := newFakeOAuthMCPServer(t)
	cfg := ServerConfig{
		Name: "clickup",
		Type: "http",
		URL:  fake.srv.URL + "/mcp",
	}
	flowMgr := NewOAuthFlowManager(nil)
	t.Cleanup(flowMgr.Close)

	t.Run("tampered state rejected", func(t *testing.T) {
		start, err := flowMgr.StartFlow(ctx, cfg, nil, nil)
		if err != nil {
			t.Fatalf("StartFlow() error = %v", err)
		}
		code, _, redirectURI := fake.issueAuthorizationCode(t, start.AuthURL)
		badURL := fmt.Sprintf("%s?code=%s&state=wrong-state&iss=%s", redirectURI, code, url.QueryEscape(fake.srv.URL))
		err = flowMgr.CompleteFlow(ctx, start.FlowID, badURL)
		if err == nil || !strings.Contains(err.Error(), "state mismatch") {
			t.Fatalf("CompleteFlow(wrong state) = %v, want state mismatch", err)
		}
	})

	t.Run("RFC 9207 issuer mismatch and missing iss rejected", func(t *testing.T) {
		start, err := flowMgr.StartFlow(ctx, cfg, nil, nil)
		if err != nil {
			t.Fatalf("StartFlow() error = %v", err)
		}
		code, state, redirectURI := fake.issueAuthorizationCode(t, start.AuthURL)
		evilURL := fmt.Sprintf("%s?code=%s&state=%s&iss=%s", redirectURI, code, state, url.QueryEscape("https://evil.example.com"))
		err = flowMgr.CompleteFlow(ctx, start.FlowID, evilURL)
		if err == nil || !strings.Contains(err.Error(), "issuer mismatch") {
			t.Fatalf("CompleteFlow(evil iss) = %v, want issuer mismatch", err)
		}

		start2, err := flowMgr.StartFlow(ctx, cfg, nil, nil)
		if err != nil {
			t.Fatalf("StartFlow(2) error = %v", err)
		}
		code2, state2, redirectURI2 := fake.issueAuthorizationCode(t, start2.AuthURL)
		missingIssURL := fmt.Sprintf("%s?code=%s&state=%s", redirectURI2, code2, state2)
		err = flowMgr.CompleteFlow(ctx, start2.FlowID, missingIssURL)
		if err == nil || !strings.Contains(err.Error(), "missing required issuer") {
			t.Fatalf("CompleteFlow(missing iss) = %v, want missing required issuer", err)
		}
	})

	t.Run("manual CompleteFlow succeeds for SSH and prevents double exchange", func(t *testing.T) {
		beforeTokenCalls := fake.tokenCalls.Load()
		start, err := flowMgr.StartFlow(ctx, cfg, nil, nil)
		if err != nil {
			t.Fatalf("StartFlow() error = %v", err)
		}
		code, state, redirectURI := fake.issueAuthorizationCode(t, start.AuthURL)
		goodURL := fmt.Sprintf("%s?code=%s&state=%s&iss=%s", redirectURI, url.QueryEscape(code), url.QueryEscape(state), url.QueryEscape(fake.srv.URL))

		if err := flowMgr.CompleteFlow(ctx, start.FlowID, goodURL); err != nil {
			t.Fatalf("CompleteFlow() error = %v", err)
		}
		// A second CompleteFlow or slightly delayed WaitFlow returns nil without re-exchanging the code.
		if err := flowMgr.CompleteFlow(ctx, start.FlowID, goodURL); err != nil {
			t.Fatalf("duplicate CompleteFlow() error = %v, want idempotent nil", err)
		}
		if err := flowMgr.WaitFlow(ctx, start.FlowID); err != nil {
			t.Fatalf("delayed WaitFlow() error = %v, want nil", err)
		}
		if got := fake.tokenCalls.Load() - beforeTokenCalls; got != 1 {
			t.Fatalf("tokenCalls delta = %d, want 1", got)
		}
		rec, err := credentials.ResolveMCPServerOAuth(ctx, "clickup")
		if err != nil || rec == nil || rec.AccessToken == "" {
			t.Fatalf("ResolveMCPServerOAuth() = %+v, err = %v", rec, err)
		}
	})

	t.Run("non-scope 403 does not masquerade as auth_required", func(t *testing.T) {
		h := &silentOAuthHandler{serverName: "clickup", serverURL: fake.srv.URL + "/mcp"}
		err := h.Authorize(ctx, nil, &http.Response{
			StatusCode: http.StatusForbidden,
			Header:     http.Header{},
			Body:       http.NoBody,
		})
		if errors.Is(err, ErrOAuthAuthorizationRequired) {
			t.Fatalf("plain 403 should not wrap ErrOAuthAuthorizationRequired: %v", err)
		}
	})
}
