package toolhost

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/undeadindustries/sagittarius/internal/fswatch"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/internal/version"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

const (
	streamReadChunkBytes = 32 * 1024
	procStdinQueueCap    = 256
)

// ServerOptions configures a ToolHost proxy Server.
type ServerOptions struct {
	// Root is the required workspace directory this proxy serves.
	Root string
	// HomeDir overrides os.UserHomeDir() for scratch/skill-cache mounts in tests.
	HomeDir string
	// AllowUnconfined permits a client policy with BoundaryEnforced=false to
	// access paths outside Root. False by default (`sagittarius proxy` always
	// enforces os.Root confinement unless explicitly started unconfined).
	AllowUnconfined bool
	// AllowedRoots lists additional confined directories permitted by the host.
	AllowedRoots []string
	// BaseEnv overrides login-shell capture when non-nil (for fast unit tests).
	BaseEnv []string
	// HostVersion overrides version.String() in initialize responses.
	HostVersion string
}

// Server serves the Protocol v2 `host/*` RPC surface over a single JSON-RPC
// connection (typically `ssh` stdio).
type Server struct {
	opts     ServerOptions
	sandbox  *sandbox
	envCache *tools.EnvCache
	local    tools.LocalHost
	ws       *tools.Workspace

	policyMu sync.RWMutex
	initDone bool

	uploadsMu sync.Mutex
	uploads   map[string]*stagedUpload

	procsMu sync.Mutex
	procs   map[string]*managedProc
	nextSeq atomic.Uint64

	watchMu   sync.Mutex
	watcher   *fswatch.Watcher
	watchPump *hostWatchPump
}

type stagedUpload struct {
	root    *os.Root // nil only when unconfined
	tmpPath string   // rel to root when root != nil, else abs
	dstPath string   // rel to root when root != nil, else abs
	mode    fs.FileMode
	file    *os.File
}

type creditStream struct {
	mu     sync.Mutex
	cond   *sync.Cond
	credit int
	closed bool
}

func newCreditStream(initial int) *creditStream {
	cs := &creditStream{credit: initial}
	cs.cond = sync.NewCond(&cs.mu)
	return cs
}

func (c *creditStream) take(maxBytes int) (int, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for c.credit <= 0 && !c.closed {
		c.cond.Wait()
	}
	if c.closed {
		return 0, false
	}
	n := min(maxBytes, c.credit)
	c.credit -= n
	return n, true
}

func (c *creditStream) grant(n int) {
	if n <= 0 {
		return
	}
	c.mu.Lock()
	c.credit += n
	c.cond.Broadcast()
	c.mu.Unlock()
}

func (c *creditStream) close() {
	c.mu.Lock()
	c.closed = true
	c.cond.Broadcast()
	c.mu.Unlock()
}

type managedProc struct {
	id     string
	pid    int
	isPTY  bool
	pty    tools.PTYProcess
	stdinW io.WriteCloser
	cmd    *exec.Cmd

	streams map[string]*creditStream

	stdinMu      sync.Mutex
	stdinCond    *sync.Cond
	stdinQueue   [][]byte
	stdinEOF     bool
	stdinAborted bool
	stdinErr     error
	stdinDone    chan struct{}

	doneCh   chan struct{}
	exitCode int
	waitErr  error
}

// startStdinWriter launches a dedicated per-process FIFO writer goroutine so
// handleProcWrite never blocks jsonrpc.Conn's single notifyCh worker on kernel
// PTY or pipe input-buffer backpressure.
func (mp *managedProc) startStdinWriter() {
	if mp.stdinW == nil {
		return
	}
	mp.stdinCond = sync.NewCond(&mp.stdinMu)
	mp.stdinDone = make(chan struct{})
	w := mp.stdinW
	isPTY := mp.isPTY
	go func() {
		defer close(mp.stdinDone)
		for {
			mp.stdinMu.Lock()
			for len(mp.stdinQueue) == 0 && !mp.stdinEOF && !mp.stdinAborted {
				mp.stdinCond.Wait()
			}
			if mp.stdinAborted {
				mp.stdinQueue = nil
				mp.stdinMu.Unlock()
				if !isPTY {
					_ = w.Close()
				}
				return
			}
			if len(mp.stdinQueue) == 0 && mp.stdinEOF {
				mp.stdinMu.Unlock()
				if !isPTY {
					_ = w.Close()
				}
				return
			}
			chunk := mp.stdinQueue[0]
			mp.stdinQueue[0] = nil
			mp.stdinQueue = mp.stdinQueue[1:]
			if len(mp.stdinQueue) == 0 {
				if cap(mp.stdinQueue) > procStdinQueueCap {
					mp.stdinQueue = nil
				} else {
					mp.stdinQueue = mp.stdinQueue[:0]
				}
			}
			mp.stdinMu.Unlock()

			if _, err := w.Write(chunk); err != nil {
				mp.stdinMu.Lock()
				if mp.stdinErr == nil {
					mp.stdinErr = err
				}
				mp.stdinAborted = true
				mp.stdinQueue = nil
				mp.stdinMu.Unlock()
				if !isPTY {
					_ = w.Close()
				}
				return
			}
		}
	}()
}

func (mp *managedProc) enqueueStdin(data []byte) error {
	mp.stdinMu.Lock()
	defer mp.stdinMu.Unlock()
	if mp.stdinW == nil || mp.stdinEOF || mp.stdinAborted {
		if mp.stdinErr != nil {
			return mp.stdinErr
		}
		return os.ErrClosed
	}
	if len(data) == 0 {
		return nil
	}
	if len(mp.stdinQueue) >= procStdinQueueCap {
		return &jsonrpc.RPCError{
			Code:    jsonrpc.ErrInternal,
			Message: fmt.Sprintf("process %s stdin queue full", mp.id),
		}
	}
	mp.stdinQueue = append(mp.stdinQueue, slices.Clone(data))
	mp.stdinCond.Signal()
	return nil
}

func (mp *managedProc) closeStdin() {
	mp.stdinMu.Lock()
	if mp.stdinW != nil && !mp.isPTY && !mp.stdinEOF {
		mp.stdinEOF = true
		if mp.stdinCond != nil {
			mp.stdinCond.Broadcast()
		}
	}
	mp.stdinMu.Unlock()
}

func (mp *managedProc) abortStdin() {
	mp.stdinMu.Lock()
	w := mp.stdinW
	isPTY := mp.isPTY
	mp.stdinAborted = true
	mp.stdinQueue = nil
	if mp.stdinCond != nil {
		mp.stdinCond.Broadcast()
	}
	mp.stdinMu.Unlock()
	if w != nil && !isPTY {
		_ = w.Close()
	}
}

func canCreateSagittariusHome(home string) bool {
	if strings.TrimSpace(home) == "" {
		return false
	}
	return os.MkdirAll(filepath.Join(home, ".sagittarius"), 0o700) == nil
}

