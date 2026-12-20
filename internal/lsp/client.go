package lsp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/undeadindustries/sagittarius/internal/diagnostics"
)

// ProcessHandle represents a started LSP server subprocess, either local or
// bridged over a remote Host.
type ProcessHandle struct {
	Stdin  io.WriteCloser
	Stdout io.ReadCloser
	Wait   func() error
	Kill   func() error
}

// StartProcessFunc launches an LSP server process in rootDir with env.
type StartProcessFunc func(ctx context.Context, rootDir string, env []string, command string, args []string) (*ProcessHandle, error)

// ReadFileFunc reads workspace file contents for textDocument/didOpen and didChange.
type ReadFileFunc func(path string) ([]byte, error)

// ClientOptions configures StartWithOptions.
type ClientOptions struct {
	Env          []string
	StartProcess StartProcessFunc
	ReadFile     ReadFileFunc
}

// clientMaxFrameBytes bounds a single server message read by the diagnostics
// client. Diagnostics payloads are small; the generous cap only exists so a
// corrupt Content-Length cannot trigger a multi-gigabyte allocation.
const clientMaxFrameBytes = 64 << 20

// ErrServerClosed indicates the LSP server closed its stdout stream before
// replying to an in-flight request.
var ErrServerClosed = errors.New("lsp: server closed connection")

// Client is a generic JSON-RPC over stdio LSP client.
type Client struct {
	proc     *ProcessHandle
	in       io.WriteCloser
	out      io.ReadCloser
	cancel   context.CancelFunc
	readFile ReadFileFunc
	doneCh   chan struct{}

	reqID atomic.Int64

	writeMu   sync.Mutex
	closeOnce sync.Once
	closeErr  error

	mu       sync.Mutex
	closed   bool
	pending  map[int64]chan *responseMsg
	diags    map[string][]diagnostics.Finding
	diagCond *sync.Cond
	// docVersions tracks per-URI LSP document versions, 0 meaning the URI
	// has never been opened. Guarded by mu, like diags.
	docVersions map[string]int
}

type requestMsg struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int64  `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type notifyMsg struct {
	JSONRPC string `json:"jsonrpc"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type responseMsg struct {
	JSONRPC string           `json:"jsonrpc"`
	ID      json.RawMessage  `json:"id,omitempty"`
	Result  json.RawMessage  `json:"result,omitempty"`
	Error   *json.RawMessage `json:"error,omitempty"`
	Method  string           `json:"method,omitempty"`
	Params  json.RawMessage  `json:"params,omitempty"`
}

func hasJSONRPCID(raw json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(raw))
	return trimmed != "" && trimmed != "null"
}

type diagParam struct {
	URI         string `json:"uri"`
	Diagnostics []struct {
		Range struct {
			Start struct {
				Line int `json:"line"`
			} `json:"start"`
		} `json:"range"`
		Severity int    `json:"severity"`
		Source   string `json:"source"`
		Message  string `json:"message"`
	} `json:"diagnostics"`
}

func resolveInEnvPATH(command string, env []string) string {
	if env == nil || command == "" || strings.ContainsRune(command, filepath.Separator) {
		return command
	}
	var pathEnv string
	for _, entry := range env {
		if runtime.GOOS == "windows" {
			if len(entry) >= 5 && strings.EqualFold(entry[:5], "PATH=") {
				pathEnv = entry[5:]
			}
		} else if after, ok := strings.CutPrefix(entry, "PATH="); ok {
			pathEnv = after
		}
	}
	for _, dir := range filepath.SplitList(pathEnv) {
		if dir == "" {
			dir = "."
		}
		candidates := []string{filepath.Join(dir, command)}
		if runtime.GOOS == "windows" && filepath.Ext(command) == "" {
			candidates = append(candidates,
				filepath.Join(dir, command+".exe"),
				filepath.Join(dir, command+".cmd"),
				filepath.Join(dir, command+".bat"),
			)
		}
		for _, candidate := range candidates {
			info, err := os.Stat(candidate)
			if err != nil || info.IsDir() {
				continue
			}
			if runtime.GOOS == "windows" || info.Mode()&0o111 != 0 {
				return candidate
			}
		}
	}
	return command
}

// Start launches the LSP server and sends the initialize request.
func Start(ctx context.Context, rootDir, command string, args ...string) (*Client, error) {
	return StartWithEnv(ctx, rootDir, nil, command, args...)
}

