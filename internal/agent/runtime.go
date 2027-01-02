package agent

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/agents"
	"github.com/undeadindustries/sagittarius/internal/bgproc"
	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/extensions"
	"github.com/undeadindustries/sagittarius/internal/lsp"
	"github.com/undeadindustries/sagittarius/internal/mcp"
	"github.com/undeadindustries/sagittarius/internal/skills"
	"github.com/undeadindustries/sagittarius/internal/tools"
)

// Runtime wires MCP, skills, extensions, and the tool catalog for one session.
type Runtime struct {
	Catalog     *Catalog
	Agents      *agents.Registry
	Settings    *config.Settings
	BgMgr       *bgproc.Manager
	LSPPool     *lsp.Pool
	ownsLSPPool bool
	workDir     string
	host        tools.Host
	// fileState is shared by the parent runner and every subagent it launches,
	// so a write by one is visible as staleness to the others.
	fileState *tools.FileStateRegistry
}

// Host returns the execution host configured on this runtime, or LocalHost
// when r is nil or unset.
func (r *Runtime) Host() tools.Host {
	if r == nil || r.host == nil {
		return tools.LocalHost{}
	}
	return r.host
}

// FileState returns the registry coordinating file access across the parent
// agent and its subagents. It is never nil for a constructed Runtime; a nil
// Runtime yields a nil registry, whose methods are themselves nil-safe.
func (r *Runtime) FileState() *tools.FileStateRegistry {
	if r == nil {
		return nil
	}
	return r.fileState
}

// RuntimeConfig configures session-scoped MCP/skills/extensions services.
type RuntimeConfig struct {
	Settings *config.Settings
	WorkDir  string
	// ProjectDirName overrides the workspace-local metadata directory name
	// (defaults to config.SagittariusDir when blank).
	ProjectDirName string
	// PlansConfig configures the workspace's active plans directory (global home
	// or workspace fallback) for file tools bound to this Runtime.
	PlansConfig tools.PlansConfig
	// SkillReadRoots configures read-only skill resource roots (user global
	// skills and remote synced skill caches) readable by read_file/list_directory/grep.
	SkillReadRoots []tools.SkillReadRoot
	Host           tools.Host
	// LSPPool, when non-nil, shares an externally refcounted project LSP pool
	// across sessions on the same workspace; Runtime.Close leaves its lifecycle
	// to the caller.
	LSPPool       *lsp.Pool
	ClientName    string
	ClientVersion string
	Trusted       bool
	// AllowFix permits run_project_checks to run mutating formatters (fix=true).
	AllowFix bool
	// EditEnabled toggles registration of the edit tool (default true).
	EditEnabled bool
	// ResearchSubagentsEnabled toggles the read-only task tool (default false).
	ResearchSubagentsEnabled bool
	// CodingSubagentsEnabled toggles the write-capable code_task tool
	// (default false).
	CodingSubagentsEnabled bool
	// PruneToolSchemas truncates MCP schemas to save tokens.
	PruneToolSchemas bool
	// SymbolsEnabled toggles registration of the find_symbol tool (default true).
	SymbolsEnabled bool
	// SymbolsPreferGopls tweaks find_symbol's description on Go modules.
	SymbolsPreferGopls bool
	// WebSearchEnabled toggles the google_web_search tool.
	WebSearchEnabled bool
	// WebFetchEnabled toggles the web_fetch tool.
	WebFetchEnabled bool
	// SpillDir is where truncated tool outputs are written.
	SpillDir string
	// ScriptToolEnabled toggles registration of run_script (default false).
	ScriptToolEnabled bool
	// ScratchpadEnabled toggles registration of update_scratchpad (default true).
	ScratchpadEnabled bool
	// SkillsEnabled toggles agent skills altogether (default true when nil).
	SkillsEnabled *bool
	// DeferMCP skips blocking on MCP server connections during NewRuntime so
	// daemon callers can populate local tools first and finish MCP discovery
	// asynchronously via WarmMCP.
	DeferMCP bool
	// Isolated enables benchmark clean-room mode: skips user-global skills,
	// global extensions, and global MCP servers.
	Isolated bool
}

