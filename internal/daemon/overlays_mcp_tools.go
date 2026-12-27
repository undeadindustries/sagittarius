package daemon

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/undeadindustries/sagittarius/internal/agent"
	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/credentials"
	"github.com/undeadindustries/sagittarius/internal/ui/mcpdialog"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

type mcpNoKeychainLister interface {
	ListServersNoKeychain() []mcpdialog.ServerEntry
}

// mcpOAuthTargetStarter splits an OAuth start into a lock-free snapshot of
// the server config (taken under opMu, so it never races settings writes)
// and the network-bound flow start (run outside opMu).
type mcpOAuthTargetStarter interface {
	SnapshotOAuthTarget(name string) (agent.MCPOAuthTarget, error)
	StartOAuthTarget(ctx context.Context, target agent.MCPOAuthTarget, onSuccess func(context.Context) error) (mcpdialog.OAuthStartInfo, error)
}

// mcpOAuthEndpointLister reports each server's normalized OAuth endpoint so
// the list only claims a token when the stored record is bound to the URL the
// server is configured with now.
type mcpOAuthEndpointLister interface {
	MCPOAuthEndpoints() map[string]string
}

func (s *Server) handleMCPList(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.SessionIDParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	if err := ms.waitWarmup(ctx); err != nil {
		return nil, err
	}
	ms.opMu.Lock()
	deps := ms.app.MCPDialogDeps()
	projAvail := deps.ProjectAvailable()
	var entries []mcpdialog.ServerEntry
	if nk, ok := deps.(mcpNoKeychainLister); ok {
		entries = nk.ListServersNoKeychain()
	} else {
		entries = deps.ListServers()
	}
	var endpoints map[string]string
	if el, ok := deps.(mcpOAuthEndpointLister); ok {
		endpoints = el.MCPOAuthEndpoints()
	}
	items := make([]protocol.MCPServerItem, 0, len(entries))
	for _, e := range entries {
		var formPtr *protocol.MCPServerForm
		if e.Editable {
			if f, ok := deps.GetServer(e.Name); ok {
				formPtr = &protocol.MCPServerForm{
					Name:                   f.Name,
					Transport:              f.Transport,
					Command:                f.Command,
					Args:                   f.Args,
					URL:                    f.URL,
					Env:                    f.Env,
					Headers:                f.Headers,
					Timeout:                f.Timeout,
					Description:            f.Description,
					RunsOn:                 f.RunsOn,
					Trust:                  f.Trust,
					Disabled:               f.Disabled,
					ReadOnlyTools:          f.ReadOnlyTools,
					OAuthClientID:          f.OAuthClientID,
					OAuthScopes:            f.OAuthScopes,
					OAuthRedirectPort:      f.OAuthRedirectPort,
					OAuthClientMetadataURL: f.OAuthClientMetadataURL,
				}
			}
		}
		items = append(items, protocol.MCPServerItem{
			Name:      e.Name,
			Transport: e.Transport,
			Detail:    e.Detail,
			Status:    e.Status,
			LastError: e.LastError,
			ToolCount: e.ToolCount,
			Disabled:  e.Disabled,
			Editable:  e.Editable,
			Source:    e.Source,
			Scope:     e.Scope.String(),
			Form:      formPtr,
		})
	}
	ms.opMu.Unlock()

	// Probe credential storage outside opMu so a slow or locked OS keyring
	// never blocks turn starts or concurrent session operations.
	for i := range items {
		if tok, bErr := credentials.ResolveMCPServerBearer(ctx, items[i].Name); bErr == nil && strings.TrimSpace(tok) != "" {
			items[i].HasBearerToken = true
		}
		if items[i].Transport != mcpdialog.TransportStdio {
			items[i].HasOAuthToken = agent.HasMatchingMCPOAuthToken(ctx, items[i].Name, endpoints[items[i].Name])
			if sec, sErr := credentials.ResolveMCPServerOAuthClientSecret(ctx, items[i].Name); sErr == nil && strings.TrimSpace(sec) != "" {
				items[i].HasOAuthClientSecret = true
			}
		}
	}
	return protocol.MCPListResult{
		ProjectAvailable: projAvail,
		Servers:          items,
	}, nil
}

