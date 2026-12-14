package credentials

import (
	"context"
	"fmt"
	"strings"
)

const gcpAccountServicePrefix = "sagittarius-gcp-account-"

// GCPAccountServiceName returns the OS keychain / encrypted-file service name
// for an imported GCP user or service-account credential bundle.
func GCPAccountServiceName(account string) string {
	norm := strings.ToLower(strings.TrimSpace(account))
	return gcpAccountServicePrefix + norm
}

// ResolveGCPAccountCredentials loads a stored Google Cloud credential JSON
// bundle (authorized_user or service_account) for account, if any.
func ResolveGCPAccountCredentials(ctx context.Context, account string) (string, error) {
	norm := strings.ToLower(strings.TrimSpace(account))
	if norm == "" {
		return "", nil
	}
	store := newGCPAccountStore(norm)
	val, err := store.Get(ctx, norm)
	if err != nil {
		return "", fmt.Errorf("resolve gcp credentials for %q: %w", norm, err)
	}
	return val, nil
}

// SetGCPAccountCredentials stores a Google Cloud credential JSON bundle for
// account in the secure store.
func SetGCPAccountCredentials(ctx context.Context, account, jsonPayload string) error {
	norm := strings.ToLower(strings.TrimSpace(account))
	if norm == "" {
		return fmt.Errorf("gcp account is required")
	}
	store := newGCPAccountStore(norm)
	if err := store.Set(ctx, norm, jsonPayload); err != nil {
		return fmt.Errorf("store gcp credentials for %q: %w", norm, err)
	}
	return nil
}

// DeleteGCPAccountCredentials removes stored Google Cloud credentials for
// account.
func DeleteGCPAccountCredentials(ctx context.Context, account string) error {
	norm := strings.ToLower(strings.TrimSpace(account))
	if norm == "" {
		return nil
	}
	store := newGCPAccountStore(norm)
	if err := store.Delete(ctx, norm); err != nil {
		return fmt.Errorf("delete gcp credentials for %q: %w", norm, err)
	}
	return nil
}

func newGCPAccountStore(account string) Store {
	return &hybridStore{service: GCPAccountServiceName(account)}
}
