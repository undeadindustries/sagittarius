package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/undeadindustries/sagittarius/internal/agent"
	"github.com/undeadindustries/sagittarius/internal/bgproc"
	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/credentials"
	"github.com/undeadindustries/sagittarius/internal/customprompt"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/internal/ui/mcpdialog"
	"github.com/undeadindustries/sagittarius/internal/ui/modesdialog"
	"github.com/undeadindustries/sagittarius/internal/ui/providersdialog"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

func (s *Server) registerOverlayHandlers(conn *jsonrpc.Conn) {
	s.registerSessionAware(conn, protocol.MethodSessionYolo, s.handleSessionYolo)
	s.registerSessionAware(conn, protocol.MethodShellInput, s.handleShellInput)
	s.registerSessionAware(conn, protocol.MethodSubagentCancel, s.handleSubagentCancel)

	s.registerSessionAware(conn, protocol.MethodProvidersList, s.handleProvidersList)
	s.registerSessionAware(conn, protocol.MethodProvidersSwitch, s.handleProvidersSwitch)
	s.registerSessionAware(conn, protocol.MethodProvidersSaveCustom, s.handleProvidersSaveCustom)
	s.registerSessionAware(conn, protocol.MethodProvidersRemoveCustom, s.handleProvidersRemoveCustom)
	s.registerSessionAware(conn, protocol.MethodProvidersSecret, s.handleProvidersSecret)
	s.registerSessionAware(conn, protocol.MethodProvidersSetting, s.handleProvidersSetting)
	s.registerSessionAware(conn, protocol.MethodProvidersDiscover, s.handleProvidersDiscover)
	s.registerSessionAware(conn, protocol.MethodProvidersCurate, s.handleProvidersCurate)
	s.registerSessionAware(conn, protocol.MethodProvidersTest, s.handleProvidersTest)

	s.registerSessionAware(conn, protocol.MethodOnboardingPrepare, s.handleOnboardingPrepare)
	s.registerSessionAware(conn, protocol.MethodOnboardingComplete, s.handleOnboardingComplete)

	s.registerSessionAware(conn, protocol.MethodModelsList, s.handleModelsList)
	s.registerSessionAware(conn, protocol.MethodModelsSelect, s.handleModelsSelect)
	s.registerSessionAware(conn, protocol.MethodModelsSetting, s.handleModelsSetting)
	s.registerSessionAware(conn, protocol.MethodReasoningCycle, s.handleReasoningCycle)

	s.registerSessionAware(conn, protocol.MethodModesGet, s.handleModesGet)
	s.registerSessionAware(conn, protocol.MethodModesSet, s.handleModesSet)

	s.registerSessionAware(conn, protocol.MethodMCPList, s.handleMCPList)
	s.registerSessionAware(conn, protocol.MethodMCPSave, s.handleMCPSave)
	s.registerSessionAware(conn, protocol.MethodMCPRemove, s.handleMCPRemove)
	s.registerSessionAware(conn, protocol.MethodMCPToggle, s.handleMCPToggle)
	s.registerSessionAware(conn, protocol.MethodMCPReload, s.handleMCPReload)
	s.registerSessionAware(conn, protocol.MethodMCPOAuthStart, s.handleMCPOAuthStart)
	s.registerSessionAware(conn, protocol.MethodMCPOAuthWait, s.handleMCPOAuthWait)
	s.registerSessionAware(conn, protocol.MethodMCPOAuthComplete, s.handleMCPOAuthComplete)
	s.registerSessionAware(conn, protocol.MethodMCPOAuthCancel, s.handleMCPOAuthCancel)
	s.registerSessionAware(conn, protocol.MethodMCPOAuthLogout, s.handleMCPOAuthLogout)

	s.registerSessionAware(conn, protocol.MethodToolsList, s.handleToolsList)
	s.registerSessionAware(conn, protocol.MethodToolsToggle, s.handleToolsToggle)
	s.registerSessionAware(conn, protocol.MethodToolsReload, s.handleToolsReload)

	s.registerSessionAware(conn, protocol.MethodPromptsList, s.handlePromptsList)
	s.registerSessionAware(conn, protocol.MethodPromptsGet, s.handlePromptsGet)
	s.registerSessionAware(conn, protocol.MethodPromptsSelect, s.handlePromptsSelect)
	s.registerSessionAware(conn, protocol.MethodPromptsSave, s.handlePromptsSave)
	s.registerSessionAware(conn, protocol.MethodPromptsDelete, s.handlePromptsDelete)

	s.registerSessionAware(conn, protocol.MethodMemoryGet, s.handleMemoryGet)
	s.registerSessionAware(conn, protocol.MethodMemoryMutate, s.handleMemoryMutate)
	s.registerSessionAware(conn, protocol.MethodHooksList, s.handleHooksList)
	s.registerSessionAware(conn, protocol.MethodHooksMutate, s.handleHooksMutate)
	s.registerSessionAware(conn, protocol.MethodCatalogGet, s.handleCatalogGet)
	s.registerSessionAware(conn, protocol.MethodCatalogReload, s.handleCatalogReload)

	s.registerSessionAware(conn, protocol.MethodBgProcList, s.handleBgProcList)
	s.registerSessionAware(conn, protocol.MethodBgProcOutput, s.handleBgProcOutput)
	s.registerSessionAware(conn, protocol.MethodBgProcKill, s.handleBgProcKill)
}

func (ms *managedSession) statusSnapshot() protocol.StatusSnapshot {
	st := ms.app.Status()
	cs := ms.app.ComposerStatus()
	provLabel := ""
	modelName := ""
	activeID := ""
	if ms.eng != nil && ms.eng.Runner != nil {
		activeID = config.NormalizeProviderID(ms.eng.Runner.ActiveProviderID())
		provLabel = config.ProviderDisplayID(activeID)
		modelName = ms.eng.Runner.Model()
	}
	defaultEffort := ""
	if cs.ReasoningEffort == "" && modelName != "" {
		if cfgDeps := ms.app.ModelsDialogDeps(); cfgDeps != nil {
			_, defEffort, known := cfgDeps.ReasoningOptions(activeID, modelName)
			if defEffort != "" {
				defaultEffort = defEffort
			} else if known {
				hint := strings.ToLower(cfgDeps.ReasoningCapabilityHint(activeID, modelName))
				if strings.Contains(hint, "adaptive") || strings.Contains(hint, "dynamic") {
					defaultEffort = "auto"
				}
			}
		}
	}
	// The pill shows the prompt actually in force for this (provider, model),
	// including provider/model personality overrides; the settings-level
	// preset is only a fallback when no runner exists yet.
	promptID := ""
	if ms.eng != nil && ms.eng.Runner != nil {
		promptID = ms.eng.Runner.EffectivePersonaPreset()
	}
	if promptID == "" {
		if deps := ms.app.SystemPromptDialogDeps(); deps != nil {
			promptID = deps.CurrentPresetID()
		}
	}

	orchActive, orchConfigured, _, orchFullSummary := ms.app.OrchestratorStatus()

	snap := protocol.StatusSnapshot{
		Mode:                   st.Mode,
		Left:                   st.Left,
		Right:                  st.Right,
		Detail:                 st.Detail,
		Provider:               provLabel,
		Model:                  modelName,
		OrchestratorEnabled:    orchActive,
		OrchestratorConfigured: orchConfigured,
		OrchestratorSummary:    orchFullSummary,
		ReasoningEffort:        cs.ReasoningEffort,
		DefaultReasoningEffort: defaultEffort,
		SystemPromptID:         promptID,
		ShowThinking:           cs.ShowThinking,
		SkillCount:             cs.SkillCount,
		SkillsDisabled:         cs.SkillsDisabled,
		ReadOnly:               cs.ReadOnlyPosture,
		Temporary:              ms.isTemporary(),
		WarmingUp:              ms.isWarmingUp(),
		TitleNotice:            strings.ReplaceAll(cs.TitleAnnouncementText, "Ctrl+E rename", "/chat rename"),
		HostID:                 ms.eng.Workspace.HostID,
		HostState:              ms.hostState(),
		RunAsUser:              ms.runAsUser,
	}
	if ms.eng != nil {
		if ms.eng.Workspace.HostID == "" {
			// .git/HEAD is read from the local filesystem, so remote roots
			// would resolve against the wrong machine.
			snap.Branch = session.CurrentBranch(ms.eng.Root)
		}
		if ms.eng.Runner != nil {
			snap.LoadedMemoryFiles = ms.eng.Runner.LoadedMemoryFiles()
			if ms.eng.Runner.SnapshotEnabled() {
				pending := ms.eng.Runner.HasPendingChanges()
				snap.HasPendingChanges = &pending
				if sm := ms.eng.Runner.Snapshots(); sm != nil {
					cnt := sm.PendingCount()
					snap.PendingChangesCount = &cnt
				}
			}
		}
	}
	for _, p := range ms.app.ListBackgroundProcesses() {
		if p.Status == bgproc.StatusRunning {
			snap.RunningBgProcs++
		}
	}
	if cs.GoalActive {
		snap.GoalStatus = cs.GoalStatusText
	}
	if cs.GrillActive {
		snap.GrillStatus = cs.GrillStatusText
	}

	stats := ms.app.SessionMetrics()
	ctxPct := stats.ContextPercent()
	hasMetrics := stats.LastInputTokens > 0 || stats.LastOutputTokens > 0 ||
		stats.InputTokens > 0 || stats.OutputTokens > 0 ||
		stats.ContextLimit > 0 || stats.TokensPerSec > 0 ||
		stats.LastCostKnown || stats.ShowSessionCostInFooter()
	if hasMetrics {
		cachePct := stats.LastCacheHitPercent()
		m := &protocol.SessionMetricsSnapshot{
			LastInputTokens:   stats.LastInputTokens,
			LastOutputTokens:  stats.LastOutputTokens,
			LastCachedTokens:  stats.LastCachedTokens,
			LastCacheReported: cachePct >= 0,
			LastCostUSD:       stats.LastCostUSD,
			LastCostKnown:     stats.LastCostKnown,
			InputTokens:       stats.InputTokens,
			OutputTokens:      stats.OutputTokens,
			CachedTokens:      stats.CachedTokens,
			SessionCostUSD:    stats.SessionCostUSD,
			SessionCostKnown:  stats.ShowSessionCostInFooter(),
			ContextTokens:     stats.ContextTokens,
			ContextLimit:      stats.ContextLimit,
			TokensPerSec:      stats.TokensPerSec,
		}
		if cachePct >= 0 {
			m.LastCacheHitPct = cachePct
		}
		if ctxPct >= 0 {
			m.ContextPct = ctxPct
		}
		snap.Metrics = m
	}
	snap.Pending = ms.computePendingConfig(activeID, modelName, snap.Detail)
	return snap
}

