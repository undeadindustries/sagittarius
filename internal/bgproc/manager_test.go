//go:build !windows

package bgproc

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

type fakeProcessOps struct {
	mu      sync.Mutex
	alive   map[int]bool
	removed map[string]bool
	polls   atomic.Int64
}

func newFakeProcessOps(pids ...int) *fakeProcessOps {
	alive := make(map[int]bool, len(pids))
	for _, pid := range pids {
		alive[pid] = true
	}
	return &fakeProcessOps{
		alive:   alive,
		removed: make(map[string]bool),
	}
}

func (f *fakeProcessOps) ops() ProcessOps {
	return ProcessOps{
		Alive: func(pid int) bool {
			f.polls.Add(1)
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.alive[pid]
		},
		Kill: func(pid, _ int) error {
			f.mu.Lock()
			delete(f.alive, pid)
			f.mu.Unlock()
			return nil
		},
		Remove: func(path string) error {
			f.mu.Lock()
			f.removed[path] = true
			f.mu.Unlock()
			return nil
		},
	}
}

func (f *fakeProcessOps) setAlive(pid int, ok bool) {
	f.mu.Lock()
	if ok {
		f.alive[pid] = true
	} else {
		delete(f.alive, pid)
	}
	f.mu.Unlock()
}

func (f *fakeProcessOps) isRemoved(path string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.removed[path]
}

func TestManager(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fake := newFakeProcessOps(1001)
		mgr := NewManagerWithOps(fake.ops())
		t.Cleanup(func() { _ = mgr.Close() })

		mgr.Register(1001, 1001, "sleep 2", "")

		if err := mgr.Kill(1001); err != nil {
			t.Fatal(err)
		}

		// Advance the fake clock by one reaper tick so the background reaper runs.
		time.Sleep(reaperInterval)
		synctest.Wait()

		p, ok := mgr.Get(1001)
		if !ok {
			t.Fatal("expected proc to still be in registry")
		}
		if p.Status != StatusExited {
			t.Fatalf("expected exited, got %s", p.Status)
		}
	})
}

// TestReaperIsSingleGoroutineAndStops asserts that registering N processes
// spawns a single reaper goroutine (one Alive poll per PID per tick, not N
// pollers) and that Close() waits for it to stop cleanly.
func TestReaperIsSingleGoroutineAndStops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const n = 5
		pids := []int{2001, 2002, 2003, 2004, 2005}
		fake := newFakeProcessOps(pids...)
		mgr := NewManagerWithOps(fake.ops())
		t.Cleanup(func() { _ = mgr.Close() })

		for _, pid := range pids {
			mgr.Register(pid, 0, "sleep", "")
		}
		if got := len(mgr.List()); got != n {
			t.Fatalf("List() len = %d, want %d", got, n)
		}

		// One tick with all N processes live should invoke Alive exactly N times.
		// A per-PID reaper design would spawn N tickers; verify exact poll count.
		time.Sleep(reaperInterval)
		synctest.Wait()
		if got := fake.polls.Load(); got != n {
			t.Fatalf("Alive polls after 1 tick = %d, want %d (single reaper)", got, n)
		}

		// Mark all processes dead and advance one tick.
		for _, pid := range pids {
			fake.setAlive(pid, false)
		}
		time.Sleep(reaperInterval)
		synctest.Wait()
		for _, p := range mgr.List() {
			if p.Status != StatusExited {
				t.Fatalf("pid %d status = %s, want exited", p.PID, p.Status)
			}
		}

		// Close stops and waits for the reaper goroutine; further ticks must not poll.
		if err := mgr.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		pollsAfterClose := fake.polls.Load()
		time.Sleep(3 * reaperInterval)
		synctest.Wait()
		if got := fake.polls.Load(); got != pollsAfterClose {
			t.Fatalf("reaper polled %d times after Close", got-pollsAfterClose)
		}
	})
}

func TestCloseRemovesExitedLogsKeepsRunning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const (
			runningPID = 3001
			deadPID    = 3002
			runningLog = "/fake/running.log"
			exitedLog  = "/fake/exited.log"
		)
		fake := newFakeProcessOps(runningPID)
		mgr := NewManagerWithOps(fake.ops())
		t.Cleanup(func() { _ = mgr.Close() })

		mgr.Register(runningPID, runningPID, "sleep 8", runningLog)
		mgr.Register(deadPID, 0, "true", exitedLog)

		time.Sleep(reaperInterval)
		synctest.Wait()

		if err := mgr.Close(); err != nil {
			t.Fatal(err)
		}
		if !fake.isRemoved(exitedLog) {
			t.Fatal("exited log was not removed on Close")
		}
		if fake.isRemoved(runningLog) {
			t.Fatal("running log was removed on Close")
		}
		p, ok := mgr.Get(deadPID)
		if !ok {
			t.Fatal("exited process row missing from List")
		}
		if p.LogPath != "" {
			t.Fatalf("exited LogPath = %q, want empty after Close", p.LogPath)
		}
	})
}

