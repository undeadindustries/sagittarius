package jsonrpc

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
)

const (
	jsonRPCVersion = "2.0"

	// methodCancelRequest is the transport-level notification sent when a
	// caller's context ends while a Call is in flight so the peer can cancel
	// the corresponding handler context.
	methodCancelRequest = "$/cancelRequest"

	// DefaultMaxFrameBytes caps a single NDJSON line at 8 MiB (sufficient for a
	// 5 MiB raw image base64-encoded inside a JSON-RPC request). Oversized
	// frames are drained to the terminating newline and rejected with
	// ErrFrameTooLarge while keeping the connection open.
	DefaultMaxFrameBytes = 8 * 1024 * 1024

	// DefaultMaxConcurrentHandlers bounds in-flight incoming request goroutines
	// per connection.
	DefaultMaxConcurrentHandlers = 64
)

// Standard JSON-RPC 2.0 and transport error codes.
const (
	ErrParse          = -32700
	ErrInvalidRequest = -32600
	ErrMethodNotFound = -32601
	ErrInvalidParams  = -32602
	ErrInternal       = -32603
	ErrFrameTooLarge  = -32006
)

// Handler handles one incoming JSON-RPC request or notification.
type Handler func(ctx context.Context, params json.RawMessage) (any, error)

// RPCError is a JSON-RPC 2.0 error object.
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

func (e *RPCError) Error() string {
	if e == nil {
		return "jsonrpc: <nil>"
	}
	return fmt.Sprintf("jsonrpc %d: %s", e.Code, e.Message)
}

// Option configures a Conn.
type Option func(*Conn)

// WithMaxFrameBytes overrides DefaultMaxFrameBytes (for tests).
func WithMaxFrameBytes(n int) Option {
	return func(c *Conn) {
		if n > 0 {
			c.maxFrameBytes = n
		}
	}
}

// WithMaxConcurrentHandlers overrides DefaultMaxConcurrentHandlers.
func WithMaxConcurrentHandlers(n int) Option {
	return func(c *Conn) {
		if n > 0 {
			c.sem = make(chan struct{}, n)
		}
	}
}

// Conn is a bidirectional JSON-RPC 2.0 peer over an io.ReadWriteCloser.
type Conn struct {
	rw            io.ReadWriteCloser
	maxFrameBytes int
	sem           chan struct{}

	writeMu sync.Mutex

	handlersMu sync.RWMutex
	handlers   map[string]Handler

	pendingMu sync.Mutex
	pending   map[string]chan rpcResponse
	nextID    atomic.Int64

	inFlightMu sync.Mutex
	inFlight   map[string]*inFlightReq

	notifyCh chan notifyTask
	closed   atomic.Bool
}

type inFlightReq struct {
	cancel context.CancelFunc
}

type cancelRequestParams struct {
	ID json.RawMessage `json:"id"`
}

type notifyTask struct {
	handler Handler
	params  json.RawMessage
}

type rpcEnvelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

type rpcResponse struct {
	Result json.RawMessage
	Error  *RPCError
}

// New constructs a Conn over rw. Call Serve to run the read loop.
func New(rw io.ReadWriteCloser, opts ...Option) *Conn {
	c := &Conn{
		rw:            rw,
		maxFrameBytes: DefaultMaxFrameBytes,
		sem:           make(chan struct{}, DefaultMaxConcurrentHandlers),
		handlers:      make(map[string]Handler),
		pending:       make(map[string]chan rpcResponse),
		inFlight:      make(map[string]*inFlightReq),
		notifyCh:      make(chan notifyTask, 1024),
	}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

// Handle registers a handler for method.
//
// Notification handlers run one at a time on a single FIFO worker to preserve
// wire order, and the read loop blocks once that worker's queue is full. A
// notification handler must therefore return promptly and never wait on a Call
// response or on a consumer that may stop reading; hand slow work to another
// goroutine.
func (c *Conn) Handle(method string, h Handler) {
	c.handlersMu.Lock()
	defer c.handlersMu.Unlock()
	c.handlers[method] = h
}

// Serve reads NDJSON frames until ctx is cancelled, the peer closes (returning
// io.EOF), or an unrecoverable stream error occurs.
func (c *Conn) Serve(ctx context.Context) error {
	notifyDone := make(chan struct{})
	stopNotify := make(chan struct{})
	go func() {
		defer close(notifyDone)
		for {
			select {
			case <-ctx.Done():
				return
			case <-stopNotify:
				for {
					select {
					case t := <-c.notifyCh:
						_, _ = t.handler(ctx, t.params)
					default:
						return
					}
				}
			case t := <-c.notifyCh:
				_, _ = t.handler(ctx, t.params)
			}
		}
	}()
	defer func() {
		close(stopNotify)
		<-notifyDone
		c.failAllPending(io.EOF)
	}()
	r := bufio.NewReaderSize(c.rw, 64*1024)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		line, tooLarge, err := readBoundedLine(r, c.maxFrameBytes)
		if tooLarge {
			id := extractIDPrefix(line)
			_ = c.writeResponse(id, nil, &RPCError{
				Code:    ErrFrameTooLarge,
				Message: fmt.Sprintf("frame exceeds maximum size (%d bytes)", c.maxFrameBytes),
			})
			if errors.Is(err, io.EOF) {
				return io.EOF
			}
			continue
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			if dispErr := c.dispatch(ctx, trimmed); dispErr != nil {
				return dispErr
			}
		}
		if errors.Is(err, io.EOF) {
			return io.EOF
		}
	}
}

