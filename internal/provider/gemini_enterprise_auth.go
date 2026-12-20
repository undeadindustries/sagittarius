package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"cloud.google.com/go/auth"
	"cloud.google.com/go/auth/credentials"
	"cloud.google.com/go/auth/httptransport"

	creds "github.com/undeadindustries/sagittarius/internal/credentials"
)

const (
	gcloudADCFileName = "application_default_credentials.json"
	// Enterprise credential sources reported in connection summaries.
	EnterpriseSourceFile                = "user credentials file"
	EnterpriseSourceADC                 = "Application Default Credentials"
	errEnterpriseServiceAccountRejected = "gemini Enterprise requires human user OAuth/ADC credentials (service accounts cannot consume a per-user Gemini Enterprise license); run 'gcloud auth application-default login'"
)

var (
	// Test seams for offline unit testing without probing GCE metadata or
	// hitting oauth2.googleapis.com over the network.
	detectEnterpriseCredentials = detectLocalEnterpriseADC
	enterpriseTokenURL          string
	enterpriseTokenHTTPClient   *http.Client
)

type credentialTypeProbe struct {
	Type                           string `json:"type"`
	ServiceAccountImpersonationURL string `json:"service_account_impersonation_url"`
}

// WellKnownGcloudADCPath returns the local gcloud Application Default
// Credentials file path ($CLOUDSDK_CONFIG/application_default_credentials.json,
// %APPDATA%\gcloud\application_default_credentials.json on Windows, or
// ~/.config/gcloud/application_default_credentials.json on POSIX) without
// probing GCE metadata servers.
func WellKnownGcloudADCPath() string {
	if cfgDir := strings.TrimSpace(os.Getenv(envCloudSDKConfig)); cfgDir != "" {
		return filepath.Join(cfgDir, gcloudADCFileName)
	}
	if runtime.GOOS == "windows" {
		appData := strings.TrimSpace(os.Getenv("APPDATA"))
		if appData == "" {
			return ""
		}
		return filepath.Join(appData, "gcloud", gcloudADCFileName)
	}
	home := strings.TrimSpace(os.Getenv("HOME"))
	if home == "" {
		h, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		home = h
	}
	return filepath.Join(home, ".config", "gcloud", gcloudADCFileName)
}

// IsHumanEnterpriseCredentialJSON reports whether raw is a valid Google user
// credential JSON payload (authorized_user, external_account, or
// external_account_authorized_user) that does not impersonate a service account.
func IsHumanEnterpriseCredentialJSON(raw []byte) bool {
	_, err := parseHumanEnterpriseCredentialType("credentials", raw)
	return err == nil
}

func rejectServiceAccountCredentialsJSON(raw []byte) error {
	var probe credentialTypeProbe
	if err := json.Unmarshal(raw, &probe); err != nil {
		return nil
	}
	if strings.TrimSpace(probe.ServiceAccountImpersonationURL) != "" {
		return errors.New(errEnterpriseServiceAccountRejected)
	}
	switch credentials.CredType(strings.TrimSpace(probe.Type)) {
	case credentials.ServiceAccount, credentials.ImpersonatedServiceAccount, credentials.GDCHServiceAccount:
		return errors.New(errEnterpriseServiceAccountRejected)
	default:
		return nil
	}
}

func parseHumanEnterpriseCredentialType(sourceLabel string, raw []byte) (credentials.CredType, error) {
	var probe credentialTypeProbe
	if err := json.Unmarshal(raw, &probe); err != nil {
		return "", fmt.Errorf("%s: invalid JSON: %w", sourceLabel, err)
	}
	if strings.TrimSpace(probe.ServiceAccountImpersonationURL) != "" {
		return "", errors.New(errEnterpriseServiceAccountRejected)
	}
	credType := credentials.CredType(strings.TrimSpace(probe.Type))
	switch credType {
	case credentials.ServiceAccount, credentials.ImpersonatedServiceAccount, credentials.GDCHServiceAccount:
		return "", errors.New(errEnterpriseServiceAccountRejected)
	case credentials.AuthorizedUser, credentials.ExternalAccount, credentials.ExternalAccountAuthorizedUser:
		return credType, nil
	default:
		return "", fmt.Errorf(
			"%s has unsupported type %q (expected %q or %q; run 'gcloud auth application-default login')",
			sourceLabel, probe.Type, credentials.AuthorizedUser, credentials.ExternalAccount,
		)
	}
}

