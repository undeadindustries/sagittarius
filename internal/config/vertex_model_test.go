package config

import "testing"

func TestParseVertexModelSpec(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		raw         string
		wantBackend VertexBackendKind
		wantWire    WireFormat
		wantCanon   string
		wantPub     string
		wantLeaf    string
		wantEpID    string
	}{
		{
			name:        "bare gemini",
			raw:         "gemini-4-hydrogen",
			wantBackend: VertexBackendGemini,
			wantWire:    WireFormatGemini,
			wantCanon:   "gemini-4-hydrogen",
			wantPub:     "google",
			wantLeaf:    "gemini-4-hydrogen",
		},
		{
			name:        "google prefixed gemma",
			raw:         "google/gemma-3-27b-it",
			wantBackend: VertexBackendGemini,
			wantWire:    WireFormatGemini,
			wantCanon:   "gemma-3-27b-it",
			wantPub:     "google",
			wantLeaf:    "gemma-3-27b-it",
		},
		{
			name:        "prefixed anthropic opus 5.6",
			raw:         "anthropic/claude-opus-5-6",
			wantBackend: VertexBackendAnthropic,
			wantWire:    WireFormatAnthropic,
			wantCanon:   "anthropic/claude-opus-5-6",
			wantPub:     "anthropic",
			wantLeaf:    "claude-opus-5-6",
		},
		{
			name:        "bare claude opus 5.6",
			raw:         "claude-opus-5-6",
			wantBackend: VertexBackendAnthropic,
			wantWire:    WireFormatAnthropic,
			wantCanon:   "anthropic/claude-opus-5-6",
			wantPub:     "anthropic",
			wantLeaf:    "claude-opus-5-6",
		},
		{
			name:        "full publisher resource anthropic",
			raw:         "publishers/anthropic/models/claude-sonnet-5-6",
			wantBackend: VertexBackendAnthropic,
			wantWire:    WireFormatAnthropic,
			wantCanon:   "anthropic/claude-sonnet-5-6",
			wantPub:     "anthropic",
			wantLeaf:    "claude-sonnet-5-6",
		},
		{
			name:        "mistralai serverless",
			raw:         "mistralai/mistral-medium-3",
			wantBackend: VertexBackendMistralRawPredict,
			wantWire:    WireFormatOpenAIChat,
			wantCanon:   "mistralai/mistral-medium-3",
			wantPub:     "mistralai",
			wantLeaf:    "mistral-medium-3",
		},
		{
			name:        "openai open-maas",
			raw:         "openai/gpt-oss-120b-maas",
			wantBackend: VertexBackendOpenMaaS,
			wantWire:    WireFormatOpenAIChat,
			wantCanon:   "openai/gpt-oss-120b-maas",
			wantPub:     "openai",
			wantLeaf:    "gpt-oss-120b-maas",
		},
		{
			name:        "deepseek open-maas",
			raw:         "deepseek-ai/deepseek-v4.1-flash-maas",
			wantBackend: VertexBackendOpenMaaS,
			wantWire:    WireFormatOpenAIChat,
			wantCanon:   "deepseek-ai/deepseek-v4.1-flash-maas",
			wantPub:     "deepseek-ai",
			wantLeaf:    "deepseek-v4.1-flash-maas",
		},
		{
			name:        "xai grok",
			raw:         "xai/grok-4.7",
			wantBackend: VertexBackendOpenMaaS,
			wantWire:    WireFormatOpenAIChat,
			wantCanon:   "xai/grok-4.7",
			wantPub:     "xai",
			wantLeaf:    "grok-4.7",
		},
		{
			name:        "custom numeric endpoint short",
			raw:         "endpoints/1234567890",
			wantBackend: VertexBackendCustomEndpoint,
			wantWire:    WireFormatOpenAIChat,
			wantCanon:   "endpoints/1234567890",
			wantEpID:    "1234567890",
		},
		{
			name:        "custom numeric endpoint full path",
			raw:         "projects/my-proj/locations/us-central1/endpoints/9876543210",
			wantBackend: VertexBackendCustomEndpoint,
			wantWire:    WireFormatOpenAIChat,
			wantCanon:   "endpoints/9876543210",
			wantEpID:    "9876543210",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := ParseVertexModelSpec(tc.raw)
			if got.Backend != tc.wantBackend {
				t.Errorf("Backend = %q, want %q", got.Backend, tc.wantBackend)
			}
			if got.WireFormat != tc.wantWire {
				t.Errorf("WireFormat = %q, want %q", got.WireFormat, tc.wantWire)
			}
			if got.CanonicalID != tc.wantCanon {
				t.Errorf("CanonicalID = %q, want %q", got.CanonicalID, tc.wantCanon)
			}
			if got.Publisher != tc.wantPub {
				t.Errorf("Publisher = %q, want %q", got.Publisher, tc.wantPub)
			}
			if got.LeafModel != tc.wantLeaf {
				t.Errorf("LeafModel = %q, want %q", got.LeafModel, tc.wantLeaf)
			}
			if got.EndpointID != tc.wantEpID {
				t.Errorf("EndpointID = %q, want %q", got.EndpointID, tc.wantEpID)
			}
		})
	}
}

func TestResolveModelWireFormatAndClaude56Reasoning(t *testing.T) {
	t.Parallel()
	s := &Settings{Providers: &ProvidersSettings{Active: string(BuiltInGeminiVertex)}}

	if wf := ResolveModelWireFormat(s, "vertex", "anthropic/claude-opus-5-6"); wf != WireFormatAnthropic {
		t.Fatalf("vertex + claude-opus-5-6 wire = %q, want anthropic", wf)
	}
	if wf := ResolveModelWireFormat(s, "vertex", "openai/gpt-oss-120b-maas"); wf != WireFormatOpenAIChat {
		t.Fatalf("vertex + gpt-oss wire = %q, want openai-chat", wf)
	}
	if wf := ResolveModelWireFormat(s, "vertex", "gemini-4-hydrogen"); wf != WireFormatGemini {
		t.Fatalf("vertex + gemini-4-hydrogen wire = %q, want gemini", wf)
	}

	efforts, def, mandatory, known := ModelReasoningOptions(s, "vertex", "anthropic/claude-opus-5-6")
	if !known || !mandatory || def != "medium" || len(efforts) != 5 {
		t.Fatalf("ModelReasoningOptions(vertex, claude-opus-5-6) = (%v, %q, mandatory=%v, known=%v)", efforts, def, mandatory, known)
	}
	res := ResolveReasoningRequest(s, "vertex", "anthropic/claude-opus-5-6", "none")
	if res == nil || !res.Enabled || res.Effort != "low" {
		t.Fatalf("mandatory claude-opus-5-6 clamp none = %+v, want low", res)
	}
}
