package config

import (
	"encoding/json"
	"fmt"
	"strings"
)

// SagittariusOrchestratorConfig controls whether configured per-mode,
// subagent, and utility model overrides participate in automatic multi-model
// routing ("Orchestrator"). When Enabled is false, every mode and subagent
// follows the session's live (provider, model) pair while preserving all
// saved overrides in settings.json.
type SagittariusOrchestratorConfig struct {
	// Enabled toggles multi-model auto-routing across modes and subagents.
	// Nil defaults to true so existing configured overrides stay active.
	Enabled *bool                      `json:"enabled,omitzero"`
	Extra   map[string]json.RawMessage `json:",embed"`
}

// OrchestratorEnabled reports whether multi-model routing overrides are
// enabled. Nil defaults to true for backward compatibility with existing
// settings.json overrides and CLI flags.
func OrchestratorEnabled(cfg *SagittariusSettings) bool {
	if cfg == nil || cfg.Orchestrator == nil || cfg.Orchestrator.Enabled == nil {
		return true
	}
	return *cfg.Orchestrator.Enabled
}

// HasRoutingOverrides reports whether cfg defines at least one model/provider
// routing override across interaction modes, subagent slots, or the utility
// (goal evaluator) slot.
func HasRoutingOverrides(cfg *SagittariusSettings) bool {
	if cfg == nil {
		return false
	}
	if cfg.Modes != nil {
		for _, mc := range []*SagittariusModeConfig{
			cfg.Modes.Agent,
			cfg.Modes.Plan,
			cfg.Modes.Ask,
			cfg.Modes.Debug,
			cfg.Modes.TeamLead,
		} {
			if mc != nil && (strings.TrimSpace(mc.Model) != "" || strings.TrimSpace(mc.Provider) != "") {
				return true
			}
		}
	}
	if cfg.Subagents != nil {
		if strings.TrimSpace(cfg.Subagents.Default.Model) != "" {
			return true
		}
		for _, cls := range []*SagittariusSubagentClass{
			cfg.Subagents.Research,
			cfg.Subagents.Coding,
			cfg.Subagents.Reviewer,
		} {
			if cls != nil && strings.TrimSpace(cls.Model) != "" {
				return true
			}
		}
	}
	if cfg.Goal != nil && strings.TrimSpace(cfg.Goal.EvaluatorModel) != "" {
		return true
	}
	return false
}

// OrchestratorActive reports whether multi-model auto-routing is both enabled
// and has at least one configured routing override to apply.
func OrchestratorActive(cfg *SagittariusSettings) bool {
	return OrchestratorEnabled(cfg) && HasRoutingOverrides(cfg)
}

// OrchestratorSummary returns a compact summary of configured routing slots
// suitable for menus and picker subtitles (at most 3 slots plus "+N more").
func OrchestratorSummary(cfg *SagittariusSettings) string {
	parts := orchestratorSummaryParts(cfg)
	if len(parts) == 0 {
		return ""
	}
	const maxCompact = 3
	if len(parts) > maxCompact {
		return strings.Join(parts[:maxCompact], " · ") + fmt.Sprintf(" · +%d more", len(parts)-maxCompact)
	}
	return strings.Join(parts, " · ")
}

// OrchestratorFullSummary returns every configured routing slot separated by
// " · ", suitable for tooltips and /orchestrator status output.
func OrchestratorFullSummary(cfg *SagittariusSettings) string {
	return strings.Join(orchestratorSummaryParts(cfg), " · ")
}

func orchestratorSummaryParts(cfg *SagittariusSettings) []string {
	if cfg == nil {
		return nil
	}
	var parts []string
	appendSlot := func(label, providerID, model string) {
		m := strings.TrimSpace(model)
		p := strings.TrimSpace(providerID)
		switch {
		case m != "":
			parts = append(parts, fmt.Sprintf("%s: %s", label, m))
		case p != "":
			parts = append(parts, fmt.Sprintf("%s: %s", label, ProviderDisplayID(p)))
		}
	}
	if cfg.Modes != nil {
		if cfg.Modes.Plan != nil {
			appendSlot("Plan", cfg.Modes.Plan.Provider, cfg.Modes.Plan.Model)
		}
		if cfg.Modes.Agent != nil {
			appendSlot("Agent", cfg.Modes.Agent.Provider, cfg.Modes.Agent.Model)
		}
		if cfg.Modes.Ask != nil {
			appendSlot("Ask", cfg.Modes.Ask.Provider, cfg.Modes.Ask.Model)
		}
		if cfg.Modes.Debug != nil {
			appendSlot("Debug", cfg.Modes.Debug.Provider, cfg.Modes.Debug.Model)
		}
		if cfg.Modes.TeamLead != nil {
			appendSlot("Team Lead", cfg.Modes.TeamLead.Provider, cfg.Modes.TeamLead.Model)
		}
	}
	if cfg.Subagents != nil {
		appendSlot("Subagents", cfg.Subagents.Default.Provider, cfg.Subagents.Default.Model)
		if cfg.Subagents.Research != nil {
			appendSlot("Research", cfg.Subagents.Research.Provider, cfg.Subagents.Research.Model)
		}
		if cfg.Subagents.Coding != nil {
			appendSlot("Coding", cfg.Subagents.Coding.Provider, cfg.Subagents.Coding.Model)
		}
		if cfg.Subagents.Reviewer != nil {
			appendSlot("Reviewer", cfg.Subagents.Reviewer.Provider, cfg.Subagents.Reviewer.Model)
		}
	}
	if cfg.Goal != nil && strings.TrimSpace(cfg.Goal.EvaluatorModel) != "" {
		appendSlot("Utility", cfg.Goal.EvaluatorProvider, cfg.Goal.EvaluatorModel)
	}
	return parts
}

// SetOrchestratorEnabled sets sagittarius.orchestrator.enabled on s.
func SetOrchestratorEnabled(s *Settings, enabled bool) {
	if s == nil {
		return
	}
	if s.Sagittarius == nil {
		s.Sagittarius = &SagittariusSettings{}
	}
	if s.Sagittarius.Orchestrator == nil {
		s.Sagittarius.Orchestrator = &SagittariusOrchestratorConfig{}
	}
	s.Sagittarius.Orchestrator.Enabled = new(enabled)
}

// ClearOrchestratorEnabled removes the explicit sagittarius.orchestrator.enabled
// override from s, pruning the block when no unknown Extra keys remain.
func ClearOrchestratorEnabled(s *Settings) {
	if s == nil || s.Sagittarius == nil || s.Sagittarius.Orchestrator == nil {
		return
	}
	s.Sagittarius.Orchestrator.Enabled = nil
	if len(s.Sagittarius.Orchestrator.Extra) == 0 {
		s.Sagittarius.Orchestrator = nil
	}
}
