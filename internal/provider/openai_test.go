package provider

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/credentials"
)

func TestBuildOpenAIChatRequestTemperature(t *testing.T) {
	t.Parallel()
	base := &GenerateRequest{Messages: []Message{{Role: RoleUser, Parts: []Part{{Text: "hi"}}}}}
	dt := 0.9

	// An explicit request temperature wins over the generator default.
	reqT := *base
	rt := 0.2
	reqT.Temperature = &rt
	if body := BuildOpenAIChatRequest(&reqT, "gpt-4o", config.ToolCallParsingLenient, &dt); body.Temperature == nil || *body.Temperature != 0.2 {
		t.Fatalf("request temperature should win: %v", body.Temperature)
	}

	// No request temperature: fall back to the resolved default.
	if body := BuildOpenAIChatRequest(base, "gpt-4o", config.ToolCallParsingLenient, &dt); body.Temperature == nil || *body.Temperature != 0.9 {
		t.Fatalf("default temperature should apply: %v", body.Temperature)
	}

	// Omit-family models resolve to a nil default and send no temperature.
	if body := BuildOpenAIChatRequest(base, "gemini-2.5-flash", config.ToolCallParsingLenient, nil); body.Temperature != nil {
		t.Fatalf("temperature should be omitted: %v", body.Temperature)
	}
}

// TestBuildOpenAIChatRequestReasoning verifies a resolved, enabled
// ReasoningRequest is translated into the wire "reasoning" object, and that
// a nil or disabled ReasoningRequest omits the field entirely (unchanged
// behavior for models with no known reasoning capability).
func TestBuildOpenAIChatRequestReasoning(t *testing.T) {
	t.Parallel()
	base := &GenerateRequest{Messages: []Message{{Role: RoleUser, Parts: []Part{{Text: "hi"}}}}}

	// No Reasoning field at all: today's default behavior is preserved.
	if body := BuildOpenAIChatRequest(base, "openrouter/model", config.ToolCallParsingLenient, nil); body.Reasoning != nil {
		t.Fatalf("Reasoning should be nil by default: %+v", body.Reasoning)
	}

	// Enabled with no pinned effort: OpenRouter's own default_effort applies.
	enabledNoEffort := *base
	enabledNoEffort.Reasoning = &ReasoningRequest{Enabled: true}
	body := BuildOpenAIChatRequest(&enabledNoEffort, "openrouter/model", config.ToolCallParsingLenient, nil)
	if body.Reasoning == nil || !body.Reasoning.Enabled || body.Reasoning.Effort != "" {
		t.Fatalf("Reasoning = %+v, want enabled with empty effort", body.Reasoning)
	}

	// Enabled with a pinned effort.
	enabledWithEffort := *base
	enabledWithEffort.Reasoning = &ReasoningRequest{Enabled: true, Effort: "high"}
	body = BuildOpenAIChatRequest(&enabledWithEffort, "openrouter/model", config.ToolCallParsingLenient, nil)
	if body.Reasoning == nil || body.Reasoning.Effort != "high" {
		t.Fatalf("Reasoning = %+v, want effort=high", body.Reasoning)
	}

	// Enabled=false must omit the field even if Effort is set.
	disabled := *base
	disabled.Reasoning = &ReasoningRequest{Enabled: false, Effort: "high"}
	disabledBody := BuildOpenAIChatRequest(&disabled, "openrouter/model", config.ToolCallParsingLenient, nil)
	if disabledBody.Reasoning != nil {
		t.Fatalf("Reasoning should be omitted when Enabled=false: %+v", disabledBody.Reasoning)
	}

	// Verify the wire JSON shape matches OpenRouter's unified reasoning object.
	raw, err := json.Marshal(disabledBody)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(raw), `"reasoning"`) {
		t.Fatalf("disabled reasoning should not appear in wire JSON: %s", raw)
	}

	raw, err = json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !strings.Contains(string(raw), `"reasoning":{"effort":"high","enabled":true}`) {
		t.Fatalf("unexpected wire shape: %s", raw)
	}

	// Effort="none" suppresses reasoning cleanly with enabled=false and no effort.
	suppressed := *base
	suppressed.Reasoning = &ReasoningRequest{Enabled: true, Effort: "none"}
	suppressedBody := BuildOpenAIChatRequest(&suppressed, "openrouter/model", config.ToolCallParsingLenient, nil)
	if suppressedBody.Reasoning == nil || suppressedBody.Reasoning.Enabled || suppressedBody.Reasoning.Effort != "" {
		t.Fatalf("suppressed Reasoning = %+v, want {Enabled:false Effort:\"\"}", suppressedBody.Reasoning)
	}

	// Gemini ThinkingConfig clamps "max" (and "xhigh"/"max" on 2.5) instead of dropping.
	tcHydrogen := BuildGenerateContentConfig(&GenerateRequest{
		Model:     "gemini-4-hydrogen",
		Reasoning: &ReasoningRequest{Enabled: true, Effort: "max"},
	})
	if tcHydrogen.ThinkingConfig == nil || tcHydrogen.ThinkingConfig.ThinkingLevel != geminiThinkingLevelXHigh {
		t.Fatalf("gemini-4-hydrogen max ThinkingConfig = %+v, want XHIGH", tcHydrogen.ThinkingConfig)
	}
	tcCarbon := BuildGenerateContentConfig(&GenerateRequest{
		Model:     "gemini-4-carbon",
		Reasoning: &ReasoningRequest{Enabled: true, Effort: "max"},
	})
	if tcCarbon.ThinkingConfig == nil || tcCarbon.ThinkingConfig.ThinkingLevel != "HIGH" {
		t.Fatalf("gemini-4-carbon max ThinkingConfig = %+v, want HIGH", tcCarbon.ThinkingConfig)
	}
	tc25 := BuildGenerateContentConfig(&GenerateRequest{
		Model:     "gemini-2.5-flash",
		Reasoning: &ReasoningRequest{Enabled: true, Effort: "max"},
	})
	if tc25.ThinkingConfig == nil || tc25.ThinkingConfig.ThinkingBudget == nil || *tc25.ThinkingConfig.ThinkingBudget != -1 {
		t.Fatalf("gemini-2.5-flash max ThinkingConfig = %+v, want budget -1", tc25.ThinkingConfig)
	}
}

