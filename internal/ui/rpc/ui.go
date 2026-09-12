package rpc

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/undeadindustries/sagittarius/internal/protocol"
	"github.com/undeadindustries/sagittarius/internal/protocol/jsonrpc"
	"github.com/undeadindustries/sagittarius/internal/ui"
)

// DefaultConfirmTimeout is how long a tool/confirm or ask/reply waits.
const DefaultConfirmTimeout = 300 * time.Second

// UI is a ui.UI that speaks the session protocol over a JSON-RPC connection.
type UI struct {
	conn      *jsonrpc.Conn
	sessionID string
	timeout   time.Duration
	overlays  bool

	mu  sync.Mutex
	app ui.App

	confirmSeq atomic.Uint64
	runCancel  context.CancelFunc

	settleMu     sync.Mutex
	settleCancel context.CancelFunc
}

// New constructs an RPC UI. timeout 0 means DefaultConfirmTimeout.
func New(conn *jsonrpc.Conn, sessionID string, timeout time.Duration) *UI {
	return NewWithOverlays(conn, sessionID, timeout, false)
}

// NewWithOverlays constructs an RPC UI that maps StreamOpenDialog to a
// client-side panel when overlays is true.
func NewWithOverlays(conn *jsonrpc.Conn, sessionID string, timeout time.Duration, overlays bool) *UI {
	if timeout <= 0 {
		timeout = DefaultConfirmTimeout
	}
	return &UI{conn: conn, sessionID: sessionID, timeout: timeout, overlays: overlays}
}

// SetSessionID updates the session id stamped on outgoing updates.
func (u *UI) SetSessionID(id string) {
	u.sessionID = id
}

// Bind sets the App before Run so a prompt cannot race the hub startup.
func (u *UI) Bind(app ui.App) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.app = app
}

// Run stores app and blocks until ctx is cancelled.
func (u *UI) Run(ctx context.Context, app ui.App) error {
	u.mu.Lock()
	if u.app == nil {
		u.app = app
	}
	runCtx, cancel := context.WithCancel(ctx)
	u.runCancel = cancel
	u.mu.Unlock()
	<-runCtx.Done()
	return ctx.Err()
}

// App returns the App passed to Run, or nil before Run.
func (u *UI) App() ui.App {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.app
}

