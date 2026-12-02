package credentials

import "context"

const (
	// StorageKeychain reports that the OS credential manager is active.
	StorageKeychain = "keychain"
	// StorageFile reports that the encrypted file fallback is active.
	StorageFile = "file"
	// StorageUnavailable reports that no credential backend could be opened.
	StorageUnavailable = "unavailable"
)

// DescribeStorage reports which credential backend is active for the current
// process ("keychain", "file", or "unavailable").
func DescribeStorage(ctx context.Context) string {
	store := activeBackend(ctx, keychainServicePrefix+"probe")
	switch store.(type) {
	case *fileStore:
		return StorageFile
	case unavailableStore:
		return StorageUnavailable
	case *keyringStore:
		return StorageKeychain
	default:
		if forceFileStorage() {
			return StorageFile
		}
		if store != nil && store.Available(ctx) {
			return StorageKeychain
		}
		return StorageUnavailable
	}
}
