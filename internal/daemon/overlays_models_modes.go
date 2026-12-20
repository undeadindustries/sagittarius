package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/agent"
	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/ui/modesdialog"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

func (s *Server) handleModelsList(_ context.Context, raw json.RawMessage) (any, error) {
	var in protocol.SessionIDParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	ms.opMu.Lock()
	defer ms.opMu.Unlock()

	pickDeps := ms.app.ModelPickDialogDeps()
	cfgDeps := ms.app.ModelsDialogDeps()
	projAvail := pickDeps.ProjectAvailable()
	entries := pickDeps.AllActiveModels()

	items := make([]protocol.ActiveModelItem, 0, len(entries))
	for _, e := range entries {
		var projSettings map[string]string
		if projAvail {
			projSettings = cfgDeps.GetModelSettings(e.ProviderID, e.Model, config.ScopeProject)
		}
		efforts, defEffort, known := cfgDeps.ReasoningOptions(e.ProviderID, e.Model)
		items = append(items, protocol.ActiveModelItem{
			ProviderID:       e.ProviderID,
			DisplayID:        e.DisplayID,
			DisplayName:      e.DisplayName,
			Model:            e.Model,
			ToolsEnabled:     ms.app.ProviderToolsEnabled(e.ProviderID),
			SwitchWarning:    pickDeps.ModelSwitchWarning(e.ProviderID, e.Model),
			GlobalSettings:   cfgDeps.GetModelSettings(e.ProviderID, e.Model, config.ScopeGlobal),
			ProjectSettings:  projSettings,
			CapabilityHint:   cfgDeps.ReasoningCapabilityHint(e.ProviderID, e.Model),
			ReasoningEfforts: efforts,
			DefaultEffort:    defEffort,
			ReasoningKnown:   known,
		})
	}
	agentProv, agentModel, agentFromMode := ms.app.ResolveAgentExecutionTarget()
	orchActive, orchConfigured, orchSummary, _ := ms.app.OrchestratorStatus()
	return protocol.ModelsListResult{
		CurrentProviderID:      pickDeps.CurrentProviderID(),
		CurrentModel:           pickDeps.CurrentModel(),
		OrchestratorEnabled:    orchActive,
		OrchestratorConfigured: orchConfigured,
		OrchestratorSummary:    orchSummary,
		AgentTargetProviderID:  agentProv,
		AgentTargetModel:       agentModel,
		AgentTargetFromMode:    agentFromMode,
		ProjectAvailable:       projAvail,
		Models:                 items,
	}, nil
}

func (s *Server) handleModelsSelect(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.ModelsSelectParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	deps := ms.app.ModelPickDialogDeps()
	scope, err := resolveEffectiveScope(in.Scope, deps.ProjectAvailable())
	if err != nil {
		return nil, err
	}
	busy, err := ms.lockOpState(ctx)
	if err != nil {
		return nil, err
	}
	defer ms.opMu.Unlock()

	if in.Orchestrator != nil && strings.TrimSpace(in.ProviderID) == "" && strings.TrimSpace(in.Model) == "" {
		enabled := *in.Orchestrator
		if busy {
			ms.stagePending(pendingEntry{
				kind:    pendingKindOrchestrator,
				enabled: enabled,
				scope:   scope,
			})
			ms.emitCurrentStatus()
			return protocol.ModelsSelectResult{Deferred: true, Session: ms.Handle()}, nil
		}
		ms.applyPendingNextTurnLocked(ctx)
		if _, oErr := ms.app.SetOrchestratorEnabled(ctx, enabled, scope); oErr != nil {
			return nil, oErr
		}
		notice := deps.ContextFitNotice()
		ms.emitCurrentStatus()
		return protocol.ModelsSelectResult{Notice: notice, Session: ms.Handle()}, nil
	}

	if busy {
		normProv, normModel, vErr := provider.ValidateModelSelection(ms.effectiveSettingsSnapshot(), in.ProviderID, in.Model)
		if vErr != nil {
			return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: vErr.Error()}
		}
		ms.stagePending(pendingEntry{
			kind:       pendingKindModel,
			providerID: normProv,
			model:      normModel,
			scope:      scope,
		})
		ms.emitCurrentStatus()
		return protocol.ModelsSelectResult{Deferred: true, Session: ms.Handle()}, nil
	}

	ms.applyPendingNextTurnLocked(ctx)
	if sErr := deps.SelectCurrentModel(ctx, in.ProviderID, in.Model, scope); sErr != nil {
		return nil, sErr
	}
	notice := deps.ContextFitNotice()
	ms.emitCurrentStatus()
	return protocol.ModelsSelectResult{Notice: notice, Session: ms.Handle()}, nil
}

