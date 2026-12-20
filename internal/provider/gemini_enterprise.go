package provider

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"cloud.google.com/go/auth"
	"cloud.google.com/go/auth/credentials"
	"cloud.google.com/go/auth/httptransport"

	"github.com/undeadindustries/sagittarius/internal/config"
	creds "github.com/undeadindustries/sagittarius/internal/credentials"
)

const (
	enterpriseScope      = "https://www.googleapis.com/auth/cloud-platform"
	enterpriseAPIService = "discoveryengine.googleapis.com"

	// EnterpriseRequiredRole is the IAM role granting Discovery Engine
	// streamAssist access to a licensed Gemini Enterprise / Agentspace user.
	EnterpriseRequiredRole = "roles/discoveryengine.agentspaceUser"
	// EnterpriseQuotaRole is the IAM role allowing human ADC requests to bill
	// quota checks against X-Goog-User-Project.
	EnterpriseQuotaRole = "roles/serviceusage.serviceUsageConsumer"

	envGeminiEnterpriseProject      = "SAGITTARIUS_GEMINI_ENTERPRISE_PROJECT"
	envCloudSDKCoreProject          = "CLOUDSDK_CORE_PROJECT"
	envCloudSDKConfig               = "CLOUDSDK_CONFIG"
	envGoogleAppCredentials         = "GOOGLE_APPLICATION_CREDENTIALS"
	envGoogleCloudQuotaProject      = "GOOGLE_CLOUD_QUOTA_PROJECT"
	envGeminiEnterpriseLocation     = "SAGITTARIUS_GEMINI_ENTERPRISE_LOCATION"
	envGeminiEnterpriseEngine       = "SAGITTARIUS_GEMINI_ENTERPRISE_ENGINE"
	envGeminiEnterpriseAppID        = "SAGITTARIUS_GEMINI_ENTERPRISE_APP_ID"
	envGeminiEnterpriseAssistant    = "SAGITTARIUS_GEMINI_ENTERPRISE_ASSISTANT"
	envGeminiEnterpriseCollection   = "SAGITTARIUS_GEMINI_ENTERPRISE_COLLECTION"
	envGeminiEnterpriseDataStores   = "SAGITTARIUS_GEMINI_ENTERPRISE_DATA_STORES"
	envGeminiEnterpriseWebGrounding = "SAGITTARIUS_GEMINI_ENTERPRISE_WEB_GROUNDING"

	gcloudADCFileName = "application_default_credentials.json"

	// Enterprise credential sources reported in connection summaries.
	EnterpriseSourceFile = "user credentials file"
	EnterpriseSourceADC  = "Application Default Credentials"

	errEnterpriseServiceAccountRejected = "gemini Enterprise requires human user OAuth/ADC credentials (service accounts cannot consume a per-user Gemini Enterprise license); run 'gcloud auth application-default login'"

	enterpriseContextFileTimeout = 30 * time.Second
	enterpriseEngineProbeTimeout = 10 * time.Second

	maxEnterpriseErrorBodyBytes         = 64 * 1024
	maxEnterpriseSSEScannerBytes        = 2 * 1024 * 1024
	maxEnterpriseUnexpectedPreviewBytes = 256
	maxSanitizedToolNameLen             = 32
	fallbackSanitizedToolName           = "tool"
	// Discovery Engine :streamAssist runs server-side session creation, model
	// inference, and suggested-question generation before closing the JSON
	// array, which can exceed 20s on a cold app or thinking model.
	enterpriseConnectionTestTimeout = 60 * time.Second
	enterpriseDefaultContextWindow  = 1_048_576

	openSagittariusToolCallTag  = "<sagittarius_tool_call>"
	closeSagittariusToolCallTag = "</sagittarius_tool_call>"

	// enterpriseToolResultTagPrefix identifies a host-generated tool-result
	// block. The model must never emit this tag; seeing it after a tool call
	// (or with an id= attribute outside a code fence) marks a hallucinated
	// continuation.
	enterpriseToolResultTagPrefix = "<sagittarius_tool_result"
	// enterpriseMaxPostCallProseBytes bounds non-whitespace prose tolerated
	// between or after valid <sagittarius_tool_call> blocks before treating
	// the stream as a runaway hallucinated continuation and aborting early.
	enterpriseMaxPostCallProseBytes = 512
)

var (
	errEnterpriseHallucinatedStop = errors.New("enterprise stream truncated at hallucinated turn boundary")

	enterprisePreCallHallucinationSentinels = []string{
		"[User]\n" + enterpriseToolResultTagPrefix,
		"[User]\r\n" + enterpriseToolResultTagPrefix,
		enterpriseToolResultTagPrefix + " id=",
	}

	enterpriseInTagHallucinationSentinels = []string{
		"\n[User]\n" + enterpriseToolResultTagPrefix,
		"\n[User]\r\n" + enterpriseToolResultTagPrefix,
		"\r\n[User]\r\n" + enterpriseToolResultTagPrefix,
		"\n" + enterpriseToolResultTagPrefix + " id=",
		"\r\n" + enterpriseToolResultTagPrefix + " id=",
	}

	openSagittariusToolCallTagBytes           = []byte(openSagittariusToolCallTag)
	closeSagittariusToolCallTagBytes          = []byte(closeSagittariusToolCallTag)
	enterpriseInTagHallucinationSentinelBytes = func() [][]byte {
		out := make([][]byte, len(enterpriseInTagHallucinationSentinels))
		for i, s := range enterpriseInTagHallucinationSentinels {
			out[i] = []byte(s)
		}
		return out
	}()
	// maxInTagLookback retains enough overlap before len(buf) so incremental
	// scanning never advances past a closing tag or hallucination sentinel split
	// across consecutive streaming deltas.
	maxInTagLookback = func() int {
		m := len(closeSagittariusToolCallTag)
		for _, s := range enterpriseInTagHallucinationSentinels {
			m = max(m, len(s))
		}
		return m - 1
	}()

	sseDataPrefix      = []byte("data:")
	sseDataSpacePrefix = []byte("data: ")
	sseDataDoneLine    = []byte("data: [DONE]")
	sseDoneBytes       = []byte("[DONE]")
	sseEventPrefix     = []byte("event:")
	sseIDPrefix        = []byte("id:")
	sseRetryPrefix     = []byte("retry:")

	enterpriseSegmentRE  = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	enterpriseLocationRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)

	// Test seams for offline unit testing without probing GCE metadata or
	// hitting oauth2.googleapis.com over the network.
	detectEnterpriseCredentials = detectLocalEnterpriseADC
	enterpriseTokenURL          string
	enterpriseTokenHTTPClient   *http.Client

	enterpriseToolCallSeq atomic.Uint64
)

// ValidateEnterpriseSegment validates a Discovery Engine resource path segment
// (project, location, collection, engine, or assistant) against empty values,
// dot segments, path separators, query/fragment injection, and percent-encoding.
func ValidateEnterpriseSegment(field, value string) error {
	v := strings.TrimSpace(value)
	if v == "" {
		return fmt.Errorf("gemini enterprise %s is required", field)
	}
	if v == "." || v == ".." || strings.Contains(v, "..") || !enterpriseSegmentRE.MatchString(v) {
		return fmt.Errorf("gemini enterprise %s %q contains invalid characters (expected letters, digits, '.', '_', or '-')", field, value)
	}
	return nil
}

// ValidateEnterpriseLocation validates an optional Discovery Engine location
// ("global", "us", "eu", or a lowercase region such as "us-central1"). An empty
// value is valid in settings (falling back to "global" at resolution time).
func ValidateEnterpriseLocation(location string) error {
	loc := strings.TrimSpace(location)
	if loc == "" {
		return nil
	}
	if strings.Contains(loc, "..") || !enterpriseLocationRE.MatchString(loc) {
		return fmt.Errorf("location %q is not a valid Gemini Enterprise location (expected global, us, eu, or a lowercase region)", location)
	}
	return nil
}

// ParseEnterpriseDataStores parses and validates a comma- or newline-separated
// list of Discovery Engine Data Store IDs or full resource names
// (projects/{project}/locations/{location}/collections/{collection}/dataStores/{id}).
func ParseEnterpriseDataStores(raw string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == '\n' || r == '\r'
	})
	out := make([]string, 0, len(parts))
	seen := make(map[string]struct{}, len(parts))
	for _, p := range parts {
		item := strings.TrimSpace(p)
		if item == "" {
			continue
		}
		if err := validateEnterpriseDataStoreEntry(item); err != nil {
			return nil, err
		}
		if _, dup := seen[item]; dup {
			continue
		}
		seen[item] = struct{}{}
		out = append(out, item)
	}
	return out, nil
}

func validateEnterpriseDataStoreEntry(entry string) error {
	if !strings.Contains(entry, "/") {
		return ValidateEnterpriseSegment("dataStore", entry)
	}
	segs := strings.Split(entry, "/")
	if len(segs) != 8 ||
		segs[0] != "projects" ||
		segs[2] != "locations" ||
		segs[4] != "collections" ||
		segs[6] != "dataStores" {
		return fmt.Errorf(
			"gemini enterprise dataStore %q must be a bare Data Store ID or full resource path projects/{project}/locations/{location}/collections/{collection}/dataStores/{id}",
			entry,
		)
	}
	if err := ValidateEnterpriseSegment("project", segs[1]); err != nil {
		return err
	}
	if err := ValidateEnterpriseLocation(segs[3]); err != nil {
		return err
	}
	if err := ValidateEnterpriseSegment("collection", segs[5]); err != nil {
		return err
	}
	return ValidateEnterpriseSegment("dataStore", segs[7])
}

// ResolveEnterpriseWebGrounding returns whether Discovery Engine web grounding
// is enabled for ep (defaults to true unless explicitly disabled in settings or
// SAGITTARIUS_GEMINI_ENTERPRISE_WEB_GROUNDING).
func ResolveEnterpriseWebGrounding(ep *GeminiEnterpriseEndpoint) bool {
	if ep != nil && ep.WebGrounding != nil {
		return *ep.WebGrounding
	}
	if raw := strings.TrimSpace(os.Getenv(envGeminiEnterpriseWebGrounding)); raw != "" {
		if b, err := strconv.ParseBool(raw); err == nil {
			return b
		}
	}
	return true
}

// ResolveEnterpriseDataStoresRaw returns the raw comma-separated dataStores
// string from ep or SAGITTARIUS_GEMINI_ENTERPRISE_DATA_STORES.
func ResolveEnterpriseDataStoresRaw(ep *GeminiEnterpriseEndpoint) string {
	if ep != nil && strings.TrimSpace(ep.DataStores) != "" {
		return strings.TrimSpace(ep.DataStores)
	}
	return strings.TrimSpace(os.Getenv(envGeminiEnterpriseDataStores))
}

// enterpriseEngineBaseAndPath validates project, location, collection, and
// engine segments and returns the resolved scheme+host base URL alongside the
// Discovery Engine v1 engine resource path.
func enterpriseEngineBaseAndPath(baseURL, project, location, collection, engine string) (hostBase, engineResource string, err error) {
	for _, seg := range []struct {
		field string
		val   string
	}{
		{"project", project},
		{"location", location},
		{"collection", collection},
		{"engine", engine},
	} {
		if err := ValidateEnterpriseSegment(seg.field, seg.val); err != nil {
			return "", "", err
		}
	}
	if err := ValidateEnterpriseLocation(location); err != nil {
		return "", "", err
	}

	engineResource = fmt.Sprintf(
		"projects/%s/locations/%s/collections/%s/engines/%s",
		strings.TrimSpace(project),
		strings.TrimSpace(location),
		strings.TrimSpace(collection),
		strings.TrimSpace(engine),
	)

	if trimmedBase := strings.TrimRight(strings.TrimSpace(baseURL), "/"); trimmedBase != "" {
		if err := ValidateCustomProviderBaseURL(trimmedBase); err != nil {
			return "", "", fmt.Errorf("gemini enterprise baseUrl: %w", err)
		}
		return trimmedBase, engineResource, nil
	}

	loc := strings.TrimSpace(location)
	host := "https://discoveryengine.googleapis.com"
	if loc != "global" {
		host = fmt.Sprintf("https://%s-discoveryengine.googleapis.com", loc)
	}
	return host, engineResource, nil
}

// EngineURL constructs the Discovery Engine v1 engine resource URL used to
// inspect engine configuration (including enabled modelConfigs).
func EngineURL(baseURL, project, location, collection, engine string) (string, error) {
	host, engineResource, err := enterpriseEngineBaseAndPath(baseURL, project, location, collection, engine)
	if err != nil {
		return "", err
	}
	return host + "/v1/" + engineResource, nil
}

