package provider

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"

	"google.golang.org/genai"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/credentials"
)

// defaultUtilityFallbackModels lists current-generation cheap Gemini models
// tried in order only when live model discovery fails (e.g. a proxy blocking
// /v1beta/models) and the user did not pin sagittarius.web.utilityModel.
var defaultUtilityFallbackModels = []string{
	"gemini-3.5-flash-lite",
	"gemini-3.5-flash",
	"gemini-4-helium",
}

// maxUtilityModelAttempts caps how many distinct candidate models a single
// unpinned utility call will try on 404 or unsupported-tool errors.
const maxUtilityModelAttempts = 3

type utilityCapability uint8

const (
	utilityCapSearch utilityCapability = iota
	utilityCapFetch
	utilityCapSummarize
)

// ErrGeminiRequired is returned when a Gemini-native web tool is invoked but no
// Gemini API key is configured.
var ErrGeminiRequired = errors.New("a Gemini API key is required to use this capability")

// GeminiUtilityClient is a dedicated, non-streaming client for internal web tools
// (google_web_search and web_fetch) that rely on Gemini-native grounding features
// (GoogleSearch and URLContext). It bypasses the main agent loop's Generator and
// constructs its own connection so web tools can use Gemini grounding even when
// the user's active chat provider is OpenRouter or OpenAI.
//
// When no explicit model is pinned via sagittarius.web.utilityModel, the client
// lazily discovers available Gemini models on the first web call, ranks them
// from cheapest to most expensive (flash-lite -> flash/helium -> hydrogen ->
// neon/pro -> carbon/argon), and automatically steps to the next candidate on
// HTTP 404 or unsupported-tool errors.
type GeminiUtilityClient struct {
	client     *genai.Client
	model      string // pinned model when explicitly configured (empty = auto-discover cheapest)
	enterprise *GeminiEnterpriseGenerator

	providerID string
	apiKey     string
	vertex     *VertexEndpoint

	mu             sync.Mutex
	resolvedModels map[utilityCapability]string
	candidates     []string

	// Test seams (nil uses production implementations).
	discoverModelsOverride  func(ctx context.Context) []ModelInfo
	generateContentOverride func(ctx context.Context, model string, contents []*genai.Content, config *genai.GenerateContentConfig) (*genai.GenerateContentResponse, error)
}

// NewGeminiUtilityClient constructs a utility client using the globally resolved
// Gemini API key. If no key is found, it returns ErrGeminiRequired. An empty
// model leaves selection dynamic so the cheapest available Gemini model is
// discovered lazily on the first web tool call.
func NewGeminiUtilityClient(ctx context.Context, model string) (*GeminiUtilityClient, error) {
	apiKey, err := resolveAPIKey(ctx, string(config.BuiltInGeminiAPIKey))
	if err != nil {
		if errors.Is(err, credentials.ErrAPIKeyMissing) {
			return nil, ErrGeminiRequired
		}
		return nil, fmt.Errorf("resolve gemini utility key: %w", err)
	}

	client, err := genai.NewClient(ctx, &genai.ClientConfig{
		Backend: genai.BackendGeminiAPI,
		APIKey:  apiKey,
	})
	if err != nil {
		return nil, fmt.Errorf("create gemini utility client: %w", err)
	}

	return &GeminiUtilityClient{
		client:     client,
		model:      strings.TrimSpace(model),
		providerID: string(config.BuiltInGeminiAPIKey),
		apiKey:     apiKey,
	}, nil
}

