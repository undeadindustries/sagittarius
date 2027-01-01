package agent

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/customprompt"
	"github.com/undeadindustries/sagittarius/internal/goal"
	"github.com/undeadindustries/sagittarius/internal/grill"
	"github.com/undeadindustries/sagittarius/internal/modes"
	"github.com/undeadindustries/sagittarius/internal/prompt"
	"github.com/undeadindustries/sagittarius/internal/tools"
)

// MarkSystemInstructionDirty records that MEMORY.md was modified by save_memory
// so the next rebuild point re-reads it from disk without breaking the prompt
// prefix cache mid-task.
func (r *Runner) MarkSystemInstructionDirty() {
	r.modelMu.Lock()
	r.systemDirty = true
	r.modelMu.Unlock()
}

func (r *Runner) flushDirtyMemoryIfNeeded() {
	r.modelMu.RLock()
	dirty := r.systemDirty
	r.modelMu.RUnlock()
	if !dirty {
		return
	}
	var memory string
	var files []string
	var err error
	if r.isolated {
		memory, files, err = DiscoverIsolatedSystemInstructionAndFilesWithHost(r.workDir, r.hostOrLocal())
	} else {
		memory, files, err = DiscoverSystemInstructionAndFilesWithHostAndDir(r.workDir, r.ProjectDirName(), r.hostOrLocal())
	}
	if err != nil {
		slog.Warn("system: failed to reload dirty memory at rebuild point", "error", err)
		return
	}
	r.modelMu.Lock()
	r.memory = memory
	r.loadedMemoryFiles = files
	r.systemDirty = false
	r.modelMu.Unlock()
}

// refreshSystemAtRebuild flushes any deferred model-initiated system updates
// (scratchpad, save_memory) at a natural cache-miss boundary and notes the
// expected prefix break reason.
func (r *Runner) refreshSystemAtRebuild(reason string) {
	if reason != "" {
		r.prefixDet.noteExpectedBreak(reason)
	}
	r.applyModeSystemSuffix()
}

// rebuildSystem recomposes the base prompt (personality + memory) and then the
// full system instruction (base + mode suffix). Call it whenever the model,
// provider, settings, mode, or memory change.
func (r *Runner) rebuildSystem() {
	r.rebuildBasePrompt()
	r.applyModeSystemSuffix()
}

// loadStoredCustomPrompt is the production custom prompt loader. It resolves
// the store on each call so SAGITTARIUS_HOME is honored; it runs only when the
// selected name changes or on an explicit reload, never per round.
func loadStoredCustomPrompt(name string) (string, error) {
	store, err := customprompt.DefaultStore()
	if err != nil {
		return "", err
	}
	return store.Load(name)
}

// customPromptBodyFor returns the cached text of the named custom prompt,
// loading it when the name differs from the cached one. A load failure is
// cached as "" so the built-in prompt is used and the warning fires once per
// name, not on every rebuild. The file read happens outside modelMu.
func (r *Runner) customPromptBodyFor(name string) string {
	r.modelMu.RLock()
	cached := r.customPromptCached && r.customPromptName == name
	body := r.customPromptBody
	r.modelMu.RUnlock()
	if cached {
		return body
	}

	var notice string
	if name != "" {
		var err error
		body, err = r.loadCustomPrompt(name)
		if err != nil {
			body = ""
			slog.Warn("system prompt: custom prompt unavailable, using built-in prompt", "name", name, "error", err)
			notice = fmt.Sprintf("Custom system prompt %q could not be loaded (%v). Using the built-in prompt.", name, err)
		}
	} else {
		body = ""
	}

	r.modelMu.Lock()
	r.customPromptName = name
	r.customPromptBody = body
	r.customPromptCached = true
	if notice != "" {
		r.customPromptNotice = notice
	}
	r.modelMu.Unlock()
	return body
}

// takeCustomPromptNotice returns and clears the pending fallback warning.
func (r *Runner) takeCustomPromptNotice() string {
	r.modelMu.Lock()
	defer r.modelMu.Unlock()
	n := r.customPromptNotice
	r.customPromptNotice = ""
	return n
}

