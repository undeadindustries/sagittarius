package agent

import (
	"context"
	"fmt"
	"log/slog"
	"sync"

	"github.com/undeadindustries/sagittarius/internal/bgproc"
	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/extensions"
	"github.com/undeadindustries/sagittarius/internal/mcp"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/skills"
	"github.com/undeadindustries/sagittarius/internal/tools"
)

// Catalog assembles built-in, MCP, and skill tools into one registry.
type Catalog struct {
	ws                 *tools.Workspace
	mcp                *mcp.Manager
	skills             *skills.Manager
	extensions         *extensions.Loader
	settings           *config.Settings
	bgMgr              *bgproc.Manager
	allowFix           bool
	researchSubagents  bool
	codingSubagents    bool
	editEnabled        bool
	symbolsEnabled     bool
	symbolsPreferGopls bool
	webSearchEnabled   bool
	webSearchBackend   config.WebSearchBackend
	webFetchEnabled    bool
	webDirectFetch     bool
	webMaxFetchBytes   int
	webUtilityModel    string
	webUtilityMu       sync.Mutex
	webUtilityGen      uint64
	webUtilityBuilt    bool
	webUtilityClient   *provider.GeminiUtilityClient
	spillDir           string
	scriptToolEnabled  bool
	scratchpadEnabled  bool
	skillsEnabled      bool
	isolated           bool
}

// CatalogConfig configures tool catalog assembly.
type CatalogConfig struct {
	Workspace  *tools.Workspace
	MCP        *mcp.Manager
	Skills     *skills.Manager
	Extensions *extensions.Loader
	Settings   *config.Settings
	BgMgr      *bgproc.Manager
	ClientName string
	Version    string
	// AllowFix permits run_project_checks to run mutating formatters (fix=true).
	AllowFix         bool
	EditEnabled      bool
	PruneToolSchemas bool
	// SymbolsEnabled toggles registration of the find_symbol tool (default true).
	SymbolsEnabled bool
	// SymbolsPreferGopls tweaks find_symbol's description on Go modules.
	SymbolsPreferGopls bool
	// WebSearchEnabled toggles the google_web_search tool.
	WebSearchEnabled bool
	// WebFetchEnabled toggles the web_fetch tool.
	WebFetchEnabled bool
	// SpillDir is where truncated tool outputs are written for later read_file.
	SpillDir string
	// ScriptToolEnabled toggles registration of run_script (default false).
	ScriptToolEnabled bool
	// ResearchSubagentsEnabled and CodingSubagentsEnabled are change-detection
	// state only: the task and code_task tools are registered by the runner
	// (NewRunner and App.SetRegistry), because they need a *Runner. Tracking
	// them here is what makes a live /settings toggle rebuild the registry.
	ResearchSubagentsEnabled bool
	CodingSubagentsEnabled   bool
	// ScratchpadEnabled is change-detection state for the same reason: the
	// update_scratchpad tool needs a *Runner, so the runner registers it.
	ScratchpadEnabled bool
	// SkillsEnabled toggles agent skills altogether (default true when nil;
	// pointer so a zero-value CatalogConfig in tests stays enabled).
	SkillsEnabled *bool
	// Isolated suppresses global extensions and MCP servers for clean-room
	// benchmark sessions.
	Isolated bool
}

// ResearchSubagentsEnabled reports the catalog's current research-subagent
// toggle, refreshed from settings by RefreshBuiltinToggles.
func (c *Catalog) ResearchSubagentsEnabled() bool { return c != nil && c.researchSubagents }

// CodingSubagentsEnabled reports the catalog's current coding-subagent toggle.
func (c *Catalog) CodingSubagentsEnabled() bool { return c != nil && c.codingSubagents }

// SkillsEnabled reports the catalog's current skills toggle.
func (c *Catalog) SkillsEnabled() bool { return c != nil && c.skillsEnabled }

