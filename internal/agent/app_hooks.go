package agent

import (
	"context"
	"fmt"
	"log/slog"
	"runtime"
	"strings"
	"time"

	"github.com/undeadindustries/sagittarius/internal/agents"
	"github.com/undeadindustries/sagittarius/internal/bgproc"
	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/contextmgmt"
	"github.com/undeadindustries/sagittarius/internal/credentials"
	"github.com/undeadindustries/sagittarius/internal/hooks"
	"github.com/undeadindustries/sagittarius/internal/mcp"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/selfupdate"
	"github.com/undeadindustries/sagittarius/internal/skills"
	"github.com/undeadindustries/sagittarius/internal/slash"
	"github.com/undeadindustries/sagittarius/internal/toolkit"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/internal/ui"
	"github.com/undeadindustries/sagittarius/internal/version"
	"github.com/undeadindustries/sagittarius/pkg/client"
)

type appHooks struct {
	app *App
}

func (h *appHooks) ReloadSystemInstruction(ctx context.Context) error {
	if h.app == nil || h.app.runner == nil {
		return fmt.Errorf("runner not available")
	}
	_ = ctx
	if err := h.app.runner.ReloadSystemInstruction(); err != nil {
		return err
	}
	h.app.refreshStatusDetail()
	return nil
}

// AddMemory appends text to scope's MEMORY.md and reloads the system
// instruction so it applies to the very next turn. It never writes AGENTS.md.
func (h *appHooks) AddMemory(ctx context.Context, text string, scope config.SettingScope) (string, error) {
	if h.app == nil || h.app.runner == nil {
		return "", fmt.Errorf("runner not available")
	}
	result, err := AddMemoryWithHostAndDir(scope, h.app.runner.WorkDir(), h.app.runner.ProjectDirName(), text, memoryMaxRunes(h.app.runner), h.app.runner.Host())
	if err != nil {
		return "", err
	}
	h.app.runner.InvalidatePendingMemoryCompact(scope)
	if err := h.ReloadSystemInstruction(ctx); err != nil {
		return "", fmt.Errorf("memory saved to %s, but reload failed: %w", result.Path, err)
	}
	if result.Warning != "" {
		return result.Path + "\n" + result.Warning, nil
	}
	return result.Path, nil
}

// ListMemories returns every MEMORY.md entry plus per-file rune usage.
func (h *appHooks) ListMemories() ([]slash.MemoryEntry, []slash.MemoryUsage, error) {
	if h.app == nil || h.app.runner == nil {
		return nil, nil, fmt.Errorf("runner not available")
	}
	entries, stats, err := ListMemoriesWithHostAndDir(h.app.runner.WorkDir(), h.app.runner.ProjectDirName(), memoryMaxRunes(h.app.runner), h.app.runner.Host())
	if err != nil {
		return nil, nil, err
	}
	out := make([]slash.MemoryEntry, len(entries))
	for i, e := range entries {
		out[i] = slash.MemoryEntry{Scope: e.Scope, Path: e.Path, Text: e.Text, Date: e.Date}
	}
	usage := make([]slash.MemoryUsage, len(stats))
	for i, s := range stats {
		usage[i] = slash.MemoryUsage{Scope: s.Scope, Path: s.Path, Runes: s.Runes, MaxRunes: s.MaxRunes}
	}
	return out, usage, nil
}

// RemoveMemory deletes the given 1-based ListMemories entry and reloads the
// system instruction.
func (h *appHooks) RemoveMemory(ctx context.Context, index int) (string, error) {
	if h.app == nil || h.app.runner == nil {
		return "", fmt.Errorf("runner not available")
	}
	removed, err := RemoveMemoryWithHostAndDir(h.app.runner.WorkDir(), h.app.runner.ProjectDirName(), index, h.app.runner.Host())
	if err != nil {
		return "", err
	}
	h.app.runner.InvalidatePendingMemoryCompactIfStale()
	if err := h.ReloadSystemInstruction(ctx); err != nil {
		return "", fmt.Errorf("removed %q, but reload failed: %w", removed, err)
	}
	return removed, nil
}