func (s *Server) handleModelsSetting(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.ModelsSettingParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	deps := ms.app.ModelsDialogDeps()
	scope := config.ScopeGlobal
	if strings.TrimSpace(in.Scope) != "" {
		var sErr error
		scope, sErr = resolveEffectiveScope(in.Scope, deps.ProjectAvailable())
		if sErr != nil {
			return nil, sErr
		}
	}
	busy, err := ms.lockOpState(ctx)
	if err != nil {
		return nil, err
	}
	defer ms.opMu.Unlock()

	if busy {
		normProv, normModel, normKey, vErr := validateModelSettingParams(ms.effectiveSettingsSnapshot(), in)
		if vErr != nil {
			return nil, vErr
		}
		ms.stagePending(pendingEntry{
			kind:       pendingKindModelSetting,
			providerID: normProv,
			model:      normModel,
			scope:      scope,
			key:        normKey,
			value:      strings.TrimSpace(in.Value),
			clear:      in.Clear,
		})
		ms.emitCurrentStatus()
		return protocol.OKResult{OK: true, Deferred: true}, nil
	}

	ms.applyPendingNextTurnLocked(ctx)
	if in.Clear {
		if err := deps.ClearModelSetting(ctx, in.ProviderID, in.Model, in.Key, scope); err != nil {
			return nil, err
		}
	} else {
		if err := deps.SetModelSetting(ctx, in.ProviderID, in.Model, in.Key, in.Value, scope); err != nil {
			return nil, err
		}
	}
	ms.emitCurrentStatus()
	return protocol.OKResult{OK: true}, nil
}

func (s *Server) handleReasoningCycle(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.SessionIDParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	busy, err := ms.lockOpState(ctx)
	if err != nil {
		return nil, err
	}
	defer ms.opMu.Unlock()

	if busy {
		sim := ms.simulateNextTurn()
		nextLevel, desc, cErr := agent.NextReasoningCycleStep(sim.effective, sim.providerID, sim.model)
		if cErr != nil {
			return nil, cErr
		}
		scope := config.ScopeGlobal
		if ms.eng != nil && ms.eng.Docs != nil && ms.eng.Docs.ProjectAvailable() &&
			projectDefinesModelReasoningEffort(ms.eng.Docs.ProjectSnapshot(), sim.providerID, sim.model) {
			scope = config.ScopeProject
		}
		ms.stagePending(pendingEntry{
			kind:       pendingKindModelSetting,
			providerID: sim.providerID,
			model:      sim.model,
			scope:      scope,
			key:        "reasoningEffort",
			value:      nextLevel,
			clear:      nextLevel == "",
		})
		st := ms.emitCurrentStatus()
		return protocol.ReasoningCycleResult{
			Level:       nextLevel,
			Description: desc,
			Status:      st,
			Deferred:    true,
		}, nil
	}

	ms.applyPendingNextTurnLocked(ctx)
	level, desc, cErr := ms.app.CycleReasoningEffort()
	if cErr != nil {
		return nil, cErr
	}
	st := ms.emitCurrentStatus()
	return protocol.ReasoningCycleResult{
		Level:       level,
		Description: desc,
		Status:      st,
	}, nil
}

