package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/undeadindustries/sagittarius/internal/agents"
	"github.com/undeadindustries/sagittarius/internal/atmention"
	"github.com/undeadindustries/sagittarius/internal/bgproc"
	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/contextmgmt"
	"github.com/undeadindustries/sagittarius/internal/credentials"
	"github.com/undeadindustries/sagittarius/internal/customprompt"
	"github.com/undeadindustries/sagittarius/internal/goal"
	"github.com/undeadindustries/sagittarius/internal/grill"
	"github.com/undeadindustries/sagittarius/internal/hooks"
	"github.com/undeadindustries/sagittarius/internal/mcp"
	"github.com/undeadindustries/sagittarius/internal/modes"
	"github.com/undeadindustries/sagittarius/internal/planflow"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/selfupdate"
	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/internal/skills"
	"github.com/undeadindustries/sagittarius/internal/slash"
	"github.com/undeadindustries/sagittarius/internal/storage"
	"github.com/undeadindustries/sagittarius/internal/toolkit"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/internal/trajectory"
	"github.com/undeadindustries/sagittarius/internal/ui"
	"github.com/undeadindustries/sagittarius/internal/version"
	"github.com/undeadindustries/sagittarius/pkg/client"
)

// AppConfig wires the interactive agent loop with slash command support.
type AppConfig struct {
	Runner        *Runner
	Runtime       *Runtime
	ProviderLabel string
	Model         string
	Loader        *config.Loader
	Settings      *config.Settings
	// Documents holds both settings tiers (global + optional project) and the
	// merged view. When set, RebuildRunner reads from Documents.Merged for
	// endpoint resolution so project-scoped mode overrides take effect after
	// in-session mutations. Settings must equal Documents.Global when Documents
	// is provided (so all mutation code continues to write to the correct file).
	Documents *config.Documents
	// SessionID keys the context manager's adaptive state and offload dirs. It
	// is reused across provider switches so offload paths stay stable.
	SessionID string
	// ScreenReader is true for --screen-reader. /screen refuses in that mode.
	ScreenReader bool
	// BaseProviderID is the canonical provider id that was active at startup
	// before any mode-driven provider override. buildRunner resolves this and
	// passes it here; SetInteractionMode uses it to return to the right base
	// when leaving a mode whose override is empty.
	BaseProviderID string
	// RuntimeProviderID is the temporary mode-override provider active at
	// startup when it differs from BaseProviderID.
	RuntimeProviderID string
	// RemoteHostState optionally returns the live SSH connection state for remote
	// workspaces so the TUI composer status row reflects drops/reconnects.
	RemoteHostState func() string
	// RunAsUser optionally records the active sudo -u user bound to the session's
	// live ToolHost so the footer badge stays truthful to the executing Host.
	RunAsUser string
	// SetRunAsUser optionally overrides the default /sudo mutation handler so
	// daemon-hosted sessions delegate through project/setRunAs instead of
	// mutating settings behind the daemon's ToolHost lifecycle.
	SetRunAsUser func(ctx context.Context, user string) (string, error)
	// DisableInteractiveSudo prevents `/update install` from offering a local
	// TTY `sudo` elevation prompt (used by non-TTY bridges such as Google Chat).
	DisableInteractiveSudo bool
	// SettingsOverlay re-applies per-session in-memory CLI overrides (such as
	// --isolated and --subagents) onto merged settings snapshots so mid-session
	// rebuilds and startup update checks preserve them without touching disk.
	SettingsOverlay func(*config.Settings) *config.Settings
}

// App implements the optional ui.Completer, ui.MentionCompleter, and
// ui.MetricsProvider interfaces.
var (
	_ ui.Completer              = (*App)(nil)
	_ ui.MentionCompleter       = (*App)(nil)
	_ ui.MetricsProvider        = (*App)(nil)
	_ ui.ComposerStatusProvider = (*App)(nil)
	_ ui.ShellInputWriter       = (*App)(nil)
	_ ui.SidebarAsker           = (*App)(nil)
	_ ui.ScreenPreferenceStore  = (*App)(nil)
)

// App adapts Runner to ui.App for interactive TUI sessions.
type App struct {
	runner    *Runner
	runtime   *Runtime
	statusMu  sync.RWMutex // guards status
	status    ui.StatusBar
	processor *slash.Processor
	deps      slash.Deps
	sessionID string
	// docs holds both settings tiers and the merged view. RebuildRunner reads
	// from docs.Merged so project-scoped overrides (modes, model routing) take
	// effect after in-session saves. Nil when the caller did not supply Documents
	// (e.g. tests that only set Loader/Settings directly).
	docs *config.Documents
	// generatorCache eliminates repeated client initialisation (DNS + TLS +
	// genai.NewClient) on mode switches that involve a provider override. The
	// cache is self-invalidating: any change to connection parameters or
	// credentials produces a miss automatically.
	generatorCache *provider.GeneratorCache
	// providerDisplay is the current provider's display id (e.g. "openrouter",
	// "gemini"). It backs the "{provider} - {model}" footer label and the exit
	// summary Provider row, kept in sync on every rebuild / model / mode change.
	providerDisplay string
	// baseProviderID records the canonical provider id that was active before a
	// mode override temporarily switched to a different provider. Empty when no
	// provider override is active.
	// runtimeProviderID holds the temporary mode-override provider without
	// mutating docs.Global or docs.Merged() in place. providerMu guards both.
	providerMu        sync.RWMutex
	baseProviderID    string
	runtimeProviderID string
	switchNoticeMu    sync.Mutex
	switchNotice      string
	// mentions is the lazily-built "@path" completion index over the runner's
	// workspace. nil until the first CompleteMention call.
	mentions               *atmention.Index
	remoteHostState        func() string
	customSetRunAs         func(ctx context.Context, user string) (string, error)
	disableInteractiveSudo bool
	settingsOverlay        func(*config.Settings) *config.Settings
	// readOnlySettingMu guards readOnlySetting, the last sagittarius.readOnly
	// value RebuildRunner observed. RebuildRunner also fires on mode switches and
	// model picks, so it applies the setting to the live posture only when the
	// setting itself changed; otherwise a session-scoped /readonly toggle would be
	// clobbered by every unrelated rebuild.
	readOnlySettingMu sync.Mutex
	readOnlySetting   bool
	// credCache memoizes offline OS keychain existence probes for ListProviders
	// so repeated UI refreshes and daemon RPCs never shell out on every call.
	credCache          credentialStatusCache
	oauthFlowsMu       sync.Mutex
	fallbackOAuthFlows *mcp.OAuthFlowManager
}

// NewApp wraps runner for interactive use and exposes footer metadata.
func NewApp(cfg AppConfig) *App {
	if cfg.ProviderLabel == "" {
		cfg.ProviderLabel = "ready"
	}
	if cfg.Model == "" && cfg.Runner != nil {
		cfg.Model = cfg.Runner.Model()
	}
	mode := modes.ModeAgent
	if cfg.Runner != nil {
		mode = cfg.Runner.InteractionMode()
	}
	app := &App{
		runner:                 cfg.Runner,
		runtime:                cfg.Runtime,
		processor:              slash.NewProcessor(),
		sessionID:              cfg.SessionID,
		docs:                   cfg.Documents,
		generatorCache:         provider.NewGeneratorCache(),
		baseProviderID:         config.NormalizeProviderID(cfg.BaseProviderID),
		runtimeProviderID:      config.NormalizeProviderID(cfg.RuntimeProviderID),
		providerDisplay:        cfg.ProviderLabel,
		remoteHostState:        cfg.RemoteHostState,
		customSetRunAs:         cfg.SetRunAsUser,
		disableInteractiveSudo: cfg.DisableInteractiveSudo,
		settingsOverlay:        cfg.SettingsOverlay,
		status: ui.StatusBar{
			Left:  workspaceLeft(cfg.Runner),
			Right: providerModelLabel(cfg.ProviderLabel, cfg.Model),
			Mode:  mode.String(),
		},
		deps: slash.Deps{
			Loader:       cfg.Loader,
			Settings:     cfg.Settings,
			Documents:    cfg.Documents,
			Hooks:        &appHooks{app: nil},
			ScreenReader: cfg.ScreenReader,
		},
	}
	if cfg.Runner != nil {
		if eff := app.effectiveSettings(); eff != nil && strings.TrimSpace(eff.ActiveProvider()) != "" {
			if ep, err := provider.ResolveEndpointConfig(eff); err == nil {
				cfg.Runner.SetToolsEnabled(ep.ToolsEnabled)
			}
		}
	}
	app.status.Right = statusRightLabel(cfg.ProviderLabel, cfg.Model, app.effectiveSettings())
	app.status.Detail = systemPromptStatusDetail(cfg.Runner, app.effectiveSettings())
	if runAs := strings.TrimSpace(cfg.RunAsUser); runAs != "" {
		app.status.RunAsUser = runAs
	} else if cfg.Runner != nil {
		if h := cfg.Runner.Host(); h != nil {
			if _, isLocal := h.(tools.LocalHost); !isLocal {
				app.status.RunAsUser = app.runAsUser()
			}
		}
	}
	app.readOnlySetting = config.ResolveReadOnly(app.effectiveSettings(), false)
	app.deps.Hooks = &appHooks{app: app}
	app.deps.GetRunAsUser = app.runAsUser
	app.deps.SetRunAsUser = app.setRunAsUser
	return app
}

// workspaceKey returns the canonical workspace key used to look up and persist
// per-workspace global settings (such as paths.runAsUserByWorkspace).
func (a *App) workspaceKey() string {
	if a == nil {
		return ""
	}
	if a.docs != nil {
		if key := strings.TrimSpace(a.docs.WorkspaceKey()); key != "" {
			return key
		}
	}
	if a.runner != nil {
		return strings.TrimSpace(a.runner.WorkDir())
	}
	return ""
}

// globalSettingsSnapshot returns the global-tier settings snapshot for reading
// global-only options that project settings files are forbidden to override.
func (a *App) globalSettingsSnapshot() *config.Settings {
	if a == nil {
		return nil
	}
	if a.docs != nil {
		if g := a.docs.GlobalSnapshot(); g != nil {
			return g
		}
	}
	return a.deps.Settings
}

// runAsUser returns the effective per-workspace sudo -u target user from global
// settings, or "" when elevation is disabled.
func (a *App) runAsUser() string {
	return config.ResolveRunAsUser(a.globalSettingsSnapshot(), a.workspaceKey())
}

// setRunAsUser validates and persists the per-workspace sudo -u target user in
// global settings and returns a confirmation message for /sudo. When a host
// callback (customSetRunAs, e.g. daemon project/setRunAs) is configured, it
// delegates directly so live ToolHosts and sessions recycle cleanly. In
// standalone mode the live session's Host is not recycled in place, so
// a.status.RunAsUser remains truthful to the active Host until restart.
func (a *App) setRunAsUser(ctx context.Context, user string) (string, error) {
	if a.customSetRunAs != nil {
		return a.customSetRunAs(ctx, user)
	}
	cleanUser, err := config.ValidateRunAsUser(user)
	if err != nil {
		return "", err
	}
	wsKey := a.workspaceKey()
	if wsKey == "" {
		return "", fmt.Errorf("set workspace sudo user: workspace directory is not available")
	}
	if cleanUser != "" && runtime.GOOS == "windows" && !storage.IsRemoteWorkspaceKey(wsKey) {
		return "", errors.New("sudo -u is not supported on Windows")
	}
	if err := a.persistGlobal(func(s *config.Settings) error {
		if cleanUser == "" {
			return s.ClearRunAsUserForWorkspace(wsKey)
		}
		return s.SetRunAsUserForWorkspace(wsKey, cleanUser)
	}); err != nil {
		return "", fmt.Errorf("save workspace sudo user: %w", err)
	}
	if cleanUser == "" {
		return "Workspace sudo elevation cleared in global settings. Restart or reopen this session for standalone tools to pick up the change.", nil
	}
	return fmt.Sprintf("Workspace sudo elevation set to %s in global settings. Restart or reopen this session for standalone tools to run as %s.", cleanUser, cleanUser), nil
}

func (a *App) oauthFlowManager() *mcp.OAuthFlowManager {
	if a == nil {
		return mcp.NewOAuthFlowManager(nil)
	}
	if a.runtime != nil && a.runtime.Catalog != nil && a.runtime.Catalog.MCPManager() != nil {
		if fm := a.runtime.Catalog.MCPManager().OAuthFlows(); fm != nil {
			return fm
		}
	}
	a.oauthFlowsMu.Lock()
	defer a.oauthFlowsMu.Unlock()
	if a.fallbackOAuthFlows == nil {
		a.fallbackOAuthFlows = mcp.NewOAuthFlowManager(nil)
	}
	return a.fallbackOAuthFlows
}

// syncReadOnlySetting applies a changed sagittarius.readOnly setting to the
// live runner so a Settings save takes effect without a restart. It is a no-op
// when the setting is unchanged, preserving any session-scoped /readonly toggle.
// The mutex covers only the compare-and-swap; SetReadOnly may write the session
// JSONL, so it runs after the lock is released.
func (a *App) syncReadOnlySetting(s *config.Settings) error {
	if a == nil || a.runner == nil {
		return nil
	}
	want := config.ResolveReadOnly(s, false)
	a.readOnlySettingMu.Lock()
	changed := want != a.readOnlySetting
	a.readOnlySetting = want
	a.readOnlySettingMu.Unlock()
	if !changed {
		return nil
	}
	if err := a.runner.SetReadOnly(want); err != nil {
		return fmt.Errorf("apply sagittarius.readOnly=%t: %w", want, err)
	}
	return nil
}

// HandleInput implements ui.App. Bang (`!` / `/run`) and slash commands are
// handled locally; other input is delegated to the agent runner.
func (a *App) HandleInput(ctx context.Context, input string) (<-chan ui.StreamEvent, error) {
	if slash.IsBangInput(input) {
		return a.HandleBang(ctx, input)
	}
	if slash.IsSlashInput(input) {
		return a.handleSlash(ctx, input)
	}
	return a.runner.RunTurn(ctx, input)
}

// HandlePrompt implements ui.PromptApp for multimodal turns.
func (a *App) HandlePrompt(ctx context.Context, prompt ui.Prompt) (<-chan ui.StreamEvent, error) {
	if len(prompt.Images) == 0 || slash.IsBangInput(prompt.Text) || slash.IsSlashInput(prompt.Text) {
		return a.HandleInput(ctx, prompt.Text)
	}
	return a.runner.RunTurnParts(ctx, prompt)
}

// ToolkitReport delegates to the hooks implementation to satisfy the TUI toolkitScanner interface.
func (a *App) ToolkitReport() string {
	return a.deps.Hooks.ToolkitReport()
}

// CheckForUpdate delegates to the hooks implementation to satisfy the TUI updateChecker interface.
// Returns a ready-to-display banner string, or "" if there is nothing to show.
func (a *App) CheckForUpdate() string {
	res, err := a.deps.Hooks.CheckForUpdate(context.Background(), false)
	if err != nil || res == nil || !res.Available {
		return ""
	}
	return fmt.Sprintf("Update available: %s -> %s. Run /update install to upgrade.", res.Current, res.Latest)
}

// Status returns footer metadata for the TUI status bar.
func (a *App) Status() ui.StatusBar {
	a.statusMu.RLock()
	defer a.statusMu.RUnlock()
	return a.status
}

// providerModelLabel composes the footer's primary label as "{provider} - {model}"
// (e.g. "openrouter - qwen/qwen3.7-plus"), degrading gracefully when either part
// is empty. Live token/context metrics are appended later by the TUI.
func providerModelLabel(providerDisplay, model string) string {
	providerDisplay = strings.TrimSpace(providerDisplay)
	model = strings.TrimSpace(model)
	switch {
	case providerDisplay == "" && model == "":
		return ""
	case providerDisplay == "":
		return model
	case model == "":
		return providerDisplay
	default:
		return providerDisplay + " - " + model
	}
}