// PreviewMemoryCompact asks a model to merge scope's MEMORY.md and returns the
// proposal for review. Nothing is written.
func (h *appHooks) PreviewMemoryCompact(ctx context.Context, scope config.SettingScope) (string, error) {
	if h.app == nil || h.app.runner == nil {
		return "", fmt.Errorf("runner not available")
	}
	return h.app.runner.PreviewMemoryCompact(ctx, scope)
}

// ApplyMemoryCompact writes the proposal PreviewMemoryCompact stored.
func (h *appHooks) ApplyMemoryCompact(ctx context.Context) (string, error) {
	if h.app == nil || h.app.runner == nil {
		return "", fmt.Errorf("runner not available")
	}
	return h.app.runner.ApplyMemoryCompact(ctx)
}

// AbortMemoryCompact discards a pending proposal.
func (h *appHooks) AbortMemoryCompact() error {
	if h.app == nil || h.app.runner == nil {
		return fmt.Errorf("runner not available")
	}
	return h.app.runner.AbortMemoryCompact()
}

func (h *appHooks) DiscoverModels(ctx context.Context) []provider.ModelInfo {
	if h.app == nil {
		return nil
	}
	s := h.app.effectiveSettings()
	if s == nil {
		return nil
	}
	active := s.ActiveProvider()
	if active == "" {
		return nil
	}
	// Delegate to the shared helper that routes Gemini vs OpenAI-compat correctly.
	infos, _ := discoverModelInfos(ctx, s, active)
	return infos
}

func (h *appHooks) SetProviderAPIKey(ctx context.Context, providerID, apiKey string) error {
	if err := credentials.SetProviderAPIKey(ctx, providerID, apiKey); err != nil {
		return err
	}
	if h.app != nil {
		h.app.credCache.invalidateProvider(providerID)
		provider.InvalidateCatalogCache(providerID)
		h.app.refreshWebUtilityClientForProvider(providerID)
	}
	return nil
}

// refreshWebUtilityClientForProvider drops a cached GeminiUtilityClient and
// rebuilds the live tool registry when a Gemini/Vertex/Enterprise credential
// changes mid-session so web tools immediately observe the new key.
func (a *App) refreshWebUtilityClientForProvider(providerID string) {
	if a == nil || a.runtime == nil || a.runtime.Catalog == nil {
		return
	}
	norm := config.NormalizeProviderID(providerID)
	switch norm {
	case string(config.BuiltInGeminiAPIKey),
		string(config.BuiltInGeminiVertex),
		string(config.BuiltInGeminiEnterprise):
	default:
		return
	}
	a.runtime.Catalog.InvalidateWebUtilityClient()
	if a.runner != nil && a.runtime.Catalog.needsWebUtilityClient() {
		if err := a.rebuildToolRegistry(); err != nil {
			slog.Warn("rebuild tool registry after provider credential change", "provider", norm, "error", err)
		}
	}
}

func (h *appHooks) ReloadMCP(ctx context.Context) (string, error) {
	if h.app == nil || h.app.runtime == nil || h.app.runner == nil {
		return "", fmt.Errorf("runtime not available")
	}
	// Propagate the current merged settings so MCP server discovery reads any
	// project-scoped server definitions that were added since startup.
	if h.app.docs != nil {
		h.app.docs.ReloadMerged()
		h.app.runtime.SetSettings(h.app.mergedSettings())
	}
	reg, err := h.app.runtime.ReloadTools(ctx)
	if err != nil {
		return "", err
	}
	h.app.runner.SetRegistry(reg)
	return formatMCPReloadSummary(h.app.runtime.Catalog.MCPManager().States()), nil
}

// rebuildToolRegistry re-applies MCP tool include/exclude filters from the
// current settings to the already-connected tool cache and installs the rebuilt
// registry on the runner, WITHOUT reconnecting any MCP server. Tool-filter
// toggles change only policy, so this avoids the connect/list churn (and the
// child-process respawn) of a full ReloadMCP.
func (a *App) rebuildToolRegistry() error {
	if a == nil || a.runtime == nil || a.runner == nil {
		return fmt.Errorf("runtime not available")
	}
	if a.docs != nil {
		a.docs.ReloadMerged()
		a.runtime.SetSettings(a.mergedSettings())
	}
	reg, err := a.runtime.RebuildToolRegistry()
	if err != nil {
		return err
	}
	a.runner.SetRegistry(reg)
	return nil
}

