package fsservice_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/fsservice"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

func TestCopySkipsCustomProjectDirTrashAndSnapshots(t *testing.T) {
	t.Parallel()

	factories := []struct {
		name string
		open func(t *testing.T, root string) fsservice.Backend
	}{
		{
			name: "local_with_dir",
			open: func(t *testing.T, root string) fsservice.Backend {
				b, err := fsservice.OpenLocalWithDir(root, ".agent", nil)
				if err != nil {
					t.Fatalf("OpenLocalWithDir: %v", err)
				}
				t.Cleanup(func() { _ = b.Close() })
				return b
			},
		},
		{
			name: "host_proxy_with_dir",
			open: func(t *testing.T, root string) fsservice.Backend {
				return openProxyHostBackendWithDir(t, root, ".agent")
			},
		},
	}

	for _, fac := range factories {
		t.Run(fac.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			root := t.TempDir()

			const tid = "t-0123456789abcdef0123456789abcdef"
			for _, p := range []struct {
				rel  string
				body string
			}{
				{"src.txt", "workspace file\n"},
				{".agent/settings.json", `{"mode":"agent"}`},
				{".agent/prompts/system.md", "# Custom Prompt\n"},
				{".agent/trash/" + tid + "/payload", "trashed secret\n"},
				{".agent/trash/" + tid + "/manifest.json", `{"version":1,"origPath":"secret.txt"}`},
				{".agent/snapshots/s1.jsonl", `{"snap":1}`},
				{".sagittarius/settings.json", `{"legacy":true}`},
				{".sagittarius/trash/" + tid + "/payload", "legacy trashed secret\n"},
				{".sagittarius/snapshots/old.jsonl", `{"snap":0}`},
			} {
				abs := filepath.Join(root, filepath.FromSlash(p.rel))
				if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(abs, []byte(p.body), 0o644); err != nil {
					t.Fatal(err)
				}
			}

			b := fac.open(t, root)
			ref := protocol.FSRef{Root: root}

			// Copying .agent must preserve settings.json and prompts/ while omitting trash/ and snapshots/.
			cpAgent, err := b.Copy(ctx, protocol.FSCopyParams{
				Ref:  ref,
				From: ".agent",
				To:   "agent-copy",
			})
			if err != nil {
				t.Fatalf("Copy(.agent -> agent-copy): %v", err)
			}
			if cpAgent.Entry.Path != "agent-copy" {
				t.Fatalf("Copy entry path = %q, want agent-copy", cpAgent.Entry.Path)
			}

			for _, wantRel := range []struct {
				rel  string
				body string
			}{
				{"agent-copy/settings.json", `{"mode":"agent"}`},
				{"agent-copy/prompts/system.md", "# Custom Prompt\n"},
			} {
				got, rErr := os.ReadFile(filepath.Join(root, filepath.FromSlash(wantRel.rel)))
				if rErr != nil {
					t.Fatalf("expected %s copied: %v", wantRel.rel, rErr)
				}
				if string(got) != wantRel.body {
					t.Fatalf("%s = %q, want %q", wantRel.rel, string(got), wantRel.body)
				}
			}
			for _, forbidden := range []string{
				"agent-copy/trash",
				"agent-copy/snapshots",
			} {
				if _, sErr := os.Stat(filepath.Join(root, filepath.FromSlash(forbidden))); !errors.Is(sErr, os.ErrNotExist) {
					t.Fatalf("Copy(.agent) leaked protected dir %s: stat err = %v", forbidden, sErr)
				}
			}

			// Copying .sagittarius must also still omit .sagittarius/{trash,snapshots}.
			if _, err := b.Copy(ctx, protocol.FSCopyParams{
				Ref:  ref,
				From: ".sagittarius",
				To:   "sag-copy",
			}); err != nil {
				t.Fatalf("Copy(.sagittarius -> sag-copy): %v", err)
			}
			if _, rErr := os.ReadFile(filepath.Join(root, "sag-copy", "settings.json")); rErr != nil {
				t.Fatalf("expected sag-copy/settings.json copied: %v", rErr)
			}
			for _, forbidden := range []string{
				"sag-copy/trash",
				"sag-copy/snapshots",
			} {
				if _, sErr := os.Stat(filepath.Join(root, filepath.FromSlash(forbidden))); !errors.Is(sErr, os.ErrNotExist) {
					t.Fatalf("Copy(.sagittarius) leaked protected dir %s: stat err = %v", forbidden, sErr)
				}
			}

			// Direct Create, Rename, and Copy targeting .agent/{trash,snapshots} must be rejected.
			for _, protectedRel := range []string{
				".agent/trash/evil.txt",
				".agent/snapshots/evil.jsonl",
			} {
				_, cErr := b.Create(ctx, protocol.FSCreateParams{Ref: ref, Path: protectedRel, Kind: "file"})
				assertRPCErrorCode(t, cErr, protocol.ErrCodeFSProtected)
				_, rErr := b.Rename(ctx, protocol.FSRenameParams{Ref: ref, From: "src.txt", To: protectedRel})
				assertRPCErrorCode(t, rErr, protocol.ErrCodeFSProtected)
				_, cpErr := b.Copy(ctx, protocol.FSCopyParams{Ref: ref, From: "src.txt", To: protectedRel})
				assertRPCErrorCode(t, cpErr, protocol.ErrCodeFSProtected)
			}
		})
	}
}