func sseResponse(chunks ...string) string {
	var b strings.Builder
	for _, chunk := range chunks {
		b.WriteString("data: ")
		b.WriteString(chunk)
		b.WriteString("\n\n")
	}
	b.WriteString("data: [DONE]\n\n")
	return b.String()
}

func TestOpenAIChatStream(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		sseBody  string
		wantText string
		wantDone bool
		wantErr  bool
	}{
		{
			name: "text deltas",
			sseBody: sseResponse(
				`{"id":"1","choices":[{"index":0,"delta":{"content":"Hello"},"finish_reason":null}]}`,
				`{"id":"1","choices":[{"index":0,"delta":{"content":" world"},"finish_reason":"stop"}]}`,
			),
			wantText: "Hello world",
			wantDone: true,
		},
		{
			name: "structured tool calls",
			sseBody: sseResponse(
				`{"id":"1","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"get_weather","arguments":"{\"city\":"}}]},"finish_reason":null}]}`,
				`{"id":"1","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"Paris\"}"}}]},"finish_reason":"tool_calls"}]}`,
			),
			wantDone: true,
		},
		{
			name:    "http error",
			sseBody: "",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			status := http.StatusOK
			if tt.wantErr {
				status = http.StatusUnauthorized
			}

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/chat/completions" {
					t.Errorf("path = %q, want /v1/chat/completions", r.URL.Path)
				}
				if auth := r.Header.Get("Authorization"); auth != "Bearer test-key" {
					t.Errorf("Authorization = %q, want Bearer test-key", auth)
				}
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(status)
				if status == http.StatusOK {
					_, _ = w.Write([]byte(tt.sseBody))
				} else {
					_, _ = w.Write([]byte(`{"error":"invalid key"}`))
				}
			}))
			t.Cleanup(srv.Close)

			gen, err := NewOpenAIChatGenerator(OpenAIChatConfig{
				BaseURL:    srv.URL + "/v1/chat/completions",
				Model:      "gpt-4o-mini",
				Bearer:     "test-key",
				HTTPClient: srv.Client(),
			})
			if err != nil {
				t.Fatalf("NewOpenAIChatGenerator: %v", err)
			}

			ch, err := gen.GenerateContentStream(testContext(t), &GenerateRequest{
				Messages: []Message{{Role: RoleUser, Parts: []Part{{Text: "hi"}}}},
			})
			if err != nil {
				t.Fatalf("GenerateContentStream: %v", err)
			}

			chunks := collectStream(t, ch)
			var gotText string
			var gotDone bool
			var gotErr error
			var gotTools int
			for _, chunk := range chunks {
				gotText += chunk.TextDelta
				if chunk.Done {
					gotDone = true
				}
				if chunk.Error != nil {
					gotErr = chunk.Error
				}
				gotTools += len(chunk.ToolCalls)
			}

			if tt.wantErr {
				if gotErr == nil {
					t.Fatal("expected stream error")
				}
				if !errors.Is(gotErr, ErrInvalidAPIKey) {
					t.Errorf("error = %v, want ErrInvalidAPIKey", gotErr)
				}
				return
			}
			if gotText != tt.wantText {
				t.Errorf("text = %q, want %q", gotText, tt.wantText)
			}
			if gotDone != tt.wantDone {
				t.Errorf("done = %v, want %v", gotDone, tt.wantDone)
			}
			if tt.name == "structured tool calls" && gotTools != 1 {
				t.Errorf("tool calls = %d, want 1", gotTools)
			}
		})
	}
}

