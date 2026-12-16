package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"sort"
	"strings"
)

// MCPOAuthConfig holds optional non-secret OAuth 2.1 client overrides for an
// HTTP or SSE MCP server. Zero-config Dynamic Client Registration works when
// omitted; pre-registered corporate OAuth apps can set ClientID, Scopes, or a
// fixed loopback RedirectPort. Client secrets live in internal/credentials.
type MCPOAuthConfig struct {
	ClientID          string   `json:"clientId,omitempty"`
	ClientMetadataURL string   `json:"clientMetadataUrl,omitempty"`
	Scopes            []string `json:"scopes,omitempty"`
	RedirectPort      int      `json:"redirectPort,omitempty"`
}

// mcpOAuthForbiddenSecretKeys lists lower-cased JSON keys that would carry an
// OAuth client secret inline. Settings files are often synced or committed, so
// client secrets must live in internal/credentials instead.
var mcpOAuthForbiddenSecretKeys = map[string]struct{}{
	"clientsecret":  {},
	"client_secret": {},
}

// IsMCPOAuthSecretKey reports whether key names an inline OAuth client secret
// inside an mcpServers.<name>.oauth object. Matching is case-insensitive
// because encoding/json field matching is too, so "ClientSecret" must not
// slip past the check.
func IsMCPOAuthSecretKey(key string) bool {
	_, ok := mcpOAuthForbiddenSecretKeys[strings.ToLower(key)]
	return ok
}

// errInlineMCPOAuthClientSecret explains where the secret belongs instead.
var errInlineMCPOAuthClientSecret = errors.New(
	"oauth.clientSecret must not be stored in settings.json; save the OAuth client secret through the MCP server dialog or credentials store",
)

// UnmarshalJSON decodes an OAuth override object and rejects inline client
// secrets. The struct has no secret field, so encoding/json would silently
// drop one; failing loudly stops a user (or a remote client) from believing a
// secret took effect while it sits in plaintext on disk.
func (c *MCPOAuthConfig) UnmarshalJSON(data []byte) error {
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(data, &keys); err != nil {
		return fmt.Errorf("decode mcp oauth config: %w", err)
	}
	for k := range keys {
		if IsMCPOAuthSecretKey(k) {
			return errInlineMCPOAuthClientSecret
		}
	}
	type plain MCPOAuthConfig
	var out plain
	if err := json.Unmarshal(data, &out); err != nil {
		return fmt.Errorf("decode mcp oauth config: %w", err)
	}
	*c = MCPOAuthConfig(out)
	return nil
}

// ValidateMCPOAuthConfigJSON validates a raw oauth override object, rejecting
// inline client secrets before decoding, then applies ValidateMCPOAuthConfig.
// Callers that receive OAuth settings as raw JSON (protocol payloads, settings
// edits) use it so the secret check cannot be bypassed by decoding into a
// struct that simply drops unknown keys.
func ValidateMCPOAuthConfigJSON(raw json.RawMessage) error {
	if len(strings.TrimSpace(string(raw))) == 0 || strings.TrimSpace(string(raw)) == "null" {
		return nil
	}
	var cfg MCPOAuthConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return fmt.Errorf("validate mcp oauth config: %w", err)
	}
	return ValidateMCPOAuthConfig(&cfg)
}

// MCPServerConfig mirrors fork MCPServerConfig for settings.json mcpServers entries.
type MCPServerConfig struct {
	Command      string            `json:"command,omitempty"`
	Args         []string          `json:"args,omitempty"`
	Env          map[string]string `json:"env,omitempty"`
	Cwd          string            `json:"cwd,omitempty"`
	URL          string            `json:"url,omitempty"`
	HTTPURL      string            `json:"httpUrl,omitempty"`
	Headers      map[string]string `json:"headers,omitempty"`
	TCP          string            `json:"tcp,omitempty"`
	Type         string            `json:"type,omitempty"` // "sse" | "http"
	Timeout      *int              `json:"timeout,omitempty"`
	Trust        *bool             `json:"trust,omitempty"`
	Description  string            `json:"description,omitempty"`
	IncludeTools []string          `json:"includeTools,omitempty"`
	ExcludeTools []string          `json:"excludeTools,omitempty"`
	Disabled     *bool             `json:"disabled,omitempty"`
	// ReadOnlyTools names tools this server may run in read-only modes (ask,
	// plan, and the /readonly posture). It is an allowlist, not a denylist: a
	// server added later must not silently gain access to a mode whose whole
	// promise is that nothing changes. Tools whose MCP annotations declare
	// readOnlyHint are admitted without being listed here, but only from a
	// trusted server — the MCP spec is explicit that annotations are hints and
	// must not drive tool-use decisions for servers you have not vouched for.
	ReadOnlyTools []string `json:"readOnlyTools,omitempty"`
	// RunsOn selects where a stdio MCP server runs in remote SSH sessions:
	// "client" (default for global entries) or "host" (stdio only; enforced for
	// remote project entries so a remote repo never spawns a local process).
	RunsOn string          `json:"runsOn,omitempty"`
	OAuth  *MCPOAuthConfig `json:"oauth,omitempty"`
}

