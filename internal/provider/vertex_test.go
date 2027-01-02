package provider

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"cloud.google.com/go/auth"
	"cloud.google.com/go/auth/credentials"
	"google.golang.org/genai"

	"github.com/undeadindustries/sagittarius/internal/config"
	creds "github.com/undeadindustries/sagittarius/internal/credentials"
)

// credentialsMissing stands in for a Gemini API key that is not configured.
var credentialsMissing = creds.ErrAPIKeyMissing

func testServiceAccountJSON(t *testing.T, project, email string) []byte {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("MarshalPKCS8PrivateKey: %v", err)
	}
	b, err := json.Marshal(map[string]string{
		"type":           "service_account",
		"project_id":     project,
		"private_key_id": "abc123",
		"private_key":    string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
		"client_email":   email,
		"token_uri":      "https://oauth2.googleapis.com/token",
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return b
}

// stubVertexSources replaces the keychain and ADC lookups for one test.
func stubVertexSources(t *testing.T, stored []byte, adcErr error) *int {
	t.Helper()
	prevStored, prevADC := resolveStoredServiceAccount, detectDefaultCredentials
	adcCalls := 0
	resolveStoredServiceAccount = func(context.Context) ([]byte, error) { return stored, nil }
	detectDefaultCredentials = func(*credentials.DetectOptions) (*auth.Credentials, error) {
		adcCalls++
		if adcErr != nil {
			return nil, adcErr
		}
		return auth.NewCredentials(&auth.CredentialsOptions{
			ProjectIDProvider: auth.CredentialsPropertyFunc(func(context.Context) (string, error) { return "adc-project", nil }),
		}), nil
	}
	t.Cleanup(func() { resolveStoredServiceAccount, detectDefaultCredentials = prevStored, prevADC })
	t.Setenv(envGoogleCloudProject, "")
	t.Setenv(envGoogleCloudLocation, "")
	return &adcCalls
}

func TestResolveVertexConnectionSourceOrder(t *testing.T) {
	stored := testServiceAccountJSON(t, "stored-project", "stored@stored-project.iam.gserviceaccount.com")
	filePath := filepath.Join(t.TempDir(), "sa.json")
	if err := os.WriteFile(filePath, testServiceAccountJSON(t, "file-project", "file@file-project.iam.gserviceaccount.com"), 0o600); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name          string
		stored        []byte
		ep            VertexEndpoint
		envProject    string
		wantSource    string
		wantPrincipal string
		wantProject   string
		wantADC       bool
	}{
		{
			name: "stored key wins over file", stored: stored, ep: VertexEndpoint{CredentialsFile: filePath},
			wantSource: VertexSourcePasted, wantPrincipal: "stored@stored-project.iam.gserviceaccount.com", wantProject: "stored-project",
		},
		{
			name: "file used when nothing stored", ep: VertexEndpoint{CredentialsFile: filePath},
			wantSource: VertexSourceFile, wantPrincipal: "file@file-project.iam.gserviceaccount.com", wantProject: "file-project",
		},
		{
			name: "ADC when no key configured", wantSource: VertexSourceADC, wantProject: "adc-project", wantADC: true,
		},
		{
			name: "project setting beats env and key", stored: stored, ep: VertexEndpoint{Project: "team-gemini-enterprise"}, envProject: "env-project",
			wantSource: VertexSourcePasted, wantPrincipal: "stored@stored-project.iam.gserviceaccount.com", wantProject: "team-gemini-enterprise",
		},
		{
			name: "env project beats key project", stored: stored, envProject: "env-project",
			wantSource: VertexSourcePasted, wantPrincipal: "stored@stored-project.iam.gserviceaccount.com", wantProject: "env-project",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			adcCalls := stubVertexSources(t, tc.stored, nil)
			t.Setenv(envGoogleCloudProject, tc.envProject)

			conn, err := ResolveVertexConnection(context.Background(), &tc.ep)
			if err != nil {
				t.Fatalf("ResolveVertexConnection: %v", err)
			}
			if conn.Source != tc.wantSource || conn.Principal != tc.wantPrincipal || conn.Project != tc.wantProject {
				t.Fatalf("conn = source %q principal %q project %q; want %q %q %q",
					conn.Source, conn.Principal, conn.Project, tc.wantSource, tc.wantPrincipal, tc.wantProject)
			}
			if conn.Location != config.VertexDefaultLocation {
				t.Errorf("location = %q, want %q", conn.Location, config.VertexDefaultLocation)
			}
			if (*adcCalls > 0) != tc.wantADC {
				t.Errorf("ADC detection called %d times, want called=%v", *adcCalls, tc.wantADC)
			}
		})
	}
}

