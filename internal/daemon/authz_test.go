package daemon

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/agent"
	"github.com/undeadindustries/sagittarius/internal/engine"
	"github.com/undeadindustries/sagittarius/internal/storage"
	"github.com/undeadindustries/sagittarius/internal/tlsca"
	"github.com/undeadindustries/sagittarius/internal/ui"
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

	// Seed synthetic local, yolo, and proxied brain-remote sessions.
	ms := &managedSession{
		interactions: map[string]*pendingInteraction{
			"int-ask":     {payload: protocol.InteractionPayload{Kind: protocol.InteractionAsk}},
			"int-confirm": {payload: protocol.InteractionPayload{Kind: protocol.InteractionConfirm}},
		},
	}
	yoloMS := &managedSession{
		testElevatedApproval: true,
	}
	remotePS := &proxiedRemoteSession{id: "sess-remote"}
	srv.mu.Lock()
	srv.sessions["sess-1"] = ms
	srv.sessions["sess-yolo"] = yoloMS
	srv.proxiedSessions["sess-remote"] = remotePS
	srv.mu.Unlock()
	t.Cleanup(func() {
		srv.mu.Lock()
		delete(srv.sessions, "sess-1")
		delete(srv.sessions, "sess-yolo")
		delete(srv.proxiedSessions, "sess-remote")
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
		{name: "approve denied mcp/oauthStart", ctx: tcpCtx(tlsca.CapApprove), method: protocol.MethodMCPOAuthStart, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "approve denied providers/secret", ctx: tcpCtx(tlsca.CapApprove), method: protocol.MethodProvidersSecret, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "admin allows settings/set", ctx: tcpCtx(tlsca.CapAdmin), method: protocol.MethodSettingsSet, wantCode: 0},
		{name: "admin allows mcp/save", ctx: tcpCtx(tlsca.CapAdmin), method: protocol.MethodMCPSave, wantCode: 0},
		{name: "admin allows mcp/oauthStart", ctx: tcpCtx(tlsca.CapAdmin), method: protocol.MethodMCPOAuthStart, wantCode: 0},
		{name: "admin denied session/yolo without approve", ctx: tcpCtx(tlsca.CapAdmin), method: protocol.MethodSessionYolo, wantCode: protocol.ErrCodeCapabilityRequired},

		{name: "read denied remote settings/get", ctx: tcpCtx(tlsca.CapRead), method: protocol.MethodSettingsGet, params: protocol.SettingsGetParams{HostID: "devbox"}, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "read denied ssh:// URI settings/get", ctx: tcpCtx(tlsca.CapRead), method: protocol.MethodSettingsGet, params: protocol.SettingsGetParams{Root: "ssh://devbox/srv/app"}, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "read denied remote session/list", ctx: tcpCtx(tlsca.CapRead), method: protocol.MethodSessionList, params: protocol.SessionListParams{HostID: "devbox"}, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "read denied ssh:// URI session/list", ctx: tcpCtx(tlsca.CapRead), method: protocol.MethodSessionList, params: protocol.SessionListParams{Root: "ssh://devbox/srv/app"}, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "prompt denied ssh:// URI session/new", ctx: tcpCtx(tlsca.CapPrompt), method: protocol.MethodSessionNew, params: protocol.SessionNewParams{Root: "ssh://devbox/srv/app"}, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "prompt denied hostId=local session/new", ctx: tcpCtx(tlsca.CapPrompt), method: protocol.MethodSessionNew, params: protocol.SessionNewParams{HostID: "local", Root: "/tmp"}, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "approve allows remote project/open", ctx: tcpCtx(tlsca.CapApprove), method: protocol.MethodProjectOpen, params: protocol.ProjectOpenParams{HostID: "devbox", Root: "/srv/app"}, wantCode: 0},
		{name: "prompt denied project/create gitInit", ctx: tcpCtx(tlsca.CapPrompt), method: protocol.MethodProjectCreate, params: protocol.ProjectCreateParams{Path: "/tmp/p", GitInit: true}, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "prompt denied project/create plain", ctx: tcpCtx(tlsca.CapPrompt), method: protocol.MethodProjectCreate, params: protocol.ProjectCreateParams{Path: "/tmp/p"}, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "approve allows project/create", ctx: tcpCtx(tlsca.CapApprove), method: protocol.MethodProjectCreate, params: protocol.ProjectCreateParams{Path: "/tmp/p"}, wantCode: 0},

		// Finding 1: session/prompt !cmd, /run, and admin slash commands require CapAdmin.
		{name: "prompt allows plain session/prompt", ctx: tcpCtx(tlsca.CapPrompt), method: protocol.MethodSessionPrompt, params: protocol.PromptParams{SessionID: "sess-1", Content: []protocol.ContentBlock{{Type: protocol.ContentText, Text: "hello"}}}, wantCode: 0},
		{name: "prompt allows safe /diff in session/prompt", ctx: tcpCtx(tlsca.CapPrompt), method: protocol.MethodSessionPrompt, params: protocol.PromptParams{SessionID: "sess-1", Content: []protocol.ContentBlock{{Type: protocol.ContentText, Text: "/diff"}}}, wantCode: 0},
		{name: "prompt denied bang !id in session/prompt", ctx: tcpCtx(tlsca.CapPrompt), method: protocol.MethodSessionPrompt, params: protocol.PromptParams{SessionID: "sess-1", Content: []protocol.ContentBlock{{Type: protocol.ContentText, Text: "!id"}}}, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "approve denied bang !id in session/prompt", ctx: tcpCtx(tlsca.CapApprove), method: protocol.MethodSessionPrompt, params: protocol.PromptParams{SessionID: "sess-1", Content: []protocol.ContentBlock{{Type: protocol.ContentText, Text: "!id"}}}, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "prompt denied /run in session/prompt", ctx: tcpCtx(tlsca.CapPrompt), method: protocol.MethodSessionPrompt, params: protocol.PromptParams{SessionID: "sess-1", Content: []protocol.ContentBlock{{Type: protocol.ContentText, Text: "/run id"}}}, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "prompt denied /hooks in session/prompt", ctx: tcpCtx(tlsca.CapPrompt), method: protocol.MethodSessionPrompt, params: protocol.PromptParams{SessionID: "sess-1", Content: []protocol.ContentBlock{{Type: protocol.ContentText, Text: "/hooks trust-all"}}}, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "admin allows /hooks in session/prompt", ctx: tcpCtx(tlsca.CapAdmin), method: protocol.MethodSessionPrompt, params: protocol.PromptParams{SessionID: "sess-1", Content: []protocol.ContentBlock{{Type: protocol.ContentText, Text: "/hooks trust-all"}}}, wantCode: 0},

		// Finding 3: targeting live yolo or proxied remote sessions + shell/input require CapApprove.
		{name: "prompt denied session/prompt on live yolo session", ctx: tcpCtx(tlsca.CapPrompt), method: protocol.MethodSessionPrompt, params: protocol.PromptParams{SessionID: "sess-yolo", Content: []protocol.ContentBlock{{Type: protocol.ContentText, Text: "hi"}}}, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "approve allows session/prompt on live yolo session", ctx: tcpCtx(tlsca.CapApprove), method: protocol.MethodSessionPrompt, params: protocol.PromptParams{SessionID: "sess-yolo", Content: []protocol.ContentBlock{{Type: protocol.ContentText, Text: "hi"}}}, wantCode: 0},
		{name: "prompt denied session/resume targeting live yolo session", ctx: tcpCtx(tlsca.CapPrompt), method: protocol.MethodSessionResume, params: protocol.SessionResumeParams{Ref: "sess-yolo"}, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "prompt denied session/prompt on proxied brain-remote session", ctx: tcpCtx(tlsca.CapPrompt), method: protocol.MethodSessionPrompt, params: protocol.PromptParams{SessionID: "sess-remote", Content: []protocol.ContentBlock{{Type: protocol.ContentText, Text: "hi"}}}, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "read denied session/snapshot on proxied brain-remote session", ctx: tcpCtx(tlsca.CapRead), method: protocol.MethodSessionSnapshot, params: protocol.SessionIDParams{SessionID: "sess-remote"}, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "approve allows session/prompt on proxied brain-remote session", ctx: tcpCtx(tlsca.CapApprove), method: protocol.MethodSessionPrompt, params: protocol.PromptParams{SessionID: "sess-remote", Content: []protocol.ContentBlock{{Type: protocol.ContentText, Text: "hi"}}}, wantCode: 0},
		{name: "prompt denied shell/input", ctx: tcpCtx(tlsca.CapPrompt), method: protocol.MethodShellInput, params: protocol.ShellInputParams{SessionID: "sess-1", Data: "ls\n"}, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "approve allows shell/input", ctx: tcpCtx(tlsca.CapApprove), method: protocol.MethodShellInput, params: protocol.ShellInputParams{SessionID: "sess-1", Data: "ls\n"}, wantCode: 0},

		// Finding 4: global-persisting model/mode/reasoning mutations require CapAdmin.
		{name: "prompt denied models/select", ctx: tcpCtx(tlsca.CapPrompt), method: protocol.MethodModelsSelect, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "prompt denied modes/set", ctx: tcpCtx(tlsca.CapPrompt), method: protocol.MethodModesSet, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "prompt denied reasoning/cycle", ctx: tcpCtx(tlsca.CapPrompt), method: protocol.MethodReasoningCycle, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "admin allows models/select", ctx: tcpCtx(tlsca.CapAdmin), method: protocol.MethodModelsSelect, wantCode: 0},
		{name: "admin without approve denied admin slash on proxied brain-remote session", ctx: tcpCtx(tlsca.CapAdmin), method: protocol.MethodSessionPrompt, params: protocol.PromptParams{SessionID: "sess-remote", Content: []protocol.ContentBlock{{Type: protocol.ContentText, Text: "/hooks trust-all"}}}, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "admin+approve allows admin slash on proxied brain-remote session", ctx: tcpCtx(tlsca.CapAdmin, tlsca.CapApprove), method: protocol.MethodSessionPrompt, params: protocol.PromptParams{SessionID: "sess-remote", Content: []protocol.ContentBlock{{Type: protocol.ContentText, Text: "/hooks trust-all"}}}, wantCode: 0},

		// P1-11: /undo via ops/invoke or session/prompt requires CapApprove (matching changes/undo).
		{name: "prompt denied ops/invoke undo path", ctx: tcpCtx(tlsca.CapPrompt), method: protocol.MethodOpsInvoke, params: protocol.OpsInvokeParams{Path: []string{"undo"}}, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "prompt denied ops/invoke /undo op", ctx: tcpCtx(tlsca.CapPrompt), method: protocol.MethodOpsInvoke, params: protocol.OpsInvokeParams{Op: "/undo"}, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "admin without approve denied ops/invoke undo", ctx: tcpCtx(tlsca.CapAdmin), method: protocol.MethodOpsInvoke, params: protocol.OpsInvokeParams{Path: []string{"undo"}}, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "approve allows ops/invoke undo", ctx: tcpCtx(tlsca.CapApprove), method: protocol.MethodOpsInvoke, params: protocol.OpsInvokeParams{Path: []string{"undo"}}, wantCode: 0},
		{name: "prompt denied /undo in session/prompt", ctx: tcpCtx(tlsca.CapPrompt), method: protocol.MethodSessionPrompt, params: protocol.PromptParams{SessionID: "sess-1", Content: []protocol.ContentBlock{{Type: protocol.ContentText, Text: "/undo"}}}, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "admin without approve denied /undo in session/prompt", ctx: tcpCtx(tlsca.CapAdmin), method: protocol.MethodSessionPrompt, params: protocol.PromptParams{SessionID: "sess-1", Content: []protocol.ContentBlock{{Type: protocol.ContentText, Text: "/undo"}}}, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "approve allows /undo in session/prompt", ctx: tcpCtx(tlsca.CapApprove), method: protocol.MethodSessionPrompt, params: protocol.PromptParams{SessionID: "sess-1", Content: []protocol.ContentBlock{{Type: protocol.ContentText, Text: "/undo"}}}, wantCode: 0},

		// AD-305: /team mutating subcommands via ops/invoke path+args require CapApprove (orthogonal to CapAdmin).
		{name: "admin without approve denied ops/invoke team create-members via args", ctx: tcpCtx(tlsca.CapAdmin), method: protocol.MethodOpsInvoke, params: protocol.OpsInvokeParams{Path: []string{"team"}, Args: "create-members on"}, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "admin without approve denied ops/invoke /team op with create-members args", ctx: tcpCtx(tlsca.CapAdmin), method: protocol.MethodOpsInvoke, params: protocol.OpsInvokeParams{Op: "/team", Args: "create-members on"}, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "approve allows ops/invoke team create-members via args", ctx: tcpCtx(tlsca.CapApprove), method: protocol.MethodOpsInvoke, params: protocol.OpsInvokeParams{Path: []string{"team"}, Args: "create-members on"}, wantCode: 0},

		// P1-10: remote workspace refs on settings/set, settings/clear, project/forget, session/delete, session/archive require CapApprove in addition to CapAdmin.
		{name: "admin without approve denied remote hostId settings/set", ctx: tcpCtx(tlsca.CapAdmin), method: protocol.MethodSettingsSet, params: protocol.SettingsSetParams{Scope: "project", HostID: "devbox", Root: "/srv/app", Key: "ui.theme", Value: "dark"}, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "admin without approve denied ssh:// URI settings/set", ctx: tcpCtx(tlsca.CapAdmin), method: protocol.MethodSettingsSet, params: protocol.SettingsSetParams{Scope: "project", Root: "ssh://devbox/srv/app", Key: "ui.theme", Value: "dark"}, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "admin+approve allows remote settings/set", ctx: tcpCtx(tlsca.CapAdmin, tlsca.CapApprove), method: protocol.MethodSettingsSet, params: protocol.SettingsSetParams{Scope: "project", HostID: "devbox", Root: "/srv/app", Key: "ui.theme", Value: "dark"}, wantCode: 0},
		{name: "admin without approve denied remote hostId settings/clear", ctx: tcpCtx(tlsca.CapAdmin), method: protocol.MethodSettingsClear, params: protocol.SettingsClearParams{Scope: "project", HostID: "devbox", Root: "/srv/app", Key: "ui.theme"}, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "admin without approve denied ssh:// URI settings/clear", ctx: tcpCtx(tlsca.CapAdmin), method: protocol.MethodSettingsClear, params: protocol.SettingsClearParams{Scope: "project", Root: "ssh://devbox/srv/app", Key: "ui.theme"}, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "admin+approve allows remote settings/clear", ctx: tcpCtx(tlsca.CapAdmin, tlsca.CapApprove), method: protocol.MethodSettingsClear, params: protocol.SettingsClearParams{Scope: "project", HostID: "devbox", Root: "/srv/app", Key: "ui.theme"}, wantCode: 0},
		{name: "admin without approve denied remote project/forget", ctx: tcpCtx(tlsca.CapAdmin), method: protocol.MethodProjectForget, params: protocol.ProjectForgetParams{HostID: "devbox", Root: "/srv/app"}, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "admin+approve allows remote project/forget", ctx: tcpCtx(tlsca.CapAdmin, tlsca.CapApprove), method: protocol.MethodProjectForget, params: protocol.ProjectForgetParams{HostID: "devbox", Root: "/srv/app"}, wantCode: 0},
		{name: "admin without approve denied remote session/delete", ctx: tcpCtx(tlsca.CapAdmin), method: protocol.MethodSessionDelete, params: protocol.SessionDeleteParams{HostID: "devbox", Root: "/srv/app", SessionID: "s-1"}, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "admin+approve allows remote session/delete", ctx: tcpCtx(tlsca.CapAdmin, tlsca.CapApprove), method: protocol.MethodSessionDelete, params: protocol.SessionDeleteParams{HostID: "devbox", Root: "/srv/app", SessionID: "s-1"}, wantCode: 0},
		{name: "admin without approve denied remote session/archive", ctx: tcpCtx(tlsca.CapAdmin), method: protocol.MethodSessionArchive, params: protocol.SessionArchiveParams{HostID: "devbox", Root: "/srv/app", SessionID: "s-1", Archived: true}, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "admin+approve allows remote session/archive", ctx: tcpCtx(tlsca.CapAdmin, tlsca.CapApprove), method: protocol.MethodSessionArchive, params: protocol.SessionArchiveParams{HostID: "devbox", Root: "/srv/app", SessionID: "s-1", Archived: true}, wantCode: 0},
		{name: "approve denied remote/discoverGCP", ctx: tcpCtx(tlsca.CapApprove), method: protocol.MethodRemoteDiscoverGCP, params: protocol.RemoteDiscoverGCPParams{Project: "demo"}, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "admin allows remote/discoverGCP", ctx: tcpCtx(tlsca.CapAdmin), method: protocol.MethodRemoteDiscoverGCP, params: protocol.RemoteDiscoverGCPParams{Project: "demo"}, wantCode: 0},
		{name: "approve denied local project/setRunAs", ctx: tcpCtx(tlsca.CapApprove), method: protocol.MethodProjectSetRunAs, params: protocol.ProjectSetRunAsParams{Root: "/tmp/p", User: "appuser"}, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "admin allows local project/setRunAs", ctx: tcpCtx(tlsca.CapAdmin), method: protocol.MethodProjectSetRunAs, params: protocol.ProjectSetRunAsParams{Root: "/tmp/p", User: "appuser"}, wantCode: 0},
		{name: "admin without approve denied remote project/setRunAs", ctx: tcpCtx(tlsca.CapAdmin), method: protocol.MethodProjectSetRunAs, params: protocol.ProjectSetRunAsParams{HostID: "devbox", Root: "/srv/app", User: "appuser"}, wantCode: protocol.ErrCodeCapabilityRequired},
		{name: "admin+approve allows remote project/setRunAs", ctx: tcpCtx(tlsca.CapAdmin, tlsca.CapApprove), method: protocol.MethodProjectSetRunAs, params: protocol.ProjectSetRunAsParams{HostID: "devbox", Root: "/srv/app", User: "appuser"}, wantCode: 0},

		// Finding 5: expired cert on live connection rejected immediately on next RPC.
		{
			name: "expired tcp principal denied on next rpc",
			ctx: withPrincipal(context.Background(), principal{
				transport:    transportTCP,
				certName:     "expired-live",
				fingerprint:  "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
				remoteAddr:   "127.0.0.1:54321",
				caps:         tlsca.ExpandCaps([]tlsca.Cap{tlsca.CapAdmin}),
				certNotAfter: time.Now().UTC().Add(-time.Second),
			}),
			method:   protocol.MethodDaemonInfo,
			wantCode: protocol.ErrCodePermissionDenied,
		},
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

func TestAuthorizeSessionPromptDoesNotStageBinaryAttachments(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", tmpHome)

	srv, err := NewServer(ServerOptions{SkipLoginShellEnv: true})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	tmpDir, err := storage.TmpDir()
	if err != nil {
		t.Fatalf("storage.TmpDir: %v", err)
	}
	attachDir := filepath.Join(tmpDir, "attachments")
	countStaged := func(t *testing.T) int {
		t.Helper()
		entries, err := os.ReadDir(attachDir)
		if errors.Is(err, os.ErrNotExist) {
			return 0
		}
		if err != nil {
			t.Fatalf("ReadDir(%s): %v", attachDir, err)
		}
		return len(entries)
	}

	binPayload := []byte{0x50, 0x4b, 0x03, 0x04, 0xde, 0xad, 0xbe, 0xef}
	params := protocol.PromptParams{
		SessionID: "sess-1",
		Content: []protocol.ContentBlock{
			{Type: protocol.ContentText, Text: "Inspect this archive"},
			{
				Type:     protocol.ContentResource,
				MIMEType: "application/zip",
				URI:      "bundle.zip",
				Data:     base64.StdEncoding.EncodeToString(binPayload),
			},
		},
	}
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatalf("marshal params: %v", err)
	}

	tcpCtx := func(caps ...tlsca.Cap) context.Context {
		return withPrincipal(context.Background(), principal{
			transport:   transportTCP,
			certName:    "test-client",
			fingerprint: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			remoteAddr:  "127.0.0.1:54321",
			caps:        tlsca.ExpandCaps(caps),
		})
	}

	t.Run("cap-read denied without staging", func(t *testing.T) {
		err := srv.authorize(tcpCtx(tlsca.CapRead), protocol.MethodSessionPrompt, raw)
		if err == nil {
			t.Fatal("expected authorization error for CapRead, got nil")
		}
		var rpcErr *jsonrpc.RPCError
		if !errors.As(err, &rpcErr) || rpcErr.Code != protocol.ErrCodeCapabilityRequired {
			t.Fatalf("got err %v, want ErrCodeCapabilityRequired", err)
		}
		if n := countStaged(t); n != 0 {
			t.Fatalf("staged files after denied authorize = %d, want 0", n)
		}
	})

	t.Run("cap-prompt authorize does not stage and StartPrompt stages once", func(t *testing.T) {
		if err := srv.authorize(tcpCtx(tlsca.CapPrompt), protocol.MethodSessionPrompt, raw); err != nil {
			t.Fatalf("authorize(CapPrompt): %v", err)
		}
		if n := countStaged(t); n != 0 {
			t.Fatalf("staged files after allowed authorize = %d, want 0", n)
		}

		// Closed session exercises the full StartPrompt staging path without
		// spawning a model turn; canStartTurnLocked returns ErrCodeUnknownSession
		// immediately after decodePromptBlocksWithStager completes.
		ms := &managedSession{closed: true}
		_, err := ms.StartPrompt(context.Background(), params.Content)
		var rpcErr *jsonrpc.RPCError
		if !errors.As(err, &rpcErr) || rpcErr.Code != protocol.ErrCodeUnknownSession {
			t.Fatalf("StartPrompt on closed session = %v, want ErrCodeUnknownSession", err)
		}
		if n := countStaged(t); n != 1 {
			t.Fatalf("staged files after authorize + StartPrompt = %d, want 1", n)
		}
	})
}

func TestPathMigrateTurnStartSerialization(t *testing.T) {
	t.Setenv("SAGITTARIUS_HOME", t.TempDir())
	srv, err := NewServer(ServerOptions{SkipLoginShellEnv: true})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	turnDone := make(chan struct{})
	ms := newManagedSession(sessionParams{
		handleID:     "sess-race",
		eng:          &engine.Session{SessionID: "sess-race"},
		app:          agent.NewApp(agent.AppConfig{}),
		parentCtx:    t.Context(),
		logger:       srv.logger,
		allowNewTurn: srv.checkCanStartTurn,
		onTurnEnd:    func() { close(turnDone) },
		turnStartRLock: func() func() {
			srv.pathMigrateMu.RLock()
			return srv.pathMigrateMu.RUnlock
		},
	})
	t.Cleanup(func() { _ = ms.Close("test_done") })

	srv.mu.Lock()
	srv.sessions[ms.id] = ms
	srv.mu.Unlock()

	// 1. Hold pathMigrateMu.Lock(): turn start must block until migration unlocks,
	// and once claimed, RLock must be released even while the turn is still running.
	srv.pathMigrateMu.Lock()

	enteredStart := make(chan struct{})
	turnClaimed := make(chan string, 1)
	finishTurn := make(chan struct{})

	go func() {
		ms.opMu.Lock()
		defer ms.opMu.Unlock()
		close(enteredStart)
		tid, startErr := ms.startTurnOpLocked(func(context.Context) (<-chan ui.StreamEvent, error) {
			ch := make(chan ui.StreamEvent)
			go func() {
				<-finishTurn
				close(ch)
			}()
			return ch, nil
		})
		if startErr != nil {
			t.Errorf("startTurnOpLocked: %v", startErr)
		}
		turnClaimed <- tid
	}()

	<-enteredStart
	select {
	case tid := <-turnClaimed:
		srv.pathMigrateMu.Unlock()
		_ = ms.Close("abort")
		close(finishTurn)
		t.Fatalf("startTurnOpLocked claimed %q while pathMigrateMu write lock was held", tid)
	default:
	}

	srv.pathMigrateMu.Unlock()
	if tid := <-turnClaimed; tid == "" {
		_ = ms.Close("abort")
		close(finishTurn)
		t.Fatal("expected non-empty turnID after pathMigrateMu unlocked")
	}

	// 2. While the turn is still running (finishTurn still open), handleSettingsSet
	// for paths.projectDir must acquire pathMigrateMu.Lock() without deadlocking
	// (proving RLock was released!) and immediately return ErrCodeTurnInProgress.
	setRaw, err := json.Marshal(protocol.SettingsSetParams{
		Scope: "global",
		Key:   "paths.projectDir",
		Value: ".agent",
	})
	if err != nil {
		_ = ms.Close("abort")
		close(finishTurn)
		t.Fatal(err)
	}
	_, setErr := srv.handleSettingsSet(t.Context(), setRaw)
	_ = ms.Close("test_done")
	close(finishTurn)
	<-turnDone

	var rpcErr *jsonrpc.RPCError
	if !errors.As(setErr, &rpcErr) || rpcErr.Code != protocol.ErrCodeTurnInProgress {
		t.Fatalf("handleSettingsSet during active turn = %v, want ErrCodeTurnInProgress", setErr)
	}
}
