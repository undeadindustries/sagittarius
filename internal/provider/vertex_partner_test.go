package provider

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/config"
)

func TestVertexPublisherAndOpenAIURLs(t *testing.T) {
	t.Parallel()

	u, err := VertexPublisherRawPredictURL("", "my-proj", "global", "anthropic", "claude-opus-5-6", true)
	if err != nil {
		t.Fatalf("VertexPublisherRawPredictURL global: %v", err)
	}
	wantGlobal := "https://aiplatform.googleapis.com/v1/projects/my-proj/locations/global/publishers/anthropic/models/claude-opus-5-6:streamRawPredict"
	if u != wantGlobal {
		t.Fatalf("global URL = %q, want %q", u, wantGlobal)
	}

	uReg, err := VertexPublisherRawPredictURL("", "my-proj", "us-east5", "anthropic", "claude-opus-5-6", false)
	if err != nil {
		t.Fatalf("VertexPublisherRawPredictURL regional: %v", err)
	}
	wantReg := "https://us-east5-aiplatform.googleapis.com/v1/projects/my-proj/locations/us-east5/publishers/anthropic/models/claude-opus-5-6:rawPredict"
	if uReg != wantReg {
		t.Fatalf("regional URL = %q, want %q", uReg, wantReg)
	}

	uOpen, err := VertexOpenAIChatURL("", "my-proj", "us-central1", "openapi")
	if err != nil {
		t.Fatalf("VertexOpenAIChatURL: %v", err)
	}
	wantOpen := "https://us-central1-aiplatform.googleapis.com/v1/projects/my-proj/locations/us-central1/endpoints/openapi/chat/completions"
	if uOpen != wantOpen {
		t.Fatalf("open URL = %q, want %q", uOpen, wantOpen)
	}
}

