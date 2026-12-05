package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/credentials"
	"github.com/undeadindustries/sagittarius/internal/tlsca"
	"github.com/undeadindustries/sagittarius/pkg/client"
)

func TestDaemonAndClientTLSCLIFlow(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")
	t.Cleanup(credentials.ResetForTesting)

	if code := run([]string{"daemon", "tls", "init", "--san", "127.0.0.1,localhost"}); code != 0 {
		t.Fatalf("daemon tls init exited %d", code)
	}
	// Second init without --force-rotate must fail.
	if code := run([]string{"daemon", "tls", "init"}); code == 0 {
		t.Fatal("expected second daemon tls init without --force-rotate to fail")
	}

	// CSR-first flow.
	csrPath := filepath.Join(t.TempDir(), "laptop.csr")
	certPath := filepath.Join(t.TempDir(), "laptop.crt")
	if code := run([]string{"tls", "csr", "--name", "laptop", "--out", csrPath}); code != 0 {
		t.Fatalf("tls csr exited %d", code)
	}
	if code := run([]string{"daemon", "tls", "enroll", "--name", "laptop", "--cap", "prompt", "--csr", csrPath, "--cert-out", certPath}); code != 0 {
		t.Fatalf("daemon tls enroll --csr exited %d", code)
	}
	caPath := filepath.Join(home, ".sagittarius", "daemon", "tls", "ca.crt")
	if code := run([]string{"tls", "import", "--name", "laptop", "--cert", certPath, "--ca", caPath}); code != 0 {
		t.Fatalf("tls import --cert/--ca exited %d", code)
	}
	if _, err := client.LoadIdentity(client.DefaultClientTLSDir(filepath.Join(home, ".sagittarius"), "laptop")); err != nil {
		t.Fatalf("LoadIdentity(laptop): %v", err)
	}

	// Bundle fallback flow.
	bundlePath := filepath.Join(t.TempDir(), "ipad.pem")
	if code := run([]string{"daemon", "tls", "enroll", "--name", "ipad", "--cap", "read,approve", "--out", bundlePath}); code != 0 {
		t.Fatalf("daemon tls enroll --out exited %d", code)
	}
	if code := run([]string{"tls", "import", "--name", "ipad", "--bundle", bundlePath}); code != 0 {
		t.Fatalf("tls import --bundle exited %d", code)
	}
	if _, err := client.LoadIdentity(client.DefaultClientTLSDir(filepath.Join(home, ".sagittarius"), "ipad")); err != nil {
		t.Fatalf("LoadIdentity(ipad): %v", err)
	}

	// List & Revoke.
	if code := run([]string{"daemon", "tls", "list"}); code != 0 {
		t.Fatalf("daemon tls list exited %d", code)
	}
	if code := run([]string{"daemon", "tls", "revoke", "laptop"}); code != 0 {
		t.Fatalf("daemon tls revoke exited %d", code)
	}

	store := tlsca.NewStore(tlsca.DefaultDir(filepath.Join(home, ".sagittarius")), nil)
	reg, err := store.Registry()
	if err != nil {
		t.Fatalf("store.Registry: %v", err)
	}
	entries, err := reg.List()
	if err != nil {
		t.Fatalf("reg.List: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("len(entries) = %d, want 2", len(entries))
	}
	foundRevoked := false
	for _, e := range entries {
		if e.Name == "laptop" && e.RevokedAt != nil {
			foundRevoked = true
		}
	}
	if !foundRevoked {
		t.Fatal("expected laptop entry to be revoked in clients.json")
	}

	// Verify bundle file exists with strict permissions.
	if fi, err := os.Stat(bundlePath); err != nil || fi.Mode().Perm()&0o077 != 0 {
		t.Fatalf("bundle permissions insecure or missing: err=%v mode=%v", err, fi.Mode().Perm())
	}
}

func TestTLSFlagValidation(t *testing.T) {
	if code := run([]string{"--tls", "127.0.0.1:7464"}); code != 2 {
		t.Fatalf("expected exit 2 when --identity missing, got %d", code)
	}
	if code := run([]string{"--identity", "laptop"}); code != 2 {
		t.Fatalf("expected exit 2 when --tls missing, got %d", code)
	}
	if code := run([]string{"--tls", "127.0.0.1:7464", "--identity", "laptop", "--ssh", "devbox"}); code != 2 {
		t.Fatalf("expected exit 2 when --tls and --ssh combined, got %d", code)
	}
	if code := run([]string{"attach", "--tls", "127.0.0.1:7464"}); code != 2 {
		t.Fatalf("expected exit 2 for attach --tls without --identity, got %d", code)
	}
}
