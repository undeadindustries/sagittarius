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
	"runtime"
	"strings"
	"sync"
	"time"

	"cloud.google.com/go/auth"
	"cloud.google.com/go/auth/credentials"
	"golang.org/x/oauth2"

	"github.com/undeadindustries/sagittarius/internal/config"
)

const (
	gcpCloudPlatformScope    = "https://www.googleapis.com/auth/cloud-platform"
	gcpUserInfoEmailScope    = "https://www.googleapis.com/auth/userinfo.email"
	gcpTokenRefreshSkew      = 5 * time.Minute
	gcpShortTokenRefreshSkew = 30 * time.Second
	gcpGcloudFallbackTTL     = 4 * time.Minute
	gcpGcloudCmdTimeout      = 15 * time.Second
	gcpTokenInfoBaseURL      = "https://oauth2.googleapis.com/tokeninfo"
	maxADCEmailCacheEntries  = 64
)

type cachedGCPToken struct {
	token        string
	email        string
	quotaProject string
	expiry       time.Time
	refreshAt    time.Time
}

func computeTokenRefreshAt(now, expiry time.Time) time.Time {
	if expiry.IsZero() {
		return time.Time{}
	}
	rem := expiry.Sub(now)
	if rem > 2*gcpTokenRefreshSkew {
		return expiry.Add(-gcpTokenRefreshSkew)
	}
	if rem > gcpShortTokenRefreshSkew {
		return expiry.Add(-gcpShortTokenRefreshSkew)
	}
	return expiry
}

func (c cachedGCPToken) isFresh(now time.Time) bool {
	if c.token == "" {
		return false
	}
	if c.expiry.IsZero() {
		return true
	}
	if !c.refreshAt.IsZero() {
		return c.refreshAt.After(now)
	}
	return c.expiry.After(now.Add(gcpTokenRefreshSkew))
}

// GCPTokenProvider resolves and caches OAuth2 access tokens across multiple
// Google accounts using native credentials (CredentialsFile, OS keychain
// account bundles, ADC) with an optional cached `gcloud config config-helper` /
// `gcloud auth print-access-token` fallback for multi-account workstations.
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
	gcloudTokenCmd func(ctx context.Context, account string) (cachedGCPToken, error)
	defaultAccount func() string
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
		defaultAccount: DefaultGCPAccount,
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
	entry, err := p.tokenEntry(ctx, cfg)
	if err != nil {
		return "", err
	}
	return entry.token, nil
}

