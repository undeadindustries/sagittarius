package config

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
)

func TestMCPOAuthConfigRejectsInlineClientSecret(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		raw     string
		wantErr bool
	}{
		{name: "camelCase", raw: `{"clientId":"abc","clientSecret":"s3cret"}`, wantErr: true},
		{name: "snake_case", raw: `{"clientId":"abc","client_secret":"s3cret"}`, wantErr: true},
		{name: "PascalCase", raw: `{"clientId":"abc","ClientSecret":"s3cret"}`, wantErr: true},
		{name: "empty secret still rejected", raw: `{"clientSecret":""}`, wantErr: true},
		{name: "valid public client", raw: `{"clientId":"abc","scopes":["read"]}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var cfg MCPOAuthConfig
			err := json.Unmarshal([]byte(tt.raw), &cfg)
			if tt.wantErr {
				if !errors.Is(err, errInlineMCPOAuthClientSecret) {
					t.Fatalf("Unmarshal error = %v, want errInlineMCPOAuthClientSecret", err)
				}
				if vErr := ValidateMCPOAuthConfigJSON(json.RawMessage(tt.raw)); !errors.Is(vErr, errInlineMCPOAuthClientSecret) {
					t.Fatalf("ValidateMCPOAuthConfigJSON error = %v, want errInlineMCPOAuthClientSecret", vErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Unmarshal error = %v", err)
			}
			if cfg.ClientID != "abc" || len(cfg.Scopes) != 1 {
				t.Fatalf("decoded cfg = %+v", cfg)
			}
		})
	}
}

func TestMCPServersRejectsInlineOAuthClientSecret(t *testing.T) {
	t.Parallel()
	s := &Settings{Raw: map[string]json.RawMessage{
		"mcpServers": json.RawMessage(`{"demo":{"httpUrl":"https://mcp.example.com/mcp","oauth":{"clientId":"x","clientSecret":"y"}}}`),
	}}
	if _, err := s.MCPServers(); !errors.Is(err, errInlineMCPOAuthClientSecret) {
		t.Fatalf("MCPServers() error = %v, want inline secret rejection", err)
	}
}

func TestFindAndStripMCPOAuthClientSecret(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		raw       string
		wantPaths []string
	}{
		{
			name:      "camelCase under oauth",
			raw:       `{"mcpServers":{"foo":{"oauth":{"clientId":"x","clientSecret":"y"}}}}`,
			wantPaths: []string{"mcpServers.foo.oauth.clientSecret"},
		},
		{
			name:      "snake_case under oauth with dotted server name",
			raw:       `{"mcpServers":{"a.b":{"oauth":{"client_secret":"y"}}}}`,
			wantPaths: []string{"mcpServers.a.b.oauth.client_secret"},
		},
		{
			name:      "case-variant oauth object",
			raw:       `{"mcpServers":{"foo":{"OAuth":{"ClientSecret":"y"}}}}`,
			wantPaths: []string{"mcpServers.foo.OAuth.ClientSecret"},
		},
		{
			name: "clientSecret outside mcp oauth is untouched",
			raw:  `{"mcpServers":{"foo":{"env":{"clientSecret":"$X"}}},"other":{"clientSecret":"z"}}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			found, err := FindSecretFields([]byte(tt.raw))
			if err != nil {
				t.Fatalf("FindSecretFields: %v", err)
			}
			if !slices.Equal(found, tt.wantPaths) {
				t.Fatalf("FindSecretFields = %v, want %v", found, tt.wantPaths)
			}
			cleaned, stripped, err := StripSecretsFromDocument([]byte(tt.raw))
			if err != nil {
				t.Fatalf("StripSecretsFromDocument: %v", err)
			}
			if !slices.Equal(stripped, tt.wantPaths) {
				t.Fatalf("stripped = %v, want %v", stripped, tt.wantPaths)
			}
			again, err := FindSecretFields(cleaned)
			if err != nil {
				t.Fatalf("FindSecretFields(cleaned): %v", err)
			}
			if len(again) != 0 {
				t.Fatalf("cleaned document still has secrets: %v", again)
			}
		})
	}
}
