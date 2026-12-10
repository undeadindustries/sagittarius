package agent

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/credentials"
	"github.com/undeadindustries/sagittarius/internal/provider"
)

const vertexTestID = string(config.BuiltInGeminiVertex)

func vertexKeyJSON(t *testing.T, project string) string {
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
		"type":         "service_account",
		"project_id":   project,
		"private_key":  string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
		"client_email": "sagittarius@" + project + ".iam.gserviceaccount.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// isolateCredentials points credential storage at a temp encrypted file.
func isolateCredentials(t *testing.T) {
	t.Helper()
	t.Cleanup(credentials.LockTestGlobals())
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")
	credentials.SetCredentialsPathForTesting(filepath.Join(t.TempDir(), "creds.json"))
	t.Cleanup(credentials.ResetForTesting)
}

func TestSetServiceAccountKeyFillsProjectOnlyWhenUnset(t *testing.T) {
	isolateCredentials(t)
	app, _ := scopeTestApp(t)
	d := &providerDialogDeps{app: app}

	info, err := d.SetServiceAccountKey(t.Context(), "vertex", vertexKeyJSON(t, "key-project"))
	if err != nil {
		t.Fatalf("SetServiceAccountKey: %v", err)
	}
	if !strings.Contains(info, "sagittarius@key-project.iam.gserviceaccount.com") || !strings.Contains(info, "key-project") {
		t.Fatalf("info = %q", info)
	}
	if got := provider.InstanceSettingValues(d.settings(), vertexTestID)["project"]; got != "key-project" {
		t.Fatalf("project after first key = %q, want key-project", got)
	}
	if pairs := provider.ActiveModelsFor(d.settings(), vertexTestID); len(pairs) == 0 {
		t.Fatal("configured Vertex AI provider is missing from model pickers")
	}

	if err := d.ApplySetting(t.Context(), vertexTestID, "project", "team-gemini-enterprise", config.ScopeProject); err != nil {
		t.Fatalf("ApplySetting(project): %v", err)
	}
	if _, err := d.SetServiceAccountKey(t.Context(), vertexTestID, vertexKeyJSON(t, "other-project")); err != nil {
		t.Fatalf("second SetServiceAccountKey: %v", err)
	}
	if got := provider.InstanceSettingValues(d.settings(), vertexTestID)["project"]; got != "team-gemini-enterprise" {
		t.Fatalf("an explicit project was overwritten by the key's project: %q", got)
	}

	if err := d.ClearServiceAccountKey(t.Context(), vertexTestID); err != nil {
		t.Fatalf("ClearServiceAccountKey: %v", err)
	}
	if stored, _ := credentials.ResolveVertexServiceAccountJSON(t.Context()); stored != nil {
		t.Fatal("key still stored after clear")
	}
}

func TestSetServiceAccountKeyRejectsOtherProviders(t *testing.T) {
	isolateCredentials(t)
	app, _ := scopeTestApp(t)
	d := &providerDialogDeps{app: app}
	if _, err := d.SetServiceAccountKey(t.Context(), "gemini", vertexKeyJSON(t, "key-project")); err == nil {
		t.Fatal("service account key accepted for the Gemini API-key provider")
	}
}

func TestCredentialsFileValidatedBeforeSaving(t *testing.T) {
	app, _ := scopeTestApp(t)
	d := &providerDialogDeps{app: app}
	dir := t.TempDir()

	userCreds := filepath.Join(dir, "adc.json")
	if err := os.WriteFile(userCreds, []byte(`{"type":"authorized_user","client_id":"x"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := d.ApplySetting(t.Context(), vertexTestID, "credentialsFile", userCreds, config.ScopeGlobal); err == nil {
		t.Fatal("authorized_user file accepted as a service account key file")
	}
	if err := d.ApplySetting(t.Context(), vertexTestID, "credentialsFile", filepath.Join(dir, "missing.json"), config.ScopeGlobal); err == nil {
		t.Fatal("missing key file accepted")
	}

	good := filepath.Join(dir, "sa.json")
	if err := os.WriteFile(good, []byte(vertexKeyJSON(t, "file-project")), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := d.ApplySetting(t.Context(), vertexTestID, "credentialsFile", good, config.ScopeProject); err != nil {
		t.Fatalf("valid key file rejected: %v", err)
	}
	if got := provider.InstanceSettingValues(d.app.docs.Global, vertexTestID)["credentialsFile"]; got != good {
		t.Fatalf("credentialsFile must save globally even from the project view; global = %q", got)
	}
}

func TestLooseKeyFileWarning(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sa.json")
	if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if w := looseKeyFileWarning(path); w != "" {
		t.Fatalf("0600 file warned: %q", w)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if w := looseKeyFileWarning(path); !strings.Contains(w, "chmod 600") {
		t.Fatalf("0644 file warning = %q", w)
	}
}

const enterpriseTestID = string(config.BuiltInGeminiEnterprise)

func TestGeminiEnterpriseConnectionSettingsScopeAndDiscovery(t *testing.T) {
	isolateCredentials(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")
	t.Setenv("CLOUDSDK_CONFIG", "")
	t.Setenv("GOOGLE_CLOUD_PROJECT", "")
	t.Setenv("SAGITTARIUS_GEMINI_ENTERPRISE_PROJECT", "")
	t.Setenv("SAGITTARIUS_GEMINI_ENTERPRISE_ENGINE", "")
	t.Setenv("SAGITTARIUS_GEMINI_ENTERPRISE_APP_ID", "")

	app, _ := scopeTestApp(t)
	d := &providerDialogDeps{app: app}

	// Project-scoped edits to engine, assistant, and collection must route to global.
	for key, val := range map[string]string{
		"project":    "corp-proj",
		"location":   "us",
		"engine":     "corp-engine",
		"assistant":  "custom_assistant",
		"collection": "custom_collection",
	} {
		if err := d.ApplySetting(t.Context(), enterpriseTestID, key, val, config.ScopeProject); err != nil {
			t.Fatalf("ApplySetting(%s=%s): %v", key, val, err)
		}
		if got := provider.InstanceSettingValues(d.app.docs.Global, enterpriseTestID)[key]; got != val {
			t.Fatalf("global %s = %q, want %q", key, got, val)
		}
		if d.app.docs.Project != nil {
			if got := provider.InstanceSettingValues(d.app.docs.Project, enterpriseTestID)[key]; got != "" {
				t.Fatalf("project %s = %q, want empty (global-only connection field)", key, got)
			}
		}
	}

	// EffectiveProviderSettings defaults enableTools=false and resolves fields.
	eff := d.EffectiveProviderSettings(enterpriseTestID)
	if eff["enableTools"] != "false" || eff["engine"] != "corp-engine" || eff["assistant"] != "custom_assistant" || eff["collection"] != "custom_collection" {
		t.Fatalf("EffectiveProviderSettings = %v", eff)
	}

	// DiscoverModels works without a baseUrl and returns the curated Enterprise models.
	models, err := d.DiscoverModels(t.Context(), enterpriseTestID)
	if err != nil {
		t.Fatalf("DiscoverModels(enterprise): %v", err)
	}
	if len(models) != 3 || models[0] != "default" || models[1] != "gemini-2.5-flash" || models[2] != "gemini-2.5-pro" {
		t.Fatalf("DiscoverModels(enterprise) = %v", models)
	}

	// SetupGuide returns Vertex vs Enterprise guides with configured values.
	if err := d.ApplySetting(t.Context(), vertexTestID, "project", "vertex-proj", config.ScopeGlobal); err != nil {
		t.Fatal(err)
	}
	if vGuide := d.SetupGuide(vertexTestID); !strings.Contains(vGuide, "vertex-proj") || !strings.Contains(vGuide, "roles/aiplatform.user") {
		t.Fatalf("SetupGuide(vertex) = %q", vGuide)
	}
	if eGuide := d.SetupGuide(enterpriseTestID); !strings.Contains(eGuide, "corp-proj") || !strings.Contains(eGuide, "corp-engine") || !strings.Contains(eGuide, "roles/discoveryengine.agentspaceUser") {
		t.Fatalf("SetupGuide(enterprise) = %q", eGuide)
	}
}

func TestGeminiEnterpriseCredentialStatusAndValidation(t *testing.T) {
	isolateCredentials(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("APPDATA", home)
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")
	t.Setenv("CLOUDSDK_CONFIG", "")

	app, _ := scopeTestApp(t)
	d := &providerDialogDeps{app: app}

	statusOf := func() string {
		for _, p := range d.ListProviders() {
			if p.ID == enterpriseTestID {
				return p.CredentialStatus
			}
		}
		t.Fatal("gemini-enterprise missing from ListProviders")
		return ""
	}

	// Storing a Vertex SA key must never make Gemini Enterprise report "stored".
	if _, err := d.SetServiceAccountKey(t.Context(), vertexTestID, vertexKeyJSON(t, "sa-proj")); err != nil {
		t.Fatal(err)
	}
	if got := statusOf(); got != "missing" {
		t.Fatalf("CredentialStatus without ADC = %q, want missing", got)
	}

	// Service account key in GOOGLE_APPLICATION_CREDENTIALS stays "missing" for Enterprise.
	saFile := filepath.Join(home, "sa.json")
	if err := os.WriteFile(saFile, []byte(vertexKeyJSON(t, "sa-proj")), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", saFile)
	if got := statusOf(); got != "missing" {
		t.Fatalf("CredentialStatus with SA GOOGLE_APPLICATION_CREDENTIALS = %q, want missing", got)
	}
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")

	// Human authorized_user ADC in gcloud config directory -> "adc".
	gcloudDir := filepath.Join(home, ".config", "gcloud")
	if err := os.MkdirAll(gcloudDir, 0o700); err != nil {
		t.Fatal(err)
	}
	adcFile := filepath.Join(gcloudDir, "application_default_credentials.json")
	if err := os.WriteFile(adcFile, []byte(`{"type":"authorized_user","client_id":"cid","client_secret":"sec","refresh_token":"tok"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := statusOf(); got != "adc" {
		t.Fatalf("CredentialStatus with gcloud ADC = %q, want adc", got)
	}

	// external_account with service_account_impersonation_url is rejected both as ADC and credentialsFile.
	impersonatedExtFile := filepath.Join(home, "ext-impersonated.json")
	if err := os.WriteFile(impersonatedExtFile, []byte(`{"type":"external_account","service_account_impersonation_url":"https://iamcredentials.googleapis.com/v1/projects/-/serviceAccounts/bot@sa-proj.iam.gserviceaccount.com:generateAccessToken"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", impersonatedExtFile)
	if got := statusOf(); got != "missing" {
		t.Fatalf("CredentialStatus with impersonated external_account ADC = %q, want missing", got)
	}
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")
	if err := d.ApplySetting(t.Context(), enterpriseTestID, "credentialsFile", impersonatedExtFile, config.ScopeGlobal); err == nil ||
		!strings.Contains(err.Error(), "service accounts cannot consume a per-user Gemini Enterprise license") {
		t.Fatalf("expected impersonated external_account credentialsFile to be rejected, got: %v", err)
	}

	// ApplySetting(credentialsFile) on Enterprise rejects SA keys and accepts authorized_user.
	if err := d.ApplySetting(t.Context(), enterpriseTestID, "credentialsFile", saFile, config.ScopeGlobal); err == nil {
		t.Fatal("expected service_account credentialsFile to be rejected for Gemini Enterprise")
	}
	if err := d.ApplySetting(t.Context(), enterpriseTestID, "credentialsFile", adcFile, config.ScopeProject); err != nil {
		t.Fatalf("ApplySetting(credentialsFile=authorized_user): %v", err)
	}
	if got := statusOf(); got != "file" {
		t.Fatalf("CredentialStatus with credentialsFile = %q, want file", got)
	}
}

func TestOnboardingPrepareGeminiEnterprise(t *testing.T) {
	isolateCredentials(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("APPDATA", t.TempDir())
	t.Setenv("GOOGLE_CLOUD_PROJECT", "")
	t.Setenv("CLOUDSDK_CORE_PROJECT", "")
	t.Setenv("CLOUDSDK_CONFIG", "")
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")
	t.Setenv("SAGITTARIUS_GEMINI_ENTERPRISE_PROJECT", "")
	t.Setenv("SAGITTARIUS_GEMINI_ENTERPRISE_ENGINE", "")
	t.Setenv("SAGITTARIUS_GEMINI_ENTERPRISE_APP_ID", "")

	app, _ := scopeTestApp(t)
	deps := app.OnboardingDialogDeps()

	if _, err := deps.PrepareGeminiEnterprise(t.Context(), "", "", "corp-app"); err == nil {
		t.Fatal("expected empty project to fail")
	}
	if _, err := deps.PrepareGeminiEnterprise(t.Context(), "corp-proj", "", ""); err == nil {
		t.Fatal("expected empty engine to fail")
	}

	id, err := deps.PrepareGeminiEnterprise(t.Context(), "corp-proj", "", "corp-app")
	if err != nil {
		t.Fatalf("PrepareGeminiEnterprise: %v", err)
	}
	if id != enterpriseTestID {
		t.Fatalf("providerID = %q, want %q", id, enterpriseTestID)
	}
	vals := provider.InstanceSettingValues(app.docs.Global, enterpriseTestID)
	if vals["project"] != "corp-proj" || vals["location"] != "global" || vals["engine"] != "corp-app" {
		t.Fatalf("saved global settings = %v", vals)
	}
	if got := app.docs.Global.ActiveProvider(); got != scopeTestProvider {
		t.Fatalf("ActiveProvider after Prepare (before CompleteSetup) = %q, want %q", got, scopeTestProvider)
	}
	models, err := deps.DiscoverModels(t.Context(), id)
	if err != nil || len(models) != 3 {
		t.Fatalf("DiscoverModels after PrepareGeminiEnterprise = %v, err=%v", models, err)
	}
}