func (s *Server) handleModesGet(_ context.Context, raw json.RawMessage) (any, error) {
	var in protocol.SessionIDParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	ms.opMu.Lock()
	defer ms.opMu.Unlock()

	if ms.eng != nil && ms.eng.Docs != nil {
		ms.eng.Docs.Refresh()
	}

	mDeps := ms.app.ModesDialogDeps()
	subDeps := ms.app.SubagentsDialogDeps()

	var header string
	if hp, ok := subDeps.(modesdialog.HeaderProvider); ok {
		header = hp.Header()
	}
	var globalSettings, projectSettings *config.Settings
	if ms.eng != nil && ms.eng.Docs != nil {
		globalSettings = ms.eng.Docs.GlobalSnapshot()
		projectSettings = ms.eng.Docs.ProjectSnapshot()
	}
	modeItems := make([]protocol.ModeRouteItem, 0, 4)
	for _, m := range mDeps.ListModes() {
		gp, gm := modeRouteInSettings(globalSettings, m.Mode)
		pp, pm := modeRouteInSettings(projectSettings, m.Mode)
		modeItems = append(modeItems, protocol.ModeRouteItem{
			Slot:            m.Mode,
			Provider:        m.Provider,
			Model:           m.Model,
			GlobalProvider:  gp,
			GlobalModel:     gm,
			ProjectProvider: pp,
			ProjectModel:    pm,
		})
	}
	subItems := make([]protocol.ModeRouteItem, 0, 4)
	for _, m := range subDeps.ListModes() {
		gp, gm := subagentRouteInSettings(globalSettings, m.Mode)
		pp, pm := subagentRouteInSettings(projectSettings, m.Mode)
		subItems = append(subItems, protocol.ModeRouteItem{
			Slot:            m.Mode,
			Provider:        m.Provider,
			Model:           m.Model,
			GlobalProvider:  gp,
			GlobalModel:     gm,
			ProjectProvider: pp,
			ProjectModel:    pm,
		})
	}
	choices := mDeps.AllActiveModels()
	activeChoices := make([]protocol.ModeModelChoice, 0, len(choices))
	for _, c := range choices {
		activeChoices = append(activeChoices, protocol.ModeModelChoice{
			ProviderID: c.ProviderID,
			DisplayID:  c.DisplayID,
			Model:      c.Model,
			IsClear:    c.IsClear,
		})
	}
	orchActive, orchConfigured, orchSummary, _ := ms.app.OrchestratorStatus()
	var mergedSub *config.Settings
	if ms.eng != nil && ms.eng.Docs != nil {
		mergedSub = ms.eng.Docs.Merged()
	}
	return protocol.ModesGetResult{
		ProjectAvailable:       mDeps.ProjectAvailable(),
		OrchestratorEnabled:    orchActive,
		OrchestratorConfigured: orchConfigured,
		OrchestratorSummary:    orchSummary,
		ResearchEnabled:        config.ResearchSubagentsEnabled(mergedSub, nil),
		CodingEnabled:          config.CodingSubagentsEnabled(mergedSub, nil),
		ReviewerEnabled:        config.ReviewSubagentsEnabled(mergedSub, nil),
		ResearchProjectOwned:   config.SubagentClassExplicitlySet(projectSettings, config.SubagentResearch),
		CodingProjectOwned:     config.SubagentClassExplicitlySet(projectSettings, config.SubagentCoding),
		ReviewerProjectOwned:   config.SubagentClassExplicitlySet(projectSettings, config.SubagentReviewer),
		SubagentsHeader:        header,
		Modes:                  modeItems,
		Subagents:              subItems,
		ActiveModels:           activeChoices,
	}, nil
}

