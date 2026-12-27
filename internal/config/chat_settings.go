package config

import (
	"encoding/json"
	"maps"
	"strings"
)

// OverlaySettings computes a new Settings view by overlaying overlay onto base
// using the same deep-merge semantics as Global -> Project merging. Both inputs
// remain unmodified. Used to layer per-chat settings on top of Project > Global.
func OverlaySettings(base, overlay *Settings) *Settings {
	if overlay == nil {
		return base
	}
	merged := mergeSettings(base, overlay)
	// When a per-chat overlay explicitly selects a system prompt, return a
	// shallow-cloned Providers view with provider- and model-level personality
	// overrides (and promptMode when the chat selects a concrete variant)
	// cleared so the chat's explicit selection always wins without mutating
	// base in place.
	if overlay.Sagittarius != nil && !overlay.Sagittarius.SystemPrompt.IsEmpty() && merged != nil && merged.Providers != nil {
		clearPromptMode := strings.TrimSpace(overlay.Sagittarius.SystemPrompt.Variant) != ""
		cp := *merged
		cp.Providers = cloneProvidersWithoutPersonality(merged.Providers, clearPromptMode)
		merged = &cp
	}
	return merged
}

func cloneProvidersWithoutPersonality(p *ProvidersSettings, clearPromptMode bool) *ProvidersSettings {
	if p == nil {
		return nil
	}
	out := *p
	cloneInst := func(inst *ProviderInstanceConfig) *ProviderInstanceConfig {
		if inst == nil {
			return nil
		}
		cp := *inst
		cp.Personality = ""
		if clearPromptMode {
			cp.PromptMode = ""
		}
		if len(inst.Models) > 0 {
			models := make(map[string]ProviderModelConfig, len(inst.Models))
			for k, mc := range inst.Models {
				mc.Personality = ""
				if clearPromptMode {
					mc.PromptMode = ""
				}
				models[k] = mc
			}
			cp.Models = models
		}
		return &cp
	}
	out.OpenAI = cloneInst(p.OpenAI)
	out.GeminiAPIKey = cloneInst(p.GeminiAPIKey)
	out.OpenAIResponses = cloneInst(p.OpenAIResponses)
	if len(p.Extra) > 0 {
		extra := make(map[string]json.RawMessage, len(p.Extra))
		for k, raw := range p.Extra {
			if len(raw) == 0 {
				extra[k] = raw
				continue
			}
			inst, err := decodeConfigFragment[ProviderInstanceConfig](raw)
			if err != nil || inst == nil {
				extra[k] = raw
				continue
			}
			stripped := cloneInst(inst)
			if b, err := encodeConfigFragment(stripped); err == nil {
				extra[k] = b
			} else {
				extra[k] = raw
			}
		}
		out.Extra = extra
	}
	return &out
}

// ParseSettingScope parses a wire or CLI scope string ("chat", "project",
// "global"). Returns (ScopeGlobal, false) for unrecognized values.
func ParseSettingScope(raw string) (SettingScope, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "global":
		return ScopeGlobal, true
	case "project":
		return ScopeProject, true
	case "chat":
		return ScopeChat, true
	default:
		return ScopeGlobal, false
	}
}

// SanitizeChatSettings returns a deep-cloned *Settings retaining only the
// model, reasoning/tuning, Orchestrator, mode-routing, and subagent fields
// allowed in per-chat session overrides. Returns nil when no allowed fields
// remain, guaranteeing secrets, provider definitions, MCP servers, hooks, and
// workspace paths never enter session JSONLs.
func SanitizeChatSettings(s *Settings) *Settings {
	if s == nil {
		return nil
	}
	out := &Settings{}
	if s.Providers != nil {
		if prov := sanitizeChatProviders(s.Providers); prov != nil {
			out.Providers = prov
		}
	}
	if s.Sagittarius != nil {
		if sag := sanitizeChatSagittarius(s.Sagittarius); sag != nil {
			out.Sagittarius = sag
		}
	}
	if out.Providers == nil && out.Sagittarius == nil {
		return nil
	}
	return out
}

// IsChatSettingsEmpty reports whether s carries no effective per-chat model or
// Orchestrator overrides.
func IsChatSettingsEmpty(s *Settings) bool {
	return SanitizeChatSettings(s) == nil
}

