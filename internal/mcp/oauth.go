package mcp

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
	"uuid"

	sdkauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"golang.org/x/oauth2"
	"golang.org/x/sync/singleflight"

	"github.com/undeadindustries/sagittarius/internal/credentials"
)

const (
	oauthMetadataTimeout  = 20 * time.Second
	oauthFlowTTL          = 5 * time.Minute
	oauthCompletedFlowTTL = 30 * time.Second
	maxActiveOAuthFlows   = 8
	tokenExpirySkew       = 30 * time.Second
	oauthProbeTimeout     = 10 * time.Second
	// probeDrainLimit bounds how much of a non-streaming probe response is
	// read so the connection can be reused without trusting the server.
	probeDrainLimit = 16 << 10
)

// errOAuthFlowSuperseded finishes a pending flow replaced by a newer sign-in
// attempt for the same server.
var errOAuthFlowSuperseded = errors.New("superseded by newer OAuth sign-in attempt")

// ErrOAuthAuthorizationRequired indicates an HTTP or SSE MCP server requires
// interactive OAuth 2.1 sign-in (or re-authentication after token expiry/revocation).
var ErrOAuthAuthorizationRequired = errors.New("mcp oauth sign-in required")

// OAuthFlowStart describes an initiated interactive OAuth 2.1 authorization flow.
type OAuthFlowStart struct {
	FlowID      string    `json:"flowId"`
	ServerName  string    `json:"serverName"`
	AuthURL     string    `json:"authUrl"`
	RedirectURL string    `json:"redirectUrl"`
	ExpiresAt   time.Time `json:"expiresAt"`
}

// NormalizeEndpointURL returns the canonical form of an MCP endpoint URL used
// to bind stored OAuth records to a server. Callers outside this package use
// it to decide whether a stored token still belongs to a (possibly edited)
// server URL, so the comparison rules live in exactly one place.
func NormalizeEndpointURL(raw string) (string, error) {
	return normalizeEndpointURL(raw)
}

func normalizeEndpointURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("empty MCP endpoint URL")
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("invalid MCP endpoint URL %q", trimmed)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && (scheme != "http" || !isLoopbackHost(u.Hostname())) {
		return "", fmt.Errorf("MCP OAuth requires an https:// endpoint (or loopback http://), got %q", trimmed)
	}
	u.Scheme = scheme
	u.Fragment = ""
	return u.String(), nil
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// silentOAuthHandler supplies persisted OAuth tokens on Streamable HTTP
// connections and surfaces 401 / insufficient_scope responses as
// ErrOAuthAuthorizationRequired without opening browser windows during
// background startup or reload.
type silentOAuthHandler struct {
	serverName string
	serverURL  string
	httpClient *http.Client

	// mu guards cached. go-sdk calls TokenSource on every request; handing
	// out a fresh persistingTokenSource each time would give every request its
	// own singleflight group, so concurrent requests holding an expired token
	// would each spend the refresh token. With refresh-token rotation all but
	// one of those refreshes fail, and reuse detection can revoke the grant.
	mu     sync.Mutex
	cached *persistingTokenSource
}

var _ sdkauth.OAuthHandler = (*silentOAuthHandler)(nil)

// TokenSource returns the shared token source for this connection, or
// (nil, nil) when no stored token is bound to the server URL so the request
// proceeds unauthenticated and a 401 surfaces ErrOAuthAuthorizationRequired.
// The lookup is not memoized while no record exists, so a sign-in completed
// in another session is picked up on the next request.
func (h *silentOAuthHandler) TokenSource(ctx context.Context) (oauth2.TokenSource, error) {
	h.mu.Lock()
	cached := h.cached
	h.mu.Unlock()
	if cached != nil {
		return cached, nil
	}

	normURL, err := normalizeEndpointURL(h.serverURL)
	if err != nil {
		// Not an OAuth-eligible endpoint (for example plain http:// to a
		// remote host); connect without a token rather than failing.
		return nil, nil
	}
	rec, err := credentials.ResolveMCPServerOAuth(ctx, h.serverName)
	if err != nil {
		return nil, fmt.Errorf("resolve stored OAuth token for %q: %w", h.serverName, err)
	}
	if rec == nil || rec.ServerURL != normURL {
		// No token, or a token issued for a different endpoint: never send
		// it to this URL.
		return nil, nil
	}

	// Resolution above performed keychain I/O off-lock; publish the first
	// source created so every caller shares one refresh singleflight.
	ts := newPersistingTokenSource(h.serverName, *rec, h.httpClient)
	h.mu.Lock()
	if h.cached == nil {
		h.cached = ts
	}
	ts = h.cached
	h.mu.Unlock()
	return ts, nil
}

func (h *silentOAuthHandler) Authorize(_ context.Context, _ *http.Request, resp *http.Response) error {
	if resp != nil && resp.Body != nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		_ = resp.Body.Close()
	}
	if resp == nil {
		return ErrOAuthAuthorizationRequired
	}
	challenges, _ := oauthex.ParseWWWAuthenticate(resp.Header.Values("WWW-Authenticate"))
	if resp.StatusCode == http.StatusForbidden && challengeError(challenges) != "insufficient_scope" {
		// Non-scope 403s are authorization denials, not OAuth sign-in triggers.
		return fmt.Errorf("mcp server %q returned 403 Forbidden", h.serverName)
	}
	return fmt.Errorf("%w for %q (open Settings -> MCP Servers or /mcp to sign in)", ErrOAuthAuthorizationRequired, h.serverName)
}

// oauthRoundTripper provides the same persisted token injection and 401
// detection for SSEClientTransport, which does not take an sdkauth.OAuthHandler.
type oauthRoundTripper struct {
	base    http.RoundTripper
	handler *silentOAuthHandler
}

