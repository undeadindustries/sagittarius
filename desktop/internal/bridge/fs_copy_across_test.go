package bridge

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

type multiFSWorkspace struct {
	files       map[string][]byte
	dirs        map[string]bool
	symlinks    map[string]string
	trashed     map[string]string
	trashedData map[string][]byte
	trashedDirs map[string]map[string][]byte
}

func newMultiFSWorkspace() *multiFSWorkspace {
	return &multiFSWorkspace{
		files:       make(map[string][]byte),
		dirs:        map[string]bool{"": true},
		symlinks:    make(map[string]string),
		trashed:     make(map[string]string),
		trashedData: make(map[string][]byte),
		trashedDirs: make(map[string]map[string][]byte),
	}
}

type multiFSUpload struct {
	wsKey string
	path  string
	buf   bytes.Buffer
}

// inMemMultiFSDaemon simulates multiple local/remote workspaces over net.Pipe
// for cross-workspace FsCopyAcross tests.
type inMemMultiFSDaemon struct {
	mu                sync.Mutex
	workspaces        map[string]*multiFSWorkspace
	uploads           map[string]*multiFSUpload
	abortedIDs        []string
	seq               int
	chunkGateCh       chan struct{}
	corruptHash       map[string]string // "wsKey|relPath" -> bogus hash override for cut mismatch tests
	failWritePath     map[string]bool   // "wsKey|relPath" -> force FSWriteBegin failure
	maxHashBytes      int               // mirrors fsservice hash cap; defaults to protocol.MaxFSReadChunkBytes
	copyAcrossCalls   int
	writeBeginCalls   int
	copyAcrossHandler func(ctx context.Context, in protocol.FSCopyAcrossParams) (*protocol.FSCopyAcrossResult, error)
}

func multiWSKey(ref protocol.FSRef) string {
	return strings.TrimSpace(ref.HostID) + "\x00" + cleanWorkspaceRoot(ref.Root)
}

