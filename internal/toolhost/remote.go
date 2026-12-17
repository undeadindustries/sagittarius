package toolhost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/undeadindustries/sagittarius/internal/symbols"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/internal/version"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

const (
	stdinWriteChunkBytes = 64 * 1024
	ackBatchThreshold    = 64 * 1024
)

// ErrHostUnavailable is returned when the underlying SSH/proxy connection
// drops before or during a ToolHost call.
var ErrHostUnavailable = errors.New("remote tool host unavailable")

// RemoteOptions configures a client-side RemoteHost connection.
type RemoteOptions struct {
	HostID        string
	LocalSudo     bool
	ClientVersion string
	Policy        protocol.HostPolicy
	// OnDisconnect is invoked asynchronously if the underlying connection ends.
	OnDisconnect func(error)
}

// RemoteHost implements tools.Host (plus RangeReader, Walker, SymbolFinder,
// and ProcessProbe) over a Protocol v2 JSON-RPC stream to `sagittarius proxy`.
type RemoteHost struct {
	conn       *jsonrpc.Conn
	rw         io.ReadWriteCloser
	cancelConn context.CancelFunc
	serveDone  chan struct{}
	serveErr   error

	hostID        string
	localSudo     bool
	hostVersion   string
	skewWarning   string
	capabilities  map[string]bool
	initInfo      protocol.HostInfoPayload
	droppedEvents atomic.Uint64

	procsMu     sync.Mutex
	procs       map[string]*remoteProcState
	nextProcSeq atomic.Uint64
	closed      atomic.Bool

	watchMu        sync.RWMutex
	fsWatchHandler func(protocol.HostEvent)
}

type remoteProcState struct {
	id      string
	streams map[string]*remoteStreamPipe
	exitCh  chan int
	exited  atomic.Bool
}

// Connect establishes a ToolHost session over rw and performs the
// host/initialize handshake.
func Connect(ctx context.Context, rw io.ReadWriteCloser, opts RemoteOptions) (*RemoteHost, error) {
	connCtx, cancel := context.WithCancel(context.Background())
	conn := jsonrpc.New(rw)

	rh := &RemoteHost{
		conn:         conn,
		rw:           rw,
		cancelConn:   cancel,
		serveDone:    make(chan struct{}),
		hostID:       strings.TrimSpace(opts.HostID),
		localSudo:    opts.LocalSudo,
		capabilities: make(map[string]bool),
		procs:        make(map[string]*remoteProcState),
	}
	// Client registers ONLY notification handling (never request handlers).
	conn.Handle(protocol.NotifyEvent, rh.handleNotify)

	go func() {
		serveErr := conn.Serve(connCtx)
		rh.serveErr = serveErr
		rh.closed.Store(true)
		rh.abortAllProcs(ErrHostUnavailable)
		close(rh.serveDone)
		if opts.OnDisconnect != nil && connCtx.Err() == nil {
			opts.OnDisconnect(serveErr)
		}
	}()

	cv := strings.TrimSpace(opts.ClientVersion)
	if cv == "" {
		cv = version.String()
	}
	var initRes protocol.HostInitializeResult
	err := conn.Call(ctx, protocol.MethodHostInitialize, protocol.HostInitializeParams{
		Role:             "toolhost",
		ProtocolVersions: []int{protocol.ProtocolVersion},
		ClientVersion:    cv,
		Policy:           opts.Policy,
	}, &initRes)
	if err != nil {
		_ = rh.Close()
		return nil, fmt.Errorf("toolhost initialize: %w", err)
	}
	rh.hostVersion = initRes.HostVersion
	rh.initInfo = initRes.Info
	for _, capName := range initRes.Capabilities {
		rh.capabilities[capName] = true
	}
	if cv != "" && initRes.HostVersion != "" && cv != initRes.HostVersion {
		rh.skewWarning = fmt.Sprintf("remote sagittarius proxy version %s differs from client %s", initRes.HostVersion, cv)
	}
	return rh, nil
}

// Close shuts down the JSON-RPC stream and wakes any blocked readers.
func (h *RemoteHost) Close() error {
	h.closed.Store(true)
	if h.cancelConn != nil {
		h.cancelConn()
	}
	var closeErr error
	if h.conn != nil {
		closeErr = h.conn.Close()
	}
	h.abortAllProcs(ErrHostUnavailable)
	<-h.serveDone
	return closeErr
}

// Done returns a channel that closes when the underlying JSON-RPC connection
// terminates (either via Close or an unexpected stream EOF/error).
func (h *RemoteHost) Done() <-chan struct{} {
	return h.serveDone
}

// ServeErr returns the error that terminated the JSON-RPC stream. Valid only
// after Done() has closed.
func (h *RemoteHost) ServeErr() error {
	<-h.serveDone
	return h.serveErr
}