// NewWebUtilityClient builds the client for the web tools. When the active
// provider is gemini-enterprise (and webGrounding is enabled), it prefers
// Gemini Enterprise (:streamAssist webGroundingSpec) so searches draw from the
// user's seat license rather than billing a configured API key. Otherwise it
// tries Gemini API key, then Vertex AI, then a configured Gemini Enterprise
// provider before returning ErrGeminiRequired.
func NewWebUtilityClient(ctx context.Context, settings *config.Settings, model string) (*GeminiUtilityClient, error) {
	model = strings.TrimSpace(model)
	activeEnterprise := settings != nil && settings.Providers != nil &&
		config.NormalizeProviderID(settings.Providers.Active) == string(config.BuiltInGeminiEnterprise)
	if activeEnterprise {
		if entClient, entErr := newEnterpriseWebUtilityClient(ctx, settings); entErr == nil {
			return entClient, nil
		}
	}

	client, err := NewGeminiUtilityClient(ctx, model)
	if !errors.Is(err, ErrGeminiRequired) {
		return client, err
	}
	vertexID := string(config.BuiltInGeminiVertex)
	if settings != nil && settings.ProviderInstance(vertexID) != nil {
		endpoint, epErr := ResolveEndpointForProvider(settings, vertexID)
		if epErr == nil {
			if conn, cErr := ResolveVertexConnection(ctx, endpoint.Vertex); cErr == nil {
				if gc, gErr := conn.NewClient(ctx); gErr == nil {
					return &GeminiUtilityClient{
						client:     gc,
						model:      model,
						providerID: vertexID,
						vertex:     endpoint.Vertex,
					}, nil
				}
			}
		}
	}
	if !activeEnterprise {
		if entClient, entErr := newEnterpriseWebUtilityClient(ctx, settings); entErr == nil {
			return entClient, nil
		}
	}
	return nil, err
}

func newEnterpriseWebUtilityClient(ctx context.Context, settings *config.Settings) (*GeminiUtilityClient, error) {
	if settings == nil {
		return nil, ErrGeminiRequired
	}
	entID := string(config.BuiltInGeminiEnterprise)
	inst := settings.ProviderInstance(entID)
	if !isGeminiEnterpriseConfigured(inst) {
		return nil, ErrGeminiRequired
	}
	endpoint, err := ResolveEndpointForProvider(settings, entID)
	if err != nil {
		return nil, err
	}
	if !ResolveEnterpriseWebGrounding(endpoint.Enterprise) {
		return nil, ErrGeminiRequired
	}
	conn, err := ResolveGeminiEnterpriseConnection(ctx, endpoint.Enterprise)
	if err != nil {
		return nil, err
	}
	gen, err := NewGeminiEnterpriseGenerator(ctx, GeminiEnterpriseConfig{
		Connection:   conn,
		Model:        endpoint.Model,
		Timeout:      endpoint.Timeout,
		ToolsEnabled: false,
		WebGrounding: true,
		ProviderID:   entID,
	})
	if err != nil {
		return nil, err
	}
	return &GeminiUtilityClient{enterprise: gen, model: endpoint.Model}, nil
}

// RankGeminiUtilityModels filters models to grounding-eligible Gemini chat
// models and orders them from cheapest to most expensive:
//
//	flash-lite -> flash / helium -> hydrogen -> neon / pro -> carbon / argon -> other gemini-*
//
// Within the same cost tier, stable canonical aliases rank ahead of dated
// snapshots and -preview/-exp variants, and newer version numbers rank ahead
// of older ones (e.g. gemini-3.5-flash-lite before gemini-3.1-flash-lite).
func RankGeminiUtilityModels(models []ModelInfo) []string {
	type rankedModel struct {
		id        string
		tier      int
		stability int
		major     int
		minor     int
	}

	seen := make(map[string]struct{}, len(models))
	ranked := make([]rankedModel, 0, len(models))
	for _, m := range models {
		id := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(m.ID), "models/"))
		if id == "" {
			continue
		}
		lower := strings.ToLower(id)
		if _, dup := seen[lower]; dup {
			continue
		}
		tier, ok := geminiUtilityCostTier(lower)
		if !ok {
			continue
		}
		seen[lower] = struct{}{}
		major, minor := parseGeminiVersionTuple(lower)
		ranked = append(ranked, rankedModel{
			id:        id,
			tier:      tier,
			stability: geminiStabilityRank(lower),
			major:     major,
			minor:     minor,
		})
	}

	slices.SortFunc(ranked, func(a, b rankedModel) int {
		if a.tier != b.tier {
			return a.tier - b.tier
		}
		if a.stability != b.stability {
			return a.stability - b.stability
		}
		if a.major != b.major {
			return b.major - a.major
		}
		if a.minor != b.minor {
			return b.minor - a.minor
		}
		return strings.Compare(a.id, b.id)
	})

	out := make([]string, len(ranked))
	for i, r := range ranked {
		out[i] = r.id
	}
	return out
}