// SystemPrompt returns the runner's currently composed system instruction.
func (r *Runner) SystemPrompt() string {
	if r == nil {
		return ""
	}
	r.modelMu.RLock()
	defer r.modelMu.RUnlock()
	return r.system
}

// ActiveCustomPrompt returns the name of the custom prompt in the current
// system instruction, or "" when a built-in prompt is in use (including the
// fallback after a failed load).
func (r *Runner) ActiveCustomPrompt() string {
	if r.InteractionMode() == modes.ModeTeamLead {
		return ""
	}
	r.modelMu.RLock()
	defer r.modelMu.RUnlock()
	if r.systemPromptOverride != "" || r.customPromptBody == "" {
		return ""
	}
	return r.customPromptName
}

// EffectivePersonaPreset returns the live resolved system-prompt preset or
// custom prompt name for the runner's current (provider, model).
func (r *Runner) EffectivePersonaPreset() string {
	if r == nil {
		return ""
	}
	if r.InteractionMode() == modes.ModeTeamLead {
		return config.PersonalityTeamLead
	}
	return config.EffectiveSystemPromptID(r.settingsSnapshot(), r.activeProviderID(), r.Model())
}

// SyncRecorderPersonaPreset updates the session recorder's in-memory
// PersonaPreset so child subagents and rotated sessions reflect mid-session
// system-prompt or provider/model persona changes.
func (r *Runner) SyncRecorderPersonaPreset() {
	if r == nil || r.sessionRecorder == nil {
		return
	}
	r.sessionRecorder.SetPersonaPreset(r.EffectivePersonaPreset())
}

// rebuildBasePrompt resolves the custom prompt or the personality and variant
// for the live (provider, model), builds the prompt with an honest identity
// line, and concatenates the AGENTS.md memory. The result is stored in
// systemBase (mode suffix is appended separately by applyModeSystemSuffix).
func (r *Runner) rebuildBasePrompt() {
	r.flushDirtyMemoryIfNeeded()
	if r.systemPromptOverride != "" {
		r.modelMu.Lock()
		r.systemBase = r.systemPromptOverride
		r.modelMu.Unlock()
		return
	}

	r.modelMu.RLock()
	model := r.model
	memory := r.memory
	toolsDisabled := r.toolsDisabled
	r.modelMu.RUnlock()

	settings := r.settingsSnapshot()
	providerID := r.activeProviderID()

	toolNames := r.toolDeclarationNames()
	isTeamLead := r.InteractionMode() == modes.ModeTeamLead
	var customBody string
	personality := prompt.Personality(config.ResolvePersonality(settings, providerID, model))
	if isTeamLead {
		personality = prompt.PersonalityTeamLead
	} else {
		customBody = r.customPromptBodyFor(config.ResolveCustomPrompt(settings, providerID, model))
	}
	plansDisplay := ""
	projDirName := r.ProjectDirName()
	if r.workspace != nil {
		plansDisplay = r.workspace.PlansDisplayDir()
		projDirName = r.workspace.ProjectDirName()
	}
	base := prompt.Build(prompt.Options{
		CustomBody:    customBody,
		ToolsDisabled: toolsDisabled,
		Personality:   personality,
		Variant:       prompt.Variant(config.ResolveVariant(settings, providerID, model)),
		Identity: prompt.Identity{
			Model:        model,
			ProviderName: r.providerDisplayName(providerID),
		},
		ToolNames:       toolNames,
		Interactive:     r.interactive,
		IsGitRepo:       isGitRepoWithHost(r.workDir, r.hostOrLocal()),
		OS:              r.hostOS(),
		EditEnabled:     containsString(toolNames, tools.EditToolName),
		SymbolsEnabled:  containsString(toolNames, tools.FindSymbolToolName),
		MemoryEnabled:   containsString(toolNames, tools.SaveMemoryToolName),
		PlansDirDisplay: plansDisplay,
		ProjectDirName:  projDirName,
		// Resolved from the live registry rather than settings so a /settings
		// toggle or a subagent's OmitSessionTools registry cannot leave the
		// prompt teaching a tool the model has no way to call (AD-074, AD-078).
		ScratchpadEnabled: containsString(toolNames, tools.UpdateScratchpadToolName),
		WaitUntilEnabled:  containsString(toolNames, tools.WaitUntilToolName),
		SkillsAvailable:   containsString(toolNames, tools.ActivateSkillToolName) && r.skillCount() > 0,
		TaskEnabled:       containsString(toolNames, tools.TaskToolName),
		CodeTaskEnabled:   containsString(toolNames, tools.CodeTaskToolName),
		Environment:       r.environment(),
	})

	if memory = strings.TrimSpace(memory); memory != "" {
		base = strings.TrimRight(base, "\n") + "\n\n" + memory
	}

	r.modelMu.Lock()
	r.systemBase = base
	r.modelMu.Unlock()
}

