package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"golang.org/x/sync/errgroup"

	"github.com/undeadindustries/sagittarius/internal/config"
)

const (
	// vertexModelGardenCatalogBaseURL is the regional Vertex AI control-plane
	// host that serves the complete v1beta1 publisher model catalog (global
	// omits OpenMaaS publishers such as openai, deepseek-ai, meta, and zai-org).
	vertexModelGardenCatalogBaseURL = "https://us-central1-aiplatform.googleapis.com"
	// vertexPartnerDiscoveryConcurrency bounds parallel publisher catalog GETs.
	vertexPartnerDiscoveryConcurrency = 4
	// vertexAnthropicOpus5MaxTokens is the advertised max output token cap for
	// Claude 5.x Opus/Sonnet models on Vertex AI (where /v1/models is absent).
	vertexAnthropicOpus5MaxTokens = 128_000
	// vertexAnthropic4xMaxTokens is the default output token cap for Claude 4.6-4.8.
	vertexAnthropic4xMaxTokens = 64_000
	// vertexModelGardenConsoleURL is surfaced in partner 404/403 remediation hints.
	vertexModelGardenConsoleURL = "https://console.cloud.google.com/vertex-ai/model-garden"
)

// vertexPartnerPublishers is the ordered list of Vertex AI Model Garden
// serverless partner / OpenMaaS publishers probed during DiscoverVertexModels.
var vertexPartnerPublishers = []string{
	"anthropic",
	"openai",
	"deepseek-ai",
	"meta",
	"mistralai",
	"xai",
	"zai-org",
	"qwen",
	"moonshotai",
	"minimaxai",
}

// vertexPartnerCatalogBase is a test seam allowing unit tests to point
// publisher catalog discovery at an httptest.Server.
var vertexPartnerCatalogBase = vertexModelGardenCatalogBaseURL

// VertexHost returns the aiplatform API hostname for location ("global" uses
// aiplatform.googleapis.com; regional locations use {location}-aiplatform.googleapis.com).
func VertexHost(location string) string {
	loc := strings.TrimSpace(location)
	if loc == "" || strings.EqualFold(loc, config.VertexDefaultLocation) {
		return vertexAPIService
	}
	return loc + "-" + vertexAPIService
}

func vertexAPIBase(baseURLOverride, location string) string {
	if trimmed := strings.TrimRight(strings.TrimSpace(baseURLOverride), "/"); trimmed != "" {
		return trimmed
	}
	return "https://" + VertexHost(location)
}

func validateVertexPathSegment(label, val string) (string, error) {
	s := strings.TrimSpace(val)
	if s == "" || strings.ContainsAny(s, "/?#: \t\r\n") || s == "." || s == ".." {
		return "", fmt.Errorf("invalid Vertex AI %s %q", label, val)
	}
	return s, nil
}

// VertexPublisherRawPredictURL builds the Vertex AI :streamRawPredict or
// :rawPredict URL for a publisher model (e.g. Anthropic Claude or Mistral).
func VertexPublisherRawPredictURL(baseURLOverride, project, location, publisher, model string, stream bool) (string, error) {
	if err := ValidateVertexProject(project); err != nil || strings.TrimSpace(project) == "" {
		return "", fmt.Errorf("invalid Vertex AI project %q", project)
	}
	if err := ValidateVertexLocation(location); err != nil || strings.TrimSpace(location) == "" {
		return "", fmt.Errorf("invalid Vertex AI location %q", location)
	}
	pub, err := validateVertexPathSegment("publisher", publisher)
	if err != nil {
		return "", err
	}
	mod, err := validateVertexPathSegment("model", model)
	if err != nil {
		return "", err
	}
	method := ":rawPredict"
	if stream {
		method = ":streamRawPredict"
	}
	return fmt.Sprintf("%s/v1/projects/%s/locations/%s/publishers/%s/models/%s%s",
		vertexAPIBase(baseURLOverride, location),
		url.PathEscape(strings.TrimSpace(project)),
		url.PathEscape(strings.TrimSpace(location)),
		url.PathEscape(pub),
		url.PathEscape(mod),
		method,
	), nil
}

