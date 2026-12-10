package daemon

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/credentials"
	"github.com/undeadindustries/sagittarius/internal/ui/providersdialog"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

func TestCustomDefinitionUpdates(t *testing.T) {
	t.Parallel()
	empty := ""
	envVar := "MY_KEY"
	workspace := "wrkspc_123"

	tests := []struct {
		name string
		in   protocol.ProvidersSaveCustomParams
		want []customDefinitionUpdate
	}{
		{
			name: "empty request writes nothing",
			in:   protocol.ProvidersSaveCustomParams{},
			want: nil,
		},
		{
			name: "blank required fields are skipped, absent pointers are skipped",
			in: protocol.ProvidersSaveCustomParams{
				DisplayName:  "  ",
				BaseURL:      "",
				WireFormat:   " ",
				DefaultModel: "",
			},
			want: nil,
		},
		{
			name: "explicit empty pointers clear",
			in: protocol.ProvidersSaveCustomParams{
				APIKeyEnvVar: &empty,
				WorkspaceID:  &empty,
			},
			want: []customDefinitionUpdate{
				{field: "apiKeyEnvVar", value: ""},
				{field: "workspaceId", value: ""},
			},
		},
		{
			name: "all fields set are written in a stable order",
			in: protocol.ProvidersSaveCustomParams{
				DisplayName:  "Name",
				BaseURL:      "https://example.test/v1",
				APIKeyEnvVar: &envVar,
				WireFormat:   "anthropic",
				DefaultModel: "m1",
				WorkspaceID:  &workspace,
			},
			want: []customDefinitionUpdate{
				{field: "displayName", value: "Name"},
				{field: "baseUrl", value: "https://example.test/v1"},
				{field: "apiKeyEnvVar", value: "MY_KEY"},
				{field: "wireFormat", value: "anthropic"},
				{field: "defaultModel", value: "m1"},
				{field: "workspaceId", value: "wrkspc_123"},
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := customDefinitionUpdates(tc.in)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("customDefinitionUpdates() = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestMemoryScope(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		raw         string
		projAvail   bool
		want        config.SettingScope
		wantErrCode int
	}{
		{name: "empty is global", raw: "", projAvail: true, want: config.ScopeGlobal},
		{name: "global", raw: "global", projAvail: false, want: config.ScopeGlobal},
		{name: "unknown falls back to global", raw: "other", projAvail: true, want: config.ScopeGlobal},
		{name: "project case-insensitive", raw: " Project ", projAvail: true, want: config.ScopeProject},
		{name: "project without workspace", raw: "project", projAvail: false, wantErrCode: protocol.ErrCodeWorkspaceReq},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := memoryScope(tc.raw, tc.projAvail)
			if tc.wantErrCode != 0 {
				var rpcErr *jsonrpc.RPCError
				if !errors.As(err, &rpcErr) || rpcErr.Code != tc.wantErrCode {
					t.Fatalf("memoryScope(%q, %v) err = %v, want RPC code %d", tc.raw, tc.projAvail, err, tc.wantErrCode)
				}
				return
			}
			if err != nil {
				t.Fatalf("memoryScope(%q, %v) unexpected err: %v", tc.raw, tc.projAvail, err)
			}
			if got != tc.want {
				t.Fatalf("memoryScope(%q, %v) = %v, want %v", tc.raw, tc.projAvail, got, tc.want)
			}
		})
	}
}

func TestSubagentRouteInSettingsUtilityWhenSubagentsNil(t *testing.T) {
	t.Parallel()

	global := &config.Settings{
		Sagittarius: &config.SagittariusSettings{
			Subagents: nil,
			Goal: &config.SagittariusGoalConfig{
				EvaluatorProvider: "gemini-apikey",
				EvaluatorModel:    "gemini-2.5-flash",
			},
		},
	}
	project := &config.Settings{
		Sagittarius: &config.SagittariusSettings{
			Subagents: nil,
			Goal: &config.SagittariusGoalConfig{
				EvaluatorProvider: "local-vllm",
				EvaluatorModel:    "qwen-coder",
			},
		},
	}

	tests := []struct {
		name     string
		settings *config.Settings
		slot     string
		wantProv string
		wantMod  string
	}{
		{
			name:     "global utility with nil Subagents",
			settings: global,
			slot:     "utility",
			wantProv: "gemini-apikey",
			wantMod:  "gemini-2.5-flash",
		},
		{
			name:     "project utility case-insensitive with nil Subagents",
			settings: project,
			slot:     " Utility ",
			wantProv: "local-vllm",
			wantMod:  "qwen-coder",
		},
		{
			name:     "utility with nil Goal",
			settings: &config.Settings{Sagittarius: &config.SagittariusSettings{}},
			slot:     "utility",
			wantProv: "",
			wantMod:  "",
		},
		{
			name:     "coding with nil Subagents stays empty",
			settings: global,
			slot:     "coding",
			wantProv: "",
			wantMod:  "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gotProv, gotMod := subagentRouteInSettings(tc.settings, tc.slot)
			if gotProv != tc.wantProv || gotMod != tc.wantMod {
				t.Fatalf("subagentRouteInSettings(%q) = (%q, %q), want (%q, %q)",
					tc.slot, gotProv, gotMod, tc.wantProv, tc.wantMod)
			}
		})
	}
}

type stubProviderDeps struct {
	providersdialog.Deps
	active   string
	switchFn func(id string, scope config.SettingScope) error
}

func (s *stubProviderDeps) SwitchProvider(_ context.Context, id string, scope config.SettingScope) error {
	// Mirror selectLiveModel persisting providers.active before RebuildRunner runs.
	s.active = id
	if s.switchFn != nil {
		return s.switchFn(id, scope)
	}
	return nil
}

func TestActivateSavedProviderRollback(t *testing.T) {
	t.Parallel()

	t.Run("missing API key rolls back active provider without failing save", func(t *testing.T) {
		t.Parallel()
		deps := &stubProviderDeps{
			active: "local-vllm",
			switchFn: func(id string, _ config.SettingScope) error {
				if id == "openrouter" {
					return credentials.ErrAPIKeyMissing
				}
				return nil
			},
		}
		activated, err := activateSavedProvider(t.Context(), nil, deps, "openrouter", "local-vllm", config.ScopeGlobal)
		if err != nil {
			t.Fatalf("activateSavedProvider(ErrAPIKeyMissing) err = %v, want nil", err)
		}
		if activated {
			t.Fatal("activateSavedProvider(ErrAPIKeyMissing) activated = true, want false")
		}
		if deps.active != "local-vllm" {
			t.Fatalf("active provider after rollback = %q, want local-vllm", deps.active)
		}
	})

	t.Run("other switch error rolls back active provider and surfaces error", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("invalid endpoint config")
		deps := &stubProviderDeps{
			active: "local-vllm",
			switchFn: func(id string, _ config.SettingScope) error {
				if id == "broken" {
					return boom
				}
				return nil
			},
		}
		activated, err := activateSavedProvider(t.Context(), nil, deps, "broken", "local-vllm", config.ScopeGlobal)
		if !errors.Is(err, boom) {
			t.Fatalf("activateSavedProvider(boom) err = %v, want wrapping %v", err, boom)
		}
		if activated {
			t.Fatal("activateSavedProvider(boom) activated = true, want false")
		}
		if deps.active != "local-vllm" {
			t.Fatalf("active provider after rollback = %q, want local-vllm", deps.active)
		}
	})
}