func (ms *managedSession) emitCurrentStatus() protocol.StatusSnapshot {
	snap := ms.statusSnapshot()
	cp := snap
	ms.emit(protocol.Event{
		Type:   protocol.EventStatus,
		Status: &cp,
	})
	return snap
}

// withIdleOp serializes App-level dialog mutations against turn starts and
// settings rebuilds, rejecting mutations that swap the runner while a turn is
// in progress.
//
// It deliberately never advances builtGlobalVer/builtProjectVer: fn may save
// settings without rebuilding the runner, or another writer may bump a store
// between fn's rebuild and its return. Marking those versions as built would
// make the queued rebuildForSettings skip and leave the runner on stale
// settings. The cost is at most one redundant rebuild after a dialog write.
func (ms *managedSession) withIdleOp(fn func() error) error {
	if err := ms.waitWarmup(ms.ctx); err != nil {
		return err
	}
	ms.opMu.Lock()
	defer ms.opMu.Unlock()

	if ms.HasActiveTurn() {
		return errTurnInProgress()
	}
	if err := fn(); err != nil {
		return err
	}
	ms.emitCurrentStatus()
	return nil
}

// errTurnInProgress is the RPC error for a configuration request that arrives
// while a turn is running.
func errTurnInProgress() *jsonrpc.RPCError {
	return &jsonrpc.RPCError{
		Code:    protocol.ErrCodeTurnInProgress,
		Message: "cannot modify session configuration while a turn is in progress",
	}
}

// ensureIdle checks, under opMu, that the session is warm and no turn is
// active, then releases opMu before returning. Slow operations (an LLM call for
// a memory compaction preview, a user hook subprocess) call it instead of
// withIdleOp so they do not hold opMu for seconds and stall every other
// overlay request on the session; this mirrors handleProvidersDiscover and
// handleProvidersTest, which run their network I/O without opMu. The check is
// advisory: a turn may start once opMu is released, which is acceptable for
// read-only previews and tests that change no session configuration.
func (ms *managedSession) ensureIdle() error {
	if err := ms.waitWarmup(ms.ctx); err != nil {
		return err
	}
	ms.opMu.Lock()
	defer ms.opMu.Unlock()
	if ms.HasActiveTurn() {
		return errTurnInProgress()
	}
	return nil
}

func resolveEffectiveScope(raw string, projectAvailable bool) (config.SettingScope, error) {
	if strings.TrimSpace(raw) == "" {
		if projectAvailable {
			return config.ScopeProject, nil
		}
		return config.ScopeGlobal, nil
	}
	scope, err := parseSettingScope(raw)
	if err != nil {
		return config.ScopeGlobal, err
	}
	if scope == config.ScopeProject && !projectAvailable {
		return config.ScopeGlobal, &jsonrpc.RPCError{
			Code:    protocol.ErrCodeWorkspaceReq,
			Message: config.ErrNoProjectScope.Error(),
		}
	}
	return scope, nil
}

func (s *Server) handleSessionYolo(_ context.Context, raw json.RawMessage) (any, error) {
	var in protocol.SessionIDParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	ms.opMu.Lock()
	mode, yolo, err := ms.app.ToggleYolo()
	var st protocol.StatusSnapshot
	if err == nil {
		st = ms.emitCurrentStatus()
	}
	ms.opMu.Unlock()
	if err != nil {
		return nil, err
	}
	return protocol.SessionYoloResult{Mode: mode, Yolo: yolo, Status: st}, nil
}

func (s *Server) handleShellInput(_ context.Context, raw json.RawMessage) (any, error) {
	var in protocol.ShellInputParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	if strings.TrimSpace(in.ToolCallID) == "" {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "toolCallId is required"}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	if in.Focus != nil {
		ms.app.SetShellFocus(in.ToolCallID, *in.Focus)
	}
	if in.Data != "" {
		if err := ms.app.WriteShellInput(in.ToolCallID, []byte(in.Data)); err != nil {
			return nil, err
		}
	}
	return protocol.OKResult{OK: true}, nil
}

func (s *Server) handleSubagentCancel(_ context.Context, raw json.RawMessage) (any, error) {
	var in protocol.SubagentCancelParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	ok := ms.app.CancelSubagent(strings.TrimSpace(in.ToolCallID))
	return protocol.OKResult{OK: ok}, nil
}

func (s *Server) handleProvidersList(_ context.Context, raw json.RawMessage) (any, error) {
	var in protocol.SessionIDParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}

	// Pre-warm offline keychain probes outside opMu so slow keychain lookups
	// never block concurrent session operations.
	ms.app.WarmCredentialCache()

	ms.opMu.Lock()
	defer ms.opMu.Unlock()

	return buildProvidersListResult(ms, ms.app.ProviderDialogDeps()), nil
}

