package agent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/undeadindustries/sagittarius/internal/atmention"
	"github.com/undeadindustries/sagittarius/internal/bgproc"
	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/goal"
	"github.com/undeadindustries/sagittarius/internal/grill"
	"github.com/undeadindustries/sagittarius/internal/mcp"
	"github.com/undeadindustries/sagittarius/internal/modes"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/selfupdate"
	"github.com/undeadindustries/sagittarius/internal/slash"
	"github.com/undeadindustries/sagittarius/internal/storage"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/internal/ui"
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
	app.status.Right = statusRightLabelForRunner(cfg.Runner, cfg.ProviderLabel, cfg.Model, app.effectiveSettings())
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

// HandlePrompt implements ui.PromptApp for multimodal and origin-tagged turns.
func (a *App) HandlePrompt(ctx context.Context, prompt ui.Prompt) (<-chan ui.StreamEvent, error) {
	if prompt.Origin != "" {
		return a.runner.RunTurnParts(ctx, prompt)
	}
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

// statusRightLabelForRunner decorates providerModelLabel with an "Orchestrator · "
// prefix when multi-model auto-routing is actively governing the session.
func statusRightLabelForRunner(runner *Runner, providerDisplay, model string, s *config.Settings) string {
	base := providerModelLabel(providerDisplay, model)
	if base == "" || s == nil || (runner != nil && runner.ModelPinned()) || !config.OrchestratorActive(s.Sagittarius) {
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
		if g := a.runner.Goal(); g != nil && g.Status != goal.StatusComplete {
			cs.GoalActive = true
			cs.GoalSpecPath = g.SpecPath
			cs.GoalReason = formatGoalStatusReason(g)
			switch {
			case g.Status == goal.StatusInterviewing:
				cs.GoalStatusText = fmt.Sprintf("Goal interview (Q%d) — interviewing", g.QuestionCount)
			case len(g.Criteria) > 0:
				passed, total := g.CriteriaProgress()
				cs.GoalStatusText = fmt.Sprintf("Goal %d/%d (%d/%d✓) — %s", g.TurnCount, g.MaxTurns, passed, total, g.Status)
			default:
				cs.GoalStatusText = fmt.Sprintf("Goal %d/%d — %s", g.TurnCount, g.MaxTurns, g.Status)
			}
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

const maxGoalStatusReasonRunes = 800

// formatGoalStatusReason produces a concise human-readable reason for the
// active/paused goal badge (combining LastReason and Note when distinct) so
// Desktop and TUI clients can show why a goal paused or stalled even after
// reattach or tab switch.
func formatGoalStatusReason(g *goal.Goal) string {
	if g == nil {
		return ""
	}
	reason := strings.TrimSpace(g.LastReason)
	note := strings.TrimSpace(g.Note)
	var combined string
	switch {
	case reason != "" && note != "" && reason != note:
		combined = reason + "\n" + note
	case reason != "":
		combined = reason
	default:
		combined = note
	}
	runes := []rune(combined)
	if len(runes) > maxGoalStatusReasonRunes {
		return strings.TrimSpace(string(runes[:maxGoalStatusReasonRunes-1])) + "…"
	}
	return combined
}

// ChatSettingsSnapshot returns a sanitized deep copy of the active session's
// per-chat model and Orchestrator overrides, or nil when none are set.
func (a *App) ChatSettingsSnapshot() *config.Settings {
	if a == nil || a.runner == nil {
		return nil
	}
	return a.runner.ChatSettings()
}

// mergedSettings returns the merged (global+project+chat) view with any
// session-level CLI overrides (--isolated, --subagents) applied, without the
// temporary mode-provider override.
func (a *App) mergedSettings() *config.Settings {
	var s *config.Settings
	if a.docs != nil {
		s = a.docs.Merged()
	}
	if s == nil {
		s = a.deps.Settings
	}
	if chat := a.ChatSettingsSnapshot(); chat != nil {
		s = config.OverlaySettings(s, chat)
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

// persistScope routes a settings write to the chosen tier. Project writes run
// with the global custom provider definitions visible (provider helpers
// validate ids against them) but never saved into the project file: custom
// definitions carry connection details and stay global-only.
func (a *App) persistScope(scope config.SettingScope, fn func(*config.Settings) error) error {
	if scope == config.ScopeChat {
		return a.persistChat(fn)
	}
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

func (a *App) persistChat(fn func(*config.Settings) error) error {
	if a == nil || a.runner == nil {
		return fmt.Errorf("save chat settings: runner not available")
	}
	chat := a.runner.ChatSettings()
	if chat == nil {
		chat = &config.Settings{}
	}
	var global *config.Settings
	if a.docs != nil {
		global = a.docs.GlobalSnapshot()
	}
	if global == nil {
		global = a.deps.Settings
	}
	restore := lendCustomDefinitions(chat, global)
	err := fn(chat)
	restore()
	if err != nil {
		return err
	}
	return a.runner.SetChatSettings(chat, true)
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
	if runner != nil && runner.InteractionMode() == modes.ModeTeamLead {
		return "Team Lead"
	}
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