func (u *UI) waitApp(ctx context.Context) ui.App {
	deadline := time.Now().Add(2 * time.Second)
	for {
		if app := u.App(); app != nil {
			return app
		}
		if ctx.Err() != nil || time.Now().After(deadline) {
			return u.App()
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Submit sends one user line through App.HandleInput and forwards events.
func (u *UI) Submit(ctx context.Context, input string) error {
	app := u.waitApp(ctx)
	if app == nil {
		return ui.ErrNotRunning
	}
	ch, err := app.HandleInput(ctx, input)
	if err != nil {
		return err
	}
	for ev := range ch {
		if err := u.forward(ctx, ev); err != nil {
			return err
		}
	}
	return nil
}

// SubmitPrompt sends a structured prompt when the App implements PromptApp.
func (u *UI) SubmitPrompt(ctx context.Context, p ui.Prompt) error {
	app := u.waitApp(ctx)
	if app == nil {
		return ui.ErrNotRunning
	}
	if pa, ok := app.(ui.PromptApp); ok {
		ch, err := pa.HandlePrompt(ctx, p)
		if err != nil {
			return err
		}
		for ev := range ch {
			if err := u.forward(ctx, ev); err != nil {
				return err
			}
		}
		return nil
	}
	return u.Submit(ctx, p.Text)
}

// RenderStream implements ui.UI (hub tees from sibling children).
func (u *UI) RenderStream(delta ui.StreamEvent) error {
	return u.forward(context.Background(), delta)
}

// SetStatus implements ui.UI.
func (u *UI) SetStatus(status ui.StatusBar) error {
	return u.conn.Notify(context.Background(), protocol.NotifyStatus, protocol.Update{
		Type:      protocol.UpdateStatus,
		SessionID: u.sessionID,
		Mode:      status.Mode,
		Left:      status.Left,
		Right:     status.Right,
		Detail:    status.Detail,
	})
}

// PromptInput is unused; the JSON-RPC client owns input.
func (u *UI) PromptInput() (string, error) {
	return "", ui.ErrNotRunning
}

// ShowError implements ui.UI.
func (u *UI) ShowError(err error) error {
	if err == nil {
		return nil
	}
	return u.conn.Notify(context.Background(), protocol.NotifySessionUpdate, protocol.Update{
		Type:      protocol.UpdateError,
		SessionID: u.sessionID,
		Text:      err.Error(),
	})
}

func (u *UI) forward(ctx context.Context, ev ui.StreamEvent) error {
	switch ev.Type {
	case ui.StreamToolConfirm:
		return u.handleConfirm(ctx, ev)
	case ui.StreamAskUser:
		return u.handleAsk(ctx, ev)
	case ui.StreamOpenDialog:
		if u.overlays {
			return u.conn.Notify(ctx, protocol.NotifySessionUpdate, protocol.Update{
				Type:      protocol.UpdateDialog,
				SessionID: u.sessionID,
				Text:      string(ev.Dialog),
			})
		}
		_ = u.conn.Notify(ctx, protocol.NotifyDialogUnavailable, protocol.Update{
			Type:      protocol.UpdateDialogUnavail,
			SessionID: u.sessionID,
			Text:      "Dialog overlays are not available over this connection. Use slash commands or wait for overlay RPC support.",
		})
		return nil
	}
	return u.conn.Notify(ctx, protocol.NotifySessionUpdate, eventToUpdate(u.sessionID, ev))
}

// SettleInteractive cancels an in-flight confirm/ask after another client answered.
func (u *UI) SettleInteractive(kind, decision string) {
	u.settleMu.Lock()
	if u.settleCancel != nil {
		u.settleCancel()
		u.settleCancel = nil
	}
	u.settleMu.Unlock()
	method := protocol.NotifyConfirmResolved
	if kind == "ask" {
		method = protocol.NotifyAskResolved
	}
	_ = u.conn.Notify(context.Background(), method, protocol.ResolvedNotice{
		SessionID: u.sessionID,
		Decision:  decision,
	})
}

func (u *UI) handleConfirm(ctx context.Context, ev ui.StreamEvent) error {
	id := fmt.Sprintf("confirm-%d", u.confirmSeq.Add(1))
	callCtx, cancel := context.WithTimeout(ctx, u.timeout)
	u.settleMu.Lock()
	u.settleCancel = cancel
	u.settleMu.Unlock()
	defer func() {
		cancel()
		u.settleMu.Lock()
		u.settleCancel = nil
		u.settleMu.Unlock()
	}()
	var result protocol.ConfirmResult
	err := u.conn.Call(callCtx, protocol.MethodToolConfirm, protocol.ConfirmParams{
		ID:         id,
		SessionID:  u.sessionID,
		ToolName:   ev.ToolName,
		ToolCallID: ev.ToolCallID,
		Text:       ev.Text,
		Diff:       ev.Diff,
	}, &result)
	decision := ui.ConfirmDeny
	if err == nil {
		decision = parseDecision(result.Decision)
	}
	if ev.ConfirmReply != nil {
		select {
		case ev.ConfirmReply <- decision:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if err != nil && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}

func (u *UI) handleAsk(ctx context.Context, ev ui.StreamEvent) error {
	id := fmt.Sprintf("ask-%d", u.confirmSeq.Add(1))
	opts := make([]protocol.AskOption, 0, len(ev.AskOptions))
	for _, o := range ev.AskOptions {
		opts = append(opts, protocol.AskOption{Label: o.Label, Description: o.Description})
	}
	callCtx, cancel := context.WithTimeout(ctx, u.timeout)
	u.settleMu.Lock()
	u.settleCancel = cancel
	u.settleMu.Unlock()
	defer func() {
		cancel()
		u.settleMu.Lock()
		u.settleCancel = nil
		u.settleMu.Unlock()
	}()
	var result protocol.AskResult
	err := u.conn.Call(callCtx, protocol.MethodAskReply, protocol.AskParams{
		ID:          id,
		SessionID:   u.sessionID,
		Question:    ev.AskQuestion,
		Options:     opts,
		Recommended: ev.AskRecommended,
	}, &result)
	answer := ui.AskAnswer{Index: -1, Text: ""}
	if err == nil {
		answer = ui.AskAnswer{Index: result.Index, Text: result.Text}
	}
	if ev.AskReply != nil {
		select {
		case ev.AskReply <- answer:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func parseDecision(s string) ui.ConfirmDecision {
	switch s {
	case protocol.DecisionOnce:
		return ui.ConfirmOnce
	case protocol.DecisionSession:
		return ui.ConfirmSession
	default:
		return ui.ConfirmDeny
	}
}

func eventToUpdate(sessionID string, ev ui.StreamEvent) protocol.Update {
	up := protocol.Update{
		SessionID:  sessionID,
		Text:       ev.Text,
		ToolName:   ev.ToolName,
		ToolCallID: ev.ToolCallID,
		ExitCode:   ev.ExitCode,
		IsError:    ev.IsError,
		Diff:       ev.Diff,
	}
	if ev.Err != nil && up.Text == "" {
		up.Text = ev.Err.Error()
	}
	switch ev.Type {
	case ui.StreamTextDelta:
		up.Type = protocol.UpdateText
	case ui.StreamReasoningDelta:
		up.Type = protocol.UpdateReasoning
	case ui.StreamToolStart:
		up.Type = protocol.UpdateToolStart
	case ui.StreamToolOutput:
		up.Type = protocol.UpdateToolOutput
	case ui.StreamToolResult:
		up.Type = protocol.UpdateToolResult
	case ui.StreamInfo:
		up.Type = protocol.UpdateInfo
	case ui.StreamError:
		up.Type = protocol.UpdateError
	case ui.StreamDone:
		up.Type = protocol.UpdateDone
	case ui.StreamClearScrollback:
		up.Type = protocol.UpdateClearScrollback
	case ui.StreamScrollback:
		up.Type = protocol.UpdateScrollback
		up.ScrollbackRole = scrollbackRole(ev.ScrollbackRole)
	case ui.StreamThinkingBudget:
		up.Type = protocol.UpdateThinkingBudget
	default:
		up.Type = protocol.UpdateInfo
	}
	return up
}

func scrollbackRole(r ui.ScrollbackRole) string {
	switch r {
	case ui.ScrollbackAssistant:
		return "assistant"
	case ui.ScrollbackInfo:
		return "info"
	default:
		return "user"
	}
}