func TestOpenAIChatStreamRecoversRawNewlinesInToolArgs(t *testing.T) {
	t.Parallel()
	sseBody := sseResponse(
		`{"id":"1","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"write_file","arguments":"{\"file_path\":\"a.py\",\"content\":\"def foo():"}}]},"finish_reason":null}]}`,
		`{"id":"1","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\n    return 1\n\"}"}}]},"finish_reason":"tool_calls"}]}`,
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(sseBody))
	}))
	t.Cleanup(srv.Close)

	gen, err := NewOpenAIChatGenerator(OpenAIChatConfig{
		BaseURL:    srv.URL + "/v1/chat/completions",
		Model:      "local",
		Bearer:     "test-key",
		HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("NewOpenAIChatGenerator: %v", err)
	}
	ch, err := gen.GenerateContentStream(testContext(t), &GenerateRequest{
		Messages: []Message{{Role: RoleUser, Parts: []Part{{Text: "hi"}}}},
	})
	if err != nil {
		t.Fatalf("GenerateContentStream: %v", err)
	}
	var calls []ToolCall
	for _, chunk := range collectStream(t, ch) {
		calls = append(calls, chunk.ToolCalls...)
	}
	if len(calls) != 1 {
		t.Fatalf("tool calls = %d, want 1", len(calls))
	}
	if _, bad := calls[0].Args[ToolArgParseErrorKey]; bad {
		t.Fatalf("args failed to salvage: %v", calls[0].Args)
	}
	if got, _ := calls[0].Args["file_path"].(string); got != "a.py" {
		t.Fatalf("file_path = %q, want a.py", got)
	}
	want := "def foo():\n    return 1\n"
	if got, _ := calls[0].Args["content"].(string); got != want {
		t.Fatalf("content = %q, want %q", got, want)
	}
}

func TestXmlToolCallFallback(t *testing.T) {
	t.Parallel()

	wrapped := `<tool_call>
<function=write_file>
<parameter=file_path>/tmp/a.js</parameter>
<parameter=content>console.log(1);</parameter>
</function>
</tool_call>`

	bareOrphan := `<function=write_file>
<parameter=file_path>/tmp/weather-app.js</parameter>
<parameter=content>launch</parameter>
</function>
</tool_call>`

	tests := []struct {
		name     string
		content  string
		mode     config.ToolCallParsingMode
		wantLen  int
		wantName string
	}{
		{"wrapped lenient", wrapped, config.ToolCallParsingLenient, 1, "write_file"},
		{"bare with orphan lenient", bareOrphan, config.ToolCallParsingLenient, 1, "write_file"},
		{"bare no orphan strict", `<function=read_file><parameter=path>/etc/hosts</parameter></function>`, config.ToolCallParsingStrict, 0, ""},
		{"bare no orphan lenient", `<function=read_file><parameter=path>/etc/hosts</parameter></function>`, config.ToolCallParsingLenient, 0, ""},
		{"bare loose", `<function=read_file><parameter=path>/etc/hosts</parameter></function>`, config.ToolCallParsingLoose, 1, "read_file"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			calls := ParseXMLToolCalls(tt.content, tt.mode)
			if len(calls) != tt.wantLen {
				t.Fatalf("calls len = %d, want %d", len(calls), tt.wantLen)
			}
			if tt.wantLen > 0 && calls[0].Function.Name != tt.wantName {
				t.Errorf("name = %q, want %q", calls[0].Function.Name, tt.wantName)
			}
		})
	}
}

