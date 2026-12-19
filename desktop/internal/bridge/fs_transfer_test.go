package bridge_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/undeadindustries/sagittarius/desktop/internal/bridge"
	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

type transferMockHost struct {
	mockHost
	saveDest   string
	revealed   []string
	openedApps []string
}

func (h *transferMockHost) SaveFileDialog(_, _ string) (string, error) {
	return h.saveDest, nil
}

func (h *transferMockHost) RevealInFileManager(absPath string) error {
	h.mu.Lock()
	h.revealed = append(h.revealed, absPath)
	h.mu.Unlock()
	return nil
}

func (h *transferMockHost) OpenInDefaultApp(absPath string) error {
	h.mu.Lock()
	h.openedApps = append(h.openedApps, absPath)
	h.mu.Unlock()
	return nil
}

// inMemFSDaemon wires a minimal in-memory fs/* server over net.Pipe so desktop
// bridge tests stay 100% isolated inside the desktop/ Go module.
type inMemFSDaemon struct {
	mu          sync.Mutex
	root        string
	files       map[string][]byte
	dirs        map[string]bool
	symlinks    map[string]string // rel -> linkTarget
	trashed     map[string]string // trashId -> path
	trashedData map[string][]byte // trashId -> original bytes
	trashSeq    int
	uploads     map[string]*inMemUpload
	abortedIDs  []string
	chunkGateCh chan struct{} // optional gate to pause WriteChunk for cancellation tests
}

type inMemUpload struct {
	path string
	buf  bytes.Buffer
}