func isGeminiUtilityEligible(lower string) bool {
	if !strings.HasPrefix(lower, "gemini-") {
		return false
	}
	for _, excluded := range []string{
		"embedding", "-tts", "-live", "live-", "native-audio",
		"image-generation", "-image", "nano-banana", "robotics",
		"computer-use", "deep-research", "customtools",
		"imagen", "veo", "lyria", "aqa", "learnlm",
	} {
		if strings.Contains(lower, excluded) {
			return false
		}
	}
	return true
}

func geminiUtilityCostTier(lower string) (int, bool) {
	if !isGeminiUtilityEligible(lower) {
		return 0, false
	}
	switch {
	case strings.Contains(lower, "flash-lite"):
		return 0, true
	case strings.Contains(lower, "flash") || strings.Contains(lower, "helium"):
		return 1, true
	case strings.Contains(lower, "hydrogen"):
		return 2, true
	case strings.Contains(lower, "neon") || strings.Contains(lower, "-pro"):
		return 3, true
	case strings.Contains(lower, "carbon") || strings.Contains(lower, "argon"):
		return 4, true
	default:
		return 5, true
	}
}

func geminiStabilityRank(lower string) int {
	if strings.Contains(lower, "-preview") || strings.Contains(lower, "-exp") || strings.Contains(lower, "-experimental") {
		return 2
	}
	if strings.HasSuffix(lower, "-latest") {
		return 1
	}
	if idx := strings.LastIndex(lower, "-"); idx > 0 {
		tail := lower[idx+1:]
		if len(tail) >= 3 && allASCIIDigits(tail) {
			return 1
		}
	}
	return 0
}

func allASCIIDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return len(s) > 0
}

func parseGeminiVersionTuple(lower string) (int, int) {
	rest := strings.TrimPrefix(lower, "gemini-")
	if rest == lower {
		return 0, 0
	}
	// Extract leading digits and optional ".digits" (e.g. "3.5-flash-lite" -> 3, 5).
	end := 0
	for end < len(rest) && ((rest[end] >= '0' && rest[end] <= '9') || rest[end] == '.') {
		end++
	}
	verStr := strings.Trim(rest[:end], ".")
	if verStr == "" {
		return 0, 0
	}
	majStr, minStr, hasDot := strings.Cut(verStr, ".")
	maj, err := strconv.Atoi(majStr)
	if err != nil {
		return 0, 0
	}
	if !hasDot {
		return maj, 0
	}
	// Take only the first minor segment if more dots exist.
	if dot := strings.IndexByte(minStr, '.'); dot >= 0 {
		minStr = minStr[:dot]
	}
	minor, _ := strconv.Atoi(minStr)
	return maj, minor
}

func isUtilityModelNotFoundErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrModelNotFound) {
		return true
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "error 404") ||
		strings.Contains(lower, "http 404") ||
		strings.Contains(lower, "status 404") ||
		strings.Contains(lower, "not_found") ||
		strings.Contains(lower, "is not found") ||
		strings.Contains(lower, "no longer available")
}

func isUtilityModelUnsupportedToolErr(err error) bool {
	if err == nil {
		return false
	}
	lower := strings.ToLower(err.Error())
	hasUnsupported := strings.Contains(lower, "not supported") ||
		strings.Contains(lower, "unsupported") ||
		strings.Contains(lower, "invalid_argument")
	if !hasUnsupported {
		return false
	}
	return strings.Contains(lower, "google_search") ||
		strings.Contains(lower, "google search") ||
		strings.Contains(lower, "search grounding") ||
		strings.Contains(lower, "url_context") ||
		strings.Contains(lower, "url context") ||
		strings.Contains(lower, "tool use") ||
		strings.Contains(lower, "grounding")
}

