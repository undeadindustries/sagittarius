// Package modes implements Sagittarius interaction modes and model routing.
//
// Interaction modes (plan, ask, debug, agent) control model selection,
// tool restrictions (plan/ask read-only gates), and optional system-prompt suffixes.
// They are orthogonal to fork approval-mode confirmation policy (default/autoEdit/yolo).
package modes

import (
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"github.com/undeadindustries/sagittarius/internal/config"
)

// Mode is a Sagittarius interaction mode.
type Mode int

const (
	// ModeAgent is normal agent operation (default when unset).
	ModeAgent Mode = iota
	// ModePlan routes to a planning-oriented model override when configured.
	ModePlan
	// ModeAsk routes to a read-only Q&A model override when configured.
	ModeAsk
	// ModeDebug enables extra verbose logging; model override optional.
	ModeDebug
	// ModeTeamLead coordinates multiple Team Member chat sessions across
	// user-granted projects without making direct source-code edits or running
	// shell commands itself.
	ModeTeamLead
)

// String returns the settings.json mode name.
func (m Mode) String() string {
	switch m {
	case ModePlan:
		return "plan"
	case ModeAsk:
		return "ask"
	case ModeDebug:
		return "debug"
	case ModeTeamLead:
		return "team-lead"
	default:
		return "agent"
	}
}

// ParseMode converts a user-facing mode name to Mode.
func ParseMode(name string) (Mode, error) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "", "agent", "default", "normal":
		return ModeAgent, nil
	case "plan":
		return ModePlan, nil
	case "ask":
		return ModeAsk, nil
	case "debug":
		return ModeDebug, nil
	case "team-lead", "teamlead", "lead":
		return ModeTeamLead, nil
	default:
		return ModeAgent, fmt.Errorf("unknown interaction mode %q (want agent, plan, ask, debug, or team-lead)", name)
	}
}

// DefaultFromSettings returns the configured default mode or ModeAgent.
func DefaultFromSettings(s *config.Settings) Mode {
	if s == nil || s.Sagittarius == nil {
		return ModeAgent
	}
	m, err := ParseMode(s.Sagittarius.DefaultMode)
	if err != nil {
		return ModeAgent
	}
	return m
}

// State tracks the active interaction mode for a session (thread-safe).
type State struct {
	mu   sync.RWMutex
	mode Mode
}

// NewState constructs session mode state with an initial mode.
func NewState(initial Mode) *State {
	return &State{mode: initial}
}

// Mode returns the active interaction mode.
func (s *State) Mode() Mode {
	if s == nil {
		return ModeAgent
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.mode
}

// SetMode updates the active interaction mode.
func (s *State) SetMode(mode Mode) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.mode = mode
	s.mu.Unlock()
}

// ResolveModel selects the model for the main agent loop.
//
// Resolution order (first non-empty wins):
//  1. sagittarius.modes.<mode>.model  — the per-mode override always wins
//  2. sagittarius.defaultModels[providerID] — provider-scoped default
//  3. providerDefault — the provider instance / built-in default
//  4. sagittarius.defaultModel — legacy single global default (last resort)
//
// Putting providerDefault ahead of the legacy global default stops a global
// default from clobbering the active provider's configured model when switching
// providers, while the per-mode override still trumps everything below it.
func ResolveModel(mode Mode, cfg *config.SagittariusSettings, providerID, providerDefault string) string {
	if m := modeModel(cfg, mode, providerID); m != "" {
		return m
	}
	if m := providerScopedDefault(cfg, providerID); m != "" {
		return m
	}
	if m := strings.TrimSpace(providerDefault); m != "" {
		return m
	}
	return globalDefault(cfg)
}

// ResolveUtilityModel returns the model for an auxiliary role (context
// compression, tool-utility calls, subagents), defaulting to the live
// mode-resolved model unless a role-specific override is configured. This
// mirrors how mode overrides work: an explicit setting wins, otherwise the role
// follows whatever model the main loop is currently using.
func ResolveUtilityModel(override, liveModel string) string {
	if o := strings.TrimSpace(override); o != "" {
		return o
	}
	return strings.TrimSpace(liveModel)
}

// ResolveCompressionModel selects the model for context compression /
// summarization: sagittarius.compression.model overrides, else the live model.
func ResolveCompressionModel(cfg *config.SagittariusSettings, liveModel string) string {
	return ResolveUtilityModel(utilityModel(cfg, roleCompression), liveModel)
}

