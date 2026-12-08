package daemon

import (
	"context"
	"encoding/json"
	"errors"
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

func TestDaemonFSRPCWithoutSessionAndConfinement(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")

	parent := t.TempDir()
	outside := filepath.Join(parent, "secret.txt")
	if err := os.WriteFile(outside, []byte("top-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	workDir := filepath.Join(parent, "repo")
	if err := os.MkdirAll(filepath.Join(workDir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "src", "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(workDir, ".sagittarius", "trash"), 0o755); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	srv, err := NewServer(ServerOptions{
		SkipLoginShellEnv: true,
		CoalesceWindow:    5 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	c1, c2 := net.Pipe()
	go srv.ServeStream(ctx, c1)
	cli := client.New(c2)
	go func() { _ = cli.Serve(ctx) }()
	t.Cleanup(func() { _ = cli.Close() })

	initRes, err := cli.Initialize(ctx, protocol.PeerInfo{Name: "fs-test", Version: "1"})
	if err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	if !initRes.Capabilities.FS {
		t.Fatal("expected InitializeResult.Capabilities.FS == true")
	}

	ref := protocol.FSRef{Root: workDir}

	// Unregistered directories must be rejected before project/open.
	if _, err := cli.FSList(ctx, protocol.FSListParams{Ref: ref}); !client.IsRPCErrorCode(err, protocol.ErrCodeWorkspaceReq) {
		t.Fatalf("expected ErrCodeWorkspaceReq on unregistered root, got %v", err)
	}
	if _, err := cli.FSRead(ctx, protocol.FSReadParams{Ref: protocol.FSRef{Root: parent}, Path: "secret.txt"}); !client.IsRPCErrorCode(err, protocol.ErrCodeWorkspaceReq) {
		t.Fatalf("expected ErrCodeWorkspaceReq on arbitrary parent root, got %v", err)
	}

	if _, err := cli.ProjectOpen(ctx, workDir); err != nil {
		t.Fatalf("ProjectOpen: %v", err)
	}

	// Works with zero open sessions once registered via project/open.
	listRes, err := cli.FSList(ctx, protocol.FSListParams{Ref: ref})
	if err != nil {
		t.Fatalf("FSList: %v", err)
	}
	var names []string
	for _, e := range listRes.Entries {
		names = append(names, e.Name)
	}
	if !slices.Contains(names, "src") {
		t.Fatalf("expected src in root list, got %v", names)
	}

	readRes, err := cli.FSRead(ctx, protocol.FSReadParams{Ref: ref, Path: "src/main.go"})
	if err != nil {
		t.Fatalf("FSRead: %v", err)
	}
	if readRes.Text != "package main\n" || readRes.Hash == "" {
		t.Fatalf("unexpected FSRead result: %+v", readRes)
	}

	statRes, err := cli.FSStat(ctx, protocol.FSStatParams{Ref: ref, Path: "src/main.go", IncludeHash: true})
	if err != nil {
		t.Fatalf("FSStat: %v", err)
	}
	if statRes.Hash != readRes.Hash {
		t.Fatalf("FSStat hash %q != FSRead hash %q", statRes.Hash, readRes.Hash)
	}

	sbRes, err := cli.FSStatBatch(ctx, protocol.FSStatBatchParams{
		Ref:   ref,
		Paths: []string{"src/main.go", "src/missing.go"},
	})
	if err != nil {
		t.Fatalf("FSStatBatch: %v", err)
	}
	if sbRes.Entries["src/main.go"].Kind != "file" || !slices.Equal(sbRes.Missing, []string{"src/missing.go"}) {
		t.Fatalf("unexpected FSStatBatch: %+v", sbRes)
	}

	idxRes, err := cli.FSIndex(ctx, protocol.FSIndexParams{Ref: ref})
	if err != nil {
		t.Fatalf("FSIndex: %v", err)
	}
	if !slices.Contains(idxRes.Paths, "src/main.go") {
		t.Fatalf("expected src/main.go in FSIndex: %v", idxRes.Paths)
	}

	// Escape and protected-path rejections over JSON-RPC.
	if _, err := cli.FSRead(ctx, protocol.FSReadParams{Ref: ref, Path: "../secret.txt"}); !client.IsRPCErrorCode(err, protocol.ErrCodePermissionDenied) {
		t.Fatalf("expected ErrCodePermissionDenied on ../secret.txt, got %v", err)
	}
	if _, err := cli.FSList(ctx, protocol.FSListParams{Ref: ref, Path: ".sagittarius/trash"}); !client.IsRPCErrorCode(err, protocol.ErrCodeFSProtected) {
		t.Fatalf("expected ErrCodeFSProtected on .sagittarius/trash, got %v", err)
	}
}

func TestFSAuthzRemoteEscalation(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")

	srv, err := NewServer(ServerOptions{SkipLoginShellEnv: true})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })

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

	localRaw, _ := json.Marshal(protocol.FSListParams{Ref: protocol.FSRef{Root: "/tmp/local"}})
	remoteHostRaw, _ := json.Marshal(protocol.FSListParams{Ref: protocol.FSRef{HostID: "spark1", Root: "/home/rob/repo"}})
	remoteURIRaw, _ := json.Marshal(protocol.FSReadParams{Ref: protocol.FSRef{Root: "ssh://spark1/home/rob/repo"}, Path: "README.md"})

	if err := srv.authorize(tcpCtx(tlsca.CapRead), protocol.MethodFSList, localRaw); err != nil {
		t.Fatalf("CapRead should allow local fs/list, got %v", err)
	}
	for _, raw := range []json.RawMessage{remoteHostRaw, remoteURIRaw} {
		err := srv.authorize(tcpCtx(tlsca.CapRead), protocol.MethodFSList, raw)
		var rpcErr *jsonrpc.RPCError
		if !errors.As(err, &rpcErr) || rpcErr.Code != protocol.ErrCodeCapabilityRequired {
			t.Fatalf("CapRead on remote fs/* should require CapApprove, got %v", err)
		}
		if err := srv.authorize(tcpCtx(tlsca.CapApprove), protocol.MethodFSList, raw); err != nil {
			t.Fatalf("CapApprove (expands CapRead) should allow remote fs/*, got %v", err)
		}
	}

	// Mutating fs/* methods require CapApprove even on a local workspace.
	createRaw, _ := json.Marshal(protocol.FSCreateParams{Ref: protocol.FSRef{Root: "/tmp/local"}, Path: "a.txt", Kind: "file"})
	if err := srv.authorize(tcpCtx(tlsca.CapPrompt), protocol.MethodFSCreate, createRaw); !client.IsRPCErrorCode(err, protocol.ErrCodeCapabilityRequired) {
		t.Fatalf("CapPrompt should not allow fs/create, got %v", err)
	}
	if err := srv.authorize(tcpCtx(tlsca.CapApprove), protocol.MethodFSCreate, createRaw); err != nil {
		t.Fatalf("CapApprove should allow fs/create, got %v", err)
	}
}

func TestDaemonFSWriteFlagsLiveSessionFileStateStale(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")

	workDir := t.TempDir()
	realWork, err := filepath.EvalSymlinks(workDir)
	if err != nil {
		t.Fatal(err)
	}
	targetAbs := filepath.Join(realWork, "main.go")
	if err := os.WriteFile(targetAbs, []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	srv, err := NewServer(ServerOptions{SkipLoginShellEnv: true})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	c1, c2 := net.Pipe()
	go srv.ServeStream(ctx, c1)
	cli := client.New(c2)
	go func() { _ = cli.Serve(ctx) }()
	t.Cleanup(func() { _ = cli.Close() })

	if _, err := cli.Initialize(ctx, protocol.PeerInfo{Name: "fs-write-test", Version: "1"}); err != nil {
		t.Fatalf("Initialize: %v", err)
	}

	handle, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: realWork})
	if err != nil {
		t.Fatalf("SessionNew: %v", err)
	}

	srv.mu.Lock()
	ms := srv.sessions[handle.SessionID]
	srv.mu.Unlock()
	if ms == nil || ms.eng == nil || ms.eng.Runtime == nil {
		t.Fatal("expected live managedSession with Runtime")
	}
	fileState := ms.eng.Runtime.FileState()
	fileState.RecordRead("main", targetAbs)
	if _, stale := fileState.CheckStale("main", targetAbs); stale {
		t.Fatal("expected fresh agent read before user save")
	}

	// User saves main.go in the Desktop editor -> marks agent's read stale by "user"!
	ref := protocol.FSRef{Root: realWork}
	readRes, err := cli.FSRead(ctx, protocol.FSReadParams{Ref: ref, Path: "main.go"})
	if err != nil {
		t.Fatalf("FSRead: %v", err)
	}
	if _, err := cli.FSWrite(ctx, protocol.FSWriteParams{
		Ref:    ref,
		Path:   "main.go",
		Text:   "package main\n\nfunc userEdit() {}\n",
		EOL:    "lf",
		IfHash: readRes.Hash,
	}); err != nil {
		t.Fatalf("FSWrite: %v", err)
	}

	writer, stale := fileState.CheckStale("main", targetAbs)
	if !stale || writer != "user" {
		t.Fatalf("expected FileStateRegistry stale by \"user\", got stale=%v writer=%q", stale, writer)
	}
}

func TestDaemonFSStagedUploadLifecycleAndWorkspaceIsolation(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")

	workA, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	workB, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	srv, err := NewServer(ServerOptions{SkipLoginShellEnv: true})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	c1, c2 := net.Pipe()
	go srv.ServeStream(ctx, c1)
	cli := client.New(c2)
	go func() { _ = cli.Serve(ctx) }()
	t.Cleanup(func() { _ = cli.Close() })

	if _, err := cli.Initialize(ctx, protocol.PeerInfo{Name: "fs-upload-test", Version: "1"}); err != nil {
		t.Fatalf("Initialize: %v", err)
	}

	refA := protocol.FSRef{Root: workA}
	refB := protocol.FSRef{Root: workB}
	if _, err := cli.ProjectOpen(ctx, workA); err != nil {
		t.Fatalf("ProjectOpen(workA): %v", err)
	}
	if _, err := cli.ProjectOpen(ctx, workB); err != nil {
		t.Fatalf("ProjectOpen(workB): %v", err)
	}

	beginRes, err := cli.FSWriteBegin(ctx, protocol.FSWriteBeginParams{
		Ref:       refA,
		Path:      "assets/logo.bin",
		Mode:      0o644,
		Overwrite: false,
	})
	if err != nil {
		t.Fatalf("FSWriteBegin: %v", err)
	}

	// Cross-workspace chunk or commit with refB must be denied!
	if crossErr := cli.FSWriteChunk(ctx, protocol.FSWriteChunkParams{
		Ref:      refB,
		UploadID: beginRes.UploadID,
		Offset:   0,
		Data:     []byte("wrong-ws"),
	}); !client.IsRPCErrorCode(crossErr, protocol.ErrCodePermissionDenied) {
		t.Fatalf("cross-workspace FSWriteChunk err = %v, want ErrCodePermissionDenied", crossErr)
	}

	if err := cli.FSWriteChunk(ctx, protocol.FSWriteChunkParams{
		Ref:      refA,
		UploadID: beginRes.UploadID,
		Offset:   0,
		Data:     []byte("part-1:"),
	}); err != nil {
		t.Fatalf("FSWriteChunk(1): %v", err)
	}
	if err := cli.FSWriteChunk(ctx, protocol.FSWriteChunkParams{
		Ref:      refA,
		UploadID: beginRes.UploadID,
		Offset:   7,
		Data:     []byte("part-2"),
	}); err != nil {
		t.Fatalf("FSWriteChunk(2): %v", err)
	}
	commitRes, err := cli.FSWriteCommit(ctx, protocol.FSWriteCommitParams{
		Ref:      refA,
		UploadID: beginRes.UploadID,
	})
	if err != nil {
		t.Fatalf("FSWriteCommit: %v", err)
	}
	if commitRes.Entry.Size != 13 {
		t.Fatalf("committed size = %d, want 13", commitRes.Entry.Size)
	}
	gotBytes, err := os.ReadFile(filepath.Join(workA, "assets", "logo.bin"))
	if err != nil || string(gotBytes) != "part-1:part-2" {
		t.Fatalf("on-disk bytes = %q, err = %v", string(gotBytes), err)
	}
}

func TestDaemonConcurrentMultiSessionFSWriteNeverDeadlocks(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")

	workA, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	srv, err := NewServer(ServerOptions{SkipLoginShellEnv: true})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	c1, c2 := net.Pipe()
	go srv.ServeStream(ctx, c1)
	cli := client.New(c2)
	go func() { _ = cli.Serve(ctx) }()
	t.Cleanup(func() { _ = cli.Close() })

	if _, err := cli.Initialize(ctx, protocol.PeerInfo{Name: "fs-lock-test", Version: "1"}); err != nil {
		t.Fatalf("Initialize: %v", err)
	}

	refA := protocol.FSRef{Root: workA}

	// Open three live sessions on the same workspace so workspaceFileStateRegistries
	// locks >=3 distinct *tools.FileStateRegistry instances concurrently.
	for range 3 {
		if _, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: workA}); err != nil {
			t.Fatalf("SessionNew: %v", err)
		}
	}

	const workers = 16
	errCh := make(chan error, workers)
	for i := range workers {
		go func(idx int) {
			_, err := cli.FSWrite(ctx, protocol.FSWriteParams{
				Ref:  refA,
				Path: "shared.txt",
				Text: "payload",
				EOL:  "lf",
			})
			_ = idx
			errCh <- err
		}(i)
	}
	for range workers {
		if err := <-errCh; err != nil {
			t.Fatalf("concurrent FSWrite error: %v", err)
		}
	}
}

