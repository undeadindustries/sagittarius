package bgproc

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"
)

// tailBytes bounds how much of a process log the viewer loads — only the last
// chunk is interesting and reading a multi-MiB log inline would stall the UI.
const tailBytes = 64 << 10

// maxRetainedLogs is how many exited-process logs we keep. Past this, the
// oldest log is unlinked so a long session cannot accumulate unbounded dead
// logs. The Process row stays in List() with an empty LogPath.
const maxRetainedLogs = 16

// ProcessStatus represents the state of a background process.
type ProcessStatus string

const (
	StatusRunning ProcessStatus = "running"
	StatusExited  ProcessStatus = "exited"
)

// Process represents a tracked background process.
type Process struct {
	PID       int
	PGID      int
	Command   string
	StartedAt time.Time
	Status    ProcessStatus
	ExitCode  int
	LogPath   string
}

// reaperInterval is how often the single reaper polls tracked PIDs for exit.
const reaperInterval = time.Second

// ProcessOps supplies host-specific liveness probing, termination, and log
// cleanup hooks when backgrounded processes execute on a remote Host. Nil
// functions fall back to the local operating system.
type ProcessOps struct {
	Alive  func(pid int) bool
	Kill   func(pid, pgid int) error
	Remove func(path string) error
}

// Manager tracks processes backgrounded during a session.
type Manager struct {
	mu        sync.RWMutex
	processes map[int]*Process
	ordered   []int
	// exitedWithLog is a FIFO of PIDs whose logs we still hold after exit.
	exitedWithLog []int
	ops           ProcessOps

	// One reaper goroutine watches every tracked PID, started lazily on the
	// first Register and cancelled by Close — replacing the previous
	// goroutine-per-PID pollers that never shut down on session teardown.
	ctx    context.Context
	stop   context.CancelFunc
	once   sync.Once
	reapWG sync.WaitGroup
	closed bool
}

// NewManager creates a new background process manager backed by local OS primitives.
func NewManager() *Manager {
	return NewManagerWithOps(ProcessOps{})
}

