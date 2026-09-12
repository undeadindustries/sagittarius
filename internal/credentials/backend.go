package credentials

import "context"

const (
	// StorageKeychain is the OS keychain backend.
	StorageKeychain = "keychain"
	// StorageFile is the encrypted-file fallback.
	StorageFile = "file"
	// StorageUnavailable means no backend could be opened.
	StorageUnavailable = "unavailable"
)

// DescribeStorage reports which credential backend would be used for a probe
// service. Headless SSH typically has no keyring and lands on file.
func DescribeStorage(ctx context.Context) string {
	store := defaultActiveBackend(ctx, keychainServicePrefix+"probe")
	switch store.(type) {
	case *fileStore:
		return StorageFile
	case unavailableStore:
		return StorageUnavailable
	default:
		if forceFileStorage() {
			return StorageFile
		}
		if _, ok := store.(*keyringStore); ok {
			return StorageKeychain
		}
		return StorageKeychain
	}
}