// refreshBuiltinToolToggles re-resolves the built-in tool toggles from the given
// settings and reinstalls a rebuilt registry when one of them changed. It never
// reconnects MCP servers (the rebuild reuses the discovered tool cache) and is a
// no-op when nothing changed.
func (a *App) refreshBuiltinToolToggles(s *config.Settings) {
	if a == nil || a.runtime == nil || a.runtime.Catalog == nil || a.runner == nil {
		return
	}
	a.runtime.SetSettings(s)
	// MCP schema pruning applies to the already-discovered tools, so a toggle
	// takes effect on the next request without a reconnect or a registry swap.
	if mgr := a.runtime.Catalog.MCPManager(); mgr != nil {
		mgr.SetPruneToolSchemas(config.PruneToolSchemasEnabled(s, nil))
	}
	builtinChanged := a.runtime.Catalog.RefreshBuiltinToggles(s)
	mcpFiltersChanged := a.runtime.Catalog.RefreshMCPToolFilters()
	if !builtinChanged && !mcpFiltersChanged {
		return
	}
	reg, err := a.runtime.RebuildToolRegistry()
	if err != nil {
		slog.Warn("rebuild tool registry after settings change", "error", err)
		return
	}
	a.runner.SetRegistry(reg)
}

// ForceCompressHistory manually compresses the live conversation context and
// returns a human-readable summary of the outcome.
func (h *appHooks) ForceCompressHistory(ctx context.Context) (string, error) {
	if h.app == nil || h.app.runner == nil {
		return "", fmt.Errorf("runner not available")
	}
	if !h.app.runner.ContextCompressionAvailable() {
		return "Context compression is only available for OpenAI-compatible chat providers and Gemini; the current provider manages context server-side.", nil
	}
	info, err := h.app.runner.ForceCompress(ctx)
	if err != nil {
		return "", err
	}
	return formatCompressionResult(info), nil
}

// LastAssistantText returns the most recent assistant response text for /copy.
func (h *appHooks) LastAssistantText() string {
	if h.app == nil || h.app.runner == nil {
		return ""
	}
	return h.app.runner.LastAssistantText()
}

// LastBtwAnswer returns the most recent /btw side-question answer for /copy btw.
func (h *appHooks) LastBtwAnswer() string {
	if h.app == nil || h.app.runner == nil {
		return ""
	}
	return h.app.runner.LastBtwAnswer()
}

// SessionStatsText implements slash.Hooks. It renders live session telemetry as
// plain text for /stats; section is "", "session", "model", or "tools".
func (h *appHooks) SessionStatsText(section string) string {
	if h.app == nil {
		return "Session statistics are not available."
	}
	return ui.FormatSessionStats(h.app.SessionMetrics(), section)
}

// SetUITheme implements slash.Hooks: it persists the theme to settings.json.
func (h *appHooks) SetUITheme(name string) error {
	if h.app == nil {
		return fmt.Errorf("settings not loaded")
	}
	return h.app.persistGlobal(func(s *config.Settings) error { return s.SetUITheme(name) })
}

// SetUIMouse implements slash.Hooks: it persists the full-screen mouse default.
func (h *appHooks) SetUIMouse(on bool) error {
	if h.app == nil {
		return fmt.Errorf("settings not loaded")
	}
	return h.app.persistGlobal(func(s *config.Settings) error { return s.SetUIMouse(on) })
}

// formatCompressionResult renders a CompressionInfo as a user-facing line.
func formatCompressionResult(info contextmgmt.CompressionInfo) string {
	switch info.Status {
	case contextmgmt.Compressed:
		return fmt.Sprintf("Compressed context: %d → %d tokens.", info.OriginalTokenCount, info.NewTokenCount)
	case contextmgmt.ContentTruncated:
		return fmt.Sprintf("Truncated tool output: %d → %d tokens (no summary produced).", info.OriginalTokenCount, info.NewTokenCount)
	case contextmgmt.CompressionFailedEmptySummary:
		return "Compression produced no usable summary; context left unchanged."
	case contextmgmt.CompressionFailedInflatedTokenCount:
		return "Compression would have grown the context; left unchanged."
	default:
		return "Nothing to compress yet — the conversation is already small."
	}
}