func TestCustomProviderLoad(t *testing.T) {
	// Not parallel: withEmptyCredentials overrides the process-global credential
	// store factory. Running in parallel lets a sibling's ResetForTesting cleanup
	// restore the real keychain mid-test (see TestOpenRouterAsCustom).
	ctx := testContext(t)
	withEmptyCredentials(t)

	settings := &config.Settings{
		Providers: &config.ProvidersSettings{
			Active: "local-vllm",
			Custom: map[string]config.CustomProviderDefinition{
				"local-vllm": {
					DisplayName:  "Local vLLM",
					BaseURL:      "http://127.0.0.1:8000/v1",
					DefaultModel: "local-model",
					WireFormat:   config.WireFormatOpenAIChat,
				},
			},
		},
	}

	endpoint, err := ResolveEndpointConfig(settings)
	if err != nil {
		t.Fatalf("ResolveEndpointConfig: %v", err)
	}
	if endpoint.BaseURL != "http://127.0.0.1:8000/v1/chat/completions" {
		t.Errorf("BaseURL = %q", endpoint.BaseURL)
	}
	if endpoint.WireFormat != config.WireFormatOpenAIChat {
		t.Errorf("WireFormat = %q", endpoint.WireFormat)
	}

	gen, err := NewContentGenerator(ctx, settings)
	if err != nil {
		t.Fatalf("NewContentGenerator: %v", err)
	}
	if _, ok := gen.(*OpenAIChatGenerator); !ok {
		t.Fatalf("generator type = %T, want *OpenAIChatGenerator", gen)
	}
}

func TestOpenRouterAsCustom(t *testing.T) {
	// MUST NOT be parallel: this test calls the real SetProviderAPIKey. With
	// t.Parallel(), a sibling test's ResetForTesting cleanup could restore the
	// real credential backend between withEmptyCredentials and the write below,
	// clobbering the user's actual stored key with "or-key". Keep it serial so
	// the in-memory factory override is guaranteed to be active during the write.
	ctx := testContext(t)
	withEmptyCredentials(t)
	if err := credentials.SetProviderAPIKey(ctx, "openrouter", "or-key"); err != nil {
		t.Fatalf("SetProviderAPIKey: %v", err)
	}

	settings := &config.Settings{
		Providers: &config.ProvidersSettings{
			Active: "openrouter",
			Custom: map[string]config.CustomProviderDefinition{
				"openrouter": {
					DisplayName:  "OpenRouter",
					BaseURL:      "https://openrouter.ai/api/v1/chat/completions",
					DefaultModel: "qwen/qwen-2.5-coder-32b-instruct",
					APIKeyEnvVar: "OPENROUTER_API_KEY",
					WireFormat:   config.WireFormatOpenAIChat,
				},
			},
		},
	}

	endpoint, err := ResolveEndpointConfig(settings)
	if err != nil {
		t.Fatalf("ResolveEndpointConfig: %v", err)
	}
	if endpoint.RequiresAPIKey != true {
		t.Error("RequiresAPIKey should be true when apiKeyEnvVar is set")
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer or-key" {
			t.Errorf("Authorization = %q", got)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(sseResponse(`{"id":"1","choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}]}`)))
	}))
	t.Cleanup(srv.Close)

	// Override base URL to mock server for streaming test.
	settings.Providers.Extra = map[string]json.RawMessage{
		"openrouter": mustMarshalJSON(t, map[string]string{
			"baseUrl": srv.URL + "/v1/chat/completions",
		}),
	}

	gen, err := NewContentGenerator(ctx, settings)
	if err != nil {
		t.Fatalf("NewContentGenerator: %v", err)
	}
	oaGen, ok := gen.(*OpenAIChatGenerator)
	if !ok {
		t.Fatalf("generator type = %T", gen)
	}
	if oaGen.url != srv.URL+"/v1/chat/completions" {
		t.Errorf("url = %q", oaGen.url)
	}
}