// MCPServers returns configured MCP servers from settings Raw passthrough.
func (s *Settings) MCPServers() (map[string]MCPServerConfig, error) {
	if s == nil || s.Raw == nil {
		return nil, nil
	}
	raw, ok := s.Raw["mcpServers"]
	if !ok || len(raw) == 0 {
		return nil, nil
	}
	var servers map[string]MCPServerConfig
	if err := json.Unmarshal(raw, &servers); err != nil {
		return nil, fmt.Errorf("decode mcpServers: %w", err)
	}
	return servers, nil
}

// SetMCPServer adds or replaces an MCP server entry in settings, persisting it
// to the Raw passthrough. The caller is responsible for flushing the mutation
// to disk via Loader.Save. Inline secrets in headers are rejected to keep
// settings.json credential-free (use ${ENV_VAR} references or the bearer store).
func (s *Settings) SetMCPServer(name string, cfg MCPServerConfig) error {
	if s == nil {
		return fmt.Errorf("set mcp server: nil settings")
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("mcp server name must not be empty")
	}
	if name != strings.TrimSpace(name) || strings.ContainsAny(name, " \t\n") {
		return fmt.Errorf("mcp server name %q must not contain whitespace", name)
	}
	if err := validateNoInlineMCPSecrets(cfg); err != nil {
		return err
	}
	if err := ValidateMCPReadOnlyPatterns(cfg.ReadOnlyTools); err != nil {
		return err
	}
	if err := ValidateMCPOAuthConfig(cfg.OAuth); err != nil {
		return err
	}
	servers, err := s.MCPServers()
	if err != nil {
		return err
	}
	if servers == nil {
		servers = make(map[string]MCPServerConfig)
	}
	servers[name] = cfg
	return s.writeMCPServers(servers)
}

// RemoveMCPServer deletes an MCP server entry. It is a no-op when the server is
// absent. The caller flushes the mutation via Loader.Save.
func (s *Settings) RemoveMCPServer(name string) error {
	if s == nil {
		return fmt.Errorf("remove mcp server: nil settings")
	}
	servers, err := s.MCPServers()
	if err != nil {
		return err
	}
	if _, ok := servers[name]; !ok {
		return nil
	}
	delete(servers, name)
	return s.writeMCPServers(servers)
}

// SetMCPServerDisabled toggles the disabled flag on an existing server.
func (s *Settings) SetMCPServerDisabled(name string, disabled bool) error {
	if s == nil {
		return fmt.Errorf("set mcp server disabled: nil settings")
	}
	servers, err := s.MCPServers()
	if err != nil {
		return err
	}
	cfg, ok := servers[name]
	if !ok {
		return fmt.Errorf("mcp server %q not found", name)
	}
	cfg.Disabled = &disabled
	servers[name] = cfg
	return s.writeMCPServers(servers)
}

// SetMCPServerReadOnlyTools replaces the list of tools a server may run in
// read-only modes. An empty slice clears the allowlist, returning every tool on
// that server to annotation-only admission.
func (s *Settings) SetMCPServerReadOnlyTools(name string, readOnly []string) error {
	if s == nil {
		return fmt.Errorf("set mcp server read-only tools: nil settings")
	}
	servers, err := s.MCPServers()
	if err != nil {
		return err
	}
	cfg, ok := servers[name]
	if !ok {
		return fmt.Errorf("mcp server %q not found", name)
	}
	normalized := normalizeToolList(readOnly)
	if err := ValidateMCPReadOnlyPatterns(normalized); err != nil {
		return err
	}
	cfg.ReadOnlyTools = normalized
	servers[name] = cfg
	return s.writeMCPServers(servers)
}