func newInMemFSDaemon(t *testing.T, root string) (*inMemFSDaemon, *client.Client) {
	t.Helper()
	ctx := t.Context()

	d := &inMemFSDaemon{
		root:        root,
		files:       make(map[string][]byte),
		dirs:        map[string]bool{"": true},
		symlinks:    make(map[string]string),
		trashed:     make(map[string]string),
		trashedData: make(map[string][]byte),
		uploads:     make(map[string]*inMemUpload),
	}

	c1, c2 := net.Pipe()
	srv := jsonrpc.New(c1, jsonrpc.WithMaxFrameBytes(protocol.MaxFrameBytes))

	srv.Handle(protocol.MethodFSStat, func(_ context.Context, raw json.RawMessage) (any, error) {
		var in protocol.FSStatParams
		_ = json.Unmarshal(raw, &in)
		d.mu.Lock()
		defer d.mu.Unlock()
		e, ok := d.statEntryLocked(in.Path)
		if !ok {
			return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "not found"}
		}
		return protocol.FSStatResult{
			Entry:   e,
			AbsPath: filepath.Join(d.root, filepath.FromSlash(in.Path)),
		}, nil
	})

	srv.Handle(protocol.MethodFSStatBatch, func(_ context.Context, raw json.RawMessage) (any, error) {
		var in protocol.FSStatBatchParams
		_ = json.Unmarshal(raw, &in)
		d.mu.Lock()
		defer d.mu.Unlock()
		out := protocol.FSStatBatchResult{Entries: make(map[string]protocol.FSEntry)}
		for _, p := range in.Paths {
			if e, ok := d.statEntryLocked(p); ok {
				out.Entries[p] = e
			} else {
				out.Missing = append(out.Missing, p)
			}
		}
		return out, nil
	})

	srv.Handle(protocol.MethodFSList, func(_ context.Context, raw json.RawMessage) (any, error) {
		var in protocol.FSListParams
		_ = json.Unmarshal(raw, &in)
		d.mu.Lock()
		defer d.mu.Unlock()
		prefix := strings.Trim(in.Path, "/")
		var entries []protocol.FSEntry
		seen := make(map[string]bool)
		addIfDirectChild := func(p string) {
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
			if e, ok := d.statEntryLocked(p); ok {
				entries = append(entries, e)
			}
		}
		for p := range d.dirs {
			addIfDirectChild(p)
		}
		for p := range d.files {
			addIfDirectChild(p)
		}
		for p := range d.symlinks {
			addIfDirectChild(p)
		}
		return protocol.FSListResult{Path: prefix, Entries: entries, Total: len(entries)}, nil
	})

	srv.Handle(protocol.MethodFSRead, func(_ context.Context, raw json.RawMessage) (any, error) {
		var in protocol.FSReadParams
		_ = json.Unmarshal(raw, &in)
		d.mu.Lock()
		data, ok := d.files[in.Path]
		d.mu.Unlock()
		if !ok {
			return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "file not found"}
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
		_ = json.Unmarshal(raw, &in)
		d.mu.Lock()
		defer d.mu.Unlock()
		if in.Kind == "dir" {
			d.dirs[in.Path] = true
		} else {
			d.files[in.Path] = nil
		}
		e, _ := d.statEntryLocked(in.Path)
		return protocol.FSCreateResult{Entry: e}, nil
	})

	srv.Handle(protocol.MethodFSTrash, func(_ context.Context, raw json.RawMessage) (any, error) {
		var in protocol.FSTrashParams
		_ = json.Unmarshal(raw, &in)
		d.mu.Lock()
		defer d.mu.Unlock()
		var items []protocol.FSTrashedItem
		for _, p := range in.Paths {
			if in.Permanent {
				for k := range d.files {
					if k == p || strings.HasPrefix(k, p+"/") {
						delete(d.files, k)
					}
				}
				for k := range d.dirs {
					if k == p || strings.HasPrefix(k, p+"/") {
						delete(d.dirs, k)
					}
				}
				items = append(items, protocol.FSTrashedItem{Path: p, Kind: "file"})
				continue
			}
			d.trashSeq++
			tid := "t-mock-" + string(rune('0'+d.trashSeq))
			d.trashed[tid] = p
			if b, ok := d.files[p]; ok {
				d.trashedData[tid] = append([]byte(nil), b...)
			}
			delete(d.files, p)
			delete(d.dirs, p)
			items = append(items, protocol.FSTrashedItem{TrashID: tid, Path: p, Kind: "file"})
		}
		return protocol.FSTrashResult{Items: items}, nil
	})

	srv.Handle(protocol.MethodFSRestore, func(_ context.Context, raw json.RawMessage) (any, error) {
		var in protocol.FSRestoreParams
		_ = json.Unmarshal(raw, &in)
		d.mu.Lock()
		defer d.mu.Unlock()
		var out protocol.FSRestoreResult
		for _, tid := range in.TrashIDs {
			orig, ok := d.trashed[tid]
			if !ok {
				continue
			}
			if data, hasData := d.trashedData[tid]; hasData {
				d.files[orig] = append([]byte(nil), data...)
			} else {
				d.dirs[orig] = true
			}
			delete(d.trashed, tid)
			delete(d.trashedData, tid)
			out.Restored = append(out.Restored, protocol.FSRestoredItem{TrashID: tid, Path: orig})
		}
		return out, nil
	})

	srv.Handle(protocol.MethodFSWriteBegin, func(_ context.Context, raw json.RawMessage) (any, error) {
		var in protocol.FSWriteBeginParams
		_ = json.Unmarshal(raw, &in)
		d.mu.Lock()
		defer d.mu.Unlock()
		if !in.Overwrite {
			if _, exists := d.files[in.Path]; exists {
				return nil, &jsonrpc.RPCError{Code: protocol.ErrCodeFSConflict, Message: "exists"}
			}
		}
		d.trashSeq++
		uid := "up-" + string(rune('a'+d.trashSeq))
		d.uploads[uid] = &inMemUpload{path: in.Path}
		return protocol.FSWriteBeginResult{UploadID: uid}, nil
	})

	srv.Handle(protocol.MethodFSWriteChunk, func(callCtx context.Context, raw json.RawMessage) (any, error) {
		var in protocol.FSWriteChunkParams
		_ = json.Unmarshal(raw, &in)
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
		_ = json.Unmarshal(raw, &in)
		d.mu.Lock()
		defer d.mu.Unlock()
		up, ok := d.uploads[in.UploadID]
		if !ok {
			return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "unknown upload"}
		}
		delete(d.uploads, in.UploadID)
		if idx := strings.LastIndexByte(up.path, '/'); idx > 0 {
			d.dirs[up.path[:idx]] = true
		}
		d.files[up.path] = append([]byte(nil), up.buf.Bytes()...)
		e, _ := d.statEntryLocked(up.path)
		return protocol.FSWriteCommitResult{Entry: e}, nil
	})

	srv.Handle(protocol.MethodFSWriteAbort, func(_ context.Context, raw json.RawMessage) (any, error) {
		var in protocol.FSWriteAbortParams
		_ = json.Unmarshal(raw, &in)
		d.mu.Lock()
		delete(d.uploads, in.UploadID)
		d.abortedIDs = append(d.abortedIDs, in.UploadID)
		d.mu.Unlock()
		return protocol.OKResult{OK: true}, nil
	})

	go func() { _ = srv.Serve(ctx) }()
	t.Cleanup(func() { _ = srv.Close() })

	cli := client.New(c2)
	go func() { _ = cli.Serve(ctx) }()
	t.Cleanup(func() { _ = cli.Close() })
	return d, cli
}

