package mcp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/undeadindustries/sagittarius/internal/credentials"
)

// StdioProcessStarter starts a stdio MCP server process on a remote or custom
// Host and returns its stdin/stdout streams. Closing either stream tears down
// the remote process.
type StdioProcessStarter func(ctx context.Context, command string, args []string, cwd string, env []string) (io.ReadCloser, io.WriteCloser, error)

// Session abstracts an MCP client session for testing and production.
type Session interface {
	ListTools(ctx context.Context, params *sdkmcp.ListToolsParams) (*sdkmcp.ListToolsResult, error)
	CallTool(ctx context.Context, params *sdkmcp.CallToolParams) (*sdkmcp.CallToolResult, error)
	Close() error
}

// Connector dials an MCP server transport.
type Connector interface {
	Connect(ctx context.Context, cfg ServerConfig) (Session, error)
}

// SDKConnector uses the official go-sdk to connect to MCP servers.
type SDKConnector struct {
	ClientName    string
	ClientVersion string
	// Env seeds stdio server subprocesses and ${VAR} URL/header expansion when
	// non-nil; nil falls back to the process environment.
	Env []string
	// ClientEnv optionally overrides Env for runsOn: "client" servers when Env
	// holds the remote host's environment.
	ClientEnv []string
	// HostStdioStarter launches runsOn: "host" stdio servers over the session's
	// execution Host. When nil, stdio servers run locally via exec.Command.
	HostStdioStarter StdioProcessStarter
}

// Connect establishes an MCP session for cfg.
func (c *SDKConnector) Connect(ctx context.Context, cfg ServerConfig) (Session, error) {
	runsOnHost := strings.EqualFold(strings.TrimSpace(cfg.RunsOn), "host")
	baseEnv := c.Env
	if !runsOnHost && c.ClientEnv != nil {
		baseEnv = c.ClientEnv
	}
	transport, err := buildTransport(ctx, cfg, baseEnv, c.HostStdioStarter)
	if err != nil {
		return nil, err
	}
	name := c.ClientName
	if name == "" {
		name = "sagittarius"
	}
	version := c.ClientVersion
	if version == "" {
		version = "dev"
	}
	client := sdkmcp.NewClient(&sdkmcp.Implementation{Name: name, Version: version}, nil)
	session, err := client.Connect(ctx, transport, nil)
	if err != nil {
		return nil, fmt.Errorf("mcp connect %q: %w", cfg.Name, err)
	}
	return session, nil
}

func buildTransport(ctx context.Context, cfg ServerConfig, baseEnv []string, hostStarter StdioProcessStarter) (sdkmcp.Transport, error) {
	if cfg.Disabled {
		return nil, fmt.Errorf("server %q is disabled", cfg.Name)
	}
	runsOnHost := strings.EqualFold(strings.TrimSpace(cfg.RunsOn), "host")
	if strings.TrimSpace(cfg.Command) != "" {
		if runsOnHost && hostStarter != nil {
			var env []string
			if baseEnv != nil {
				env = append(slices.Clone(baseEnv), flattenEnvWithBase(cfg.Env, baseEnv)...)
			} else if len(cfg.Env) > 0 {
				env = append(os.Environ(), flattenEnv(cfg.Env)...)
			}
			r, w, err := hostStarter(ctx, cfg.Command, cfg.Args, cfg.Cwd, env)
			if err != nil {
				return nil, fmt.Errorf("server %q (host stdio): %w", cfg.Name, err)
			}
			return &sdkmcp.IOTransport{Reader: r, Writer: w}, nil
		}
		return buildStdioTransport(cfg, baseEnv)
	}
	if runsOnHost && hostStarter != nil {
		return nil, fmt.Errorf("server %q: runsOn \"host\" supports stdio command servers only in Phase 4", cfg.Name)
	}
	url := strings.TrimSpace(cfg.HTTPURL)
	if url == "" {
		url = strings.TrimSpace(cfg.URL)
	}
	if url != "" {
		return buildHTTPTransport(ctx, cfg, url, baseEnv)
	}
	if strings.TrimSpace(cfg.TCP) != "" {
		return nil, fmt.Errorf("server %q: tcp transport not supported in v1", cfg.Name)
	}
	return nil, fmt.Errorf("server %q: no transport configured (need command or url/httpUrl)", cfg.Name)
}

func buildStdioTransport(cfg ServerConfig, baseEnv []string) (sdkmcp.Transport, error) {
	command := resolveInSlicePATH(cfg.Command, baseEnv)
	cmd := exec.Command(command, cfg.Args...)
	if cfg.Cwd != "" {
		cmd.Dir = cfg.Cwd
	}
	if baseEnv != nil {
		cmd.Env = append(slices.Clone(baseEnv), flattenEnv(cfg.Env)...)
	} else if len(cfg.Env) > 0 {
		cmd.Env = append(os.Environ(), flattenEnv(cfg.Env)...)
	}
	return &sdkmcp.CommandTransport{Command: cmd}, nil
}

