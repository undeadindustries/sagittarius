package provider

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/config"
)

func TestIsUnsupportedTemperatureError(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		status   int
		body     string
		sentTemp bool
		want     bool
	}{
		{
			name:     "openai unsupported parameter",
			status:   http.StatusBadRequest,
			body:     `{"error":{"message":"Unsupported parameter: 'temperature' is not supported with this model.","type":"invalid_request_error","param":"temperature","code":"unsupported_parameter"}}`,
			sentTemp: true,
			want:     true,
		},
		{
			name:     "openai unsupported value only default 1",
			status:   http.StatusBadRequest,
			body:     `{"error":{"message":"Unsupported value: 'temperature' does not support 0.7 with this model. Only the default (1) value is supported.","code":"unsupported_value"}}`,
			sentTemp: true,
			want:     true,
		},
		{
			name:     "anthropic via gateway thinking conflict",
			status:   http.StatusBadRequest,
			body:     `{"error":{"message":"temperature may only be set to 1 when thinking is enabled; temperature must be 1"}}`,
			sentTemp: true,
			want:     true,
		},
		{
			name:     "422 unprocessable entity rejecting temperature",
			status:   http.StatusUnprocessableEntity,
			body:     `{"detail":"unknown parameter: temperature"}`,
			sentTemp: true,
			want:     true,
		},
		{
			name:     "false when temperature was not sent",
			status:   http.StatusBadRequest,
			body:     `{"error":{"message":"Unsupported parameter: 'temperature' is not supported with this model."}}`,
			sentTemp: false,
			want:     false,
		},
		{
			name:     "unrelated 400 max_tokens",
			status:   http.StatusBadRequest,
			body:     `{"error":{"message":"Unsupported parameter: 'max_tokens' is not supported with this model."}}`,
			sentTemp: true,
			want:     false,
		},
		{
			name:     "429 rate limit never matches",
			status:   http.StatusTooManyRequests,
			body:     `{"error":{"message":"temperature not supported during rate limit"}}`,
			sentTemp: true,
			want:     false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := isUnsupportedTemperatureError(tc.status, tc.body, tc.sentTemp); got != tc.want {
				t.Fatalf("isUnsupportedTemperatureError(%d, body, %v) = %v, want %v", tc.status, tc.sentTemp, got, tc.want)
			}
		})
	}
}

func TestBuildOpenAIChatRequestStripsTemperatureOnClaudeThinking(t *testing.T) {
	t.Parallel()
	pin := 0.85
	base := &GenerateRequest{
		Temperature: &pin,
		Messages:    []Message{{Role: RoleUser, Parts: []Part{{Text: "hi"}}}},
	}

	// Claude 4.5 with thinking enabled via OpenRouter/LiteLLM must omit temperature.
	thinkingReq := *base
	thinkingReq.Reasoning = &ReasoningRequest{Enabled: true, Effort: "medium"}
	gotThinking := BuildOpenAIChatRequest(&thinkingReq, "anthropic/claude-sonnet-4-5", config.ToolCallParsingLenient, nil)
	if gotThinking.Temperature != nil {
		t.Fatalf("Claude with thinking enabled should strip temperature, got %v", *gotThinking.Temperature)
	}

	// Claude 4.5 with thinking explicitly suppressed ("none") preserves temperature.
	noThinkReq := *base
	noThinkReq.Reasoning = &ReasoningRequest{Enabled: true, Effort: "none"}
	gotNoThink := BuildOpenAIChatRequest(&noThinkReq, "anthropic/claude-sonnet-4-5", config.ToolCallParsingLenient, nil)
	if gotNoThink.Temperature == nil || *gotNoThink.Temperature != 0.85 {
		t.Fatalf("Claude with thinking disabled should preserve temperature 0.85, got %v", gotNoThink.Temperature)
	}

	// Non-Claude model with thinking enabled preserves explicit temperature pin.
	gotOther := BuildOpenAIChatRequest(&thinkingReq, "qwen/qwen3-32b", config.ToolCallParsingLenient, nil)
	if gotOther.Temperature == nil || *gotOther.Temperature != 0.85 {
		t.Fatalf("non-Claude model should preserve explicit temperature pin, got %v", gotOther.Temperature)
	}
}