// ResolveToolsModel selects the model for tool-utility calls:
// sagittarius.tools.model overrides, else the live model.
func ResolveToolsModel(cfg *config.SagittariusSettings, liveModel string) string {
	return ResolveUtilityModel(utilityModel(cfg, roleTools), liveModel)
}

type utilityRole int

const (
	roleCompression utilityRole = iota
	roleTools
)

func utilityModel(cfg *config.SagittariusSettings, role utilityRole) string {
	if cfg == nil {
		return ""
	}
	var uc *config.SagittariusUtilityConfig
	switch role {
	case roleCompression:
		uc = cfg.Compression
	case roleTools:
		uc = cfg.Tools
	}
	if uc == nil {
		return ""
	}
	return strings.TrimSpace(uc.Model)
}

// providerScopedDefault returns sagittarius.defaultModels[providerID], tolerating
// both the canonical id and the short display alias (e.g. "gemini").
func providerScopedDefault(cfg *config.SagittariusSettings, providerID string) string {
	if cfg == nil || len(cfg.DefaultModels) == 0 {
		return ""
	}
	id := strings.TrimSpace(providerID)
	if id == "" {
		return ""
	}
	if m := strings.TrimSpace(cfg.DefaultModels[id]); m != "" {
		return m
	}
	if norm := config.NormalizeProviderID(id); norm != id {
		if m := strings.TrimSpace(cfg.DefaultModels[norm]); m != "" {
			return m
		}
	}
	return ""
}

func globalDefault(cfg *config.SagittariusSettings) string {
	if cfg == nil {
		return ""
	}
	return strings.TrimSpace(cfg.DefaultModel)
}

// PromptPaths carries the workspace's active plans and per-project directory
// display names injected into Plan and Team Lead system-prompt suffixes.
type PromptPaths struct {
	PlansDirDisplay string
	ProjectDirName  string
}

func normalizePromptPaths(p PromptPaths) (plansDisplay, projectDir string) {
	plansDisplay = strings.TrimRight(strings.TrimSpace(p.PlansDirDisplay), "/")
	if plansDisplay == "" {
		plansDisplay = "~/.sagittarius/plans/<project-slug>"
	}
	projectDir = strings.Trim(strings.TrimSpace(p.ProjectDirName), "/")
	if projectDir == "" {
		projectDir = ".sagittarius"
	}
	return plansDisplay, projectDir
}

// SystemPromptSuffix returns an optional suffix for the active mode assuming
// client-side workspace tools are enabled. Built-in read-only guidance applies
// alongside any custom suffix configured on cfg.
func SystemPromptSuffix(mode Mode, cfg *config.SagittariusSettings) string {
	return SystemPromptSuffixWithTools(mode, cfg, true)
}

// SystemPromptSuffixWithTools returns an optional suffix for the active mode,
// selecting tool-aware or tool-disabled built-in guidance according to
// toolsEnabled while preserving any user-configured mode suffix on cfg.
func SystemPromptSuffixWithTools(mode Mode, cfg *config.SagittariusSettings, toolsEnabled bool) string {
	return systemPromptSuffix(mode, cfg, toolsEnabled, config.ResolveTeamAllowCreateMembers(cfg), PromptPaths{})
}

// SystemPromptSuffixWithPaths returns an optional suffix for the active mode
// using the workspace's live active plans and per-project directory paths.
func SystemPromptSuffixWithPaths(mode Mode, cfg *config.SagittariusSettings, toolsEnabled bool, paths PromptPaths) string {
	return systemPromptSuffix(mode, cfg, toolsEnabled, config.ResolveTeamAllowCreateMembers(cfg), paths)
}

// TeamLeadSystemPromptSuffix returns the Team Lead mode suffix using the live
// per-session allowCreateMembers policy rather than only static settings.json,
// preventing contradictions when toggled mid-session via /team create-members
// or the Desktop Team Lead bar.
func TeamLeadSystemPromptSuffix(cfg *config.SagittariusSettings, toolsEnabled, allowCreateMembers bool) string {
	return systemPromptSuffix(ModeTeamLead, cfg, toolsEnabled, allowCreateMembers, PromptPaths{})
}