// TestSharedLogSurvivesParentExit covers the `&`-child case: captureJobs
// registers the child with the parent shell's log path, so the parent exiting
// must not unlink a log the live child is still writing to.
func TestSharedLogSurvivesParentExit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const (
			parentPID = 4001
			childPID  = 4002
			sharedLog = "/fake/shared.log"
		)
		fake := newFakeProcessOps(childPID)
		mgr := NewManagerWithOps(fake.ops())
		t.Cleanup(func() { _ = mgr.Close() })

		mgr.Register(parentPID, parentPID, "sleep 8 &", sharedLog)
		mgr.Register(childPID, 0, "sleep 8 & (& child)", sharedLog)

		time.Sleep(reaperInterval)
		synctest.Wait()

		if fake.isRemoved(sharedLog) {
			t.Fatal("shared log removed while the child is running")
		}
		if err := mgr.Close(); err != nil {
			t.Fatal(err)
		}
		if fake.isRemoved(sharedLog) {
			t.Fatal("Close removed a log the running child still writes to")
		}
		live, ok := mgr.Get(childPID)
		if !ok {
			t.Fatal("child process row missing")
		}
		if live.LogPath != sharedLog {
			t.Fatalf("child LogPath = %q, want %q", live.LogPath, sharedLog)
		}
	})
}

func TestRetainedLogsEvictOldest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fake := newFakeProcessOps()
		mgr := NewManagerWithOps(fake.ops())
		t.Cleanup(func() { _ = mgr.Close() })

		n := maxRetainedLogs + 1
		pids := make([]int, n)
		logs := make([]string, n)
		for i := range n {
			pids[i] = 5000 + i
			logs[i] = "/fake/log-" + strconv.Itoa(i) + ".log"
			mgr.Register(pids[i], 0, "true", logs[i])
		}

		time.Sleep(reaperInterval)
		synctest.Wait()

		if !fake.isRemoved(logs[0]) {
			t.Fatal("oldest log was not evicted")
		}
		oldest, ok := mgr.Get(pids[0])
		if !ok {
			t.Fatal("oldest process missing from List")
		}
		if oldest.LogPath != "" {
			t.Fatalf("evicted LogPath = %q, want empty", oldest.LogPath)
		}
		if oldest.Status != StatusExited {
			t.Fatalf("status = %s, want exited", oldest.Status)
		}
		for i := 1; i < n; i++ {
			if fake.isRemoved(logs[i]) {
				t.Fatalf("retained log %d was unexpectedly removed", i)
			}
			p, ok := mgr.Get(pids[i])
			if !ok || p.LogPath != logs[i] {
				t.Fatalf("pid %d LogPath = %q, want %q", pids[i], p.LogPath, logs[i])
			}
		}
	})
}

// TestOSProcessKillAndReapOnce exercises the real OS processAlive, killProcess,
// and os.Remove hooks with a single fast subprocess and direct reapOnce calls.
func TestOSProcessKillAndReapOnce(t *testing.T) {
	mgr := NewManager()
	t.Cleanup(func() { _ = mgr.Close() })

	cmd := exec.Command("sleep", "30")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	waited := false
	t.Cleanup(func() {
		if !waited {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})

	logPath := filepath.Join(t.TempDir(), "proc.log")
	if err := os.WriteFile(logPath, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}

	mgr.Register(pid, pid, "sleep 30", logPath)
	mgr.reapOnce()
	if p, ok := mgr.Get(pid); !ok || p.Status != StatusRunning {
		t.Fatalf("live proc status = (%v, %v), want running", p.Status, ok)
	}

	if err := mgr.Kill(pid); err != nil {
		t.Fatalf("Kill: %v", err)
	}
	_ = cmd.Wait()
	waited = true

	mgr.reapOnce()
	p, ok := mgr.Get(pid)
	if !ok || p.Status != StatusExited {
		t.Fatalf("killed proc status = (%v, %v), want exited", p.Status, ok)
	}

	if err := mgr.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := os.Stat(logPath); !os.IsNotExist(err) {
		t.Fatalf("exited log still present after Close: %v", err)
	}
}
