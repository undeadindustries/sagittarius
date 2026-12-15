package remote

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"cloud.google.com/go/auth"
	"cloud.google.com/go/auth/credentials"
	"golang.org/x/oauth2"

	"github.com/undeadindustries/sagittarius/internal/config"
)

const (
	gcpCloudPlatformScope   = "https://www.googleapis.com/auth/cloud-platform"
	gcpTokenRefreshSkew     = 5 * time.Minute
	gcpGcloudTokenTTL       = 50 * time.Minute
	gcpGcloudCmdTimeout     = 15 * time.Second
	gcpTokenInfoBaseURL     = "https://oauth2.googleapis.com/tokeninfo"
	maxADCEmailCacheEntries = 64
)

type cachedGCPToken struct {
	token  string
	email  string
	expiry time.Time
}

// GCPTokenProvider resolves and caches OAuth2 access tokens across multiple
// Google accounts using native credentials (CredentialsFile, OS keychain
// account bundles, ADC) with an optional cached `gcloud auth print-access-token`
// fallback for multi-account workstations.
type GCPTokenProvider struct {
	mu           sync.Mutex
	cache        map[string]cachedGCPToken
	adcEmailOnce map[[32]byte]string
	now          func() time.Time
	httpClient   *http.Client
	tokenInfoURL string

	// Test seams (default to real implementations).
	detectDefault  func(opts *credentials.DetectOptions) (*auth.Credentials, error)
	resolveStored  func(ctx context.Context, account string) (string, error)
	gcloudTokenCmd func(ctx context.Context, account string) (string, error)
}

var (
	gcpStoredResolverMu sync.RWMutex
	gcpStoredResolver   func(ctx context.Context, account string) (string, error)
)

// RegisterGCPAccountCredentialResolver registers the host secret-store lookup
// function used by GCPTokenProvider without introducing a package dependency
// from internal/remote onto internal/credentials (enforced by archtest).
func RegisterGCPAccountCredentialResolver(fn func(ctx context.Context, account string) (string, error)) {
	gcpStoredResolverMu.Lock()
	gcpStoredResolver = fn
	gcpStoredResolverMu.Unlock()
}

func resolveStoredGCPAccount(ctx context.Context, account string) (string, error) {
	gcpStoredResolverMu.RLock()
	fn := gcpStoredResolver
	gcpStoredResolverMu.RUnlock()
	if fn == nil {
		return "", nil
	}
	return fn(ctx, account)
}

// NewGCPTokenProvider constructs a multi-account GCP token provider.
func NewGCPTokenProvider() *GCPTokenProvider {
	return &GCPTokenProvider{
		cache:          make(map[string]cachedGCPToken),
		adcEmailOnce:   make(map[[32]byte]string),
		now:            time.Now,
		httpClient:     &http.Client{Timeout: 10 * time.Second},
		tokenInfoURL:   gcpTokenInfoBaseURL,
		detectDefault:  credentials.DetectDefault,
		resolveStored:  resolveStoredGCPAccount,
		gcloudTokenCmd: execGcloudAccessToken,
	}
}

func gcpTokenCacheKey(cfg *config.GCPIAPConfig) string {
	account := ""
	credsFile := ""
	if cfg != nil {
		account = strings.ToLower(strings.TrimSpace(cfg.Account))
		credsFile = strings.TrimSpace(cfg.CredentialsFile)
	}
	return account + "\x00" + credsFile
}

// Invalidate drops any cached access token matching cfg so the next Token call
// acquires a fresh credential (for example after an IAP 4004 close).
func (p *GCPTokenProvider) Invalidate(cfg *config.GCPIAPConfig) {
	key := gcpTokenCacheKey(cfg)
	p.mu.Lock()
	delete(p.cache, key)
	clear(p.adcEmailOnce)
	p.mu.Unlock()
}

