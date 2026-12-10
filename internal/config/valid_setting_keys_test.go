package config

import "testing"

func hasKey(keys []string, want string) bool {
	for _, k := range keys {
		if k == want {
			return true
		}
	}
	return false
}

func TestValidSettingKeysGemini(t *testing.T) {
	t.Parallel()
	keys := ValidSettingKeys(WireFormatGemini)
	if len(keys) != 2 || !hasKey(keys, "enableTools") || !hasKey(keys, "firstTokenTimeout") {
		t.Fatalf("gemini ValidSettingKeys = %v, want [enableTools firstTokenTimeout]", keys)
	}
}

func TestValidSettingKeysGeminiEnterprise(t *testing.T) {
	t.Parallel()
	keys := ValidSettingKeys(WireFormatGeminiEnterprise)
	want := []string{
		"project", "location", "engine", "assistant", "collection",
		"dataStores", "credentialsFile", "webGrounding", "enableTools", "timeout", "firstTokenTimeout",
	}
	if len(keys) != len(want) {
		t.Fatalf("gemini-enterprise ValidSettingKeys = %v, want %v", keys, want)
	}
	for _, k := range want {
		if !hasKey(keys, k) {
			t.Errorf("gemini-enterprise keys missing %q (got %v)", k, keys)
		}
	}
	if !hasKey(ValidSettingKeysForProvider("vertex", nil), "enableTools") {
		t.Fatal("vertex keys missing enableTools")
	}
}

func TestValidSettingKeysOpenAIChat(t *testing.T) {
	t.Parallel()
	keys := ValidSettingKeys(WireFormatOpenAIChat)
	for _, want := range []string{"model", "baseUrl", "temperature", "toolCallParsing", "toolOutputMaskingEnabled"} {
		if !hasKey(keys, want) {
			t.Errorf("openai-chat keys missing %q (got %v)", want, keys)
		}
	}
	if hasKey(keys, "reasoningEffort") {
		t.Error("openai-chat must not include reasoningEffort")
	}
}

func TestValidSettingKeysOpenAIResponses(t *testing.T) {
	t.Parallel()
	keys := ValidSettingKeys(WireFormatOpenAIResponses)
	for _, want := range []string{"model", "reasoningEffort", "useResponseChaining", "temperature"} {
		if !hasKey(keys, want) {
			t.Errorf("openai-responses keys missing %q (got %v)", want, keys)
		}
	}
	if hasKey(keys, "toolCallParsing") {
		t.Error("openai-responses must not include toolCallParsing")
	}
}

func TestValidSettingKeysAnthropic(t *testing.T) {
	t.Parallel()
	keys := ValidSettingKeys(WireFormatAnthropic)
	for _, want := range []string{"model", "baseUrl", "workspaceId", "reasoningEffort", "toolOutputMaskingEnabled"} {
		if !hasKey(keys, want) {
			t.Errorf("anthropic keys missing %q (got %v)", want, keys)
		}
	}
	if hasKey(keys, "useResponseChaining") {
		t.Error("anthropic must not include useResponseChaining")
	}
}

func TestValidSettingKeysForProviderCustomWireFormat(t *testing.T) {
	t.Parallel()
	custom := &CustomProviderDefinition{WireFormat: WireFormatOpenAIResponses}
	keys := ValidSettingKeysForProvider("my-vllm", custom)
	if !hasKey(keys, "reasoningEffort") {
		t.Fatalf("custom responses provider missing reasoningEffort (got %v)", keys)
	}

	// Built-in id resolves from the registry regardless of the custom arg.
	if keys := ValidSettingKeysForProvider("gemini", nil); hasKey(keys, "baseUrl") || !hasKey(keys, "firstTokenTimeout") {
		t.Fatalf("gemini provider keys = %v, want gemini allowlist", keys)
	}
}