// statusRightLabel decorates providerModelLabel with an "Orchestrator · "
// prefix when multi-model auto-routing is actively governing the session.
func statusRightLabel(providerDisplay, model string, s *config.Settings) string {
	base := providerModelLabel(providerDisplay, model)
	if base == "" || s == nil || !config.OrchestratorActive(s.Sagittarius) {
		return base
	}
	return "Orchestrator · " + base
}

// providerDisplayLabel returns the current provider's display id under statusMu
// so concurrent RebuildRunner and SessionMetrics calls stay race-free.
func (a *App) providerDisplayLabel() string {
	a.statusMu.RLock()
	defer a.statusMu.RUnlock()
	return a.providerDisplay
}

// SessionMetrics implements ui.MetricsProvider, exposing live session telemetry
// for the footer and exit summary. Provider/session identifiers come from the
// app; counts and token estimates come from the runner.
func (a *App) SessionMetrics() ui.SessionStats {
	prov := a.providerDisplayLabel()
	if a.runner == nil {
		return ui.SessionStats{SessionID: a.sessionID, Provider: prov}
	}
	stats := a.runner.Stats()
	// Prefer the recorder's live session ID: after /clear or /chat resume the
	// recorder rotates to a new UUID, so a.sessionID (PID-based) would point
	// at the empty starter file rather than the file that holds the turns.
	if live := a.runner.CurrentSessionID(); live != "" {
		stats.SessionID = live
	} else {
		stats.SessionID = a.sessionID
	}
	stats.Provider = prov
	return stats
}

// ComposerStatus implements ui.ComposerStatusProvider, exposing the tool
// approval policy and skill count for the TUI composer status row.
func (a *App) ComposerStatus() ui.ComposerStatus {
	cs := ui.ComposerStatus{}
	if a.runner != nil {
		cs.ApprovalMode = string(a.runner.ApprovalMode())
		if g := a.runner.Goal(); g != nil {
			cs.GoalActive = g.Status != goal.StatusComplete
			cs.GoalStatusText = fmt.Sprintf("Goal %d/%d — %s", g.TurnCount, g.MaxTurns, g.Status)
		}
		if g := a.runner.Grill(); g != nil {
			cs.GrillActive = g.Status != grill.StatusComplete
			cs.GrillStatusText = fmt.Sprintf("Grill %d — %s", g.QuestionCount, g.Status)
		}
		a.runner.modelMu.RLock()
		cs.ReadOnlyPosture = a.runner.readOnlyPosture
		a.runner.modelMu.RUnlock()
		cs.Temporary = a.runner.Temporary()
		// Surface the pending auto-title announcement (prompt mode). Peek — the
		// TUI latches it locally and owns the shown-once lifecycle; the composer
		// never blocks.
		if title := a.runner.TitleAnnouncement(); title != "" {
			cs.TitleAnnouncementText = fmt.Sprintf("Named %q — Ctrl+E rename", title)
		}
	}
	if a.runtime != nil && a.runtime.Catalog != nil {
		cs.SkillCount = len(a.runtime.Catalog.SkillManager().Skills())
		cs.SkillsDisabled = !a.runtime.Catalog.SkillsEnabled()
	}
	if s := a.effectiveSettings(); s != nil {
		providerID := config.NormalizeProviderID(s.ActiveProvider())
		model := ""
		if ep, err := provider.ResolveEndpointForProvider(s, providerID); err == nil {
			model = strings.TrimSpace(ep.Model)
		}
		cs.ShowThinking = config.ResolveShowThinking(s, providerID, model)
		cs.EscapeAtOnPaste = s.UI().EscapeAtOnPaste
		cs.ReasoningEffort = a.liveReasoningEffort(s)
	}
	if a.docs != nil && a.docs.HostID() != "" {
		cs.RemoteHostID = a.docs.HostID()
		if a.remoteHostState != nil {
			cs.RemoteHostState = a.remoteHostState()
		} else {
			cs.RemoteHostState = "ready"
		}
	}
	return cs
}

// mergedSettings returns the merged (global+project) view with any session-level
// CLI overrides (--isolated, --subagents) applied, without the temporary
// mode-provider override.
func (a *App) mergedSettings() *config.Settings {
	var s *config.Settings
	if a.docs != nil {
		s = a.docs.Merged()
	}
	if s == nil {
		s = a.deps.Settings
	}
	if a.settingsOverlay != nil {
		s = a.settingsOverlay(s)
	}
	return s
}

// effectiveSettings returns the merged (global+project) view for runtime READS
// (lists, pickers, autocomplete, resolution), overlaid with any session-level
// CLI overrides and temporary mode-provider override. Writes must target a
// scope via Documents; never mutate or persist through this pointer.
func (a *App) effectiveSettings() *config.Settings {
	s := a.mergedSettings()
	a.providerMu.RLock()
	rt := a.runtimeProviderID
	a.providerMu.RUnlock()
	if rt != "" {
		return provider.WithActiveProvider(s, rt)
	}
	return s
}

func (a *App) runtimeProvider() string {
	a.providerMu.RLock()
	defer a.providerMu.RUnlock()
	return a.runtimeProviderID
}

func (a *App) baseProvider() string {
	a.providerMu.RLock()
	defer a.providerMu.RUnlock()
	return a.baseProviderID
}

// BaseProviderID returns the session's canonical base provider ID under
// providerMu so callers (such as daemon next-turn preview simulation) can read
// it without races.
func (a *App) BaseProviderID() string {
	if a == nil {
		return ""
	}
	return a.baseProvider()
}

// RuntimeProviderID returns the temporary mode-override provider ID active on
// the session (or "" when none is active) under providerMu.
func (a *App) RuntimeProviderID() string {
	if a == nil {
		return ""
	}
	return a.runtimeProvider()
}

func (a *App) setProvidersState(base, runtime string) {
	a.providerMu.Lock()
	a.baseProviderID = config.NormalizeProviderID(base)
	a.runtimeProviderID = config.NormalizeProviderID(runtime)
	a.providerMu.Unlock()
}

func (a *App) setRuntimeProvider(runtime string) {
	a.providerMu.Lock()
	a.runtimeProviderID = config.NormalizeProviderID(runtime)
	a.providerMu.Unlock()
}

func (a *App) setSwitchNotice(msg string) {
	a.switchNoticeMu.Lock()
	a.switchNotice = msg
	a.switchNoticeMu.Unlock()
}

func (a *App) takeSwitchNotice() string {
	a.switchNoticeMu.Lock()
	msg := a.switchNotice
	a.switchNotice = ""
	a.switchNoticeMu.Unlock()
	return msg
}

// coerceLiveModel keeps the active provider's live model inside its curated
// active set. After a provider switch (or any rebuild) a previously configured
// model may no longer be activated, so it moves to the first curated model.
// The check runs on the merged view, and the fix is written to the tier that
// supplied the stale value: rewriting the global default because one project
// narrowed its active set would change every other project. It reports
// whether settings changed. A failed save is logged, not returned, because a
// rebuild must not fail over this housekeeping.
func (a *App) coerceLiveModel() bool {
	if a.docs == nil {
		changed, err := provider.CoerceModelToCurated(a.deps.Settings, a.deps.Settings.ActiveProvider())
		if err == nil && changed && a.deps.Loader != nil {
			if err := a.deps.Loader.Save(a.deps.Settings); err != nil {
				slog.Warn("save curated model coercion", "error", err)
			}
		}
		return changed
	}
	merged := a.docs.Merged()
	activeID := config.NormalizeProviderID(merged.ActiveProvider())
	next, ok := provider.CuratedReplacement(merged, activeID)
	if !ok {
		return false
	}
	scope := config.ScopeGlobal
	if projectOwnsModel(a.docs.ProjectSnapshot(), activeID) {
		scope = config.ScopeProject
	}
	if err := a.persistScope(scope, func(s *config.Settings) error {
		return provider.SetProviderModel(s, activeID, next)
	}); err != nil {
		slog.Warn("save curated model coercion", "provider", activeID, "scope", scope.String(), "error", err)
		return false
	}
	return true
}

// projectOwnsModel reports whether the project tier decides providerID's live
// model: it picked the provider, pinned the model, or narrowed the active set.
func projectOwnsModel(project *config.Settings, providerID string) bool {
	if project == nil || project.Providers == nil {
		return false
	}
	if config.NormalizeProviderID(project.Providers.Active) == providerID {
		return true
	}
	inst := provider.InstanceConfig(project, providerID)
	return inst != nil && (inst.Model != "" || len(inst.ActiveModels) > 0)
}

// persistScope routes a settings write to the chosen tier. Project writes run
// with the global custom provider definitions visible (provider helpers
// validate ids against them) but never saved into the project file: custom
// definitions carry connection details and stay global-only.
func (a *App) persistScope(scope config.SettingScope, fn func(*config.Settings) error) error {
	if scope != config.ScopeProject {
		return a.persistGlobal(fn)
	}
	if a.docs == nil {
		return fmt.Errorf("save project settings: %w", config.ErrNoProjectScope)
	}
	return a.docs.MutateProject(func(project, global *config.Settings) error {
		restore := lendCustomDefinitions(project, global)
		defer restore()
		return fn(project)
	})
}

// lendCustomDefinitions temporarily gives project the global custom provider
// definitions and returns the func that puts project's own value back.
func lendCustomDefinitions(project, global *config.Settings) (restore func()) {
	if global == nil || global.Providers == nil || len(global.Providers.Custom) == 0 {
		return func() {}
	}
	hadProviders := project.Providers != nil
	if !hadProviders {
		project.Providers = &config.ProvidersSettings{}
	}
	own := project.Providers.Custom
	project.Providers.Custom = global.Providers.Custom
	return func() {
		project.Providers.Custom = own
		if !hadProviders && providersBlockEmpty(project.Providers) {
			project.Providers = nil
		}
	}
}

// providersBlockEmpty reports whether p holds nothing worth writing, so a
// lent-then-restored block does not leave "providers": {} in the file.
func providersBlockEmpty(p *config.ProvidersSettings) bool {
	return p.Active == "" && p.OpenAI == nil && p.GeminiAPIKey == nil &&
		p.OpenAIResponses == nil && len(p.Extra) == 0 && len(p.Custom) == 0
}

// persistGlobal is the single entry point for global scalar settings WRITES. It
// routes through Documents.MutateGlobal so Merged is refreshed atomically with
// the on-disk save; the raw Loader.Save path is only a fallback for tests that
// construct an App without Documents.
func (a *App) persistGlobal(fn func(*config.Settings) error) error {
	if a.docs != nil {
		return a.docs.MutateGlobal(fn)
	}
	if a.deps.Settings == nil {
		return fmt.Errorf("settings not loaded")
	}
	if err := fn(a.deps.Settings); err != nil {
		return err
	}
	if a.deps.Loader != nil {
		if err := a.deps.Loader.Save(a.deps.Settings); err != nil {
			return fmt.Errorf("save settings: %w", err)
		}
	}
	return nil
}

// SetShowThinking implements ui.ThinkingController: it persists the global
// thinking-box visibility (ui.showThinking) so a live Ctrl+T toggle survives
// restart. The per-provider/model overrides are managed via /models.
func (a *App) SetShowThinking(on bool) error {
	return a.persistGlobal(func(s *config.Settings) error { return s.SetUIShowThinking(on) })
}

// ExportRequestDebug implements ui.RequestDebugExporter: it writes the most
// recent provider request to a timestamped JSON file in the working directory
// and returns the path. Same artifact as /chat debug. Safe mid-turn because
// lastRequest is stored before the provider stream starts.
func (a *App) ExportRequestDebug() (string, error) {
	return (&appHooks{app: a}).WriteRequestDebug()
}

// AskSidebar implements ui.SidebarAsker: it answers a mid-wait question on a
// read-only child runner without disturbing the in-flight parent turn.
func (a *App) AskSidebar(ctx context.Context, question string) (<-chan ui.StreamEvent, error) {
	if a == nil || a.runner == nil {
		return nil, fmt.Errorf("sidebar is unavailable in this session")
	}
	return a.runner.AskSidebar(ctx, question)
}

// AskBtw implements ui.BtwAsker: it answers an isolated /btw side question on a
// forked child runner without disturbing the parent turn or history.
func (a *App) AskBtw(ctx context.Context, question string) (<-chan ui.StreamEvent, error) {
	if a == nil || a.runner == nil {
		return nil, fmt.Errorf("side questions are unavailable in this session")
	}
	return a.runner.AskBtw(ctx, question)
}

// LastBtwAnswer returns the most recent completed /btw answer for /copy btw.
func (a *App) LastBtwAnswer() string {
	if a == nil || a.runner == nil {
		return ""
	}
	return a.runner.LastBtwAnswer()
}

// CycleTheme implements ui.ThemeController: it toggles the TUI color theme
// between "default" and "greyscale", persists the choice (ui.theme), and returns
// the new name so the TUI applies it live. Backs the Alt+T shortcut.
// CancelSubagent implements ui.SubagentCanceller: the TUI's Ctrl+X on a
// selected task-group card stops that one child (AD-154).
func (a *App) CancelSubagent(callID string) bool {
	if a == nil || a.runner == nil {
		return false
	}
	return a.runner.CancelSubagent(callID)
}

// WriteShellInput implements ui.ShellInputWriter.
func (a *App) WriteShellInput(callID string, p []byte) error {
	if a == nil || a.runner == nil {
		return tools.ErrPTYClosed
	}
	return a.runner.WriteShellInput(callID, p)
}

// SetShellFocus implements ui.ShellInputWriter.
func (a *App) SetShellFocus(callID string, on bool) {
	if a == nil || a.runner == nil {
		return
	}
	a.runner.SetShellFocus(callID, on)
}

// ListBackgroundProcesses returns tracked background processes for the /bg
// overlay and Protocol v2 bgproc/list handler.
func (a *App) ListBackgroundProcesses() []bgproc.Process {
	if a == nil || a.runtime == nil || a.runtime.BgMgr == nil {
		return nil
	}
	return a.runtime.BgMgr.List()
}

// KillBackgroundProcess terminates a tracked background process group by PID.
func (a *App) KillBackgroundProcess(pid int) error {
	if a == nil || a.runtime == nil || a.runtime.BgMgr == nil {
		return fmt.Errorf("background manager not available")
	}
	return a.runtime.BgMgr.Kill(pid)
}

// BackgroundProcessOutput returns the tail log output of a tracked background
// process by PID.
func (a *App) BackgroundProcessOutput(pid int) string {
	if a == nil || a.runtime == nil || a.runtime.BgMgr == nil {
		return ""
	}
	return a.runtime.BgMgr.Output(pid)
}

func (a *App) CycleTheme() (string, error) {
	s := a.effectiveSettings()
	if s == nil {
		return "", fmt.Errorf("settings not loaded")
	}
	next := "greyscale"
	if strings.EqualFold(strings.TrimSpace(s.UI().Theme), "greyscale") {
		next = "default"
	}
	if err := a.persistGlobal(func(s *config.Settings) error { return s.SetUITheme(next) }); err != nil {
		return "", err
	}
	return next, nil
}

// Complete implements ui.Completer, providing slash-command, subcommand, and
// argument (e.g. provider id) completions for the interactive input line. It is
// read-only and non-blocking so the TUI can call it on every keystroke.
func (a *App) Complete(input string) ui.Completions {
	comp := a.processor.Registry().Complete(input, a.deps)
	items := make([]ui.Suggestion, 0, len(comp.Items))
	for _, s := range comp.Items {
		items = append(items, ui.Suggestion{
			Label:       s.Label,
			Description: s.Description,
			Insert:      s.Insert,
			AppendSpace: s.AppendSpace,
		})
	}
	return ui.Completions{Items: items, ReplaceFrom: comp.ReplaceFrom}
}

