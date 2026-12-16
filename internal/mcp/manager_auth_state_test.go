package mcp

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/undeadindustries/sagittarius/internal/config"
)

// expiringSession succeeds until expired is set, then fails every call with
// an OAuth sign-in error, mimicking a token revoked mid-session.
type expiringSession struct {
	expired atomic.Bool
}

func (s *expiringSession) authErr() error {
	return fmt.Errorf("transport: %w for %q", ErrOAuthAuthorizationRequired, "remote")
}

func (s *expiringSession) ListTools(context.Context, *sdkmcp.ListToolsParams) (*sdkmcp.ListToolsResult, error) {
	if s.expired.Load() {
		return nil, s.authErr()
	}
	return &sdkmcp.ListToolsResult{Tools: []*sdkmcp.Tool{{Name: "ping", InputSchema: map[string]any{"type": "object"}}}}, nil
}

func (s *expiringSession) CallTool(context.Context, *sdkmcp.CallToolParams) (*sdkmcp.CallToolResult, error) {
	if s.expired.Load() {
		return nil, s.authErr()
	}
	return &sdkmcp.CallToolResult{Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: "pong"}}}, nil
}

func (s *expiringSession) Close() error { return nil }

type expiringConnector struct{ session *expiringSession }

func (c *expiringConnector) Connect(context.Context, ServerConfig) (Session, error) {
	return c.session, nil
}

func TestManagerSurfacesMidSessionAuthRequired(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		trigger func(t *testing.T, mgr *Manager)
	}{
		{
			name: "CallTool 401 flips States",
			trigger: func(t *testing.T, mgr *Manager) {
				t.Helper()
				mgr.mu.Lock()
				client := mgr.clients["remote"]
				mgr.mu.Unlock()
				if _, err := client.CallTool(context.Background(), "ping", nil); !errors.Is(err, ErrOAuthAuthorizationRequired) {
					t.Fatalf("CallTool error = %v, want ErrOAuthAuthorizationRequired", err)
				}
			},
		},
		{
			name: "ToolInventory 401 reports auth_required",
			trigger: func(t *testing.T, mgr *Manager) {
				t.Helper()
				inv := mgr.ToolInventory(context.Background())
				if len(inv) != 1 || inv[0].Status != ServerAuthRequired {
					t.Fatalf("ToolInventory = %+v, want auth_required", inv)
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			session := &expiringSession{}
			mgr := NewManager(ManagerConfig{Connector: &expiringConnector{session: session}})
			t.Cleanup(func() {
				if err := mgr.Close(); err != nil {
					t.Errorf("Close: %v", err)
				}
			})
			servers := map[string]config.MCPServerConfig{"remote": {HTTPURL: "https://mcp.example.com/mcp"}}
			if err := mgr.Reload(context.Background(), servers, false); err != nil {
				t.Fatalf("Reload: %v", err)
			}
			if st := mgr.States(); len(st) != 1 || st[0].Status != ServerConnected {
				t.Fatalf("initial States = %+v, want connected", st)
			}

			session.expired.Store(true)
			tt.trigger(t, mgr)

			st := mgr.States()
			if len(st) != 1 || st[0].Status != ServerAuthRequired || st[0].LastError == "" {
				t.Fatalf("States after expiry = %+v, want auth_required with error", st)
			}
			inv := mgr.ToolInventory(context.Background())
			if len(inv) != 1 || inv[0].Status != ServerAuthRequired {
				t.Fatalf("ToolInventory after expiry = %+v, want auth_required", inv)
			}
		})
	}
}
