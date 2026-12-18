package daemon_test

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/undeadindustries/sagittarius/internal/daemon"
	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

// mutableMCPHTTPServer serves a real Streamable HTTP MCP server whose exposed
// tools can be mutated between reloads, modeling an MCP server upgraded on
// disk or remotely while multiple Sagittarius chat sessions stay open.
type mutableMCPHTTPServer struct {
	mu       sync.Mutex
	tools    []string
	initHits atomic.Int32
	srv      *httptest.Server
}

func startMutableMCPHTTPServer(t *testing.T, initialTools ...string) *mutableMCPHTTPServer {
	t.Helper()
	m := &mutableMCPHTTPServer{tools: append([]string(nil), initialTools...)}
	handler := sdkmcp.NewStreamableHTTPHandler(func(*http.Request) *sdkmcp.Server {
		m.initHits.Add(1)
		s := sdkmcp.NewServer(&sdkmcp.Implementation{Name: "mutable-test", Version: "1.0.0"}, nil)
		m.mu.Lock()
		names := append([]string(nil), m.tools...)
		m.mu.Unlock()
		for _, toolName := range names {
			tn := toolName
			s.AddTool(&sdkmcp.Tool{
				Name:        tn,
				Description: "test tool " + tn,
				InputSchema: map[string]any{"type": "object"},
			}, func(_ context.Context, _ *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
				return &sdkmcp.CallToolResult{
					Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: "ok:" + tn}},
				}, nil
			})
		}
		return s
	}, nil)
	m.srv = httptest.NewServer(handler)
	t.Cleanup(m.srv.Close)
	return m
}

func (m *mutableMCPHTTPServer) setTools(names ...string) {
	m.mu.Lock()
	m.tools = append([]string(nil), names...)
	m.mu.Unlock()
}