func readBoundedLine(r *bufio.Reader, maxBytes int) (line []byte, tooLarge bool, err error) {
	var buf bytes.Buffer
	for {
		chunk, isPrefix, rErr := r.ReadLine()
		if len(chunk) > 0 {
			remaining := maxBytes - buf.Len()
			if len(chunk) > remaining {
				if remaining > 0 {
					buf.Write(chunk[:remaining])
				}
				tooLarge = true
			} else if !tooLarge {
				buf.Write(chunk)
			}
		}
		if rErr != nil {
			return buf.Bytes(), tooLarge, rErr
		}
		if !isPrefix {
			return buf.Bytes(), tooLarge, nil
		}
	}
}

// extractIDPrefix attempts to recover a request "id" from the captured prefix
// of an oversized frame so the caller receives a correlated error response when
// "id" appeared near the start of the JSON object.
func extractIDPrefix(prefix []byte) json.RawMessage {
	const key = `"id":`
	idx := bytes.Index(prefix, []byte(key))
	if idx < 0 {
		return json.RawMessage("null")
	}
	rest := bytes.TrimSpace(prefix[idx+len(key):])
	dec := json.NewDecoder(bytes.NewReader(rest))
	var raw json.RawMessage
	if err := dec.Decode(&raw); err != nil || len(raw) == 0 {
		return json.RawMessage("null")
	}
	return raw
}

func (c *Conn) dispatch(ctx context.Context, line []byte) error {
	var msg rpcEnvelope
	if err := json.Unmarshal(line, &msg); err != nil {
		return c.writeResponse(json.RawMessage("null"), nil, &RPCError{Code: ErrParse, Message: err.Error()})
	}
	if msg.Method != "" {
		return c.handleIncoming(ctx, msg)
	}
	c.completePending(msg)
	return nil
}