// NewServer constructs a confined ToolHost Server rooted at opts.Root.
func NewServer(opts ServerOptions) (*Server, error) {
	if strings.TrimSpace(opts.Root) == "" {
		return nil, errors.New("toolhost: workspace root is required")
	}
	home := strings.TrimSpace(opts.HomeDir)
	if home == "" {
		home, _ = os.UserHomeDir()
		if home == "" || !canCreateSagittariusHome(home) {
			if u, uErr := user.Current(); uErr == nil {
				if uHome := strings.TrimSpace(u.HomeDir); uHome != "" {
					home = uHome
				}
			}
		}
	}
	sbx, err := openSandbox(opts.Root, home, true, opts.AllowedRoots)
	if err != nil {
		return nil, err
	}
	if len(sbx.mounts) > 0 {
		sweepStaleTempFiles(sbx.mounts[0].root)
	}

	var envCache *tools.EnvCache
	var local tools.LocalHost
	if opts.BaseEnv != nil {
		local = tools.LocalHost{BaseEnv: slices.Clone(opts.BaseEnv)}
	} else {
		envCache = tools.NewEnvCache()
		local = envCache.HostFor(sbx.wsRoot)
	}
	srv := &Server{
		opts:     opts,
		sandbox:  sbx,
		envCache: envCache,
		local:    local,
		uploads:  make(map[string]*stagedUpload),
		procs:    make(map[string]*managedProc),
	}
	ws, err := tools.NewWorkspace(sbx.wsRoot, serverSymbolHost{LocalHost: local, srv: srv})
	if err != nil {
		_ = sbx.Close()
		return nil, err
	}
	srv.ws = ws
	return srv, nil
}

// Root returns the canonical workspace root served by s.
func (s *Server) Root() string {
	return s.sandbox.wsRoot
}

// Close releases os.Root descriptors, aborts uncommitted uploads, and kills
// any remaining child process groups.
func (s *Server) Close() error {
	s.cleanupAll()
	return s.sandbox.Close()
}

