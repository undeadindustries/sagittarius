package config

import (
	"fmt"
	"slices"
	"strings"
)

// ReasoningMechanism identifies how a resolved reasoning request should be
// realized on the wire — which field(s) an adapter needs to set. It is a
// property of the model family / wire format, not of any single request.
type ReasoningMechanism string

const (
	// ReasoningMechanismNone means the model has no known reasoning control.
	ReasoningMechanismNone ReasoningMechanism = ""
	// ReasoningMechanismFixedEffort covers OpenAI Responses reasoning models
	// (gpt-5 family, o3/o4): a discrete effort level, no true dynamic budget.
	ReasoningMechanismFixedEffort ReasoningMechanism = "fixed-effort"
	// ReasoningMechanismGeminiDynamic covers Gemini 3+ / 2.5: genuine
	// provider-native adaptive thinking (omitted thinking_budget/level on Gemini 3+;
	// ThinkingBudget=-1 on Gemini 2.5), with an optional fixed ThinkingLevel pin (Gemini 3+).
	ReasoningMechanismGeminiDynamic ReasoningMechanism = "gemini-dynamic"
	// ReasoningMechanismOpenRouter covers openai-chat models whose capability
	// was discovered at runtime via OpenRouter's per-model `reasoning` object
	// (GET /v1/models), cached into ProviderModelConfig.ReasoningSupported.
	ReasoningMechanismOpenRouter ReasoningMechanism = "openrouter"
	// ReasoningMechanismAnthropic covers native Anthropic Messages models:
	// adaptive thinking + output_config.effort on Claude 4.6+ / 5+, and
	// budget-based extended thinking on Claude 4.5.
	ReasoningMechanismAnthropic ReasoningMechanism = "anthropic"
)

// ValidReasoningEffortLevels lists accepted reasoning effort values across
// every supported model family. Used to validate config-level overrides
// where a subagent slot may target any provider or model.
var ValidReasoningEffortLevels = []string{
	"none",
	"minimal",
	"low",
	"medium",
	"high",
	"xhigh",
	"max",
}

// SubagentReasoningEffortDefault is the explicit settings value that tells a
// subagent slot to inherit its resolved model/provider reasoningEffort rather
// than a parent scope or subagents.default.reasoningEffort fallback.
const SubagentReasoningEffortDefault = "default"

// IsValidReasoningEffort reports whether level is an accepted reasoning effort
// level (case-insensitive, surrounding whitespace ignored).
func IsValidReasoningEffort(level string) bool {
	return slices.Contains(ValidReasoningEffortLevels, strings.ToLower(strings.TrimSpace(level)))
}

// IsValidSubagentReasoningEffort reports whether level is valid for a subagent
// reasoningEffort slot: either SubagentReasoningEffortDefault ("default") or
// one of ValidReasoningEffortLevels.
func IsValidSubagentReasoningEffort(level string) bool {
	norm := strings.ToLower(strings.TrimSpace(level))
	return norm == SubagentReasoningEffortDefault || slices.Contains(ValidReasoningEffortLevels, norm)
}

// ReasoningProfile describes what a model family supports for reasoning.
type ReasoningProfile struct {
	Mechanism ReasoningMechanism
	// ValidEfforts lists the accepted effort strings for this family, in
	// ascending order. Empty for mechanisms without discrete effort levels
	// (pure dynamic Gemini thinking has none pinned by default).
	ValidEfforts []string
	// DefaultEffort is the family's own default when reasoning is enabled but
	// no effort is pinned. Empty means "let the provider apply its own
	// default" (the adapter omits the field rather than guessing).
	DefaultEffort string
	// SupportsDynamic is true for mechanisms with a genuine adaptive/dynamic
	// mode (Gemini's ThinkingBudget=-1), as opposed to only discrete levels.
	SupportsDynamic bool
	// Mandatory is true when reasoning cannot be disabled for this family
	// (e.g. gpt-5-pro is always "high").
	Mandatory bool
}