func buildProvidersListResult(ms *managedSession, deps providersdialog.Deps) protocol.ProvidersListResult {
	projAvail := deps.ProjectAvailable()
	entries := deps.ListProviders()
	items := make([]protocol.ProviderItem, 0, len(entries))
	for _, e := range entries {
		var projSettings map[string]string
		var projActiveModels []string
		if projAvail {
			projSettings = deps.ProviderSettings(e.ID, config.ScopeProject)
			projActiveModels = deps.ProjectActiveModels(e.ID)
		}
		var customDef *protocol.CustomProviderFields
		if e.IsCustom && ms != nil && ms.eng != nil && ms.eng.Docs != nil && ms.eng.Docs.Merged() != nil {
			if merged := ms.eng.Docs.Merged(); merged.Providers != nil {
				if def, ok := merged.Providers.Custom[e.ID]; ok {
					customDef = &protocol.CustomProviderFields{
						DisplayName:  def.DisplayName,
						BaseURL:      def.BaseURL,
						APIKeyEnvVar: def.APIKeyEnvVar,
						WireFormat:   string(def.WireFormat),
						WorkspaceID:  def.WorkspaceID,
					}
				}
			}
		}
		items = append(items, protocol.ProviderItem{
			ID:                   e.ID,
			DisplayID:            e.DisplayID,
			DisplayName:          e.DisplayName,
			WireFormat:           string(e.WireFormat),
			IsCustom:             e.IsCustom,
			IsActive:             e.IsActive,
			Configured:           e.Configured,
			Model:                e.Model,
			CurrentModel:         deps.CurrentModel(e.ID),
			CredentialStatus:     e.CredentialStatus,
			ValidSettingKeys:     deps.ValidSettingKeys(e.ID),
			EffectiveSettings:    deps.EffectiveProviderSettings(e.ID),
			GlobalSettings:       deps.ProviderSettings(e.ID, config.ScopeGlobal),
			ProjectSettings:      projSettings,
			ActiveModels:         deps.ActiveModels(e.ID),
			GlobalActiveModels:   deps.GlobalActiveModels(e.ID),
			ProjectActiveModels:  projActiveModels,
			SystemPromptPresetID: deps.SystemPromptPresetID(e.ID),
			CustomDef:            customDef,
		})
	}

	presets := make([]protocol.ProviderPresetItem, 0, len(config.ProviderPresets))
	for _, p := range config.ProviderPresets {
		presets = append(presets, protocol.ProviderPresetItem{
			ID:                  p.ID,
			DisplayName:         p.DisplayName,
			BaseURL:             p.BaseURL,
			APIKeyEnvVar:        p.APIKeyEnvVar,
			WireFormat:          string(p.WireFormat),
			DefaultModel:        p.DefaultModel,
			DefaultContextLimit: p.DefaultContextLimit,
			Note:                p.Note,
		})
	}

	return protocol.ProvidersListResult{
		ActiveProviderID: deps.ActiveProviderID(),
		ProjectAvailable: projAvail,
		Providers:        items,
		Presets:          presets,
	}
}

func (s *Server) handleProvidersSwitch(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.ProvidersSwitchParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	deps := ms.app.ProviderDialogDeps()
	scope, err := resolveEffectiveScope(in.Scope, deps.ProjectAvailable())
	if err != nil {
		return nil, err
	}
	if err := ms.withIdleOp(func() error {
		return deps.SwitchProvider(ctx, in.ProviderID, scope)
	}); err != nil {
		return nil, err
	}
	return ms.statusSnapshot(), nil
}

func (s *Server) handleProvidersSaveCustom(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.ProvidersSaveCustomParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	deps := ms.app.ProviderDialogDeps()
	scope := config.ScopeGlobal
	if strings.TrimSpace(in.Scope) != "" {
		var sErr error
		scope, sErr = resolveEffectiveScope(in.Scope, deps.ProjectAvailable())
		if sErr != nil {
			return nil, sErr
		}
	}
	id := strings.TrimSpace(in.ProviderID)

	var docs *config.Documents
	if ms.eng != nil {
		docs = ms.eng.Docs
	}
	var activated bool
	if err := ms.withIdleOp(func() error {
		prevActive := strings.TrimSpace(deps.ActiveProviderID())
		if in.IsNew {
			if id == "" {
				id = deps.GenerateProviderID(in.BaseURL)
			}
			wf := config.WireFormat(strings.TrimSpace(in.WireFormat))
			if wf == "" {
				wf = config.WireFormatOpenAIChat
			}
			var ctxLimPtr *int
			if in.DefaultContextLimit > 0 {
				lim := in.DefaultContextLimit
				ctxLimPtr = &lim
			}
			def := config.CustomProviderDefinition{
				DisplayName:         strings.TrimSpace(in.DisplayName),
				BaseURL:             strings.TrimSpace(in.BaseURL),
				APIKeyEnvVar:        strings.TrimSpace(derefString(in.APIKeyEnvVar)),
				WireFormat:          wf,
				DefaultModel:        strings.TrimSpace(in.DefaultModel),
				DefaultContextLimit: ctxLimPtr,
				WorkspaceID:         strings.TrimSpace(derefString(in.WorkspaceID)),
			}
			if err := deps.AddCustomProvider(ctx, id, def, in.APIKey); err != nil {
				return err
			}
			if in.Activate {
				var aErr error
				activated, aErr = activateSavedProvider(ctx, docs, deps, id, prevActive, scope)
				return aErr
			}
			// Auto-activate only when configuring the very first provider.
			if prevActive == "" && def.DefaultModel != "" {
				_, _ = activateSavedProvider(ctx, docs, deps, id, prevActive, config.ScopeGlobal)
			}
			return nil
		}
		if id == "" {
			return &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "providerId is required"}
		}
		for _, u := range customDefinitionUpdates(in) {
			if uErr := deps.UpdateCustomDefinition(ctx, id, u.field, u.value); uErr != nil {
				return fmt.Errorf("update custom provider %q %s: %w", id, u.field, uErr)
			}
		}
		if strings.TrimSpace(in.APIKey) != "" {
			if kErr := deps.SetAPIKey(ctx, id, in.APIKey); kErr != nil {
				return kErr
			}
		}
		if in.Activate {
			var aErr error
			activated, aErr = activateSavedProvider(ctx, docs, deps, id, prevActive, scope)
			return aErr
		}
		return nil
	}); err != nil {
		return nil, err
	}
	res := protocol.ProvidersSaveCustomResult{ProviderID: id}
	if activated {
		st := ms.statusSnapshot()
		res.Status = &st
	}
	return res, nil
}

// activateSavedProvider switches the active provider to id in scope and reports
// whether id became active. SwitchProvider persists providers.active before
// RebuildRunner validates credentials and constructs the generator, so any
// failure rolls back providers.active to prevActive rather than leaving
// settings.json pointed at an unbuildable provider. When activation fails only
// because no API key is configured yet (credentials.ErrAPIKeyMissing), the
// rollback succeeds without failing providers/save_custom so newly added
// preset/custom definitions open cleanly in Configure ready for key entry.
func activateSavedProvider(
	ctx context.Context,
	docs *config.Documents,
	deps providersdialog.Deps,
	id, prevActive string,
	scope config.SettingScope,
) (bool, error) {
	prevGlobalActive := settingsActiveRaw(docs, config.ScopeGlobal)
	prevProjectActive := settingsActiveRaw(docs, config.ScopeProject)

	err := deps.SwitchProvider(ctx, id, scope)
	if err == nil {
		return true, nil
	}

	restoreSavedActiveProvider(ctx, docs, deps, id, prevActive, prevGlobalActive, prevProjectActive, scope)
	if errors.Is(err, credentials.ErrAPIKeyMissing) {
		return false, nil
	}
	return false, fmt.Errorf("activate provider %q: %w", id, err)
}

func restoreSavedActiveProvider(
	ctx context.Context,
	docs *config.Documents,
	deps providersdialog.Deps,
	failedID, prevActive, prevGlobalActive, prevProjectActive string,
	scope config.SettingScope,
) {
	if docs != nil {
		if docs.ProjectAvailable() && settingsActiveRaw(docs, config.ScopeProject) != prevProjectActive {
			// Best-effort rollback of project providers.active written before RebuildRunner failed.
			_ = docs.MutateProject(func(project, _ *config.Settings) error {
				restoreSettingsActiveField(project, prevProjectActive)
				return nil
			})
		}
		if settingsActiveRaw(docs, config.ScopeGlobal) != prevGlobalActive {
			// Best-effort rollback of global providers.active written before RebuildRunner failed.
			_ = docs.MutateGlobal(func(global *config.Settings) error {
				restoreSettingsActiveField(global, prevGlobalActive)
				return nil
			})
		}
	}

	normPrev := config.NormalizeProviderID(prevActive)
	if normPrev != "" && normPrev != config.NormalizeProviderID(failedID) {
		restoreScope := scope
		if docs != nil {
			if strings.TrimSpace(prevProjectActive) != "" {
				restoreScope = config.ScopeProject
			} else {
				restoreScope = config.ScopeGlobal
			}
		}
		// Best-effort switch back so App.baseProviderID and the live runner match prevActive.
		_ = deps.SwitchProvider(ctx, prevActive, restoreScope)
	}
}

func settingsActiveRaw(docs *config.Documents, scope config.SettingScope) string {
	if docs == nil {
		return ""
	}
	var s *config.Settings
	if scope == config.ScopeProject {
		s = docs.ProjectSnapshot()
	} else {
		s = docs.GlobalSnapshot()
	}
	if s == nil || s.Providers == nil {
		return ""
	}
	return s.Providers.Active
}

