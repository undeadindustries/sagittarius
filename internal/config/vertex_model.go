package config

import "strings"

// VertexBackendKind identifies which Vertex AI invocation surface serves a
// given model specifier under the built-in gemini-vertex provider.
type VertexBackendKind string

const (
	// VertexBackendGemini routes first-party Google models (gemini-*, gemma-*)
	// through google.golang.org/genai BackendVertexAI.
	VertexBackendGemini VertexBackendKind = "gemini"
	// VertexBackendAnthropic routes Anthropic Claude partner models through
	// publishers/anthropic/models/{model}:streamRawPredict with
	// anthropic_version="vertex-2023-10-16".
	VertexBackendAnthropic VertexBackendKind = "anthropic"
	// VertexBackendMistralRawPredict routes Mistral serverless partner models
	// through publishers/mistralai/models/{model}:streamRawPredict with an
	// OpenAI-compatible chat body carrying the leaf model ID.
	VertexBackendMistralRawPredict VertexBackendKind = "mistral-raw-predict"
	// VertexBackendOpenMaaS routes OpenAI-compatible Model Garden partner/MaaS
	// models (openai/*, deepseek-ai/*, meta/*, xai/*, zai-org/*, qwen/*, etc.)
	// through /endpoints/openapi/chat/completions with "<publisher>/<model>".
	VertexBackendOpenMaaS VertexBackendKind = "open-maas"
	// VertexBackendCustomEndpoint routes self-deployed numeric Vertex endpoints
	// (endpoints/{id}) through /endpoints/{id}/chat/completions.
	VertexBackendCustomEndpoint VertexBackendKind = "custom-endpoint"
)

// VertexModelSpec is the parsed, canonical routing classification for a model
// selected under BuiltInGeminiVertex.
type VertexModelSpec struct {
	Raw         string
	CanonicalID string
	Publisher   string
	LeafModel   string
	EndpointID  string
	Backend     VertexBackendKind
	WireFormat  WireFormat
}

// ParseVertexModelSpec classifies raw into its Vertex AI backend, canonical
// catalog ID, publisher/leaf split, and effective WireFormat. It is pure and
// never performs I/O so config, provider, and agent layers agree on routing.
//
// Supported input forms:
//   - "gemini-4-hydrogen", "google/gemini-4-hydrogen", "publishers/google/models/gemini-4-hydrogen"
//   - "gemma-3-27b-it", "google/gemma-3-27b-it"
//   - "anthropic/claude-opus-5-6", "claude-opus-5-6", "publishers/anthropic/models/claude-opus-5-6"
//   - "mistralai/mistral-medium-3", "publishers/mistralai/models/mistral-medium-3"
//   - "openai/gpt-oss-120b-maas", "deepseek-ai/deepseek-v4.1-flash-maas", "xai/grok-4.7", ...
//   - "endpoints/1234567890", "projects/<p>/locations/<l>/endpoints/1234567890"
func ParseVertexModelSpec(raw string) VertexModelSpec {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return VertexModelSpec{
			Backend:    VertexBackendGemini,
			WireFormat: WireFormatGemini,
		}
	}

	// Self-deployed numeric Vertex endpoint: "endpoints/<id>" or full resource path.
	if epID, ok := extractVertexEndpointID(trimmed); ok {
		return VertexModelSpec{
			Raw:         trimmed,
			CanonicalID: "endpoints/" + epID,
			EndpointID:  epID,
			Backend:     VertexBackendCustomEndpoint,
			WireFormat:  WireFormatOpenAIChat,
		}
	}

	pub, leaf := splitVertexPublisherAndLeaf(trimmed)
	lowerPub := strings.ToLower(pub)
	lowerLeaf := strings.ToLower(leaf)

	switch {
	case lowerPub == "anthropic" || (lowerPub == "" && strings.HasPrefix(lowerLeaf, "claude-")):
		return VertexModelSpec{
			Raw:         trimmed,
			CanonicalID: "anthropic/" + leaf,
			Publisher:   "anthropic",
			LeafModel:   leaf,
			Backend:     VertexBackendAnthropic,
			WireFormat:  WireFormatAnthropic,
		}
	case lowerPub == "mistralai" || (lowerPub == "" && (strings.HasPrefix(lowerLeaf, "mistral-") || strings.HasPrefix(lowerLeaf, "codestral-"))):
		return VertexModelSpec{
			Raw:         trimmed,
			CanonicalID: "mistralai/" + leaf,
			Publisher:   "mistralai",
			LeafModel:   leaf,
			Backend:     VertexBackendMistralRawPredict,
			WireFormat:  WireFormatOpenAIChat,
		}
	case lowerPub == "google" || (lowerPub == "" && (strings.HasPrefix(lowerLeaf, "gemini-") || strings.HasPrefix(lowerLeaf, "gemma-"))):
		// Keep first-party Google models bare for backward compatibility with
		// existing settings.json and per-chat model pins.
		return VertexModelSpec{
			Raw:         trimmed,
			CanonicalID: leaf,
			Publisher:   "google",
			LeafModel:   leaf,
			Backend:     VertexBackendGemini,
			WireFormat:  WireFormatGemini,
		}
	case lowerPub != "":
		return VertexModelSpec{
			Raw:         trimmed,
			CanonicalID: lowerPub + "/" + leaf,
			Publisher:   lowerPub,
			LeafModel:   leaf,
			Backend:     VertexBackendOpenMaaS,
			WireFormat:  WireFormatOpenAIChat,
		}
	case strings.HasSuffix(lowerLeaf, "-maas"):
		return VertexModelSpec{
			Raw:         trimmed,
			CanonicalID: leaf,
			LeafModel:   leaf,
			Backend:     VertexBackendOpenMaaS,
			WireFormat:  WireFormatOpenAIChat,
		}
	default:
		return VertexModelSpec{
			Raw:         trimmed,
			CanonicalID: leaf,
			Publisher:   "google",
			LeafModel:   leaf,
			Backend:     VertexBackendGemini,
			WireFormat:  WireFormatGemini,
		}
	}
}

