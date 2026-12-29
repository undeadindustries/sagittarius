package provider

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"cloud.google.com/go/auth"
	"cloud.google.com/go/auth/credentials"
	"cloud.google.com/go/auth/httptransport"
	"google.golang.org/genai"

	"github.com/undeadindustries/sagittarius/internal/config"
	creds "github.com/undeadindustries/sagittarius/internal/credentials"
)

const (
	// vertexScope is the OAuth scope Vertex AI generation requires.
	vertexScope = "https://www.googleapis.com/auth/cloud-platform"
	// VertexRequiredRole is the IAM role a principal needs to call Gemini on
	// Vertex AI. It is shown in setup help and permission errors.
	VertexRequiredRole = "roles/aiplatform.user"
	// VertexRequiredRoleTitle is the console name for VertexRequiredRole.
	VertexRequiredRoleTitle = "Vertex AI User"
	// vertexAPIService is the service that must be enabled in the project.
	vertexAPIService = "aiplatform.googleapis.com"
	// envGoogleCloudProject and envGoogleCloudLocation match the google-genai
	// SDK conventions so existing gcloud setups work unchanged.
	envGoogleCloudProject  = "GOOGLE_CLOUD_PROJECT"
	envGoogleCloudLocation = "GOOGLE_CLOUD_LOCATION"
)

// Vertex credential sources, in resolution order.
const (
	VertexSourcePasted = "stored service account key"
	VertexSourceFile   = "service account file"
	VertexSourceADC    = "Application Default Credentials"
)

var (
	// vertexProjectRE follows Google Cloud project id rules (6-30 chars,
	// lowercase letters, digits, hyphens), with the legacy domain-scoped form.
	vertexProjectRE  = regexp.MustCompile(`^([a-z0-9.-]+:)?[a-z][a-z0-9-]{4,28}[a-z0-9]$`)
	vertexLocationRE = regexp.MustCompile(`^[a-z][a-z0-9-]*[a-z0-9]$`)

	// Test seams. resolveStoredServiceAccount reads the keychain; the ADC
	// detector reads the environment, gcloud config, and the metadata server.
	resolveStoredServiceAccount = creds.ResolveVertexServiceAccountJSON
	detectDefaultCredentials    = credentials.DetectDefault
)

// ValidateVertexProject rejects values that cannot be a Google Cloud project id.
func ValidateVertexProject(project string) error {
	project = strings.TrimSpace(project)
	if project == "" || vertexProjectRE.MatchString(project) {
		return nil
	}
	return fmt.Errorf("project %q is not a Google Cloud project id (lowercase letters, digits, and hyphens, 6 to 30 characters)", project)
}

// ValidateVertexLocation rejects values that cannot be a Vertex AI location.
func ValidateVertexLocation(location string) error {
	location = strings.TrimSpace(location)
	if location == "" || vertexLocationRE.MatchString(location) {
		return nil
	}
	return fmt.Errorf("location %q is not a Vertex AI location (for example global or us-central1)", location)
}

// ExpandCredentialsPath expands a leading ~ and requires an absolute path, so
// a relative path cannot resolve differently depending on the working
// directory of the daemon or CLI.
func ExpandCredentialsPath(path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", nil
	}
	if path == "~" || strings.HasPrefix(path, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("expand %q: %w", path, err)
		}
		path = filepath.Join(home, strings.TrimPrefix(path, "~"))
	}
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("credentialsFile must be an absolute path or start with ~/ (got %q)", path)
	}
	return filepath.Clean(path), nil
}

// VertexConnection is a resolved Vertex AI connection: where requests go and
// which identity signs them.
type VertexConnection struct {
	Project  string
	Location string
	// Source is one of the VertexSource* constants.
	Source string
	// Principal is the service account email, or empty for ADC user logins.
	Principal string
	// fingerprint identifies the credential material without exposing it.
	fingerprint string
	credentials *auth.Credentials
}