func newInMemMultiFSDaemon(t *testing.T) (*inMemMultiFSDaemon, *client.Client) {
	t.Helper()
	ctx := t.Context()

	d := &inMemMultiFSDaemon{
		workspaces:    make(map[string]*multiFSWorkspace),
		uploads:       make(map[string]*multiFSUpload),
		corruptHash:   make(map[string]string),
		failWritePath: make(map[string]bool),
	}

	getWSLocked := func(ref protocol.FSRef) *multiFSWorkspace {
		k := multiWSKey(ref)
		ws := d.workspaces[k]
		if ws == nil {
			ws = newMultiFSWorkspace()
			d.workspaces[k] = ws
		}
		return ws
	}

	statLocked := func(ws *multiFSWorkspace, ref protocol.FSRef, rel string, includeHash bool) (protocol.FSEntry, string, bool) {
		base := filepath.Base(filepath.FromSlash(rel))
		if rel == "" {
			base = filepath.Base(ref.Root)
		}
		if target, ok := ws.symlinks[rel]; ok {
			return protocol.FSEntry{
				Name:       base,
				Path:       rel,
				Kind:       "symlink",
				Target:     "outside",
				LinkTarget: target,
			}, "", true
		}
		if ws.dirs[rel] {
			return protocol.FSEntry{Name: base, Path: rel, Kind: "dir"}, "", true
		}
		if data, ok := ws.files[rel]; ok {
			var h string
			if includeHash {
				if override, has := d.corruptHash[multiWSKey(ref)+"|"+rel]; has {
					h = override
				} else {
					capBytes := d.maxHashBytes
					if capBytes <= 0 {
						capBytes = protocol.MaxFSReadChunkBytes
					}
					if len(data) <= capBytes {
						sum := sha256.Sum256(data)
						h = hex.EncodeToString(sum[:])
					}
				}
			}
			return protocol.FSEntry{
				Name: base,
				Path: rel,
				Kind: "file",
				Size: int64(len(data)),
				Mode: 0o644,
			}, h, true
		}
		return protocol.FSEntry{}, "", false
	}

	c1, c2 := net.Pipe()
	srv := jsonrpc.New(c1, jsonrpc.WithMaxFrameBytes(protocol.MaxFrameBytes))

	srv.Handle(protocol.MethodFSStat, func(_ context.Context, raw json.RawMessage) (any, error) {
		var in protocol.FSStatParams
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, err
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		ws := getWSLocked(in.Ref)
		e, h, ok := statLocked(ws, in.Ref, in.Path, in.IncludeHash)
		if !ok {
			return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "not found: " + in.Path}
		}
		return protocol.FSStatResult{
			Entry:   e,
			AbsPath: filepath.Join(in.Ref.Root, filepath.FromSlash(in.Path)),
			Hash:    h,
		}, nil
	})

	srv.Handle(protocol.MethodFSStatBatch, func(_ context.Context, raw json.RawMessage) (any, error) {
		var in protocol.FSStatBatchParams
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, err
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		ws := getWSLocked(in.Ref)
		out := protocol.FSStatBatchResult{Entries: make(map[string]protocol.FSEntry)}
		for _, p := range in.Paths {
			if e, _, ok := statLocked(ws, in.Ref, p, false); ok {
				out.Entries[p] = e
			} else {
				out.Missing = append(out.Missing, p)
			}
		}
		return out, nil
	})

	srv.Handle(protocol.MethodFSList, func(_ context.Context, raw json.RawMessage) (any, error) {
		var in protocol.FSListParams
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, err
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		ws := getWSLocked(in.Ref)
		prefix := strings.Trim(in.Path, "/")
		var entries []protocol.FSEntry
		seen := make(map[string]bool)
		addDirect := func(p string) {
			if p == "" {
				return
			}
			var parent, base string
			if idx := strings.LastIndexByte(p, '/'); idx >= 0 {
				parent, base = p[:idx], p[idx+1:]
			} else {
				parent, base = "", p
			}
			if parent != prefix || seen[base] {
				return
			}
			seen[base] = true
			if e, _, ok := statLocked(ws, in.Ref, p, false); ok {
				entries = append(entries, e)
			}
		}
		for p := range ws.dirs {
			addDirect(p)
		}
		for p := range ws.files {
			addDirect(p)
		}
		for p := range ws.symlinks {
			addDirect(p)
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })
		return protocol.FSListResult{Path: prefix, Entries: entries, Total: len(entries)}, nil
	})

	srv.Handle(protocol.MethodFSRead, func(_ context.Context, raw json.RawMessage) (any, error) {
		var in protocol.FSReadParams
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, err
		}
		d.mu.Lock()
		ws := getWSLocked(in.Ref)
		data, ok := ws.files[in.Path]
		d.mu.Unlock()
		if !ok {
			return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "file not found: " + in.Path}
		}
		maxLen := in.Length
		if maxLen <= 0 || maxLen > protocol.MaxFSReadChunkBytes {
			maxLen = protocol.MaxFSReadChunkBytes
		}
		var slice []byte
		if in.Offset < int64(len(data)) {
			end := min(int(in.Offset)+maxLen, len(data))
			slice = append([]byte(nil), data[in.Offset:end]...)
		}
		trunc := int(in.Offset)+len(slice) < len(data)
		return protocol.FSReadResult{
			Path:      in.Path,
			Data:      slice,
			Encoding:  "raw",
			Size:      int64(len(data)),
			Truncated: trunc,
		}, nil
	})

	srv.Handle(protocol.MethodFSCreate, func(_ context.Context, raw json.RawMessage) (any, error) {
		var in protocol.FSCreateParams
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, err
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		ws := getWSLocked(in.Ref)
		if in.Kind == "dir" {
			ws.dirs[in.Path] = true
		} else {
			ws.files[in.Path] = nil
		}
		e, _, _ := statLocked(ws, in.Ref, in.Path, false)
		return protocol.FSCreateResult{Entry: e}, nil
	})

	srv.Handle(protocol.MethodFSTrash, func(_ context.Context, raw json.RawMessage) (any, error) {
		var in protocol.FSTrashParams
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, err
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		ws := getWSLocked(in.Ref)
		var items []protocol.FSTrashedItem
		for _, p := range in.Paths {
			if in.Permanent {
				for k := range ws.files {
					if k == p || strings.HasPrefix(k, p+"/") {
						delete(ws.files, k)
					}
				}
				for k := range ws.dirs {
					if k == p || strings.HasPrefix(k, p+"/") {
						delete(ws.dirs, k)
					}
				}
				items = append(items, protocol.FSTrashedItem{Path: p, Kind: "file"})
				continue
			}
			d.seq++
			tid := fmt.Sprintf("trash-%d", d.seq)
			ws.trashed[tid] = p
			if b, ok := ws.files[p]; ok {
				ws.trashedData[tid] = append([]byte(nil), b...)
				delete(ws.files, p)
			} else if ws.dirs[p] {
				sub := make(map[string][]byte)
				for k, v := range ws.files {
					if strings.HasPrefix(k, p+"/") {
						sub[k] = append([]byte(nil), v...)
						delete(ws.files, k)
					}
				}
				for k := range ws.dirs {
					if k == p || strings.HasPrefix(k, p+"/") {
						delete(ws.dirs, k)
					}
				}
				ws.trashedDirs[tid] = sub
			}
			items = append(items, protocol.FSTrashedItem{TrashID: tid, Path: p, Kind: "file"})
		}
		return protocol.FSTrashResult{Items: items}, nil
	})

	srv.Handle(protocol.MethodFSRestore, func(_ context.Context, raw json.RawMessage) (any, error) {
		var in protocol.FSRestoreParams
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, err
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		ws := getWSLocked(in.Ref)
		var out protocol.FSRestoreResult
		for _, tid := range in.TrashIDs {
			orig, ok := ws.trashed[tid]
			if !ok {
				continue
			}
			if data, hasData := ws.trashedData[tid]; hasData {
				ws.files[orig] = append([]byte(nil), data...)
				delete(ws.trashedData, tid)
			} else if sub, hasDir := ws.trashedDirs[tid]; hasDir {
				ws.dirs[orig] = true
				for k, v := range sub {
					ws.files[k] = append([]byte(nil), v...)
				}
				delete(ws.trashedDirs, tid)
			}
			delete(ws.trashed, tid)
			out.Restored = append(out.Restored, protocol.FSRestoredItem{TrashID: tid, Path: orig})
		}
		return out, nil
	})

	srv.Handle(protocol.MethodFSWriteBegin, func(_ context.Context, raw json.RawMessage) (any, error) {
		var in protocol.FSWriteBeginParams
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, err
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		d.writeBeginCalls++
		ws := getWSLocked(in.Ref)
		if d.failWritePath[multiWSKey(in.Ref)+"|"+in.Path] {
			return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInternal, Message: "injected write failure: " + in.Path}
		}
		if !in.Overwrite {
			if _, exists := ws.files[in.Path]; exists {
				return nil, &jsonrpc.RPCError{Code: protocol.ErrCodeFSConflict, Message: "exists: " + in.Path}
			}
		}
		d.seq++
		uid := fmt.Sprintf("up-%d", d.seq)
		d.uploads[uid] = &multiFSUpload{wsKey: multiWSKey(in.Ref), path: in.Path}
		return protocol.FSWriteBeginResult{UploadID: uid}, nil
	})

	srv.Handle(protocol.MethodFSWriteChunk, func(callCtx context.Context, raw json.RawMessage) (any, error) {
		var in protocol.FSWriteChunkParams
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, err
		}
		d.mu.Lock()
		gate := d.chunkGateCh
		up := d.uploads[in.UploadID]
		d.mu.Unlock()
		if gate != nil {
			select {
			case <-gate:
			case <-callCtx.Done():
				return nil, callCtx.Err()
			}
		}
		if up == nil {
			return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "unknown upload"}
		}
		d.mu.Lock()
		_, _ = up.buf.Write(in.Data)
		d.mu.Unlock()
		return protocol.OKResult{OK: true}, nil
	})

	srv.Handle(protocol.MethodFSWriteCommit, func(_ context.Context, raw json.RawMessage) (any, error) {
		var in protocol.FSWriteCommitParams
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, err
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		up, ok := d.uploads[in.UploadID]
		if !ok {
			return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "unknown upload"}
		}
		delete(d.uploads, in.UploadID)
		ws := d.workspaces[up.wsKey]
		if ws == nil {
			ws = newMultiFSWorkspace()
			d.workspaces[up.wsKey] = ws
		}
		if idx := strings.LastIndexByte(up.path, '/'); idx > 0 {
			ws.dirs[up.path[:idx]] = true
		}
		ws.files[up.path] = append([]byte(nil), up.buf.Bytes()...)
		e, _, _ := statLocked(ws, in.Ref, up.path, false)
		return protocol.FSWriteCommitResult{Entry: e}, nil
	})

	srv.Handle(protocol.MethodFSWriteAbort, func(_ context.Context, raw json.RawMessage) (any, error) {
		var in protocol.FSWriteAbortParams
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, err
		}
		d.mu.Lock()
		delete(d.uploads, in.UploadID)
		d.abortedIDs = append(d.abortedIDs, in.UploadID)
		d.mu.Unlock()
		return protocol.OKResult{OK: true}, nil
	})

	srv.Handle(protocol.MethodFSCopyAcross, func(callCtx context.Context, raw json.RawMessage) (any, error) {
		var in protocol.FSCopyAcrossParams
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, err
		}
		d.mu.Lock()
		d.copyAcrossCalls++
		h := d.copyAcrossHandler
		d.mu.Unlock()
		if h == nil {
			return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrMethodNotFound, Message: "fs/copyAcross not supported"}
		}
		return h(callCtx, in)
	})

	go func() {
		// Server exits when test cleanup closes the pipe.
		_ = srv.Serve(ctx)
	}()
	t.Cleanup(func() {
		// Best-effort pipe close on test teardown.
		_ = srv.Close()
	})

	cli := client.New(c2)
	go func() {
		// Client exits when test cleanup closes the pipe.
		_ = cli.Serve(ctx)
	}()
	t.Cleanup(func() {
		// Best-effort client close on test teardown.
		_ = cli.Close()
	})
	return d, cli
}