// NewCatalog constructs a tool catalog.
func NewCatalog(cfg CatalogConfig) (*Catalog, error) {
	if cfg.Workspace == nil {
		return nil, fmt.Errorf("tool catalog: workspace is required")
	}
	if cfg.MCP == nil {
		cfg.MCP = mcp.NewManager(mcp.ManagerConfig{
			ClientName:       cfg.ClientName,
			ClientVersion:    cfg.Version,
			PruneToolSchemas: cfg.PruneToolSchemas,
		})
	}
	if cfg.Skills == nil {
		cfg.Skills = skills.NewManager(cfg.Workspace.Root(), true)
	}
	if cfg.Extensions == nil {
		cfg.Extensions = extensions.NewLoader()
	}
	directFetch := config.WebDirectFetch(cfg.Settings, nil)
	skillsEnabled := config.SkillsEnabled(cfg.Settings, nil)
	if cfg.SkillsEnabled != nil {
		skillsEnabled = *cfg.SkillsEnabled
	}
	cfg.Skills.SetEnabled(skillsEnabled)

	return &Catalog{
		ws:                 cfg.Workspace,
		mcp:                cfg.MCP,
		skills:             cfg.Skills,
		extensions:         cfg.Extensions,
		settings:           cfg.Settings,
		bgMgr:              cfg.BgMgr,
		allowFix:           cfg.AllowFix,
		researchSubagents:  cfg.ResearchSubagentsEnabled,
		codingSubagents:    cfg.CodingSubagentsEnabled,
		editEnabled:        cfg.EditEnabled,
		symbolsEnabled:     cfg.SymbolsEnabled,
		symbolsPreferGopls: cfg.SymbolsPreferGopls,
		webSearchEnabled:   cfg.WebSearchEnabled,
		webSearchBackend:   config.WebSearchBackendSetting(cfg.Settings, nil),
		webFetchEnabled:    cfg.WebFetchEnabled,
		webDirectFetch:     directFetch,
		webMaxFetchBytes:   config.WebMaxFetchBytes(cfg.Settings, nil, directFetch),
		webUtilityModel:    config.WebUtilityModel(cfg.Settings, nil),
		spillDir:           cfg.SpillDir,
		scriptToolEnabled:  cfg.ScriptToolEnabled,
		scratchpadEnabled:  cfg.ScratchpadEnabled,
		skillsEnabled:      skillsEnabled,
		isolated:           cfg.Isolated,
	}, nil
}

// RefreshBuiltinToggles re-resolves the built-in tool toggles from the given
// settings document and reports whether any of them changed. Callers rebuild the
// registry only on a true result, so a mode switch or model pick stays cheap
// while a /settings toggle still takes effect without a restart.
//
// CatalogConfig's flags seed the initial state; from the first refresh on, the
// settings document is authoritative. main.go derives those flags from the same
// resolvers, so the two agree at startup.
func (c *Catalog) RefreshBuiltinToggles(s *config.Settings) bool {
	if c == nil {
		return false
	}
	next := c.resolveToggles(s)
	changed := next != c.toggles()
	c.applyToggles(next)
	return changed
}

// builtinToggles is the full set of settings-driven built-in tool configuration.
// It is deliberately comparable so change detection is one comparison and adding
// a field cannot silently escape it.
type builtinToggles struct {
	allowFix           bool
	researchSubagents  bool
	codingSubagents    bool
	editEnabled        bool
	symbolsEnabled     bool
	symbolsPreferGopls bool
	webSearchEnabled   bool
	webSearchBackend   config.WebSearchBackend
	webFetchEnabled    bool
	webDirectFetch     bool
	webMaxFetchBytes   int
	webUtilityModel    string
	scriptToolEnabled  bool
	scratchpadEnabled  bool
	skillsEnabled      bool
}