func (r *Runner) applyModeSystemSuffix() {
	r.modelMu.RLock()
	dirty := r.systemDirty
	toolsEnabled := !r.toolsDisabled
	r.modelMu.RUnlock()
	if dirty {
		r.rebuildBasePrompt()
	}
	if r.systemPromptOverride != "" {
		r.modelMu.Lock()
		r.system = r.systemBase
		r.modelMu.Unlock()
		r.cachedRawOverhead.Store(0)
		return
	}

	promptPaths := modes.PromptPaths{ProjectDirName: r.ProjectDirName()}
	if r.workspace != nil {
		promptPaths.PlansDirDisplay = r.workspace.PlansDisplayDir()
		promptPaths.ProjectDirName = r.workspace.ProjectDirName()
	}

	var suffix string
	if r.InteractionMode() == modes.ModeTeamLead {
		if tc := r.TeamController(); tc != nil {
			if roster, allowCreate, ok := tc.TeamRosterPrompt(); ok {
				suffix = modes.TeamLeadSystemPromptSuffixWithPaths(r.sagittariusSettings(), toolsEnabled, allowCreate, promptPaths)
				if roster != "" {
					suffix = appendDirective(suffix, roster)
				}
			} else {
				suffix = modes.SystemPromptSuffixWithPaths(modes.ModeTeamLead, r.sagittariusSettings(), toolsEnabled, promptPaths)
			}
		} else {
			suffix = modes.SystemPromptSuffixWithPaths(modes.ModeTeamLead, r.sagittariusSettings(), toolsEnabled, promptPaths)
		}
	} else {
		suffix = modes.SystemPromptSuffixWithPaths(r.InteractionMode(), r.sagittariusSettings(), toolsEnabled, promptPaths)
	}
	// Only inject the interrogation directive while actively grilling. Paused
	// sessions must not steer the model to keep asking questions, and
	// summarizing/complete sessions are past the interview phase.
	if g := r.Grill(); g != nil && g.Status == grill.StatusActive {
		suffix = appendDirective(suffix, grill.Directive(g.Topic, r.grillDirectiveConfig()))
	}
	if ag := r.Goal(); ag != nil && ag.Status == goal.StatusInterviewing {
		grillCfg := r.grillDirectiveConfig()
		specPath := goal.SpecPathForObjective(ag.Objective)
		if promptPaths.PlansDirDisplay != "" {
			specPath = promptPaths.PlansDirDisplay + "/" + goal.SpecFileNameForObjective(ag.Objective)
		}
		suffix = appendDirective(suffix, goal.InterviewDirectiveForSpec(ag.Objective, specPath, grillCfg.MaxQuestions, grillCfg.Recommend))
	}
	// A subagent's charter tells it what it is and what it may touch. It comes
	// before constraints so a standing constraint still has the last word.
	suffix = appendDirective(suffix, r.subagentCharter)
	// The scratchpad is the model's own note, so it sits below the charter (which
	// says what the model is) and above constraints (which outrank everything).
	// syncRenderedScratchpad copies live -> rendered at every rebuild point.
	if pad := r.syncRenderedScratchpad(); pad != "" && toolsEnabled && r.scratchpadToolRegistered() {
		suffix = appendDirective(suffix, renderScratchpadDirective(pad))
	}
	// Standing session constraints go last (highest recency) in the suffix,
	// which is itself appended after systemBase (personality prompt + memory),
	// so they are the final text the model reads and outrank the mode suffix,
	// the grill directive, and the tool-invocation mandate baked into systemBase.
	if constraints := r.Constraints(); len(constraints) > 0 {
		suffix = appendDirective(suffix, renderConstraintsDirective(constraints))
	}

	// Add the read-only gate directive if the durable posture is active.
	r.modelMu.RLock()
	roPosture := r.readOnlyPosture
	sideQuestion := r.sideQuestion
	r.modelMu.RUnlock()

	if roPosture {
		if toolsEnabled {
			suffix = appendDirective(suffix, "**CRITICAL:** You are currently in READ-ONLY INSPECTION MODE. Mutating tools (writing files, making configuration changes, running non-inspection shell commands) are disabled and will be rejected. You MUST NOT attempt to use them. A text-only report of your findings is a correct and complete turn. If the user asks for a change, tell them to run `/readonly off` (or switch to agent mode, which lifts it) — this posture is set deliberately and does not clear on its own. Never tell them to restart.")
		} else {
			suffix = appendDirective(suffix, "**CRITICAL:** You are currently in READ-ONLY INSPECTION MODE. Report findings from the supplied context only and do not propose mutating actions unless the user runs `/readonly off` (or switches to agent mode).")
		}
	}
	if sideQuestion {
		suffix = appendDirective(suffix, prompt.SideQuestionSuffix())
	}

	r.modelMu.Lock()
	base := r.systemBase
	if suffix != "" {
		base = strings.TrimRight(base, "\n") + "\n\n" + suffix
	}
	r.system = base
	r.modelMu.Unlock()
	r.cachedRawOverhead.Store(0)
}

