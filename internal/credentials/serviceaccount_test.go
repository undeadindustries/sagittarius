package credentials

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zalando/go-keyring"

	"github.com/undeadindustries/sagittarius/internal/config"
)

// macKeychainLimit is go-keyring's documented ceiling for service + account +
// password on macOS.
const macKeychainLimit = 3000

func testPrivateKeyPEM(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("MarshalPKCS8PrivateKey: %v", err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
}

// fullServiceAccountJSON mirrors a key file downloaded from the Cloud console,
// including the fields the compact form drops.
func fullServiceAccountJSON(t *testing.T, overrides map[string]any) string {
	t.Helper()
	doc := map[string]any{
		"type":                        "service_account",
		"project_id":                  "team-gemini-enterprise",
		"private_key_id":              "0123456789abcdef0123456789abcdef01234567",
		"private_key":                 testPrivateKeyPEM(t),
		"client_email":                "sagittarius@team-gemini-enterprise.iam.gserviceaccount.com",
		"client_id":                   "123456789012345678901",
		"auth_uri":                    "https://accounts.google.com/o/oauth2/auth",
		"token_uri":                   "https://oauth2.googleapis.com/token",
		"auth_provider_x509_cert_url": "https://www.googleapis.com/oauth2/v1/certs",
		"client_x509_cert_url":        "https://www.googleapis.com/robot/v1/metadata/x509/sagittarius%40team-gemini-enterprise.iam.gserviceaccount.com",
		"universe_domain":             "googleapis.com",
	}
	for k, v := range overrides {
		if v == nil {
			delete(doc, k)
			continue
		}
		doc[k] = v
	}
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(b)
}

func TestParseServiceAccountJSON(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		overrides map[string]any
		raw       string
		wantErr   string
	}{
		{name: "valid key file"},
		{name: "authorized_user rejected", overrides: map[string]any{"type": "authorized_user"}, wantErr: "type is"},
		{name: "external_account rejected", overrides: map[string]any{"type": "external_account"}, wantErr: "type is"},
		{name: "missing client_email", overrides: map[string]any{"client_email": nil}, wantErr: "client_email"},
		{name: "missing project_id", overrides: map[string]any{"project_id": nil}, wantErr: "project_id"},
		{name: "private key not PEM", overrides: map[string]any{"private_key": "not-a-key"}, wantErr: "private_key"},
		{name: "not JSON", raw: "this is not json", wantErr: "not a JSON object"},
		{name: "empty", raw: "   ", wantErr: "empty input"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			raw := tc.raw
			if raw == "" {
				raw = fullServiceAccountJSON(t, tc.overrides)
			}
			sa, err := ParseServiceAccountJSON([]byte(raw))
			if tc.wantErr != "" {
				if !errors.Is(err, ErrInvalidServiceAccount) || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want ErrInvalidServiceAccount containing %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseServiceAccountJSON: %v", err)
			}
			if sa.ProjectID != "team-gemini-enterprise" || !strings.HasPrefix(sa.ClientEmail, "sagittarius@") {
				t.Fatalf("parsed = %+v", sa)
			}
			var stored map[string]any
			if err := json.Unmarshal(sa.JSON, &stored); err != nil {
				t.Fatalf("compact JSON invalid: %v", err)
			}
			for _, dropped := range []string{"auth_uri", "client_x509_cert_url", "client_id", "universe_domain"} {
				if _, ok := stored[dropped]; ok {
					t.Errorf("compact form kept %q", dropped)
				}
			}
			entry := len(ProviderServiceName(string(config.BuiltInGeminiVertex))) + len(config.BuiltInGeminiVertex) + len(sa.JSON)
			if entry >= macKeychainLimit {
				t.Errorf("compact keychain entry is %d bytes, want under %d", entry, macKeychainLimit)
			}
		})
	}
}

