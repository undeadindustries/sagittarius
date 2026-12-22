package agent

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/credentials"
	"github.com/undeadindustries/sagittarius/internal/provider"
)

func TestCustomCredentialStatus(t *testing.T) {
	t.Setenv("TEST_CUSTOM_KEY_ENV", "sk-from-env")
	t.Setenv("TEST_UNSET_KEY_ENV", "")

	cases := []struct {
		name      string
		id        string
		def       config.CustomProviderDefinition
		storedKey bool
		want      string
	}{
		{
			name: "keyless localhost",
			id:   "local-vllm",
			def: config.CustomProviderDefinition{
				BaseURL: "http://localhost:8000/v1",
			},
			want: "none",
		},
		{
			name: "keyless LAN IP",
			id:   "lan-vllm",
			def: config.CustomProviderDefinition{
				BaseURL: "http://192.168.1.20:8000/v1",
			},
			want: "none",
		},
		{
			name: "keyless LAN hostname",
			id:   "gpu-box",
			def: config.CustomProviderDefinition{
				BaseURL: "http://gpu-box:8000/v1",
			},
			want: "none",
		},
		{
			name: "empty base URL without env var or key",
			id:   "incomplete",
			def:  config.CustomProviderDefinition{},
			want: "missing",
		},
		{
			name: "preset with unset env var and no stored key",
			id:   "openrouter",
			def: config.CustomProviderDefinition{
				BaseURL:      "https://openrouter.ai/api/v1/chat/completions",
				APIKeyEnvVar: "TEST_UNSET_KEY_ENV",
			},
			want: "missing",
		},
		{
			name: "preset with env var set",
			id:   "openrouter",
			def: config.CustomProviderDefinition{
				BaseURL:      "https://openrouter.ai/api/v1/chat/completions",
				APIKeyEnvVar: "TEST_CUSTOM_KEY_ENV",
			},
			want: "env",
		},
		{
			name: "stored key takes precedence over keyless URL",
			id:   "lan-vllm",
			def: config.CustomProviderDefinition{
				BaseURL: "http://192.168.1.20:8000/v1",
			},
			storedKey: true,
			want:      "stored",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cache := &credentialStatusCache{
				probeAPIKey: func(ctx context.Context, providerID string) bool {
					return tc.storedKey
				},
			}
			if got := customCredentialStatus(tc.id, tc.def, cache); got != tc.want {
				t.Fatalf("customCredentialStatus(%q) = %q, want %q", tc.id, got, tc.want)
			}
		})
	}
}

func TestProviderPresetsRequireCredentialsWhenUnconfigured(t *testing.T) {
	cache := &credentialStatusCache{
		probeAPIKey: func(context.Context, string) bool { return false },
	}
	for _, p := range config.ProviderPresets {
		t.Run(p.ID, func(t *testing.T) {
			if p.APIKeyEnvVar == "" {
				t.Fatalf("preset %q has empty APIKeyEnvVar", p.ID)
			}
			t.Setenv(p.APIKeyEnvVar, "")
			got := customCredentialStatus(p.ID, p.ToCustomProviderDefinition(), cache)
			if got != "missing" {
				t.Fatalf("preset %q CredentialStatus = %q, want missing", p.ID, got)
			}
		})
	}
}

func TestCredentialStatusCacheTTLAndInvalidation(t *testing.T) {
	now := time.Date(2026, 12, 11, 1, 0, 0, 0, time.UTC)
	var apiCalls atomic.Int32
	var apiResult atomic.Bool
	var sawDeadline atomic.Bool

	cache := &credentialStatusCache{
		now: func() time.Time { return now },
		probeAPIKey: func(ctx context.Context, providerID string) bool {
			if dl, ok := ctx.Deadline(); ok && time.Until(dl) <= credProbeTimeout+time.Second {
				sawDeadline.Store(true)
			}
			apiCalls.Add(1)
			return apiResult.Load()
		},
	}

	// Negative result is cached.
	if cache.hasStoredAPIKey("openrouter") {
		t.Fatal("expected false on first probe")
	}
	if !sawDeadline.Load() {
		t.Fatal("expected bounded timeout deadline on probe context")
	}
	apiResult.Store(true)
	if cache.hasStoredAPIKey("openrouter") {
		t.Fatal("expected cached false within TTL")
	}
	if got := apiCalls.Load(); got != 1 {
		t.Fatalf("probe calls = %d, want 1 (cached negative)", got)
	}

	// Explicit invalidation forces immediate re-probe and caches positive result.
	cache.invalidateProvider("openrouter")
	if !cache.hasStoredAPIKey("openrouter") {
		t.Fatal("expected true after invalidation")
	}
	if got := apiCalls.Load(); got != 2 {
		t.Fatalf("probe calls = %d, want 2 after invalidation", got)
	}
	apiResult.Store(false)
	if !cache.hasStoredAPIKey("openrouter") {
		t.Fatal("expected cached true within TTL")
	}
	if got := apiCalls.Load(); got != 2 {
		t.Fatalf("probe calls = %d, want 2 (cached positive)", got)
	}

	// Advancing past TTL triggers a fresh probe.
	now = now.Add(credCacheTTL + time.Second)
	if cache.hasStoredAPIKey("openrouter") {
		t.Fatal("expected false after TTL expiry")
	}
	if got := apiCalls.Load(); got != 3 {
		t.Fatalf("probe calls = %d, want 3 after TTL expiry", got)
	}
}