func (d *inMemFSDaemon) statEntryLocked(rel string) (protocol.FSEntry, bool) {
	base := filepath.Base(filepath.FromSlash(rel))
	if rel == "" {
		base = filepath.Base(d.root)
	}
	if linkTarget, ok := d.symlinks[rel]; ok {
		return protocol.FSEntry{
			Name:       base,
			Path:       rel,
			Kind:       "symlink",
			Target:     "outside",
			LinkTarget: linkTarget,
		}, true
	}
	if d.dirs[rel] {
		return protocol.FSEntry{Name: base, Path: rel, Kind: "dir"}, true
	}
	if data, ok := d.files[rel]; ok {
		return protocol.FSEntry{Name: base, Path: rel, Kind: "file", Size: int64(len(data)), Mode: 0o644}, true
	}
	return protocol.FSEntry{}, false
}

func TestDropTokenTTLAndSingleUseAndSymlinkSkip(t *testing.T) {
	t.Parallel()

	srcDir := t.TempDir()
	secretFile := filepath.Join(t.TempDir(), "id_ed25519")
	if err := os.WriteFile(secretFile, []byte("PRIVATE-KEY"), 0o600); err != nil {
		t.Fatal(err)
	}
	bundleDir := filepath.Join(srcDir, "pkg")
	if err := os.MkdirAll(bundleDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundleDir, "index.ts"), []byte("export const x = 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Symlink inside dropped folder pointing outside to secretFile MUST NEVER be uploaded!
	if err := os.Symlink(secretFile, filepath.Join(bundleDir, "leak.key")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}

	wsRoot := t.TempDir()
	daemon, cli := newInMemFSDaemon(t, wsRoot)
	daemon.files["src/existing.txt"] = []byte("old-content")
	daemon.dirs["src"] = true

	var clockMu sync.Mutex
	curNow := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curNow
	}

	host := &transferMockHost{}
	svc := bridge.New(bridge.LaunchFlags{}, "test")
	shell := bridge.BindShell(svc)
	svc.SetDialForTest(nil, nowFn)
	shell.AttachHost(host)
	svc.AttachClientForTest(cli, protocol.InitializeResult{ProtocolVersion: 2})

	// 1. Expired drop token after >60s is rejected.
	tokExpired := shell.HandleFilesDropped([]string{bundleDir}, "src")
	if tokExpired == "" {
		t.Fatal("HandleFilesDropped returned empty token")
	}
	clockMu.Lock()
	curNow = curNow.Add(61 * time.Second)
	clockMu.Unlock()
	if _, err := svc.FsPrepareDrop(context.Background(), bridge.FsPrepareDropParams{
		Token:     tokExpired,
		Ref:       protocol.FSRef{Root: wsRoot},
		TargetRel: "src",
	}); err == nil {
		t.Fatal("FsPrepareDrop succeeded on expired 61s token, want error")
	}

	// 2. Fresh drop with conflict policies (replace + keepBoth + symlink skip) & single-use check.
	conflictSrc := filepath.Join(srcDir, "existing.txt")
	if err := os.WriteFile(conflictSrc, []byte("new-content"), 0o644); err != nil {
		t.Fatal(err)
	}
	tok := shell.HandleFilesDropped([]string{bundleDir, conflictSrc}, "src")
	prep, err := svc.FsPrepareDrop(context.Background(), bridge.FsPrepareDropParams{
		Token:     tok,
		Ref:       protocol.FSRef{Root: wsRoot},
		TargetRel: "src",
	})
	if err != nil {
		t.Fatalf("FsPrepareDrop: %v", err)
	}
	if len(prep.Conflicts) != 1 || prep.Conflicts[0] != "src/existing.txt" {
		t.Fatalf("Conflicts = %v, want [src/existing.txt]", prep.Conflicts)
	}
	if prep.SkippedSymlinks != 1 {
		t.Fatalf("SkippedSymlinks = %d, want 1", prep.SkippedSymlinks)
	}

	upRes, err := svc.FsUploadDropped(context.Background(), bridge.FsUploadDroppedParams{
		Token:     tok,
		JobID:     "job-1",
		Ref:       protocol.FSRef{Root: wsRoot},
		TargetRel: "src",
		Resolutions: map[string]string{
			"src/existing.txt": "replace",
		},
	})
	if err != nil {
		t.Fatalf("FsUploadDropped: %v", err)
	}
	if len(upRes.Replaced) != 1 || upRes.Replaced[0].Path != "src/existing.txt" || upRes.Replaced[0].TrashID == "" {
		t.Fatalf("Replaced = %+v, want trashed src/existing.txt", upRes.Replaced)
	}
	daemon.mu.Lock()
	_, leaked := daemon.files["src/pkg/leak.key"]
	gotIdx := string(daemon.files["src/pkg/index.ts"])
	gotReplaced := string(daemon.files["src/existing.txt"])
	daemon.mu.Unlock()
	if leaked {
		t.Fatal("SECURITY BUG: symlink inside dropped folder was followed and uploaded!")
	}
	if gotIdx != "export const x = 1;\n" || gotReplaced != "new-content" {
		t.Fatalf("uploaded files mismatch: index=%q existing=%q", gotIdx, gotReplaced)
	}

	// Replaying the same token MUST fail!
	if _, replayErr := svc.FsUploadDropped(context.Background(), bridge.FsUploadDroppedParams{
		Token:     tok,
		Ref:       protocol.FSRef{Root: wsRoot},
		TargetRel: "src",
	}); replayErr == nil {
		t.Fatal("replaying consumed drop token succeeded, want error")
	}
}

