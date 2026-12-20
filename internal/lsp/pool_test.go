package lsp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime/pprof"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/diagnostics"
)

func countLines(t *testing.T, path string) int {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return 0
		}
		t.Fatalf("ReadFile: %v", err)
	}
	if len(b) == 0 {
		return 0
	}
	return bytes.Count(b, []byte("\n"))
}

// TestPoolGetOrCreateSingleStartPerKey asserts that concurrent GetOrCreate
// calls for the same (command, root) key start the server exactly once: the
// start happens off the pool mutex, but later callers must wait on the
// in-flight start's ready channel rather than racing to spawn their own.
func TestPoolGetOrCreateSingleStartPerKey(t *testing.T) {
	t.Setenv("LSP_FAKE_SERVER", "1")
	logPath := filepath.Join(t.TempDir(), "starts.log")
	t.Setenv("LSP_FAKE_SERVER_LOG", logPath)

	pool := NewPool()
	t.Cleanup(pool.Close)
	root := t.TempDir()
	spec := &diagnostics.ServerSpec{Command: os.Args[0]}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	const n = 10
	clients := make([]*Client, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			clients[i], errs[i] = pool.GetOrCreate(ctx, root, spec)
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("GetOrCreate[%d]: %v", i, err)
		}
	}
	for i := 1; i < n; i++ {
		if clients[i] != clients[0] {
			t.Fatalf("GetOrCreate returned distinct clients for the same key: [0]=%p [%d]=%p", clients[0], i, clients[i])
		}
	}

	if got := countLines(t, logPath); got != 1 {
		t.Fatalf("server start count = %d, want exactly 1", got)
	}
}

// TestPoolGetOrCreatePerRootKeys asserts that GetOrCreate keys clients by
// (command, root): the per-language module root threaded through Diagnoser
// must actually select (and start) a distinct server per root rather than
// reusing one server across nested modules.
func TestPoolGetOrCreatePerRootKeys(t *testing.T) {
	t.Setenv("LSP_FAKE_SERVER", "1")
	logPath := filepath.Join(t.TempDir(), "starts.log")
	t.Setenv("LSP_FAKE_SERVER_LOG", logPath)

	pool := NewPool()
	t.Cleanup(pool.Close)
	rootA := t.TempDir()
	rootB := t.TempDir()
	spec := &diagnostics.ServerSpec{Command: os.Args[0]}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	clientA, err := pool.GetOrCreate(ctx, rootA, spec)
	if err != nil {
		t.Fatalf("GetOrCreate(rootA): %v", err)
	}
	clientB, err := pool.GetOrCreate(ctx, rootB, spec)
	if err != nil {
		t.Fatalf("GetOrCreate(rootB): %v", err)
	}
	if clientA == clientB {
		t.Fatal("GetOrCreate returned the same client for two different roots")
	}

	if got := countLines(t, logPath); got != 2 {
		t.Fatalf("server start count = %d, want exactly 2 (one per root)", got)
	}
}

func TestPoolGetOrCreateHonorsContextCancelAndClose(t *testing.T) {
	t.Parallel()
	started := make(chan struct{})
	release := make(chan struct{})
	pool := NewPoolWithOptions(PoolOptions{
		StartProcess: func(ctx context.Context, rootDir string, env []string, command string, args []string) (*ProcessHandle, error) {
			close(started)
			<-release
			return nil, context.Canceled
		},
	})

	root := t.TempDir()
	spec := &diagnostics.ServerSpec{Command: "fake-lsp"}

	firstDone := make(chan struct{})
	go func() {
		defer close(firstDone)
		_, _ = pool.GetOrCreate(context.Background(), root, spec)
	}()
	<-started

	// Second caller waiting on entry.ready must unblock immediately when ctx cancels.
	waitCtx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := pool.GetOrCreate(waitCtx, root, spec); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("GetOrCreate with cancelled ctx err = %v, want context.DeadlineExceeded", err)
	}

	close(release)
	<-firstDone

	// Pool.Close is idempotent and rejects subsequent GetOrCreate calls without panicking.
	pool.Close()
	pool.Close()
	if _, err := pool.GetOrCreate(context.Background(), root, spec); !errors.Is(err, ErrServerClosed) {
		t.Fatalf("GetOrCreate after Close err = %v, want ErrServerClosed", err)
	}
	// When Go 1.27's experimental goroutineleak profile is enabled
	// (GOEXPERIMENT=goroutineleakprofile), confirm Pool.Close leaves zero leaked goroutines.
	if prof := pprof.Lookup("goroutineleak"); prof != nil && prof.Count() > 0 {
		var buf bytes.Buffer
		_ = prof.WriteTo(&buf, 2)
		t.Fatalf("goroutineleak profile reported %d leaked goroutines:\n%s", prof.Count(), buf.String())
	}
}

