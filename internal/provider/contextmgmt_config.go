package provider

import (
	"net/netip"
	"net/url"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/config"
)

// DefaultLocalContextLimit is the assumed context window (in tokens) for an
// openai-chat provider that does not declare one. It mirrors the fork's
// getLocalContextLimit fallback.
const DefaultLocalContextLimit = 32_768

const (
	// largeContextWindowThreshold separates small local windows (where early
	// 0.45 compression and adaptive tightening protect against OOM/overflow)
	// from large cloud windows (128k–1M) where those thresholds waste most of
	// the context window.
	largeContextWindowThreshold = 128_000
	// largeContextCompressionThreshold is the default unpinned compression
	// trigger for windows >= largeContextWindowThreshold (with the 0.85 safety
	// factor this fires at ~55% of raw window instead of ~38%).
	largeContextCompressionThreshold = 0.65
)

const (
	// anthropicDenseTokenizerScale is the cold-start multiplier applied to
	// chars/4 estimates for Anthropic models using the Opus 4.7+/5.x tokenizer
	// (~2.5 chars/token vs 4 chars/token) before live usage calibrates it.
	anthropicDenseTokenizerScale = 1.5
	// geminiColdStartTokenizerScale is the cold-start multiplier applied to
	// chars/4 estimates on the Gemini wire before live usage calibrates it.
	// Code- and JSON-heavy tool histories measure ~1.33x chars/4 on Gemini's
	// SentencePiece tokenizer; 1.25 paired with the 0.85 budget safety factor
	// covers ratios up to ~1.47 on turn one after a resume.
	geminiColdStartTokenizerScale = 1.25
	// maxReservedResponseDivisor caps ReservedResponseTokens at 1/4 of
	// ContextLimit so a small manual window is never starved by max_tokens.
	maxReservedResponseDivisor = 4
)

// ContextManagementConfig holds the resolved context-management knobs
// for the active provider. Zero-valued fraction/threshold fields mean "use the
// contextmgmt package default" — callers must not treat 0 as a literal value.
type ContextManagementConfig struct {
	// Enabled is true when the active provider uses a stateless wire format
	// (openai-chat, gemini, or anthropic). Every defense is gated on this.
	// openai-responses is disabled because it chains turns server-side via
	// previous_response_id, so mutating history client-side desynchronizes the chain.
	Enabled bool

	// Adaptive is true when adaptive threshold tightening is enabled. This is
	// tuned for small local windows and is disabled on large-context endpoints.
	Adaptive bool

	// ContextLimit is the model context window in tokens.
	ContextLimit int
	// ContextLimitIsFallback is true only when ContextLimit fell all the way
	// through to DefaultLocalContextLimit with no pinned, discovered, static,
	// custom, or preset limit available.
	ContextLimitIsFallback bool
	// ReservedResponseTokens is the output-token reservation subtracted from
	// the message budget (0 means use the caller's default). Anthropic sets
	// this from the model's max_tokens because Anthropic counts input +
	// max_tokens against the context window.
	ReservedResponseTokens int
	// EstimateScale is the cold-start multiplier applied to chars/4 token
	// estimates before provider-reported Usage.InputTokens calibrates the
	// ratio (1.0 for standard ~4 chars/token models, 1.5 for Opus 4.7+/5.x).
	EstimateScale float64

	// CompressionThreshold is the user-configured base trigger fraction (0 if unset).
	CompressionThreshold float64
	// CompressionThresholdUserSet is true when the user pinned the threshold,
	// which disables adaptive tightening.
	CompressionThresholdUserSet bool
	// PreserveFraction is the fraction of recent history kept raw (0 if unset).
	PreserveFraction float64

	// MaskingEnabled toggles tool-output masking (default true).
	MaskingEnabled bool
	// MaskingProtectionFraction reserves a fraction of the window (0 if unset).
	MaskingProtectionFraction float64
	// MaskingPrunableFraction buffers a fraction before masking (0 if unset).
	MaskingPrunableFraction float64
	// MaskingProtectLatestTurn skips the most recent turn (default true).
	MaskingProtectLatestTurn bool
}

