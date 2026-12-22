package provider

import (
	"fmt"
	"slices"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/config"
)

// PresetApplyResult describes the effect of applying a system-prompt preset so
// the wizard can show the user what changed. Temperature and compression are not
// persisted by the preset (they resolve dynamically from personality/variant and
// model family); the result reports the resolved defaults for the info message
// and whether the user has pinned an explicit override that takes precedence.
type PresetApplyResult struct {
	PresetID    string
	Label       string
	Personality string
	Variant     string
	// DefaultTemperature is the generic personality default (nil = let the
	// model/server decide). Model-family rules may still override per model.
	DefaultTemperature *float64
	// TemperaturePinned is true when the provider has an explicit temperature
	// override, which wins over the preset default.
	TemperaturePinned bool
	// CompressionThreshold is the variant default applied when unpinned.
	CompressionThreshold float64
	// CompressionPinned is true when the provider has an explicit
	// compressionThreshold override, which wins over the preset default.
	CompressionPinned bool
}

// ApplySystemPromptPreset writes a preset's personality and variant onto the
// provider instance. It does not overwrite the temperature or compression knobs:
// those resolve dynamically (personality/variant default unless the user pinned a
// value), so the result reports the effective defaults for an info message.
func ApplySystemPromptPreset(settings *config.Settings, providerID, presetID string) (PresetApplyResult, error) {
	if settings == nil {
		return PresetApplyResult{}, fmt.Errorf("apply system prompt preset: settings are required")
	}
	preset, ok := config.LookupPreset(presetID)
	if !ok {
		return PresetApplyResult{}, fmt.Errorf("apply system prompt preset: unknown preset %q", presetID)
	}
	canonical := config.NormalizeProviderID(providerID)
	cfg, err := ensureProviderInstance(settings, canonical)
	if err != nil {
		return PresetApplyResult{}, err
	}
	cfg.Personality = preset.Personality
	cfg.PromptMode = config.PromptMode(preset.Variant)
	if err := setProviderInstance(settings, canonical, cfg); err != nil {
		return PresetApplyResult{}, err
	}
	return PresetApplyResult{
		PresetID:             preset.ID,
		Label:                preset.Label,
		Personality:          preset.Personality,
		Variant:              preset.Variant,
		DefaultTemperature:   config.PersonalityDefaultTemperature(preset.Personality),
		TemperaturePinned:    cfg.Temperature != nil,
		CompressionThreshold: config.VariantCompressionThreshold(preset.Variant),
		CompressionPinned:    cfg.CompressionThreshold != nil,
	}, nil
}

// MaybeSetContextLimit applies a discovered context limit to a provider instance
// unless the user has pinned contextLimit explicitly. It returns whether the
// value changed. A non-positive limit is a no-op.
func MaybeSetContextLimit(settings *config.Settings, providerID string, limit int) (bool, error) {
	if settings == nil {
		return false, fmt.Errorf("set context limit: settings are required")
	}
	if limit <= 0 {
		return false, nil
	}
	canonical := config.NormalizeProviderID(providerID)
	if inst := providerInstance(settings, canonical); inst != nil {
		if !config.ResolveContextLimitPreferDiscovered(settings) {
			if inst.ContextLimitUserSet != nil && *inst.ContextLimitUserSet {
				return false, nil
			}
		}
		if inst.ContextLimit != nil && *inst.ContextLimit == limit {
			return false, nil
		}
	}
	cfg, err := ensureProviderInstance(settings, canonical)
	if err != nil {
		return false, err
	}
	cfg.ContextLimit = &limit
	cfg.ContextLimitUserSet = nil
	return true, setProviderInstance(settings, canonical, cfg)
}

// MaybeSetModelContextLimit writes a discovered context limit onto
// providers.<id>.models.<model>.contextLimit. Unlike MaybeSetContextLimit it
// does not touch the provider-wide pin, so one large-window model cannot
// starve a smaller sibling. A non-positive limit or empty model is a no-op.
func MaybeSetModelContextLimit(settings *config.Settings, providerID, model string, limit int) (bool, error) {
	if settings == nil {
		return false, fmt.Errorf("set model context limit: settings are required")
	}
	if limit <= 0 || model == "" {
		return false, nil
	}
	canonical := config.NormalizeProviderID(providerID)
	if inst := providerInstance(settings, canonical); inst != nil {
		if mc, ok := config.LookupModelConfig(inst, model); ok && mc.ContextLimit != nil && *mc.ContextLimit == limit {
			return false, nil
		}
	}
	cfg, err := ensureProviderInstance(settings, canonical)
	if err != nil {
		return false, err
	}
	if cfg.Models == nil {
		cfg.Models = make(map[string]config.ProviderModelConfig)
	}
	mc := cfg.Models[model]
	if mc.ContextLimit != nil && *mc.ContextLimit == limit {
		return false, nil
	}
	mc.ContextLimit = &limit
	cfg.Models[model] = mc
	return true, setProviderInstance(settings, canonical, cfg)
}