func restoreSettingsActiveField(s *config.Settings, active string) {
	if s == nil {
		return
	}
	if active == "" {
		if s.Providers == nil {
			return
		}
		s.Providers.Active = ""
		if s.Providers.OpenAI == nil &&
			s.Providers.GeminiAPIKey == nil &&
			s.Providers.OpenAIResponses == nil &&
			len(s.Providers.Extra) == 0 &&
			len(s.Providers.Custom) == 0 {
			s.Providers = nil
		}
		return
	}
	if s.Providers == nil {
		s.Providers = &config.ProvidersSettings{}
	}
	s.Providers.Active = active
}

// customDefinitionUpdate is one field write against a custom provider definition.
type customDefinitionUpdate struct {
	field string
	value string
}

// customDefinitionUpdates turns a providers/save_custom update request into the
// ordered field writes to apply. Required or self-defaulting fields
// (displayName, baseUrl, wireFormat, defaultModel) are skipped when blank so a
// partial request cannot wipe them. The clearable pointer fields (apiKeyEnvVar,
// workspaceId) are skipped only when absent; an explicit "" is forwarded so
// provider.UpdateCustomProviderDefinition clears the stored value.
func customDefinitionUpdates(in protocol.ProvidersSaveCustomParams) []customDefinitionUpdate {
	var out []customDefinitionUpdate
	skipBlank := func(field, value string) {
		if strings.TrimSpace(value) != "" {
			out = append(out, customDefinitionUpdate{field: field, value: value})
		}
	}
	skipAbsent := func(field string, value *string) {
		if value != nil {
			out = append(out, customDefinitionUpdate{field: field, value: *value})
		}
	}
	skipBlank("displayName", in.DisplayName)
	skipBlank("baseUrl", in.BaseURL)
	skipAbsent("apiKeyEnvVar", in.APIKeyEnvVar)
	skipBlank("wireFormat", in.WireFormat)
	skipBlank("defaultModel", in.DefaultModel)
	skipAbsent("workspaceId", in.WorkspaceID)
	return out
}

// derefString reads a clearable protocol pointer field where nil and "" mean
// the same thing (a brand-new definition has nothing to preserve).
func derefString(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func (s *Server) handleProvidersRemoveCustom(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.ProvidersRemoveCustomParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	if err := ms.withIdleOp(func() error {
		return ms.app.ProviderDialogDeps().RemoveCustomProvider(ctx, in.ProviderID)
	}); err != nil {
		return nil, err
	}
	return protocol.OKResult{OK: true}, nil
}

func (s *Server) handleProvidersSecret(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.ProvidersSecretParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	deps := ms.app.ProviderDialogDeps()
	var info string
	if err := ms.withIdleOp(func() error {
		switch strings.ToLower(strings.TrimSpace(in.Kind)) {
		case "", "apikey", "api_key":
			if in.Clear {
				// SetAPIKey deletes the stored key when given "".
				return deps.SetAPIKey(ctx, in.ProviderID, "")
			}
			// Reject blank values instead of letting them clear the key: an
			// empty field submitted by accident must not erase a credential.
			if strings.TrimSpace(in.Value) == "" {
				return &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "API key cannot be empty; use clear to remove the stored key"}
			}
			return deps.SetAPIKey(ctx, in.ProviderID, in.Value)
		case "serviceaccount", "service_account":
			if in.Clear {
				return deps.ClearServiceAccountKey(ctx, in.ProviderID)
			}
			var sErr error
			info, sErr = deps.SetServiceAccountKey(ctx, in.ProviderID, in.Value)
			return sErr
		default:
			return &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: fmt.Sprintf("unknown secret kind %q", in.Kind)}
		}
	}); err != nil {
		return nil, err
	}
	return protocol.OKResult{OK: true, Info: info}, nil
}

func (s *Server) handleProvidersSetting(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.ProvidersSettingParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	deps := ms.app.ProviderDialogDeps()
	defaultScope := config.ScopeGlobal
	if strings.TrimSpace(in.Scope) != "" {
		var sErr error
		defaultScope, sErr = resolveEffectiveScope(in.Scope, deps.ProjectAvailable())
		if sErr != nil {
			return nil, sErr
		}
	}
	var info string
	if err := ms.withIdleOp(func() error {
		switch {
		case in.ResetAll:
			return deps.ResetSettings(ctx, in.ProviderID, defaultScope)
		case strings.TrimSpace(in.SystemPromptPreset) != "":
			var pErr error
			info, pErr = deps.ApplySystemPromptPreset(ctx, in.ProviderID, in.SystemPromptPreset, defaultScope)
			return pErr
		case in.Clear:
			return deps.ClearSetting(ctx, in.ProviderID, in.Key, defaultScope)
		case in.Key == "model":
			return deps.SetModel(ctx, in.ProviderID, in.Value, defaultScope)
		default:
			return deps.ApplySetting(ctx, in.ProviderID, in.Key, in.Value, defaultScope)
		}
	}); err != nil {
		return nil, err
	}
	return protocol.OKResult{OK: true, Info: info}, nil
}

func (s *Server) handleProvidersDiscover(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.ProvidersIDParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	deps := ms.app.ProviderDialogDeps()
	models, err := deps.DiscoverModels(ctx, in.ProviderID)
	if err != nil {
		return nil, err
	}
	ms.opMu.Lock()
	active := deps.ActiveModels(in.ProviderID)
	cur := deps.CurrentModel(in.ProviderID)
	ms.opMu.Unlock()
	return protocol.ProvidersDiscoverResult{
		Models:       models,
		ActiveModels: active,
		CurrentModel: cur,
	}, nil
}

func (s *Server) handleProvidersCurate(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.ProvidersCurateParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	deps := ms.app.ProviderDialogDeps()
	scope := config.ScopeGlobal
	if strings.TrimSpace(in.Scope) != "" {
		var sErr error
		scope, sErr = resolveEffectiveScope(in.Scope, deps.ProjectAvailable())
		if sErr != nil {
			return nil, sErr
		}
	}
	cleaned := cleanCuratedModels(in.Models)
	if scope == config.ScopeGlobal && len(cleaned) == 0 {
		return nil, &jsonrpc.RPCError{
			Code:    jsonrpc.ErrInvalidParams,
			Message: "select at least one model before saving",
		}
	}
	var docs *config.Documents
	if ms.eng != nil {
		docs = ms.eng.Docs
	}
	var coercedModel string
	if err := ms.withIdleOp(func() error {
		if err := deps.SetActiveModels(ctx, in.ProviderID, cleaned, scope); err != nil {
			return err
		}
		eff := deps.ActiveModels(in.ProviderID)
		if len(eff) == 0 {
			return nil
		}
		activeID := strings.TrimSpace(deps.ActiveProviderID())
		if activeID == "" {
			if err := deps.SetModel(ctx, in.ProviderID, eff[0], scope); err != nil {
				return err
			}
			activated, aErr := activateSavedProvider(ctx, docs, deps, in.ProviderID, "", scope)
			if aErr != nil {
				return aErr
			}
			if activated {
				coercedModel = eff[0]
			}
			return nil
		}
		if config.NormalizeProviderID(in.ProviderID) == config.NormalizeProviderID(activeID) &&
			!slices.Contains(eff, deps.CurrentModel(in.ProviderID)) {
			if err := deps.SetModel(ctx, in.ProviderID, eff[0], scope); err != nil {
				return err
			}
			coercedModel = eff[0]
		}
		return nil
	}); err != nil {
		return nil, err
	}
	res := protocol.ProvidersCurateResult{
		OK:           true,
		CoercedModel: coercedModel,
	}
	if coercedModel != "" {
		st := ms.emitCurrentStatus()
		res.Status = &st
	}
	return res, nil
}