// StartWithEnv launches the LSP server with env (falling back to os.Environ()
// when env is nil) and sends the initialize request.
func StartWithEnv(ctx context.Context, rootDir string, env []string, command string, args ...string) (*Client, error) {
	return StartWithOptions(ctx, rootDir, ClientOptions{Env: env}, command, args...)
}

// StartWithOptions launches an LSP server using opts (falling back to local
// os/exec and os.ReadFile when StartProcess/ReadFile are nil).
func StartWithOptions(ctx context.Context, rootDir string, opts ClientOptions, command string, args ...string) (*Client, error) {
	procCtx, cancel := context.WithCancel(context.Background())
	starter := opts.StartProcess
	if starter == nil {
		starter = startLocalProcess
	}
	proc, err := starter(procCtx, rootDir, opts.Env, command, args)
	if err != nil {
		cancel()
		return nil, err
	}
	readFile := opts.ReadFile
	if readFile == nil {
		readFile = os.ReadFile
	}

	rootURI := pathToURI(rootDir)

	c := &Client{
		proc:        proc,
		in:          proc.Stdin,
		out:         proc.Stdout,
		cancel:      cancel,
		readFile:    readFile,
		doneCh:      make(chan struct{}),
		pending:     make(map[int64]chan *responseMsg),
		diags:       make(map[string][]diagnostics.Finding),
		docVersions: make(map[string]int),
	}
	c.diagCond = sync.NewCond(&c.mu)

	go c.readLoop()

	// Send initialize
	_, err = c.call(ctx, "initialize", map[string]any{
		"processId": os.Getpid(),
		"rootUri":   rootURI,
		"capabilities": map[string]any{
			"textDocument": map[string]any{
				"publishDiagnostics": map[string]any{},
			},
			"workspace": map[string]any{
				"didChangeWatchedFiles": map[string]any{
					"dynamicRegistration": false,
				},
			},
		},
	})
	if err != nil {
		if closeErr := c.Close(); closeErr != nil {
			slog.Debug("lsp: close after failed initialize", "error", closeErr)
		}
		return nil, err
	}

	// Send initialized
	if err := c.notify("initialized", map[string]any{}); err != nil {
		if closeErr := c.Close(); closeErr != nil {
			slog.Debug("lsp: close after failed initialized notify", "error", closeErr)
		}
		return nil, err
	}

	return c, nil
}

func startLocalProcess(ctx context.Context, rootDir string, env []string, command string, args []string) (*ProcessHandle, error) {
	resolved := resolveInEnvPATH(command, env)
	cmd := exec.CommandContext(ctx, resolved, args...)
	cmd.Dir = rootDir
	if env != nil {
		cmd.Env = slices.Clone(env)
	} else {
		cmd.Env = os.Environ()
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &ProcessHandle{
		Stdin:  in,
		Stdout: out,
		Wait:   cmd.Wait,
		Kill: func() error {
			if cmd.Process != nil {
				return cmd.Process.Kill()
			}
			return nil
		},
	}, nil
}

// closeTimeout bounds how long Close waits for the server to exit on its own
// after a shutdown/exit handshake before force-killing the process.
const closeTimeout = 2 * time.Second

// Close asks the server to shut down cleanly (the "shutdown" request followed
// by the "exit" notification, per the LSP spec) before tearing down the
// process. Canceling the process context first — the previous behavior —
// sends SIGKILL immediately, so cmd.Wait() always reported a kill error even
// on an orderly exit. If the server doesn't exit within closeTimeout, the
// process context is canceled to force-kill it.
func (c *Client) Close() error {
	c.closeOnce.Do(func() {
		shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), closeTimeout)
		_, _ = c.call(shutdownCtx, "shutdown", nil) // best effort
		cancelShutdown()
		_ = c.notify("exit", nil) // best effort
		c.writeMu.Lock()
		_ = c.in.Close()
		c.writeMu.Unlock()

		waitErr := make(chan error, 1)
		go func() {
			if c.proc != nil && c.proc.Wait != nil {
				waitErr <- c.proc.Wait()
				return
			}
			waitErr <- nil
		}()

		timer := time.NewTimer(closeTimeout)
		defer timer.Stop()
		select {
		case err := <-waitErr:
			c.cancel()
			c.closeErr = err
		case <-timer.C:
			c.cancel()
			if c.proc != nil && c.proc.Kill != nil {
				_ = c.proc.Kill()
			}
			c.closeErr = <-waitErr
		}
	})
	return c.closeErr
}