func TestCredentialStatusCacheInvalidationDuringInFlightProbe(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32

	cache := &credentialStatusCache{
		probeAPIKey: func(ctx context.Context, providerID string) bool {
			n := calls.Add(1)
			if n == 1 {
				close(started)
				<-release
				return false // stale negative result
			}
			return true
		},
	}

	done := make(chan bool, 1)
	go func() {
		done <- cache.hasStoredAPIKey("openrouter")
	}()

	<-started
	cache.invalidateProvider("openrouter")
	close(release)

	if first := <-done; first {
		t.Fatal("first probe should return its own result (false)")
	}
	// Because invalidation happened mid-probe, the stale false must not have
	// been cached; the next lookup must re-probe and see true.
	if !cache.hasStoredAPIKey("openrouter") {
		t.Fatal("expected second lookup to re-probe and return true")
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("probe calls = %d, want 2", got)
	}
}

func TestWarmCredentialCachePreventsProbesInListProviders(t *testing.T) {
	app, _ := setupSwitchIntegrityApp(t, false)
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("GOOGLE_API_KEY", "")
	t.Setenv("ANTHROPIC_API_KEY", "")

	var apiCalls atomic.Int32
	var saCalls atomic.Int32
	app.credCache.probeAPIKey = func(ctx context.Context, providerID string) bool {
		apiCalls.Add(1)
		return false
	}
	app.credCache.probeVertexSA = func(ctx context.Context) bool {
		saCalls.Add(1)
		return false
	}

	app.WarmCredentialCache()
	warmAPICalls := apiCalls.Load()
	warmSACalls := saCalls.Load()
	if warmAPICalls == 0 || warmSACalls == 0 {
		t.Fatalf("expected WarmCredentialCache to probe keychain (api=%d, sa=%d)", warmAPICalls, warmSACalls)
	}

	deps := app.ProviderDialogDeps()
	_ = deps.ListProviders()
	_ = deps.ListProviders()

	if apiCalls.Load() != warmAPICalls || saCalls.Load() != warmSACalls {
		t.Fatalf("ListProviders triggered extra probes after warm: api %d->%d, sa %d->%d",
			warmAPICalls, apiCalls.Load(), warmSACalls, saCalls.Load())
	}
}

func TestDiscoverModelsSendsStoredKeyWithoutEnvVar(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")
	credentials.ResetForTesting()
	provider.ResetCatalogCacheForTest()
	t.Cleanup(func() {
		credentials.ResetForTesting()
		provider.ResetCatalogCacheForTest()
	})

	const wantKey = "secret-omlx-key"
	var sawAuth atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		sawAuth.Store(auth)
		if auth == "" {
			http.Error(w, `{"error":{"message":"API key required"}}`, http.StatusUnauthorized)
			return
		}
		if auth != "Bearer "+wantKey {
			http.Error(w, `{"error":{"message":"Invalid API key"}}`, http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"omlx-model","context_length":131072}]}`))
	}))
	t.Cleanup(srv.Close)

	for _, wf := range []config.WireFormat{config.WireFormatOpenAIChat, config.WireFormatOpenAIResponses} {
		t.Run(string(wf), func(t *testing.T) {
			provID := "omlx-" + string(wf)
			ctx := context.Background()
			if err := credentials.SetProviderAPIKey(ctx, provID, wantKey); err != nil {
				t.Fatalf("SetProviderAPIKey: %v", err)
			}
			settings := &config.Settings{
				Providers: &config.ProvidersSettings{
					Active: provID,
					Custom: map[string]config.CustomProviderDefinition{
						provID: {
							BaseURL:      srv.URL + "/v1",
							WireFormat:   wf,
							APIKeyEnvVar: "",
						},
					},
				},
			}

			sawAuth.Store("")
			infos, err := discoverModelInfos(ctx, settings, provID)
			if err != nil {
				t.Fatalf("discoverModelInfos(%s): %v", wf, err)
			}
			if got, _ := sawAuth.Load().(string); got != "Bearer "+wantKey {
				t.Fatalf("discoverModelInfos Authorization = %q, want %q", got, "Bearer "+wantKey)
			}
			if len(infos) != 1 || infos[0].ID != "omlx-model" {
				t.Fatalf("discoverModelInfos returned %+v, want [omlx-model]", infos)
			}

			sawAuth.Store("")
			provider.ResetCatalogCacheForTest()
			info, ok := lookupModelFacts(ctx, settings, provID, "omlx-model")
			if !ok || info.ContextLimit != 131_072 {
				t.Fatalf("lookupModelFacts(%s) = (%+v, %v), want 131072/true", wf, info, ok)
			}
			if got, _ := sawAuth.Load().(string); got != "Bearer "+wantKey {
				t.Fatalf("lookupModelFacts Authorization = %q, want %q", got, "Bearer "+wantKey)
			}
		})
	}
}