func (h *appHooks) HooksList() []hooks.HookInfo {
	if h.app == nil || h.app.runner == nil || h.app.runner.HooksRegistry() == nil {
		return nil
	}
	return h.app.runner.HooksRegistry().ListHooks()
}

func (h *appHooks) SetHooksGlobalEnabled(enabled bool) {
	if h.app != nil && h.app.runner != nil && h.app.runner.HooksRegistry() != nil {
		h.app.runner.HooksRegistry().SetEnabled(enabled)
	}
}

func (h *appHooks) SetHookEnabled(name string, enabled bool) {
	if h.app != nil && h.app.runner != nil && h.app.runner.HooksRegistry() != nil {
		reg := h.app.runner.HooksRegistry()
		if enabled {
			reg.EnableHook(name)
		} else {
			reg.DisableHook(name)
		}
	}
}

func (h *appHooks) ReloadHooks(ctx context.Context) (string, error) {
	if h.app == nil || h.app.runner == nil {
		return "", fmt.Errorf("runner not active")
	}
	wd := h.app.runner.WorkDir()
	hostID := ""
	if h.app.docs != nil {
		hostID = strings.TrimSpace(h.app.docs.HostID())
	}
	host := h.app.runner.Host()
	if hostID == "" && host != nil {
		if info, err := host.Info(ctx); err == nil && info.IsRemote {
			hostID = strings.TrimSpace(info.HostID)
		}
	}
	var projectFS config.ProjectFS
	if host != nil {
		if _, isLocalDefault := host.(tools.LocalHost); !isLocalDefault || hostID != "" {
			projectFS = host
		}
	}
	docs, err := config.LoadDocumentsWithHost(wd, hostID, projectFS)
	if err != nil {
		return "", fmt.Errorf("load settings documents: %w", err)
	}
	var globalHooks, projectHooks *config.HooksConfig
	if g := docs.GlobalSnapshot(); g != nil {
		globalHooks = g.GetHooks()
	}
	if p := docs.ProjectSnapshot(); p != nil {
		projectHooks = p.GetHooks()
	}
	reg := h.app.runner.HooksRegistry()
	if reg == nil {
		return "", fmt.Errorf("hooks registry not active")
	}
	reg.LoadConfig(globalHooks, projectHooks)
	return "Lifecycle hooks reloaded from settings.", nil
}

// TestHookMatch executes one lifecycle hook for manual testing, using optional
// event, source, and command filters to disambiguate colliding hook names.
func (a *App) TestHookMatch(ctx context.Context, name, event, source, command string) (string, error) {
	if a == nil || a.runner == nil {
		return "", fmt.Errorf("runner not active")
	}
	reg := a.runner.HooksRegistry()
	if reg == nil {
		return "", fmt.Errorf("hooks registry not active")
	}
	wd := a.runner.WorkDir()
	sessID := a.runner.CurrentSessionID()
	transcriptPath := a.runner.SessionFilePath()
	turnIndex := a.runner.TurnCounter()
	evtName := hooks.EventBeforeAgent
	if trimmed := strings.TrimSpace(event); trimmed != "" {
		evtName = hooks.HookEventName(trimmed)
	}
	input := hooks.NewHookInput(sessID, transcriptPath, wd, evtName, turnIndex)
	res, err := reg.ExecuteTestHookMatch(ctx, name, event, source, command, input)
	if err != nil {
		return "", err
	}
	if !res.Success {
		return fmt.Sprintf("Hook %q failed (exit code %d):\nStderr: %s\nStdout: %s", res.HookConfig.Key(), res.ExitCode, res.Stderr, res.Stdout), nil
	}
	return fmt.Sprintf("Hook %q succeeded (exit code 0):\nStdout: %s", res.HookConfig.Key(), res.Stdout), nil
}