// HostVersion returns the version string reported by the remote proxy.
func (h *RemoteHost) HostVersion() string { return h.hostVersion }

// VersionSkewWarning returns a human-readable skew notice when client and
// proxy versions differ, or "".
func (h *RemoteHost) VersionSkewWarning() string { return h.skewWarning }

// DroppedNotifications returns the count of unrecognized or malformed host
// notifications dropped by the client.
func (h *RemoteHost) DroppedNotifications() uint64 { return h.droppedEvents.Load() }

// SupportsFSWatch reports whether the connected proxy advertised HostCapFSWatch.
func (h *RemoteHost) SupportsFSWatch() bool {
	return h != nil && h.capabilities[protocol.HostCapFSWatch]
}

// SetFSWatchHandler installs or clears the callback invoked for remote
// EventHostFSChanged notifications.
func (h *RemoteHost) SetFSWatchHandler(fn func(protocol.HostEvent)) {
	if h == nil {
		return
	}
	h.watchMu.Lock()
	h.fsWatchHandler = fn
	h.watchMu.Unlock()
}

// WatchFS registers or replaces the remote proxy's focused filesystem watch targets.
func (h *RemoteHost) WatchFS(ctx context.Context, params protocol.HostFSWatchParams) (protocol.HostFSWatchResult, error) {
	var res protocol.HostFSWatchResult
	if err := h.conn.Call(ctx, protocol.MethodHostFSWatch, params, &res); err != nil {
		return protocol.HostFSWatchResult{}, h.mapError("fs.watch", "", err)
	}
	return res, nil
}

// UnwatchFS tears down the remote proxy's active filesystem watcher.
func (h *RemoteHost) UnwatchFS(ctx context.Context) error {
	var ok protocol.OKResult
	if err := h.conn.Call(ctx, protocol.MethodHostFSUnwatch, nil, &ok); err != nil {
		return h.mapError("fs.unwatch", "", err)
	}
	return nil
}

func (h *RemoteHost) handleNotify(_ context.Context, raw json.RawMessage) (any, error) {
	var ev protocol.HostEvent
	if err := json.Unmarshal(raw, &ev); err != nil {
		h.droppedEvents.Add(1)
		return nil, nil
	}
	if ev.Type == protocol.EventHostFSChanged {
		h.watchMu.RLock()
		fn := h.fsWatchHandler
		h.watchMu.RUnlock()
		if fn != nil {
			fn(ev)
		}
		return nil, nil
	}
	if ev.ProcID == "" {
		h.droppedEvents.Add(1)
		return nil, nil
	}
	h.procsMu.Lock()
	ps, ok := h.procs[ev.ProcID]
	h.procsMu.Unlock()
	if !ok {
		h.droppedEvents.Add(1)
		return nil, nil
	}

	switch ev.Type {
	case protocol.EventHostProcOutput:
		pipe, exists := ps.streams[ev.Stream]
		if !exists || len(ev.Data) > protocol.ToolHostStreamCreditBytes {
			h.droppedEvents.Add(1)
			return nil, nil
		}
		pipe.push(ev.Data)
	case protocol.EventHostProcExit:
		for _, pipe := range ps.streams {
			pipe.markEOF()
		}
		if ps.exited.CompareAndSwap(false, true) {
			ps.exitCh <- ev.ExitCode
			close(ps.exitCh)
		}
	default:
		h.droppedEvents.Add(1)
	}
	return nil, nil
}

func (h *RemoteHost) abortAllProcs(err error) {
	h.procsMu.Lock()
	procs := make([]*remoteProcState, 0, len(h.procs))
	for _, p := range h.procs {
		procs = append(procs, p)
	}
	h.procs = make(map[string]*remoteProcState)
	h.procsMu.Unlock()

	for _, p := range procs {
		for _, pipe := range p.streams {
			pipe.fail(err)
		}
		if p.exited.CompareAndSwap(false, true) {
			close(p.exitCh)
		}
	}
}

func (h *RemoteHost) mapError(op, path string, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if errors.Is(err, io.EOF) || h.closed.Load() {
		return fmt.Errorf("%s %s: %w", op, path, ErrHostUnavailable)
	}
	var rpcErr *jsonrpc.RPCError
	if errors.As(err, &rpcErr) {
		return &fs.PathError{Op: op, Path: path, Err: classifyRPCError(rpcErr)}
	}
	return err
}