// CompleteMention implements ui.MentionCompleter, providing "@path" file and
// "@skill:name" completions sourced from the runner's workspace and skill
// catalog. It is read-only and non-blocking (cached workspace listing, in-memory
// skill list) so the TUI can call it per keystroke.
func (a *App) CompleteMention(input string, cursor int) ui.Completions {
	if a.runner == nil {
		return ui.Completions{}
	}
	if a.mentions == nil {
		// The skill source is a method value on the App, not a snapshot, so a
		// /skills reload or a runner rebuild is reflected without discarding
		// the cached file index.
		a.mentions = atmention.NewIndex(a.runner.Workspace(), a.skillNames)
	}
	return a.mentions.Complete(input, cursor)
}

// skillNames lists installed skill names for "@skill:" completion.
func (a *App) skillNames() []string {
	if a.runner == nil {
		return nil
	}
	return a.runner.SkillNames()
}

// CycleInteractionMode advances agent → plan → ask → debug → agent.
func (a *App) CycleInteractionMode(ctx context.Context) (<-chan ui.StreamEvent, error) {
	if a.runner == nil {
		return nil, fmt.Errorf("runner not available")
	}
	return a.switchToMode(ctx, modes.CycleMode(a.runner.InteractionMode()))
}

// SetModeByName switches directly to the named interaction mode (agent, plan,
// ask, debug). It backs the Alt+1..4 shortcuts; the UI passes a plain string so
// the bubbletea layer stays free of the modes package.
func (a *App) SetModeByName(ctx context.Context, name string) (<-chan ui.StreamEvent, error) {
	if a.runner == nil {
		return nil, fmt.Errorf("runner not available")
	}
	mode, err := modes.ParseMode(name)
	if err != nil {
		return nil, err
	}
	return a.switchToMode(ctx, mode)
}

// switchToMode rebuilds the runner for the target mode and emits the standard
// status events, shared by the cycle and direct-set entry points. It reuses the
// /mode slash path so mode-provider overrides and footer updates stay identical.
func (a *App) switchToMode(ctx context.Context, mode modes.Mode) (<-chan ui.StreamEvent, error) {
	return a.handleSlash(ctx, "/mode "+mode.String())
}

// wrapIndex returns idx advanced by step within [0,n), wrapping in both
// directions so a forward (+1) or reverse (-1) model cycle stays in range.
func wrapIndex(idx, step, n int) int {
	if n <= 0 {
		return 0
	}
	return ((idx+step)%n + n) % n
}

// CycleModel advances the global curated model list circularly across all
// providers (Ctrl+/), updates the active provider+model, and rebuilds the runner.
func (a *App) CycleModel(ctx context.Context) (<-chan ui.StreamEvent, error) {
	return a.cycleModel(ctx, +1)
}

// CycleModelReverse steps backward through the global curated model list
// (Ctrl+Shift+P), the inverse of CycleModel.
func (a *App) CycleModelReverse(ctx context.Context) (<-chan ui.StreamEvent, error) {
	return a.cycleModel(ctx, -1)
}

// cycleModel moves the active selection step places through the global curated
// (provider, model) list (wrapping), updates the active provider+model, rebuilds
// the runner, and emits an info message showing the resolved live model.
func (a *App) cycleModel(ctx context.Context, step int) (<-chan ui.StreamEvent, error) {
	if a.runner == nil || (a.deps.Settings == nil && a.docs == nil) {
		return nil, fmt.Errorf("runner not available")
	}
	s := a.effectiveSettings()

	// Gather every (provider, model) pair across all providers.
	pairs := provider.AllActiveModels(s)
	if len(pairs) == 0 {
		return nil, fmt.Errorf("no curated models — activate some in /providers → (select provider) → Manage models…")
	}

	// Current selection: active provider + its live/configured model.
	activeID := config.NormalizeProviderID(s.ActiveProvider())
	currentModel := strings.TrimSpace(a.runner.Model())
	if currentModel == "" {
		if ep, err := provider.ResolveEndpointForProvider(s, activeID); err == nil {
			currentModel = strings.TrimSpace(ep.Model)
		}
	}
	idx := 0
	for i, p := range pairs {
		if p.ProviderID == activeID && p.Model == currentModel {
			idx = i
			break
		}
	}
	next := pairs[wrapIndex(idx, step, len(pairs))]

	out := make(chan ui.StreamEvent, 4)
	go func() {
		defer close(out)
		resolvedModel, shadowNotice, switchErr := a.selectLiveModel(ctx, next.ProviderID, next.Model, config.ScopeGlobal, true)
		if switchErr != nil {
			out <- ui.StreamEvent{Type: ui.StreamError, Err: switchErr}
			out <- ui.StreamEvent{Type: ui.StreamDone}
			return
		}
		// Consume any stored shadowNotice so a subsequent /model doesn't replay it.
		_ = a.takeSwitchNotice()
		label := next.DisplayID + "/" + next.Model
		msg := fmt.Sprintf("Model → %s", label)
		if shadowNotice != "" {
			msg += shadowNotice
		}
		if resolvedModel != "" && resolvedModel != next.Model {
			msg += fmt.Sprintf(" (mode override active: using %s)", resolvedModel)
		}
		out <- ui.StreamEvent{Type: ui.StreamInfo, Text: msg + "\n"}
		if notice := a.runner.ContextFitNotice(); notice != "" {
			out <- ui.StreamEvent{Type: ui.StreamInfo, Text: notice + "\n"}
		}
		out <- ui.StreamEvent{Type: ui.StreamDone}
	}()
	return out, nil
}

// SlashHooks exposes the session's slash side-effect hooks so protocol
// adapters (such as daemon overlay handlers) can run memory, hooks,
// constraints, and catalog operations without emitting TUI scrollback text.
func (a *App) SlashHooks() slash.Hooks {
	if a == nil {
		return nil
	}
	return a.deps.Hooks
}

// SlashOperations returns the flattened list of built-in slash operations.
func (a *App) SlashOperations() []slash.Operation {
	if a == nil || a.processor == nil {
		return nil
	}
	return a.processor.Registry().Operations()
}

// InvokeOperation executes a slash operation directly by its canonical path
// without parsing a leading slash string.
func (a *App) InvokeOperation(ctx context.Context, path []string, args string) slash.Result {
	return a.processor.Invoke(ctx, path, args, a.deps)
}

// RebuildRunner refreshes the runner and tool catalog from the current
// Documents snapshot.
func (a *App) RebuildRunner(ctx context.Context) (string, string, error) {
	if a == nil || a.deps.Hooks == nil {
		return "", "", fmt.Errorf("app not initialized")
	}
	return a.deps.Hooks.RebuildRunner(ctx)
}

func (a *App) handleSlash(ctx context.Context, input string) (<-chan ui.StreamEvent, error) {
	out := make(chan ui.StreamEvent, 8)
	go func() {
		defer close(out)
		// Process runs here, off the Bubble Tea Update goroutine, so disk/network
		// slash handlers (/mcp reload, /compress, /model, /tools…) never freeze the
		// UI; the spinner animates and Esc cancels via ctx while it runs.
		result := a.processor.Process(ctx, input, a.deps)
		a.emitSlashResult(ctx, result, out)
	}()
	return out, nil
}

// emitSlashResult translates a processed slash Result into the UI event stream.
// It runs on handleSlash's goroutine (never the Update goroutine). UI-thread-only
// effects (clipboard, theme, scrollback) are emitted as events so the TUI applies
// them safely on its own loop.
func (a *App) emitSlashResult(ctx context.Context, result slash.Result, out chan<- ui.StreamEvent) {
	if result.Quit {
		out <- ui.StreamEvent{Type: ui.StreamQuit}
		out <- ui.StreamEvent{Type: ui.StreamDone}
		return
	}
	if result.ClearScrollback {
		out <- ui.StreamEvent{Type: ui.StreamClearScrollback}
	}
	for _, entry := range result.Scrollback {
		out <- ui.StreamEvent{
			Type:           ui.StreamScrollback,
			Text:           entry.Text,
			ScrollbackRole: mapScrollRole(entry.Role),
		}
	}
	for _, msg := range result.Messages {
		out <- ui.StreamEvent{Type: ui.StreamInfo, Text: msg + "\n"}
	}
	if result.CloseSession {
		out <- ui.StreamEvent{Type: ui.StreamInfo, Text: "It stays open until you exit or switch.\n"}
	}
	if result.SudoUpdate != nil && a.canOfferInteractiveSudo() {
		if a.handleInteractiveSudoUpdate(ctx, result.SudoUpdate, out) {
			return
		}
	}
	if result.Err != nil {
		out <- ui.StreamEvent{Type: ui.StreamError, Err: result.Err}
	}
	if result.OpenDialog != "" {
		out <- ui.StreamEvent{Type: ui.StreamOpenDialog, Dialog: mapDialogKind(result.OpenDialog)}
	}
	if result.Clipboard != "" {
		out <- ui.StreamEvent{Type: ui.StreamCopyToClipboard, Text: result.Clipboard}
	}
	if result.ThemeName != "" {
		out <- ui.StreamEvent{Type: ui.StreamSetTheme, Text: result.ThemeName}
	}
	if result.MouseMode != "" {
		out <- ui.StreamEvent{Type: ui.StreamSetMouse, Text: result.MouseMode}
	}
	if result.ScreenMode != "" {
		out <- ui.StreamEvent{Type: ui.StreamSetScreen, Text: result.ScreenMode}
	}
	if result.SubmitPrompt != "" {
		// Hand off to a real model turn (e.g. /init analyzing the project) by
		// merging RunTurn's events into this stream. RunTurn emits its own
		// terminal StreamDone, so we do not emit one here.
		turnEvents, err := a.runner.RunTurn(ctx, result.SubmitPrompt)
		if err != nil {
			out <- ui.StreamEvent{Type: ui.StreamError, Err: err}
			out <- ui.StreamEvent{Type: ui.StreamDone}
			return
		}
		for ev := range turnEvents {
			out <- ev
		}
		if result.CompleteGrillAfter {
			a.completeGrillAfterSpec()
		}
		if result.ReloadMemoryAfter {
			a.ReloadMemoryAfterTurn()
		}
		return
	}
	out <- ui.StreamEvent{Type: ui.StreamDone}
}

func (a *App) canOfferInteractiveSudo() bool {
	return a != nil && !a.disableInteractiveSudo && a.runner != nil && a.runner.interactive
}

// handleInteractiveSudoUpdate validates the target binary, prompts the user
// once via StreamToolConfirm, and emits StreamExecSudoUpdate on approval so
// Bubble Tea can suspend the TTY and hand control directly to sudo. Returns
// false when TargetPath fails validation so the caller falls back to the
// original permission error without offering elevation.
func (a *App) handleInteractiveSudoUpdate(ctx context.Context, req *slash.SudoUpdateRequest, out chan<- ui.StreamEvent) bool {
	cleanPath, err := selfupdate.ValidateSudoTarget(req.TargetPath)
	if err != nil {
		return false
	}
	versionLabel := strings.TrimSpace(req.Version)
	if versionLabel == "" {
		versionLabel = "the latest update"
	}
	dirLabel := strings.TrimSpace(req.Dir)
	if dirLabel == "" {
		dirLabel = filepath.Dir(cleanPath)
	}
	const callID = "self_update"
	prompt := fmt.Sprintf(
		"No write permission for %s.\nRun `sudo -- %s --self-update` interactively to install %s? (sudo will prompt for your password directly in the terminal.)",
		dirLabel, cleanPath, versionLabel,
	)
	replyCh := make(chan ui.ConfirmDecision, 1)
	out <- ui.StreamEvent{
		Type:         ui.StreamToolConfirm,
		ToolName:     "self_update",
		ToolCallID:   callID,
		Text:         prompt,
		ConfirmReply: replyCh,
		OneShotOnly:  true,
	}
	var decision ui.ConfirmDecision
	select {
	case decision = <-replyCh:
	case <-ctx.Done():
		decision = ui.ConfirmDeny
	}
	if decision == ui.ConfirmOnce {
		out <- ui.StreamEvent{
			Type:          ui.StreamExecSudoUpdate,
			ToolName:      "self_update",
			ToolCallID:    callID,
			Text:          cleanPath,
			UpdateVersion: req.Version,
		}
		out <- ui.StreamEvent{Type: ui.StreamDone}
		return true
	}
	out <- ui.StreamEvent{
		Type:       ui.StreamToolResult,
		ToolName:   "self_update",
		ToolCallID: callID,
		IsError:    true,
		Text:       "Update canceled.",
	}
	out <- ui.StreamEvent{
		Type: ui.StreamInfo,
		Text: fmt.Sprintf("Update canceled. You can run `sudo %s --self-update` manually.\n", cleanPath),
	}
	out <- ui.StreamEvent{Type: ui.StreamDone}
	return true
}

// ReloadMemoryAfterTurn re-reads AGENTS.md memory once a SubmitPrompt turn
// that wrote it (/init) finishes, so the next turn's system prompt and the
// memory indicator reflect the new file without a manual /memory reload.
// Failures are logged rather than surfaced: the turn itself succeeded and the
// user can still run /memory reload.
func (a *App) ReloadMemoryAfterTurn() {
	if a.runner == nil {
		return
	}
	if err := a.runner.ReloadSystemInstruction(); err != nil {
		slog.Warn("reload memory after turn", "error", err)
		return
	}
	a.refreshStatusDetail()
}

type appHooks struct {
	app *App
}

func (h *appHooks) RebuildRunner(ctx context.Context) (string, string, error) {
	return h.rebuildRunner(ctx, true)
}