// NewRuntime constructs and performs an initial tool catalog reload.
// cfg.WorkDir is required and must be an absolute workspace path.
func NewRuntime(ctx context.Context, cfg RuntimeConfig) (*Runtime, error) {
	workDir := strings.TrimSpace(cfg.WorkDir)
	if workDir == "" {
		return nil, fmt.Errorf("runtime workdir: work directory is required")
	}
	ws, err := tools.NewWorkspace(workDir, cfg.Host)
	if err != nil {
		return nil, fmt.Errorf("runtime workspace: %w", err)
	}
	if pd := strings.TrimSpace(cfg.ProjectDirName); pd != "" {
		ws.SetProjectDirName(pd)
	}
	ws.ApplyPlansConfig(cfg.PlansConfig)
	if len(cfg.SkillReadRoots) > 0 {
		ws.SetSkillReadRoots(cfg.SkillReadRoots)
	}
	hostEnv, _ := ws.Host().Env(ctx)
	var clientEnv []string
	if !isDefaultLocalHost(ws.Host()) {
		clientEnv = os.Environ()
	}
	extLoader := extensions.NewLoader()
	skillMgr := skills.NewManagerWithFS(ws.Root(), cfg.Trusted, ws.Host())
	skillMgr.SetProjectDirName(ws.ProjectDirName())
	skillMgr.SetSkipUserSkills(cfg.Isolated)
	skillMgr.SetSyncer(newHostSkillSyncer(ws.Host()))
	bgMgr := bgproc.NewManagerWithOps(newHostBgProcOps(ws.Host()))
	catalog, err := NewCatalog(CatalogConfig{
		Workspace: ws,
		MCP: mcp.NewManager(mcp.ManagerConfig{
			ClientName:       cfg.ClientName,
			ClientVersion:    cfg.ClientVersion,
			Env:              hostEnv,
			ClientEnv:        clientEnv,
			HostStdioStarter: newHostMCPStdioStarter(ws.Host(), ws.Root()),
		}),
		Skills:             skillMgr,
		Extensions:         extLoader,
		Settings:           cfg.Settings,
		BgMgr:              bgMgr,
		ClientName:         cfg.ClientName,
		Version:            cfg.ClientVersion,
		AllowFix:           cfg.AllowFix,
		EditEnabled:        cfg.EditEnabled,
		PruneToolSchemas:   cfg.PruneToolSchemas,
		SymbolsEnabled:     cfg.SymbolsEnabled,
		SymbolsPreferGopls: cfg.SymbolsPreferGopls,
		WebSearchEnabled:   cfg.WebSearchEnabled,
		WebFetchEnabled:    cfg.WebFetchEnabled,
		SpillDir:           cfg.SpillDir,
		ScriptToolEnabled:  cfg.ScriptToolEnabled,
		ScratchpadEnabled:  cfg.ScratchpadEnabled,
		SkillsEnabled:      cfg.SkillsEnabled,

		ResearchSubagentsEnabled: cfg.ResearchSubagentsEnabled,
		CodingSubagentsEnabled:   cfg.CodingSubagentsEnabled,
		Isolated:                 cfg.Isolated,
	})
	if err != nil {
		return nil, err
	}
	if cfg.DeferMCP {
		if _, err := catalog.ReloadLocal(ctx); err != nil {
			return nil, fmt.Errorf("initial local tool reload: %w", err)
		}
	} else {
		if _, err := catalog.Reload(ctx); err != nil {
			return nil, fmt.Errorf("initial tool reload: %w", err)
		}
	}
	pool := cfg.LSPPool
	ownsPool := false
	if pool == nil {
		pool = NewHostLSPPool(ws.Host(), hostEnv)
		ownsPool = true
	}
	agentsReg := agents.NewRegistryWithFS(ws.Root(), cfg.Trusted, ws.Host())
	agentsReg.SetProjectDirName(ws.ProjectDirName())
	rt := &Runtime{
		Catalog:     catalog,
		Agents:      agentsReg,
		Settings:    cfg.Settings,
		BgMgr:       bgMgr,
		LSPPool:     pool,
		ownsLSPPool: ownsPool,
		workDir:     ws.Root(),
		host:        ws.Host(),
		fileState:   tools.NewFileStateRegistry(),
	}
	if _, err := rt.Agents.Reload(ctx, extLoader.ActiveAgents()); err != nil {
		return nil, fmt.Errorf("initial agent reload: %w", err)
	}
	return rt, nil
}