// VertexOpenAIChatURL builds the Vertex AI OpenAI-compatible chat completions
// URL for OpenMaaS (endpointID == "openapi") or a self-deployed numeric endpoint.
func VertexOpenAIChatURL(baseURLOverride, project, location, endpointID string) (string, error) {
	if err := ValidateVertexProject(project); err != nil || strings.TrimSpace(project) == "" {
		return "", fmt.Errorf("invalid Vertex AI project %q", project)
	}
	if err := ValidateVertexLocation(location); err != nil || strings.TrimSpace(location) == "" {
		return "", fmt.Errorf("invalid Vertex AI location %q", location)
	}
	epID, err := validateVertexPathSegment("endpoint", endpointID)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s/v1/projects/%s/locations/%s/endpoints/%s/chat/completions",
		vertexAPIBase(baseURLOverride, location),
		url.PathEscape(strings.TrimSpace(project)),
		url.PathEscape(strings.TrimSpace(location)),
		url.PathEscape(epID),
	), nil
}

// VertexGenerator is a thread-safe multi-publisher dispatcher for the built-in
// gemini-vertex provider. It holds one resolved VertexConnection and lazily
// constructs per-backend generators (Gemini genai, Vertex Anthropic
// :streamRawPredict, Mistral :streamRawPredict, OpenMaaS /endpoints/openapi,
// and custom deployed endpoints) sharing an auto-refreshing OAuth2 HTTP client.
type VertexGenerator struct {
	conn       VertexConnection
	settings   *config.Settings
	endpoint   EndpointConfig
	baseURL    string // optional test override; empty in production
	authClient *http.Client

	mu        sync.Mutex
	geminiGen ContentGenerator
	anthGen   *AnthropicGenerator
	openGen   *OpenAIChatGenerator
}

func newVertexGenerator(ctx context.Context, settings *config.Settings, endpoint EndpointConfig) (*VertexGenerator, error) {
	conn, err := ResolveVertexConnection(ctx, endpoint.Vertex)
	if err != nil {
		return nil, err
	}
	authClient, err := conn.newAuthHTTPClient(ctx)
	if err != nil {
		return nil, err
	}
	return &VertexGenerator{
		conn:       conn,
		settings:   settings,
		endpoint:   endpoint,
		authClient: authClient,
	}, nil
}

// GenerateContentStream implements ContentGenerator by dispatching req to the
// Vertex backend matching req.Model (falling back to the configured default).
func (g *VertexGenerator) GenerateContentStream(ctx context.Context, req *GenerateRequest) (<-chan StreamResponse, error) {
	if req == nil {
		return nil, fmt.Errorf("generate content stream: request is required")
	}
	model := req.Model
	if strings.TrimSpace(model) == "" {
		model = g.endpoint.Model
	}
	spec := config.ParseVertexModelSpec(model)
	sub, err := g.generatorForSpec(ctx, spec)
	if err != nil {
		return nil, err
	}
	return sub.GenerateContentStream(ctx, req)
}

// DebugWireRequest implements WireRequestDebugger by delegating to the active
// sub-generator when it owns its wire serialization (Anthropic / OpenMaaS /
// Mistral). For first-party Gemini models it returns nil, nil so callers fall
// back to the neutral GenerateRequest view.
func (g *VertexGenerator) DebugWireRequest(req *GenerateRequest) ([]byte, error) {
	if req == nil {
		return nil, fmt.Errorf("debug wire request: request is required")
	}
	model := req.Model
	if strings.TrimSpace(model) == "" {
		model = g.endpoint.Model
	}
	spec := config.ParseVertexModelSpec(model)
	if spec.Backend == config.VertexBackendGemini {
		return nil, nil
	}
	sub, err := g.generatorForSpec(context.Background(), spec)
	if err != nil {
		return nil, err
	}
	dbg, ok := sub.(WireRequestDebugger)
	if !ok {
		return nil, nil
	}
	return dbg.DebugWireRequest(req)
}

