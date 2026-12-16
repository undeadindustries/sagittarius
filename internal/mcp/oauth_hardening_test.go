package mcp

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"golang.org/x/oauth2"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/credentials"
)

// headerRecorder is an httptest server that records the headers of the last
// request it received.
type headerRecorder struct {
	srv  *httptest.Server
	mu   sync.Mutex
	last http.Header
}

func newHeaderRecorder(t *testing.T) *headerRecorder {
	t.Helper()
	h := &headerRecorder{}
	h.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		h.last = r.Header.Clone()
		h.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(h.srv.Close)
	return h
}

func (h *headerRecorder) lastHeader() http.Header {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.last
}

func TestOriginHeaderRoundTripperScopesHeaders(t *testing.T) {
	mcpOrigin := newHeaderRecorder(t)
	otherOrigin := newHeaderRecorder(t)
	headers := map[string]string{"Authorization": "Bearer configured", "X-Api-Key": "k"}
	client := &http.Client{Transport: newOriginHeaderRoundTripper(http.DefaultTransport, headers, mcpOrigin.srv.URL+"/mcp")}

	tests := []struct {
		name     string
		target   *headerRecorder
		path     string
		wantSent bool
	}{
		{name: "same origin receives configured headers", target: mcpOrigin, path: "/.well-known/oauth-protected-resource/mcp", wantSent: true},
		{name: "authorization server on other origin receives none", target: otherOrigin, path: "/oauth/token", wantSent: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := client.Get(tc.target.srv.URL + tc.path)
			if err != nil {
				t.Fatalf("GET: %v", err)
			}
			_ = resp.Body.Close()
			got := tc.target.lastHeader()
			if gotAuth := got.Get("Authorization") != ""; gotAuth != tc.wantSent {
				t.Fatalf("Authorization sent = %v, want %v (header %q)", gotAuth, tc.wantSent, got.Get("Authorization"))
			}
			if gotKey := got.Get("X-Api-Key") != ""; gotKey != tc.wantSent {
				t.Fatalf("X-Api-Key sent = %v, want %v", gotKey, tc.wantSent)
			}
		})
	}
}

func TestURLOriginCanonicalization(t *testing.T) {
	tests := []struct {
		name      string
		a, b      string
		wantEqual bool
	}{
		{name: "default https port and case", a: "https://Example.com/mcp", b: "https://example.com:443/token", wantEqual: true},
		{name: "default http port", a: "http://127.0.0.1/mcp", b: "http://127.0.0.1:80/x", wantEqual: true},
		{name: "different port", a: "https://example.com/mcp", b: "https://example.com:8443/mcp", wantEqual: false},
		{name: "different scheme", a: "https://example.com/mcp", b: "http://example.com/mcp", wantEqual: false},
		{name: "different host", a: "https://example.com/mcp", b: "https://auth.example.com/mcp", wantEqual: false},
		{name: "non-http scheme never matches", a: "ftp://example.com/", b: "ftp://example.com/", wantEqual: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			oa, ob := endpointOrigin(tc.a), endpointOrigin(tc.b)
			got := oa != "" && oa == ob
			if got != tc.wantEqual {
				t.Fatalf("origin(%q)=%q origin(%q)=%q equal=%v, want %v", tc.a, oa, tc.b, ob, got, tc.wantEqual)
			}
		})
	}
}