// StreamAssistURL constructs the Discovery Engine v1 :streamAssist endpoint URL
// after validating every resource path segment. When baseURL is non-empty (for
// local test servers or private gateways), it replaces the default Google host.
func StreamAssistURL(baseURL, project, location, collection, engine, assistant string) (string, error) {
	host, engineResource, err := enterpriseEngineBaseAndPath(baseURL, project, location, collection, engine)
	if err != nil {
		return "", err
	}
	if err := ValidateEnterpriseSegment("assistant", assistant); err != nil {
		return "", err
	}
	return fmt.Sprintf("%s/v1/%s/assistants/%s:streamAssist", host, engineResource, strings.TrimSpace(assistant)), nil
}

// GeminiEnterpriseConnection is a resolved Gemini Enterprise Discovery Engine
// connection backed by human user OAuth 2.0 / Workforce Identity credentials.
type GeminiEnterpriseConnection struct {
	Project      string
	Location     string
	Collection   string
	Engine       string
	Assistant    string
	QuotaProject string
	BaseURL      string
	Source       string

	credentials *auth.Credentials
	transport   http.RoundTripper
}

// EngineURL returns the validated v1 engine resource URL for conn.
func (conn GeminiEnterpriseConnection) EngineURL() (string, error) {
	return EngineURL(conn.BaseURL, conn.Project, conn.Location, conn.Collection, conn.Engine)
}

// StreamAssistURL returns the validated v1 :streamAssist endpoint URL for conn.
func (conn GeminiEnterpriseConnection) StreamAssistURL() (string, error) {
	return StreamAssistURL(conn.BaseURL, conn.Project, conn.Location, conn.Collection, conn.Engine, conn.Assistant)
}

// AddContextFileURL returns the Discovery Engine v1 :addContextFile endpoint
// URL for sessionResource (a full projects/.../sessions/{id} resource name, or
// empty / "-" to auto-create a new session on the server).
func (conn GeminiEnterpriseConnection) AddContextFileURL(sessionResource string) (string, error) {
	host, engineResource, err := enterpriseEngineBaseAndPath(conn.BaseURL, conn.Project, conn.Location, conn.Collection, conn.Engine)
	if err != nil {
		return "", err
	}
	sess := strings.TrimSpace(sessionResource)
	if sess == "" || sess == "-" {
		return fmt.Sprintf("%s/v1/%s/sessions/-:addContextFile", host, engineResource), nil
	}
	sess = strings.TrimPrefix(sess, "/")
	segs := strings.Split(sess, "/")
	if len(segs) != 10 ||
		segs[0] != "projects" ||
		segs[2] != "locations" ||
		segs[4] != "collections" ||
		segs[6] != "engines" ||
		segs[8] != "sessions" {
		return "", fmt.Errorf("gemini enterprise invalid session resource %q", sessionResource)
	}
	for _, idx := range []int{1, 3, 5, 7, 9} {
		if segs[idx] == "-" && idx == 9 {
			continue
		}
		if err := ValidateEnterpriseSegment("session", segs[idx]); err != nil {
			return "", err
		}
	}
	return fmt.Sprintf("%s/v1/%s:addContextFile", host, sess), nil
}

type enterpriseIncompleteConfigError string

func (e enterpriseIncompleteConfigError) Error() string { return string(e) }

// ResolveGeminiEnterpriseConnection resolves environment fallbacks, validates
// Discovery Engine resource segments, enforces human OAuth/ADC credentials
// (rejecting service accounts), and determines the X-Goog-User-Project header.
func ResolveGeminiEnterpriseConnection(ctx context.Context, ep *GeminiEnterpriseEndpoint) (GeminiEnterpriseConnection, error) {
	if ep == nil {
		ep = &GeminiEnterpriseEndpoint{}
	}

	project := strings.TrimSpace(firstNonEmpty(
		ep.Project,
		os.Getenv(envGeminiEnterpriseProject),
		os.Getenv(envGoogleCloudProject),
		os.Getenv(envCloudSDKCoreProject),
	))
	location := strings.TrimSpace(firstNonEmpty(
		ep.Location,
		os.Getenv(envGeminiEnterpriseLocation),
		config.EnterpriseDefaultLocation,
	))
	collection := strings.TrimSpace(firstNonEmpty(
		ep.Collection,
		os.Getenv(envGeminiEnterpriseCollection),
		config.EnterpriseDefaultCollection,
	))
	engine := strings.TrimSpace(firstNonEmpty(
		ep.Engine,
		os.Getenv(envGeminiEnterpriseEngine),
		os.Getenv(envGeminiEnterpriseAppID),
	))
	assistant := strings.TrimSpace(firstNonEmpty(
		ep.Assistant,
		os.Getenv(envGeminiEnterpriseAssistant),
		config.EnterpriseDefaultAssistant,
	))
	baseURL := strings.TrimSpace(ep.BaseURL)

	// Validate any explicitly supplied segments before touching credentials or
	// probing ADC so malformed path segments fail deterministically.
	if project != "" {
		if err := ValidateEnterpriseSegment("project", project); err != nil {
			return GeminiEnterpriseConnection{}, err
		}
	}
	if err := ValidateEnterpriseSegment("location", location); err != nil {
		return GeminiEnterpriseConnection{}, err
	}
	if err := ValidateEnterpriseLocation(location); err != nil {
		return GeminiEnterpriseConnection{}, err
	}
	if err := ValidateEnterpriseSegment("collection", collection); err != nil {
		return GeminiEnterpriseConnection{}, err
	}
	if engine != "" {
		if err := ValidateEnterpriseSegment("engine", engine); err != nil {
			return GeminiEnterpriseConnection{}, err
		}
	}
	if err := ValidateEnterpriseSegment("assistant", assistant); err != nil {
		return GeminiEnterpriseConnection{}, err
	}
	if baseURL != "" {
		if err := ValidateCustomProviderBaseURL(baseURL); err != nil {
			return GeminiEnterpriseConnection{}, fmt.Errorf("gemini enterprise baseUrl: %w", err)
		}
	}

	opts := &credentials.DetectOptions{
		Scopes:   []string{enterpriseScope},
		TokenURL: enterpriseTokenURL,
		Client:   enterpriseTokenHTTPClient,
	}

	var resolvedCreds *auth.Credentials
	var source string
	if strings.TrimSpace(ep.CredentialsFile) != "" {
		c, err := loadEnterpriseCredentialsFile(ep.CredentialsFile, opts)
		if err != nil {
			return GeminiEnterpriseConnection{}, err
		}
		resolvedCreds = c
		source = EnterpriseSourceFile
	}

	if project == "" {
		return GeminiEnterpriseConnection{}, enterpriseIncompleteConfigError(
			"gemini enterprise needs a Google Cloud project: set project in /providers (Gemini Enterprise), " +
				"SAGITTARIUS_GEMINI_ENTERPRISE_PROJECT, or GOOGLE_CLOUD_PROJECT",
		)
	}
	if engine == "" {
		return GeminiEnterpriseConnection{}, enterpriseIncompleteConfigError(
			"gemini enterprise needs an Engine / App ID: set engine in /providers (Gemini Enterprise) " +
				"or SAGITTARIUS_GEMINI_ENTERPRISE_ENGINE",
		)
	}

	if resolvedCreds == nil {
		adc, err := detectEnterpriseCredentials(opts)
		if err != nil {
			return GeminiEnterpriseConnection{}, err
		}
		if raw := adc.JSON(); len(raw) > 0 {
			if err := rejectServiceAccountCredentialsJSON(raw); err != nil {
				return GeminiEnterpriseConnection{}, err
			}
		}
		resolvedCreds = adc
		source = EnterpriseSourceADC
	}

	quotaProject := project
	if resolvedCreds != nil {
		qp, err := resolvedCreds.QuotaProjectID(ctx)
		if err != nil {
			return GeminiEnterpriseConnection{}, fmt.Errorf("resolve Gemini Enterprise quota project: %w", err)
		}
		if strings.TrimSpace(qp) != "" {
			quotaProject = strings.TrimSpace(qp)
		}
	}

	return GeminiEnterpriseConnection{
		Project:      project,
		Location:     location,
		Collection:   collection,
		Engine:       engine,
		Assistant:    assistant,
		QuotaProject: quotaProject,
		BaseURL:      baseURL,
		Source:       source,
		credentials:  resolvedCreds,
	}, nil
}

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

// enterpriseCacheIdentity hashes all material Gemini Enterprise configuration
// and environment inputs for GeneratorCache without performing network or GCE
// metadata-server probes.
func enterpriseCacheIdentity(ep *GeminiEnterpriseEndpoint) string {
	if ep == nil {
		ep = &GeminiEnterpriseEndpoint{}
	}
	h := sha256.New()
	for _, part := range []string{
		ep.Project, ep.Location, ep.Engine, ep.Assistant, ep.Collection, ep.DataStores,
		strconv.FormatBool(ResolveEnterpriseWebGrounding(ep)),
		ep.CredentialsFile, ep.BaseURL,
		os.Getenv(envGeminiEnterpriseProject), os.Getenv(envGoogleCloudProject), os.Getenv(envCloudSDKCoreProject),
		os.Getenv(envGeminiEnterpriseLocation),
		os.Getenv(envGeminiEnterpriseEngine), os.Getenv(envGeminiEnterpriseAppID),
		os.Getenv(envGeminiEnterpriseAssistant), os.Getenv(envGeminiEnterpriseCollection),
		os.Getenv(envGeminiEnterpriseDataStores), os.Getenv(envGeminiEnterpriseWebGrounding),
		os.Getenv(envGoogleAppCredentials), os.Getenv(envGoogleCloudQuotaProject),
		os.Getenv(envCloudSDKConfig),
	} {
		h.Write([]byte{0})
		h.Write([]byte(part))
	}
	if path := effectiveEnterpriseCredentialsPath(ep); path != "" {
		if fi, statErr := os.Stat(path); statErr == nil {
			h.Write([]byte{0})
			h.Write([]byte(strconv.FormatInt(fi.ModTime().UnixNano(), 10)))
			h.Write([]byte(":"))
			h.Write([]byte(strconv.FormatInt(fi.Size(), 10)))
		}
	}
	return "enterprise:" + hex.EncodeToString(h.Sum(nil)[:12])
}

func effectiveEnterpriseCredentialsPath(ep *GeminiEnterpriseEndpoint) string {
	if ep != nil && strings.TrimSpace(ep.CredentialsFile) != "" {
		if path, err := ExpandCredentialsPath(ep.CredentialsFile); err == nil {
			return path
		}
		return strings.TrimSpace(ep.CredentialsFile)
	}
	if envPath := strings.TrimSpace(os.Getenv(envGoogleAppCredentials)); envPath != "" {
		return envPath
	}
	return WellKnownGcloudADCPath()
}

func newGeminiEnterpriseGenerator(ctx context.Context, endpoint EndpointConfig) (ContentGenerator, error) {
	conn, err := ResolveGeminiEnterpriseConnection(ctx, endpoint.Enterprise)
	if err != nil {
		return nil, err
	}
	dataStores, err := ParseEnterpriseDataStores(ResolveEnterpriseDataStoresRaw(endpoint.Enterprise))
	if err != nil {
		return nil, err
	}
	gen, err := NewGeminiEnterpriseGenerator(ctx, GeminiEnterpriseConfig{
		Connection:           conn,
		Model:                endpoint.Model,
		Timeout:              endpoint.Timeout,
		SystemPromptOverride: endpoint.SystemPromptOverride,
		ToolsEnabled:         endpoint.ToolsEnabled,
		WebGrounding:         ResolveEnterpriseWebGrounding(endpoint.Enterprise),
		DataStores:           dataStores,
		ProviderID:           endpoint.ProviderID,
		FirstTokenTimeout:    endpoint.FirstTokenTimeout,
	})
	if err != nil {
		return nil, fmt.Errorf("create gemini enterprise generator: %w", err)
	}
	return gen, nil
}

func defaultEnterpriseModelInfos() []ModelInfo {
	return []ModelInfo{
		{ID: "default", ContextLimit: enterpriseDefaultContextWindow},
		{ID: "gemini-2.5-pro", ContextLimit: enterpriseDefaultContextWindow},
		{ID: "gemini-2.5-flash", ContextLimit: enterpriseDefaultContextWindow},
	}
}

func enterpriseModelContextLimit(modelID string) int {
	if limit := StaticContextLimit(modelID); limit > 0 {
		return limit
	}
	return enterpriseDefaultContextWindow
}