func (s *Server) handleModesSet(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.ModesSetParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	rawTarget := strings.ToLower(strings.TrimSpace(in.Target))
	if rawTarget != "" && rawTarget != "modes" && rawTarget != "subagents" {
		return nil, &jsonrpc.RPCError{
			Code:    jsonrpc.ErrInvalidParams,
			Message: fmt.Sprintf("unknown modes/set target %q (expected \"modes\" or \"subagents\")", in.Target),
		}
	}
	deps := ms.app.ModesDialogDeps()
	if rawTarget == "subagents" {
		deps = ms.app.SubagentsDialogDeps()
	}
	scope, err := resolveEffectiveScope(in.Scope, deps.ProjectAvailable())
	if err != nil {
		return nil, err
	}
	busy, err := ms.lockOpState(ctx)
	if err != nil {
		return nil, err
	}
	defer ms.opMu.Unlock()

	if busy {
		target, slot, normProv, normModel, clearSlot, vErr := validateModesSetParams(ms.effectiveSettingsSnapshot(), in)
		if vErr != nil {
			return nil, vErr
		}
		ms.stagePending(pendingEntry{
			kind:       pendingKindModeRoute,
			target:     target,
			slot:       slot,
			providerID: normProv,
			model:      normModel,
			scope:      scope,
			clear:      clearSlot,
			resetAll:   in.ResetAll,
		})
		ms.emitCurrentStatus()
		return protocol.OKResult{OK: true, Deferred: true}, nil
	}

	ms.applyPendingNextTurnLocked(ctx)
	var info string
	switch {
	case in.ResetAll:
		r, ok := deps.(modesdialog.Resetter)
		if !ok {
			return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "resetAll is not supported for this target"}
		}
		var rErr error
		info, rErr = r.ResetAllOverrides(ctx, scope)
		if rErr != nil {
			return nil, rErr
		}
	case in.Clear:
		if err := deps.ClearModeOverride(ctx, in.Slot, scope); err != nil {
			return nil, err
		}
	default:
		if err := deps.SetModeOverride(ctx, in.Slot, in.ProviderID, in.Model, scope); err != nil {
			return nil, err
		}
	}
	ms.emitCurrentStatus()
	return protocol.OKResult{OK: true, Info: info}, nil
}

func modeRouteInSettings(s *config.Settings, slot string) (providerID, model string) {
	if s == nil || s.Sagittarius == nil || s.Sagittarius.Modes == nil {
		return "", ""
	}
	var mc *config.SagittariusModeConfig
	switch strings.ToLower(strings.TrimSpace(slot)) {
	case "agent":
		mc = s.Sagittarius.Modes.Agent
	case "plan":
		mc = s.Sagittarius.Modes.Plan
	case "ask":
		mc = s.Sagittarius.Modes.Ask
	case "debug":
		mc = s.Sagittarius.Modes.Debug
	}
	if mc == nil {
		return "", ""
	}
	return mc.Provider, mc.Model
}

func subagentRouteInSettings(s *config.Settings, slot string) (providerID, model string) {
	if s == nil || s.Sagittarius == nil {
		return "", ""
	}
	norm := strings.ToLower(strings.TrimSpace(slot))
	if norm == config.SubagentSlotUtility {
		if s.Sagittarius.Goal == nil {
			return "", ""
		}
		return s.Sagittarius.Goal.EvaluatorProvider, s.Sagittarius.Goal.EvaluatorModel
	}
	if s.Sagittarius.Subagents == nil {
		return "", ""
	}
	sub := s.Sagittarius.Subagents
	switch norm {
	case config.SubagentSlotDefault:
		return sub.Default.Provider, sub.Default.Model
	case string(config.SubagentResearch):
		if sub.Research != nil {
			return sub.Research.Provider, sub.Research.Model
		}
	case string(config.SubagentCoding):
		if sub.Coding != nil {
			return sub.Coding.Provider, sub.Coding.Model
		}
	case string(config.SubagentReviewer):
		if sub.Reviewer != nil {
			return sub.Reviewer.Provider, sub.Reviewer.Model
		}
	default:
		if cfg, ok := sub.Named[slot]; ok {
			return cfg.Provider, cfg.Model
		}
		if cfg, ok := sub.Named[norm]; ok {
			return cfg.Provider, cfg.Model
		}
	}
	return "", ""
}