// TrustHookMatch records a lifecycle hook in the workspace trust store, using
// optional event, source, and command filters to disambiguate colliding names.
func (a *App) TrustHookMatch(name, event, source, command string) error {
	if a == nil || a.runner == nil || a.runner.HooksRegistry() == nil {
		return fmt.Errorf("hooks registry not active")
	}
	return a.runner.HooksRegistry().TrustHookMatch(name, event, source, command)
}

func (h *appHooks) TestHook(ctx context.Context, name string) (string, error) {
	return h.app.TestHookMatch(ctx, name, "", "", "")
}

func (h *appHooks) TrustHook(name string) error {
	return h.app.TrustHookMatch(name, "", "", "")
}

func (h *appHooks) TrustAllHooks() error {
	if h.app == nil || h.app.runner == nil || h.app.runner.HooksRegistry() == nil {
		return fmt.Errorf("hooks registry not active")
	}
	return h.app.runner.HooksRegistry().TrustAll()
}

func (h *appHooks) ReloadSkills(ctx context.Context) (string, error) {
	if h.app == nil || h.app.runtime == nil || h.app.runner == nil {
		return "", fmt.Errorf("runtime not available")
	}
	before := skillNames(h.app.runtime.Catalog.SkillManager().Skills())
	reg, err := h.app.runtime.ReloadSkills(ctx)
	if err != nil {
		return "", err
	}
	h.app.runner.SetRegistry(reg)
	after := skillNames(h.app.runtime.Catalog.SkillManager().Skills())
	return formatSkillsReloadSummary(before, after), nil
}

func (h *appHooks) ReloadAgents(ctx context.Context) (agents.ReloadSummary, error) {
	if h.app == nil || h.app.runtime == nil {
		return agents.ReloadSummary{}, fmt.Errorf("runtime not available")
	}
	return h.app.runtime.ReloadAgents(ctx)
}

func (h *appHooks) MCPStates() []mcp.ServerState {
	if h.app == nil || h.app.runtime == nil {
		return nil
	}
	return h.app.runtime.Catalog.MCPManager().States()
}

func (h *appHooks) MCPToolInventory(ctx context.Context) []mcp.ServerToolInventory {
	if h.app == nil || h.app.runtime == nil {
		return nil
	}
	return h.app.runtime.Catalog.MCPManager().ToolInventory(ctx)
}

func (h *appHooks) BuiltinTools() []tools.ToolEntry {
	if h.app == nil || h.app.runtime == nil || h.app.runtime.Catalog == nil {
		return nil
	}
	entries := h.app.runtime.Catalog.BuildRegistry().ListEntries()
	out := make([]tools.ToolEntry, 0, len(entries))
	for _, e := range entries {
		if e.Source == tools.SourceMCP {
			continue
		}
		out = append(out, e)
	}
	return out
}

func (h *appHooks) SkillsEnabled() bool {
	if h.app == nil || h.app.runtime == nil || h.app.runtime.Catalog == nil {
		return false
	}
	return h.app.runtime.Catalog.SkillsEnabled()
}

func (h *appHooks) SkillList() []skills.Definition {
	if h.app == nil || h.app.runtime == nil {
		return nil
	}
	return h.app.runtime.Catalog.SkillManager().Skills()
}

func (h *appHooks) AgentList() []agents.Definition {
	if h.app == nil || h.app.runtime == nil {
		return nil
	}
	return h.app.runtime.Agents.AllDefinitions()
}

func (h *appHooks) ListBackgroundProcesses() []bgproc.Process {
	if h.app == nil || h.app.runtime == nil || h.app.runtime.BgMgr == nil {
		return nil
	}
	return h.app.runtime.BgMgr.List()
}

func (h *appHooks) KillBackgroundProcess(pid int) error {
	if h.app == nil || h.app.runtime == nil || h.app.runtime.BgMgr == nil {
		return fmt.Errorf("background manager not available")
	}
	return h.app.runtime.BgMgr.Kill(pid)
}

