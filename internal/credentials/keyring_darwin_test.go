//go:build darwin

package credentials

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestParseDarwinDefaultKeychainPath(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "standard quoted output",
			in:   "    \"/Users/alice/Library/Keychains/login.keychain-db\"\n",
			want: "/Users/alice/Library/Keychains/login.keychain-db",
		},
		{
			name: "path with spaces",
			in:   "  \"/Users/alice smith/Library/Keychains/login.keychain-db\" \n",
			want: "/Users/alice smith/Library/Keychains/login.keychain-db",
		},
		{
			name: "multiline keeps first line",
			in:   "\"/a/login.keychain-db\"\n\"/Library/Keychains/System.keychain\"\n",
			want: "/a/login.keychain-db",
		},
		{
			name: "empty output",
			in:   "   \n",
			want: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := parseDarwinDefaultKeychainPath([]byte(tc.in)); got != tc.want {
				t.Fatalf("parseDarwinDefaultKeychainPath(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestDarwinProbeKeyringMissingHomeReturnsFalseWithoutPrompt(t *testing.T) {
	t.Cleanup(LockTestGlobals())
	t.Cleanup(ResetForTesting)

	t.Setenv("HOME", t.TempDir())
	start := time.Now()
	if probeKeyring(context.Background(), "sagittarius-test") {
		t.Fatal("expected probeKeyring to return false when HOME has no default keychain")
	}
	if elapsed := time.Since(start); elapsed > 1500*time.Millisecond {
		t.Fatalf("expected fast non-interactive probe without dialog timeout, took %v", elapsed)
	}
}

func TestKeyringProbeCacheInvalidatesOnHomeChangeAndReset(t *testing.T) {
	t.Cleanup(LockTestGlobals())
	t.Cleanup(ResetForTesting)

	var calls atomic.Int32
	keyringProbeCache.mu.Lock()
	keyringProbeCache.probeFn = func(context.Context, string) bool {
		calls.Add(1)
		return true
	}
	keyringProbeCache.mu.Unlock()

	t.Setenv("HOME", t.TempDir())
	if !probeKeyring(context.Background(), "svc") {
		t.Fatal("expected first probe true")
	}
	if !probeKeyring(context.Background(), "svc") {
		t.Fatal("expected cached second probe true")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("probe calls = %d, want 1 (cached)", got)
	}

	// Changing HOME must invalidate the cached probe result.
	t.Setenv("HOME", t.TempDir())
	if !probeKeyring(context.Background(), "svc") {
		t.Fatal("expected re-probe true after HOME change")
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("probe calls after HOME change = %d, want 2", got)
	}

	// ResetForTesting must clear the cache.
	resetKeyringProbeCache()
	keyringProbeCache.mu.Lock()
	keyringProbeCache.probeFn = func(context.Context, string) bool {
		calls.Add(1)
		return false
	}
	keyringProbeCache.mu.Unlock()
	if probeKeyring(context.Background(), "svc") {
		t.Fatal("expected false after cache reset")
	}
	if got := calls.Load(); got != 3 {
		t.Fatalf("probe calls after reset = %d, want 3", got)
	}
}