// DiscoverGeminiEnterpriseModels queries the configured Discovery Engine
// engine's sparse modelConfigs override map, starting from the baseline default
// models unioned with any MODEL_ENABLED overrides and excluding MODEL_DISABLED
// entries (while always retaining "default"). When project, engine, or human
// ADC credentials are not configured yet, it falls back cleanly to the baseline
// curated model list so unconfigured onboarding and offline setup continue to
// work.
func DiscoverGeminiEnterpriseModels(ctx context.Context, ep *GeminiEnterpriseEndpoint) ([]ModelInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	conn, err := ResolveGeminiEnterpriseConnection(ctx, ep)
	if err != nil {
		if _, ok := errors.AsType[enterpriseIncompleteConfigError](err); ok || errors.Is(err, creds.ErrAPIKeyMissing) {
			return defaultEnterpriseModelInfos(), nil
		}
		return nil, err
	}

	engineURL, err := conn.EngineURL()
	if err != nil {
		return nil, err
	}
	reqCtx, cancel := context.WithTimeout(ctx, defaultDiscoveryTimeout)
	defer cancel()

	hc, err := conn.NewHTTPClient(reqCtx)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, engineURL, nil)
	if err != nil {
		return nil, fmt.Errorf("create Gemini Enterprise engine request: %w", err)
	}
	req.Header.Set("Accept", "application/json")

	resp, err := hc.Do(req)
	if err != nil {
		return nil, mapHTTPTransportError(err)
	}
	defer func() {
		// Read-only engine metadata response teardown.
		_ = resp.Body.Close()
	}()

	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxEnterpriseErrorBodyBytes))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if len(body) == 0 && readErr != nil {
			body = []byte(readErr.Error())
		}
		return nil, explainEnterpriseHTTPError(resp.StatusCode, body, conn)
	}
	if readErr != nil {
		return nil, fmt.Errorf("read Gemini Enterprise engine metadata: %w", readErr)
	}

	var meta struct {
		ModelConfigs map[string]string `json:"modelConfigs"`
	}
	if err := json.Unmarshal(body, &meta); err != nil {
		return nil, fmt.Errorf("decode Gemini Enterprise engine metadata: %w", err)
	}
	if len(meta.ModelConfigs) == 0 {
		return defaultEnterpriseModelInfos(), nil
	}

	disabled := make(map[string]struct{}, len(meta.ModelConfigs))
	enabled := make([]string, 0, len(meta.ModelConfigs))
	for rawID, rawState := range meta.ModelConfigs {
		id := strings.TrimSpace(rawID)
		if id == "" || strings.EqualFold(id, "default") {
			continue
		}
		switch state := strings.TrimSpace(rawState); {
		case strings.EqualFold(state, "MODEL_DISABLED"):
			disabled[strings.ToLower(id)] = struct{}{}
		case strings.EqualFold(state, "MODEL_ENABLED"):
			enabled = append(enabled, id)
		}
	}
	slices.Sort(enabled)

	defaults := defaultEnterpriseModelInfos()
	out := make([]ModelInfo, 0, len(defaults)+len(enabled))
	seen := make(map[string]struct{}, len(defaults)+len(enabled))
	for _, info := range defaults {
		key := strings.ToLower(info.ID)
		if key != "default" {
			if _, isDisabled := disabled[key]; isDisabled {
				continue
			}
		}
		seen[key] = struct{}{}
		out = append(out, info)
	}
	for _, id := range enabled {
		key := strings.ToLower(id)
		if _, exists := seen[key]; exists {
			continue
		}
		if _, isDisabled := disabled[key]; isDisabled {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, ModelInfo{ID: id, ContextLimit: enterpriseModelContextLimit(id)})
	}
	return out, nil
}

// GeminiEnterpriseTestResult describes a verified Gemini Enterprise connection.
type GeminiEnterpriseTestResult struct {
	Project      string
	Location     string
	Engine       string
	Assistant    string
	Collection   string
	QuotaProject string
	Model        string
	Source       string
}

// Summary formats a concise one-line status message for /providers and GUI dialogs.
func (r GeminiEnterpriseTestResult) Summary() string {
	model := r.Model
	if model == "" {
		model = "default"
	}
	return fmt.Sprintf(
		"Connected via %s to Gemini Enterprise engine %s in project %s (%s, model %s).",
		r.Source, r.Engine, r.Project, r.Location, model,
	)
}

// TestGeminiEnterpriseConnection resolves ep and executes a minimal one-shot
// :streamAssist probe to verify user credentials, quota project, seat license /
// IAM permissions, and Engine ID reachability.
func TestGeminiEnterpriseConnection(
	ctx context.Context,
	ep *GeminiEnterpriseEndpoint,
	model string,
) (GeminiEnterpriseTestResult, error) {
	conn, err := ResolveGeminiEnterpriseConnection(ctx, ep)
	if err != nil {
		return GeminiEnterpriseTestResult{}, err
	}
	return conn.Test(ctx, model)
}

// Test executes a minimal stateless :streamAssist request on conn.
func (conn GeminiEnterpriseConnection) Test(ctx context.Context, model string) (GeminiEnterpriseTestResult, error) {
	testCtx, cancel := context.WithTimeout(ctx, enterpriseConnectionTestTimeout)
	defer cancel()

	if strings.TrimSpace(model) == "" {
		model = config.BuiltInProviders[config.BuiltInGeminiEnterprise].DefaultModel
	}
	gen, err := NewGeminiEnterpriseGenerator(testCtx, GeminiEnterpriseConfig{
		Connection:   conn,
		Model:        model,
		ToolsEnabled: false,
		ProviderID:   string(config.BuiltInGeminiEnterprise),
	})
	if err != nil {
		return GeminiEnterpriseTestResult{}, err
	}
	ch, err := gen.GenerateContentStream(testCtx, &GenerateRequest{
		Model:    model,
		Messages: []Message{{Role: RoleUser, Parts: []Part{{Text: "Reply with OK."}}}},
		OneShot:  true,
	})
	if err != nil {
		return GeminiEnterpriseTestResult{}, err
	}
	for sr := range ch {
		if sr.Error != nil {
			return GeminiEnterpriseTestResult{}, sr.Error
		}
	}
	return GeminiEnterpriseTestResult{
		Project:      conn.Project,
		Location:     conn.Location,
		Engine:       conn.Engine,
		Assistant:    conn.Assistant,
		Collection:   conn.Collection,
		QuotaProject: conn.QuotaProject,
		Model:        model,
		Source:       conn.Source,
	}, nil
}

// assistChainState tracks cryptographic server-side session continuity for a
// single logical conversation on GeminiEnterpriseGenerator.
type assistChainState struct {
	sessionName string
	model       string
	sysHash     string
	prefixHash  string
	syncedCount int
}

// enterpriseWireKey fingerprints a non-OneShot GenerateRequest so
// DebugWireRequest can return the exact wire payload last transmitted for it
// (including chained session IDs) rather than synthesizing a post-commit
// bootstrap replay.
type enterpriseWireKey struct {
	model      string
	sysHash    string
	prefixHash string
}

// GeminiEnterpriseConfig holds construction options for GeminiEnterpriseGenerator.
type GeminiEnterpriseConfig struct {
	Connection           GeminiEnterpriseConnection
	HTTPClient           *http.Client
	Model                string
	Timeout              time.Duration
	SystemPromptOverride string
	ToolsEnabled         bool
	WebGrounding         bool
	DataStores           []string
	ProviderID           string
	FirstTokenTimeout    time.Duration
}

// GeminiEnterpriseGenerator streams answers from Discovery Engine :streamAssist.
type GeminiEnterpriseGenerator struct {
	conn                 GeminiEnterpriseConnection
	client               *http.Client
	url                  string
	model                string
	timeout              time.Duration
	systemPromptOverride string
	toolsEnabled         bool
	webGrounding         bool
	dataStores           []string
	providerID           string
	firstTokenTimeout    time.Duration
	retryBackoffs        []time.Duration

	// projectNumMu guards lazy engine-metadata lookup used to expand bare
	// Data Store IDs with the numeric GCP project number. Never held across I/O.
	projectNumMu     sync.Mutex
	projectNumProbed bool
	projectNumber    string

	// chainMu guards chain, chainGen, and lastWire*. It is NEVER held across network I/O.
	chainMu      sync.Mutex
	chain        assistChainState
	chainGen     uint64
	lastWireKey  enterpriseWireKey
	lastWireBody []byte
}

// NewGeminiEnterpriseGenerator constructs a GeminiEnterpriseGenerator for a
// validated Discovery Engine connection.
func NewGeminiEnterpriseGenerator(ctx context.Context, cfg GeminiEnterpriseConfig) (*GeminiEnterpriseGenerator, error) {
	targetURL, err := cfg.Connection.StreamAssistURL()
	if err != nil {
		return nil, err
	}
	hc := cfg.HTTPClient
	if hc == nil {
		hc, err = cfg.Connection.NewHTTPClient(ctx)
		if err != nil {
			return nil, err
		}
	}
	model := strings.TrimSpace(cfg.Model)
	if model == "" {
		model = config.BuiltInProviders[config.BuiltInGeminiEnterprise].DefaultModel
	}
	providerID := strings.TrimSpace(cfg.ProviderID)
	if providerID == "" {
		providerID = string(config.BuiltInGeminiEnterprise)
	}
	var dsCopy []string
	if len(cfg.DataStores) > 0 {
		dsCopy = slices.Clone(cfg.DataStores)
	}
	return &GeminiEnterpriseGenerator{
		conn:                 cfg.Connection,
		client:               hc,
		url:                  targetURL,
		model:                model,
		timeout:              cfg.Timeout,
		systemPromptOverride: strings.TrimSpace(cfg.SystemPromptOverride),
		toolsEnabled:         cfg.ToolsEnabled,
		webGrounding:         cfg.WebGrounding,
		dataStores:           dsCopy,
		providerID:           providerID,
		firstTokenTimeout:    cfg.FirstTokenTimeout,
	}, nil
}

// ResetResponseChain clears the cached Discovery Engine session state so the
// next turn bootstraps a fresh server-side session.
func (g *GeminiEnterpriseGenerator) ResetResponseChain() {
	g.chainMu.Lock()
	g.chain = assistChainState{}
	g.chainGen++
	g.lastWireKey = enterpriseWireKey{}
	g.lastWireBody = nil
	g.chainMu.Unlock()
}

func (g *GeminiEnterpriseGenerator) snapshotChain() (assistChainState, uint64) {
	g.chainMu.Lock()
	defer g.chainMu.Unlock()
	return g.chain, g.chainGen
}

func (g *GeminiEnterpriseGenerator) commitChainIfCurrent(gen uint64, next assistChainState) {
	g.chainMu.Lock()
	defer g.chainMu.Unlock()
	if g.chainGen == gen {
		g.chain = next
	}
}

func (g *GeminiEnterpriseGenerator) recordLastWire(key enterpriseWireKey, body []byte) {
	g.chainMu.Lock()
	g.lastWireKey = key
	g.lastWireBody = bytes.Clone(body)
	g.chainMu.Unlock()
}

func (g *GeminiEnterpriseGenerator) lookupLastWire(key enterpriseWireKey) []byte {
	g.chainMu.Lock()
	defer g.chainMu.Unlock()
	if g.lastWireKey != key || len(g.lastWireBody) == 0 {
		return nil
	}
	return bytes.Clone(g.lastWireBody)
}

type streamAssistRequest struct {
	Session        string                      `json:"session,omitempty"`
	Query          streamAssistQuery           `json:"query"`
	FileIDs        []string                    `json:"fileIds,omitempty"`
	ToolsSpec      *streamAssistToolsSpec      `json:"toolsSpec,omitempty"`
	GenerationSpec *streamAssistGenerationSpec `json:"generationSpec,omitempty"`
}

type streamAssistToolsSpec struct {
	WebGroundingSpec   *streamAssistWebGroundingSpec   `json:"webGroundingSpec,omitempty"`
	VertexAISearchSpec *streamAssistVertexAISearchSpec `json:"vertexAiSearchSpec,omitempty"`
}

type streamAssistWebGroundingSpec struct{}

type streamAssistVertexAISearchSpec struct {
	DataStoreSpecs []streamAssistDataStoreSpec `json:"dataStoreSpecs,omitempty"`
}

type streamAssistDataStoreSpec struct {
	DataStore string `json:"dataStore"`
}

type addContextFileRequest struct {
	FileName     string `json:"fileName"`
	MimeType     string `json:"mimeType,omitempty"`
	FileContents string `json:"fileContents"`
}

type addContextFileResponse struct {
	Session string `json:"session,omitempty"`
	FileID  string `json:"fileId,omitempty"`
}

type streamAssistQuery struct {
	Text string `json:"text"`
}

type streamAssistGenerationSpec struct {
	ModelID string `json:"modelId,omitempty"`
}

type streamAssistResponse struct {
	Answer      *streamAssistAnswer      `json:"answer,omitempty"`
	SessionInfo *streamAssistSessionInfo `json:"sessionInfo,omitempty"`
	Error       *googleJSONErrorBody     `json:"error,omitempty"`
}