// rpcHostError is the PathError payload for a proxy-side JSON-RPC failure.
// It exists so callers can match both the portable fs sentinel (errors.Is
// fs.ErrPermission / fs.ErrNotExist / ...) and the original *jsonrpc.RPCError
// (errors.As, client.IsRPCErrorCode). Without the RPCError in the chain a
// caller cannot tell "proxy predates this method" (ErrMethodNotFound, which
// must degrade to polling) from a real failure. Error() keeps the historical
// human-readable text so log lines and UI messages are unchanged.
type rpcHostError struct {
	sentinel error // optional fs sentinel; nil for unclassified failures
	text     string
	rpc      *jsonrpc.RPCError
}

func (e *rpcHostError) Error() string { return e.text }

// Unwrap exposes the fs sentinel (when classified) and the raw RPCError.
func (e *rpcHostError) Unwrap() []error {
	if e.sentinel == nil {
		return []error{e.rpc}
	}
	return []error{e.sentinel, e.rpc}
}

// classifyRPCError maps a proxy RPCError onto an fs sentinel using the code
// and the errorKind tag in Data (see confinement.go). Permission and
// unclassified failures keep the RPCError in the chain. not_exist / exist /
// invalid deliberately return the bare sentinel: legacy os.IsNotExist /
// os.IsExist only unwrap PathError one level and compare by identity, so any
// wrapper there would silently break existing callers.
func classifyRPCError(rpcErr *jsonrpc.RPCError) error {
	permission := &rpcHostError{
		sentinel: fs.ErrPermission,
		text:     fmt.Sprintf("%v: %s", fs.ErrPermission, rpcErr.Message),
		rpc:      rpcErr,
	}
	if rpcErr.Code == protocol.ErrCodePermissionDenied {
		return permission
	}
	if rawMap, ok := rpcErr.Data.(map[string]any); ok {
		switch rawMap["kind"] {
		case "permission", "confinement":
			return permission
		case "not_exist":
			return fs.ErrNotExist
		case "exist":
			return fs.ErrExist
		case "invalid":
			return fs.ErrInvalid
		}
	}
	return &rpcHostError{text: rpcErr.Message, rpc: rpcErr}
}

// Info returns the remote host's OS, home directory, and tool capabilities.
func (h *RemoteHost) Info(_ context.Context) (tools.HostInfo, error) {
	if h.closed.Load() {
		return tools.HostInfo{}, ErrHostUnavailable
	}
	isRemote := !h.localSudo
	hostID := h.hostID
	if h.localSudo {
		hostID = ""
	}
	return tools.HostInfo{
		OS:       h.initInfo.OS,
		Arch:     h.initInfo.Arch,
		Kernel:   h.initInfo.Kernel,
		Hostname: h.initInfo.Hostname,
		Shell:    h.initInfo.Shell,
		Home:     h.initInfo.Home,
		TempDir:  h.initInfo.TempDir,
		User:     h.initInfo.User,
		HasGit:   h.initInfo.HasGit,
		HasRg:    h.initInfo.HasRg,
		IsRemote: isRemote,
		HostID:   hostID,
	}, nil
}

// Env returns the remote host's login-shell environment snapshot.
func (h *RemoteHost) Env(ctx context.Context) ([]string, error) {
	var res protocol.HostEnvResult
	if err := h.conn.Call(ctx, protocol.MethodHostEnv, nil, &res); err != nil {
		return nil, h.mapError("env", "", err)
	}
	return res.Env, nil
}

// RefreshEnv forces a fresh login-shell environment capture on the remote host.
func (h *RemoteHost) RefreshEnv(ctx context.Context) ([]string, error) {
	var res protocol.HostEnvResult
	if err := h.conn.Call(ctx, protocol.MethodHostEnvRefresh, nil, &res); err != nil {
		return nil, h.mapError("env.refresh", "", err)
	}
	return res.Env, nil
}

// LookPath resolves name against env on the remote host.
func (h *RemoteHost) LookPath(env []string, name string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var res protocol.HostLookPathResult
	err := h.conn.Call(ctx, protocol.MethodHostLookPath, protocol.HostLookPathParams{
		Env:  env,
		Name: name,
	}, &res)
	if err != nil {
		return "", h.mapError("lookPath", name, err)
	}
	return res.Path, nil
}