// ModelReasoningRule reports a static, model-family reasoning capability
// opinion, mirroring ModelTemperatureRule. matched=false means "no static
// opinion" — for openai-chat models that means the caller should consult the
// discovered OpenRouter capability cache instead (see ResolveReasoningRequest).
//
// This table will go stale as new model families ship; update it alongside
// ModelTemperatureRule when a new reasoning-capable family launches.
func ModelReasoningRule(wireFormat WireFormat, model string) (profile ReasoningProfile, matched bool) {
	m := strings.ToLower(strings.TrimSpace(model))
	if m == "" {
		return ReasoningProfile{}, false
	}
	if i := strings.LastIndex(m, "/"); i >= 0 {
		m = m[i+1:]
	}

	switch wireFormat {
	case WireFormatGemini:
		if isGeminiLevelFamily(m) || strings.Contains(m, "gemini-2.5") {
			return ReasoningProfile{
				Mechanism:       ReasoningMechanismGeminiDynamic,
				ValidEfforts:    geminiReasoningEfforts(m),
				SupportsDynamic: true,
			}, true
		}
		return ReasoningProfile{}, false
	case WireFormatOpenAIResponses:
		switch {
		case strings.HasPrefix(m, "gpt-6-pro"):
			return ReasoningProfile{
				Mechanism:     ReasoningMechanismFixedEffort,
				ValidEfforts:  []string{"high"},
				DefaultEffort: "high",
				Mandatory:     true,
			}, true
		case strings.HasPrefix(m, "gpt-6"):
			return ReasoningProfile{
				Mechanism:     ReasoningMechanismFixedEffort,
				ValidEfforts:  []string{"none", "low", "medium", "high", "xhigh"},
				DefaultEffort: "medium",
			}, true
		case strings.HasPrefix(m, "gpt-5-chat"):
			return ReasoningProfile{}, false
		case strings.HasPrefix(m, "gpt-5-pro"):
			return ReasoningProfile{
				Mechanism:     ReasoningMechanismFixedEffort,
				ValidEfforts:  []string{"high"},
				DefaultEffort: "high",
				Mandatory:     true,
			}, true
		case strings.HasPrefix(m, "gpt-5.4"), strings.HasPrefix(m, "gpt-5.5"), strings.HasPrefix(m, "gpt-5.6"):
			return ReasoningProfile{
				Mechanism:     ReasoningMechanismFixedEffort,
				ValidEfforts:  []string{"none", "low", "medium", "high", "xhigh"},
				DefaultEffort: "medium",
			}, true
		case strings.HasPrefix(m, "gpt-5.1"), strings.HasPrefix(m, "gpt-5.2"), strings.HasPrefix(m, "gpt-5.3"):
			return ReasoningProfile{
				Mechanism:     ReasoningMechanismFixedEffort,
				ValidEfforts:  []string{"none", "low", "medium", "high"},
				DefaultEffort: "none",
			}, true
		case strings.HasPrefix(m, "gpt-5"):
			return ReasoningProfile{
				Mechanism:     ReasoningMechanismFixedEffort,
				ValidEfforts:  []string{"minimal", "low", "medium", "high"},
				DefaultEffort: "medium",
			}, true
		case strings.HasPrefix(m, "o1"), strings.HasPrefix(m, "o3"), strings.HasPrefix(m, "o4"):
			return ReasoningProfile{
				Mechanism:     ReasoningMechanismFixedEffort,
				ValidEfforts:  []string{"low", "medium", "high"},
				DefaultEffort: "medium",
			}, true
		default:
			return ReasoningProfile{}, false
		}
	case WireFormatAnthropic:
		return anthropicStaticReasoningProfile(m), true
	default:
		return ReasoningProfile{}, false
	}
}