func (h *appHooks) BackgroundProcessOutput(pid int) string {
	if h.app == nil || h.app.runtime == nil || h.app.runtime.BgMgr == nil {
		return ""
	}
	return h.app.runtime.BgMgr.Output(pid)
}

func (h *appHooks) ToolkitReport() string {
	if h.app == nil || h.app.deps.Settings == nil {
		return ""
	}

	effective := h.app.deps.Settings
	if h.app.docs != nil {
		effective = h.app.docs.Merged()
	}

	webReady := false
	if effective != nil && effective.Sagittarius != nil && effective.Sagittarius.Web != nil {
		if (effective.Sagittarius.Web.SearchEnabled != nil && *effective.Sagittarius.Web.SearchEnabled) ||
			(effective.Sagittarius.Web.FetchEnabled != nil && *effective.Sagittarius.Web.FetchEnabled) {
			webReady = true
		}
	} else if effective != nil {
		webReady = false
	}

	goos := runtime.GOOS
	var lookPathFn func(string) (string, error)
	if h.app.runner != nil {
		host := h.app.runner.Host()
		if !isDefaultLocalHost(host) {
			scanCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if info, err := host.Info(scanCtx); err == nil && strings.TrimSpace(info.OS) != "" {
				goos = strings.TrimSpace(info.OS)
			}
			hostEnv, _ := host.Env(scanCtx)
			lookPathFn = func(cmd string) (string, error) {
				return host.LookPath(hostEnv, cmd)
			}
		}
	}
	cfg := toolkit.ScanConfig{
		Settings: effective,
		WebReady: webReady,
		GOOS:     goos,
		LookPath: lookPathFn,
	}
	rep := toolkit.Scan(cfg)
	return rep.RenderPlain()
}

func (h *appHooks) ToolkitDismiss() error {
	if h.app == nil {
		return fmt.Errorf("app not available")
	}
	return h.app.MarkToolkitChecklistShown()
}

// MarkToolkitChecklistShown implements ui.ToolkitChecklistMarker. It records
// that the first-launch checklist report has rendered, persisting
// ui.toolkitChecklistDismissed so subsequent launches do not auto-run the
// checklist. This is the same write /toolkit dismiss performs; the two paths
// differ only in the message shown to the user. Best-effort: a settings write
// failure is non-fatal and surfaced only via the debug log, never as a startup
// error. Returns nil when settings documents are not loaded (tests).
func (a *App) MarkToolkitChecklistShown() error {
	if a.docs == nil {
		return nil
	}
	return a.docs.MutateGlobal(func(s *config.Settings) error {
		return s.SetUIToolkitChecklistDismissed(true)
	})
}

// MarkSSHCopyTipShown implements ui.ScreenPreferenceStore. A missing settings
// document (tests) is a no-op. The caller runs this off the UI goroutine.
func (a *App) MarkSSHCopyTipShown() error {
	if a.docs == nil {
		return nil
	}
	return a.docs.MutateGlobal(func(s *config.Settings) error {
		return s.SetUISSHCopyTipShown(true)
	})
}

// SaveScreenLayout implements ui.ScreenPreferenceStore. It writes ui.screen in
// the global settings file. A missing settings document is an error so the UI
// does not claim the choice was remembered.
func (a *App) SaveScreenLayout(mode string) error {
	if a.docs == nil {
		return fmt.Errorf("save screen layout: settings not loaded")
	}
	return a.docs.MutateGlobal(func(s *config.Settings) error {
		return s.SetUIScreen(mode)
	})
}