func (h *appHooks) rebuildRunner(ctx context.Context, syncModeProvider bool) (string, string, error) {
	if h.app == nil || h.app.runner == nil {
		return "", "", fmt.Errorf("runner not available")
	}
	if h.app.deps.Settings == nil {
		return "", "", fmt.Errorf("settings not loaded")
	}

	// Reload merged settings (global + project) and apply any runtime
	// mode-provider override on a shallow copy without mutating docs.Merged().
	prevProjectDir := h.app.runner.ProjectDirName()
	if h.app.docs != nil {
		h.app.docs.ReloadMerged()
	}
	if !h.app.runner.ModelPinned() && h.app.coerceLiveModel() && h.app.docs != nil {
		h.app.docs.ReloadMerged()
	}
	if syncModeProvider {
		h.app.syncRuntimeProviderForMode()
	}
	effectiveSettings := h.app.effectiveSettings()

	// Propagate any project directory override change to workspace, skills,
	// agents, memory, and hooks before provider resolution so live sessions
	// immediately reflect a migrated project folder even during onboarding.
	if h.app.docs != nil {
		nextProjectDir := h.app.docs.ProjectDirName()
		h.app.runner.SetProjectDirName(nextProjectDir)
		if h.app.runtime != nil {
			h.app.runtime.SetProjectDirName(nextProjectDir)
		}
		if nextProjectDir != prevProjectDir {
			if h.app.runtime != nil {
				h.app.runtime.SetSettings(effectiveSettings)
				if reg, sErr := h.app.runtime.ReloadSkills(ctx); sErr != nil {
					slog.Warn("reload skills after project directory change", "error", sErr)
				} else if reg != nil {
					h.app.runner.SetRegistry(reg)
				}
				if _, aErr := h.app.runtime.ReloadAgents(ctx); aErr != nil {
					slog.Warn("reload agents after project directory change", "error", aErr)
				}
			}
			if err := h.app.runner.ReloadSystemInstruction(); err != nil {
				slog.Warn("reload memory after project directory change", "error", err)
			}
			if reg := h.app.runner.HooksRegistry(); reg != nil {
				var globalHooks, projectHooks *config.HooksConfig
				if !h.app.runner.Isolated() {
					if g := h.app.docs.GlobalSnapshot(); g != nil {
						globalHooks = g.GetHooks()
					}
				}
				if p := h.app.docs.ProjectSnapshot(); p != nil {
					projectHooks = p.GetHooks()
				}
				reg.LoadConfig(globalHooks, projectHooks)
			}
		}
	}

	gen, err := h.app.generatorCache.GetOrCreate(ctx, effectiveSettings)
	if err != nil {
		return "", "", err
	}

	endpoint, err := provider.ResolveEndpointConfig(effectiveSettings)
	if err != nil {
		return "", "", err
	}

	h.app.runner.SetGenerator(gen)
	// Propagate merged settings and provider default atomically so RebuildRunner
	// triggers a single system prompt rebuild instead of three.
	h.app.runner.ApplyEndpointState(effectiveSettings, endpoint.Model)
	h.app.runner.SetToolsEnabled(endpoint.ToolsEnabled)
	h.app.runner.SyncRecorderPersonaPreset()

	// A /settings save routes here, so built-in tool toggles
	// (sagittarius.symbols.*, sagittarius.web.*) must reach the live registry or
	// they would appear to apply yet do nothing until restart. The registry is
	// rebuilt only when a toggle actually changed, keeping mode switches and
	// model picks free of registry churn.
	h.app.refreshBuiltinToolToggles(effectiveSettings)
	// The posture is already live in memory when SetReadOnly fails; only the
	// session-record write failed. Log it like the registry rebuild above rather
	// than aborting a rebuild whose generator and endpoint are already applied.
	if err := h.app.syncReadOnlySetting(effectiveSettings); err != nil {
		slog.Warn("apply read-only setting after settings change", "error", err)
	}

	resolvedModel := h.app.runner.Model()

	// Rebuild the context manager so local-context defenses track the new wire
	// format. NewContextManager returns nil off the openai-chat path, making
	// context management a pure pass-through for gemini-native / openai-responses.
	// Pass runner.CompressionModel (resolved per call) so chat compression/
	// summarization runs against the live model user turns use — including after a
	// mid-session /mode switch that does not rebuild the runner — unless a
	// sagittarius.compression.model override is configured (AD-015 active-model
	// rule; per-utility override).
	h.app.runner.SetContextManager(
		NewContextManager(effectiveSettings, gen,
			h.app.runner.Model,
			h.app.runner.CompressionModel,
			h.app.runner.ActiveProviderID,
			func() string { return h.app.runner.InteractionMode().String() },
			h.app.sessionID,
			h.app.runner.RecordUsage,
			h.app.runner.OnWillCompress),
	)

	// Footer uses the provider display id (e.g. "openrouter", "gemini") to match
	// the /model picker and the user-facing "{provider} - {model}" format.
	label := config.ProviderDisplayID(endpoint.ProviderID)

	next := ui.StatusBar{
		Left:      workspaceLeft(h.app.runner),
		Right:     statusRightLabel(label, resolvedModel, effectiveSettings),
		Detail:    systemPromptStatusDetail(h.app.runner, effectiveSettings),
		Mode:      h.app.runner.InteractionMode().String(),
		RunAsUser: h.app.runAsUser(),
	}
	h.app.statusMu.Lock()
	h.app.providerDisplay = label
	h.app.status = next
	h.app.statusMu.Unlock()
	return label, resolvedModel, nil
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
	}
	return nil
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

// Temporary reports whether the active session is temporary (deleted on close).
func (a *App) Temporary() bool {
	if a == nil || a.runner == nil {
		return false
	}
	return a.runner.Temporary()
}

// chatsDir returns the session storage directory for the active workspace,
// preferring the live recorder's directory so remote SSH workspaces stay
// keyed under their ssh://<host>/<root> slug.
func (h *appHooks) chatsDir() (string, error) {
	if h.app != nil && h.app.runner != nil && h.app.runner.sessionRecorder != nil {
		if dir := strings.TrimSpace(h.app.runner.sessionRecorder.ChatsDir()); dir != "" {
			return dir, nil
		}
	}
	projectRoot, err := h.projectRoot()
	if err != nil {
		return "", err
	}
	return session.ChatsDir(projectRoot)
}

// ListSessions lists visible (non-archived, live-only temporary) sessions for
// the current workspace.
func (h *appHooks) ListSessions() ([]session.SessionInfo, error) {
	chatsDir, err := h.chatsDir()
	if err != nil {
		return nil, err
	}
	curID := h.currentSessionID()
	infos, err := session.ListSessions(chatsDir, curID)
	if err != nil {
		return nil, err
	}
	return session.FilterSessions(infos, session.ListFilter{
		IsLive: func(id string) bool {
			return curID != "" && id == curID
		},
	}), nil
}

// ListSessionsArchived lists archived sessions for the current workspace.
func (h *appHooks) ListSessionsArchived() ([]session.SessionInfo, error) {
	chatsDir, err := h.chatsDir()
	if err != nil {
		return nil, err
	}
	curID := h.currentSessionID()
	infos, err := session.ListSessions(chatsDir, curID)
	if err != nil {
		return nil, err
	}
	return session.FilterSessions(infos, session.ListFilter{
		OnlyArchived: true,
		IsLive: func(id string) bool {
			return curID != "" && id == curID
		},
	}), nil
}

// ArchiveSession archives or unarchives the current session (when ref is empty)
// or a session resolved by exact ID or 1-based index from the matching list.
func (h *appHooks) ArchiveSession(ref string, archived bool) (bool, string, error) {
	if h.app == nil || h.app.runner == nil {
		return false, "", fmt.Errorf("runner not available")
	}
	curID := h.currentSessionID()
	ref = strings.TrimSpace(ref)
	if ref == "" {
		if err := h.app.runner.ArchiveCurrent(archived); err != nil {
			return false, "", err
		}
		return true, curID, nil
	}

	chatsDir, err := h.chatsDir()
	if err != nil {
		return false, "", err
	}
	all, err := session.ListSessions(chatsDir, curID)
	if err != nil {
		return false, "", err
	}

	var target *session.SessionInfo
	for i := range all {
		if all[i].Temporary && all[i].ID != curID {
			continue
		}
		if all[i].ID == ref {
			info := all[i]
			target = &info
			break
		}
	}
	if target == nil {
		var list []session.SessionInfo
		if archived {
			list = session.FilterSessions(all, session.ListFilter{
				IsLive: func(id string) bool { return curID != "" && id == curID },
			})
		} else {
			list = session.FilterSessions(all, session.ListFilter{
				OnlyArchived: true,
				IsLive:       func(id string) bool { return curID != "" && id == curID },
			})
		}
		if n, convErr := strconv.Atoi(ref); convErr == nil && n >= 1 && n <= len(list) {
			info := list[n-1]
			target = &info
		}
	}
	if target == nil {
		if archived {
			return false, "", fmt.Errorf("no session matches %q (see /chat list)", ref)
		}
		return false, "", fmt.Errorf("no archived session matches %q (see /chat list --archived)", ref)
	}

	label := target.DisplayName
	if label == "" {
		label = target.ID
	}
	if target.ID == curID {
		if err := h.app.runner.ArchiveCurrent(archived); err != nil {
			return false, "", err
		}
		return true, label, nil
	}

	if livenessDir := strings.TrimSpace(h.app.runner.livenessDir); livenessDir != "" {
		state, info := session.Probe(livenessDir, target.ID)
		switch state {
		case session.ProbeLive:
			if info.PID != 0 {
				return false, "", fmt.Errorf("session is open in another process (pid %d)", info.PID)
			}
			return false, "", fmt.Errorf("session is open in another process")
		case session.ProbeUnknown:
			return false, "", fmt.Errorf("cannot verify the session is idle; it may be open elsewhere")
		}
	}
	n, err := session.SetArchivedByID(chatsDir, target.ID, archived)
	if err != nil {
		return false, "", err
	}
	if n == 0 {
		return false, "", fmt.Errorf("session %q not found", target.ID)
	}
	return false, label, nil
}

// SetTemporary marks the current session temporary or permanent.
func (h *appHooks) SetTemporary(enabled bool) error {
	if h.app == nil || h.app.runner == nil {
		return fmt.Errorf("runner not available")
	}
	return h.app.runner.SetTemporary(enabled)
}

// IsTemporary reports whether the current session is temporary.
func (h *appHooks) IsTemporary() bool {
	if h.app == nil || h.app.runner == nil {
		return false
	}
	return h.app.runner.Temporary()
}

// projectRoot is the workspace the session list and switcher read from. It is
// projectRoot resolves the session's workspace directory from the runner. It
// never falls back to the process cwd so multi-project hosts cannot mix up
// projects across sessions.
func (h *appHooks) projectRoot() (string, error) {
	if h.app != nil && h.app.runner != nil {
		if wd := strings.TrimSpace(h.app.runner.WorkDir()); wd != "" {
			return wd, nil
		}
	}
	return "", fmt.Errorf("no workspace available")
}

// currentSessionID is the id the runner is recording to right now. The startup
// id goes stale after /clear, /chat resume, or an in-process switch, so the
// "current" marker must come from the runner, not from app.sessionID.
func (h *appHooks) currentSessionID() string {
	if h.app == nil {
		return ""
	}
	if h.app.runner != nil {
		return h.app.runner.CurrentSessionID()
	}
	return h.app.sessionID
}

// ResumeSession switches the live session to another session in this project.
// ref is a 1-based index from /chat list or a full session id. It returns a
// confirmation and the target's history for the scrollback repaint.
func (h *appHooks) ResumeSession(ctx context.Context, ref string) (string, []provider.Message, error) {
	_ = ctx
	if h.app == nil || h.app.runner == nil {
		return "", nil, fmt.Errorf("runner not available")
	}
	chatsDir, err := h.chatsDir()
	if err != nil {
		return "", nil, err
	}
	selector := session.NewSelector(chatsDir, h.currentSessionID())
	res, err := selector.ResolveSession(ref)
	if err != nil {
		return "", nil, err
	}
	if err := h.app.runner.SwitchSession(res); err != nil {
		return "", nil, err
	}
	history := h.app.runner.History()
	title := strings.TrimSpace(res.Record.Summary)
	if title == "" {
		title = res.Record.SessionID
	}
	// Snapshots are bound to this process, not to a session, so /undo does not
	// follow the switch. Say so rather than let it look like it does.
	return fmt.Sprintf("Switched to %q (%d messages). New turns record to that session. /undo still reverts this process's earlier writes.", title, len(history)), history, nil
}

// ClearHistory wipes the in-memory conversation history of the runner and
// rotates the session recorder so subsequent turns are written to a new session
// file rather than appended to the cleared conversation.
func (h *appHooks) ClearHistory() error {
	if h.app == nil || h.app.runner == nil {
		return fmt.Errorf("runner not available")
	}
	h.app.runner.ClearHistory()
	h.app.runner.RotateSession()
	return nil
}

// checkpointTagRE constrains user-supplied checkpoint tags to a filesystem-safe
// charset so a tag can never escape the checkpoints directory or collide with
// the "checkpoint-<tag>.jsonl" naming scheme.
var checkpointTagRE = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// WriteRequestDebug writes the most recent provider request to a timestamped
// JSON file in the working directory and returns its path, for /chat debug. When
// the active generator owns its serialization the exact wire body is written;
// otherwise the provider-neutral request is written as a fallback. It errors
// when no request has been recorded yet (no message sent this session).
func (h *appHooks) WriteRequestDebug() (string, error) {
	if h.app == nil || h.app.runner == nil {
		return "", fmt.Errorf("runner not available")
	}
	wd, err := h.projectRoot()
	if err != nil {
		return "", err
	}
	data, err := h.app.runner.DebugRequest()
	if err != nil {
		return "", err
	}
	name := fmt.Sprintf("sagittarius-request-%s.json", time.Now().Format("20060102-150405"))
	path := filepath.Join(wd, name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return "", fmt.Errorf("write debug request: %w", err)
	}
	return path, nil
}