func (d *inMemMultiFSDaemon) workspace(ref protocol.FSRef) *multiFSWorkspace {
	d.mu.Lock()
	defer d.mu.Unlock()
	k := multiWSKey(ref)
	ws := d.workspaces[k]
	if ws == nil {
		ws = newMultiFSWorkspace()
		d.workspaces[k] = ws
	}
	return ws
}

func TestFsCopyAcrossRecursiveZeroByteMultiChunkAndSymlinkSkip(t *testing.T) {
	t.Parallel()

	daemon, cli := newInMemMultiFSDaemon(t)
	srcRef := protocol.FSRef{Root: "/srv/src"}
	dstRef := protocol.FSRef{HostID: "host1", Root: "/srv/dst"}

	srcWS := daemon.workspace(srcRef)
	srcWS.dirs["pkg"] = true
	srcWS.dirs["pkg/sub"] = true
	srcWS.files["pkg/empty.txt"] = []byte{}
	srcWS.files["pkg/sub/chunked.bin"] = bytes.Repeat([]byte("0123456789abcdef"), 7) // 112 bytes > 32-byte chunk
	srcWS.symlinks["pkg/escape"] = "/etc/passwd"
	srcWS.files["standalone.txt"] = []byte("hello world")
	srcWS.symlinks["top-link"] = "/etc/hosts"

	dstWS := daemon.workspace(dstRef)
	dstWS.dirs["target"] = true

	svc := New(LaunchFlags{}, "test")
	svc.AttachClientForTest(cli, protocol.InitializeResult{ProtocolVersion: 2})

	limits := defaultCopyAcrossLimits()
	limits.chunkBytes = 32

	res, err := svc.fsCopyAcrossWithLimits(t.Context(), FsCopyAcrossParams{
		JobID:    "copy-1",
		SrcRef:   srcRef,
		SrcPaths: []string{"pkg", "standalone.txt", "top-link"},
		DstRef:   dstRef,
		DstDir:   "target",
		Mode:     "copy",
	}, limits)
	if err != nil {
		t.Fatalf("FsCopyAcross: %v", err)
	}
	if res.Cancelled || res.NeedsConfirm || len(res.Errors) != 0 {
		t.Fatalf("unexpected result flags/errors: %+v", res)
	}
	if res.CopiedFiles != 3 {
		t.Fatalf("CopiedFiles = %d, want 3", res.CopiedFiles)
	}
	if !slices.Equal(res.CreatedPaths, []string{"target/pkg", "target/standalone.txt"}) {
		t.Fatalf("CreatedPaths = %v", res.CreatedPaths)
	}
	if len(res.SkippedSymlinks) != 2 {
		t.Fatalf("SkippedSymlinks = %v, want 2 symlinks", res.SkippedSymlinks)
	}

	daemon.mu.Lock()
	defer daemon.mu.Unlock()
	if got, ok := dstWS.files["target/pkg/empty.txt"]; !ok || len(got) != 0 {
		t.Fatalf("empty.txt = %q (ok=%v), want 0-byte file", got, ok)
	}
	if !bytes.Equal(dstWS.files["target/pkg/sub/chunked.bin"], srcWS.files["pkg/sub/chunked.bin"]) {
		t.Fatal("multi-chunk file content mismatch")
	}
	if string(dstWS.files["target/standalone.txt"]) != "hello world" {
		t.Fatalf("standalone.txt = %q, want hello world", string(dstWS.files["target/standalone.txt"]))
	}
	if _, leaked := dstWS.files["target/pkg/escape"]; leaked {
		t.Fatal("symlink was copied into destination")
	}
}

