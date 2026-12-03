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