func TestDownloadZipStoresSymlinksWithoutFollowingAndRevealLocalOnly(t *testing.T) {
	t.Parallel()

	wsRoot := t.TempDir()
	daemon, cli := newInMemFSDaemon(t, wsRoot)
	daemon.dirs["folder"] = true
	daemon.files["folder/hello.txt"] = []byte("\xEF\xBB\xBFhello zip\r\n")
	// Outside symlink and parent-loop symlink inside workspace folder:
	daemon.symlinks["folder/escape"] = "/etc/passwd"
	daemon.symlinks["folder/loop"] = ".."

	outDir := t.TempDir()
	zipDest := filepath.Join(outDir, "folder.zip")
	host := &transferMockHost{saveDest: zipDest}
	svc := bridge.New(bridge.LaunchFlags{}, "test")
	bridge.BindShell(svc).AttachHost(host)
	svc.AttachClientForTest(cli, protocol.InitializeResult{ProtocolVersion: 2})

	dlRes, err := svc.FsDownload(context.Background(), bridge.FsDownloadParams{
		Ref:   protocol.FSRef{Root: wsRoot},
		Paths: []string{"folder"},
	})
	if err != nil {
		t.Fatalf("FsDownload(folder): %v", err)
	}
	if dlRes.Cancelled || dlRes.SavedName != "folder.zip" {
		t.Fatalf("FsDownload result = %+v", dlRes)
	}

	zr, err := zip.OpenReader(zipDest)
	if err != nil {
		t.Fatalf("zip.OpenReader: %v", err)
	}
	defer func() { _ = zr.Close() }()

	entries := make(map[string]*zip.File)
	for _, f := range zr.File {
		entries[f.Name] = f
	}
	helloZip, ok := entries["folder/hello.txt"]
	if !ok {
		t.Fatalf("missing folder/hello.txt in zip entries: %v", entries)
	}
	rc, _ := helloZip.Open()
	helloBody, _ := io.ReadAll(rc)
	_ = rc.Close()
	if !bytes.Equal(helloBody, []byte("\xEF\xBB\xBFhello zip\r\n")) {
		t.Fatalf("hello.txt bytes = %x, want exact BOM+CRLF bytes", helloBody)
	}

	escapeZip, ok := entries["folder/escape"]
	if !ok {
		t.Fatal("missing folder/escape symlink entry in zip")
	}
	if escapeZip.Mode()&fs.ModeSymlink == 0 {
		t.Fatalf("folder/escape mode = %v, want fs.ModeSymlink", escapeZip.Mode())
	}
	escRC, _ := escapeZip.Open()
	escTarget, _ := io.ReadAll(escRC)
	_ = escRC.Close()
	if string(escTarget) != "/etc/passwd" {
		t.Fatalf("symlink link body = %q, want link string '/etc/passwd' (not file contents!)", string(escTarget))
	}

	// Reveal & OpenDefault must reject remote HostID and resolve local AbsPath.
	if err := svc.FsReveal(context.Background(), bridge.FsLocalOpenParams{
		Ref:  protocol.FSRef{HostID: "spark1", Root: "/home/rob/proj"},
		Path: "folder/hello.txt",
	}); err == nil {
		t.Fatal("FsReveal on remote HostID succeeded, want error")
	}
	if err := svc.FsReveal(context.Background(), bridge.FsLocalOpenParams{
		Ref:  protocol.FSRef{Root: wsRoot},
		Path: "folder/hello.txt",
	}); err != nil {
		t.Fatalf("FsReveal local: %v", err)
	}
	if len(host.revealed) != 1 || host.revealed[0] != filepath.Join(wsRoot, "folder", "hello.txt") {
		t.Fatalf("revealed = %v", host.revealed)
	}
}

