package config

import "testing"

func TestNormalizeProviderIDGeminiAlias(t *testing.T) {
	t.Parallel()
	if got := NormalizeProviderID("gemini"); got != string(BuiltInGeminiAPIKey) {
		t.Fatalf("NormalizeProviderID(gemini) = %q, want %q", got, BuiltInGeminiAPIKey)
	}
	if got := NormalizeProviderID("GEMINI"); got != string(BuiltInGeminiAPIKey) {
		t.Fatalf("NormalizeProviderID(GEMINI) = %q", got)
	}
}

func TestProviderDisplayIDGemini(t *testing.T) {
	t.Parallel()
	if got := ProviderDisplayID(string(BuiltInGeminiAPIKey)); got != "gemini" {
		t.Fatalf("ProviderDisplayID = %q, want gemini", got)
	}
	if got := ProviderDisplayID("openai"); got != "openai" {
		t.Fatalf("ProviderDisplayID(openai) = %q", got)
	}
}

func TestLookupBuiltInProviderAcceptsGeminiAlias(t *testing.T) {
	t.Parallel()
	_, ok := LookupBuiltInProvider("gemini")
	if !ok {
		t.Fatal("LookupBuiltInProvider(gemini) = false")
	}
}

func TestGeminiEnterpriseAliasesAndRegistry(t *testing.T) {
	t.Parallel()
	for _, alias := range []string{"enterprise", "gemini-enterprise", "agentspace", "  AGENTSpace "} {
		if got := NormalizeProviderID(alias); got != string(BuiltInGeminiEnterprise) {
			t.Fatalf("NormalizeProviderID(%q) = %q, want %q", alias, got, BuiltInGeminiEnterprise)
		}
	}
	if got := ProviderDisplayID(string(BuiltInGeminiEnterprise)); got != "gemini-enterprise" {
		t.Fatalf("ProviderDisplayID(%q) = %q, want gemini-enterprise", BuiltInGeminiEnterprise, got)
	}
	def, ok := LookupBuiltInProvider("enterprise")
	if !ok {
		t.Fatal("LookupBuiltInProvider(enterprise) = false")
	}
	if def.DisplayName != "Gemini Enterprise" || def.WireFormat != WireFormatGeminiEnterprise || def.RequiresAPIKey || def.DefaultModel != "default" {
		t.Fatalf("BuiltInProviders[gemini-enterprise] = %+v", def)
	}
}
