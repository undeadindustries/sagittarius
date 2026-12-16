package credentials

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

const mcpServicePrefix = "sagittarius-mcp-"

// MCPServerServiceName returns the keychain service for MCP server credentials.
func MCPServerServiceName(serverName string) string {
	return mcpServicePrefix + serverName
}

// ResolveMCPServerBearer loads a stored bearer token for an MCP server.
// Env vars in settings headers take precedence; this is the secure-store fallback.
func ResolveMCPServerBearer(ctx context.Context, serverName string) (string, error) {
	store := newMCPStore(serverName)
	val, err := store.Get(ctx, serverName)
	if err != nil {
		return "", fmt.Errorf("resolve mcp bearer for %q: %w", serverName, err)
	}
	return val, nil
}

// SetMCPServerBearer stores a bearer token for an MCP server (AD-005).
func SetMCPServerBearer(ctx context.Context, serverName, token string) error {
	store := newMCPStore(serverName)
	if err := store.Set(ctx, serverName, token); err != nil {
		return fmt.Errorf("store mcp bearer for %q: %w", serverName, err)
	}
	return nil
}

// DeleteMCPServerBearer removes a stored bearer token for an MCP server.
func DeleteMCPServerBearer(ctx context.Context, serverName string) error {
	store := newMCPStore(serverName)
	if err := store.Delete(ctx, serverName); err != nil {
		return fmt.Errorf("delete mcp bearer for %q: %w", serverName, err)
	}
	return nil
}

func mcpHeaderAccount(headerName string) string {
	return "header:" + headerName
}

// ResolveMCPServerHeader loads a stored secret for an MCP server HTTP header.
func ResolveMCPServerHeader(ctx context.Context, serverName, headerName string) (string, error) {
	store := newMCPStore(serverName)
	val, err := store.Get(ctx, mcpHeaderAccount(headerName))
	if err != nil {
		return "", fmt.Errorf("resolve mcp header %q for %q: %w", headerName, serverName, err)
	}
	return val, nil
}

// SetMCPServerHeaderSecret stores a secret for an MCP server HTTP header.
func SetMCPServerHeaderSecret(ctx context.Context, serverName, headerName, secret string) error {
	store := newMCPStore(serverName)
	if err := store.Set(ctx, mcpHeaderAccount(headerName), secret); err != nil {
		return fmt.Errorf("store mcp header %q for %q: %w", headerName, serverName, err)
	}
	return nil
}

// DeleteMCPServerHeader removes a stored secret for an MCP server HTTP header.
func DeleteMCPServerHeader(ctx context.Context, serverName, headerName string) error {
	store := newMCPStore(serverName)
	if err := store.Delete(ctx, mcpHeaderAccount(headerName)); err != nil {
		return fmt.Errorf("delete mcp header %q for %q: %w", headerName, serverName, err)
	}
	return nil
}

func newMCPStore(serverName string) Store {
	return &hybridStore{service: MCPServerServiceName(serverName)}
}

// mcpOAuthServicePrefix namespaces OAuth material in its own keychain service
// instead of sharing sagittarius-mcp-<name> with bearer and header secrets.
// The bearer account for that shared service is the server name itself, so a
// server literally named "oauth" or "oauth-client-secret" used to overwrite
// (or be served) another server's OAuth bundle.
//
// A server whose name begins with "oauth-" can still produce the same service
// string as another server's OAuth namespace (sagittarius-mcp-oauth-<x>), but
// its accounts there are its own name ("oauth-…") and "header:…" keys, which
// can never equal the fixed OAuth account names below.
const mcpOAuthServicePrefix = mcpServicePrefix + "oauth-"

const (
	mcpOAuthAccount             = "token"
	mcpOAuthClientSecretAccount = "client-secret"
)

// MCPServerOAuthServiceName returns the keychain service that holds an MCP
// server's OAuth token bundle and pre-registered OAuth client secret. It is
// distinct from MCPServerServiceName so OAuth records cannot collide with
// bearer accounts keyed by arbitrary server names.
func MCPServerOAuthServiceName(serverName string) string {
	return mcpOAuthServicePrefix + serverName
}

// newMCPOAuthStore returns the hybrid (keychain → encrypted file) store for
// a server's OAuth namespace, mirroring newMCPStore's fallback behaviour.
func newMCPOAuthStore(serverName string) Store {
	return &hybridStore{service: MCPServerOAuthServiceName(serverName)}
}