func detectLocalEnterpriseADC(opts *credentials.DetectOptions) (*auth.Credentials, error) {
	adcPath := strings.TrimSpace(os.Getenv(envGoogleAppCredentials))
	var sourceLabel string
	if adcPath != "" {
		sourceLabel = envGoogleAppCredentials + " " + adcPath
	} else {
		adcPath = WellKnownGcloudADCPath()
		if adcPath == "" {
			return nil, fmt.Errorf(
				"no Google user credentials for Gemini Enterprise: run `gcloud auth application-default login`: %w",
				creds.ErrAPIKeyMissing,
			)
		}
		sourceLabel = "gcloud ADC file " + adcPath
	}
	raw, err := os.ReadFile(adcPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf(
				"no Google user credentials for Gemini Enterprise: run `gcloud auth application-default login`: %w: %w",
				creds.ErrAPIKeyMissing, err,
			)
		}
		return nil, fmt.Errorf("read %s: %w", sourceLabel, err)
	}
	if err := rejectServiceAccountCredentialsJSON(raw); err != nil {
		return nil, err
	}
	credType, err := parseHumanEnterpriseCredentialType(sourceLabel, raw)
	if err != nil {
		return nil, err
	}
	c, err := credentials.NewCredentialsFromJSON(credType, raw, opts)
	if err != nil {
		return nil, fmt.Errorf("load %s: %w", sourceLabel, err)
	}
	return c, nil
}

func loadEnterpriseCredentialsFile(rawPath string, opts *credentials.DetectOptions) (*auth.Credentials, error) {
	path, err := ExpandCredentialsPath(rawPath)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("read Gemini Enterprise credentials file: %w: %w", creds.ErrAPIKeyMissing, err)
		}
		return nil, fmt.Errorf("read Gemini Enterprise credentials file: %w", err)
	}
	if err := rejectServiceAccountCredentialsJSON(raw); err != nil {
		return nil, err
	}
	credType, err := parseHumanEnterpriseCredentialType("credentials file "+path, raw)
	if err != nil {
		return nil, err
	}
	c, err := credentials.NewCredentialsFromJSON(credType, raw, opts)
	if err != nil {
		return nil, fmt.Errorf("load Gemini Enterprise credentials file %s: %w", path, err)
	}
	return c, nil
}

// NewHTTPClient builds an *http.Client using httptransport.NewClient with
// newProviderTransport() and X-Goog-User-Project set to QuotaProject (falling
// back to Project).
func (conn GeminiEnterpriseConnection) NewHTTPClient(ctx context.Context) (*http.Client, error) {
	baseRT := conn.transport
	if baseRT == nil {
		baseRT = sharedProviderTransport()
	}
	if conn.credentials == nil {
		if conn.transport != nil {
			return &http.Client{Transport: conn.transport}, nil
		}
		return nil, fmt.Errorf(
			"no Google user credentials for Gemini Enterprise: run `gcloud auth application-default login`: %w",
			creds.ErrAPIKeyMissing,
		)
	}
	quotaProject := strings.TrimSpace(conn.QuotaProject)
	if qp, err := conn.credentials.QuotaProjectID(ctx); err == nil && strings.TrimSpace(qp) != "" {
		quotaProject = strings.TrimSpace(qp)
	}
	if quotaProject == "" {
		quotaProject = strings.TrimSpace(conn.Project)
	}

	hdr := make(http.Header, 1)
	if quotaProject != "" {
		hdr.Set("X-Goog-User-Project", quotaProject)
	}
	hc, err := httptransport.NewClient(&httptransport.Options{
		Credentials:      conn.credentials,
		BaseRoundTripper: baseRT,
		Headers:          hdr,
	})
	if err != nil {
		return nil, fmt.Errorf("create Gemini Enterprise HTTP client: %w", err)
	}
	return hc, nil
}
