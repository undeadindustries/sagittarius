package agent

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/customprompt"
	"github.com/undeadindustries/sagittarius/internal/goal"
	"github.com/undeadindustries/sagittarius/internal/grill"
	"github.com/undeadindustries/sagittarius/internal/modes"
	"github.com/undeadindustries/sagittarius/internal/planflow"
	"github.com/undeadindustries/sagittarius/internal/tools"
)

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
	return h.startGoal(objective, tokenBudget, goal.StatusActive)
}

func (h *appHooks) StartGoalInterview(objective string, tokenBudget *int) error {
	return h.startGoal(objective, tokenBudget, goal.StatusInterviewing)
}

func (h *appHooks) startGoal(objective string, tokenBudget *int, initialStatus goal.Status) error {
	if h.app == nil || h.app.runner == nil {
		return fmt.Errorf("runner not available")
	}
	if h.app.runner.IsLeasedMember() {
		return fmt.Errorf("session is controlled by Team Lead; /goal is disabled on leased Team Members")
	}
	maxTurns := h.configuredGoalMaxTurns()
	settings := h.app.effectiveSettings()
	if settings != nil && settings.Sagittarius != nil && settings.Sagittarius.Goal != nil {
		if tokenBudget == nil && settings.Sagittarius.Goal.DefaultBudget != nil {
			tokenBudget = settings.Sagittarius.Goal.DefaultBudget
		}
	}

	g := &goal.Goal{
		Objective:        objective,
		Status:           initialStatus,
		StartedAt:        time.Now(),
		TurnCount:        0,
		MaxTurns:         maxTurns,
		TokenBudget:      tokenBudget,
		TokensBaseline:   h.app.runner.TotalSessionTokens(),
		InterviewPending: initialStatus == goal.StatusInterviewing,
	}
	h.app.runner.SetGoal(g)
	return nil
}

func (h *appHooks) configuredGoalMaxTurns() int {
	maxTurns := 25
	settings := h.app.effectiveSettings()
	if settings != nil && settings.Sagittarius != nil && settings.Sagittarius.Goal != nil && settings.Sagittarius.Goal.MaxTurns != nil && *settings.Sagittarius.Goal.MaxTurns > 0 {
		maxTurns = *settings.Sagittarius.Goal.MaxTurns
	}
	return maxTurns
}

func (h *appHooks) PauseGoal(note string) error {
	if h.app == nil || h.app.runner == nil {
		return fmt.Errorf("runner not available")
	}
	return h.app.runner.UpdateGoal(func(g *goal.Goal) error {
		if g.Status == goal.StatusComplete {
			return fmt.Errorf("goal already complete")
		}
		g.Status = goal.StatusPaused
		g.Note = note
		return nil
	})
}

func (h *appHooks) ResumeGoal(note string) (string, error) {
	if h.app == nil || h.app.runner == nil {
		return "", fmt.Errorf("runner not available")
	}
	stepTurns := h.configuredGoalMaxTurns()
	baseline := h.app.runner.TotalSessionTokens()
	if err := h.app.runner.UpdateGoal(func(g *goal.Goal) error {
		if g.Status == goal.StatusComplete {
			return fmt.Errorf("goal already complete")
		}
		if g.TurnCount >= g.MaxTurns {
			g.MaxTurns = g.TurnCount + stepTurns
		}
		g.TokensBaseline = baseline
		g.StallCount = 0
		g.Note = note
		if g.InterviewPending {
			g.Status = goal.StatusInterviewing
		} else {
			g.Status = goal.StatusActive
		}
		return nil
	}); err != nil {
		return "", err
	}

	resumed := h.app.runner.Goal()
	if resumed == nil {
		return "", fmt.Errorf("no goal to resume")
	}
	if resumed.Status == goal.StatusInterviewing {
		prompt := fmt.Sprintf("Continue the discovery interview from where it paused for the autonomous goal: %s", resumed.Objective)
		if trimmed := strings.TrimSpace(note); trimmed != "" {
			prompt += "\nUser note: " + trimmed
		}
		return prompt, nil
	}
	specDrifted := h.app.runner.checkGoalSpecDrift(resumed)
	return BuildGoalResumePrompt(resumed, note, specDrifted), nil
}

func (h *appHooks) CompleteGoal(note string) error {
	if h.app == nil || h.app.runner == nil {
		return fmt.Errorf("runner not available")
	}
	return h.app.runner.UpdateGoal(func(g *goal.Goal) error {
		g.Status = goal.StatusComplete
		g.InterviewPending = false
		g.StallCount = 0
		g.Note = note
		return nil
	})
}