func (g *VertexGenerator) generatorForSpec(ctx context.Context, spec config.VertexModelSpec) (ContentGenerator, error) {
	g.mu.Lock()
	defer g.mu.Unlock()

	switch spec.Backend {
	case config.VertexBackendGemini:
		if g.geminiGen != nil {
			return g.geminiGen, nil
		}
		client, hc, err := g.conn.newClientWithHTTP(ctx)
		if err != nil {
			return nil, err
		}
		leaf := spec.LeafModel
		if leaf == "" {
			leaf = config.BuiltInProviders[config.BuiltInGeminiVertex].DefaultModel
		}
		gen, err := NewGeminiGenerator(ctx, GeminiConfig{
			Client:            client,
			HTTPClient:        hc,
			Model:             leaf,
			Timeout:           g.endpoint.Timeout,
			ToolsDisabled:     !g.endpoint.ToolsEnabled,
			ProviderID:        g.endpoint.ProviderID,
			FirstTokenTimeout: g.endpoint.FirstTokenTimeout,
		})
		if err != nil {
			return nil, fmt.Errorf("create vertex AI gemini generator: %w", err)
		}
		g.geminiGen = gen
		return gen, nil

	case config.VertexBackendAnthropic:
		if g.anthGen != nil {
			return g.anthGen, nil
		}
		var defaultMaxTokens int
		var thinkingTypes, supportedEfforts []string
		if g.settings != nil {
			if inst := g.settings.ProviderInstance(g.endpoint.ProviderID); inst != nil {
				if mc, ok := config.LookupModelConfig(inst, spec.CanonicalID); ok {
					if mc.MaxOutputTokens != nil && *mc.MaxOutputTokens > 0 {
						defaultMaxTokens = *mc.MaxOutputTokens
					}
					thinkingTypes = mc.ThinkingTypes
					supportedEfforts = mc.ReasoningEfforts
				} else if mc, ok := config.LookupModelConfig(inst, spec.LeafModel); ok {
					if mc.MaxOutputTokens != nil && *mc.MaxOutputTokens > 0 {
						defaultMaxTokens = *mc.MaxOutputTokens
					}
					thinkingTypes = mc.ThinkingTypes
					supportedEfforts = mc.ReasoningEfforts
				}
			}
		}
		conn := g.conn
		baseURL := g.baseURL
		gen, err := NewAnthropicGenerator(AnthropicConfig{
			URLForModel: func(reqModel string) (string, error) {
				s := config.ParseVertexModelSpec(reqModel)
				return VertexPublisherRawPredictURL(baseURL, conn.Project, conn.Location, "anthropic", s.LeafModel, true)
			},
			VertexMode: true,
			MapHTTPError: func(statusCode int, bodyPreview string) error {
				return explainVertexPartnerHTTPError(statusCode, bodyPreview, conn, spec)
			},
			Model:                spec.LeafModel,
			Timeout:              g.endpoint.Timeout,
			SystemPromptOverride: g.endpoint.SystemPromptOverride,
			ToolsEnabled:         g.endpoint.ToolsEnabled,
			DefaultMaxTokens:     defaultMaxTokens,
			ThinkingTypes:        thinkingTypes,
			SupportedEfforts:     supportedEfforts,
			HTTPClient:           g.authClient,
			ProviderID:           g.endpoint.ProviderID,
			ConnectTimeout:       g.endpoint.ConnectTimeout,
			FirstTokenTimeout:    g.endpoint.FirstTokenTimeout,
		})
		if err != nil {
			return nil, fmt.Errorf("create vertex AI anthropic generator: %w", err)
		}
		g.anthGen = gen
		return gen, nil

	default:
		if g.openGen != nil {
			return g.openGen, nil
		}
		conn := g.conn
		baseURL := g.baseURL
		gen, err := NewOpenAIChatGenerator(OpenAIChatConfig{
			URLForModel: func(reqModel string) (string, string, error) {
				s := config.ParseVertexModelSpec(reqModel)
				switch s.Backend {
				case config.VertexBackendMistralRawPredict:
					u, uErr := VertexPublisherRawPredictURL(baseURL, conn.Project, conn.Location, "mistralai", s.LeafModel, true)
					return u, s.LeafModel, uErr
				case config.VertexBackendCustomEndpoint:
					u, uErr := VertexOpenAIChatURL(baseURL, conn.Project, conn.Location, s.EndpointID)
					return u, "", uErr
				default:
					u, uErr := VertexOpenAIChatURL(baseURL, conn.Project, conn.Location, "openapi")
					return u, s.CanonicalID, uErr
				}
			},
			MapHTTPError: func(statusCode int, bodyPreview string) error {
				return explainVertexPartnerHTTPError(statusCode, bodyPreview, conn, spec)
			},
			Model:             spec.CanonicalID,
			Timeout:           g.endpoint.Timeout,
			ToolCallParsing:   g.endpoint.ToolCallParsing,
			Temperature:       g.endpoint.Temperature,
			HTTPClient:        g.authClient,
			ToolsDisabled:     !g.endpoint.ToolsEnabled,
			ProviderID:        g.endpoint.ProviderID,
			ConnectTimeout:    g.endpoint.ConnectTimeout,
			FirstTokenTimeout: g.endpoint.FirstTokenTimeout,
		})
		if err != nil {
			return nil, fmt.Errorf("create vertex AI partner openai-chat generator: %w", err)
		}
		g.openGen = gen
		return gen, nil
	}
}