// Serve binds ToolHost RPC handlers onto rw and serves until ctx is cancelled
// or rw reaches EOF, cleaning up all uploads and child process groups before
// returning.
func (s *Server) Serve(ctx context.Context, rw io.ReadWriteCloser) error {
	conn := jsonrpc.New(rw)
	s.registerHandlers(conn)
	defer s.cleanupAll()
	err := conn.Serve(ctx)
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

func (s *Server) cleanupAll() {
	s.stopFSWatch()

	s.uploadsMu.Lock()
	uploads := s.uploads
	s.uploads = make(map[string]*stagedUpload)
	s.uploadsMu.Unlock()
	for _, up := range uploads {
		abortUpload(up)
	}

	s.procsMu.Lock()
	procs := make([]*managedProc, 0, len(s.procs))
	for _, p := range s.procs {
		procs = append(procs, p)
	}
	s.procsMu.Unlock()

	for _, p := range procs {
		for _, cs := range p.streams {
			cs.close()
		}
		p.abortStdin()
		if p.pty != nil {
			_ = p.pty.Close()
		}
		killProcessGroupHard(p.pid)
	}
}

func abortUpload(up *stagedUpload) {
	if up == nil {
		return
	}
	if up.file != nil {
		_ = up.file.Close()
	}
	if up.root != nil {
		_ = up.root.Remove(up.tmpPath)
	} else if up.tmpPath != "" {
		_ = os.Remove(up.tmpPath)
	}
}

func (s *Server) registerHandlers(conn *jsonrpc.Conn) {
	wrap := func(method string, fn jsonrpc.Handler) {
		conn.Handle(method, func(ctx context.Context, raw json.RawMessage) (res any, err error) {
			defer func() {
				if rec := recover(); rec != nil {
					slog.Error("toolhost handler panic recovered", "method", method, "panic", rec)
					err = &jsonrpc.RPCError{
						Code:    jsonrpc.ErrInternal,
						Message: fmt.Sprintf("internal proxy panic in %s", method),
					}
				}
			}()
			return fn(ctx, raw)
		})
	}

	wrap(protocol.MethodInitialize, s.handleInitialize)
	wrap(protocol.MethodHostInitialize, s.handleInitialize)
	wrap(protocol.MethodHostInfo, s.handleInfo)
	wrap(protocol.MethodHostEnv, s.handleEnv)
	wrap(protocol.MethodHostEnvRefresh, s.handleEnvRefresh)
	wrap(protocol.MethodHostLookPath, s.handleLookPath)
	wrap(protocol.MethodHostFSStat, s.handleStat)
	wrap(protocol.MethodHostFSLstat, s.handleLstat)
	wrap(protocol.MethodHostFSReadDir, s.handleReadDir)
	wrap(protocol.MethodHostFSEvalSymlinks, s.handleEvalSymlinks)
	wrap(protocol.MethodHostFSRead, s.handleRead)
	wrap(protocol.MethodHostFSWriteBegin, s.handleWriteBegin)
	wrap(protocol.MethodHostFSWriteChunk, s.handleWriteChunk)
	wrap(protocol.MethodHostFSWriteCommit, s.handleWriteCommit)
	wrap(protocol.MethodHostFSWriteAbort, s.handleWriteAbort)
	wrap(protocol.MethodHostFSMkdirAll, s.handleMkdirAll)
	wrap(protocol.MethodHostFSRemove, s.handleRemove)
	wrap(protocol.MethodHostFSRename, s.handleRename)
	wrap(protocol.MethodHostFSWalk, s.handleWalk)
	wrap(protocol.MethodHostFSWatch, func(ctx context.Context, raw json.RawMessage) (any, error) {
		return s.handleFSWatch(ctx, conn, raw)
	})
	wrap(protocol.MethodHostFSUnwatch, s.handleFSUnwatch)
	wrap(protocol.MethodHostSymbolsFind, s.handleSymbolsFind)
	wrap(protocol.MethodHostProcStart, func(ctx context.Context, raw json.RawMessage) (any, error) {
		return s.handleProcStart(ctx, conn, raw)
	})
	wrap(protocol.MethodHostProcWrite, s.handleProcWrite)
	wrap(protocol.MethodHostProcCloseStdin, s.handleProcCloseStdin)
	wrap(protocol.MethodHostProcResize, s.handleProcResize)
	wrap(protocol.MethodHostProcSignal, s.handleProcSignal)
	wrap(protocol.MethodHostProcWait, s.handleProcWait)
	wrap(protocol.MethodHostProcAck, s.handleProcAck)
}

func decodeParams[T any](raw json.RawMessage) (T, error) {
	var v T
	if len(raw) == 0 || string(raw) == "null" {
		return v, nil
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return v, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	return v, nil
}

func (s *Server) handleInitialize(ctx context.Context, raw json.RawMessage) (any, error) {
	in, err := decodeParams[protocol.HostInitializeParams](raw)
	if err != nil {
		return nil, err
	}
	if len(in.ProtocolVersions) > 0 && !slices.Contains(in.ProtocolVersions, protocol.ProtocolVersion) {
		return nil, &jsonrpc.RPCError{
			Code:    protocol.ErrCodeVersionMismatch,
			Message: fmt.Sprintf("unsupported protocol versions %v (host supports %d)", in.ProtocolVersions, protocol.ProtocolVersion),
		}
	}

	projectDir := normalizeHostProjectDir(in.Policy.ProjectDirName)
	s.policyMu.Lock()
	if s.opts.AllowUnconfined && !in.Policy.BoundaryEnforced {
		s.sandbox.enforce = false
	} else {
		s.sandbox.enforce = true
	}
	s.sandbox.protectedGlobs = slices.Clone(in.Policy.ProtectedGlobs)
	s.sandbox.projectDir = projectDir
	s.initDone = true
	s.policyMu.Unlock()
	if s.ws != nil {
		s.ws.SetProjectDirName(projectDir)
	}

	info, err := s.hostInfoPayload(ctx)
	if err != nil {
		return nil, err
	}
	hv := strings.TrimSpace(s.opts.HostVersion)
	if hv == "" {
		hv = version.String()
	}
	return protocol.HostInitializeResult{
		ProtocolVersion: protocol.ProtocolVersion,
		HostVersion:     hv,
		Capabilities: []string{
			protocol.HostCapFSWalk,
			protocol.HostCapFSWatch,
			protocol.HostCapSymbolsFind,
			protocol.HostCapProcPTY,
		},
		Info: info,
	}, nil
}

func (s *Server) hostInfoPayload(ctx context.Context) (protocol.HostInfoPayload, error) {
	info, err := s.local.Info(ctx)
	if err != nil {
		return protocol.HostInfoPayload{}, err
	}
	home := s.sandbox.homeDir
	if home == "" {
		home = info.Home
	}
	globalDir := s.sandbox.globalDir
	if globalDir == "" && home != "" {
		globalDir = filepath.Join(home, ".sagittarius")
	}
	tempDir := s.sandbox.tempDir
	if tempDir == "" {
		if globalDir != "" {
			tempDir = filepath.Join(globalDir, "tmp")
		} else {
			tempDir = os.TempDir()
		}
	}
	return protocol.HostInfoPayload{
		OS:        runtime.GOOS,
		Arch:      runtime.GOARCH,
		Hostname:  info.Hostname,
		Shell:     info.Shell,
		Home:      home,
		GlobalDir: globalDir,
		TempDir:   tempDir,
		User:      info.User,
		Root:      s.sandbox.wsRoot,
		HasGit:    info.HasGit,
		HasRg:     info.HasRg,
	}, nil
}

func (s *Server) handleInfo(ctx context.Context, _ json.RawMessage) (any, error) {
	return s.hostInfoPayload(ctx)
}

func (s *Server) handleEnv(ctx context.Context, _ json.RawMessage) (any, error) {
	env, err := s.local.Env(ctx)
	if err != nil {
		return nil, err
	}
	return protocol.HostEnvResult{Env: env}, nil
}

func (s *Server) handleEnvRefresh(ctx context.Context, _ json.RawMessage) (any, error) {
	if s.envCache != nil {
		env, err := s.envCache.Refresh(ctx, s.sandbox.wsRoot)
		if err != nil {
			return nil, err
		}
		return protocol.HostEnvResult{Env: env}, nil
	}
	return s.handleEnv(ctx, nil)
}

func (s *Server) handleLookPath(_ context.Context, raw json.RawMessage) (any, error) {
	in, err := decodeParams[protocol.HostLookPathParams](raw)
	if err != nil {
		return nil, err
	}
	p, err := s.local.LookPath(in.Env, in.Name)
	if err != nil {
		return nil, classifyFSError("lookPath", in.Name, fs.ErrNotExist)
	}
	return protocol.HostLookPathResult{Path: p}, nil
}

func toHostFileInfo(fi fs.FileInfo) protocol.HostFileInfo {
	return protocol.HostFileInfo{
		Name:    fi.Name(),
		Size:    fi.Size(),
		Mode:    uint32(fi.Mode()),
		ModUnix: fi.ModTime().Unix(),
		ModNano: int64(fi.ModTime().Nanosecond()),
		IsDir:   fi.IsDir(),
		Symlink: fi.Mode()&fs.ModeSymlink != 0,
	}
}

func (s *Server) handleStat(_ context.Context, raw json.RawMessage) (any, error) {
	in, err := decodeParams[protocol.HostPathParams](raw)
	if err != nil {
		return nil, err
	}
	s.policyMu.RLock()
	r, rel, err := s.sandbox.resolveMount(in.Path, false)
	s.policyMu.RUnlock()
	if err != nil {
		return nil, err
	}
	var fi fs.FileInfo
	if r != nil {
		fi, err = r.Stat(rel)
	} else {
		fi, err = os.Stat(rel)
	}
	if err != nil {
		return nil, classifyFSError("stat", in.Path, err)
	}
	return toHostFileInfo(fi), nil
}

func (s *Server) handleLstat(_ context.Context, raw json.RawMessage) (any, error) {
	in, err := decodeParams[protocol.HostPathParams](raw)
	if err != nil {
		return nil, err
	}
	s.policyMu.RLock()
	r, rel, err := s.sandbox.resolveMount(in.Path, false)
	s.policyMu.RUnlock()
	if err != nil {
		return nil, err
	}
	var fi fs.FileInfo
	if r != nil {
		fi, err = r.Lstat(rel)
	} else {
		fi, err = os.Lstat(rel)
	}
	if err != nil {
		return nil, classifyFSError("lstat", in.Path, err)
	}
	return toHostFileInfo(fi), nil
}

func (s *Server) handleReadDir(_ context.Context, raw json.RawMessage) (any, error) {
	in, err := decodeParams[protocol.HostPathParams](raw)
	if err != nil {
		return nil, err
	}
	s.policyMu.RLock()
	r, rel, err := s.sandbox.resolveMount(in.Path, false)
	s.policyMu.RUnlock()
	if err != nil {
		return nil, err
	}

	var entries []fs.DirEntry
	if r != nil {
		f, oErr := r.Open(rel)
		if oErr != nil {
			return nil, classifyFSError("readDir", in.Path, oErr)
		}
		entries, err = f.ReadDir(-1)
		_ = f.Close()
		if err != nil {
			return nil, classifyFSError("readDir", in.Path, err)
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	} else {
		entries, err = os.ReadDir(rel)
		if err != nil {
			return nil, classifyFSError("readDir", in.Path, err)
		}
	}

	out := make([]protocol.HostFileInfo, 0, len(entries))
	for _, d := range entries {
		fi, iErr := d.Info()
		if iErr != nil {
			out = append(out, protocol.HostFileInfo{
				Name:    d.Name(),
				Mode:    uint32(d.Type()),
				IsDir:   d.IsDir(),
				Symlink: d.Type()&fs.ModeSymlink != 0,
			})
			continue
		}
		out = append(out, toHostFileInfo(fi))
	}
	return protocol.HostReadDirResult{Entries: out}, nil
}

func (s *Server) handleEvalSymlinks(_ context.Context, raw json.RawMessage) (any, error) {
	in, err := decodeParams[protocol.HostPathParams](raw)
	if err != nil {
		return nil, err
	}
	s.policyMu.RLock()
	r, rel, err := s.sandbox.resolveMount(in.Path, false)
	mountAbs := s.sandbox.mountAbsForRoot(r)
	s.policyMu.RUnlock()
	if err != nil {
		return nil, err
	}

	if r != nil {
		if rel == "." {
			return protocol.HostEvalSymlinksResult{Path: mountAbs}, nil
		}
		// Confined Stat verifies every symlink component stays inside mountAbs.
		if _, sErr := r.Stat(rel); sErr != nil {
			return nil, classifyFSError("evalSymlinks", in.Path, sErr)
		}
		resolved, eErr := filepath.EvalSymlinks(filepath.Join(mountAbs, rel))
		if eErr != nil {
			return nil, classifyFSError("evalSymlinks", in.Path, eErr)
		}
		if _, ok := relWithin(mountAbs, resolved); !ok {
			return nil, rpcPermDenied(fmt.Sprintf("evalSymlinks %q resolved outside confined root", in.Path))
		}
		return protocol.HostEvalSymlinksResult{Path: resolved}, nil
	}

	resolved, eErr := filepath.EvalSymlinks(rel)
	if eErr != nil {
		return nil, classifyFSError("evalSymlinks", in.Path, eErr)
	}
	return protocol.HostEvalSymlinksResult{Path: resolved}, nil
}

func (s *Server) handleRead(_ context.Context, raw json.RawMessage) (any, error) {
	in, err := decodeParams[protocol.HostReadParams](raw)
	if err != nil {
		return nil, err
	}
	length := in.Length
	if length <= 0 || length > protocol.ToolHostChunkBytes {
		length = protocol.ToolHostChunkBytes
	}
	if in.Offset < 0 {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "negative offset"}
	}

	s.policyMu.RLock()
	r, rel, err := s.sandbox.resolveMount(in.Path, false)
	s.policyMu.RUnlock()
	if err != nil {
		return nil, err
	}

	var f *os.File
	if r != nil {
		f, err = r.Open(rel)
	} else {
		f, err = os.Open(rel)
	}
	if err != nil {
		return nil, classifyFSError("read", in.Path, err)
	}
	defer func() { _ = f.Close() }()

	fi, sErr := f.Stat()
	if sErr == nil && fi.IsDir() {
		return nil, classifyFSError("read", in.Path, fs.ErrInvalid)
	}
	if in.Offset > 0 {
		if _, err := f.Seek(in.Offset, io.SeekStart); err != nil {
			return nil, classifyFSError("seek", in.Path, err)
		}
	}

	buf := make([]byte, length+1)
	n, rErr := io.ReadFull(f, buf)
	if rErr != nil && !errors.Is(rErr, io.EOF) && !errors.Is(rErr, io.ErrUnexpectedEOF) {
		return nil, classifyFSError("read", in.Path, rErr)
	}
	eof := n <= length
	if n > length {
		n = length
	}
	return protocol.HostReadResult{
		Data: buf[:n],
		EOF:  eof,
	}, nil
}

func newUploadID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

const maxConfinedSymlinkHops = 40

// resolveConfinedMutateRel resolves intra-root symlinks component-by-component
// inside r (following the leaf only when followLeaf is true) and re-checks
// protected write policies on the resolved path. Any symlink hop inside wsRoot
// is checked directly against tools.IsProtectedEditPath without the
// isAllowedHostTrashWrite exemption so symlinks cannot target .sagittarius/trash.
func (s *Server) resolveConfinedMutateRel(r *os.Root, rel, origPath string, followLeaf bool) (string, error) {
	if r == nil || rel == "." {
		return rel, nil
	}
	s.policyMu.RLock()
	wsRoot := s.sandbox.wsRoot
	projectDir := s.sandbox.projectDirName()
	globs := slices.Clone(s.sandbox.protectedGlobs)
	var mountAbs string
	var isWorkspaceMount bool
	for _, m := range s.sandbox.mounts {
		if m.root == r {
			mountAbs = m.abs
			isWorkspaceMount = m.workspace
			break
		}
	}
	s.policyMu.RUnlock()

	slashRel := filepath.ToSlash(filepath.Clean(rel))
	queue := strings.Split(slashRel, "/")
	cur := make([]string, 0, len(queue))
	hops := 0
	hadSymlink := false

	for len(queue) > 0 {
		seg := queue[0]
		queue = queue[1:]
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			if len(cur) == 0 {
				return "", rpcPermDenied(fmt.Sprintf("%s: path escapes confined root", origPath))
			}
			cur = cur[:len(cur)-1]
			continue
		}

		isLeaf := len(queue) == 0
		candOS := filepath.Join(append(slices.Clone(cur), seg)...)

		if isLeaf && !followLeaf {
			if _, lErr := r.Lstat(candOS); lErr != nil {
				if isRootEscapeError(lErr) {
					return "", rpcPermDenied(fmt.Sprintf("%s: path escapes confined root", origPath))
				}
			}
			cur = append(cur, seg)
			break
		}

		lfi, lErr := r.Lstat(candOS)
		if lErr != nil {
			if isRootEscapeError(lErr) {
				return "", rpcPermDenied(fmt.Sprintf("%s: path escapes confined root", origPath))
			}
			if errors.Is(lErr, fs.ErrNotExist) || errors.Is(lErr, syscall.ENOTDIR) {
				cur = append(cur, seg)
				for len(queue) > 0 {
					rem := queue[0]
					queue = queue[1:]
					if rem == "" || rem == "." {
						continue
					}
					if rem == ".." {
						if len(cur) == 0 {
							return "", rpcPermDenied(fmt.Sprintf("%s: symlink escapes confined root", origPath))
						}
						cur = cur[:len(cur)-1]
						continue
					}
					cur = append(cur, rem)
				}
				break
			}
			return "", classifyFSError("resolve", origPath, lErr)
		}

		if lfi.Mode()&fs.ModeSymlink != 0 {
			hadSymlink = true
			hops++
			if hops > maxConfinedSymlinkHops {
				return "", rpcPermDenied(fmt.Sprintf("%s: too many symlink hops", origPath))
			}
			linkTarget, rlErr := r.Readlink(candOS)
			if rlErr != nil {
				return "", classifyFSError("resolve", origPath, rlErr)
			}
			targetSlash := filepath.ToSlash(linkTarget)
			if strings.HasPrefix(targetSlash, "/") || filepath.IsAbs(linkTarget) || (len(targetSlash) >= 2 && ((targetSlash[0] >= 'a' && targetSlash[0] <= 'z') || (targetSlash[0] >= 'A' && targetSlash[0] <= 'Z')) && targetSlash[1] == ':') {
				return "", rpcPermDenied(fmt.Sprintf("%s: symlink escapes confined root", origPath))
			}
			queue = append(strings.Split(targetSlash, "/"), queue...)
			continue
		}

		cur = append(cur, seg)
	}

	if len(cur) == 0 {
		return ".", nil
	}
	resolvedRel := filepath.Join(cur...)
	if isWorkspaceMount && mountAbs != "" {
		resolvedAbs := filepath.Join(mountAbs, resolvedRel)
		if hadSymlink {
			if tools.IsProtectedEditPathFor(wsRoot, resolvedAbs, projectDir, globs) {
				return "", rpcPermDenied(fmt.Sprintf("writing to protected path %q is not allowed", origPath))
			}
		} else if isProtectedHostWriteFor(wsRoot, resolvedAbs, projectDir, globs) {
			return "", rpcPermDenied(fmt.Sprintf("writing to protected path %q is not allowed", origPath))
		}
	}
	return resolvedRel, nil
}

func (s *Server) handleWriteBegin(_ context.Context, raw json.RawMessage) (any, error) {
	in, err := decodeParams[protocol.HostWriteBeginParams](raw)
	if err != nil {
		return nil, err
	}
	s.policyMu.RLock()
	r, rel, err := s.sandbox.resolveMount(in.Path, true)
	s.policyMu.RUnlock()
	if err != nil {
		return nil, err
	}
	if r != nil {
		rel, err = s.resolveConfinedMutateRel(r, rel, in.Path, true)
		if err != nil {
			return nil, err
		}
	}

	mode := fs.FileMode(in.Mode) & fs.ModePerm
	if mode == 0 {
		mode = 0o644
	}
	// Match os.WriteFile / LocalHost semantics: preserve existing file mode
	// (e.g. +x on scripts) when overwriting an existing file; apply in.Mode
	// only when creating a new file.
	var existingFI fs.FileInfo
	var statErr error
	if r != nil {
		existingFI, statErr = r.Stat(rel)
	} else {
		existingFI, statErr = os.Stat(rel)
	}
	if statErr == nil && !existingFI.IsDir() {
		mode = existingFI.Mode().Perm()
	}
	id := newUploadID()
	tmpName := ".sag-tmp-" + id
	var tmpPath string
	var f *os.File
	if r != nil {
		parent := filepath.Dir(rel)
		if parent == "." {
			tmpPath = tmpName
		} else {
			tmpPath = filepath.Join(parent, tmpName)
		}
		f, err = r.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	} else {
		tmpPath = filepath.Join(filepath.Dir(rel), tmpName)
		f, err = os.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	}
	if err != nil {
		return nil, classifyFSError("writeBegin", in.Path, err)
	}

	s.uploadsMu.Lock()
	s.uploads[id] = &stagedUpload{
		root:    r,
		tmpPath: tmpPath,
		dstPath: rel,
		mode:    mode,
		file:    f,
	}
	s.uploadsMu.Unlock()
	return protocol.HostWriteBeginResult{UploadID: id}, nil
}

func (s *Server) handleWriteChunk(_ context.Context, raw json.RawMessage) (any, error) {
	in, err := decodeParams[protocol.HostWriteChunkParams](raw)
	if err != nil {
		return nil, err
	}
	s.uploadsMu.Lock()
	up, ok := s.uploads[in.UploadID]
	s.uploadsMu.Unlock()
	if !ok {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "unknown uploadId"}
	}
	if len(in.Data) > 0 {
		if _, wErr := up.file.Write(in.Data); wErr != nil {
			return nil, classifyFSError("writeChunk", up.dstPath, wErr)
		}
	}
	return protocol.OKResult{OK: true}, nil
}