type streamAssistAnswer struct {
	Name                            string                    `json:"name,omitempty"`
	State                           string                    `json:"state,omitempty"`
	AssistSkippedReasons            []string                  `json:"assistSkippedReasons,omitempty"`
	CustomerPolicyEnforcementResult *streamAssistPolicyResult `json:"customerPolicyEnforcementResult,omitempty"`
	Replies                         []streamAssistReply       `json:"replies,omitempty"`
}

type streamAssistPolicyResult struct {
	Verdict string `json:"verdict,omitempty"`
}

type streamAssistReply struct {
	GroundedContent *streamAssistGroundedContent `json:"groundedContent,omitempty"`
}

type streamAssistGroundedContent struct {
	Content               *streamAssistContent               `json:"content,omitempty"`
	TextGroundingMetadata *streamAssistTextGroundingMetadata `json:"textGroundingMetadata,omitempty"`
}

type streamAssistTextGroundingMetadata struct {
	References []streamAssistGroundingReference `json:"references,omitempty"`
}

type streamAssistGroundingReference struct {
	DocumentMetadata *streamAssistDocumentMetadata `json:"documentMetadata,omitempty"`
}

type streamAssistDocumentMetadata struct {
	Document string `json:"document,omitempty"`
	URI      string `json:"uri,omitempty"`
	Title    string `json:"title,omitempty"`
	Domain   string `json:"domain,omitempty"`
}

type streamAssistContent struct {
	Text    string `json:"text,omitempty"`
	Thought bool   `json:"thought,omitempty"`
	Role    string `json:"role,omitempty"`
}

type streamAssistSessionInfo struct {
	Session string `json:"session,omitempty"`
}

type enterpriseInlineAttachment struct {
	fileName string
	mimeType string
	data     []byte
}

type enterprisePreparedRequest struct {
	wire         streamAssistRequest
	pendingFiles []enterpriseInlineAttachment
	tools        []ToolDeclaration
	model        string
	sysHash      string
	prefixHash   string
	msgCount     int
	shimActive   bool
	snapGen      uint64
}

// DebugWireRequest implements WireRequestDebugger without mutating chain state.
// When called after GenerateContentStream with the same request (e.g. /chat
// debug), it returns the exact wire body that was transmitted (preserving
// chained session IDs, resolved dataStores, and fileIds) instead of synthesizing
// a post-commit bootstrap replay.
func (g *GeminiEnterpriseGenerator) DebugWireRequest(req *GenerateRequest) ([]byte, error) {
	if req == nil {
		return nil, fmt.Errorf("debug wire request: request is required")
	}
	if len(req.Messages) == 0 {
		return nil, fmt.Errorf("debug wire request: at least one message is required")
	}
	prep, err := g.prepareRequest(req)
	if err != nil {
		return nil, err
	}
	if !req.OneShot {
		key := enterpriseWireKey{
			model:      prep.model,
			sysHash:    prep.sysHash,
			prefixHash: prep.prefixHash,
		}
		if raw := g.lookupLastWire(key); len(raw) > 0 {
			var pretty bytes.Buffer
			if err := json.Indent(&pretty, raw, "", "  "); err == nil {
				return pretty.Bytes(), nil
			}
			return raw, nil
		}
	}
	return json.MarshalIndent(prep.wire, "", "  ")
}

// GenerateContentStream implements ContentGenerator over Discovery Engine :streamAssist.
func (g *GeminiEnterpriseGenerator) GenerateContentStream(
	ctx context.Context,
	req *GenerateRequest,
) (<-chan StreamResponse, error) {
	if req == nil {
		return nil, fmt.Errorf("generate content stream: request is required")
	}
	if len(req.Messages) == 0 {
		return nil, fmt.Errorf("generate content stream: at least one message is required")
	}
	prep, err := g.prepareRequest(req)
	if err != nil {
		return nil, err
	}

	ch := make(chan StreamResponse)
	go func() {
		defer close(ch)

		wire := prep.wire
		if len(g.dataStores) > 0 {
			projectRef := g.resolveProjectNumberForDataStores(ctx)
			wire.ToolsSpec = g.buildToolsSpec(projectRef)
		}
		if len(prep.pendingFiles) > 0 {
			sessName, fileIDs, upErr := g.uploadContextFiles(ctx, wire.Session, prep.pendingFiles)
			if upErr != nil {
				if !req.OneShot {
					g.commitChainIfCurrent(prep.snapGen, assistChainState{})
				}
				sendOrDone(ctx, ch, StreamResponse{Error: upErr})
				return
			}
			if sessName != "" {
				wire.Session = sessName
			}
			wire.FileIDs = fileIDs
		}

		body, err := json.Marshal(wire)
		if err != nil {
			sendOrDone(ctx, ch, StreamResponse{Error: fmt.Errorf("encode gemini enterprise request: %w", err)})
			return
		}
		if !req.OneShot {
			g.recordLastWire(enterpriseWireKey{
				model:      prep.model,
				sysHash:    prep.sysHash,
				prefixHash: prep.prefixHash,
			}, body)
		}

		var (
			capturedSession string
			poisonedSession bool
		)
		err = runWithPreOutputRetry(ctx, g.providerID, ch, g.retryBackoffs, func() preOutputAttempt {
			capturedSession = ""
			poisonedSession = false
			res := g.streamOnce(ctx, body, prep.shimActive, prep.tools, ch, &capturedSession, &poisonedSession)
			res.onTransportRetry = func() { closeIdleConnections(g.client) }
			return res
		})
		if err != nil || ctx.Err() != nil {
			if !req.OneShot {
				g.commitChainIfCurrent(prep.snapGen, assistChainState{})
			}
			if err != nil {
				sendOrDone(ctx, ch, StreamResponse{Error: err})
			}
			return
		}
		if !req.OneShot {
			if poisonedSession {
				// The server-side session retained hallucinated turns/tool
				// results that were truncated client-side. Drop the chain so
				// the next turn bootstraps cleanly from verified history.
				g.commitChainIfCurrent(prep.snapGen, assistChainState{})
				return
			}
			nextSession := strings.TrimSpace(capturedSession)
			if nextSession == "" {
				nextSession = wire.Session
			}
			if nextSession != "" {
				g.commitChainIfCurrent(prep.snapGen, assistChainState{
					sessionName: nextSession,
					model:       prep.model,
					sysHash:     prep.sysHash,
					prefixHash:  prep.prefixHash,
					syncedCount: prep.msgCount,
				})
			}
		}
	}()
	return ch, nil
}

func (g *GeminiEnterpriseGenerator) prepareRequest(req *GenerateRequest) (enterprisePreparedRequest, error) {
	model := g.model
	if strings.TrimSpace(req.Model) != "" {
		model = strings.TrimSpace(req.Model)
	}
	if model == "" {
		model = "default"
	}

	shimActive := g.toolsEnabled && len(req.Tools) > 0 && !req.OneShot
	effSys := g.effectiveSystemInstructions(req, shimActive)
	sysHash := sha256HexString(effSys)
	fullPrefixHash := hashEnterpriseMessages(req.Messages)

	var genSpec *streamAssistGenerationSpec
	if !strings.EqualFold(model, "default") {
		genSpec = &streamAssistGenerationSpec{ModelID: model}
	}
	toolsSpec := g.buildToolsSpec(g.conn.Project)

	if req.OneShot {
		queryText := buildBootstrapQueryText(effSys, req.Messages)
		return enterprisePreparedRequest{
			wire: streamAssistRequest{
				Query:          streamAssistQuery{Text: queryText},
				ToolsSpec:      toolsSpec,
				GenerationSpec: genSpec,
			},
			pendingFiles: collectEnterpriseInlineAttachments(req.Messages),
			model:        model,
			sysHash:      sysHash,
			prefixHash:   fullPrefixHash,
			msgCount:     len(req.Messages),
			shimActive:   false,
		}, nil
	}

	state, snapGen := g.snapshotChain()
	if canContinueEnterpriseChain(state, model, sysHash, req.Messages) {
		deltaMessages := req.Messages[state.syncedCount+1:]
		deltaText := formatEnterpriseTurnSlice(deltaMessages)
		return enterprisePreparedRequest{
			wire: streamAssistRequest{
				Session:        state.sessionName,
				Query:          streamAssistQuery{Text: deltaText},
				ToolsSpec:      toolsSpec,
				GenerationSpec: genSpec,
			},
			pendingFiles: collectEnterpriseInlineAttachments(deltaMessages),
			tools:        req.Tools,
			model:        model,
			sysHash:      sysHash,
			prefixHash:   fullPrefixHash,
			msgCount:     len(req.Messages),
			shimActive:   shimActive,
			snapGen:      snapGen,
		}, nil
	}

	queryText := buildBootstrapQueryText(effSys, req.Messages)
	return enterprisePreparedRequest{
		wire: streamAssistRequest{
			Query:          streamAssistQuery{Text: queryText},
			ToolsSpec:      toolsSpec,
			GenerationSpec: genSpec,
		},
		pendingFiles: collectEnterpriseInlineAttachments(req.Messages),
		tools:        req.Tools,
		model:        model,
		sysHash:      sysHash,
		prefixHash:   fullPrefixHash,
		msgCount:     len(req.Messages),
		shimActive:   shimActive,
		snapGen:      snapGen,
	}, nil
}

func (g *GeminiEnterpriseGenerator) buildToolsSpec(projectRef string) *streamAssistToolsSpec {
	if !g.webGrounding && len(g.dataStores) == 0 {
		return nil
	}
	spec := &streamAssistToolsSpec{}
	if g.webGrounding {
		spec.WebGroundingSpec = &streamAssistWebGroundingSpec{}
	}
	if len(g.dataStores) > 0 {
		proj := strings.TrimSpace(projectRef)
		if proj == "" {
			proj = g.conn.Project
		}
		dsSpecs := make([]streamAssistDataStoreSpec, 0, len(g.dataStores))
		for _, ds := range g.dataStores {
			if strings.Contains(ds, "/") {
				dsSpecs = append(dsSpecs, streamAssistDataStoreSpec{DataStore: ds})
			} else {
				full := fmt.Sprintf(
					"projects/%s/locations/%s/collections/%s/dataStores/%s",
					proj, g.conn.Location, g.conn.Collection, ds,
				)
				dsSpecs = append(dsSpecs, streamAssistDataStoreSpec{DataStore: full})
			}
		}
		spec.VertexAISearchSpec = &streamAssistVertexAISearchSpec{DataStoreSpecs: dsSpecs}
	}
	return spec
}

func (g *GeminiEnterpriseGenerator) hasBareDataStoreIDs() bool {
	for _, ds := range g.dataStores {
		if !strings.Contains(ds, "/") {
			return true
		}
	}
	return false
}

func isAllASCIIOnlyDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func (g *GeminiEnterpriseGenerator) resolveProjectNumberForDataStores(ctx context.Context) string {
	if !g.hasBareDataStoreIDs() || isAllASCIIOnlyDigits(g.conn.Project) {
		return g.conn.Project
	}
	g.projectNumMu.Lock()
	if g.projectNumProbed {
		num := g.projectNumber
		g.projectNumMu.Unlock()
		if num != "" {
			return num
		}
		return g.conn.Project
	}
	g.projectNumMu.Unlock()

	engineURL, err := g.conn.EngineURL()
	if err != nil {
		return g.conn.Project
	}
	probeCtx, cancel := context.WithTimeout(ctx, enterpriseEngineProbeTimeout)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(probeCtx, http.MethodGet, engineURL, nil)
	if err != nil {
		return g.conn.Project
	}
	httpReq.Header.Set("Accept", "application/json")
	resp, err := g.client.Do(httpReq)
	if err != nil {
		return g.conn.Project
	}
	defer func() { _ = resp.Body.Close() }()
	var discovered string
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		var eng struct {
			Name string `json:"name"`
		}
		if json.NewDecoder(io.LimitReader(resp.Body, maxEnterpriseErrorBodyBytes)).Decode(&eng) == nil {
			segs := strings.Split(strings.TrimPrefix(strings.TrimSpace(eng.Name), "/"), "/")
			if len(segs) >= 2 && segs[0] == "projects" && isAllASCIIOnlyDigits(segs[1]) {
				discovered = segs[1]
			}
		}
	}
	g.projectNumMu.Lock()
	g.projectNumProbed = true
	g.projectNumber = discovered
	g.projectNumMu.Unlock()
	if discovered != "" {
		return discovered
	}
	return g.conn.Project
}