// ReadFileRange reads up to length bytes from path starting at offset.
func (h *RemoteHost) ReadFileRange(path string, offset int64, length int) ([]byte, error) {
	if length <= 0 {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	var out []byte
	remaining := length
	curOffset := offset
	for remaining > 0 {
		chunkLen := min(remaining, protocol.ToolHostChunkBytes)
		var res protocol.HostReadResult
		err := h.conn.Call(ctx, protocol.MethodHostFSRead, protocol.HostReadParams{
			Path:   path,
			Offset: curOffset,
			Length: chunkLen,
		}, &res)
		if err != nil {
			return nil, h.mapError("read", path, err)
		}
		out = append(out, res.Data...)
		curOffset += int64(len(res.Data))
		remaining -= len(res.Data)
		if res.EOF || len(res.Data) == 0 {
			break
		}
	}
	return out, nil
}

// ReadFile reads the entire contents of path in 1 MiB chunks.
func (h *RemoteHost) ReadFile(path string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	var out []byte
	var offset int64
	for {
		var res protocol.HostReadResult
		err := h.conn.Call(ctx, protocol.MethodHostFSRead, protocol.HostReadParams{
			Path:   path,
			Offset: offset,
			Length: protocol.ToolHostChunkBytes,
		}, &res)
		if err != nil {
			return nil, h.mapError("read", path, err)
		}
		out = append(out, res.Data...)
		offset += int64(len(res.Data))
		if res.EOF || len(res.Data) == 0 {
			break
		}
	}
	return out, nil
}

// WriteFile writes data atomically to path on the remote host via staged
// 1 MiB chunks (temp file + fsync + rename).
func (h *RemoteHost) WriteFile(path string, data []byte, perm fs.FileMode) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	var begin protocol.HostWriteBeginResult
	err := h.conn.Call(ctx, protocol.MethodHostFSWriteBegin, protocol.HostWriteBeginParams{
		Path: path,
		Mode: uint32(perm),
	}, &begin)
	if err != nil {
		return h.mapError("write", path, err)
	}

	abort := func() {
		abortCtx, abortCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer abortCancel()
		var ok protocol.OKResult
		_ = h.conn.Call(abortCtx, protocol.MethodHostFSWriteAbort, protocol.HostUploadIDParams(begin), &ok)
	}

	for offset := 0; offset < len(data); offset += protocol.ToolHostChunkBytes {
		end := min(offset+protocol.ToolHostChunkBytes, len(data))
		var ok protocol.OKResult
		if cErr := h.conn.Call(ctx, protocol.MethodHostFSWriteChunk, protocol.HostWriteChunkParams{
			UploadID: begin.UploadID,
			Data:     data[offset:end],
		}, &ok); cErr != nil {
			abort()
			return h.mapError("write", path, cErr)
		}
	}

	var committed protocol.OKResult
	if cErr := h.conn.Call(ctx, protocol.MethodHostFSWriteCommit, protocol.HostUploadIDParams(begin), &committed); cErr != nil {
		abort()
		return h.mapError("write", path, cErr)
	}
	return nil
}

type remoteStagedUpload struct {
	host     *RemoteHost
	path     string
	uploadID string
}

func (u *remoteStagedUpload) WriteChunk(ctx context.Context, data []byte) error {
	for offset := 0; offset < len(data); offset += protocol.ToolHostChunkBytes {
		end := min(offset+protocol.ToolHostChunkBytes, len(data))
		var ok protocol.OKResult
		if err := u.host.conn.Call(ctx, protocol.MethodHostFSWriteChunk, protocol.HostWriteChunkParams{
			UploadID: u.uploadID,
			Data:     data[offset:end],
		}, &ok); err != nil {
			return u.host.mapError("writeChunk", u.path, err)
		}
	}
	return nil
}

func (u *remoteStagedUpload) Commit(ctx context.Context) error {
	var ok protocol.OKResult
	if err := u.host.conn.Call(ctx, protocol.MethodHostFSWriteCommit, protocol.HostUploadIDParams{
		UploadID: u.uploadID,
	}, &ok); err != nil {
		return u.host.mapError("writeCommit", u.path, err)
	}
	return nil
}

func (u *remoteStagedUpload) Abort(ctx context.Context) error {
	var ok protocol.OKResult
	if err := u.host.conn.Call(ctx, protocol.MethodHostFSWriteAbort, protocol.HostUploadIDParams{
		UploadID: u.uploadID,
	}, &ok); err != nil {
		return u.host.mapError("writeAbort", u.path, err)
	}
	return nil
}

// BeginStagedWrite implements tools.StagedWriter over host/fs.writeBegin|Chunk|Commit|Abort.
func (h *RemoteHost) BeginStagedWrite(ctx context.Context, path string, perm fs.FileMode) (tools.StagedUpload, error) {
	var begin protocol.HostWriteBeginResult
	if err := h.conn.Call(ctx, protocol.MethodHostFSWriteBegin, protocol.HostWriteBeginParams{
		Path: path,
		Mode: uint32(perm),
	}, &begin); err != nil {
		return nil, h.mapError("writeBegin", path, err)
	}
	return &remoteStagedUpload{
		host:     h,
		path:     path,
		uploadID: begin.UploadID,
	}, nil
}

// Stat returns FileInfo for path, following symlinks.
func (h *RemoteHost) Stat(path string) (fs.FileInfo, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var fi protocol.HostFileInfo
	if err := h.conn.Call(ctx, protocol.MethodHostFSStat, protocol.HostPathParams{Path: path}, &fi); err != nil {
		return nil, h.mapError("stat", path, err)
	}
	return remoteFileInfo{info: fi}, nil
}

