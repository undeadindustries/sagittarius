package tools

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/credentials"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/web"
)

// newGoogleWebSearchTool implements the google_web_search tool. Under
// config.WebSearchBackendAuto (or empty) it cascades: Gemini native grounding
// first, then the Brave Search API when a key is configured, falling back to
// DuckDuckGo HTML search. An explicit backend forces that backend only.
func newGoogleWebSearchTool(client *provider.GeminiUtilityClient, backend config.WebSearchBackend) *webSearchTool {
	if !config.IsValidWebSearchBackend(string(backend)) {
		backend = config.WebSearchBackendAuto
	} else {
		backend = config.WebSearchBackend(strings.ToLower(strings.TrimSpace(string(backend))))
	}
	return &webSearchTool{
		utilityClient: client,
		searchBackend: backend,
	}
}

type webSearchTool struct {
	utilityClient *provider.GeminiUtilityClient
	searchBackend config.WebSearchBackend

	// Test seams (nil uses production implementations).
	geminiSearchFn func(context.Context, string) (string, error)
	braveKeyFn     func(context.Context) (string, error)
	braveSearchFn  func(context.Context, string, string) ([]web.SearchResult, error)
	ddgSearchFn    func(context.Context, string) ([]web.SearchResult, error)
}

func (w *webSearchTool) Name() string {
	return GoogleWebSearchToolName
}

func (w *webSearchTool) Description() string {
	return "Search the web for up-to-date information on any topic."
}

func (w *webSearchTool) RequiresConfirmation() bool {
	return false // read-only
}

func (w *webSearchTool) Declaration() provider.ToolDeclaration {
	return provider.ToolDeclaration{
		Name:        w.Name(),
		Description: w.Description(),
		Parameters: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				ParamQuery: map[string]interface{}{
					"type":        "string",
					"description": "The search query. Be specific to get the best results.",
				},
			},
			"required": []string{ParamQuery},
		},
	}
}

// resolveBraveAPIKey reads BRAVE_API_KEY, then the secure store written by
// /settings. A lookup failure is reported so the caller can log it before
// falling through to the key-free backend.
func resolveBraveAPIKey(ctx context.Context) (string, error) {
	return credentials.ResolveBraveAPIKey(ctx)
}

func (w *webSearchTool) Execute(ctx context.Context, args map[string]interface{}) (map[string]interface{}, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	query, ok := args[ParamQuery].(string)
	if !ok || strings.TrimSpace(query) == "" {
		return nil, fmt.Errorf("%s requires a non-empty string parameter %q", w.Name(), ParamQuery)
	}
	query = strings.TrimSpace(query)

	backend := w.searchBackend
	if backend == "" {
		backend = config.WebSearchBackendAuto
	}

	switch backend {
	case config.WebSearchBackendGemini:
		if !w.hasGeminiSearch() {
			return map[string]interface{}{
				"results": "Error performing web search: gemini backend selected (sagittarius.web.searchBackend=gemini), but Gemini grounding is unavailable (configure a Gemini API key, Vertex AI, or Gemini Enterprise with webGrounding)",
			}, nil
		}
		return w.runGeminiSearch(ctx, query), nil

	case config.WebSearchBackendBrave:
		res, err := w.runBraveSearch(ctx, query)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			return map[string]interface{}{
				"results": fmt.Sprintf("Error performing web search: %v", err),
			}, nil
		}
		return res, nil

	case config.WebSearchBackendDuckDuckGo:
		res := w.runDDGSearch(ctx, query)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return res, nil

	default:
		// Auto cascade: Gemini -> Brave -> DuckDuckGo.
		if w.hasGeminiSearch() {
			res := w.runGeminiSearch(ctx, query)
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			return res, nil
		}
		if res, err := w.runBraveSearch(ctx, query); err == nil {
			return res, nil
		} else {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			slog.Debug("web search: brave backend unavailable, falling back to duckduckgo", "error", err)
		}
		res := w.runDDGSearch(ctx, query)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return res, nil
	}
}

func (w *webSearchTool) hasGeminiSearch() bool {
	return w.geminiSearchFn != nil || w.utilityClient != nil
}

func (w *webSearchTool) runGeminiSearch(ctx context.Context, query string) map[string]interface{} {
	if w.geminiSearchFn != nil {
		formatted, err := w.geminiSearchFn(ctx, query)
		if err != nil {
			return map[string]interface{}{
				"results": fmt.Sprintf("Error performing web search: %v", err),
			}
		}
		return map[string]interface{}{"results": formatted}
	}
	text, meta, err := w.utilityClient.Search(ctx, query)
	if err != nil {
		return map[string]interface{}{
			"results": fmt.Sprintf("Error performing web search: %v", err),
		}
	}
	return map[string]interface{}{
		"results": web.FormatSearchResult(query, text, meta),
	}
}

func (w *webSearchTool) runBraveSearch(ctx context.Context, query string) (map[string]interface{}, error) {
	keyFn := resolveBraveAPIKey
	if w.braveKeyFn != nil {
		keyFn = w.braveKeyFn
	}
	braveKey, err := keyFn(ctx)
	if err != nil {
		slog.Debug("web search: brave key lookup failed", "error", err)
		return nil, fmt.Errorf("brave search API key lookup failed: %w", err)
	}
	if strings.TrimSpace(braveKey) == "" {
		return nil, fmt.Errorf("brave search selected (sagittarius.web.searchBackend=brave), but no Brave API key is configured (set BRAVE_API_KEY or store it via /settings)")
	}
	searchFn := web.SearchBrave
	if w.braveSearchFn != nil {
		searchFn = w.braveSearchFn
	}
	hits, err := searchFn(ctx, query, braveKey)
	if err != nil {
		return nil, err
	}
	return map[string]interface{}{
		"results": web.FormatOrganicResults(query, "Brave Search", hits),
	}, nil
}

func (w *webSearchTool) runDDGSearch(ctx context.Context, query string) map[string]interface{} {
	searchFn := web.SearchDuckDuckGo
	if w.ddgSearchFn != nil {
		searchFn = w.ddgSearchFn
	}
	hits, err := searchFn(ctx, query)
	if err != nil {
		return map[string]interface{}{
			"results": fmt.Sprintf("Error performing web search: %v", err),
		}
	}
	return map[string]interface{}{
		"results": web.FormatOrganicResults(query, "DuckDuckGo", hits),
	}
}