func sanitizeChatProviders(p *ProvidersSettings) *ProvidersSettings {
	if p == nil {
		return nil
	}
	out := &ProvidersSettings{
		Active: strings.TrimSpace(p.Active),
	}
	out.OpenAI = sanitizeChatProviderInstance(p.OpenAI)
	out.GeminiAPIKey = sanitizeChatProviderInstance(p.GeminiAPIKey)
	out.OpenAIResponses = sanitizeChatProviderInstance(p.OpenAIResponses)

	if len(p.Extra) > 0 {
		extra := make(map[string]json.RawMessage, len(p.Extra))
		for k, raw := range p.Extra {
			if len(raw) == 0 {
				continue
			}
			var inst ProviderInstanceConfig
			if err := json.Unmarshal(raw, &inst); err != nil {
				continue
			}
			clean := sanitizeChatProviderInstance(&inst)
			if clean == nil {
				continue
			}
			b, err := json.Marshal(clean)
			if err != nil {
				continue
			}
			extra[k] = b
		}
		if len(extra) > 0 {
			out.Extra = extra
		}
	}

	if out.Active == "" &&
		out.OpenAI == nil &&
		out.GeminiAPIKey == nil &&
		out.OpenAIResponses == nil &&
		len(out.Extra) == 0 {
		return nil
	}
	return out
}

func sanitizeChatProviderInstance(inst *ProviderInstanceConfig) *ProviderInstanceConfig {
	if inst == nil {
		return nil
	}
	clean := &ProviderInstanceConfig{
		Model: strings.TrimSpace(inst.Model),
	}
	if len(inst.Models) > 0 {
		models := make(map[string]ProviderModelConfig, len(inst.Models))
		for name, mc := range inst.Models {
			trimmedName := strings.TrimSpace(name)
			if trimmedName == "" {
				continue
			}
			cm := sanitizeChatModelConfig(mc)
			if !cm.IsEmpty() {
				models[trimmedName] = cm
			}
		}
		if len(models) > 0 {
			clean.Models = models
		}
	}
	if clean.Model == "" && len(clean.Models) == 0 {
		return nil
	}
	return clean
}

func sanitizeChatModelConfig(mc ProviderModelConfig) ProviderModelConfig {
	out := ProviderModelConfig{
		Temperature:          clonePtr(mc.Temperature),
		ContextLimit:         clonePtr(mc.ContextLimit),
		ReasoningEffort:      strings.TrimSpace(mc.ReasoningEffort),
		ReasoningHistory:     strings.TrimSpace(mc.ReasoningHistory),
		ShowThinking:         clonePtr(mc.ShowThinking),
		ThinkingBudgetTokens: clonePtr(mc.ThinkingBudgetTokens),
		HardThinkingBudget:   clonePtr(mc.HardThinkingBudget),
	}
	return out
}

func sanitizeChatSagittarius(sag *SagittariusSettings) *SagittariusSettings {
	if sag == nil {
		return nil
	}
	out := &SagittariusSettings{}

	if sag.Orchestrator != nil && sag.Orchestrator.Enabled != nil {
		out.Orchestrator = &SagittariusOrchestratorConfig{
			Enabled: clonePtr(sag.Orchestrator.Enabled),
		}
	}

	if sag.Modes != nil {
		modesCfg := &SagittariusModes{
			Agent:    sanitizeChatModeConfig(sag.Modes.Agent),
			Plan:     sanitizeChatModeConfig(sag.Modes.Plan),
			Ask:      sanitizeChatModeConfig(sag.Modes.Ask),
			Debug:    sanitizeChatModeConfig(sag.Modes.Debug),
			TeamLead: sanitizeChatModeConfig(sag.Modes.TeamLead),
		}
		if modesCfg.Agent != nil || modesCfg.Plan != nil || modesCfg.Ask != nil || modesCfg.Debug != nil || modesCfg.TeamLead != nil {
			out.Modes = modesCfg
		}
	}

	if sag.Subagents != nil {
		sub := &SagittariusSubagents{
			Default:  sanitizeChatSubagentRoute(sag.Subagents.Default),
			Research: sanitizeChatSubagentClass(sag.Subagents.Research),
			Coding:   sanitizeChatSubagentClass(sag.Subagents.Coding),
			Reviewer: sanitizeChatSubagentClass(sag.Subagents.Reviewer),
		}
		if len(sag.Subagents.Named) > 0 {
			named := make(map[string]SagittariusSubagentConfig, len(sag.Subagents.Named))
			for k, v := range sag.Subagents.Named {
				cv := sanitizeChatSubagentRoute(v)
				if cv.Provider != "" || cv.Model != "" {
					named[k] = cv
				}
			}
			if len(named) > 0 {
				sub.Named = named
			}
		}
		if sub.Default.Provider != "" || sub.Default.Model != "" ||
			sub.Research != nil || sub.Coding != nil || sub.Reviewer != nil ||
			len(sub.Named) > 0 {
			out.Subagents = sub
		}
	}

	if sag.Goal != nil {
		ep := strings.TrimSpace(sag.Goal.EvaluatorProvider)
		em := strings.TrimSpace(sag.Goal.EvaluatorModel)
		if ep != "" || em != "" {
			out.Goal = &SagittariusGoalConfig{
				EvaluatorProvider: ep,
				EvaluatorModel:    em,
			}
		}
	}

	if sag.SystemPrompt != nil && !sag.SystemPrompt.IsEmpty() {
		sp := &SagittariusSystemPromptConfig{
			Personality: strings.TrimSpace(sag.SystemPrompt.Personality),
			Variant:     strings.TrimSpace(sag.SystemPrompt.Variant),
			Custom:      strings.TrimSpace(sag.SystemPrompt.Custom),
		}
		if !sp.IsEmpty() {
			out.SystemPrompt = sp
		}
	}

	if out.Orchestrator == nil && out.Modes == nil && out.Subagents == nil && out.Goal == nil && out.SystemPrompt == nil {
		return nil
	}
	return out
}