func (c *Catalog) resolveToggles(s *config.Settings) builtinToggles {
	directFetch := config.WebDirectFetch(s, nil)
	return builtinToggles{
		allowFix:           config.VerifyAllowFix(s, nil),
		researchSubagents:  config.ResearchSubagentsEnabled(s, nil),
		codingSubagents:    config.CodingSubagentsEnabled(s, nil),
		editEnabled:        config.EditEnabled(s, nil),
		symbolsEnabled:     config.SymbolsEnabled(s, nil),
		symbolsPreferGopls: config.SymbolsPreferGopls(s, nil),
		webSearchEnabled:   config.WebSearchEnabled(s, nil),
		webSearchBackend:   config.WebSearchBackendSetting(s, nil),
		webFetchEnabled:    config.WebFetchEnabled(s, nil),
		webDirectFetch:     directFetch,
		webMaxFetchBytes:   config.WebMaxFetchBytes(s, nil, directFetch),
		webUtilityModel:    config.WebUtilityModel(s, nil),
		scriptToolEnabled:  config.ScriptToolEnabled(s, nil),
		scratchpadEnabled:  config.ScratchpadEnabled(s, nil),
		skillsEnabled:      config.SkillsEnabled(s, nil),
	}
}

func (c *Catalog) toggles() builtinToggles {
	return builtinToggles{
		allowFix:           c.allowFix,
		researchSubagents:  c.researchSubagents,
		codingSubagents:    c.codingSubagents,
		editEnabled:        c.editEnabled,
		symbolsEnabled:     c.symbolsEnabled,
		symbolsPreferGopls: c.symbolsPreferGopls,
		webSearchEnabled:   c.webSearchEnabled,
		webSearchBackend:   c.webSearchBackend,
		webFetchEnabled:    c.webFetchEnabled,
		webDirectFetch:     c.webDirectFetch,
		webMaxFetchBytes:   c.webMaxFetchBytes,
		webUtilityModel:    c.webUtilityModel,
		scriptToolEnabled:  c.scriptToolEnabled,
		scratchpadEnabled:  c.scratchpadEnabled,
		skillsEnabled:      c.skillsEnabled,
	}
}

func (c *Catalog) applyToggles(t builtinToggles) {
	c.allowFix = t.allowFix
	c.researchSubagents = t.researchSubagents
	c.codingSubagents = t.codingSubagents
	c.editEnabled = t.editEnabled
	c.symbolsEnabled = t.symbolsEnabled
	c.symbolsPreferGopls = t.symbolsPreferGopls
	utilityModelChanged := c.webUtilityModel != t.webUtilityModel
	c.webSearchEnabled = t.webSearchEnabled
	c.webSearchBackend = t.webSearchBackend
	c.webFetchEnabled = t.webFetchEnabled
	c.webDirectFetch = t.webDirectFetch
	c.webMaxFetchBytes = t.webMaxFetchBytes
	c.webUtilityModel = t.webUtilityModel
	c.scriptToolEnabled = t.scriptToolEnabled
	c.scratchpadEnabled = t.scratchpadEnabled
	c.skillsEnabled = t.skillsEnabled
	c.skills.SetEnabled(t.skillsEnabled)
	if utilityModelChanged {
		c.InvalidateWebUtilityClient()
	}
}

// InvalidateWebUtilityClient drops any cached GeminiUtilityClient so the next
// registry build picks up newly saved credentials or sagittarius.web.utilityModel
// changes without restarting the session.
func (c *Catalog) InvalidateWebUtilityClient() {
	if c == nil {
		return
	}
	c.webUtilityMu.Lock()
	c.webUtilityGen++
	c.webUtilityBuilt = false
	c.webUtilityClient = nil
	c.webUtilityMu.Unlock()
}

func (c *Catalog) getWebUtilityClient() *provider.GeminiUtilityClient {
	if !c.webSearchEnabled && !c.webFetchEnabled {
		return nil
	}
	c.webUtilityMu.Lock()
	if c.webUtilityBuilt {
		cached := c.webUtilityClient
		c.webUtilityMu.Unlock()
		return cached
	}
	gen := c.webUtilityGen
	settings := c.settings
	model := c.webUtilityModel
	c.webUtilityMu.Unlock()

	client, err := provider.NewWebUtilityClient(context.Background(), settings, model)
	if err != nil {
		slog.Debug("web tools: gemini utility client unavailable", "error", err)
		client = nil
	}

	c.webUtilityMu.Lock()
	if c.webUtilityGen == gen {
		c.webUtilityClient = client
		c.webUtilityBuilt = true
	}
	c.webUtilityMu.Unlock()
	return client
}

