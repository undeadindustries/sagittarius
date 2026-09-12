package server

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/protocol"
	"github.com/undeadindustries/sagittarius/internal/protocol/jsonrpc"
	"github.com/undeadindustries/sagittarius/internal/ui/settingsdialog"
)

func parseScope(s string) config.SettingScope {
	if strings.EqualFold(strings.TrimSpace(s), "project") {
		return config.ScopeProject
	}
	return config.ScopeGlobal
}

func (s *srv) handleSettingsList(_ context.Context, params json.RawMessage) (any, error) {
	var in protocol.SettingsListParams
	_ = json.Unmarshal(params, &in)
	s.mu.Lock()
	app := s.app
	s.mu.Unlock()
	if app == nil {
		return nil, &jsonrpc.RPCError{Code: protocol.ErrCodeWorkspaceRequired, Message: "open a session first"}
	}
	rows := app.SettingsDialogDeps().ListSettings(parseScope(in.Scope))
	out := make([]protocol.SettingRow, 0, len(rows))
	for _, r := range rows {
		row := protocol.SettingRow{
			Key:          r.Key,
			Label:        r.Label,
			Description:  r.Description,
			DefaultValue: r.DefaultValue,
			Kind:         settingKind(r.Kind),
			Choices:      r.Choices,
			ReadOnly:     r.ReadOnly,
			DefinedHere:  r.DefinedHere,
			StatusText:   r.StatusText,
		}
		if r.Kind != settingsdialog.KindSecret {
			row.Value = r.Value
		}
		out = append(out, row)
	}
	return map[string]any{"settings": out}, nil
}

func (s *srv) handleSettingsSet(ctx context.Context, params json.RawMessage) (any, error) {
	var in protocol.SettingsSetParams
	if err := json.Unmarshal(params, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	s.mu.Lock()
	app := s.app
	s.mu.Unlock()
	if app == nil {
		return nil, &jsonrpc.RPCError{Code: protocol.ErrCodeWorkspaceRequired, Message: "open a session first"}
	}
	if err := app.SettingsDialogDeps().SetValue(ctx, parseScope(in.Scope), in.Key, in.Value); err != nil {
		return nil, err
	}
	return map[string]bool{"ok": true}, nil
}

func (s *srv) handleSettingsClear(ctx context.Context, params json.RawMessage) (any, error) {
	var in protocol.SettingsClearParams
	if err := json.Unmarshal(params, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	s.mu.Lock()
	app := s.app
	s.mu.Unlock()
	if app == nil {
		return nil, &jsonrpc.RPCError{Code: protocol.ErrCodeWorkspaceRequired, Message: "open a session first"}
	}
	if err := app.SettingsDialogDeps().ClearValue(ctx, parseScope(in.Scope), in.Key); err != nil {
		return nil, err
	}
	return map[string]bool{"ok": true}, nil
}

func (s *srv) handleProvidersList(_ context.Context, _ json.RawMessage) (any, error) {
	s.mu.Lock()
	app := s.app
	s.mu.Unlock()
	if app == nil {
		return map[string]any{"providers": []any{}}, nil
	}
	return map[string]any{"providers": app.ProviderDialogDeps().ListProviders()}, nil
}

func (s *srv) handleModelsList(_ context.Context, _ json.RawMessage) (any, error) {
	s.mu.Lock()
	app := s.app
	s.mu.Unlock()
	if app == nil {
		return map[string]any{"models": []any{}}, nil
	}
	return map[string]any{"models": app.ModelsDialogDeps().ListAllActiveModels()}, nil
}

func (s *srv) handleMCPList(_ context.Context, _ json.RawMessage) (any, error) {
	s.mu.Lock()
	app := s.app
	s.mu.Unlock()
	if app == nil {
		return map[string]any{"servers": []any{}}, nil
	}
	return map[string]any{"servers": app.MCPDialogDeps().ListServers()}, nil
}

func (s *srv) handleToolsList(ctx context.Context, _ json.RawMessage) (any, error) {
	s.mu.Lock()
	app := s.app
	s.mu.Unlock()
	if app == nil {
		return map[string]any{"builtin": []any{}, "servers": []any{}}, nil
	}
	deps := app.ToolsDialogDeps()
	return map[string]any{
		"builtin": deps.BuiltinTools(),
		"servers": deps.ServerTools(ctx),
	}, nil
}

func (s *srv) handleToolsSet(ctx context.Context, params json.RawMessage) (any, error) {
	var in struct {
		Server  string `json:"server"`
		Tool    string `json:"tool"`
		Enabled *bool  `json:"enabled"`
	}
	if err := json.Unmarshal(params, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	s.mu.Lock()
	app := s.app
	s.mu.Unlock()
	if app == nil {
		return nil, &jsonrpc.RPCError{Code: protocol.ErrCodeWorkspaceRequired, Message: "open a session first"}
	}
	if in.Enabled == nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "enabled is required"}
	}
	if err := app.ToolsDialogDeps().SetToolEnabled(ctx, in.Server, in.Tool, *in.Enabled); err != nil {
		return nil, err
	}
	return map[string]bool{"ok": true}, nil
}

func settingKind(k settingsdialog.SettingKind) string {
	switch k {
	case settingsdialog.KindBool:
		return "bool"
	case settingsdialog.KindInt:
		return "int"
	case settingsdialog.KindEnum:
		return "enum"
	case settingsdialog.KindSecret:
		return "secret"
	case settingsdialog.KindHeader:
		return "header"
	default:
		return "string"
	}
}