func sanitizeChatModeConfig(mc *SagittariusModeConfig) *SagittariusModeConfig {
	if mc == nil {
		return nil
	}
	p := strings.TrimSpace(mc.Provider)
	m := strings.TrimSpace(mc.Model)
	if p == "" && m == "" {
		return nil
	}
	return &SagittariusModeConfig{Provider: p, Model: m}
}

func sanitizeChatSubagentRoute(r SagittariusSubagentConfig) SagittariusSubagentConfig {
	return SagittariusSubagentConfig{
		Provider: strings.TrimSpace(r.Provider),
		Model:    strings.TrimSpace(r.Model),
	}
}

func sanitizeChatSubagentClass(c *SagittariusSubagentClass) *SagittariusSubagentClass {
	if c == nil {
		return nil
	}
	out := &SagittariusSubagentClass{
		Enabled:  clonePtr(c.Enabled),
		Provider: strings.TrimSpace(c.Provider),
		Model:    strings.TrimSpace(c.Model),
	}
	if out.Enabled == nil && out.Provider == "" && out.Model == "" {
		return nil
	}
	return out
}

func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// ClearChatActiveModelPin removes any chat-level active provider / provider
// default-model override for providerID (preserving per-model tuning and
// routing) so a Project or Global model pick from the quick popover takes
// immediate effect in the active chat.
func ClearChatActiveModelPin(s *Settings, providerID string) {
	if s == nil || s.Providers == nil {
		return
	}
	s.Providers.Active = ""
	norm := NormalizeProviderID(providerID)
	clearInstanceModel := func(inst *ProviderInstanceConfig) *ProviderInstanceConfig {
		if inst == nil {
			return nil
		}
		cp := *inst
		cp.Model = ""
		if len(cp.Models) == 0 {
			return nil
		}
		return &cp
	}
	switch norm {
	case string(BuiltInOpenAI):
		s.Providers.OpenAI = clearInstanceModel(s.Providers.OpenAI)
	case string(BuiltInGeminiAPIKey):
		s.Providers.GeminiAPIKey = clearInstanceModel(s.Providers.GeminiAPIKey)
	case string(BuiltInOpenAIResponses):
		s.Providers.OpenAIResponses = clearInstanceModel(s.Providers.OpenAIResponses)
	case "":
		s.Providers.OpenAI = clearInstanceModel(s.Providers.OpenAI)
		s.Providers.GeminiAPIKey = clearInstanceModel(s.Providers.GeminiAPIKey)
		s.Providers.OpenAIResponses = clearInstanceModel(s.Providers.OpenAIResponses)
	default:
		if len(s.Providers.Extra) > 0 {
			if raw, ok := s.Providers.Extra[norm]; ok {
				var inst ProviderInstanceConfig
				if err := json.Unmarshal(raw, &inst); err == nil {
					if clean := clearInstanceModel(&inst); clean == nil {
						s.Providers.Extra = maps.Clone(s.Providers.Extra)
						delete(s.Providers.Extra, norm)
					} else if b, err := json.Marshal(clean); err == nil {
						s.Providers.Extra = maps.Clone(s.Providers.Extra)
						s.Providers.Extra[norm] = b
					}
				}
			}
		}
	}
}
