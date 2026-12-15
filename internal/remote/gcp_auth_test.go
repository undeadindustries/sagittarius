package remote

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"cloud.google.com/go/auth"
	"cloud.google.com/go/auth/credentials"

	"github.com/undeadindustries/sagittarius/internal/config"
)

type staticTokenProvider string

func (s staticTokenProvider) Token(context.Context) (*auth.Token, error) {
	return &auth.Token{Value: string(s), Expiry: time.Now().Add(time.Hour)}, nil
}

func staticAuthCredentials(tok string) *auth.Credentials {
	return auth.NewCredentials(&auth.CredentialsOptions{
		TokenProvider: staticTokenProvider(tok),
	})
}

func TestGCPTokenProviderExplicitCredentialsFileFailsClosed(t *testing.T) {
	t.Parallel()

	var adcCalls, gcloudCalls, storedCalls atomic.Int32
	tp := NewGCPTokenProvider()
	tp.detectDefault = func(*credentials.DetectOptions) (*auth.Credentials, error) {
		adcCalls.Add(1)
		return staticAuthCredentials("ambient-adc-token"), nil
	}
	tp.resolveStored = func(context.Context, string) (string, error) {
		storedCalls.Add(1)
		return `{"type":"authorized_user"}`, nil
	}
	tp.gcloudTokenCmd = func(context.Context, string) (string, error) {
		gcloudCalls.Add(1)
		return "ambient-gcloud-token", nil
	}

	missingPath := filepath.Join(t.TempDir(), "missing-sa.json")
	_, err := tp.Token(context.Background(), &config.GCPIAPConfig{
		Project:         "example-proj-123",
		Instance:        "vm-1",
		Account:         "alice@example.com",
		CredentialsFile: missingPath,
	})
	if err == nil {
		t.Fatal("expected missing explicit credentialsFile to fail closed")
	}
	if !errors.Is(err, ErrIAPAuthNonRetryable) {
		t.Fatalf("expected ErrIAPAuthNonRetryable, got: %v", err)
	}
	if !strings.Contains(err.Error(), missingPath) {
		t.Fatalf("error %q missing credentialsFile path %q", err.Error(), missingPath)
	}
	if adcCalls.Load() != 0 || gcloudCalls.Load() != 0 || storedCalls.Load() != 0 {
		t.Fatalf("fallback sources were invoked after credentialsFile error (adc=%d gcloud=%d stored=%d)",
			adcCalls.Load(), gcloudCalls.Load(), storedCalls.Load())
	}

	badJSONPath := filepath.Join(t.TempDir(), "corrupt-sa.json")
	if err := os.WriteFile(badJSONPath, []byte(`{"type":"unknown_type"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = tp.Token(context.Background(), &config.GCPIAPConfig{
		Project:         "example-proj-123",
		Instance:        "vm-1",
		CredentialsFile: badJSONPath,
	})
	if !errors.Is(err, ErrIAPAuthNonRetryable) {
		t.Fatalf("expected ErrIAPAuthNonRetryable for invalid credentialsFile JSON, got: %v", err)
	}
	if adcCalls.Load() != 0 || gcloudCalls.Load() != 0 || storedCalls.Load() != 0 {
		t.Fatal("fallback sources were invoked after invalid credentialsFile JSON")
	}
}

func TestGcloudAccountFlagInjectionRejectedAndDoubleDashPassed(t *testing.T) {
	// 1. Leading dash rejected in both Token and execGcloudAccessToken before exec.
	var gcloudCalled atomic.Int32
	tp := NewGCPTokenProvider()
	tp.gcloudTokenCmd = func(context.Context, string) (string, error) {
		gcloudCalled.Add(1)
		return "tok", nil
	}
	_, err := tp.Token(context.Background(), &config.GCPIAPConfig{
		Project:  "example-proj-123",
		Instance: "vm-1",
		Account:  "--impersonate-service-account=evil@example.com",
	})
	if !errors.Is(err, ErrIAPAuthNonRetryable) {
		t.Fatalf("Token expected ErrIAPAuthNonRetryable for leading-dash account, got: %v", err)
	}
	if gcloudCalled.Load() != 0 {
		t.Fatal("gcloudTokenCmd should not be called for leading-dash account")
	}

	_, err = execGcloudAccessToken(context.Background(), "-bad@example.com")
	if !errors.Is(err, ErrIAPAuthNonRetryable) {
		t.Fatalf("execGcloudAccessToken expected ErrIAPAuthNonRetryable for leading-dash account, got: %v", err)
	}

	// 2. Verify fake gcloud binary receives "--" before positional account argument.
	if runtime.GOOS == "windows" {
		return
	}
	binDir := t.TempDir()
	argsFile := filepath.Join(binDir, "args.txt")
	fakeGcloud := filepath.Join(binDir, "gcloud")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$@\" > %q\necho fake-gcloud-access-token\n", argsFile)
	if err := os.WriteFile(fakeGcloud, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	tok, err := execGcloudAccessToken(context.Background(), "alice@example.com")
	if err != nil {
		t.Fatalf("execGcloudAccessToken failed: %v", err)
	}
	if tok != "fake-gcloud-access-token" {
		t.Fatalf("tok = %q, want fake-gcloud-access-token", tok)
	}
	rawArgs, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	gotArgs := strings.Split(strings.TrimSpace(string(rawArgs)), "\n")
	wantArgs := []string{"auth", "print-access-token", "--", "alice@example.com"}
	if strings.Join(gotArgs, "|") != strings.Join(wantArgs, "|") {
		t.Fatalf("gcloud argv = %v, want %v", gotArgs, wantArgs)
	}
}

func TestResolveEmailForTokenUsesBearerHeaderHashedBoundedCacheAndInvalidate(t *testing.T) {
	t.Parallel()

	var (
		requests   atomic.Int32
		sawQuery   atomic.Bool
		lastBearer atomic.Value
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.RawQuery != "" {
			sawQuery.Store(true)
		}
		authHeader := r.Header.Get("Authorization")
		lastBearer.Store(authHeader)
		if !strings.HasPrefix(authHeader, "Bearer ") {
			http.Error(w, "missing bearer", http.StatusUnauthorized)
			return
		}
		tok := strings.TrimPrefix(authHeader, "Bearer ")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"email": tok + "@example.com",
		})
	}))
	defer srv.Close()

	tp := NewGCPTokenProvider()
	tp.tokenInfoURL = srv.URL
	tp.httpClient = srv.Client()

	const secretToken = "ya29.secret-bearer-token"
	got1 := tp.resolveEmailForToken(context.Background(), secretToken)
	if got1 != secretToken+"@example.com" {
		t.Fatalf("email = %q, want %q", got1, secretToken+"@example.com")
	}
	if sawQuery.Load() {
		t.Fatal("access token leaked in URL query string")
	}
	if gotAuth, _ := lastBearer.Load().(string); gotAuth != "Bearer "+secretToken {
		t.Fatalf("Authorization header = %q, want Bearer <token>", gotAuth)
	}

	// Second call hits SHA-256 cache without another HTTP request.
	got2 := tp.resolveEmailForToken(context.Background(), secretToken)
	if got2 != got1 || requests.Load() != 1 {
		t.Fatalf("expected cached lookup (requests=%d, got=%q)", requests.Load(), got2)
	}

	wantDigest := sha256.Sum256([]byte(secretToken))
	tp.mu.Lock()
	_, hasDigest := tp.adcEmailOnce[wantDigest]
	tp.mu.Unlock()
	if !hasDigest {
		t.Fatal("expected adcEmailOnce to store SHA-256 digest key")
	}

	// Exceeding maxADCEmailCacheEntries caps map growth cleanly.
	for i := range maxADCEmailCacheEntries + 10 {
		tok := fmt.Sprintf("tok-%d", i)
		if email := tp.resolveEmailForToken(context.Background(), tok); email == "" {
			t.Fatalf("empty email for %s", tok)
		}
		tp.mu.Lock()
		n := len(tp.adcEmailOnce)
		tp.mu.Unlock()
		if n > maxADCEmailCacheEntries {
			t.Fatalf("adcEmailOnce grew past cap %d: len=%d", maxADCEmailCacheEntries, n)
		}
	}

	// Invalidate clears adcEmailOnce alongside the token cache.
	tp.Invalidate(&config.GCPIAPConfig{Account: "alice@example.com"})
	tp.mu.Lock()
	remaining := len(tp.adcEmailOnce)
	tp.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("expected Invalidate() to clear adcEmailOnce, len=%d", remaining)
	}
}