// ValidateMCPReadOnlyPatterns checks that any glob metacharacter entry in
// readOnlyTools parses with path.Match so broken patterns are caught on save
// instead of silently failing closed at MCP connect time.
func ValidateMCPReadOnlyPatterns(patterns []string) error {
	for _, raw := range patterns {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		if strings.ContainsAny(p, "*?[") {
			if _, err := path.Match(p, ""); err != nil {
				return fmt.Errorf("invalid readOnlyTools glob pattern %q: %w", p, err)
			}
		}
	}
	return nil
}

// ValidateMCPOAuthConfig validates optional non-secret OAuth overrides so
// invalid loopback ports or non-HTTPS Client ID Metadata Document URLs are
// caught at save time rather than failing mid-handshake.
func ValidateMCPOAuthConfig(cfg *MCPOAuthConfig) error {
	if cfg == nil {
		return nil
	}
	if cfg.RedirectPort < 0 || cfg.RedirectPort > 65535 {
		return fmt.Errorf("oauth.redirectPort must be between 0 and 65535, got %d", cfg.RedirectPort)
	}
	if raw := strings.TrimSpace(cfg.ClientMetadataURL); raw != "" {
		u, err := url.Parse(raw)
		if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" || u.Path == "" || u.Path == "/" {
			return fmt.Errorf("oauth.clientMetadataUrl %q must be a non-root https:// URL", raw)
		}
	}
	return nil
}

// SetMCPServerToolFilter replaces the include/exclude tool lists for a server.
// Empty slices clear the corresponding filter.
func (s *Settings) SetMCPServerToolFilter(name string, include, exclude []string) error {
	if s == nil {
		return fmt.Errorf("set mcp server tool filter: nil settings")
	}
	servers, err := s.MCPServers()
	if err != nil {
		return err
	}
	cfg, ok := servers[name]
	if !ok {
		return fmt.Errorf("mcp server %q not found", name)
	}
	cfg.IncludeTools = normalizeToolList(include)
	cfg.ExcludeTools = normalizeToolList(exclude)
	servers[name] = cfg
	return s.writeMCPServers(servers)
}

// writeMCPServers serializes the server map back into Raw["mcpServers"], or
// removes the key entirely when no servers remain.
func (s *Settings) writeMCPServers(servers map[string]MCPServerConfig) error {
	if s.Raw == nil {
		s.Raw = make(map[string]json.RawMessage)
	}
	if len(servers) == 0 {
		delete(s.Raw, "mcpServers")
		return nil
	}
	b, err := json.Marshal(servers)
	if err != nil {
		return fmt.Errorf("encode mcpServers: %w", err)
	}
	s.Raw["mcpServers"] = b
	return nil
}

// normalizeToolList trims, drops empties, sorts, and dedupes a tool-name slice,
// returning nil when the result is empty so the field is omitted from JSON.
func normalizeToolList(in []string) []string {
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, item := range in {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if _, dup := seen[item]; dup {
			continue
		}
		seen[item] = struct{}{}
		out = append(out, item)
	}
	if len(out) == 0 {
		return nil
	}
	sort.Strings(out)
	return out
}

// validateNoInlineMCPSecrets rejects literal credentials in a server's headers.
// Env-var references (${VAR}) are allowed; empty values are ignored.
func validateNoInlineMCPSecrets(cfg MCPServerConfig) error {
	for key, value := range cfg.Headers {
		if IsInlineSecretHeader(key, value) {
			return fmt.Errorf("header %q must not contain an inline secret; use an env-var reference like ${TOKEN} or store a bearer token via the credentials store", key)
		}
	}
	return nil
}

// IsInlineSecretHeader reports whether a header key/value pair is a literal
// secret that should not be stored directly in settings.json. Env-var references
// (${VAR}) and credentials-store references (${secret:NAME}) are permitted.
func IsInlineSecretHeader(key, value string) bool {
	value = strings.TrimSpace(value)
	if value == "" || strings.Contains(value, "${") {
		return false
	}
	lk := strings.ToLower(key)
	return lk == "authorization" ||
		strings.Contains(lk, "token") ||
		strings.Contains(lk, "key") ||
		strings.Contains(lk, "secret")
}

// PruneToolSchemasEnabled returns whether MCP tool schemas should be pruned to
// save tokens (e.g. description truncation). Defaults to true if not specified.
func PruneToolSchemasEnabled(global, project *Settings) bool {
	merged := mergeSettings(global, project)
	if merged != nil && merged.Sagittarius != nil && merged.Sagittarius.MCP != nil && merged.Sagittarius.MCP.PruneToolSchemas != nil {
		return *merged.Sagittarius.MCP.PruneToolSchemas
	}
	// Default to true for significant token savings.
	return true
}
