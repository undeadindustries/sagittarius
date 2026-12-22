package provider

import (
	"testing"

	"github.com/undeadindustries/sagittarius/internal/config"
)

// TestResolveContextManagementGating proves the context-management defenses are
// enabled only for the openai-chat and gemini wire formats. The
// openai-responses path must report Enabled=false so the agent builds no
// manager and never masks or compresses client-side (because it chains turns
// server-side via previous_response_id).
func TestResolveContextManagementGating(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		active       string
		wantEnabled  bool
		wantAdaptive bool
		wantFallback int
	}{
		// openai/openai-responses resolve through their AD-073 provider presets
		// (internal/config/provider_presets.go), which declare a real
		// DefaultContextLimit (128k / 400k) rather than falling back to the
		// generic DefaultLocalContextLimit placeholder. Adaptive tightening is
		// disabled on >= 128k windows and enabled on small local windows.
		{"openai-chat cloud 128k is enabled and not adaptive", string(config.BuiltInOpenAI), true, false, 128_000},
		{"gemini-native is enabled but not adaptive", string(config.BuiltInGeminiAPIKey), true, false, 1_048_576},
		{"anthropic is enabled but not adaptive", "anthropic", true, false, 1_000_000},
		{"openai-responses is not masked", string(config.BuiltInOpenAIResponses), false, false, 400_000},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			settings := &config.Settings{
				Providers: &config.ProvidersSettings{Active: tt.active},
			}
			cm := ResolveContextManagement(settings, "")
			if cm.Enabled != tt.wantEnabled {
				t.Fatalf("Enabled = %v, want %v", cm.Enabled, tt.wantEnabled)
			}
			if cm.Adaptive != tt.wantAdaptive {
				t.Fatalf("Adaptive = %v, want %v", cm.Adaptive, tt.wantAdaptive)
			}
			if cm.ContextLimit != tt.wantFallback {
				t.Fatalf("ContextLimit = %v, want %v", cm.ContextLimit, tt.wantFallback)
			}
		})
	}
}

func TestResolveContextManagementDefaults(t *testing.T) {
	t.Parallel()

	settings := &config.Settings{
		Providers: &config.ProvidersSettings{Active: string(config.BuiltInOpenAI)},
	}
	cm := ResolveContextManagement(settings, "")

	// The "openai" id resolves through its provider preset (AD-073), which
	// declares a real 128k DefaultContextLimit; DefaultLocalContextLimit is
	// only the fallback for providers with no known preset/instance default.
	const wantContextLimit = 128_000
	if cm.ContextLimit != wantContextLimit {
		t.Errorf("ContextLimit = %d, want %d", cm.ContextLimit, wantContextLimit)
	}
	if !cm.MaskingEnabled {
		t.Error("MaskingEnabled should default to true")
	}
	if !cm.MaskingProtectLatestTurn {
		t.Error("MaskingProtectLatestTurn should default to true")
	}
	if cm.CompressionThresholdUserSet {
		t.Error("CompressionThresholdUserSet should be false when unset")
	}
}

func TestResolveContextManagementHonorsOverrides(t *testing.T) {
	t.Parallel()

	limit := 16_000
	threshold := 0.55
	maskingOff := false
	settings := &config.Settings{
		Providers: &config.ProvidersSettings{
			Active: string(config.BuiltInOpenAI),
			OpenAI: &config.ProviderInstanceConfig{
				ContextLimit:             &limit,
				CompressionThreshold:     &threshold,
				ToolOutputMaskingEnabled: &maskingOff,
			},
		},
	}
	cm := ResolveContextManagement(settings, "")

	if cm.ContextLimit != limit {
		t.Errorf("ContextLimit = %d, want %d", cm.ContextLimit, limit)
	}
	if cm.CompressionThreshold != threshold || !cm.CompressionThresholdUserSet {
		t.Errorf("threshold = %v set=%v, want %v true", cm.CompressionThreshold, cm.CompressionThresholdUserSet, threshold)
	}
	if cm.MaskingEnabled {
		t.Error("MaskingEnabled should reflect the explicit false override")
	}
}

func TestResolveContextLimitTakesSmallerOfPinAndModel(t *testing.T) {
	t.Parallel()
	providerPin := 1_048_576
	modelPin := 131_072
	settings := &config.Settings{
		Providers: &config.ProvidersSettings{
			Active: string(config.BuiltInOpenAI),
			OpenAI: &config.ProviderInstanceConfig{
				ContextLimit: &providerPin,
				Models: map[string]config.ProviderModelConfig{
					"moonshotai/kimi-k3": {ContextLimit: &modelPin},
				},
			},
		},
	}
	cm := ResolveContextManagement(settings, "moonshotai/kimi-k3")
	if cm.ContextLimit != modelPin {
		t.Fatalf("ContextLimit = %d, want the smaller per-model pin %d", cm.ContextLimit, modelPin)
	}
	cmWide := ResolveContextManagement(settings, "some-other-model")
	if cmWide.ContextLimit != providerPin {
		t.Fatalf("unmatched model ContextLimit = %d, want provider pin %d", cmWide.ContextLimit, providerPin)
	}
}