// Lstat returns FileInfo for path without following symlinks.
func (h *RemoteHost) Lstat(path string) (fs.FileInfo, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var fi protocol.HostFileInfo
	if err := h.conn.Call(ctx, protocol.MethodHostFSLstat, protocol.HostPathParams{Path: path}, &fi); err != nil {
		return nil, h.mapError("lstat", path, err)
	}
	return remoteFileInfo{info: fi}, nil
}

// ReadDir reads directory entries for path.
func (h *RemoteHost) ReadDir(path string) ([]fs.DirEntry, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var res protocol.HostReadDirResult
	if err := h.conn.Call(ctx, protocol.MethodHostFSReadDir, protocol.HostPathParams{Path: path}, &res); err != nil {
		return nil, h.mapError("readDir", path, err)
	}
	out := make([]fs.DirEntry, len(res.Entries))
	for i, e := range res.Entries {
		out[i] = fs.FileInfoToDirEntry(remoteFileInfo{info: e})
	}
	return out, nil
}

// MkdirAll creates path and parents with perm.
func (h *RemoteHost) MkdirAll(path string, perm fs.FileMode) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var ok protocol.OKResult
	err := h.conn.Call(ctx, protocol.MethodHostFSMkdirAll, protocol.HostMkdirAllParams{
		Path: path,
		Mode: uint32(perm),
	}, &ok)
	return h.mapError("mkdirAll", path, err)
}

// Remove deletes path on the remote host.
func (h *RemoteHost) Remove(path string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var ok protocol.OKResult
	err := h.conn.Call(ctx, protocol.MethodHostFSRemove, protocol.HostPathParams{Path: path}, &ok)
	return h.mapError("remove", path, err)
}

// Rename atomically renames oldPath to newPath on the remote host.
func (h *RemoteHost) Rename(oldPath, newPath string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var ok protocol.OKResult
	err := h.conn.Call(ctx, protocol.MethodHostFSRename, protocol.HostRenameParams{
		OldPath: oldPath,
		NewPath: newPath,
	}, &ok)
	return h.mapError("rename", newPath, err)
}

// EvalSymlinks resolves symbolic links on the remote host.
func (h *RemoteHost) EvalSymlinks(path string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var res protocol.HostEvalSymlinksResult
	if err := h.conn.Call(ctx, protocol.MethodHostFSEvalSymlinks, protocol.HostPathParams{Path: path}, &res); err != nil {
		return "", h.mapError("evalSymlinks", path, err)
	}
	return res.Path, nil
}

// WalkFiles implements tools.Walker via the batched host/fs.walk accelerator.
func (h *RemoteHost) WalkFiles(ctx context.Context, root string, skipDirs map[string]bool, maxEntries int) ([]string, error) {
	skip := make([]string, 0, len(skipDirs))
	for k, v := range skipDirs {
		if v {
			skip = append(skip, k)
		}
	}
	var res protocol.HostWalkResult
	err := h.conn.Call(ctx, protocol.MethodHostFSWalk, protocol.HostWalkParams{
		Root:       root,
		SkipDirs:   skip,
		MaxEntries: maxEntries,
	}, &res)
	if err != nil {
		return nil, h.mapError("walk", root, err)
	}
	return res.Files, nil
}

// FindSymbols implements tools.SymbolFinder via the host/symbols.find accelerator.
func (h *RemoteHost) FindSymbols(ctx context.Context, searchPath, symbolQuery, kind string, maxResults int) (int, []symbols.Tag, bool, error) {
	var res protocol.HostSymbolsFindResult
	err := h.conn.Call(ctx, protocol.MethodHostSymbolsFind, protocol.HostSymbolsFindParams{
		SearchPath: searchPath,
		Symbol:     symbolQuery,
		Kind:       kind,
		MaxResults: maxResults,
	}, &res)
	if err != nil {
		return 0, nil, false, h.mapError("symbols.find", searchPath, err)
	}
	tags := make([]symbols.Tag, len(res.Tags))
	for i, wt := range res.Tags {
		tags[i] = symbols.Tag{
			Name:     wt.Name,
			Kind:     wt.Kind,
			Category: wt.Category,
			Language: wt.Language,
			Path:     wt.Path,
			Line:     wt.Line,
			Column:   wt.Column,
		}
	}
	return res.ScannedFiles, tags, res.Truncated, nil
}