func TestCancelInFlightUploadAbortsDaemonStaging(t *testing.T) {
	t.Parallel()

	srcDir := t.TempDir()
	bigFile := filepath.Join(srcDir, "big.bin")
	if err := os.WriteFile(bigFile, bytes.Repeat([]byte("Z"), 64*1024), 0o644); err != nil {
		t.Fatal(err)
	}
	wsRoot := t.TempDir()

	synctest.Test(t, func(t *testing.T) {
		daemon, cli := newInMemFSDaemon(t, wsRoot)
		gate := make(chan struct{})
		daemon.chunkGateCh = gate
		var closeGateOnce sync.Once
		t.Cleanup(func() { closeGateOnce.Do(func() { close(gate) }) })

		svc := bridge.New(bridge.LaunchFlags{}, "test")
		shell := bridge.BindShell(svc)
		shell.AttachHost(&transferMockHost{})
		svc.AttachClientForTest(cli, protocol.InitializeResult{ProtocolVersion: 2})

		tok := shell.HandleFilesDropped([]string{bigFile}, "")
		doneCh := make(chan error, 1)
		go func() {
			_, err := svc.FsUploadDropped(t.Context(), bridge.FsUploadDroppedParams{
				Token:     tok,
				JobID:     "cancel-me",
				Ref:       protocol.FSRef{Root: wsRoot},
				TargetRel: "",
			})
			doneCh <- err
		}()

		// Wait until FsUploadDropped has received FSWriteBeginResult and is
		// durably blocked inside FSWriteChunk on <-gate.
		synctest.Wait()
		daemon.mu.Lock()
		activeUploads := len(daemon.uploads)
		daemon.mu.Unlock()
		if activeUploads != 1 {
			t.Fatalf("active uploads before cancel = %d, want 1", activeUploads)
		}

		// Cancel without opening gate so $/cancelRequest deterministically
		// aborts the in-flight chunk rather than racing gate closure.
		svc.FsCancelUpload("cancel-me")
		synctest.Wait()

		select {
		case err := <-doneCh:
			if err == nil {
				t.Fatal("cancelled upload returned nil error")
			}
		default:
			t.Fatal("cancelled upload did not return")
		}
		daemon.mu.Lock()
		aborted := len(daemon.abortedIDs)
		daemon.mu.Unlock()
		if aborted != 1 {
			t.Fatalf("daemon abortedIDs = %d, want 1", aborted)
		}
	})
}