func (h *appHooks) CheckForUpdate(ctx context.Context, force bool) (*selfupdate.CheckResult, error) {
	if h.app == nil || h.app.docs == nil {
		return nil, fmt.Errorf("app or docs not available")
	}

	currentVer := version.Version
	if currentVer == "dev" {
		return nil, nil
	}

	effective := h.app.mergedSettings()
	if !force {
		if h.app.runner != nil && h.app.runner.Isolated() {
			return nil, nil // Skipped in isolated benchmark mode
		}
		if !config.UpdateAutoCheckEnabled(effective, nil) {
			return nil, nil // Skipped because autoCheck is disabled
		}
	}

	// Throttle to 24h if not forced
	if !force && effective != nil {
		ui := effective.UI()
		if ui.UpdateCheckedAt != "" {
			if parsed, err := time.Parse(time.RFC3339, ui.UpdateCheckedAt); err == nil {
				if time.Since(parsed) < 24*time.Hour {
					return nil, nil // Throttled
				}
			}
		}
	}

	repo := "undeadindustries/sagittarius" // Hardcoded repo
	rel, err := selfupdate.CheckLatest(ctx, repo)
	if err != nil {
		// Log the error but don't surface it to the user in background checks
		return nil, err
	}

	// Persist the throttle timestamp
	_ = h.app.docs.MutateGlobal(func(s *config.Settings) error {
		return s.SetUIUpdateCheckedAt(time.Now())
	})

	isNewer := selfupdate.IsNewer(currentVer, rel.TagName)
	return &selfupdate.CheckResult{
		Available: isNewer,
		Current:   currentVer,
		Latest:    rel.TagName,
		URL:       rel.HTMLURL,
	}, nil
}

func (h *appHooks) InstallUpdate(ctx context.Context) (*selfupdate.InstallResult, error) {
	currentVer := version.Version
	if currentVer == "dev" {
		return nil, fmt.Errorf("cannot self-update dev builds")
	}

	targetPath, err := selfupdate.CurrentExecutablePath()
	if err != nil {
		return nil, err
	}

	opts := selfupdate.InstallOptions{
		Repo:           "undeadindustries/sagittarius",
		CurrentVersion: currentVer,
		TargetPath:     targetPath,
	}

	res, err := selfupdate.Install(ctx, opts)
	if err != nil {
		return nil, err
	}

	// Refresh throttle timestamp on successful install as well
	if h.app != nil && h.app.docs != nil {
		_ = h.app.docs.MutateGlobal(func(s *config.Settings) error {
			return s.SetUIUpdateCheckedAt(time.Now())
		})
	}
	notifyCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	res.DaemonStatus = string(client.NotifyDaemonUpdated(notifyCtx, "", targetPath))
	cancel()
	return res, nil
}

// EffectiveSettings implements slash.Hooks: returns the merged settings
// overlaid with any runtime mode-provider override for consistent reads.
func (h *appHooks) EffectiveSettings() *config.Settings {
	if h.app == nil {
		return nil
	}
	return h.app.effectiveSettings()
}

// SaveModelReasoningEffort implements slash.Hooks: persists (or clears when
// level == "") providers.<id>.models.<model>.reasoningEffort globally and
// refreshes the runner's settings snapshot so the next request sees it.
func (h *appHooks) SaveModelReasoningEffort(providerID, model, level string) error {
	if h.app == nil {
		return fmt.Errorf("app not available")
	}
	return h.app.saveModelReasoningEffort(providerID, model, level)
}

// TurnActive implements slash.Hooks.
func (h *appHooks) TurnActive() bool {
	if h.app == nil || h.app.runner == nil {
		return false
	}
	return h.app.runner.TurnActive()
}

func skillNames(items []skills.Definition) map[string]struct{} {
	out := make(map[string]struct{}, len(items))
	for _, item := range items {
		out[item.Name] = struct{}{}
	}
	return out
}

func formatSkillsReloadSummary(before, after map[string]struct{}) string {
	added := 0
	removed := 0
	for name := range after {
		if _, ok := before[name]; !ok {
			added++
		}
	}
	for name := range before {
		if _, ok := after[name]; !ok {
			removed++
		}
	}
	msg := "Agent skills reloaded successfully."
	if added > 0 || removed > 0 {
		msg += fmt.Sprintf(" (%d added, %d removed)", added, removed)
	}
	return msg
}

func formatMCPReloadSummary(states []mcp.ServerState) string {
	if len(states) == 0 {
		return "MCP servers reloaded. No servers configured."
	}
	var lines []string
	lines = append(lines, "MCP servers reloaded:")
	for _, st := range states {
		line := fmt.Sprintf("  %s: %s (%d tools)", st.Name, st.Status, st.ToolCount)
		if st.LastError != "" {
			line += " — " + st.LastError
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}
