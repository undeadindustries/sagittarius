package client

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/undeadindustries/sagittarius/internal/protocol"
	"github.com/undeadindustries/sagittarius/internal/slash"
	"github.com/undeadindustries/sagittarius/internal/ui"
)

// AttachedApp adapts a daemon-managed Protocol v2 session to ui.App,
// ui.PromptApp, and ui.Completer so Bubble Tea (and headless callers) can
// drive a remote or local daemon session with zero Charm dependencies in
// internal/client.
type AttachedApp struct {
	client    *Client
	sessionID string
	clientID  string
	targetUI  ui.UI
	unsub     func()

	mu          sync.Mutex
	latestSeq   uint64
	activeTurn  string
	turnOut     chan ui.StreamEvent
	cachedOps   []protocol.OperationDescriptor
	statusCache ui.StatusBar
}

// AttachSession subscribes client to sessionID, prefetches slash operations
// for non-blocking TUI completion, and returns a ready AttachedApp plus
// initial snapshot metadata.
func AttachSession(ctx context.Context, c *Client, sessionID, clientID string, targetUI ui.UI) (*AttachedApp, *protocol.SessionSnapshotResult, error) {
	snap, err := c.SessionSnapshot(ctx, sessionID)
	if err != nil {
		return nil, nil, err
	}
	opsRes, _ := c.OpsList(ctx, sessionID)

	app := &AttachedApp{
		client:    c,
		sessionID: sessionID,
		clientID:  clientID,
		targetUI:  targetUI,
		latestSeq: snap.LatestSeq,
		statusCache: ui.StatusBar{
			Mode:   snap.Session.Status.Mode,
			Left:   snap.Session.Status.Left,
			Right:  snap.Session.Status.Right,
			Detail: snap.Session.Status.Detail,
		},
	}
	if opsRes != nil {
		app.cachedOps = opsRes.Operations
	}

	app.unsub = c.SubscribeSession(sessionID, app.onEvent)
	if _, err := c.SessionAttach(ctx, sessionID, snap.LatestSeq); err != nil {
		app.unsub()
		return nil, nil, err
	}
	return app, snap, nil
}

// Close detaches the subscription from the client.
func (a *AttachedApp) Close() {
	if a.unsub != nil {
		a.unsub()
	}
}

// Status returns the most recently observed status bar for seeding TUI startup.
func (a *AttachedApp) Status() ui.StatusBar {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.statusCache
}

// Complete implements ui.Completer purely in memory from the prefetched
// OpsList cache, performing zero I/O on Bubble Tea's Update goroutine.
func (a *AttachedApp) Complete(input string) ui.Completions {
	trimmed := strings.TrimLeft(input, " \t")
	if !strings.HasPrefix(trimmed, "/") {
		return ui.Completions{}
	}
	leadLen := len(input) - len(trimmed)
	afterSlash := strings.ToLower(trimmed[1:])

	a.mu.Lock()
	ops := a.cachedOps
	a.mu.Unlock()

	var items []ui.Suggestion
	for _, op := range ops {
		if op.Hidden {
			continue
		}
		full := strings.ToLower(op.Op)
		if strings.HasPrefix(full, afterSlash) {
			items = append(items, ui.Suggestion{
				Label:       "/" + op.Op,
				Description: op.Description,
				Insert:      "/" + op.Op,
				AppendSpace: op.Args != "",
			})
		}
	}
	return ui.Completions{
		Items:       items,
		ReplaceFrom: leadLen,
	}
}

// HandleInput implements ui.App.
func (a *AttachedApp) HandleInput(ctx context.Context, input string) (<-chan ui.StreamEvent, error) {
	return a.HandlePrompt(ctx, ui.Prompt{Text: input})
}

// HandlePrompt implements ui.PromptApp.
func (a *AttachedApp) HandlePrompt(ctx context.Context, prompt ui.Prompt) (<-chan ui.StreamEvent, error) {
	trimmed := strings.TrimSpace(prompt.Text)
	if len(prompt.Images) == 0 && slash.IsSlashInput(trimmed) {
		return a.invokeSlash(ctx, trimmed)
	}

	var blocks []protocol.ContentBlock
	if trimmed != "" {
		blocks = append(blocks, protocol.ContentBlock{
			Type: protocol.ContentText,
			Text: prompt.Text,
		})
	}
	for _, img := range prompt.Images {
		blocks = append(blocks, protocol.ContentBlock{
			Type:     protocol.ContentImage,
			MIMEType: img.MIMEType,
			Data:     base64.StdEncoding.EncodeToString(img.Data),
		})
	}
	if len(blocks) == 0 {
		ch := make(chan ui.StreamEvent, 1)
		close(ch)
		return ch, nil
	}

	out := make(chan ui.StreamEvent, 64)
	a.mu.Lock()
	if a.turnOut != nil {
		a.mu.Unlock()
		return nil, errors.New("a turn is already in progress")
	}
	a.turnOut = out
	a.mu.Unlock()

	turnID, err := a.client.Prompt(ctx, a.sessionID, blocks)
	if err != nil {
		a.mu.Lock()
		a.turnOut = nil
		a.mu.Unlock()
		close(out)
		return nil, err
	}

	a.mu.Lock()
	a.activeTurn = turnID
	a.mu.Unlock()

	go func() {
		<-ctx.Done()
		a.mu.Lock()
		stillActive := a.activeTurn == turnID
		a.mu.Unlock()
		if stillActive {
			_ = a.client.Cancel(context.Background(), a.sessionID, turnID)
		}
	}()

	return out, nil
}