func TestOAuthRoundTripperNeverSendsBearerCrossOrigin(t *testing.T) {
	t.Cleanup(credentials.LockTestGlobals())
	t.Setenv("SAGITTARIUS_HOME", t.TempDir())
	ctx := context.Background()

	mcpOrigin := newHeaderRecorder(t)
	otherOrigin := newHeaderRecorder(t)
	serverURL, err := normalizeEndpointURL(mcpOrigin.srv.URL + "/sse")
	if err != nil {
		t.Fatalf("normalizeEndpointURL: %v", err)
	}
	if err := credentials.SetMCPServerOAuth(ctx, "srv", credentials.MCPOAuthRecord{
		ServerURL:   serverURL,
		AccessToken: "stored-at",
		Expiry:      time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatalf("SetMCPServerOAuth: %v", err)
	}
	rt := oauthRoundTripper{
		base:    http.DefaultTransport,
		handler: &silentOAuthHandler{serverName: "srv", serverURL: serverURL, httpClient: &http.Client{}},
	}
	client := &http.Client{Transport: rt}

	tests := []struct {
		name       string
		target     *headerRecorder
		wantBearer string
	}{
		{name: "same origin gets stored bearer", target: mcpOrigin, wantBearer: "Bearer stored-at"},
		{name: "announced endpoint on other origin gets nothing", target: otherOrigin, wantBearer: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := client.Get(tc.target.srv.URL + "/message")
			if err != nil {
				t.Fatalf("GET: %v", err)
			}
			_ = resp.Body.Close()
			if got := tc.target.lastHeader().Get("Authorization"); got != tc.wantBearer {
				t.Fatalf("Authorization = %q, want %q", got, tc.wantBearer)
			}
		})
	}
}

func TestSilentOAuthHandlerSharesOneRefresh(t *testing.T) {
	t.Cleanup(credentials.LockTestGlobals())
	t.Setenv("SAGITTARIUS_HOME", t.TempDir())
	ctx := context.Background()
	fake := newFakeOAuthMCPServer(t)
	serverURL, err := normalizeEndpointURL(fake.srv.URL + "/mcp")
	if err != nil {
		t.Fatalf("normalizeEndpointURL: %v", err)
	}

	t.Run("no stored record yields nil source", func(t *testing.T) {
		h := &silentOAuthHandler{serverName: "clickup", serverURL: serverURL, httpClient: &http.Client{}}
		ts, err := h.TokenSource(ctx)
		if err != nil || ts != nil {
			t.Fatalf("TokenSource() = %v, %v; want nil, nil", ts, err)
		}
	})

	t.Run("concurrent expired-token requests refresh exactly once", func(t *testing.T) {
		fake.mu.Lock()
		fake.validRefreshTokens["rt-seed"] = "rt-seed-rotated"
		fake.mu.Unlock()
		if err := credentials.SetMCPServerOAuth(ctx, "clickup", credentials.MCPOAuthRecord{
			ServerURL:    serverURL,
			Resource:     serverURL,
			TokenURL:     fake.srv.URL + "/oauth/token",
			ClientID:     "client-1",
			AccessToken:  "at-expired",
			RefreshToken: "rt-seed",
			Expiry:       time.Now().Add(-time.Hour),
		}); err != nil {
			t.Fatalf("SetMCPServerOAuth: %v", err)
		}
		h := &silentOAuthHandler{serverName: "clickup", serverURL: serverURL, httpClient: &http.Client{}}

		const workers = 16
		var (
			wg     sync.WaitGroup
			start  = make(chan struct{})
			tokens = make([]string, workers)
			errs   = make([]error, workers)
		)
		for i := range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				ts, err := h.TokenSource(ctx)
				if err != nil {
					errs[i] = err
					return
				}
				if ts == nil {
					errs[i] = errors.New("nil token source")
					return
				}
				tok, err := ts.Token()
				if err != nil {
					errs[i] = err
					return
				}
				tokens[i] = tok.AccessToken
			}()
		}
		close(start)
		wg.Wait()

		for i, err := range errs {
			if err != nil {
				t.Fatalf("worker %d: %v", i, err)
			}
		}
		for i, tok := range tokens {
			if tok != tokens[0] || !strings.HasPrefix(tok, "at-refreshed-") {
				t.Fatalf("worker %d token = %q, want shared refreshed token %q", i, tok, tokens[0])
			}
		}
		if got := fake.refreshCalls.Load(); got != 1 {
			t.Fatalf("refreshCalls = %d, want 1", got)
		}
		ts1, _ := h.TokenSource(ctx)
		ts2, _ := h.TokenSource(ctx)
		if ts1 != ts2 {
			t.Fatal("TokenSource() returned different sources; want memoized source")
		}
	})
}