func (c *Catalog) needsWebUtilityClient() bool {
	if c.webFetchEnabled {
		return true
	}
	return c.webSearchEnabled && (c.webSearchBackend == config.WebSearchBackendAuto || c.webSearchBackend == config.WebSearchBackendGemini)
}

// BuildRegistry assembles the current registry without reconnecting MCP servers.
// Built-in tool toggles come from the fields RefreshBuiltinToggles maintains, so
// a /settings change takes effect on the next rebuild without a restart.
func (c *Catalog) BuildRegistry() *tools.Registry {
	var utilityClient *provider.GeminiUtilityClient
	if c.needsWebUtilityClient() {
		utilityClient = c.getWebUtilityClient()
	}
	reg := tools.NewBuiltinRegistry(c.ws,
		tools.WithAllowFix(c.allowFix),
		tools.WithBackgroundManager(c.bgMgr),
		tools.WithEdit(c.editEnabled),
		tools.WithSymbols(c.symbolsEnabled, c.symbolsPreferGopls),
		tools.WithWebTools(
			c.webSearchEnabled,
			c.webFetchEnabled,
			utilityClient,
			c.webDirectFetch,
			c.webMaxFetchBytes,
		),
		tools.WithWebSearchBackend(c.webSearchBackend),
		tools.WithSpillDir(c.spillDir),
		tools.WithScriptTool(c.scriptToolEnabled),
	)
	if c.skillsEnabled {
		reg.Register(tools.NewActivateSkillTool(c.skills))
	}
	for _, tool := range c.mcp.Tools() {
		reg.Register(wrapMCPTool(tool))
	}
	return reg
}

// RebuildRegistryWithFilters re-applies each MCP server's include/exclude tool
// filter from the current settings to the already-discovered tool cache (no
// reconnect, no network) and returns a fresh registry. Use for tool-filter
// toggles, where only policy changed and the live connections are unchanged.
func (c *Catalog) RebuildRegistryWithFilters() (*tools.Registry, error) {
	servers, err := c.mergeMCPServers()
	if err != nil {
		return nil, err
	}
	c.mcp.ApplyToolFilters(servers)
	return c.BuildRegistry(), nil
}

// RefreshMCPToolFilters re-applies MCP server include/exclude tool filters from
// the current settings to the already-discovered tool cache and reports whether
// the active MCP tool set changed.
func (c *Catalog) RefreshMCPToolFilters() bool {
	if c == nil || c.mcp == nil {
		return false
	}
	servers, err := c.mergeMCPServers()
	if err != nil {
		return false
	}
	return c.mcp.ApplyToolFiltersChanged(servers)
}

// Reload refreshes extensions, MCP servers, skills, and returns an assembled registry.
func (c *Catalog) Reload(ctx context.Context) (*tools.Registry, error) {
	if _, err := c.ReloadLocal(ctx); err != nil {
		return nil, err
	}
	return c.ReloadMCP(ctx)
}

// ReloadLocal refreshes local extensions and skills without connecting to
// external MCP servers. Callers using deferred warmup use it to make built-in
// and skill tools available immediately, then follow up with ReloadMCP.
func (c *Catalog) ReloadLocal(ctx context.Context) (*tools.Registry, error) {
	if c.isolated {
		if err := c.skills.Discover(ctx, nil); err != nil {
			return nil, fmt.Errorf("reload skills: %w", err)
		}
		return c.BuildRegistry(), nil
	}
	if err := c.extensions.Reload(c.settings); err != nil {
		return nil, fmt.Errorf("reload extensions: %w", err)
	}
	if err := c.skills.Discover(ctx, c.extensions.ActiveSkills()); err != nil {
		return nil, fmt.Errorf("reload skills: %w", err)
	}
	return c.BuildRegistry(), nil
}

