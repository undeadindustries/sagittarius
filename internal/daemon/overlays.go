package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/undeadindustries/sagittarius/internal/agent"
	"github.com/undeadindustries/sagittarius/internal/bgproc"
	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/session"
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
					if target, ok := sm.LatestUndoTarget(); ok {
						snap.LatestUndo = &protocol.UndoTarget{
							Path:      target.Path,
							Turn:      target.Turn,
							TurnLabel: target.TurnLabel,
						}
					}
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
		snap.GoalSpecPath = cs.GoalSpecPath
		snap.GoalReason = cs.GoalReason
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
	if ms.team != nil {
		ms.team.EnrichStatus(ms, &snap)
	}
	if ms.gchat != nil {
		bridged, configured, st, errText := ms.gchat.SessionStatus(ms.id)
		snap.GoogleChatBridged = bridged
		snap.GoogleChatConfigured = configured
		snap.GoogleChatState = st
		snap.GoogleChatError = errText
	}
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

// resolveChatAwareScope parses "chat" | "project" | "global" for model and
// Orchestrator endpoints, defaulting empty scope to ScopeChat.
func resolveChatAwareScope(raw string, projectAvailable bool) (config.SettingScope, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return config.ScopeChat, nil
	}
	scope, ok := config.ParseSettingScope(trimmed)
	if !ok {
		return config.ScopeChat, &jsonrpc.RPCError{
			Code:    jsonrpc.ErrInvalidParams,
			Message: fmt.Sprintf("unknown scope %q (want chat, project, or global)", raw),
		}
	}
	if scope == config.ScopeProject && !projectAvailable {
		return config.ScopeChat, &jsonrpc.RPCError{
			Code:    protocol.ErrCodeWorkspaceReq,
			Message: config.ErrNoProjectScope.Error(),
		}
	}
	return scope, nil
}

func (s *Server) handleSessionYolo(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.SessionIDParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ms, err := s.lookupSession(in.SessionID)
	if err != nil {
		return nil, err
	}
	if principalFrom(ctx).isGoogleChat() && ms.eng != nil && ms.eng.Runner != nil && ms.eng.Runner.ApprovalMode() != agent.ApprovalYolo {
		return nil, &jsonrpc.RPCError{
			Code:    protocol.ErrCodePermissionDenied,
			Message: "enabling YOLO mode from Google Chat is blocked for security; enable YOLO in Desktop or a local terminal",
		}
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
