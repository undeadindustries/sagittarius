package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/agent"
	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/customprompt"
	"github.com/undeadindustries/sagittarius/internal/modes"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/ui/modesdialog"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

type pendingKind int

const (
	pendingKindMode pendingKind = iota + 1
	pendingKindModel
	pendingKindPrompt
	pendingKindModelSetting
	pendingKindModeRoute
	pendingKindOrchestrator
)

// pendingDefaultReasoningSentinel marks a staged reasoning-effort reset in
// PendingConfig.ReasoningEffort so json:",omitempty" preserves the explicit
// staged clear on the wire (clients normalize "default" back to "").
const pendingDefaultReasoningSentinel = "default"

// pendingEntry represents one validated next-turn configuration mutation
// staged while an active turn is streaming.
type pendingEntry struct {
	kind       pendingKind
	mode       modes.Mode
	providerID string
	model      string
	scope      config.SettingScope
	presetID   string
	key        string
	value      string
	clear      bool
	target     string // "modes" | "subagents"
	slot       string
	resetAll   bool
	enabled    bool
}

func (e pendingEntry) slotKey() string {
	switch e.kind {
	case pendingKindMode:
		return "mode"
	case pendingKindModel:
		return fmt.Sprintf("model:%s", e.scope.String())
	case pendingKindPrompt:
		return fmt.Sprintf("prompt:%s", e.scope.String())
	case pendingKindModelSetting:
		return fmt.Sprintf(
			"modelSetting:%s:%s:%s:%s",
			config.NormalizeProviderID(e.providerID),
			strings.TrimSpace(e.model),
			strings.TrimSpace(e.key),
			e.scope.String(),
		)
	case pendingKindModeRoute:
		if e.target == "orchestrator" {
			return fmt.Sprintf("orchestrator:%s", e.scope.String())
		}
		if e.resetAll {
			return fmt.Sprintf("modeRoute:%s:*:%s", e.target, e.scope.String())
		}
		return fmt.Sprintf("modeRoute:%s:%s:%s", e.target, e.slot, e.scope.String())
	case pendingKindOrchestrator:
		return fmt.Sprintf("orchestrator:%s", e.scope.String())
	default:
		return ""
	}
}

// stagePending coalesces entry into ms.pending (last-write-wins per logical
// slot, moving the updated slot to the tail so chronological order across
// distinct slots is preserved). Safe for concurrent calls; acquires ms.mu.
func (ms *managedSession) stagePending(entry pendingEntry) {
	key := entry.slotKey()
	ms.mu.Lock()
	defer ms.mu.Unlock()

	if entry.kind == pendingKindModeRoute && entry.resetAll {
		ms.pending = slices.DeleteFunc(ms.pending, func(cur pendingEntry) bool {
			return cur.kind == pendingKindModeRoute &&
				cur.target == entry.target &&
				cur.scope == entry.scope
		})
	} else {
		ms.pending = slices.DeleteFunc(ms.pending, func(cur pendingEntry) bool {
			return cur.slotKey() == key
		})
	}
	ms.pending = append(ms.pending, entry)
}

// takePending atomically drains and returns all staged next-turn entries.
func (ms *managedSession) takePending() []pendingEntry {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	if len(ms.pending) == 0 {
		return nil
	}
	out := ms.pending
	ms.pending = nil
	return out
}

// clonePending returns a snapshot copy of staged next-turn entries under ms.mu.
func (ms *managedSession) clonePending() []pendingEntry {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	if len(ms.pending) == 0 {
		return nil
	}
	return slices.Clone(ms.pending)
}

// hasPending reports whether any next-turn configuration mutation is currently
// staged. Safe for concurrent calls; acquires ms.mu.
func (ms *managedSession) hasPending() bool {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	return len(ms.pending) > 0
}

// flushPendingAtGoalBoundary applies any staged next-turn settings between
// autonomous /goal turns (before evaluation and before the next worker turn)
// so mid-goal Orchestrator, subagent, evaluator, or model edits take effect
// without waiting for the entire multi-turn goal to stop.
func (ms *managedSession) flushPendingAtGoalBoundary(ctx context.Context) {
	if ms == nil || !ms.hasPending() {
		return
	}
	ms.opMu.Lock()
	ms.mu.Lock()
	open := !ms.closed && ms.ctx.Err() == nil
	ms.mu.Unlock()
	if !open {
		ms.opMu.Unlock()
		return
	}
	ms.applyPendingNextTurnLocked(ctx)
	ms.opMu.Unlock()
	ms.emitCurrentStatus()
}

