package client

import (
	"context"
	"encoding/json"
	"io"
	"sync"

	"github.com/undeadindustries/sagittarius/internal/protocol"
	"github.com/undeadindustries/sagittarius/internal/protocol/jsonrpc"
)

// Client is a session-protocol peer that issues client→server methods and
// accepts server→client confirm/ask requests plus session/update notifications.
type Client struct {
	conn *jsonrpc.Conn

	mu       sync.Mutex
	onUpdate func(protocol.Update)
	onStatus func(protocol.Update)
	confirms map[string]chan protocol.ConfirmResult
	asks     map[string]chan protocol.AskResult
}

// New wraps rw. Call Serve on a goroutine, then Initialize.
func New(rw io.ReadWriteCloser) *Client {
	c := &Client{
		conn:     jsonrpc.New(rw),
		confirms: make(map[string]chan protocol.ConfirmResult),
		asks:     make(map[string]chan protocol.AskResult),
	}
	c.conn.Handle(protocol.MethodToolConfirm, c.handleConfirm)
	c.conn.Handle(protocol.MethodAskReply, c.handleAsk)
	c.conn.Handle(protocol.NotifySessionUpdate, c.handleUpdate)
	c.conn.Handle(protocol.NotifyStatus, c.handleStatus)
	c.conn.Handle(protocol.NotifyDialogUnavailable, c.handleUpdate)
	c.conn.Handle(protocol.NotifyConfirmResolved, c.handleResolved)
	c.conn.Handle(protocol.NotifyAskResolved, c.handleResolved)
	return c
}

// Serve runs the read loop until the peer closes.
func (c *Client) Serve(ctx context.Context) error {
	return c.conn.Serve(ctx)
}

// Close closes the stream.
func (c *Client) Close() error {
	return c.conn.Close()
}

// OnUpdate registers the session/update handler.
func (c *Client) OnUpdate(fn func(protocol.Update)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.onUpdate = fn
}

// OnStatus registers the session/status handler.
func (c *Client) OnStatus(fn func(protocol.Update)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.onStatus = fn
}

// SetConfirmReply supplies the decision for the next (or matching) confirm.
func (c *Client) SetConfirmReply(id string, decision string) {
	c.mu.Lock()
	ch, ok := c.confirms[id]
	if !ok {
		ch = make(chan protocol.ConfirmResult, 1)
		c.confirms[id] = ch
	}
	c.mu.Unlock()
	select {
	case ch <- protocol.ConfirmResult{Decision: decision}:
	default:
	}
}

// SetAskReply supplies the answer for an ask.
func (c *Client) SetAskReply(id string, answer protocol.AskResult) {
	c.mu.Lock()
	ch, ok := c.asks[id]
	if !ok {
		ch = make(chan protocol.AskResult, 1)
		c.asks[id] = ch
	}
	c.mu.Unlock()
	select {
	case ch <- answer:
	default:
	}
}