// CurrentHistory returns a copy of the live conversation history for /chat share.
func (h *appHooks) CurrentHistory() ([]provider.Message, error) {
	if h.app == nil || h.app.runner == nil {
		return nil, fmt.Errorf("runner not available")
	}
	return h.app.runner.History(), nil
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

// /goal hooks

func (h *appHooks) GoalStatus() *goal.Goal {
	if h.app == nil || h.app.runner == nil {
		return nil
	}
	return h.app.runner.Goal()
}

func (h *appHooks) GoalEvaluatorLabel() string {
	if h.app == nil || h.app.runner == nil {
		return ""
	}
	return h.app.runner.GoalEvaluatorLabel()
}

func (h *appHooks) SetGoal(objective string, tokenBudget *int) error {
	if h.app == nil || h.app.runner == nil {
		return fmt.Errorf("runner not available")
	}
	maxTurns := 25
	settings := h.app.effectiveSettings()
	if settings != nil && settings.Sagittarius != nil && settings.Sagittarius.Goal != nil {
		if settings.Sagittarius.Goal.MaxTurns != nil {
			maxTurns = *settings.Sagittarius.Goal.MaxTurns
		}
		if tokenBudget == nil && settings.Sagittarius.Goal.DefaultBudget != nil {
			tokenBudget = settings.Sagittarius.Goal.DefaultBudget
		}
	}

	g := &goal.Goal{
		Objective:      objective,
		Status:         goal.StatusActive,
		StartedAt:      time.Now(),
		TurnCount:      0,
		MaxTurns:       maxTurns,
		TokenBudget:    tokenBudget,
		TokensBaseline: h.app.runner.TotalSessionTokens(),
	}
	h.app.runner.SetGoal(g)
	return nil
}

func (h *appHooks) PauseGoal(note string) error {
	if h.app == nil || h.app.runner == nil {
		return fmt.Errorf("runner not available")
	}
	g := h.app.runner.Goal()
	if g == nil {
		return fmt.Errorf("no active goal")
	}
	if g.Status == goal.StatusComplete {
		return fmt.Errorf("goal already complete")
	}
	g.Status = goal.StatusPaused
	g.Note = note
	h.app.runner.SetGoal(g)
	return nil
}

func (h *appHooks) ResumeGoal(note string) error {
	if h.app == nil || h.app.runner == nil {
		return fmt.Errorf("runner not available")
	}
	g := h.app.runner.Goal()
	if g == nil {
		return fmt.Errorf("no active goal")
	}
	if g.Status == goal.StatusComplete {
		return fmt.Errorf("goal already complete")
	}
	g.Status = goal.StatusActive
	g.Note = note
	g.TokensBaseline = h.app.runner.TotalSessionTokens()
	h.app.runner.SetGoal(g)
	return nil
}

func (h *appHooks) CompleteGoal(note string) error {
	if h.app == nil || h.app.runner == nil {
		return fmt.Errorf("runner not available")
	}
	g := h.app.runner.Goal()
	if g == nil {
		return fmt.Errorf("no active goal")
	}
	g.Status = goal.StatusComplete
	g.Note = note
	h.app.runner.SetGoal(g)
	return nil
}

func (h *appHooks) BlockGoal(note string) error {
	if h.app == nil || h.app.runner == nil {
		return fmt.Errorf("runner not available")
	}
	g := h.app.runner.Goal()
	if g == nil {
		return fmt.Errorf("no active goal")
	}
	if g.Status == goal.StatusComplete {
		return fmt.Errorf("goal already complete")
	}
	g.Status = goal.StatusBlocked
	g.Note = note
	h.app.runner.SetGoal(g)
	return nil
}

func (h *appHooks) ClearGoal(note string) error {
	if h.app == nil || h.app.runner == nil {
		return fmt.Errorf("runner not available")
	}
	h.app.runner.SetGoal(nil)
	return nil
}

func (h *appHooks) SetGoalBudget(tokens int) error {
	if h.app == nil || h.app.runner == nil {
		return fmt.Errorf("runner not available")
	}
	g := h.app.runner.Goal()
	if g == nil {
		return fmt.Errorf("no active goal")
	}
	g.TokenBudget = &tokens
	h.app.runner.SetGoal(g)
	return nil
}

func (h *appHooks) GrillStatus() *grill.Session {
	if h.app == nil || h.app.runner == nil {
		return nil
	}
	return h.app.runner.Grill()
}

func (h *appHooks) SetGrill(topic string) error {
	if h.app == nil || h.app.runner == nil {
		return fmt.Errorf("runner not available")
	}
	h.app.runner.SetGrill(&grill.Session{
		Topic:     topic,
		Status:    grill.StatusActive,
		StartedAt: time.Now(),
	})
	return nil
}

func (h *appHooks) PauseGrill(note string) error {
	if h.app == nil || h.app.runner == nil {
		return fmt.Errorf("runner not available")
	}
	return h.app.runner.UpdateGrill(func(g *grill.Session) error {
		if g.Status == grill.StatusComplete {
			return fmt.Errorf("grill session already complete")
		}
		g.Status = grill.StatusPaused
		g.Note = note
		return nil
	})
}

func (h *appHooks) ResumeGrill(note string) error {
	if h.app == nil || h.app.runner == nil {
		return fmt.Errorf("runner not available")
	}
	return h.app.runner.UpdateGrill(func(g *grill.Session) error {
		if g.Status == grill.StatusComplete {
			return fmt.Errorf("grill session already complete")
		}
		g.Status = grill.StatusActive
		g.Note = note
		return nil
	})
}

// EndGrill moves the session to summarizing (lifting the read-only gate so the
// spec write can succeed) and returns the model prompt that writes it. The
// caller drives the actual turn via Result.SubmitPrompt +
// Result.CompleteGrillAfter, which flips the session to StatusComplete once
// that turn finishes (see App.completeGrillAfterSpec).
func (h *appHooks) EndGrill(note string) (string, error) {
	if h.app == nil || h.app.runner == nil {
		return "", fmt.Errorf("runner not available")
	}
	var prompt string
	err := h.app.runner.UpdateGrill(func(g *grill.Session) error {
		if g.Status == grill.StatusSummarizing || g.Status == grill.StatusComplete {
			return fmt.Errorf("grill session is already finishing or complete")
		}
		if len(g.Decisions) == 0 {
			return fmt.Errorf("no decisions recorded yet; ask at least one question before finishing")
		}

		specDir := grill.DefaultSpecDir
		if s := h.app.effectiveSettings(); s != nil && s.Sagittarius != nil && s.Sagittarius.Grill != nil {
			if d := strings.TrimSpace(s.Sagittarius.Grill.SpecDir); d != "" {
				specDir = d
			}
		}
		specPath := filepath.Join(specDir, grill.SlugTopic(g.Topic)+".md")

		g.Status = grill.StatusSummarizing
		g.Note = note
		g.SpecPath = specPath
		prompt = grill.SpecPrompt(g.Topic, g.Decisions, specPath)
		return nil
	})
	if err != nil {
		return "", err
	}
	return prompt, nil
}

func (h *appHooks) ClearGrill(note string) error {
	if h.app == nil || h.app.runner == nil {
		return fmt.Errorf("runner not available")
	}
	h.app.runner.SetGrill(nil)
	return nil
}

// AddConstraint adds a standing session scope limit (see /constraints).
func (h *appHooks) AddConstraint(text string) error {
	if h.app == nil || h.app.runner == nil {
		return fmt.Errorf("runner not available")
	}
	return h.app.runner.AddConstraint(text)
}

// ListConstraints returns the active standing session constraints.
func (h *appHooks) ListConstraints() []string {
	if h.app == nil || h.app.runner == nil {
		return nil
	}
	return h.app.runner.Constraints()
}

// ClearConstraints removes every standing session constraint.
func (h *appHooks) ClearConstraints() error {
	if h.app == nil || h.app.runner == nil {
		return fmt.Errorf("runner not available")
	}
	return h.app.runner.ClearConstraints()
}

// Scratchpad returns the model's working-memory note (see /scratchpad show).
func (h *appHooks) Scratchpad() string {
	if h.app == nil || h.app.runner == nil {
		return ""
	}
	return h.app.runner.Scratchpad()
}

// ClearScratchpad discards the model's working-memory note.
func (h *appHooks) ClearScratchpad() error {
	if h.app == nil || h.app.runner == nil {
		return fmt.Errorf("runner not available")
	}
	return h.app.runner.ClearScratchpad()
}

func (h *appHooks) SetReadOnly(enabled bool) error {
	if h.app == nil || h.app.runner == nil {
		return fmt.Errorf("runner not available")
	}
	return h.app.runner.SetReadOnly(enabled)
}

func (h *appHooks) ReadOnlyActive() bool {
	if h.app == nil || h.app.runner == nil {
		return false
	}
	return h.app.runner.ReadOnlyActive()
}

func (h *appHooks) ContextFitNotice() string {
	if h.app == nil {
		return ""
	}
	return h.app.contextFitNotice()
}

// contextFitNotice reports an over-window conversation after a model or mode
// switch, or "" when there is nothing to say (including before a runner exists).
func (a *App) contextFitNotice() string {
	if a == nil {
		return ""
	}
	var parts []string
	if sn := a.takeSwitchNotice(); sn != "" {
		parts = append(parts, sn)
	}
	if a.runner != nil {
		if cf := a.runner.ContextFitNotice(); cf != "" {
			parts = append(parts, cf)
		}
	}
	return strings.Join(parts, "\n")
}

// completeGrillAfterSpec flips a summarizing grill session to StatusComplete
// once its spec-writing turn (Result.SubmitPrompt + CompleteGrillAfter) has
// finished streaming. A no-op if the session moved on for any other reason
// (cleared, or already complete) while the turn was running.
func (a *App) completeGrillAfterSpec() {
	a.CompleteGrillAfterSpec()
}

// CompleteGrillAfterSpec is the exported form of completeGrillAfterSpec for
// hosts (the daemon) that drive Result.SubmitPrompt turns themselves and so
// must apply the same post-turn grill transition the in-process TUI does.
func (a *App) CompleteGrillAfterSpec() {
	if a.runner == nil {
		return
	}
	_ = a.runner.UpdateGrill(func(g *grill.Session) error {
		if g.Status != grill.StatusSummarizing {
			return errGrillNoop
		}
		g.Status = grill.StatusComplete
		return nil
	})
}

// WorkDir returns the runner's workspace root, used to keep /chat share writes
// inside the project boundary. Returns "" when no runner is available.
func (h *appHooks) WorkDir() string {
	if h.app == nil || h.app.runner == nil {
		return ""
	}
	return h.app.runner.WorkDir()
}

// WorkspaceHost returns the runner's tools.Host so slash commands that touch
// project files reach the remote machine for SSH workspaces. Nil when no
// runner is available.
func (h *appHooks) WorkspaceHost() tools.Host {
	if h.app == nil || h.app.runner == nil {
		return nil
	}
	return h.app.runner.Host()
}

// checkpointsDir resolves the per-project checkpoints directory
// (~/.sagittarius/tmp/<slug>/chats/checkpoints) from the runner's workspace,
// preferring the recorder's chats directory so remote SSH workspaces resolve
// under their ssh://<host>/<root> slug.
func (h *appHooks) checkpointsDir() (string, error) {
	dir, err := h.chatsDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "checkpoints"), nil
}

// checkpointFileName maps a validated tag to its on-disk checkpoint filename.
func checkpointFileName(tag string) string {
	return "checkpoint-" + tag + ".jsonl"
}

// checkpointMetaFileName maps a validated tag to its provider/model sidecar
// filename. The ".meta.json" suffix keeps it out of the ".jsonl" tag listing.
func checkpointMetaFileName(tag string) string {
	return "checkpoint-" + tag + ".meta.json"
}

// validCheckpointTag validates a user-supplied checkpoint tag, rejecting empty
// strings, path traversal, and any character outside [A-Za-z0-9._-].
func validCheckpointTag(tag string) error {
	tag = strings.TrimSpace(tag)
	if tag == "" {
		return fmt.Errorf("checkpoint tag is required")
	}
	if tag == "." || tag == ".." {
		return fmt.Errorf("invalid checkpoint tag %q: use letters, digits, '.', '_' or '-'", tag)
	}
	if !checkpointTagRE.MatchString(tag) {
		return fmt.Errorf("invalid checkpoint tag %q: use letters, digits, '.', '_' or '-'", tag)
	}
	return nil
}

// checkpointMeta records the provider and model a checkpoint was saved under, so
// /chat resume can warn when restoring it into a different provider.
type checkpointMeta struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	SavedAt  string `json:"savedAt"`
}

// SaveCheckpoint serialises the live in-memory conversation to a named
// checkpoint and returns the destination path. It refuses to overwrite an
// existing checkpoint unless overwrite is true and guards against saving an
// empty conversation. A best-effort metadata sidecar records the active
// provider/model for the resume-mismatch warning.
//
// The checkpoint is written from runner.History() rather than copied from the
// active session file: after a session rotation (/chat resume, /clear) or a
// context compression the on-disk file no longer matches the in-memory history,
// and the in-memory history is the conversation the user means to save.
func (h *appHooks) SaveCheckpoint(tag string, overwrite bool) (string, error) {
	if h.app == nil || h.app.runner == nil {
		return "", fmt.Errorf("runner not available")
	}
	if err := validCheckpointTag(tag); err != nil {
		return "", err
	}
	history := h.app.runner.History()
	if len(history) == 0 {
		return "", fmt.Errorf("no conversation to save yet — send a message first")
	}
	dir, err := h.checkpointsDir()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create checkpoints directory: %w", err)
	}
	trimmed := strings.TrimSpace(tag)
	dst := filepath.Join(dir, checkpointFileName(trimmed))
	if !overwrite {
		if _, statErr := os.Stat(dst); statErr == nil {
			return "", fmt.Errorf("checkpoint %q already exists; add 'force' to overwrite: /chat save %s force", trimmed, trimmed)
		}
	}
	if err := session.WriteHistory(dst, h.app.sessionID, "", "", history, h.app.runner.SessionGrants()); err != nil {
		return "", err
	}
	h.writeCheckpointMeta(dir, trimmed)
	return dst, nil
}

// writeCheckpointMeta persists the provider/model sidecar next to a checkpoint.
// Failures are non-fatal (logged): the sidecar only powers a resume-time warning.
func (h *appHooks) writeCheckpointMeta(dir, tag string) {
	meta := checkpointMeta{
		Provider: h.app.providerDisplayLabel(),
		Model:    h.app.runner.Model(),
		SavedAt:  time.Now().UTC().Format(time.RFC3339),
	}
	data, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		slog.Warn("checkpoint metadata marshal failed", "tag", tag, "error", err)
		return
	}
	if err := os.WriteFile(filepath.Join(dir, checkpointMetaFileName(tag)), data, 0o600); err != nil {
		slog.Warn("checkpoint metadata write failed", "tag", tag, "error", err)
	}
}

// readCheckpointMeta returns the provider/model sidecar for a checkpoint, or nil
// when it is absent or unreadable (older checkpoints predate the sidecar).
func (h *appHooks) readCheckpointMeta(dir, tag string) *checkpointMeta {
	data, err := os.ReadFile(filepath.Join(dir, checkpointMetaFileName(tag)))
	if err != nil {
		return nil
	}
	var meta checkpointMeta
	if err := json.Unmarshal(data, &meta); err != nil {
		return nil
	}
	return &meta
}

// ListCheckpoints returns the sorted tags of saved checkpoints. A missing
// checkpoints directory yields an empty list, not an error.
func (h *appHooks) ListCheckpoints() ([]string, error) {
	dir, err := h.checkpointsDir()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read checkpoints directory: %w", err)
	}
	const prefix, suffix = "checkpoint-", ".jsonl"
	var tags []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, suffix) {
			continue
		}
		tag := strings.TrimSuffix(strings.TrimPrefix(name, prefix), suffix)
		if tag != "" {
			tags = append(tags, tag)
		}
	}
	sort.Strings(tags)
	return tags, nil
}

// ResumeCheckpoint restores a saved checkpoint into the live runner history and
// rotates the session recorder. It returns a human-readable summary.
//
// v1 limitation: the resumed prior turns remain only in the checkpoint file.
// After resume the recorder rotates to a fresh session file, so new turns are
// recorded from the resume point forward rather than appended to the
// checkpoint's history.
func (h *appHooks) ResumeCheckpoint(ctx context.Context, tag string) (string, []provider.Message, error) {
	_ = ctx
	if h.app == nil || h.app.runner == nil {
		return "", nil, fmt.Errorf("runner not available")
	}
	if err := validCheckpointTag(tag); err != nil {
		return "", nil, err
	}
	dir, err := h.checkpointsDir()
	if err != nil {
		return "", nil, err
	}
	trimmed := strings.TrimSpace(tag)
	path := filepath.Join(dir, checkpointFileName(trimmed))
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return "", nil, fmt.Errorf("checkpoint %q not found", tag)
		}
		return "", nil, fmt.Errorf("stat checkpoint: %w", err)
	}
	record, err := session.LoadSession(path)
	if err != nil {
		return "", nil, fmt.Errorf("load checkpoint %q: %w", tag, err)
	}
	history := session.ConvertToProviderHistory(record)
	h.app.runner.ReplaceHistory(history, record.SessionGrants)
	h.app.runner.SeedCalibrationFromRecord(record)
	h.app.runner.RotateSessionWithHistory("Checkpoint: "+trimmed, history, record.SessionGrants)

	var b strings.Builder
	// Sagittarius history is provider-neutral, so cross-provider resume is safe;
	// we still warn (rather than block, as gemini-cli does) because thought
	// signatures and reasoning state are provider-specific and not replayed.
	curProv := h.app.providerDisplayLabel()
	if meta := h.readCheckpointMeta(dir, trimmed); meta != nil && meta.Provider != "" && meta.Provider != curProv {
		fmt.Fprintf(&b, "Note: checkpoint was saved under %q; you are now on %q.\n", meta.Provider, curProv)
	}
	fmt.Fprintf(&b, "Resumed checkpoint %q (%d messages). New turns record to a fresh session.", trimmed, len(history))
	return b.String(), history, nil
}

// DeleteCheckpoint removes a saved checkpoint file.
func (h *appHooks) DeleteCheckpoint(tag string) error {
	if err := validCheckpointTag(tag); err != nil {
		return err
	}
	dir, err := h.checkpointsDir()
	if err != nil {
		return err
	}
	trimmed := strings.TrimSpace(tag)
	path := filepath.Join(dir, checkpointFileName(trimmed))
	if err := os.Remove(path); err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("checkpoint %q not found", tag)
		}
		return fmt.Errorf("delete checkpoint %q: %w", tag, err)
	}
	// Best-effort sidecar cleanup; absence is fine (older checkpoints have none).
	if err := os.Remove(filepath.Join(dir, checkpointMetaFileName(trimmed))); err != nil && !os.IsNotExist(err) {
		slog.Warn("checkpoint metadata delete failed", "tag", trimmed, "error", err)
	}
	return nil
}

// RenameSession sets the current session's title in its JSONL metadata.
func (h *appHooks) RenameSession(title string) error {
	if h.app == nil || h.app.runner == nil {
		return fmt.Errorf("runner not available")
	}
	return h.app.runner.RenameSession(title)
}

// ForkSession copies the current conversation into a new session and switches
// the recorder onto it.
func (h *appHooks) ForkSession() (string, string, error) {
	if h.app == nil || h.app.runner == nil {
		return "", "", fmt.Errorf("runner not available")
	}
	return h.app.runner.ForkSession()
}

// ErrPlanExecRejected marks client-correctable validation or policy errors
// when approving a pending plan (e.g., unknown execution model or a provider
// with client-side tools disabled) so RPC layers can map them to invalid params.
var ErrPlanExecRejected = errors.New("plan execution rejected")