// applyPendingNextTurnLocked drains ms.pending and applies every staged entry
// in chronological order against ms.app. Caller must hold ms.opMu.
func (ms *managedSession) applyPendingNextTurnLocked(ctx context.Context) {
	entries := ms.takePending()
	ms.applyPendingEntriesLocked(ctx, entries)
}

// applyPendingEntriesLocked executes a drained slice of staged next-turn
// entries in order. Caller must hold ms.opMu. Any unexpected failure on an
// individual entry is logged and emitted as EventError without aborting the
// remaining entries.
func (ms *managedSession) applyPendingEntriesLocked(ctx context.Context, entries []pendingEntry) {
	if len(entries) == 0 || ms == nil || ms.app == nil {
		return
	}
	for _, e := range entries {
		switch e.kind {
		case pendingKindMode:
			if _, err := ms.app.SetInteractionMode(ctx, e.mode); err != nil {
				ms.emitPendingApplyError("mode", err)
				continue
			}
			if h := ms.app.SlashHooks(); h != nil {
				if (e.mode == modes.ModeAgent || e.mode == modes.ModeDebug) && h.ReadOnlyActive() {
					if rErr := h.SetReadOnly(false); rErr != nil {
						ms.emitPendingApplyError("lift read-only posture", rErr)
					}
				}
				if notice := strings.TrimSpace(h.ContextFitNotice()); notice != "" {
					ms.emit(protocol.Event{Type: protocol.EventInfo, Text: notice + "\n"})
				}
			}

		case pendingKindModel:
			deps := ms.app.ModelPickDialogDeps()
			if err := deps.SelectCurrentModel(ctx, e.providerID, e.model, e.scope); err != nil {
				ms.emitPendingApplyError("model selection", err)
				continue
			}
			if notice := strings.TrimSpace(deps.ContextFitNotice()); notice != "" {
				ms.emit(protocol.Event{Type: protocol.EventInfo, Text: notice + "\n"})
			}

		case pendingKindOrchestrator:
			if _, err := ms.app.SetOrchestratorEnabled(ctx, e.enabled, e.scope); err != nil {
				ms.emitPendingApplyError("orchestrator routing", err)
				continue
			}
			if deps := ms.app.ModelPickDialogDeps(); deps != nil {
				if notice := strings.TrimSpace(deps.ContextFitNotice()); notice != "" {
					ms.emit(protocol.Event{Type: protocol.EventInfo, Text: notice + "\n"})
				}
			}

		case pendingKindModelSetting:
			deps := ms.app.ModelsDialogDeps()
			var err error
			if e.clear {
				err = deps.ClearModelSetting(ctx, e.providerID, e.model, e.key, e.scope)
			} else {
				err = deps.SetModelSetting(ctx, e.providerID, e.model, e.key, e.value, e.scope)
			}
			if err != nil {
				ms.emitPendingApplyError("model setting", err)
			}

		case pendingKindPrompt:
			deps := ms.app.SystemPromptDialogDeps()
			info, err := deps.ApplyPreset(ctx, e.presetID, e.scope)
			if err != nil {
				ms.emitPendingApplyError("system prompt", err)
				continue
			}
			if idx := strings.Index(info, "\nNote:"); idx >= 0 {
				if note := strings.TrimSpace(info[idx+1:]); note != "" {
					ms.emit(protocol.Event{Type: protocol.EventInfo, Text: note + "\n"})
				}
			}

		case pendingKindModeRoute:
			if e.target == "subagents_enabled" {
				var val *bool
				if !e.clear {
					v := e.enabled
					val = &v
				}
				if err := ms.app.SetSubagentEnabled(ctx, config.SubagentClass(e.slot), val, e.scope); err != nil {
					ms.emitPendingApplyError("subagent enablement", err)
				}
				continue
			}
			if e.target == "orchestrator" && e.clear {
				if _, err := ms.app.ClearOrchestratorOverride(ctx, e.scope); err != nil {
					ms.emitPendingApplyError("orchestrator override", err)
				}
				continue
			}
			deps := ms.app.ModesDialogDeps()
			if e.target == "subagents" {
				deps = ms.app.SubagentsDialogDeps()
			}
			var err error
			switch {
			case e.resetAll:
				r, ok := deps.(modesdialog.Resetter)
				if !ok {
					err = fmt.Errorf("resetAll is not supported for target %q", e.target)
				} else {
					_, err = r.ResetAllOverrides(ctx, e.scope)
				}
			case e.clear:
				err = deps.ClearModeOverride(ctx, e.slot, e.scope)
			default:
				err = deps.SetModeOverride(ctx, e.slot, e.providerID, e.model, e.scope)
			}
			if err != nil {
				ms.emitPendingApplyError("mode routing", err)
			}
		}
	}
}