func (c *Conn) handleIncoming(ctx context.Context, msg rpcEnvelope) error {
	isNotification := len(msg.ID) == 0 || string(msg.ID) == "null"
	if isNotification && msg.Method == methodCancelRequest {
		c.handleCancelRequest(msg.Params)
		return nil
	}

	c.handlersMu.RLock()
	h := c.handlers[msg.Method]
	c.handlersMu.RUnlock()

	if h == nil {
		if isNotification {
			return nil
		}
		return c.writeResponse(msg.ID, nil, &RPCError{
			Code:    ErrMethodNotFound,
			Message: fmt.Sprintf("method not found: %s", msg.Method),
		})
	}

	// Notifications are dispatched through a single FIFO worker goroutine so
	// sequenced event streams arrive in exact wire order without blocking the
	// reader loop from processing RPC responses.
	if isNotification {
		select {
		case c.notifyCh <- notifyTask{handler: h, params: msg.Params}:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	select {
	case c.sem <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}

	reqKey := string(bytes.TrimSpace(msg.ID))
	reqCtx, reqCancel := context.WithCancel(ctx)
	entry := &inFlightReq{cancel: reqCancel}
	c.inFlightMu.Lock()
	c.inFlight[reqKey] = entry
	c.inFlightMu.Unlock()

	go func() {
		defer func() {
			reqCancel()
			c.inFlightMu.Lock()
			if c.inFlight[reqKey] == entry {
				delete(c.inFlight, reqKey)
			}
			c.inFlightMu.Unlock()
			<-c.sem
		}()
		result, err := h(reqCtx, msg.Params)
		if err != nil {
			var rpcErr *RPCError
			if errors.As(err, &rpcErr) {
				_ = c.writeResponse(msg.ID, nil, rpcErr)
				return
			}
			_ = c.writeResponse(msg.ID, nil, &RPCError{Code: ErrInternal, Message: err.Error()})
			return
		}
		if wErr := c.writeResponse(msg.ID, result, nil); wErr != nil {
			var frameErr *RPCError
			if errors.As(wErr, &frameErr) && frameErr.Code == ErrFrameTooLarge {
				_ = c.writeResponse(msg.ID, nil, frameErr)
			}
		}
	}()
	return nil
}

func (c *Conn) completePending(msg rpcEnvelope) {
	key := string(msg.ID)
	c.pendingMu.Lock()
	ch, ok := c.pending[key]
	if ok {
		delete(c.pending, key)
	}
	c.pendingMu.Unlock()
	if ok {
		ch <- rpcResponse{Result: msg.Result, Error: msg.Error}
	}
}

func (c *Conn) handleCancelRequest(params json.RawMessage) {
	if len(params) == 0 {
		return
	}
	var p cancelRequestParams
	if err := json.Unmarshal(params, &p); err != nil {
		return
	}
	reqKey := string(bytes.TrimSpace(p.ID))
	if reqKey == "" || reqKey == "null" {
		return
	}
	c.inFlightMu.Lock()
	entry := c.inFlight[reqKey]
	c.inFlightMu.Unlock()
	if entry != nil {
		entry.cancel()
	}
}

func (c *Conn) failAllPending(err error) {
	c.pendingMu.Lock()
	pending := c.pending
	c.pending = make(map[string]chan rpcResponse)
	c.pendingMu.Unlock()
	rpcErr := &RPCError{Code: ErrInternal, Message: err.Error()}
	for _, ch := range pending {
		select {
		case ch <- rpcResponse{Error: rpcErr}:
		default:
		}
	}
}

// Call sends a JSON-RPC 2.0 request and blocks until the response arrives or
// ctx ends.
func (c *Conn) Call(ctx context.Context, method string, params, result any) error {
	idNum := c.nextID.Add(1)
	idRaw, err := json.Marshal(idNum)
	if err != nil {
		return fmt.Errorf("jsonrpc: marshal id: %w", err)
	}
	rawParams, err := encodeRaw(params)
	if err != nil {
		return fmt.Errorf("jsonrpc: marshal params: %w", err)
	}

	key := string(idRaw)
	ch := make(chan rpcResponse, 1)
	c.pendingMu.Lock()
	c.pending[key] = ch
	c.pendingMu.Unlock()
	defer func() {
		c.pendingMu.Lock()
		delete(c.pending, key)
		c.pendingMu.Unlock()
	}()

	if err := c.writeJSON(rpcEnvelope{
		JSONRPC: jsonRPCVersion,
		ID:      idRaw,
		Method:  method,
		Params:  rawParams,
	}); err != nil {
		return err
	}

	select {
	case <-ctx.Done():
		// Best-effort cancellation notification so the peer aborts the
		// in-flight handler instead of running it to completion after the
		// caller stopped waiting.
		if cancelParams, mErr := json.Marshal(cancelRequestParams{ID: idRaw}); mErr == nil {
			_ = c.writeJSON(rpcEnvelope{
				JSONRPC: jsonRPCVersion,
				Method:  methodCancelRequest,
				Params:  cancelParams,
			})
		}
		return ctx.Err()
	case resp := <-ch:
		if resp.Error != nil {
			return resp.Error
		}
		if result == nil || len(resp.Result) == 0 || string(resp.Result) == "null" {
			return nil
		}
		if err := json.Unmarshal(resp.Result, result); err != nil {
			return fmt.Errorf("jsonrpc: decode result: %w", err)
		}
		return nil
	}
}

// Notify sends a one-way JSON-RPC 2.0 notification.
func (c *Conn) Notify(ctx context.Context, method string, params any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	rawParams, err := encodeRaw(params)
	if err != nil {
		return fmt.Errorf("jsonrpc: marshal params: %w", err)
	}
	return c.writeJSON(rpcEnvelope{
		JSONRPC: jsonRPCVersion,
		Method:  method,
		Params:  rawParams,
	})
}

// Close closes the underlying byte stream idempotently.
func (c *Conn) Close() error {
	if c.closed.Swap(true) {
		return nil
	}
	return c.rw.Close()
}

func (c *Conn) writeResponse(id json.RawMessage, result any, rpcErr *RPCError) error {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	out := struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Result  any             `json:"result,omitempty"`
		Error   *RPCError       `json:"error,omitempty"`
	}{
		JSONRPC: jsonRPCVersion,
		ID:      id,
		Result:  result,
		Error:   rpcErr,
	}
	if rpcErr != nil {
		out.Result = nil
	}
	return c.writeJSON(out)
}

func (c *Conn) writeJSON(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("jsonrpc: marshal: %w", err)
	}
	if len(b) > c.maxFrameBytes {
		return &RPCError{Code: ErrFrameTooLarge, Message: fmt.Sprintf("outbound frame exceeds maximum size (%d bytes)", c.maxFrameBytes)}
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if _, err := c.rw.Write(append(b, '\n')); err != nil {
		return fmt.Errorf("jsonrpc: write: %w", err)
	}
	return nil
}

func encodeRaw(v any) (json.RawMessage, error) {
	if v == nil {
		return nil, nil
	}
	if raw, ok := v.(json.RawMessage); ok {
		return raw, nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return b, nil
}