func TestServiceDoesNotExportHostOnlyMethodsToWebView(t *testing.T) {
	t.Parallel()

	forbidden := map[string]bool{
		"HandleFilesDropped":             true,
		"HandlePromptAttachmentsDropped": true,
		"AttachHost":                     true,
		"HandleSecondInstance":           true,
		"CheckCanCloseOrEmitPrompt":      true,
		"Close":                          true,
	}

	svcType := reflect.TypeFor[*bridge.Service]()
	for i := 0; i < svcType.NumMethod(); i++ {
		name := svcType.Method(i).Name
		if forbidden[name] {
			t.Fatalf("SECURITY BUG: host-only method %q is exported on Wails-bound *bridge.Service", name)
		}
	}

	// Also verify production source files never export *ForTest or host-only methods on *Service.
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	fset := token.NewFileSet()
	for _, de := range entries {
		if de.IsDir() || !strings.HasSuffix(de.Name(), ".go") || strings.HasSuffix(de.Name(), "_test.go") {
			continue
		}
		fileAST, pErr := parser.ParseFile(fset, de.Name(), nil, 0)
		if pErr != nil {
			t.Fatalf("ParseFile(%s): %v", de.Name(), pErr)
		}
		for _, decl := range fileAST.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || len(fn.Recv.List) == 0 || !fn.Name.IsExported() {
				continue
			}
			recv := fn.Recv.List[0].Type
			if star, ok := recv.(*ast.StarExpr); ok {
				recv = star.X
			}
			ident, ok := recv.(*ast.Ident)
			if !ok || ident.Name != "Service" {
				continue
			}
			if forbidden[fn.Name.Name] || strings.HasSuffix(fn.Name.Name, "ForTest") {
				t.Fatalf("SECURITY BUG: production file %s exports %s on *Service", de.Name(), fn.Name.Name)
			}
		}
	}
}