func collectEnterpriseInlineAttachments(messages []Message) []enterpriseInlineAttachment {
	var out []enterpriseInlineAttachment
	for _, msg := range messages {
		for _, p := range msg.Parts {
			if p.InlineData == nil || len(p.InlineData.Data) == 0 {
				continue
			}
			mimeType := strings.TrimSpace(p.InlineData.MIMEType)
			if mimeType == "" {
				mimeType = "application/octet-stream"
			}
			out = append(out, enterpriseInlineAttachment{
				fileName: defaultContextFileName(len(out)+1, mimeType),
				mimeType: mimeType,
				data:     p.InlineData.Data,
			})
		}
	}
	return out
}

func defaultContextFileName(index int, mimeType string) string {
	ext := ".bin"
	switch strings.ToLower(strings.TrimSpace(mimeType)) {
	case "image/png":
		ext = ".png"
	case "image/jpeg", "image/jpg":
		ext = ".jpg"
	case "image/webp":
		ext = ".webp"
	case "image/gif":
		ext = ".gif"
	case "application/pdf":
		ext = ".pdf"
	}
	return fmt.Sprintf("attachment-%d%s", index, ext)
}

func (g *GeminiEnterpriseGenerator) uploadContextFiles(
	ctx context.Context,
	sessionResource string,
	files []enterpriseInlineAttachment,
) (string, []string, error) {
	sess := strings.TrimSpace(sessionResource)
	fileIDs := make([]string, 0, len(files))
	for _, f := range files {
		nextSess, fileID, err := g.addContextFile(ctx, sess, f)
		if err != nil {
			return "", nil, err
		}
		if nextSess != "" {
			sess = nextSess
		}
		if fileID != "" {
			fileIDs = append(fileIDs, fileID)
		}
	}
	return sess, fileIDs, nil
}

func (g *GeminiEnterpriseGenerator) addContextFile(
	ctx context.Context,
	sessionResource string,
	att enterpriseInlineAttachment,
) (string, string, error) {
	targetURL, err := g.conn.AddContextFileURL(sessionResource)
	if err != nil {
		return "", "", err
	}
	payload, err := json.Marshal(addContextFileRequest{
		FileName:     att.fileName,
		MimeType:     att.mimeType,
		FileContents: base64.StdEncoding.EncodeToString(att.data),
	})
	if err != nil {
		return "", "", fmt.Errorf("encode addContextFile request: %w", err)
	}
	uploadCtx, cancel := context.WithTimeout(ctx, enterpriseContextFileTimeout)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(uploadCtx, http.MethodPost, targetURL, bytes.NewReader(payload))
	if err != nil {
		return "", "", fmt.Errorf("create addContextFile request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")

	resp, err := g.client.Do(httpReq)
	if err != nil {
		return "", "", mapHTTPTransportError(err)
	}
	defer func() { _ = resp.Body.Close() }()

	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, maxEnterpriseErrorBodyBytes))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if len(raw) == 0 && readErr != nil {
			raw = []byte(readErr.Error())
		}
		return "", "", explainEnterpriseHTTPError(resp.StatusCode, raw, g.conn)
	}
	if readErr != nil {
		return "", "", fmt.Errorf("read addContextFile response: %w", readErr)
	}
	var out addContextFileResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", "", fmt.Errorf("decode addContextFile response: %w", err)
	}
	if strings.TrimSpace(out.FileID) == "" {
		return "", "", errors.New("gemini enterprise addContextFile returned an empty fileId")
	}
	return strings.TrimSpace(out.Session), strings.TrimSpace(out.FileID), nil
}

func canContinueEnterpriseChain(state assistChainState, model, sysHash string, messages []Message) bool {
	if state.sessionName == "" || state.syncedCount <= 0 {
		return false
	}
	if state.model != model || state.sysHash != sysHash {
		return false
	}
	if len(messages) < state.syncedCount+2 {
		return false
	}
	if hashEnterpriseMessages(messages[:state.syncedCount]) != state.prefixHash {
		return false
	}
	syncedReply := messages[state.syncedCount]
	if syncedReply.Role != RoleModel || config.NormalizeProviderID(syncedReply.Provider) != string(config.BuiltInGeminiEnterprise) {
		return false
	}
	for _, trailing := range messages[state.syncedCount+1:] {
		if trailing.Role != RoleUser {
			return false
		}
	}
	return true
}

type enterpriseToolDecl struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Parameters  map[string]any `json:"parameters"`
}

func (g *GeminiEnterpriseGenerator) effectiveSystemInstructions(req *GenerateRequest, shimActive bool) string {
	base := strings.TrimSpace(req.SystemInstruction)
	if g.systemPromptOverride != "" {
		base = g.systemPromptOverride
	}
	if !shimActive {
		return base
	}
	decls := make([]enterpriseToolDecl, 0, len(req.Tools))
	for _, t := range req.Tools {
		params := t.Parameters
		if params == nil {
			params = emptyObjectSchema
		}
		decls = append(decls, enterpriseToolDecl{
			Name:        t.Name,
			Description: t.Description,
			Parameters:  params,
		})
	}
	toolsJSON, err := json.Marshal(decls)
	if err != nil {
		toolsJSON = []byte("[]")
	}
	toolBlock := "<sagittarius_tools>\n" +
		"You can invoke the following JSON-Schema workspace tools when needed:\n" +
		string(toolsJSON) + "\n\n" +
		"Strict tool invocation rules:\n" +
		"1. To call a tool, output ONLY valid JSON wrapped in " + openSagittariusToolCallTag + "..." + closeSagittariusToolCallTag + ":\n" +
		openSagittariusToolCallTag + `{"name":"tool_name","arguments":{"key":"value"}}` + closeSagittariusToolCallTag + "\n" +
		"2. Do NOT wrap " + openSagittariusToolCallTag + " tags inside markdown code fences.\n" +
		"3. After emitting your final " + closeSagittariusToolCallTag + " tag for this turn, STOP generating immediately. Do NOT output any text, explanation, or summary after a tool call.\n" +
		"4. NEVER generate " + enterpriseToolResultTagPrefix + ">, [User], or [Assistant] tags, and NEVER fabricate, predict, or simulate tool outputs or subsequent turns. Only the host executes tools and returns real " + enterpriseToolResultTagPrefix + "> blocks in the next turn.\n" +
		"</sagittarius_tools>"
	if base == "" {
		return toolBlock
	}
	return base + "\n\n" + toolBlock
}

func buildBootstrapQueryText(effSys string, messages []Message) string {
	tailStart := len(messages)
	for tailStart > 0 && messages[tailStart-1].Role == RoleUser {
		tailStart--
	}
	if tailStart == len(messages) && len(messages) > 0 {
		tailStart = len(messages) - 1
	}

	historyMsgs := messages[:tailStart]
	currentMsgs := messages[tailStart:]

	var sections []string
	if effSys != "" {
		sections = append(sections, "<system_instructions>\n"+effSys+"\n</system_instructions>")
	}
	if len(historyMsgs) > 0 {
		if hist := formatEnterpriseHistory(historyMsgs); hist != "" {
			sections = append(sections, "<conversation_history>\n"+hist+"\n</conversation_history>")
		}
	}
	userReq := formatEnterpriseTurnSlice(currentMsgs)
	sections = append(sections, "<user_request>\n"+userReq+"\n</user_request>")
	return strings.Join(sections, "\n\n")
}

func formatEnterpriseHistory(messages []Message) string {
	var blocks []string
	for _, msg := range messages {
		body := formatEnterpriseMessageParts(msg.Role, msg.Parts)
		if strings.TrimSpace(body) == "" {
			continue
		}
		roleLabel := "User"
		if msg.Role == RoleModel {
			roleLabel = "Assistant"
		}
		blocks = append(blocks, "["+roleLabel+"]\n"+body)
	}
	return strings.Join(blocks, "\n\n")
}

func formatEnterpriseTurnSlice(messages []Message) string {
	var blocks []string
	for _, msg := range messages {
		if body := formatEnterpriseMessageParts(msg.Role, msg.Parts); strings.TrimSpace(body) != "" {
			blocks = append(blocks, body)
		}
	}
	return strings.Join(blocks, "\n\n")
}

func formatEnterpriseMessageParts(role Role, parts []Part) string {
	hasStructured := false
	for _, p := range parts {
		if p.FunctionCall != nil || p.FunctionResponse != nil {
			hasStructured = true
			break
		}
	}
	var frags []string
	for _, p := range parts {
		switch {
		case p.FunctionResponse != nil:
			frags = append(frags, formatEnterpriseToolResult(p.FunctionResponse))
		case p.FunctionCall != nil:
			if call := formatEnterpriseToolCall(p.FunctionCall); call != "" {
				frags = append(frags, call)
			}
		case p.Text != "":
			text := p.Text
			if role == RoleModel {
				text = sanitizeEnterpriseModelHistoryText(text)
			}
			if hasStructured && strings.TrimSpace(text) == "" {
				continue
			}
			if text != "" {
				frags = append(frags, text)
			}
		}
	}
	return strings.Join(frags, "\n")
}

// sanitizeEnterpriseModelHistoryText strips any legacy hallucinated
// [User]/<sagittarius_tool_result> continuation that may have been persisted in
// an older session transcript before replay into <conversation_history>.
func sanitizeEnterpriseModelHistoryText(text string) string {
	idx := findPreCallHallucinationOutsideCodeFence(text, false, true)
	if idx < 0 {
		return text
	}
	return strings.TrimRight(text[:idx], " \t\r\n")
}

func formatEnterpriseToolCall(tc *ToolCall) string {
	args := withoutInternalCallID(tc.Args)
	if args == nil {
		args = map[string]any{}
	}
	payload, err := json.Marshal(struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}{
		Name:      tc.Name,
		Arguments: args,
	})
	if err != nil {
		return ""
	}
	return openSagittariusToolCallTag + string(payload) + closeSagittariusToolCallTag
}

func formatEnterpriseToolResult(fr *FunctionResponse) string {
	respMap := fr.Response
	if respMap == nil {
		respMap = map[string]any{}
	}
	payload, err := json.Marshal(respMap)
	if err != nil {
		payload = []byte("{}")
	}
	return fmt.Sprintf(
		`<sagittarius_tool_result id=%q name=%q>%s</sagittarius_tool_result>`,
		fr.CallID, fr.Name, string(payload),
	)
}