// MCPOAuthRecord stores a persisted OAuth 2.1 token bundle and client
// registration metadata for an HTTP or SSE MCP server.
type MCPOAuthRecord struct {
	ServerURL    string    `json:"serverUrl"`
	Resource     string    `json:"resource,omitempty"`
	Issuer       string    `json:"issuer,omitempty"`
	TokenURL     string    `json:"tokenUrl"`
	ClientID     string    `json:"clientId"`
	ClientSecret string    `json:"clientSecret,omitempty"`
	AuthStyle    int       `json:"authStyle,omitempty"`
	Scopes       []string  `json:"scopes,omitempty"`
	AccessToken  string    `json:"accessToken"`
	TokenType    string    `json:"tokenType,omitempty"`
	RefreshToken string    `json:"refreshToken,omitempty"`
	Expiry       time.Time `json:"expiry,omitempty"`
}

// ResolveMCPServerOAuth loads a stored OAuth 2.1 token bundle for an MCP server.
// Returns (nil, nil) when no OAuth bundle is stored.
func ResolveMCPServerOAuth(ctx context.Context, serverName string) (*MCPOAuthRecord, error) {
	store := newMCPOAuthStore(serverName)
	raw, err := store.Get(ctx, mcpOAuthAccount)
	if err != nil {
		return nil, fmt.Errorf("resolve mcp oauth for %q: %w", serverName, err)
	}
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var rec MCPOAuthRecord
	if err := json.Unmarshal([]byte(raw), &rec); err != nil {
		return nil, fmt.Errorf("decode mcp oauth for %q: %w", serverName, err)
	}
	if strings.TrimSpace(rec.AccessToken) == "" && strings.TrimSpace(rec.RefreshToken) == "" {
		return nil, nil
	}
	return &rec, nil
}

// SetMCPServerOAuth persists an OAuth 2.1 token bundle for an MCP server in the
// secure credentials store.
func SetMCPServerOAuth(ctx context.Context, serverName string, rec MCPOAuthRecord) error {
	data, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("encode mcp oauth for %q: %w", serverName, err)
	}
	store := newMCPOAuthStore(serverName)
	if err := store.Set(ctx, mcpOAuthAccount, string(data)); err != nil {
		return fmt.Errorf("store mcp oauth for %q: %w", serverName, err)
	}
	return nil
}

// DeleteMCPServerOAuth removes any stored OAuth 2.1 token bundle for an MCP server.
func DeleteMCPServerOAuth(ctx context.Context, serverName string) error {
	store := newMCPOAuthStore(serverName)
	if err := store.Delete(ctx, mcpOAuthAccount); err != nil {
		return fmt.Errorf("delete mcp oauth for %q: %w", serverName, err)
	}
	return nil
}

// ResolveMCPServerOAuthClientSecret loads a pre-registered OAuth client secret
// for an MCP server.
func ResolveMCPServerOAuthClientSecret(ctx context.Context, serverName string) (string, error) {
	store := newMCPOAuthStore(serverName)
	val, err := store.Get(ctx, mcpOAuthClientSecretAccount)
	if err != nil {
		return "", fmt.Errorf("resolve mcp oauth client secret for %q: %w", serverName, err)
	}
	return val, nil
}

// SetMCPServerOAuthClientSecret stores a pre-registered OAuth client secret
// for an MCP server.
func SetMCPServerOAuthClientSecret(ctx context.Context, serverName, secret string) error {
	store := newMCPOAuthStore(serverName)
	if err := store.Set(ctx, mcpOAuthClientSecretAccount, secret); err != nil {
		return fmt.Errorf("store mcp oauth client secret for %q: %w", serverName, err)
	}
	return nil
}

// DeleteMCPServerOAuthClientSecret deletes a pre-registered OAuth client secret
// for an MCP server.
func DeleteMCPServerOAuthClientSecret(ctx context.Context, serverName string) error {
	store := newMCPOAuthStore(serverName)
	if err := store.Delete(ctx, mcpOAuthClientSecretAccount); err != nil {
		return fmt.Errorf("delete mcp oauth client secret for %q: %w", serverName, err)
	}
	return nil
}
