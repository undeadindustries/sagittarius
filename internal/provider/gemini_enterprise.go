package provider

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"cloud.google.com/go/auth"
	"cloud.google.com/go/auth/credentials"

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
	EnterpriseQuotaRole             = "roles/serviceusage.serviceUsageConsumer"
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
	enterpriseContextFileTimeout    = 30 * time.Second
	enterpriseEngineProbeTimeout    = 10 * time.Second
	// Discovery Engine :streamAssist runs server-side session creation, model
	// inference, and suggested-question generation before closing the JSON
	// array, which can exceed 20s on a cold app or thinking model.
	enterpriseConnectionTestTimeout = 60 * time.Second
	enterpriseDefaultContextWindow  = 1_048_576
)

var (
	enterpriseSegmentRE  = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	enterpriseLocationRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)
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
	return streamAssistURLForVersion("v1", baseURL, project, location, collection, engine, assistant)
}

// StreamAssistAlphaURL constructs the Discovery Engine v1alpha :streamAssist
// endpoint URL used when attaching session context files via fileIds (which
// Discovery Engine exposes on v1alpha alongside :addContextFile, not v1).
func StreamAssistAlphaURL(baseURL, project, location, collection, engine, assistant string) (string, error) {
	return streamAssistURLForVersion("v1alpha", baseURL, project, location, collection, engine, assistant)
}

func streamAssistURLForVersion(apiVersion, baseURL, project, location, collection, engine, assistant string) (string, error) {
	host, engineResource, err := enterpriseEngineBaseAndPath(baseURL, project, location, collection, engine)
	if err != nil {
		return "", err
	}
	if err := ValidateEnterpriseSegment("assistant", assistant); err != nil {
		return "", err
	}
	return fmt.Sprintf("%s/%s/%s/assistants/%s:streamAssist", host, apiVersion, engineResource, strings.TrimSpace(assistant)), nil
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

// StreamAssistAlphaURL returns the validated v1alpha :streamAssist endpoint URL
// for conn, required when referencing uploaded context files via fileIds.
func (conn GeminiEnterpriseConnection) StreamAssistAlphaURL() (string, error) {
	return StreamAssistAlphaURL(conn.BaseURL, conn.Project, conn.Location, conn.Collection, conn.Engine, conn.Assistant)
}

// AddContextFileURL returns the Discovery Engine v1alpha :addContextFile endpoint
// URL for sessionResource (a full projects/.../sessions/{id} resource name, or
// empty / "-" to auto-create a new session on the server).
func (conn GeminiEnterpriseConnection) AddContextFileURL(sessionResource string) (string, error) {
	host, engineResource, err := enterpriseEngineBaseAndPath(conn.BaseURL, conn.Project, conn.Location, conn.Collection, conn.Engine)
	if err != nil {
		return "", err
	}
	sess := strings.TrimSpace(sessionResource)
	if sess == "" || sess == "-" {
		return fmt.Sprintf("%s/v1alpha/%s/sessions/-:addContextFile", host, engineResource), nil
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
	return fmt.Sprintf("%s/v1alpha/%s:addContextFile", host, sess), nil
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
	alphaURL             string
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
	alphaURL, err := cfg.Connection.StreamAssistAlphaURL()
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
		alphaURL:             alphaURL,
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