// isGoogleChatModelID reports whether a Google publisher / AI Studio model ID
// is a chat/text generateContent model (Gemini or Gemma), excluding embeddings,
// image/video/audio generators, Live WebSocket models, and legacy/specialized
// non-chat endpoints such as aqa and learnlm.
func isGoogleChatModelID(id string) bool {
	lower := strings.ToLower(strings.TrimSpace(id))
	if !strings.HasPrefix(lower, "gemini-") && !strings.HasPrefix(lower, "gemma-") {
		return false
	}
	for _, excluded := range []string{
		"embedding", "-tts", "-live", "live-", "native-audio",
		"image-generation", "-image", "nano-banana", "robotics",
		"imagen", "veo", "lyria", "aqa", "learnlm",
	} {
		if strings.Contains(lower, excluded) {
			return false
		}
	}
	return true
}

type vertexPublisherModelsResponse struct {
	PublisherModels []vertexPublisherModel `json:"publisherModels"`
	NextPageToken   string                 `json:"nextPageToken"`
}

type vertexPublisherModel struct {
	Name             string                     `json:"name"`
	SupportedActions map[string]json.RawMessage `json:"supportedActions"`
}

// discoverVertexPartnerModels queries the Model Garden publisher catalog across
// known serverless partner publishers concurrently and best-effort. A 403/error
// on one publisher is logged at debug level so Gemini discovery never breaks.
func discoverVertexPartnerModels(ctx context.Context, conn VertexConnection, hc *http.Client, catalogBase string) []ModelInfo {
	if hc == nil {
		return nil
	}
	base := strings.TrimRight(strings.TrimSpace(catalogBase), "/")
	if base == "" {
		base = vertexModelGardenCatalogBaseURL
	}

	var (
		mu  sync.Mutex
		out []ModelInfo
	)
	g, gCtx := errgroup.WithContext(ctx)
	g.SetLimit(vertexPartnerDiscoveryConcurrency)

	for _, pub := range vertexPartnerPublishers {
		g.Go(func() error {
			models, err := fetchVertexPublisherModels(gCtx, hc, base, pub)
			if err != nil {
				slog.Debug("vertex partner model discovery skipped",
					"publisher", pub, "project", conn.Project, "err", err)
				return nil
			}
			if len(models) == 0 {
				return nil
			}
			mu.Lock()
			out = append(out, models...)
			mu.Unlock()
			return nil
		})
	}
	_ = g.Wait()
	return out
}

func fetchVertexPublisherModels(ctx context.Context, hc *http.Client, catalogBase, publisher string) ([]ModelInfo, error) {
	u := fmt.Sprintf("%s/v1beta1/publishers/%s/models?pageSize=100", catalogBase, url.PathEscape(publisher))
	reqCtx, cancel := context.WithTimeout(ctx, defaultDiscoveryTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, u, nil)
	if err != nil {
		return nil, fmt.Errorf("create publisher models request: %w", err)
	}
	req.Header.Set("Accept", "application/json")

	resp, err := hc.Do(req)
	if err != nil {
		return nil, mapHTTPTransportError(err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		preview := readBodyPreview(resp.Body, 512)
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(preview))
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxDiscoveryResponseBytes))
	if err != nil {
		return nil, fmt.Errorf("read publisher models: %w", err)
	}
	var payload vertexPublisherModelsResponse
	if err := json.Unmarshal(stripBOM(raw), &payload); err != nil {
		return nil, fmt.Errorf("decode publisher models: %w", err)
	}

	var out []ModelInfo
	seen := make(map[string]bool, len(payload.PublisherModels))
	for _, pm := range payload.PublisherModels {
		leaf := pm.Name[strings.LastIndex(pm.Name, "/")+1:]
		leaf = strings.TrimSpace(leaf)
		if leaf == "" || !isVertexServerlessPartnerChatModel(publisher, leaf, pm.SupportedActions) {
			continue
		}
		canonical := publisher + "/" + leaf
		if seen[canonical] {
			continue
		}
		seen[canonical] = true
		out = append(out, buildVertexPartnerModelInfo(publisher, leaf, canonical))
	}
	return out, nil
}