func TestModelDiscoveryEmptyOnFailure(t *testing.T) {
	t.Parallel()

	ctx := testContext(t)

	t.Run("404 returns empty", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
		}))
		t.Cleanup(srv.Close)

		models := DiscoverModels(ctx, srv.URL, "", srv.Client())
		if len(models) != 0 {
			t.Fatalf("models = %#v, want empty", models)
		}
	})

	t.Run("success filters non-chat models", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]string{
					{"id": "gpt-4o-mini"},
					{"id": "text-embedding-3-small"},
					{"id": "whisper-1"},
				},
			})
		}))
		t.Cleanup(srv.Close)

		models := DiscoverModels(ctx, srv.URL+"/v1/chat/completions", "", srv.Client())
		if len(models) != 1 || models[0].ID != "gpt-4o-mini" {
			t.Fatalf("models = %#v, want gpt-4o-mini only", models)
		}
	})

	t.Run("success returns models sorted alphabetically", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]string{
					{"id": "qwen3"},
					{"id": "llama3"},
					{"id": "mistral"},
				},
			})
		}))
		t.Cleanup(srv.Close)

		models := DiscoverModels(ctx, srv.URL, "", srv.Client())
		if len(models) != 3 {
			t.Fatalf("models = %#v, want 3 entries", models)
		}
		for i, want := range []string{"llama3", "mistral", "qwen3"} {
			if models[i].ID != want {
				t.Fatalf("models[%d].ID = %q, want %q (full=%v)", i, models[i].ID, want, models)
			}
		}
	})
}

func TestFactorySelectsOpenAI(t *testing.T) {
	// Not parallel: t.Setenv mutates the process environment.
	ctx := testContext(t)
	t.Setenv("OPENAI_API_KEY", "sk-test")

	settings := &config.Settings{
		Providers: &config.ProvidersSettings{
			Active: string(config.BuiltInOpenAI),
			OpenAI: &config.ProviderInstanceConfig{
				Model: "gpt-4o-mini",
			},
		},
	}

	gen, err := NewContentGenerator(ctx, settings)
	if err != nil {
		t.Fatalf("NewContentGenerator: %v", err)
	}
	if _, ok := gen.(*OpenAIChatGenerator); !ok {
		t.Fatalf("generator type = %T, want *OpenAIChatGenerator", gen)
	}
}

func TestIsOpenAIChatMode(t *testing.T) {
	t.Parallel()

	openAISettings := &config.Settings{
		Providers: &config.ProvidersSettings{Active: string(config.BuiltInOpenAI)},
	}
	if !IsOpenAIChatMode(openAISettings) {
		t.Error("expected true for openai active provider")
	}

	geminiSettings := &config.Settings{
		Providers: &config.ProvidersSettings{Active: geminiProviderID},
	}
	if IsOpenAIChatMode(geminiSettings) {
		t.Error("expected false for gemini active provider")
	}
}

func TestSetActiveProvider(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := dir + "/settings.json"
	loader, err := config.NewLoader(config.WithSettingsPath(path))
	if err != nil {
		t.Fatalf("NewLoader: %v", err)
	}

	settings := &config.Settings{
		Providers: &config.ProvidersSettings{
			Active: geminiProviderID,
			Custom: map[string]config.CustomProviderDefinition{
				"local-vllm": {
					DisplayName: "Local vLLM",
					BaseURL:     "http://127.0.0.1:8000/v1/chat/completions",
				},
			},
		},
	}

	if err := SaveActiveProvider(loader, settings, "local-vllm"); err != nil {
		t.Fatalf("SaveActiveProvider: %v", err)
	}
	if settings.ActiveProvider() != "local-vllm" {
		t.Errorf("active = %q", settings.ActiveProvider())
	}

	reloaded, err := loader.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if reloaded.ActiveProvider() != "local-vllm" {
		t.Errorf("reloaded active = %q", reloaded.ActiveProvider())
	}
}

