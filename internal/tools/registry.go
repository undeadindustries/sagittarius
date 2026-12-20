package tools

import (
	"fmt"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/bgproc"
	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/modes"
	"github.com/undeadindustries/sagittarius/internal/provider"
)

// mcpToolPrefix marks a registered tool as MCP-sourced (mirrors
// internal/mcp.ToolPrefix; duplicated here to keep tools dependency-free).
const mcpToolPrefix = "mcp_"

// Registry holds built-in tools indexed by wire name.
type Registry struct {
	byName  map[string]Tool
	order   []Tool
	aliases map[string]string
}

// ToolSource classifies where a registered tool comes from.
type ToolSource string

const (
	// SourceBuiltin marks a code-defined Sagittarius tool (never editable).
	SourceBuiltin ToolSource = "builtin"
	// SourceSkill marks the activate_skill tool (built-in, skill-backed).
	SourceSkill ToolSource = "skill"
	// SourceMCP marks a tool discovered from an MCP server.
	SourceMCP ToolSource = "mcp"
)

// ToolEntry is a registry row for the read-only tool inventory UI.
type ToolEntry struct {
	Name        string
	Description string
	Source      ToolSource
	// ReadOnly is true for built-in and skill tools, which the user can view but
	// not edit or remove.
	ReadOnly bool
}

// ListEntries returns one entry per registered tool, classified by source, in
// registration order. MCP tools are flagged not read-only so the inventory UI
// can offer per-tool enable/disable; built-in and skill tools are read-only.
func (r *Registry) ListEntries() []ToolEntry {
	out := make([]ToolEntry, 0, len(r.order))
	for _, tool := range r.order {
		name := tool.Name()
		source := SourceBuiltin
		readOnly := true
		switch {
		case strings.HasPrefix(name, mcpToolPrefix):
			source = SourceMCP
			readOnly = false
		case name == activateSkillToolName:
			source = SourceSkill
		}
		out = append(out, ToolEntry{
			Name:        name,
			Description: tool.Declaration().Description,
			Source:      source,
			ReadOnly:    readOnly,
		})
	}
	return out
}

// RegistryOption configures optional built-in tool behavior.
type RegistryOption func(*registryConfig)

type registryConfig struct {
	allowFix           bool
	bgMgr              *bgproc.Manager
	editEnabled        bool
	symbolsEnabled     bool
	symbolsPreferGopls bool
	webSearchEnabled   bool
	webSearchBackend   config.WebSearchBackend
	webFetchEnabled    bool
	webUtilityClient   *provider.GeminiUtilityClient
	webDirectFetch     bool
	webMaxFetchBytes   int
	spillDir           string
	scriptToolEnabled  bool
}

// WithBackgroundManager provides a background process manager to tools.
func WithBackgroundManager(mgr *bgproc.Manager) RegistryOption {
	return func(c *registryConfig) { c.bgMgr = mgr }
}

// WithAllowFix permits run_project_checks to run mutating formatters/auto-fixers
// (fix=true). When false (the default), fix requests are rejected.
func WithAllowFix(allow bool) RegistryOption {
	return func(c *registryConfig) { c.allowFix = allow }
}

// WithEdit controls the edit tool. enabled toggles its registration (it is
// registered by default).
func WithEdit(enabled bool) RegistryOption {
	return func(c *registryConfig) {
		c.editEnabled = enabled
	}
}

// WithSymbols controls the find_symbol tool. enabled toggles its registration
// (it is registered by default); preferGopls only tweaks the tool's description
// to point at gopls MCP tools on Go modules. It never couples the tools at
// runtime.
func WithSymbols(enabled, preferGopls bool) RegistryOption {
	return func(c *registryConfig) {
		c.symbolsEnabled = enabled
		c.symbolsPreferGopls = preferGopls
	}
}

// WithSpillDir sets the directory used to persist truncated tool outputs.
func WithSpillDir(dir string) RegistryOption {
	return func(c *registryConfig) { c.spillDir = dir }
}

// WithScriptTool toggles registration of the run_script batch tool.
func WithScriptTool(enabled bool) RegistryOption {
	return func(c *registryConfig) { c.scriptToolEnabled = enabled }
}

// WithWebTools toggles registration of google_web_search and web_fetch tools.
func WithWebTools(searchEnabled, fetchEnabled bool, client *provider.GeminiUtilityClient, directWebFetch bool, maxFetchBytes int) RegistryOption {
	return func(c *registryConfig) {
		c.webSearchEnabled = searchEnabled
		c.webFetchEnabled = fetchEnabled
		c.webUtilityClient = client
		c.webDirectFetch = directWebFetch
		c.webMaxFetchBytes = maxFetchBytes
	}
}

// WithWebSearchBackend configures the backend selection policy for google_web_search.
func WithWebSearchBackend(backend config.WebSearchBackend) RegistryOption {
	return func(c *registryConfig) {
		c.webSearchBackend = backend
	}
}