func TestResolveVertexConnectionErrors(t *testing.T) {
	badFile := filepath.Join(t.TempDir(), "user.json")
	if err := os.WriteFile(badFile, []byte(`{"type":"authorized_user","client_id":"x"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name    string
		ep      VertexEndpoint
		adcErr  error
		wantErr string
	}{
		{name: "no credentials anywhere", adcErr: errors.New("could not find default credentials"), wantErr: "gcloud auth application-default login"},
		{name: "key file of wrong type", ep: VertexEndpoint{CredentialsFile: badFile}, wantErr: "type is"},
		{name: "missing key file", ep: VertexEndpoint{CredentialsFile: "/nonexistent/sa.json"}, wantErr: "read Vertex AI credentials file"},
		{name: "relative key file path", ep: VertexEndpoint{CredentialsFile: "sa.json"}, wantErr: "absolute path"},
		{name: "invalid location", ep: VertexEndpoint{Project: "valid-project", Location: "US Central"}, wantErr: "not a Vertex AI location"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stubVertexSources(t, nil, tc.adcErr)
			_, err := ResolveVertexConnection(context.Background(), &tc.ep)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want containing %q", err, tc.wantErr)
			}
		})
	}
}

func TestValidateVertexProjectAndLocation(t *testing.T) {
	t.Parallel()
	for _, p := range []string{"", "team-gemini-enterprise", "abc123", "example.com:my-project"} {
		if err := ValidateVertexProject(p); err != nil {
			t.Errorf("ValidateVertexProject(%q) = %v, want nil", p, err)
		}
	}
	for _, p := range []string{"Team", "ab", "has space", "ends-with-hyphen-"} {
		if err := ValidateVertexProject(p); err == nil {
			t.Errorf("ValidateVertexProject(%q) = nil, want error", p)
		}
	}
	for _, l := range []string{"", "global", "us-central1", "europe-west4"} {
		if err := ValidateVertexLocation(l); err != nil {
			t.Errorf("ValidateVertexLocation(%q) = %v, want nil", l, err)
		}
	}
	for _, l := range []string{"US", "us central1", "-us"} {
		if err := ValidateVertexLocation(l); err == nil {
			t.Errorf("ValidateVertexLocation(%q) = nil, want error", l)
		}
	}
}

func TestExpandCredentialsPath(t *testing.T) {
	t.Parallel()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home directory")
	}
	got, err := ExpandCredentialsPath("~/keys/sa.json")
	if err != nil || got != filepath.Join(home, "keys", "sa.json") {
		t.Fatalf("ExpandCredentialsPath(~/keys/sa.json) = %q, %v", got, err)
	}
	if _, err := ExpandCredentialsPath("keys/sa.json"); err == nil {
		t.Fatal("relative path accepted")
	}
	if got, err := ExpandCredentialsPath("  "); err != nil || got != "" {
		t.Fatalf("blank path = %q, %v", got, err)
	}
}

func TestExplainVertexError(t *testing.T) {
	t.Parallel()
	conn := VertexConnection{Project: "team-gemini-enterprise", Location: "global", Source: VertexSourcePasted,
		Principal: "sagittarius@team-gemini-enterprise.iam.gserviceaccount.com"}
	cases := []struct {
		name string
		err  error
		want []string
	}{
		{
			name: "API disabled",
			err:  genai.APIError{Code: 403, Status: "PERMISSION_DENIED", Message: "Vertex AI API has not been used in project 123 before or it is disabled."},
			want: []string{"gcloud services enable aiplatform.googleapis.com --project team-gemini-enterprise"},
		},
		{
			name: "missing role",
			err:  genai.APIError{Code: 403, Status: "PERMISSION_DENIED", Message: "Permission 'aiplatform.endpoints.predict' denied"},
			want: []string{"Vertex AI User", "roles/aiplatform.user", "--member=serviceAccount:sagittarius@team-gemini-enterprise.iam.gserviceaccount.com"},
		},
		{
			name: "model missing",
			err:  genai.APIError{Code: 404, Status: "NOT_FOUND", Message: "Publisher model gemini-9 not found"},
			want: []string{"model not available", "global"},
		},
		{
			name: "rejected credentials",
			err:  genai.APIError{Code: 401, Status: "UNAUTHENTICATED", Message: "invalid authentication credentials"},
			want: []string{"rejected the Vertex AI credentials"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := explainVertexError(tc.err, conn).Error()
			for _, w := range tc.want {
				if !strings.Contains(got, w) {
					t.Errorf("explainVertexError = %q, missing %q", got, w)
				}
			}
		})
	}
}

func TestVertexCacheIdentityTracksInputs(t *testing.T) {
	stubVertexSources(t, []byte("key-one"), nil)
	ep := &VertexEndpoint{Project: "team-gemini-enterprise"}
	first := vertexCacheIdentity(context.Background(), ep)
	if again := vertexCacheIdentity(context.Background(), ep); again != first {
		t.Fatalf("identity not stable: %q vs %q", first, again)
	}
	if other := vertexCacheIdentity(context.Background(), &VertexEndpoint{Project: "other-project"}); other == first {
		t.Fatal("project change kept the same cache identity")
	}
	resolveStoredServiceAccount = func(context.Context) ([]byte, error) { return []byte("key-two"), nil }
	if rotated := vertexCacheIdentity(context.Background(), ep); rotated == first {
		t.Fatal("stored key change kept the same cache identity")
	}
	if strings.Contains(first, "key-one") {
		t.Fatal("cache identity leaks key material")
	}
}

func TestVertexEndpointResolution(t *testing.T) {
	t.Parallel()
	s := &config.Settings{Providers: &config.ProvidersSettings{
		Active: "vertex",
		Extra: map[string]json.RawMessage{
			string(config.BuiltInGeminiVertex): json.RawMessage(`{"model":"gemini-2.5-flash","project":"team-gemini-enterprise","location":"us-central1"}`),
		},
	}}
	// providers.active holds the "vertex" alias: it must still take the Vertex
	// path, not fall back to the Gemini API-key backend.
	ep, err := ResolveEndpointConfig(s)
	if err != nil {
		t.Fatalf("ResolveEndpointConfig: %v", err)
	}
	if ep.ProviderID != string(config.BuiltInGeminiVertex) {
		t.Fatalf("ProviderID = %q, want canonical %q", ep.ProviderID, config.BuiltInGeminiVertex)
	}
	if ep.Vertex == nil || ep.Vertex.Project != "team-gemini-enterprise" || ep.Vertex.Location != "us-central1" {
		t.Fatalf("Vertex endpoint = %+v", ep.Vertex)
	}
	if ep.RequiresAPIKey || ep.WireFormat != config.WireFormatGemini || ep.Model != "gemini-2.5-flash" {
		t.Fatalf("endpoint = %+v", ep)
	}
	gemini, err := ResolveEndpointForProvider(s, "gemini")
	if err != nil || gemini.Vertex != nil {
		t.Fatalf("gemini-apikey endpoint must not carry Vertex settings: %+v, %v", gemini, err)
	}
}

func TestWebUtilityClientFallsBackToVertex(t *testing.T) {
	stubVertexSources(t, testServiceAccountJSON(t, "key-project", "sa@key-project.iam.gserviceaccount.com"), nil)
	prevKey := resolveAPIKey
	resolveAPIKey = func(context.Context, string) (string, error) { return "", credentialsMissing }
	t.Cleanup(func() { resolveAPIKey = prevKey })

	noVertex := &config.Settings{Providers: &config.ProvidersSettings{}}
	if _, err := NewWebUtilityClient(context.Background(), noVertex, ""); !errors.Is(err, ErrGeminiRequired) {
		t.Fatalf("no Gemini key and no Vertex block: err = %v, want ErrGeminiRequired", err)
	}

	withVertex := &config.Settings{Providers: &config.ProvidersSettings{Extra: map[string]json.RawMessage{
		string(config.BuiltInGeminiVertex): json.RawMessage(`{"project":"team-gemini-enterprise"}`),
	}}}
	client, err := NewWebUtilityClient(context.Background(), withVertex, "")
	if err != nil {
		t.Fatalf("Vertex fallback: %v", err)
	}
	if client == nil || client.model != "" || client.vertex == nil || client.providerID != string(config.BuiltInGeminiVertex) {
		t.Fatalf("client = %+v, want unpinned Vertex utility client for lazy discovery", client)
	}
}

func TestApplyVertexSettings(t *testing.T) {
	t.Parallel()
	s := &config.Settings{Providers: &config.ProvidersSettings{}}
	for key, value := range map[string]string{"project": "team-gemini-enterprise", "location": "global", "credentialsFile": "/etc/sa.json"} {
		if err := ApplyProviderSetting(s, "vertex", key, value); err != nil {
			t.Fatalf("ApplyProviderSetting(vertex, %s): %v", key, err)
		}
	}
	values := InstanceSettingValues(s, string(config.BuiltInGeminiVertex))
	if values["project"] != "team-gemini-enterprise" || values["location"] != "global" || values["credentialsFile"] != "/etc/sa.json" {
		t.Fatalf("instance values = %v", values)
	}
	if err := ApplyProviderSetting(s, "vertex", "project", "Bad Project"); err == nil {
		t.Fatal("invalid project accepted")
	}
	if err := ApplyProviderSetting(s, "gemini", "project", "team-gemini-enterprise"); err == nil {
		t.Fatal("project accepted for the Gemini API-key provider")
	}
	if err := ClearProviderSetting(s, "vertex", "credentialsFile"); err != nil {
		t.Fatalf("ClearProviderSetting: %v", err)
	}
	if v := InstanceSettingValues(s, string(config.BuiltInGeminiVertex))["credentialsFile"]; v != "" {
		t.Fatalf("credentialsFile after clear = %q", v)
	}
}