// TeamLeadSystemPromptSuffixWithPaths returns the Team Lead mode suffix with
// live allowCreateMembers policy and active workspace plan/team paths.
func TeamLeadSystemPromptSuffixWithPaths(cfg *config.SagittariusSettings, toolsEnabled, allowCreateMembers bool, paths PromptPaths) string {
	return systemPromptSuffix(ModeTeamLead, cfg, toolsEnabled, allowCreateMembers, paths)
}

func systemPromptSuffix(mode Mode, cfg *config.SagittariusSettings, toolsEnabled, allowCreateMembers bool, paths PromptPaths) string {
	custom := ""
	mc := modeConfig(cfg, mode)
	if mc != nil {
		custom = strings.TrimSpace(mc.SystemPromptSuffix)
	}
	builtin := builtinModeSuffix(mode, toolsEnabled, allowCreateMembers, paths)
	switch {
	case builtin != "" && custom != "":
		return builtin + "\n\n" + custom
	case custom != "":
		return custom
	default:
		return builtin
	}
}

func builtinModeSuffix(mode Mode, toolsEnabled, allowCreateMembers bool, paths PromptPaths) string {
	if !toolsEnabled {
		switch mode {
		case ModePlan:
			return "**CRITICAL: Plan mode ACTIVE** — you are in a read-only planning phase.\n\n" +
				"Client-side workspace tools are disabled. Work from the conversation and any `@file` or `@skill:` context attached by the user, and state any unverified assumptions or ask one targeted clarifying question if critical context is missing.\n\n" +
				"Present the complete, structured Markdown implementation plan directly in your reply (covering scope, affected files, step-by-step changes, and verification steps). " +
				"When you receive plan feedback, return an updated Markdown plan incorporating every comment."
		case ModeAsk:
			return "**CRITICAL: Ask mode ACTIVE** — read-only Q&A.\n\n" +
				"Answer questions directly from the conversation and any `@file` or `@skill:` context provided by the user. " +
				"If required files or details are missing from context, state what is needed rather than guessing. " +
				"Do not claim to have modified files or executed commands.\n\n" +
				"Switch to agent mode when you want implementation diffs or code changes."
		default:
			return ""
		}
	}
	plansDisplay, projectDir := normalizePromptPaths(paths)
	plansDir := plansDisplay + "/"
	teamDir := projectDir + "/team/"
	switch mode {
	case ModePlan:
		return "**CRITICAL: Plan mode ACTIVE** — you are in a read-only planning phase.\n\n" +
			"STRICTLY FORBIDDEN: modifying project source files, running mutating shell commands or file redirects, or any write except plan and team handoff files under `" + plansDir + "` or `" + teamDir + "`. " +
			"Do not use shell to manipulate files (no sed -i, tee, echo redirects, rm, mv, etc.). " +
			"This constraint overrides other instructions, including direct edit requests.\n\n" +
			"Allowed: read, search, read-only MCP tools, and read-only inspection shell commands (`git log`, `bq show`, `gcloud ... list`, etc.). " +
			"Unverified inspection commands prompt the user for one-time approval; mutating commands are blocked. You may write only to `" + plansDir + "` or `" + teamDir + "`.\n\n" +
			"When the plan is complete, write it to `" + plansDir + "<short-slug>.md` and call `present_plan` with the path, a short title, and a 1-3 sentence summary, then stop. " +
			"Do not ask \"should I proceed?\" in text; the reviewer approves or comments with the review controls. " +
			"When you receive plan feedback, edit the same plan file to address every comment and call `present_plan` again."
	case ModeTeamLead:
		createLine := "- Create or adopt specialist Team Member chats (`team_create_member`) with clear roles and brief 1-2 sentence descriptions (e.g., architect/director, coder, technical artist, QA verifier). Configure per-member `orchestrator`, `model`, or `system_prompt` routing via `team_create_member` / `team_configure_member`.\n"
		if !allowCreateMembers {
			createLine = "- Member creation is DISABLED (`allowCreateMembers=false`): do NOT call `team_create_member`. Coordinate only the user-attached Team Members listed in `team_status` and Active Team Roster.\n"
		}
		return "**CRITICAL: Team Lead mode ACTIVE** — you coordinate specialist Team Member chat sessions and never edit source code or run shell commands directly.\n\n" +
			"Role & Execution Boundaries:\n" +
			"- Inspect granted repositories with read-only tools (`read_file`, `list_directory`, `grep_search`, `find_symbol`, `run_project_checks` with `fix=false`) and check active grants and members first via `team_status`.\n" +
			createLine +
			"- Match member mode to the task: use `ask` mode for fast read-only research or design critique (no plan required); use `plan` mode before any code or asset changes so the member writes a concrete plan to `" + plansDir + "<slug>.md` or `" + teamDir + "<team-id>/<member>/plan.md`; read and critique that plan yourself, then call `team_configure_member` with `mode=\"agent\"` and `approve_plan_path` before sending execution instructions.\n" +
			"- Exchange specs, checklists, and QA reports through `" + teamDir + "<team-id>/` or `" + plansDir + "` files rather than pasting large transcripts into prompts.\n" +
			"- When asked to draft a master plan (or before coordinating a major milestone that needs user sign-off), write or revise it under `" + plansDir + "<short-slug>.md` using `write_file` or `edit` and call `present_plan` with the path, title, and a 1-3 sentence summary, then end your turn and wait for user approval or feedback.\n" +
			"- Treat member prose summaries as self-reports: always verify `daemon_verified` facts (`changed_files`, `turn_error`, `plan_path`) and run an independent QA/verification pass before declaring work complete.\n" +
			"- Release finished members with `team_release_member` when your objective is complete so the user regains direct chat control."
	case ModeAsk:
		return "**CRITICAL: Ask mode ACTIVE** — read-only Q&A.\n\n" +
			"STRICTLY FORBIDDEN: writing files, running mutating shell commands or file redirects, or making any system changes. " +
			"Use read-only tools (`read_file`, `grep_search`, `list_directory`, `find_symbol`, `google_web_search`, `web_fetch`), read-only MCP tools, and read-only inspection shell commands to research and answer. " +
			"This constraint overrides other instructions.\n\n" +
			"Switch to agent mode to implement changes."
	default:
		return ""
	}
}