func (p *GCPTokenProvider) tokenEntry(ctx context.Context, cfg *config.GCPIAPConfig) (cachedGCPToken, error) {
	account := ""
	credsFile := ""
	if cfg != nil {
		account = strings.ToLower(strings.TrimSpace(cfg.Account))
		credsFile = strings.TrimSpace(cfg.CredentialsFile)
	}
	if strings.HasPrefix(account, "-") {
		return cachedGCPToken{}, fmt.Errorf("%w: invalid gcp-iap account %q", ErrIAPAuthNonRetryable, cfg.Account)
	}
	cacheKey := gcpTokenCacheKey(cfg)

	p.mu.Lock()
	if c, ok := p.cache[cacheKey]; ok && c.isFresh(p.now()) {
		p.mu.Unlock()
		return c, nil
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
			return cachedGCPToken{}, fmt.Errorf("%w: load credentials file %q: %w", ErrIAPAuthNonRetryable, credsFile, err)
		}
		if tok.token == "" {
			return cachedGCPToken{}, fmt.Errorf("%w: load credentials file %q: empty access token", ErrIAPAuthNonRetryable, credsFile)
		}
		p.storeCache(cacheKey, tok)
		return tok, nil
	}

	// 2. Per-account credential JSON stored in Sagittarius's OS keychain / encrypted store.
	if account != "" && p.resolveStored != nil {
		if raw, sErr := p.resolveStored(ctx, account); sErr == nil && strings.TrimSpace(raw) != "" {
			tried = append(tried, "sagittarius-keychain")
			tok, err = p.tokenFromJSON(ctx, []byte(raw))
			if err == nil && tok.token != "" {
				if tok.email == "" {
					tok.email = account
				}
				p.storeCache(cacheKey, tok)
				return tok, nil
			}
		}
	}

	// Determine the user's active gcloud account when no explicit account,
	// credentialsFile, or GOOGLE_APPLICATION_CREDENTIALS override is set so a
	// stale ADC belonging to a different Google identity is not silently reused.
	var defaultAcct string
	if account == "" && credsFile == "" && strings.TrimSpace(os.Getenv("GOOGLE_APPLICATION_CREDENTIALS")) == "" {
		fn := p.defaultAccount
		if fn == nil {
			fn = DefaultGCPAccount
		}
		if cand := strings.ToLower(strings.TrimSpace(fn())); cand != "" && !strings.HasPrefix(cand, "-") {
			defaultAcct = cand
		}
	}

	// 3. Standard Application Default Credentials when account is empty or matches ADC email.
	tried = append(tried, "ADC")
	adcTok, adcErr := p.tokenFromDetect(ctx, &credentials.DetectOptions{
		Scopes: []string{gcpCloudPlatformScope, gcpUserInfoEmailScope},
	})
	if adcErr == nil && adcTok.token != "" {
		switch {
		case account != "":
			adcEmail := adcTok.email
			if adcEmail == "" {
				adcEmail = p.resolveEmailForToken(ctx, adcTok.token)
			}
			if strings.EqualFold(adcEmail, account) {
				adcTok.email = adcEmail
				p.storeCache(cacheKey, adcTok)
				return adcTok, nil
			}
		case defaultAcct != "":
			adcEmail := adcTok.email
			if adcEmail == "" {
				adcEmail = p.resolveEmailForToken(ctx, adcTok.token)
			}
			if adcEmail == "" || strings.EqualFold(adcEmail, defaultAcct) {
				if adcEmail != "" {
					adcTok.email = adcEmail
				}
				p.storeCache(cacheKey, adcTok)
				return adcTok, nil
			}
			// ADC belongs to a different identity than the active gcloud account;
			// route through Sagittarius's keychain / gcloud for defaultAcct below.
		default:
			p.storeCache(cacheKey, adcTok)
			return adcTok, nil
		}
	}

	// 3b. When ADC did not match DefaultGCPAccount(), try stored keychain bundle
	// for DefaultGCPAccount() before shelling out to gcloud.
	if account == "" && defaultAcct != "" && p.resolveStored != nil {
		if raw, sErr := p.resolveStored(ctx, defaultAcct); sErr == nil && strings.TrimSpace(raw) != "" {
			tried = append(tried, "sagittarius-keychain")
			tok, err = p.tokenFromJSON(ctx, []byte(raw))
			if err == nil && tok.token != "" {
				if tok.email == "" {
					tok.email = defaultAcct
				}
				p.storeCache(cacheKey, tok)
				return tok, nil
			}
		}
	}

	// 4. Multi-account workstation fallback: cached `gcloud config config-helper`
	// (falling back to `gcloud auth print-access-token`).
	gcloudAccount := account
	if gcloudAccount == "" {
		gcloudAccount = defaultAcct
	}
	if p.gcloudTokenCmd != nil {
		tried = append(tried, "gcloud")
		gTok, gErr := p.gcloudTokenCmd(ctx, gcloudAccount)
		if gErr == nil && strings.TrimSpace(gTok.token) != "" {
			gTok.token = strings.TrimSpace(gTok.token)
			if gTok.email == "" {
				gTok.email = gcloudAccount
			}
			if gTok.expiry.IsZero() {
				gTok.expiry = p.now().Add(gcpGcloudFallbackTTL)
			}
			p.storeCache(cacheKey, gTok)
			return gTok, nil
		}
		if gErr != nil {
			err = gErr
		}
	}

	if err == nil {
		err = adcErr
	}
	if gcloudAccount != "" {
		return cachedGCPToken{}, fmt.Errorf("%w: no Google Cloud credentials for account %q (tried %s): %w; run `gcloud auth login %s` or configure credentialsFile",
			ErrIAPAuthNonRetryable, gcloudAccount, strings.Join(tried, ", "), err, gcloudAccount)
	}
	return cachedGCPToken{}, fmt.Errorf("%w: no Google Cloud credentials found (tried %s): %w; run `gcloud auth application-default login`",
		ErrIAPAuthNonRetryable, strings.Join(tried, ", "), err)
}