func (ms *managedSession) emitPendingApplyError(what string, err error) {
	if ms.logger != nil {
		ms.logger.Warn("failed to apply staged next-turn setting",
			slog.String("kind", what),
			slog.Any("error", err),
		)
	}
	ms.emit(protocol.Event{
		Type:    protocol.EventError,
		Text:    fmt.Sprintf("apply queued %s: %v", what, err),
		IsError: true,
	})
}

type nextTurnSimulation struct {
	entries         []pendingEntry
	simGlobal       *config.Settings
	simProject      *config.Settings
	simChat         *config.Settings
	merged          *config.Settings
	effective       *config.Settings
	mode            modes.Mode
	providerID      string
	model           string
	hasMode         bool
	hasModel        bool
	hasPrompt       bool
	hasOrchestrator bool
	hasTargetEffort bool
}

// simulateNextTurn replays any staged entries onto cloned settings documents so
// statusSnapshot and mid-turn reasoning/cycle observe the exact state that will
// take effect once the active turn finishes, without mutating live settings.
func (ms *managedSession) simulateNextTurn() nextTurnSimulation {
	entries := ms.clonePending()

	var docs *config.Documents
	if ms != nil && ms.eng != nil {
		docs = ms.eng.Docs
	}
	var simGlobal, simProject, simChat *config.Settings
	if docs != nil {
		simGlobal, _ = config.CloneSettings(docs.GlobalSnapshot())
		if docs.ProjectAvailable() {
			simProject, _ = config.CloneSettings(docs.ProjectSnapshot())
		}
	}
	if ms != nil && ms.app != nil {
		simChat = ms.app.ChatSettingsSnapshot()
	}
	if simGlobal == nil {
		if ms != nil && ms.app != nil && ms.app.SlashHooks() != nil {
			simGlobal, _ = config.CloneSettings(ms.app.SlashHooks().EffectiveSettings())
		}
		if simGlobal == nil {
			simGlobal = &config.Settings{}
		}
	}

	mergedView := func() *config.Settings {
		base := docs.PreviewMerged(simGlobal, simProject)
		if simChat != nil {
			return config.OverlaySettings(base, simChat)
		}
		return base
	}

	liveMode := modes.ModeAgent
	liveProvID := ""
	liveModel := ""
	simPinned := false
	if ms != nil && ms.eng != nil && ms.eng.Runner != nil {
		liveMode = ms.eng.Runner.InteractionMode()
		liveProvID = config.NormalizeProviderID(ms.eng.Runner.ActiveProviderID())
		liveModel = strings.TrimSpace(ms.eng.Runner.Model())
		simPinned = ms.eng.Runner.ModelPinned()
	}

	simMode := liveMode
	simBaseProv := config.NormalizeProviderID(ms.app.BaseProviderID())
	if simBaseProv == "" {
		simBaseProv = liveProvID
	}
	simRuntimeProv := config.NormalizeProviderID(ms.app.RuntimeProviderID())

	withTargetDoc := func(scope config.SettingScope, fn func(*config.Settings)) {
		if scope == config.ScopeChat {
			if simChat == nil {
				simChat = &config.Settings{}
			}
			restore := lendCustomDefsPreview(simChat, simGlobal)
			fn(simChat)
			restore()
			simChat = config.SanitizeChatSettings(simChat)
			return
		}
		if scope == config.ScopeProject && docs != nil && docs.ProjectAvailable() {
			if simProject == nil {
				simProject = &config.Settings{}
			}
			restore := lendCustomDefsPreview(simProject, simGlobal)
			defer restore()
			fn(simProject)
			return
		}
		fn(simGlobal)
	}

	updateModeRuntimeProvider := func(targetMode modes.Mode) {
		if simPinned {
			return
		}
		m := mergedView()
		var sag *config.SagittariusSettings
		if m != nil {
			sag = m.Sagittarius
		}
		modeProv, _ := modes.ResolveModeOverride(targetMode, sag)
		modeProv = config.NormalizeProviderID(modeProv)
		target := modeProv
		if target == "" {
			target = simBaseProv
		}
		if target != "" && target != simBaseProv {
			simRuntimeProv = target
		} else {
			simRuntimeProv = ""
		}
	}

	var hasMode, hasModel, hasPrompt, hasOrchestrator bool
	for _, e := range entries {
		switch e.kind {
		case pendingKindMode:
			hasMode = true
			simMode = e.mode
			updateModeRuntimeProvider(simMode)

		case pendingKindModel:
			hasModel = true
			writeFn := func(s *config.Settings) {
				if e.model != "" {
					_ = provider.WriteActiveModel(s, e.providerID, e.model)
					return
				}
				_ = provider.SetActiveProvider(s, e.providerID)
			}
			if e.scope == config.ScopeGlobal && simProject != nil {
				projOwnsActive := simProject.Providers != nil && strings.TrimSpace(simProject.Providers.Active) != ""
				projOwnsMod := simProjectOwnsModel(simProject, e.providerID)
				switch {
				case projOwnsActive:
					withTargetDoc(config.ScopeProject, writeFn)
				case projOwnsMod && e.model != "":
					withTargetDoc(config.ScopeGlobal, func(s *config.Settings) {
						_ = provider.SetActiveProvider(s, e.providerID)
					})
					withTargetDoc(config.ScopeProject, func(s *config.Settings) {
						_ = provider.SetProviderModel(s, e.providerID, e.model)
					})
				default:
					withTargetDoc(e.scope, writeFn)
				}
			} else {
				withTargetDoc(e.scope, writeFn)
			}
			if e.scope != config.ScopeChat && simChat != nil {
				withTargetDoc(config.ScopeChat, func(s *config.Settings) {
					config.ClearChatActiveModelPin(s, e.providerID)
				})
			}
			if m := mergedView(); m != nil && config.OrchestratorActive(m.Sagittarius) {
				targetScope := e.scope
				if e.scope == config.ScopeGlobal && simProject != nil && simProject.Sagittarius != nil &&
					simProject.Sagittarius.Orchestrator != nil && simProject.Sagittarius.Orchestrator.Enabled != nil {
					targetScope = config.ScopeProject
				}
				if targetScope != config.ScopeChat && simChat != nil {
					withTargetDoc(config.ScopeChat, func(s *config.Settings) {
						config.ClearOrchestratorEnabled(s)
					})
				}
				withTargetDoc(targetScope, func(s *config.Settings) {
					config.SetOrchestratorEnabled(s, false)
				})
			}
			simBaseProv = config.NormalizeProviderID(e.providerID)
			simRuntimeProv = ""
			if e.model != "" || (liveProvID != "" && liveProvID != simBaseProv) {
				simPinned = false
			}

		case pendingKindOrchestrator:
			hasOrchestrator = true
			targetScope := e.scope
			if e.scope == config.ScopeGlobal && simProject != nil && simProject.Sagittarius != nil &&
				simProject.Sagittarius.Orchestrator != nil && simProject.Sagittarius.Orchestrator.Enabled != nil {
				targetScope = config.ScopeProject
			}
			if targetScope != config.ScopeChat && simChat != nil {
				withTargetDoc(config.ScopeChat, func(s *config.Settings) {
					config.ClearOrchestratorEnabled(s)
				})
			}
			withTargetDoc(targetScope, func(s *config.Settings) {
				config.SetOrchestratorEnabled(s, e.enabled)
			})
			if e.enabled {
				simPinned = false
			}
			updateModeRuntimeProvider(simMode)

		case pendingKindModelSetting:
			withTargetDoc(e.scope, func(s *config.Settings) {
				if e.clear {
					_ = provider.ClearModelConfig(s, e.providerID, e.model, e.key)
				} else {
					_ = provider.SetModelConfig(s, e.providerID, e.model, e.key, e.value)
				}
			})

		case pendingKindPrompt:
			hasPrompt = true
			applySystemPromptPreview(withTargetDoc, e.presetID, e.scope)

		case pendingKindModeRoute:
			if e.target == "orchestrator" && e.clear {
				hasOrchestrator = true
				withTargetDoc(e.scope, func(s *config.Settings) {
					config.ClearOrchestratorEnabled(s)
				})
				updateModeRuntimeProvider(simMode)
				continue
			}
			if e.target == "subagents_enabled" {
				withTargetDoc(e.scope, func(s *config.Settings) {
					applySubagentEnabledPreview(s, config.SubagentClass(e.slot), e.clear, e.enabled)
				})
				continue
			}
			withTargetDoc(e.scope, func(s *config.Settings) {
				if e.target == "subagents" {
					switch {
					case e.resetAll:
						config.ResetSubagentOverrides(s)
					case e.clear:
						config.ClearSubagentOverride(s, e.slot)
					default:
						_ = config.SetSubagentOverride(s, e.slot, e.providerID, e.model)
					}
					return
				}
				switch {
				case e.resetAll:
					for _, name := range []string{"agent", "ask", "debug", "plan", "team-lead"} {
						config.ClearModeOverride(s, name)
					}
				case e.clear:
					config.ClearModeOverride(s, e.slot)
				default:
					_ = config.SetModeOverride(s, e.slot, e.providerID, e.model)
				}
			})
			if e.target != "subagents" && (e.resetAll || strings.EqualFold(e.slot, simMode.String())) {
				updateModeRuntimeProvider(simMode)
			}
		}
	}

	merged := mergedView()
	eff := merged
	if simRuntimeProv != "" {
		eff = provider.WithActiveProvider(eff, simRuntimeProv)
	}

	nextProvID := liveProvID
	nextModel := liveModel
	if !simPinned && eff != nil {
		nextProvID = config.NormalizeProviderID(eff.ActiveProvider())
		providerDefault := ""
		if nextProvID != "" {
			if ep, err := provider.ResolveEndpointForProvider(eff, nextProvID); err == nil {
				providerDefault = strings.TrimSpace(ep.Model)
			}
		}
		var sag *config.SagittariusSettings
		if eff != nil {
			sag = eff.Sagittarius
		}
		nextModel = strings.TrimSpace(modes.ResolveModel(simMode, sag, nextProvID, providerDefault))
	}

	hasTargetEffort := false
	for _, e := range entries {
		if e.kind == pendingKindModelSetting &&
			strings.TrimSpace(e.key) == "reasoningEffort" &&
			config.NormalizeProviderID(e.providerID) == nextProvID &&
			strings.TrimSpace(e.model) == nextModel {
			hasTargetEffort = true
			break
		}
	}

	return nextTurnSimulation{
		entries:         entries,
		simGlobal:       simGlobal,
		simProject:      simProject,
		simChat:         simChat,
		merged:          merged,
		effective:       eff,
		mode:            simMode,
		providerID:      nextProvID,
		model:           nextModel,
		hasMode:         hasMode,
		hasModel:        hasModel,
		hasPrompt:       hasPrompt,
		hasOrchestrator: hasOrchestrator,
		hasTargetEffort: hasTargetEffort,
	}
}