type mcpScopeMoveSaver interface {
	SaveServerFromScope(ctx context.Context, originalName string, originalScope config.SettingScope, form mcpdialog.ServerForm, scope config.SettingScope) error
}

func (s *Server) handleMCPSave(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.MCPSaveParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	deps := ms.app.MCPDialogDeps()
	scope, err := resolveEffectiveScope(in.Scope, deps.ProjectAvailable())
	if err != nil {
		return nil, err
	}
	var origScope config.SettingScope
	hasOrigScope := strings.TrimSpace(in.OriginalScope) != ""
	if hasOrigScope {
		origScope, err = resolveEffectiveScope(in.OriginalScope, deps.ProjectAvailable())
		if err != nil {
			return nil, err
		}
	}
	form := mcpdialog.ServerForm{
		Name:                   in.Form.Name,
		Transport:              in.Form.Transport,
		Command:                in.Form.Command,
		Args:                   in.Form.Args,
		URL:                    in.Form.URL,
		Env:                    in.Form.Env,
		Headers:                in.Form.Headers,
		Bearer:                 in.Form.Bearer,
		Timeout:                in.Form.Timeout,
		Description:            in.Form.Description,
		RunsOn:                 in.Form.RunsOn,
		Trust:                  in.Form.Trust,
		Disabled:               in.Form.Disabled,
		ClearBearer:            in.ClearBearerToken || in.Form.ClearBearerToken,
		ReadOnlyTools:          in.Form.ReadOnlyTools,
		OAuthClientID:          in.Form.OAuthClientID,
		OAuthClientSecret:      in.Form.OAuthClientSecret,
		ClearOAuthClientSecret: in.Form.ClearOAuthClientSecret,
		OAuthScopes:            in.Form.OAuthScopes,
		OAuthRedirectPort:      in.Form.OAuthRedirectPort,
		OAuthClientMetadataURL: in.Form.OAuthClientMetadataURL,
	}
	if err := ms.withIdleOp(func() error {
		if hasOrigScope {
			if mover, ok := deps.(mcpScopeMoveSaver); ok {
				return mover.SaveServerFromScope(ctx, in.OriginalName, origScope, form, scope)
			}
		}
		return deps.SaveServer(ctx, in.OriginalName, form, scope)
	}); err != nil {
		return nil, err
	}
	fanoutScope := scope
	if hasOrigScope && origScope == config.ScopeGlobal {
		fanoutScope = config.ScopeGlobal
	}
	s.scheduleMCPReloadForOtherSessions(ms.id, fanoutScope, ms.workspaceKey())
	return protocol.OKResult{OK: true}, nil
}

func (s *Server) handleMCPRemove(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.MCPNameParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	scope := config.ScopeGlobal
	if err := ms.withIdleOp(func() error {
		if ms.eng != nil && ms.eng.Docs != nil {
			scope = ms.eng.Docs.MCPServerScope(in.Name)
		}
		return ms.app.MCPDialogDeps().RemoveServer(ctx, in.Name)
	}); err != nil {
		return nil, err
	}
	s.scheduleMCPReloadForOtherSessions(ms.id, scope, ms.workspaceKey())
	return protocol.OKResult{OK: true}, nil
}

func (s *Server) handleMCPToggle(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.MCPToggleParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	scope := config.ScopeGlobal
	if err := ms.withIdleOp(func() error {
		if ms.eng != nil && ms.eng.Docs != nil {
			scope = ms.eng.Docs.MCPServerScope(in.Name)
		}
		return ms.app.MCPDialogDeps().SetDisabled(ctx, in.Name, in.Disabled)
	}); err != nil {
		return nil, err
	}
	s.scheduleMCPReloadForOtherSessions(ms.id, scope, ms.workspaceKey())
	return protocol.OKResult{OK: true}, nil
}

