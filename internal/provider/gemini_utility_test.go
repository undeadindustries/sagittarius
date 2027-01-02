package provider

import (
	"context"
	"errors"
	"slices"
	"testing"

	"google.golang.org/genai"
)

func TestGeminiUtilityClientConfigsOmitTemperatureAndThinking(t *testing.T) {
	t.Parallel()

	dummyResp := &genai.GenerateContentResponse{
		Candidates: []*genai.Candidate{
			{
				Content: &genai.Content{
					Parts: []*genai.Part{genai.NewPartFromText("dummy result")},
				},
			},
		},
	}

	t.Run("Search omits temperature and thinkingConfig", func(t *testing.T) {
		t.Parallel()
		var capturedCfg *genai.GenerateContentConfig
		client := &GeminiUtilityClient{
			model: "gemini-3.8-flash",
			generateContentOverride: func(ctx context.Context, model string, contents []*genai.Content, cfg *genai.GenerateContentConfig) (*genai.GenerateContentResponse, error) {
				capturedCfg = cfg
				return dummyResp, nil
			},
		}

		_, _, err := client.Search(context.Background(), "test query")
		if err != nil {
			t.Fatalf("Search failed: %v", err)
		}
		if capturedCfg == nil {
			t.Fatal("capturedCfg is nil")
		}
		if capturedCfg.Temperature != nil {
			t.Errorf("Search Temperature = %v, want nil", *capturedCfg.Temperature)
		}
		if capturedCfg.ThinkingConfig != nil {
			t.Errorf("Search ThinkingConfig = %+v, want nil", capturedCfg.ThinkingConfig)
		}
	})

	t.Run("FetchURLContext omits temperature and thinkingConfig", func(t *testing.T) {
		t.Parallel()
		var capturedCfg *genai.GenerateContentConfig
		client := &GeminiUtilityClient{
			model: "gemini-3.8-flash",
			generateContentOverride: func(ctx context.Context, model string, contents []*genai.Content, cfg *genai.GenerateContentConfig) (*genai.GenerateContentResponse, error) {
				capturedCfg = cfg
				return dummyResp, nil
			},
		}

		_, _, err := client.FetchURLContext(context.Background(), "https://example.com")
		if err != nil {
			t.Fatalf("FetchURLContext failed: %v", err)
		}
		if capturedCfg == nil {
			t.Fatal("capturedCfg is nil")
		}
		if capturedCfg.Temperature != nil {
			t.Errorf("FetchURLContext Temperature = %v, want nil", *capturedCfg.Temperature)
		}
		if capturedCfg.ThinkingConfig != nil {
			t.Errorf("FetchURLContext ThinkingConfig = %+v, want nil", capturedCfg.ThinkingConfig)
		}
	})

	t.Run("Summarize omits temperature and thinkingConfig", func(t *testing.T) {
		t.Parallel()
		var capturedCfg *genai.GenerateContentConfig
		client := &GeminiUtilityClient{
			model: "gemini-3.8-flash",
			generateContentOverride: func(ctx context.Context, model string, contents []*genai.Content, cfg *genai.GenerateContentConfig) (*genai.GenerateContentResponse, error) {
				capturedCfg = cfg
				return dummyResp, nil
			},
		}

		_, err := client.Summarize(context.Background(), "sample content")
		if err != nil {
			t.Fatalf("Summarize failed: %v", err)
		}
		if capturedCfg == nil {
			t.Fatal("capturedCfg is nil")
		}
		if capturedCfg.Temperature != nil {
			t.Errorf("Summarize Temperature = %v, want nil", *capturedCfg.Temperature)
		}
		if capturedCfg.ThinkingConfig != nil {
			t.Errorf("Summarize ThinkingConfig = %+v, want nil", capturedCfg.ThinkingConfig)
		}
	})
}

func TestRankGeminiUtilityModels(t *testing.T) {
	t.Parallel()

	models := []ModelInfo{
		{ID: "gemma-4-31b-it"},
		{ID: "gemini-3.1-flash-lite-image"},
		{ID: "gemini-2.5-flash-tts"},
		{ID: "gemini-embedding-001"},
		{ID: "gemini-4-carbon"},
		{ID: "gemini-4-argon"},
		{ID: "gemini-4-neon"},
		{ID: "gemini-3.1-pro"},
		{ID: "gemini-4-hydrogen"},
		{ID: "gemini-3.5-flash"},
		{ID: "gemini-3.8-flash"},
		{ID: "gemini-4-helium"},
		{ID: "gemini-3.5-flash-lite-preview"},
		{ID: "gemini-3.1-flash-lite"},
		{ID: "models/gemini-3.5-flash-lite"},
		{ID: "gemini-3.5-flash-lite"}, // duplicate after stripping models/
		{ID: "gemini-5-krypton"},
	}

	got := RankGeminiUtilityModels(models)
	want := []string{
		"gemini-3.5-flash-lite",
		"gemini-3.1-flash-lite",
		"gemini-3.5-flash-lite-preview",
		"gemini-4-helium",
		"gemini-3.8-flash",
		"gemini-3.5-flash",
		"gemini-4-hydrogen",
		"gemini-4-neon",
		"gemini-3.1-pro",
		"gemini-4-argon",
		"gemini-4-carbon",
		"gemini-5-krypton",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("RankGeminiUtilityModels() =\n  %v\nwant:\n  %v", got, want)
	}
}