// ResolveContextManagement resolves the context-management knobs for the active
// provider, merging built-in defaults, custom-provider defaults, and per-instance
// overrides. liveModel is the mode-resolved model id at call time; pass an empty
// string to fall back to the endpoint's persisted default model. It never errors:
// on any resolution failure it returns a disabled, default-populated config so
// callers degrade to a pure pass-through.
func ResolveContextManagement(settings *config.Settings, liveModel string) ContextManagementConfig {
	cm := ContextManagementConfig{
		ContextLimit:             DefaultLocalContextLimit,
		ContextLimitIsFallback:   true,
		EstimateScale:            1.0,
		MaskingEnabled:           true,
		MaskingProtectLatestTurn: true,
	}
	if settings == nil {
		return cm
	}
	endpoint, err := ResolveEndpointConfig(settings)
	if err != nil {
		return cm
	}
	providerID := endpoint.ProviderID
	// Use the caller-supplied live model for per-model lookup; fall back to the
	// endpoint's persisted default when the caller passes "".
	modelForLookup := liveModel
	if modelForLookup == "" {
		modelForLookup = endpoint.Model
	}
	effectiveWire := config.ResolveModelWireFormat(settings, providerID, modelForLookup)
	if effectiveWire == "" {
		effectiveWire = endpoint.WireFormat
	}
	cm.Enabled = effectiveWire == config.WireFormatOpenAIChat ||
		effectiveWire == config.WireFormatGemini ||
		effectiveWire == config.WireFormatAnthropic

	staticLimit := 0
	if isCloudStaticContextEndpoint(endpoint.ProviderID, endpoint.BaseURL) {
		staticLimit = StaticContextLimit(modelForLookup)
	}
	providerDefault := config.ProviderDefaultContextLimit(endpoint.ProviderID)
	cm.ContextLimit, cm.ContextLimitIsFallback = resolveContextLimit(settings, providerID, modelForLookup, staticLimit, providerDefault)
	// Adaptive tightening is tuned for small local windows; disable it on
	// large-context (>= 128k) cloud models so weak tool-heavy compressions do
	// not prematurely crush usable context down to 30%.
	cm.Adaptive = effectiveWire == config.WireFormatOpenAIChat && cm.ContextLimit < largeContextWindowThreshold
	if effectiveWire == config.WireFormatGemini {
		cm.EstimateScale = geminiColdStartTokenizerScale
	}
	if effectiveWire == config.WireFormatAnthropic {
		cm.ReservedResponseTokens = resolveAnthropicReservedResponseTokens(settings, providerID, modelForLookup, cm.ContextLimit)
		if isAnthropicDenseTokenizerModel(modelForLookup) {
			cm.EstimateScale = anthropicDenseTokenizerScale
		}
	}
	applyInstanceContextKnobs(&cm, providerInstance(settings, providerID))
	if !cm.CompressionThresholdUserSet {
		if effectiveWire == config.WireFormatGemini {
			cm.CompressionThreshold = 0.5
		} else {
			// Seed an unpinned threshold from the system-prompt variant and
			// resolved context size so small local presets compress earlier
			// while 128k+ windows retain most of their context before summarizing.
			variant := config.ResolveVariant(settings, providerID, modelForLookup)
			if cm.ContextLimit >= largeContextWindowThreshold && config.CanonicalVariant(variant) != config.VariantLite {
				cm.CompressionThreshold = largeContextCompressionThreshold
			} else {
				cm.CompressionThreshold = config.VariantCompressionThreshold(variant)
			}
		}
	}
	return cm
}

func resolveContextLimit(settings *config.Settings, providerID, model string, staticLimit, providerDefault int) (int, bool) {
	inst := providerInstance(settings, providerID)
	var modelLimit, instLimit int
	instUserSet := false
	if inst != nil {
		if model != "" {
			if mc, ok := config.LookupModelConfig(inst, model); ok && mc.ContextLimit != nil && *mc.ContextLimit > 0 {
				modelLimit = *mc.ContextLimit
			}
		}
		if inst.ContextLimit != nil && *inst.ContextLimit > 0 {
			instLimit = *inst.ContextLimit
			instUserSet = inst.ContextLimitUserSet != nil && *inst.ContextLimitUserSet
		}
	}
	preferDiscovered := config.ResolveContextLimitPreferDiscovered(settings)
	switch {
	case modelLimit > 0 && instLimit > 0 && instUserSet && !preferDiscovered:
		return min(modelLimit, instLimit), false
	case modelLimit > 0:
		// Per-model discovered/pinned limits override stale non-user-set
		// provider-wide limits so smaller siblings never cap larger ones.
		return modelLimit, false
	case instLimit > 0:
		return instLimit, false
	case staticLimit > 0:
		// Per-model static cloud limits beat broad provider defaults (e.g.
		// Claude 4.5 200k vs Anthropic 1M; GPT-5 400k vs OpenAI 128k).
		return staticLimit, false
	}
	if settings.Providers != nil {
		if custom, ok := settings.Providers.Custom[providerID]; ok {
			if custom.DefaultContextLimit != nil && *custom.DefaultContextLimit > 0 {
				return *custom.DefaultContextLimit, false
			}
		}
	}
	if providerDefault > 0 {
		return providerDefault, false
	}
	return DefaultLocalContextLimit, true
}