func extractVertexEndpointID(raw string) (string, bool) {
	lower := strings.ToLower(raw)
	if strings.HasPrefix(lower, "endpoints/") {
		id := strings.TrimSpace(raw[len("endpoints/"):])
		id = strings.TrimSuffix(id, "/chat/completions")
		id = strings.Trim(id, "/")
		if id != "" && !strings.Contains(id, "/") && !strings.EqualFold(id, "openapi") {
			return id, true
		}
	}
	if idx := strings.Index(lower, "/endpoints/"); idx >= 0 {
		id := strings.TrimSpace(raw[idx+len("/endpoints/"):])
		id = strings.TrimSuffix(id, "/chat/completions")
		id = strings.Trim(id, "/")
		if id != "" && !strings.Contains(id, "/") && !strings.EqualFold(id, "openapi") {
			return id, true
		}
	}
	return "", false
}

func splitVertexPublisherAndLeaf(raw string) (publisher, leaf string) {
	s := strings.Trim(strings.TrimSpace(raw), "/")
	lower := strings.ToLower(s)
	// Strip optional "projects/<p>/locations/<l>/" prefix.
	if idx := strings.Index(lower, "publishers/"); idx >= 0 {
		rest := s[idx+len("publishers/"):]
		if p, afterPub, ok := strings.Cut(rest, "/"); ok {
			afterPubLower := strings.ToLower(afterPub)
			if strings.HasPrefix(afterPubLower, "models/") {
				leaf = strings.TrimSpace(afterPub[len("models/"):])
				if leaf != "" {
					return strings.TrimSpace(p), leaf
				}
			}
		}
	}
	// Strip optional "models/" prefix (Gemini API style).
	if strings.HasPrefix(lower, "models/") {
		return "", strings.TrimSpace(s[len("models/"):])
	}
	if p, rest, ok := strings.Cut(s, "/"); ok {
		p = strings.TrimSpace(p)
		rest = strings.TrimSpace(rest)
		if p != "" && rest != "" {
			return p, rest
		}
	}
	return "", s
}