func TestCancelReplaceUploadRestoresOriginalFile(t *testing.T) {
	t.Parallel()

	srcDir := t.TempDir()
	replacementSrc := filepath.Join(srcDir, "existing.txt")
	if err := os.WriteFile(replacementSrc, bytes.Repeat([]byte("NEW"), 32*1024), 0o644); err != nil {
		t.Fatal(err)
	}

	wsRoot := t.TempDir()
	daemon, cli := newInMemFSDaemon(t, wsRoot)
	daemon.dirs["src"] = true
	daemon.files["src/existing.txt"] = []byte("PRECIOUS-ORIGINAL")
	daemon.chunkGateCh = make(chan struct{})

	svc := bridge.New(bridge.LaunchFlags{}, "test")
	shell := bridge.BindShell(svc)
	shell.AttachHost(&transferMockHost{})
	svc.AttachClientForTest(cli, protocol.InitializeResult{ProtocolVersion: 2})

	tok := shell.HandleFilesDropped([]string{replacementSrc}, "src")
	doneCh := make(chan error, 1)
	go func() {
		_, err := svc.FsUploadDropped(context.Background(), bridge.FsUploadDroppedParams{
			Token:     tok,
			JobID:     "cancel-replace",
			Ref:       protocol.FSRef{Root: wsRoot},
			TargetRel: "src",
			Resolutions: map[string]string{
				"src/existing.txt": "replace",
			},
		})
		doneCh <- err
	}()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		daemon.mu.Lock()
		n := len(daemon.uploads)
		daemon.mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	svc.FsCancelUpload("cancel-replace")
	close(daemon.chunkGateCh)

	if err := <-doneCh; err == nil {
		t.Fatal("cancelled replace upload returned nil error")
	}

	daemon.mu.Lock()
	restoredBody, exists := daemon.files["src/existing.txt"]
	leftoverTrash := len(daemon.trashed)
	daemon.mu.Unlock()
	if !exists || string(restoredBody) != "PRECIOUS-ORIGINAL" {
		t.Fatalf("src/existing.txt after cancelled replace = %q (exists=%v), want PRECIOUS-ORIGINAL", string(restoredBody), exists)
	}
	if leftoverTrash != 0 {
		t.Fatalf("leftover trashed items = %d, want 0", leftoverTrash)
	}
}

func TestFsOpenDefaultBlocksOutsideAndDirectorySymlinks(t *testing.T) {
	t.Parallel()

	wsRoot := t.TempDir()
	outsideDir := t.TempDir()
	outsideSecret := filepath.Join(outsideDir, "secret.sh")
	if err := os.WriteFile(outsideSecret, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	realInside := filepath.Join(wsRoot, "readme.txt")
	if err := os.WriteFile(realInside, []byte("ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	insideLink := filepath.Join(wsRoot, "good-link.txt")
	escapeLink := filepath.Join(wsRoot, "escape-link.txt")
	if err := os.Symlink("readme.txt", insideLink); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if err := os.Symlink(outsideSecret, escapeLink); err != nil {
		t.Fatal(err)
	}

	daemon, cli := newInMemFSDaemon(t, wsRoot)
	daemon.files["readme.txt"] = []byte("ok\n")
	daemon.symlinks["escape-link.txt"] = outsideSecret

	host := &transferMockHost{}
	svc := bridge.New(bridge.LaunchFlags{}, "test")
	bridge.BindShell(svc).AttachHost(host)
	svc.AttachClientForTest(cli, protocol.InitializeResult{ProtocolVersion: 2})

	if err := svc.FsOpenDefault(context.Background(), bridge.FsLocalOpenParams{
		Ref:  protocol.FSRef{Root: wsRoot},
		Path: "escape-link.txt",
	}); err == nil {
		t.Fatal("FsOpenDefault on outside symlink succeeded, want error")
	}
	if len(host.openedApps) != 0 {
		t.Fatalf("openedApps after blocked symlink = %v, want empty", host.openedApps)
	}

	if err := svc.FsOpenDefault(context.Background(), bridge.FsLocalOpenParams{
		Ref:  protocol.FSRef{Root: wsRoot},
		Path: "readme.txt",
	}); err != nil {
		t.Fatalf("FsOpenDefault on regular workspace file: %v", err)
	}
	if len(host.openedApps) != 1 {
		t.Fatalf("openedApps = %v, want 1 entry", host.openedApps)
	}
}
