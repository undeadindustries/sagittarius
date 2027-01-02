package provider

import (
	"context"
	"errors"
	"maps"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/undeadindustries/sagittarius/internal/config"
)

const (
	// catalogCacheTTL bounds how long a fetched /v1/models catalog is reused
	// across cold session starts, model switches, and parallel subagent launches.
	catalogCacheTTL = 10 * time.Minute
	// catalogLookupTimeout keeps cold-model discovery fast so session startup
	// never hangs on slow or unreachable provider catalogs.
	catalogLookupTimeout = 3 * time.Second
)

type catalogCacheEntry struct {
	models    []ModelInfo
	fetchedAt time.Time
}

type catalogInflight struct {
	done   chan struct{}
	models []ModelInfo
}

var (
	catalogMu       sync.Mutex
	catalogEntries  = make(map[string]catalogCacheEntry)
	catalogInFlight = make(map[string]*catalogInflight)
)

// ResetCatalogCacheForTest clears cached catalog entries for deterministic tests.
func ResetCatalogCacheForTest() {
	catalogMu.Lock()
	clear(catalogEntries)
	clear(catalogInFlight)
	catalogMu.Unlock()
}

// InvalidateCatalogCache evicts cached model-catalog entries for providerID so
// subsequent discovery calls re-fetch with updated credentials or settings.
func InvalidateCatalogCache(providerID string) {
	norm := config.NormalizeProviderID(providerID)
	if norm == "" {
		return
	}
	catalogMu.Lock()
	for k := range catalogEntries {
		if _, rest, ok := strings.Cut(k, "\x00"); ok {
			if prov, _, ok := strings.Cut(rest, "\x00"); ok && prov == norm {
				delete(catalogEntries, k)
			}
		}
	}
	catalogMu.Unlock()
}

// HasCachedModelContextLimit reports whether settings already stores a positive
// per-model contextLimit for (providerID, model).
func HasCachedModelContextLimit(settings *config.Settings, providerID, model string) bool {
	if settings == nil || strings.TrimSpace(model) == "" {
		return false
	}
	inst := providerInstance(settings, config.NormalizeProviderID(providerID))
	if inst == nil {
		return false
	}
	mc, ok := config.LookupModelConfig(inst, model)
	return ok && mc.ContextLimit != nil && *mc.ContextLimit > 0
}

func isReservedTestHost(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	return strings.HasSuffix(host, ".invalid") ||
		strings.HasSuffix(host, ".example") ||
		host == "example.com" ||
		host == "example.org" ||
		host == "example.net"
}

func catalogCacheKey(ep EndpointConfig) string {
	var b strings.Builder
	cacheWire := ep.WireFormat
	if ep.Vertex != nil {
		// One unified Vertex AI catalog covers Gemini, Anthropic, Mistral, and OpenMaaS.
		cacheWire = config.WireFormatGemini
	}
	b.WriteString(string(cacheWire))
	b.WriteByte(0)
	b.WriteString(config.NormalizeProviderID(ep.ProviderID))
	b.WriteByte(0)
	b.WriteString(ExtractServerRoot(ep.BaseURL))
	b.WriteByte(0)
	b.WriteString(strings.TrimSpace(ep.WorkspaceID))
	if ep.Vertex != nil {
		b.WriteString("\x00v\x00")
		b.WriteString(strings.TrimSpace(ep.Vertex.Project))
		b.WriteByte(0)
		b.WriteString(strings.TrimSpace(ep.Vertex.Location))
		b.WriteByte(0)
		b.WriteString(strings.TrimSpace(ep.Vertex.CredentialsFile))
	}
	if ep.Enterprise != nil {
		b.WriteString("\x00e\x00")
		b.WriteString(strings.TrimSpace(ep.Enterprise.Project))
		b.WriteByte(0)
		b.WriteString(strings.TrimSpace(ep.Enterprise.Location))
		b.WriteByte(0)
		b.WriteString(strings.TrimSpace(ep.Enterprise.Collection))
		b.WriteByte(0)
		b.WriteString(strings.TrimSpace(ep.Enterprise.Engine))
		b.WriteByte(0)
		b.WriteString(strings.TrimSpace(ep.Enterprise.Assistant))
	}
	return b.String()
}

