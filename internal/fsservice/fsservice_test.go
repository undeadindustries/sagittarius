package fsservice

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

func assertRPCCode(t *testing.T, err error, wantCode int) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected RPC error %d, got nil", wantCode)
	}
	rpc, ok := errors.AsType[*jsonrpc.RPCError](err)
	if !ok {
		t.Fatalf("expected *jsonrpc.RPCError, got %T (%v)", err, err)
	}
	if rpc.Code != wantCode {
		t.Fatalf("RPC code = %d (%s), want %d", rpc.Code, rpc.Message, wantCode)
	}
}

func TestBackendsConformanceAndConfinement(t *testing.T) {
	t.Parallel()

	factories := []struct {
		name string
		open func(t *testing.T, root string) Backend
	}{
		{
			name: "LocalBackend",
			open: func(t *testing.T, root string) Backend {
				b, err := OpenLocal(root, nil)
				if err != nil {
					t.Fatalf("OpenLocal: %v", err)
				}
				t.Cleanup(func() { _ = b.Close() })
				return b
			},
		},
		{
			name: "HostBackend",
			open: func(t *testing.T, root string) Backend {
				b, err := OpenHost(context.Background(), root, tools.LocalHost{}, nil)
				if err != nil {
					t.Fatalf("OpenHost: %v", err)
				}
				t.Cleanup(func() { _ = b.Close() })
				return b
			},
		},
	}

	for _, fac := range factories {
		t.Run(fac.name, func(t *testing.T) {
			t.Parallel()
			parent := t.TempDir()
			outsideSecret := filepath.Join(parent, "secret.txt")
			if err := os.WriteFile(outsideSecret, []byte("outside-secret"), 0o600); err != nil {
				t.Fatal(err)
			}
			outsideDir := filepath.Join(parent, "outside-dir")
			if err := os.MkdirAll(outsideDir, 0o755); err != nil {
				t.Fatal(err)
			}

			root := filepath.Join(parent, "workspace")
			for _, dir := range []string{
				filepath.Join(root, "dir10"),
				filepath.Join(root, "dir2"),
				filepath.Join(root, ".sagittarius", "trash", "id1"),
				filepath.Join(root, ".sagittarius", "snapshots"),
			} {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
			}

			mustWrite := func(rel string, data []byte) {
				abs := filepath.Join(root, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(abs, data, 0o644); err != nil {
					t.Fatal(err)
				}
			}

			mustWrite("file10.go", []byte("package p\n"))
			mustWrite("file2.go", []byte("package p // 🚀 emoji\n"))
			mustWrite("crlf_bom.txt", append([]byte{0xEF, 0xBB, 0xBF}, []byte("a\r\nb\r\n")...))
			mustWrite("binary.bin", []byte{0x89, 'P', 'N', 'G', 0x00, 0x01})
			mustWrite("latin1.txt", []byte{0xff, 0xfe, 'a', 'b'})
			mustWrite(".sag-tmp-abc123", []byte("temp"))
			mustWrite(".sagittarius/settings.json", []byte("{}\n"))
			mustWrite(".sagittarius/trash/id1/payload", []byte("deleted"))

			if runtime.GOOS != "windows" {
				if err := os.Symlink(outsideSecret, filepath.Join(root, "escape_file_link")); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(outsideDir, filepath.Join(root, "escape_dir_link")); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("file2.go", filepath.Join(root, "inside_file_link")); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("nonexistent_target", filepath.Join(root, "broken_link")); err != nil {
					t.Fatal(err)
				}
			}

			b := fac.open(t, root)
			ctx := context.Background()
			ref := protocol.FSRef{Root: root}

			t.Run("confinement escape rejections", func(t *testing.T) {
				escapes := []struct {
					path string
					code int
				}{
					{"../secret.txt", protocol.ErrCodePermissionDenied},
					{"dir2/../../secret.txt", protocol.ErrCodePermissionDenied},
					{`..\secret.txt`, protocol.ErrCodePermissionDenied},
					{"/etc/passwd", protocol.ErrCodePermissionDenied},
					{"~/secret.txt", protocol.ErrCodePermissionDenied},
					{"C:/Windows/System32", protocol.ErrCodePermissionDenied},
					{"bad\x00file.txt", jsonrpc.ErrInvalidParams},
					{"bad\nfile.txt", jsonrpc.ErrInvalidParams},
					{".sagittarius/trash", protocol.ErrCodeFSProtected},
					{".sagittarius/trash/id1/payload", protocol.ErrCodeFSProtected},
					{".sagittarius/snapshots/s1.jsonl", protocol.ErrCodeFSProtected},
					{".sag-tmp-abc123", protocol.ErrCodeFSProtected},
				}
				for _, tc := range escapes {
					_, rErr := b.Read(ctx, protocol.FSReadParams{Ref: ref, Path: tc.path})
					assertRPCCode(t, rErr, tc.code)
					_, lErr := b.List(ctx, protocol.FSListParams{Ref: ref, Path: tc.path})
					assertRPCCode(t, lErr, tc.code)
					_, sErr := b.Stat(ctx, protocol.FSStatParams{Ref: ref, Path: tc.path})
					assertRPCCode(t, sErr, tc.code)
				}
			})

			if runtime.GOOS != "windows" {
				t.Run("symlink confinement", func(t *testing.T) {
					st, err := b.Stat(ctx, protocol.FSStatParams{Ref: ref, Path: "escape_file_link"})
					if err != nil {
						t.Fatalf("Stat escape_file_link: %v", err)
					}
					if st.Entry.Kind != "symlink" || st.Entry.Target != "outside" {
						t.Fatalf("escape_file_link entry = %+v, want symlink/outside", st.Entry)
					}
					_, err = b.Read(ctx, protocol.FSReadParams{Ref: ref, Path: "escape_file_link"})
					assertRPCCode(t, err, protocol.ErrCodePermissionDenied)

					_, err = b.List(ctx, protocol.FSListParams{Ref: ref, Path: "escape_dir_link"})
					assertRPCCode(t, err, protocol.ErrCodePermissionDenied)

					inLink, err := b.Stat(ctx, protocol.FSStatParams{Ref: ref, Path: "inside_file_link", IncludeHash: true})
					if err != nil {
						t.Fatalf("Stat inside_file_link: %v", err)
					}
					if inLink.Entry.Kind != "symlink" || inLink.Entry.Target != "file" || inLink.Hash == "" {
						t.Fatalf("inside_file_link = %+v, want symlink/file with hash", inLink)
					}

					broken, err := b.Stat(ctx, protocol.FSStatParams{Ref: ref, Path: "broken_link"})
					if err != nil {
						t.Fatalf("Stat broken_link: %v", err)
					}
					if broken.Entry.Kind != "symlink" || broken.Entry.Target != "broken" {
						t.Fatalf("broken_link = %+v, want symlink/broken", broken.Entry)
					}
				})
			}

			t.Run("list natural ordering, paging, and internal hiding", func(t *testing.T) {
				res, err := b.List(ctx, protocol.FSListParams{Ref: ref})
				if err != nil {
					t.Fatalf("List root: %v", err)
				}
				var names []string
				for _, e := range res.Entries {
					names = append(names, e.Name)
					if e.Name == ".sag-tmp-abc123" {
						t.Fatal("temp file leaked in root listing")
					}
				}
				// Folders come first in natural order: .sagittarius, dir2, dir10, then files.
				if len(names) < 3 || names[0] != ".sagittarius" || names[1] != "dir2" || names[2] != "dir10" {
					t.Fatalf("unexpected folder order: %v", names)
				}
				idx2 := slices.Index(names, "file2.go")
				idx10 := slices.Index(names, "file10.go")
				if idx2 < 0 || idx10 < 0 || idx2 >= idx10 {
					t.Fatalf("expected file2.go before file10.go in %v", names)
				}

				paged, err := b.List(ctx, protocol.FSListParams{Ref: ref, Offset: 1, Limit: 2})
				if err != nil {
					t.Fatalf("List paged: %v", err)
				}
				if len(paged.Entries) != 2 || !paged.Truncated || paged.Total != res.Total {
					t.Fatalf("paged = %+v, want 2 entries, truncated=true, total=%d", paged, res.Total)
				}

				sagList, err := b.List(ctx, protocol.FSListParams{Ref: ref, Path: ".sagittarius"})
				if err != nil {
					t.Fatalf("List .sagittarius: %v", err)
				}
				if len(sagList.Entries) != 1 || sagList.Entries[0].Name != "settings.json" {
					t.Fatalf(".sagittarius entries = %+v, want only settings.json (trash & snapshots hidden)", sagList.Entries)
				}
			})

			t.Run("read utf8, bom+crlf, binary, non-utf8, and split-rune truncation", func(t *testing.T) {
				bomRes, err := b.Read(ctx, protocol.FSReadParams{Ref: ref, Path: "crlf_bom.txt"})
				if err != nil {
					t.Fatalf("Read crlf_bom.txt: %v", err)
				}
				if !bomRes.BOM || bomRes.EOL != "crlf" || bomRes.Text != "a\r\nb\r\n" || bomRes.Hash == "" {
					t.Fatalf("crlf_bom = %+v", bomRes)
				}
				statHash, err := b.Stat(ctx, protocol.FSStatParams{Ref: ref, Path: "crlf_bom.txt", IncludeHash: true})
				if err != nil {
					t.Fatal(err)
				}
				if statHash.Hash != bomRes.Hash {
					t.Fatalf("Stat hash %q != Read hash %q", statHash.Hash, bomRes.Hash)
				}

				binRes, err := b.Read(ctx, protocol.FSReadParams{Ref: ref, Path: "binary.bin"})
				if err != nil {
					t.Fatal(err)
				}
				if !binRes.Binary || binRes.Encoding != "binary" || !bytes.Equal(binRes.Data, []byte{0x89, 'P', 'N', 'G', 0x00, 0x01}) {
					t.Fatalf("binary = %+v", binRes)
				}

				nonUTF, err := b.Read(ctx, protocol.FSReadParams{Ref: ref, Path: "latin1.txt"})
				if err != nil {
					t.Fatal(err)
				}
				if nonUTF.Binary || nonUTF.Encoding != "non-utf8" {
					t.Fatalf("latin1 = %+v, want non-utf8", nonUTF)
				}

				// Cut "package p // 🚀 emoji\n" mid-way through 4-byte 🚀 (offset 13..16).
				truncRes, err := b.Read(ctx, protocol.FSReadParams{Ref: ref, Path: "file2.go", Length: 15})
				if err != nil {
					t.Fatal(err)
				}
				if !truncRes.Truncated || truncRes.Encoding != "utf-8" || truncRes.Text != "package p // " {
					t.Fatalf("split-rune truncated read = %+v", truncRes)
				}
			})

			t.Run("statBatch existing and missing", func(t *testing.T) {
				sb, err := b.StatBatch(ctx, protocol.FSStatBatchParams{
					Ref:   ref,
					Paths: []string{"file2.go", "missing.go", "dir2"},
				})
				if err != nil {
					t.Fatalf("StatBatch: %v", err)
				}
				if sb.Entries["file2.go"].Kind != "file" || sb.Entries["dir2"].Kind != "dir" {
					t.Fatalf("StatBatch entries = %+v", sb.Entries)
				}
				if !slices.Equal(sb.Missing, []string{"missing.go"}) {
					t.Fatalf("StatBatch missing = %v, want [missing.go]", sb.Missing)
				}
				_, escErr := b.StatBatch(ctx, protocol.FSStatBatchParams{
					Ref:   ref,
					Paths: []string{"file2.go", "../secret.txt"},
				})
				assertRPCCode(t, escErr, protocol.ErrCodePermissionDenied)
			})

			t.Run("index walk fallback in non-git dir", func(t *testing.T) {
				idx, err := b.Index(ctx)
				if err != nil {
					t.Fatalf("Index: %v", err)
				}
				if idx.Source != "walk" {
					t.Fatalf("Index source = %q, want walk", idx.Source)
				}
				if !slices.Contains(idx.Paths, "file2.go") || slices.Contains(idx.Paths, ".sagittarius/trash/id1/payload") {
					t.Fatalf("Index paths = %v", idx.Paths)
				}
				gs, err := b.GitStatus(ctx)
				if err != nil {
					t.Fatalf("GitStatus non-repo: %v", err)
				}
				if gs.IsRepo {
					t.Fatal("expected IsRepo=false outside git repo")
				}
			})
		})
	}
}

func TestGitIndexAndStatusIntegration(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	t.Parallel()
	repo := t.TempDir()

	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	runGit("init", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte(".venv/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, ".venv"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".venv", "pyvenv.cfg"), []byte("home=/usr"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "old.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "mod.go"), []byte("package main\n// v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".gitignore", "old.go", "mod.go")
	runGit("commit", "-m", "init")
	runGit("mv", "old.go", "renamed.go")
	if err := os.WriteFile(filepath.Join(repo, "mod.go"), []byte("package main\n// v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "untracked.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	b, err := OpenLocal(repo, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()

	idx, err := b.Index(context.Background())
	if err != nil {
		t.Fatalf("Index: %v", err)
	}
	if idx.Source != "git" {
		t.Fatalf("Source = %q, want git", idx.Source)
	}
	if slices.Contains(idx.Paths, ".venv/pyvenv.cfg") {
		t.Fatalf("ignored .venv leaked into git index: %v", idx.Paths)
	}
	if !slices.Contains(idx.Paths, "renamed.go") || !slices.Contains(idx.Paths, "untracked.go") {
		t.Fatalf("expected renamed.go and untracked.go in %v", idx.Paths)
	}

	gs, err := b.GitStatus(context.Background())
	if err != nil {
		t.Fatalf("GitStatus: %v", err)
	}
	if !gs.IsRepo || gs.Branch != "main" {
		t.Fatalf("GitStatus = %+v, want IsRepo=true Branch=main", gs)
	}
	byPath := make(map[string]protocol.FSGitStatusEntry, len(gs.Entries))
	for _, e := range gs.Entries {
		byPath[e.Path] = e
	}
	if byPath["renamed.go"].XY != "R." {
		t.Fatalf("renamed.go = %+v, want R.", byPath["renamed.go"])
	}
	if byPath["mod.go"].XY != ".M" {
		t.Fatalf("mod.go = %+v, want .M", byPath["mod.go"])
	}
	if byPath["untracked.go"].XY != "??" {
		t.Fatalf("untracked.go = %+v, want ??", byPath["untracked.go"])
	}
	if !byPath[".venv"].Ignored {
		t.Fatalf(".venv = %+v, want Ignored=true", byPath[".venv"])
	}
}

type blockingHost struct {
	tools.LocalHost
	win     bool
	blockCh chan struct{}
}

func (h *blockingHost) Info(ctx context.Context) (tools.HostInfo, error) {
	info, err := h.LocalHost.Info(ctx)
	if h.win {
		info.OS = "windows"
	}
	return info, err
}

func (h *blockingHost) ReadDir(p string) ([]os.DirEntry, error) {
	if h.blockCh != nil {
		<-h.blockCh
	}
	return h.LocalHost.ReadDir(p)
}

func TestWindowsRulesAndContextCancellation(t *testing.T) {
	t.Parallel()
	root := t.TempDir()

	// Windows host validation rejects reserved device names and ADS even on Unix daemon.
	for _, bad := range []string{"CON", "nul.txt", "sub/COM1.log", "notes.txt:ads"} {
		if _, err := CleanRelPath(bad, false, true); err == nil {
			t.Fatalf("expected Windows CleanRelPath to reject %q", bad)
		}
	}

	blockCh := make(chan struct{})
	defer close(blockCh)
	bh := &blockingHost{blockCh: blockCh}
	hb, err := OpenHost(context.Background(), root, bh, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, err = hb.List(ctx, protocol.FSListParams{Ref: protocol.FSRef{Root: root}})
	if err == nil {
		t.Fatal("expected deadline exceeded error on hung Host.ReadDir")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("List took %v instead of cancelling promptly", elapsed)
	}
}