// QuotaProject returns the quota project ID associated with cfg from
// GOOGLE_CLOUD_QUOTA_PROJECT or the resolved credential JSON / ADC metadata
// without invoking network token refreshes or shelling out to gcloud.
func (p *GCPTokenProvider) QuotaProject(ctx context.Context, cfg *config.GCPIAPConfig) string {
	if qp := strings.TrimSpace(os.Getenv("GOOGLE_CLOUD_QUOTA_PROJECT")); qp != "" {
		return qp
	}
	cacheKey := gcpTokenCacheKey(cfg)
	p.mu.Lock()
	c, ok := p.cache[cacheKey]
	p.mu.Unlock()
	if ok {
		return strings.TrimSpace(c.quotaProject)
	}
	if cfg != nil {
		if credsFile := strings.TrimSpace(cfg.CredentialsFile); credsFile != "" {
			if raw, err := os.ReadFile(expandTildePath(credsFile)); err == nil {
				_, qp := parseCredentialMetadata(raw)
				return qp
			}
			return ""
		}
		if acc := strings.ToLower(strings.TrimSpace(cfg.Account)); acc != "" && p.resolveStored != nil {
			if raw, err := p.resolveStored(ctx, acc); err == nil && strings.TrimSpace(raw) != "" {
				_, qp := parseCredentialMetadata([]byte(raw))
				if qp != "" {
					return qp
				}
			}
		}
	}
	detect := p.detectDefault
	if detect == nil {
		detect = credentials.DetectDefault
	}
	creds, err := detect(&credentials.DetectOptions{
		Scopes: []string{gcpCloudPlatformScope, gcpUserInfoEmailScope},
	})
	if err != nil || creds == nil {
		return ""
	}
	_, qp := parseCredentialMetadata(creds.JSON())
	if qp == "" {
		if detectedQP, qErr := creds.QuotaProjectID(ctx); qErr == nil {
			qp = strings.TrimSpace(detectedQP)
		}
	}
	return qp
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
// preferring cfg.Account and cached credential metadata before querying OAuth
// tokeninfo once if needed.
func (p *GCPTokenProvider) AccountEmail(ctx context.Context, cfg *config.GCPIAPConfig) (string, error) {
	if cfg != nil && strings.TrimSpace(cfg.Account) != "" {
		return strings.TrimSpace(cfg.Account), nil
	}
	entry, err := p.tokenEntry(ctx, cfg)
	if err != nil {
		return "", err
	}
	if email := strings.TrimSpace(entry.email); email != "" {
		return email, nil
	}
	email := p.resolveEmailForToken(ctx, entry.token)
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

func parseCredentialMetadata(raw []byte) (clientEmail, quotaProject string) {
	if len(raw) == 0 {
		return "", ""
	}
	var meta struct {
		ClientEmail    string `json:"client_email"`
		QuotaProjectID string `json:"quota_project_id"`
	}
	if err := json.Unmarshal(raw, &meta); err != nil {
		return "", ""
	}
	return strings.TrimSpace(meta.ClientEmail), strings.TrimSpace(meta.QuotaProjectID)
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
		Scopes: []string{gcpCloudPlatformScope, gcpUserInfoEmailScope},
	})
	if err != nil {
		return cachedGCPToken{}, err
	}
	tok, err := c.Token(ctx)
	if err != nil {
		return cachedGCPToken{}, err
	}
	email, quotaProj := parseCredentialMetadata(raw)
	if quotaProj == "" {
		if qp, qErr := c.QuotaProjectID(ctx); qErr == nil {
			quotaProj = strings.TrimSpace(qp)
		}
	}
	return cachedGCPToken{
		token:        tok.Value,
		email:        email,
		quotaProject: quotaProj,
		expiry:       tok.Expiry,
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
	email, quotaProj := parseCredentialMetadata(c.JSON())
	if quotaProj == "" {
		if qp, qErr := c.QuotaProjectID(ctx); qErr == nil {
			quotaProj = strings.TrimSpace(qp)
		}
	}
	return cachedGCPToken{
		token:        tok.Value,
		email:        email,
		quotaProject: quotaProj,
		expiry:       tok.Expiry,
	}, nil
}

func (p *GCPTokenProvider) storeCache(key string, tok cachedGCPToken) {
	if tok.refreshAt.IsZero() && !tok.expiry.IsZero() {
		tok.refreshAt = computeTokenRefreshAt(p.now(), tok.expiry)
	}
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
	entry, err := s.provider.tokenEntry(s.ctx, s.cfg)
	if err != nil {
		return nil, err
	}
	return &oauth2.Token{
		AccessToken: entry.token,
		TokenType:   "Bearer",
		Expiry:      entry.expiry,
	}, nil
}

// resolveGcloudBinary locates the gcloud CLI binary on PATH or in standard
// macOS/Linux/Windows Google Cloud SDK install locations so desktop GUI apps
// launched under launchd's minimal PATH still find gcloud.
func resolveGcloudBinary() (string, error) {
	return resolveGcloudBinaryWith(exec.LookPath, defaultGcloudCandidatePaths())
}

func resolveGcloudBinaryWith(lookPath func(string) (string, error), candidates []string) (string, error) {
	if lookPath != nil {
		if p, err := lookPath("gcloud"); err == nil && strings.TrimSpace(p) != "" {
			return p, nil
		}
	}
	for _, cand := range candidates {
		if strings.TrimSpace(cand) == "" {
			continue
		}
		info, err := os.Stat(cand)
		if err != nil || info.IsDir() {
			continue
		}
		if runtime.GOOS != "windows" && info.Mode()&0o111 == 0 {
			continue
		}
		return cand, nil
	}
	return "", fmt.Errorf("gcloud CLI not found in PATH or standard Google Cloud SDK locations")
}

func defaultGcloudCandidatePaths() []string {
	var paths []string
	home, _ := os.UserHomeDir()
	if runtime.GOOS == "windows" {
		if localAppData := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); localAppData != "" {
			paths = append(paths, filepath.Join(localAppData, "Google", "Cloud SDK", "google-cloud-sdk", "bin", "gcloud.cmd"))
		}
		if pf86 := strings.TrimSpace(os.Getenv("ProgramFiles(x86)")); pf86 != "" {
			paths = append(paths, filepath.Join(pf86, "Google", "Cloud SDK", "google-cloud-sdk", "bin", "gcloud.cmd"))
		}
		if pf := strings.TrimSpace(os.Getenv("ProgramFiles")); pf != "" {
			paths = append(paths, filepath.Join(pf, "Google", "Cloud SDK", "google-cloud-sdk", "bin", "gcloud.cmd"))
		}
		if strings.TrimSpace(home) != "" {
			paths = append(paths, filepath.Join(home, "google-cloud-sdk", "bin", "gcloud.cmd"))
		}
		return paths
	}
	if strings.TrimSpace(home) != "" {
		paths = append(paths, filepath.Join(home, "google-cloud-sdk", "bin", "gcloud"))
	}
	paths = append(paths,
		"/opt/homebrew/bin/gcloud",
		"/opt/homebrew/share/google-cloud-sdk/bin/gcloud",
		"/usr/local/bin/gcloud",
		"/usr/local/share/google-cloud-sdk/bin/gcloud",
		"/snap/bin/gcloud",
	)
	return paths
}

