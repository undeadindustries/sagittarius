package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/tlsca"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

// TestEveryProtocolMethodClassified parses pkg/protocol/methods.go and verifies
// that every client-to-daemon Method* constant has an explicit authorization
// classification in daemonMethodPolicies (fail-closed gate against forgotten
// future methods).
func TestEveryProtocolMethodClassified(t *testing.T) {
	methodsPath := filepath.Join("..", "..", "pkg", "protocol", "methods.go")
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, methodsPath, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", methodsPath, err)
	}

	found := make(map[string]string)
	for _, decl := range file.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.CONST {
			continue
		}
		for _, spec := range gd.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, ident := range vs.Names {
				if !strings.HasPrefix(ident.Name, "Method") || strings.HasPrefix(ident.Name, "MethodHost") {
					continue
				}
				if i >= len(vs.Values) {
					continue
				}
				lit, ok := vs.Values[i].(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					continue
				}
				val, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Fatalf("unquote %s: %v", ident.Name, err)
				}
				found[val] = ident.Name
			}
		}
	}

	if len(found) == 0 {
		t.Fatal("parsed zero Method* constants from pkg/protocol/methods.go")
	}

	for method, constName := range found {
		if _, ok := daemonMethodPolicies[method]; !ok {
			t.Errorf("protocol constant %s (%q) is missing from daemonMethodPolicies", constName, method)
		}
	}
	for method := range daemonMethodPolicies {
		if _, ok := found[method]; !ok {
			t.Errorf("daemonMethodPolicies contains stale/unknown method %q not in pkg/protocol/methods.go", method)
		}
	}
}