func (s *Server) handleWriteCommit(_ context.Context, raw json.RawMessage) (any, error) {
	in, err := decodeParams[protocol.HostUploadIDParams](raw)
	if err != nil {
		return nil, err
	}
	s.uploadsMu.Lock()
	up, ok := s.uploads[in.UploadID]
	if ok {
		delete(s.uploads, in.UploadID)
	}
	s.uploadsMu.Unlock()
	if !ok {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "unknown uploadId"}
	}

	if syncErr := up.file.Sync(); syncErr != nil {
		abortUpload(up)
		return nil, classifyFSError("writeCommit", up.dstPath, syncErr)
	}
	if closeErr := up.file.Close(); closeErr != nil {
		up.file = nil
		abortUpload(up)
		return nil, classifyFSError("writeCommit", up.dstPath, closeErr)
	}
	up.file = nil

	if up.root != nil {
		finalDst, dErr := s.resolveConfinedMutateRel(up.root, up.dstPath, up.dstPath, true)
		if dErr != nil {
			abortUpload(up)
			return nil, dErr
		}
		_ = up.root.Chmod(up.tmpPath, up.mode)
		if rErr := up.root.Rename(up.tmpPath, finalDst); rErr != nil {
			abortUpload(up)
			return nil, classifyFSError("writeCommit", finalDst, rErr)
		}
	} else {
		_ = os.Chmod(up.tmpPath, up.mode)
		if rErr := os.Rename(up.tmpPath, up.dstPath); rErr != nil {
			abortUpload(up)
			return nil, classifyFSError("writeCommit", up.dstPath, rErr)
		}
	}
	return protocol.OKResult{OK: true}, nil
}