func isUtilityModelFallbackErr(err error) bool {
	return isUtilityModelNotFoundErr(err) || isUtilityModelUnsupportedToolErr(err)
}

func (c *GeminiUtilityClient) discoverCandidates(ctx context.Context, forceRefresh bool) []string {
	if !forceRefresh {
		c.mu.Lock()
		if len(c.candidates) > 0 {
			cached := slices.Clone(c.candidates)
			c.mu.Unlock()
			return cached
		}
		c.mu.Unlock()
	}

	var discovered []ModelInfo
	if c.discoverModelsOverride != nil {
		discovered = c.discoverModelsOverride(ctx)
	} else {
		if forceRefresh && c.providerID != "" {
			InvalidateCatalogCache(c.providerID)
		}
		ep := EndpointConfig{
			WireFormat: config.WireFormatGemini,
			ProviderID: c.providerID,
			Vertex:     c.vertex,
		}
		if models, ok := ListDiscoveredModels(ctx, ep, c.apiKey); ok {
			discovered = models
		}
	}

	ranked := RankGeminiUtilityModels(discovered)
	if len(ranked) == 0 {
		ranked = slices.Clone(defaultUtilityFallbackModels)
	}

	c.mu.Lock()
	c.candidates = slices.Clone(ranked)
	c.mu.Unlock()
	return ranked
}

func (c *GeminiUtilityClient) cachedResolvedModel(capKind utilityCapability) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.resolvedModels == nil {
		return ""
	}
	return c.resolvedModels[capKind]
}

func (c *GeminiUtilityClient) setResolvedModel(capKind utilityCapability, model string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.resolvedModels == nil {
		c.resolvedModels = make(map[utilityCapability]string, 3)
	}
	c.resolvedModels[capKind] = model
}

func (c *GeminiUtilityClient) clearResolvedModel(capKind utilityCapability) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.resolvedModels, capKind)
}

func (c *GeminiUtilityClient) generateContent(ctx context.Context, model string, contents []*genai.Content, cfg *genai.GenerateContentConfig) (*genai.GenerateContentResponse, error) {
	if c.generateContentOverride != nil {
		return c.generateContentOverride(ctx, model, contents, cfg)
	}
	return c.client.Models.GenerateContent(ctx, model, contents, cfg)
}

func (c *GeminiUtilityClient) generateWithFallback(
	ctx context.Context,
	capKind utilityCapability,
	contents []*genai.Content,
	cfg *genai.GenerateContentConfig,
) (*genai.GenerateContentResponse, error) {
	if pinned := strings.TrimSpace(c.model); pinned != "" {
		return c.generateContent(ctx, pinned, contents, cfg)
	}

	tried := make(map[string]struct{}, maxUtilityModelAttempts)
	var lastErr error
	attempts := 0

	if cached := c.cachedResolvedModel(capKind); cached != "" {
		resp, err := c.generateContent(ctx, cached, contents, cfg)
		if err == nil {
			return resp, nil
		}
		if ctx.Err() != nil || !isUtilityModelFallbackErr(err) {
			return nil, err
		}
		c.clearResolvedModel(capKind)
		tried[cached] = struct{}{}
		lastErr = err
		attempts++
	}

	refreshed := false
	candidates := c.discoverCandidates(ctx, false)
	for attempts < maxUtilityModelAttempts {
		nextModel := ""
		for _, cand := range candidates {
			if _, seen := tried[cand]; !seen {
				nextModel = cand
				break
			}
		}
		if nextModel == "" {
			if !refreshed {
				refreshed = true
				candidates = c.discoverCandidates(ctx, true)
				continue
			}
			break
		}

		tried[nextModel] = struct{}{}
		attempts++
		resp, err := c.generateContent(ctx, nextModel, contents, cfg)
		if err == nil {
			c.setResolvedModel(capKind, nextModel)
			return resp, nil
		}
		lastErr = err
		if ctx.Err() != nil || !isUtilityModelFallbackErr(err) {
			return nil, err
		}
		slog.Debug("gemini utility: candidate model failed, trying next",
			"model", nextModel, "error", err)
		if isUtilityModelNotFoundErr(err) && !refreshed {
			refreshed = true
			candidates = c.discoverCandidates(ctx, true)
		}
	}

	if lastErr != nil {
		return nil, lastErr
	}
	return nil, errors.New("no eligible Gemini utility model available")
}

