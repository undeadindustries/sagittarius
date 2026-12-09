package daemon

import (
	"errors"
	"reflect"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/config"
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