// freeLoopbackPort reserves and releases an IPv4 loopback port for tests that
// need a fixed oauth.redirectPort.
func freeLoopbackPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	if err := ln.Close(); err != nil {
		t.Fatalf("close probe listener: %v", err)
	}
	return port
}

func getStatus(t *testing.T, rawURL string) int {
	t.Helper()
	resp, err := http.Get(rawURL)
	if err != nil {
		t.Fatalf("GET %s: %v", rawURL, err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

func TestOAuthFlowFixedRedirectPortResignIn(t *testing.T) {
	t.Cleanup(credentials.LockTestGlobals())
	t.Setenv("SAGITTARIUS_HOME", t.TempDir())
	ctx := context.Background()
	fake := newFakeOAuthMCPServer(t)
	port := freeLoopbackPort(t)
	cfg := ServerConfig{
		Name:  "clickup",
		Type:  "http",
		URL:   fake.srv.URL + "/mcp",
		OAuth: &config.MCPOAuthConfig{RedirectPort: port},
	}
	wantRedirect := "http://127.0.0.1:" + strconv.Itoa(port) + "/callback"

	t.Run("restart while pending supersedes and rebinds the same port", func(t *testing.T) {
		flowMgr := NewOAuthFlowManager(nil)
		t.Cleanup(flowMgr.Close)

		first, err := flowMgr.StartFlow(ctx, cfg, nil, nil)
		if err != nil {
			t.Fatalf("StartFlow(1): %v", err)
		}
		second, err := flowMgr.StartFlow(ctx, cfg, nil, nil)
		if err != nil {
			t.Fatalf("StartFlow(2) on fixed port: %v", err)
		}
		if second.RedirectURL != wantRedirect {
			t.Fatalf("RedirectURL = %q, want %q", second.RedirectURL, wantRedirect)
		}
		if err := flowMgr.WaitFlow(ctx, first.FlowID); err == nil {
			t.Fatal("WaitFlow(first) = nil, want superseded/unknown flow error")
		}

		// The superseded flow's state must not complete the new flow.
		code1, state1, _ := fake.issueAuthorizationCode(t, first.AuthURL)
		stale := fmt.Sprintf("%s?code=%s&state=%s&iss=%s", wantRedirect, url.QueryEscape(code1), url.QueryEscape(state1), url.QueryEscape(fake.srv.URL))
		if got := getStatus(t, stale); got != http.StatusBadRequest {
			t.Fatalf("stale-state callback status = %d, want 400", got)
		}

		code, state, _ := fake.issueAuthorizationCode(t, second.AuthURL)
		good := fmt.Sprintf("%s?code=%s&state=%s&iss=%s", wantRedirect, url.QueryEscape(code), url.QueryEscape(state), url.QueryEscape(fake.srv.URL))
		if got := getStatus(t, good); got != http.StatusOK {
			t.Fatalf("callback status = %d, want 200", got)
		}
		waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if err := flowMgr.WaitFlow(waitCtx, second.FlowID); err != nil {
			t.Fatalf("WaitFlow(second): %v", err)
		}
	})

	t.Run("cancel then restart rebinds the same port", func(t *testing.T) {
		flowMgr := NewOAuthFlowManager(nil)
		t.Cleanup(flowMgr.Close)
		for i := range 3 {
			start, err := flowMgr.StartFlow(ctx, cfg, nil, nil)
			if err != nil {
				t.Fatalf("StartFlow(%d) on fixed port: %v", i, err)
			}
			flowMgr.CancelFlow(start.FlowID)
		}
	})

	t.Run("completed flow releases the port synchronously", func(t *testing.T) {
		flowMgr := NewOAuthFlowManager(nil)
		t.Cleanup(flowMgr.Close)
		start, err := flowMgr.StartFlow(ctx, cfg, nil, nil)
		if err != nil {
			t.Fatalf("StartFlow: %v", err)
		}
		code, state, _ := fake.issueAuthorizationCode(t, start.AuthURL)
		good := fmt.Sprintf("%s?code=%s&state=%s&iss=%s", wantRedirect, url.QueryEscape(code), url.QueryEscape(state), url.QueryEscape(fake.srv.URL))
		if err := flowMgr.CompleteFlow(ctx, start.FlowID, good); err != nil {
			t.Fatalf("CompleteFlow: %v", err)
		}
		if _, err := flowMgr.StartFlow(ctx, cfg, nil, nil); err != nil {
			t.Fatalf("StartFlow after completion on fixed port: %v", err)
		}
	})
}

func TestOAuthStrayCallbacksDoNotEndFlow(t *testing.T) {
	t.Cleanup(credentials.LockTestGlobals())
	t.Setenv("SAGITTARIUS_HOME", t.TempDir())
	ctx := context.Background()
	fake := newFakeOAuthMCPServer(t)
	cfg := ServerConfig{Name: "clickup", Type: "http", URL: fake.srv.URL + "/mcp"}
	flowMgr := NewOAuthFlowManager(nil)
	t.Cleanup(flowMgr.Close)

	start, err := flowMgr.StartFlow(ctx, cfg, nil, nil)
	if err != nil {
		t.Fatalf("StartFlow: %v", err)
	}
	code, state, redirectURI := fake.issueAuthorizationCode(t, start.AuthURL)
	iss := url.QueryEscape(fake.srv.URL)

	strays := []struct {
		name  string
		query string
	}{
		{name: "no parameters (favicon-style probe)", query: ""},
		{name: "state only", query: "?state=" + url.QueryEscape(state)},
		{name: "wrong state with code", query: "?code=x&state=wrong&iss=" + iss},
		{name: "forged error with wrong state", query: "?error=access_denied&state=wrong"},
		{name: "forged error without state", query: "?error=access_denied"},
	}
	for _, tc := range strays {
		t.Run("loopback "+tc.name, func(t *testing.T) {
			if got := getStatus(t, redirectURI+tc.query); got != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400", got)
			}
			if flow := flowMgr.lookupFlow(start.FlowID); flow == nil || flow.isDone() {
				t.Fatal("stray callback finished the flow")
			}
		})
	}

	t.Run("manual paste with wrong state leaves flow pending", func(t *testing.T) {
		bad := fmt.Sprintf("%s?code=%s&state=wrong&iss=%s", redirectURI, url.QueryEscape(code), iss)
		err := flowMgr.CompleteFlow(ctx, start.FlowID, bad)
		if !errors.Is(err, errOAuthCallbackStateMismatch) {
			t.Fatalf("CompleteFlow(wrong state) = %v, want state mismatch", err)
		}
		if flow := flowMgr.lookupFlow(start.FlowID); flow == nil || flow.isDone() {
			t.Fatal("wrong-state paste finished the flow")
		}
	})

	t.Run("genuine callback still succeeds", func(t *testing.T) {
		good := fmt.Sprintf("%s?code=%s&state=%s&iss=%s", redirectURI, url.QueryEscape(code), url.QueryEscape(state), iss)
		if got := getStatus(t, good); got != http.StatusOK {
			t.Fatalf("status = %d, want 200", got)
		}
		waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if err := flowMgr.WaitFlow(waitCtx, start.FlowID); err != nil {
			t.Fatalf("WaitFlow: %v", err)
		}
	})
}

func TestParseCallbackInputRequiresResult(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		wantErr bool
	}{
		{name: "empty", raw: "  ", wantErr: true},
		{name: "full URL without code or error", raw: "http://127.0.0.1:1234/callback?state=abc", wantErr: true},
		{name: "authorization URL pasted by mistake", raw: "https://auth.example.com/authorize?client_id=x&state=abc", wantErr: true},
		{name: "full URL with code", raw: "http://127.0.0.1:1234/callback?code=c&state=abc", wantErr: false},
		{name: "full URL with error", raw: "https://127.0.0.1/callback?error=access_denied&state=abc", wantErr: false},
		{name: "raw query with error", raw: "?error=access_denied&state=abc", wantErr: false},
		{name: "raw query with code", raw: "code=c&state=abc", wantErr: false},
		{name: "raw query with neither", raw: "state=abc", wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseCallbackInput(tc.raw)
			if (err != nil) != tc.wantErr {
				t.Fatalf("parseCallbackInput(%q) err = %v, wantErr %v", tc.raw, err, tc.wantErr)
			}
		})
	}
}