// ReasoningCapabilityKnown reports whether a model's reasoning capability has
// already been cached (by a prior MaybeSetReasoningCapability call), so
// callers can skip a redundant discovery round-trip.
func ReasoningCapabilityKnown(settings *config.Settings, providerID, model string) bool {
	inst := providerInstance(settings, config.NormalizeProviderID(providerID))
	if inst == nil {
		return false
	}
	mc, ok := config.LookupModelConfig(inst, model)
	return ok && (mc.ReasoningSupported != nil || mc.ReasoningProbed)
}

// MaybeSetReasoningCapability caches a discovered per-model reasoning
// capability (currently only OpenRouter reports one) unless the user has
// already pinned an explicit reasoningEffort for this model — pinning is a
// stronger, explicit signal that should never be overwritten by discovery. A
// nil info is a no-op (nothing discovered). Mirrors MaybeSetContextLimit.
//
// Persists SupportedEfforts and DefaultEffort alongside the bool flags so the
// /models picker and /reasoning validation can offer only the levels this
// model actually advertises.
func MaybeSetReasoningCapability(settings *config.Settings, providerID, model string, info *ModelReasoningInfo) (bool, error) {
	if settings == nil {
		return false, fmt.Errorf("set reasoning capability: settings are required")
	}
	if info == nil || model == "" {
		return false, nil
	}
	canonical := config.NormalizeProviderID(providerID)
	cfg, err := ensureProviderInstance(settings, canonical)
	if err != nil {
		return false, err
	}
	if cfg.Models == nil {
		cfg.Models = make(map[string]config.ProviderModelConfig)
	}
	// Cache discovered capability metadata even when the user already pinned an
	// explicit ReasoningEffort so ModelReasoningOptions stays known=true; the
	// user's ReasoningEffort field itself is never modified here.
	mc := cfg.Models[model]
	supported := info.DefaultEnabled
	mandatory := info.Mandatory
	efforts := append([]string(nil), info.SupportedEfforts...)
	defaultEffort := strings.TrimSpace(info.DefaultEffort)
	if mc.ReasoningSupported != nil && *mc.ReasoningSupported == supported &&
		mc.ReasoningMandatory != nil && *mc.ReasoningMandatory == mandatory &&
		slices.Equal(mc.ReasoningEfforts, efforts) &&
		mc.ReasoningDefaultEffort == defaultEffort &&
		mc.ReasoningSupportsMaxTokens == info.SupportsMaxTokens {
		return false, nil
	}
	mc.ReasoningSupported = &supported
	mc.ReasoningMandatory = &mandatory
	mc.ReasoningEfforts = efforts
	mc.ReasoningDefaultEffort = defaultEffort
	mc.ReasoningSupportsMaxTokens = info.SupportsMaxTokens
	mc.ReasoningProbed = false // real capability supersedes a silent probe
	cfg.Models[model] = mc
	return true, setProviderInstance(settings, canonical, cfg)
}

// MaybeSetModelCapabilities caches Anthropic's discovered max_tokens and
// thinking.types on ProviderModelConfig without overwriting user pins.
func MaybeSetModelCapabilities(settings *config.Settings, providerID, model string, maxOutputTokens int, thinkingTypes []string) (bool, error) {
	if settings == nil {
		return false, fmt.Errorf("set model capabilities: settings are required")
	}
	if model == "" || (maxOutputTokens <= 0 && len(thinkingTypes) == 0) {
		return false, nil
	}
	canonical := config.NormalizeProviderID(providerID)
	cfg, err := ensureProviderInstance(settings, canonical)
	if err != nil {
		return false, err
	}
	if cfg.Models == nil {
		cfg.Models = make(map[string]config.ProviderModelConfig)
	}
	mc := cfg.Models[model]
	changed := false
	if maxOutputTokens > 0 && (mc.MaxOutputTokens == nil || *mc.MaxOutputTokens != maxOutputTokens) {
		v := maxOutputTokens
		mc.MaxOutputTokens = &v
		changed = true
	}
	if len(thinkingTypes) > 0 && !slices.Equal(mc.ThinkingTypes, thinkingTypes) {
		mc.ThinkingTypes = append([]string(nil), thinkingTypes...)
		changed = true
	}
	if !changed {
		return false, nil
	}
	cfg.Models[model] = mc
	return true, setProviderInstance(settings, canonical, cfg)
}

// MarkReasoningProbed records that activation-time discovery queried the
// provider catalog for this model and found no reasoning block. Suppresses
// re-fetches via ReasoningCapabilityKnown while leaving ModelReasoningOptions
// known=false (so the picker still offers an unverified custom entry).
// No-ops when ReasoningSupported is already set or the user has pinned an
// explicit reasoningEffort. Returns true when settings were mutated.
func MarkReasoningProbed(settings *config.Settings, providerID, model string) (bool, error) {
	if settings == nil {
		return false, fmt.Errorf("mark reasoning probed: settings are required")
	}
	if model == "" {
		return false, nil
	}
	canonical := config.NormalizeProviderID(providerID)
	if inst := providerInstance(settings, canonical); inst != nil {
		if mc, ok := config.LookupModelConfig(inst, model); ok {
			if mc.ReasoningEffort != "" || mc.ReasoningSupported != nil {
				return false, nil
			}
			if mc.ReasoningProbed {
				return false, nil
			}
		}
	}
	cfg, err := ensureProviderInstance(settings, canonical)
	if err != nil {
		return false, err
	}
	if cfg.Models == nil {
		cfg.Models = make(map[string]config.ProviderModelConfig)
	}
	mc := cfg.Models[model]
	mc.ReasoningProbed = true
	cfg.Models[model] = mc
	return true, setProviderInstance(settings, canonical, cfg)
}