func TestVertexGeneratorRoutesAnthropicMistralAndOpenMaaS(t *testing.T) {
	t.Parallel()

	var (
		gotPaths   []string
		gotBodies  []map[string]any
		gotHeaders []http.Header
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		gotPaths = append(gotPaths, r.URL.Path)
		gotBodies = append(gotBodies, body)
		gotHeaders = append(gotHeaders, r.Header.Clone())

		w.Header().Set("Content-Type", "text/event-stream")
		if strings.Contains(r.URL.Path, "/publishers/anthropic/") {
			_, _ = io.WriteString(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hello from opus\"}}\n\n")
			_, _ = io.WriteString(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
			return
		}
		_, _ = io.WriteString(w, "data: {\"id\":\"1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hello from partner\"},\"finish_reason\":\"stop\"}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(srv.Close)

	vg := &VertexGenerator{
		conn:       VertexConnection{Project: "demo-proj", Location: "global", Source: VertexSourceADC},
		endpoint:   EndpointConfig{ProviderID: string(config.BuiltInGeminiVertex), Model: "anthropic/claude-opus-5-6", ToolsEnabled: true},
		baseURL:    srv.URL,
		authClient: srv.Client(),
	}

	// 1. Anthropic Claude Opus 5.6 (:streamRawPredict, vertex-2023-10-16 in body, no model field, no anthropic-version header)
	ch1, err := vg.GenerateContentStream(context.Background(), &GenerateRequest{
		Model:    "anthropic/claude-opus-5-6",
		Messages: []Message{{Role: RoleUser, Parts: []Part{{Text: "hi"}}}},
	})
	if err != nil {
		t.Fatalf("GenerateContentStream anthropic: %v", err)
	}
	var out1 strings.Builder
	for chunk := range ch1 {
		if chunk.Error != nil {
			t.Fatalf("anthropic stream error: %v", chunk.Error)
		}
		out1.WriteString(chunk.TextDelta)
	}
	if out1.String() != "hello from opus" {
		t.Fatalf("anthropic text = %q, want %q", out1.String(), "hello from opus")
	}

	// 2. OpenAI OpenMaaS (/endpoints/openapi/chat/completions, model="openai/gpt-oss-120b-maas")
	ch2, err := vg.GenerateContentStream(context.Background(), &GenerateRequest{
		Model:    "openai/gpt-oss-120b-maas",
		Messages: []Message{{Role: RoleUser, Parts: []Part{{Text: "hi"}}}},
	})
	if err != nil {
		t.Fatalf("GenerateContentStream openai maas: %v", err)
	}
	for chunk := range ch2 {
		if chunk.Error != nil {
			t.Fatalf("openai maas stream error: %v", chunk.Error)
		}
	}

	// 3. Mistral (:streamRawPredict, model="mistral-medium-3" leaf ID)
	ch3, err := vg.GenerateContentStream(context.Background(), &GenerateRequest{
		Model:    "mistralai/mistral-medium-3",
		Messages: []Message{{Role: RoleUser, Parts: []Part{{Text: "hi"}}}},
	})
	if err != nil {
		t.Fatalf("GenerateContentStream mistral: %v", err)
	}
	for chunk := range ch3 {
		if chunk.Error != nil {
			t.Fatalf("mistral stream error: %v", chunk.Error)
		}
	}

	if len(gotPaths) != 3 {
		t.Fatalf("got %d requests, want 3", len(gotPaths))
	}
	if gotPaths[0] != "/v1/projects/demo-proj/locations/global/publishers/anthropic/models/claude-opus-5-6:streamRawPredict" {
		t.Errorf("anthropic path = %q", gotPaths[0])
	}
	if gotBodies[0]["anthropic_version"] != VertexAnthropicVersion {
		t.Errorf("anthropic_version = %v, want %q", gotBodies[0]["anthropic_version"], VertexAnthropicVersion)
	}
	if _, hasModel := gotBodies[0]["model"]; hasModel {
		t.Errorf("Vertex Anthropic request must omit body.model, got %v", gotBodies[0]["model"])
	}
	if v := gotHeaders[0].Get("anthropic-version"); v != "" {
		t.Errorf("Vertex Anthropic must omit anthropic-version header, got %q", v)
	}
	if gotPaths[1] != "/v1/projects/demo-proj/locations/global/endpoints/openapi/chat/completions" {
		t.Errorf("openai maas path = %q", gotPaths[1])
	}
	if gotBodies[1]["model"] != "openai/gpt-oss-120b-maas" {
		t.Errorf("openai maas model = %v", gotBodies[1]["model"])
	}
	if gotPaths[2] != "/v1/projects/demo-proj/locations/global/publishers/mistralai/models/mistral-medium-3:streamRawPredict" {
		t.Errorf("mistral path = %q", gotPaths[2])
	}
	if gotBodies[2]["model"] != "mistral-medium-3" {
		t.Errorf("mistral leaf model = %v, want mistral-medium-3", gotBodies[2]["model"])
	}
}

func TestDiscoverVertexPartnerModelsFiltersServerlessAndDegradesOn403(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/publishers/anthropic/"):
			_ = json.NewEncoder(w).Encode(vertexPublisherModelsResponse{
				PublisherModels: []vertexPublisherModel{
					{Name: "publishers/anthropic/models/claude-opus-5-6", SupportedActions: map[string]json.RawMessage{"requestAccess": []byte(`{}`)}},
				},
			})
		case strings.Contains(r.URL.Path, "/publishers/openai/"):
			_ = json.NewEncoder(w).Encode(vertexPublisherModelsResponse{
				PublisherModels: []vertexPublisherModel{
					{Name: "publishers/openai/models/whisper-large"},
					{Name: "publishers/openai/models/clip-vit-base-patch32"},
					{Name: "publishers/openai/models/gpt-oss-120b-maas", SupportedActions: map[string]json.RawMessage{"openGenerationAiStudio": []byte(`{}`)}},
				},
			})
		case strings.Contains(r.URL.Path, "/publishers/mistralai/"):
			_ = json.NewEncoder(w).Encode(vertexPublisherModelsResponse{
				PublisherModels: []vertexPublisherModel{
					{Name: "publishers/mistralai/models/mistral-ocr-2505"},
					{Name: "publishers/mistralai/models/mistral-large-3", SupportedActions: map[string]json.RawMessage{"deploy": []byte(`{}`)}},
					{Name: "publishers/mistralai/models/mistral-medium-3", SupportedActions: map[string]json.RawMessage{"requestAccess": []byte(`{}`)}},
				},
			})
		case strings.Contains(r.URL.Path, "/publishers/deepseek-ai/"):
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"code":403,"message":"denied"}}`))
		default:
			_ = json.NewEncoder(w).Encode(vertexPublisherModelsResponse{})
		}
	}))
	t.Cleanup(srv.Close)

	conn := VertexConnection{Project: "demo-proj", Location: "global"}
	got := discoverVertexPartnerModels(context.Background(), conn, srv.Client(), srv.URL)

	var ids []string
	for _, m := range got {
		ids = append(ids, m.ID)
	}
	slices.Sort(ids)
	want := []string{"anthropic/claude-opus-5-6", "mistralai/mistral-medium-3", "openai/gpt-oss-120b-maas"}
	if !slices.Equal(ids, want) {
		t.Fatalf("discovered partner IDs = %v, want %v", ids, want)
	}
	for _, m := range got {
		if m.ID == "anthropic/claude-opus-5-6" {
			if m.ContextLimit != 1_000_000 || m.MaxOutputTokens != vertexAnthropicOpus5MaxTokens || m.Reasoning == nil || !m.Reasoning.Mandatory {
				t.Fatalf("claude-opus-5-6 ModelInfo = %+v", m)
			}
		}
		if m.ID == "openai/gpt-oss-120b-maas" {
			if m.ContextLimit != 131_072 || m.Reasoning == nil {
				t.Fatalf("gpt-oss-120b-maas ModelInfo = %+v", m)
			}
		}
	}
}

func TestVertexPartnerConnectionTestAnthropicCountTokens(t *testing.T) {
	t.Parallel()

	var gotPath string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"input_tokens": 5}`))
	}))
	t.Cleanup(srv.Close)

	conn := VertexConnection{Project: "demo-proj", Location: "global", Source: VertexSourceADC}
	spec := config.ParseVertexModelSpec("anthropic/claude-opus-5-6")
	res, err := testVertexPartnerConnection(context.Background(), conn, srv.Client(), srv.URL, spec)
	if err != nil {
		t.Fatalf("testVertexPartnerConnection: %v", err)
	}
	if res.Model != "anthropic/claude-opus-5-6" {
		t.Fatalf("res.Model = %q", res.Model)
	}
	wantPath := "/v1/projects/demo-proj/locations/global/publishers/anthropic/models/count-tokens:rawPredict"
	if gotPath != wantPath {
		t.Fatalf("path = %q, want %q", gotPath, wantPath)
	}
	if gotBody["anthropic_version"] != VertexAnthropicVersion || gotBody["model"] != "claude-opus-5-6" {
		t.Fatalf("count-tokens body = %+v", gotBody)
	}
}

func TestResolveContextManagementVertexPartnerModel(t *testing.T) {
	t.Parallel()
	s := &config.Settings{
		Providers: &config.ProvidersSettings{
			Active: string(config.BuiltInGeminiVertex),
			Extra: map[string]json.RawMessage{
				string(config.BuiltInGeminiVertex): json.RawMessage(`{"project":"demo-proj","location":"global","model":"anthropic/claude-opus-5-6"}`),
			},
		},
	}

	cmAnth := ResolveContextManagement(s, "anthropic/claude-opus-5-6")
	if !cmAnth.Enabled || cmAnth.ContextLimit != 1_000_000 || cmAnth.EstimateScale != anthropicDenseTokenizerScale || cmAnth.ReservedResponseTokens == 0 {
		t.Fatalf("Vertex Anthropic context mgmt = %+v", cmAnth)
	}

	cmOpen := ResolveContextManagement(s, "openai/gpt-oss-120b-maas")
	if !cmOpen.Enabled || cmOpen.ContextLimit != 131_072 || cmOpen.EstimateScale != 1.0 {
		t.Fatalf("Vertex OpenMaaS context mgmt = %+v", cmOpen)
	}
}
