package fsservice_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/fsservice"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

func TestStagedUploadParityAndRawReadAcrossLocalAndProxyHost(t *testing.T) {
	t.Parallel()

	openLocal := func(t *testing.T, root string) fsservice.Backend {
		t.Helper()
		b, err := fsservice.OpenLocal(root, nil)
		if err != nil {
			t.Fatalf("OpenLocal: %v", err)
		}
		t.Cleanup(func() { _ = b.Close() })
		return b
	}

	for _, tc := range []struct {
		name string
		open func(t *testing.T, root string) fsservice.Backend
	}{
		{name: "local", open: openLocal},
		{name: "proxy_host", open: openProxyHostBackend},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			root := t.TempDir()
			ref := protocol.FSRef{Root: root}
			b := tc.open(t, root)

			// 1. Multi-chunk staged upload + commit (including >1 MiB across ToolHost chunk split).
			part1 := bytes.Repeat([]byte("A"), 700*1024)
			part2 := bytes.Repeat([]byte("B"), 700*1024)
			part3 := []byte{0xEF, 0xBB, 0xBF, 0xF0, 0x9F, 0x9A, 0x80, '\r', '\n', 0x00, 0xFF}
			want := slicesConcat(part1, part2, part3)

			up, err := b.BeginUpload(ctx, protocol.FSWriteBeginParams{
				Ref:       ref,
				Path:      "uploads/bundle.bin",
				Mode:      0o755,
				Overwrite: false,
			})
			if err != nil {
				t.Fatalf("BeginUpload: %v", err)
			}
			if err := up.WriteChunk(ctx, 0, part1); err != nil {
				t.Fatalf("WriteChunk(part1): %v", err)
			}
			// Out-of-order offset must be rejected without corrupting stream.
			if badErr := up.WriteChunk(ctx, 999, []byte("bad")); badErr == nil {
				t.Fatal("WriteChunk with wrong offset succeeded, want error")
			}
			if err := up.WriteChunk(ctx, int64(len(part1)), part2); err != nil {
				t.Fatalf("WriteChunk(part2): %v", err)
			}
			if err := up.WriteChunk(ctx, int64(len(part1)+len(part2)), part3); err != nil {
				t.Fatalf("WriteChunk(part3): %v", err)
			}
			commitRes, err := up.Commit(ctx)
			if err != nil {
				t.Fatalf("Commit: %v", err)
			}
			if commitRes.Entry.Size != int64(len(want)) {
				t.Fatalf("committed size = %d, want %d", commitRes.Entry.Size, len(want))
			}

			// 2. Overwrite=false on existing target fails with ErrCodeFSConflict (-32016).
			_, conflictErr := b.BeginUpload(ctx, protocol.FSWriteBeginParams{
				Ref:       ref,
				Path:      "uploads/bundle.bin",
				Overwrite: false,
			})
			var rpcErr *jsonrpc.RPCError
			if !errors.As(conflictErr, &rpcErr) || rpcErr.Code != protocol.ErrCodeFSConflict {
				t.Fatalf("BeginUpload(Overwrite=false) err = %v, want ErrCodeFSConflict", conflictErr)
			}

			// 3. Abort removes staged temp file cleanly without modifying existing file.
			aborted, err := b.BeginUpload(ctx, protocol.FSWriteBeginParams{
				Ref:       ref,
				Path:      "uploads/bundle.bin",
				Overwrite: true,
			})
			if err != nil {
				t.Fatalf("BeginUpload(Overwrite=true): %v", err)
			}
			if err := aborted.WriteChunk(ctx, 0, []byte("partial")); err != nil {
				t.Fatalf("WriteChunk(partial): %v", err)
			}
			if err := aborted.Abort(ctx); err != nil {
				t.Fatalf("Abort: %v", err)
			}
			entries, err := os.ReadDir(filepath.Join(root, "uploads"))
			if err != nil {
				t.Fatalf("ReadDir(uploads): %v", err)
			}
			if len(entries) != 1 || entries[0].Name() != "bundle.bin" {
				t.Fatalf("leftover temp files after Abort: %v", entries)
			}

			// 4. Raw FSRead returns exact bytes across arbitrary chunk boundaries (including BOM + UTF-8 emoji).
			utf8Path := filepath.Join(root, "uploads", "bom_emoji.txt")
			utf8Bytes := []byte("\xEF\xBB\xBFhello 🚀 world\r\n")
			if err := os.WriteFile(utf8Path, utf8Bytes, 0o644); err != nil {
				t.Fatalf("WriteFile(bom_emoji): %v", err)
			}
			var reassembled []byte
			var off int64
			for {
				rRes, rErr := b.Read(ctx, protocol.FSReadParams{
					Ref:    ref,
					Path:   "uploads/bom_emoji.txt",
					Offset: off,
					Length: 7, // intentionally splits BOM/emoji boundaries!
					Raw:    true,
				})
				if rErr != nil {
					t.Fatalf("Read(Raw=true, off=%d): %v", off, rErr)
				}
				reassembled = append(reassembled, rRes.Data...)
				off += int64(len(rRes.Data))
				if !rRes.Truncated || len(rRes.Data) == 0 {
					break
				}
			}
			if !bytes.Equal(reassembled, utf8Bytes) {
				t.Fatalf("Raw Read reassembled %x, want exact %x", reassembled, utf8Bytes)
			}
		})
	}
}

func slicesConcat(chunks ...[]byte) []byte {
	var out []byte
	for _, c := range chunks {
		out = append(out, c...)
	}
	return out
}