func cleanCuratedModels(models []string) []string {
	if len(models) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(models))
	out := make([]string, 0, len(models))
	for _, raw := range models {
		m := strings.TrimSpace(raw)
		if m == "" {
			continue
		}
		if _, dup := seen[m]; dup {
			continue
		}
		seen[m] = struct{}{}
		out = append(out, m)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (s *Server) handleProvidersTest(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.ProvidersIDParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	summary, err := ms.app.ProviderDialogDeps().TestConnection(ctx, in.ProviderID)
	if err != nil {
		return nil, err
	}
	return protocol.ProvidersTestResult{Summary: summary}, nil
}

func (s *Server) handleOnboardingPrepare(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.OnboardingPrepareParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	deps := ms.app.OnboardingDialogDeps()
	var providerID string
	if err := ms.withIdleOp(func() error {
		var pErr error
		switch strings.ToLower(strings.TrimSpace(in.Kind)) {
		case "gemini", "gemini-apikey":
			providerID, pErr = deps.PrepareGemini(ctx, in.APIKey)
		case "vertex", "gemini-vertex":
			providerID, pErr = deps.PrepareVertex(ctx, in.ServiceAccountJSON, in.Project)
		case "enterprise", "gemini-enterprise", "agentspace":
			providerID, pErr = deps.PrepareGeminiEnterprise(ctx, in.Project, in.Location, in.Engine)
		case "preset":
			providerID, pErr = deps.PreparePreset(ctx, in.PresetID, in.APIKey)
		case "custom":
			providerID, pErr = deps.PrepareCustom(ctx, in.BaseURL, in.APIKey)
		default:
			return &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: fmt.Sprintf("unknown onboarding kind %q", in.Kind)}
		}
		return pErr
	}); err != nil {
		return nil, err
	}
	return protocol.OnboardingPrepareResult{ProviderID: providerID}, nil
}

func (s *Server) handleOnboardingComplete(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.OnboardingCompleteParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	if err := ms.withIdleOp(func() error {
		return ms.app.OnboardingDialogDeps().CompleteSetup(ctx, in.ProviderID, in.Model)
	}); err != nil {
		return nil, err
	}
	return ms.Handle(), nil
}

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

type mcpNoKeychainLister interface {
	ListServersNoKeychain() []mcpdialog.ServerEntry
}

// mcpOAuthTargetStarter splits an OAuth start into a lock-free snapshot of
// the server config (taken under opMu, so it never races settings writes)
// and the network-bound flow start (run outside opMu).
type mcpOAuthTargetStarter interface {
	SnapshotOAuthTarget(name string) (agent.MCPOAuthTarget, error)
	StartOAuthTarget(ctx context.Context, target agent.MCPOAuthTarget, onSuccess func(context.Context) error) (mcpdialog.OAuthStartInfo, error)
}

// mcpOAuthEndpointLister reports each server's normalized OAuth endpoint so
// the list only claims a token when the stored record is bound to the URL the
// server is configured with now.
type mcpOAuthEndpointLister interface {
	MCPOAuthEndpoints() map[string]string
}

func (s *Server) handleMCPList(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.SessionIDParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	if err := ms.waitWarmup(ctx); err != nil {
		return nil, err
	}
	ms.opMu.Lock()
	deps := ms.app.MCPDialogDeps()
	projAvail := deps.ProjectAvailable()
	var entries []mcpdialog.ServerEntry
	if nk, ok := deps.(mcpNoKeychainLister); ok {
		entries = nk.ListServersNoKeychain()
	} else {
		entries = deps.ListServers()
	}
	var endpoints map[string]string
	if el, ok := deps.(mcpOAuthEndpointLister); ok {
		endpoints = el.MCPOAuthEndpoints()
	}
	items := make([]protocol.MCPServerItem, 0, len(entries))
	for _, e := range entries {
		var formPtr *protocol.MCPServerForm
		if e.Editable {
			if f, ok := deps.GetServer(e.Name); ok {
				formPtr = &protocol.MCPServerForm{
					Name:                   f.Name,
					Transport:              f.Transport,
					Command:                f.Command,
					Args:                   f.Args,
					URL:                    f.URL,
					Env:                    f.Env,
					Headers:                f.Headers,
					Timeout:                f.Timeout,
					Description:            f.Description,
					RunsOn:                 f.RunsOn,
					Trust:                  f.Trust,
					Disabled:               f.Disabled,
					ReadOnlyTools:          f.ReadOnlyTools,
					OAuthClientID:          f.OAuthClientID,
					OAuthScopes:            f.OAuthScopes,
					OAuthRedirectPort:      f.OAuthRedirectPort,
					OAuthClientMetadataURL: f.OAuthClientMetadataURL,
				}
			}
		}
		items = append(items, protocol.MCPServerItem{
			Name:      e.Name,
			Transport: e.Transport,
			Detail:    e.Detail,
			Status:    e.Status,
			LastError: e.LastError,
			ToolCount: e.ToolCount,
			Disabled:  e.Disabled,
			Editable:  e.Editable,
			Source:    e.Source,
			Scope:     e.Scope.String(),
			Form:      formPtr,
		})
	}
	ms.opMu.Unlock()

	// Probe credential storage outside opMu so a slow or locked OS keyring
	// never blocks turn starts or concurrent session operations.
	for i := range items {
		if tok, bErr := credentials.ResolveMCPServerBearer(ctx, items[i].Name); bErr == nil && strings.TrimSpace(tok) != "" {
			items[i].HasBearerToken = true
		}
		if items[i].Transport != mcpdialog.TransportStdio {
			items[i].HasOAuthToken = agent.HasMatchingMCPOAuthToken(ctx, items[i].Name, endpoints[items[i].Name])
			if sec, sErr := credentials.ResolveMCPServerOAuthClientSecret(ctx, items[i].Name); sErr == nil && strings.TrimSpace(sec) != "" {
				items[i].HasOAuthClientSecret = true
			}
		}
	}
	return protocol.MCPListResult{
		ProjectAvailable: projAvail,
		Servers:          items,
	}, nil
}

type mcpScopeMoveSaver interface {
	SaveServerFromScope(ctx context.Context, originalName string, originalScope config.SettingScope, form mcpdialog.ServerForm, scope config.SettingScope) error
}

func (s *Server) handleMCPSave(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.MCPSaveParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	deps := ms.app.MCPDialogDeps()
	scope, err := resolveEffectiveScope(in.Scope, deps.ProjectAvailable())
	if err != nil {
		return nil, err
	}
	var origScope config.SettingScope
	hasOrigScope := strings.TrimSpace(in.OriginalScope) != ""
	if hasOrigScope {
		origScope, err = resolveEffectiveScope(in.OriginalScope, deps.ProjectAvailable())
		if err != nil {
			return nil, err
		}
	}
	form := mcpdialog.ServerForm{
		Name:                   in.Form.Name,
		Transport:              in.Form.Transport,
		Command:                in.Form.Command,
		Args:                   in.Form.Args,
		URL:                    in.Form.URL,
		Env:                    in.Form.Env,
		Headers:                in.Form.Headers,
		Bearer:                 in.Form.Bearer,
		Timeout:                in.Form.Timeout,
		Description:            in.Form.Description,
		RunsOn:                 in.Form.RunsOn,
		Trust:                  in.Form.Trust,
		Disabled:               in.Form.Disabled,
		ClearBearer:            in.ClearBearerToken || in.Form.ClearBearerToken,
		ReadOnlyTools:          in.Form.ReadOnlyTools,
		OAuthClientID:          in.Form.OAuthClientID,
		OAuthClientSecret:      in.Form.OAuthClientSecret,
		ClearOAuthClientSecret: in.Form.ClearOAuthClientSecret,
		OAuthScopes:            in.Form.OAuthScopes,
		OAuthRedirectPort:      in.Form.OAuthRedirectPort,
		OAuthClientMetadataURL: in.Form.OAuthClientMetadataURL,
	}
	if err := ms.withIdleOp(func() error {
		if hasOrigScope {
			if mover, ok := deps.(mcpScopeMoveSaver); ok {
				return mover.SaveServerFromScope(ctx, in.OriginalName, origScope, form, scope)
			}
		}
		return deps.SaveServer(ctx, in.OriginalName, form, scope)
	}); err != nil {
		return nil, err
	}
	fanoutScope := scope
	if hasOrigScope && origScope == config.ScopeGlobal {
		fanoutScope = config.ScopeGlobal
	}
	s.scheduleMCPReloadForOtherSessions(ms.id, fanoutScope, ms.workspaceKey())
	return protocol.OKResult{OK: true}, nil
}

func (s *Server) handleMCPRemove(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.MCPNameParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	scope := config.ScopeGlobal
	if err := ms.withIdleOp(func() error {
		if ms.eng != nil && ms.eng.Docs != nil {
			scope = ms.eng.Docs.MCPServerScope(in.Name)
		}
		return ms.app.MCPDialogDeps().RemoveServer(ctx, in.Name)
	}); err != nil {
		return nil, err
	}
	s.scheduleMCPReloadForOtherSessions(ms.id, scope, ms.workspaceKey())
	return protocol.OKResult{OK: true}, nil
}