// NewManagerWithOps creates a background process manager with custom host process operations.
func NewManagerWithOps(ops ProcessOps) *Manager {
	if ops.Alive == nil {
		ops.Alive = processAlive
	}
	if ops.Kill == nil {
		ops.Kill = killProcess
	}
	if ops.Remove == nil {
		ops.Remove = os.Remove
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Manager{
		processes: make(map[int]*Process),
		ops:       ops,
		ctx:       ctx,
		stop:      cancel,
	}
}

// Register adds or updates a process in the registry.
func (m *Manager) Register(pid, pgid int, command, logPath string) {
	m.mu.Lock()
	if p, ok := m.processes[pid]; ok {
		p.Status = StatusRunning
		m.mu.Unlock()
		return
	}
	p := &Process{
		PID:       pid,
		PGID:      pgid,
		Command:   command,
		StartedAt: time.Now(),
		Status:    StatusRunning,
		LogPath:   logPath,
	}
	m.processes[pid] = p
	m.ordered = append(m.ordered, pid)
	if !m.closed {
		m.ensureReaperLocked()
	}
	m.mu.Unlock()
}

// ensureReaperLocked starts the single reaper goroutine exactly once.
// Caller must hold m.mu and verify !m.closed so WaitGroup.Go never races with
// Close's WaitGroup.Wait.
func (m *Manager) ensureReaperLocked() {
	m.once.Do(func() { m.reapWG.Go(m.reapLoop) })
}

// reapLoop polls all tracked PIDs until the manager is closed. A single
// goroutine watches every process (we poll with kill(pid, 0) because a
// backgrounded grandchild is not our direct child and cannot be Wait()ed).
func (m *Manager) reapLoop() {
	t := time.NewTicker(reaperInterval)
	defer t.Stop()
	for {
		select {
		case <-m.ctx.Done():
			return
		case <-t.C:
			m.reapOnce()
		}
	}
}

// reapOnce marks any running process whose PID has disappeared as exited.
func (m *Manager) reapOnce() {
	var evict []string
	m.mu.Lock()
	for _, pid := range m.ordered {
		p, ok := m.processes[pid]
		if !ok || p.Status != StatusRunning {
			continue
		}
		if !m.ops.Alive(pid) {
			p.markExited()
			if p.LogPath != "" {
				m.exitedWithLog = append(m.exitedWithLog, pid)
			}
		}
	}
	evict = m.evictExcessLogsLocked()
	m.mu.Unlock()
	m.removeLogs(evict)
}

func (m *Manager) evictExcessLogsLocked() []string {
	var evict []string
	for len(m.exitedWithLog) > maxRetainedLogs {
		oldPID := m.exitedWithLog[0]
		m.exitedWithLog = m.exitedWithLog[1:]
		p, ok := m.processes[oldPID]
		if !ok || p.LogPath == "" {
			continue
		}
		if m.logPathInUseLocked(p.LogPath, oldPID) {
			continue
		}
		evict = append(evict, p.LogPath)
		p.LogPath = ""
	}
	return evict
}

// logPathInUseLocked reports whether a still-running tracked process other
// than excludePID writes to path. A `&` child registered by the shell tool's
// captureJobs shares its parent shell's log file, so the parent exiting must
// not unlink a log the live child is still writing to.
func (m *Manager) logPathInUseLocked(path string, excludePID int) bool {
	if path == "" {
		return false
	}
	for pid, p := range m.processes {
		if pid == excludePID {
			continue
		}
		if p.Status == StatusRunning && p.LogPath == path {
			return true
		}
	}
	return false
}

func (m *Manager) removeLogs(paths []string) {
	for _, path := range paths {
		if path == "" {
			continue
		}
		_ = m.ops.Remove(path)
	}
}

// markExited records a vanished process. The real exit code is unavailable for
// grandchildren, so -1 is used (unchanged from the previous per-PID reaper).
func (p *Process) markExited() {
	p.Status = StatusExited
	p.ExitCode = -1
}

// Close stops the reaper goroutine and removes logs of processes already
// marked exited, skipping any log a still-running process shares. Running
// processes keep their logs — the startup sweep reclaims them after
// staleArtifactAge. Safe to call multiple times; tracked process records
// remain readable after close.
func (m *Manager) Close() error {
	m.mu.Lock()
	m.closed = true
	stop := m.stop
	m.mu.Unlock()
	if stop != nil {
		stop()
	}
	m.reapWG.Wait()

	var paths []string
	m.mu.Lock()
	for pid, p := range m.processes {
		if p.Status != StatusExited || p.LogPath == "" {
			continue
		}
		if m.logPathInUseLocked(p.LogPath, pid) {
			continue
		}
		paths = append(paths, p.LogPath)
		p.LogPath = ""
	}
	m.exitedWithLog = nil
	m.mu.Unlock()
	m.removeLogs(paths)
	return nil
}

// List returns a snapshot of all tracked processes.
func (m *Manager) List() []Process {
	m.mu.RLock()
	defer m.mu.RUnlock()
	res := make([]Process, 0, len(m.ordered))
	for _, pid := range m.ordered {
		if p, ok := m.processes[pid]; ok {
			res = append(res, *p)
		}
	}
	return res
}

// Get returns details for a specific process.
func (m *Manager) Get(pid int) (Process, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	p, ok := m.processes[pid]
	if !ok {
		return Process{}, false
	}
	return *p, true
}

// Kill attempts to terminate a tracked process.
func (m *Manager) Kill(pid int) error {
	// Copy the fields under the lock: the reaper mutates Status concurrently, so
	// reading p.* after releasing the lock would race.
	m.mu.RLock()
	p, ok := m.processes[pid]
	var status ProcessStatus
	var pgid int
	if ok {
		status = p.Status
		pgid = p.PGID
	}
	m.mu.RUnlock()
	if !ok {
		return fmt.Errorf("process %d not found", pid)
	}
	if status != StatusRunning {
		return nil
	}
	return m.ops.Kill(pid, pgid)
}

// Output reads the tail (last tailBytes) of the log file for the given process.
// LogPath is copied under the lock and the file I/O runs off-lock (AD-060), so
// the reaper never blocks on disk. Callers should invoke this from a tea.Cmd,
// not inline on the Bubble Tea Update goroutine.
func (m *Manager) Output(pid int) string {
	m.mu.RLock()
	p, ok := m.processes[pid]
	var logPath string
	if ok {
		logPath = p.LogPath
	}
	m.mu.RUnlock()
	if !ok || logPath == "" {
		return ""
	}
	f, err := os.Open(logPath)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	if fi, statErr := f.Stat(); statErr == nil && fi.Size() > tailBytes {
		if _, seekErr := f.Seek(-tailBytes, io.SeekEnd); seekErr != nil {
			return ""
		}
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}