// isPermanentMissingCatalogErr reports whether err indicates the endpoint does
// not expose a model catalog (HTTP 404/405 or ErrModelNotFound), safe to
// negative-cache for catalogCacheTTL so cold starts do not stall repeatedly.
func isPermanentMissingCatalogErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrModelNotFound) {
		return true
	}
	msg := strings.TrimSpace(err.Error())
	msg = strings.TrimPrefix(msg, "list Gemini models: ")
	return isHTTPStatusPrefix(msg, "HTTP 404") || isHTTPStatusPrefix(msg, "HTTP 405")
}

func isHTTPStatusPrefix(msg, prefix string) bool {
	if !strings.HasPrefix(msg, prefix) {
		return false
	}
	if len(msg) == len(prefix) {
		return true
	}
	next := msg[len(prefix)]
	return next == ':' || next == ' '
}

// ListDiscoveredModels fetches (with TTL caching and in-flight deduplication)
// the provider's model catalog. Network errors and unreachable endpoints
// degrade cleanly to (nil, false).
func ListDiscoveredModels(ctx context.Context, endpoint EndpointConfig, bearer string) ([]ModelInfo, bool) {
	switch {
	case endpoint.Enterprise != nil:
		// Always valid when Enterprise is configured.
	case endpoint.Vertex != nil:
		// Always valid when Vertex AI is configured (multi-publisher catalog).
	case endpoint.WireFormat == config.WireFormatOpenAIChat ||
		endpoint.WireFormat == config.WireFormatOpenAIResponses ||
		endpoint.WireFormat == config.WireFormatAnthropic:
		if strings.TrimSpace(endpoint.BaseURL) == "" || isReservedTestHost(endpoint.BaseURL) {
			return nil, false
		}
	case endpoint.WireFormat == config.WireFormatGemini:
		if strings.TrimSpace(bearer) == "" {
			return nil, false
		}
	default:
		return nil, false
	}

	key := catalogCacheKey(endpoint)
	now := time.Now()
	catalogMu.Lock()
	if ent, ok := catalogEntries[key]; ok && now.Sub(ent.fetchedAt) < catalogCacheTTL {
		catalogMu.Unlock()
		return ent.models, len(ent.models) > 0
	}
	if flight, ok := catalogInFlight[key]; ok {
		catalogMu.Unlock()
		select {
		case <-flight.done:
			return flight.models, len(flight.models) > 0
		case <-ctx.Done():
			return nil, false
		}
	}
	flight := &catalogInflight{done: make(chan struct{})}
	catalogInFlight[key] = flight
	catalogMu.Unlock()

	lookupCtx, cancel := context.WithTimeout(ctx, catalogLookupTimeout)
	var models []ModelInfo
	var err error
	switch {
	case endpoint.Enterprise != nil:
		models, err = DiscoverGeminiEnterpriseModels(lookupCtx, endpoint.Enterprise)
	case endpoint.Vertex != nil:
		models, err = DiscoverVertexModels(lookupCtx, endpoint.Vertex)
	case endpoint.WireFormat == config.WireFormatGemini:
		models, err = DiscoverGeminiModels(lookupCtx, bearer, nil)
	case endpoint.WireFormat == config.WireFormatAnthropic:
		models, err = DiscoverAnthropicModels(lookupCtx, endpoint.BaseURL, bearer, endpoint.WorkspaceID, nil)
	default:
		models, err = DiscoverModelsWithError(lookupCtx, endpoint.BaseURL, bearer, nil)
	}
	shouldCache := err == nil || (lookupCtx.Err() == nil && ctx.Err() == nil && isPermanentMissingCatalogErr(err))
	cancel()

	catalogMu.Lock()
	flight.models = models
	delete(catalogInFlight, key)
	// Cache successful lookups and permanent 404/405 missing-catalog responses
	// for the TTL. Never cache timeouts or transient HTTP/auth/429/5xx errors.
	if shouldCache {
		catalogEntries[key] = catalogCacheEntry{models: models, fetchedAt: time.Now()}
	}
	close(flight.done)
	catalogMu.Unlock()

	return models, len(models) > 0
}