func isVertexServerlessPartnerChatModel(publisher, leaf string, actions map[string]json.RawMessage) bool {
	lower := strings.ToLower(leaf)
	if !isChatModel(lower) {
		return false
	}
	for _, bad := range []string{
		"-ocr", "ocr-", "self-deploy", "clip-", "qwen-image",
		"faster-r-cnn", "retinanet", "mask-r-cnn", "segment-anything",
		"nllb", "imagebind", "rerank",
	} {
		if strings.Contains(lower, bad) {
			return false
		}
	}
	_, hasDeploy := actions["deploy"]
	_, hasMultiDeploy := actions["multiDeployVertex"]
	_, hasStudio := actions["openGenerationAiStudio"]

	switch publisher {
	case "anthropic":
		return strings.HasPrefix(lower, "claude-") && !hasDeploy && !hasMultiDeploy
	case "mistralai":
		return !hasDeploy && !hasMultiDeploy
	case "xai":
		return strings.HasPrefix(lower, "grok-") && !hasDeploy && !hasMultiDeploy
	default:
		// OpenMaaS publishers (openai, deepseek-ai, meta, zai-org, qwen, etc.):
		// include only serverless MaaS endpoints, never deploy-only weight cards.
		if hasDeploy || hasMultiDeploy {
			return false
		}
		return strings.HasSuffix(lower, "-maas") || hasStudio
	}
}

func buildVertexPartnerModelInfo(publisher, leaf, canonical string) ModelInfo {
	info := ModelInfo{
		ID:           canonical,
		ContextLimit: StaticContextLimit(leaf),
	}
	lower := strings.ToLower(leaf)
	switch publisher {
	case "anthropic":
		if profile, ok := config.ModelReasoningRule(config.WireFormatAnthropic, leaf); ok {
			info.Reasoning = &ModelReasoningInfo{
				SupportedEfforts: append([]string(nil), profile.ValidEfforts...),
				DefaultEffort:    profile.DefaultEffort,
				DefaultEnabled:   true,
				Mandatory:        profile.Mandatory,
			}
		}
		adaptive, enabled, disabled := anthropicThinkingCapabilities(leaf, nil)
		if adaptive {
			info.ThinkingTypes = append(info.ThinkingTypes, "adaptive")
		}
		if enabled {
			info.ThinkingTypes = append(info.ThinkingTypes, "enabled")
		}
		if disabled {
			info.ThinkingTypes = append(info.ThinkingTypes, "disabled")
		}
		switch {
		case strings.Contains(lower, "opus-5"), strings.Contains(lower, "sonnet-5"),
			strings.Contains(lower, "fable-5"), strings.Contains(lower, "mythos"):
			info.MaxOutputTokens = vertexAnthropicOpus5MaxTokens
		case strings.Contains(lower, "4-6"), strings.Contains(lower, "4-7"), strings.Contains(lower, "4-8"):
			info.MaxOutputTokens = vertexAnthropic4xMaxTokens
		}
	default:
		if isKnownPartnerReasoningModel(lower) {
			info.Reasoning = &ModelReasoningInfo{
				SupportedEfforts: []string{"low", "medium", "high"},
				DefaultEnabled:   true,
			}
		}
	}
	return info
}

func isKnownPartnerReasoningModel(lowerLeaf string) bool {
	for _, marker := range []string{
		"gpt-oss", "deepseek-r1", "deepseek-v4", "deepseek-reasoner",
		"grok-4.20-reasoning", "grok-4.6", "grok-4.7",
		"glm-5", "qwq", "qwen3", "qwen4", "kimi-k2", "kimi-k3",
	} {
		if strings.Contains(lowerLeaf, marker) {
			return true
		}
	}
	return false
}