func execGcloudAccessToken(ctx context.Context, account string) (cachedGCPToken, error) {
	trimmedAccount := strings.TrimSpace(account)
	if strings.HasPrefix(trimmedAccount, "-") {
		return cachedGCPToken{}, fmt.Errorf("%w: invalid gcloud account %q", ErrIAPAuthNonRetryable, account)
	}
	gcloudBin, err := resolveGcloudBinary()
	if err != nil {
		return cachedGCPToken{}, err
	}
	env := filterGcloudEnv(os.Environ(), filepath.Dir(gcloudBin))

	// Primary path: `gcloud config config-helper --format=json` returns the
	// exact RFC3339 token_expiry alongside the access token and active account.
	helperTok, helperErr := runGcloudConfigHelper(ctx, gcloudBin, env, trimmedAccount)
	if helperErr == nil && helperTok.token != "" && !helperTok.expiry.IsZero() {
		return helperTok, nil
	}

	// Fallback: `gcloud auth print-access-token` with a conservative 4-minute
	// TTL so cached tokens never outlive their actual server-side lifetime.
	fallbackTok, fallbackErr := runGcloudPrintAccessToken(ctx, gcloudBin, env, trimmedAccount)
	if fallbackErr == nil {
		return fallbackTok, nil
	}
	if helperErr == nil && helperTok.token != "" {
		helperTok.expiry = time.Now().Add(gcpGcloudFallbackTTL)
		return helperTok, nil
	}
	return cachedGCPToken{}, fallbackErr
}