func (c *Client) writeFrame(payload []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return WriteFrame(c.in, payload)
}

func (c *Client) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := c.reqID.Add(1)
	req := requestMsg{
		JSONRPC: "2.0",
		ID:      id,
		Method:  method,
		Params:  params,
	}
	b, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}

	ch := make(chan *responseMsg, 1)
	c.mu.Lock()
	c.pending[id] = ch
	c.mu.Unlock()

	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()

	if err := c.writeFrame(b); err != nil {
		if errors.Is(err, syscall.EPIPE) || errors.Is(err, os.ErrClosed) || !c.Alive() {
			return nil, fmt.Errorf("%w: %w", ErrServerClosed, err)
		}
		return nil, err
	}

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-c.doneCh:
		return nil, ErrServerClosed
	case res := <-ch:
		if res.Error != nil {
			return nil, fmt.Errorf("lsp error: %s", string(*res.Error))
		}
		return res.Result, nil
	}
}

// Alive reports whether the LSP server stdout read loop is still running.
func (c *Client) Alive() bool {
	if c == nil {
		return false
	}
	select {
	case <-c.doneCh:
		return false
	default:
		return true
	}
}

func (c *Client) notify(method string, params any) error {
	req := notifyMsg{
		JSONRPC: "2.0",
		Method:  method,
		Params:  params,
	}
	b, err := json.Marshal(req)
	if err != nil {
		return err
	}
	return c.writeFrame(b)
}

func (c *Client) replyServerRequest(id json.RawMessage, method string) {
	var result any
	if method == "workspace/configuration" {
		result = []any{}
	}
	payload, err := json.Marshal(struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Result  any             `json:"result"`
	}{
		JSONRPC: "2.0",
		ID:      id,
		Result:  result,
	})
	if err != nil {
		return
	}
	_ = c.writeFrame(payload)
}

func (c *Client) readLoop() {
	defer func() {
		c.mu.Lock()
		if !c.closed {
			c.closed = true
			close(c.doneCh)
		}
		c.diagCond.Broadcast()
		c.mu.Unlock()
	}()
	reader := bufio.NewReader(c.out)
	for {
		body, err := ReadFrame(reader, clientMaxFrameBytes)
		if err != nil {
			return // EOF, closed pipe, or an unusable stream
		}

		var res responseMsg
		if err := json.Unmarshal(body, &res); err != nil {
			continue
		}

		if hasJSONRPCID(res.ID) && res.Method != "" {
			// Server-to-client request (e.g. workspace/configuration,
			// client/registerCapability): reply asynchronously so readLoop
			// cannot deadlock if stdin fills and the server never hangs.
			go c.replyServerRequest(res.ID, res.Method)
		} else if hasJSONRPCID(res.ID) {
			var respID int64
			if err := json.Unmarshal(res.ID, &respID); err == nil {
				c.mu.Lock()
				ch, ok := c.pending[respID]
				c.mu.Unlock()
				if ok {
					// Non-blocking: the channel is buffered (size 1) so the
					// first response always lands. A duplicate/late response
					// for an id whose caller already gave up must never block
					// the read loop while holding no lock.
					select {
					case ch <- &res:
					default:
					}
				}
			}
		} else if res.Method == "textDocument/publishDiagnostics" {
			var p diagParam
			if err := json.Unmarshal(res.Params, &p); err == nil {
				c.handleDiagnostics(p)
			}
		}
	}
}

func (c *Client) handleDiagnostics(p diagParam) {
	var findings []diagnostics.Finding
	for _, d := range p.Diagnostics {
		sev := diagnostics.SeverityError
		switch d.Severity {
		case 1:
			sev = diagnostics.SeverityError
		case 2:
			sev = diagnostics.SeverityWarning
		case 3, 4:
			sev = diagnostics.SeverityStyle
		}

		source := d.Source
		if source == "" {
			source = "LSP"
		}

		findings = append(findings, diagnostics.Finding{
			Tool:     source,
			Severity: sev,
			Message:  fmt.Sprintf("%s:%d %s", uriToPath(p.URI), d.Range.Start.Line+1, d.Message),
		})
	}

	c.mu.Lock()
	c.diags[p.URI] = findings
	c.diagCond.Broadcast()
	c.mu.Unlock()
}