// appendDirective joins a system-prompt directive onto an accumulating suffix,
// keeping one blank line between sections and treating an empty directive as a
// no-op so every call site reads the same.
func appendDirective(suffix, directive string) string {
	if directive == "" {
		return suffix
	}
	if suffix == "" {
		return directive
	}
	return strings.TrimRight(suffix, "\n") + "\n\n" + directive
}

// toolDeclarationNames lists the wire names of the registered tools for the
// prompt's "Available Tools" section.
func (r *Runner) toolDeclarationNames() []string {
	if !r.toolsEnabled() {
		return nil
	}
	decls := r.toolRegistry().ListDeclarationsForMode(r.InteractionMode())
	names := make([]string, 0, len(decls))
	for _, d := range decls {
		if d.Name != "" {
			names = append(names, d.Name)
		}
	}
	return names
}

// containsString reports whether target is present in list.
func containsString(list []string, target string) bool {
	for _, v := range list {
		if v == target {
			return true
		}
	}
	return false
}

// isGitRepo reports whether dir (or an ancestor) contains a .git entry.
// environment returns the session's environment snapshot, capturing it on
// first use. Later rebuilds (memory flush, model switch) reuse it so the
// system prompt, which is the provider cache prefix, stays byte-identical.
// Host returns the execution Host bound to this runner, or LocalHost when unset.
func (r *Runner) Host() tools.Host {
	return r.hostOrLocal()
}

func (r *Runner) hostOrLocal() tools.Host {
	if r != nil && r.workspace != nil {
		return r.workspace.Host()
	}
	if r != nil && r.runtime != nil {
		return r.runtime.Host()
	}
	return tools.LocalHost{}
}

func (r *Runner) hostOS() string {
	r.hostOSOnce.Do(func() {
		r.cachedOS = runtime.GOOS
		h := r.hostOrLocal()
		if !isDefaultLocalHost(h) {
			if info, err := h.Info(context.Background()); err == nil && strings.TrimSpace(info.OS) != "" {
				r.cachedOS = strings.TrimSpace(info.OS)
			}
		}
	})
	return r.cachedOS
}

func (r *Runner) environment() *prompt.Environment {
	r.envOnce.Do(func() {
		if r.env == nil {
			env := captureEnvironmentWithHost(context.Background(), r.workDir, r.hostOrLocal())
			r.env = &env
		}
	})
	return r.env
}

func isGitRepoWithHost(dir string, host tools.Host) bool {
	if host == nil {
		host = tools.LocalHost{}
	}
	dir = strings.TrimSpace(dir)
	for dir != "" {
		if _, err := host.Stat(filepath.Join(dir, ".git")); err == nil {
			return true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return false
}
