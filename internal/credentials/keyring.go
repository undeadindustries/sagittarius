package credentials

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/zalando/go-keyring"
)

const (
	keyringProbeTimeout  = 2 * time.Second
	keyringProbeCacheTTL = 30 * time.Second
)

var keyringProbeCache = struct {
	mu      sync.Mutex
	home    string
	ok      bool
	checked time.Time
	probeFn func(ctx context.Context, service string) bool
}{
	probeFn: probeKeyringImpl,
}

func resetKeyringProbeCache() {
	keyringProbeCache.mu.Lock()
	keyringProbeCache.home = ""
	keyringProbeCache.ok = false
	keyringProbeCache.checked = time.Time{}
	keyringProbeCache.probeFn = probeKeyringImpl
	keyringProbeCache.mu.Unlock()
}

// keyringStore implements Store using the OS credential manager.
type keyringStore struct {
	service string
}

func newKeyringStore(service string) *keyringStore {
	return &keyringStore{service: service}
}

func (k *keyringStore) Get(_ context.Context, account string) (string, error) {
	value, err := keyring.Get(k.service, account)
	if errors.Is(err, keyring.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("keyring get %q/%q: %w", k.service, account, err)
	}
	return value, nil
}

func (k *keyringStore) Set(_ context.Context, account, value string) error {
	if err := keyring.Set(k.service, account, value); err != nil {
		return fmt.Errorf("keyring set %q/%q: %w", k.service, account, err)
	}
	return nil
}

func (k *keyringStore) Delete(_ context.Context, account string) error {
	if err := keyring.Delete(k.service, account); err != nil {
		if errors.Is(err, keyring.ErrNotFound) {
			return nil
		}
		return fmt.Errorf("keyring delete %q/%q: %w", k.service, account, err)
	}
	return nil
}

func (k *keyringStore) Available(ctx context.Context) bool {
	return probeKeyring(ctx, k.service)
}

// probeKeyring reports whether the OS credential manager is reachable for the
// current HOME, caching the probe result briefly so every secret lookup does
// not spawn a subprocess or hammer D-Bus/WinCred.
func probeKeyring(ctx context.Context, service string) bool {
	home := os.Getenv("HOME")
	now := time.Now()

	keyringProbeCache.mu.Lock()
	if !keyringProbeCache.checked.IsZero() &&
		keyringProbeCache.home == home &&
		now.Sub(keyringProbeCache.checked) < keyringProbeCacheTTL {
		ok := keyringProbeCache.ok
		keyringProbeCache.mu.Unlock()
		return ok
	}
	fn := keyringProbeCache.probeFn
	keyringProbeCache.mu.Unlock()

	ok := fn(ctx, service)
	if ctx.Err() != nil {
		return false
	}

	keyringProbeCache.mu.Lock()
	// Only populate cache if the probe function wasn't reset mid-flight.
	if keyringProbeCache.checked.IsZero() || keyringProbeCache.home != home || time.Since(keyringProbeCache.checked) >= keyringProbeCacheTTL {
		keyringProbeCache.home = home
		keyringProbeCache.ok = ok
		keyringProbeCache.checked = time.Now()
	}
	keyringProbeCache.mu.Unlock()
	return ok
}