func anthropicStaticReasoningProfile(m string) ReasoningProfile {
	switch {
	case strings.Contains(m, "4-5"), strings.Contains(m, "4.5"), strings.Contains(m, "claude-3"):
		// Claude 4.5 uses budget-based extended thinking (plus disabled);
		// Opus 4.5 also accepts effort, while Sonnet/Haiku 4.5 only use budget.
		return ReasoningProfile{
			Mechanism:       ReasoningMechanismAnthropic,
			ValidEfforts:    []string{"none", "low", "medium", "high"},
			SupportsDynamic: true,
		}
	case strings.Contains(m, "opus-5"), strings.Contains(m, "sonnet-5"),
		strings.Contains(m, "fable-5"), strings.Contains(m, "mythos"):
		def := "high"
		if strings.Contains(m, "opus-5") {
			def = "medium"
		}
		return ReasoningProfile{
			Mechanism:       ReasoningMechanismAnthropic,
			ValidEfforts:    []string{"low", "medium", "high", "xhigh", "max"},
			DefaultEffort:   def,
			SupportsDynamic: true,
			Mandatory:       true,
		}
	case strings.Contains(m, "haiku-5-5"), strings.Contains(m, "haiku-5.5"):
		return ReasoningProfile{
			Mechanism:       ReasoningMechanismAnthropic,
			ValidEfforts:    []string{"none", "low", "medium", "high", "xhigh", "max"},
			DefaultEffort:   "medium",
			SupportsDynamic: true,
		}
	default:
		return ReasoningProfile{
			Mechanism:       ReasoningMechanismAnthropic,
			ValidEfforts:    []string{"none", "low", "medium", "high", "xhigh", "max"},
			SupportsDynamic: true,
		}
	}
}

// geminiReasoningEfforts is the effort list offered for a Gemini model id
// that has already been lowercased and stripped of a provider prefix.
// Hydrogen adds xhigh. Every other Gemini family keeps the original four:
// a level the model rejects is clamped on the wire, not hidden here.
func geminiReasoningEfforts(model string) []string {
	if strings.Contains(model, "gemini-4-hydrogen") {
		return []string{"minimal", "low", "medium", "high", "xhigh"}
	}
	return []string{"minimal", "low", "medium", "high"}
}

// ReasoningResolution is the resolved reasoning request for one round,
// expressed without any dependency on the provider package (config is a leaf
// that provider imports, so it must not import provider back). Callers with
// access to provider.ReasoningRequest (internal/agent.Runner) translate this
// 1:1 when building the neutral GenerateRequest.
type ReasoningResolution struct {
	Effort  string
	Enabled bool
}

// resolveWireFormat looks up the wire format for a provider id, consulting
// its custom definition (if any) so presets and user-defined providers
// resolve the same way provider.ResolveEndpointConfig does.
// ResolveProviderWireFormat returns the effective WireFormat for providerID,
// checking a provider instance override before custom definition and preset
// defaults.
func ResolveProviderWireFormat(settings *Settings, providerID string) WireFormat {
	if settings == nil {
		return ""
	}
	norm := NormalizeProviderID(providerID)
	if inst := settings.ProviderInstance(norm); inst != nil && inst.WireFormat != "" {
		return inst.WireFormat
	}
	var custom *CustomProviderDefinition
	if settings.Providers != nil {
		if c, ok := settings.Providers.Custom[norm]; ok {
			custom = &c
		}
	}
	return ProviderWireFormat(norm, custom)
}

// ResolveModelWireFormat returns the effective WireFormat for (providerID, model).
// For multi-publisher providers such as BuiltInGeminiVertex, partner models
// (Anthropic Claude, Mistral, OpenMaaS, custom endpoints) resolve to their
// actual wire protocol instead of the provider's Gemini default.
func ResolveModelWireFormat(settings *Settings, providerID, model string) WireFormat {
	norm := NormalizeProviderID(providerID)
	if settings != nil {
		if inst := settings.ProviderInstance(norm); inst != nil && inst.WireFormat != "" {
			return inst.WireFormat
		}
	}
	if norm == string(BuiltInGeminiVertex) && strings.TrimSpace(model) != "" {
		return ParseVertexModelSpec(model).WireFormat
	}
	return ResolveProviderWireFormat(settings, providerID)
}

func resolveWireFormat(settings *Settings, providerID string) WireFormat {
	return ResolveProviderWireFormat(settings, providerID)
}