func applyInstanceContextKnobs(cm *ContextManagementConfig, inst *config.ProviderInstanceConfig) {
	if inst == nil {
		return
	}
	if inst.CompressionThreshold != nil {
		cm.CompressionThreshold = *inst.CompressionThreshold
		cm.CompressionThresholdUserSet = true
	}
	if inst.PreserveFraction != nil {
		cm.PreserveFraction = *inst.PreserveFraction
	}
	if inst.ToolOutputMaskingEnabled != nil {
		cm.MaskingEnabled = *inst.ToolOutputMaskingEnabled
	}
	if inst.ToolOutputMaskingProtectionFraction != nil {
		cm.MaskingProtectionFraction = *inst.ToolOutputMaskingProtectionFraction
	}
	if inst.ToolOutputMaskingPrunableFraction != nil {
		cm.MaskingPrunableFraction = *inst.ToolOutputMaskingPrunableFraction
	}
	if inst.ToolOutputMaskingProtectLatestTurn != nil {
		cm.MaskingProtectLatestTurn = *inst.ToolOutputMaskingProtectLatestTurn
	}
}

func resolveAnthropicReservedResponseTokens(settings *config.Settings, providerID, model string, contextLimit int) int {
	maxOut := anthropicDefaultMaxTokens
	if inst := providerInstance(settings, providerID); inst != nil && model != "" {
		if mc, ok := config.LookupModelConfig(inst, model); ok && mc.MaxOutputTokens != nil && *mc.MaxOutputTokens > 0 {
			maxOut = *mc.MaxOutputTokens
		}
	}
	if contextLimit > 0 {
		if capTokens := contextLimit / maxReservedResponseDivisor; capTokens > 0 && maxOut > capTokens {
			maxOut = capTokens
		}
	}
	return maxOut
}

func isAnthropicDenseTokenizerModel(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	if i := strings.LastIndex(m, "/"); i >= 0 {
		m = m[i+1:]
	}
	for _, prefix := range []string{
		"claude-opus-5",
		"claude-sonnet-5",
		"claude-haiku-5",
		"claude-fable-5",
		"claude-mythos-5",
		"claude-opus-4-7",
		"claude-opus-4-8",
	} {
		if strings.HasPrefix(m, prefix) {
			return true
		}
	}
	return false
}

// CloudStaticContextLimit returns StaticContextLimit(modelID) only when
// providerID resolves to a known cloud preset targeting a non-local URL. For
// custom local servers (such as vLLM or llama-server) or private/loopback URLs
// it returns 0 so callers never persist an open-weight theoretical 1M limit
// over a smaller local --max-model-len.
func CloudStaticContextLimit(settings *config.Settings, providerID, modelID string) int {
	endpoint, err := ResolveEndpointForProvider(settings, providerID)
	if err != nil {
		return 0
	}
	if !isCloudStaticContextEndpoint(endpoint.ProviderID, endpoint.BaseURL) {
		return 0
	}
	return StaticContextLimit(modelID)
}

func isCloudStaticContextEndpoint(providerID, baseURL string) bool {
	norm := config.NormalizeProviderID(providerID)
	if norm == string(config.BuiltInGeminiVertex) || norm == string(config.BuiltInGeminiEnterprise) {
		return true
	}
	if _, ok := config.LookupProviderPreset(norm); !ok {
		return false
	}
	return !isLocalEndpointURL(baseURL)
}

// isLocalEndpointURL reports whether rawURL targets a loopback, RFC1918/ULA
// private, link-local, or mDNS (.local) host (such as a local vLLM or
// llama-server deployment whose --max-model-len may be smaller than the
// model's theoretical maximum context window).
func isLocalEndpointURL(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" {
		return false
	}
	if host == "localhost" || strings.HasSuffix(host, ".local") {
		return true
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified()
	}
	return false
}