func applySubagentEnabledPreview(s *config.Settings, class config.SubagentClass, clearVal, enabled bool) {
	if s == nil {
		return
	}
	if s.Sagittarius == nil {
		if clearVal {
			return
		}
		s.Sagittarius = &config.SagittariusSettings{}
	}
	if s.Sagittarius.Subagents == nil {
		if clearVal {
			return
		}
		s.Sagittarius.Subagents = &config.SagittariusSubagents{}
	}
	setSlot := func(slot **config.SagittariusSubagentClass) {
		if clearVal {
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
		v := enabled
		(*slot).Enabled = &v
	}
	switch class {
	case config.SubagentResearch:
		setSlot(&s.Sagittarius.Subagents.Research)
	case config.SubagentCoding:
		setSlot(&s.Sagittarius.Subagents.Coding)
	case config.SubagentReviewer:
		setSlot(&s.Sagittarius.Subagents.Reviewer)
	}
}

func pendingModeRouteAffected(entries []pendingEntry, target, slot string) bool {
	normSlot := strings.ToLower(strings.TrimSpace(slot))
	for _, e := range entries {
		if e.kind != pendingKindModeRoute || e.target != target {
			continue
		}
		if e.resetAll || strings.ToLower(strings.TrimSpace(e.slot)) == normSlot {
			return true
		}
	}
	return false
}

func pendingModelSettingAffected(entries []pendingEntry, providerID, model string) bool {
	normProv := config.NormalizeProviderID(providerID)
	normModel := strings.TrimSpace(model)
	for _, e := range entries {
		if e.kind != pendingKindModelSetting {
			continue
		}
		if config.NormalizeProviderID(e.providerID) == normProv && strings.TrimSpace(e.model) == normModel {
			return true
		}
	}
	return false
}

func (ms *managedSession) computePendingConfig(liveProvID, liveModel, liveDetail string) *protocol.PendingConfig {
	ms.mu.Lock()
	empty := len(ms.pending) == 0
	ms.mu.Unlock()
	if empty {
		return nil
	}

	sim := ms.simulateNextTurn()
	if len(sim.entries) == 0 {
		return nil
	}

	pc := &protocol.PendingConfig{}
	if sim.hasMode {
		pc.Mode = sim.mode.String()
	}

	modelChanged := sim.providerID != "" && sim.model != "" &&
		(sim.providerID != config.NormalizeProviderID(liveProvID) || sim.model != strings.TrimSpace(liveModel))
	if sim.hasModel || modelChanged {
		pc.Provider = config.ProviderDisplayID(sim.providerID)
		pc.Model = sim.model
	}

	nextEffort := ""
	if sim.effective != nil && sim.model != "" {
		if res := config.ResolveReasoningRequest(sim.effective, sim.providerID, sim.model, ""); res != nil {
			nextEffort = strings.TrimSpace(res.Effort)
		}
	}
	if sim.hasTargetEffort {
		if nextEffort == "" {
			pc.ReasoningEffort = pendingDefaultReasoningSentinel
		} else {
			pc.ReasoningEffort = nextEffort
		}
	} else if pc.Model != "" && nextEffort != "" {
		pc.ReasoningEffort = nextEffort
	}

	nextPromptID, nextPromptDetail := agent.ResolveSystemPromptPreviewForMode(sim.effective, sim.mode, sim.providerID, sim.model)
	if (sim.hasPrompt && sim.mode != modes.ModeTeamLead) || (nextPromptDetail != "" && nextPromptDetail != liveDetail) {
		pc.SystemPromptID = nextPromptID
		pc.SystemPromptDetail = nextPromptDetail
	}

	liveOrch, _, _, _ := ms.app.OrchestratorStatus()
	nextOrch := false
	if sim.effective != nil {
		nextOrch = config.OrchestratorActive(sim.effective.Sagittarius)
	}
	if sim.hasOrchestrator || nextOrch != liveOrch {
		pc.Orchestrator = new(nextOrch)
	}

	return pc
}

func simProjectOwnsModel(project *config.Settings, providerID string) bool {
	if project == nil || project.Providers == nil {
		return false
	}
	norm := config.NormalizeProviderID(providerID)
	if config.NormalizeProviderID(project.Providers.Active) == norm {
		return true
	}
	inst := provider.InstanceConfig(project, norm)
	return inst != nil && (inst.Model != "" || len(inst.ActiveModels) > 0)
}

func lendCustomDefsPreview(project, global *config.Settings) func() {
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
		if !hadProviders &&
			project.Providers.Active == "" &&
			project.Providers.OpenAI == nil &&
			project.Providers.GeminiAPIKey == nil &&
			project.Providers.OpenAIResponses == nil &&
			len(project.Providers.Extra) == 0 &&
			len(project.Providers.Custom) == 0 {
			project.Providers = nil
		}
	}
}