// ResolveVertexConnection resolves credentials, project, and location for the
// Vertex AI provider. Credentials come from, in order: a service-account key
// stored with /providers, the credentialsFile setting, then Application Default
// Credentials. Project and location fall back to GOOGLE_CLOUD_PROJECT /
// GOOGLE_CLOUD_LOCATION, then to the key's project and the "global" location.
func ResolveVertexConnection(ctx context.Context, ep *VertexEndpoint) (VertexConnection, error) {
	if ep == nil {
		ep = &VertexEndpoint{}
	}
	conn, saProject, err := resolveVertexCredentials(ctx, ep)
	if err != nil {
		return VertexConnection{}, err
	}

	conn.Project = strings.TrimSpace(firstNonEmpty(ep.Project, os.Getenv(envGoogleCloudProject), saProject))
	if conn.Project == "" && conn.credentials != nil {
		if p, pErr := conn.credentials.ProjectID(ctx); pErr == nil {
			conn.Project = strings.TrimSpace(p)
		}
	}
	if conn.Project == "" {
		return VertexConnection{}, errors.New("vertex AI needs a Google Cloud project: set project in /providers (Vertex AI) or GOOGLE_CLOUD_PROJECT")
	}
	if err := ValidateVertexProject(conn.Project); err != nil {
		return VertexConnection{}, err
	}
	conn.Location = strings.TrimSpace(firstNonEmpty(ep.Location, os.Getenv(envGoogleCloudLocation), config.VertexDefaultLocation))
	if err := ValidateVertexLocation(conn.Location); err != nil {
		return VertexConnection{}, err
	}
	return conn, nil
}

func resolveVertexCredentials(ctx context.Context, ep *VertexEndpoint) (VertexConnection, string, error) {
	opts := &credentials.DetectOptions{Scopes: []string{vertexScope}}

	stored, err := resolveStoredServiceAccount(ctx)
	if err != nil {
		return VertexConnection{}, "", fmt.Errorf("read stored Vertex AI service account: %w", err)
	}
	if len(stored) > 0 {
		sa, err := creds.ParseServiceAccountJSON(stored)
		if err != nil {
			return VertexConnection{}, "", fmt.Errorf("stored Vertex AI service account is unusable, paste it again in /providers: %w", err)
		}
		return serviceAccountConnection(sa, VertexSourcePasted, opts)
	}

	if ep.CredentialsFile != "" {
		path, err := ExpandCredentialsPath(ep.CredentialsFile)
		if err != nil {
			return VertexConnection{}, "", err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return VertexConnection{}, "", fmt.Errorf("read Vertex AI credentials file: %w", err)
		}
		sa, err := creds.ParseServiceAccountJSON(raw)
		if err != nil {
			return VertexConnection{}, "", fmt.Errorf("credentials file %s: %w", path, err)
		}
		return serviceAccountConnection(sa, VertexSourceFile, opts)
	}

	adc, err := detectDefaultCredentials(opts)
	if err != nil {
		return VertexConnection{}, "", fmt.Errorf("no Google credentials for Vertex AI: paste a service account key or set a key file in /providers, "+
			"or run `gcloud auth application-default login`: %w", err)
	}
	return VertexConnection{
		Source:      VertexSourceADC,
		fingerprint: VertexSourceADC,
		credentials: adc,
	}, "", nil
}

func serviceAccountConnection(sa creds.ServiceAccount, source string, opts *credentials.DetectOptions) (VertexConnection, string, error) {
	c, err := credentials.NewCredentialsFromJSON(credentials.ServiceAccount, sa.JSON, opts)
	if err != nil {
		return VertexConnection{}, "", fmt.Errorf("load Vertex AI service account %s: %w", sa.ClientEmail, err)
	}
	sum := sha256.Sum256(sa.JSON)
	return VertexConnection{
		Source:      source,
		Principal:   sa.ClientEmail,
		fingerprint: source + ":" + hex.EncodeToString(sum[:8]),
		credentials: c,
	}, sa.ProjectID, nil
}

// NewClient builds a genai client on the Vertex AI backend for conn.
func (conn VertexConnection) NewClient(ctx context.Context) (*genai.Client, error) {
	client, _, err := conn.newClientWithHTTP(ctx)
	return client, err
}

func (conn VertexConnection) newAuthHTTPClient(ctx context.Context) (*http.Client, error) {
	if conn.credentials == nil {
		return newProviderHTTPClient(), nil
	}
	quotaProjectID, err := conn.credentials.QuotaProjectID(ctx)
	if err != nil {
		return nil, fmt.Errorf("create Vertex AI client: resolve quota project: %w", err)
	}
	var hdr http.Header
	if quotaProjectID != "" {
		hdr = http.Header{"X-Goog-User-Project": []string{quotaProjectID}}
	}
	baseRT := sharedProviderTransport()
	built, err := httptransport.NewClient(&httptransport.Options{
		Credentials:      conn.credentials,
		BaseRoundTripper: baseRT,
		Headers:          hdr,
	})
	if err != nil {
		return nil, fmt.Errorf("create Vertex AI HTTP client: %w", err)
	}
	return wrapHTTPClientForStreamErrorsWithIdleCloser(built, baseRT), nil
}

