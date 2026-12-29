package agent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/modes"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/ui"
)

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
		resolvedModel, shadowNotice, switchErr := a.selectLiveModel(ctx, next.ProviderID, next.Model, config.ScopeChat, true)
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
		Right:     statusRightLabelForRunner(h.app.runner, label, resolvedModel, effectiveSettings),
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
	return a.ResolveAgentExecutionTargetFor(a.mergedSettings(), a.baseProvider())
}

// ResolveAgentExecutionTargetFor resolves the agent-mode execution target
// against an explicit merged settings snapshot and fallback base provider.
// Callers inspecting simulated next-turn settings pass the simulated snapshot
// so pending model and mode-route changes are reflected accurately.
func (a *App) ResolveAgentExecutionTargetFor(merged *config.Settings, baseProvider string) (providerID, model string, fromMode bool) {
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
		targetProvider = config.NormalizeProviderID(baseProvider)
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

// SwitchToAgentForPlan prepares the session to execute an approved plan.
// Non-Team-Lead sessions transition into ModeAgent; sessions already in
// ModeTeamLead stay in ModeTeamLead so adopted/created Team Members and
// workspace grants are never dropped. An optional session-ephemeral
// (providerID, model) override may be applied without mutating settings.json.
// It rejects providers whose client-side tools are disabled and returns a
// rollback function that restores the prior mode, provider, pin state, and
// ephemeral override if starting the execution turn fails.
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

	targetMode := modes.ModeAgent
	if prevMode == modes.ModeTeamLead {
		targetMode = modes.ModeTeamLead
	}

	if providerID == "" {
		if targetMode == modes.ModeAgent {
			targetProv, _, _ := a.ResolveAgentExecutionTarget()
			if targetProv != "" && !a.ProviderToolsEnabled(targetProv) {
				return nil, fmt.Errorf("%w: provider %q has client-side tools disabled; enable tools or choose another execution model", ErrPlanExecRejected, config.ProviderDisplayID(targetProv))
			}
			if prevMode != modes.ModeAgent {
				if _, err := a.SetInteractionMode(ctx, modes.ModeAgent); err != nil {
					return nil, fmt.Errorf("switch to agent mode: %w", err)
				}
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

	merged := a.mergedSettings()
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
	a.runner.SetInteractionMode(targetMode)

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
	if h.app.runner.IsLeasedMember() {
		title := "Team Lead"
		if tc := h.app.runner.TeamController(); tc != nil && tc.LeasedByTitle() != "" {
			title = tc.LeasedByTitle()
		}
		if mode == modes.ModeTeamLead {
			return "", fmt.Errorf("this chat is attached to Team Lead %q; click Detach from Team or run /team detach before switching to Team Lead mode", title)
		}
		if h.app.runner.IsLeadBusyForMember() {
			return "", fmt.Errorf("team lead %q is actively working — wait for it to pause or finish, or click Detach from Team first", title)
		}
	}
	return h.app.setInteractionModeInternal(ctx, mode)
}

// SetInteractionModeByLead switches mode on behalf of the daemon TeamCoordinator
// (allowing mode transitions on leased Team Members while keeping Orchestrator
// provider/model routing identical to human mode switches).
func (a *App) SetInteractionModeByLead(ctx context.Context, mode modes.Mode) (string, error) {
	if a == nil || a.runner == nil {
		return "", fmt.Errorf("runner not available")
	}
	return a.setInteractionModeInternal(ctx, mode)
}

func (a *App) setInteractionModeInternal(ctx context.Context, mode modes.Mode) (string, error) {
	if a == nil || a.runner == nil {
		return "", fmt.Errorf("runner not available")
	}
	prevMode := a.runner.InteractionMode()
	if prevMode == modes.ModeTeamLead && mode != modes.ModeTeamLead {
		if tc := a.runner.TeamController(); tc != nil {
			if err := tc.DeactivateLead(ctx); err != nil {
				return "", fmt.Errorf("deactivate team-lead mode: %w", err)
			}
		}
	}
	if mode == modes.ModeTeamLead {
		tc := a.runner.TeamController()
		if tc == nil {
			return "", ErrNoTeamController
		}
		if err := tc.EnsureInitialized(ctx); err != nil {
			return "", err
		}
	}
	h := &appHooks{app: a}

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
	h.app.status.Right = statusRightLabelForRunner(h.app.runner, h.app.providerDisplay, model, effSettings)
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
	modeNames := []string{"agent", "ask", "debug", "plan", "team-lead"}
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
	if a.runner == nil {
		return
	}
	currentMode := a.runner.InteractionMode()
	if strings.EqualFold(currentMode.String(), modifiedModeName) {
		_, _ = a.setInteractionModeInternal(ctx, currentMode)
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
		if err := a.persistScope(scope, func(s *config.Settings) error {
			config.ClearSubagentOverride(s, slot)
			return nil
		}); err != nil {
			return err
		}
		if a.runner != nil {
			if eff := a.effectiveSettings(); eff != nil {
				a.runner.SetSettings(eff)
			}
		}
		return nil
	}
	if err := a.persistScope(scope, func(s *config.Settings) error {
		return config.SetSubagentOverride(s, slot, providerID, model)
	}); err != nil {
		return err
	}
	if a.runner != nil {
		if eff := a.effectiveSettings(); eff != nil {
			a.runner.SetSettings(eff)
		}
	}
	return nil
}

func (a *App) resetSubagentOverrides(scope config.SettingScope) (string, error) {
	if a.docs == nil && scope != config.ScopeChat {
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
	if a.runner != nil {
		if eff := a.effectiveSettings(); eff != nil {
			a.runner.SetSettings(eff)
		}
	}
	return fmt.Sprintf("Subagent routing reset in %s settings (all slots use defaults).", scope), nil
}

func (h *appHooks) SubagentRoutingText() string {
	if h.app == nil {
		return "Subagent routing unavailable."
	}
	s := h.app.mergedSettings()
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

	// Clear any shadowing chat-level Orchestrator pin when the user explicitly
	// updates Project or Global scope from this chat so the change takes effect.
	if targetScope != config.ScopeChat {
		_ = a.persistChat(func(s *config.Settings) error {
			config.ClearOrchestratorEnabled(s)
			return nil
		})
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
	pinned := a.runner != nil && a.runner.ModelPinned()
	return !pinned && config.OrchestratorActive(sag),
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
	if targetScope != config.ScopeChat {
		_ = a.persistChat(func(s *config.Settings) error {
			config.ClearOrchestratorEnabled(s)
			return nil
		})
	}
	return a.persistScope(targetScope, func(s *config.Settings) error {
		config.SetOrchestratorEnabled(s, false)
		return nil
	})
}

// ClearOrchestratorOverride removes an explicit orchestrator.enabled pin from
// scope so this tier inherits from the lower tier (Chat -> Project -> Global).
func (a *App) ClearOrchestratorOverride(ctx context.Context, scope config.SettingScope) (string, error) {
	if scope == config.ScopeProject && (a.docs == nil || !a.docs.ProjectAvailable()) {
		return "", fmt.Errorf("save project settings: %w", config.ErrNoProjectScope)
	}
	if err := a.persistScope(scope, func(s *config.Settings) error {
		config.ClearOrchestratorEnabled(s)
		return nil
	}); err != nil {
		return "", err
	}
	if a.runner != nil {
		a.runner.SetAgentExecModelOverride("", "")
	}
	a.syncRuntimeProviderForMode()
	_, resolvedModel, err := a.deps.Hooks.RebuildRunner(ctx)
	if err != nil {
		return "", err
	}
	return resolvedModel, nil
}

// SetSubagentEnabled sets or clears the enablement boolean for a subagent class
// (research, coding, reviewer) in scope and rebuilds the runner catalog so
// task / code_task tool registration updates immediately. Passing enabled == nil
// clears the override in scope so it inherits from the lower tier.
func (a *App) SetSubagentEnabled(ctx context.Context, class config.SubagentClass, enabled *bool, scope config.SettingScope) error {
	if scope == config.ScopeProject && (a.docs == nil || !a.docs.ProjectAvailable()) {
		return fmt.Errorf("save project settings: %w", config.ErrNoProjectScope)
	}
	if err := a.persistScope(scope, func(s *config.Settings) error {
		if s.Sagittarius == nil {
			if enabled == nil {
				return nil
			}
			s.Sagittarius = &config.SagittariusSettings{}
		}
		if s.Sagittarius.Subagents == nil {
			if enabled == nil {
				return nil
			}
			s.Sagittarius.Subagents = &config.SagittariusSubagents{}
		}
		setClass := func(slot **config.SagittariusSubagentClass) {
			if enabled == nil {
				if *slot != nil {
					(*slot).Enabled = nil
					if (*slot).Provider == "" && (*slot).Model == "" {
						*slot = nil
					}
				}
				return
			}
			if *slot == nil {
				*slot = &config.SagittariusSubagentClass{}
			}
			v := *enabled
			(*slot).Enabled = &v
		}
		switch class {
		case config.SubagentResearch:
			setClass(&s.Sagittarius.Subagents.Research)
		case config.SubagentCoding:
			setClass(&s.Sagittarius.Subagents.Coding)
		case config.SubagentReviewer:
			setClass(&s.Sagittarius.Subagents.Reviewer)
		default:
			return fmt.Errorf("unknown subagent class %q", class)
		}
		return nil
	}); err != nil {
		return err
	}
	if a.deps.Hooks != nil {
		if _, _, err := a.deps.Hooks.RebuildRunner(ctx); err != nil {
			return err
		}
	}
	return nil
}

// SelectModelByLead updates a leased Team Member's per-chat provider/model on
// behalf of the daemon TeamCoordinator, pausing Orchestrator only when caller
// specifies pauseOrchestrator=true.
func (a *App) SelectModelByLead(ctx context.Context, providerID, model string, pauseOrchestrator bool) error {
	if a == nil || a.runner == nil {
		return fmt.Errorf("runner not available")
	}
	if strings.TrimSpace(model) == "" && strings.TrimSpace(providerID) != "" {
		if _, err := provider.ResolveEndpointForProvider(a.effectiveSettings(), config.NormalizeProviderID(providerID)); err != nil {
			return err
		}
	}
	_, _, err := a.selectLiveModel(ctx, providerID, model, config.ScopeChat, pauseOrchestrator)
	return err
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

	if scope != config.ScopeChat {
		// Clear any shadowing chat-level active model pin on this chat so a
		// Project or Global pick from the quick popover takes immediate effect.
		_ = a.persistChat(func(s *config.Settings) error {
			config.ClearChatActiveModelPin(s, providerID)
			return nil
		})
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

	if model != "" {
		if info, ok := lookupModelFacts(ctx, a.effectiveSettings(), providerID, model); ok {
			_ = a.persistGlobal(func(s *config.Settings) error {
				applyReasoningInfos(s, providerID, []string{model}, []provider.ModelInfo{info}, true)
				return nil
			})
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
