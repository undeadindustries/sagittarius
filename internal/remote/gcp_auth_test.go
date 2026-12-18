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
	tp.gcloudTokenCmd = func(context.Context, string) (cachedGCPToken, error) {
		gcloudCalls.Add(1)
		return cachedGCPToken{token: "ambient-gcloud-token"}, nil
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
	tp.gcloudTokenCmd = func(context.Context, string) (cachedGCPToken, error) {
		gcloudCalled.Add(1)
		return cachedGCPToken{token: "tok"}, nil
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
	if tok.token != "fake-gcloud-access-token" {
		t.Fatalf("tok.token = %q, want fake-gcloud-access-token", tok.token)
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

func TestExecGcloudConfigHelperExactExpiryAndFallback(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fake gcloud script")
	}

	t.Run("config-helper exact RFC3339 expiry and cached email skip tokeninfo", func(t *testing.T) {
		binDir := t.TempDir()
		wantExpiry := time.Date(2030, 5, 1, 14, 30, 0, 0, time.UTC)
		fakeGcloud := filepath.Join(binDir, "gcloud")
		script := fmt.Sprintf(`#!/bin/sh
if [ "$1" = "config" ] && [ "$2" = "config-helper" ]; then
  printf '{"configuration":{"properties":{"core":{"account":"helper@example.com"}}},"credential":{"access_token":"ya29.helper-tok","token_expiry":"%s"}}\n'
  exit 0
fi
exit 1
`, wantExpiry.Format(time.RFC3339))
		if err := os.WriteFile(fakeGcloud, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

		var tokenInfoHits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			tokenInfoHits.Add(1)
			http.Error(w, "should not be called", http.StatusInternalServerError)
		}))
		defer srv.Close()

		tp := NewGCPTokenProvider()
		tp.tokenInfoURL = srv.URL
		tp.httpClient = srv.Client()
		tp.defaultAccount = func() string { return "" }
		tp.detectDefault = func(*credentials.DetectOptions) (*auth.Credentials, error) {
			return nil, errors.New("no adc")
		}

		ts := tp.TokenSource(context.Background(), &config.GCPIAPConfig{})
		oTok, err := ts.Token()
		if err != nil {
			t.Fatalf("TokenSource.Token: %v", err)
		}
		if oTok.AccessToken != "ya29.helper-tok" {
			t.Fatalf("AccessToken = %q, want ya29.helper-tok", oTok.AccessToken)
		}
		if !oTok.Expiry.Equal(wantExpiry) {
			t.Fatalf("Expiry = %v, want %v", oTok.Expiry, wantExpiry)
		}

		email, err := tp.AccountEmail(context.Background(), &config.GCPIAPConfig{})
		if err != nil {
			t.Fatalf("AccountEmail: %v", err)
		}
		if email != "helper@example.com" {
			t.Fatalf("AccountEmail = %q, want helper@example.com", email)
		}
		if tokenInfoHits.Load() != 0 {
			t.Fatalf("tokeninfo called %d times, want 0 when email is cached", tokenInfoHits.Load())
		}
	})

	t.Run("config-helper omitting expiry falls back to print-access-token with 4m TTL", func(t *testing.T) {
		binDir := t.TempDir()
		fakeGcloud := filepath.Join(binDir, "gcloud")
		script := `#!/bin/sh
if [ "$1" = "config" ] && [ "$2" = "config-helper" ]; then
  printf '{"credential":{"access_token":"no-exp-tok"}}\n'
  exit 0
fi
if [ "$1" = "auth" ] && [ "$2" = "print-access-token" ]; then
  echo fallback-print-tok
  exit 0
fi
exit 1
`
		if err := os.WriteFile(fakeGcloud, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

		before := time.Now()
		tok, err := execGcloudAccessToken(context.Background(), "alice@example.com")
		if err != nil {
			t.Fatalf("execGcloudAccessToken: %v", err)
		}
		if tok.token != "fallback-print-tok" {
			t.Fatalf("tok.token = %q, want fallback-print-tok", tok.token)
		}
		rem := tok.expiry.Sub(before)
		if rem < 3*time.Minute || rem > 5*time.Minute {
			t.Fatalf("fallback TTL = %s, want ~4m", rem)
		}
	})
}

func TestGCPTokenProviderDefaultAccountOverridesMismatchedADC(t *testing.T) {
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		email := "personal@gmail.com"
		if tok == "work-adc-token" {
			email = "work@company.com"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"email": email})
	}))
	defer srv.Close()

	t.Run("mismatched ADC routes to gcloud for DefaultGCPAccount", func(t *testing.T) {
		var gotGcloudAccount string
		tp := NewGCPTokenProvider()
		tp.tokenInfoURL = srv.URL
		tp.httpClient = srv.Client()
		tp.defaultAccount = func() string { return "work@company.com" }
		tp.detectDefault = func(*credentials.DetectOptions) (*auth.Credentials, error) {
			return staticAuthCredentials("personal-adc-token"), nil
		}
		tp.resolveStored = func(context.Context, string) (string, error) { return "", nil }
		tp.gcloudTokenCmd = func(_ context.Context, account string) (cachedGCPToken, error) {
			gotGcloudAccount = account
			return cachedGCPToken{
				token:  "work-gcloud-token",
				email:  account,
				expiry: time.Now().Add(time.Hour),
			}, nil
		}

		tok, err := tp.Token(context.Background(), &config.GCPIAPConfig{})
		if err != nil {
			t.Fatalf("Token: %v", err)
		}
		if tok != "work-gcloud-token" {
			t.Fatalf("tok = %q, want work-gcloud-token", tok)
		}
		if gotGcloudAccount != "work@company.com" {
			t.Fatalf("gcloud account = %q, want work@company.com", gotGcloudAccount)
		}
	})

	t.Run("matching ADC is used without shelling out to gcloud", func(t *testing.T) {
		var gcloudCalls atomic.Int32
		tp := NewGCPTokenProvider()
		tp.tokenInfoURL = srv.URL
		tp.httpClient = srv.Client()
		tp.defaultAccount = func() string { return "work@company.com" }
		tp.detectDefault = func(*credentials.DetectOptions) (*auth.Credentials, error) {
			return staticAuthCredentials("work-adc-token"), nil
		}
		tp.gcloudTokenCmd = func(context.Context, string) (cachedGCPToken, error) {
			gcloudCalls.Add(1)
			return cachedGCPToken{token: "should-not-be-used"}, nil
		}

		tok, err := tp.Token(context.Background(), &config.GCPIAPConfig{})
		if err != nil {
			t.Fatalf("Token: %v", err)
		}
		if tok != "work-adc-token" {
			t.Fatalf("tok = %q, want work-adc-token", tok)
		}
		if gcloudCalls.Load() != 0 {
			t.Fatalf("gcloud invoked %d times when ADC matched DefaultGCPAccount", gcloudCalls.Load())
		}
	})
}

