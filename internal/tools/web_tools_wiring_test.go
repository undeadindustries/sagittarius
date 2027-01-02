package tools

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/web"
)

// TestWebDefaultFetchBudgetsAgree pins the settings-level default against the
// internal/web fallback. internal/web is a stdlib-only leaf and cannot import
// config, so nothing but this assertion keeps the two literals from drifting.
func TestWebDefaultFetchBudgetsAgree(t *testing.T) {
	if web.DefaultMaxBytes != config.DefaultMaxFetchBytes {
		t.Fatalf("web.DefaultMaxBytes = %d, config.DefaultMaxFetchBytes = %d; keep them equal",
			web.DefaultMaxBytes, config.DefaultMaxFetchBytes)
	}
}

// TestNewWebFetchToolNormalizesBudget guards the regression where the catalog
// passed maxFetchBytes=0, capping every HTTP fallback fetch at zero bytes.
func TestNewWebFetchToolNormalizesBudget(t *testing.T) {
	for _, tc := range []struct {
		name       string
		directMode bool
		maxBytes   int
		wantBudget int
	}{
		{name: "zero becomes the default", maxBytes: 0, wantBudget: config.DefaultMaxFetchBytes},
		{name: "negative becomes the default", maxBytes: -5, wantBudget: config.DefaultMaxFetchBytes},
		{name: "explicit budget is preserved", maxBytes: 1234, wantBudget: 1234},
		{
			name:       "zero in direct mode becomes the experimental default",
			directMode: true,
			maxBytes:   0,
			wantBudget: config.DefaultMaxExperimentalFetchBytes,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tool := newWebFetchTool(nil, tc.directMode, tc.maxBytes)
			if tool.maxFetchBytes != tc.wantBudget {
				t.Errorf("maxFetchBytes = %d; want %d", tool.maxFetchBytes, tc.wantBudget)
			}
		})
	}
}

// TestWebSearchRegistersWithoutClient asserts google_web_search registers
// even without a Gemini client, because it cascades to Brave and DuckDuckGo.
func TestWebSearchRegistersWithoutClient(t *testing.T) {
	ws := newTestWorkspace(t)
	reg := NewBuiltinRegistry(ws, WithWebTools(true, true, nil, false, 0))

	if _, ok := reg.Lookup(GoogleWebSearchToolName); !ok {
		t.Errorf("%s should register even without a Gemini utility client", GoogleWebSearchToolName)
	}
	if _, ok := reg.Lookup(WebFetchToolName); !ok {
		t.Errorf("%s should register: its Go HTTP fallback needs no key", WebFetchToolName)
	}
}

// TestWebSearchTool_Execute_Validation guards against empty or invalid queries.
func TestWebSearchTool_Execute_Validation(t *testing.T) {
	tool := newGoogleWebSearchTool(nil, config.WebSearchBackendAuto)

	if _, err := tool.Execute(context.Background(), map[string]interface{}{}); err == nil {
		t.Error("expected error for missing query")
	}
	if _, err := tool.Execute(context.Background(), map[string]interface{}{ParamQuery: ""}); err == nil {
		t.Error("expected error for empty query")
	}
}

// TestWebSearchTool_Execute_BraveFallback tests that a failing Brave key falls through to DDG.
func TestWebSearchTool_Execute_BraveFallback(t *testing.T) {
	tool := newGoogleWebSearchTool(nil, config.WebSearchBackendAuto)
	tool.braveKeyFn = func(context.Context) (string, error) { return "test-key", nil }
	tool.braveSearchFn = func(context.Context, string, string) ([]web.SearchResult, error) {
		return nil, errors.New("brave offline")
	}
	tool.ddgSearchFn = func(context.Context, string) ([]web.SearchResult, error) {
		return []web.SearchResult{{Title: "DDG Hit", URL: "https://example.com"}}, nil
	}

	res, err := tool.Execute(context.Background(), map[string]interface{}{ParamQuery: "golang testing"})
	if err != nil {
		t.Fatalf("Execute returned unexpected fatal error: %v", err)
	}
	resultsStr, _ := res["results"].(string)
	if !strings.Contains(resultsStr, "DuckDuckGo") || !strings.Contains(resultsStr, "DDG Hit") {
		t.Errorf("expected DuckDuckGo fallback results, got %#v", res)
	}
}