func (s *Server) handleWriteAbort(_ context.Context, raw json.RawMessage) (any, error) {
	in, err := decodeParams[protocol.HostUploadIDParams](raw)
	if err != nil {
		return nil, err
	}
	s.uploadsMu.Lock()
	up, ok := s.uploads[in.UploadID]
	if ok {
		delete(s.uploads, in.UploadID)
	}
	s.uploadsMu.Unlock()
	if ok {
		abortUpload(up)
	}
	return protocol.OKResult{OK: true}, nil
}

func (s *Server) handleMkdirAll(_ context.Context, raw json.RawMessage) (any, error) {
	in, err := decodeParams[protocol.HostMkdirAllParams](raw)
	if err != nil {
		return nil, err
	}
	s.policyMu.RLock()
	r, rel, err := s.sandbox.resolveMount(in.Path, true)
	s.policyMu.RUnlock()
	if err != nil {
		return nil, err
	}
	mode := fs.FileMode(in.Mode) & fs.ModePerm
	if mode == 0 {
		mode = 0o755
	}
	if r != nil {
		if rel == "." {
			return protocol.OKResult{OK: true}, nil
		}
		rel, err = s.resolveConfinedMutateRel(r, rel, in.Path, true)
		if err != nil {
			return nil, err
		}
		err = r.MkdirAll(rel, mode)
	} else {
		err = os.MkdirAll(rel, mode)
	}
	if err != nil {
		return nil, classifyFSError("mkdirAll", in.Path, err)
	}
	return protocol.OKResult{OK: true}, nil
}

