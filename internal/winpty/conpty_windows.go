//go:build windows

package winpty

import (
	"errors"
	"fmt"
	"os"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Spec configures a pseudoconsole child. Env nil inherits the parent
// environment; Rows/Cols must be non-zero.
type Spec struct {
	Path string
	Args []string
	Dir  string
	Env  []string
	Rows uint16
	Cols uint16
}

// ErrClosed is returned by Resize after Close.
var ErrClosed = errors.New("winpty: pseudoconsole closed")

// Process is a running pseudoconsole child. Read and Write may be used from
// different goroutines; Close may be called concurrently with Read to unblock
// it, and more than once.
type Process struct {
	in  *os.File // our write end of the console input pipe
	out *os.File // our read end of the console output pipe

	job windows.Handle
	pid int

	// mu guards hpc against Resize racing Close, and the process handle
	// against Close releasing it while Wait is blocked on it (waiting on a
	// closed, possibly recycled, handle is undefined).
	mu      sync.Mutex
	hpc     windows.Handle
	proc    windows.Handle
	closed  bool
	waiting bool

	closeOnce sync.Once
	closeErr  error
}

// Start creates a pseudoconsole of the requested size and launches spec in
// it. The child starts suspended, joins a KILL_ON_JOB_CLOSE job, and only then
// resumes, so not even its earliest descendants can escape the job.
func Start(spec Spec) (*Process, error) {
	if spec.Path == "" {
		return nil, errors.New("winpty: path is required")
	}
	if spec.Rows == 0 || spec.Cols == 0 {
		return nil, fmt.Errorf("winpty: invalid size %dx%d", spec.Cols, spec.Rows)
	}

	var inR, inW, outR, outW windows.Handle
	if err := windows.CreatePipe(&inR, &inW, nil, 0); err != nil {
		return nil, fmt.Errorf("winpty: input pipe: %w", err)
	}
	if err := windows.CreatePipe(&outR, &outW, nil, 0); err != nil {
		closeHandles(inR, inW)
		return nil, fmt.Errorf("winpty: output pipe: %w", err)
	}
	// conhost duplicates inR/outW; our copies of the console-side ends must be
	// closed once the child exists or the output pipe never reports EOF.
	defer closeHandles(inR, outW)

	var hpc windows.Handle
	if err := windows.CreatePseudoConsole(coord(spec.Rows, spec.Cols), inR, outW, 0, &hpc); err != nil {
		closeHandles(inW, outR)
		return nil, fmt.Errorf("winpty: create pseudoconsole: %w", err)
	}

	p := &Process{
		in:  os.NewFile(uintptr(inW), "winpty-in"),
		out: os.NewFile(uintptr(outR), "winpty-out"),
		hpc: hpc,
	}
	if err := p.spawn(spec); err != nil {
		// Close tears down the console, pipes, and any job created so far.
		if cErr := p.Close(); cErr != nil {
			return nil, errors.Join(err, cErr)
		}
		return nil, err
	}
	return p, nil
}

// spawn creates the job and the suspended child, assigns it, and resumes it.
func (p *Process) spawn(spec Spec) error {
	job, err := newKillOnCloseJob()
	if err != nil {
		return err
	}
	p.job = job

	attrs, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		return fmt.Errorf("winpty: attribute list: %w", err)
	}
	defer attrs.Delete()
	// PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE takes the HPCON value itself, not a
	// pointer to it. Reinterpreting the bits (rather than converting a
	// uintptr) keeps go vet's unsafeptr check satisfied; HPCON is allocated
	// by kernelbase, outside the Go heap, so the GC ignores it.
	hpcValue := *(*unsafe.Pointer)(unsafe.Pointer(&p.hpc))
	if err := attrs.Update(windows.PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE, hpcValue, unsafe.Sizeof(p.hpc)); err != nil {
		return fmt.Errorf("winpty: set pseudoconsole attribute: %w", err)
	}

	si := &windows.StartupInfoEx{ProcThreadAttributeList: attrs.List()}
	si.Cb = uint32(unsafe.Sizeof(*si))
	// Without STARTF_USESTDHANDLES, CreateProcess copies a redirected parent's
	// std handles (the daemon's log file) into a console child, and its output
	// bypasses the pseudoconsole entirely.
	si.Flags = windows.STARTF_USESTDHANDLES

	cmdLine, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(append([]string{spec.Path}, spec.Args...)))
	if err != nil {
		return fmt.Errorf("winpty: command line: %w", err)
	}
	var dir *uint16
	if spec.Dir != "" {
		if dir, err = windows.UTF16PtrFromString(spec.Dir); err != nil {
			return fmt.Errorf("winpty: working directory: %w", err)
		}
	}
	var envPtr *uint16
	if block := envBlock(spec.Env, os.Getenv(systemRootVar)); block != nil {
		envPtr = &block[0]
	}

	flags := uint32(windows.EXTENDED_STARTUPINFO_PRESENT | windows.CREATE_UNICODE_ENVIRONMENT | windows.CREATE_SUSPENDED)
	var pi windows.ProcessInformation
	if err := windows.CreateProcess(nil, cmdLine, nil, nil, false, flags, envPtr, dir, &si.StartupInfo, &pi); err != nil {
		return fmt.Errorf("winpty: start %q: %w", spec.Path, err)
	}
	defer closeHandles(pi.Thread)
	p.proc = pi.Process
	p.pid = int(pi.ProcessId)

	if err := windows.AssignProcessToJobObject(job, pi.Process); err != nil {
		// Never resume a child that escaped the job: it could outlive KillTree.
		if tErr := windows.TerminateProcess(pi.Process, 1); tErr != nil {
			err = errors.Join(err, tErr)
		}
		return fmt.Errorf("winpty: assign job: %w", err)
	}
	if _, err := windows.ResumeThread(pi.Thread); err != nil {
		return fmt.Errorf("winpty: resume: %w", err)
	}
	return nil
}

