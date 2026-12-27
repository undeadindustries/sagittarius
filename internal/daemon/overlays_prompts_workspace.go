package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/customprompt"
	"github.com/undeadindustries/sagittarius/internal/modes"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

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
	var chatID, globalID, projectID string
	if cs := ms.app.ChatSettingsSnapshot(); cs != nil {
		chatID = config.ProjectSystemPromptPresetID(cs)
	}
	if ms.eng != nil && ms.eng.Docs != nil {
		if g := ms.eng.Docs.GlobalSnapshot(); g != nil {
			globalID = config.ProjectSystemPromptPresetID(g)
		}
		if p := ms.eng.Docs.ProjectSnapshot(); p != nil {
			projectID = config.ProjectSystemPromptPresetID(p)
		}
	}
	currentID := deps.CurrentPresetID()
	effectiveMode := modes.ModeAgent
	if ms.eng != nil && ms.eng.Runner != nil {
		effectiveMode = ms.eng.Runner.InteractionMode()
	}
	if ms.hasPending() {
		sim := ms.simulateNextTurn()
		effectiveMode = sim.mode
		if sim.simChat != nil {
			chatID = config.ProjectSystemPromptPresetID(sim.simChat)
		} else {
			chatID = ""
		}
		if sim.simGlobal != nil {
			globalID = config.ProjectSystemPromptPresetID(sim.simGlobal)
		}
		if sim.simProject != nil {
			projectID = config.ProjectSystemPromptPresetID(sim.simProject)
		}
		currentID = config.ProjectSystemPromptPresetID(sim.effective)
	}
	if effectiveMode == modes.ModeTeamLead {
		currentID = config.PersonalityTeamLead
	}
	return protocol.PromptsListResult{
		CurrentID:        currentID,
		ChatID:           chatID,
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
	if err := s.team.CheckHumanMutationAllowed(ms); err != nil {
		return nil, err
	}
	deps := ms.app.SystemPromptDialogDeps()
	scope, err := resolveChatAwareScope(in.Scope, deps.ProjectAvailable())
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

	effectiveMode := modes.ModeAgent
	if ms.eng != nil && ms.eng.Runner != nil {
		effectiveMode = ms.eng.Runner.InteractionMode()
	}
	if busy && ms.hasPending() {
		effectiveMode = ms.simulateNextTurn().mode
	}
	if scope == config.ScopeChat && effectiveMode == modes.ModeTeamLead {
		return nil, &jsonrpc.RPCError{
			Code:    jsonrpc.ErrInvalidParams,
			Message: "Team Lead mode uses the built-in Team Lead system prompt and cannot be changed while in team-lead mode",
		}
	}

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
	if err := s.team.CheckHumanMutationAllowed(ms); err != nil {
		return nil, err
	}
	deps := ms.app.SystemPromptDialogDeps()
	var info string
	var fanFrom, fanTo string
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
			fanFrom, _ = customprompt.NormalizeName(in.RenameFrom)
			fanTo, _ = customprompt.NormalizeName(in.Name)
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
			if pErr == nil {
				fanFrom, _ = customprompt.NormalizeName(in.Name)
				fanTo = fanFrom
			}
		default:
			info, pErr = deps.SaveCustomPrompt(ctx, in.Name, in.Body, in.Create)
			if pErr == nil {
				fanFrom, _ = customprompt.NormalizeName(in.Name)
				fanTo = fanFrom
			}
		}
		return pErr
	}); err != nil {
		return nil, err
	}
	s.fanOutCustomPromptChange(ctx, ms.id, fanFrom, fanTo)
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
	if err := s.team.CheckHumanMutationAllowed(ms); err != nil {
		return nil, err
	}
	normName, _ := customprompt.NormalizeName(in.Name)
	var info string
	if err := ms.withIdleOp(func() error {
		var dErr error
		info, dErr = ms.app.SystemPromptDialogDeps().DeleteCustomPrompt(ctx, in.Name)
		return dErr
	}); err != nil {
		return nil, err
	}
	s.fanOutCustomPromptChange(ctx, ms.id, normName, "")
	return protocol.OKResult{OK: true, Info: info}, nil
}

func (s *Server) fanOutCustomPromptChange(ctx context.Context, originSessionID, from, to string) {
	if s == nil || strings.TrimSpace(from) == "" {
		return
	}
	s.mu.Lock()
	peers := make([]*managedSession, 0, len(s.sessions))
	for id, ms := range s.sessions {
		if ms != nil && id != originSessionID {
			peers = append(peers, ms)
		}
	}
	s.mu.Unlock()

	for _, peer := range peers {
		if peer.opMu.TryLock() {
			changed, _ := peer.app.SyncExternalCustomPromptChange(ctx, from, to)
			peer.opMu.Unlock()
			if changed {
				peer.emitCurrentStatus()
			}
			continue
		}
		p := peer
		p.mu.Lock()
		closed := p.closed
		if !closed {
			p.bgWG.Go(func() {
				p.opMu.Lock()
				changed, _ := p.app.SyncExternalCustomPromptChange(p.ctx, from, to)
				p.opMu.Unlock()
				if changed {
					p.emitCurrentStatus()
				}
			})
		}
		p.mu.Unlock()
	}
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
	if err := s.team.CheckHumanMutationAllowed(ms); err != nil {
		return nil, err
	}
	h := ms.app.SlashHooks()
	if h == nil {
		return nil, fmt.Errorf("session hooks unavailable")
	}
	projAvail := ms.app.SettingsDialogDeps().ProjectAvailable()
	action := strings.TrimSpace(in.Action)
	switch action {
	case "add":
		if sc, sErr := memoryScope(in.Scope, projAvail); sErr == nil && sc == config.ScopeProject {
			if err := s.team.CheckProjectWriteAllowed(ms); err != nil {
				return nil, err
			}
		}
	case "remove", "compactApply":
		if err := s.team.CheckProjectWriteAllowed(ms); err != nil {
			return nil, err
		}
	}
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
	if principalFrom(ctx).isGoogleChat() {
		return nil, &jsonrpc.RPCError{
			Code:    protocol.ErrCodePermissionDenied,
			Message: "modifying lifecycle hooks from Google Chat is blocked for security",
		}
	}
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
