package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/config"
)

func TestDiscoverModelsParsesProviderContextAndTopProviderFields(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[
			{"id":"mistralai/mistral-5-nano","context_length":1000000,"top_provider":{"context_length":262144,"max_completion_tokens":32768}},
			{"id":"groq-model","context_window":131072},
			{"id":"mistral-direct","max_context_length":256000}
		]}`))
	}))
	defer srv.Close()

	infos, err := DiscoverModelsWithError(context.Background(), srv.URL, "", srv.Client())
	if err != nil {
		t.Fatalf("DiscoverModelsWithError: %v", err)
	}
	byID := make(map[string]ModelInfo, len(infos))
	for _, info := range infos {
		byID[info.ID] = info
	}
	if m := byID["mistralai/mistral-5-nano"]; m.ContextLimit != 262_144 || m.MaxOutputTokens != 32_768 {
		t.Fatalf("openrouter top_provider mismatch: %+v", m)
	}
	if m := byID["groq-model"]; m.ContextLimit != 131_072 {
		t.Fatalf("groq context_window mismatch: %+v", m)
	}
	if m := byID["mistral-direct"]; m.ContextLimit != 256_000 {
		t.Fatalf("mistral max_context_length mismatch: %+v", m)
	}
}

func TestStaticContextLimitOpenWeightAdditions(t *testing.T) {
	t.Parallel()
	cases := map[string]int{
		"mistralai/mistral-5-nano":                  262_144,
		"qwen/qwen3.8-flash":                        262_144,
		"deepseek-flash":                            1_048_576,
		"deepseek/deepseek-v4.1-flash-1214":         1_048_576,
		"deepseek-v4-pro":                           1_048_576,
		"deepseek/deepseek-v3":                      131_072,
		"deepseek-chat":                             131_072,
		"deepseek-reasoner":                         131_072,
		"deepseek-r1":                               131_072,
		"z-ai/glm-4.6":                              131_072,
		"z-ai/glm-5":                                202_752,
		"MiniMaxAI/MiniMax-M2.5":                    204_800,
		"nvidia/NVIDIA-Nemotron-3-Nano-30B-A3B-FP8": 1_048_576,
		"nvidia/nemotron-3.5-lightning":             1_048_576,
		"openbmb/MiniCPM5-15B-A2.5B":                524_288,
		"openbmb/MiniCPM5-2B":                       131_072,
		"openbmb/MiniCPM-SALA":                      1_048_576,
		"openbmb/MiniCPM-V-4.7":                     262_144,
		"openbmb/MiniCPM4.1-8B":                     65_536,
		"google/gemma-4-31b-it":                     262_144,
		"google/gemma-4-e4b-it":                     131_072,
		"microsoft/phi-4-mini-reasoning":            131_072,
		"microsoft/phi-4-reasoning-vision-15b":      16_384,
		"microsoft/phi-4-reasoning":                 32_768,
		"ibm-granite/granite-4.2-8b":                131_072,
		"allenai/Olmo-3-32B-Think":                  65_536,
		"stepfun/step-3.7-flash":                    262_144,
		"stepfun/step-3":                            65_536,
		"moonshotai/kimi-k2":                        262_144,
		"x-ai/grok-4":                               256_000,
		"anthropic/claude-opus-4-5":                 200_000,
		"openai/gpt-5":                              400_000,
	}
	for model, want := range cases {
		if got := StaticContextLimit(model); got != want {
			t.Errorf("StaticContextLimit(%q) = %d, want %d", model, got, want)
		}
	}
	// Discovered server max_model_len (e.g. local vLLM serving 256K KV budget)
	// must win over the static 1M cloud fallback.
	discovered := []ModelInfo{{ID: "deepseek-v4.1-flash-1214", ContextLimit: 262_144}}
	if got := ContextLimitForModel(discovered, "deepseek-v4.1-flash-1214"); got != 262_144 {
		t.Errorf("ContextLimitForModel(discovered) = %d, want 262144", got)
	}
}

func TestResolveContextManagementPrecedenceAndLargeWindowDefaults(t *testing.T) {
	t.Parallel()

	t.Run("static per-model beats broader provider default", func(t *testing.T) {
		t.Parallel()
		s := &config.Settings{
			Providers: &config.ProvidersSettings{
				Active: "anthropic",
			},
		}
		if got := ResolveContextManagement(s, "claude-opus-4-5").ContextLimit; got != 200_000 {
			t.Fatalf("claude-opus-4-5 ContextLimit = %d, want 200000", got)
		}
		so := &config.Settings{
			Providers: &config.ProvidersSettings{
				Active: string(config.BuiltInOpenAI),
			},
		}
		if got := ResolveContextManagement(so, "gpt-5").ContextLimit; got != 400_000 {
			t.Fatalf("gpt-5 ContextLimit = %d, want 400000", got)
		}
	})

	t.Run("stale non-user-set provider limit does not cap larger per-model limit", func(t *testing.T) {
		t.Parallel()
		stale := 32_768
		modelPin := 262_144
		s := &config.Settings{
			Providers: &config.ProvidersSettings{
				Active: string(config.BuiltInOpenAI),
				OpenAI: &config.ProviderInstanceConfig{
					ContextLimit: &stale,
					Models: map[string]config.ProviderModelConfig{
						"mistralai/mistral-5-nano": {ContextLimit: &modelPin},
					},
				},
			},
		}
		cm := ResolveContextManagement(s, "mistralai/mistral-5-nano")
		if cm.ContextLimit != 262_144 {
			t.Fatalf("ContextLimit = %d, want 262144", cm.ContextLimit)
		}
		if cm.Adaptive {
			t.Fatal("Adaptive must be false on 262k cloud window")
		}
		if cm.CompressionThreshold != largeContextCompressionThreshold {
			t.Fatalf("CompressionThreshold = %v, want %v", cm.CompressionThreshold, largeContextCompressionThreshold)
		}
	})

	t.Run("small local window stays adaptive with 0.45 threshold", func(t *testing.T) {
		t.Parallel()
		local := 32_768
		s := &config.Settings{
			Providers: &config.ProvidersSettings{
				Active: string(config.BuiltInOpenAI),
				OpenAI: &config.ProviderInstanceConfig{ContextLimit: &local},
			},
		}
		cm := ResolveContextManagement(s, "local-model")
		if !cm.Adaptive || cm.CompressionThreshold != 0.45 {
			t.Fatalf("got Adaptive=%v Threshold=%v, want true 0.45", cm.Adaptive, cm.CompressionThreshold)
		}
	})
}

func TestLookupDiscoveredModelCachesAndDeduplicates(t *testing.T) {
	ResetCatalogCacheForTest()
	t.Cleanup(ResetCatalogCacheForTest)

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"m1","context_length":262144}]}`))
	}))
	defer srv.Close()

	ep := EndpointConfig{
		ProviderID: "test-or",
		WireFormat: config.WireFormatOpenAIChat,
		BaseURL:    srv.URL,
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			info, ok := LookupDiscoveredModel(context.Background(), ep, "", "m1")
			if !ok || info.ContextLimit != 262_144 {
				t.Errorf("LookupDiscoveredModel = (%+v, %v), want 262144/true", info, ok)
			}
		})
	}
	wg.Wait()
	if got := hits.Load(); got != 1 {
		t.Fatalf("catalog HTTP hits = %d, want 1 (singleflight + TTL cache)", got)
	}
}