func (a *AttachedApp) invokeSlash(ctx context.Context, line string) (<-chan ui.StreamEvent, error) {
	out := make(chan ui.StreamEvent, 16)
	go func() {
		defer close(out)
		raw := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "/"))
		fields := strings.Fields(raw)
		if len(fields) == 0 {
			out <- ui.StreamEvent{Type: ui.StreamDone}
			return
		}
		path, args := a.matchOpPath(fields)
		res, err := a.client.OpsInvoke(ctx, protocol.OpsInvokeParams{
			SessionID: a.sessionID,
			Path:      path,
			Args:      args,
		})
		if err != nil {
			out <- ui.StreamEvent{Type: ui.StreamError, Err: err}
			out <- ui.StreamEvent{Type: ui.StreamDone}
			return
		}
		if res.Quit {
			out <- ui.StreamEvent{Type: ui.StreamQuit}
			out <- ui.StreamEvent{Type: ui.StreamDone}
			return
		}
		if res.Clipboard != "" {
			out <- ui.StreamEvent{Type: ui.StreamCopyToClipboard, Text: res.Clipboard}
		}
		if res.ThemeName != "" {
			out <- ui.StreamEvent{Type: ui.StreamSetTheme, Text: res.ThemeName}
		}
		if res.Messages != "" {
			out <- ui.StreamEvent{Type: ui.StreamInfo, Text: res.Messages + "\n"}
		}
		if res.OpenDialog != "" {
			out <- ui.StreamEvent{
				Type: ui.StreamInfo,
				Text: fmt.Sprintf("Dialog %q is managed by the host session; pass arguments directly (see /help) or run in-process without --attach.\n", res.OpenDialog),
			}
		}
		out <- ui.StreamEvent{Type: ui.StreamDone}
	}()
	return out, nil
}

func (a *AttachedApp) matchOpPath(fields []string) ([]string, string) {
	a.mu.Lock()
	ops := a.cachedOps
	a.mu.Unlock()

	bestLen := 0
	var bestPath []string
	for _, op := range ops {
		if len(op.Path) > len(fields) || len(op.Path) <= bestLen {
			continue
		}
		match := true
		for i := range op.Path {
			if !strings.EqualFold(op.Path[i], fields[i]) {
				match = false
				break
			}
		}
		if match {
			bestLen = len(op.Path)
			bestPath = op.Path
		}
	}
	if bestLen == 0 {
		return fields[:1], strings.Join(fields[1:], " ")
	}
	return bestPath, strings.Join(fields[bestLen:], " ")
}

func (a *AttachedApp) onEvent(ev protocol.Event) {
	a.mu.Lock()
	if ev.Seq > a.latestSeq {
		a.latestSeq = ev.Seq
	}
	out := a.turnOut
	tUI := a.targetUI
	if ev.Type == protocol.EventStatus && ev.Status != nil {
		a.statusCache = ui.StatusBar{
			Mode:   ev.Status.Mode,
			Left:   ev.Status.Left,
			Right:  ev.Status.Right,
			Detail: ev.Status.Detail,
		}
	}
	if ev.Type == protocol.EventTurnDone || ev.Type == protocol.EventSessionClosed {
		a.turnOut = nil
		a.activeTurn = ""
	}
	a.mu.Unlock()

	if ev.Type == protocol.EventStatus && ev.Status != nil {
		if tUI != nil {
			_ = tUI.SetStatus(ui.StatusBar{
				Mode:   ev.Status.Mode,
				Left:   ev.Status.Left,
				Right:  ev.Status.Right,
				Detail: ev.Status.Detail,
			})
		}
		return
	}

	if ev.Type == protocol.EventResyncRequired {
		go a.resync()
		return
	}

	mapped, ok := a.toStreamEvent(ev)
	if !ok {
		return
	}

	if out != nil {
		out <- mapped
		if ev.Type == protocol.EventTurnDone || ev.Type == protocol.EventSessionClosed {
			close(out)
		}
		return
	}
	if tUI != nil && ev.Type != protocol.EventTurnDone {
		_ = tUI.RenderStream(mapped)
	}
}