func (s *Server) handleRemove(_ context.Context, raw json.RawMessage) (any, error) {
	in, err := decodeParams[protocol.HostPathParams](raw)
	if err != nil {
		return nil, err
	}
	s.policyMu.RLock()
	r, rel, err := s.sandbox.resolveMount(in.Path, true)
	s.policyMu.RUnlock()
	if err != nil {
		return nil, err
	}
	if r != nil {
		if rel == "." {
			return nil, rpcPermDenied("cannot remove confined root directory")
		}
		rel, err = s.resolveConfinedMutateRel(r, rel, in.Path, false)
		if err != nil {
			return nil, err
		}
		err = r.Remove(rel)
	} else {
		err = os.Remove(rel)
	}
	if err != nil {
		return nil, classifyFSError("remove", in.Path, err)
	}
	return protocol.OKResult{OK: true}, nil
}

func (s *Server) handleRename(_ context.Context, raw json.RawMessage) (any, error) {
	in, err := decodeParams[protocol.HostRenameParams](raw)
	if err != nil {
		return nil, err
	}
	s.policyMu.RLock()
	oldRoot, oldRel, err := s.sandbox.resolveMount(in.OldPath, true)
	if err == nil {
		var newRoot *os.Root
		var newRel string
		newRoot, newRel, err = s.sandbox.resolveMount(in.NewPath, true)
		s.policyMu.RUnlock()
		if err != nil {
			return nil, err
		}
		if oldRoot != nil || newRoot != nil {
			if oldRoot != newRoot || oldRel == "." || newRel == "." {
				return nil, rpcPermDenied("rename across confined roots is not allowed")
			}
			oldRel, err = s.resolveConfinedMutateRel(oldRoot, oldRel, in.OldPath, false)
			if err != nil {
				return nil, err
			}
			newRel, err = s.resolveConfinedMutateRel(newRoot, newRel, in.NewPath, false)
			if err != nil {
				return nil, err
			}
			if rErr := oldRoot.Rename(oldRel, newRel); rErr != nil {
				return nil, classifyFSError("rename", in.NewPath, rErr)
			}
			return protocol.OKResult{OK: true}, nil
		}
		if rErr := os.Rename(oldRel, newRel); rErr != nil {
			return nil, classifyFSError("rename", in.NewPath, rErr)
		}
		return protocol.OKResult{OK: true}, nil
	}
	s.policyMu.RUnlock()
	return nil, err
}

type serverSymbolHost struct {
	tools.LocalHost
	srv *Server
}

func (h serverSymbolHost) Stat(p string) (fs.FileInfo, error) {
	r, _, relInMount, resolvedAbs, _, _, err := h.srv.resolveConfinedScanTarget("stat", p)
	if err != nil {
		return nil, err
	}
	if r != nil {
		return r.Stat(relInMount)
	}
	return os.Stat(resolvedAbs)
}

func (h serverSymbolHost) ReadFile(p string) ([]byte, error) {
	r, _, relInMount, resolvedAbs, _, _, err := h.srv.resolveConfinedScanTarget("read", p)
	if err != nil {
		return nil, err
	}
	if r != nil {
		return r.ReadFile(relInMount)
	}
	return os.ReadFile(resolvedAbs)
}

func (s *Server) resolveConfinedScanTarget(op, targetPath string) (mountRoot *os.Root, mountAbs, relInMount, resolvedAbs, wsRoot, projectDir string, err error) {
	s.policyMu.RLock()
	r, rel, rErr := s.sandbox.resolveMount(targetPath, false)
	mountAbs = s.sandbox.mountAbsForRoot(r)
	wsRoot = s.sandbox.wsRoot
	projectDir = s.sandbox.projectDirName()
	var abs string
	if rErr == nil {
		abs, rErr = s.sandbox.absForResolved(r, rel)
	}
	s.policyMu.RUnlock()
	if rErr != nil {
		return nil, "", "", "", "", "", rErr
	}

	if wsRoot != "" && tools.IsProtectedWritePathFor(wsRoot, abs, projectDir) {
		return nil, "", "", "", "", "", rpcPermDenied(fmt.Sprintf("%s %q: access to internal Sagittarius metadata is not allowed", op, targetPath))
	}

	if r != nil {
		if _, sErr := r.Stat(rel); sErr != nil {
			return nil, "", "", "", "", "", classifyFSError(op, targetPath, sErr)
		}
		resolved, eErr := filepath.EvalSymlinks(abs)
		if eErr != nil {
			return nil, "", "", "", "", "", classifyFSError(op, targetPath, eErr)
		}
		resolvedRel, ok := relWithin(mountAbs, resolved)
		if !ok {
			return nil, "", "", "", "", "", rpcPermDenied(fmt.Sprintf("%s %q resolved outside confined root", op, targetPath))
		}
		if wsRoot != "" && tools.IsProtectedWritePathFor(wsRoot, resolved, projectDir) {
			return nil, "", "", "", "", "", rpcPermDenied(fmt.Sprintf("%s %q: access to internal Sagittarius metadata is not allowed", op, targetPath))
		}
		return r, mountAbs, resolvedRel, resolved, wsRoot, projectDir, nil
	}

	resolved, eErr := filepath.EvalSymlinks(abs)
	if eErr != nil {
		return nil, "", "", "", "", "", classifyFSError(op, targetPath, eErr)
	}
	if wsRoot != "" && tools.IsProtectedWritePathFor(wsRoot, resolved, projectDir) {
		return nil, "", "", "", "", "", rpcPermDenied(fmt.Sprintf("%s %q: access to internal Sagittarius metadata is not allowed", op, targetPath))
	}
	return nil, "", "", resolved, wsRoot, projectDir, nil
}

func walkConfinedFiles(ctx context.Context, mountRoot *os.Root, mountAbs, walkRoot, wsRoot, projectDir string, skipDirs map[string]bool, maxEntries int) ([]string, error) {
	stopErr := errors.New("max entries reached")
	var out []string
	err := filepath.WalkDir(walkRoot, func(p string, d fs.DirEntry, walkErr error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			if p != walkRoot && (skipDirs[d.Name()] || (wsRoot != "" && tools.IsProtectedWritePathFor(wsRoot, p, projectDir))) {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			if mountRoot != nil {
				relToMount, ok := relWithin(mountAbs, p)
				if !ok {
					return nil
				}
				fi, sErr := mountRoot.Stat(relToMount)
				if sErr != nil || fi.IsDir() {
					return nil
				}
				targetAbs, eErr := filepath.EvalSymlinks(p)
				if eErr != nil {
					return nil
				}
				if _, ok := relWithin(mountAbs, targetAbs); !ok {
					return nil
				}
				if wsRoot != "" && tools.IsProtectedWritePathFor(wsRoot, targetAbs, projectDir) {
					return nil
				}
			} else if wsRoot != "" {
				if targetAbs, eErr := filepath.EvalSymlinks(p); eErr == nil && tools.IsProtectedWritePathFor(wsRoot, targetAbs, projectDir) {
					return nil
				}
			}
		}
		rel, relErr := filepath.Rel(walkRoot, p)
		if relErr != nil {
			return nil
		}
		out = append(out, filepath.ToSlash(rel))
		if maxEntries > 0 && len(out) >= maxEntries {
			return stopErr
		}
		return nil
	})
	if err != nil && !errors.Is(err, stopErr) {
		return nil, err
	}
	return out, nil
}