func TestAuthorizeMatrix(t *testing.T) {
	t.Setenv("SAGITTARIUS_HOME", t.TempDir())
	srv, err := NewServer(ServerOptions{SkipLoginShellEnv: true})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	// Seed a synthetic local managedSession with one confirm and one ask
	// interaction so we can test interaction/respond authorization deterministically.
	ms := &managedSession{
		interactions: map[string]*pendingInteraction{
			"int-ask":     {payload: protocol.InteractionPayload{Kind: protocol.InteractionAsk}},
			"int-confirm": {payload: protocol.InteractionPayload{Kind: protocol.InteractionConfirm}},
		},
	}
	srv.mu.Lock()
	srv.sessions["sess-1"] = ms
	srv.mu.Unlock()
	t.Cleanup(func() {
		srv.mu.Lock()
		delete(srv.sessions, "sess-1")
		srv.mu.Unlock()
	})

	tcpCtx := func(caps ...tlsca.Cap) context.Context {
		return withPrincipal(context.Background(), principal{
			transport:   transportTCP,
			certName:    "test-client",
			fingerprint: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			remoteAddr:  "127.0.0.1:54321",
			caps:        tlsca.ExpandCaps(caps),
		})
	}
	unixCtx := withPrincipal(context.Background(), localPrincipal(transportUnix))

	cases := []struct {
		name     string
		ctx      context.Context
		method   string
		params   any
		wantCode int // 0 means allowed
	}{
		{name: "unix allows local-only reload", ctx: unixCtx, method: protocol.MethodDaemonTLSReload, wantCode: 0},
		{name: "unix allows admin settings/set", ctx: unixCtx, method: protocol.MethodSettingsSet, wantCode: 0},

		{name: "tcp unclassified method denied", ctx: tcpCtx(tlsca.CapAdmin, tlsca.CapApprove), method: "unknown/method", wantCode: protocol.ErrCodePermissionDenied},
		{name: "tcp admin denied local-only reload", ctx: tcpCtx(tlsca.CapAdmin, tlsca.CapApprove), method: protocol.MethodDaemonTLSReload, wantCode: protocol.ErrCodePermissionDenied},

		{name: "read allows daemon/info", ctx: tcpCtx(tlsca.CapRead), method: protocol.MethodDaemonInfo, wantCode: 0},
		{name: "read denied session/prompt", ctx: tcpCtx(tlsca.CapRead), method: protocol.MethodSessionPrompt, wantCode: protocol.ErrCodeCapabilityRequired},

		{name: "prompt allows session/new default local", ctx: tcpCtx(tlsca.CapPrompt), method: protocol.MethodSessionNew, params: protocol.SessionNewParams{Root: "/tmp"}, wantCode: 0},
		{name: "prompt denied session/new yolo", ctx: tcpCtx(tlsca.CapPrompt), method: protocol.MethodSessionNew, params: protocol.SessionNewParams{Root: "/tmp", Yolo: true}, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "prompt denied session/new non-default approval", ctx: tcpCtx(tlsca.CapPrompt), method: protocol.MethodSessionNew, params: protocol.SessionNewParams{Root: "/tmp", Approval: "yolo"}, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "prompt denied session/new remote host", ctx: tcpCtx(tlsca.CapPrompt), method: protocol.MethodSessionNew, params: protocol.SessionNewParams{Root: "/tmp", HostID: "devbox"}, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "approve allows session/new yolo", ctx: tcpCtx(tlsca.CapApprove), method: protocol.MethodSessionNew, params: protocol.SessionNewParams{Root: "/tmp", Yolo: true}, wantCode: 0},
		{name: "approve allows session/yolo", ctx: tcpCtx(tlsca.CapApprove), method: protocol.MethodSessionYolo, wantCode: 0},
		{name: "prompt denied session/yolo", ctx: tcpCtx(tlsca.CapPrompt), method: protocol.MethodSessionYolo, wantCode: protocol.ErrCodeCapabilityRequired},

		{name: "prompt allows interaction/respond ask", ctx: tcpCtx(tlsca.CapPrompt), method: protocol.MethodInteractionRespond, params: protocol.InteractionRespondParams{SessionID: "sess-1", InteractionID: "int-ask"}, wantCode: 0},
		{name: "prompt denied interaction/respond confirm", ctx: tcpCtx(tlsca.CapPrompt), method: protocol.MethodInteractionRespond, params: protocol.InteractionRespondParams{SessionID: "sess-1", InteractionID: "int-confirm"}, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "prompt denied interaction/respond unknown fails closed", ctx: tcpCtx(tlsca.CapPrompt), method: protocol.MethodInteractionRespond, params: protocol.InteractionRespondParams{SessionID: "sess-1", InteractionID: "int-remote"}, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "approve allows interaction/respond confirm", ctx: tcpCtx(tlsca.CapApprove), method: protocol.MethodInteractionRespond, params: protocol.InteractionRespondParams{SessionID: "sess-1", InteractionID: "int-confirm"}, wantCode: 0},

		{name: "prompt allows safe ops/invoke diff", ctx: tcpCtx(tlsca.CapPrompt), method: protocol.MethodOpsInvoke, params: protocol.OpsInvokeParams{Op: "/diff"}, wantCode: 0},
		{name: "prompt denied unsafe ops/invoke mcp", ctx: tcpCtx(tlsca.CapPrompt), method: protocol.MethodOpsInvoke, params: protocol.OpsInvokeParams{Op: "/mcp"}, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "approve denied unsafe ops/invoke settings", ctx: tcpCtx(tlsca.CapApprove), method: protocol.MethodOpsInvoke, params: protocol.OpsInvokeParams{Op: "/settings"}, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "admin allows unsafe ops/invoke mcp", ctx: tcpCtx(tlsca.CapAdmin), method: protocol.MethodOpsInvoke, params: protocol.OpsInvokeParams{Op: "/mcp"}, wantCode: 0},

		{name: "approve denied settings/set", ctx: tcpCtx(tlsca.CapApprove), method: protocol.MethodSettingsSet, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "approve denied mcp/save", ctx: tcpCtx(tlsca.CapApprove), method: protocol.MethodMCPSave, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "approve denied providers/secret", ctx: tcpCtx(tlsca.CapApprove), method: protocol.MethodProvidersSecret, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "admin allows settings/set", ctx: tcpCtx(tlsca.CapAdmin), method: protocol.MethodSettingsSet, wantCode: 0},
		{name: "admin allows mcp/save", ctx: tcpCtx(tlsca.CapAdmin), method: protocol.MethodMCPSave, wantCode: 0},
		{name: "admin denied session/yolo without approve", ctx: tcpCtx(tlsca.CapAdmin), method: protocol.MethodSessionYolo, wantCode: protocol.ErrCodeCapabilityRequired},

		{name: "read denied remote settings/get", ctx: tcpCtx(tlsca.CapRead), method: protocol.MethodSettingsGet, params: protocol.SettingsGetParams{HostID: "devbox"}, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "approve allows remote project/open", ctx: tcpCtx(tlsca.CapApprove), method: protocol.MethodProjectOpen, params: protocol.ProjectOpenParams{HostID: "devbox", Root: "/srv/app"}, wantCode: 0},
		{name: "prompt denied project/create gitInit", ctx: tcpCtx(tlsca.CapPrompt), method: protocol.MethodProjectCreate, params: protocol.ProjectCreateParams{Path: "/tmp/p", GitInit: true}, wantCode: protocol.ErrCodeCapabilityRequired},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var raw json.RawMessage
			if tc.params != nil {
				b, err := json.Marshal(tc.params)
				if err != nil {
					t.Fatalf("marshal params: %v", err)
				}
				raw = b
			}
			err := srv.authorize(tc.ctx, tc.method, raw)
			if tc.wantCode == 0 {
				if err != nil {
					t.Fatalf("expected allow, got error: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected error code %d, got nil", tc.wantCode)
			}
			var rpcErr *jsonrpc.RPCError
			if !errors.As(err, &rpcErr) {
				t.Fatalf("expected *jsonrpc.RPCError, got %T: %v", err, err)
			}
			if rpcErr.Code != tc.wantCode {
				t.Fatalf("error code = %d, want %d (msg=%q)", rpcErr.Code, tc.wantCode, rpcErr.Message)
			}
		})
	}
}