func applySystemPromptPreview(withDoc func(config.SettingScope, func(*config.Settings)), presetID string, scope config.SettingScope) {
	presetID = strings.TrimSpace(presetID)
	var selection config.SagittariusSystemPromptConfig
	clearing := presetID == ""
	if !clearing {
		if preset, ok := config.LookupPreset(presetID); ok {
			selection = config.SagittariusSystemPromptConfig{
				Personality: config.CanonicalPersonalityID(preset.Personality),
				Variant:     config.CanonicalVariant(preset.Variant),
			}
		} else {
			selection = config.SagittariusSystemPromptConfig{Custom: presetID}
		}
	}
	withDoc(scope, func(s *config.Settings) {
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
			return
		}
		if s.Sagittarius == nil {
			s.Sagittarius = &config.SagittariusSettings{}
		}
		sel := selection
		if prev := s.Sagittarius.SystemPrompt; prev != nil {
			sel.Extra = prev.Extra
		}
		s.Sagittarius.SystemPrompt = &sel
	})
}

// validatePresetID validates a built-in preset ID or custom system prompt name
// upfront before acquiring session locks or staging a next-turn change. An
// empty presetID is valid and means reset/clear in the target scope.
func validatePresetID(deps interface{ LoadCustomPrompt(string) (string, error) }, raw string) (string, error) {
	presetID := strings.TrimSpace(raw)
	if presetID == "" {
		return "", nil
	}
	if _, ok := config.LookupPreset(presetID); ok {
		return presetID, nil
	}
	name, err := customprompt.NormalizeName(presetID)
	if err != nil {
		return "", &jsonrpc.RPCError{
			Code:    jsonrpc.ErrInvalidParams,
			Message: fmt.Sprintf("unknown system prompt %q: not a built-in preset or a valid custom prompt name", presetID),
		}
	}
	if _, err := deps.LoadCustomPrompt(name); err != nil {
		if errors.Is(err, customprompt.ErrNotFound) {
			return "", &jsonrpc.RPCError{
				Code:    jsonrpc.ErrInvalidParams,
				Message: fmt.Sprintf("unknown system prompt %q: no built-in preset or saved custom prompt has that name", presetID),
			}
		}
		return "", err
	}
	return name, nil
}

