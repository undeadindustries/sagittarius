package config

import "strings"

// isGeminiLevelFamily reports whether model belongs to the Gemini 3+ family,
// which ignores custom sampling parameters and rejects them in upcoming releases.
func isGeminiLevelFamily(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	if i := strings.LastIndex(m, "/"); i >= 0 {
		m = m[i+1:]
	}
	if !strings.Contains(m, "gemini-") {
		return false
	}
	if strings.Contains(m, "gemini-2.") || strings.Contains(m, "gemini-1.") || strings.Contains(m, "gemini-1-") || strings.Contains(m, "gemini-2-") {
		return false
	}
	return true
}

// ModelTemperatureRule reports a model-family sampling opinion for a model id.
//
//   - omit=true: the family rejects custom temperature or uses a calibrated
//     server/model default (send none). Examples: Gemini 3+/4+ (400 on custom
//     sampling), Gemini 2.5, GPT-5/GPT-6/o1/o3/o4 reasoning models (excluding
//     non-reasoning gpt-5-chat*), Anthropic Claude 4.7+/5+, DeepSeek R1 /
//     Reasoner / V4 / Flash, Qwen QwQ / Qwen3-Coder / 3.8 / 4, Kimi K2/K3,
//     Mistral 5 / Devstral / Codestral / Magistral, NVIDIA Nemotron,
//     OpenBMB MiniCPM, GLM-4.5+/5, MiniMax-M2, Gemma 4, Llama 4, gpt-oss,
//     Grok 3/4, Phi-4 reasoning, Granite 4, OLMo-3 Think, and Step 3/5.
//   - temp!=nil with omit=false: reserved for any family requiring an explicit
//     fixed value.
//   - matched=false: the family has no opinion; the caller falls through to
//     the personality preset default.
func ModelTemperatureRule(model string) (temp *float64, omit bool, matched bool) {
	m := strings.ToLower(strings.TrimSpace(model))
	if m == "" {
		return nil, false, false
	}
	// Normalize provider-prefixed ids ("openai/gpt-5", "google/gemini-3-pro").
	if i := strings.LastIndex(m, "/"); i >= 0 {
		m = m[i+1:]
	}

	switch {
	case isGeminiLevelFamily(m), strings.Contains(m, "gemini-2.5"):
		return nil, true, true
	case strings.HasPrefix(m, "gpt-6"),
		(strings.HasPrefix(m, "gpt-5") && !strings.HasPrefix(m, "gpt-5-chat")),
		strings.HasPrefix(m, "o1"),
		strings.HasPrefix(m, "o3"),
		strings.HasPrefix(m, "o4"):
		return nil, true, true
	case isClaudeTempOmitModel(m):
		return nil, true, true
	case strings.Contains(m, "deepseek-r1"),
		strings.Contains(m, "deepseek-reasoner"),
		hasFamilyPrefix(m, "deepseek-v4", "deepseek-flash"):
		return nil, true, true
	case hasFamilyPrefix(m, "qwq"),
		strings.Contains(m, "qwen3-coder"),
		hasFamilyPrefix(m, "qwen3.8", "qwen-3.8", "qwen4", "qwen-4"),
		hasFamilyPrefix(m, "kimi-k2", "kimi_k2", "kimi-k3", "kimi_k3"),
		hasFamilyPrefix(m, "mistral-5", "devstral", "codestral", "magistral"):
		return nil, true, true
	case hasFamilyPrefix(m,
		"nemotron",
		"minicpm",
		"glm-4.5", "glm4.5", "glm-4.6", "glm4.6", "glm-4.7", "glm4.7", "glm-5", "glm5",
		"minimax-m2", "minimax_m2",
		"gemma-4", "gemma4",
		"llama-4", "llama4",
		"gpt-oss",
		"grok-3", "grok-4",
		"phi-4-reasoning", "phi-4-mini-reasoning",
		"granite-4", "granite4",
		"step-3", "step-5"):
		return nil, true, true
	case strings.Contains(m, "olmo-3") && strings.Contains(m, "think"):
		return nil, true, true
	default:
		return nil, false, false
	}
}