func (rt oauthRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	base := rt.base
	if base == nil {
		base = http.DefaultTransport
	}
	cloned := req.Clone(req.Context())
	if rt.handler == nil {
		return base.RoundTrip(cloned)
	}
	// Only the MCP server's own origin receives the bearer token; the SSE
	// message endpoint is announced by the server and must not be able to
	// redirect the token elsewhere.
	sameOrigin := urlOrigin(cloned.URL) != "" && urlOrigin(cloned.URL) == endpointOrigin(rt.handler.serverURL)
	if sameOrigin && cloned.Header.Get("Authorization") == "" {
		ts, err := rt.handler.TokenSource(cloned.Context())
		if err != nil {
			return nil, err
		}
		if ts != nil {
			tok, err := ts.Token()
			if err != nil {
				return nil, err
			}
			tok.SetAuthHeader(cloned)
		}
	}
	resp, err := base.RoundTrip(cloned)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, rt.handler.Authorize(cloned.Context(), cloned, resp)
	}
	if resp.StatusCode == http.StatusForbidden {
		challenges, _ := oauthex.ParseWWWAuthenticate(resp.Header.Values("WWW-Authenticate"))
		if challengeError(challenges) == "insufficient_scope" {
			return nil, rt.handler.Authorize(cloned.Context(), cloned, resp)
		}
	}
	return resp, nil
}

// persistingTokenSource refreshes expired access tokens single-flight without
// holding a mutex across network or keychain I/O, and persists rotated refresh
// tokens back to internal/credentials.
type persistingTokenSource struct {
	serverName string
	httpClient *http.Client
	mu         sync.RWMutex
	rec        credentials.MCPOAuthRecord
	sf         singleflight.Group
}

func newPersistingTokenSource(serverName string, rec credentials.MCPOAuthRecord, httpClient *http.Client) *persistingTokenSource {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: oauthMetadataTimeout}
	}
	return &persistingTokenSource{
		serverName: serverName,
		httpClient: httpClient,
		rec:        rec,
	}
}

func (s *persistingTokenSource) Token() (*oauth2.Token, error) {
	s.mu.RLock()
	cur := s.rec
	s.mu.RUnlock()

	if tokenStillValid(cur) {
		return recordToToken(cur), nil
	}
	if strings.TrimSpace(cur.RefreshToken) == "" || strings.TrimSpace(cur.TokenURL) == "" {
		return nil, fmt.Errorf("%w: token for %q expired (sign in again)", ErrOAuthAuthorizationRequired, s.serverName)
	}

	val, err, _ := s.sf.Do("refresh", func() (any, error) {
		s.mu.RLock()
		latest := s.rec
		s.mu.RUnlock()
		if tokenStillValid(latest) {
			return recordToToken(latest), nil
		}

		ctx, cancel := context.WithTimeout(context.Background(), oauthMetadataTimeout)
		defer cancel()

		stored, err := s.latestStoredRecord(ctx, latest)
		if err != nil {
			return nil, err
		}
		if tokenStillValid(stored) {
			s.mu.Lock()
			s.rec = stored
			s.mu.Unlock()
			return recordToToken(stored), nil
		}
		if strings.TrimSpace(stored.RefreshToken) == "" || strings.TrimSpace(stored.TokenURL) == "" {
			return nil, fmt.Errorf("%w: token for %q expired (sign in again)", ErrOAuthAuthorizationRequired, s.serverName)
		}

		updated, err := refreshOAuthRecord(ctx, s.httpClient, stored)
		if err != nil {
			return nil, err
		}
		if saveErr := credentials.SetMCPServerOAuth(ctx, s.serverName, updated); saveErr != nil {
			return nil, fmt.Errorf("persist refreshed OAuth token for %q: %w", s.serverName, saveErr)
		}
		s.mu.Lock()
		s.rec = updated
		s.mu.Unlock()
		return recordToToken(updated), nil
	})
	if err != nil {
		return nil, err
	}
	return val.(*oauth2.Token), nil
}

// latestStoredRecord re-reads the persisted record before a refresh. Another
// session sharing the credential store (TUI and daemon) or a re-sign-in may
// already have rotated the refresh token; refreshing with the stale in-memory
// copy would be rejected, and under reuse detection could revoke the grant.
// A removed or re-pointed record means the user signed out or changed the
// endpoint, so the connection must stop using its cached token.
func (s *persistingTokenSource) latestStoredRecord(ctx context.Context, cur credentials.MCPOAuthRecord) (credentials.MCPOAuthRecord, error) {
	stored, err := credentials.ResolveMCPServerOAuth(ctx, s.serverName)
	if err != nil {
		return cur, fmt.Errorf("resolve stored OAuth token for %q: %w", s.serverName, err)
	}
	if stored == nil {
		return cur, fmt.Errorf("%w: OAuth token for %q was removed (sign in again)", ErrOAuthAuthorizationRequired, s.serverName)
	}
	if stored.ServerURL != cur.ServerURL {
		return cur, fmt.Errorf("%w: stored OAuth token for %q is bound to a different endpoint", ErrOAuthAuthorizationRequired, s.serverName)
	}
	return *stored, nil
}

func tokenStillValid(rec credentials.MCPOAuthRecord) bool {
	if strings.TrimSpace(rec.AccessToken) == "" {
		return false
	}
	if rec.Expiry.IsZero() {
		return true
	}
	return time.Until(rec.Expiry) > tokenExpirySkew
}