// Search calls GenerateContent with the GoogleSearch tool enabled (or
// Discovery Engine :streamAssist webGroundingSpec when backed by
// gemini-enterprise) and returns the synthesized response plus citations.
func (c *GeminiUtilityClient) Search(ctx context.Context, query string) (string, *genai.GroundingMetadata, error) {
	if c.enterprise != nil {
		text, err := collectEnterpriseOneShotText(ctx, c.enterprise, query)
		if err != nil {
			return "", nil, fmt.Errorf("gemini enterprise web search: %w", err)
		}
		return text, nil, nil
	}
	cfg := &genai.GenerateContentConfig{
		Tools: []*genai.Tool{{GoogleSearch: &genai.GoogleSearch{}}},
	}
	resp, err := c.generateWithFallback(ctx, utilityCapSearch, []*genai.Content{
		genai.NewContentFromText(query, genai.RoleUser),
	}, cfg)
	if err != nil {
		return "", nil, fmt.Errorf("gemini utility search: %w", err)
	}
	if len(resp.Candidates) == 0 {
		return "", nil, nil
	}
	return resp.Text(), resp.Candidates[0].GroundingMetadata, nil
}

// FetchURLContext calls GenerateContent with the URLContext tool enabled, allowing
// Gemini to fetch and summarize authorized URLs embedded in the prompt.
func (c *GeminiUtilityClient) FetchURLContext(ctx context.Context, prompt string) (string, *genai.GroundingMetadata, error) {
	if c.client == nil && c.generateContentOverride == nil {
		return "", nil, ErrGeminiRequired
	}
	cfg := &genai.GenerateContentConfig{
		Tools: []*genai.Tool{{URLContext: &genai.URLContext{}}},
	}
	resp, err := c.generateWithFallback(ctx, utilityCapFetch, []*genai.Content{
		genai.NewContentFromText(prompt, genai.RoleUser),
	}, cfg)
	if err != nil {
		return "", nil, fmt.Errorf("gemini utility fetch: %w", err)
	}
	if len(resp.Candidates) == 0 {
		return "", nil, nil
	}
	return resp.Text(), resp.Candidates[0].GroundingMetadata, nil
}

// Summarize is a pure LLM call used by the HTTP fallback fetch path to summarize
// extracted HTML text.
func (c *GeminiUtilityClient) Summarize(ctx context.Context, prompt string) (string, error) {
	if c.enterprise != nil && c.client == nil && c.generateContentOverride == nil {
		text, err := collectEnterpriseOneShotText(ctx, c.enterprise, prompt)
		if err != nil {
			return "", fmt.Errorf("gemini enterprise summarize: %w", err)
		}
		return text, nil
	}
	cfg := &genai.GenerateContentConfig{}
	resp, err := c.generateWithFallback(ctx, utilityCapSummarize, []*genai.Content{
		genai.NewContentFromText(prompt, genai.RoleUser),
	}, cfg)
	if err != nil {
		return "", fmt.Errorf("gemini utility summarize: %w", err)
	}
	if len(resp.Candidates) == 0 {
		return "", nil
	}
	return resp.Text(), nil
}

func collectEnterpriseOneShotText(ctx context.Context, gen *GeminiEnterpriseGenerator, prompt string) (string, error) {
	ch, err := gen.GenerateContentStream(ctx, &GenerateRequest{
		Messages: []Message{{Role: RoleUser, Parts: []Part{{Text: prompt}}}},
		OneShot:  true,
	})
	if err != nil {
		return "", err
	}
	var out strings.Builder
	for sr := range ch {
		if sr.Error != nil {
			return "", sr.Error
		}
		out.WriteString(sr.TextDelta)
	}
	return out.String(), nil
}