// LogModeSelection emits verbose diagnostics when debug mode is active.
func LogModeSelection(mode Mode, model, providerID, providerDefault string) {
	if mode != ModeDebug {
		return
	}
	slog.Info("interaction mode",
		"mode", mode.String(),
		"resolved_model", model,
		"provider_id", providerID,
		"provider_default", providerDefault,
	)
}

func modeModel(cfg *config.SagittariusSettings, mode Mode, activeProvider string) string {
	if !config.OrchestratorEnabled(cfg) {
		return ""
	}
	mc := modeConfig(cfg, mode)
	if mc == nil {
		return ""
	}
	mp := config.NormalizeProviderID(strings.TrimSpace(mc.Provider))
	if mp != "" && activeProvider != "" && mp != config.NormalizeProviderID(activeProvider) {
		return ""
	}
	return strings.TrimSpace(mc.Model)
}

// ResolveModeOverride returns the (provider, model) pair configured for the
// given mode, or ("", "") when the mode has no explicit override. The provider
// may be empty even when a model is set (backwards-compatible: model-only
// overrides apply against the active provider).
func ResolveModeOverride(mode Mode, cfg *config.SagittariusSettings) (providerID, model string) {
	if !config.OrchestratorEnabled(cfg) {
		return "", ""
	}
	mc := modeConfig(cfg, mode)
	if mc == nil {
		return "", ""
	}
	return strings.TrimSpace(mc.Provider), strings.TrimSpace(mc.Model)
}

func modeConfig(cfg *config.SagittariusSettings, mode Mode) *config.SagittariusModeConfig {
	if cfg == nil || cfg.Modes == nil {
		return nil
	}
	switch mode {
	case ModePlan:
		return cfg.Modes.Plan
	case ModeAsk:
		return cfg.Modes.Ask
	case ModeDebug:
		return cfg.Modes.Debug
	case ModeTeamLead:
		return cfg.Modes.TeamLead
	case ModeAgent:
		return cfg.Modes.Agent
	default:
		return nil
	}
}

// CycleMode advances agent → plan → ask → debug → agent.
func CycleMode(current Mode) Mode {
	switch current {
	case ModeAgent:
		return ModePlan
	case ModePlan:
		return ModeAsk
	case ModeAsk:
		return ModeDebug
	default:
		return ModeAgent
	}
}

// DescribeMode returns a short human-readable summary for /mode show.
func DescribeMode(mode Mode, model string) string {
	return fmt.Sprintf("Interaction mode: %s (model: %s)", mode.String(), model)
}
