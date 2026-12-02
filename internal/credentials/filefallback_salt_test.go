package credentials

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestFileStoreDecryptsLegacyEnvSaltAndSurvivesUnsetUSER(t *testing.T) {
	t.Cleanup(LockTestGlobals())
	t.Cleanup(ResetForTesting)

	credPath := filepath.Join(t.TempDir(), fileCredentialsName)
	SetCredentialsPathForTesting(credPath)
	withEnv(t, forceFileStorageEnvVar, "true")
	withoutEnv(t, "ANTHROPIC_API_KEY")
	withoutEnv(t, "OPENAI_API_KEY")

	hostname, err := os.Hostname()
	if err != nil {
		t.Fatalf("Hostname: %v", err)
	}

	// Simulate a credentials file previously encrypted using a legacy $USER salt
	// before os/user became primary.
	const legacyUser = "legacy-env-only-user"
	withEnv(t, "USER", legacyUser)
	legacyKey, err := deriveSaltKey(hostname, legacyUser)
	if err != nil {
		t.Fatalf("deriveSaltKey: %v", err)
	}
	payload, err := json.Marshal(map[string]map[string]string{
		ProviderServiceName("anthropic"): {"anthropic": encodeStoredAPIKey("anthropic", "sk-ant-legacy")},
	})
	if err != nil {
		t.Fatal(err)
	}
	enc, err := encryptFilePayload(payload, legacyKey)
	if err != nil {
		t.Fatalf("encryptFilePayload: %v", err)
	}
	if err := os.WriteFile(credPath, enc, 0o600); err != nil {
		t.Fatal(err)
	}

	// Reset cached store so sharedEncryptedFileStore derives primary (os/user) +
	// legacy ($USER) keys, and verify the legacy file still decrypts.
	SetCredentialsPathForTesting(credPath)
	got, err := ResolveProviderAPIKey(context.Background(), "anthropic")
	if err != nil {
		t.Fatalf("ResolveProviderAPIKey from legacy salt failed: %v", err)
	}
	if got != "sk-ant-legacy" {
		t.Fatalf("got %q, want sk-ant-legacy", got)
	}

	// Now write a key and simulate a launchd/systemd environment where $USER and
	// $USERNAME are completely unset: os/user keeps the primary key stable so
	// decryption continues to succeed.
	if err := SetProviderAPIKey(context.Background(), "openai", "sk-launchd-stable"); err != nil {
		t.Fatalf("SetProviderAPIKey: %v", err)
	}
	withoutEnv(t, "USER")
	withoutEnv(t, "USERNAME")
	resetAPIKeyCache()
	SetCredentialsPathForTesting(credPath)

	got2, err := ResolveProviderAPIKey(context.Background(), "openai")
	if err != nil {
		t.Fatalf("ResolveProviderAPIKey without $USER failed: %v", err)
	}
	if got2 != "sk-launchd-stable" {
		t.Fatalf("got %q, want sk-launchd-stable", got2)
	}
}

func TestDescribeStorage(t *testing.T) {
	t.Cleanup(LockTestGlobals())
	t.Cleanup(ResetForTesting)

	SetCredentialsPathForTesting(filepath.Join(t.TempDir(), fileCredentialsName))
	withEnv(t, forceFileStorageEnvVar, "true")
	if got := DescribeStorage(context.Background()); got != StorageFile {
		t.Fatalf("DescribeStorage with force file = %q, want %q", got, StorageFile)
	}

	withEnv(t, forceFileStorageEnvVar, "false")
	SetActiveBackendForTesting(func(context.Context, string) Store {
		return unavailableStore{err: os.ErrPermission}
	})
	if got := DescribeStorage(context.Background()); got != StorageUnavailable {
		t.Fatalf("DescribeStorage with unavailable backend = %q, want %q", got, StorageUnavailable)
	}
}
