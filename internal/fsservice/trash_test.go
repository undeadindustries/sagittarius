package fsservice_test

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/fsservice"
	"github.com/undeadindustries/sagittarius/internal/toolhost"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

func openProxyHostBackendWithDir(t *testing.T, workDir, projectDir string) fsservice.Backend {
	t.Helper()
	realRoot, err := filepath.EvalSymlinks(workDir)
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	srv, err := toolhost.NewServer(toolhost.ServerOptions{
		Root:        realRoot,
		BaseEnv:     os.Environ(),
		HostVersion: "v2.0.0-test",
	})
	if err != nil {
		t.Fatalf("toolhost.NewServer: %v", err)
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

	rh, err := toolhost.Connect(ctx, clientConn, toolhost.RemoteOptions{
		HostID:        "pipe-host-custom-dir",
		ClientVersion: "v2.0.0-test",
		Policy: protocol.HostPolicy{
			BoundaryEnforced: true,
			ProjectDirName:   projectDir,
		},
	})
	if err != nil {
		t.Fatalf("toolhost.Connect: %v", err)
	}
	t.Cleanup(func() { _ = rh.Close() })

	hb, err := fsservice.OpenHostWithDir(ctx, realRoot, projectDir, rh, nil)
	if err != nil {
		t.Fatalf("OpenHostWithDir: %v", err)
	}
	t.Cleanup(func() { _ = hb.Close() })
	return hb
}

func TestCustomProjectDirTrashListingAndWriteProtection(t *testing.T) {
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

			// Pre-populate .agent and .sagittarius metadata trees.
			for _, p := range []struct {
				rel  string
				body string
			}{
				{"notes.txt", "hello custom trash\n"},
				{"purge-me.txt", "bye\n"},
				{".agent/settings.json", `{"mode":"agent"}`},
				{".agent/snapshots/s1.jsonl", `{"snap":1}`},
				{".sagittarius/settings.json", `{"legacy":true}`},
				{".sagittarius/snapshots/old.jsonl", `{"snap":0}`},
				{".sagittarius/trash/t-0123456789abcdef0123456789abcdef/payload", "legacy"},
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

			// 1. Trash moves notes.txt into <root>/.agent/trash/<id>/payload.
			trashed, err := b.Trash(ctx, protocol.FSTrashParams{
				Ref:   ref,
				Paths: []string{"notes.txt"},
			})
			if err != nil {
				t.Fatalf("Trash(notes.txt): %v", err)
			}
			if len(trashed.Items) != 1 || !fsservice.IsValidTrashID(trashed.Items[0].TrashID) {
				t.Fatalf("Trash items = %+v, want 1 valid trash item", trashed.Items)
			}
			tid := trashed.Items[0].TrashID
			payloadAbs := filepath.Join(root, ".agent", "trash", tid, "payload")
			if _, err := os.Stat(payloadAbs); err != nil {
				t.Fatalf("expected trashed payload at %q: %v", payloadAbs, err)
			}

			// 2. TrashList surfaces the trashed item from .agent/trash.
			tlist, err := b.TrashList(ctx)
			if err != nil {
				t.Fatalf("TrashList: %v", err)
			}
			if len(tlist.Items) != 1 || tlist.Items[0].TrashID != tid || tlist.Items[0].Path != "notes.txt" {
				t.Fatalf("TrashList = %+v, want single item %q", tlist.Items, tid)
			}

			// 3. List hides trash and snapshots inside .agent (and .sagittarius) while
			// keeping settings.json visible.
			agentList, err := b.List(ctx, protocol.FSListParams{Ref: ref, Path: ".agent"})
			if err != nil {
				t.Fatalf("List(.agent): %v", err)
			}
			var agentNames []string
			for _, e := range agentList.Entries {
				agentNames = append(agentNames, e.Name)
			}
			if !slices.Contains(agentNames, "settings.json") {
				t.Fatalf("List(.agent) missing settings.json: %v", agentNames)
			}
			if slices.Contains(agentNames, "trash") || slices.Contains(agentNames, "snapshots") {
				t.Fatalf("List(.agent) leaked protected dirs: %v", agentNames)
			}

			// 4. Index omits .agent/{trash,snapshots} and .sagittarius/{trash,snapshots}.
			idx, err := b.Index(ctx)
			if err != nil {
				t.Fatalf("Index: %v", err)
			}
			for _, p := range idx.Paths {
				if fsservice.IsProtectedInternalRelFor(p, ".agent") {
					t.Fatalf("Index leaked protected path %q", p)
				}
			}

			// 5. Direct writes and reads to .agent/{trash,snapshots} and
			// .sagittarius/{trash,snapshots} are blocked with ErrCodeFSProtected.
			for _, blocked := range []string{
				".agent/trash/evil.txt",
				".agent/snapshots/s.jsonl",
				".sagittarius/trash/evil.txt",
				".sagittarius/snapshots/s.jsonl",
			} {
				_, wErr := b.Write(ctx, protocol.FSWriteParams{Ref: ref, Path: blocked, Text: "nope"})
				assertRPCErrorCode(t, wErr, protocol.ErrCodeFSProtected)
				_, rErr := b.Read(ctx, protocol.FSReadParams{Ref: ref, Path: blocked})
				assertRPCErrorCode(t, rErr, protocol.ErrCodeFSProtected)
			}

			// 6. Restore brings notes.txt back with original contents.
			restored, err := b.Restore(ctx, protocol.FSRestoreParams{
				Ref:      ref,
				TrashIDs: []string{tid},
			})
			if err != nil {
				t.Fatalf("Restore: %v", err)
			}
			if len(restored.Restored) != 1 || restored.Restored[0].Path != "notes.txt" {
				t.Fatalf("Restore = %+v, want notes.txt", restored)
			}
			gotBytes, err := os.ReadFile(filepath.Join(root, "notes.txt"))
			if err != nil || string(gotBytes) != "hello custom trash\n" {
				t.Fatalf("restored notes.txt = %q, err=%v", string(gotBytes), err)
			}

			// 7. TrashPurge permanently removes buckets inside .agent/trash.
			trashed2, err := b.Trash(ctx, protocol.FSTrashParams{
				Ref:   ref,
				Paths: []string{"purge-me.txt"},
			})
			if err != nil {
				t.Fatalf("Trash(purge-me.txt): %v", err)
			}
			tid2 := trashed2.Items[0].TrashID
			purged, err := b.TrashPurge(ctx, protocol.FSTrashPurgeParams{
				Ref:      ref,
				TrashIDs: []string{tid2},
			})
			if err != nil {
				t.Fatalf("TrashPurge: %v", err)
			}
			if purged.Purged != 1 {
				t.Fatalf("TrashPurge.Purged = %d, want 1", purged.Purged)
			}
			if _, err := os.Stat(filepath.Join(root, ".agent", "trash", tid2)); !os.IsNotExist(err) {
				t.Fatalf("expected purged bucket removed, stat err = %v", err)
			}
		})
	}
}