// newKillOnCloseJob creates an anonymous job whose processes all die when the
// last handle to it closes (including when this process crashes).
func newKillOnCloseJob() (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, fmt.Errorf("winpty: create job: %w", err)
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{
		BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{
			LimitFlags: windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE,
		},
	}
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		closeHandles(job)
		return 0, fmt.Errorf("winpty: configure job: %w", err)
	}
	return job, nil
}

// Read reads console output (VT sequences included).
func (p *Process) Read(b []byte) (int, error) { return p.out.Read(b) }

// Write sends keystrokes to the console input.
func (p *Process) Write(b []byte) (int, error) { return p.in.Write(b) }

// PID returns the child's process ID.
func (p *Process) PID() int { return p.pid }

// Wait blocks until the child exits and returns its exit code. The output
// pipe does not reach EOF on exit; callers Close afterwards to flush and
// unblock Read, exactly as they close a Unix PTY master after Wait.
func (p *Process) Wait() (int, error) {
	p.mu.Lock()
	if p.proc == 0 || p.waiting {
		p.mu.Unlock()
		return -1, fmt.Errorf("winpty: wait for %d: %w", p.pid, ErrClosed)
	}
	p.waiting = true
	h := p.proc
	p.mu.Unlock()

	code, err := waitExit(h, p.pid)

	p.mu.Lock()
	p.waiting = false
	if p.closed {
		// Close ran while we were blocked and deferred the release to us.
		closeHandles(p.proc)
		p.proc = 0
	}
	p.mu.Unlock()
	return code, err
}

func waitExit(h windows.Handle, pid int) (int, error) {
	if _, err := windows.WaitForSingleObject(h, windows.INFINITE); err != nil {
		return -1, fmt.Errorf("winpty: wait for %d: %w", pid, err)
	}
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return -1, fmt.Errorf("winpty: exit code of %d: %w", pid, err)
	}
	return int(code), nil
}

// coord converts a terminal size to a console COORD, clamping to int16 so an
// absurd caller-supplied size cannot wrap negative.
func coord(rows, cols uint16) windows.Coord {
	const maxCoord = 1<<15 - 1
	return windows.Coord{X: int16(min(cols, maxCoord)), Y: int16(min(rows, maxCoord))}
}

// Resize changes the pseudoconsole dimensions.
func (p *Process) Resize(rows, cols uint16) error {
	if rows == 0 || cols == 0 {
		return fmt.Errorf("winpty: invalid size %dx%d", cols, rows)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return ErrClosed
	}
	if err := windows.ResizePseudoConsole(p.hpc, coord(rows, cols)); err != nil {
		return fmt.Errorf("winpty: resize: %w", err)
	}
	return nil
}

// KillTree terminates the child and every descendant in its job.
func (p *Process) KillTree() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.job == 0 {
		return nil
	}
	if err := windows.TerminateJobObject(p.job, 1); err != nil {
		return fmt.Errorf("winpty: terminate job: %w", err)
	}
	return nil
}

// Close shuts the pseudoconsole (which flushes pending output and breaks the
// output pipe so a blocked Read returns), then releases the pipes, process,
// and job handles. Closing the job kills any descendants still running.
func (p *Process) Close() error {
	p.closeOnce.Do(func() {
		p.mu.Lock()
		p.closed = true
		hpc := p.hpc
		p.hpc = 0
		proc := windows.Handle(0)
		if !p.waiting {
			proc, p.proc = p.proc, 0
		}
		job := p.job
		p.job = 0
		p.mu.Unlock()
		// Close the host-side pipes BEFORE ClosePseudoConsole: Microsoft's
		// ConPTY contract warns that ClosePseudoConsole can block indefinitely
		// if the output pipe buffer is full and no reader is draining p.out.
		var errs []error
		for _, f := range []*os.File{p.in, p.out} {
			if f == nil {
				continue
			}
			if err := f.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
				errs = append(errs, err)
			}
		}
		if hpc != 0 {
			windows.ClosePseudoConsole(hpc)
		}
		for _, h := range []windows.Handle{proc, job} {
			if h == 0 {
				continue
			}
			if err := windows.CloseHandle(h); err != nil {
				errs = append(errs, err)
			}
		}
		p.closeErr = errors.Join(errs...)
	})
	return p.closeErr
}

// closeHandles releases handles on cleanup paths where a failure cannot be
// acted on beyond what the primary error already reports.
func closeHandles(hs ...windows.Handle) {
	for _, h := range hs {
		if h != 0 && h != windows.InvalidHandle {
			_ = windows.CloseHandle(h) // best-effort cleanup; see doc comment
		}
	}
}