func (h *appHooks) BlockGoal(note string) error {
	if h.app == nil || h.app.runner == nil {
		return fmt.Errorf("runner not available")
	}
	return h.app.runner.UpdateGoal(func(g *goal.Goal) error {
		if g.Status == goal.StatusComplete {
			return fmt.Errorf("goal already complete")
		}
		g.Status = goal.StatusBlocked
		g.Note = note
		return nil
	})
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
	return h.app.runner.UpdateGoal(func(g *goal.Goal) error {
		b := tokens
		g.TokenBudget = &b
		return nil
	})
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
	if scope == config.ScopeChat && h.app.runner.InteractionMode() == modes.ModeTeamLead {
		return "", fmt.Errorf("team-lead mode uses the built-in Team Lead system prompt and cannot be changed while in team-lead mode")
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
	case targetScope == config.ScopeChat:
		where = "saved for this chat"
		if clearing {
			where = "cleared for this chat"
		}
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
	if a != nil && a.runner != nil && a.runner.InteractionMode() == modes.ModeTeamLead {
		return "Note: Team Lead mode always uses the built-in Team Lead system prompt while active."
	}
	if writtenScope == config.ScopeChat {
		return ""
	}
	var notes []string
	if chat := a.ChatSettingsSnapshot(); chat != nil && chat.Sagittarius != nil && !chat.Sagittarius.SystemPrompt.IsEmpty() {
		notes = append(notes, "Note: this chat has a per-chat system prompt override that takes precedence. Clear it with /system-prompt clear --chat (or Clear Override on This Chat scope).")
		return strings.Join(notes, "\n")
	}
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

// ApplySystemPromptPresetByLead sets or clears a per-chat system prompt on a
// leased Team Member on behalf of the daemon TeamCoordinator.
func (a *App) ApplySystemPromptPresetByLead(ctx context.Context, presetID string) error {
	if a == nil {
		return fmt.Errorf("app not available")
	}
	switch strings.ToLower(strings.TrimSpace(presetID)) {
	case "clear", "reset", "default":
		presetID = ""
	}
	h := &appHooks{app: a}
	_, err := h.ApplySystemPromptPreset(ctx, presetID, config.ScopeChat)
	return err
}

// ListCustomPrompts returns stored custom prompt names for /system-prompt
// completion.
func (h *appHooks) ListCustomPrompts() ([]string, error) {
	if h.app == nil {
		return nil, nil
	}
	return h.app.ListCustomPrompts()
}

// LatestPlan implements slash.Hooks.
func (h *appHooks) LatestPlan() (planflow.Card, bool) {
	if h.app == nil || h.app.runner == nil {
		return planflow.Card{}, false
	}
	return h.app.runner.LatestPlan()
}

// ResolvePlanCard implements slash.Hooks, validating planPath against the
// active plans directory (with fallback and legacy compatibility) and reading
// through the resolved target's Host.
func (h *appHooks) ResolvePlanCard(planPath string) (planflow.Card, error) {
	if h.app == nil || h.app.runner == nil {
		return planflow.Card{}, fmt.Errorf("runner not available")
	}
	ws := h.app.runner.Workspace()
	if ws == nil {
		return planflow.Card{}, fmt.Errorf("workspace not available")
	}
	rp, err := ws.ResolvePlanTarget(planPath, tools.PlanResolveOptions{
		AllowBareName:      true,
		AllowTeam:          true,
		AllowLegacyDocs:    true,
		AllowMigratedRemap: true,
	})
	if err != nil {
		return planflow.Card{}, err
	}
	info, err := rp.Host.Stat(rp.AbsPath)
	if err != nil || info.IsDir() {
		return planflow.Card{}, fmt.Errorf("plan file %s not found", rp.DisplayPath)
	}
	cards := PresentedPlansFromHistory(h.app.runner.History())
	for i := len(cards) - 1; i >= 0; i-- {
		if cards[i].Path == rp.DisplayPath && cards[i].Title != "" {
			return cards[i], nil
		}
	}
	title := ""
	if content, _, readErr := tools.ReadFileCapped(rp.Host, rp.AbsPath, tools.PlanTitleScanBytes); readErr == nil {
		title = planflow.ExtractTitleFromMarkdown(content, rp.DisplayPath)
	} else {
		title = planflow.ExtractTitleFromMarkdown("", rp.DisplayPath)
	}
	return planflow.Normalize(planflow.Card{Path: rp.DisplayPath, Title: title})
}

// ResolveSystemPromptPreview returns the effective system-prompt preset ID and
// footer detail string ("System Prompt: <label>") for (providerID, model)
// against s without requiring a live Runner rebuild.
func ResolveSystemPromptPreview(s *config.Settings, providerID, model string) (presetID, detail string) {
	return ResolveSystemPromptPreviewForMode(s, modes.ModeAgent, providerID, model)
}

// ResolveSystemPromptPreviewForMode is ResolveSystemPromptPreview aware of the
// interaction mode so ModeTeamLead always resolves to the locked Team Lead
// persona during mid-turn pending simulations.
func ResolveSystemPromptPreviewForMode(s *config.Settings, mode modes.Mode, providerID, model string) (presetID, detail string) {
	if mode == modes.ModeTeamLead {
		return config.PersonalityTeamLead, "System Prompt: Team Lead"
	}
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
