package provider

import (
	"context"
	"fmt"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/undeadindustries/sagittarius/internal/config"
)

// generatorCacheKey captures all material connection parameters that uniquely
// identify a ContentGenerator. Model and Temperature are excluded because they
// are passed per-request and do not affect client construction. Including the
// resolved bearer token means any credential change produces a cache miss
// automatically, without requiring explicit invalidation.
type generatorCacheKey struct {
	providerID           string
	wireFormat           config.WireFormat
	baseURL              string
	bearer               string
	workspaceID          string
	timeout              time.Duration
	connectTimeout       time.Duration
	firstTokenTimeout    time.Duration
	toolCallParsing      config.ToolCallParsingMode
	reasoningEffort      string
	useResponseChaining  bool
	systemPromptOverride string
	toolsEnabled         bool
	// vertex is a hash of the Vertex AI inputs (stored key, key file,
	// project, location, ADC environment); empty for other providers.
	vertex string
	// enterprise is a hash of the Gemini Enterprise inputs (project, location,
	// engine, assistant, collection, credentialsFile, BaseURL, and env vars);
	// empty for other providers.
	enterprise string
}

// GeneratorCache is a session-scoped cache of ContentGenerator instances.
//
// Concurrency & ownership invariant: GeneratorCache MUST stay per-session and
// MUST NEVER be shared across sessions in a daemon, because stateful adapters
// such as OpenAIResponsesGenerator store conversation-scoped state
// (lastResponseID) on the cached generator instance.
//
// Its primary purpose is eliminating the repeated client initialisation cost
// (DNS lookup + TLS handshake + genai.NewClient) incurred every time
// RebuildRunner is called — most visibly during /mode switches that involve a
// provider override. The cache is self-invalidating: any change to connection
// parameters (URL, credential, timeout, etc.) produces a cache miss because all
// material parameters are encoded into the key.
type GeneratorCache struct {
	mu      sync.Mutex
	entries map[generatorCacheKey]ContentGenerator
	// group collapses concurrent misses for the same key into one construction,
	// so two goroutines racing on a /mode switch don't each build a client
	// (duplicate DNS/TLS/genai.NewClient). It is not a data race (the map is
	// locked) — purely a thundering-herd guard.
	group singleflight.Group
}

// NewGeneratorCache returns an empty, ready-to-use cache.
func NewGeneratorCache() *GeneratorCache {
	return &GeneratorCache{entries: make(map[generatorCacheKey]ContentGenerator)}
}

// GetOrCreate returns a ContentGenerator for the settings' active provider,
// building and caching one on first use. Subsequent calls with identical
// connection parameters (including the resolved credential) return the cached
// instance with no network round-trip.
//
// The resolved credential is incorporated into the cache key: if the user
// updates an API key via /providers, the key changes and the next call
// constructs a fresh generator automatically.
func (c *GeneratorCache) GetOrCreate(ctx context.Context, settings *config.Settings) (ContentGenerator, error) {
	if settings == nil {
		return nil, fmt.Errorf("content generator: settings are required")
	}

	endpoint, err := ResolveEndpointConfig(settings)
	if err != nil {
		return nil, fmt.Errorf("content generator: %w", err)
	}

	// Resolve the credential now (fast local keychain/env lookup) so it can be
	// incorporated into the key. Errors are intentionally ignored here: if the
	// key is missing or invalid, NewContentGenerator will fail and surface the
	// error with proper context — we don't want to suppress that.
	var bearer, vertex, enterprise string
	if endpoint.Vertex != nil {
		vertex = vertexCacheIdentity(ctx, endpoint.Vertex)
	} else if endpoint.Enterprise != nil {
		enterprise = enterpriseCacheIdentity(endpoint.Enterprise)
	} else if key, kErr := resolveAPIKey(ctx, endpoint.ProviderID); kErr == nil {
		bearer = key
	}

	cacheWire := endpoint.WireFormat
	if endpoint.Vertex != nil {
		// VertexGenerator dispatches across Gemini, Anthropic, Mistral, and
		// OpenMaaS per request model using one shared VertexConnection.
		cacheWire = config.WireFormatGemini
	}
	key := generatorCacheKey{
		providerID:           endpoint.ProviderID,
		wireFormat:           cacheWire,
		baseURL:              endpoint.BaseURL,
		bearer:               bearer,
		workspaceID:          endpoint.WorkspaceID,
		timeout:              endpoint.Timeout,
		connectTimeout:       endpoint.ConnectTimeout,
		firstTokenTimeout:    endpoint.FirstTokenTimeout,
		toolCallParsing:      endpoint.ToolCallParsing,
		reasoningEffort:      endpoint.ReasoningEffort,
		useResponseChaining:  endpoint.UseResponseChaining,
		systemPromptOverride: endpoint.SystemPromptOverride,
		toolsEnabled:         endpoint.ToolsEnabled,
		vertex:               vertex,
		enterprise:           enterprise,
	}

	c.mu.Lock()
	gen, ok := c.entries[key]
	c.mu.Unlock()
	if ok {
		return gen, nil
	}

	// Cache miss: construct the generator (potentially slow for Gemini due to
	// genai.NewClient initialisation) under singleflight so concurrent misses
	// for the same key share one construction.
	v, err, _ := c.group.Do(fmt.Sprintf("%#v", key), func() (any, error) {
		// Re-check under the lock: a prior in-flight build for this key may have
		// completed and populated the map between our miss and acquiring the slot.
		c.mu.Lock()
		if cached, ok := c.entries[key]; ok {
			c.mu.Unlock()
			return cached, nil
		}
		c.mu.Unlock()

		built, bErr := NewContentGenerator(ctx, settings)
		if bErr != nil {
			return nil, bErr
		}
		c.mu.Lock()
		c.entries[key] = built
		c.mu.Unlock()
		return built, nil
	})
	if err != nil {
		return nil, err
	}
	return v.(ContentGenerator), nil
}

// InvalidateAll discards every cached entry, forcing fresh construction on the
// next call. Use after bulk settings resets or test teardown.
func (c *GeneratorCache) InvalidateAll() {
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.entries)
}