// ProcessAlive implements tools.ProcessProbe using a signal-0 RPC probe.
func (h *RemoteHost) ProcessAlive(pid int) bool {
	if pid <= 0 || h.closed.Load() {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var res protocol.HostProcSignalResult
	err := h.conn.Call(ctx, protocol.MethodHostProcSignal, protocol.HostProcSignalParams{
		PID:    pid,
		Signal: 0,
	}, &res)
	return err == nil && res.Alive
}

// KillProcess implements tools.ProcessProbe for backgrounded processes on the host.
func (h *RemoteHost) KillProcess(pid, pgid int) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var res protocol.HostProcSignalResult
	err := h.conn.Call(ctx, protocol.MethodHostProcSignal, protocol.HostProcSignalParams{
		PID:    pid,
		PGID:   pgid,
		Signal: int(syscall.SIGTERM),
		Group:  pgid > 0,
	}, &res)
	return h.mapError("proc.signal", "", err)
}

// Command starts a non-PTY subprocess on the remote host bound to ctx.
func (h *RemoteHost) Command(ctx context.Context, spec tools.ProcessSpec) (tools.Process, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	procID := fmt.Sprintf("c-%d", h.nextProcSeq.Add(1))
	ps := &remoteProcState{
		id:      procID,
		streams: make(map[string]*remoteStreamPipe),
		exitCh:  make(chan int, 1),
	}
	var outPipe, errPipe *remoteStreamPipe
	if spec.Stdout != nil {
		outPipe = newRemoteStreamPipe(h, procID, "stdout")
		ps.streams["stdout"] = outPipe
	}
	if spec.Stderr != nil {
		errPipe = newRemoteStreamPipe(h, procID, "stderr")
		ps.streams["stderr"] = errPipe
	}
	// Register before calling host/proc.start so fast notifications arriving
	// ahead of the RPC response are never dropped.
	h.procsMu.Lock()
	h.procs[procID] = ps
	h.procsMu.Unlock()

	var startRes protocol.HostProcStartResult
	err := h.conn.Call(ctx, protocol.MethodHostProcStart, protocol.HostProcStartParams{
		ProcID:     procID,
		Path:       spec.Path,
		Args:       spec.Args,
		Dir:        spec.Dir,
		Env:        spec.Env,
		StdinOpen:  spec.Stdin != nil,
		CaptureOut: spec.Stdout != nil,
		CaptureErr: spec.Stderr != nil,
	}, &startRes)
	if err != nil {
		h.procsMu.Lock()
		delete(h.procs, procID)
		h.procsMu.Unlock()
		return nil, h.mapError("command", spec.Path, err)
	}

	if spec.Stdin != nil {
		go h.pumpStdin(ctx, procID, spec.Stdin)
	}

	var copyWG sync.WaitGroup
	if outPipe != nil {
		copyWG.Add(1)
		go func() {
			defer copyWG.Done()
			_, _ = io.Copy(spec.Stdout, outPipe)
		}()
	}
	if errPipe != nil {
		copyWG.Add(1)
		go func() {
			defer copyWG.Done()
			_, _ = io.Copy(spec.Stderr, errPipe)
		}()
	}

	stopCancelWatch := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			killCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var sigRes protocol.HostProcSignalResult
			_ = h.conn.Call(killCtx, protocol.MethodHostProcSignal, protocol.HostProcSignalParams{
				ProcID: procID,
				Signal: int(syscall.SIGKILL),
				Group:  true,
			}, &sigRes)
		case <-stopCancelWatch:
		}
	}()

	return &remoteProcess{
		host:            h,
		procID:          procID,
		state:           ps,
		copyWG:          &copyWG,
		stopCancelWatch: stopCancelWatch,
		ctx:             ctx,
	}, nil
}

func (h *RemoteHost) pumpStdin(ctx context.Context, procID string, r io.Reader) {
	buf := make([]byte, stdinWriteChunkBytes)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			var ok protocol.OKResult
			wErr := h.conn.Call(ctx, protocol.MethodHostProcWrite, protocol.HostProcWriteParams{
				ProcID: procID,
				Data:   slices.Clone(buf[:n]),
			}, &ok)
			if wErr != nil {
				return
			}
		}
		if err != nil {
			closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var ok protocol.OKResult
			_ = h.conn.Call(closeCtx, protocol.MethodHostProcCloseStdin, protocol.HostProcIDParams{ProcID: procID}, &ok)
			return
		}
	}
}