func isClaudeTempOmitModel(m string) bool {
	isClaude := strings.HasPrefix(m, "claude-") || strings.Contains(m, "opus-") ||
		strings.Contains(m, "sonnet-") || strings.Contains(m, "haiku-") ||
		strings.Contains(m, "fable-") || strings.Contains(m, "mythos")
	if !isClaude {
		return false
	}
	return strings.Contains(m, "4.7") || strings.Contains(m, "4-7") ||
		strings.Contains(m, "4.8") || strings.Contains(m, "4-8") ||
		strings.Contains(m, "opus-5") || strings.Contains(m, "sonnet-5") ||
		strings.Contains(m, "haiku-5") || strings.Contains(m, "fable-5") ||
		strings.Contains(m, "mythos")
}

// PersonalityDefaultTemperature returns a custom temperature only for
// conversational/creative personas when no user pin or model-family rule
// applies. Technical personas (programmer, sysadmin, team-lead) return nil so
// requests omit temperature and let the provider or local server's
// generation_config.json use the model's calibrated default.
func PersonalityDefaultTemperature(personality string) *float64 {
	switch personality {
	case PersonalityPersonalAssistant:
		return new(0.55)
	case PersonalityCreativeAssistant:
		return new(0.85)
	case PersonalityProgrammer, PersonalitySysadmin, PersonalityTeamLead:
		return nil
	default:
		return nil
	}
}

// VariantCompressionThreshold returns the recommended context-compression
// threshold for a variant. Lite variants compress earlier to protect the
// smaller context windows they target.
func VariantCompressionThreshold(variant string) float64 {
	if CanonicalVariant(variant) == VariantLite {
		return 0.38
	}
	return 0.45
}

// ResolveEffectiveTemperature computes the temperature to send for a model,
// applying the resolution order:
//  1. model-family rule carve-out: Gemini 3+ rejects custom temperature on the wire
//     with 400 errors, so omit strictly beats any user pin for Gemini 3+.
//  2. per-model override (providers.<id>.models.<model>.temperature)
//  3. provider instance override (providers.<id>.temperature)
//  4. model-family rule (families that reject custom values return nil)
//  5. personality preset default
//
// A nil result means "send no temperature" (let the server decide), which is the
// correct behavior for families that reject custom values.
func ResolveEffectiveTemperature(settings *Settings, providerID, model string) *float64 {
	// Gemini 3+ models reject custom sampling parameters outright (returning 400).
	// For these models, family omission strictly wins over user pins.
	if isGeminiLevelFamily(model) {
		return nil
	}

	if inst := settings.ProviderInstance(providerID); inst != nil {
		if mc, ok := lookupModelConfig(inst, model); ok && mc.Temperature != nil {
			return mc.Temperature
		}
		if inst.Temperature != nil {
			return inst.Temperature
		}
	}
	if temp, omit, matched := ModelTemperatureRule(model); matched {
		if omit {
			return nil
		}
		return temp
	}
	return PersonalityDefaultTemperature(ResolvePersonality(settings, providerID, model))
}

// ResolveShowThinking reports whether the model reasoning ("thinking") box
// should be shown for a (provider, model), applying the resolution order:
//  1. per-model override (providers.<id>.models.<model>.showThinking)
//  2. provider instance override (providers.<id>.showThinking)
//  3. global ui.showThinking
//  4. false (hidden)
func ResolveShowThinking(settings *Settings, providerID, model string) bool {
	if settings == nil {
		return false
	}
	if inst := settings.ProviderInstance(providerID); inst != nil {
		if mc, ok := lookupModelConfig(inst, model); ok && mc.ShowThinking != nil {
			return *mc.ShowThinking
		}
		if inst.ShowThinking != nil {
			return *inst.ShowThinking
		}
	}
	return settings.UI().ShowThinking
}