// NewBuiltinRegistry registers all core built-in tools for a workspace.
func NewBuiltinRegistry(ws *Workspace, opts ...RegistryOption) *Registry {
	// find_symbol is on by default; a caller must opt out via WithSymbols(false, …).
	cfg := registryConfig{editEnabled: true, symbolsEnabled: true, symbolsPreferGopls: true}
	for _, opt := range opts {
		opt(&cfg)
	}
	r := &Registry{
		byName:  make(map[string]Tool),
		aliases: copyAliases(),
	}
	for _, tool := range []Tool{
		newReadFileTool(ws, cfg.spillDir),
		newWriteFileTool(ws),
		newListDirectoryTool(ws),
		newShellTool(ws, cfg.bgMgr, cfg.spillDir),
		newGrepTool(ws, cfg.spillDir),
		newProjectChecksTool(ws, cfg.allowFix),
	} {
		r.Register(tool)
	}
	if cfg.editEnabled {
		r.Register(newEditTool(ws))
	}
	if cfg.symbolsEnabled {
		r.Register(newFindSymbolTool(ws, cfg.symbolsPreferGopls, cfg.spillDir))
	}
	// google_web_search uses Gemini grounding when available, else Brave Search API
	// or DuckDuckGo fallback. It registers whenever webSearchEnabled is true.
	if cfg.webSearchEnabled {
		r.Register(newGoogleWebSearchTool(cfg.webUtilityClient, cfg.webSearchBackend))
	}
	if cfg.webFetchEnabled {
		r.Register(newWebFetchTool(cfg.webUtilityClient, cfg.webDirectFetch, cfg.webMaxFetchBytes))
	}
	if cfg.scriptToolEnabled {
		r.Register(newScriptTool(r))
	}
	return r
}

// Register adds a tool to the registry.
func (r *Registry) Register(tool Tool) {
	name := tool.Name()
	r.byName[name] = tool
	r.order = append(r.order, tool)
}

// Lookup resolves a tool by wire name or legacy alias.
func (r *Registry) Lookup(name string) (Tool, bool) {
	if tool, ok := r.byName[name]; ok {
		return tool, true
	}
	if canonical, ok := r.aliases[name]; ok {
		tool, ok := r.byName[canonical]
		return tool, ok
	}
	return nil, false
}

// ListDeclarations returns tool schemas for provider.GenerateRequest.Tools.
func (r *Registry) ListDeclarations() []provider.ToolDeclaration {
	out := make([]provider.ToolDeclaration, 0, len(r.order))
	for _, tool := range r.order {
		out = append(out, tool.Declaration())
	}
	return out
}

// ListDeclarationsForMode returns tool schemas visible to the model for the
// given interaction mode (for example plan/ask hide shell tools, and
// agent/debug/ask hide plan-only tools such as present_plan).
func (r *Registry) ListDeclarationsForMode(mode modes.Mode) []provider.ToolDeclaration {
	out := make([]provider.ToolDeclaration, 0, len(r.order))
	for _, tool := range r.order {
		if ToolValueVisibleInMode(mode, tool) {
			out = append(out, tool.Declaration())
		}
	}
	return out
}

func copyAliases() map[string]string {
	out := make(map[string]string, len(legacyAliases))
	for k, v := range legacyAliases {
		out[k] = v
	}
	return out
}

func stringArg(args map[string]any, key string) (string, error) {
	raw, ok := args[key]
	if !ok {
		return "", missingParamError(args, key)
	}
	s, ok := raw.(string)
	if !ok || strings.TrimSpace(s) == "" {
		return "", fmt.Errorf("parameter %q must be a non-empty string", key)
	}
	return s, nil
}

// presentStringArg requires the key to be present and hold a string, but
// allows an empty value: writing an empty file and deleting a snippet with
// edit are both legitimate.
func presentStringArg(args map[string]any, key string) (string, error) {
	raw, ok := args[key]
	if !ok {
		return "", missingParamError(args, key)
	}
	s, ok := raw.(string)
	if !ok {
		return "", fmt.Errorf("parameter %q must be a string", key)
	}
	return s, nil
}

func optionalStringArg(args map[string]any, key string) string {
	raw, ok := args[key]
	if !ok {
		return ""
	}
	s, ok := raw.(string)
	if !ok {
		return ""
	}
	return s
}

func intArg(args map[string]any, key string) (int, bool, error) {
	raw, ok := args[key]
	if !ok {
		return 0, false, nil
	}
	switch v := raw.(type) {
	case int:
		return v, true, nil
	case int64:
		return int(v), true, nil
	case float64:
		return int(v), true, nil
	default:
		return 0, false, fmt.Errorf("parameter %q must be an integer", key)
	}
}

func boolArg(args map[string]any, key string) (bool, bool, error) {
	raw, ok := args[key]
	if !ok {
		return false, false, nil
	}
	switch v := raw.(type) {
	case bool:
		return v, true, nil
	default:
		return false, false, fmt.Errorf("parameter %q must be a boolean", key)
	}
}