func TestDaemonFSTrashSweepWhenWorkspaceIsHome(t *testing.T) {
	home := t.TempDir()
	sagHome := filepath.Join(home, ".sagittarius")
	if err := os.MkdirAll(sagHome, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("SAGITTARIUS_HOME", sagHome)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")

	if err := os.WriteFile(filepath.Join(home, "notes.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	srv, err := NewServer(ServerOptions{SkipLoginShellEnv: true})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	c1, c2 := net.Pipe()
	go srv.ServeStream(ctx, c1)
	cli := client.New(c2)
	go func() { _ = cli.Serve(ctx) }()

	if _, err := cli.Initialize(ctx, protocol.PeerInfo{Name: "home-ws-test", Version: "1"}); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	if _, err := cli.ProjectOpen(ctx, home); err != nil {
		t.Fatalf("ProjectOpen(home): %v", err)
	}
	// Triggers maybeScheduleTrashSweep where storeReg.Project(home) returns (nil, nil).
	if _, err := cli.FSList(ctx, protocol.FSListParams{Ref: protocol.FSRef{Root: home}}); err != nil {
		t.Fatalf("FSList(home): %v", err)
	}
	_ = cli.Close()
	// Close waits for bgWg, ensuring the trash-sweep goroutine finished without panicking.
	if err := srv.Close(); err != nil {
		t.Fatalf("srv.Close: %v", err)
	}
}