func TestFsCopyAcrossSubtreeRejection(t *testing.T) {
	t.Parallel()

	_, cli := newInMemMultiFSDaemon(t)
	wsRef := protocol.FSRef{Root: "/srv/proj"}
	svc := New(LaunchFlags{}, "test")
	svc.AttachClientForTest(cli, protocol.InitializeResult{ProtocolVersion: 2})

	cases := []struct {
		name   string
		src    string
		dstDir string
	}{
		{name: "same dir", src: "a/b", dstDir: "a/b"},
		{name: "nested child", src: "a/b", dstDir: "a/b/c/d"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := svc.FsCopyAcross(t.Context(), FsCopyAcrossParams{
				SrcRef:   wsRef,
				SrcPaths: []string{tc.src},
				DstRef:   wsRef,
				DstDir:   tc.dstDir,
				Mode:     "copy",
			})
			if err == nil {
				t.Fatalf("expected subtree copy error for src=%q dstDir=%q", tc.src, tc.dstDir)
			}
		})
	}
}

func TestFsCopyAcrossCapsAndLargeConfirmGate(t *testing.T) {
	t.Parallel()

	daemon, cli := newInMemMultiFSDaemon(t)
	srcRef := protocol.FSRef{Root: "/srv/src"}
	dstRef := protocol.FSRef{Root: "/srv/dst"}

	srcWS := daemon.workspace(srcRef)
	srcWS.dirs["many"] = true
	for i := range 4 {
		srcWS.files[fmt.Sprintf("many/f%d.txt", i)] = bytes.Repeat([]byte("A"), 200)
	}

	svc := New(LaunchFlags{}, "test")
	svc.AttachClientForTest(cli, protocol.InitializeResult{ProtocolVersion: 2})

	// 1. Entry count cap (dir + 4 files = 5 entries > cap 3).
	if _, err := svc.fsCopyAcrossWithLimits(t.Context(), FsCopyAcrossParams{
		SrcRef: srcRef, SrcPaths: []string{"many"}, DstRef: dstRef, Mode: "copy",
	}, copyAcrossLimits{maxEntries: 3, maxBytes: 10000, confirmBytes: 10000, chunkBytes: 1024}); err == nil {
		t.Fatal("expected entry count cap error")
	}

	// 2. Byte cap (800 bytes > cap 500).
	if _, err := svc.fsCopyAcrossWithLimits(t.Context(), FsCopyAcrossParams{
		SrcRef: srcRef, SrcPaths: []string{"many"}, DstRef: dstRef, Mode: "copy",
	}, copyAcrossLimits{maxEntries: 100, maxBytes: 500, confirmBytes: 10000, chunkBytes: 1024}); err == nil {
		t.Fatal("expected byte cap error")
	}

	// 3. Large confirmation gate (800 bytes > confirmBytes 600).
	gateRes, err := svc.fsCopyAcrossWithLimits(t.Context(), FsCopyAcrossParams{
		SrcRef: srcRef, SrcPaths: []string{"many"}, DstRef: dstRef, Mode: "copy",
	}, copyAcrossLimits{maxEntries: 100, maxBytes: 10000, confirmBytes: 600, chunkBytes: 1024})
	if err != nil {
		t.Fatalf("confirm gate unexpected error: %v", err)
	}
	if !gateRes.NeedsConfirm || gateRes.TotalBytes != 800 || gateRes.TotalFiles != 4 {
		t.Fatalf("gateRes = %+v, want NeedsConfirm=true TotalBytes=800 TotalFiles=4", gateRes)
	}
	if len(daemon.workspace(dstRef).files) != 0 {
		t.Fatal("files should not be copied before confirmation")
	}

	// 4. ConfirmedLarge: true proceeds.
	okRes, err := svc.fsCopyAcrossWithLimits(t.Context(), FsCopyAcrossParams{
		SrcRef: srcRef, SrcPaths: []string{"many"}, DstRef: dstRef, Mode: "copy", ConfirmedLarge: true,
	}, copyAcrossLimits{maxEntries: 100, maxBytes: 10000, confirmBytes: 600, chunkBytes: 1024})
	if err != nil {
		t.Fatalf("confirmed copy: %v", err)
	}
	if okRes.NeedsConfirm || okRes.CopiedFiles != 4 {
		t.Fatalf("okRes = %+v, want CopiedFiles=4", okRes)
	}
}

func TestFsCopyAcrossConflictPolicies(t *testing.T) {
	t.Parallel()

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
			t.Parallel()
			daemon, cli := newInMemMultiFSDaemon(t)
			srcRef := protocol.FSRef{Root: "/srv/src"}
			dstRef := protocol.FSRef{Root: "/srv/dst"}
			daemon.workspace(srcRef).files["note.txt"] = []byte("incoming")
			daemon.workspace(dstRef).files["note.txt"] = []byte("existing")

			svc := New(LaunchFlags{}, "test")
			svc.AttachClientForTest(cli, protocol.InitializeResult{ProtocolVersion: 2})

			res, err := svc.FsCopyAcross(t.Context(), FsCopyAcrossParams{
				SrcRef:         srcRef,
				SrcPaths:       []string{"note.txt"},
				DstRef:         dstRef,
				DstDir:         "",
				Mode:           "copy",
				ConflictPolicy: tc.policy,
			})
			if err != nil {
				t.Fatalf("FsCopyAcross(%s): %v", tc.policy, err)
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
			if tc.wantReplaced > 0 && (res.ReplacedItems[0].Path != "note.txt" || res.ReplacedItems[0].TrashID == "") {
				t.Fatalf("ReplacedItems[0] = %+v, want path=note.txt with non-empty trashId", res.ReplacedItems[0])
			}
			dstWS := daemon.workspace(dstRef)
			daemon.mu.Lock()
			defer daemon.mu.Unlock()
			for k, want := range tc.wantDstContent {
				if string(dstWS.files[k]) != want {
					t.Fatalf("dst[%q] = %q, want %q", k, string(dstWS.files[k]), want)
				}
			}
		})
	}
}