// Registry assembles the current tool registry from the already-loaded catalog
// without reconnecting MCP servers. Use after NewRuntime, which performs the
// initial discovery, to avoid a redundant reconnect.
func (r *Runtime) Registry() *tools.Registry {
	if r == nil || r.Catalog == nil {
		return nil
	}
	return r.Catalog.BuildRegistry()
}

// SetProjectDirName updates the runtime's workspace, skills manager, and
// agents registry to read project-scoped metadata from name (defaulting to
// config.SagittariusDir when blank).
func (r *Runtime) SetProjectDirName(name string) {
	if r == nil {
		return
	}
	if r.Catalog != nil {
		if ws := r.Catalog.Workspace(); ws != nil {
			ws.SetProjectDirName(name)
		}
		if sm := r.Catalog.SkillManager(); sm != nil {
			sm.SetProjectDirName(name)
		}
	}
	if r.Agents != nil {
		r.Agents.SetProjectDirName(name)
	}
}

// SetSettings updates the settings pointer used by ReloadTools and ReloadSkills.
// Call this whenever the merged settings document changes so that MCP server
// discovery and extension loading see the current configuration.
func (r *Runtime) SetSettings(s *config.Settings) {
	if r == nil {
		return
	}
	r.Settings = s
	r.Catalog.SetSettings(s)
}

// ReloadTools reloads extensions, MCP, skills, and returns a fresh registry.
func (r *Runtime) ReloadTools(ctx context.Context) (*tools.Registry, error) {
	if r == nil || r.Catalog == nil {
		return nil, fmt.Errorf("runtime catalog unavailable")
	}
	return r.Catalog.Reload(ctx)
}

// WarmMCP connects configured MCP servers and returns an updated tool registry
// when MCP servers were present, or nil when none are configured.
func (r *Runtime) WarmMCP(ctx context.Context) (*tools.Registry, error) {
	if r == nil || r.Catalog == nil {
		return nil, fmt.Errorf("runtime catalog unavailable")
	}
	return r.Catalog.WarmMCP(ctx)
}

// RebuildToolRegistry re-applies MCP tool include/exclude filters from the
// current settings to the cached tool set and returns a fresh registry without
// reconnecting any MCP server. Use for tool-filter toggles.
func (r *Runtime) RebuildToolRegistry() (*tools.Registry, error) {
	if r == nil || r.Catalog == nil {
		return nil, fmt.Errorf("runtime catalog unavailable")
	}
	return r.Catalog.RebuildRegistryWithFilters()
}

// ReloadSkills rediscovers skills and rebuilds activate_skill declarations.
func (r *Runtime) ReloadSkills(ctx context.Context) (*tools.Registry, error) {
	if r == nil || r.Catalog == nil {
		return nil, fmt.Errorf("runtime catalog unavailable")
	}
	if err := r.Catalog.ExtensionLoader().Reload(r.Settings); err != nil {
		return nil, err
	}
	if err := r.Catalog.SkillManager().Discover(ctx, r.Catalog.ExtensionLoader().ActiveSkills()); err != nil {
		return nil, err
	}
	return r.Catalog.BuildRegistry(), nil
}

// ReloadAgents rediscovers agent definitions.
func (r *Runtime) ReloadAgents(ctx context.Context) (agents.ReloadSummary, error) {
	if r == nil || r.Agents == nil {
		return agents.ReloadSummary{}, fmt.Errorf("runtime agents unavailable")
	}
	if err := r.Catalog.ExtensionLoader().Reload(r.Settings); err != nil {
		return agents.ReloadSummary{}, err
	}
	return r.Agents.Reload(ctx, r.Catalog.ExtensionLoader().ActiveAgents())
}

// Close releases MCP connections, stops the background-process reaper, and shuts down LSP servers.
func (r *Runtime) Close() error {
	if r == nil {
		return nil
	}
	if r.BgMgr != nil {
		_ = r.BgMgr.Close()
	}
	if r.LSPPool != nil && r.ownsLSPPool {
		r.LSPPool.Close()
	}
	if r.Catalog == nil {
		return nil
	}
	return r.Catalog.Close()
}