// ReloadMCP reconnects configured MCP servers (or tears down existing ones when
// none remain) and returns a freshly assembled registry.
func (c *Catalog) ReloadMCP(ctx context.Context) (*tools.Registry, error) {
	servers, err := c.mergeMCPServers()
	if err != nil {
		return nil, err
	}
	if err := c.mcp.Reload(ctx, servers, config.PruneToolSchemasEnabled(c.settings, nil)); err != nil {
		return nil, fmt.Errorf("reload mcp: %w", err)
	}
	return c.BuildRegistry(), nil
}

// WarmMCP performs initial MCP server discovery for a deferred-warmup runtime.
// Unlike ReloadMCP, a fresh runtime has no prior MCP connections to tear down,
// so it returns (nil, nil) when no servers are configured to skip a redundant
// runner registry swap.
func (c *Catalog) WarmMCP(ctx context.Context) (*tools.Registry, error) {
	servers, err := c.mergeMCPServers()
	if err != nil {
		return nil, err
	}
	if len(servers) == 0 {
		return nil, nil
	}
	if err := c.mcp.Reload(ctx, servers, config.PruneToolSchemasEnabled(c.settings, nil)); err != nil {
		return nil, fmt.Errorf("warm mcp: %w", err)
	}
	return c.BuildRegistry(), nil
}

func (c *Catalog) mergeMCPServers() (map[string]config.MCPServerConfig, error) {
	if c.isolated {
		return map[string]config.MCPServerConfig{}, nil
	}
	servers := make(map[string]config.MCPServerConfig)
	if c.settings != nil {
		fromSettings, err := c.settings.MCPServers()
		if err != nil {
			return nil, err
		}
		for name, cfg := range fromSettings {
			servers[name] = cfg
		}
	}
	for name, cfg := range c.extensions.ActiveMCPServers() {
		servers[name] = cfg
	}
	return servers, nil
}

// SetSettings updates the settings pointer used by Reload and mergeMCPServers.
// Call before ReloadTools when the active settings document has changed (e.g.
// after a scoped save that updates the merged view).
func (c *Catalog) SetSettings(s *config.Settings) {
	if c != nil {
		c.settings = s
	}
}

// Workspace exposes the workspace bound to c (nil when c is nil).
func (c *Catalog) Workspace() *tools.Workspace {
	if c == nil {
		return nil
	}
	return c.ws
}

// MCPManager exposes the underlying MCP manager for slash status output.
func (c *Catalog) MCPManager() *mcp.Manager { return c.mcp }

// SkillManager exposes the skill manager for slash commands.
func (c *Catalog) SkillManager() *skills.Manager { return c.skills }

// ExtensionLoader exposes the extension loader.
func (c *Catalog) ExtensionLoader() *extensions.Loader { return c.extensions }

// Close releases MCP connections.
func (c *Catalog) Close() error {
	return c.mcp.Close()
}

type mcpToolAdapter struct{ inner *mcp.DiscoveredTool }

func wrapMCPTool(tool *mcp.DiscoveredTool) tools.Tool {
	return &mcpToolAdapter{inner: tool}
}

func (a *mcpToolAdapter) Name() string { return a.inner.Name() }

func (a *mcpToolAdapter) RequiresConfirmation() bool { return a.inner.RequiresConfirmation() }

// ReadOnlyHint forwards the wrapped tool's read-only resolution (server trust
// plus the readOnlyTools allowlist plus the tool's own annotation). Without
// this the adapter hides the hint from the scheduler's mode and lease gates,
// and every MCP tool fails closed in ask/plan and in leased subagents.
func (a *mcpToolAdapter) ReadOnlyHint() bool { return a.inner.ReadOnlyHint() }

func (a *mcpToolAdapter) Declaration() provider.ToolDeclaration { return a.inner.Declaration() }

func (a *mcpToolAdapter) Execute(ctx context.Context, args map[string]any) (map[string]any, error) {
	return a.inner.Execute(ctx, args)
}

var _ tools.Tool = (*mcpToolAdapter)(nil)