func (s *Server) handleMCPToggle(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.MCPToggleParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	scope := config.ScopeGlobal
	if err := ms.withIdleOp(func() error {
		if ms.eng != nil && ms.eng.Docs != nil {
			scope = ms.eng.Docs.MCPServerScope(in.Name)
		}
		return ms.app.MCPDialogDeps().SetDisabled(ctx, in.Name, in.Disabled)
	}); err != nil {
		return nil, err
	}
	s.scheduleMCPReloadForOtherSessions(ms.id, scope, ms.workspaceKey())
	return protocol.OKResult{OK: true}, nil
}

func (s *Server) handleMCPReload(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.SessionIDParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	var status string
	if err := ms.withIdleOp(func() error {
		if ms.eng != nil && ms.eng.Docs != nil {
			ms.eng.Docs.Refresh()
		}
		var rErr error
		status, rErr = ms.app.MCPDialogDeps().Reload(ctx)
		return rErr
	}); err != nil {
		return nil, err
	}
	s.scheduleMCPReloadForOtherSessions(ms.id, config.ScopeGlobal, "")
	return protocol.OKResult{OK: true, Info: status}, nil
}

func (s *Server) handleMCPOAuthStart(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.MCPOAuthStartParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	if err := ms.waitWarmup(ctx); err != nil {
		return nil, err
	}
	deps := ms.app.MCPDialogDeps()
	var start mcpdialog.OAuthStartInfo
	if starter, ok := deps.(mcpOAuthTargetStarter); ok {
		ms.opMu.Lock()
		target, snapErr := starter.SnapshotOAuthTarget(in.Name)
		ms.opMu.Unlock()
		if snapErr != nil {
			return nil, snapErr
		}
		// The reload is scheduled, not run inline: onSuccess executes inside
		// the flow's completion, and taking opMu there would deadlock against
		// a dialog op that holds opMu while cancelling this server's flows.
		start, err = starter.StartOAuthTarget(ctx, target, func(context.Context) error {
			scope := config.ScopeGlobal
			if ms.eng != nil && ms.eng.Docs != nil {
				scope = ms.eng.Docs.MCPServerScope(in.Name)
			}
			ms.scheduleMCPOAuthReload(deps.Reload)
			s.scheduleMCPReloadForOtherSessions(ms.id, scope, ms.workspaceKey())
			return nil
		})
	} else {
		start, err = deps.StartOAuth(ctx, in.Name)
	}
	if err != nil {
		return nil, err
	}
	var expires string
	if !start.ExpiresAt.IsZero() {
		expires = start.ExpiresAt.UTC().Format(time.RFC3339)
	}
	return protocol.MCPOAuthStartResult{
		FlowID:      start.FlowID,
		ServerName:  start.ServerName,
		AuthURL:     start.AuthURL,
		RedirectURL: start.RedirectURL,
		ExpiresAt:   expires,
	}, nil
}

func (s *Server) handleMCPOAuthWait(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.MCPOAuthWaitParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	if err := ms.waitWarmup(ctx); err != nil {
		return nil, err
	}
	if err := ms.app.MCPDialogDeps().WaitOAuth(ctx, in.FlowID); err != nil {
		return nil, err
	}
	return protocol.OKResult{OK: true}, nil
}

func (s *Server) handleMCPOAuthComplete(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.MCPOAuthCompleteParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	if err := ms.waitWarmup(ctx); err != nil {
		return nil, err
	}
	if err := ms.app.MCPDialogDeps().CompleteOAuth(ctx, in.FlowID, in.CallbackURL); err != nil {
		return nil, err
	}
	return protocol.OKResult{OK: true}, nil
}

func (s *Server) handleMCPOAuthCancel(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.MCPOAuthCancelParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	if err := ms.waitWarmup(ctx); err != nil {
		return nil, err
	}
	ms.app.MCPDialogDeps().CancelOAuth(in.FlowID)
	return protocol.OKResult{OK: true}, nil
}

func (s *Server) handleMCPOAuthLogout(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.MCPOAuthLogoutParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	scope := config.ScopeGlobal
	if err := ms.withIdleOp(func() error {
		if ms.eng != nil && ms.eng.Docs != nil {
			scope = ms.eng.Docs.MCPServerScope(in.Name)
		}
		return ms.app.MCPDialogDeps().LogoutOAuth(ctx, in.Name)
	}); err != nil {
		return nil, err
	}
	s.scheduleMCPReloadForOtherSessions(ms.id, scope, ms.workspaceKey())
	return protocol.OKResult{OK: true}, nil
}

func (s *Server) handleToolsList(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.SessionIDParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	if err := ms.waitWarmup(ctx); err != nil {
		return nil, err
	}
	// BuiltinTools reads catalog flags that settings rebuilds mutate, so it runs
	// under opMu. ServerTools issues tools/list RPCs to every connected MCP
	// server and must not hold opMu: a slow server would block turn starts and
	// every dialog mutation. The MCP manager pointer is fixed for the App's
	// lifetime and snapshots its own state under its internal lock.
	deps := ms.app.ToolsDialogDeps()
	ms.opMu.Lock()
	builtins := deps.BuiltinTools()
	ms.opMu.Unlock()

	bItems := make([]protocol.BuiltinToolItem, 0, len(builtins))
	for _, b := range builtins {
		bItems = append(bItems, protocol.BuiltinToolItem{
			Name:        b.Name,
			Description: b.Description,
			Source:      b.Source,
		})
	}
	groups := deps.ServerTools(ctx)
	gItems := make([]protocol.MCPToolGroup, 0, len(groups))
	for _, g := range groups {
		tools := make([]protocol.MCPToolItem, 0, len(g.Tools))
		for _, t := range g.Tools {
			tools = append(tools, protocol.MCPToolItem{
				Name:                t.Name,
				WireName:            t.WireName,
				Description:         t.Description,
				Enabled:             t.Enabled,
				ReadOnly:            t.ReadOnly,
				ReadOnlyFromHint:    t.ReadOnlyFromHint,
				ReadOnlyFromPattern: t.ReadOnlyFromPattern,
			})
		}
		gItems = append(gItems, protocol.MCPToolGroup{
			Server: g.Server,
			Status: g.Status,
			Err:    g.Err,
			Scope:  g.Scope.String(),
			Trust:  g.Trust,
			Tools:  tools,
		})
	}
	return protocol.ToolsListResult{Builtins: bItems, Servers: gItems}, nil
}