func sha256HexString(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

type canonicalMessageDigest struct {
	Role     Role                  `json:"role"`
	Provider string                `json:"provider,omitempty"`
	Parts    []canonicalPartDigest `json:"parts"`
}

type canonicalPartDigest struct {
	Text         string         `json:"text,omitempty"`
	CallID       string         `json:"callId,omitempty"`
	CallName     string         `json:"callName,omitempty"`
	CallArgs     map[string]any `json:"callArgs,omitempty"`
	RespCallID   string         `json:"respCallId,omitempty"`
	RespName     string         `json:"respName,omitempty"`
	RespBody     map[string]any `json:"respBody,omitempty"`
	InlineMIME   string         `json:"inlineMime,omitempty"`
	InlineLength int            `json:"inlineLen,omitempty"`
}

func hashEnterpriseMessages(messages []Message) string {
	h := sha256.New()
	_, _ = h.Write([]byte{'['})
	for i, m := range messages {
		if i > 0 {
			_, _ = h.Write([]byte{','})
		}
		parts := make([]canonicalPartDigest, 0, len(m.Parts))
		for _, p := range m.Parts {
			var pd canonicalPartDigest
			pd.Text = p.Text
			if p.FunctionCall != nil {
				pd.CallID = p.FunctionCall.ID
				pd.CallName = p.FunctionCall.Name
				pd.CallArgs = withoutInternalCallID(p.FunctionCall.Args)
			}
			if p.FunctionResponse != nil {
				pd.RespCallID = p.FunctionResponse.CallID
				pd.RespName = p.FunctionResponse.Name
				pd.RespBody = p.FunctionResponse.Response
			}
			if p.InlineData != nil {
				pd.InlineMIME = p.InlineData.MIMEType
				pd.InlineLength = len(p.InlineData.Data)
			}
			parts = append(parts, pd)
		}
		digest := canonicalMessageDigest{
			Role:     m.Role,
			Provider: config.NormalizeProviderID(m.Provider),
			Parts:    parts,
		}
		if err := jsonv2.MarshalWrite(h, digest, json.DefaultOptionsV1()); err != nil {
			return ""
		}
	}
	_, _ = h.Write([]byte{']'})
	var sum [sha256.Size]byte
	return hex.EncodeToString(h.Sum(sum[:0]))
}

func (g *GeminiEnterpriseGenerator) streamOnce(
	ctx context.Context,
	body []byte,
	shimActive bool,
	tools []ToolDeclaration,
	ch chan<- StreamResponse,
	capturedSession *string,
	poisonedSession *bool,
) (res preOutputAttempt) {
	streamCtx := ctx
	if g.timeout > 0 {
		var cancel context.CancelFunc
		streamCtx, cancel = context.WithTimeout(ctx, g.timeout)
		defer cancel()
	}
	// gemini-enterprise exposes firstTokenTimeout (not connectTimeout) in
	// /providers; dial/TLS hangs are bounded by newProviderTransport().
	guard := newStallGuard(streamCtx, g.providerID, 0, g.firstTokenTimeout)
	defer guard.stop()
	defer func() { res.err = guard.classify(res.err) }()
	guard.headersReceived()
	streamCtx = guard.ctx

	// Derive a dedicated request context so truncating a hallucinated
	// continuation can abort the HTTP stream immediately without cancelling
	// streamCtx (which still delivers rescued ToolCalls and Done to ch).
	reqCtx, cancelReq := context.WithCancel(streamCtx)
	defer cancelReq()

	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, g.url, bytes.NewReader(body))
	if err != nil {
		return preOutputAttempt{err: fmt.Errorf("create Gemini Enterprise request: %w", err)}
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json, text/event-stream")

	resp, err := g.client.Do(httpReq)
	if err != nil {
		return preOutputAttempt{err: mapHTTPTransportError(err)}
	}
	defer func() {
		// Read-only HTTP response stream teardown.
		_ = resp.Body.Close()
	}()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		rawErr, readErr := io.ReadAll(io.LimitReader(resp.Body, maxEnterpriseErrorBodyBytes))
		if len(rawErr) == 0 && readErr != nil {
			rawErr = []byte(readErr.Error())
		}
		retryable, retryAfter := classifyRetryableHTTPStatus(resp.StatusCode, string(rawErr), resp.Header.Get("Retry-After"))
		return preOutputAttempt{
			retryable:  retryable,
			retryAfter: retryAfter,
			err:        explainEnterpriseHTTPError(resp.StatusCode, rawErr, g.conn),
		}
	}

	emitted := false
	emittedNonWhitespaceText := false
	filter := newEnterpriseToolStreamFilter(tools)
	var groundingSources []enterpriseGroundingSource
	seenSourceKeys := make(map[string]struct{})

	emitChunk := func(sr StreamResponse) bool {
		if chunkEmitsVisibleOutput(sr) {
			emitted = true
		}
		if strings.TrimSpace(sr.TextDelta) != "" {
			emittedNonWhitespaceText = true
		}
		return sendOrDone(streamCtx, ch, sr)
	}

	handleAssistChunk := func(chunk streamAssistResponse) error {
		if chunk.Error != nil {
			return explainEnterpriseAPIError(chunk.Error.Code, chunk.Error.Status, chunk.Error.Message, chunk.Error.reasons(), g.conn)
		}
		if chunk.SessionInfo != nil {
			if s := strings.TrimSpace(chunk.SessionInfo.Session); s != "" {
				*capturedSession = s
			}
		}
		if chunk.Answer == nil {
			return nil
		}
		if chunk.Answer.CustomerPolicyEnforcementResult != nil &&
			strings.EqualFold(strings.TrimSpace(chunk.Answer.CustomerPolicyEnforcementResult.Verdict), "BLOCK") {
			return errors.New("gemini enterprise response blocked by customer policy enforcement (Model Armor verdict: BLOCK)")
		}
		if strings.EqualFold(strings.TrimSpace(chunk.Answer.State), "FAILED") {
			if len(chunk.Answer.AssistSkippedReasons) > 0 {
				return fmt.Errorf(
					"gemini enterprise streamAssist failed (state=FAILED, reasons=%s)",
					strings.Join(chunk.Answer.AssistSkippedReasons, ", "),
				)
			}
			return errors.New("gemini enterprise streamAssist failed (state=FAILED)")
		}

		for _, reply := range chunk.Answer.Replies {
			if reply.GroundedContent == nil {
				continue
			}
			if reply.GroundedContent.TextGroundingMetadata != nil {
				collectEnterpriseGroundingSources(
					reply.GroundedContent.TextGroundingMetadata.References,
					seenSourceKeys,
					&groundingSources,
				)
			}
			content := reply.GroundedContent.Content
			if content == nil || content.Text == "" {
				continue
			}
			guard.firstOutput()
			if content.Thought {
				if !emitChunk(StreamResponse{ReasoningDelta: content.Text}) {
					return streamCtx.Err()
				}
				continue
			}
			if shimActive {
				safe, stopped := filter.push(content.Text)
				if safe != "" {
					if !emitChunk(StreamResponse{TextDelta: safe}) {
						return streamCtx.Err()
					}
				}
				if stopped {
					cancelReq()
					return errEnterpriseHallucinatedStop
				}
			} else {
				if !emitChunk(StreamResponse{TextDelta: content.Text}) {
					return streamCtx.Err()
				}
			}
		}
		return nil
	}

	if err := readStreamAssistBody(resp.Body, handleAssistChunk); err != nil {
		truncated := errors.Is(err, errEnterpriseHallucinatedStop) || (filter.stopped && streamCtx.Err() == nil)
		if !truncated {
			if errors.Is(err, context.Canceled) && streamCtx.Err() != nil {
				return preOutputAttempt{emitted: emitted, err: streamCtx.Err()}
			}
			return preOutputAttempt{emitted: emitted, err: err}
		}
	}

	var toolCalls []ToolCall
	var hallucinated bool
	if shimActive {
		var trailingProse string
		var toolCallErr *EnterpriseToolCallError
		trailingProse, toolCalls, hallucinated, toolCallErr = filter.finish()
		if toolCallErr != nil {
			*poisonedSession = true
			slog.Warn("gemini enterprise rejected unrepairable or truncated tool call",
				"provider", g.providerID,
				"tool", toolCallErr.ToolName,
				"truncated", toolCallErr.Truncated,
				"err", toolCallErr.Cause,
			)
			return preOutputAttempt{emitted: true, err: toolCallErr}
		}
		if hallucinated {
			*poisonedSession = true
			slog.Warn("gemini enterprise stream truncated hallucinated continuation",
				"provider", g.providerID,
				"rescued_tool_calls", len(toolCalls),
				"had_prose", emittedNonWhitespaceText || strings.TrimSpace(trailingProse) != "",
			)
		}
		if trailingProse != "" {
			if !emitChunk(StreamResponse{TextDelta: trailingProse}) {
				return preOutputAttempt{emitted: emitted, err: streamCtx.Err()}
			}
		}
		if len(toolCalls) > 0 {
			if !emitChunk(StreamResponse{ToolCalls: toolCalls}) {
				return preOutputAttempt{emitted: emitted, err: streamCtx.Err()}
			}
		}
	}

	if len(toolCalls) == 0 && len(groundingSources) > 0 {
		if footer := formatEnterpriseGroundingSources(groundingSources); footer != "" {
			if !emitChunk(StreamResponse{TextDelta: footer}) {
				return preOutputAttempt{emitted: emitted, err: streamCtx.Err()}
			}
		}
	}

	if stall := guard.classify(nil); stall != nil {
		return preOutputAttempt{emitted: emitted, err: stall}
	}
	doneResp := StreamResponse{Done: true}
	if hallucinated && len(toolCalls) == 0 && !emittedNonWhitespaceText {
		doneResp.FinishReason = "malformed_response"
	}
	if !sendOrDone(streamCtx, ch, doneResp) {
		return preOutputAttempt{emitted: emitted, err: streamCtx.Err()}
	}
	return preOutputAttempt{emitted: emitted}
}

type enterpriseGroundingSource struct {
	title string
	uri   string
}

func collectEnterpriseGroundingSources(
	refs []streamAssistGroundingReference,
	seen map[string]struct{},
	out *[]enterpriseGroundingSource,
) {
	for _, ref := range refs {
		if ref.DocumentMetadata == nil {
			continue
		}
		uri := strings.TrimSpace(ref.DocumentMetadata.URI)
		title := strings.TrimSpace(ref.DocumentMetadata.Title)
		domain := strings.TrimSpace(ref.DocumentMetadata.Domain)
		if uri != "" && !isSafeCitationURI(uri) {
			uri = ""
		}
		if title == "" {
			title = domain
		}
		if title == "" {
			title = uri
		}
		if title == "" && uri == "" {
			continue
		}
		key := uri
		if key == "" {
			key = "title:" + strings.ToLower(title)
		}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		*out = append(*out, enterpriseGroundingSource{title: title, uri: uri})
	}
}

func isSafeCitationURI(raw string) bool {
	lower := strings.ToLower(strings.TrimSpace(raw))
	return strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "http://")
}

func formatEnterpriseGroundingSources(sources []enterpriseGroundingSource) string {
	if len(sources) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\n**Sources:**\n")
	for _, s := range sources {
		safeTitle := strings.NewReplacer("[", `\[`, "]", `\]`, "\n", " ", "\r", " ").Replace(s.title)
		if s.uri != "" {
			fmt.Fprintf(&b, "- [%s](%s)\n", safeTitle, s.uri)
		} else {
			fmt.Fprintf(&b, "- %s\n", safeTitle)
		}
	}
	return b.String()
}

func readStreamAssistBody(r io.Reader, onChunk func(streamAssistResponse) error) error {
	br := bufio.NewReaderSize(r, 64*1024)
	first, ok, err := peekFirstNonWhitespaceByte(br)
	if err != nil {
		return fmt.Errorf("read streamAssist response: %w", err)
	}
	if !ok {
		return nil
	}

	switch first {
	case '[':
		return decodeStreamAssistJSONArray(br, onChunk)
	case '{':
		return decodeStreamAssistJSONObjects(br, onChunk)
	default:
		return decodeStreamAssistSSE(br, onChunk)
	}
}

func peekFirstNonWhitespaceByte(br *bufio.Reader) (byte, bool, error) {
	// Strip optional leading UTF-8 BOM (EF BB BF).
	if bom, err := br.Peek(3); err == nil && bom[0] == 0xef && bom[1] == 0xbb && bom[2] == 0xbf {
		if _, dErr := br.Discard(3); dErr != nil {
			return 0, false, dErr
		}
	}
	for {
		b, err := br.ReadByte()
		if errors.Is(err, io.EOF) {
			return 0, false, nil
		}
		if err != nil {
			return 0, false, err
		}
		switch b {
		case ' ', '\t', '\r', '\n':
			continue
		default:
			if uErr := br.UnreadByte(); uErr != nil {
				return 0, false, uErr
			}
			return b, true, nil
		}
	}
}

func decodeStreamAssistJSONArray(r io.Reader, onChunk func(streamAssistResponse) error) error {
	dec := json.NewDecoder(r)
	tok, err := dec.Token()
	if err != nil {
		return fmt.Errorf("decode streamAssist JSON array start: %w", err)
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '[' {
		return fmt.Errorf("decode streamAssist JSON stream: expected '[', got %v", tok)
	}
	for dec.More() {
		var chunk streamAssistResponse
		if err := dec.Decode(&chunk); err != nil {
			return fmt.Errorf("decode streamAssist chunk: %w", err)
		}
		if err := onChunk(chunk); err != nil {
			return err
		}
	}
	if _, err := dec.Token(); err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("decode streamAssist JSON array end: %w", err)
	}
	return nil
}

func decodeStreamAssistJSONObjects(r io.Reader, onChunk func(streamAssistResponse) error) error {
	dec := json.NewDecoder(r)
	for {
		var chunk streamAssistResponse
		err := dec.Decode(&chunk)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("decode streamAssist JSON object: %w", err)
		}
		if err := onChunk(chunk); err != nil {
			return err
		}
	}
}