func recordToToken(rec credentials.MCPOAuthRecord) *oauth2.Token {
	tokType := rec.TokenType
	if tokType == "" {
		tokType = "Bearer"
	}
	return &oauth2.Token{
		AccessToken:  rec.AccessToken,
		TokenType:    tokType,
		RefreshToken: rec.RefreshToken,
		Expiry:       rec.Expiry,
	}
}

type tokenEndpointResponse struct {
	AccessToken      string `json:"access_token"`
	TokenType        string `json:"token_type"`
	RefreshToken     string `json:"refresh_token"`
	ExpiresIn        int64  `json:"expires_in"`
	Error            string `json:"error"`
	ErrorDescription string `json:"error_description"`
}

func refreshOAuthRecord(ctx context.Context, httpClient *http.Client, rec credentials.MCPOAuthRecord) (credentials.MCPOAuthRecord, error) {
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {rec.RefreshToken},
	}
	if rec.Resource != "" {
		form.Set("resource", rec.Resource)
	}
	useBasic := rec.ClientSecret != "" &&
		effectiveAuthStyle(oauth2.AuthStyle(rec.AuthStyle), rec.ClientSecret) == oauth2.AuthStyleInHeader
	if !useBasic && rec.ClientID != "" {
		form.Set("client_id", rec.ClientID)
		if rec.ClientSecret != "" {
			form.Set("client_secret", rec.ClientSecret)
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rec.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return rec, fmt.Errorf("build token refresh request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if useBasic {
		// RFC 6749 §2.3.1 form-encodes credentials before Basic encoding;
		// golang.org/x/oauth2 does the same for the code exchange, so the
		// refresh must match or secrets with reserved characters fail.
		req.SetBasicAuth(url.QueryEscape(rec.ClientID), url.QueryEscape(rec.ClientSecret))
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		return rec, fmt.Errorf("refresh mcp oauth token: %w", err)
	}
	defer func() {
		// Response body has already been bounded-read below.
		_ = resp.Body.Close()
	}()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return rec, fmt.Errorf("read token refresh response: %w", err)
	}

	var tr tokenEndpointResponse
	// A non-JSON body is diagnosed below from the HTTP status and the
	// missing access_token, which is more useful than a JSON syntax error.
	_ = json.Unmarshal(body, &tr)
	if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnauthorized {
		detail := tr.Error
		if tr.ErrorDescription != "" {
			detail += ": " + tr.ErrorDescription
		}
		if detail == "" {
			detail = resp.Status
		}
		return rec, fmt.Errorf("%w: token refresh rejected (%s)", ErrOAuthAuthorizationRequired, detail)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return rec, fmt.Errorf("refresh mcp oauth token failed (%s)", resp.Status)
	}
	if strings.TrimSpace(tr.AccessToken) == "" {
		return rec, errors.New("token refresh response missing access_token")
	}

	next := rec
	next.AccessToken = tr.AccessToken
	if tr.TokenType != "" {
		next.TokenType = tr.TokenType
	}
	if tr.RefreshToken != "" {
		next.RefreshToken = tr.RefreshToken
	}
	if tr.ExpiresIn > 0 {
		next.Expiry = time.Now().UTC().Add(time.Duration(tr.ExpiresIn) * time.Second)
	} else {
		next.Expiry = time.Time{}
	}
	return next, nil
}

type pendingOAuthFlow struct {
	id           string
	serverName   string
	serverURL    string
	resource     string
	issuer       string
	requireIss   bool
	oauthCfg     *oauth2.Config
	authStyle    oauth2.AuthStyle
	state        string
	codeVerifier string
	httpClient   *http.Client
	onSuccess    func(context.Context) error

	once sync.Once
	done chan struct{}
	// mu guards callback, timer, and result. callback and timer are
	// published before the flow becomes reachable (map insertion, serving),
	// but the TTL timer goroutine reads them, so access stays locked.
	mu       sync.Mutex
	callback *loopbackCallbackServer
	timer    *time.Timer
	result   error
}

// OAuthFlowManager coordinates interactive OAuth 2.1 Authorization Code + PKCE
// flows across local loopback callbacks and manual remote callback pastes.
type OAuthFlowManager struct {
	httpClient *http.Client
	mu         sync.Mutex
	flows      map[string]*pendingOAuthFlow
}

// NewOAuthFlowManager creates an interactive MCP OAuth flow coordinator.
func NewOAuthFlowManager(httpClient *http.Client) *OAuthFlowManager {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: oauthMetadataTimeout}
	}
	return &OAuthFlowManager{
		httpClient: httpClient,
		flows:      make(map[string]*pendingOAuthFlow),
	}
}