// StartPTY starts a PTY-attached subprocess on the remote host.
func (h *RemoteHost) StartPTY(ctx context.Context, spec tools.ProcessSpec) (tools.PTYProcess, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	procID := fmt.Sprintf("c-%d", h.nextProcSeq.Add(1))
	ptyPipe := newRemoteStreamPipe(h, procID, "pty")
	ps := &remoteProcState{
		id:      procID,
		streams: map[string]*remoteStreamPipe{"pty": ptyPipe},
		exitCh:  make(chan int, 1),
	}
	h.procsMu.Lock()
	h.procs[procID] = ps
	h.procsMu.Unlock()

	var startRes protocol.HostProcStartResult
	err := h.conn.Call(ctx, protocol.MethodHostProcStart, protocol.HostProcStartParams{
		ProcID:     procID,
		Path:       spec.Path,
		Args:       spec.Args,
		Dir:        spec.Dir,
		Env:        spec.Env,
		PTY:        true,
		Rows:       spec.Rows,
		Cols:       spec.Cols,
		StdinOpen:  true,
		CaptureOut: true,
	}, &startRes)
	if err != nil {
		h.procsMu.Lock()
		delete(h.procs, procID)
		h.procsMu.Unlock()
		return nil, h.mapError("startPTY", spec.Path, err)
	}

	return &remotePTYProcess{
		host:   h,
		procID: procID,
		pid:    startRes.PID,
		pipe:   ptyPipe,
		state:  ps,
	}, nil
}

type remoteProcess struct {
	host            *RemoteHost
	procID          string
	state           *remoteProcState
	copyWG          *sync.WaitGroup
	stopCancelWatch chan struct{}
	ctx             context.Context
	exitCode        int
	waitOnce        sync.Once
	waitErr         error
}

func (p *remoteProcess) Wait() error {
	p.waitOnce.Do(func() {
		defer close(p.stopCancelWatch)
		defer func() {
			p.host.procsMu.Lock()
			delete(p.host.procs, p.procID)
			p.host.procsMu.Unlock()
		}()

		waitCtx := context.Background()
		var res protocol.HostProcWaitResult
		err := p.host.conn.Call(waitCtx, protocol.MethodHostProcWait, protocol.HostProcIDParams{ProcID: p.procID}, &res)
		if err == nil {
			// Wait for the FIFO notification worker to deliver every queued
			// output chunk and the terminal EventHostProcExit (which calls
			// markEOF in wire order) before stopping the copiers or removing
			// the proc entry.
			select {
			case <-p.state.exitCh:
			case <-p.host.serveDone:
			}
		}
		for _, pipe := range p.state.streams {
			pipe.markEOF()
		}
		p.copyWG.Wait()

		if err != nil {
			p.exitCode = -1
			p.waitErr = p.host.mapError("wait", p.procID, err)
			return
		}
		p.exitCode = res.ExitCode
		if res.Error != "" {
			p.waitErr = errors.New(res.Error)
			return
		}
		if p.ctx.Err() != nil && res.ExitCode != 0 {
			p.waitErr = p.ctx.Err()
			return
		}
		if res.ExitCode != 0 {
			p.waitErr = &tools.ExitStatusError{Code: res.ExitCode}
		}
	})
	return p.waitErr
}

func (p *remoteProcess) ExitCode() int { return p.exitCode }

type remotePTYProcess struct {
	host     *RemoteHost
	procID   string
	pid      int
	pipe     *remoteStreamPipe
	state    *remoteProcState
	exitCode int
	waitOnce sync.Once
	waitErr  error
}

func (p *remotePTYProcess) Read(b []byte) (int, error) {
	return p.pipe.Read(b)
}

func (p *remotePTYProcess) Write(b []byte) (int, error) {
	if len(b) == 0 {
		return 0, nil
	}
	// Use a one-way FIFO JSON-RPC notification instead of a blocking Call so
	// interactive keystrokes stream over high-latency VPN/SSH/IAP links without
	// stalling character N+1 behind character N's round-trip reply.
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	err := p.host.conn.Notify(ctx, protocol.MethodHostProcWrite, protocol.HostProcWriteParams{
		ProcID: p.procID,
		Data:   slices.Clone(b),
	})
	if err != nil {
		return 0, p.host.mapError("pty.write", p.procID, err)
	}
	return len(b), nil
}

func (p *remotePTYProcess) Close() error {
	p.pipe.closeReader()
	return nil
}

func (p *remotePTYProcess) PID() int { return p.pid }

func (p *remotePTYProcess) Wait() error {
	p.waitOnce.Do(func() {
		defer func() {
			p.host.procsMu.Lock()
			delete(p.host.procs, p.procID)
			p.host.procsMu.Unlock()
		}()
		var res protocol.HostProcWaitResult
		err := p.host.conn.Call(context.Background(), protocol.MethodHostProcWait, protocol.HostProcIDParams{ProcID: p.procID}, &res)
		if err == nil {
			select {
			case <-p.state.exitCh:
			case <-p.host.serveDone:
			}
		}
		p.pipe.markEOF()
		if err != nil {
			p.exitCode = -1
			p.waitErr = p.host.mapError("pty.wait", p.procID, err)
			return
		}
		p.exitCode = res.ExitCode
		if res.Error != "" {
			p.waitErr = errors.New(res.Error)
			return
		}
		if res.ExitCode != 0 {
			p.waitErr = &tools.ExitStatusError{Code: res.ExitCode}
		}
	})
	return p.waitErr
}