func (p *GCPTokenProvider) Token(ctx context.Context, cfg *config.GCPIAPConfig) (string, error) {
	account := ""
	credsFile := ""
	if cfg != nil {
		account = strings.ToLower(strings.TrimSpace(cfg.Account))
		credsFile = strings.TrimSpace(cfg.CredentialsFile)
	}
	if strings.HasPrefix(account, "-") {
		return "", fmt.Errorf("%w: invalid gcp-iap account %q", ErrIAPAuthNonRetryable, cfg.Account)
	}
	cacheKey := gcpTokenCacheKey(cfg)

	p.mu.Lock()
	if c, ok := p.cache[cacheKey]; ok && c.token != "" && (c.expiry.IsZero() || c.expiry.After(p.now().Add(gcpTokenRefreshSkew))) {
		tok := c.token
		p.mu.Unlock()
		return tok, nil
	}
	p.mu.Unlock()

	var (
		tok   cachedGCPToken
		err   error
		tried []string
	)

	// 1. Explicit credentials file on host profile must fail closed instead of
	// falling back to ambient ADC or gcloud credentials.
	if credsFile != "" {
		tok, err = p.tokenFromFile(ctx, expandTildePath(credsFile))
		if err != nil {
			return "", fmt.Errorf("%w: load credentials file %q: %v", ErrIAPAuthNonRetryable, credsFile, err)
		}
		if tok.token == "" {
			return "", fmt.Errorf("%w: load credentials file %q: empty access token", ErrIAPAuthNonRetryable, credsFile)
		}
		p.storeCache(cacheKey, tok)
		return tok.token, nil
	}

	// 2. Per-account credential JSON stored in Sagittarius's OS keychain / encrypted store.
	if account != "" && p.resolveStored != nil {
		if raw, sErr := p.resolveStored(ctx, account); sErr == nil && strings.TrimSpace(raw) != "" {
			tried = append(tried, "sagittarius-keychain")
			tok, err = p.tokenFromJSON(ctx, []byte(raw))
			if err == nil && tok.token != "" {
				p.storeCache(cacheKey, tok)
				return tok.token, nil
			}
		}
	}

	// 3. Standard Application Default Credentials when account is empty or matches ADC email.
	tried = append(tried, "ADC")
	adcTok, adcErr := p.tokenFromDetect(ctx, &credentials.DetectOptions{
		Scopes: []string{gcpCloudPlatformScope},
	})
	if adcErr == nil && adcTok.token != "" {
		if account == "" {
			p.storeCache(cacheKey, adcTok)
			return adcTok.token, nil
		}
		adcEmail := p.resolveEmailForToken(ctx, adcTok.token)
		if strings.EqualFold(adcEmail, account) {
			adcTok.email = adcEmail
			p.storeCache(cacheKey, adcTok)
			return adcTok.token, nil
		}
	}

	// 4. Multi-account workstation fallback: cached `gcloud auth print-access-token <account>`.
	if p.gcloudTokenCmd != nil {
		tried = append(tried, "gcloud")
		gTok, gErr := p.gcloudTokenCmd(ctx, account)
		if gErr == nil && strings.TrimSpace(gTok) != "" {
			res := cachedGCPToken{
				token:  strings.TrimSpace(gTok),
				email:  account,
				expiry: p.now().Add(gcpGcloudTokenTTL),
			}
			p.storeCache(cacheKey, res)
			return res.token, nil
		}
		if gErr != nil {
			err = gErr
		}
	}

	if err == nil {
		err = adcErr
	}
	if account != "" {
		return "", fmt.Errorf("%w: no Google Cloud credentials for account %q (tried %s): %v; run `gcloud auth login %s` or configure credentialsFile",
			ErrIAPAuthNonRetryable, account, strings.Join(tried, ", "), err, account)
	}
	return "", fmt.Errorf("%w: no Google Cloud credentials found (tried %s): %v; run `gcloud auth application-default login`",
		ErrIAPAuthNonRetryable, strings.Join(tried, ", "), err)
}

// TokenSource returns a standard oauth2.TokenSource backed by p for cfg.
func (p *GCPTokenProvider) TokenSource(ctx context.Context, cfg *config.GCPIAPConfig) oauth2.TokenSource {
	return oauth2.ReuseTokenSource(nil, &gcpOAuthTokenSource{
		ctx:      ctx,
		provider: p,
		cfg:      cfg,
	})
}

// AccountEmail returns the email associated with the token resolved for cfg,
// falling back to cfg.Account or querying OAuth tokeninfo once if needed.
func (p *GCPTokenProvider) AccountEmail(ctx context.Context, cfg *config.GCPIAPConfig) (string, error) {
	if cfg != nil && strings.TrimSpace(cfg.Account) != "" {
		return strings.TrimSpace(cfg.Account), nil
	}
	tok, err := p.Token(ctx, cfg)
	if err != nil {
		return "", err
	}
	email := p.resolveEmailForToken(ctx, tok)
	if email == "" {
		return "", fmt.Errorf("could not determine Google account email for OS Login (set iap.account on the host profile)")
	}
	return email, nil
}

func (p *GCPTokenProvider) tokenFromFile(ctx context.Context, path string) (cachedGCPToken, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return cachedGCPToken{}, fmt.Errorf("read credentialsFile %q: %w", path, err)
	}
	return p.tokenFromJSON(ctx, raw)
}