// StartFlow discovers the server's OAuth metadata, opens a loopback callback
// receiver, registers or resolves the OAuth client, and returns the
// authorization URL for the user's browser.
func (m *OAuthFlowManager) StartFlow(
	ctx context.Context,
	cfg ServerConfig,
	baseEnv []string,
	onSuccess func(context.Context) error,
) (*OAuthFlowStart, error) {
	rawURL := strings.TrimSpace(cfg.HTTPURL)
	if rawURL == "" {
		rawURL = strings.TrimSpace(cfg.URL)
	}
	if rawURL == "" {
		return nil, fmt.Errorf("server %q does not have an HTTP/SSE URL configured", cfg.Name)
	}
	expandedURL := ExpandEnvVarsWith(rawURL, baseEnv)
	serverURL, err := normalizeEndpointURL(expandedURL)
	if err != nil {
		return nil, err
	}

	probeHeaders, err := ResolveHeadersWithEnv(
		ctx,
		cfg.Name,
		cfg.Headers,
		baseEnv,
		func(context.Context, string) (string, error) { return "", nil },
		credentials.ResolveMCPServerHeader,
	)
	if err != nil {
		return nil, fmt.Errorf("resolve headers for %q: %w", cfg.Name, err)
	}
	// Discovery documents may point at authorization servers on other
	// origins; configured headers stay with the MCP server's origin, and
	// remote HTTPS MCP servers cannot redirect OAuth metadata/token fetches
	// onto private/loopback/metadata IPs.
	metaClient := newOAuthHTTPClient(
		serverURL,
		newOriginHeaderRoundTripper(m.httpClient.Transport, probeHeaders, serverURL),
	)

	challenges := probeWWWAuthenticate(ctx, metaClient, serverURL, cfg.Type)
	prm, err := discoverProtectedResourceMetadata(ctx, metaClient, challenges, serverURL)
	if err != nil {
		return nil, fmt.Errorf("discover protected resource metadata for %q: %w", cfg.Name, err)
	}
	asm, issRequired, err := discoverAuthServerMetadata(ctx, metaClient, prm.AuthorizationServers[0])
	if err != nil {
		return nil, fmt.Errorf("discover authorization server metadata for %q: %w", cfg.Name, err)
	}

	redirectPort := 0
	if cfg.OAuth != nil && cfg.OAuth.RedirectPort > 0 {
		redirectPort = cfg.OAuth.RedirectPort
	}

	// Retire older attempts for this server before binding: with a fixed
	// oauth.redirectPort the old listener still owns the port, and finish
	// releases it synchronously so the bind below can succeed.
	evicted, err := m.evictServerFlows(cfg.Name)
	if err != nil {
		return nil, err
	}
	finishFlows(evicted, errOAuthFlowSuperseded)

	oauthClient := newOAuthHTTPClient(serverURL, m.httpClient.Transport)
	flowID := "mcp-oauth-" + uuid.New().String()
	flow := &pendingOAuthFlow{
		id:           flowID,
		serverName:   cfg.Name,
		serverURL:    serverURL,
		resource:     prm.Resource,
		issuer:       asm.Issuer,
		requireIss:   issRequired && asm.Issuer != "",
		state:        rand.Text(),
		codeVerifier: oauth2.GenerateVerifier(),
		httpClient:   oauthClient,
		onSuccess:    onSuccess,
		done:         make(chan struct{}),
	}

	// Bound but not serving: no callback can observe flow until it is fully
	// initialized and registered below.
	callback, err := bindLoopbackCallbackServer(redirectPort, func(q url.Values) error {
		return m.completeFlowValues(flow, q)
	})
	if err != nil {
		return nil, err
	}
	redirectURL := callback.redirectURL

	clientID, clientSecret, authStyle, err := resolveOAuthClient(ctx, oauthClient, cfg, asm, redirectURL)
	if err != nil {
		callback.close()
		return nil, err
	}
	authStyle = effectiveAuthStyle(authStyle, clientSecret)

	scopes := resolveOAuthScopes(cfg, challenges, prm)
	oauthCfg := &oauth2.Config{
		ClientID:     clientID,
		ClientSecret: clientSecret,
		Endpoint: oauth2.Endpoint{
			AuthURL:   asm.AuthorizationEndpoint,
			TokenURL:  asm.TokenEndpoint,
			AuthStyle: authStyle,
		},
		RedirectURL: redirectURL,
		Scopes:      scopes,
	}
	flow.oauthCfg = oauthCfg
	flow.authStyle = authStyle

	authOpts := []oauth2.AuthCodeOption{oauth2.S256ChallengeOption(flow.codeVerifier)}
	if prm.Resource != "" {
		authOpts = append(authOpts, oauth2.SetAuthURLParam("resource", prm.Resource))
	}
	authURL := oauthCfg.AuthCodeURL(flow.state, authOpts...)
	expiresAt := time.Now().UTC().Add(oauthFlowTTL)

	if err := m.registerFlow(flow, callback); err != nil {
		callback.close()
		return nil, err
	}
	callback.serve()

	return &OAuthFlowStart{
		FlowID:      flowID,
		ServerName:  cfg.Name,
		AuthURL:     authURL,
		RedirectURL: redirectURL,
		ExpiresAt:   expiresAt,
	}, nil
}

// evictServerFlows removes every flow for serverName and returns the ones
// still pending so the caller can finish them off-lock. It refuses (without
// evicting anything) when other servers already hold the flow budget, so a
// rejected attempt never cancels the user's in-progress sign-in.
func (m *OAuthFlowManager) evictServerFlows(serverName string) ([]*pendingOAuthFlow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.activeFlowsExceptLocked(serverName) >= maxActiveOAuthFlows {
		return nil, errors.New("too many concurrent MCP OAuth sign-in flows")
	}
	var evicted []*pendingOAuthFlow
	for id, existing := range m.flows {
		if existing.serverName != serverName {
			continue
		}
		delete(m.flows, id)
		if !existing.isDone() {
			evicted = append(evicted, existing)
		}
	}
	return evicted, nil
}

// registerFlow arms the TTL timer and publishes flow. Flows for the same
// server that raced in while this one was being prepared are superseded;
// the budget is re-checked because other servers may have started flows
// during discovery and client registration.
func (m *OAuthFlowManager) registerFlow(flow *pendingOAuthFlow, callback *loopbackCallbackServer) error {
	m.mu.Lock()
	if m.activeFlowsExceptLocked(flow.serverName) >= maxActiveOAuthFlows {
		m.mu.Unlock()
		return errors.New("too many concurrent MCP OAuth sign-in flows")
	}
	var raced []*pendingOAuthFlow
	for id, existing := range m.flows {
		if existing.serverName == flow.serverName {
			delete(m.flows, id)
			if !existing.isDone() {
				raced = append(raced, existing)
			}
		}
	}
	flowID := flow.id
	flow.mu.Lock()
	flow.callback = callback
	flow.timer = time.AfterFunc(oauthFlowTTL, func() {
		flow.finish(errors.New("OAuth sign-in timed out after 5 minutes"))
		m.scheduleFlowCleanup(flowID)
	})
	flow.mu.Unlock()
	m.flows[flowID] = flow
	m.mu.Unlock()

	finishFlows(raced, errOAuthFlowSuperseded)
	return nil
}

