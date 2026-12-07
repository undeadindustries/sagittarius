package fsservice_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/fsservice"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

func TestWriteEOLBOMRoundTripAndOptimisticConcurrency(t *testing.T) {
	t.Parallel()

	factories := []struct {
		name string
		open func(t *testing.T, root string) fsservice.Backend
	}{
		{
			name: "local_os_root",
			open: func(t *testing.T, root string) fsservice.Backend {
				b, err := fsservice.OpenLocal(root, nil)
				if err != nil {
					t.Fatalf("OpenLocal: %v", err)
				}
				t.Cleanup(func() { _ = b.Close() })
				return b
			},
		},
		{
			name: "remote_toolhost_proxy",
			open: openProxyHostBackend,
		},
	}

	cases := []struct {
		name string
		raw  []byte
	}{
		{"lf_with_trailing_newline", []byte("line1\nline2\n")},
		{"lf_without_trailing_newline", []byte("line1\nline2")},
		{"crlf_with_trailing_newline", []byte("alpha\r\nbeta\r\n")},
		{"crlf_without_trailing_newline", []byte("alpha\r\nbeta")},
		{"utf8_bom_plus_lf", append([]byte{0xEF, 0xBB, 0xBF}, []byte("hello\nworld\n")...)},
		{"utf8_bom_plus_crlf_no_trailing_nl", append([]byte{0xEF, 0xBB, 0xBF}, []byte("hello\r\nworld")...)},
	}

	for _, fac := range factories {
		t.Run(fac.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			root := t.TempDir()
			b := fac.open(t, root)
			ref := protocol.FSRef{Root: root}

			for _, tc := range cases {
				rel := "roundtrip/" + tc.name + ".txt"
				abs := filepath.Join(root, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(abs, tc.raw, 0o644); err != nil {
					t.Fatal(err)
				}

				readRes, err := b.Read(ctx, protocol.FSReadParams{Ref: ref, Path: rel})
				if err != nil {
					t.Fatalf("%s Read: %v", tc.name, err)
				}
				// Write back unmodified decoded fields -> bytes on disk MUST be bit-for-bit identical!
				writeRes, err := b.Write(ctx, protocol.FSWriteParams{
					Ref:    ref,
					Path:   rel,
					Text:   readRes.Text,
					EOL:    readRes.EOL,
					BOM:    readRes.BOM,
					IfHash: readRes.Hash,
				})
				if err != nil {
					t.Fatalf("%s Write: %v", tc.name, err)
				}
				gotBytes, err := os.ReadFile(abs)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(gotBytes, tc.raw) {
					t.Fatalf("%s byte drift:\ngot:  %q\nwant: %q", tc.name, gotBytes, tc.raw)
				}
				if writeRes.Hash != readRes.Hash {
					t.Fatalf("%s hash changed on round-trip: %q vs %q", tc.name, writeRes.Hash, readRes.Hash)
				}
			}

			// Optimistic concurrency (ifHash) conflict when disk changes underneath.
			conflictPath := "conflict.go"
			absConflict := filepath.Join(root, conflictPath)
			if err := os.WriteFile(absConflict, []byte("v1\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			r1, err := b.Read(ctx, protocol.FSReadParams{Ref: ref, Path: conflictPath})
			if err != nil {
				t.Fatal(err)
			}
			// Simulate external edit (for example agent write_file).
			if err := os.WriteFile(absConflict, []byte("v2-from-agent\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			_, err = b.Write(ctx, protocol.FSWriteParams{
				Ref:    ref,
				Path:   conflictPath,
				Text:   "v2-from-user\n",
				EOL:    "lf",
				IfHash: r1.Hash,
			})
			assertRPCErrorCode(t, err, protocol.ErrCodeFSConflict)

			// Verify disk still holds agent's v2!
			afterConflict, _ := os.ReadFile(absConflict)
			if string(afterConflict) != "v2-from-agent\n" {
				t.Fatalf("conflict write clobbered file: %q", string(afterConflict))
			}

			// Force overwrite (empty IfHash) succeeds and preserves executable mode on POSIX.
			if _, err := b.Write(ctx, protocol.FSWriteParams{
				Ref:  ref,
				Path: conflictPath,
				Text: "v3-forced\n",
				EOL:  "lf",
			}); err != nil {
				t.Fatalf("forced Write: %v", err)
			}
			if runtime.GOOS != "windows" {
				fi, sErr := os.Stat(absConflict)
				if sErr != nil || fi.Mode().Perm() != 0o755 {
					t.Fatalf("expected mode 0755 preserved, got %v (err=%v)", fi.Mode().Perm(), sErr)
				}
			}
		})
	}
}
