package credentials

import (
	"context"
	"fmt"
	"strings"
)

// daemonCAServiceName namespaces the daemon's local TLS CA private key away
// from provider, MCP, and search secrets.
const (
	daemonCAServiceName = "sagittarius-daemon-ca"
	daemonCAAccount     = "ca-key"
)

// GetDaemonCAKey retrieves the PEM-encoded private key for the daemon's local
// mTLS Certificate Authority from secure storage, or "" when none is stored.
func GetDaemonCAKey(ctx context.Context) (string, error) {
	key, err := newDaemonCAStore().Get(ctx, daemonCAAccount)
	if err != nil {
		return "", fmt.Errorf("read daemon CA key: %w", err)
	}
	return strings.TrimSpace(key), nil
}

// SetDaemonCAKey stores the PEM-encoded private key for the daemon's local
// mTLS Certificate Authority in the OS keychain (or encrypted file fallback).
// It is never written to settings.json or plaintext files on disk.
func SetDaemonCAKey(ctx context.Context, keyPEM string) error {
	keyPEM = strings.TrimSpace(keyPEM)
	if keyPEM == "" {
		return fmt.Errorf("daemon CA key is empty")
	}
	if err := newDaemonCAStore().Set(ctx, daemonCAAccount, keyPEM); err != nil {
		return fmt.Errorf("store daemon CA key: %w", err)
	}
	return nil
}

// DeleteDaemonCAKey removes the stored daemon CA private key from secure
// storage. Deleting an absent key succeeds.
func DeleteDaemonCAKey(ctx context.Context) error {
	if err := newDaemonCAStore().Delete(ctx, daemonCAAccount); err != nil {
		return fmt.Errorf("delete daemon CA key: %w", err)
	}
	return nil
}

func newDaemonCAStore() Store {
	return &hybridStore{service: daemonCAServiceName}
}