func TestGeminiUtilityClientDynamicSelectionAndFailover(t *testing.T) {
	t.Parallel()

	okResp := func(text string) *genai.GenerateContentResponse {
		return &genai.GenerateContentResponse{
			Candidates: []*genai.Candidate{
				{Content: &genai.Content{Parts: []*genai.Part{genai.NewPartFromText(text)}}},
			},
		}
	}

	t.Run("picks cheapest discovered model and caches winner across calls", func(t *testing.T) {
		t.Parallel()
		discoverCalls := 0
		var tried []string
		c := &GeminiUtilityClient{
			discoverModelsOverride: func(context.Context) []ModelInfo {
				discoverCalls++
				return []ModelInfo{
					{ID: "gemini-4-carbon"},
					{ID: "gemini-4-helium"},
					{ID: "gemini-3.5-flash-lite"},
				}
			},
			generateContentOverride: func(_ context.Context, model string, _ []*genai.Content, _ *genai.GenerateContentConfig) (*genai.GenerateContentResponse, error) {
				tried = append(tried, model)
				return okResp("ok:" + model), nil
			},
		}

		for i := range 2 {
			got, _, err := c.Search(context.Background(), "q")
			if err != nil {
				t.Fatalf("Search[%d] err = %v", i, err)
			}
			if got != "ok:gemini-3.5-flash-lite" {
				t.Fatalf("Search[%d] = %q, want ok:gemini-3.5-flash-lite", i, got)
			}
		}
		if discoverCalls != 1 {
			t.Errorf("discoverCalls = %d, want 1", discoverCalls)
		}
		if !slices.Equal(tried, []string{"gemini-3.5-flash-lite", "gemini-3.5-flash-lite"}) {
			t.Errorf("tried = %v", tried)
		}
	})

	t.Run("steps up on 404 retirement and HTTP 400 unsupported tool", func(t *testing.T) {
		t.Parallel()
		discoverCalls := 0
		var tried []string
		c := &GeminiUtilityClient{
			discoverModelsOverride: func(context.Context) []ModelInfo {
				discoverCalls++
				if discoverCalls == 1 {
					return []ModelInfo{
						{ID: "gemini-3.9-flash-lite"},
						{ID: "gemini-3.5-flash-lite"},
						{ID: "gemini-4-helium"},
					}
				}
				return []ModelInfo{
					{ID: "gemini-3.5-flash-lite"},
					{ID: "gemini-4-helium"},
				}
			},
			generateContentOverride: func(_ context.Context, model string, _ []*genai.Content, _ *genai.GenerateContentConfig) (*genai.GenerateContentResponse, error) {
				tried = append(tried, model)
				switch model {
				case "gemini-3.9-flash-lite":
					return nil, errors.New("Error 404: models/gemini-3.9-flash-lite is no longer available")
				case "gemini-3.5-flash-lite":
					return nil, errors.New("Error 400 INVALID_ARGUMENT: Tool use with Google Search is not supported")
				default:
					return okResp("winner:" + model), nil
				}
			},
		}

		got, _, err := c.Search(context.Background(), "q")
		if err != nil {
			t.Fatalf("Search err = %v", err)
		}
		if got != "winner:gemini-4-helium" {
			t.Fatalf("Search = %q, want winner:gemini-4-helium", got)
		}
		if !slices.Equal(tried, []string{"gemini-3.9-flash-lite", "gemini-3.5-flash-lite", "gemini-4-helium"}) {
			t.Errorf("tried = %v", tried)
		}
		if discoverCalls != 2 {
			t.Errorf("discoverCalls = %d, want 2 (initial + 404 refresh)", discoverCalls)
		}

		// Subsequent call reuses cached working model directly.
		tried = nil
		if _, _, err := c.Search(context.Background(), "q2"); err != nil {
			t.Fatalf("second Search err = %v", err)
		}
		if !slices.Equal(tried, []string{"gemini-4-helium"}) {
			t.Errorf("second call tried = %v, want [gemini-4-helium]", tried)
		}
	})

	t.Run("pinned utilityModel fails fast without substituting another model", func(t *testing.T) {
		t.Parallel()
		var tried []string
		c := &GeminiUtilityClient{
			model: "gemini-pinned-retired",
			discoverModelsOverride: func(context.Context) []ModelInfo {
				t.Fatal("discovery must not run when utilityModel is pinned")
				return nil
			},
			generateContentOverride: func(_ context.Context, model string, _ []*genai.Content, _ *genai.GenerateContentConfig) (*genai.GenerateContentResponse, error) {
				tried = append(tried, model)
				return nil, errors.New("Error 404: models/gemini-pinned-retired is no longer available")
			},
		}

		if _, _, err := c.Search(context.Background(), "q"); err == nil {
			t.Fatal("expected error for retired pinned model")
		}
		if !slices.Equal(tried, []string{"gemini-pinned-retired"}) {
			t.Errorf("tried = %v, want [gemini-pinned-retired]", tried)
		}
	})

	t.Run("falls back to static current candidates when discovery returns empty", func(t *testing.T) {
		t.Parallel()
		var tried []string
		c := &GeminiUtilityClient{
			discoverModelsOverride: func(context.Context) []ModelInfo { return nil },
			generateContentOverride: func(_ context.Context, model string, _ []*genai.Content, _ *genai.GenerateContentConfig) (*genai.GenerateContentResponse, error) {
				tried = append(tried, model)
				return okResp("ok:" + model), nil
			},
		}

		got, _, err := c.Search(context.Background(), "q")
		if err != nil {
			t.Fatalf("Search err = %v", err)
		}
		if got != "ok:"+defaultUtilityFallbackModels[0] {
			t.Fatalf("Search = %q, want ok:%s", got, defaultUtilityFallbackModels[0])
		}
		if !slices.Equal(tried, []string{defaultUtilityFallbackModels[0]}) {
			t.Errorf("tried = %v", tried)
		}
	})
}