func TestResolveContextManagementGeminiFallback(t *testing.T) {
	t.Parallel()

	settings := &config.Settings{
		Providers: &config.ProvidersSettings{Active: string(config.BuiltInGeminiAPIKey)},
	}
	cm := ResolveContextManagement(settings, "")

	// 1,048,576 is the builtin Gemini default
	if cm.ContextLimit != 1_048_576 {
		t.Errorf("ContextLimit = %d, want 1_048_576", cm.ContextLimit)
	}
	if cm.CompressionThreshold != 0.5 {
		t.Errorf("CompressionThreshold = %v, want 0.5", cm.CompressionThreshold)
	}
	if cm.Adaptive {
		t.Error("Adaptive should be false for Gemini")
	}
}

func TestResolveContextManagementAnthropicReservedAndScale(t *testing.T) {
	t.Parallel()

	mkAnthropic := func(ctxLimit, maxOut int) *config.Settings {
		inst := config.ProviderInstanceConfig{Model: "claude-opus-5-5"}
		if ctxLimit > 0 {
			inst.ContextLimit = &ctxLimit
		}
		if maxOut > 0 {
			inst.Models = map[string]config.ProviderModelConfig{
				"claude-opus-5-5": {MaxOutputTokens: &maxOut},
			}
		}
		s := &config.Settings{
			Providers: &config.ProvidersSettings{
				Active: "anthropic",
				Custom: map[string]config.CustomProviderDefinition{
					"anthropic": {
						BaseURL:      "https://api.anthropic.com/v1/messages",
						WireFormat:   config.WireFormatAnthropic,
						DefaultModel: "claude-opus-5-5",
					},
				},
			},
		}
		if err := setProviderInstance(s, "anthropic", &inst); err != nil {
			t.Fatalf("setProviderInstance: %v", err)
		}
		return s
	}

	t.Run("discovered 128k max_tokens and 1.5x Opus 5.5 scale", func(t *testing.T) {
		t.Parallel()
		cm := ResolveContextManagement(mkAnthropic(0, 128_000), "claude-opus-5-5")
		if cm.ReservedResponseTokens != 128_000 {
			t.Errorf("ReservedResponseTokens = %d, want 128000", cm.ReservedResponseTokens)
		}
		if cm.EstimateScale != anthropicDenseTokenizerScale {
			t.Errorf("EstimateScale = %v, want %v", cm.EstimateScale, anthropicDenseTokenizerScale)
		}
	})

	t.Run("fallback 32k max_tokens when undiscovered", func(t *testing.T) {
		t.Parallel()
		cm := ResolveContextManagement(mkAnthropic(0, 0), "claude-opus-5-5")
		if cm.ReservedResponseTokens != anthropicDefaultMaxTokens {
			t.Errorf("ReservedResponseTokens = %d, want %d", cm.ReservedResponseTokens, anthropicDefaultMaxTokens)
		}
	})

	t.Run("caps reserved tokens at 25 percent of small manual contextLimit", func(t *testing.T) {
		t.Parallel()
		cm := ResolveContextManagement(mkAnthropic(100_000, 128_000), "claude-opus-5-5")
		if cm.ReservedResponseTokens != 25_000 {
			t.Errorf("ReservedResponseTokens = %d, want 25000 (25%% cap)", cm.ReservedResponseTokens)
		}
	})

	t.Run("older Claude 4.5 keeps 1.0 cold-start scale", func(t *testing.T) {
		t.Parallel()
		cm := ResolveContextManagement(mkAnthropic(0, 0), "claude-opus-4-5")
		if cm.EstimateScale != 1.0 {
			t.Errorf("EstimateScale(claude-opus-4-5) = %v, want 1.0", cm.EstimateScale)
		}
	})
}