func (s *Server) handleToolsToggle(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.ToolsToggleParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	deps := ms.app.ToolsDialogDeps()
	scope := config.ScopeGlobal
	if err := ms.withIdleOp(func() error {
		if ms.eng != nil && ms.eng.Docs != nil {
			scope = ms.eng.Docs.MCPServerScope(in.Server)
		}
		if in.Enabled != nil {
			if tErr := deps.SetToolEnabled(ctx, in.Server, in.Tool, *in.Enabled); tErr != nil {
				return tErr
			}
		}
		if in.ReadOnly != nil {
			if rErr := deps.SetToolReadOnly(ctx, in.Server, in.Tool, *in.ReadOnly); rErr != nil {
				return rErr
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if in.ReadOnly != nil {
		// ReadOnly changes require re-constructing DiscoveredTools via ReloadMCP;
		// Enabled-only filter toggles propagate automatically via onSettingsChanged
		// -> RebuildRunner -> RefreshMCPToolFilters without reconnecting.
		s.scheduleMCPReloadForOtherSessions(ms.id, scope, ms.workspaceKey())
	}
	return protocol.OKResult{OK: true}, nil
}

func (s *Server) handleToolsReload(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.SessionIDParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	if err := ms.withIdleOp(func() error {
		if ms.eng != nil && ms.eng.Docs != nil {
			ms.eng.Docs.Refresh()
		}
		return ms.app.ToolsDialogDeps().ReloadTools(ctx)
	}); err != nil {
		return nil, err
	}
	s.scheduleMCPReloadForOtherSessions(ms.id, config.ScopeGlobal, "")
	return protocol.OKResult{OK: true}, nil
}

func (s *Server) handlePromptsList(_ context.Context, raw json.RawMessage) (any, error) {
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

	deps := ms.app.SystemPromptDialogDeps()
	custom, err := deps.ListCustomPrompts()
	if err != nil {
		return nil, err
	}
	if custom == nil {
		custom = []string{}
	}
	sorted := config.SortedSystemPromptPresets()
	presets := make([]protocol.SystemPromptPresetItem, 0, len(sorted))
	for _, p := range sorted {
		presets = append(presets, protocol.SystemPromptPresetItem{
			ID:          p.ID,
			Label:       p.Label,
			Personality: p.Personality,
			Variant:     p.Variant,
		})
	}
	var globalID, projectID string
	if ms.eng != nil && ms.eng.Docs != nil {
		if g := ms.eng.Docs.GlobalSnapshot(); g != nil {
			globalID = config.ProjectSystemPromptPresetID(g)
		}
		if p := ms.eng.Docs.ProjectSnapshot(); p != nil {
			projectID = config.ProjectSystemPromptPresetID(p)
		}
	}
	return protocol.PromptsListResult{
		CurrentID:        deps.CurrentPresetID(),
		GlobalID:         globalID,
		ProjectID:        projectID,
		ProjectAvailable: deps.ProjectAvailable(),
		Presets:          presets,
		CustomNames:      custom,
	}, nil
}

func (s *Server) handlePromptsGet(_ context.Context, raw json.RawMessage) (any, error) {
	var in protocol.PromptsGetParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	body, err := ms.app.SystemPromptDialogDeps().LoadCustomPrompt(in.Name)
	if err != nil {
		return nil, err
	}
	return protocol.PromptsGetResult{Name: in.Name, Body: body}, nil
}

func (s *Server) handlePromptsSelect(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.PromptsSelectParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	deps := ms.app.SystemPromptDialogDeps()
	scope, err := resolveEffectiveScope(in.Scope, deps.ProjectAvailable())
	if err != nil {
		return nil, err
	}
	// Validate preset / custom prompt file outside session locks so disk I/O
	// never holds opMu or ms.mu and invalid names fail synchronously mid-turn.
	validatedPreset, err := validatePresetID(deps, in.PresetID)
	if err != nil {
		return nil, err
	}
	busy, err := ms.lockOpState(ctx)
	if err != nil {
		return nil, err
	}
	defer ms.opMu.Unlock()

	if busy {
		ms.stagePending(pendingEntry{
			kind:     pendingKindPrompt,
			presetID: validatedPreset,
			scope:    scope,
		})
		st := ms.emitCurrentStatus()
		return protocol.PromptsSelectResult{
			Info:     "System prompt queued for next turn",
			Status:   st,
			Deferred: true,
		}, nil
	}

	ms.applyPendingNextTurnLocked(ctx)
	info, aErr := deps.ApplyPreset(ctx, validatedPreset, scope)
	if aErr != nil {
		return nil, aErr
	}
	st := ms.emitCurrentStatus()
	return protocol.PromptsSelectResult{Info: info, Status: st}, nil
}

func (s *Server) handlePromptsSave(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.PromptsSaveParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	deps := ms.app.SystemPromptDialogDeps()
	var info string
	if err := ms.withIdleOp(func() error {
		var pErr error
		switch {
		case strings.TrimSpace(in.RenameFrom) != "":
			if in.Body != "" {
				if _, vErr := customprompt.ValidateBody(in.Body); vErr != nil {
					return vErr
				}
			}
			renameInfo, rErr := deps.RenameCustomPrompt(ctx, in.RenameFrom, in.Name)
			if rErr != nil {
				return rErr
			}
			if in.Body != "" {
				saveInfo, sErr := deps.SaveCustomPrompt(ctx, in.Name, in.Body, false)
				if sErr != nil {
					return sErr
				}
				info = strings.TrimSpace(renameInfo + " " + saveInfo)
			} else {
				info = renameInfo
			}
		case strings.TrimSpace(in.ImportPath) != "":
			info, pErr = deps.ImportCustomPrompt(ctx, in.Name, in.ImportPath, in.Create)
		default:
			info, pErr = deps.SaveCustomPrompt(ctx, in.Name, in.Body, in.Create)
		}
		return pErr
	}); err != nil {
		return nil, err
	}
	return protocol.OKResult{OK: true, Info: info}, nil
}

func (s *Server) handlePromptsDelete(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.PromptsDeleteParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	var info string
	if err := ms.withIdleOp(func() error {
		var dErr error
		info, dErr = ms.app.SystemPromptDialogDeps().DeleteCustomPrompt(ctx, in.Name)
		return dErr
	}); err != nil {
		return nil, err
	}
	return protocol.OKResult{OK: true, Info: info}, nil
}

func (s *Server) handleBgProcList(_ context.Context, raw json.RawMessage) (any, error) {
	var in protocol.SessionIDParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	procs := ms.app.ListBackgroundProcesses()
	items := make([]protocol.BgProcItem, 0, len(procs))
	for _, p := range procs {
		items = append(items, protocol.BgProcItem{
			PID:       p.PID,
			PGID:      p.PGID,
			Command:   p.Command,
			StartedAt: p.StartedAt.UTC().Format(time.RFC3339),
			Status:    string(p.Status),
			ExitCode:  p.ExitCode,
			LogPath:   p.LogPath,
		})
	}
	return protocol.BgProcListResult{Processes: items}, nil
}

func (s *Server) handleBgProcOutput(_ context.Context, raw json.RawMessage) (any, error) {
	var in protocol.BgProcPIDParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	return protocol.BgProcOutputResult{
		PID:    in.PID,
		Output: ms.app.BackgroundProcessOutput(in.PID),
	}, nil
}

func (s *Server) handleBgProcKill(_ context.Context, raw json.RawMessage) (any, error) {
	var in protocol.BgProcPIDParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	if err := ms.app.KillBackgroundProcess(in.PID); err != nil {
		return nil, err
	}
	return protocol.OKResult{OK: true}, nil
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

func (s *Server) handleMemoryGet(_ context.Context, raw json.RawMessage) (any, error) {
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

	h := ms.app.SlashHooks()
	if h == nil {
		return nil, fmt.Errorf("session hooks unavailable")
	}
	rawEntries, rawUsage, err := h.ListMemories()
	if err != nil {
		return nil, err
	}
	entries := make([]protocol.MemoryEntryItem, 0, len(rawEntries))
	for i, e := range rawEntries {
		date := ""
		if !e.Date.IsZero() {
			date = e.Date.Format("2006-01-02")
		}
		entries = append(entries, protocol.MemoryEntryItem{
			Index: i + 1,
			Scope: e.Scope.String(),
			Path:  e.Path,
			Text:  e.Text,
			Date:  date,
		})
	}
	usage := make([]protocol.MemoryUsageItem, 0, len(rawUsage))
	for _, u := range rawUsage {
		usage = append(usage, protocol.MemoryUsageItem{
			Scope:    u.Scope.String(),
			Path:     u.Path,
			Runes:    u.Runes,
			MaxRunes: u.MaxRunes,
		})
	}
	projAvail := ms.app.SettingsDialogDeps().ProjectAvailable()
	return protocol.MemoryGetResult{
		ProjectAvailable: projAvail,
		ReadOnly:         h.ReadOnlyActive(),
		Entries:          entries,
		Usage:            usage,
		Constraints:      h.ListConstraints(),
	}, nil
}

func (s *Server) handleMemoryMutate(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.MemoryMutateParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	h := ms.app.SlashHooks()
	if h == nil {
		return nil, fmt.Errorf("session hooks unavailable")
	}
	projAvail := ms.app.SettingsDialogDeps().ProjectAvailable()
	action := strings.TrimSpace(in.Action)
	if action == memoryActionCompactPreview {
		// The preview is an LLM call that can take many seconds, so it must not
		// run under opMu (see ensureIdle).
		scope, sErr := memoryScope(in.Scope, projAvail)
		if sErr != nil {
			return nil, sErr
		}
		if iErr := ms.ensureIdle(); iErr != nil {
			return nil, iErr
		}
		preview, mErr := h.PreviewMemoryCompact(ctx, scope)
		if mErr != nil {
			return nil, mErr
		}
		return protocol.OKResult{OK: true, Info: preview}, nil
	}
	var info string
	if err := ms.withIdleOp(func() error {
		switch action {
		case "add":
			text := strings.TrimSpace(in.Text)
			if text == "" {
				return &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "text is required"}
			}
			scope, sErr := memoryScope(in.Scope, projAvail)
			if sErr != nil {
				return sErr
			}
			p, mErr := h.AddMemory(ctx, text, scope)
			if mErr != nil {
				return mErr
			}
			info = fmt.Sprintf("Saved memory to %s.", p)
		case "remove":
			if in.Index <= 0 {
				return &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "index must be >= 1"}
			}
			removed, mErr := h.RemoveMemory(ctx, in.Index)
			if mErr != nil {
				return mErr
			}
			info = fmt.Sprintf("Removed memory: %s", removed)
		case "compactApply":
			p, mErr := h.ApplyMemoryCompact(ctx)
			if mErr != nil {
				return mErr
			}
			info = fmt.Sprintf("Compacted memory in %s.", p)
		case "compactAbort":
			if mErr := h.AbortMemoryCompact(); mErr != nil {
				return mErr
			}
			info = "Discarded pending memory compaction."
		case "reload":
			if mErr := h.ReloadSystemInstruction(ctx); mErr != nil {
				return mErr
			}
			info = "Reloaded memory and system instruction."
		case "constraintAdd":
			text := strings.TrimSpace(in.Text)
			if text == "" {
				return &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "text is required"}
			}
			if mErr := h.AddConstraint(text); mErr != nil {
				return mErr
			}
			info = "Added standing constraint."
		case "constraintsClear":
			if mErr := h.ClearConstraints(); mErr != nil {
				return mErr
			}
			info = "Cleared standing constraints."
		case "setReadOnly":
			if mErr := h.SetReadOnly(in.ReadOnly); mErr != nil {
				return mErr
			}
			if in.ReadOnly {
				info = "Read-only posture enabled for this session."
			} else {
				info = "Read-only posture disabled for this session."
			}
		default:
			return &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: fmt.Sprintf("unknown memory action %q", in.Action)}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return protocol.OKResult{OK: true, Info: info}, nil
}

// memoryActionCompactPreview and hooksActionTest name the memory/mutate and
// hooks/mutate actions that do slow I/O and therefore run outside opMu.
const (
	memoryActionCompactPreview = "compactPreview"
	hooksActionTest            = "test"
)

// memoryScope maps the wire scope of a memory/mutate request to a settings
// scope. Anything but "project" is global; project requires a workspace.
func memoryScope(raw string, projectAvailable bool) (config.SettingScope, error) {
	if !strings.EqualFold(strings.TrimSpace(raw), "project") {
		return config.ScopeGlobal, nil
	}
	if !projectAvailable {
		return config.ScopeGlobal, &jsonrpc.RPCError{Code: protocol.ErrCodeWorkspaceReq, Message: config.ErrNoProjectScope.Error()}
	}
	return config.ScopeProject, nil
}

func (s *Server) handleHooksList(_ context.Context, raw json.RawMessage) (any, error) {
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

	h := ms.app.SlashHooks()
	if h == nil {
		return nil, fmt.Errorf("session hooks unavailable")
	}
	globalEnabled := true
	if ms.eng != nil && ms.eng.Runner != nil {
		if reg := ms.eng.Runner.HooksRegistry(); reg != nil {
			globalEnabled = reg.IsGlobalEnabled()
		}
	}
	list := h.HooksList()
	items := make([]protocol.HookInfoItem, 0, len(list))
	for _, info := range list {
		items = append(items, protocol.HookInfoItem{
			Event:       string(info.Event),
			Matcher:     info.Matcher,
			Sequential:  info.Sequential,
			Name:        info.Name,
			Command:     info.Command,
			Source:      string(info.Source),
			Enabled:     info.Enabled,
			Trusted:     info.Trusted,
			Timeout:     info.Timeout,
			Description: info.Description,
			RunsOn:      info.RunsOn,
		})
	}
	return protocol.HooksListResult{
		GlobalEnabled: globalEnabled,
		Hooks:         items,
	}, nil
}

func (s *Server) handleHooksMutate(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.HooksMutateParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	h := ms.app.SlashHooks()
	if h == nil {
		return nil, fmt.Errorf("session hooks unavailable")
	}
	action := strings.TrimSpace(in.Action)
	if action == hooksActionTest {
		// A hook test runs a user subprocess bounded only by the hook timeout,
		// so it must not run under opMu (see ensureIdle).
		name := strings.TrimSpace(in.Name)
		if name == "" {
			name = strings.TrimSpace(in.Command)
		}
		if name == "" {
			return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "name is required"}
		}
		if iErr := ms.ensureIdle(); iErr != nil {
			return nil, iErr
		}
		out, mErr := ms.app.TestHookMatch(ctx, name, in.Event, in.Source, in.Command)
		if mErr != nil {
			return nil, mErr
		}
		return protocol.OKResult{OK: true, Info: out}, nil
	}
	var info string
	if err := ms.withIdleOp(func() error {
		switch action {
		case "enable":
			name := strings.TrimSpace(in.Name)
			if name == "" {
				return &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "name is required"}
			}
			h.SetHookEnabled(name, true)
			info = fmt.Sprintf("Hook %q enabled.", name)
		case "disable":
			name := strings.TrimSpace(in.Name)
			if name == "" {
				return &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "name is required"}
			}
			h.SetHookEnabled(name, false)
			info = fmt.Sprintf("Hook %q disabled.", name)
		case "enableAll":
			h.SetHooksGlobalEnabled(true)
			info = "All lifecycle hooks enabled."
		case "disableAll":
			h.SetHooksGlobalEnabled(false)
			info = "All lifecycle hooks disabled."
		case "trust":
			name := strings.TrimSpace(in.Name)
			if name == "" {
				name = strings.TrimSpace(in.Command)
			}
			if name == "" {
				return &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "name is required"}
			}
			if mErr := ms.app.TrustHookMatch(name, in.Event, in.Source, in.Command); mErr != nil {
				return mErr
			}
			info = fmt.Sprintf("Trusted project hook %q.", name)
		case "trustAll":
			if mErr := h.TrustAllHooks(); mErr != nil {
				return mErr
			}
			info = "Trusted all project hooks for this workspace."
		case "reload":
			msg, mErr := h.ReloadHooks(ctx)
			if mErr != nil {
				return mErr
			}
			info = msg
		default:
			return &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: fmt.Sprintf("unknown hooks action %q", in.Action)}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return protocol.OKResult{OK: true, Info: info}, nil
}

func (s *Server) handleCatalogGet(_ context.Context, raw json.RawMessage) (any, error) {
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

	h := ms.app.SlashHooks()
	if h == nil {
		return nil, fmt.Errorf("session hooks unavailable")
	}
	rawSkills := h.SkillList()
	skillsOut := make([]protocol.SkillInfoItem, 0, len(rawSkills))
	for _, sk := range rawSkills {
		skillsOut = append(skillsOut, protocol.SkillInfoItem{
			Name:          sk.Name,
			Description:   sk.Description,
			Location:      sk.Location,
			Disabled:      sk.Disabled,
			IsBuiltin:     sk.IsBuiltin,
			ExtensionName: sk.ExtensionName,
			ProjectScoped: sk.ProjectScoped,
		})
	}
	rawAgents := h.AgentList()
	agentsOut := make([]protocol.AgentInfoItem, 0, len(rawAgents))
	for _, ag := range rawAgents {
		agentsOut = append(agentsOut, protocol.AgentInfoItem{
			Name:        ag.Name,
			DisplayName: ag.DisplayName,
			Description: ag.Description,
			Kind:        ag.Kind,
			Location:    ag.Location,
		})
	}
	return protocol.CatalogGetResult{
		SkillsEnabled: h.SkillsEnabled(),
		Skills:        skillsOut,
		Agents:        agentsOut,
	}, nil
}

func (s *Server) handleCatalogReload(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.CatalogReloadParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	h := ms.app.SlashHooks()
	if h == nil {
		return nil, fmt.Errorf("session hooks unavailable")
	}
	var parts []string
	if err := ms.withIdleOp(func() error {
		target := strings.ToLower(strings.TrimSpace(in.Target))
		if target == "" {
			target = "all"
		}
		switch target {
		case "skills", "agents", "all":
		default:
			return &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: fmt.Sprintf("unknown catalog target %q", in.Target)}
		}
		if target == "skills" || target == "all" {
			msg, rErr := h.ReloadSkills(ctx)
			if rErr != nil {
				return rErr
			}
			if msg != "" {
				parts = append(parts, msg)
			}
		}
		if target == "agents" || target == "all" {
			summary, rErr := h.ReloadAgents(ctx)
			if rErr != nil {
				return rErr
			}
			parts = append(parts, fmt.Sprintf("Loaded %d local agent(s).", summary.TotalLoaded))
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return protocol.OKResult{OK: true, Info: strings.Join(parts, " ")}, nil
}