func decodeStreamAssistSSE(r io.Reader, onChunk func(streamAssistResponse) error) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), maxEnterpriseSSEScannerBytes)

	var (
		eventBuf      bytes.Buffer
		unexpectedBuf strings.Builder
		sawData       bool
	)
	recordUnexpected := func(line []byte) {
		if unexpectedBuf.Len() >= maxEnterpriseUnexpectedPreviewBytes {
			return
		}
		if unexpectedBuf.Len() > 0 && unexpectedBuf.Len() < maxEnterpriseUnexpectedPreviewBytes {
			unexpectedBuf.WriteByte(' ')
		}
		rem := maxEnterpriseUnexpectedPreviewBytes - unexpectedBuf.Len()
		if rem > 0 {
			unexpectedBuf.WriteString(truncateUTF8Bytes(string(line), rem))
		}
	}

	flushEvent := func() error {
		payload := bytes.TrimSpace(eventBuf.Bytes())
		if len(payload) == 0 || bytes.Equal(payload, sseDoneBytes) {
			eventBuf.Reset()
			return nil
		}
		var chunk streamAssistResponse
		err := json.Unmarshal(payload, &chunk)
		eventBuf.Reset()
		if err != nil {
			return fmt.Errorf("decode streamAssist SSE data: %w", err)
		}
		return onChunk(chunk)
	}

	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			if err := flushEvent(); err != nil {
				return err
			}
			continue
		}
		if line[0] == ':' {
			continue
		}
		if bytes.HasPrefix(line, sseEventPrefix) || bytes.HasPrefix(line, sseIDPrefix) || bytes.HasPrefix(line, sseRetryPrefix) {
			continue
		}
		rawData, ok := bytes.CutPrefix(line, sseDataPrefix)
		if !ok {
			recordUnexpected(line)
			continue
		}
		sawData = true
		data := bytes.TrimSpace(rawData)
		if bytes.Equal(data, sseDoneBytes) {
			return flushEvent()
		}
		if eventBuf.Len() > 0 {
			eventBuf.WriteByte('\n')
		}
		eventBuf.Write(data)
		if json.Valid(eventBuf.Bytes()) {
			if err := flushEvent(); err != nil {
				return err
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read streamAssist SSE stream: %w", err)
	}
	if err := flushEvent(); err != nil {
		return err
	}
	if !sawData && unexpectedBuf.Len() > 0 {
		return fmt.Errorf(
			"gemini enterprise streamAssist returned unexpected non-JSON/SSE body (possible SSO login page or proxy error): %q",
			unexpectedBuf.String(),
		)
	}
	return nil
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// enterpriseToolStreamFilter holds back potential <sagittarius_tool_call> spans
// during streaming so raw XML tool tags never leak into TextDelta, parses
// completed blocks into []ToolCall, suppresses inter-call whitespace, and stops
// immediately if the model hallucinates a subsequent [User]/[Assistant] turn or
// <sagittarius_tool_result> block instead of stopping after its tool calls.
// Zero value is ready for use.
type enterpriseToolStreamFilter struct {
	schemas          enterpriseToolSchemaIndex
	inTag            bool
	sawValidToolCall bool
	stopped          bool
	hallucinated     bool
	inCodeFence      bool
	notAtLineStart   bool
	buf              []byte
	tagScanPos       int
	tagInString      bool
	tagEscaped       bool
	parsedCalls      []ToolCall
	toolCallErr      *EnterpriseToolCallError
}

func newEnterpriseToolStreamFilter(tools []ToolDeclaration) enterpriseToolStreamFilter {
	return enterpriseToolStreamFilter{
		schemas: newEnterpriseToolSchemaIndex(tools),
	}
}

func (f *enterpriseToolStreamFilter) resetTagScan() {
	f.tagScanPos = 0
	f.tagInString = false
	f.tagEscaped = false
}

func (f *enterpriseToolStreamFilter) consumeBufPrefix(n int) {
	rem := len(f.buf) - n
	if rem <= 0 {
		f.buf = f.buf[:0]
	} else {
		copy(f.buf, f.buf[n:])
		f.buf = f.buf[:rem]
	}
	f.resetTagScan()
}

func (f *enterpriseToolStreamFilter) clearBuf() {
	f.buf = f.buf[:0]
	f.resetTagScan()
}

func (f *enterpriseToolStreamFilter) emitPreCall(dst *strings.Builder, s string) {
	if s == "" {
		return
	}
	dst.WriteString(s)
	inFence, atStart := advanceFenceState(s, f.inCodeFence, !f.notAtLineStart)
	f.inCodeFence = inFence
	f.notAtLineStart = !atStart
}

func (f *enterpriseToolStreamFilter) push(delta string) (string, bool) {
	if f.stopped || delta == "" {
		return "", f.stopped
	}
	f.buf = append(f.buf, delta...)
	var safe strings.Builder

	for {
		if f.inTag {
			closeIdx, hallucIdx := f.scanInTag()
			if closeIdx < 0 {
				if hallucIdx >= 0 {
					f.buf = f.buf[:hallucIdx]
					f.resetTagScan()
					f.hallucinated = true
					f.stopped = true
				}
				break
			}
			raw := string(f.buf[:closeIdx])
			if tc, parseErr := parseEnterpriseToolCallJSONWithSchema(raw, true, f.schemas); parseErr == nil {
				f.consumeBufPrefix(closeIdx + len(closeSagittariusToolCallTag))
				f.inTag = false
				f.parsedCalls = append(f.parsedCalls, tc)
				f.sawValidToolCall = true
			} else if looksLikeAttemptedToolCallJSON(raw) {
				// If raw does not end with '}' (e.g. an odd unescaped quote
				// flipped string parity before a literal </sagittarius_tool_call>
				// embedded inside file content, or the payload was cut off mid-value),
				// wait until EOF so finish() can split on the real outer closing tag
				// via LastIndex or report Truncated=true.
				if !strings.HasSuffix(stripEnterpriseToolFence(raw), "}") {
					if hallucIdx < 0 {
						hallucIdx = findHallucinatedBoundaryOutsideStrings(f.buf)
					}
					if hallucIdx >= 0 {
						f.buf = f.buf[:hallucIdx]
						f.resetTagScan()
						f.hallucinated = true
						f.stopped = true
					}
					break
				}
				f.toolCallErr = &EnterpriseToolCallError{
					ToolName:  extractAttemptedToolName(raw),
					Truncated: false,
					Cause:     parseErr,
				}
				f.parsedCalls = nil
				f.clearBuf()
				f.inTag = false
				f.stopped = true
				break
			} else if !f.sawValidToolCall {
				f.consumeBufPrefix(closeIdx + len(closeSagittariusToolCallTag))
				f.inTag = false
				f.emitPreCall(&safe, openSagittariusToolCallTag+raw+closeSagittariusToolCallTag)
			} else {
				f.consumeBufPrefix(closeIdx + len(closeSagittariusToolCallTag))
				f.inTag = false
				f.hallucinated = true
			}
			continue
		}

		if f.sawValidToolCall {
			openIdx := bytes.Index(f.buf, openSagittariusToolCallTagBytes)
			if openIdx >= 0 {
				gap := string(f.buf[:openIdx])
				if detectPostCallHallucination(gap) {
					f.clearBuf()
					f.hallucinated = true
					f.stopped = true
					break
				}
				f.consumeBufPrefix(openIdx + len(openSagittariusToolCallTag))
				f.inTag = true
				continue
			}
			if detectPostCallHallucination(string(f.buf)) {
				f.clearBuf()
				f.hallucinated = true
				f.stopped = true
			}
			break
		}

		bufStr := string(f.buf)
		openIdx := bytes.Index(f.buf, openSagittariusToolCallTagBytes)
		hallucIdx := findPreCallHallucinationOutsideCodeFence(bufStr, f.inCodeFence, !f.notAtLineStart)

		if hallucIdx >= 0 && (openIdx < 0 || hallucIdx < openIdx) {
			prefix := strings.TrimRight(bufStr[:hallucIdx], " \t\r\n")
			f.emitPreCall(&safe, prefix)
			f.clearBuf()
			f.hallucinated = true
			f.stopped = true
			break
		}
		if openIdx >= 0 {
			f.emitPreCall(&safe, bufStr[:openIdx])
			f.consumeBufPrefix(openIdx + len(openSagittariusToolCallTag))
			f.inTag = true
			continue
		}

		keep := longestPreCallHoldback(bufStr, f.inCodeFence, !f.notAtLineStart)
		emitLen := len(f.buf) - keep
		if emitLen > 0 {
			f.emitPreCall(&safe, bufStr[:emitLen])
			f.consumeBufPrefix(emitLen)
		}
		break
	}

	return safe.String(), f.stopped
}

// scanInTag incrementally scans f.buf from the committed quote-parity cursor
// (tagScanPos, tagInString, tagEscaped) for either </sagittarius_tool_call> or
// a hallucinated turn boundary outside JSON string literals. When neither is
// found it advances the cursor up to len(buf)-maxInTagLookback so subsequent
// streaming chunks stay O(len(delta)) while still catching split boundaries.
func (f *enterpriseToolStreamFilter) scanInTag() (closeIdx, hallucIdx int) {
	hallucIdx = -1
	buf := f.buf
	n := len(buf)
	if n == 0 || f.tagScanPos >= n {
		return -1, -1
	}

	commitAt := max(n-maxInTagLookback, f.tagScanPos)
	inString := f.tagInString
	escaped := f.tagEscaped
	newScanPos, newInString, newEscaped := f.tagScanPos, inString, escaped
	committed := false
	tagLen := len(closeSagittariusToolCallTagBytes)

	for i := f.tagScanPos; i < n; i++ {
		if !committed && i == commitAt {
			newScanPos, newInString, newEscaped = i, inString, escaped
			committed = true
		}
		ch := buf[i]
		if inString {
			if escaped {
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
				continue
			}
			if ch == '"' {
				inString = false
			}
			continue
		}
		if ch == '"' {
			inString = true
			continue
		}
		if ch == '<' && i+tagLen <= n && bytes.Equal(buf[i:i+tagLen], closeSagittariusToolCallTagBytes) {
			return i, hallucIdx
		}
		if (ch == '\n' || ch == '\r') && hallucIdx < 0 {
			for _, sentinel := range enterpriseInTagHallucinationSentinelBytes {
				if bytes.HasPrefix(buf[i:], sentinel) {
					hallucIdx = i
					break
				}
			}
		}
	}

	if hallucIdx < 0 && committed {
		f.tagScanPos = newScanPos
		f.tagInString = newInString
		f.tagEscaped = newEscaped
	}
	return -1, hallucIdx
}

// findHallucinatedBoundaryOutsideStrings detects a fabricated [User] or
// <sagittarius_tool_result id=...> boundary appended after an unclosed
// <sagittarius_tool_call> tag outside JSON string literals.
func findHallucinatedBoundaryOutsideStrings(buf []byte) int {
	inString := false
	escaped := false
	for i := 0; i < len(buf); i++ {
		ch := buf[i]
		if inString {
			if escaped {
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
				continue
			}
			if ch == '"' {
				inString = false
			}
			continue
		}
		if ch == '"' {
			inString = true
			continue
		}
		if ch == '\n' || ch == '\r' {
			for _, sentinel := range enterpriseInTagHallucinationSentinelBytes {
				if bytes.HasPrefix(buf[i:], sentinel) {
					return i
				}
			}
		}
	}
	return -1
}

func (f *enterpriseToolStreamFilter) finish() (string, []ToolCall, bool, *EnterpriseToolCallError) {
	if f.toolCallErr != nil {
		f.clearBuf()
		f.inTag = false
		return "", nil, false, f.toolCallErr
	}
	buf := string(f.buf)
	f.clearBuf()

	var trailing string
	for f.inTag {
		// Odd-quote recovery: if an odd number of unescaped '"' inside a string
		// caused scanInTag to miss </sagittarius_tool_call>,
		// split on the genuine outer closing tag so closed-tag repair can run.
		if raw, rest, found := splitClosedTagAtEOF(buf); found {
			f.inTag = false
			if tc, parseErr := parseEnterpriseToolCallJSONWithSchema(raw, true, f.schemas); parseErr == nil {
				f.parsedCalls = append(f.parsedCalls, tc)
				f.sawValidToolCall = true
				trimmed := strings.TrimSpace(rest)
				if strings.HasPrefix(trimmed, openSagittariusToolCallTag) {
					openIdx := strings.Index(rest, openSagittariusToolCallTag)
					buf = rest[openIdx+len(openSagittariusToolCallTag):]
					f.inTag = true
					continue
				}
				if trimmed != "" {
					f.hallucinated = true
				}
				buf = ""
				break
			} else if looksLikeAttemptedToolCallJSON(raw) {
				f.toolCallErr = &EnterpriseToolCallError{
					ToolName:  extractAttemptedToolName(raw),
					Truncated: isStructurallyTruncatedToolJSON(raw, f.schemas),
					Cause:     parseErr,
				}
				f.parsedCalls = nil
				return "", nil, false, f.toolCallErr
			} else if !f.sawValidToolCall && !f.stopped {
				trailing = openSagittariusToolCallTag + raw + closeSagittariusToolCallTag + rest
				buf = ""
				break
			} else {
				f.hallucinated = true
				buf = ""
				break
			}
		}

		// Truly unclosed tag at EOF: allow ONLY strictly valid RFC 8259 JSON
		// (closed=false disables jsonrepair/quote-repair so a cut-off write_file
		// can never be auto-closed and write half a file to disk).
		if tc, parseErr := parseEnterpriseToolCallJSONWithSchema(buf, false, f.schemas); parseErr == nil {
			f.parsedCalls = append(f.parsedCalls, tc)
			f.sawValidToolCall = true
		} else if looksLikeAttemptedToolCallJSON(buf) {
			if f.stopped && f.sawValidToolCall {
				// Already cut short due to a hallucinated continuation after at
				// least one valid tool call: keep the valid calls and reset chain.
				f.hallucinated = true
			} else {
				f.toolCallErr = &EnterpriseToolCallError{
					ToolName:  extractAttemptedToolName(buf),
					Truncated: true,
					Cause:     parseErr,
				}
				f.parsedCalls = nil
				f.inTag = false
				return "", nil, false, f.toolCallErr
			}
		} else if !f.sawValidToolCall && !f.stopped {
			trailing = openSagittariusToolCallTag + buf
		} else if strings.TrimSpace(buf) != "" {
			f.hallucinated = true
		}
		buf = ""
		f.inTag = false
	}

	if buf != "" {
		if f.sawValidToolCall {
			if strings.TrimSpace(buf) != "" {
				f.hallucinated = true
			}
		} else if !f.stopped {
			trailing = buf
		}
	}
	return trailing, f.parsedCalls, f.hallucinated, nil
}

// splitClosedTagAtEOF finds the outer </sagittarius_tool_call> closing tag in
// buf at stream end when streaming string tracking got out of sync due to an
// odd number of unescaped double quotes inside a JSON string. For multi-call
// streams it first splits on a closing tag immediately followed by whitespace
// and another <sagittarius_tool_call> whose preceding payload ends with '}';
// otherwise it uses strings.LastIndex so a literal </sagittarius_tool_call>
// inside file content never shadows the real outer closer.
func splitClosedTagAtEOF(buf string) (raw, rest string, found bool) {
	tagLen := len(closeSagittariusToolCallTag)
	searchFrom := 0
	for {
		rel := strings.Index(buf[searchFrom:], closeSagittariusToolCallTag)
		if rel < 0 {
			break
		}
		idx := searchFrom + rel
		after := buf[idx+tagLen:]
		trimmedAfter := strings.TrimSpace(after)
		if strings.HasPrefix(trimmedAfter, openSagittariusToolCallTag) &&
			strings.HasSuffix(stripEnterpriseToolFence(buf[:idx]), "}") {
			return buf[:idx], after, true
		}
		searchFrom = idx + tagLen
	}
	if lastIdx := strings.LastIndex(buf, closeSagittariusToolCallTag); lastIdx >= 0 {
		return buf[:lastIdx], buf[lastIdx+tagLen:], true
	}
	return "", "", false
}

func detectPostCallHallucination(buf string) bool {
	if buf == "" {
		return false
	}
	if strings.Contains(buf, enterpriseToolResultTagPrefix) {
		return true
	}
	if hasLineMarker(buf, "[User]") || hasLineMarker(buf, "[Assistant]") {
		return true
	}
	return len(strings.TrimSpace(buf)) > enterpriseMaxPostCallProseBytes
}

func hasLineMarker(s, marker string) bool {
	mLen := len(marker)
	atStart := true
	for i := 0; i < len(s); i++ {
		if atStart && strings.HasPrefix(s[i:], marker) {
			rest := s[i+mLen:]
			j := 0
			for j < len(rest) && (rest[j] == ' ' || rest[j] == '\t') {
				j++
			}
			if j < len(rest) && (rest[j] == '\n' || rest[j] == '\r') {
				return true
			}
		}
		atStart = s[i] == '\n' || s[i] == '\r'
	}
	return false
}

func startsCodeFenceLine(s string) bool {
	spaces := 0
	for spaces < len(s) && spaces < 3 && s[spaces] == ' ' {
		spaces++
	}
	return strings.HasPrefix(s[spaces:], "```")
}

func advanceFenceState(s string, inFence, atLineStart bool) (bool, bool) {
	for i := 0; i < len(s); {
		if atLineStart && startsCodeFenceLine(s[i:]) {
			inFence = !inFence
		}
		nl := strings.IndexByte(s[i:], '\n')
		if nl < 0 {
			return inFence, false
		}
		i += nl + 1
		atLineStart = true
	}
	return inFence, atLineStart
}

func findPreCallHallucinationOutsideCodeFence(buf string, inFence, atLineStart bool) int {
	for i := 0; i < len(buf); {
		if atLineStart {
			if startsCodeFenceLine(buf[i:]) {
				inFence = !inFence
				nl := strings.IndexByte(buf[i:], '\n')
				if nl < 0 {
					return -1
				}
				i += nl + 1
				atLineStart = true
				continue
			}
			if !inFence {
				if strings.HasPrefix(buf[i:], "[User]\n"+enterpriseToolResultTagPrefix) ||
					strings.HasPrefix(buf[i:], "[User]\r\n"+enterpriseToolResultTagPrefix) {
					return i
				}
			}
		}
		if !inFence && strings.HasPrefix(buf[i:], enterpriseToolResultTagPrefix+" id=") {
			if i == 0 || buf[i-1] != '`' {
				return i
			}
		}
		atLineStart = buf[i] == '\n'
		i++
	}
	return -1
}

func longestPreCallHoldback(buf string, startInFence, startAtLineStart bool) int {
	keep := longestSuffixMatchingPrefix(buf, openSagittariusToolCallTag)

	// Hold back a partial line-start code fence (0..3 spaces + 1..2 backticks)
	// split across stream chunks so fence state toggles accurately.
	lastNL := strings.LastIndexByte(buf, '\n')
	tailStart := -1
	if lastNL >= 0 {
		tailStart = lastNL + 1
	} else if startAtLineStart {
		tailStart = 0
	}
	if tailStart >= 0 && tailStart < len(buf) {
		tail := buf[tailStart:]
		spaces := 0
		for spaces < len(tail) && spaces < 3 && tail[spaces] == ' ' {
			spaces++
		}
		rem := tail[spaces:]
		if rem == "`" || rem == "``" {
			keep = max(keep, len(tail))
		}
	}

	endInFence, _ := advanceFenceState(buf, startInFence, startAtLineStart)
	if !endInFence {
		for _, sentinel := range enterprisePreCallHallucinationSentinels {
			keep = max(keep, longestSuffixMatchingPrefix(buf, sentinel))
		}
	}
	return keep
}

func longestSuffixMatchingPrefix(s, prefix string) int {
	maxCheck := min(len(s), len(prefix)-1)
	for k := maxCheck; k > 0; k-- {
		if s[len(s)-k:] == prefix[:k] {
			return k
		}
	}
	return 0
}

func sanitizeToolCallIDSegment(name string) string {
	var b strings.Builder
	b.Grow(min(len(name), maxSanitizedToolNameLen))
	lastUnderscore := false
	for i := 0; i < len(name) && b.Len() < maxSanitizedToolNameLen; i++ {
		ch := name[i]
		isAlphaNum := (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9')
		if isAlphaNum || ch == '-' || ch == '_' {
			b.WriteByte(ch)
			lastUnderscore = ch == '_'
			continue
		}
		if b.Len() > 0 && !lastUnderscore {
			b.WriteByte('_')
			lastUnderscore = true
		}
	}
	out := strings.Trim(b.String(), "_")
	if out == "" {
		return fallbackSanitizedToolName
	}
	return out
}

func mintEnterpriseToolCallID(name string) string {
	var rnd [4]byte
	// crypto/rand.Read in Go 1.24+ fills rnd from the OS CSPRNG without returning an error.
	_, _ = rand.Read(rnd[:])
	seq := enterpriseToolCallSeq.Add(1)
	return fmt.Sprintf("call_%s_%s_%d", sanitizeToolCallIDSegment(name), hex.EncodeToString(rnd[:]), seq)
}

type googleJSONErrorEnvelope struct {
	Error *googleJSONErrorBody `json:"error"`
}

type googleJSONErrorBody struct {
	Code    int                     `json:"code"`
	Message string                  `json:"message"`
	Status  string                  `json:"status"`
	Details []googleJSONErrorDetail `json:"details"`
}

type googleJSONErrorDetail struct {
	Reason string `json:"reason"`
}

func (b *googleJSONErrorBody) reasons() []string {
	if b == nil {
		return nil
	}
	var out []string
	for _, d := range b.Details {
		if r := strings.TrimSpace(d.Reason); r != "" {
			out = append(out, r)
		}
	}
	return out
}

func explainEnterpriseHTTPError(httpStatus int, raw []byte, conn GeminiEnterpriseConnection) error {
	trimmed := bytes.TrimSpace(stripBOM(raw))
	var parsed *googleJSONErrorBody

	if len(trimmed) > 0 {
		switch trimmed[0] {
		case '{':
			var env googleJSONErrorEnvelope
			if err := json.Unmarshal(trimmed, &env); err == nil && env.Error != nil {
				parsed = env.Error
			}
		case '[':
			var arr []googleJSONErrorEnvelope
			if err := json.Unmarshal(trimmed, &arr); err == nil && len(arr) > 0 && arr[0].Error != nil {
				parsed = arr[0].Error
			}
		}
	}

	status := ""
	msg := ""
	var reasons []string
	if parsed != nil {
		status = strings.TrimSpace(parsed.Status)
		msg = strings.TrimSpace(parsed.Message)
		reasons = parsed.reasons()
	}
	if msg == "" {
		msg = extractHTTPErrorMessage(string(trimmed))
	}
	return explainEnterpriseAPIError(httpStatus, status, msg, reasons, conn)
}

func explainEnterpriseAPIError(
	httpStatus int,
	apiStatus string,
	msg string,
	reasons []string,
	conn GeminiEnterpriseConnection,
) error {
	combinedLower := strings.ToLower(msg + " " + apiStatus + " " + strings.Join(reasons, " "))

	if isOverflowMessage(combinedLower) {
		return wrapContextOverflow(msg)
	}

	switch {
	case httpStatus == http.StatusForbidden &&
		(strings.Contains(combinedLower, "user_project_denied") ||
			strings.Contains(combinedLower, "quota project") ||
			strings.Contains(combinedLower, "serviceusage.services.use")):
		return fmt.Errorf(
			"gemini enterprise quota project %s rejected the request (403 USER_PROJECT_DENIED): %s. "+
				"Run `gcloud auth application-default set-quota-project %s` and ensure your user has %s and %s enabled",
			conn.QuotaProject, msg, conn.Project, EnterpriseQuotaRole, enterpriseAPIService,
		)

	case httpStatus == http.StatusForbidden &&
		(strings.Contains(combinedLower, "service_disabled") ||
			strings.Contains(combinedLower, "has not been used in project") ||
			strings.Contains(combinedLower, "it is disabled")):
		return fmt.Errorf(
			"the Discovery Engine API is not enabled in project %s: %s. "+
				"Enable it with: gcloud services enable %s --project %s",
			conn.Project, msg, enterpriseAPIService, conn.Project,
		)

	case httpStatus == http.StatusForbidden || strings.EqualFold(apiStatus, "PERMISSION_DENIED"):
		return fmt.Errorf(
			"gemini enterprise permission denied on project %s (403 PERMISSION_DENIED): %s. "+
				"Verify your user holds an active Gemini Enterprise seat license plus %s and %s on project %s",
			conn.Project, msg, EnterpriseRequiredRole, EnterpriseQuotaRole, conn.Project,
		)

	case httpStatus == http.StatusUnauthorized || strings.EqualFold(apiStatus, "UNAUTHENTICATED"):
		return fmt.Errorf(
			"%w: Gemini Enterprise rejected the OAuth/ADC credentials (%s). Re-authenticate with `gcloud auth application-default login`",
			ErrInvalidAPIKey, msg,
		)

	case httpStatus == http.StatusNotFound || strings.EqualFold(apiStatus, "NOT_FOUND"):
		return fmt.Errorf(
			"%w: Gemini Enterprise engine %q (location %q, assistant %q) was not found in project %s: %s. "+
				"Verify the Engine / App ID and multi-region (global, us, or eu) in Cloud Console -> Agentspace / Gemini Enterprise -> Apps",
			ErrModelNotFound, conn.Engine, conn.Location, conn.Assistant, conn.Project, msg,
		)

	case httpStatus == http.StatusTooManyRequests || strings.EqualFold(apiStatus, "RESOURCE_EXHAUSTED"):
		if msg == "" {
			msg = "quota or rate limit exceeded"
		}
		return fmt.Errorf("%w: %s", ErrQuotaExceeded, msg)
	}

	if httpStatus >= 500 {
		return &httpStatusError{Status: httpStatus, Message: msg}
	}
	if strings.Contains(combinedLower, "webgrounding") ||
		strings.Contains(combinedLower, "web_grounding") ||
		strings.Contains(combinedLower, "web grounding") {
		return fmt.Errorf(
			"gemini enterprise error (HTTP %d): %s (web grounding may be disabled on this Gemini Enterprise app; set webGrounding to false in Settings -> Providers -> Gemini Enterprise -> Advanced)",
			httpStatus, msg,
		)
	}
	if apiStatus != "" && msg != "" {
		return fmt.Errorf("gemini enterprise error (HTTP %d %s): %s", httpStatus, apiStatus, msg)
	}
	if msg != "" {
		return fmt.Errorf("gemini enterprise error (HTTP %d): %s", httpStatus, msg)
	}
	return &httpStatusError{Status: httpStatus}
}