func (a *AttachedApp) resync() {
	snap, err := a.client.SessionSnapshot(context.Background(), a.sessionID)
	if err != nil {
		return
	}
	_, _ = a.client.SessionAttach(context.Background(), a.sessionID, snap.LatestSeq)
	if a.targetUI == nil {
		return
	}
	_ = a.targetUI.RenderStream(ui.StreamEvent{Type: ui.StreamClearScrollback})
	for _, entry := range snap.Transcript {
		role := ui.ScrollbackUser
		if entry.Role == "assistant" {
			role = ui.ScrollbackAssistant
		}
		_ = a.targetUI.RenderStream(ui.StreamEvent{
			Type:           ui.StreamScrollback,
			ScrollbackRole: role,
			Text:           entry.Text,
		})
	}
}

func (a *AttachedApp) toStreamEvent(ev protocol.Event) (ui.StreamEvent, bool) {
	switch ev.Type {
	case protocol.EventText:
		return ui.StreamEvent{Type: ui.StreamTextDelta, Text: ev.Text}, true
	case protocol.EventReasoning:
		return ui.StreamEvent{Type: ui.StreamReasoningDelta, Text: ev.Text}, true
	case protocol.EventToolStart:
		return ui.StreamEvent{
			Type:       ui.StreamToolStart,
			ToolName:   ev.ToolName,
			ToolCallID: ev.ToolCallID,
			Text:       ev.Text,
			Badge:      ev.Badge,
		}, true
	case protocol.EventToolOutput:
		return ui.StreamEvent{
			Type:       ui.StreamToolOutput,
			ToolName:   ev.ToolName,
			ToolCallID: ev.ToolCallID,
			Text:       ev.Text,
		}, true
	case protocol.EventToolResult:
		return ui.StreamEvent{
			Type:       ui.StreamToolResult,
			ToolName:   ev.ToolName,
			ToolCallID: ev.ToolCallID,
			Text:       ev.Text,
			Diff:       ev.Diff,
			ExitCode:   ev.ExitCode,
			IsError:    ev.IsError,
		}, true
	case protocol.EventInfo:
		return ui.StreamEvent{Type: ui.StreamInfo, Text: ev.Text}, true
	case protocol.EventError:
		return ui.StreamEvent{Type: ui.StreamError, Text: ev.Text, IsError: true}, true
	case protocol.EventThinkingBudget:
		return ui.StreamEvent{Type: ui.StreamThinkingBudget, Text: ev.Text}, true
	case protocol.EventScrollbackReset:
		return ui.StreamEvent{Type: ui.StreamClearScrollback}, true
	case protocol.EventScrollback:
		role := ui.ScrollbackUser
		switch ev.ScrollbackRole {
		case "assistant":
			role = ui.ScrollbackAssistant
		case "info":
			role = ui.ScrollbackInfo
		}
		return ui.StreamEvent{Type: ui.StreamScrollback, ScrollbackRole: role, Text: ev.Text}, true
	case protocol.EventCopyToClipboard:
		return ui.StreamEvent{Type: ui.StreamCopyToClipboard, Text: ev.Text}, true
	case protocol.EventThemeChanged:
		return ui.StreamEvent{Type: ui.StreamSetTheme, Text: ev.Text}, true
	case protocol.EventInteractionRequest:
		if ev.Interaction == nil {
			return ui.StreamEvent{}, false
		}
		in := ev.Interaction
		if in.Kind == protocol.InteractionAsk {
			replyCh := make(chan ui.AskAnswer, 1)
			opts := make([]ui.AskOption, 0, len(in.Options))
			for _, o := range in.Options {
				opts = append(opts, ui.AskOption{Label: o.Label, Description: o.Description})
			}
			go func(id string) {
				ans := <-replyCh
				_ = a.client.RespondInteraction(context.Background(), protocol.InteractionRespondParams{
					SessionID:     a.sessionID,
					InteractionID: id,
					Answer:        &protocol.AskAnswerPayload{Index: ans.Index, Text: ans.Text},
					ClientID:      a.clientID,
				})
			}(in.InteractionID)
			return ui.StreamEvent{
				Type:           ui.StreamAskUser,
				AskQuestion:    in.Question,
				AskOptions:     opts,
				AskRecommended: in.Recommended,
				AskReply:       replyCh,
			}, true
		}
		replyCh := make(chan ui.ConfirmDecision, 1)
		go func(id string) {
			d := <-replyCh
			dec := protocol.DecisionDeny
			switch d {
			case ui.ConfirmOnce:
				dec = protocol.DecisionOnce
			case ui.ConfirmSession:
				dec = protocol.DecisionSession
			}
			_ = a.client.RespondInteraction(context.Background(), protocol.InteractionRespondParams{
				SessionID:     a.sessionID,
				InteractionID: id,
				Decision:      dec,
				ClientID:      a.clientID,
			})
		}(in.InteractionID)
		return ui.StreamEvent{
			Type:         ui.StreamToolConfirm,
			ToolName:     in.ToolName,
			ToolCallID:   in.ToolCallID,
			Text:         in.Text,
			Diff:         in.Diff,
			ConfirmReply: replyCh,
		}, true
	case protocol.EventTurnDone, protocol.EventSessionClosed:
		return ui.StreamEvent{Type: ui.StreamDone}, true
	default:
		return ui.StreamEvent{}, false
	}
}