func waitForMCPToolState(
	t *testing.T,
	ctx context.Context,
	cli *client.Client,
	sessionID string,
	serverName string,
	want map[string]bool,
) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var last map[string]bool
	for time.Now().Before(deadline) {
		res, err := cli.ToolsList(ctx, sessionID)
		if err == nil {
			got := make(map[string]bool)
			for _, grp := range res.Servers {
				if grp.Server != serverName {
					continue
				}
				for _, tool := range grp.Tools {
					got[tool.Name] = tool.Enabled
				}
			}
			last = got
			if len(got) == len(want) {
				match := true
				for k, v := range want {
					if gv, ok := got[k]; !ok || gv != v {
						match = false
						break
					}
				}
				if match {
					return
				}
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	mcpList, _ := cli.MCPList(ctx, sessionID)
	t.Fatalf("session %s server %q tools = %v, want %v (mcpList=%+v)", sessionID, serverName, last, want, mcpList)
}

func waitForMCPServerDisabled(
	t *testing.T,
	ctx context.Context,
	cli *client.Client,
	sessionID string,
	serverName string,
	wantDisabled bool,
) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var lastStatus string
	var lastDisabled bool
	for time.Now().Before(deadline) {
		res, err := cli.MCPList(ctx, sessionID)
		if err == nil {
			for _, s := range res.Servers {
				if s.Name == serverName {
					lastStatus = s.Status
					lastDisabled = s.Disabled
					if s.Disabled == wantDisabled && (!wantDisabled || s.Status == "disabled") {
						return
					}
				}
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("session %s server %q disabled=%v status=%q, want disabled=%v", sessionID, serverName, lastDisabled, lastStatus, wantDisabled)
}

func TestMCPReloadAndMutationsFanOutAcrossSessions(t *testing.T) {
	llm := startOverlayMockServer(t)
	globalMCP := startMutableMCPHTTPServer(t, "alpha_v1")
	projMCP := startMutableMCPHTTPServer(t, "proj_v1")

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)

	proj1 := t.TempDir()
	proj2 := t.TempDir()
	if err := os.MkdirAll(filepath.Join(proj1, ".sagittarius"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(proj2, ".sagittarius"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proj1, ".sagittarius", "settings.json"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proj2, ".sagittarius", "settings.json"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	srv, err := daemon.NewServer(daemon.ServerOptions{
		SkipLoginShellEnv: true,
		CoalesceWindow:    5 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	c1, c2 := net.Pipe()
	go srv.ServeStream(ctx, c1)
	cli := client.New(c2)
	go func() { _ = cli.Serve(ctx) }()
	t.Cleanup(func() { _ = cli.Close() })

	if _, err := cli.Initialize(ctx, protocol.PeerInfo{Name: "fanout-test", Version: "1"}); err != nil {
		t.Fatalf("Initialize: %v", err)
	}

	// Open 3 live chats: A & B in proj1, C in proj2.
	sessA, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: proj1})
	if err != nil {
		t.Fatalf("SessionNew A: %v", err)
	}
	prep, err := cli.OnboardingPrepare(ctx, protocol.OnboardingPrepareParams{
		SessionID: sessA.SessionID,
		Kind:      "custom",
		BaseURL:   llm.URL + "/v1",
		APIKey:    "test-secret-key",
	})
	if err != nil {
		t.Fatalf("OnboardingPrepare: %v", err)
	}
	if _, err := cli.OnboardingComplete(ctx, protocol.OnboardingCompleteParams{
		SessionID:  sessA.SessionID,
		ProviderID: prep.ProviderID,
		Model:      "mock-alpha",
	}); err != nil {
		t.Fatalf("OnboardingComplete: %v", err)
	}
	sessB, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: proj1})
	if err != nil {
		t.Fatalf("SessionNew B: %v", err)
	}
	sessC, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: proj2})
	if err != nil {
		t.Fatalf("SessionNew C: %v", err)
	}

	// 0. Save a global MCP server and a proj1-scoped MCP server from Chat A;
	//    sibling chats must discover them via MCPSave fan-out without manual reload.
	if err := cli.MCPSave(ctx, protocol.MCPSaveParams{
		SessionID: sessA.SessionID,
		Scope:     "global",
		Form: protocol.MCPServerForm{
			Name:      "shared",
			Transport: "http",
			URL:       globalMCP.srv.URL,
			Timeout:   "10000",
		},
	}); err != nil {
		t.Fatalf("MCPSave(global shared): %v", err)
	}
	if err := cli.MCPSave(ctx, protocol.MCPSaveParams{
		SessionID: sessA.SessionID,
		Scope:     "project",
		Form: protocol.MCPServerForm{
			Name:      "localproj",
			Transport: "http",
			URL:       projMCP.srv.URL,
			Timeout:   "10000",
		},
	}); err != nil {
		t.Fatalf("MCPSave(project localproj): %v", err)
	}

	// All 3 sessions initially discover alpha_v1 from the shared MCP server.
	for _, sid := range []string{sessA.SessionID, sessB.SessionID, sessC.SessionID} {
		waitForMCPToolState(t, ctx, cli, sid, "shared", map[string]bool{"alpha_v1": true})
	}
	// Sessions A and B also see proj1's project-scoped MCP server.
	waitForMCPToolState(t, ctx, cli, sessA.SessionID, "localproj", map[string]bool{"proj_v1": true})
	waitForMCPToolState(t, ctx, cli, sessB.SessionID, "localproj", map[string]bool{"proj_v1": true})

	// 1. Update shared MCP server and trigger mcp/reload ONLY from Chat A.
	//    Both sibling chats (B in same project, C in another project) must pick up alpha_v2.
	globalMCP.setTools("alpha_v2", "extra_tool")
	if _, err := cli.MCPReload(ctx, sessA.SessionID); err != nil {
		t.Fatalf("MCPReload(A): %v", err)
	}
	wantV2 := map[string]bool{"alpha_v2": true, "extra_tool": true}
	for _, sid := range []string{sessA.SessionID, sessB.SessionID, sessC.SessionID} {
		waitForMCPToolState(t, ctx, cli, sid, "shared", wantV2)
	}

	// 2. Update shared MCP server again and trigger /mcp reload via ops/invoke on Chat A.
	//    Sibling chats B and C must also pick up alpha_v3.
	globalMCP.setTools("alpha_v3", "extra_tool")
	if _, err := cli.OpsInvoke(ctx, protocol.OpsInvokeParams{
		SessionID: sessA.SessionID,
		Path:      []string{"mcp", "reload"},
	}); err != nil {
		t.Fatalf("OpsInvoke(/mcp reload): %v", err)
	}
	wantV3 := map[string]bool{"alpha_v3": true, "extra_tool": true}
	for _, sid := range []string{sessA.SessionID, sessB.SessionID, sessC.SessionID} {
		waitForMCPToolState(t, ctx, cli, sid, "shared", wantV3)
	}

	// 3. Disable one MCP tool via tools/toggle on Chat A: sibling chats B and C
	//    must pick up the filter via onSettingsChanged -> RebuildRunner without
	//    reconnecting to the HTTP MCP server.
	hitsBeforeToggle := globalMCP.initHits.Load()
	disable := false
	if err := cli.ToolsToggle(ctx, protocol.ToolsToggleParams{
		SessionID: sessA.SessionID,
		Server:    "shared",
		Tool:      "extra_tool",
		Enabled:   &disable,
	}); err != nil {
		t.Fatalf("ToolsToggle(A): %v", err)
	}
	wantFiltered := map[string]bool{"alpha_v3": true, "extra_tool": false}
	for _, sid := range []string{sessA.SessionID, sessB.SessionID, sessC.SessionID} {
		waitForMCPToolState(t, ctx, cli, sid, "shared", wantFiltered)
	}
	if got := globalMCP.initHits.Load(); got != hitsBeforeToggle {
		t.Fatalf("tools/toggle Enabled reconnected MCP server %d time(s); want 0", got-hitsBeforeToggle)
	}

	// 4. Project-scoped MCP toggle in proj1 (Chat A) must propagate to Chat B
	//    (same project) without reloading unrelated Chat C (proj2).
	hitsBeforeProjToggle := globalMCP.initHits.Load()
	if err := cli.MCPToggle(ctx, protocol.MCPToggleParams{
		SessionID: sessA.SessionID,
		Name:      "localproj",
		Disabled:  true,
	}); err != nil {
		t.Fatalf("MCPToggle(proj1, disable): %v", err)
	}
	waitForMCPServerDisabled(t, ctx, cli, sessA.SessionID, "localproj", true)
	waitForMCPServerDisabled(t, ctx, cli, sessB.SessionID, "localproj", true)
	// Give any stray fan-out a moment to show up, then verify Chat C (proj2)
	// did not get reloaded (only Chat A and Chat B in proj1 reconnect: <= 2).
	time.Sleep(100 * time.Millisecond)
	if delta := globalMCP.initHits.Load() - hitsBeforeProjToggle; delta > 2 {
		t.Fatalf("project-scoped toggle reloaded unrelated proj2 session: shared reconnects=%d, want <= 2", delta)
	}

	// 5. Global-scoped MCP toggle on Chat A must propagate to both Chat B and Chat C.
	if err := cli.MCPToggle(ctx, protocol.MCPToggleParams{
		SessionID: sessA.SessionID,
		Name:      "shared",
		Disabled:  true,
	}); err != nil {
		t.Fatalf("MCPToggle(global, disable): %v", err)
	}
	for _, sid := range []string{sessA.SessionID, sessB.SessionID, sessC.SessionID} {
		waitForMCPServerDisabled(t, ctx, cli, sid, "shared", true)
	}
}
