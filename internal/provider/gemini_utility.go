package provider

import (
	"context"
	"errors"
	"fmt"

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
	client *genai.Client
	model  string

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

// NewWebUtilityClient builds the client for the web tools. A Gemini API key
// wins when configured; otherwise a configured Vertex AI provider is used, so
// a Google Cloud-only setup still gets google_web_search and model-assisted
// web_fetch. It returns ErrGeminiRequired when neither is available.
func NewWebUtilityClient(ctx context.Context, settings *config.Settings, model string) (*GeminiUtilityClient, error) {
	client, err := NewGeminiUtilityClient(ctx, model)
	if !errors.Is(err, ErrGeminiRequired) {
		return client, err
	}
	vertexID := string(config.BuiltInGeminiVertex)
	if settings.ProviderInstance(vertexID) == nil {
		return nil, err
	}
	endpoint, epErr := ResolveEndpointForProvider(settings, vertexID)
	if epErr != nil {
		return nil, fmt.Errorf("%w (Vertex AI fallback: %v)", ErrGeminiRequired, epErr)
	}
	conn, cErr := ResolveVertexConnection(ctx, endpoint.Vertex)
	if cErr != nil {
		return nil, fmt.Errorf("%w (Vertex AI fallback: %v)", ErrGeminiRequired, cErr)
	}
	gc, cErr := conn.NewClient(ctx)
	if cErr != nil {
		return nil, fmt.Errorf("%w (Vertex AI fallback: %v)", ErrGeminiRequired, cErr)
	}
	if model == "" {
		model = vertexUtilityModel
	}
	return &GeminiUtilityClient{client: gc, model: model}, nil
}

func (c *GeminiUtilityClient) generateContent(ctx context.Context, model string, contents []*genai.Content, cfg *genai.GenerateContentConfig) (*genai.GenerateContentResponse, error) {
	if c.generateContentOverride != nil {
		return c.generateContentOverride(ctx, model, contents, cfg)
	}
	return c.client.Models.GenerateContent(ctx, model, contents, cfg)
}

// Search calls GenerateContent with the GoogleSearch tool enabled and returns the
// synthesized response plus its grounding metadata (citations).
func (c *GeminiUtilityClient) Search(ctx context.Context, query string) (string, *genai.GroundingMetadata, error) {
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