// testVertexPartnerConnection checks credentials, IAM, and model reachability
// for non-Gemini Model Garden partner models without incurring generation cost.
func testVertexPartnerConnection(
	ctx context.Context,
	conn VertexConnection,
	hc *http.Client,
	baseURLOverride string,
	spec config.VertexModelSpec,
) (VertexTestResult, error) {
	testCtx, cancel := context.WithTimeout(ctx, defaultDiscoveryTimeout)
	defer cancel()

	if spec.Backend == config.VertexBackendAnthropic {
		countURL, err := VertexPublisherRawPredictURL(baseURLOverride, conn.Project, conn.Location, "anthropic", "count-tokens", false)
		if err != nil {
			return VertexTestResult{}, err
		}
		payload, _ := json.Marshal(map[string]any{
			"anthropic_version": VertexAnthropicVersion,
			"model":             spec.LeafModel,
			"messages": []map[string]string{
				{"role": "user", "content": "ping"},
			},
		})
		req, err := http.NewRequestWithContext(testCtx, http.MethodPost, countURL, bytes.NewReader(payload))
		if err != nil {
			return VertexTestResult{}, err
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := hc.Do(req)
		if err != nil {
			return VertexTestResult{}, mapHTTPTransportError(err)
		}
		preview := readBodyPreview(resp.Body, 2048)
		_ = resp.Body.Close()
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return VertexTestResult{
				Project:   conn.Project,
				Location:  conn.Location,
				Model:     spec.CanonicalID,
				Source:    conn.Source,
				Principal: conn.Principal,
			}, nil
		}
		return VertexTestResult{}, explainVertexPartnerHTTPError(resp.StatusCode, preview, conn, spec)
	}

	// For OpenMaaS, Mistral, and custom endpoints, validate GCP project/IAM via
	// zero-cost CountTokens on the default Vertex Gemini model so credentials
	// and Vertex AI API enablement are verified without billing generation tokens.
	client, err := conn.NewClient(testCtx)
	if err != nil {
		return VertexTestResult{}, err
	}
	contents := []*genaiContentAlias{newVertexPingContent()}
	if _, err := client.Models.CountTokens(testCtx, config.BuiltInProviders[config.BuiltInGeminiVertex].DefaultModel, contents, nil); err != nil {
		return VertexTestResult{}, explainVertexError(err, conn)
	}
	return VertexTestResult{
		Project:   conn.Project,
		Location:  conn.Location,
		Model:     spec.CanonicalID,
		Source:    conn.Source,
		Principal: conn.Principal,
	}, nil
}

// explainVertexPartnerHTTPError turns common Vertex AI partner HTTP failures
// into actionable fixes (IAM role, API enablement, Model Garden card enablement,
// or regional location guidance).
func explainVertexPartnerHTTPError(statusCode int, bodyPreview string, conn VertexConnection, spec config.VertexModelSpec) error {
	who := conn.Principal
	member := "serviceAccount:" + who
	if who == "" {
		who = "the signed-in account"
		member = "user:YOUR_EMAIL"
	}
	msg := extractHTTPErrorMessage(bodyPreview)
	if msg == "" {
		msg = strings.TrimSpace(bodyPreview)
	}
	lower := strings.ToLower(msg + " " + bodyPreview)

	switch {
	case strings.Contains(lower, "service_disabled") || strings.Contains(lower, "has not been used in project") || strings.Contains(lower, "it is disabled"):
		return fmt.Errorf("the Vertex AI API is not enabled in project %s. Enable it with: gcloud services enable %s --project %s",
			conn.Project, vertexAPIService, conn.Project)
	case statusCode == http.StatusForbidden:
		return fmt.Errorf("%s does not have access to %s on Vertex AI in project %s (%s). Verify %s (%s): gcloud projects add-iam-policy-binding %s --member=%s --role=%s — and confirm the model is enabled in Model Garden (%s): %s",
			who, spec.CanonicalID, conn.Project, conn.Location, VertexRequiredRoleTitle, VertexRequiredRole, conn.Project, member, VertexRequiredRole, vertexModelGardenConsoleURL, msg)
	case statusCode == http.StatusUnauthorized:
		return fmt.Errorf("google rejected the Vertex AI credentials (%s): %s", conn.Source, msg)
	case statusCode == http.StatusNotFound:
		regionHint := "try location 'global', 'us-central1', or 'us-east5'"
		if spec.Backend == config.VertexBackendOpenMaaS {
			regionHint = "many OpenMaaS models serve on regional locations such as 'us-central1' rather than 'global'"
		}
		return fmt.Errorf("model %s not available in project %s, location %s (%s; confirm it is enabled in Model Garden at %s): %s",
			spec.CanonicalID, conn.Project, conn.Location, regionHint, vertexModelGardenConsoleURL, msg)
	default:
		return mapHTTPError(statusCode, bodyPreview)
	}
}