func TestPastedServiceAccountWithNewlinesFlattened(t *testing.T) {
	t.Parallel()
	// A TUI text input turns pasted newlines into spaces; the JSON must still
	// parse because private_key carries escaped \n, not raw newlines.
	flattened := strings.ReplaceAll(fullServiceAccountJSON(t, nil), "\n", " ")
	if _, err := ParseServiceAccountJSON([]byte(flattened)); err != nil {
		t.Fatalf("flattened paste rejected: %v", err)
	}
}

func TestVertexServiceAccountRoundTrip(t *testing.T) {
	t.Cleanup(LockTestGlobals())
	ctx := testContext(t)
	useMemoryStores(t)
	SetCredentialsPathForTesting(filepath.Join(t.TempDir(), fileCredentialsName))

	got, err := ResolveVertexServiceAccountJSON(ctx)
	if err != nil || got != nil {
		t.Fatalf("Resolve before set = %q, %v; want nil, nil", got, err)
	}
	sa, err := SetVertexServiceAccountJSON(ctx, fullServiceAccountJSON(t, nil))
	if err != nil {
		t.Fatalf("SetVertexServiceAccountJSON: %v", err)
	}
	got, err = ResolveVertexServiceAccountJSON(ctx)
	if err != nil || string(got) != string(sa.JSON) {
		t.Fatalf("Resolve after set = %q, %v; want compact JSON", got, err)
	}
	if err := DeleteVertexServiceAccountJSON(ctx); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if got, _ := ResolveVertexServiceAccountJSON(ctx); got != nil {
		t.Fatalf("Resolve after delete = %q, want nil", got)
	}
}

func TestVertexServiceAccountRejectsInvalidBeforeStoring(t *testing.T) {
	t.Cleanup(LockTestGlobals())
	ctx := testContext(t)
	stores := useMemoryStores(t)

	if _, err := SetVertexServiceAccountJSON(ctx, `{"type":"authorized_user"}`); !errors.Is(err, ErrInvalidServiceAccount) {
		t.Fatalf("err = %v, want ErrInvalidServiceAccount", err)
	}
	if s := stores[ProviderServiceName(string(config.BuiltInGeminiVertex))]; s != nil && len(s.values) > 0 {
		t.Fatal("invalid service account was stored")
	}
}

func TestGeminiEnvKeysNeverResolveForVertex(t *testing.T) {
	t.Cleanup(LockTestGlobals())
	ctx := testContext(t)
	useMemoryStores(t)
	withEnv(t, "GEMINI_API_KEY", "gemini-key")
	withEnv(t, "GOOGLE_API_KEY", "google-key")

	if key, err := ResolveProviderAPIKey(ctx, string(config.BuiltInGeminiVertex)); err == nil {
		t.Fatalf("Vertex resolved an API key %q from the Gemini environment", key)
	}
}

// tooBigStore behaves like a macOS keychain that rejects oversized entries.
type tooBigStore struct{ memoryStore }

func (s *tooBigStore) Set(context.Context, string, string) error {
	return fmt.Errorf("keyring set: %w", keyring.ErrSetDataTooBig)
}

func TestVertexServiceAccountFallsBackToFileWhenKeychainTooSmall(t *testing.T) {
	t.Cleanup(LockTestGlobals())
	ctx := testContext(t)
	SetCredentialsPathForTesting(filepath.Join(t.TempDir(), fileCredentialsName))
	SetStoreFactoryForTesting(func(providerID string) Store {
		return &tooBigStore{memoryStore: *newMemoryStore(ProviderServiceName(providerID))}
	})
	t.Cleanup(ResetForTesting)

	sa, err := SetVertexServiceAccountJSON(ctx, fullServiceAccountJSON(t, nil))
	if err != nil {
		t.Fatalf("SetVertexServiceAccountJSON with oversized keychain entry: %v", err)
	}
	got, err := ResolveVertexServiceAccountJSON(ctx)
	if err != nil || string(got) != string(sa.JSON) {
		t.Fatalf("Resolve from file fallback = %q, %v", got, err)
	}
	if err := DeleteVertexServiceAccountJSON(ctx); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if got, _ := ResolveVertexServiceAccountJSON(ctx); got != nil {
		t.Fatalf("file fallback entry survived delete: %q", got)
	}
}