func (conn VertexConnection) newClientWithHTTP(ctx context.Context) (*genai.Client, *http.Client, error) {
	var hc *http.Client
	if conn.credentials != nil {
		var err error
		hc, err = conn.newAuthHTTPClient(ctx)
		if err != nil {
			return nil, nil, err
		}
	}
	client, err := genai.NewClient(ctx, &genai.ClientConfig{
		Backend:     genai.BackendVertexAI,
		Project:     conn.Project,
		Location:    conn.Location,
		Credentials: conn.credentials,
		HTTPClient:  hc,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("create Vertex AI client: %w", err)
	}
	return client, hc, nil
}

type genaiContentAlias = genai.Content

func newVertexPingContent() *genai.Content {
	return genai.NewContentFromText("ping", genai.RoleUser)
}

// vertexCacheIdentity identifies the Vertex inputs for the generator cache
// without building credentials (ADC detection can probe the metadata server
// for seconds). A new stored key, key file, project, location, or ADC
// environment produces a different identity and so a fresh client.
func vertexCacheIdentity(ctx context.Context, ep *VertexEndpoint) string {
	h := sha256.New()
	if stored, err := resolveStoredServiceAccount(ctx); err == nil {
		h.Write(stored)
	}
	for _, part := range []string{
		ep.Project, ep.Location, ep.CredentialsFile,
		os.Getenv(envGoogleCloudProject), os.Getenv(envGoogleCloudLocation),
		os.Getenv("GOOGLE_APPLICATION_CREDENTIALS"),
	} {
		h.Write([]byte{0})
		h.Write([]byte(part))
	}
	return "vertex:" + hex.EncodeToString(h.Sum(nil)[:12])
}

func newGeminiVertexGenerator(ctx context.Context, endpoint EndpointConfig) (ContentGenerator, error) {
	conn, err := ResolveVertexConnection(ctx, endpoint.Vertex)
	if err != nil {
		return nil, err
	}
	client, hc, err := conn.newClientWithHTTP(ctx)
	if err != nil {
		return nil, err
	}
	gen, err := NewGeminiGenerator(ctx, GeminiConfig{
		Client:            client,
		HTTPClient:        hc,
		Model:             endpoint.Model,
		Timeout:           endpoint.Timeout,
		ToolsDisabled:     !endpoint.ToolsEnabled,
		ProviderID:        endpoint.ProviderID,
		FirstTokenTimeout: endpoint.FirstTokenTimeout,
	})
	if err != nil {
		return nil, fmt.Errorf("create vertex AI generator: %w", err)
	}
	return gen, nil
}

// DiscoverVertexModels lists the Google chat models (Gemini/Gemma) and
// serverless Model Garden partner models (Anthropic Claude, OpenAI, DeepSeek,
// Meta Llama, Mistral, xAI Grok, Z.ai GLM, etc.) available on Vertex AI.
func DiscoverVertexModels(ctx context.Context, ep *VertexEndpoint) ([]ModelInfo, error) {
	conn, err := ResolveVertexConnection(ctx, ep)
	if err != nil {
		return nil, err
	}
	client, hc, err := conn.newClientWithHTTP(ctx)
	if err != nil {
		return nil, err
	}
	listCtx, cancel := context.WithTimeout(ctx, defaultDiscoveryTimeout)
	defer cancel()

	// Kick off best-effort partner catalog discovery in parallel with Google's
	// base model list so total discovery latency stays bounded.
	partnerCh := make(chan []ModelInfo, 1)
	go func() {
		partnerCh <- discoverVertexPartnerModels(listCtx, conn, hc, vertexPartnerCatalogBase)
	}()

	queryBase := true
	page, err := client.Models.List(listCtx, &genai.ListModelsConfig{QueryBase: &queryBase})
	var out []ModelInfo
	seen := map[string]bool{}
	for err == nil {
		for _, m := range page.Items {
			if m == nil {
				continue
			}
			id := m.Name[strings.LastIndex(m.Name, "/")+1:]
			if !isGoogleChatModelID(id) || seen[id] {
				continue
			}
			seen[id] = true
			out = append(out, ModelInfo{ID: id, ContextLimit: int(m.InputTokenLimit)})
		}
		if page.NextPageToken == "" {
			break
		}
		page, err = page.Next(listCtx)
	}
	partnerModels := <-partnerCh
	if err != nil && !errors.Is(err, genai.ErrPageDone) {
		return nil, explainVertexError(err, conn)
	}
	for _, pm := range partnerModels {
		if seen[pm.ID] {
			continue
		}
		seen[pm.ID] = true
		out = append(out, pm)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no models listed for project %s in %s; add a model id manually", conn.Project, conn.Location)
	}
	sortModelInfos(out)
	return out, nil
}

// VertexTestResult describes a successful Vertex AI connection test.
type VertexTestResult struct {
	Project   string
	Location  string
	Model     string
	Source    string
	Principal string
}

// Summary is the one-line success message shown in /providers.
func (r VertexTestResult) Summary() string {
	who := r.Principal
	if who == "" {
		who = r.Source
	}
	return fmt.Sprintf("Connected as %s to project %s (%s). Model %s is reachable.", who, r.Project, r.Location, r.Model)
}

// TestVertexConnection checks credentials, project access, IAM, and model
// availability with a zero-cost token-count call, which fails the same way
// generation would without billing tokens.
func TestVertexConnection(ctx context.Context, ep *VertexEndpoint, model string) (VertexTestResult, error) {
	conn, err := ResolveVertexConnection(ctx, ep)
	if err != nil {
		return VertexTestResult{}, err
	}
	if strings.TrimSpace(model) == "" {
		model = config.BuiltInProviders[config.BuiltInGeminiVertex].DefaultModel
	}
	spec := config.ParseVertexModelSpec(model)
	if spec.Backend != config.VertexBackendGemini {
		hc, hErr := conn.newAuthHTTPClient(ctx)
		if hErr != nil {
			return VertexTestResult{}, hErr
		}
		return testVertexPartnerConnection(ctx, conn, hc, "", spec)
	}
	client, err := conn.NewClient(ctx)
	if err != nil {
		return VertexTestResult{}, err
	}
	contents := []*genai.Content{genai.NewContentFromText("ping", genai.RoleUser)}
	if _, err := client.Models.CountTokens(ctx, spec.LeafModel, contents, nil); err != nil {
		return VertexTestResult{}, explainVertexError(err, conn)
	}
	return VertexTestResult{
		Project:   conn.Project,
		Location:  conn.Location,
		Model:     spec.CanonicalID,
		Source:    conn.Source,
		Principal: conn.Principal,
	}, nil
}

// explainVertexError turns common Vertex AI failures into the fix the user
// needs: the missing role, the disabled API, or the unavailable model.
func explainVertexError(err error, conn VertexConnection) error {
	apiErr, ok := errors.AsType[genai.APIError](err)
	if !ok {
		return fmt.Errorf("vertex AI request failed: %w", err)
	}
	who := conn.Principal
	member := "serviceAccount:" + who
	if who == "" {
		who = "the signed-in account"
		member = "user:YOUR_EMAIL"
	}
	lower := strings.ToLower(apiErr.Message + " " + fmt.Sprint(apiErr.Details))
	switch {
	case strings.Contains(lower, "service_disabled") || strings.Contains(lower, "has not been used in project") ||
		strings.Contains(lower, "it is disabled"):
		return fmt.Errorf("the Vertex AI API is not enabled in project %s. Enable it with: gcloud services enable %s --project %s",
			conn.Project, vertexAPIService, conn.Project)
	case apiErr.Code == 403 || apiErr.Status == "PERMISSION_DENIED":
		return fmt.Errorf("%s does not have access to Vertex AI in project %s. Grant it the %s role (%s): "+
			"gcloud projects add-iam-policy-binding %s --member=%s --role=%s",
			who, conn.Project, VertexRequiredRoleTitle, VertexRequiredRole, conn.Project, member, VertexRequiredRole)
	case apiErr.Code == 401 || apiErr.Status == "UNAUTHENTICATED":
		return fmt.Errorf("google rejected the Vertex AI credentials (%s): %s", conn.Source, apiErr.Message)
	case apiErr.Code == 404 || apiErr.Status == "NOT_FOUND":
		return fmt.Errorf("model not available in project %s, location %s: %s", conn.Project, conn.Location, apiErr.Message)
	}
	return fmt.Errorf("vertex AI error (%d %s): %s", apiErr.Code, apiErr.Status, apiErr.Message)
}