func TestCloneSettingsForModelFactsDoesNotMutateOriginal(t *testing.T) {
	t.Parallel()
	origLimit := 32_768
	orig := &config.Settings{
		Providers: &config.ProvidersSettings{
			Active: string(config.BuiltInOpenAI),
			OpenAI: &config.ProviderInstanceConfig{
				Models: map[string]config.ProviderModelConfig{
					"m1": {ContextLimit: &origLimit},
				},
			},
		},
	}
	clone := CloneSettingsForModelFacts(orig, string(config.BuiltInOpenAI))
	ApplyModelFacts(clone, string(config.BuiltInOpenAI), "m1", ModelInfo{ID: "m1", ContextLimit: 262_144})
	if *orig.Providers.OpenAI.Models["m1"].ContextLimit != 32_768 {
		t.Fatalf("original settings mutated: %d", *orig.Providers.OpenAI.Models["m1"].ContextLimit)
	}
	if *clone.Providers.OpenAI.Models["m1"].ContextLimit != 262_144 {
		t.Fatalf("clone not updated: %d", *clone.Providers.OpenAI.Models["m1"].ContextLimit)
	}
}

func TestLookupDiscoveredModelErrorCachingPolicy(t *testing.T) {
	t.Run("does not cache transient 500 or 429 errors", func(t *testing.T) {
		for _, status := range []int{http.StatusInternalServerError, http.StatusTooManyRequests} {
			t.Run(fmt.Sprintf("HTTP_%d", status), func(t *testing.T) {
				ResetCatalogCacheForTest()
				t.Cleanup(ResetCatalogCacheForTest)

				var hits atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					if hits.Add(1) == 1 {
						w.WriteHeader(status)
						return
					}
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"data":[{"id":"m1","context_length":262144}]}`))
				}))
				defer srv.Close()

				ep := EndpointConfig{
					ProviderID: fmt.Sprintf("err-%d", status),
					WireFormat: config.WireFormatOpenAIChat,
					BaseURL:    srv.URL,
				}
				if _, ok := LookupDiscoveredModel(context.Background(), ep, "", "m1"); ok {
					t.Fatal("first lookup unexpectedly succeeded")
				}
				info, ok := LookupDiscoveredModel(context.Background(), ep, "", "m1")
				if !ok || info.ContextLimit != 262_144 {
					t.Fatalf("second lookup after HTTP %d = (%+v, %v), want 262144/true", status, info, ok)
				}
				if got := hits.Load(); got != 2 {
					t.Fatalf("hits = %d, want 2 (transient error must not be cached)", got)
				}
			})
		}
	})

	t.Run("does not cache timeout errors", func(t *testing.T) {
		ResetCatalogCacheForTest()
		t.Cleanup(ResetCatalogCacheForTest)

		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if hits.Add(1) == 1 {
				select {
				case <-time.After(2 * time.Second):
				case <-r.Context().Done():
				}
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"m1","context_length":131072}]}`))
		}))
		defer srv.Close()

		ep := EndpointConfig{
			ProviderID: "err-timeout",
			WireFormat: config.WireFormatOpenAIChat,
			BaseURL:    srv.URL,
		}
		shortCtx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		if _, ok := LookupDiscoveredModel(shortCtx, ep, "", "m1"); ok {
			t.Fatal("timed-out lookup unexpectedly succeeded")
		}
		info, ok := LookupDiscoveredModel(context.Background(), ep, "", "m1")
		if !ok || info.ContextLimit != 131_072 {
			t.Fatalf("lookup after timeout = (%+v, %v), want 131072/true", info, ok)
		}
		if got := hits.Load(); got != 2 {
			t.Fatalf("hits = %d, want 2", got)
		}
	})

	t.Run("caches permanent 404 and 405 missing-catalog responses", func(t *testing.T) {
		for _, status := range []int{http.StatusNotFound, http.StatusMethodNotAllowed} {
			t.Run(fmt.Sprintf("HTTP_%d", status), func(t *testing.T) {
				ResetCatalogCacheForTest()
				t.Cleanup(ResetCatalogCacheForTest)

				var hits atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					hits.Add(1)
					w.WriteHeader(status)
				}))
				defer srv.Close()

				ep := EndpointConfig{
					ProviderID: fmt.Sprintf("missing-%d", status),
					WireFormat: config.WireFormatOpenAIChat,
					BaseURL:    srv.URL,
				}
				LookupDiscoveredModel(context.Background(), ep, "", "m1")
				LookupDiscoveredModel(context.Background(), ep, "", "m1")
				if got := hits.Load(); got != 1 {
					t.Fatalf("hits = %d, want 1 (HTTP %d must be negative-cached)", got, status)
				}
			})
		}
	})
}

