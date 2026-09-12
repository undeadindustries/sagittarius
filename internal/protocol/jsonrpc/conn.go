package jsonrpc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
)

const jsonRPCVersion = "2.0"

// Standard JSON-RPC error codes.
const (
	ErrParse          = -32700
	ErrInvalidRequest = -32600
	ErrMethodNotFound = -32601
	ErrInvalidParams  = -32602
	ErrInternal       = -32603
)

// Handler handles one JSON-RPC request. params is raw JSON (may be null).
type Handler func(ctx context.Context, params json.RawMessage) (any, error)

// Conn is a bidirectional JSON-RPC 2.0 peer over a byte stream.
type Conn struct {
	rw io.ReadWriteCloser

	writeMu sync.Mutex

	handlersMu sync.RWMutex
	handlers   map[string]Handler

	pendingMu sync.Mutex
	pending   map[string]chan rpcResponse
	nextID    atomic.Int64

	closed atomic.Bool
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcResponse struct {
	Result json.RawMessage
	Error  *rpcError
}

// RPCError is a JSON-RPC error object.
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

type rpcError = RPCError

func (e *RPCError) Error() string {
	if e == nil {
		return "jsonrpc: <nil>"
	}
	return fmt.Sprintf("jsonrpc %d: %s", e.Code, e.Message)
}

// New constructs a Conn. Call Serve to start the read loop.
func New(rw io.ReadWriteCloser) *Conn {
	return &Conn{
		rw:       rw,
		handlers: make(map[string]Handler),
		pending:  make(map[string]chan rpcResponse),
	}
}

// Handle registers a method handler. Later registrations replace earlier ones.
func (c *Conn) Handle(method string, h Handler) {
	c.handlersMu.Lock()
	defer c.handlersMu.Unlock()
	c.handlers[method] = h
}

// Serve reads messages until ctx is cancelled, the peer closes, or a fatal
// decode/write error. It returns io.EOF on a clean peer close.
func (c *Conn) Serve(ctx context.Context) error {
	r := bufio.NewReader(c.rw)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		line, err := r.ReadBytes('\n')
		if err != nil {
			if errors.Is(err, io.EOF) {
				if len(line) == 0 {
					return io.EOF
				}
				// last line without newline
			} else {
				return err
			}
		}
		if len(line) == 0 {
			if errors.Is(err, io.EOF) {
				return io.EOF
			}
			continue
		}
		if err := c.dispatch(ctx, line); err != nil {
			return err
		}
		if errors.Is(err, io.EOF) {
			return io.EOF
		}
	}
}

func (c *Conn) dispatch(ctx context.Context, line []byte) error {
	var msg rpcRequest
	if err := json.Unmarshal(line, &msg); err != nil {
		return c.writeResponse(nil, nil, &RPCError{Code: ErrParse, Message: err.Error()})
	}
	if msg.Method != "" {
		return c.handleIncoming(ctx, msg)
	}
	c.completePending(msg)
	return nil
}

func (c *Conn) handleIncoming(ctx context.Context, msg rpcRequest) error {
	c.handlersMu.RLock()
	h := c.handlers[msg.Method]
	c.handlersMu.RUnlock()

	isNotification := len(msg.ID) == 0 || string(msg.ID) == "null"
	if h == nil {
		if isNotification {
			return nil
		}
		return c.writeResponse(msg.ID, nil, &RPCError{
			Code:    ErrMethodNotFound,
			Message: fmt.Sprintf("method not found: %s", msg.Method),
		})
	}

	// Run the handler off the read loop so a handler that issues Call on this
	// same Conn (tool/confirm, ask/reply) can receive its reply.
	go func() {
		result, err := h(ctx, msg.Params)
		if isNotification {
			return
		}
		if err != nil {
			var rpcErr *RPCError
			if errors.As(err, &rpcErr) {
				_ = c.writeResponse(msg.ID, nil, rpcErr)
				return
			}
			_ = c.writeResponse(msg.ID, nil, &RPCError{Code: ErrInternal, Message: err.Error()})
			return
		}
		_ = c.writeResponse(msg.ID, result, nil)
	}()
	return nil
}

func (c *Conn) completePending(msg rpcRequest) {
	key := string(msg.ID)
	c.pendingMu.Lock()
	ch, ok := c.pending[key]
	if ok {
		delete(c.pending, key)
	}
	c.pendingMu.Unlock()
	if !ok {
		return
	}
	ch <- rpcResponse{Result: msg.Result, Error: msg.Error}
}

// Call sends a request and waits for the matching response.
func (c *Conn) Call(ctx context.Context, method string, params, result any) error {
	idNum := c.nextID.Add(1)
	idRaw, err := json.Marshal(idNum)
	if err != nil {
		return fmt.Errorf("jsonrpc: marshal id: %w", err)
	}
	ch := make(chan rpcResponse, 1)
	c.pendingMu.Lock()
	c.pending[string(idRaw)] = ch
	c.pendingMu.Unlock()
	defer func() {
		c.pendingMu.Lock()
		delete(c.pending, string(idRaw))
		c.pendingMu.Unlock()
	}()

	if err := c.writeMessage(rpcRequest{
		JSONRPC: jsonRPCVersion,
		ID:      idRaw,
		Method:  method,
		Params:  mustRaw(params),
	}); err != nil {
		return err
	}

	select {
	case <-ctx.Done():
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

// Notify sends a notification (no response expected).
func (c *Conn) Notify(ctx context.Context, method string, params any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return c.writeMessage(rpcRequest{
		JSONRPC: jsonRPCVersion,
		Method:  method,
		Params:  mustRaw(params),
	})
}

// Close closes the underlying stream.
func (c *Conn) Close() error {
	if c.closed.Swap(true) {
		return nil
	}
	return c.rw.Close()
}

func (c *Conn) writeResponse(id json.RawMessage, result any, rpcErr *RPCError) error {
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

func (c *Conn) writeMessage(msg rpcRequest) error {
	return c.writeJSON(msg)
}

func (c *Conn) writeJSON(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("jsonrpc: marshal: %w", err)
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if _, err := c.rw.Write(append(b, '\n')); err != nil {
		return fmt.Errorf("jsonrpc: write: %w", err)
	}
	return nil
}

func mustRaw(v any) json.RawMessage {
	if v == nil {
		return nil
	}
	if raw, ok := v.(json.RawMessage); ok {
		return raw
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return b
}