func TestResolveContextManagementCloudStaticFallbackVsLocalSafety(t *testing.T) {
	t.Parallel()

	mkCustom := func(id, baseURL, model string, pin int) *config.Settings {
		inst := config.ProviderInstanceConfig{Model: model}
		if pin > 0 {
			inst.ContextLimit = &pin
		}
		s := &config.Settings{
			Providers: &config.ProvidersSettings{
				Active: id,
				Custom: map[string]config.CustomProviderDefinition{
					id: {
						BaseURL:      baseURL,
						WireFormat:   config.WireFormatOpenAIChat,
						DefaultModel: model,
					},
				},
			},
		}
		if err := setProviderInstance(s, id, &inst); err != nil {
			t.Fatalf("setProviderInstance(%s): %v", id, err)
		}
		return s
	}

	tests := []struct {
		name      string
		provider  string
		baseURL   string
		model     string
		pin       int
		wantLimit int
	}{
		{
			name:      "openrouter qwen4 uses 1M static window when unpinned",
			provider:  "openrouter",
			baseURL:   "https://openrouter.ai/api/v1/chat/completions",
			model:     "qwen/qwen4-35b-a3b",
			wantLimit: 1_048_576,
		},
		{
			name:      "openrouter deepseek-v4.1 uses 1M static window when unpinned",
			provider:  "openrouter",
			baseURL:   "https://openrouter.ai/api/v1/chat/completions",
			model:     "deepseek/deepseek-v4.1-flash",
			wantLimit: 1_048_576,
		},
		{
			name:      "deepseek direct API deepseek-v4 uses 1M static window",
			provider:  "deepseek",
			baseURL:   "https://api.deepseek.com/v1/chat/completions",
			model:     "deepseek-v4-pro",
			wantLimit: 1_048_576,
		},
		{
			name:      "explicit pin beats cloud static fallback",
			provider:  "openrouter",
			baseURL:   "https://openrouter.ai/api/v1/chat/completions",
			model:     "qwen/qwen4-35b-a3b",
			pin:       131_072,
			wantLimit: 131_072,
		},
		{
			name:      "unknown openrouter model keeps 32k fallback",
			provider:  "openrouter",
			baseURL:   "https://openrouter.ai/api/v1/chat/completions",
			model:     "some-vendor/unknown-32k-model",
			wantLimit: DefaultLocalContextLimit,
		},
		{
			name:      "custom local vllm serving qwen4 stays conservatively on 32k",
			provider:  "vllm",
			baseURL:   "http://127.0.0.1:8000/v1/chat/completions",
			model:     "Qwen/Qwen4-35B-A3B",
			wantLimit: DefaultLocalContextLimit,
		},
		{
			name:      "cloud preset overridden to private LAN vllm stays on 32k",
			provider:  "openrouter",
			baseURL:   "http://192.168.1.50:8000/v1/chat/completions",
			model:     "Qwen/Qwen4-35B-A3B",
			wantLimit: DefaultLocalContextLimit,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := mkCustom(tt.provider, tt.baseURL, tt.model, tt.pin)
			cm := ResolveContextManagement(s, tt.model)
			if cm.ContextLimit != tt.wantLimit {
				t.Errorf("ContextLimit = %d, want %d", cm.ContextLimit, tt.wantLimit)
			}
		})
	}

	t.Run("CloudStaticContextLimit and DiscoveredContextLimit guard local endpoints", func(t *testing.T) {
		t.Parallel()
		or := mkCustom("openrouter", "https://openrouter.ai/api/v1/chat/completions", "qwen/qwen4-35b-a3b", 0)
		if got := CloudStaticContextLimit(or, "openrouter", "qwen/qwen4-35b-a3b"); got != 1_048_576 {
			t.Errorf("openrouter CloudStaticContextLimit = %d, want 1048576", got)
		}
		vllm := mkCustom("vllm", "http://127.0.0.1:8000/v1/chat/completions", "Qwen/Qwen4-35B-A3B", 0)
		if got := CloudStaticContextLimit(vllm, "vllm", "Qwen/Qwen4-35B-A3B"); got != 0 {
			t.Errorf("local vllm CloudStaticContextLimit = %d, want 0", got)
		}
		orLAN := mkCustom("openrouter", "http://192.168.1.50:8000/v1/chat/completions", "Qwen/Qwen4-35B-A3B", 0)
		if got := CloudStaticContextLimit(orLAN, "openrouter", "Qwen/Qwen4-35B-A3B"); got != 0 {
			t.Errorf("LAN-overridden openrouter CloudStaticContextLimit = %d, want 0", got)
		}
		if got := DiscoveredContextLimit([]ModelInfo{{ID: "Qwen/Qwen4-35B-A3B", ContextLimit: 32_768}}, "Qwen/Qwen4-35B-A3B"); got != 32_768 {
			t.Errorf("DiscoveredContextLimit(present) = %d, want 32768", got)
		}
		if got := DiscoveredContextLimit(nil, "Qwen/Qwen4-35B-A3B"); got != 0 {
			t.Errorf("DiscoveredContextLimit(absent) = %d, want 0 (must not fall back to static 1M)", got)
		}
	})
}
