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
		res, err := w.tryGeminiSearch(ctx, query)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			return map[string]interface{}{
				"results": fmt.Sprintf("Error performing web search: %v", err),
			}, nil
		}
		return res, nil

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
		res, err := w.tryDDGSearch(ctx, query)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			return map[string]interface{}{
				"results": fmt.Sprintf("Error performing web search: %v", err),
			}, nil
		}
		return res, nil

	default:
		// Auto cascade: Gemini -> Brave -> DuckDuckGo. A failing upstream
		// backend logs its error and falls through to the next tier so a
		// retired model or transient API failure never blocks Brave or DDG.
		var geminiErr error
		if w.hasGeminiSearch() {
			if res, err := w.tryGeminiSearch(ctx, query); err == nil {
				return res, nil
			} else {
				if ctxErr := ctx.Err(); ctxErr != nil {
					return nil, ctxErr
				}
				geminiErr = err
				slog.Warn("web search: gemini backend failed in auto mode, falling back", "error", err)
			}
		}
		var braveErr error
		if res, err := w.runBraveSearch(ctx, query); err == nil {
			return res, nil
		} else {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			braveErr = err
			slog.Debug("web search: brave backend unavailable, falling back to duckduckgo", "error", err)
		}
		res, ddgErr := w.tryDDGSearch(ctx, query)
		if ddgErr != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			var parts []string
			if geminiErr != nil {
				parts = append(parts, fmt.Sprintf("gemini: %v", geminiErr))
			}
			if braveErr != nil {
				parts = append(parts, fmt.Sprintf("brave: %v", braveErr))
			}
			parts = append(parts, fmt.Sprintf("duckduckgo: %v", ddgErr))
			return map[string]interface{}{
				"results": fmt.Sprintf("Error performing web search (%s)", strings.Join(parts, "; ")),
			}, nil
		}
		return res, nil
	}
}

func (w *webSearchTool) hasGeminiSearch() bool {
	return w.geminiSearchFn != nil || w.utilityClient != nil
}

func (w *webSearchTool) tryGeminiSearch(ctx context.Context, query string) (map[string]interface{}, error) {
	if w.geminiSearchFn != nil {
		formatted, err := w.geminiSearchFn(ctx, query)
		if err != nil {
			return nil, err
		}
		return map[string]interface{}{"results": formatted}, nil
	}
	text, meta, err := w.utilityClient.Search(ctx, query)
	if err != nil {
		return nil, err
	}
	return map[string]interface{}{
		"results": web.FormatSearchResult(query, text, meta),
	}, nil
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

func (w *webSearchTool) tryDDGSearch(ctx context.Context, query string) (map[string]interface{}, error) {
	searchFn := web.SearchDuckDuckGo
	if w.ddgSearchFn != nil {
		searchFn = w.ddgSearchFn
	}
	hits, err := searchFn(ctx, query)
	if err != nil {
		return nil, err
	}
	return map[string]interface{}{
		"results": web.FormatOrganicResults(query, "DuckDuckGo", hits),
	}, nil
}