// ResolveReasoningRequest resolves what reasoning request (if any) should be
// sent for this round. sessionOverride is an ephemeral, non-persisted pin
// (owned by the caller, e.g. Runner's per-model /reasoning override) that
// takes precedence over everything else; pass "" when none is set.
//
// Resolution order:
//  1. sessionOverride (ephemeral, explicit)
//  2. pinned providers.<id>.models.<model>.reasoningEffort /
//     providers.<id>.reasoningEffort (persisted, explicit)
//  3. discovered OpenRouter per-model capability (default_enabled=true)
//  4. static model-family default (Gemini dynamic thinking; OpenAI Responses
//     families return nil here so the provider's own default applies — see
//     below)
//  5. nil (send nothing; current default behavior for unknown models)
//
// A nil result is not an error: it means the adapter should omit the
// reasoning field entirely, matching today's behavior for models with no
// known reasoning capability.
func ResolveReasoningRequest(settings *Settings, providerID, model, sessionOverride string) *ReasoningResolution {
	if settings == nil {
		return nil
	}

	if override := strings.ToLower(strings.TrimSpace(sessionOverride)); override != "" && override != SubagentReasoningEffortDefault {
		return clampReasoningOverride(settings, providerID, model, override)
	}

	inst := settings.ProviderInstance(providerID)
	pinned := ""
	var reasoningSupported *bool
	if inst != nil {
		if mc, ok := lookupModelConfig(inst, model); ok {
			pinned = strings.TrimSpace(mc.ReasoningEffort)
			reasoningSupported = mc.ReasoningSupported
		}
		if pinned == "" {
			pinned = strings.TrimSpace(inst.ReasoningEffort)
		}
	}
	if pinned != "" {
		return &ReasoningResolution{Effort: pinned, Enabled: true}
	}

	wireFormat := ResolveModelWireFormat(settings, providerID, model)
	if profile, matched := ModelReasoningRule(wireFormat, model); matched {
		switch profile.Mechanism {
		case ReasoningMechanismGeminiDynamic, ReasoningMechanismAnthropic:
			// Dynamic/adaptive by default: empty effort tells the adapter to
			// let the provider apply its own default reasoning behavior.
			return &ReasoningResolution{Enabled: true}
		case ReasoningMechanismFixedEffort:
			// Let the provider apply its own family default; omitting the
			// field entirely matches today's behavior.
			return nil
		}
	}

	if wireFormat == WireFormatOpenAIChat && reasoningSupported != nil && *reasoningSupported {
		return &ReasoningResolution{Enabled: true}
	}

	return nil
}

// clampReasoningOverride adapts a model-agnostic override (such as a per-slot
// subagent reasoningEffort) to what (providerID, model) actually supports so
// cross-model/cross-provider routing never emits an unsupported effort value.
func clampReasoningOverride(settings *Settings, providerID, model, override string) *ReasoningResolution {
	efforts, _, mandatory, known := ModelReasoningOptions(settings, providerID, model)
	wireFormat := ResolveModelWireFormat(settings, providerID, model)

	if !known {
		if wireFormat == WireFormatGemini || wireFormat == WireFormatOpenAIResponses {
			return nil
		}
		return &ReasoningResolution{Effort: override, Enabled: true}
	}
	if len(efforts) == 0 && !mandatory {
		if inst := settings.ProviderInstance(providerID); inst != nil {
			if mc, ok := lookupModelConfig(inst, model); ok && mc.ReasoningSupported != nil && !*mc.ReasoningSupported {
				return nil
			}
		}
		return &ReasoningResolution{Effort: override, Enabled: true}
	}

	if override == "none" || override == "off" {
		if mandatory {
			if lowest := lowestPositiveEffort(efforts); lowest != "" {
				return &ReasoningResolution{Effort: lowest, Enabled: true}
			}
			return &ReasoningResolution{Enabled: true}
		}
		if wireFormat == WireFormatOpenAIResponses && len(efforts) > 0 && !slices.Contains(efforts, "none") {
			return &ReasoningResolution{Effort: efforts[0], Enabled: true}
		}
		return &ReasoningResolution{Effort: override, Enabled: true}
	}

	if len(efforts) == 0 || slices.Contains(efforts, override) {
		return &ReasoningResolution{Effort: override, Enabled: true}
	}
	if clamped := nearestPositiveEffort(efforts, override); clamped != "" {
		return &ReasoningResolution{Effort: clamped, Enabled: true}
	}
	return &ReasoningResolution{Effort: override, Enabled: true}
}