func TestProtectedRelHelpersCustomProjectDir(t *testing.T) {
	t.Parallel()

	cases := []struct {
		rel      string
		wantInt  bool
		wantMut  bool
		parent   string
		name     string
		wantSkip bool
	}{
		{".agent/trash/t-1/payload", true, true, ".agent", "trash", true},
		{".AGENT/Snapshots/s.jsonl", true, true, ".AGENT", "Snapshots", true},
		{".sagittarius/trash/t-1", true, true, ".sagittarius", "trash", true},
		{".sagittarius/snapshots/s", true, true, ".sagittarius", "snapshots", true},
		{".agent/settings.json", false, false, ".agent", "settings.json", false},
		{".git/config", false, true, ".git", "config", false},
	}

	for _, tc := range cases {
		if got := fsservice.IsProtectedInternalRelFor(tc.rel, ".agent"); got != tc.wantInt {
			t.Errorf("IsProtectedInternalRelFor(%q, .agent) = %v, want %v", tc.rel, got, tc.wantInt)
		}
		if got := fsservice.IsProtectedMutationRelFor(tc.rel, ".agent"); got != tc.wantMut {
			t.Errorf("IsProtectedMutationRelFor(%q, .agent) = %v, want %v", tc.rel, got, tc.wantMut)
		}
		if got := fsservice.ShouldSkipListingEntryFor(tc.parent, tc.name, ".agent"); got != tc.wantSkip {
			t.Errorf("ShouldSkipListingEntryFor(%q, %q, .agent) = %v, want %v", tc.parent, tc.name, got, tc.wantSkip)
		}
	}
}
