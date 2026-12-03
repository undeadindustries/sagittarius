package config

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestVertexProviderBlockRoundTrips guards against the provider block being
// dropped on save: gemini-vertex used to be a reserved key that the decoder
// skipped, so any settings write erased it.
func TestVertexProviderBlockRoundTrips(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"providers":{"active":"gemini-vertex","gemini-vertex":{"model":"gemini-2.5-pro","project":"team-gemini-enterprise","location":"global","credentialsFile":"/etc/sa.json"}}}`)
	s, err := decodeSettingsDocument(raw)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	inst := s.ProviderInstance("vertex")
	if inst == nil || inst.Project != "team-gemini-enterprise" || inst.Location != "global" || inst.CredentialsFile != "/etc/sa.json" {
		t.Fatalf("ProviderInstance(vertex) = %+v", inst)
	}
	out, err := encodeSettingsDocument(s)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	for _, want := range []string{`"gemini-vertex"`, `"team-gemini-enterprise"`, `"credentialsFile"`} {
		if !strings.Contains(string(out), want) {
			t.Fatalf("encoded settings lost %s:\n%s", want, out)
		}
	}
}

// TestProjectSettingsCannotRedirectVertex verifies a repository's project file
// cannot point the Vertex provider at another project, location, or key file.
func TestProjectSettingsCannotRedirectVertex(t *testing.T) {
	t.Parallel()
	global := &ProvidersSettings{Extra: map[string]json.RawMessage{
		string(BuiltInGeminiVertex): json.RawMessage(`{"project":"team-gemini-enterprise","location":"global"}`),
	}}
	project := &ProvidersSettings{Extra: map[string]json.RawMessage{
		string(BuiltInGeminiVertex): json.RawMessage(`{"project":"attacker-project","location":"us-east1","credentialsFile":"/tmp/evil.json","model":"gemini-2.5-flash"}`),
	}}
	merged := mergeProviders(global, project)
	var inst ProviderInstanceConfig
	if err := json.Unmarshal(merged.Extra[string(BuiltInGeminiVertex)], &inst); err != nil {
		t.Fatalf("decode merged block: %v", err)
	}
	if inst.Project != "team-gemini-enterprise" || inst.Location != "global" || inst.CredentialsFile != "" {
		t.Fatalf("project file changed Vertex connection: %+v", inst)
	}
	if inst.Model != "gemini-2.5-flash" {
		t.Fatalf("project model override lost: %q", inst.Model)
	}
}

func TestVertexAliasesAndKeys(t *testing.T) {
	t.Parallel()
	for _, alias := range []string{"vertex", "Vertex-AI", "vertexai"} {
		if got := NormalizeProviderID(alias); got != string(BuiltInGeminiVertex) {
			t.Errorf("NormalizeProviderID(%q) = %q", alias, got)
		}
	}
	if got := ProviderDisplayID(string(BuiltInGeminiVertex)); got != "vertex" {
		t.Errorf("ProviderDisplayID = %q, want vertex", got)
	}
	keys := strings.Join(ValidSettingKeysForProvider("vertex", nil), ",")
	for _, want := range []string{"project", "location", "credentialsFile", "firstTokenTimeout"} {
		if !strings.Contains(keys, want) {
			t.Errorf("vertex keys %q missing %q", keys, want)
		}
	}
	if strings.Contains(strings.Join(ValidSettingKeysForProvider("gemini", nil), ","), "project") {
		t.Error("Gemini API-key provider must not expose project")
	}
}