func reasoningEffortRank(effort string) int {
	switch strings.ToLower(strings.TrimSpace(effort)) {
	case "minimal":
		return 1
	case "low":
		return 2
	case "medium":
		return 3
	case "high":
		return 4
	case "xhigh":
		return 5
	case "max":
		return 6
	default:
		return 0
	}
}

func lowestPositiveEffort(efforts []string) string {
	best := ""
	bestRank := 999
	for _, e := range efforts {
		r := reasoningEffortRank(e)
		if r > 0 && r < bestRank {
			best = e
			bestRank = r
		}
	}
	return best
}

func nearestPositiveEffort(efforts []string, target string) string {
	reqRank := reasoningEffortRank(target)
	if reqRank == 0 {
		return ""
	}
	best := ""
	bestRank := 0
	bestDiff := 999
	for _, cand := range efforts {
		cRank := reasoningEffortRank(cand)
		if cRank == 0 {
			continue
		}
		diff := cRank - reqRank
		if diff < 0 {
			diff = -diff
		}
		if diff < bestDiff || (diff == bestDiff && cRank < bestRank) {
			best = cand
			bestRank = cRank
			bestDiff = diff
		}
	}
	return best
}

// ModelReasoningOptions returns the effort levels a model is known to accept,
// plus its advertised default and whether reasoning is mandatory. known is
// false when neither the static family table nor a discovery cache has an
// opinion — callers should then offer only "default (inherit)" (and optionally
// an unverified custom entry).
//
// Resolution order:
//  1. static ModelReasoningRule (Gemini / OpenAI Responses families)
//  2. cached ReasoningEfforts from activation-time discovery
//  3. known=false
//
// When discovery ran and reported the model as not reasoning-capable,
// known=true with an empty efforts slice (callers should not offer levels).
func ModelReasoningOptions(settings *Settings, providerID, model string) (efforts []string, defaultEffort string, mandatory, known bool) {
	wireFormat := ResolveModelWireFormat(settings, providerID, model)
	if wireFormat == WireFormatAnthropic && settings != nil {
		if inst := settings.ProviderInstance(providerID); inst != nil {
			if mc, ok := lookupModelConfig(inst, model); ok && (len(mc.ThinkingTypes) > 0 || len(mc.ReasoningEfforts) > 0) {
				mandatory = len(mc.ThinkingTypes) > 0 && !slices.Contains(mc.ThinkingTypes, "disabled")
				discoveredEfforts := mc.ReasoningEfforts
				if len(discoveredEfforts) == 0 {
					// Claude 4.5 models advertise thinking.types (budget-based)
					// without effort capabilities; fall back to the static family
					// effort levels so low/medium/high remain selectable.
					discoveredEfforts = anthropicStaticReasoningProfile(strings.ToLower(strings.TrimSpace(model))).ValidEfforts
				}
				out := make([]string, 0, 1+len(discoveredEfforts))
				if !mandatory && !slices.Contains(discoveredEfforts, "none") {
					out = append(out, "none")
				}
				for _, e := range discoveredEfforts {
					if mandatory && e == "none" {
						continue
					}
					out = append(out, e)
				}
				return out, mc.ReasoningDefaultEffort, mandatory, true
			}
		}
	}
	if profile, matched := ModelReasoningRule(wireFormat, model); matched {
		return append([]string(nil), profile.ValidEfforts...), profile.DefaultEffort, profile.Mandatory, true
	}
	if settings == nil {
		return nil, "", false, false
	}
	inst := settings.ProviderInstance(providerID)
	if inst == nil {
		return nil, "", false, false
	}
	mc, ok := lookupModelConfig(inst, model)
	if !ok || mc.ReasoningSupported == nil {
		return nil, "", false, false
	}
	mandatory = mc.ReasoningMandatory != nil && *mc.ReasoningMandatory
	if !*mc.ReasoningSupported {
		return nil, "", mandatory, true
	}
	if len(mc.ReasoningEfforts) == 0 && mc.ReasoningSupportsMaxTokens {
		efforts := []string{"none", "minimal", "low", "medium", "high", "xhigh"}
		if mandatory {
			efforts = efforts[1:]
		}
		return efforts, mc.ReasoningDefaultEffort, mandatory, true
	}
	return append([]string(nil), mc.ReasoningEfforts...), mc.ReasoningDefaultEffort, mandatory, true
}