func (s *Server) handleWalk(ctx context.Context, raw json.RawMessage) (any, error) {
	in, err := decodeParams[protocol.HostWalkParams](raw)
	if err != nil {
		return nil, err
	}
	target := in.Root
	if strings.TrimSpace(target) == "" {
		target = s.sandbox.wsRoot
	}
	mountRoot, mountAbs, _, walkRoot, wsRoot, projectDir, err := s.resolveConfinedScanTarget("walk", target)
	if err != nil {
		return nil, err
	}
	skip := make(map[string]bool, len(in.SkipDirs))
	for _, d := range in.SkipDirs {
		skip[d] = true
	}
	files, err := walkConfinedFiles(ctx, mountRoot, mountAbs, walkRoot, wsRoot, projectDir, skip, in.MaxEntries)
	if err != nil {
		return nil, classifyFSError("walk", target, err)
	}
	return protocol.HostWalkResult{Files: files}, nil
}

func (s *Server) handleSymbolsFind(ctx context.Context, raw json.RawMessage) (any, error) {
	in, err := decodeParams[protocol.HostSymbolsFindParams](raw)
	if err != nil {
		return nil, err
	}
	_, _, _, searchAbs, _, _, err := s.resolveConfinedScanTarget("symbols.find", in.SearchPath)
	if err != nil {
		return nil, err
	}
	scanned, tags, truncated, err := tools.FindSymbolsLocal(ctx, s.ws, searchAbs, in.Symbol, in.Kind, in.MaxResults)
	if err != nil {
		return nil, classifyFSError("symbols.find", in.SearchPath, err)
	}
	wireTags := make([]protocol.HostSymbolTag, len(tags))
	for i, t := range tags {
		wireTags[i] = protocol.HostSymbolTag{
			Name:     t.Name,
			Kind:     t.Kind,
			Category: t.Category,
			Language: t.Language,
			Path:     t.Path,
			Line:     t.Line,
			Column:   t.Column,
		}
	}
	return protocol.HostSymbolsFindResult{
		ScannedFiles: scanned,
		Tags:         wireTags,
		Truncated:    truncated,
	}, nil
}

func (s *Server) handleProcStart(ctx context.Context, conn *jsonrpc.Conn, raw json.RawMessage) (any, error) {
	in, err := decodeParams[protocol.HostProcStartParams](raw)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.Path) == "" {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "process path is required"}
	}
	workDir := strings.TrimSpace(in.Dir)
	if workDir == "" {
		workDir = s.sandbox.wsRoot
	} else {
		s.policyMu.RLock()
		r, rel, rErr := s.sandbox.resolveMount(workDir, false)
		if rErr == nil {
			workDir, rErr = s.sandbox.absForResolved(r, rel)
		}
		s.policyMu.RUnlock()
		if rErr != nil {
			return nil, rErr
		}
	}

	env := in.Env
	if len(env) == 0 {
		env, _ = s.local.Env(ctx)
	}
	resolvedPath := in.Path
	if !strings.ContainsRune(resolvedPath, filepath.Separator) {
		if lp, lErr := s.local.LookPath(env, resolvedPath); lErr == nil {
			resolvedPath = lp
		}
	}

	procID := strings.TrimSpace(in.ProcID)
	if procID == "" {
		procID = fmt.Sprintf("p-%d", s.nextSeq.Add(1))
	}
	s.procsMu.Lock()
	if _, dup := s.procs[procID]; dup {
		s.procsMu.Unlock()
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: fmt.Sprintf("duplicate procId %q", procID)}
	}
	s.procsMu.Unlock()

	cmd := exec.Command(resolvedPath, in.Args...)
	cmd.Dir = workDir
	cmd.Env = slices.Clone(env)
	// wait is replaced by the PTY's own Wait when the PTY path starts the
	// process (cmd is then only a carrier for path/dir/env).
	wait := cmd.Wait

	mp := &managedProc{
		id:      procID,
		isPTY:   in.PTY,
		cmd:     cmd,
		streams: make(map[string]*creditStream),
		doneCh:  make(chan struct{}),
	}

	const ptyDrainIdleGrace = 250 * time.Millisecond
	const ptyDrainPollInterval = 25 * time.Millisecond

	var drainWG sync.WaitGroup
	var lastActivity atomic.Int64
	lastActivity.Store(time.Now().UnixNano())
	streamReader := func(streamName string, rc io.ReadCloser) {
		cs := newCreditStream(protocol.ToolHostStreamCreditBytes)
		mp.streams[streamName] = cs
		drainWG.Go(func() {
			defer func() { _ = rc.Close() }()
			buf := make([]byte, streamReadChunkBytes)
			for {
				allowance, ok := cs.take(streamReadChunkBytes)
				if !ok {
					return
				}
				n, rErr := rc.Read(buf[:allowance])
				if n > 0 {
					lastActivity.Store(time.Now().UnixNano())
					_ = conn.Notify(context.Background(), protocol.NotifyEvent, protocol.HostEvent{
						Type:   protocol.EventHostProcOutput,
						ProcID: procID,
						Stream: streamName,
						Data:   slices.Clone(buf[:n]),
					})
					lastActivity.Store(time.Now().UnixNano())
				}
				if n < allowance {
					cs.grant(allowance - n)
				}
				if rErr != nil {
					return
				}
			}
		})
	}

	if in.PTY {
		rows := in.Rows
		if rows == 0 {
			rows = 24
		}
		cols := in.Cols
		if cols == 0 {
			cols = 80
		}
		// Reuse LocalHost.StartPTY so the proxy gets the same per-OS terminal
		// (creack/pty on Unix, ConPTY in a kill-on-close job on Windows).
		pp, startErr := s.local.StartPTY(ctx, tools.ProcessSpec{
			Path: resolvedPath,
			Args: in.Args,
			Dir:  workDir,
			Env:  cmd.Env,
			Rows: rows,
			Cols: cols,
		})
		if startErr != nil {
			return nil, classifyFSError("proc.start", in.Path, startErr)
		}
		mp.pty = pp
		mp.stdinW = pp
		mp.pid = pp.PID()
		wait = pp.Wait
		streamReader("pty", io.NopCloser(pp))
	} else {
		configureProcGroup(cmd)
		if in.StdinOpen {
			stdinPipe, pErr := cmd.StdinPipe()
			if pErr != nil {
				return nil, pErr
			}
			mp.stdinW = stdinPipe
		}
		// Own the stdout/stderr os.Pipes rather than cmd.StdoutPipe/StderrPipe so
		// cmd.Wait() never prematurely closes the read end while streamReader is
		// still draining kernel-buffered tail output over SSH.
		var outR, outW, errR, errW *os.File
		cleanupPipes := func() {
			for _, f := range []*os.File{outR, outW, errR, errW} {
				if f != nil {
					_ = f.Close()
				}
			}
		}
		if in.CaptureOut {
			var pErr error
			outR, outW, pErr = os.Pipe()
			if pErr != nil {
				cleanupPipes()
				return nil, pErr
			}
			cmd.Stdout = outW
		}
		if in.CaptureErr {
			var pErr error
			errR, errW, pErr = os.Pipe()
			if pErr != nil {
				cleanupPipes()
				return nil, pErr
			}
			cmd.Stderr = errW
		}
		if startErr := cmd.Start(); startErr != nil {
			cleanupPipes()
			return nil, classifyFSError("proc.start", in.Path, startErr)
		}
		// Close parent's write ends immediately so streamReader observes EOF once
		// the child (and any inheriting descendants) close their descriptors.
		if outW != nil {
			_ = outW.Close()
		}
		if errW != nil {
			_ = errW.Close()
		}
		mp.pid = cmd.Process.Pid
		if outR != nil {
			streamReader("stdout", outR)
		}
		if errR != nil {
			streamReader("stderr", errR)
		}
	}

	mp.startStdinWriter()

	s.procsMu.Lock()
	s.procs[procID] = mp
	s.procsMu.Unlock()

	go func() {
		wErr := wait()
		mp.abortStdin()
		drainDone := make(chan struct{})
		go func() {
			drainWG.Wait()
			close(drainDone)
		}()
		if mp.pty != nil {
			// Let the PTY reader drain any kernel-buffered output until natural
			// EOF/EIO; only force-close the master if output goes idle after
			// exit (for example, a background child holding the slave fd open).
			lastActivity.Store(time.Now().UnixNano())
			ticker := time.NewTicker(ptyDrainPollInterval)
			defer ticker.Stop()
		drainLoop:
			for {
				select {
				case <-drainDone:
					break drainLoop
				case <-ticker.C:
					if time.Since(time.Unix(0, lastActivity.Load())) >= ptyDrainIdleGrace {
						_ = mp.pty.Close()
						break drainLoop
					}
				}
			}
			<-drainDone
			_ = mp.pty.Close()
		} else {
			<-drainDone
		}
		code := 0
		if wErr != nil {
			if c, ok := tools.ExitStatus(wErr); ok {
				code = c
			} else {
				code = -1
			}
		}
		mp.exitCode = code
		mp.waitErr = wErr
		// Emit EventHostProcExit BEFORE closing mp.doneCh so every output chunk
		// and the terminal exit notification are written to the wire ahead of
		// the proc.wait RPC response.
		_ = conn.Notify(context.Background(), protocol.NotifyEvent, protocol.HostEvent{
			Type:     protocol.EventHostProcExit,
			ProcID:   procID,
			ExitCode: code,
		})
		close(mp.doneCh)
	}()

	return protocol.HostProcStartResult{
		ProcID: procID,
		PID:    mp.pid,
	}, nil
}