func (p *GCPTokenProvider) tokenFromJSON(ctx context.Context, raw []byte) (cachedGCPToken, error) {
	var envelope struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return cachedGCPToken{}, fmt.Errorf("parse GCP credentials JSON: %w", err)
	}
	credType := credentials.CredType(strings.TrimSpace(envelope.Type))
	switch credType {
	case credentials.ServiceAccount, credentials.AuthorizedUser, credentials.ImpersonatedServiceAccount:
	default:
		return cachedGCPToken{}, fmt.Errorf("unsupported GCP credential type %q (expected service_account or authorized_user)", envelope.Type)
	}
	c, err := credentials.NewCredentialsFromJSON(credType, raw, &credentials.DetectOptions{
		Scopes: []string{gcpCloudPlatformScope},
	})
	if err != nil {
		return cachedGCPToken{}, err
	}
	tok, err := c.Token(ctx)
	if err != nil {
		return cachedGCPToken{}, err
	}
	return cachedGCPToken{
		token:  tok.Value,
		expiry: tok.Expiry,
	}, nil
}

func (p *GCPTokenProvider) tokenFromDetect(ctx context.Context, opts *credentials.DetectOptions) (cachedGCPToken, error) {
	detect := p.detectDefault
	if detect == nil {
		detect = credentials.DetectDefault
	}
	c, err := detect(opts)
	if err != nil {
		return cachedGCPToken{}, err
	}
	tok, err := c.Token(ctx)
	if err != nil {
		return cachedGCPToken{}, err
	}
	return cachedGCPToken{
		token:  tok.Value,
		expiry: tok.Expiry,
	}, nil
}

func (p *GCPTokenProvider) storeCache(key string, tok cachedGCPToken) {
	p.mu.Lock()
	p.cache[key] = tok
	p.mu.Unlock()
}

func (p *GCPTokenProvider) resolveEmailForToken(ctx context.Context, accessToken string) string {
	if accessToken == "" {
		return ""
	}
	digest := sha256.Sum256([]byte(accessToken))
	p.mu.Lock()
	if email, ok := p.adcEmailOnce[digest]; ok {
		p.mu.Unlock()
		return email
	}
	p.mu.Unlock()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.tokenInfoURL, nil)
	if err != nil {
		return ""
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	resp, err := p.httpClient.Do(req)
	if err != nil {
		return ""
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	var payload struct {
		Email string `json:"email"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return ""
	}
	email := strings.TrimSpace(payload.Email)
	if email != "" {
		p.mu.Lock()
		if len(p.adcEmailOnce) >= maxADCEmailCacheEntries {
			clear(p.adcEmailOnce)
		}
		p.adcEmailOnce[digest] = email
		p.mu.Unlock()
	}
	return email
}

type gcpOAuthTokenSource struct {
	ctx      context.Context
	provider *GCPTokenProvider
	cfg      *config.GCPIAPConfig
}

func (s *gcpOAuthTokenSource) Token() (*oauth2.Token, error) {
	val, err := s.provider.Token(s.ctx, s.cfg)
	if err != nil {
		return nil, err
	}
	return &oauth2.Token{
		AccessToken: val,
		TokenType:   "Bearer",
		Expiry:      s.provider.now().Add(gcpGcloudTokenTTL),
	}, nil
}

func execGcloudAccessToken(ctx context.Context, account string) (string, error) {
	trimmedAccount := strings.TrimSpace(account)
	if strings.HasPrefix(trimmedAccount, "-") {
		return "", fmt.Errorf("%w: invalid gcloud account %q", ErrIAPAuthNonRetryable, account)
	}
	if _, err := exec.LookPath("gcloud"); err != nil {
		return "", fmt.Errorf("gcloud CLI not found in PATH")
	}
	cmdCtx, cancel := context.WithTimeout(ctx, gcpGcloudCmdTimeout)
	defer cancel()

	args := []string{"auth", "print-access-token"}
	if trimmedAccount != "" {
		args = append(args, "--", trimmedAccount)
	}
	cmd := exec.CommandContext(cmdCtx, "gcloud", args...)
	cmd.Env = scrubbedGcloudEnv()

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return "", fmt.Errorf("gcloud auth print-access-token timed out")
		}
		return "", fmt.Errorf("gcloud auth print-access-token: %s", msg)
	}
	tok := strings.TrimSpace(stdout.String())
	if tok == "" {
		return "", errors.New("gcloud returned an empty access token")
	}
	return tok, nil
}

func scrubbedGcloudEnv() []string {
	out := make([]string, 0, 8)
	for _, entry := range os.Environ() {
		k, _, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		switch k {
		case "HOME", "PATH", "USER", "LOGNAME", "TMPDIR", "SYSTEMROOT",
			"CLOUDSDK_CONFIG", "CLOUDSDK_PYTHON", "HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY":
			out = append(out, entry)
		}
	}
	return out
}

func expandTildePath(p string) string {
	if strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return filepath.Join(home, p[2:])
		}
	}
	return p
}