// Initialize performs version negotiation.
func (c *Client) Initialize(ctx context.Context, client protocol.ImplementationInfo) (*protocol.InitializeResult, error) {
	var out protocol.InitializeResult
	err := c.conn.Call(ctx, protocol.MethodInitialize, protocol.InitializeParams{
		ProtocolVersion: protocol.ProtocolVersion,
		ClientInfo:      client,
		Capabilities: protocol.Capabilities{
			Prompt:  protocol.PromptCapabilities{Image: true, EmbeddedContext: true},
			Session: protocol.SessionCapabilities{Resume: true, List: true, Complete: true},
		},
	}, &out)
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// SessionNew opens a session.
func (c *Client) SessionNew(ctx context.Context, p protocol.SessionNewParams) (*protocol.SessionHandle, error) {
	var out protocol.SessionHandle
	if err := c.conn.Call(ctx, protocol.MethodSessionNew, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SessionResume resumes a session.
func (c *Client) SessionResume(ctx context.Context, p protocol.SessionResumeParams) (*protocol.SessionHandle, error) {
	var out protocol.SessionHandle
	if err := c.conn.Call(ctx, protocol.MethodSessionResume, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SessionList lists sessions.
func (c *Client) SessionList(ctx context.Context, root string) (*protocol.SessionListResult, error) {
	var out protocol.SessionListResult
	if err := c.conn.Call(ctx, protocol.MethodSessionList, map[string]string{"root": root}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Prompt starts a turn and returns when it finishes (updates arrive via OnUpdate).
func (c *Client) Prompt(ctx context.Context, sessionID string, blocks []protocol.ContentBlock) error {
	return c.conn.Call(ctx, protocol.MethodSessionPrompt, protocol.PromptParams{
		SessionID: sessionID,
		Prompt:    blocks,
	}, nil)
}

// Cancel cancels the live turn.
func (c *Client) Cancel(ctx context.Context, sessionID string) error {
	return c.conn.Call(ctx, protocol.MethodSessionCancel, protocol.CancelParams{SessionID: sessionID}, nil)
}

// SetMode switches interaction mode.
func (c *Client) SetMode(ctx context.Context, sessionID, mode string) error {
	return c.conn.Call(ctx, protocol.MethodSessionSetMode, protocol.SetModeParams{SessionID: sessionID, Mode: mode}, nil)
}

// Complete requests slash/mention completions.
func (c *Client) Complete(ctx context.Context, p protocol.CompleteParams) (*protocol.CompleteResult, error) {
	var out protocol.CompleteResult
	if err := c.conn.Call(ctx, protocol.MethodSessionComplete, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// WorkspaceList lists known projects.
func (c *Client) WorkspaceList(ctx context.Context) (*protocol.WorkspaceListResult, error) {
	var out protocol.WorkspaceListResult
	if err := c.conn.Call(ctx, protocol.MethodWorkspaceList, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// WorkspaceOpen binds a workspace.
func (c *Client) WorkspaceOpen(ctx context.Context, path string) (*protocol.SessionHandle, error) {
	var out protocol.SessionHandle
	if err := c.conn.Call(ctx, protocol.MethodWorkspaceOpen, protocol.WorkspaceOpenParams{Path: path}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// WorkspaceCreate creates then opens a workspace.
func (c *Client) WorkspaceCreate(ctx context.Context, path string, gitInit bool) (*protocol.SessionHandle, error) {
	var out protocol.SessionHandle
	if err := c.conn.Call(ctx, protocol.MethodWorkspaceCreate, protocol.WorkspaceCreateParams{Path: path, GitInit: gitInit}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// FSListDir lists a directory.
func (c *Client) FSListDir(ctx context.Context, path string) (*protocol.FSListDirResult, error) {
	var out protocol.FSListDirResult
	if err := c.conn.Call(ctx, protocol.MethodFSListDir, protocol.FSListDirParams{Path: path}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Call is a generic method for overlay RPCs.
func (c *Client) Call(ctx context.Context, method string, params, result any) error {
	return c.conn.Call(ctx, method, params, result)
}

func (c *Client) handleConfirm(ctx context.Context, params json.RawMessage) (any, error) {
	var in protocol.ConfirmParams
	if err := json.Unmarshal(params, &in); err != nil {
		return nil, err
	}
	ch := c.ensureConfirm(in.ID)
	select {
	case <-ctx.Done():
		return protocol.ConfirmResult{Decision: protocol.DecisionDeny}, ctx.Err()
	case r := <-ch:
		return r, nil
	}
}

func (c *Client) handleAsk(ctx context.Context, params json.RawMessage) (any, error) {
	var in protocol.AskParams
	if err := json.Unmarshal(params, &in); err != nil {
		return nil, err
	}
	ch := c.ensureAsk(in.ID)
	select {
	case <-ctx.Done():
		return protocol.AskResult{Index: -1}, ctx.Err()
	case r := <-ch:
		return r, nil
	}
}

func (c *Client) handleUpdate(_ context.Context, params json.RawMessage) (any, error) {
	var up protocol.Update
	if err := json.Unmarshal(params, &up); err != nil {
		return nil, err
	}
	c.mu.Lock()
	fn := c.onUpdate
	c.mu.Unlock()
	if fn != nil {
		fn(up)
	}
	return nil, nil
}

func (c *Client) handleStatus(_ context.Context, params json.RawMessage) (any, error) {
	var up protocol.Update
	if err := json.Unmarshal(params, &up); err != nil {
		return nil, err
	}
	c.mu.Lock()
	fn := c.onStatus
	c.mu.Unlock()
	if fn != nil {
		fn(up)
	}
	return nil, nil
}

func (c *Client) handleResolved(_ context.Context, _ json.RawMessage) (any, error) {
	return nil, nil
}

func (c *Client) ensureConfirm(id string) chan protocol.ConfirmResult {
	c.mu.Lock()
	defer c.mu.Unlock()
	if ch, ok := c.confirms[id]; ok {
		return ch
	}
	ch := make(chan protocol.ConfirmResult, 1)
	c.confirms[id] = ch
	return ch
}

func (c *Client) ensureAsk(id string) chan protocol.AskResult {
	c.mu.Lock()
	defer c.mu.Unlock()
	if ch, ok := c.asks[id]; ok {
		return ch
	}
	ch := make(chan protocol.AskResult, 1)
	c.asks[id] = ch
	return ch
}

// AutoDenyConfirms answers every confirm with deny (tests / headless).
func (c *Client) AutoDenyConfirms() {
	c.conn.Handle(protocol.MethodToolConfirm, func(_ context.Context, params json.RawMessage) (any, error) {
		var in protocol.ConfirmParams
		_ = json.Unmarshal(params, &in)
		return protocol.ConfirmResult{Decision: protocol.DecisionDeny}, nil
	})
}

// AutoAllowConfirms answers every confirm with once.
func (c *Client) AutoAllowConfirms() {
	c.conn.Handle(protocol.MethodToolConfirm, func(_ context.Context, params json.RawMessage) (any, error) {
		return protocol.ConfirmResult{Decision: protocol.DecisionOnce}, nil
	})
}

// Conn exposes the raw JSON-RPC connection (tests).
func (c *Client) Conn() *jsonrpc.Conn { return c.conn }