// DescribeReasoningCapability renders a short, human-readable, one-line
// description of a model's resolved reasoning capability for read-only
// display in settings UIs (the /models dialog capability hint, /reasoning
// show's summary line). It never pins or persists anything — purely
// descriptive, sourced from ModelReasoningOptions.
func DescribeReasoningCapability(settings *Settings, providerID, model string) string {
	efforts, defaultEffort, mandatory, known := ModelReasoningOptions(settings, providerID, model)
	if !known {
		return "not supported / unknown for this model"
	}

	wireFormat := ResolveModelWireFormat(settings, providerID, model)
	if profile, matched := ModelReasoningRule(wireFormat, model); matched {
		switch profile.Mechanism {
		case ReasoningMechanismGeminiDynamic:
			return "adaptive (dynamic thinking) — decides depth per turn; pin a level or disable with 'none'"
		case ReasoningMechanismAnthropic:
			levels := strings.Join(efforts, ", ")
			if mandatory {
				return fmt.Sprintf("adaptive thinking, mandatory — %s", levels)
			}
			return fmt.Sprintf("adaptive thinking — %s (set 'none' to disable)", levels)
		case ReasoningMechanismFixedEffort:
			levels := strings.Join(profile.ValidEfforts, ", ")
			if profile.Mandatory {
				return fmt.Sprintf("fixed effort, mandatory — %s", levels)
			}
			return fmt.Sprintf("fixed effort, adaptive by default — %s", levels)
		}
	}

	if len(efforts) == 0 && !mandatory {
		// Discovery ran and either reported unsupported or enabled-with-no-list.
		inst := settings.ProviderInstance(providerID)
		if inst != nil {
			if mc, ok := lookupModelConfig(inst, model); ok && mc.ReasoningSupported != nil && !*mc.ReasoningSupported {
				return "not offered for this model (discovered)"
			}
		}
		return "adaptive by default — enabled (discovered reasoning-capable model)"
	}
	if len(efforts) > 0 {
		levels := strings.Join(efforts, ", ")
		if mandatory {
			return fmt.Sprintf("discovered reasoning, mandatory — %s", levels)
		}
		if defaultEffort != "" {
			return fmt.Sprintf("discovered reasoning — %s (default: %s)", levels, defaultEffort)
		}
		return fmt.Sprintf("discovered reasoning — %s", levels)
	}
	if mandatory {
		return "discovered reasoning-capable model (mandatory)"
	}
	return "adaptive by default — enabled (discovered reasoning-capable model)"
}

// ResolveThinkingBudget returns the reasoning-token budget configured for a
// (provider, model) and whether it should also be enforced client-side.
//
// tokens is advisory: it is advertised to the provider on every request so a
// server that understands a budget (llama.cpp, Gemini) can enforce it during
// generation, which is always better than cutting a stream. hard adds a
// client-side backstop for servers that ignore the advertisement.
//
// Both are per-model only (providers.<id>.models.<model>.*); there is
// deliberately no provider-wide fallback. A non-positive budget resolves to
// (0, false) so a stray hardThinkingBudget with no budget cannot cut anything.
func ResolveThinkingBudget(settings *Settings, providerID, model string) (tokens int, hard bool) {
	if settings == nil {
		return 0, false
	}
	inst := settings.ProviderInstance(providerID)
	if inst == nil {
		return 0, false
	}
	mc, ok := lookupModelConfig(inst, model)
	if !ok || mc.ThinkingBudgetTokens == nil || *mc.ThinkingBudgetTokens <= 0 {
		return 0, false
	}
	return *mc.ThinkingBudgetTokens, mc.HardThinkingBudget != nil && *mc.HardThinkingBudget
}