func TestPoolNotifyFilesChangedAndDiagnosticsWatchedFiles(t *testing.T) {
	watchedLog := filepath.Join(t.TempDir(), "watched.log")
	t.Setenv("LSP_FAKE_SERVER", "1")
	t.Setenv("LSP_FAKE_WATCHED_LOG", watchedLog)

	pool := NewPool()
	t.Cleanup(pool.Close)

	rootA := t.TempDir()
	rootB := t.TempDir()
	fileA1 := filepath.Join(rootA, "finance.py")
	fileA2 := filepath.Join(rootA, "server.py")
	fileB1 := filepath.Join(rootB, "unrelated.py")
	for _, f := range []string{fileA1, fileA2, fileB1} {
		if err := os.WriteFile(f, []byte("x = 1\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// NotifyFilesChanged on an empty pool must be a no-op (never spawns servers).
	pool.NotifyFilesChanged([]string{fileA1}, FileChangeCreated)
	if _, err := os.Stat(watchedLog); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("NotifyFilesChanged spawned or wrote to watched log when pool was empty")
	}

	spec := &diagnostics.ServerSpec{Command: os.Args[0], Args: []string{"-test.run=^$"}}
	clientA, err := pool.GetOrCreate(context.Background(), rootA, spec)
	if err != nil {
		t.Fatalf("GetOrCreate(rootA): %v", err)
	}

	// First Diagnostics call on fileA2 (version == 0) sends didChangeWatchedFiles(Created) before didOpen;
	// second call (didChange) does not duplicate the Created watched-file event.
	if _, err := clientA.Diagnostics(context.Background(), []string{fileA2}); err != nil {
		t.Fatalf("Diagnostics #1: %v", err)
	}
	if _, err := clientA.Diagnostics(context.Background(), []string{fileA2}); err != nil {
		t.Fatalf("Diagnostics #2: %v", err)
	}

	// Pool.NotifyFilesChanged forwards fileA1 (under rootA) and ignores fileB1 (outside rootA).
	// Also verify already-open fileA2 receives an updated didChange when modified on disk.
	if err := os.WriteFile(fileA2, []byte("TRIGGER_DIAG\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	pool.NotifyFilesChanged([]string{fileA1, fileA2, fileB1}, FileChangeCreated)

	clientA.mu.Lock()
	verAfterSync := clientA.docVersions[pathToURI(fileA2)]
	clientA.mu.Unlock()
	if verAfterSync != 3 {
		t.Fatalf("docVersions[fileA2] after NotifyFilesChanged = %d, want 3 (didOpen=1, didChange=2, sync=3)", verAfterSync)
	}

	// Close flushes stdin and waits for fake server exit so watchedLog is fully written.
	pool.Close()

	raw, err := os.ReadFile(watchedLog)
	if err != nil {
		t.Fatalf("read watchedLog: %v", err)
	}
	got := string(raw)
	wantA1 := fmt.Sprintf("1 %s", pathToURI(fileA1))
	wantA2 := fmt.Sprintf("1 %s", pathToURI(fileA2))
	if strings.Count(got, wantA2) != 2 {
		t.Fatalf("watchedLog = %q, want %q twice (first Diagnostics + NotifyFilesChanged)", got, wantA2)
	}
	if strings.Count(got, wantA1) != 1 {
		t.Fatalf("watchedLog = %q, want %q once from NotifyFilesChanged", got, wantA1)
	}
	if strings.Contains(got, pathToURI(fileB1)) {
		t.Fatalf("watchedLog = %q, must not include out-of-root %s", got, fileB1)
	}
	if isPathWithinRoot("/ws/app", "/ws/app/../other/a.py") {
		t.Fatal("isPathWithinRoot must reject uncleaned POSIX traversal path")
	}
}