func TestClientAuthStyleDefaults(t *testing.T) {
	t.Run("selectClientAuthStyle", func(t *testing.T) {
		tests := []struct {
			name      string
			supported []string
			want      oauth2.AuthStyle
		}{
			{name: "omitted metadata defaults to basic", supported: nil, want: oauth2.AuthStyleInHeader},
			{name: "basic only", supported: []string{"client_secret_basic"}, want: oauth2.AuthStyleInHeader},
			{name: "post advertised", supported: []string{"none", "client_secret_post"}, want: oauth2.AuthStyleInParams},
			{name: "only none advertised still uses basic for a secret", supported: []string{"none"}, want: oauth2.AuthStyleInHeader},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				if got := selectClientAuthStyle(tc.supported); got != tc.want {
					t.Fatalf("selectClientAuthStyle(%v) = %v, want %v", tc.supported, got, tc.want)
				}
			})
		}
	})

	t.Run("effectiveAuthStyle", func(t *testing.T) {
		tests := []struct {
			name   string
			style  oauth2.AuthStyle
			secret string
			want   oauth2.AuthStyle
		}{
			{name: "autodetect with secret becomes basic", style: oauth2.AuthStyleAutoDetect, secret: "s", want: oauth2.AuthStyleInHeader},
			{name: "autodetect public client unchanged", style: oauth2.AuthStyleAutoDetect, secret: "", want: oauth2.AuthStyleAutoDetect},
			{name: "explicit params kept", style: oauth2.AuthStyleInParams, secret: "s", want: oauth2.AuthStyleInParams},
			{name: "explicit header kept", style: oauth2.AuthStyleInHeader, secret: "s", want: oauth2.AuthStyleInHeader},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				if got := effectiveAuthStyle(tc.style, tc.secret); got != tc.want {
					t.Fatalf("effectiveAuthStyle(%v, %q) = %v, want %v", tc.style, tc.secret, got, tc.want)
				}
			})
		}
	})
}

