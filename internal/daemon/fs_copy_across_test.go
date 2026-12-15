package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/tlsca"
	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

func setupCopyAcrossTestServer(t *testing.T) (*Server, *client.Client, string, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")

	srcDir := filepath.Join(t.TempDir(), "src-ws")
	dstDir := filepath.Join(t.TempDir(), "dst-ws")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	t.Cleanup(cancel)

	srv, err := NewServer(ServerOptions{
		SkipLoginShellEnv: true,
		CoalesceWindow:    5 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(func() {
		// Best-effort server shutdown on test teardown.
		_ = srv.Close()
	})

	c1, c2 := net.Pipe()
	go srv.ServeStream(ctx, c1)
	cli := client.New(c2)
	go func() {
		// Client serve exits when pipe closes.
		_ = cli.Serve(ctx)
	}()
	t.Cleanup(func() {
		// Best-effort client close on test teardown.
		_ = cli.Close()
	})

	initRes, err := cli.Initialize(ctx, protocol.PeerInfo{Name: "copy-across-test", Version: "1"})
	if err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	if !initRes.Capabilities.FSCopyAcross {
		t.Fatal("expected InitializeResult.Capabilities.FSCopyAcross == true")
	}

	if _, err := cli.ProjectOpen(ctx, srcDir); err != nil {
		t.Fatalf("ProjectOpen(srcDir): %v", err)
	}
	if _, err := cli.ProjectOpen(ctx, dstDir); err != nil {
		t.Fatalf("ProjectOpen(dstDir): %v", err)
	}

	return srv, cli, srcDir, dstDir
}

func TestFSCopyAcrossLocalRecursiveZeroByteMultiChunkAndSymlinkSkip(t *testing.T) {
	_, cli, srcDir, dstDir := setupCopyAcrossTestServer(t)

	if err := os.MkdirAll(filepath.Join(srcDir, "pkg", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "pkg", "empty.txt"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	// > 256 KiB to exercise multi-iteration io.CopyBuffer.
	largePayload := bytes.Repeat([]byte("0123456789abcdef"), 24*1024) // 384 KiB
	if err := os.WriteFile(filepath.Join(srcDir, "pkg", "sub", "large.bin"), largePayload, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "standalone.txt"), []byte("hello world"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/passwd", filepath.Join(srcDir, "pkg", "escape-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/hosts", filepath.Join(srcDir, "top-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dstDir, "target"), 0o755); err != nil {
		t.Fatal(err)
	}

	res, err := cli.FSCopyAcross(t.Context(), protocol.FSCopyAcrossParams{
		SrcRef:   protocol.FSRef{Root: srcDir},
		SrcPaths: []string{"pkg", "standalone.txt", "top-link"},
		DstRef:   protocol.FSRef{Root: dstDir},
		DstDir:   "target",
		Mode:     "copy",
	})
	if err != nil {
		t.Fatalf("FSCopyAcross: %v", err)
	}
	if res.NeedsConfirm || len(res.Errors) != 0 {
		t.Fatalf("unexpected result flags/errors: %+v", res)
	}
	if res.CopiedFiles != 3 {
		t.Fatalf("CopiedFiles = %d, want 3", res.CopiedFiles)
	}
	wantBytes := int64(len(largePayload) + len("hello world"))
	if res.CopiedBytes != wantBytes || res.TotalBytes != wantBytes {
		t.Fatalf("CopiedBytes=%d TotalBytes=%d, want %d", res.CopiedBytes, res.TotalBytes, wantBytes)
	}
	if !slices.Equal(res.CreatedPaths, []string{"target/pkg", "target/standalone.txt"}) {
		t.Fatalf("CreatedPaths = %v", res.CreatedPaths)
	}
	if len(res.SkippedSymlinks) != 2 {
		t.Fatalf("SkippedSymlinks = %v, want 2 symlinks", res.SkippedSymlinks)
	}

	gotEmpty, err := os.ReadFile(filepath.Join(dstDir, "target", "pkg", "empty.txt"))
	if err != nil || len(gotEmpty) != 0 {
		t.Fatalf("empty.txt = %q (err=%v), want 0-byte file", gotEmpty, err)
	}
	gotLarge, err := os.ReadFile(filepath.Join(dstDir, "target", "pkg", "sub", "large.bin"))
	if err != nil || !bytes.Equal(gotLarge, largePayload) {
		t.Fatalf("large.bin mismatch (err=%v, len=%d)", err, len(gotLarge))
	}
	gotStandalone, err := os.ReadFile(filepath.Join(dstDir, "target", "standalone.txt"))
	if err != nil || string(gotStandalone) != "hello world" {
		t.Fatalf("standalone.txt = %q (err=%v)", gotStandalone, err)
	}
	if _, err := os.Lstat(filepath.Join(dstDir, "target", "pkg", "escape-link")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("symlink was unexpectedly copied into destination (err=%v)", err)
	}
}

func TestFSCopyAcrossSubtreeAndProtectedPathRejection(t *testing.T) {
	_, cli, srcDir, dstDir := setupCopyAcrossTestServer(t)

	if err := os.MkdirAll(filepath.Join(srcDir, "a", "b", "c"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(srcDir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, ".git", "config"), []byte("[core]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "ok.txt"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name     string
		params   protocol.FSCopyAcrossParams
		wantCode int
	}{
		{
			name: "same dir subtree",
			params: protocol.FSCopyAcrossParams{
				SrcRef:   protocol.FSRef{Root: srcDir},
				SrcPaths: []string{"a/b"},
				DstRef:   protocol.FSRef{Root: srcDir},
				DstDir:   "a/b",
				Mode:     "copy",
			},
			wantCode: jsonrpc.ErrInvalidParams,
		},
		{
			name: "nested child subtree",
			params: protocol.FSCopyAcrossParams{
				SrcRef:   protocol.FSRef{Root: srcDir},
				SrcPaths: []string{"a/b"},
				DstRef:   protocol.FSRef{Root: srcDir},
				DstDir:   "a/b/c",
				Mode:     "copy",
			},
			wantCode: jsonrpc.ErrInvalidParams,
		},
		{
			name: "protected src .git/config",
			params: protocol.FSCopyAcrossParams{
				SrcRef:   protocol.FSRef{Root: srcDir},
				SrcPaths: []string{".git/config"},
				DstRef:   protocol.FSRef{Root: dstDir},
				Mode:     "copy",
			},
			wantCode: protocol.ErrCodeFSProtected,
		},
		{
			name: "protected dst .git",
			params: protocol.FSCopyAcrossParams{
				SrcRef:   protocol.FSRef{Root: srcDir},
				SrcPaths: []string{"ok.txt"},
				DstRef:   protocol.FSRef{Root: dstDir},
				DstDir:   ".git",
				Mode:     "copy",
			},
			wantCode: protocol.ErrCodeFSProtected,
		},
		{
			name: "protected dst .sagittarius/trash",
			params: protocol.FSCopyAcrossParams{
				SrcRef:   protocol.FSRef{Root: srcDir},
				SrcPaths: []string{"ok.txt"},
				DstRef:   protocol.FSRef{Root: dstDir},
				DstDir:   ".sagittarius/trash",
				Mode:     "copy",
			},
			wantCode: protocol.ErrCodeFSProtected,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := cli.FSCopyAcross(t.Context(), tc.params)
			if !client.IsRPCErrorCode(err, tc.wantCode) {
				t.Fatalf("got err=%v, want RPC code %d", err, tc.wantCode)
			}
		})
	}
}

func TestFSCopyAcrossCapsAndLargeConfirmGate(t *testing.T) {
	srv, _, srcDir, dstDir := setupCopyAcrossTestServer(t)

	if err := os.MkdirAll(filepath.Join(srcDir, "many"), 0o755); err != nil {
		t.Fatal(err)
	}
	for i := range 4 {
		if err := os.WriteFile(filepath.Join(srcDir, "many", fmt.Sprintf("f%d.txt", i)), bytes.Repeat([]byte("A"), 200), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	baseParams := protocol.FSCopyAcrossParams{
		SrcRef:   protocol.FSRef{Root: srcDir},
		SrcPaths: []string{"many"},
		DstRef:   protocol.FSRef{Root: dstDir},
		Mode:     "copy",
	}

	// 1. Entry cap (dir + 4 files = 5 > 3).
	if _, err := srv.execFSCopyAcross(t.Context(), baseParams, nil, copyAcrossOptions{
		maxEntries: 3, maxBytes: 10000, confirmBytes: 10000,
	}); !client.IsRPCErrorCode(err, protocol.ErrCodeFSTooLarge) {
		t.Fatalf("expected ErrCodeFSTooLarge for entry cap, got %v", err)
	}

	// 2. Byte cap (800 > 500).
	if _, err := srv.execFSCopyAcross(t.Context(), baseParams, nil, copyAcrossOptions{
		maxEntries: 100, maxBytes: 500, confirmBytes: 10000,
	}); !client.IsRPCErrorCode(err, protocol.ErrCodeFSTooLarge) {
		t.Fatalf("expected ErrCodeFSTooLarge for byte cap, got %v", err)
	}

	// 3. Large confirmation gate (800 > 600).
	rawGate, err := srv.execFSCopyAcross(t.Context(), baseParams, nil, copyAcrossOptions{
		maxEntries: 100, maxBytes: 10000, confirmBytes: 600,
	})
	if err != nil {
		t.Fatalf("confirm gate unexpected error: %v", err)
	}
	gateRes := rawGate.(*protocol.FSCopyAcrossResult)
	if !gateRes.NeedsConfirm || gateRes.TotalBytes != 800 || gateRes.TotalFiles != 4 {
		t.Fatalf("gateRes = %+v, want NeedsConfirm=true TotalBytes=800 TotalFiles=4", gateRes)
	}
	if _, err := os.Stat(filepath.Join(dstDir, "many")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("files should not be copied before confirmation")
	}

	// 4. ConfirmedLarge: true proceeds.
	confirmedParams := baseParams
	confirmedParams.ConfirmedLarge = true
	rawOK, err := srv.execFSCopyAcross(t.Context(), confirmedParams, nil, copyAcrossOptions{
		maxEntries: 100, maxBytes: 10000, confirmBytes: 600,
	})
	if err != nil {
		t.Fatalf("confirmed copy: %v", err)
	}
	okRes := rawOK.(*protocol.FSCopyAcrossResult)
	if okRes.NeedsConfirm || okRes.CopiedFiles != 4 {
		t.Fatalf("okRes = %+v, want CopiedFiles=4", okRes)
	}
}

func TestFSCopyAcrossConflictPoliciesAndRollback(t *testing.T) {
	cases := []struct {
		name           string
		policy         string
		wantConflicts  []string
		wantSkipped    []string
		wantCreated    []string
		wantReplaced   int
		wantDstContent map[string]string
	}{
		{
			name:          "ask returns conflicts without writing",
			policy:        "ask",
			wantConflicts: []string{"note.txt"},
			wantDstContent: map[string]string{
				"note.txt": "existing",
			},
		},
		{
			name:        "skip preserves existing",
			policy:      "skip",
			wantSkipped: []string{"note.txt"},
			wantDstContent: map[string]string{
				"note.txt": "existing",
			},
		},
		{
			name:        "keep_both creates unique sibling",
			policy:      "keep_both",
			wantCreated: []string{"note copy.txt"},
			wantDstContent: map[string]string{
				"note.txt":      "existing",
				"note copy.txt": "incoming",
			},
		},
		{
			name:         "replace trashes existing and overwrites",
			policy:       "replace",
			wantCreated:  []string{"note.txt"},
			wantReplaced: 1,
			wantDstContent: map[string]string{
				"note.txt": "incoming",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, cli, srcDir, dstDir := setupCopyAcrossTestServer(t)
			if err := os.WriteFile(filepath.Join(srcDir, "note.txt"), []byte("incoming"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dstDir, "note.txt"), []byte("existing"), 0o644); err != nil {
				t.Fatal(err)
			}

			res, err := cli.FSCopyAcross(t.Context(), protocol.FSCopyAcrossParams{
				SrcRef:         protocol.FSRef{Root: srcDir},
				SrcPaths:       []string{"note.txt"},
				DstRef:         protocol.FSRef{Root: dstDir},
				Mode:           "copy",
				ConflictPolicy: tc.policy,
			})
			if err != nil {
				t.Fatalf("FSCopyAcross(%s): %v", tc.policy, err)
			}
			if !slices.Equal(res.Conflicts, tc.wantConflicts) {
				t.Fatalf("Conflicts = %v, want %v", res.Conflicts, tc.wantConflicts)
			}
			if !slices.Equal(res.SkippedConflicts, tc.wantSkipped) {
				t.Fatalf("SkippedConflicts = %v, want %v", res.SkippedConflicts, tc.wantSkipped)
			}
			if !slices.Equal(res.CreatedPaths, tc.wantCreated) {
				t.Fatalf("CreatedPaths = %v, want %v", res.CreatedPaths, tc.wantCreated)
			}
			if len(res.ReplacedItems) != tc.wantReplaced {
				t.Fatalf("len(ReplacedItems) = %d, want %d", len(res.ReplacedItems), tc.wantReplaced)
			}
			for rel, want := range tc.wantDstContent {
				got, err := os.ReadFile(filepath.Join(dstDir, filepath.FromSlash(rel)))
				if err != nil || string(got) != want {
					t.Fatalf("dst[%q] = %q (err=%v), want %q", rel, string(got), err, want)
				}
			}
		})
	}

	t.Run("failed dir replace restores original directory", func(t *testing.T) {
		srv, _, srcDir, dstDir := setupCopyAcrossTestServer(t)
		if err := os.MkdirAll(filepath.Join(srcDir, "pkg"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(srcDir, "pkg", "good.txt"), []byte("new-good"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(srcDir, "pkg", "bad.txt"), []byte("new-bad"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(dstDir, "pkg"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dstDir, "pkg", "orig.txt"), []byte("ORIGINAL-DIR-FILE"), 0o644); err != nil {
			t.Fatal(err)
		}

		opts := defaultCopyAcrossOptions()
		opts.failDstPath = map[string]error{"pkg/bad.txt": errors.New("injected disk failure")}

		rawRes, err := srv.execFSCopyAcross(t.Context(), protocol.FSCopyAcrossParams{
			SrcRef:         protocol.FSRef{Root: srcDir},
			SrcPaths:       []string{"pkg"},
			DstRef:         protocol.FSRef{Root: dstDir},
			Mode:           "copy",
			ConflictPolicy: "replace",
		}, nil, opts)
		if err != nil {
			t.Fatalf("unexpected fatal error: %v", err)
		}
		res := rawRes.(*protocol.FSCopyAcrossResult)
		if len(res.Errors) == 0 || len(res.CreatedPaths) != 0 || len(res.ReplacedItems) != 0 {
			t.Fatalf("unexpected res after failed dir replace: %+v", res)
		}

		gotOrig, err := os.ReadFile(filepath.Join(dstDir, "pkg", "orig.txt"))
		if err != nil || string(gotOrig) != "ORIGINAL-DIR-FILE" {
			t.Fatalf("orig.txt after rollback = %q (err=%v), want ORIGINAL-DIR-FILE", string(gotOrig), err)
		}
		if _, err := os.Stat(filepath.Join(dstDir, "pkg", "good.txt")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("partial copied file good.txt leaked after rollback (err=%v)", err)
		}
	})
}

func TestFSCopyAcrossCutVerificationAndPartialFailureSafety(t *testing.T) {
	t.Run("verified cut trashes source and preserves content", func(t *testing.T) {
		_, cli, srcDir, dstDir := setupCopyAcrossTestServer(t)
		if err := os.WriteFile(filepath.Join(srcDir, "move.txt"), []byte("precious"), 0o644); err != nil {
			t.Fatal(err)
		}

		res, err := cli.FSCopyAcross(t.Context(), protocol.FSCopyAcrossParams{
			SrcRef:   protocol.FSRef{Root: srcDir},
			SrcPaths: []string{"move.txt"},
			DstRef:   protocol.FSRef{Root: dstDir},
			Mode:     "cut",
		})
		if err != nil {
			t.Fatalf("cut: %v", err)
		}
		if len(res.Errors) != 0 || len(res.TrashedSources) != 1 || res.TrashedSources[0].Path != "move.txt" || res.TrashedSources[0].TrashID == "" {
			t.Fatalf("unexpected cut res: %+v", res)
		}
		if _, err := os.Stat(filepath.Join(srcDir, "move.txt")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("source file was not trashed after verified cut (err=%v)", err)
		}
		gotDst, err := os.ReadFile(filepath.Join(dstDir, "move.txt"))
		if err != nil || string(gotDst) != "precious" {
			t.Fatalf("dst move.txt = %q (err=%v), want precious", string(gotDst), err)
		}
	})

	t.Run("partial failure in cut mode trashes neither succeeded nor failed sources", func(t *testing.T) {
		srv, _, srcDir, dstDir := setupCopyAcrossTestServer(t)
		if err := os.WriteFile(filepath.Join(srcDir, "a.txt"), []byte("alpha"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(srcDir, "b.txt"), []byte("beta"), 0o644); err != nil {
			t.Fatal(err)
		}

		opts := defaultCopyAcrossOptions()
		opts.corruptCutDstHash = map[string]bool{"b.txt": true}

		rawRes, err := srv.execFSCopyAcross(t.Context(), protocol.FSCopyAcrossParams{
			SrcRef:   protocol.FSRef{Root: srcDir},
			SrcPaths: []string{"a.txt", "b.txt"},
			DstRef:   protocol.FSRef{Root: dstDir},
			Mode:     "cut",
		}, nil, opts)
		if err != nil {
			t.Fatalf("partial cut unexpected fatal err: %v", err)
		}
		res := rawRes.(*protocol.FSCopyAcrossResult)
		if len(res.Errors) == 0 || len(res.TrashedSources) != 0 || res.CopiedFiles != 1 {
			t.Fatalf("unexpected partial cut res: %+v", res)
		}
		if _, err := os.Stat(filepath.Join(srcDir, "a.txt")); err != nil {
			t.Fatalf("a.txt must remain intact on partial cut failure: %v", err)
		}
		if _, err := os.Stat(filepath.Join(srcDir, "b.txt")); err != nil {
			t.Fatalf("b.txt must remain intact on hash mismatch: %v", err)
		}
	})

	t.Run("cut dir with skipped symlink preserves source dir", func(t *testing.T) {
		_, cli, srcDir, dstDir := setupCopyAcrossTestServer(t)
		if err := os.MkdirAll(filepath.Join(srcDir, "dir"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(srcDir, "dir", "a.txt"), []byte("a"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("/etc/passwd", filepath.Join(srcDir, "dir", "link")); err != nil {
			t.Fatal(err)
		}

		res, err := cli.FSCopyAcross(t.Context(), protocol.FSCopyAcrossParams{
			SrcRef:   protocol.FSRef{Root: srcDir},
			SrcPaths: []string{"dir"},
			DstRef:   protocol.FSRef{Root: dstDir},
			Mode:     "cut",
		})
		if err != nil {
			t.Fatalf("cut dir with symlink: %v", err)
		}
		if len(res.TrashedSources) != 0 || len(res.SkippedSymlinks) != 1 {
			t.Fatalf("unexpected res: %+v", res)
		}
		if _, err := os.Stat(filepath.Join(srcDir, "dir", "a.txt")); err != nil {
			t.Fatalf("source dir must remain intact when symlinks were skipped: %v", err)
		}
	})
}

func TestFSCopyAcrossAuthzOnBothWorkspacesAndTCPCapabilities(t *testing.T) {
	srv, cli, srcDir, dstDir := setupCopyAcrossTestServer(t)
	unregistered := filepath.Join(t.TempDir(), "unregistered")
	if err := os.MkdirAll(unregistered, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "a.txt"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(unregistered, "secret.txt"), []byte("s"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Unauthorized source rejected.
	if _, err := cli.FSCopyAcross(t.Context(), protocol.FSCopyAcrossParams{
		SrcRef:   protocol.FSRef{Root: unregistered},
		SrcPaths: []string{"secret.txt"},
		DstRef:   protocol.FSRef{Root: dstDir},
		Mode:     "copy",
	}); !client.IsRPCErrorCode(err, protocol.ErrCodeWorkspaceReq) {
		t.Fatalf("expected ErrCodeWorkspaceReq on unregistered src, got %v", err)
	}

	// Unauthorized destination rejected.
	if _, err := cli.FSCopyAcross(t.Context(), protocol.FSCopyAcrossParams{
		SrcRef:   protocol.FSRef{Root: srcDir},
		SrcPaths: []string{"a.txt"},
		DstRef:   protocol.FSRef{Root: unregistered},
		Mode:     "copy",
	}); !client.IsRPCErrorCode(err, protocol.ErrCodeWorkspaceReq) {
		t.Fatalf("expected ErrCodeWorkspaceReq on unregistered dst, got %v", err)
	}

	// TCP capability enforcement: CapRead denied, CapApprove allowed.
	tcpCtx := func(caps ...tlsca.Cap) context.Context {
		return withPrincipal(context.Background(), principal{
			transport:    transportTCP,
			certName:     "test-client",
			fingerprint:  "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			remoteAddr:   "127.0.0.1:50000",
			caps:         tlsca.ExpandCaps(caps),
			certNotAfter: time.Now().UTC().Add(time.Hour),
		})
	}
	if err := srv.authorize(tcpCtx(tlsca.CapRead), protocol.MethodFSCopyAcross, nil); !client.IsRPCErrorCode(err, protocol.ErrCodeCapabilityRequired) {
		t.Fatalf("expected ErrCodeCapabilityRequired for CapRead on fs/copyAcross, got %v", err)
	}
	if err := srv.authorize(tcpCtx(tlsca.CapApprove), protocol.MethodFSCopyAcross, nil); err != nil {
		t.Fatalf("expected CapApprove allowed on fs/copyAcross, got %v", err)
	}
}

func TestFSCopyAcrossEmitsFilesChangedEvents(t *testing.T) {
	_, cli, srcDir, dstDir := setupCopyAcrossTestServer(t)

	if err := os.WriteFile(filepath.Join(srcDir, "hello.txt"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}

	eventsCh := make(chan protocol.Event, 32)
	cli.OnEvent(func(ev protocol.Event) {
		if ev.Type == protocol.EventFilesChanged {
			eventsCh <- ev
		}
	})

	srcSess, err := cli.SessionNew(t.Context(), protocol.SessionNewParams{Root: srcDir})
	if err != nil {
		t.Fatalf("SessionNew(src): %v", err)
	}
	if _, err := cli.SessionAttach(t.Context(), srcSess.SessionID, 0); err != nil {
		t.Fatalf("SessionAttach(src): %v", err)
	}
	dstSess, err := cli.SessionNew(t.Context(), protocol.SessionNewParams{Root: dstDir})
	if err != nil {
		t.Fatalf("SessionNew(dst): %v", err)
	}
	if _, err := cli.SessionAttach(t.Context(), dstSess.SessionID, 0); err != nil {
		t.Fatalf("SessionAttach(dst): %v", err)
	}

	if _, err := cli.FSCopyAcross(t.Context(), protocol.FSCopyAcrossParams{
		SrcRef:   protocol.FSRef{Root: srcDir},
		SrcPaths: []string{"hello.txt"},
		DstRef:   protocol.FSRef{Root: dstDir},
		Mode:     "cut",
	}); err != nil {
		t.Fatalf("FSCopyAcross cut: %v", err)
	}

	gotSessions := make(map[string][]string)
	deadline := time.After(3 * time.Second)
	for len(gotSessions) < 2 {
		select {
		case ev := <-eventsCh:
			gotSessions[ev.SessionID] = append(gotSessions[ev.SessionID], ev.Paths...)
		case <-deadline:
			t.Fatalf("timed out waiting for files_changed on both src and dst sessions; got %+v", gotSessions)
		}
	}
	if !slices.Contains(gotSessions[dstSess.SessionID], "hello.txt") {
		t.Fatalf("dst session files_changed paths = %v, want hello.txt", gotSessions[dstSess.SessionID])
	}
	if !slices.Contains(gotSessions[srcSess.SessionID], "hello.txt") {
		t.Fatalf("src session files_changed paths = %v, want hello.txt", gotSessions[srcSess.SessionID])
	}
}

func TestFSCopyAcrossSymlinkAncestorRejected(t *testing.T) {
	_, cli, srcDir, dstDir := setupCopyAcrossTestServer(t)

	if err := os.MkdirAll(filepath.Join(srcDir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, ".git", "config"), []byte("[core]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(".git", filepath.Join(srcDir, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "ok.txt"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := os.MkdirAll(filepath.Join(dstDir, ".git", "hooks"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(".git", filepath.Join(dstDir, "link")); err != nil {
		t.Fatal(err)
	}

	t.Run("dst symlink ancestor to .git rejected", func(t *testing.T) {
		_, err := cli.FSCopyAcross(t.Context(), protocol.FSCopyAcrossParams{
			SrcRef:   protocol.FSRef{Root: srcDir},
			SrcPaths: []string{"ok.txt"},
			DstRef:   protocol.FSRef{Root: dstDir},
			DstDir:   "link/hooks",
			Mode:     "copy",
		})
		if !client.IsRPCErrorCode(err, protocol.ErrCodePermissionDenied) {
			t.Fatalf("got err=%v, want RPC code %d", err, protocol.ErrCodePermissionDenied)
		}
		if _, statErr := os.Stat(filepath.Join(dstDir, ".git", "hooks", "ok.txt")); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("file was unexpectedly written through symlink ancestor into .git/hooks (err=%v)", statErr)
		}
	})

	t.Run("src symlink ancestor to .git rejected", func(t *testing.T) {
		_, err := cli.FSCopyAcross(t.Context(), protocol.FSCopyAcrossParams{
			SrcRef:   protocol.FSRef{Root: srcDir},
			SrcPaths: []string{"link/config"},
			DstRef:   protocol.FSRef{Root: dstDir},
			Mode:     "copy",
		})
		if !client.IsRPCErrorCode(err, protocol.ErrCodePermissionDenied) {
			t.Fatalf("got err=%v, want RPC code %d", err, protocol.ErrCodePermissionDenied)
		}
		if _, statErr := os.Stat(filepath.Join(dstDir, "config")); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("file was unexpectedly copied through symlink ancestor from .git/config (err=%v)", statErr)
		}
	})
}

func TestFSCopyAcrossDuplicateSourceBasenamesCutMode(t *testing.T) {
	setupPair := func(t *testing.T) (*client.Client, string, string) {
		t.Helper()
		_, cli, srcDir, dstDir := setupCopyAcrossTestServer(t)
		if err := os.MkdirAll(filepath.Join(srcDir, "a"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(srcDir, "b"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(srcDir, "a", "foo.txt"), []byte("from-a"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(srcDir, "b", "foo.txt"), []byte("from-b"), 0o644); err != nil {
			t.Fatal(err)
		}
		return cli, srcDir, dstDir
	}

	t.Run("ask reports conflict and preserves both sources", func(t *testing.T) {
		cli, srcDir, dstDir := setupPair(t)
		res, err := cli.FSCopyAcross(t.Context(), protocol.FSCopyAcrossParams{
			SrcRef:         protocol.FSRef{Root: srcDir},
			SrcPaths:       []string{"a/foo.txt", "b/foo.txt"},
			DstRef:         protocol.FSRef{Root: dstDir},
			Mode:           "cut",
			ConflictPolicy: "ask",
		})
		if err != nil {
			t.Fatalf("FSCopyAcross(ask): %v", err)
		}
		if !slices.Equal(res.Conflicts, []string{"foo.txt"}) {
			t.Fatalf("Conflicts = %v, want [foo.txt]", res.Conflicts)
		}
		if len(res.CreatedPaths) != 0 || len(res.TrashedSources) != 0 {
			t.Fatalf("expected no writes or trashed sources on ask conflict, got %+v", res)
		}
		if _, err := os.Stat(filepath.Join(srcDir, "a", "foo.txt")); err != nil {
			t.Fatalf("a/foo.txt missing: %v", err)
		}
		if _, err := os.Stat(filepath.Join(srcDir, "b", "foo.txt")); err != nil {
			t.Fatalf("b/foo.txt missing: %v", err)
		}
	})

	t.Run("skip moves first and preserves second source", func(t *testing.T) {
		cli, srcDir, dstDir := setupPair(t)
		res, err := cli.FSCopyAcross(t.Context(), protocol.FSCopyAcrossParams{
			SrcRef:         protocol.FSRef{Root: srcDir},
			SrcPaths:       []string{"a/foo.txt", "b/foo.txt"},
			DstRef:         protocol.FSRef{Root: dstDir},
			Mode:           "cut",
			ConflictPolicy: "skip",
		})
		if err != nil {
			t.Fatalf("FSCopyAcross(skip): %v", err)
		}
		if !slices.Equal(res.CreatedPaths, []string{"foo.txt"}) {
			t.Fatalf("CreatedPaths = %v, want [foo.txt]", res.CreatedPaths)
		}
		if !slices.Equal(res.SkippedConflicts, []string{"foo.txt"}) {
			t.Fatalf("SkippedConflicts = %v, want [foo.txt]", res.SkippedConflicts)
		}
		if len(res.TrashedSources) != 1 || res.TrashedSources[0].Path != "a/foo.txt" {
			t.Fatalf("TrashedSources = %+v, want only a/foo.txt", res.TrashedSources)
		}
		gotDst, err := os.ReadFile(filepath.Join(dstDir, "foo.txt"))
		if err != nil || string(gotDst) != "from-a" {
			t.Fatalf("dst foo.txt = %q (err=%v), want from-a", string(gotDst), err)
		}
		if _, err := os.Stat(filepath.Join(srcDir, "a", "foo.txt")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("a/foo.txt should have been trashed (err=%v)", err)
		}
		gotB, err := os.ReadFile(filepath.Join(srcDir, "b", "foo.txt"))
		if err != nil || string(gotB) != "from-b" {
			t.Fatalf("src b/foo.txt = %q (err=%v), want from-b preserved", string(gotB), err)
		}
	})

	t.Run("keep_both moves both under distinct names", func(t *testing.T) {
		cli, srcDir, dstDir := setupPair(t)
		res, err := cli.FSCopyAcross(t.Context(), protocol.FSCopyAcrossParams{
			SrcRef:         protocol.FSRef{Root: srcDir},
			SrcPaths:       []string{"a/foo.txt", "b/foo.txt"},
			DstRef:         protocol.FSRef{Root: dstDir},
			Mode:           "cut",
			ConflictPolicy: "keep_both",
		})
		if err != nil {
			t.Fatalf("FSCopyAcross(keep_both): %v", err)
		}
		if !slices.Equal(res.CreatedPaths, []string{"foo.txt", "foo copy.txt"}) {
			t.Fatalf("CreatedPaths = %v, want [foo.txt foo copy.txt]", res.CreatedPaths)
		}
		if len(res.TrashedSources) != 2 {
			t.Fatalf("TrashedSources = %+v, want 2 items", res.TrashedSources)
		}
		got1, err := os.ReadFile(filepath.Join(dstDir, "foo.txt"))
		if err != nil || string(got1) != "from-a" {
			t.Fatalf("dst foo.txt = %q (err=%v), want from-a", string(got1), err)
		}
		got2, err := os.ReadFile(filepath.Join(dstDir, "foo copy.txt"))
		if err != nil || string(got2) != "from-b" {
			t.Fatalf("dst foo copy.txt = %q (err=%v), want from-b", string(got2), err)
		}
	})

	t.Run("replace rejects duplicate destination name and preserves both sources", func(t *testing.T) {
		cli, srcDir, dstDir := setupPair(t)
		_, err := cli.FSCopyAcross(t.Context(), protocol.FSCopyAcrossParams{
			SrcRef:         protocol.FSRef{Root: srcDir},
			SrcPaths:       []string{"a/foo.txt", "b/foo.txt"},
			DstRef:         protocol.FSRef{Root: dstDir},
			Mode:           "cut",
			ConflictPolicy: "replace",
		})
		if !client.IsRPCErrorCode(err, jsonrpc.ErrInvalidParams) {
			t.Fatalf("got err=%v, want RPC code %d", err, jsonrpc.ErrInvalidParams)
		}
		if _, statErr := os.Stat(filepath.Join(srcDir, "a", "foo.txt")); statErr != nil {
			t.Fatalf("a/foo.txt must remain intact: %v", statErr)
		}
		if _, statErr := os.Stat(filepath.Join(srcDir, "b", "foo.txt")); statErr != nil {
			t.Fatalf("b/foo.txt must remain intact: %v", statErr)
		}
		if _, statErr := os.Stat(filepath.Join(dstDir, "foo.txt")); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("dst foo.txt should not have been created (err=%v)", statErr)
		}
	})
}

func TestFSCopyAcrossCustomProjectDirProtectionAndTrash(t *testing.T) {
	_, cli, srcDir, dstDir := setupCopyAcrossTestServer(t)

	// Configure custom paths.projectDir = ".agent" globally (applies to both workspaces).
	if _, err := cli.SettingsSet(t.Context(), protocol.SettingsSetParams{
		Scope: "global",
		Key:   "paths.projectDir",
		Value: ".agent",
	}); err != nil {
		t.Fatalf("SettingsSet(paths.projectDir=.agent): %v", err)
	}

	if err := os.MkdirAll(filepath.Join(srcDir, ".agent", "trash"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(srcDir, ".agent", "snapshots"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, ".agent", "trash", "t1"), []byte("secret-trash"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, ".agent", "snapshots", "s1"), []byte("secret-snap"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "doc.txt"), []byte("incoming-v2"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dstDir, "doc.txt"), []byte("original-v1"), 0o644); err != nil {
		t.Fatal(err)
	}

	protectedCases := []struct {
		name   string
		params protocol.FSCopyAcrossParams
	}{
		{
			name: "copy from .agent/trash rejected",
			params: protocol.FSCopyAcrossParams{
				SrcRef:   protocol.FSRef{Root: srcDir},
				SrcPaths: []string{".agent/trash/t1"},
				DstRef:   protocol.FSRef{Root: dstDir},
				Mode:     "copy",
			},
		},
		{
			name: "cut from .agent/snapshots rejected",
			params: protocol.FSCopyAcrossParams{
				SrcRef:   protocol.FSRef{Root: srcDir},
				SrcPaths: []string{".agent/snapshots/s1"},
				DstRef:   protocol.FSRef{Root: dstDir},
				Mode:     "cut",
			},
		},
		{
			name: "copy into .agent/trash rejected",
			params: protocol.FSCopyAcrossParams{
				SrcRef:   protocol.FSRef{Root: srcDir},
				SrcPaths: []string{"doc.txt"},
				DstRef:   protocol.FSRef{Root: dstDir},
				DstDir:   ".agent/trash",
				Mode:     "copy",
			},
		},
		{
			name: "copy into .agent/snapshots rejected",
			params: protocol.FSCopyAcrossParams{
				SrcRef:   protocol.FSRef{Root: srcDir},
				SrcPaths: []string{"doc.txt"},
				DstRef:   protocol.FSRef{Root: dstDir},
				DstDir:   ".agent/snapshots",
				Mode:     "copy",
			},
		},
	}

	for _, tc := range protectedCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := cli.FSCopyAcross(t.Context(), tc.params)
			if !client.IsRPCErrorCode(err, protocol.ErrCodeFSProtected) {
				t.Fatalf("got err=%v, want RPC code %d (ErrCodeFSProtected)", err, protocol.ErrCodeFSProtected)
			}
		})
	}

	// Replace dstDir/doc.txt: replaced file must land in dstDir/.agent/trash,
	// appear in fs/trashList, and be restorable via fs/restore.
	res, err := cli.FSCopyAcross(t.Context(), protocol.FSCopyAcrossParams{
		SrcRef:         protocol.FSRef{Root: srcDir},
		SrcPaths:       []string{"doc.txt"},
		DstRef:         protocol.FSRef{Root: dstDir},
		Mode:           "copy",
		ConflictPolicy: "replace",
	})
	if err != nil {
		t.Fatalf("FSCopyAcross(replace): %v", err)
	}
	if len(res.ReplacedItems) != 1 || res.ReplacedItems[0].TrashID == "" {
		t.Fatalf("expected 1 ReplacedItem with TrashID, got %+v", res.ReplacedItems)
	}
	trashID := res.ReplacedItems[0].TrashID

	if _, err := os.Stat(filepath.Join(dstDir, ".agent", "trash", trashID)); err != nil {
		t.Fatalf("expected trashed item under %s/.agent/trash/%s: %v", dstDir, trashID, err)
	}
	if _, err := os.Stat(filepath.Join(dstDir, ".sagittarius", "trash")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("did not expect default .sagittarius/trash when projectDir=.agent, err=%v", err)
	}

	listRes, err := cli.FSTrashList(t.Context(), protocol.FSTrashListParams{
		Ref: protocol.FSRef{Root: dstDir},
	})
	if err != nil {
		t.Fatalf("FSTrashList: %v", err)
	}
	foundInList := false
	for _, item := range listRes.Items {
		if item.TrashID == trashID && item.Path == "doc.txt" {
			foundInList = true
			break
		}
	}
	if !foundInList {
		t.Fatalf("trashID %q not visible in fs/trashList: %+v", trashID, listRes.Items)
	}

	restoreRes, err := cli.FSRestore(t.Context(), protocol.FSRestoreParams{
		Ref:       protocol.FSRef{Root: dstDir},
		TrashIDs:  []string{trashID},
		Overwrite: true,
	})
	if err != nil {
		t.Fatalf("FSRestore: %v", err)
	}
	if len(restoreRes.Conflicts) != 0 || len(restoreRes.Restored) != 1 {
		t.Fatalf("FSRestore unexpected result: %+v", restoreRes)
	}
	restored, err := os.ReadFile(filepath.Join(dstDir, "doc.txt"))
	if err != nil || string(restored) != "original-v1" {
		t.Fatalf("doc.txt after fs/restore = (%q, %v), want original-v1", restored, err)
	}
}