func pathToURI(p string) string {
	if p == "" {
		return ""
	}
	// Preserve POSIX absolute paths (including remote Unix workspace paths on a
	// Windows client) without calling local filepath.Abs.
	var uriPath string
	if strings.HasPrefix(p, "/") && !strings.ContainsRune(p, '\\') {
		uriPath = p
	} else {
		abs, err := filepath.Abs(p)
		if err != nil {
			return ""
		}
		slashed := filepath.ToSlash(abs)
		if !strings.HasPrefix(slashed, "/") {
			// Windows drive-letter path (e.g. C:/foo) -> RFC 8089 /C:/foo.
			slashed = "/" + slashed
		}
		uriPath = slashed
	}
	return (&url.URL{Scheme: "file", Path: uriPath}).String()
}

func uriToPath(uri string) string {
	u, err := url.Parse(uri)
	if err != nil || u.Scheme != "file" {
		return uri // fallback
	}
	p := u.Path
	// Strip RFC 8089 leading slash before a Windows drive letter (/C:/foo -> C:/foo).
	if len(p) >= 3 && p[0] == '/' && ((p[1] >= 'A' && p[1] <= 'Z') || (p[1] >= 'a' && p[1] <= 'z')) && p[2] == ':' {
		p = p[1:]
	}
	return filepath.FromSlash(p)
}

// FileChangeType encodes an LSP 3.17 FileChangeType value for
// workspace/didChangeWatchedFiles notifications.
type FileChangeType int

const (
	// FileChangeCreated reports a newly created file on disk.
	FileChangeCreated FileChangeType = 1
	// FileChangeChanged reports an updated file on disk.
	FileChangeChanged FileChangeType = 2
	// FileChangeDeleted reports a deleted file on disk.
	FileChangeDeleted FileChangeType = 3
)

// DidChangeWatchedFiles sends a workspace/didChangeWatchedFiles notification
// so language servers (Pyright, gopls, typescript-language-server) refresh
// their workspace file graph for files created, modified, or deleted on disk.
func (c *Client) DidChangeWatchedFiles(absPaths []string, changeType FileChangeType) error {
	if len(absPaths) == 0 {
		return nil
	}
	changes := make([]map[string]any, 0, len(absPaths))
	for _, p := range absPaths {
		if uri := pathToURI(p); uri != "" {
			changes = append(changes, map[string]any{
				"uri":  uri,
				"type": int(changeType),
			})
		}
	}
	if len(changes) == 0 {
		return nil
	}
	return c.notify("workspace/didChangeWatchedFiles", map[string]any{
		"changes": changes,
	})
}

// SyncWatchedFiles sends workspace/didChangeWatchedFiles for absPaths and, for
// any path already open in this LSP client (docVersions[uri] > 0), also pushes
// an updated textDocument/didChange from disk so open buffers never shadow
// edits made by parallel coding subagents or batch_fix.
func (c *Client) SyncWatchedFiles(absPaths []string, changeType FileChangeType) error {
	if err := c.DidChangeWatchedFiles(absPaths, changeType); err != nil {
		return err
	}
	if changeType == FileChangeDeleted {
		return nil
	}
	readFn := c.readFile
	if readFn == nil {
		readFn = os.ReadFile
	}
	var firstErr error
	for _, p := range absPaths {
		uri := pathToURI(p)
		if uri == "" {
			continue
		}
		c.mu.Lock()
		ver := c.docVersions[uri]
		c.mu.Unlock()
		if ver == 0 {
			continue
		}
		b, err := readFn(p)
		if err != nil {
			continue
		}
		nextVer := ver + 1
		if err := c.DidChange(p, string(b), nextVer); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		c.mu.Lock()
		if c.docVersions[uri] < nextVer {
			c.docVersions[uri] = nextVer
		}
		c.mu.Unlock()
	}
	return firstErr
}

// DidOpen tells the server a file was opened.
func (c *Client) DidOpen(path string, text string) error {
	return c.notify("textDocument/didOpen", map[string]any{
		"textDocument": map[string]any{
			"uri":        pathToURI(path),
			"languageId": "", // server usually infers from extension
			"version":    1,
			"text":       text,
		},
	})
}

// DidChange tells the server a file was modified.
func (c *Client) DidChange(path string, text string, version int) error {
	return c.notify("textDocument/didChange", map[string]any{
		"textDocument": map[string]any{
			"uri":     pathToURI(path),
			"version": version,
		},
		"contentChanges": []map[string]any{
			{"text": text},
		},
	})
}