// activeFlowsExceptLocked counts pending flows for servers other than
// serverName. The caller must hold m.mu.
func (m *OAuthFlowManager) activeFlowsExceptLocked(serverName string) int {
	n := 0
	for _, existing := range m.flows {
		if existing.serverName != serverName && !existing.isDone() {
			n++
		}
	}
	return n
}

// finishFlows completes each flow with err. Callers invoke it without holding
// m.mu because finishing closes listeners.
func finishFlows(flows []*pendingOAuthFlow, err error) {
	for _, f := range flows {
		f.finish(err)
	}
}

// WaitFlow blocks until flowID finishes (via loopback callback, manual paste,
// cancellation, or TTL expiry) or ctx is cancelled.
func (m *OAuthFlowManager) WaitFlow(ctx context.Context, flowID string) error {
	flow := m.lookupFlow(flowID)
	if flow == nil {
		return fmt.Errorf("unknown or expired OAuth flow %q", flowID)
	}
	select {
	case <-flow.done:
		flow.mu.Lock()
		defer flow.mu.Unlock()
		return flow.result
	case <-ctx.Done():
		return ctx.Err()
	}
}

// CompleteFlow completes flowID using a full callback URL (or raw query string)
// pasted by a user signing in from a remote SSH or brain-remote session.
func (m *OAuthFlowManager) CompleteFlow(_ context.Context, flowID, rawCallback string) error {
	flow := m.lookupFlow(flowID)
	if flow == nil {
		return fmt.Errorf("unknown or expired OAuth flow %q", flowID)
	}
	q, err := parseCallbackInput(rawCallback)
	if err != nil {
		return err
	}
	return m.completeFlowValues(flow, q)
}

// CancelFlow aborts an in-flight OAuth flow and shuts down its loopback listener.
func (m *OAuthFlowManager) CancelFlow(flowID string) {
	m.mu.Lock()
	flow, ok := m.flows[flowID]
	if ok {
		delete(m.flows, flowID)
	}
	m.mu.Unlock()
	if ok && flow != nil {
		flow.finish(errors.New("OAuth sign-in cancelled"))
	}
}

// CancelServerFlows aborts every in-flight flow for serverName. It exists so
// removing, renaming, re-pointing, or signing out of a server cannot leave a
// stale flow that later persists a token under the old identity.
func (m *OAuthFlowManager) CancelServerFlows(serverName string) {
	name := strings.TrimSpace(serverName)
	if name == "" {
		return
	}
	m.mu.Lock()
	var pending []*pendingOAuthFlow
	for id, f := range m.flows {
		if f != nil && f.serverName == name && !f.isDone() {
			delete(m.flows, id)
			pending = append(pending, f)
		}
	}
	m.mu.Unlock()
	for _, f := range pending {
		f.finish(errors.New("OAuth sign-in cancelled: server configuration changed"))
	}
}

// Close aborts every pending OAuth flow owned by this manager.
func (m *OAuthFlowManager) Close() {
	m.mu.Lock()
	pending := make([]*pendingOAuthFlow, 0, len(m.flows))
	for id, f := range m.flows {
		delete(m.flows, id)
		pending = append(pending, f)
	}
	m.mu.Unlock()
	for _, f := range pending {
		f.finish(errors.New("session closed"))
	}
}

func (m *OAuthFlowManager) lookupFlow(flowID string) *pendingOAuthFlow {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.flows[strings.TrimSpace(flowID)]
}

func (m *OAuthFlowManager) removeFlow(flowID string) {
	m.mu.Lock()
	delete(m.flows, flowID)
	m.mu.Unlock()
}

func (m *OAuthFlowManager) scheduleFlowCleanup(flowID string) {
	time.AfterFunc(oauthCompletedFlowTTL, func() {
		m.removeFlow(flowID)
	})
}

func (f *pendingOAuthFlow) isDone() bool {
	select {
	case <-f.done:
		return true
	default:
		return false
	}
}

// finish completes the flow with err if it has not completed yet.
func (f *pendingOAuthFlow) finish(err error) {
	// The returned error is err itself (or nothing when the flow already
	// finished); callers observe the outcome through WaitFlow.
	_, _ = f.finishWith(func() error { return err })
}

// finishWith runs resolve exactly once and publishes its result. The
// listener is released synchronously before resolve runs, so a re-sign-in
// on the same fixed redirect port can bind as soon as this flow ends. It
// reports whether this call performed the completion.
func (f *pendingOAuthFlow) finishWith(resolve func() error) (ran bool, err error) {
	f.once.Do(func() {
		ran = true
		f.mu.Lock()
		timer, callback := f.timer, f.callback
		f.mu.Unlock()
		if timer != nil {
			timer.Stop()
		}
		if callback != nil {
			callback.close()
		}
		err = resolve()
		f.mu.Lock()
		f.result = err
		f.mu.Unlock()
		close(f.done)
	})
	return ran, err
}

// errOAuthCallbackStateMismatch rejects callbacks that do not belong to the
// flow. Such a request leaves the flow pending.
var errOAuthCallbackStateMismatch = errors.New("OAuth callback state mismatch")

