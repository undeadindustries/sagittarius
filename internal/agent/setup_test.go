package agent

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/credentials"
)

func TestNeedsProviderSetup(t *testing.T) {
	// Not parallel: this test mutates the process-global credential store
	// factory (via withEmptyCredentials and SetStoreFactoryForTesting). Hold the
	// credentials test guard for the whole test so a sibling cannot interleave;
	// register via t.Cleanup (before any ResetForTesting cleanup) so the unlock
	// runs last under LIFO and the lock covers the resets.
	t.Cleanup(credentials.LockTestGlobals())
	ctx := context.Background()

	if !NeedsProviderSetup(ctx, nil) {
		t.Fatal("nil settings should need setup")
	}

	empty := &config.Settings{}
	if !NeedsProviderSetup(ctx, empty) {
		t.Fatal("empty active provider should need setup")
	}

	withProvider := &config.Settings{
		Providers: &config.ProvidersSettings{Active: string(config.BuiltInGeminiAPIKey)},
	}
	withEmptyCredentials(t, func(t *testing.T) {
		if !NeedsProviderSetup(ctx, withProvider) {
			t.Fatal("missing API key should need setup")
		}
	})

	withKey := &config.Settings{
		Providers: &config.ProvidersSettings{Active: string(config.BuiltInGeminiAPIKey)},
	}
	credentials.SetStoreFactoryForTesting(func(string) credentials.Store {
		return stubCredentialStore{values: map[string]string{
			string(config.BuiltInGeminiAPIKey): "test-key",
		}}
	})
	t.Cleanup(credentials.ResetForTesting)
	if NeedsProviderSetup(ctx, withKey) {
		t.Fatal("configured provider with key should not need setup")
	}

	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")
	t.Setenv("CLOUDSDK_CONFIG", t.TempDir())
	enterpriseMissingADC := &config.Settings{
		Providers: &config.ProvidersSettings{
			Active: string(config.BuiltInGeminiEnterprise),
			Extra: map[string]json.RawMessage{
				string(config.BuiltInGeminiEnterprise): json.RawMessage(`{"project":"corp-proj","engine":"corp-app"}`),
			},
		},
	}
	if !NeedsProviderSetup(ctx, enterpriseMissingADC) {
		t.Fatal("gemini-enterprise without local human ADC should need setup instead of aborting startup")
	}
}

func withEmptyCredentials(t *testing.T, fn func(t *testing.T)) {
	t.Helper()
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("GOOGLE_API_KEY", "")
	credentials.SetStoreFactoryForTesting(func(string) credentials.Store {
		return stubCredentialStore{}
	})
	t.Cleanup(credentials.ResetForTesting)
	fn(t)
}

type stubCredentialStore struct {
	values map[string]string
}

func (s stubCredentialStore) Get(_ context.Context, service string) (string, error) {
	if s.values == nil {
		return "", nil
	}
	return s.values[service], nil
}

func (s stubCredentialStore) Set(context.Context, string, string) error { return nil }
func (s stubCredentialStore) Delete(context.Context, string) error      { return nil }
func (s stubCredentialStore) Available(context.Context) bool            { return true }
