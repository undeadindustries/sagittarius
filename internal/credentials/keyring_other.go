//go:build !darwin

package credentials

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"time"

	"github.com/zalando/go-keyring"
)

const keychainTestPrefix = "__keychain_test__"

func probeKeyringImpl(ctx context.Context, service string) bool {
	randBytes := make([]byte, 8)
	if _, err := rand.Read(randBytes); err != nil {
		return false
	}
	testAccount := keychainTestPrefix + hex.EncodeToString(randBytes)
	testPassword := "test"

	done := make(chan bool, 1)
	go func() {
		ok := false
		if err := keyring.Set(service, testAccount, testPassword); err == nil {
			got, err := keyring.Get(service, testAccount)
			if err == nil && got == testPassword {
				_ = keyring.Delete(service, testAccount)
				ok = true
			}
		}
		done <- ok
	}()

	select {
	case <-ctx.Done():
		return false
	case ok := <-done:
		return ok
	case <-time.After(keyringProbeTimeout):
		return false
	}
}