// validateCallbackOwnership checks that q is a genuine authorization response
// for flow before it is allowed to consume the flow's one-shot completion.
// Without this, a stray browser request (favicon prefetch, a stale tab, or a
// hostile local page probing the port) would end the flow and force the user
// to start over; a forged ?error= would be an unauthenticated cancel.
func validateCallbackOwnership(flow *pendingOAuthFlow, q url.Values) error {
	if strings.TrimSpace(q.Get("code")) == "" && strings.TrimSpace(q.Get("error")) == "" {
		return errors.New("OAuth callback is missing both code and error parameters")
	}
	if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(flow.state)) != 1 {
		return errOAuthCallbackStateMismatch
	}
	return nil
}

func (m *OAuthFlowManager) completeFlowValues(flow *pendingOAuthFlow, q url.Values) error {
	if err := validateCallbackOwnership(flow, q); err != nil {
		return err
	}
	ran, err := flow.finishWith(func() error { return redeemOAuthCallback(flow, q) })
	if ran {
		m.scheduleFlowCleanup(flow.id)
		return err
	}
	<-flow.done
	flow.mu.Lock()
	defer flow.mu.Unlock()
	return flow.result
}

func redeemOAuthCallback(flow *pendingOAuthFlow, q url.Values) error {
	if errCode := strings.TrimSpace(q.Get("error")); errCode != "" {
		desc := strings.TrimSpace(q.Get("error_description"))
		if desc != "" {
			return fmt.Errorf("authorization denied (%s): %s", errCode, desc)
		}
		return fmt.Errorf("authorization denied (%s)", errCode)
	}
	gotIss := strings.TrimSpace(q.Get("iss"))
	if flow.requireIss && gotIss == "" {
		return errors.New("OAuth callback missing required issuer (iss) parameter")
	}
	if gotIss != "" && flow.issuer != "" && gotIss != flow.issuer {
		return fmt.Errorf("OAuth callback issuer mismatch: got %q, want %q", gotIss, flow.issuer)
	}
	code := strings.TrimSpace(q.Get("code"))
	if code == "" {
		return errors.New("OAuth callback missing authorization code")
	}

	ctx, cancel := context.WithTimeout(context.Background(), oauthMetadataTimeout)
	defer cancel()

	opts := []oauth2.AuthCodeOption{oauth2.VerifierOption(flow.codeVerifier)}
	if flow.resource != "" {
		opts = append(opts, oauth2.SetAuthURLParam("resource", flow.resource))
	}
	exchCtx := context.WithValue(ctx, oauth2.HTTPClient, flow.httpClient)
	tok, err := flow.oauthCfg.Exchange(exchCtx, code, opts...)
	if err != nil {
		return fmt.Errorf("exchange authorization code: %w", err)
	}

	rec := credentials.MCPOAuthRecord{
		ServerURL:    flow.serverURL,
		Resource:     flow.resource,
		Issuer:       flow.issuer,
		TokenURL:     flow.oauthCfg.Endpoint.TokenURL,
		ClientID:     flow.oauthCfg.ClientID,
		ClientSecret: flow.oauthCfg.ClientSecret,
		AuthStyle:    int(flow.authStyle),
		Scopes:       slices.Clone(flow.oauthCfg.Scopes),
		AccessToken:  tok.AccessToken,
		TokenType:    tok.TokenType,
		RefreshToken: tok.RefreshToken,
		Expiry:       tok.Expiry.UTC(),
	}
	if err := credentials.SetMCPServerOAuth(ctx, flow.serverName, rec); err != nil {
		return fmt.Errorf("save OAuth credentials for %q: %w", flow.serverName, err)
	}
	if flow.onSuccess != nil {
		reloadCtx, reloadCancel := context.WithTimeout(context.Background(), time.Minute)
		defer reloadCancel()
		if err := flow.onSuccess(reloadCtx); err != nil {
			return fmt.Errorf("saved OAuth credentials, but reload failed: %w", err)
		}
	}
	return nil
}

func parseCallbackInput(raw string) (url.Values, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, errors.New("callback URL is required")
	}
	if strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://") {
		u, err := url.Parse(s)
		if err != nil {
			return nil, fmt.Errorf("invalid callback URL: %w", err)
		}
		return requireCallbackResult(u.Query())
	}
	s = strings.TrimPrefix(s, "?")
	q, err := url.ParseQuery(s)
	if err != nil {
		return nil, fmt.Errorf("invalid callback query: %w", err)
	}
	return requireCallbackResult(q)
}

// requireCallbackResult rejects pastes that are not an authorization response
// (for example the authorization URL itself) so a copy/paste mistake gets a
// clear hint instead of a confusing state or code error.
func requireCallbackResult(q url.Values) (url.Values, error) {
	if strings.TrimSpace(q.Get("code")) == "" && strings.TrimSpace(q.Get("error")) == "" {
		return nil, errors.New("paste the full callback URL containing code and state query parameters")
	}
	return q, nil
}

// probeWWWAuthenticate sends an unauthenticated request to the MCP endpoint
// to collect its RFC 9728 WWW-Authenticate challenge. Streamable HTTP servers
// are probed with an initialize POST; legacy SSE servers only answer GET, so
// they are probed with GET first. Discovery falls back to well-known URLs when
// no challenge is found, so probe failures are not errors.
func probeWWWAuthenticate(ctx context.Context, client *http.Client, serverURL, transportType string) []oauthex.Challenge {
	probeCtx, cancel := context.WithTimeout(ctx, oauthProbeTimeout)
	defer cancel()

	if isSSETransport(transportType, serverURL) {
		res, err := probeWithGET(probeCtx, client, serverURL)
		if err != nil {
			return nil
		}
		return res.challenges
	}

	res, err := probeWithPOST(probeCtx, client, serverURL)
	if err == nil {
		if len(res.challenges) > 0 {
			return res.challenges
		}
		if !probeShouldRetryWithGET(res.status) {
			return nil
		}
	}
	res, err = probeWithGET(probeCtx, client, serverURL)
	if err != nil {
		return nil
	}
	return res.challenges
}