// CurrentSystemPromptPreset returns the preset id that matches the provider's
// stored personality + promptMode, falling back to the resolved global defaults.
func CurrentSystemPromptPreset(settings *config.Settings, providerID string) string {
	personality := config.ResolvePersonality(settings, providerID, "")
	variant := config.ResolveVariant(settings, providerID, "")
	if preset, ok := config.PresetForPersonalityVariant(personality, variant); ok {
		return preset.ID
	}
	return ""
}

// ResetProviderInstanceOverrides clears the behavioral instance overrides for a
// provider (temperature, compression, personality, masking, ...), preserving the
// structural fields (model, baseUrl, wireFormat), the curated activeModels set,
// and any unknown round-tripped keys. It does not touch the API key or a custom
// provider's definition.
func ResetProviderInstanceOverrides(settings *config.Settings, providerID string) error {
	if settings == nil {
		return fmt.Errorf("reset provider settings: settings are required")
	}
	canonical := config.NormalizeProviderID(providerID)
	inst := providerInstance(settings, canonical)
	if inst == nil {
		return nil
	}
	reset := &config.ProviderInstanceConfig{
		Model:           inst.Model,
		BaseURL:         inst.BaseURL,
		WireFormat:      inst.WireFormat,
		WorkspaceID:     inst.WorkspaceID,
		Project:         inst.Project,
		Location:        inst.Location,
		Engine:          inst.Engine,
		Assistant:       inst.Assistant,
		Collection:      inst.Collection,
		DataStores:      inst.DataStores,
		CredentialsFile: inst.CredentialsFile,
		ActiveModels:    inst.ActiveModels,
		Extra:           inst.Extra,
	}
	return setProviderInstance(settings, canonical, reset)
}

// ClearProviderSetting removes a single instance override so the field falls back
// to its resolved default.
func ClearProviderSetting(settings *config.Settings, providerID, key string) error {
	if settings == nil {
		return fmt.Errorf("clear provider setting: settings are required")
	}
	canonical := config.NormalizeProviderID(providerID)
	cfg, err := ensureProviderInstance(settings, canonical)
	if err != nil {
		return err
	}
	switch key {
	case "model":
		cfg.Model = ""
	case "baseUrl":
		cfg.BaseURL = ""
	case "workspaceId":
		cfg.WorkspaceID = ""
	case "project":
		cfg.Project = ""
	case "location":
		cfg.Location = ""
	case "engine":
		cfg.Engine = ""
	case "assistant":
		cfg.Assistant = ""
	case "collection":
		cfg.Collection = ""
	case "dataStores":
		cfg.DataStores = ""
	case "credentialsFile":
		cfg.CredentialsFile = ""
	case "webGrounding":
		cfg.WebGrounding = nil
	case "promptMode":
		cfg.PromptMode = ""
	case "personality":
		cfg.Personality = ""
	case "toolCallParsing":
		cfg.ToolCallParsing = ""
	case "systemPromptOverride":
		cfg.SystemPromptOverride = ""
	case "reasoningEffort":
		cfg.ReasoningEffort = ""
	case "contextLimit":
		cfg.ContextLimit = nil
		cfg.ContextLimitUserSet = nil
	case "timeout":
		cfg.Timeout = nil
	case "connectTimeout":
		cfg.ConnectTimeout = nil
	case "firstTokenTimeout":
		cfg.FirstTokenTimeout = nil
	case "compressionThreshold":
		cfg.CompressionThreshold = nil
	case "preserveFraction":
		cfg.PreserveFraction = nil
	case "temperature":
		cfg.Temperature = nil
	case "enableTools":
		cfg.EnableTools = nil
	case "showThinking":
		cfg.ShowThinking = nil
	case "useResponseChaining":
		cfg.UseResponseChaining = nil
	case "toolOutputMaskingEnabled":
		cfg.ToolOutputMaskingEnabled = nil
	case "toolOutputMaskingProtectionFraction":
		cfg.ToolOutputMaskingProtectionFraction = nil
	case "toolOutputMaskingPrunableFraction":
		cfg.ToolOutputMaskingPrunableFraction = nil
	case "toolOutputMaskingProtectLatestTurn":
		cfg.ToolOutputMaskingProtectLatestTurn = nil
	default:
		return fmt.Errorf("clear provider setting: unsupported key %q", key)
	}
	return setProviderInstance(settings, canonical, cfg)
}