func TestWebSearchTool_BackendSelection(t *testing.T) {
	t.Parallel()

	t.Run("auto prefers gemini when available", func(t *testing.T) {
		t.Parallel()
		tool := newGoogleWebSearchTool(nil, config.WebSearchBackendAuto)
		tool.geminiSearchFn = func(_ context.Context, q string) (string, error) {
			return "gemini:" + q, nil
		}
		tool.braveKeyFn = func(context.Context) (string, error) {
			t.Fatal("brave should not run when gemini succeeds in auto mode")
			return "", nil
		}
		res, err := tool.Execute(context.Background(), map[string]interface{}{ParamQuery: "go"})
		if err != nil || res["results"] != "gemini:go" {
			t.Fatalf("got (%#v, %v), want gemini:go", res, err)
		}
	})

	t.Run("brave bypasses gemini and does not fall back to ddg", func(t *testing.T) {
		t.Parallel()
		tool := newGoogleWebSearchTool(nil, config.WebSearchBackendBrave)
		tool.geminiSearchFn = func(context.Context, string) (string, error) {
			t.Fatal("gemini must not be called when backend=brave")
			return "", nil
		}
		tool.ddgSearchFn = func(context.Context, string) ([]web.SearchResult, error) {
			t.Fatal("ddg must not be called when backend=brave")
			return nil, nil
		}
		tool.braveKeyFn = func(context.Context) (string, error) { return "", nil }

		res, err := tool.Execute(context.Background(), map[string]interface{}{ParamQuery: "go"})
		if err != nil {
			t.Fatalf("unexpected fatal err: %v", err)
		}
		got, _ := res["results"].(string)
		if !strings.Contains(got, "no Brave API key") {
			t.Fatalf("expected explicit brave key error, got %q", got)
		}

		tool.braveKeyFn = func(context.Context) (string, error) { return "k", nil }
		tool.braveSearchFn = func(context.Context, string, string) ([]web.SearchResult, error) {
			return []web.SearchResult{{Title: "Brave Hit", URL: "https://brave.example"}}, nil
		}
		res, err = tool.Execute(context.Background(), map[string]interface{}{ParamQuery: "go"})
		if err != nil {
			t.Fatalf("unexpected fatal err: %v", err)
		}
		if got, _ := res["results"].(string); !strings.Contains(got, "Brave Search") {
			t.Fatalf("expected Brave Search output, got %q", got)
		}
	})

	t.Run("duckduckgo bypasses gemini and brave", func(t *testing.T) {
		t.Parallel()
		tool := newGoogleWebSearchTool(nil, config.WebSearchBackendDuckDuckGo)
		tool.geminiSearchFn = func(context.Context, string) (string, error) {
			t.Fatal("gemini must not be called when backend=duckduckgo")
			return "", nil
		}
		tool.braveKeyFn = func(context.Context) (string, error) {
			t.Fatal("brave must not be called when backend=duckduckgo")
			return "", nil
		}
		tool.ddgSearchFn = func(context.Context, string) ([]web.SearchResult, error) {
			return []web.SearchResult{{Title: "DDG Only", URL: "https://ddg.example"}}, nil
		}
		res, err := tool.Execute(context.Background(), map[string]interface{}{ParamQuery: "go"})
		if err != nil {
			t.Fatalf("unexpected fatal err: %v", err)
		}
		if got, _ := res["results"].(string); !strings.Contains(got, "DDG Only") {
			t.Fatalf("expected DDG output, got %q", got)
		}
	})

	t.Run("gemini requires gemini client and does not fall back", func(t *testing.T) {
		t.Parallel()
		tool := newGoogleWebSearchTool(nil, config.WebSearchBackendGemini)
		tool.braveKeyFn = func(context.Context) (string, error) {
			t.Fatal("brave must not be called when backend=gemini")
			return "", nil
		}
		tool.ddgSearchFn = func(context.Context, string) ([]web.SearchResult, error) {
			t.Fatal("ddg must not be called when backend=gemini")
			return nil, nil
		}
		res, err := tool.Execute(context.Background(), map[string]interface{}{ParamQuery: "go"})
		if err != nil {
			t.Fatalf("unexpected fatal err: %v", err)
		}
		if got, _ := res["results"].(string); !strings.Contains(got, "searchBackend=gemini") {
			t.Fatalf("expected explicit gemini unavailable message, got %q", got)
		}
	})

	t.Run("gemini explicit backend returns gemini error without falling back", func(t *testing.T) {
		t.Parallel()
		tool := newGoogleWebSearchTool(nil, config.WebSearchBackendGemini)
		tool.geminiSearchFn = func(context.Context, string) (string, error) {
			return "", errors.New("Error 404: models/gemini-2.5-flash is no longer available")
		}
		tool.braveKeyFn = func(context.Context) (string, error) {
			t.Fatal("brave must not be called when backend=gemini")
			return "", nil
		}
		tool.ddgSearchFn = func(context.Context, string) ([]web.SearchResult, error) {
			t.Fatal("ddg must not be called when backend=gemini")
			return nil, nil
		}
		res, err := tool.Execute(context.Background(), map[string]interface{}{ParamQuery: "go"})
		if err != nil {
			t.Fatalf("unexpected fatal err: %v", err)
		}
		if got, _ := res["results"].(string); !strings.Contains(got, "Error 404") {
			t.Fatalf("expected explicit gemini 404 error, got %q", got)
		}
	})

	t.Run("auto falls back from failing gemini to brave", func(t *testing.T) {
		t.Parallel()
		tool := newGoogleWebSearchTool(nil, config.WebSearchBackendAuto)
		tool.geminiSearchFn = func(context.Context, string) (string, error) {
			return "", errors.New("Error 404: models/gemini-2.5-flash is no longer available")
		}
		tool.braveKeyFn = func(context.Context) (string, error) { return "brave-token", nil }
		tool.braveSearchFn = func(context.Context, string, string) ([]web.SearchResult, error) {
			return []web.SearchResult{{Title: "Brave Fallback", URL: "https://brave.example"}}, nil
		}
		tool.ddgSearchFn = func(context.Context, string) ([]web.SearchResult, error) {
			t.Fatal("ddg must not be called when brave fallback succeeds")
			return nil, nil
		}
		res, err := tool.Execute(context.Background(), map[string]interface{}{ParamQuery: "go"})
		if err != nil {
			t.Fatalf("unexpected fatal err: %v", err)
		}
		if got, _ := res["results"].(string); !strings.Contains(got, "Brave Fallback") {
			t.Fatalf("expected Brave fallback results, got %q", got)
		}
	})

	t.Run("auto falls back from failing gemini and missing brave to ddg", func(t *testing.T) {
		t.Parallel()
		tool := newGoogleWebSearchTool(nil, config.WebSearchBackendAuto)
		tool.geminiSearchFn = func(context.Context, string) (string, error) {
			return "", errors.New("gemini quota exceeded")
		}
		tool.braveKeyFn = func(context.Context) (string, error) { return "", nil }
		tool.ddgSearchFn = func(context.Context, string) ([]web.SearchResult, error) {
			return []web.SearchResult{{Title: "DDG Rescue", URL: "https://ddg.example"}}, nil
		}
		res, err := tool.Execute(context.Background(), map[string]interface{}{ParamQuery: "go"})
		if err != nil {
			t.Fatalf("unexpected fatal err: %v", err)
		}
		if got, _ := res["results"].(string); !strings.Contains(got, "DDG Rescue") {
			t.Fatalf("expected DDG fallback results, got %q", got)
		}
	})

	t.Run("auto respects context cancellation without falling back", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		tool := newGoogleWebSearchTool(nil, config.WebSearchBackendAuto)
		tool.geminiSearchFn = func(context.Context, string) (string, error) {
			cancel()
			return "", context.Canceled
		}
		tool.braveKeyFn = func(context.Context) (string, error) {
			t.Fatal("brave must not run after context cancellation")
			return "", nil
		}
		if _, err := tool.Execute(ctx, map[string]interface{}{ParamQuery: "go"}); !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	})
}

func TestWithWebSearchBackendOptionWiresTool(t *testing.T) {
	ws := newTestWorkspace(t)
	reg := NewBuiltinRegistry(ws,
		WithWebTools(true, false, nil, false, 0),
		WithWebSearchBackend(config.WebSearchBackendDuckDuckGo),
	)
	tool, ok := reg.Lookup(GoogleWebSearchToolName)
	if !ok {
		t.Fatal("google_web_search not registered")
	}
	wst, ok := tool.(*webSearchTool)
	if !ok || wst.searchBackend != config.WebSearchBackendDuckDuckGo {
		t.Fatalf("searchBackend = %#v, want duckduckgo", tool)
	}
}

func TestWebToolsDisabledByDefault(t *testing.T) {
	ws := newTestWorkspace(t)
	reg := NewBuiltinRegistry(ws)

	for _, name := range []string{GoogleWebSearchToolName, WebFetchToolName} {
		if _, ok := reg.Lookup(name); ok {
			t.Errorf("%s should stay unregistered unless WithWebTools enables it", name)
		}
	}
}