// probeResult is the part of a probe response discovery cares about.
type probeResult struct {
	status     int
	challenges []oauthex.Challenge
}

// probeShouldRetryWithGET reports whether a POST probe that produced no
// challenge may simply have hit a server that does not accept POST there
// (SSE endpoints, method routing) or omitted the challenge on POST.
func probeShouldRetryWithGET(status int) bool {
	switch status {
	case http.StatusBadRequest, http.StatusNotFound, http.StatusMethodNotAllowed,
		http.StatusNotImplemented, http.StatusUnauthorized:
		return true
	default:
		return false
	}
}

func probeWithPOST(ctx context.Context, client *http.Client, serverURL string) (probeResult, error) {
	initPayload := []byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"sagittarius","version":"1.0"}}}`)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, serverURL, bytes.NewReader(initPayload))
	if err != nil {
		return probeResult{}, fmt.Errorf("build POST probe: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	return sendProbe(client, req, true)
}

func probeWithGET(ctx context.Context, client *http.Client, serverURL string) (probeResult, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, serverURL, nil)
	if err != nil {
		return probeResult{}, fmt.Errorf("build GET probe: %w", err)
	}
	req.Header.Set("Accept", "text/event-stream")
	// Never drain a GET: an endpoint that accepts it unauthenticated opens an
	// unbounded event stream, and reading it would stall until the timeout.
	return sendProbe(client, req, false)
}

func sendProbe(client *http.Client, req *http.Request, drain bool) (probeResult, error) {
	resp, err := client.Do(req)
	if err != nil {
		return probeResult{}, fmt.Errorf("send %s probe: %w", req.Method, err)
	}
	if drain {
		// Bounded best-effort drain only enables connection reuse.
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, probeDrainLimit))
	}
	// Close errors on a probe body carry no information for discovery.
	_ = resp.Body.Close()
	res := probeResult{status: resp.StatusCode}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		if ch, pErr := oauthex.ParseWWWAuthenticate(resp.Header.Values("WWW-Authenticate")); pErr == nil {
			res.challenges = ch
		}
	}
	return res, nil
}

func discoverProtectedResourceMetadata(
	ctx context.Context,
	client *http.Client,
	challenges []oauthex.Challenge,
	serverURL string,
) (*oauthex.ProtectedResourceMetadata, error) {
	type candidate struct {
		metaURL  string
		resource string
	}
	var candidates []candidate
	for _, c := range challenges {
		if rm := strings.TrimSpace(c.Params["resource_metadata"]); rm != "" {
			candidates = append(candidates, candidate{metaURL: rm, resource: serverURL})
		}
	}
	if u, err := url.Parse(serverURL); err == nil {
		if trimmedPath := strings.TrimLeft(u.Path, "/"); trimmedPath != "" {
			pathScoped := *u
			pathScoped.Path = "/.well-known/oauth-protected-resource/" + trimmedPath
			pathScoped.RawQuery = ""
			candidates = append(candidates, candidate{metaURL: pathScoped.String(), resource: serverURL})
		}
		rootMeta := *u
		rootMeta.Path = "/.well-known/oauth-protected-resource"
		rootMeta.RawQuery = ""
		rootRes := *u
		rootRes.Path = ""
		rootRes.RawQuery = ""
		candidates = append(candidates, candidate{metaURL: rootMeta.String(), resource: rootRes.String()})
	}

	for _, cand := range candidates {
		prm, err := oauthex.GetProtectedResourceMetadata(ctx, cand.metaURL, cand.resource, client)
		if err != nil || prm == nil {
			continue
		}
		if len(prm.AuthorizationServers) == 0 {
			return nil, errors.New("protected resource metadata lists no authorization_servers")
		}
		return prm, nil
	}

	// Fallback per MCP 2025-03-26 authorization spec: server origin acts as AS.
	u, err := url.Parse(serverURL)
	if err != nil {
		return nil, err
	}
	u.Path = ""
	u.RawQuery = ""
	return &oauthex.ProtectedResourceMetadata{
		AuthorizationServers: []string{u.String()},
		Resource:             serverURL,
	}, nil
}

type issSupportSniffTransport struct {
	base         http.RoundTripper
	issSupported bool
}

func (t *issSupportSniffTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	resp, err := base.RoundTrip(req)
	if err != nil || resp == nil || resp.StatusCode != http.StatusOK || resp.Body == nil {
		return resp, err
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	_ = resp.Body.Close()
	if readErr != nil {
		return nil, readErr
	}
	var extra struct {
		IssSupported bool `json:"authorization_response_iss_parameter_supported"`
	}
	if json.Unmarshal(body, &extra) == nil && extra.IssSupported {
		t.issSupported = true
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	return resp, nil
}

func discoverAuthServerMetadata(ctx context.Context, client *http.Client, issuerURL string) (*oauthex.AuthServerMeta, bool, error) {
	sniffer := &issSupportSniffTransport{base: client.Transport}
	sniffClient := &http.Client{
		Timeout:   client.Timeout,
		Transport: sniffer,
	}
	asm, err := sdkauth.GetAuthServerMetadata(ctx, issuerURL, sniffClient)
	if err != nil {
		return nil, false, err
	}
	if asm != nil {
		return asm, sniffer.issSupported, nil
	}
	trimmed := strings.TrimRight(issuerURL, "/")
	return &oauthex.AuthServerMeta{
		Issuer:                issuerURL,
		AuthorizationEndpoint: trimmed + "/authorize",
		TokenEndpoint:         trimmed + "/token",
		RegistrationEndpoint:  trimmed + "/register",
	}, false, nil
}

func resolveOAuthClient(
	ctx context.Context,
	client *http.Client,
	cfg ServerConfig,
	asm *oauthex.AuthServerMeta,
	redirectURL string,
) (clientID, clientSecret string, style oauth2.AuthStyle, err error) {
	// 1. Client ID Metadata Document (CIMD) when explicitly configured and supported.
	if cfg.OAuth != nil && strings.TrimSpace(cfg.OAuth.ClientMetadataURL) != "" && asm.ClientIDMetadataDocumentSupported {
		return strings.TrimSpace(cfg.OAuth.ClientMetadataURL), "", oauth2.AuthStyleInParams, nil
	}
	// 2. Pre-registered OAuth client ID (+ optional stored client secret).
	if cfg.OAuth != nil && strings.TrimSpace(cfg.OAuth.ClientID) != "" {
		cid := strings.TrimSpace(cfg.OAuth.ClientID)
		// The store reports "not found" as an empty secret, so any error is a
		// real keychain/file failure. Silently continuing would fall back to a
		// public-client flow the authorization server then rejects with an
		// opaque invalid_client.
		secret, err := credentials.ResolveMCPServerOAuthClientSecret(ctx, cfg.Name)
		if err != nil {
			return "", "", oauth2.AuthStyleAutoDetect, fmt.Errorf("resolve OAuth client secret for %q: %w", cfg.Name, err)
		}
		secret = strings.TrimSpace(secret)
		if secret == "" {
			return cid, "", oauth2.AuthStyleInParams, nil
		}
		return cid, secret, selectClientAuthStyle(asm.TokenEndpointAuthMethodsSupported), nil
	}
	// 3. Dynamic Client Registration (RFC 7591).
	if strings.TrimSpace(asm.RegistrationEndpoint) == "" {
		return "", "", oauth2.AuthStyleAutoDetect, fmt.Errorf(
			"authorization server %q does not advertise dynamic client registration; configure an OAuth Client ID on server %q",
			asm.Issuer, cfg.Name,
		)
	}
	grantTypes := []string{"authorization_code"}
	if len(asm.GrantTypesSupported) == 0 || slices.Contains(asm.GrantTypesSupported, "refresh_token") {
		grantTypes = append(grantTypes, "refresh_token")
	}
	authMethod := ""
	if len(asm.TokenEndpointAuthMethodsSupported) == 0 || slices.Contains(asm.TokenEndpointAuthMethodsSupported, "none") {
		authMethod = "none"
	}
	regMeta := &oauthex.ClientRegistrationMetadata{
		ClientName:              "Sagittarius",
		RedirectURIs:            []string{redirectURL},
		GrantTypes:              grantTypes,
		ResponseTypes:           []string{"code"},
		ApplicationType:         "native",
		TokenEndpointAuthMethod: authMethod,
	}
	regResp, err := oauthex.RegisterClient(ctx, asm.RegistrationEndpoint, regMeta, client)
	if err != nil {
		return "", "", oauth2.AuthStyleAutoDetect, fmt.Errorf("dynamic client registration failed: %w", err)
	}
	switch regResp.TokenEndpointAuthMethod {
	case "none", "client_secret_post":
		style = oauth2.AuthStyleInParams
	case "client_secret_basic":
		style = oauth2.AuthStyleInHeader
	default:
		if regResp.ClientSecret == "" {
			style = oauth2.AuthStyleInParams
		} else {
			// RFC 7591 §2: an omitted token_endpoint_auth_method means the
			// client was registered for client_secret_basic.
			style = oauth2.AuthStyleInHeader
		}
	}
	return regResp.ClientID, regResp.ClientSecret, style, nil
}

// selectClientAuthStyle picks how a confidential client authenticates at the
// token endpoint. client_secret_post is preferred when advertised; otherwise
// client_secret_basic, which RFC 6749 §2.3.1 requires every authorization
// server to support and RFC 8414 defines as the default when
// token_endpoint_auth_methods_supported is omitted.
func selectClientAuthStyle(supported []string) oauth2.AuthStyle {
	if slices.Contains(supported, "client_secret_post") {
		return oauth2.AuthStyleInParams
	}
	return oauth2.AuthStyleInHeader
}

// effectiveAuthStyle resolves AutoDetect for a confidential client to HTTP
// Basic. AutoDetect is meaningful only to golang.org/x/oauth2's retrying
// exchange; the hand-rolled refresh cannot detect, so both the code exchange
// and every later refresh must use the same concrete style.
func effectiveAuthStyle(style oauth2.AuthStyle, clientSecret string) oauth2.AuthStyle {
	if style == oauth2.AuthStyleAutoDetect && clientSecret != "" {
		return oauth2.AuthStyleInHeader
	}
	return style
}

func resolveOAuthScopes(cfg ServerConfig, challenges []oauthex.Challenge, prm *oauthex.ProtectedResourceMetadata) []string {
	if cfg.OAuth != nil && len(cfg.OAuth.Scopes) > 0 {
		return slices.Clone(cfg.OAuth.Scopes)
	}
	for _, c := range challenges {
		if c.Scheme == "bearer" && strings.TrimSpace(c.Params["scope"]) != "" {
			return strings.Fields(c.Params["scope"])
		}
	}
	if prm != nil && len(prm.ScopesSupported) > 0 {
		return slices.Clone(prm.ScopesSupported)
	}
	return nil
}

func challengeError(challenges []oauthex.Challenge) string {
	for _, c := range challenges {
		if c.Scheme == "bearer" && c.Params["error"] != "" {
			return c.Params["error"]
		}
	}
	return ""
}