func (s *Server) handleMCPReload(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.SessionIDParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	var status string
	if err := ms.withIdleOp(func() error {
		if ms.eng != nil && ms.eng.Docs != nil {
			ms.eng.Docs.Refresh()
		}
		var rErr error
		status, rErr = ms.app.MCPDialogDeps().Reload(ctx)
		return rErr
	}); err != nil {
		return nil, err
	}
	s.scheduleMCPReloadForOtherSessions(ms.id, config.ScopeGlobal, "")
	return protocol.OKResult{OK: true, Info: status}, nil
}

func (s *Server) handleMCPOAuthStart(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.MCPOAuthStartParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	if err := ms.waitWarmup(ctx); err != nil {
		return nil, err
	}
	deps := ms.app.MCPDialogDeps()
	var start mcpdialog.OAuthStartInfo
	if starter, ok := deps.(mcpOAuthTargetStarter); ok {
		ms.opMu.Lock()
		target, snapErr := starter.SnapshotOAuthTarget(in.Name)
		ms.opMu.Unlock()
		if snapErr != nil {
			return nil, snapErr
		}
		// The reload is scheduled, not run inline: onSuccess executes inside
		// the flow's completion, and taking opMu there would deadlock against
		// a dialog op that holds opMu while cancelling this server's flows.
		start, err = starter.StartOAuthTarget(ctx, target, func(context.Context) error {
			scope := config.ScopeGlobal
			if ms.eng != nil && ms.eng.Docs != nil {
				scope = ms.eng.Docs.MCPServerScope(in.Name)
			}
			ms.scheduleMCPOAuthReload(deps.Reload)
			s.scheduleMCPReloadForOtherSessions(ms.id, scope, ms.workspaceKey())
			return nil
		})
	} else {
		start, err = deps.StartOAuth(ctx, in.Name)
	}
	if err != nil {
		return nil, err
	}
	var expires string
	if !start.ExpiresAt.IsZero() {
		expires = start.ExpiresAt.UTC().Format(time.RFC3339)
	}
	return protocol.MCPOAuthStartResult{
		FlowID:      start.FlowID,
		ServerName:  start.ServerName,
		AuthURL:     start.AuthURL,
		RedirectURL: start.RedirectURL,
		ExpiresAt:   expires,
	}, nil
}

func (s *Server) handleMCPOAuthWait(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.MCPOAuthWaitParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	if err := ms.waitWarmup(ctx); err != nil {
		return nil, err
	}
	if err := ms.app.MCPDialogDeps().WaitOAuth(ctx, in.FlowID); err != nil {
		return nil, err
	}
	return protocol.OKResult{OK: true}, nil
}

func (s *Server) handleMCPOAuthComplete(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.MCPOAuthCompleteParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	if err := ms.waitWarmup(ctx); err != nil {
		return nil, err
	}
	if err := ms.app.MCPDialogDeps().CompleteOAuth(ctx, in.FlowID, in.CallbackURL); err != nil {
		return nil, err
	}
	return protocol.OKResult{OK: true}, nil
}

func (s *Server) handleMCPOAuthCancel(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.MCPOAuthCancelParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	if err := ms.waitWarmup(ctx); err != nil {
		return nil, err
	}
	ms.app.MCPDialogDeps().CancelOAuth(in.FlowID)
	return protocol.OKResult{OK: true}, nil
}

func (s *Server) handleMCPOAuthLogout(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.MCPOAuthLogoutParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	scope := config.ScopeGlobal
	if err := ms.withIdleOp(func() error {
		if ms.eng != nil && ms.eng.Docs != nil {
			scope = ms.eng.Docs.MCPServerScope(in.Name)
		}
		return ms.app.MCPDialogDeps().LogoutOAuth(ctx, in.Name)
	}); err != nil {
		return nil, err
	}
	s.scheduleMCPReloadForOtherSessions(ms.id, scope, ms.workspaceKey())
	return protocol.OKResult{OK: true}, nil
}