func TestIsPermanentMissingCatalogErr(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"bare 404", errors.New("HTTP 404"), true},
		{"404 with detail", errors.New("HTTP 404: not found"), true},
		{"bare 405", errors.New("HTTP 405"), true},
		{"gemini 404", errors.New("list Gemini models: HTTP 404: missing"), true},
		{"wrapped ErrModelNotFound", fmt.Errorf("lookup: %w", ErrModelNotFound), true},
		{"4040 prefix rejected", errors.New("HTTP 4040"), false},
		{"500 mentioning 404 rejected", errors.New("HTTP 500: upstream HTTP 404"), false},
		{"429 rejected", errors.New("HTTP 429: rate limited"), false},
	}
	for _, tc := range cases {
		if got := isPermanentMissingCatalogErr(tc.err); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestCatalogCacheKeyDifferentiatesTenantAndVertexEnterpriseFields(t *testing.T) {
	t.Parallel()
	base := EndpointConfig{
		ProviderID: "p1",
		WireFormat: config.WireFormatAnthropic,
		BaseURL:    "https://api.example/v1",
	}
	if catalogCacheKey(base) == catalogCacheKey(EndpointConfig{
		ProviderID:  base.ProviderID,
		WireFormat:  base.WireFormat,
		BaseURL:     base.BaseURL,
		WorkspaceID: "ws-2",
	}) {
		t.Fatal("WorkspaceID must differentiate catalogCacheKey")
	}

	v1 := EndpointConfig{
		ProviderID: "gemini-vertex",
		WireFormat: config.WireFormatGemini,
		Vertex:     &VertexEndpoint{Project: "proj-a", Location: "us-central1"},
	}
	v2 := v1
	v2.Vertex = &VertexEndpoint{Project: "proj-b", Location: "us-central1"}
	v3 := v1
	v3.Vertex = &VertexEndpoint{Project: "proj-a", Location: "europe-west4"}
	if catalogCacheKey(v1) == catalogCacheKey(v2) || catalogCacheKey(v1) == catalogCacheKey(v3) {
		t.Fatal("Vertex project and location must differentiate catalogCacheKey")
	}

	e1 := EndpointConfig{
		ProviderID: "gemini-enterprise",
		WireFormat: config.WireFormatGeminiEnterprise,
		Enterprise: &GeminiEnterpriseEndpoint{Project: "p1", Location: "global", Collection: "c1", Engine: "eng-1", Assistant: "a1"},
	}
	variants := []*GeminiEnterpriseEndpoint{
		{Project: "p2", Location: "global", Collection: "c1", Engine: "eng-1", Assistant: "a1"},
		{Project: "p1", Location: "us", Collection: "c1", Engine: "eng-1", Assistant: "a1"},
		{Project: "p1", Location: "global", Collection: "c2", Engine: "eng-1", Assistant: "a1"},
		{Project: "p1", Location: "global", Collection: "c1", Engine: "eng-2", Assistant: "a1"},
		{Project: "p1", Location: "global", Collection: "c1", Engine: "eng-1", Assistant: "a2"},
	}
	for i, ve := range variants {
		other := e1
		other.Enterprise = ve
		if catalogCacheKey(e1) == catalogCacheKey(other) {
			t.Fatalf("Enterprise variant %d collided in catalogCacheKey", i)
		}
	}
}

func TestResolveContextManagementIsFallbackFlag(t *testing.T) {
	t.Parallel()
	pinned := 32_768
	sUnconfigured := &config.Settings{
		Providers: &config.ProvidersSettings{
			Active: "custom-local",
			Custom: map[string]config.CustomProviderDefinition{
				"custom-local": {WireFormat: config.WireFormatOpenAIChat, BaseURL: "http://127.0.0.1:8000/v1"},
			},
		},
	}
	if cm := ResolveContextManagement(sUnconfigured, "local-model"); !cm.ContextLimitIsFallback || cm.ContextLimit != DefaultLocalContextLimit {
		t.Fatalf("unconfigured local = (limit=%d fallback=%v), want (%d true)", cm.ContextLimit, cm.ContextLimitIsFallback, DefaultLocalContextLimit)
	}

	sPinned := &config.Settings{
		Providers: &config.ProvidersSettings{
			Active: "custom-local",
			Custom: map[string]config.CustomProviderDefinition{
				"custom-local": {WireFormat: config.WireFormatOpenAIChat, BaseURL: "http://127.0.0.1:8000/v1"},
			},
		},
	}
	if err := setProviderInstance(sPinned, "custom-local", &config.ProviderInstanceConfig{ContextLimit: &pinned}); err != nil {
		t.Fatalf("setProviderInstance: %v", err)
	}
	if cm := ResolveContextManagement(sPinned, "local-model"); cm.ContextLimitIsFallback || cm.ContextLimit != 32_768 {
		t.Fatalf("explicit 32k pin = (limit=%d fallback=%v), want (32768 false)", cm.ContextLimit, cm.ContextLimitIsFallback)
	}

	sCloudStatic := &config.Settings{
		Providers: &config.ProvidersSettings{
			Active: "anthropic",
		},
	}
	if cm := ResolveContextManagement(sCloudStatic, "claude-opus-4-5"); cm.ContextLimitIsFallback || cm.ContextLimit != 200_000 {
		t.Fatalf("cloud static = (limit=%d fallback=%v), want (200000 false)", cm.ContextLimit, cm.ContextLimitIsFallback)
	}
}

func TestOpenRouterSupportsMaxTokensDiscoveryAndMapping(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"qwen/qwen3.8-flash","context_length":1000000,"reasoning":{"mandatory":false,"default_enabled":true,"supports_max_tokens":true}}]}`))
	}))
	defer srv.Close()

	infos, err := DiscoverModelsWithError(context.Background(), srv.URL, "", srv.Client())
	if err != nil {
		t.Fatalf("DiscoverModelsWithError: %v", err)
	}
	if len(infos) != 1 || infos[0].Reasoning == nil || !infos[0].Reasoning.SupportsMaxTokens {
		t.Fatalf("expected SupportsMaxTokens=true, got %+v", infos)
	}

	s := &config.Settings{
		Providers: &config.ProvidersSettings{
			Active: "openrouter",
			Custom: map[string]config.CustomProviderDefinition{
				"openrouter": {WireFormat: config.WireFormatOpenAIChat, BaseURL: "https://openrouter.example/api/v1"},
			},
		},
	}
	changed, err := MaybeSetReasoningCapability(s, "openrouter", "qwen/qwen3.8-flash", infos[0].Reasoning)
	if err != nil || !changed {
		t.Fatalf("MaybeSetReasoningCapability = (%v, %v), want (true, nil)", changed, err)
	}
	inst := providerInstance(s, "openrouter")
	mc, ok := config.LookupModelConfig(inst, "qwen/qwen3.8-flash")
	if !ok || !mc.ReasoningSupportsMaxTokens {
		t.Fatalf("cached ModelConfig missing ReasoningSupportsMaxTokens: %+v", mc)
	}

	req := &GenerateRequest{
		Model:                           "qwen/qwen3.8-flash",
		Messages:                        []Message{{Role: RoleUser, Parts: []Part{{Text: "hi"}}}},
		Reasoning:                       &ReasoningRequest{Effort: "low", Enabled: true},
		ModelReasoningSupportsMaxTokens: true,
	}
	body := BuildOpenAIChatRequest(req, "qwen/qwen3.8-flash", "", nil)
	if body.Reasoning == nil || !body.Reasoning.Enabled || body.Reasoning.MaxTokens != 2048 || body.Reasoning.Effort != "" {
		t.Fatalf("body.Reasoning = %+v, want {Enabled:true MaxTokens:2048 Effort:\"\"}", body.Reasoning)
	}

	reqExplicit := &GenerateRequest{
		Model:                           "qwen/qwen3.8-flash",
		Messages:                        []Message{{Role: RoleUser, Parts: []Part{{Text: "hi"}}}},
		Reasoning:                       &ReasoningRequest{Effort: "low", Enabled: true},
		ModelReasoningSupportsMaxTokens: true,
		ThinkingBudgetTokens:            4096,
	}
	bodyExplicit := BuildOpenAIChatRequest(reqExplicit, "qwen/qwen3.8-flash", "", nil)
	if bodyExplicit.Reasoning == nil || bodyExplicit.Reasoning.MaxTokens != 4096 || bodyExplicit.Reasoning.Effort != "" {
		t.Fatalf("explicit budget body.Reasoning = %+v, want MaxTokens:4096 Effort:\"\"", bodyExplicit.Reasoning)
	}
}

func TestInvalidateCatalogCacheEvictsOnlyTargetProvider(t *testing.T) {
	ResetCatalogCacheForTest()
	t.Cleanup(ResetCatalogCacheForTest)

	var hitsA, hitsB atomic.Int32
	srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hitsA.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"a1","context_length":131072}]}`))
	}))
	defer srvA.Close()
	srvB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hitsB.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"b1","context_length":131072}]}`))
	}))
	defer srvB.Close()

	epA := EndpointConfig{ProviderID: "prov-a", WireFormat: config.WireFormatOpenAIChat, BaseURL: srvA.URL}
	epB := EndpointConfig{ProviderID: "prov-b", WireFormat: config.WireFormatOpenAIChat, BaseURL: srvB.URL}

	LookupDiscoveredModel(context.Background(), epA, "", "a1")
	LookupDiscoveredModel(context.Background(), epB, "", "b1")
	InvalidateCatalogCache("prov-a")
	LookupDiscoveredModel(context.Background(), epA, "", "a1")
	LookupDiscoveredModel(context.Background(), epB, "", "b1")

	if hitsA.Load() != 2 {
		t.Fatalf("hitsA = %d, want 2 (prov-a should have been evicted)", hitsA.Load())
	}
	if hitsB.Load() != 1 {
		t.Fatalf("hitsB = %d, want 1 (prov-b must remain cached)", hitsB.Load())
	}
}
