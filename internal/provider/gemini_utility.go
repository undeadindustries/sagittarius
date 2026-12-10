package provider

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"google.golang.org/genai"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/credentials"
)

// defaultUtilityModel is the web-tool model on the Gemini API when the caller
// names none: cheap and fast.
const defaultUtilityModel = "gemini-2.5-flash"

// vertexUtilityModel is the web-tool model on the Vertex AI fallback. It
// differs from defaultUtilityModel because Vertex projects in the global
// location could not call gemini-2.5-flash when this was verified.
const vertexUtilityModel = "gemini-3.5-flash"

// ErrGeminiRequired is returned when a Gemini-native web tool is invoked but no
// Gemini API key is configured.
var ErrGeminiRequired = errors.New("a Gemini API key is required to use this capability")

// GeminiUtilityClient is a dedicated, non-streaming client for internal web tools
// (google_web_search and web_fetch) that rely on Gemini-native grounding features
// (GoogleSearch and URLContext). It bypasses the main agent loop's Generator and
// constructs its own connection so web tools can use Gemini grounding even when
// the user's active chat provider is OpenRouter or OpenAI.
type GeminiUtilityClient struct {
	client     *genai.Client
	model      string
	enterprise *GeminiEnterpriseGenerator

	// generateContentOverride allows tests to intercept GenerateContent calls.
	generateContentOverride func(ctx context.Context, model string, contents []*genai.Content, config *genai.GenerateContentConfig) (*genai.GenerateContentResponse, error)
}

// NewGeminiUtilityClient constructs a utility client using the globally resolved
// Gemini API key. If no key is found, it returns ErrGeminiRequired. model is the
// target model for utility tasks (e.g. "gemini-3.0-flash").
func NewGeminiUtilityClient(ctx context.Context, model string) (*GeminiUtilityClient, error) {
	apiKey, err := resolveAPIKey(ctx, string(config.BuiltInGeminiAPIKey))
	if err != nil {
		if errors.Is(err, credentials.ErrAPIKeyMissing) {
			return nil, ErrGeminiRequired
		}
		return nil, fmt.Errorf("resolve gemini utility key: %w", err)
	}

	if model == "" {
		model = defaultUtilityModel
	}

	client, err := genai.NewClient(ctx, &genai.ClientConfig{
		Backend: genai.BackendGeminiAPI,
		APIKey:  apiKey,
	})
	if err != nil {
		return nil, fmt.Errorf("create gemini utility client: %w", err)
	}

	return &GeminiUtilityClient{
		client: client,
		model:  model,
	}, nil
}

// NewWebUtilityClient builds the client for the web tools. When the active
// provider is gemini-enterprise (and webGrounding is enabled), it prefers
// Gemini Enterprise (:streamAssist webGroundingSpec) so searches draw from the
// user's seat license rather than billing a configured API key. Otherwise it
// tries Gemini API key, then Vertex AI, then a configured Gemini Enterprise
// provider before returning ErrGeminiRequired.
func NewWebUtilityClient(ctx context.Context, settings *config.Settings, model string) (*GeminiUtilityClient, error) {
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
					if model == "" {
						model = vertexUtilityModel
					}
					return &GeminiUtilityClient{client: gc, model: model}, nil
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

func (c *GeminiUtilityClient) generateContent(ctx context.Context, model string, contents []*genai.Content, cfg *genai.GenerateContentConfig) (*genai.GenerateContentResponse, error) {
	if c.generateContentOverride != nil {
		return c.generateContentOverride(ctx, model, contents, cfg)
	}
	return c.client.Models.GenerateContent(ctx, model, contents, cfg)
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
	resp, err := c.generateContent(ctx, c.model, []*genai.Content{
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
	resp, err := c.generateContent(ctx, c.model, []*genai.Content{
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
	resp, err := c.generateContent(ctx, c.model, []*genai.Content{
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
