package credentials

import (
	"context"
	"os"
	"testing"
)

const (
	keychainServicePrefix  = "sagittarius-provider-"
	forceFileStorageEnvVar = "SAGITTARIUS_FORCE_FILE_STORAGE"
)

// Store persists secrets for a single keychain service (sagittarius-provider-<id>).
// Account names follow the fork providerCredentialStorage layout (the provider id).
type Store interface {
	Get(ctx context.Context, account string) (string, error)
	Set(ctx context.Context, account, value string) error
	Delete(ctx context.Context, account string) error
	Available(ctx context.Context) bool
}

// ProviderServiceName returns the OS keychain service name for providerID.
func ProviderServiceName(providerID string) string {
	return keychainServicePrefix + providerID
}

// realCredentialsInTestsEnvVar opts a go test binary (the live E2E suite) into
// the developer's real keychain and real-home credentials file.
const realCredentialsInTestsEnvVar = "SAGITTARIUS_TEST_REAL_CREDENTIALS"

// testsIsolatedFromRealCredentials reports whether this is a go test binary
// that has not opted into real credentials. Tests run on developer machines
// that hold real API keys, so by default they must not reach them.
func testsIsolatedFromRealCredentials() bool {
	return testing.Testing() && os.Getenv(realCredentialsInTestsEnvVar) != "1"
}

// forceFileStorage reports whether secrets bypass the OS keychain. Isolated
// test binaries always do: the macOS login keychain ignores HOME and
// SAGITTARIUS_HOME, so a test that reached it would probe, read, or overwrite
// the developer's real stored keys.
func forceFileStorage() bool {
	return os.Getenv(forceFileStorageEnvVar) == "true" || testsIsolatedFromRealCredentials()
}