// LookupDiscoveredModel fetches (with TTL caching and in-flight deduplication)
// the provider's model catalog and returns the entry matching modelID. Network
// errors and unreachable endpoints degrade cleanly to (ModelInfo{}, false).
func LookupDiscoveredModel(ctx context.Context, endpoint EndpointConfig, bearer, modelID string) (ModelInfo, bool) {
	modelID = strings.TrimSpace(modelID)
	if modelID == "" {
		return ModelInfo{}, false
	}
	models, ok := ListDiscoveredModels(ctx, endpoint, bearer)
	if !ok {
		return ModelInfo{}, false
	}
	return findModelInfo(models, modelID)
}

func findModelInfo(models []ModelInfo, modelID string) (ModelInfo, bool) {
	for _, m := range models {
		if m.ID == modelID {
			return m, true
		}
	}
	canonical := config.ParseVertexModelSpec(modelID).CanonicalID
	if canonical != "" && canonical != modelID {
		for _, m := range models {
			if m.ID == canonical {
				return m, true
			}
		}
	}
	return ModelInfo{}, false
}

// CloneSettingsForModelFacts returns a copy of settings whose Providers maps
// and target ProviderInstanceConfig (including its Models map) can be updated
// by MaybeSetModel* helpers without mutating a shared immutable snapshot.
func CloneSettingsForModelFacts(settings *config.Settings, providerID string) *config.Settings {
	if settings == nil {
		return nil
	}
	cp := *settings
	if settings.Providers == nil {
		cp.Providers = &config.ProvidersSettings{}
		return &cp
	}
	prov := *settings.Providers
	prov.Extra = maps.Clone(prov.Extra)
	prov.Custom = maps.Clone(prov.Custom)
	cloneInst := func(in *config.ProviderInstanceConfig) *config.ProviderInstanceConfig {
		if in == nil {
			return nil
		}
		c := *in
		c.Models = maps.Clone(in.Models)
		return &c
	}
	switch config.NormalizeProviderID(providerID) {
	case string(config.BuiltInOpenAI):
		prov.OpenAI = cloneInst(prov.OpenAI)
	case string(config.BuiltInGeminiAPIKey):
		prov.GeminiAPIKey = cloneInst(prov.GeminiAPIKey)
	case string(config.BuiltInOpenAIResponses):
		prov.OpenAIResponses = cloneInst(prov.OpenAIResponses)
	}
	cp.Providers = &prov
	return &cp
}

// ApplyModelFacts applies discovered context limit, output-token cap, thinking
// types, and reasoning metadata onto settings for (providerID, model).
func ApplyModelFacts(settings *config.Settings, providerID, model string, info ModelInfo) bool {
	if settings == nil || strings.TrimSpace(model) == "" {
		return false
	}
	changed := false
	if info.ContextLimit > 0 {
		if c, err := MaybeSetModelContextLimit(settings, providerID, model, info.ContextLimit); err == nil && c {
			changed = true
		}
	}
	if info.MaxOutputTokens > 0 || len(info.ThinkingTypes) > 0 {
		if c, err := MaybeSetModelCapabilities(settings, providerID, model, info.MaxOutputTokens, info.ThinkingTypes); err == nil && c {
			changed = true
		}
	}
	if info.Reasoning != nil {
		if c, err := MaybeSetReasoningCapability(settings, providerID, model, info.Reasoning); err == nil && c {
			changed = true
		}
	}
	return changed
}