func TestFsCopyAcrossCutModeHashVerificationAndSafety(t *testing.T) {
	t.Parallel()

	t.Run("verified cut trashes source and returns TrashedSources", func(t *testing.T) {
		t.Parallel()
		daemon, cli := newInMemMultiFSDaemon(t)
		srcRef := protocol.FSRef{Root: "/srv/src"}
		dstRef := protocol.FSRef{HostID: "host1", Root: "/srv/dst"}
		daemon.workspace(srcRef).files["move.txt"] = []byte("precious")

		svc := New(LaunchFlags{}, "test")
		svc.AttachClientForTest(cli, protocol.InitializeResult{ProtocolVersion: 2})

		res, err := svc.FsCopyAcross(t.Context(), FsCopyAcrossParams{
			SrcRef:   srcRef,
			SrcPaths: []string{"move.txt"},
			DstRef:   dstRef,
			Mode:     "cut",
		})
		if err != nil {
			t.Fatalf("cut: %v", err)
		}
		if len(res.Errors) != 0 || len(res.TrashedSources) != 1 {
			t.Fatalf("res = %+v, want 1 TrashedSource and no errors", res)
		}
		if res.TrashedSources[0].Path != "move.txt" || res.TrashedSources[0].TrashID == "" {
			t.Fatalf("TrashedSources[0] = %+v, want path=move.txt with non-empty trashId", res.TrashedSources[0])
		}
		daemon.mu.Lock()
		_, srcStillThere := daemon.workspaces[multiWSKey(srcRef)].files["move.txt"]
		dstData := string(daemon.workspaces[multiWSKey(dstRef)].files["move.txt"])
		daemon.mu.Unlock()
		if srcStillThere {
			t.Fatal("source file was not trashed after verified cut")
		}
		if dstData != "precious" {
			t.Fatalf("dstData = %q, want precious", dstData)
		}
	})

	t.Run("cut larger than stat hash cap verifies via streaming read and trashes source", func(t *testing.T) {
		t.Parallel()
		daemon, cli := newInMemMultiFSDaemon(t)
		daemon.maxHashBytes = 64 // mirror fsservice returning Hash:"" above MaxFSReadChunkBytes
		srcRef := protocol.FSRef{Root: "/srv/src"}
		dstRef := protocol.FSRef{HostID: "host1", Root: "/srv/dst"}
		payload := bytes.Repeat([]byte("0123456789abcdef"), 16) // 256 bytes > maxHashBytes (64)
		daemon.workspace(srcRef).files["large.bin"] = payload

		svc := New(LaunchFlags{}, "test")
		svc.AttachClientForTest(cli, protocol.InitializeResult{ProtocolVersion: 2})

		limits := defaultCopyAcrossLimits()
		limits.chunkBytes = 32
		res, err := svc.fsCopyAcrossWithLimits(t.Context(), FsCopyAcrossParams{
			SrcRef:   srcRef,
			SrcPaths: []string{"large.bin"},
			DstRef:   dstRef,
			Mode:     "cut",
		}, limits)
		if err != nil {
			t.Fatalf("cut large file: %v", err)
		}
		if len(res.Errors) != 0 {
			t.Fatalf("unexpected errors cutting large file: %v", res.Errors)
		}
		if len(res.TrashedSources) != 1 || res.TrashedSources[0].Path != "large.bin" || res.TrashedSources[0].TrashID == "" {
			t.Fatalf("TrashedSources = %+v, want large.bin trashed", res.TrashedSources)
		}
		daemon.mu.Lock()
		_, srcStillThere := daemon.workspaces[multiWSKey(srcRef)].files["large.bin"]
		dstBytes := append([]byte(nil), daemon.workspaces[multiWSKey(dstRef)].files["large.bin"]...)
		daemon.mu.Unlock()
		if srcStillThere {
			t.Fatal("large source file was not trashed after streaming cut verification")
		}
		if !bytes.Equal(dstBytes, payload) {
			t.Fatal("large destination file content mismatch")
		}
	})

	t.Run("partial failure in cut mode trashes neither succeeded nor failed sources", func(t *testing.T) {
		t.Parallel()
		daemon, cli := newInMemMultiFSDaemon(t)
		srcRef := protocol.FSRef{Root: "/srv/src"}
		dstRef := protocol.FSRef{HostID: "host1", Root: "/srv/dst"}
		srcWS := daemon.workspace(srcRef)
		srcWS.files["a.txt"] = []byte("alpha")
		srcWS.files["b.txt"] = []byte("beta")
		daemon.corruptHash[multiWSKey(dstRef)+"|b.txt"] = "deadbeef"

		svc := New(LaunchFlags{}, "test")
		svc.AttachClientForTest(cli, protocol.InitializeResult{ProtocolVersion: 2})

		res, err := svc.FsCopyAcross(t.Context(), FsCopyAcrossParams{
			SrcRef:   srcRef,
			SrcPaths: []string{"a.txt", "b.txt"},
			DstRef:   dstRef,
			Mode:     "cut",
		})
		if err != nil {
			t.Fatalf("partial cut unexpected fatal err: %v", err)
		}
		if len(res.Errors) == 0 {
			t.Fatal("expected error for b.txt in res.Errors")
		}
		if res.CopiedFiles != 1 {
			t.Fatalf("CopiedFiles = %d, want 1", res.CopiedFiles)
		}
		if len(res.TrashedSources) != 0 {
			t.Fatalf("TrashedSources = %+v, want empty on partial failure", res.TrashedSources)
		}
		daemon.mu.Lock()
		_, aStillThere := srcWS.files["a.txt"]
		_, bStillThere := srcWS.files["b.txt"]
		daemon.mu.Unlock()
		if !aStillThere || !bStillThere {
			t.Fatalf("partial cut trashed sources: aStillThere=%v bStillThere=%v, want both preserved", aStillThere, bStillThere)
		}
	})

	t.Run("hash mismatch refuses to trash source", func(t *testing.T) {
		t.Parallel()
		daemon, cli := newInMemMultiFSDaemon(t)
		srcRef := protocol.FSRef{Root: "/srv/src"}
		dstRef := protocol.FSRef{HostID: "host1", Root: "/srv/dst"}
		daemon.workspace(srcRef).files["move.txt"] = []byte("precious")
		daemon.corruptHash[multiWSKey(dstRef)+"|move.txt"] = "deadbeef"

		svc := New(LaunchFlags{}, "test")
		svc.AttachClientForTest(cli, protocol.InitializeResult{ProtocolVersion: 2})

		res, err := svc.FsCopyAcross(t.Context(), FsCopyAcrossParams{
			SrcRef:   srcRef,
			SrcPaths: []string{"move.txt"},
			DstRef:   dstRef,
			Mode:     "cut",
		})
		if err != nil {
			t.Fatalf("cut mismatch unexpected fatal err: %v", err)
		}
		if len(res.Errors) == 0 {
			t.Fatal("expected hash mismatch error in res.Errors")
		}
		if len(res.TrashedSources) != 0 {
			t.Fatalf("TrashedSources = %v, want empty on hash mismatch", res.TrashedSources)
		}
		daemon.mu.Lock()
		_, srcStillThere := daemon.workspaces[multiWSKey(srcRef)].files["move.txt"]
		daemon.mu.Unlock()
		if !srcStillThere {
			t.Fatal("SECURITY/DATA-LOSS BUG: source was trashed despite hash mismatch")
		}
	})

	t.Run("cut directory with skipped symlink does not trash source dir", func(t *testing.T) {
		t.Parallel()
		daemon, cli := newInMemMultiFSDaemon(t)
		srcRef := protocol.FSRef{Root: "/srv/src"}
		dstRef := protocol.FSRef{Root: "/srv/dst"}
		srcWS := daemon.workspace(srcRef)
		srcWS.dirs["dir"] = true
		srcWS.files["dir/a.txt"] = []byte("a")
		srcWS.symlinks["dir/link"] = "/etc/passwd"

		svc := New(LaunchFlags{}, "test")
		svc.AttachClientForTest(cli, protocol.InitializeResult{ProtocolVersion: 2})

		res, err := svc.FsCopyAcross(t.Context(), FsCopyAcrossParams{
			SrcRef:   srcRef,
			SrcPaths: []string{"dir"},
			DstRef:   dstRef,
			Mode:     "cut",
		})
		if err != nil {
			t.Fatalf("cut dir with symlink: %v", err)
		}
		if len(res.TrashedSources) != 0 {
			t.Fatalf("TrashedSources = %v, want empty when directory contained skipped symlinks", res.TrashedSources)
		}
		if len(res.SkippedSymlinks) != 1 {
			t.Fatalf("SkippedSymlinks = %v, want 1", res.SkippedSymlinks)
		}
	})
}