// diagnosticsWaitTimeout bounds how long Diagnostics waits for the server to
// publish results after a didOpen/didChange before returning whatever has
// arrived so far.
const diagnosticsWaitTimeout = 2 * time.Second

// Diagnostics fetches diagnostics for the given paths, waiting (up to
// diagnosticsWaitTimeout) for the server to publish them.
//
// Any stale entries for these URIs from a previous call are cleared first, so
// a second call for an already-fixed file can't instantly return last round's
// findings before the server has had a chance to republish.
func (c *Client) Diagnostics(ctx context.Context, absPaths []string) ([]diagnostics.Finding, error) {
	uris := make([]string, len(absPaths))
	for i, p := range absPaths {
		uris[i] = pathToURI(p)
	}

	c.mu.Lock()
	for _, uri := range uris {
		delete(c.diags, uri)
	}
	c.mu.Unlock()

	// Simulate opening/updating the files so the server has fresh content to
	// analyze. In a real editor we'd track live buffer content; for this CLI,
	// reading from disk (the write_file tool already flushed it) is fine.
	//
	// Exactly one state-changing notification per URI per call: didOpen the
	// first time a URI is seen, didChange (with an incrementing version) on
	// every later call. Sending both unconditionally on every call (as
	// before) made the server publish diagnostics twice per round; the
	// second, redundant publish could arrive after a later round had
	// already cleared diags[uri] for its own wait, resurrecting a stale
	// finding that the earlier round's edit had already fixed.
	var newlyCreated []string
	c.mu.Lock()
	for i, uri := range uris {
		if uri != "" && c.docVersions[uri] == 0 {
			newlyCreated = append(newlyCreated, absPaths[i])
		}
	}
	c.mu.Unlock()
	if len(newlyCreated) > 0 {
		if err := c.DidChangeWatchedFiles(newlyCreated, FileChangeCreated); err != nil {
			slog.Debug("lsp: notify watched files before didOpen failed", slog.Any("error", err))
		}
	}

	for i, uri := range uris {
		readFn := c.readFile
		if readFn == nil {
			readFn = os.ReadFile
		}
		b, err := readFn(absPaths[i])
		if err != nil {
			continue
		}
		text := string(b)

		c.mu.Lock()
		version := c.docVersions[uri]
		c.mu.Unlock()

		if version == 0 {
			_ = c.DidOpen(absPaths[i], text)
			version = 1
		} else {
			version++
			_ = c.DidChange(absPaths[i], text, version)
		}

		c.mu.Lock()
		c.docVersions[uri] = version
		c.mu.Unlock()
	}

	waitCtx, cancel := context.WithTimeout(ctx, diagnosticsWaitTimeout)
	defer cancel()

	// Diagnostics arrive asynchronously via publishDiagnostics notifications
	// handled by readLoop, which broadcasts diagCond. This goroutine's only
	// job is to re-broadcast when waitCtx expires so the Wait loop below
	// can't block forever if the server never publishes for one of uris (it
	// always exits promptly: waitCtx is canceled at the latest by the
	// deferred cancel() above when this function returns).
	go func() {
		<-waitCtx.Done()
		c.mu.Lock()
		c.diagCond.Broadcast()
		c.mu.Unlock()
	}()

	c.mu.Lock()
	for !c.allArrivedLocked(uris) && waitCtx.Err() == nil && !c.closed {
		c.diagCond.Wait()
	}
	dead := c.closed && !c.allArrivedLocked(uris)
	findings := c.collectLocked(uris)
	c.mu.Unlock()

	if dead {
		return findings, ErrServerClosed
	}
	return findings, nil
}

// allArrivedLocked reports whether every uri has a published (possibly
// empty) diagnostics entry. c.mu must be held by the caller.
func (c *Client) allArrivedLocked(uris []string) bool {
	for _, uri := range uris {
		if _, ok := c.diags[uri]; !ok {
			return false
		}
	}
	return true
}

// collectLocked gathers whatever diagnostics have arrived for uris. c.mu must
// be held by the caller.
func (c *Client) collectLocked(uris []string) []diagnostics.Finding {
	var findings []diagnostics.Finding
	for _, uri := range uris {
		findings = append(findings, c.diags[uri]...)
	}
	return findings
}