func TestFilterGcloudEnvAndResolveGcloudBinary(t *testing.T) {
	t.Run("filterGcloudEnv preserves CLOUDSDK, Windows, cert, and proxy vars and prepends PATH", func(t *testing.T) {
		in := []string{
			"HOME=/Users/dev",
			"Path=/usr/bin",
			"CLOUDSDK_CORE_PROJECT=my-proj",
			"CLOUDSDK_AUTH_ACCESS_TOKEN=keep",
			"APPDATA=C:\\Users\\dev\\AppData\\Roaming",
			"LOCALAPPDATA=C:\\Users\\dev\\AppData\\Local",
			"USERPROFILE=C:\\Users\\dev",
			"PATHEXT=.COM;.EXE;.CMD",
			"COMSPEC=C:\\Windows\\System32\\cmd.exe",
			"TEMP=C:\\Temp",
			"TMP=C:\\Temp",
			"SSL_CERT_FILE=/etc/ssl/cert.pem",
			"SSL_CERT_DIR=/etc/ssl/certs",
			"http_proxy=http://127.0.0.1:8080",
			"HTTPS_PROXY=http://127.0.0.1:8443",
			"no_proxy=localhost,127.0.0.1",
			"AWS_SECRET_ACCESS_KEY=should-be-dropped",
			"GITHUB_TOKEN=should-be-dropped",
		}
		got := filterGcloudEnv(in, "/opt/homebrew/bin")
		joined := strings.Join(got, "\n")

		for _, want := range []string{
			"Path=/opt/homebrew/bin" + string(os.PathListSeparator) + "/usr/bin",
			"CLOUDSDK_CORE_PROJECT=my-proj",
			"APPDATA=C:\\Users\\dev\\AppData\\Roaming",
			"LOCALAPPDATA=C:\\Users\\dev\\AppData\\Local",
			"USERPROFILE=C:\\Users\\dev",
			"PATHEXT=.COM;.EXE;.CMD",
			"COMSPEC=C:\\Windows\\System32\\cmd.exe",
			"TEMP=C:\\Temp",
			"TMP=C:\\Temp",
			"SSL_CERT_FILE=/etc/ssl/cert.pem",
			"SSL_CERT_DIR=/etc/ssl/certs",
			"http_proxy=http://127.0.0.1:8080",
			"HTTPS_PROXY=http://127.0.0.1:8443",
			"no_proxy=localhost,127.0.0.1",
		} {
			if !strings.Contains(joined, want) {
				t.Errorf("filtered env missing %q:\n%s", want, joined)
			}
		}
		for _, secret := range []string{"AWS_SECRET_ACCESS_KEY", "GITHUB_TOKEN"} {
			if strings.Contains(joined, secret) {
				t.Errorf("filtered env leaked %q", secret)
			}
		}
	})

	t.Run("resolveGcloudBinaryWith falls back to SDK candidate when LookPath fails", func(t *testing.T) {
		dir := t.TempDir()
		cand := filepath.Join(dir, "gcloud")
		if err := os.WriteFile(cand, []byte("#!/bin/sh\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		got, err := resolveGcloudBinaryWith(
			func(string) (string, error) { return "", errors.New("not in PATH") },
			[]string{filepath.Join(dir, "missing"), cand},
		)
		if err != nil {
			t.Fatalf("resolveGcloudBinaryWith: %v", err)
		}
		if got != cand {
			t.Fatalf("got %q, want %q", got, cand)
		}
	})
}

func TestGCPTokenProviderQuotaProjectAndCredentialMetadata(t *testing.T) {
	t.Setenv("GOOGLE_CLOUD_QUOTA_PROJECT", "")
	tp := NewGCPTokenProvider()
	tp.defaultAccount = func() string { return "" }
	tp.detectDefault = func(opts *credentials.DetectOptions) (*auth.Credentials, error) {
		hasUserInfo := false
		for _, s := range opts.Scopes {
			if s == gcpUserInfoEmailScope {
				hasUserInfo = true
			}
		}
		if !hasUserInfo {
			return nil, errors.New("missing userinfo.email scope")
		}
		return auth.NewCredentials(&auth.CredentialsOptions{
			TokenProvider: staticTokenProvider("adc-tok"),
			JSON:          []byte(`{"type":"authorized_user","client_email":"sa@proj.iam.gserviceaccount.com","quota_project_id":"quota-proj-42"}`),
		}), nil
	}

	qp := tp.QuotaProject(context.Background(), &config.GCPIAPConfig{})
	if qp != "quota-proj-42" {
		t.Fatalf("QuotaProject = %q, want quota-proj-42", qp)
	}
	email, err := tp.AccountEmail(context.Background(), &config.GCPIAPConfig{})
	if err != nil {
		t.Fatalf("AccountEmail: %v", err)
	}
	if email != "sa@proj.iam.gserviceaccount.com" {
		t.Fatalf("AccountEmail = %q, want sa@proj.iam.gserviceaccount.com", email)
	}

	t.Setenv("GOOGLE_CLOUD_QUOTA_PROJECT", "env-override-proj")
	if got := tp.QuotaProject(context.Background(), &config.GCPIAPConfig{}); got != "env-override-proj" {
		t.Fatalf("GOOGLE_CLOUD_QUOTA_PROJECT override = %q, want env-override-proj", got)
	}
}