// ProviderToolsEnabled reports whether client-side workspace tools are enabled
// for providerID under the current merged settings.
func (a *App) ProviderToolsEnabled(providerID string) bool {
	if a == nil {
		return true
	}
	var s *config.Settings
	if a.docs != nil {
		s = a.docs.Merged()
	}
	if s == nil {
		s = a.effectiveSettings()
	}
	if s == nil {
		return true
	}
	id := config.NormalizeProviderID(providerID)
	if id == "" {
		id = config.NormalizeProviderID(s.ActiveProvider())
	}
	if id == "" {
		return true
	}
	ep, err := provider.ResolveEndpointForProvider(s, id)
	if err != nil {
		if inst := s.ProviderInstance(id); inst != nil && inst.EnableTools != nil {
			return *inst.EnableTools
		}
		return true
	}
	return ep.ToolsEnabled
}

// ResolveAgentExecutionTarget returns the (providerID, model) pair that
// ModeAgent will use when executing an approved plan, along with whether that
// target comes from an explicit sagittarius.modes.agent override.
func (a *App) ResolveAgentExecutionTarget() (providerID, model string, fromMode bool) {
	if a == nil {
		return "", "", false
	}
	eff := a.effectiveSettings()
	if a.runner != nil {
		if a.runner.ModelPinned() {
			p := config.NormalizeProviderID(a.runner.ActiveProviderID())
			if p == "" && eff != nil {
				p = config.NormalizeProviderID(eff.ActiveProvider())
			}
			return p, a.runner.Model(), false
		}
		if ovProv, ovModel := a.runner.AgentExecModelOverride(); ovProv != "" && ovModel != "" {
			return ovProv, ovModel, false
		}
	}

	var merged *config.Settings
	if a.docs != nil {
		merged = a.docs.Merged()
	}
	if merged == nil {
		merged = a.deps.Settings
	}
	if merged == nil {
		merged = eff
	}

	var sag *config.SagittariusSettings
	if merged != nil {
		sag = merged.Sagittarius
	}
	modeProv, modeModel := modes.ResolveModeOverride(modes.ModeAgent, sag)
	modeProv = config.NormalizeProviderID(modeProv)

	targetProvider := modeProv
	if targetProvider == "" {
		targetProvider = a.baseProvider()
	}
	if targetProvider == "" && merged != nil {
		targetProvider = config.NormalizeProviderID(merged.ActiveProvider())
	}
	if targetProvider == "" && eff != nil {
		targetProvider = config.NormalizeProviderID(eff.ActiveProvider())
	}

	providerDefault := ""
	if merged != nil && targetProvider != "" {
		if ep, err := provider.ResolveEndpointForProvider(merged, targetProvider); err == nil {
			providerDefault = ep.Model
		}
	}
	resolved := modes.ResolveModel(modes.ModeAgent, sag, targetProvider, providerDefault)
	fromMode = modeProv != "" || modeModel != ""
	return targetProvider, resolved, fromMode
}

// SwitchToAgentForPlan transitions the session into ModeAgent to execute an
// approved plan, optionally applying a session-ephemeral (providerID, model)
// override without mutating settings.json. It rejects providers whose
// client-side tools are disabled and returns a rollback function that restores
// the prior mode, provider, pin state, and ephemeral override if starting the
// execution turn fails.
func (a *App) SwitchToAgentForPlan(ctx context.Context, providerID, model string) (func(context.Context), error) {
	if a == nil || a.runner == nil || a.deps.Hooks == nil {
		return nil, fmt.Errorf("runner not available")
	}
	providerID = config.NormalizeProviderID(providerID)
	model = strings.TrimSpace(model)
	if (providerID == "") != (model == "") {
		return nil, fmt.Errorf("%w: providerId and model must both be set or both be empty", ErrPlanExecRejected)
	}

	prevMode := a.runner.InteractionMode()
	prevRuntime := a.runtimeProvider()
	prevOverrideProv, prevOverrideModel := a.runner.AgentExecModelOverride()
	prevPinned := a.runner.ModelPinned()
	prevProvider := config.NormalizeProviderID(a.runner.ActiveProviderID())
	prevModel := a.runner.Model()

	restore := func(rctx context.Context) {
		a.runner.SetAgentExecModelOverride(prevOverrideProv, prevOverrideModel)
		a.runner.restoreModelPin(prevPinned, prevModel)
		a.setRuntimeProvider(prevRuntime)
		a.runner.SetInteractionMode(prevMode)
		if _, _, err := a.deps.Hooks.RebuildRunner(rctx); err != nil {
			slog.Warn("rollback plan execution switch failed", "error", err)
		}
	}

	if providerID == "" {
		targetProv, _, _ := a.ResolveAgentExecutionTarget()
		if targetProv != "" && !a.ProviderToolsEnabled(targetProv) {
			return nil, fmt.Errorf("%w: provider %q has client-side tools disabled; enable tools or choose another execution model", ErrPlanExecRejected, config.ProviderDisplayID(targetProv))
		}
		if prevMode != modes.ModeAgent {
			if _, err := a.SetInteractionMode(ctx, modes.ModeAgent); err != nil {
				return nil, fmt.Errorf("switch to agent mode: %w", err)
			}
		}
		if !a.runner.ToolsEnabled() {
			restore(ctx)
			return nil, fmt.Errorf("%w: active provider has client-side tools disabled; enable tools or choose another execution model", ErrPlanExecRejected)
		}
		if curProv := config.NormalizeProviderID(a.runner.ActiveProviderID()); (prevProvider != "" && prevProvider != curProv) || (prevModel != "" && prevModel != a.runner.Model()) {
			a.runner.ResetModelScopedTelemetry()
		}
		return restore, nil
	}

	var merged *config.Settings
	if a.docs != nil {
		merged = a.docs.Merged()
	}
	if merged == nil {
		merged = a.deps.Settings
	}
	if merged == nil {
		merged = a.effectiveSettings()
	}
	normProv, normModel, err := provider.ValidateModelSelection(merged, providerID, model)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrPlanExecRejected, err)
	}
	if !a.ProviderToolsEnabled(normProv) {
		return nil, fmt.Errorf("%w: provider %q has client-side tools disabled; enable tools or choose another execution model", ErrPlanExecRejected, config.ProviderDisplayID(normProv))
	}

	mergedActive := ""
	if merged != nil {
		mergedActive = config.NormalizeProviderID(merged.ActiveProvider())
	}
	nextRuntime := ""
	if normProv != mergedActive {
		nextRuntime = normProv
	}
	a.runner.UnpinModel()
	a.runner.SetAgentExecModelOverride(normProv, normModel)
	a.setRuntimeProvider(nextRuntime)
	a.runner.SetInteractionMode(modes.ModeAgent)

	_, resolvedModel, err := a.deps.Hooks.RebuildRunner(ctx)
	if err != nil {
		restore(ctx)
		return nil, fmt.Errorf("switch to execution model %s/%s: %w", config.ProviderDisplayID(normProv), normModel, err)
	}
	if actualProv := config.NormalizeProviderID(a.runner.ActiveProviderID()); actualProv != normProv {
		restore(ctx)
		return nil, fmt.Errorf("switch to execution model %s/%s: runner rebuilt on provider %q",
			config.ProviderDisplayID(normProv), normModel, config.ProviderDisplayID(actualProv))
	}
	if !a.runner.ToolsEnabled() {
		restore(ctx)
		return nil, fmt.Errorf("%w: provider %q has client-side tools disabled; enable tools or choose another execution model", ErrPlanExecRejected, config.ProviderDisplayID(normProv))
	}
	if (prevProvider != "" && prevProvider != normProv) || (prevModel != "" && prevModel != resolvedModel) {
		a.runner.ResetModelScopedTelemetry()
	}
	return restore, nil
}

// SetInteractionMode switches the active interaction mode using the same
// per-mode provider and model routing as the /mode slash command.
func (a *App) SetInteractionMode(ctx context.Context, mode modes.Mode) (string, error) {
	if a == nil || a.deps.Hooks == nil {
		return "", fmt.Errorf("app hooks not initialized")
	}
	return a.deps.Hooks.SetInteractionMode(ctx, mode)
}

func (h *appHooks) SetInteractionMode(ctx context.Context, mode modes.Mode) (string, error) {
	if h.app == nil || h.app.runner == nil {
		return "", fmt.Errorf("runner not available")
	}

	// Every explicit mode switch (including agent -> agent via /agent, /mode
	// agent, or modes.agent edits) clears any session-ephemeral plan-execution
	// override so routing returns to the configured mode/base provider and
	// model. The previous pair is restored if RebuildRunner fails below.
	prevOverrideProv, prevOverrideModel := h.app.runner.AgentExecModelOverride()
	if prevOverrideProv != "" || prevOverrideModel != "" {
		h.app.runner.SetAgentExecModelOverride("", "")
	}

	// While a CLI --model pin is active, mode switches keep the pinned
	// provider and model intact (only mode gates and system suffix change) so
	// a pinned model ID is never sent to a different provider's endpoint.
	if !h.app.runner.ModelPinned() {
		settings := h.app.effectiveSettings()

		// Resolve this mode's provider override, if any (returns "" when
		// Orchestrator auto-routing is disabled).
		modeProvider := ""
		if settings != nil {
			mp, _ := modes.ResolveModeOverride(mode, settings.Sagittarius)
			modeProvider = config.NormalizeProviderID(mp)
		}
		currentActive := ""
		if settings != nil {
			currentActive = config.NormalizeProviderID(settings.ActiveProvider())
		}

		// Deterministic target: use the mode's provider when set, otherwise return
		// to the base provider the user selected (or started with). Keep the
		// temporary mode override in App.runtimeProviderID rather than mutating
		// docs.Merged() or docs.Global in place.
		base := h.app.baseProvider()
		target := modeProvider
		if target == "" {
			target = base
		}

		if target != "" && target != currentActive {
			prevRuntime := h.app.runtimeProvider()
			nextRuntime := ""
			if target != base {
				nextRuntime = target
			}
			h.app.setRuntimeProvider(nextRuntime)
			if _, _, err := h.rebuildRunner(ctx, false); err != nil {
				h.app.setRuntimeProvider(prevRuntime)
				h.app.runner.SetAgentExecModelOverride(prevOverrideProv, prevOverrideModel)
				return "", fmt.Errorf("mode %s: rebuild runner: %w", mode.String(), err)
			}
		}
	}

	model := h.app.runner.SetInteractionMode(mode)
	h.app.runner.SyncRecorderPersonaPreset()
	effSettings := h.app.effectiveSettings()
	detail := systemPromptStatusDetail(h.app.runner, effSettings)
	h.app.statusMu.Lock()
	h.app.status.Right = statusRightLabel(h.app.providerDisplay, model, effSettings)
	h.app.status.Detail = detail
	h.app.status.Mode = mode.String()
	h.app.statusMu.Unlock()
	return model, nil
}

func (h *appHooks) InteractionMode() (modes.Mode, string) {
	if h.app == nil || h.app.runner == nil {
		return modes.ModeAgent, ""
	}
	mode := h.app.runner.InteractionMode()
	return mode, h.app.runner.Model()
}

// SetModeOverride persists a (provider, model) routing override for the given
// mode name to the specified scope file. An empty model clears the override.
// This implements the headless /modes override command.
func (h *appHooks) SetModeOverride(ctx context.Context, modeName, providerID, model string, scope config.SettingScope) error {
	if h.app == nil {
		return fmt.Errorf("app not available")
	}
	return h.app.setModeOverride(ctx, modeName, providerID, model, scope)
}

func (h *appHooks) SetSubagentOverride(_ context.Context, slot, providerID, model string, scope config.SettingScope) error {
	if h.app == nil {
		return fmt.Errorf("app not available")
	}
	return h.app.setSubagentOverride(slot, providerID, model, scope)
}

func (h *appHooks) ResetSubagentOverrides(_ context.Context, scope config.SettingScope) (string, error) {
	if h.app == nil {
		return "", fmt.Errorf("app not available")
	}
	return h.app.resetSubagentOverrides(scope)
}

func (a *App) setModeOverride(ctx context.Context, modeName, providerID, model string, scope config.SettingScope) error {
	if a.docs == nil {
		return fmt.Errorf("settings not loaded")
	}
	if model == "" {
		return a.clearModeOverride(ctx, modeName, scope)
	}
	if err := a.persistScope(scope, func(s *config.Settings) error {
		return config.SetModeOverride(s, modeName, providerID, model)
	}); err != nil {
		return err
	}
	a.maybeRebuildActiveMode(ctx, modeName)
	return nil
}

func (a *App) clearModeOverride(ctx context.Context, modeName string, scope config.SettingScope) error {
	if a.docs == nil {
		return fmt.Errorf("settings not loaded")
	}
	if scope == config.ScopeProject && !a.docs.ProjectAvailable() {
		return fmt.Errorf("save project settings: %w", config.ErrNoProjectScope)
	}
	if err := config.SetModeOverride(&config.Settings{}, modeName, "", ""); err != nil {
		return err
	}
	if a.scopeDocument(scope) != nil {
		if err := a.persistScope(scope, func(s *config.Settings) error {
			config.ClearModeOverride(s, modeName)
			return nil
		}); err != nil {
			return err
		}
	}
	a.maybeRebuildActiveMode(ctx, modeName)
	return nil
}

// resetModeOverrides clears all four interaction-mode routing overrides
// (agent, ask, debug, plan) in scope, preserving any system-prompt suffixes or
// extra fields on each slot.
func (a *App) resetModeOverrides(ctx context.Context, scope config.SettingScope) (string, error) {
	if a.docs == nil {
		return "", fmt.Errorf("settings not loaded")
	}
	if scope == config.ScopeProject && !a.docs.ProjectAvailable() {
		return "", fmt.Errorf("save project settings: %w", config.ErrNoProjectScope)
	}
	modeNames := []string{"agent", "ask", "debug", "plan"}
	var modesCfg *config.SagittariusModes
	if doc := a.scopeDocument(scope); doc != nil && doc.Sagittarius != nil {
		modesCfg = doc.Sagittarius.Modes
	}
	hasPins := false
	for _, name := range modeNames {
		if prov, model := modeModeConfigValues(modesCfg, name); prov != "" || model != "" {
			hasPins = true
			break
		}
	}
	if !hasPins {
		return fmt.Sprintf("No mode routing pins in %s settings.", scope), nil
	}
	if err := a.persistScope(scope, func(s *config.Settings) error {
		for _, name := range modeNames {
			config.ClearModeOverride(s, name)
		}
		return nil
	}); err != nil {
		return "", err
	}
	for _, name := range modeNames {
		a.maybeRebuildActiveMode(ctx, name)
	}
	return fmt.Sprintf("Mode routing reset in %s settings (all modes use defaults).", scope), nil
}

// maybeRebuildActiveMode triggers a runner rebuild if the user just edited the
// override for the mode they are currently in. This ensures the main screen
// reflects the change immediately without requiring them to switch modes.
func (a *App) maybeRebuildActiveMode(ctx context.Context, modifiedModeName string) {
	if a.runner == nil || a.deps.Hooks == nil {
		return
	}
	currentMode := a.runner.InteractionMode()
	if strings.EqualFold(currentMode.String(), modifiedModeName) {
		_, _ = a.deps.Hooks.SetInteractionMode(ctx, currentMode)
		return
	}
	if strings.EqualFold(modifiedModeName, modes.ModeAgent.String()) {
		a.runner.SetAgentExecModelOverride("", "")
	}
}

func (a *App) setSubagentOverride(slot, providerID, model string, scope config.SettingScope) error {
	if a.docs == nil {
		return fmt.Errorf("settings not loaded")
	}
	if !config.ValidSubagentSlot(slot) {
		return fmt.Errorf("unknown subagent slot %q (expected default, research, coding, reviewer, utility)", slot)
	}
	if model == "" {
		if scope == config.ScopeProject && !a.docs.ProjectAvailable() {
			return fmt.Errorf("save project settings: %w", config.ErrNoProjectScope)
		}
		if a.scopeDocument(scope) == nil {
			return nil
		}
		return a.persistScope(scope, func(s *config.Settings) error {
			config.ClearSubagentOverride(s, slot)
			return nil
		})
	}
	return a.persistScope(scope, func(s *config.Settings) error {
		return config.SetSubagentOverride(s, slot, providerID, model)
	})
}