func runGcloudConfigHelper(ctx context.Context, gcloudBin string, env []string, account string) (cachedGCPToken, error) {
	cmdCtx, cancel := context.WithTimeout(ctx, gcpGcloudCmdTimeout)
	defer cancel()

	args := []string{"config", "config-helper", "--format=json"}
	if account != "" {
		args = append(args, "--account="+account)
	}
	cmd := exec.CommandContext(cmdCtx, gcloudBin, args...)
	cmd.Env = env

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return cachedGCPToken{}, fmt.Errorf("gcloud config config-helper: %s", msg)
	}

	var resp struct {
		Configuration struct {
			Properties struct {
				Core struct {
					Account string `json:"account"`
				} `json:"core"`
			} `json:"properties"`
		} `json:"configuration"`
		Credential struct {
			AccessToken string `json:"access_token"`
			TokenExpiry string `json:"token_expiry"`
		} `json:"credential"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &resp); err != nil {
		return cachedGCPToken{}, fmt.Errorf("parse gcloud config-helper JSON: %w", err)
	}
	tok := strings.TrimSpace(resp.Credential.AccessToken)
	if tok == "" {
		return cachedGCPToken{}, errors.New("gcloud config-helper returned an empty access token")
	}
	email := account
	if email == "" {
		email = strings.TrimSpace(resp.Configuration.Properties.Core.Account)
	}
	var expiry time.Time
	if rawExp := strings.TrimSpace(resp.Credential.TokenExpiry); rawExp != "" {
		if parsed, pErr := time.Parse(time.RFC3339Nano, rawExp); pErr == nil {
			expiry = parsed
		} else if parsed, pErr := time.Parse(time.RFC3339, rawExp); pErr == nil {
			expiry = parsed
		}
	}
	return cachedGCPToken{
		token:  tok,
		email:  email,
		expiry: expiry,
	}, nil
}

func runGcloudPrintAccessToken(ctx context.Context, gcloudBin string, env []string, account string) (cachedGCPToken, error) {
	cmdCtx, cancel := context.WithTimeout(ctx, gcpGcloudCmdTimeout)
	defer cancel()

	args := []string{"auth", "print-access-token"}
	if account != "" {
		args = append(args, "--", account)
	}
	cmd := exec.CommandContext(cmdCtx, gcloudBin, args...)
	cmd.Env = env

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return cachedGCPToken{}, fmt.Errorf("gcloud auth print-access-token timed out")
		}
		return cachedGCPToken{}, fmt.Errorf("gcloud auth print-access-token: %s", msg)
	}
	tok := strings.TrimSpace(stdout.String())
	if tok == "" {
		return cachedGCPToken{}, errors.New("gcloud returned an empty access token")
	}
	return cachedGCPToken{
		token:  tok,
		email:  account,
		expiry: time.Now().Add(gcpGcloudFallbackTTL),
	}, nil
}

func filterGcloudEnv(environ []string, extraPathDir string) []string {
	out := make([]string, 0, 16)
	pathIdx := -1
	for _, entry := range environ {
		k, _, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		upper := strings.ToUpper(k)
		keep := strings.HasPrefix(upper, "CLOUDSDK_")
		if !keep {
			switch upper {
			case "HOME", "PATH", "USER", "LOGNAME", "TMPDIR", "SYSTEMROOT",
				"APPDATA", "LOCALAPPDATA", "USERPROFILE", "PATHEXT", "COMSPEC", "TEMP", "TMP",
				"SSL_CERT_FILE", "SSL_CERT_DIR",
				"HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY":
				keep = true
			}
		}
		if !keep {
			continue
		}
		if upper == "PATH" {
			pathIdx = len(out)
		}
		out = append(out, entry)
	}
	if dir := strings.TrimSpace(extraPathDir); dir != "" {
		if pathIdx >= 0 {
			k, v, _ := strings.Cut(out[pathIdx], "=")
			if v == "" {
				out[pathIdx] = k + "=" + dir
			} else {
				out[pathIdx] = k + "=" + dir + string(os.PathListSeparator) + v
			}
		} else {
			out = append(out, "PATH="+dir)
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