func TestFsCopyAcrossFailedDirReplaceRestoresOriginal(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		daemon, cli := newInMemMultiFSDaemon(t)
		srcRef := protocol.FSRef{Root: "/srv/src"}
		dstRef := protocol.FSRef{HostID: "host1", Root: "/srv/dst"}

		srcWS := daemon.workspace(srcRef)
		srcWS.dirs["pkg"] = true
		srcWS.files["pkg/good.txt"] = []byte("new-good")
		srcWS.files["pkg/bad.txt"] = []byte("new-bad")

		dstWS := daemon.workspace(dstRef)
		dstWS.dirs["pkg"] = true
		dstWS.files["pkg/orig.txt"] = []byte("ORIGINAL-DIR-FILE")

		daemon.failWritePath[multiWSKey(dstRef)+"|pkg/bad.txt"] = true

		svc := New(LaunchFlags{}, "test")
		svc.AttachClientForTest(cli, protocol.InitializeResult{ProtocolVersion: 2})

		res, err := svc.FsCopyAcross(t.Context(), FsCopyAcrossParams{
			SrcRef:         srcRef,
			SrcPaths:       []string{"pkg"},
			DstRef:         dstRef,
			Mode:           "copy",
			ConflictPolicy: "replace",
		})
		if err != nil {
			t.Fatalf("FsCopyAcross failed dir replace unexpected fatal err: %v", err)
		}
		if len(res.Errors) == 0 {
			t.Fatal("expected error for pkg/bad.txt in res.Errors")
		}
		if len(res.CreatedPaths) != 0 {
			t.Fatalf("CreatedPaths = %v, want empty on failed dir replace", res.CreatedPaths)
		}
		if len(res.ReplacedItems) != 0 {
			t.Fatalf("ReplacedItems = %+v, want empty after rollback", res.ReplacedItems)
		}

		daemon.mu.Lock()
		origData, origOK := dstWS.files["pkg/orig.txt"]
		_, partialGoodExists := dstWS.files["pkg/good.txt"]
		_, partialBadExists := dstWS.files["pkg/bad.txt"]
		daemon.mu.Unlock()

		if !origOK || string(origData) != "ORIGINAL-DIR-FILE" {
			t.Fatalf("original dir file after rollback = %q (ok=%v), want ORIGINAL-DIR-FILE", string(origData), origOK)
		}
		if partialGoodExists || partialBadExists {
			t.Fatalf("partial copied files leaked after rollback: good=%v bad=%v", partialGoodExists, partialBadExists)
		}
	})
}