func (a *App) resetSubagentOverrides(scope config.SettingScope) (string, error) {
	if a.docs == nil {
		return "", fmt.Errorf("settings not loaded")
	}
	if scope == config.ScopeProject && !a.docs.ProjectAvailable() {
		return "", fmt.Errorf("save project settings: %w", config.ErrNoProjectScope)
	}
	doc := a.scopeDocument(scope)
	hasPins := false
	for _, slot := range config.SubagentSlots {
		if _, model := subagentSlotValues(doc, slot); model != "" {
			hasPins = true
			break
		}
	}
	if !hasPins {
		return fmt.Sprintf("No subagent routing pins in %s settings.", scope), nil
	}
	if err := a.persistScope(scope, func(s *config.Settings) error {
		config.ResetSubagentOverrides(s)
		return nil
	}); err != nil {
		return "", err
	}
	return fmt.Sprintf("Subagent routing reset in %s settings (all slots use defaults).", scope), nil
}

func (h *appHooks) SubagentRoutingText() string {
	if h.app == nil {
		return "Subagent routing unavailable."
	}
	var s *config.Settings
	if h.app.docs != nil {
		s = h.app.docs.Merged()
	} else {
		s = h.app.deps.Settings
	}
	var b strings.Builder
	for _, slot := range config.SubagentSlots {
		prov, model := subagentSlotValues(s, slot)
		if model == "" {
			fmt.Fprintf(&b, "%-9s (default)\n", slot)
			continue
		}
		if prov == "" {
			fmt.Fprintf(&b, "%-9s %s\n", slot, model)
			continue
		}
		fmt.Fprintf(&b, "%-9s %s/%s\n", slot, prov, model)
	}
	return strings.TrimRight(b.String(), "\n")
}

func (h *appHooks) SnapshotDiff(pathFilter string) (string, error) {
	if h.app == nil || h.app.runner == nil {
		return "", fmt.Errorf("runner not available")
	}
	return h.app.runner.SnapshotDiff(pathFilter)
}

func (h *appHooks) SnapshotUndo(n int, force bool) ([]string, error) {
	if h.app == nil || h.app.runner == nil {
		return nil, fmt.Errorf("runner not available")
	}
	return h.app.runner.SnapshotUndo(n, force)
}

// SelectCurrentModel switches the active (provider, model) in scope's file and
// rebuilds the runner. Called by /model and the model picker. The pick is
// validated against the merged view, so a project-narrowed active set and
// custom providers defined globally both count.
func (h *appHooks) SelectCurrentModel(ctx context.Context, providerID, model string, scope config.SettingScope) (string, error) {
	if h.app == nil || h.app.runner == nil {
		return "", fmt.Errorf("runner not available")
	}
	return h.app.selectCurrentModel(ctx, providerID, model, scope)
}

func (h *appHooks) SetOrchestratorEnabled(ctx context.Context, enabled bool, scope config.SettingScope) (string, error) {
	if h.app == nil || h.app.runner == nil {
		return "", fmt.Errorf("runner not available")
	}
	return h.app.SetOrchestratorEnabled(ctx, enabled, scope)
}

func (h *appHooks) OrchestratorStatus() (active, configured bool, compactSummary, fullSummary string) {
	if h.app == nil {
		return false, false, "", ""
	}
	return h.app.OrchestratorStatus()
}

// SetOrchestratorEnabled toggles sagittarius.orchestrator.enabled in scope
// without modifying any saved mode or subagent overrides, then re-resolves the
// active mode's provider/model and rebuilds the runner.
func (a *App) SetOrchestratorEnabled(ctx context.Context, enabled bool, scope config.SettingScope) (string, error) {
	if a == nil || a.docs == nil {
		return "", fmt.Errorf("settings not loaded")
	}
	if scope == config.ScopeProject && !a.docs.ProjectAvailable() {
		return "", fmt.Errorf("save project settings: %w", config.ErrNoProjectScope)
	}

	prevProvider := ""
	prevModel := ""
	if a.runner != nil {
		prevProvider = config.NormalizeProviderID(a.runner.ActiveProviderID())
		prevModel = a.runner.Model()
	}

	targetScope := scope
	shadowNotice := ""
	if scope == config.ScopeGlobal {
		if proj := a.docs.ProjectSnapshot(); proj != nil && proj.Sagittarius != nil &&
			proj.Sagittarius.Orchestrator != nil && proj.Sagittarius.Orchestrator.Enabled != nil {
			targetScope = config.ScopeProject
			shadowNotice = " (project settings own orchestrator.enabled; updated project setting)"
		}
	}

	if err := a.persistScope(targetScope, func(s *config.Settings) error {
		config.SetOrchestratorEnabled(s, enabled)
		return nil
	}); err != nil {
		return "", err
	}

	if a.runner != nil {
		a.runner.SetAgentExecModelOverride("", "")
		if enabled {
			a.runner.UnpinModel()
		}
	}
	a.syncRuntimeProviderForMode()

	_, resolvedModel, err := a.deps.Hooks.RebuildRunner(ctx)
	if err != nil {
		return "", err
	}
	if a.runner != nil {
		curProv := config.NormalizeProviderID(a.runner.ActiveProviderID())
		if (prevProvider != "" && prevProvider != curProv) || (prevModel != "" && prevModel != resolvedModel) {
			a.runner.ResetModelScopedTelemetry()
		}
	}
	if shadowNotice != "" {
		a.setSwitchNotice(strings.TrimSpace(shadowNotice))
	}
	return resolvedModel, nil
}

// syncRuntimeProviderForMode updates runtimeProviderID so it reflects the
// active interaction mode's provider override (or "" when Orchestrator routing
// is paused or the mode uses the base provider).
func (a *App) syncRuntimeProviderForMode() {
	if a == nil || a.runner == nil || a.runner.ModelPinned() {
		return
	}
	if p, m := a.runner.AgentExecModelOverride(); p != "" || m != "" {
		return
	}
	var sag *config.SagittariusSettings
	if merged := a.mergedSettings(); merged != nil {
		sag = merged.Sagittarius
	}
	modeProv, _ := modes.ResolveModeOverride(a.runner.InteractionMode(), sag)
	modeProv = config.NormalizeProviderID(modeProv)
	base := a.baseProvider()
	if modeProv != "" && modeProv != base {
		a.setRuntimeProvider(modeProv)
		return
	}
	a.setRuntimeProvider("")
}

// OrchestratorStatus reports the active Orchestrator routing state and compact
// / full route summaries from the current merged settings.
func (a *App) OrchestratorStatus() (active, configured bool, compactSummary, fullSummary string) {
	merged := a.mergedSettings()
	if merged == nil {
		return false, false, "", ""
	}
	sag := merged.Sagittarius
	return config.OrchestratorActive(sag),
		config.HasRoutingOverrides(sag),
		config.OrchestratorSummary(sag),
		config.OrchestratorFullSummary(sag)
}

func (a *App) pauseOrchestratorIfActive(scope config.SettingScope) error {
	merged := a.mergedSettings()
	if merged == nil || !config.OrchestratorActive(merged.Sagittarius) {
		return nil
	}
	targetScope := scope
	if scope == config.ScopeGlobal && a.docs != nil {
		if proj := a.docs.ProjectSnapshot(); proj != nil && proj.Sagittarius != nil &&
			proj.Sagittarius.Orchestrator != nil && proj.Sagittarius.Orchestrator.Enabled != nil {
			targetScope = config.ScopeProject
		}
	}
	return a.persistScope(targetScope, func(s *config.Settings) error {
		config.SetOrchestratorEnabled(s, false)
		return nil
	})
}

// selectCurrentModel validates a pick and routes through selectLiveModel.
func (a *App) selectCurrentModel(ctx context.Context, providerID, model string, scope config.SettingScope) (string, error) {
	resolvedModel, shadowNotice, err := a.selectLiveModel(ctx, providerID, model, scope, true)
	if err != nil {
		return "", err
	}
	if shadowNotice != "" {
		a.setSwitchNotice(strings.TrimSpace(shadowNotice))
	}
	return resolvedModel, nil
}

// selectLiveModel is the single path for every live provider/model switch
// (Ctrl+/, /model, model picker, /providers switch, onboarding, fallback).
// It writes to the owning scope so a project override never shadows a global
// switch silently, updates baseProviderID, clears any temporary mode-provider
// override, unpins --model when the provider changes, optionally pauses
// Orchestrator auto-routing for explicit user switches, and rebuilds the runner.
func (a *App) selectLiveModel(ctx context.Context, providerID, model string, scope config.SettingScope, pauseOrchestrator bool) (resolvedModel, shadowNotice string, err error) {
	providerID = config.NormalizeProviderID(providerID)
	model = strings.TrimSpace(model)
	if model != "" {
		providerID, model, err = provider.ValidateModelSelection(a.effectiveSettings(), providerID, model)
		if err != nil {
			return "", "", err
		}
	}

	prevProvider := ""
	prevModel := ""
	if a.runner != nil {
		prevProvider = config.NormalizeProviderID(a.runner.ActiveProviderID())
		prevModel = a.runner.Model()
	}

	writeFn := func(s *config.Settings) error {
		if model != "" {
			return provider.WriteActiveModel(s, providerID, model)
		}
		return provider.SetActiveProvider(s, providerID)
	}

	if scope == config.ScopeGlobal && a.docs != nil {
		if proj := a.docs.ProjectSnapshot(); proj != nil {
			projOwnsActive := proj.Providers != nil && strings.TrimSpace(proj.Providers.Active) != ""
			projOwnsMod := projectOwnsModel(proj, providerID)
			switch {
			case projOwnsActive:
				if err := a.persistScope(config.ScopeProject, writeFn); err != nil {
					return "", "", err
				}
				shadowNotice = " (project settings own providers.active; updated project selection)"
			case projOwnsMod && model != "":
				if err := a.persistGlobal(func(s *config.Settings) error {
					return provider.SetActiveProvider(s, providerID)
				}); err != nil {
					return "", "", err
				}
				if err := a.persistScope(config.ScopeProject, func(s *config.Settings) error {
					return provider.SetProviderModel(s, providerID, model)
				}); err != nil {
					return "", "", err
				}
				shadowNotice = " (project settings own model for this provider; updated project model)"
			default:
				if err := a.persistScope(scope, writeFn); err != nil {
					return "", "", err
				}
			}
		} else {
			if err := a.persistScope(scope, writeFn); err != nil {
				return "", "", err
			}
		}
	} else {
		if err := a.persistScope(scope, writeFn); err != nil {
			return "", "", err
		}
	}

	if pauseOrchestrator {
		if err := a.pauseOrchestratorIfActive(scope); err != nil {
			return "", "", err
		}
	}

	a.setProvidersState(providerID, "")
	if a.runner != nil {
		a.runner.SetAgentExecModelOverride("", "")
		if model != "" || (prevProvider != "" && prevProvider != providerID) {
			a.runner.UnpinModel()
		}
	}

	_, resolvedModel, err = a.deps.Hooks.RebuildRunner(ctx)
	if err != nil {
		return "", "", err
	}
	if a.runner != nil && ((prevProvider != "" && prevProvider != providerID) || (prevModel != "" && prevModel != resolvedModel)) {
		a.runner.ResetModelScopedTelemetry()
	}
	return resolvedModel, shadowNotice, nil
}

// ModelSwitchWarning returns a large-context prompt-cache reset warning when
// the live session exceeds sagittarius.modelSwitchConfirmTokens, or "".
func (a *App) ModelSwitchWarning() string {
	return a.ModelSwitchWarningFor("", "")
}

// ModelSwitchWarningFor returns a large-context cache-reset warning when
// switching to (providerID, model), or "" when below threshold, disabled (0),
// or re-selecting the active pair.
func (a *App) ModelSwitchWarningFor(providerID, model string) string {
	if a == nil || a.runner == nil {
		return ""
	}
	curProv := config.NormalizeProviderID(a.runner.ActiveProviderID())
	curModel := strings.TrimSpace(a.runner.Model())
	if providerID != "" && config.NormalizeProviderID(providerID) == curProv && strings.TrimSpace(model) == curModel {
		return ""
	}
	s := a.effectiveSettings()
	if !config.ResolveModelSwitchConfirm(s) {
		return ""
	}
	threshold := config.ResolveModelSwitchConfirmTokens(s)
	if threshold <= 0 {
		return ""
	}
	liveTokens := a.runner.Stats().ContextTokens
	if liveTokens <= 0 {
		liveTokens = estimateMessageTokens(a.runner.History())
	}
	if liveTokens <= threshold {
		return ""
	}
	return fmt.Sprintf("Context is ~%dk tokens; switching models resets the prompt cache (next turn re-reads uncached).", (liveTokens+500)/1000)
}

// AllActiveModels returns every curated (provider, model) pair for the /model
// picker and autocomplete.
func (h *appHooks) AllActiveModels() []provider.ProviderModelPair {
	if h.app == nil {
		return nil
	}
	s := h.app.effectiveSettings()
	if s == nil {
		return nil
	}
	return provider.AllActiveModels(s)
}

func (h *appHooks) ProjectSystemPromptPresetID() string {
	if h.app == nil {
		return ""
	}
	s := h.app.effectiveSettings()
	if s == nil {
		return ""
	}
	return config.ProjectSystemPromptPresetID(s)
}

// ApplySystemPromptPreset selects a built-in preset id or a custom prompt name
// in scope (or clears sagittarius.systemPrompt when presetID is empty). A
// custom name is loaded before anything is written, so a typo or an unreadable
// file never saves a broken selection. One selection per scope: choosing a
// custom prompt clears personality and variant, and choosing a built-in clears
// custom.
func (h *appHooks) ApplySystemPromptPreset(ctx context.Context, presetID string, scope config.SettingScope) (string, error) {
	if h.app == nil || h.app.runner == nil {
		return "", fmt.Errorf("runner not available")
	}
	presetID = strings.TrimSpace(presetID)
	clearing := presetID == ""

	var selection config.SagittariusSystemPromptConfig
	var label string
	if !clearing {
		if preset, ok := config.LookupPreset(presetID); ok {
			selection = config.SagittariusSystemPromptConfig{
				Personality: config.CanonicalPersonalityID(preset.Personality),
				Variant:     config.CanonicalVariant(preset.Variant),
			}
			label = preset.Label
		} else {
			name, err := customprompt.NormalizeName(presetID)
			if err != nil {
				return "", fmt.Errorf("unknown system prompt %q: not a built-in preset or a valid custom prompt name", presetID)
			}
			if _, err := h.app.LoadCustomPrompt(name); err != nil {
				if errors.Is(err, customprompt.ErrNotFound) {
					return "", fmt.Errorf("unknown system prompt %q: no built-in preset or saved custom prompt has that name", presetID)
				}
				return "", err
			}
			selection = config.SagittariusSystemPromptConfig{Custom: name}
			label = customPromptLabel(name)
		}
	}

	// Write directly to docs and Save so the merged view updates atomically.
	// Documents is always wired in production; its absence is a
	// programming/test error, not a reason to fall back to a divergent writer.
	if h.app.docs == nil {
		return "", errNoSettingsDocuments
	}
	// Without a project tier (launched from the home directory) the only file
	// there is to write is the global one; say so rather than claim a project
	// save that would change the default for every other directory silently.
	targetScope := scope
	globalDirDisplay := "~/" + config.SagittariusDir
	if gDir, gErr := config.ResolveSagittariusDir(); gErr == nil && gDir != "" {
		globalDirDisplay = config.FormatGlobalDirDisplay(gDir)
	}
	projectDirDisplay := h.app.docs.ProjectDirName()
	var where string
	switch {
	case targetScope == config.ScopeGlobal:
		where = fmt.Sprintf("saved to %s/settings.json", globalDirDisplay)
		if clearing {
			where = fmt.Sprintf("cleared in %s/settings.json", globalDirDisplay)
		}
	case !h.app.docs.ProjectAvailable():
		targetScope = config.ScopeGlobal
		where = fmt.Sprintf("saved globally to %s/settings.json; this directory has no separate project settings", globalDirDisplay)
		if clearing {
			where = fmt.Sprintf("cleared globally in %s/settings.json; this directory has no separate project settings", globalDirDisplay)
		}
	default:
		where = fmt.Sprintf("saved to %s/settings.json", projectDirDisplay)
		if clearing {
			where = fmt.Sprintf("cleared in %s/settings.json", projectDirDisplay)
		}
	}

	if !clearing || h.app.scopeDocument(targetScope) != nil {
		if err := h.app.persistScope(targetScope, func(s *config.Settings) error {
			if clearing {
				if s.Sagittarius != nil && s.Sagittarius.SystemPrompt != nil {
					if len(s.Sagittarius.SystemPrompt.Extra) > 0 {
						s.Sagittarius.SystemPrompt = &config.SagittariusSystemPromptConfig{
							Extra: s.Sagittarius.SystemPrompt.Extra,
						}
					} else {
						s.Sagittarius.SystemPrompt = nil
					}
				}
				return nil
			}
			if s.Sagittarius == nil {
				s.Sagittarius = &config.SagittariusSettings{}
			}
			sel := selection
			if prev := s.Sagittarius.SystemPrompt; prev != nil {
				sel.Extra = prev.Extra
			}
			s.Sagittarius.SystemPrompt = &sel
			return nil
		}); err != nil {
			return "", err
		}
	}

	if err := h.app.reloadAfterSelectionChange(ctx); err != nil {
		return "", err
	}

	var headline string
	if clearing {
		effectiveLabel := resolveSystemPromptLabel(h.app.runner, h.app.effectiveSettings())
		headline = fmt.Sprintf("System prompt → %s (%s)", effectiveLabel, where)
	} else {
		headline = fmt.Sprintf("System prompt → %s (%s)", label, where)
	}
	if warn := h.app.systemPromptShadowWarning(targetScope); warn != "" {
		return headline + "\n" + warn, nil
	}
	return headline, nil
}

