package toolhost

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

func TestIsProtectedHostWriteCustomProjectDir(t *testing.T) {
	t.Parallel()

	root := filepath.Join(string(filepath.Separator), "repo")
	validID := "t-0123456789abcdef0123456789abcdef"

	cases := []struct {
		name       string
		projectDir string
		rel        []string
		wantBlock  bool
	}{
		{"custom project dir allowed", ".agent", []string{".agent"}, false},
		{"custom trash dir allowed", ".agent", []string{".agent", "trash"}, false},
		{"custom trash gitignore allowed", ".agent", []string{".agent", "trash", ".gitignore"}, false},
		{"custom trash temp file allowed", ".agent", []string{".agent", "trash", ".sag-tmp-abc"}, false},
		{"custom trash bucket allowed", ".agent", []string{".agent", "trash", validID, "payload"}, false},
		{"custom trash manifest allowed", ".agent", []string{".agent", "trash", validID, "manifest.json"}, false},
		{"custom trash arbitrary file blocked", ".agent", []string{".agent", "trash", "evil"}, true},
		{"custom trash short id blocked", ".agent", []string{".agent", "trash", "t-1234", "payload"}, true},
		{"custom snapshots dir blocked", ".agent", []string{".agent", "snapshots"}, true},
		{"custom snapshots file blocked", ".agent", []string{".agent", "snapshots", "s.jsonl"}, true},
		{"custom snapshots case-folded blocked", ".agent", []string{".AGENT", "Snapshots", "s.jsonl"}, true},
		{"default snapshots still blocked", ".agent", []string{".sagittarius", "snapshots", "s.jsonl"}, true},
		{"default trash blocked when custom active", ".agent", []string{".sagittarius", "trash", validID, "payload"}, true},
		{"invalid .git policy falls back safely", ".git", []string{".git", "hooks", "pre-commit"}, true},
		{"invalid traversal policy falls back safely", "../escape", []string{".sagittarius", "snapshots", "s.jsonl"}, true},
		{"custom settings allowed", ".agent", []string{".agent", "settings.json"}, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			abs := filepath.Join(append([]string{root}, tc.rel...)...)
			if got := isProtectedHostWriteFor(root, abs, tc.projectDir, nil); got != tc.wantBlock {
				t.Fatalf("isProtectedHostWriteFor(%q, %q) = %v, want %v", abs, tc.projectDir, got, tc.wantBlock)
			}
		})
	}
}

func TestServerHonorsPolicyProjectDirName(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	srv, err := NewServer(ServerOptions{
		Root:        realRoot,
		BaseEnv:     os.Environ(),
		HostVersion: "v2.0.0-test",
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	clientConn, serverConn := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		_ = clientConn.Close()
		_ = srv.Close()
	})
	go func() {
		_ = srv.Serve(ctx, serverConn)
		_ = serverConn.Close()
	}()

	rh, err := Connect(ctx, clientConn, RemoteOptions{
		HostID:        "pipe-host",
		ClientVersion: "v2.0.0-test",
		Policy: protocol.HostPolicy{
			BoundaryEnforced: true,
			ProjectDirName:   ".agent",
		},
	})
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() { _ = rh.Close() })

	validID := "t-0123456789abcdef0123456789abcdef"
	bucketDir := filepath.Join(realRoot, ".agent", "trash", validID)
	if err := rh.MkdirAll(bucketDir, 0o700); err != nil {
		t.Fatalf("MkdirAll(%q) unexpected error: %v", bucketDir, err)
	}
	if err := rh.WriteFile(filepath.Join(bucketDir, "manifest.json"), []byte(`{"version":1}`), 0o600); err != nil {
		t.Fatalf("WriteFile(manifest) unexpected error: %v", err)
	}

	// Arbitrary file inside .agent/trash must be rejected.
	if err := rh.WriteFile(filepath.Join(realRoot, ".agent", "trash", "evil"), []byte("bad"), 0o600); err == nil {
		t.Fatal("expected WriteFile(.agent/trash/evil) to be blocked")
	}
	// Writes inside .agent/snapshots must be rejected.
	if err := rh.MkdirAll(filepath.Join(realRoot, ".agent", "snapshots"), 0o700); err == nil {
		t.Fatal("expected MkdirAll(.agent/snapshots) to be blocked")
	}
	// Writes inside .sagittarius/snapshots must remain rejected.
	if err := rh.MkdirAll(filepath.Join(realRoot, ".sagittarius", "snapshots"), 0o700); err == nil {
		t.Fatal("expected MkdirAll(.sagittarius/snapshots) to be blocked")
	}
}