func (s *Server) handleToolsList(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.SessionIDParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	if err := ms.waitWarmup(ctx); err != nil {
		return nil, err
	}
	// BuiltinTools reads catalog flags that settings rebuilds mutate, so it runs
	// under opMu. ServerTools issues tools/list RPCs to every connected MCP
	// server and must not hold opMu: a slow server would block turn starts and
	// every dialog mutation. The MCP manager pointer is fixed for the App's
	// lifetime and snapshots its own state under its internal lock.
	deps := ms.app.ToolsDialogDeps()
	ms.opMu.Lock()
	builtins := deps.BuiltinTools()
	ms.opMu.Unlock()

	bItems := make([]protocol.BuiltinToolItem, 0, len(builtins))
	for _, b := range builtins {
		bItems = append(bItems, protocol.BuiltinToolItem{
			Name:        b.Name,
			Description: b.Description,
			Source:      b.Source,
		})
	}
	groups := deps.ServerTools(ctx)
	gItems := make([]protocol.MCPToolGroup, 0, len(groups))
	for _, g := range groups {
		tools := make([]protocol.MCPToolItem, 0, len(g.Tools))
		for _, t := range g.Tools {
			tools = append(tools, protocol.MCPToolItem{
				Name:                t.Name,
				WireName:            t.WireName,
				Description:         t.Description,
				Enabled:             t.Enabled,
				ReadOnly:            t.ReadOnly,
				ReadOnlyFromHint:    t.ReadOnlyFromHint,
				ReadOnlyFromPattern: t.ReadOnlyFromPattern,
			})
		}
		gItems = append(gItems, protocol.MCPToolGroup{
			Server: g.Server,
			Status: g.Status,
			Err:    g.Err,
			Scope:  g.Scope.String(),
			Trust:  g.Trust,
			Tools:  tools,
		})
	}
	return protocol.ToolsListResult{Builtins: bItems, Servers: gItems}, nil
}

func (s *Server) handleToolsToggle(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.ToolsToggleParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	if err := s.team.CheckHumanMutationAllowed(ms); err != nil {
		return nil, err
	}
	deps := ms.app.ToolsDialogDeps()
	scope := config.ScopeGlobal
	if err := ms.withIdleOp(func() error {
		if ms.eng != nil && ms.eng.Docs != nil {
			scope = ms.eng.Docs.MCPServerScope(in.Server)
		}
		if in.Enabled != nil {
			if tErr := deps.SetToolEnabled(ctx, in.Server, in.Tool, *in.Enabled); tErr != nil {
				return tErr
			}
		}
		if in.ReadOnly != nil {
			if rErr := deps.SetToolReadOnly(ctx, in.Server, in.Tool, *in.ReadOnly); rErr != nil {
				return rErr
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if in.ReadOnly != nil {
		// ReadOnly changes require re-constructing DiscoveredTools via ReloadMCP;
		// Enabled-only filter toggles propagate automatically via onSettingsChanged
		// -> RebuildRunner -> RefreshMCPToolFilters without reconnecting.
		s.scheduleMCPReloadForOtherSessions(ms.id, scope, ms.workspaceKey())
	}
	return protocol.OKResult{OK: true}, nil
}

func (s *Server) handleToolsReload(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.SessionIDParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	if err := ms.withIdleOp(func() error {
		if ms.eng != nil && ms.eng.Docs != nil {
			ms.eng.Docs.Refresh()
		}
		return ms.app.ToolsDialogDeps().ReloadTools(ctx)
	}); err != nil {
		return nil, err
	}
	s.scheduleMCPReloadForOtherSessions(ms.id, config.ScopeGlobal, "")
	return protocol.OKResult{OK: true}, nil
}