func TestOpenAIChatRetriesWithoutTemperatureAndCachesRoute(t *testing.T) {
	rejectedTemperatureRoutes.reset()
	t.Cleanup(rejectedTemperatureRoutes.reset)

	var (
		mu       sync.Mutex
		hasTemps []bool
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		_, hasTemp := payload["temperature"]
		mu.Lock()
		hasTemps = append(hasTemps, hasTemp)
		mu.Unlock()

		if hasTemp {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"Unsupported parameter: 'temperature' is not supported with this model.","code":"unsupported_parameter"}}`))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(sseResponse(
			`{"id":"1","choices":[{"index":0,"delta":{"content":"recovered"},"finish_reason":"stop"}]}`,
		)))
	}))
	t.Cleanup(srv.Close)

	pin := 0.7
	gen, err := NewOpenAIChatGenerator(OpenAIChatConfig{
		BaseURL:     srv.URL + "/v1/chat/completions",
		Model:       "future-strict-model",
		Temperature: &pin,
		HTTPClient:  srv.Client(),
	})
	if err != nil {
		t.Fatalf("NewOpenAIChatGenerator: %v", err)
	}

	req := &GenerateRequest{
		Temperature: &pin,
		Messages:    []Message{{Role: RoleUser, Parts: []Part{{Text: "hello"}}}},
	}

	// Turn 1: hits 400 on first POST with temperature, retries immediately without temperature.
	runTurn := func() string {
		ch, err := gen.GenerateContentStream(testContext(t), req)
		if err != nil {
			t.Fatalf("GenerateContentStream: %v", err)
		}
		var out strings.Builder
		for chunk := range ch {
			if chunk.Error != nil {
				t.Fatalf("stream error: %v", chunk.Error)
			}
			out.WriteString(chunk.TextDelta)
		}
		return out.String()
	}

	if got := runTurn(); got != "recovered" {
		t.Fatalf("Turn 1 text = %q, want %q", got, "recovered")
	}

	// DebugWireRequest must reflect the cached rejection.
	debugJSON, err := gen.DebugWireRequest(req)
	if err != nil {
		t.Fatalf("DebugWireRequest: %v", err)
	}
	if strings.Contains(string(debugJSON), `"temperature"`) {
		t.Fatalf("DebugWireRequest leaked temperature after rejection cache: %s", debugJSON)
	}

	// Turn 2: omits temperature up front without hitting HTTP 400 again.
	if got := runTurn(); got != "recovered" {
		t.Fatalf("Turn 2 text = %q, want %q", got, "recovered")
	}

	mu.Lock()
	gotTemps := append([]bool(nil), hasTemps...)
	mu.Unlock()
	wantTemps := []bool{true, false, false}
	if len(gotTemps) != len(wantTemps) {
		t.Fatalf("request hasTemp sequence = %v, want %v", gotTemps, wantTemps)
	}
	for i := range wantTemps {
		if gotTemps[i] != wantTemps[i] {
			t.Fatalf("request[%d] hasTemp = %v, want %v (full: %v)", i, gotTemps[i], wantTemps[i], gotTemps)
		}
	}
}

func TestOpenAIResponsesRetriesSummaryAndTemperatureAndCachesRoute(t *testing.T) {
	rejectedTemperatureRoutes.reset()
	t.Cleanup(rejectedTemperatureRoutes.reset)

	var (
		mu       sync.Mutex
		attempts int
		hasTemps []bool
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		_, hasTemp := payload["temperature"]
		hasSummary := false
		if reasoning, ok := payload["reasoning"].(map[string]any); ok {
			_, hasSummary = reasoning["summary"]
		}

		mu.Lock()
		attempts++
		hasTemps = append(hasTemps, hasTemp)
		mu.Unlock()

		if hasSummary {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"Unsupported parameter: reasoning.summary is not enabled for this organization"}}`))
			return
		}
		if hasTemp {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"Unsupported value: 'temperature' does not support 0.7 with this model. Only the default (1) value is supported."}}`))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\n" +
			"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}\n\n"))
	}))
	t.Cleanup(srv.Close)

	pin := 0.7
	gen, err := NewOpenAIResponsesGenerator(OpenAIResponsesConfig{
		BaseURL:         srv.URL + "/v1/responses",
		Model:           "future-responses-model",
		ReasoningEffort: "medium",
		Temperature:     &pin,
		HTTPClient:      srv.Client(),
	})
	if err != nil {
		t.Fatalf("NewOpenAIResponsesGenerator: %v", err)
	}

	req := &GenerateRequest{
		Temperature: &pin,
		Messages:    []Message{{Role: RoleUser, Parts: []Part{{Text: "hello"}}}},
	}

	runTurn := func() string {
		ch, err := gen.GenerateContentStream(testContext(t), req)
		if err != nil {
			t.Fatalf("GenerateContentStream: %v", err)
		}
		var out strings.Builder
		for chunk := range ch {
			if chunk.Error != nil {
				t.Fatalf("stream error: %v", chunk.Error)
			}
			out.WriteString(chunk.TextDelta)
		}
		return out.String()
	}

	// Turn 1 recovers sequentially from both reasoning.summary and temperature rejections.
	if got := runTurn(); got != "ok" {
		t.Fatalf("Turn 1 text = %q, want ok", got)
	}
	// Turn 2 succeeds on the very first request with neither field sent.
	if got := runTurn(); got != "ok" {
		t.Fatalf("Turn 2 text = %q, want ok", got)
	}

	mu.Lock()
	gotAttempts := attempts
	gotTemps := append([]bool(nil), hasTemps...)
	mu.Unlock()
	if gotAttempts != 4 {
		t.Fatalf("attempts = %d, want 4 (summary 400 + temp 400 + turn1 ok + turn2 ok), hasTemps=%v", gotAttempts, gotTemps)
	}
	wantTemps := []bool{true, true, false, false}
	for i := range wantTemps {
		if gotTemps[i] != wantTemps[i] {
			t.Fatalf("request[%d] hasTemp = %v, want %v (full: %v)", i, gotTemps[i], wantTemps[i], gotTemps)
		}
	}
}