// systemPromptShadowWarning reports when a higher-precedence override still
// controls the active prompt after a /system-prompt write, so the user is not
// surprised when the footer or next turn keeps a different persona.
func (a *App) systemPromptShadowWarning(writtenScope config.SettingScope) string {
	var notes []string
	if eff := a.effectiveSettings(); eff != nil && a.runner != nil {
		providerID := eff.ActiveProvider()
		model := a.runner.Model()
		if inst := eff.ProviderInstance(providerID); inst != nil {
			modelShadowed := false
			if mc, ok := config.LookupModelConfig(inst, model); ok {
				if canon, ok := config.CanonicalPersonality(mc.Personality); ok {
					modelShadowed = true
					notes = append(notes, fmt.Sprintf(
						"Note: model %s/%s has a per-model personality override (%s) that takes precedence. Clear it in /models or settings.json.",
						config.ProviderDisplayID(providerID), model, canon))
				}
			}
			if !modelShadowed {
				if canon, ok := config.CanonicalPersonality(inst.Personality); ok {
					notes = append(notes, fmt.Sprintf(
						"Note: provider %s has a System prompt override (%s) that takes precedence. Clear it in /providers (highlight System prompt and press r).",
						config.ProviderDisplayID(providerID), canon))
				}
			}
		}
	}
	if writtenScope == config.ScopeGlobal && a.docs != nil {
		if proj := a.docs.ProjectSnapshot(); proj != nil && proj.Sagittarius != nil && !proj.Sagittarius.SystemPrompt.IsEmpty() {
			notes = append(notes, fmt.Sprintf("Note: %s/settings.json still sets a project system prompt for this workspace. Clear it with /system-prompt clear (or press r on Project scope).", a.docs.ProjectDirName()))
		}
	}
	return strings.Join(notes, "\n")
}

// ListCustomPrompts returns stored custom prompt names for /system-prompt
// completion.
func (h *appHooks) ListCustomPrompts() ([]string, error) {
	if h.app == nil {
		return nil, nil
	}
	return h.app.ListCustomPrompts()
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

// LatestPlan implements slash.Hooks.
func (h *appHooks) LatestPlan() (planflow.Card, bool) {
	if h.app == nil || h.app.runner == nil {
		return planflow.Card{}, false
	}
	return h.app.runner.LatestPlan()
}

// ResolvePlanCard implements slash.Hooks, validating planPath under docs/plans/
// through the workspace's ToolHost so remote sessions work transparently.
func (h *appHooks) ResolvePlanCard(planPath string) (planflow.Card, error) {
	if h.app == nil || h.app.runner == nil {
		return planflow.Card{}, fmt.Errorf("runner not available")
	}
	ws := h.app.runner.Workspace()
	if ws == nil {
		return planflow.Card{}, fmt.Errorf("workspace not available")
	}
	abs, rel, err := ws.ResolvePlanPath(planPath)
	if err != nil {
		return planflow.Card{}, err
	}
	info, err := ws.Host().Stat(abs)
	if err != nil || info.IsDir() {
		return planflow.Card{}, fmt.Errorf("plan file %s not found", rel)
	}
	cards := PresentedPlansFromHistory(h.app.runner.History())
	for i := len(cards) - 1; i >= 0; i-- {
		if cards[i].Path == rel && cards[i].Title != "" {
			return cards[i], nil
		}
	}
	title := ""
	if content, _, readErr := ws.ReadFileCapped(abs, tools.PlanTitleScanBytes); readErr == nil {
		title = planflow.ExtractTitleFromMarkdown(content, rel)
	} else {
		title = planflow.ExtractTitleFromMarkdown("", rel)
	}
	return planflow.Normalize(planflow.Card{Path: rel, Title: title})
}

// ExportATIF implements slash.Hooks.
func (h *appHooks) ExportATIF(outPath string) (string, error) {
	if h.app == nil || h.app.runner == nil {
		return "", fmt.Errorf("runner not available")
	}
	sessID := h.app.runner.CurrentSessionID()
	root := h.app.runner.Workspace().Root()
	chatsDir, err := session.ChatsDir(root)
	if err != nil {
		return "", fmt.Errorf("resolve chats dir: %w", err)
	}
	sel := session.NewSelector(chatsDir, "")
	res, err := sel.ResolveSession(sessID)
	if err != nil {
		return "", fmt.Errorf("load session %s: %w", sessID, err)
	}
	rec := res.Record

	children, err := trajectory.IndexChildren(chatsDir, sessID)
	if err != nil {
		slog.Warn("export atif: could not index child sessions", "err", err)
	}

	traj, err := trajectory.FromSession(rec, children, trajectory.Options{
		RedactSecrets: true,
	})
	if err != nil {
		return "", fmt.Errorf("convert to atif: %w", err)
	}

	b, err := json.MarshalIndent(traj, "", "  ")
	if err != nil {
		return "", fmt.Errorf("marshal atif: %w", err)
	}

	if outPath == "" {
		outPath = filepath.Join(root, fmt.Sprintf("trajectory-%s.json", sessID))
	} else if !filepath.IsAbs(outPath) {
		outPath = filepath.Join(root, outPath)
	}

	if err := os.WriteFile(outPath, b, 0644); err != nil {
		return "", fmt.Errorf("write atif: %w", err)
	}
	return outPath, nil
}

// refreshStatusDetail recomputes the footer's system-prompt line from the live
// runner and effective settings so mode switches and prompt reloads never leave
// a stale persona label on screen.
func (a *App) refreshStatusDetail() {
	if a == nil {
		return
	}
	detail := systemPromptStatusDetail(a.runner, a.effectiveSettings())
	a.statusMu.Lock()
	a.status.Detail = detail
	a.statusMu.Unlock()
}

// systemPromptStatusDetail returns the human-readable system-prompt preset label
// for the footer (e.g. "Programmer (low context)").
func systemPromptStatusDetail(runner *Runner, settings *config.Settings) string {
	label := resolveSystemPromptLabel(runner, settings)
	return "System Prompt: " + label
}

// resolveSystemPromptLabel matches Runner.rebuildBasePrompt's tier order:
// active custom prompt (which yields to model/provider personality overrides)
// -> per-model override -> per-provider override -> sagittarius.systemPrompt ->
// built-in default (Programmer).
func resolveSystemPromptLabel(runner *Runner, settings *config.Settings) string {
	if settings == nil {
		return "Programmer"
	}
	providerID := settings.ActiveProvider()
	model := ""
	if runner != nil {
		model = runner.Model()
		if name := runner.ActiveCustomPrompt(); name != "" {
			return customPromptLabel(name)
		}
	} else if name := config.ResolveCustomPrompt(settings, providerID, model); name != "" {
		return customPromptLabel(name)
	}
	personality := config.ResolvePersonality(settings, providerID, model)
	variant := config.ResolveVariant(settings, providerID, model)
	if p, ok := config.PresetForPersonalityVariant(personality, variant); ok {
		return p.Label
	}
	return "Programmer"
}

// NextReasoningCycleStep computes the next reasoning effort level and human
// description for (providerID, model) against s without mutating s or persisting
// to disk, using the exact same cycle order as App.CycleReasoningEffort.
func NextReasoningCycleStep(s *config.Settings, providerID, model string) (level, desc string, err error) {
	providerID = config.NormalizeProviderID(providerID)
	model = strings.TrimSpace(model)
	if s == nil {
		return "", "", fmt.Errorf("settings not loaded")
	}
	if model == "" {
		return "", "", fmt.Errorf("no active model")
	}
	efforts, _, mandatory, known := config.ModelReasoningOptions(s, providerID, model)
	cycle := reasoningCycle(efforts, mandatory, known)
	if len(cycle) < 2 {
		return "", "", fmt.Errorf("%s has no reasoning levels to switch between", model)
	}
	current := currentModelReasoningPin(s, providerID, model)
	next := nextInCycle(cycle, current)

	preview := s
	if cloned, cErr := config.CloneSettings(s); cErr == nil && cloned != nil {
		if next == "" {
			_ = provider.ClearModelConfig(cloned, providerID, model, "reasoningEffort")
		} else {
			_ = provider.SetModelReasoningEffort(cloned, providerID, model, next)
		}
		preview = cloned
	}
	return next, describeReasoningStep(preview, providerID, model, next), nil
}

// ResolveSystemPromptPreview returns the effective system-prompt preset ID and
// footer detail string ("System Prompt: <label>") for (providerID, model)
// against s without requiring a live Runner rebuild.
func ResolveSystemPromptPreview(s *config.Settings, providerID, model string) (presetID, detail string) {
	if s == nil {
		return config.PersonalityProgrammer, "System Prompt: Programmer"
	}
	providerID = config.NormalizeProviderID(providerID)
	if providerID == "" {
		providerID = config.NormalizeProviderID(s.ActiveProvider())
	}
	model = strings.TrimSpace(model)
	presetID = config.EffectiveSystemPromptID(s, providerID, model)
	if name := config.ResolveCustomPrompt(s, providerID, model); name != "" {
		return presetID, "System Prompt: " + customPromptLabel(name)
	}
	personality := config.ResolvePersonality(s, providerID, model)
	variant := config.ResolveVariant(s, providerID, model)
	if p, ok := config.PresetForPersonalityVariant(personality, variant); ok {
		return presetID, "System Prompt: " + p.Label
	}
	return presetID, "System Prompt: Programmer"
}

// workspaceLeft returns a tilde-shortened workspace path for the footer's
// left column, or an empty string when the runner is unavailable.
func workspaceLeft(runner *Runner) string {
	if runner == nil {
		return ""
	}
	dir := runner.WorkDir()
	if dir == "" {
		return ""
	}
	home, err := os.UserHomeDir()
	if err == nil && home != "" {
		rel, relErr := filepath.Rel(home, dir)
		if relErr == nil && !strings.HasPrefix(rel, "..") {
			if rel == "." {
				return "~"
			}
			return "~" + string(filepath.Separator) + rel
		}
	}
	return dir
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

// SetGenerator replaces the content generator (used after provider changes)
// and clears any recorded provider-unavailable error.
func (r *Runner) SetGenerator(gen provider.ContentGenerator) {
	r.genMu.Lock()
	prev := r.gen
	r.gen = gen
	r.genErr = nil
	r.genMu.Unlock()
	if prev != nil && prev != gen {
		if chain, ok := prev.(interface{ ResetResponseChain() }); ok {
			chain.ResetResponseChain()
		}
	}
	if gen != nil && gen != prev {
		if chain, ok := gen.(interface{ ResetResponseChain() }); ok {
			chain.ResetResponseChain()
		}
	}
}

// SetModel updates the model used for generate requests directly.
func (r *Runner) SetModel(model string) {
	model = strings.TrimSpace(model)
	if model == "" {
		return
	}
	r.prefixDet.noteExpectedBreak("model-change")
	r.modelMu.Lock()
	changed := r.model != model
	r.model = model
	r.modelMu.Unlock()
	if changed {
		r.resetResponseChain()
	}
}

// PinModel locks the runner to an explicit model, bypassing mode routing.
func (r *Runner) PinModel(model string) {
	model = strings.TrimSpace(model)
	if model == "" {
		return
	}
	r.modelMu.Lock()
	r.modelPinned = true
	r.modelMu.Unlock()
	r.SetModel(model)
}

// SetRegistry replaces the tool registry and rebuilds the scheduler. Safe to
// call from a slash-command handler while a turn streams on another goroutine.
func (r *Runner) SetRegistry(registry *tools.Registry) {
	if registry == nil {
		return
	}

	registerGoalTools(r, registry)
	registerGrillTools(r, registry)
	registerPlanTools(r, registry)
	registerSubagentTools(r, registry, r.settingsSnapshot())
	registerWorkingMemoryTools(r, registry, r.settingsSnapshot())
	registerWaitUntilTool(r, registry)
	if !r.isolated {
		registry.Register(newSaveMemoryTool(r))
	}

	r.regMu.Lock()
	r.mergeSchedulerGrantsLocked()
	scheduler := tools.NewScheduler(
		registry,
		approvalToPolicy(r.ApprovalMode()),
		r.interactive,
		r.InteractionMode,
		r.workspace,
		r.schedulerOptions()...,
	)
	r.registry = registry
	r.scheduler = scheduler
	r.regMu.Unlock()

	// The base prompt's tool-derived flags (SymbolsEnabled, the available-tools
	// list) are computed from the registered tools, so a registry swap can make
	// them stale — e.g. NewRunner builds the prompt against a default registry
	// that always includes find_symbol, then main.go swaps in the real registry
	// which may exclude it when sagittarius.symbols.enabled is false. Recompose
	// the system prompt off the registry lock so it reflects the new registry.
	r.prefixDet.noteExpectedBreak("tools-change")
	r.rebuildSystem()
}

// Registry returns the active tool registry.
func (r *Runner) Registry() *tools.Registry {
	r.regMu.RLock()
	defer r.regMu.RUnlock()
	return r.registry
}

// ReloadSystemInstruction re-reads AGENTS.md memory and the selected custom
// prompt file, then recomposes the system prompt (personality or custom prompt
// + memory + mode suffix).
func (r *Runner) ReloadSystemInstruction() error {
	var memory string
	var files []string
	var err error
	if r.isolated {
		memory, files, err = DiscoverIsolatedSystemInstructionAndFilesWithHost(r.workDir, r.hostOrLocal())
	} else {
		memory, files, err = DiscoverSystemInstructionAndFilesWithHostAndDir(r.workDir, r.ProjectDirName(), r.hostOrLocal())
	}
	if err != nil {
		return err
	}
	r.prefixDet.noteExpectedBreak("memory-reload")
	r.modelMu.Lock()
	r.memory = memory
	r.loadedMemoryFiles = files
	r.systemDirty = false
	r.customPromptCached = false
	r.modelMu.Unlock()
	r.rebuildSystem()
	return nil
}