func resolveInSlicePATH(command string, env []string) string {
	if env == nil || command == "" || strings.ContainsAny(command, `/\`) {
		return command
	}
	pathEnv, ok := lookupSliceEnv(env, "PATH")
	if !ok {
		return command
	}
	for _, dir := range strings.Split(pathEnv, string(os.PathListSeparator)) {
		if dir == "" {
			dir = "."
		}
		candidate := dir + string(os.PathSeparator) + command
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return candidate
		}
	}
	return command
}

func buildHTTPTransport(ctx context.Context, cfg ServerConfig, url string, baseEnv []string) (sdkmcp.Transport, error) {
	url = ExpandEnvVarsWith(url, baseEnv)
	headers, err := ResolveHeadersWithEnv(ctx, cfg.Name, cfg.Headers, baseEnv, credentials.ResolveMCPServerBearer, credentials.ResolveMCPServerHeader)
	if err != nil {
		return nil, fmt.Errorf("server %q: %w", cfg.Name, err)
	}
	hasStaticAuth := hasHeaderCaseInsensitive(headers, "Authorization")
	baseRT := http.RoundTripper(headerRoundTripper{base: http.DefaultTransport, headers: headers})

	var oauthHandler *silentOAuthHandler
	if !hasStaticAuth {
		oauthHTTPClient := &http.Client{
			Timeout:   oauthMetadataTimeout,
			Transport: baseRT,
		}
		oauthHandler = &silentOAuthHandler{
			serverName: cfg.Name,
			serverURL:  url,
			httpClient: oauthHTTPClient,
		}
	}

	sseRT := baseRT
	if oauthHandler != nil {
		sseRT = oauthRoundTripper{base: baseRT, handler: oauthHandler}
	}
	sseClient := &http.Client{
		Timeout:   cfg.Timeout,
		Transport: sseRT,
	}
	streamableClient := &http.Client{
		Timeout:   cfg.Timeout,
		Transport: baseRT,
	}

	switch strings.ToLower(strings.TrimSpace(cfg.Type)) {
	case "sse":
		return &sdkmcp.SSEClientTransport{Endpoint: url, HTTPClient: sseClient}, nil
	case "http", "":
		if strings.EqualFold(cfg.Type, "") && strings.Contains(strings.ToLower(url), "/sse") {
			return &sdkmcp.SSEClientTransport{Endpoint: url, HTTPClient: sseClient}, nil
		}
		t := &sdkmcp.StreamableClientTransport{Endpoint: url, HTTPClient: streamableClient}
		if oauthHandler != nil {
			t.OAuthHandler = oauthHandler
		}
		return t, nil
	default:
		t := &sdkmcp.StreamableClientTransport{Endpoint: url, HTTPClient: streamableClient}
		if oauthHandler != nil {
			t.OAuthHandler = oauthHandler
		}
		return t, nil
	}
}

func hasHeaderCaseInsensitive(headers map[string]string, target string) bool {
	for k, v := range headers {
		if strings.EqualFold(k, target) && strings.TrimSpace(v) != "" {
			return true
		}
	}
	return false
}

type headerRoundTripper struct {
	base    http.RoundTripper
	headers map[string]string
}

func (h headerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	base := h.base
	if base == nil {
		base = http.DefaultTransport
	}
	if len(h.headers) == 0 {
		return base.RoundTrip(req)
	}
	cloned := req.Clone(req.Context())
	for k, v := range h.headers {
		cloned.Header.Set(k, v)
	}
	return base.RoundTrip(cloned)
}

func flattenEnv(env map[string]string) []string {
	out := make([]string, 0, len(env))
	for k, v := range env {
		out = append(out, k+"="+ExpandEnvVars(v))
	}
	return out
}

func flattenEnvWithBase(env map[string]string, baseEnv []string) []string {
	out := make([]string, 0, len(env))
	for k, v := range env {
		out = append(out, k+"="+ExpandEnvVarsWith(v, baseEnv))
	}
	return out
}

// ServerStatus tracks connection state for an MCP server.
type ServerStatus string

const (
	ServerDisconnected ServerStatus = "disconnected"
	ServerConnecting   ServerStatus = "connecting"
	ServerConnected    ServerStatus = "connected"
	ServerDisabled     ServerStatus = "disabled"
	ServerAuthRequired ServerStatus = "auth_required"
)

// ServerState holds runtime info for one MCP server.
type ServerState struct {
	Name      string
	Status    ServerStatus
	LastError string
	ToolCount int
	Config    ServerConfig
}

// Client wraps a single MCP server session.
//
// cfg is immutable after construction. The mutable fields (session, status,
// lastErr) are guarded by mu because the manager copies *Client pointers under
// its own lock and then uses them off-lock (ListAllTools/CallTool on worker
// goroutines), which can race a concurrent Reload→closeLocked→Close() that nils
// the session. Methods snapshot the session under the lock and run the network
// call off-lock, so closing never blocks on an in-flight request and an
// in-flight request never dereferences a nil session.
type Client struct {
	cfg     ServerConfig
	mu      sync.RWMutex
	session Session
	status  ServerStatus
	lastErr string
}

// snapshotSession returns the current session pointer under the read lock.
func (c *Client) snapshotSession() Session {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.session
}

// NewClient connects to an MCP server using connector.
func NewClient(ctx context.Context, cfg ServerConfig, connector Connector) (*Client, error) {
	if cfg.Disabled {
		return &Client{cfg: cfg, status: ServerDisabled}, nil
	}
	c := &Client{cfg: cfg, status: ServerConnecting}
	session, err := connector.Connect(ctx, cfg)
	if err != nil {
		if errors.Is(err, ErrOAuthAuthorizationRequired) {
			c.status = ServerAuthRequired
		} else {
			c.status = ServerDisconnected
		}
		c.lastErr = err.Error()
		return c, err
	}
	c.session = session
	c.status = ServerConnected
	return c, nil
}

// Close terminates the MCP session. It detaches the session under the lock and
// closes it off-lock so a concurrent in-flight ListAllTools/CallTool (which
// holds its own session snapshot) is never blocked by Close and never observes a
// torn pointer write.
func (c *Client) Close() error {
	c.mu.Lock()
	session := c.session
	c.session = nil
	c.status = ServerDisconnected
	c.mu.Unlock()
	if session == nil {
		return nil
	}
	return session.Close()
}

// ListTools returns tools exposed by the server after include/exclude filtering.
func (c *Client) ListTools(ctx context.Context) ([]*sdkmcp.Tool, error) {
	all, err := c.ListAllTools(ctx)
	if err != nil {
		return nil, err
	}
	return filterTools(all, c.cfg.IncludeTools, c.cfg.ExcludeTools), nil
}

// ListAllTools returns every tool the server exposes, without applying the
// include/exclude filter. The tool inventory UI uses this to show all tools and
// their enabled state.
func (c *Client) ListAllTools(ctx context.Context) ([]*sdkmcp.Tool, error) {
	session := c.snapshotSession()
	if session == nil {
		return nil, fmt.Errorf("mcp server %q not connected", c.cfg.Name)
	}
	ctx, cancel := context.WithTimeout(ctx, c.cfg.Timeout)
	defer cancel()
	result, err := session.ListTools(ctx, &sdkmcp.ListToolsParams{})
	if err != nil {
		c.mu.Lock()
		c.lastErr = err.Error()
		if errors.Is(err, ErrOAuthAuthorizationRequired) {
			c.status = ServerAuthRequired
		}
		c.mu.Unlock()
		return nil, fmt.Errorf("list tools %q: %w", c.cfg.Name, err)
	}
	return result.Tools, nil
}

// Config returns the server's runtime configuration.
func (c *Client) Config() ServerConfig { return c.cfg }

// CallTool invokes a tool on the server.
func (c *Client) CallTool(ctx context.Context, toolName string, args map[string]any) (*sdkmcp.CallToolResult, error) {
	session := c.snapshotSession()
	if session == nil {
		return nil, fmt.Errorf("mcp server %q not connected", c.cfg.Name)
	}
	ctx, cancel := context.WithTimeout(ctx, c.cfg.Timeout)
	defer cancel()
	res, err := session.CallTool(ctx, &sdkmcp.CallToolParams{Name: toolName, Arguments: args})
	if err != nil && errors.Is(err, ErrOAuthAuthorizationRequired) {
		c.mu.Lock()
		c.status = ServerAuthRequired
		c.lastErr = err.Error()
		c.mu.Unlock()
	}
	return res, err
}

// State returns the current server state snapshot. status/lastErr are read under
// the lock so it is safe to call concurrently with Close/ListAllTools.
func (c *Client) State(toolCount int) ServerState {
	c.mu.RLock()
	status := c.status
	lastErr := c.lastErr
	c.mu.RUnlock()
	return ServerState{
		Name:      c.cfg.Name,
		Status:    status,
		LastError: lastErr,
		ToolCount: toolCount,
		Config:    c.cfg,
	}
}

func filterTools(tools []*sdkmcp.Tool, include, exclude []string) []*sdkmcp.Tool {
	if len(include) == 0 && len(exclude) == 0 {
		return tools
	}
	includeSet := toSet(include)
	excludeSet := toSet(exclude)
	out := make([]*sdkmcp.Tool, 0, len(tools))
	for _, tool := range tools {
		if len(includeSet) > 0 {
			if _, ok := includeSet[tool.Name]; !ok {
				continue
			}
		}
		if _, blocked := excludeSet[tool.Name]; blocked {
			continue
		}
		out = append(out, tool)
	}
	return out
}

func toSet(items []string) map[string]struct{} {
	if len(items) == 0 {
		return nil
	}
	out := make(map[string]struct{}, len(items))
	for _, item := range items {
		out[item] = struct{}{}
	}
	return out
}
