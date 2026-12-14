package agent

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/credentials"
)

func TestOnboardingPrepareCustomKeylessAndRetryReusesID(t *testing.T) {
	t.Cleanup(credentials.LockTestGlobals())

	stores := map[string]*memoryCredStore{}
	var mu sync.Mutex
	credentials.SetActiveBackendForTesting(func(_ context.Context, service string) credentials.Store {
		mu.Lock()
		defer mu.Unlock()
		if stores[service] == nil {
			stores[service] = &memoryCredStore{values: map[string]string{}}
		}
		return stores[service]
	})
	t.Cleanup(credentials.ResetForTesting)

	home, project := t.TempDir(), t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	docs, err := config.LoadDocuments(project)
	if err != nil {
		t.Fatalf("LoadDocuments: %v", err)
	}
	app := &App{docs: docs}
	deps := app.OnboardingDialogDeps()
	ctx := testContext(t)

	// Keyless local server onboarding must succeed without an API key.
	id1, err := deps.PrepareCustom(ctx, "http://127.0.0.1:8000/v1", "")
	if err != nil {
		t.Fatalf("PrepareCustom(keyless): %v", err)
	}
	if id1 == "" {
		t.Fatal("PrepareCustom(keyless) returned empty provider ID")
	}
	if got := docs.Global.ActiveProvider(); got != id1 {
		t.Fatalf("ActiveProvider = %q, want %q", got, id1)
	}
	if key, err := credentials.ResolveProviderAPIKey(ctx, id1); !errors.Is(err, credentials.ErrAPIKeyMissing) || key != "" {
		t.Fatalf("expected ErrAPIKeyMissing for keyless provider, got key=%q err=%v", key, err)
	}

	// Retrying with the same normalized URL (case + trailing slash) must reuse
	// the existing custom provider ID instead of minting duplicates.
	id2, err := deps.PrepareCustom(ctx, "HTTP://127.0.0.1:8000/v1/", "")
	if err != nil {
		t.Fatalf("PrepareCustom(retry keyless): %v", err)
	}
	if id2 != id1 {
		t.Fatalf("retry minted new ID %q, want reused %q", id2, id1)
	}
	if len(docs.Global.Providers.Custom) != 1 {
		t.Fatalf("custom providers = %v, want exactly 1 entry", docs.Global.Providers.Custom)
	}

	// Retrying with a non-empty API key reuses the same ID and persists the key.
	id3, err := deps.PrepareCustom(ctx, "http://127.0.0.1:8000/v1", "sk-local-token")
	if err != nil {
		t.Fatalf("PrepareCustom(retry with key): %v", err)
	}
	if id3 != id1 {
		t.Fatalf("retry with key minted new ID %q, want reused %q", id3, id1)
	}
	if key, err := credentials.ResolveProviderAPIKey(ctx, id1); err != nil || key != "sk-local-token" {
		t.Fatalf("ResolveProviderAPIKey = (%q, %v), want sk-local-token", key, err)
	}
}