func TestFsCopyAcrossCancelAbortsAndRollsBack(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		daemon, cli := newInMemMultiFSDaemon(t)
		srcRef := protocol.FSRef{Root: "/srv/src"}
		dstRef := protocol.FSRef{HostID: "host1", Root: "/srv/dst"}

		srcWS := daemon.workspace(srcRef)
		srcWS.files["first.txt"] = []byte("one")
		srcWS.files["second.txt"] = bytes.Repeat([]byte("Z"), 64)

		dstWS := daemon.workspace(dstRef)
		dstWS.files["first.txt"] = []byte("ORIGINAL-DST")

		gate := make(chan struct{})
		daemon.chunkGateCh = gate
		var closeGateOnce sync.Once
		t.Cleanup(func() { closeGateOnce.Do(func() { close(gate) }) })

		svc := New(LaunchFlags{}, "test")
		svc.AttachClientForTest(cli, protocol.InitializeResult{ProtocolVersion: 2})

		type resultPair struct {
			res *FsCopyAcrossResult
			err error
		}
		doneCh := make(chan resultPair, 1)
		go func() {
			// Pause on the very first WriteChunk (for first.txt, after replace trashed ORIGINAL-DST).
			res, err := svc.FsCopyAcross(t.Context(), FsCopyAcrossParams{
				JobID:          "cancel-across",
				SrcRef:         srcRef,
				SrcPaths:       []string{"first.txt", "second.txt"},
				DstRef:         dstRef,
				Mode:           "cut",
				ConflictPolicy: "replace",
			})
			doneCh <- resultPair{res: res, err: err}
		}()

		// Wait until FsCopyAcross is durably blocked inside FSWriteChunk on <-gate.
		synctest.Wait()
		daemon.mu.Lock()
		activeUploads := len(daemon.uploads)
		daemon.mu.Unlock()
		if activeUploads != 1 {
			t.Fatalf("active uploads before cancel = %d, want 1", activeUploads)
		}

		// Cancel without opening gate so $/cancelRequest deterministically cancels
		// the in-flight FSWriteChunk handler before any commit can race it.
		svc.FsCancelUpload("cancel-across")
		synctest.Wait()

		var got resultPair
		select {
		case got = <-doneCh:
		default:
			t.Fatal("cancelled FsCopyAcross did not return")
		}
		if got.err != nil {
			t.Fatalf("cancelled FsCopyAcross returned error: %v", got.err)
		}
		if got.res == nil || !got.res.Cancelled {
			t.Fatalf("res = %+v, want Cancelled=true", got.res)
		}
		if len(got.res.TrashedSources) != 0 {
			t.Fatalf("TrashedSources = %v, want empty on cancel", got.res.TrashedSources)
		}

		daemon.mu.Lock()
		aborted := len(daemon.abortedIDs)
		restoredDst := string(dstWS.files["first.txt"])
		_, src1StillThere := srcWS.files["first.txt"]
		_, src2StillThere := srcWS.files["second.txt"]
		daemon.mu.Unlock()

		if aborted == 0 {
			t.Fatal("expected open staged upload to be aborted on cancel")
		}
		if restoredDst != "ORIGINAL-DST" {
			t.Fatalf("replaced dst file after cancel = %q, want ORIGINAL-DST restored", restoredDst)
		}
		if !src1StillThere || !src2StillThere {
			t.Fatal("sources must remain untouched after cancelled cut")
		}
	})
}