func (s *Server) lookupProc(procID string) (*managedProc, error) {
	s.procsMu.Lock()
	mp, ok := s.procs[procID]
	s.procsMu.Unlock()
	if !ok {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: fmt.Sprintf("unknown procId %q", procID)}
	}
	return mp, nil
}

func (s *Server) handleProcWrite(_ context.Context, raw json.RawMessage) (any, error) {
	in, err := decodeParams[protocol.HostProcWriteParams](raw)
	if err != nil {
		return nil, err
	}
	mp, err := s.lookupProc(in.ProcID)
	if err != nil {
		return nil, err
	}
	if wErr := mp.enqueueStdin(in.Data); wErr != nil {
		return nil, classifyFSError("proc.write", in.ProcID, wErr)
	}
	return protocol.OKResult{OK: true}, nil
}

func (s *Server) handleProcCloseStdin(_ context.Context, raw json.RawMessage) (any, error) {
	in, err := decodeParams[protocol.HostProcIDParams](raw)
	if err != nil {
		return nil, err
	}
	mp, err := s.lookupProc(in.ProcID)
	if err != nil {
		return nil, err
	}
	mp.closeStdin()
	return protocol.OKResult{OK: true}, nil
}

func (s *Server) handleProcResize(_ context.Context, raw json.RawMessage) (any, error) {
	in, err := decodeParams[protocol.HostProcResizeParams](raw)
	if err != nil {
		return nil, err
	}
	mp, err := s.lookupProc(in.ProcID)
	if err != nil {
		return nil, err
	}
	resizer, ok := mp.pty.(tools.PTYResizer)
	if !mp.isPTY || !ok {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "process is not a PTY"}
	}
	if err := resizer.Resize(in.Rows, in.Cols); err != nil {
		return nil, err
	}
	return protocol.OKResult{OK: true}, nil
}

func (s *Server) handleProcSignal(_ context.Context, raw json.RawMessage) (any, error) {
	in, err := decodeParams[protocol.HostProcSignalParams](raw)
	if err != nil {
		return nil, err
	}
	pid := in.PID
	pgid := in.PGID
	if in.ProcID != "" {
		mp, lErr := s.lookupProc(in.ProcID)
		if lErr != nil {
			return nil, lErr
		}
		pid = mp.pid
		pgid = mp.pid
	}
	alive, sigErr := signalProcess(pid, pgid, in.Signal, in.Group)
	if sigErr != nil {
		return nil, sigErr
	}
	return protocol.HostProcSignalResult{OK: true, Alive: alive}, nil
}

func (s *Server) handleProcWait(ctx context.Context, raw json.RawMessage) (any, error) {
	in, err := decodeParams[protocol.HostProcIDParams](raw)
	if err != nil {
		return nil, err
	}
	mp, err := s.lookupProc(in.ProcID)
	if err != nil {
		return nil, err
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-mp.doneCh:
	}

	s.procsMu.Lock()
	delete(s.procs, in.ProcID)
	s.procsMu.Unlock()

	res := protocol.HostProcWaitResult{ExitCode: mp.exitCode}
	if mp.waitErr != nil && mp.exitCode == -1 {
		res.Error = mp.waitErr.Error()
	}
	return res, nil
}

func (s *Server) handleProcAck(_ context.Context, raw json.RawMessage) (any, error) {
	in, err := decodeParams[protocol.HostProcAckParams](raw)
	if err != nil {
		return nil, err
	}
	s.procsMu.Lock()
	mp, ok := s.procs[in.ProcID]
	s.procsMu.Unlock()
	if !ok {
		return protocol.OKResult{OK: true}, nil
	}
	if cs, exists := mp.streams[in.Stream]; exists {
		cs.grant(in.Bytes)
	}
	return protocol.OKResult{OK: true}, nil
}