func TestRefreshOAuthRecordClientAuthentication(t *testing.T) {
	type seen struct {
		basicUser, basicPass string
		hasBasic             bool
		formID, formSecret   string
	}
	var (
		mu   sync.Mutex
		last seen
	)
	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var s seen
		s.basicUser, s.basicPass, s.hasBasic = r.BasicAuth()
		s.formID = r.PostForm.Get("client_id")
		s.formSecret = r.PostForm.Get("client_secret")
		mu.Lock()
		last = s
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"access_token":"new-at","token_type":"Bearer","expires_in":3600}`)
	}))
	t.Cleanup(tokenSrv.Close)

	const secret = "s3cr+t/=&"
	tests := []struct {
		name      string
		style     oauth2.AuthStyle
		secret    string
		wantBasic bool
	}{
		{name: "autodetect confidential client uses basic", style: oauth2.AuthStyleAutoDetect, secret: secret, wantBasic: true},
		{name: "explicit basic", style: oauth2.AuthStyleInHeader, secret: secret, wantBasic: true},
		{name: "explicit post", style: oauth2.AuthStyleInParams, secret: secret, wantBasic: false},
		{name: "public client sends client_id in form", style: oauth2.AuthStyleAutoDetect, secret: "", wantBasic: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := credentials.MCPOAuthRecord{
				TokenURL:     tokenSrv.URL,
				ClientID:     "client id",
				ClientSecret: tc.secret,
				AuthStyle:    int(tc.style),
				RefreshToken: "rt",
			}
			updated, err := refreshOAuthRecord(context.Background(), tokenSrv.Client(), rec)
			if err != nil {
				t.Fatalf("refreshOAuthRecord: %v", err)
			}
			if updated.AccessToken != "new-at" {
				t.Fatalf("AccessToken = %q, want new-at", updated.AccessToken)
			}
			mu.Lock()
			got := last
			mu.Unlock()
			if got.hasBasic != tc.wantBasic {
				t.Fatalf("basic auth present = %v, want %v", got.hasBasic, tc.wantBasic)
			}
			if tc.wantBasic {
				user, _ := url.QueryUnescape(got.basicUser)
				pass, _ := url.QueryUnescape(got.basicPass)
				if user != rec.ClientID || pass != tc.secret {
					t.Fatalf("basic credentials = %q/%q, want %q/%q", user, pass, rec.ClientID, tc.secret)
				}
				if got.formSecret != "" || got.formID != "" {
					t.Fatalf("form carried client credentials alongside basic auth: id=%q secret=%q", got.formID, got.formSecret)
				}
				return
			}
			if got.formID != rec.ClientID || got.formSecret != tc.secret {
				t.Fatalf("form credentials = %q/%q, want %q/%q", got.formID, got.formSecret, rec.ClientID, tc.secret)
			}
		})
	}
}

// failingStore simulates a keychain/file backend that cannot be read.
type failingStore struct{ err error }

func (f failingStore) Get(context.Context, string) (string, error) { return "", f.err }
func (f failingStore) Set(context.Context, string, string) error   { return f.err }
func (f failingStore) Delete(context.Context, string) error        { return f.err }
func (f failingStore) Available(context.Context) bool              { return true }

func TestResolveOAuthClientPropagatesSecretStoreError(t *testing.T) {
	t.Cleanup(credentials.LockTestGlobals())
	t.Setenv("SAGITTARIUS_HOME", t.TempDir())
	t.Cleanup(credentials.ResetForTesting)

	storeErr := errors.New("keychain locked")
	cfg := ServerConfig{Name: "corp", OAuth: &config.MCPOAuthConfig{ClientID: "preregistered"}}
	asm := &oauthex.AuthServerMeta{TokenEndpointAuthMethodsSupported: []string{"client_secret_basic"}}

	t.Run("store error is returned, not treated as public client", func(t *testing.T) {
		credentials.SetActiveBackendForTesting(func(context.Context, string) credentials.Store {
			return failingStore{err: storeErr}
		})
		t.Cleanup(credentials.ResetForTesting)
		_, _, _, err := resolveOAuthClient(context.Background(), http.DefaultClient, cfg, asm, "http://127.0.0.1:1/callback")
		if !errors.Is(err, storeErr) {
			t.Fatalf("resolveOAuthClient() err = %v, want wrapped %v", err, storeErr)
		}
	})

	t.Run("missing secret is a public client", func(t *testing.T) {
		credentials.ResetForTesting()
		id, secret, style, err := resolveOAuthClient(context.Background(), http.DefaultClient, cfg, asm, "http://127.0.0.1:1/callback")
		if err != nil {
			t.Fatalf("resolveOAuthClient(): %v", err)
		}
		if id != "preregistered" || secret != "" || style != oauth2.AuthStyleInParams {
			t.Fatalf("resolveOAuthClient() = %q, %q, %v; want preregistered public client", id, secret, style)
		}
	})
}

// probeServer counts probe methods and answers each method with a scripted
// behavior.
type probeServer struct {
	srv          *httptest.Server
	posts, gets  atomic.Int32
	challengeHdr string
}

type probeBehavior int

const (
	probeChallenge probeBehavior = iota // 401 with WWW-Authenticate
	probeBare401                        // 401 without challenge
	probe405
	probe404
	probeStream // 200 text/event-stream that never ends
)

func newProbeServer(t *testing.T, onPost, onGet probeBehavior) *probeServer {
	t.Helper()
	p := &probeServer{}
	respond := func(w http.ResponseWriter, r *http.Request, b probeBehavior) {
		switch b {
		case probeChallenge:
			w.Header().Set("WWW-Authenticate", p.challengeHdr)
			w.WriteHeader(http.StatusUnauthorized)
		case probeBare401:
			w.WriteHeader(http.StatusUnauthorized)
		case probe405:
			w.WriteHeader(http.StatusMethodNotAllowed)
		case probe404:
			w.WriteHeader(http.StatusNotFound)
		case probeStream:
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			select {
			case <-r.Context().Done():
			case <-time.After(10 * time.Second):
			}
		}
	}
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost:
			p.posts.Add(1)
			respond(w, r, onPost)
		case http.MethodGet:
			p.gets.Add(1)
			respond(w, r, onGet)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	p.challengeHdr = fmt.Sprintf(`Bearer resource_metadata="%s/.well-known/oauth-protected-resource"`, p.srv.URL)
	t.Cleanup(p.srv.Close)
	return p
}

func TestProbeWWWAuthenticateTransportAware(t *testing.T) {
	tests := []struct {
		name          string
		transport     string
		path          string
		onPost, onGet probeBehavior
		wantChallenge bool
		wantPosts     int32
		wantGets      int32
	}{
		{name: "sse probes with GET only", transport: "sse", path: "/sse", onPost: probe404, onGet: probeChallenge, wantChallenge: true, wantPosts: 0, wantGets: 1},
		{name: "untyped /sse URL probes with GET only", transport: "", path: "/sse", onPost: probe404, onGet: probeChallenge, wantChallenge: true, wantPosts: 0, wantGets: 1},
		{name: "sse open stream does not hang", transport: "sse", path: "/sse", onPost: probe404, onGet: probeStream, wantChallenge: false, wantPosts: 0, wantGets: 1},
		{name: "http POST challenge skips GET", transport: "http", path: "/mcp", onPost: probeChallenge, onGet: probeChallenge, wantChallenge: true, wantPosts: 1, wantGets: 0},
		{name: "http 405 falls back to GET", transport: "http", path: "/mcp", onPost: probe405, onGet: probeChallenge, wantChallenge: true, wantPosts: 1, wantGets: 1},
		{name: "http 404 falls back to GET", transport: "http", path: "/mcp", onPost: probe404, onGet: probeChallenge, wantChallenge: true, wantPosts: 1, wantGets: 1},
		{name: "http bare 401 falls back to GET", transport: "http", path: "/mcp", onPost: probeBare401, onGet: probeChallenge, wantChallenge: true, wantPosts: 1, wantGets: 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := newProbeServer(t, tc.onPost, tc.onGet)
			began := time.Now()
			challenges := probeWWWAuthenticate(context.Background(), &http.Client{}, p.srv.URL+tc.path, tc.transport)
			if elapsed := time.Since(began); elapsed > 3*time.Second {
				t.Fatalf("probe took %v; GET probe must not drain an event stream", elapsed)
			}
			if got := len(challenges) > 0; got != tc.wantChallenge {
				t.Fatalf("challenge found = %v, want %v (%+v)", got, tc.wantChallenge, challenges)
			}
			if got := p.posts.Load(); got != tc.wantPosts {
				t.Fatalf("POST probes = %d, want %d", got, tc.wantPosts)
			}
			if got := p.gets.Load(); got != tc.wantGets {
				t.Fatalf("GET probes = %d, want %d", got, tc.wantGets)
			}
		})
	}
}