// validateModelSettingParams validates a models/setting request upfront against
// the session's effective settings without mutating live documents.
func validateModelSettingParams(eff *config.Settings, in protocol.ModelsSettingParams) (providerID, model, key string, err error) {
	providerID = config.NormalizeProviderID(in.ProviderID)
	model = strings.TrimSpace(in.Model)
	key = strings.TrimSpace(in.Key)
	if providerID == "" || model == "" || key == "" {
		return "", "", "", &jsonrpc.RPCError{
			Code:    jsonrpc.ErrInvalidParams,
			Message: "set model config: provider, model, and key are required",
		}
	}
	scratch, cErr := config.CloneSettings(eff)
	if cErr != nil || scratch == nil {
		scratch = &config.Settings{}
	}
	if in.Clear {
		switch key {
		case "temperature", "contextLimit", "reasoningEffort", "showThinking",
			"reasoningHistory", "thinkingBudgetTokens", "hardThinkingBudget":
		default:
			return "", "", "", &jsonrpc.RPCError{
				Code:    jsonrpc.ErrInvalidParams,
				Message: fmt.Sprintf("clear model config: unsupported key %q", key),
			}
		}
		if err := provider.ClearModelConfig(scratch, providerID, model, key); err != nil {
			return "", "", "", &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
		}
		return providerID, model, key, nil
	}
	if err := provider.SetModelConfig(scratch, providerID, model, key, in.Value); err != nil {
		return "", "", "", &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	return providerID, model, key, nil
}

// validateModesSetParams validates target, slot, and (provider, model) upfront
// for modes/set before applying or staging.
func validateModesSetParams(eff *config.Settings, in protocol.ModesSetParams) (target, slot, providerID, model string, clearSlot bool, err error) {
	rawTarget := strings.ToLower(strings.TrimSpace(in.Target))
	switch rawTarget {
	case "", "modes":
		target = "modes"
	case "subagents":
		target = "subagents"
	case "subagents_enabled":
		target = "subagents_enabled"
	case "orchestrator":
		target = "orchestrator"
	default:
		return "", "", "", "", false, &jsonrpc.RPCError{
			Code:    jsonrpc.ErrInvalidParams,
			Message: fmt.Sprintf("unknown modes/set target %q (expected \"modes\", \"subagents\", \"subagents_enabled\", or \"orchestrator\")", in.Target),
		}
	}

	if target == "orchestrator" {
		if !in.Clear {
			return "", "", "", "", false, &jsonrpc.RPCError{
				Code:    jsonrpc.ErrInvalidParams,
				Message: "modes/set target \"orchestrator\" requires clear=true (use models/select to enable/disable)",
			}
		}
		return target, "", "", "", true, nil
	}

	if target == "subagents_enabled" {
		slot = strings.ToLower(strings.TrimSpace(in.Slot))
		switch config.SubagentClass(slot) {
		case config.SubagentResearch, config.SubagentCoding, config.SubagentReviewer:
		default:
			return "", "", "", "", false, &jsonrpc.RPCError{
				Code:    jsonrpc.ErrInvalidParams,
				Message: fmt.Sprintf("unknown subagent class %q (expected research, coding, reviewer)", in.Slot),
			}
		}
		if !in.Clear && in.Enabled == nil {
			return "", "", "", "", false, &jsonrpc.RPCError{
				Code:    jsonrpc.ErrInvalidParams,
				Message: "modes/set target \"subagents_enabled\" requires enabled or clear=true",
			}
		}
		return target, slot, "", "", in.Clear, nil
	}

	if in.ResetAll {
		return target, "", "", "", false, nil
	}

	slot = strings.ToLower(strings.TrimSpace(in.Slot))
	if target == "modes" {
		if _, mErr := modes.ParseMode(slot); mErr != nil {
			return "", "", "", "", false, &jsonrpc.RPCError{
				Code:    jsonrpc.ErrInvalidParams,
				Message: fmt.Sprintf("unknown mode %q (expected agent, plan, ask, debug, team-lead)", in.Slot),
			}
		}
	} else if !config.ValidSubagentSlot(slot) {
		return "", "", "", "", false, &jsonrpc.RPCError{
			Code:    jsonrpc.ErrInvalidParams,
			Message: fmt.Sprintf("unknown subagent slot %q (expected default, research, coding, reviewer, utility)", in.Slot),
		}
	}

	clearSlot = in.Clear || (strings.TrimSpace(in.ProviderID) == "" && strings.TrimSpace(in.Model) == "")
	if clearSlot {
		return target, slot, "", "", true, nil
	}

	candProv := in.ProviderID
	if strings.TrimSpace(candProv) == "" && eff != nil {
		candProv = eff.ActiveProvider()
	}
	normProv, normModel, vErr := provider.ValidateModelSelection(eff, candProv, in.Model)
	if vErr != nil {
		return "", "", "", "", false, &jsonrpc.RPCError{
			Code:    jsonrpc.ErrInvalidParams,
			Message: vErr.Error(),
		}
	}
	return target, slot, normProv, normModel, false, nil
}

// parseMidTurnModeSwitch checks whether an ops/invoke call is a pure mode-switch
// command (/mode <m>, /mode set <m>, or top-level /agent, /plan, /ask, /debug).
// When isModeSwitch is true, err is non-nil if the mode name or argument syntax
// is invalid so invalid mid-turn mode commands fail synchronously.
func parseMidTurnModeSwitch(path []string, args string) (target modes.Mode, isModeSwitch bool, err error) {
	if len(path) == 0 {
		return modes.ModeAgent, false, nil
	}
	root := strings.ToLower(strings.TrimSpace(path[0]))
	switch root {
	case "agent", "plan", "ask", "debug", "team-lead", "lead":
		if len(path) > 1 || strings.TrimSpace(args) != "" {
			return modes.ModeAgent, true, &jsonrpc.RPCError{
				Code:    jsonrpc.ErrInvalidParams,
				Message: "Usage: /" + root,
			}
		}
		m, pErr := modes.ParseMode(root)
		if pErr != nil {
			return modes.ModeAgent, true, &jsonrpc.RPCError{
				Code:    jsonrpc.ErrInvalidParams,
				Message: pErr.Error(),
			}
		}
		return m, true, nil

	case "mode":
		var tokens []string
		for _, seg := range path[1:] {
			if t := strings.TrimSpace(seg); t != "" {
				tokens = append(tokens, t)
			}
		}
		tokens = append(tokens, strings.Fields(args)...)
		if len(tokens) == 0 {
			return modes.ModeAgent, false, nil
		}
		head := strings.ToLower(tokens[0])
		if head == "show" || head == "settings" {
			return modes.ModeAgent, false, nil
		}
		if head == "set" {
			if len(tokens) != 2 {
				return modes.ModeAgent, true, &jsonrpc.RPCError{
					Code:    jsonrpc.ErrInvalidParams,
					Message: "Usage: /mode set <agent|plan|ask|debug|team-lead>",
				}
			}
			m, pErr := modes.ParseMode(tokens[1])
			if pErr != nil {
				return modes.ModeAgent, true, &jsonrpc.RPCError{
					Code:    jsonrpc.ErrInvalidParams,
					Message: pErr.Error(),
				}
			}
			return m, true, nil
		}
		if len(tokens) > 1 {
			return modes.ModeAgent, true, &jsonrpc.RPCError{
				Code:    jsonrpc.ErrInvalidParams,
				Message: "Usage: /mode <agent|plan|ask|debug|team-lead>",
			}
		}
		m, pErr := modes.ParseMode(head)
		if pErr != nil {
			return modes.ModeAgent, true, &jsonrpc.RPCError{
				Code:    jsonrpc.ErrInvalidParams,
				Message: pErr.Error(),
			}
		}
		return m, true, nil

	default:
		return modes.ModeAgent, false, nil
	}
}

func (ms *managedSession) effectiveSettingsSnapshot() *config.Settings {
	if ms != nil && ms.app != nil {
		if h := ms.app.SlashHooks(); h != nil {
			if s := h.EffectiveSettings(); s != nil {
				return s
			}
		}
	}
	if ms != nil && ms.eng != nil && ms.eng.Docs != nil {
		return ms.eng.Docs.Merged()
	}
	return nil
}

// lockOpState waits for warmup, acquires ms.opMu, and returns whether the
// session is currently running an active turn (or an error if closed). On nil
// error, the caller owns ms.opMu and MUST call ms.opMu.Unlock().
func (ms *managedSession) lockOpState(ctx context.Context) (busy bool, err error) {
	waitCtx := ctx
	if waitCtx == nil {
		waitCtx = ms.ctx
	}
	if err := ms.waitWarmup(waitCtx); err != nil {
		return false, err
	}
	ms.opMu.Lock()
	ms.mu.Lock()
	closed := ms.closed
	busy = ms.activeTurnID != ""
	ms.mu.Unlock()
	if closed {
		ms.opMu.Unlock()
		return false, &jsonrpc.RPCError{Code: protocol.ErrCodeUnknownSession, Message: "session is closed"}
	}
	return busy, nil
}