func TestWriteActiveModel(t *testing.T) {
	t.Parallel()

	settings := &config.Settings{}

	if err := WriteActiveModel(settings, "GX10-01", "gemma-4-31b-it-low"); err != nil {
		t.Fatalf("WriteActiveModel failed: %v", err)
	}

	if settings.ActiveProvider() != "GX10-01" {
		t.Errorf("active = %q, want GX10-01", settings.ActiveProvider())
	}

	inst := providerInstance(settings, "GX10-01")
	if inst == nil {
		t.Fatal("expected instance config to be created")
	}
	if inst.Model != "gemma-4-31b-it-low" {
		t.Errorf("inst.Model = %q, want gemma-4-31b-it-low", inst.Model)
	}
}

func TestChatCompletionsURL(t *testing.T) {
	t.Parallel()

	tests := []struct {
		in   string
		want string
	}{
		{"https://api.openai.com/v1/chat/completions", "https://api.openai.com/v1/chat/completions"},
		{"https://openrouter.ai/api/v1", "https://openrouter.ai/api/v1/chat/completions"},
		{"http://127.0.0.1:8000", "http://127.0.0.1:8000/v1/chat/completions"},
		{"https://openrouter.ai/api/v1/chat/completions", "https://openrouter.ai/api/v1/chat/completions"},
		{"https://api.anthropic.com/v1/chat/completions", "https://api.anthropic.com/v1/chat/completions"},
		{"https://api.deepseek.com/v1/chat/completions", "https://api.deepseek.com/v1/chat/completions"},
		{"https://api.x.ai/v1/chat/completions", "https://api.x.ai/v1/chat/completions"},
		{"https://api.groq.com/openai/v1/chat/completions", "https://api.groq.com/openai/v1/chat/completions"},
		{"https://api.fireworks.ai/inference/v1/chat/completions", "https://api.fireworks.ai/inference/v1/chat/completions"},
		// z.ai exposes the endpoint at a non-/v1 path: it must NOT be mangled
		// into .../v4/chat/completions/v1/chat/completions (AD-072 regression).
		{"https://api.z.ai/api/coding/paas/v4/chat/completions", "https://api.z.ai/api/coding/paas/v4/chat/completions"},
	}
	for _, tt := range tests {
		if got := ChatCompletionsURL(tt.in); got != tt.want {
			t.Errorf("ChatCompletionsURL(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}

	roots := []struct {
		in   string
		want string
	}{
		{"https://api.openai.com/v1/chat/completions", "https://api.openai.com"},
		{"https://api.anthropic.com/v1/messages", "https://api.anthropic.com"},
		{"https://api.groq.com/openai/v1/chat/completions", "https://api.groq.com/openai"},
		{"https://api.z.ai/api/coding/paas/v4/chat/completions", "https://api.z.ai/api/coding/paas/v4"},
		{"https://example.com/v1/completions", "https://example.com"},
	}
	for _, tt := range roots {
		if got := ExtractServerRoot(tt.in); got != tt.want {
			t.Errorf("ExtractServerRoot(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
	if got := MessagesURL("https://api.anthropic.com"); got != "https://api.anthropic.com/v1/messages" {
		t.Errorf("MessagesURL root = %q", got)
	}
	if got := MessagesURL("https://api.anthropic.com/v1/messages"); got != "https://api.anthropic.com/v1/messages" {
		t.Errorf("MessagesURL verbatim = %q", got)
	}
}

func TestRepairToolCallIntegrity(t *testing.T) {
	t.Parallel()

	toolResultIDs := func(msgs []OpenAIMessage) []string {
		var ids []string
		for _, m := range msgs {
			if m.Role == OpenAIRoleTool {
				ids = append(ids, m.ToolCallID)
			}
		}
		return ids
	}
	// validOrder reports whether every tool result's id matches a tool_call in
	// the immediately preceding assistant message (the provider's invariant).
	validOrder := func(msgs []OpenAIMessage) bool {
		for i, m := range msgs {
			if m.Role != OpenAIRoleTool {
				continue
			}
			ok := false
			for j := i - 1; j >= 0; j-- {
				if msgs[j].Role == OpenAIRoleTool {
					continue
				}
				if msgs[j].Role == OpenAIRoleAssistant {
					for _, tc := range msgs[j].ToolCalls {
						if tc.ID == m.ToolCallID {
							ok = true
						}
					}
				}
				break
			}
			if !ok {
				return false
			}
		}
		return true
	}

	content := "x"
	assistant := func(ids ...string) OpenAIMessage {
		calls := make([]openAIToolCall, 0, len(ids))
		for _, id := range ids {
			calls = append(calls, openAIToolCall{ID: id, Type: "function", Function: openAIFunctionCall{Name: "grep_search"}})
		}
		return OpenAIMessage{Role: OpenAIRoleAssistant, ToolCalls: calls}
	}
	tool := func(id string) OpenAIMessage {
		c := content
		return OpenAIMessage{Role: OpenAIRoleTool, ToolCallID: id, Content: &c}
	}
	user := func() OpenAIMessage {
		c := "hi"
		return OpenAIMessage{Role: OpenAIRoleUser, Content: &c}
	}

	tests := []struct {
		name    string
		in      []OpenAIMessage
		wantIDs []string
	}{
		{
			name:    "id mismatch is repaired positionally",
			in:      []OpenAIMessage{user(), assistant("call_grep_0"), tool("GkFfoVb0S"), user()},
			wantIDs: []string{"call_grep_0"},
		},
		{
			name:    "orphan tool result is dropped",
			in:      []OpenAIMessage{user(), tool("GkFfoVb0S"), user()},
			wantIDs: nil,
		},
		{
			name:    "unanswered tool call is synthesized",
			in:      []OpenAIMessage{user(), assistant("GkFfoVb0S"), user()},
			wantIDs: []string{"GkFfoVb0S"},
		},
		{
			name:    "parallel calls paired in order",
			in:      []OpenAIMessage{assistant("A1", "B2"), tool("wrong1"), tool("wrong2")},
			wantIDs: []string{"A1", "B2"},
		},
		{
			name:    "extra tool results are dropped",
			in:      []OpenAIMessage{assistant("A1"), tool("A1"), tool("extra")},
			wantIDs: []string{"A1"},
		},
		{
			name:    "well-formed history is unchanged",
			in:      []OpenAIMessage{user(), assistant("A1"), tool("A1"), user()},
			wantIDs: []string{"A1"},
		},
	}

	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := repairToolCallIntegrity(tc.in)
			if !validOrder(got) {
				t.Fatalf("repaired output violates tool-call ordering: %+v", got)
			}
			gotIDs := toolResultIDs(got)
			if len(gotIDs) != len(tc.wantIDs) {
				t.Fatalf("tool result ids = %v, want %v", gotIDs, tc.wantIDs)
			}
			for i := range gotIDs {
				if gotIDs[i] != tc.wantIDs[i] {
					t.Fatalf("tool result ids = %v, want %v", gotIDs, tc.wantIDs)
				}
			}
		})
	}
}

func mustMarshalJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return b
}

func TestOpenAIFactoryMissingKey(t *testing.T) {
	// Not parallel: withEmptyCredentials overrides the process-global credential
	// store factory and t.Setenv mutates the environment; a raced sibling cleanup
	// could expose the real keychain or key.
	ctx := testContext(t)
	withEmptyCredentials(t)
	t.Setenv("OPENAI_API_KEY", "")

	settings := &config.Settings{
		Providers: &config.ProvidersSettings{
			Active: string(config.BuiltInOpenAI),
		},
	}

	_, err := NewContentGenerator(ctx, settings)
	if err == nil {
		t.Fatal("expected missing key error")
	}
	if !errors.Is(err, credentials.ErrAPIKeyMissing) {
		t.Errorf("error = %v, want ErrAPIKeyMissing", err)
	}
}

func TestBuildNonStreamRetryBody(t *testing.T) {
	t.Parallel()

	out := BuildNonStreamRetryBody(map[string]any{
		"stream":         true,
		"stream_options": map[string]any{"include_usage": true},
		"model":          "m",
	})
	if out["stream"] != false {
		t.Errorf("stream = %v", out["stream"])
	}
	if _, ok := out["stream_options"]; ok {
		t.Error("stream_options should be removed")
	}
}