func (p *remotePTYProcess) ExitCode() int { return p.exitCode }

func (p *remotePTYProcess) KillGroup() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var res protocol.HostProcSignalResult
	err := p.host.conn.Call(ctx, protocol.MethodHostProcSignal, protocol.HostProcSignalParams{
		ProcID: p.procID,
		Signal: int(syscall.SIGKILL),
		Group:  true,
	}, &res)
	return p.host.mapError("pty.killGroup", p.procID, err)
}

func (p *remotePTYProcess) Resize(rows, cols uint16) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var ok protocol.OKResult
	err := p.host.conn.Call(ctx, protocol.MethodHostProcResize, protocol.HostProcResizeParams{
		ProcID: p.procID,
		Rows:   rows,
		Cols:   cols,
	}, &ok)
	return p.host.mapError("pty.resize", p.procID, err)
}

type remoteStreamPipe struct {
	host   *RemoteHost
	stream string

	mu          sync.Mutex
	cond        *sync.Cond
	procID      string
	buf         bytes.Buffer
	pendingAck  int
	eof         bool
	closedLocal bool
	err         error
}

func newRemoteStreamPipe(host *RemoteHost, procID, stream string) *remoteStreamPipe {
	sp := &remoteStreamPipe{
		host:   host,
		procID: procID,
		stream: stream,
	}
	sp.cond = sync.NewCond(&sp.mu)
	return sp
}

func (s *remoteStreamPipe) push(data []byte) {
	s.mu.Lock()
	if !s.closedLocal && s.err == nil {
		_, _ = s.buf.Write(data)
		s.cond.Broadcast()
	}
	s.mu.Unlock()
}

func (s *remoteStreamPipe) markEOF() {
	s.mu.Lock()
	s.eof = true
	s.cond.Broadcast()
	s.mu.Unlock()
}

func (s *remoteStreamPipe) fail(err error) {
	s.mu.Lock()
	if s.err == nil {
		s.err = err
	}
	s.cond.Broadcast()
	s.mu.Unlock()
}

func (s *remoteStreamPipe) closeReader() {
	s.mu.Lock()
	s.closedLocal = true
	s.cond.Broadcast()
	s.mu.Unlock()
}

func (s *remoteStreamPipe) Read(p []byte) (int, error) {
	s.mu.Lock()
	for s.buf.Len() == 0 && !s.eof && !s.closedLocal && s.err == nil {
		s.cond.Wait()
	}
	if s.closedLocal {
		s.mu.Unlock()
		return 0, io.EOF
	}
	if s.buf.Len() > 0 {
		n, _ := s.buf.Read(p)
		s.pendingAck += n
		var ackBytes int
		procID := s.procID
		// Only replenish remote stream credit once ackBatchThreshold (64 KiB)
		// has been consumed from the 1 MiB credit window, avoiding a round-trip
		// ACK frame on every single echoed keystroke during interactive typing.
		if procID != "" && s.pendingAck >= ackBatchThreshold {
			ackBytes = s.pendingAck
			s.pendingAck = 0
		}
		s.mu.Unlock()
		if ackBytes > 0 {
			go s.sendAck(procID, ackBytes)
		}
		return n, nil
	}
	err := s.err
	s.mu.Unlock()
	if err != nil {
		return 0, err
	}
	return 0, io.EOF
}

func (s *remoteStreamPipe) sendAck(procID string, n int) {
	if s.host.closed.Load() || procID == "" || n <= 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// Use conn.Call instead of conn.Notify so host/proc.ack runs on the
	// server's concurrent handler pool out-of-band from the single FIFO
	// notifyCh worker and can never deadlock behind host/proc.write even on
	// older remote proxy binaries.
	var ok protocol.OKResult
	_ = s.host.conn.Call(ctx, protocol.MethodHostProcAck, protocol.HostProcAckParams{
		ProcID: procID,
		Stream: s.stream,
		Bytes:  n,
	}, &ok)
}

type remoteFileInfo struct {
	info protocol.HostFileInfo
}

func (r remoteFileInfo) Name() string       { return r.info.Name }
func (r remoteFileInfo) Size() int64        { return r.info.Size }
func (r remoteFileInfo) Mode() fs.FileMode  { return fs.FileMode(r.info.Mode) }
func (r remoteFileInfo) ModTime() time.Time { return time.Unix(r.info.ModUnix, r.info.ModNano) }
func (r remoteFileInfo) IsDir() bool        { return r.info.IsDir }
func (r remoteFileInfo) Sys() any           { return nil }