func TestFsCopyAcrossDaemonFastPathAndFallback(t *testing.T) {
	t.Parallel()

	t.Run("delegates local->local to daemon fs/copyAcross when capability advertised", func(t *testing.T) {
		t.Parallel()
		daemon, cli := newInMemMultiFSDaemon(t)
		srcRef := protocol.FSRef{Root: "/srv/src"}
		dstRef := protocol.FSRef{Root: "/srv/dst"}

		daemon.copyAcrossHandler = func(_ context.Context, in protocol.FSCopyAcrossParams) (*protocol.FSCopyAcrossResult, error) {
			if in.Mode != "cut" || !slices.Equal(in.SrcPaths, []string{"doc.txt"}) {
				t.Errorf("unexpected params: %+v", in)
			}
			return &protocol.FSCopyAcrossResult{
				TotalBytes:     42,
				TotalFiles:     1,
				CreatedPaths:   []string{"out/doc.txt"},
				ReplacedItems:  []protocol.FSCopyAcrossTrashedItem{{Path: "out/doc.txt", TrashID: "t-rep"}},
				TrashedSources: []protocol.FSCopyAcrossTrashedItem{{Path: "doc.txt", TrashID: "t-src"}},
				CopiedFiles:    1,
				CopiedBytes:    42,
			}, nil
		}

		svc := New(LaunchFlags{}, "test")
		svc.AttachClientForTest(cli, protocol.InitializeResult{
			ProtocolVersion: 2,
			Capabilities:    protocol.Capabilities{FS: true, FSCopyAcross: true},
		})

		res, err := svc.FsCopyAcross(t.Context(), FsCopyAcrossParams{
			JobID:          "fast-1",
			SrcRef:         srcRef,
			SrcPaths:       []string{"doc.txt"},
			DstRef:         dstRef,
			DstDir:         "out",
			Mode:           "cut",
			ConflictPolicy: "replace",
		})
		if err != nil {
			t.Fatalf("FsCopyAcross fast path: %v", err)
		}
		if res.CopiedFiles != 1 || res.CopiedBytes != 42 || !slices.Equal(res.CreatedPaths, []string{"out/doc.txt"}) {
			t.Fatalf("unexpected mapped result: %+v", res)
		}
		if len(res.ReplacedItems) != 1 || res.ReplacedItems[0].TrashID != "t-rep" {
			t.Fatalf("ReplacedItems = %+v, want t-rep", res.ReplacedItems)
		}
		if len(res.TrashedSources) != 1 || res.TrashedSources[0].TrashID != "t-src" {
			t.Fatalf("TrashedSources = %+v, want t-src", res.TrashedSources)
		}
		daemon.mu.Lock()
		fastCalls := daemon.copyAcrossCalls
		chunkCalls := daemon.writeBeginCalls
		daemon.mu.Unlock()
		if fastCalls != 1 || chunkCalls != 0 {
			t.Fatalf("copyAcrossCalls=%d writeBeginCalls=%d, want 1 and 0", fastCalls, chunkCalls)
		}
	})

	t.Run("falls back to chunked streaming when daemon returns ErrMethodNotFound", func(t *testing.T) {
		t.Parallel()
		daemon, cli := newInMemMultiFSDaemon(t)
		srcRef := protocol.FSRef{HostID: "ssh-box", Root: "/srv/src"}
		dstRef := protocol.FSRef{HostID: "ssh-box", Root: "/srv/dst"}
		daemon.workspace(srcRef).files["a.txt"] = []byte("hello")
		// copyAcrossHandler is nil -> server replies ErrMethodNotFound.

		svc := New(LaunchFlags{}, "test")
		svc.AttachClientForTest(cli, protocol.InitializeResult{
			ProtocolVersion: 2,
			Capabilities:    protocol.Capabilities{FS: true, FSCopyAcross: true},
		})

		res, err := svc.FsCopyAcross(t.Context(), FsCopyAcrossParams{
			SrcRef:   srcRef,
			SrcPaths: []string{"a.txt"},
			DstRef:   dstRef,
			Mode:     "copy",
		})
		if err != nil {
			t.Fatalf("FsCopyAcross fallback: %v", err)
		}
		if res.CopiedFiles != 1 || len(res.Errors) != 0 {
			t.Fatalf("unexpected fallback result: %+v", res)
		}
		daemon.mu.Lock()
		fastCalls := daemon.copyAcrossCalls
		chunkCalls := daemon.writeBeginCalls
		got := string(daemon.workspaces[multiWSKey(dstRef)].files["a.txt"])
		daemon.mu.Unlock()
		if fastCalls != 1 || chunkCalls != 1 || got != "hello" {
			t.Fatalf("fastCalls=%d chunkCalls=%d dst=%q, want 1, 1, hello", fastCalls, chunkCalls, got)
		}
	})

	t.Run("skips fast path when hosts differ", func(t *testing.T) {
		t.Parallel()
		daemon, cli := newInMemMultiFSDaemon(t)
		srcRef := protocol.FSRef{Root: "/srv/src"}
		dstRef := protocol.FSRef{HostID: "remote-1", Root: "/srv/dst"}
		daemon.workspace(srcRef).files["a.txt"] = []byte("cross")

		svc := New(LaunchFlags{}, "test")
		svc.AttachClientForTest(cli, protocol.InitializeResult{
			ProtocolVersion: 2,
			Capabilities:    protocol.Capabilities{FS: true, FSCopyAcross: true},
		})

		res, err := svc.FsCopyAcross(t.Context(), FsCopyAcrossParams{
			SrcRef:   srcRef,
			SrcPaths: []string{"a.txt"},
			DstRef:   dstRef,
			Mode:     "copy",
		})
		if err != nil {
			t.Fatalf("FsCopyAcross cross-host: %v", err)
		}
		if res.CopiedFiles != 1 {
			t.Fatalf("CopiedFiles = %d, want 1", res.CopiedFiles)
		}
		daemon.mu.Lock()
		fastCalls := daemon.copyAcrossCalls
		chunkCalls := daemon.writeBeginCalls
		daemon.mu.Unlock()
		if fastCalls != 0 || chunkCalls != 1 {
			t.Fatalf("fastCalls=%d chunkCalls=%d, want 0 and 1", fastCalls, chunkCalls)
		}
	})

	t.Run("cancelling fast path propagates cancel to daemon handler", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			daemon, cli := newInMemMultiFSDaemon(t)
			srcRef := protocol.FSRef{Root: "/srv/src"}
			dstRef := protocol.FSRef{Root: "/srv/dst"}

			started := make(chan struct{})
			daemonCancelled := make(chan struct{})
			daemon.copyAcrossHandler = func(ctx context.Context, _ protocol.FSCopyAcrossParams) (*protocol.FSCopyAcrossResult, error) {
				close(started)
				<-ctx.Done()
				close(daemonCancelled)
				return nil, ctx.Err()
			}

			svc := New(LaunchFlags{}, "test")
			svc.AttachClientForTest(cli, protocol.InitializeResult{
				ProtocolVersion: 2,
				Capabilities:    protocol.Capabilities{FS: true, FSCopyAcross: true},
			})

			type callOut struct {
				res *FsCopyAcrossResult
				err error
			}
			outCh := make(chan callOut, 1)
			go func() {
				r, err := svc.FsCopyAcross(t.Context(), FsCopyAcrossParams{
					JobID:    "fast-cancel-1",
					SrcRef:   srcRef,
					SrcPaths: []string{"big"},
					DstRef:   dstRef,
					Mode:     "cut",
				})
				outCh <- callOut{res: r, err: err}
			}()

			synctest.Wait()
			select {
			case <-started:
			default:
				t.Fatal("daemon fs/copyAcross handler did not start")
			}

			svc.FsCancelUpload("fast-cancel-1")
			synctest.Wait()

			select {
			case out := <-outCh:
				if out.err != nil {
					t.Fatalf("FsCopyAcross returned err = %v, want nil with Cancelled=true", out.err)
				}
				if out.res == nil || !out.res.Cancelled {
					t.Fatalf("FsCopyAcross result = %+v, want Cancelled=true", out.res)
				}
			default:
				t.Fatal("cancelled FsCopyAcross did not return")
			}

			select {
			case <-daemonCancelled:
			default:
				t.Fatal("daemon fs/copyAcross handler context was not cancelled by $/cancelRequest")
			}
		})
	})
}
