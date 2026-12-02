package daemon

import (
	"context"
	"encoding/base64"
	"fmt"
	"log/slog"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/undeadindustries/sagittarius/internal/agent"
	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/engine"
	"github.com/undeadindustries/sagittarius/internal/promptimg"
	"github.com/undeadindustries/sagittarius/internal/protocol"
	"github.com/undeadindustries/sagittarius/internal/protocol/jsonrpc"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/slash"
	"github.com/undeadindustries/sagittarius/internal/ui"
)

const defaultConfirmTimeout = 300 * time.Second

type pendingInteraction struct {
	payload      protocol.InteractionPayload
	confirmReply chan ui.ConfirmDecision
	askReply     chan ui.AskAnswer
	timer        *time.Timer
	resolved     bool
}

type managedSession struct {
	id             string
	eng            *engine.Session
	app            *agent.App
	logger         *slog.Logger
	ctx            context.Context
	cancel         context.CancelFunc
	confirmTimeout time.Duration
	subQueueCap    int
	coalesceWindow time.Duration
	beforeTurnHook func(sessionID string)
	onSessionDead  func(sessionID string)
	onTurnEnd      func()

	// opMu serializes App-level mutations (RebuildRunner, InvokeOperation) per
	// session so concurrent settings/set or ops/invoke RPCs never race on App
	// fields while keeping ms.mu non-blocking for event streaming.
	opMu sync.Mutex

	mu           sync.Mutex
	closed       bool
	ring         *eventRing
	subSeq       atomic.Uint64
	subs         map[uint64]*subscriber
	connSubs     map[*jsonrpc.Conn]uint64
	interactions map[string]*pendingInteraction
	activeTurnID string
	turnCancel   context.CancelFunc
}

type sessionParams struct {
	eng            *engine.Session
	app            *agent.App
	parentCtx      context.Context
	logger         *slog.Logger
	ringMaxEvents  int
	ringMaxBytes   int
	subQueueCap    int
	coalesceWindow time.Duration
	confirmTimeout time.Duration
	beforeTurnHook func(sessionID string)
	onSessionDead  func(sessionID string)
	onTurnEnd      func()
}

func newManagedSession(p sessionParams) *managedSession {
	ctx, cancel := context.WithCancel(p.parentCtx)
	timeout := p.confirmTimeout
	if timeout <= 0 {
		timeout = defaultConfirmTimeout
	}
	return &managedSession{
		id:             p.eng.SessionID,
		eng:            p.eng,
		app:            p.app,
		logger:         p.logger,
		ctx:            ctx,
		cancel:         cancel,
		confirmTimeout: timeout,
		subQueueCap:    p.subQueueCap,
		coalesceWindow: p.coalesceWindow,
		beforeTurnHook: p.beforeTurnHook,
		onSessionDead:  p.onSessionDead,
		onTurnEnd:      p.onTurnEnd,
		ring:           newEventRing(p.ringMaxEvents, p.ringMaxBytes),
		subs:           make(map[uint64]*subscriber),
		connSubs:       make(map[*jsonrpc.Conn]uint64),
		interactions:   make(map[string]*pendingInteraction),
	}
}

func (ms *managedSession) Handle() protocol.SessionHandle {
	st := ms.app.Status()
	activeID := config.NormalizeProviderID(ms.eng.Runner.ActiveProviderID())
	provLabel := config.ProviderDisplayID(activeID)
	needsOnboarding := engine.StartupNeedsOnboarding(ms.ctx, ms.eng.Docs, ms.eng.Runner)
	notice := ""
	if !needsOnboarding {
		if genErr := ms.eng.Runner.GeneratorError(); genErr != nil {
			notice = genErr.Error()
		}
	}
	return protocol.SessionHandle{
		SessionID:         ms.id,
		Root:              ms.eng.Root,
		Mode:              ms.eng.Runner.InteractionMode().String(),
		Model:             ms.eng.Runner.Model(),
		Provider:          provLabel,
		Yolo:              ms.eng.Runner.ApprovalMode() == agent.ApprovalYolo,
		NeedsOnboarding:   needsOnboarding,
		Notice:            notice,
		LoadedMemoryFiles: ms.eng.Runner.LoadedMemoryFiles(),
		Status: protocol.StatusSnapshot{
			Mode:   st.Mode,
			Left:   st.Left,
			Right:  st.Right,
			Detail: st.Detail,
		},
		LatestSeq: ms.ring.LatestSeq(),
	}
}

func (ms *managedSession) HasActiveTurn() bool {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	return ms.activeTurnID != ""
}

func (ms *managedSession) Attach(conn *jsonrpc.Conn, afterSeq uint64) protocol.SessionAttachResult {
	ms.mu.Lock()
	if prevID, exists := ms.connSubs[conn]; exists {
		if oldSub, ok := ms.subs[prevID]; ok {
			oldSub.Close()
			delete(ms.subs, prevID)
		}
		delete(ms.connSubs, conn)
	}

	replayed, _, resync := ms.ring.ReplayAfter(afterSeq)
	pending := ms.pendingInteractionsLocked()

	subID := ms.subSeq.Add(1)
	sub := newSubscriber(subID, ms.id, conn, ms.subQueueCap, ms.coalesceWindow, func(stalledID uint64) {
		ms.mu.Lock()
		if cur, ok := ms.subs[stalledID]; ok {
			delete(ms.subs, stalledID)
			if ms.connSubs[cur.conn] == stalledID {
				delete(ms.connSubs, cur.conn)
			}
		}
		ms.mu.Unlock()
	})

	if !resync {
		sub.SeedReplay(replayed)
		ms.subs[subID] = sub
		ms.connSubs[conn] = subID
	} else {
		sub.Close()
	}
	ms.mu.Unlock()

	return protocol.SessionAttachResult{
		Session:        ms.Handle(),
		ReplayedEvents: len(replayed),
		ResyncRequired: resync,
		Pending:        pending,
	}
}

func (ms *managedSession) Detach(conn *jsonrpc.Conn) {
	ms.mu.Lock()
	id, ok := ms.connSubs[conn]
	var sub *subscriber
	if ok {
		sub = ms.subs[id]
		delete(ms.subs, id)
		delete(ms.connSubs, conn)
	}
	ms.mu.Unlock()
	if sub != nil {
		sub.Close()
	}
}

func (ms *managedSession) Snapshot() protocol.SessionSnapshotResult {
	ms.mu.Lock()
	activeTurn := ms.activeTurnID
	pending := ms.pendingInteractionsLocked()
	ms.mu.Unlock()

	hist := ms.eng.Runner.History()
	transcript := make([]protocol.TranscriptEntry, 0, len(hist))
	for _, msg := range hist {
		var parts []string
		for _, p := range msg.Parts {
			if p.Text != "" {
				parts = append(parts, p.Text)
			}
		}
		joined := strings.TrimSpace(strings.Join(parts, "\n"))
		if joined == "" {
			continue
		}
		role := "user"
		if msg.Role == provider.RoleModel {
			role = "assistant"
		}
		transcript = append(transcript, protocol.TranscriptEntry{Role: role, Text: joined})
	}

	return protocol.SessionSnapshotResult{
		Session:    ms.Handle(),
		LatestSeq:  ms.ring.LatestSeq(),
		ActiveTurn: activeTurn,
		Transcript: transcript,
		Pending:    pending,
	}
}

func (ms *managedSession) pendingInteractionsLocked() []protocol.InteractionPayload {
	if len(ms.interactions) == 0 {
		return nil
	}
	out := make([]protocol.InteractionPayload, 0, len(ms.interactions))
	for _, pi := range ms.interactions {
		if !pi.resolved {
			out = append(out, pi.payload)
		}
	}
	return out
}

func (ms *managedSession) emit(ev protocol.Event) protocol.Event {
	ms.mu.Lock()
	if ms.closed {
		ms.mu.Unlock()
		return ev
	}
	ev.SessionID = ms.id
	sequenced := ms.ring.Append(ev)
	subs := make([]*subscriber, 0, len(ms.subs))
	for _, sub := range ms.subs {
		subs = append(subs, sub)
	}
	ms.mu.Unlock()

	for _, sub := range subs {
		sub.Enqueue(sequenced)
	}
	return sequenced
}

func (ms *managedSession) StartPrompt(blocks []protocol.ContentBlock) (string, error) {
	prompt, err := decodePromptBlocks(blocks)
	if err != nil {
		return "", err
	}

	ms.mu.Lock()
	if ms.closed {
		ms.mu.Unlock()
		return "", &jsonrpc.RPCError{Code: protocol.ErrCodeUnknownSession, Message: "session is closed"}
	}
	if ms.activeTurnID != "" {
		ms.mu.Unlock()
		return "", &jsonrpc.RPCError{Code: protocol.ErrCodeTurnInProgress, Message: "a turn is already in progress"}
	}
	turnID := "turn-" + uuid.NewString()
	turnCtx, turnCancel := context.WithCancel(ms.ctx)
	ms.activeTurnID = turnID
	ms.turnCancel = turnCancel
	ms.mu.Unlock()

	go ms.runSupervisedTurn(turnCtx, turnCancel, turnID, func(ctx context.Context) (<-chan ui.StreamEvent, error) {
		return ms.app.HandlePrompt(ctx, prompt)
	})
	return turnID, nil
}

func (ms *managedSession) startFollowUpTurn(submitPrompt string) (string, error) {
	ms.mu.Lock()
	if ms.closed {
		ms.mu.Unlock()
		return "", &jsonrpc.RPCError{Code: protocol.ErrCodeUnknownSession, Message: "session is closed"}
	}
	if ms.activeTurnID != "" {
		ms.mu.Unlock()
		return "", &jsonrpc.RPCError{Code: protocol.ErrCodeTurnInProgress, Message: "a turn is already in progress"}
	}
	turnID := "turn-" + uuid.NewString()
	turnCtx, turnCancel := context.WithCancel(ms.ctx)
	ms.activeTurnID = turnID
	ms.turnCancel = turnCancel
	ms.mu.Unlock()

	go ms.runSupervisedTurn(turnCtx, turnCancel, turnID, func(ctx context.Context) (<-chan ui.StreamEvent, error) {
		return ms.eng.Runner.RunTurn(ctx, submitPrompt)
	})
	return turnID, nil
}

func (ms *managedSession) runSupervisedTurn(
	turnCtx context.Context,
	turnCancel context.CancelFunc,
	turnID string,
	start func(context.Context) (<-chan ui.StreamEvent, error),
) {
	defer func() {
		turnCancel()
		ms.mu.Lock()
		if ms.activeTurnID == turnID {
			ms.activeTurnID = ""
			ms.turnCancel = nil
		}
		ms.mu.Unlock()

		if r := recover(); r != nil {
			stack := string(debug.Stack())
			ms.logger.Error("session turn panicked; isolating crash to session",
				"panic", fmt.Sprint(r),
				"stack", stack,
			)
			ms.emit(protocol.Event{
				TurnID: turnID,
				Type:   protocol.EventError,
				Text:   fmt.Sprintf("internal session crash: %v", r),
			})
			_ = ms.Close("panic")
			if ms.onSessionDead != nil {
				ms.onSessionDead(ms.id)
			}
		}
		if ms.onTurnEnd != nil {
			ms.onTurnEnd()
		}
	}()

	if ms.beforeTurnHook != nil {
		ms.beforeTurnHook(ms.id)
	}

	events, err := start(turnCtx)
	if err != nil {
		ms.emit(protocol.Event{
			TurnID:  turnID,
			Type:    protocol.EventError,
			Text:    err.Error(),
			IsError: true,
		})
		ms.emit(protocol.Event{TurnID: turnID, Type: protocol.EventTurnDone})
		return
	}

	for ev := range events {
		ms.handleStreamEvent(turnCtx, turnID, ev)
	}
	st := ms.app.Status()
	ms.emit(protocol.Event{
		TurnID: turnID,
		Type:   protocol.EventStatus,
		Status: &protocol.StatusSnapshot{
			Mode:   st.Mode,
			Left:   st.Left,
			Right:  st.Right,
			Detail: st.Detail,
		},
	})
}

func (ms *managedSession) handleStreamEvent(turnCtx context.Context, turnID string, ev ui.StreamEvent) {
	switch ev.Type {
	case ui.StreamTextDelta:
		ms.emit(protocol.Event{TurnID: turnID, Type: protocol.EventText, Text: ev.Text})
	case ui.StreamReasoningDelta:
		ms.emit(protocol.Event{TurnID: turnID, Type: protocol.EventReasoning, Text: ev.Text})
	case ui.StreamToolStart:
		ms.emit(protocol.Event{
			TurnID:     turnID,
			Type:       protocol.EventToolStart,
			ToolName:   ev.ToolName,
			ToolCallID: ev.ToolCallID,
			Text:       ev.Text,
			Badge:      ev.Badge,
		})
	case ui.StreamToolOutput:
		ms.emit(protocol.Event{
			TurnID:     turnID,
			Type:       protocol.EventToolOutput,
			ToolName:   ev.ToolName,
			ToolCallID: ev.ToolCallID,
			Text:       ev.Text,
		})
	case ui.StreamToolResult:
		ms.emit(protocol.Event{
			TurnID:     turnID,
			Type:       protocol.EventToolResult,
			ToolName:   ev.ToolName,
			ToolCallID: ev.ToolCallID,
			Text:       ev.Text,
			Diff:       ev.Diff,
			ExitCode:   ev.ExitCode,
			IsError:    ev.IsError,
		})
	case ui.StreamInfo:
		ms.emit(protocol.Event{TurnID: turnID, Type: protocol.EventInfo, Text: ev.Text})
	case ui.StreamError:
		text := ev.Text
		if text == "" && ev.Err != nil {
			text = ev.Err.Error()
		}
		ms.emit(protocol.Event{TurnID: turnID, Type: protocol.EventError, Text: text, IsError: true})
	case ui.StreamThinkingBudget:
		ms.emit(protocol.Event{TurnID: turnID, Type: protocol.EventThinkingBudget, Text: ev.Text})
	case ui.StreamClearScrollback:
		ms.emit(protocol.Event{TurnID: turnID, Type: protocol.EventScrollbackReset})
	case ui.StreamScrollback:
		role := "user"
		switch ev.ScrollbackRole {
		case ui.ScrollbackAssistant:
			role = "assistant"
		case ui.ScrollbackInfo:
			role = "info"
		}
		ms.emit(protocol.Event{TurnID: turnID, Type: protocol.EventScrollback, ScrollbackRole: role, Text: ev.Text})
	case ui.StreamOpenDialog:
		ms.emit(protocol.Event{TurnID: turnID, Type: protocol.EventOpenDialog, Dialog: string(ev.Dialog)})
	case ui.StreamCopyToClipboard:
		ms.emit(protocol.Event{TurnID: turnID, Type: protocol.EventCopyToClipboard, Text: ev.Text})
	case ui.StreamSetTheme:
		ms.emit(protocol.Event{TurnID: turnID, Type: protocol.EventThemeChanged, Text: ev.Text})
	case ui.StreamToolConfirm:
		ms.registerConfirmInteraction(turnCtx, turnID, ev)
	case ui.StreamAskUser:
		ms.registerAskInteraction(turnCtx, turnID, ev)
	case ui.StreamDone:
		ms.emit(protocol.Event{TurnID: turnID, Type: protocol.EventTurnDone})
	}
}

func (ms *managedSession) registerConfirmInteraction(turnCtx context.Context, turnID string, ev ui.StreamEvent) {
	id := "int-" + uuid.NewString()
	deadline := time.Now().UTC().Add(ms.confirmTimeout)
	payload := protocol.InteractionPayload{
		InteractionID: id,
		Kind:          protocol.InteractionConfirm,
		ToolName:      ev.ToolName,
		ToolCallID:    ev.ToolCallID,
		Text:          ev.Text,
		Diff:          ev.Diff,
		Deadline:      deadline.Format(time.RFC3339Nano),
	}

	pi := &pendingInteraction{
		payload:      payload,
		confirmReply: ev.ConfirmReply,
	}
	pi.timer = time.AfterFunc(ms.confirmTimeout, func() {
		_ = ms.resolveConfirm(id, protocol.DecisionDeny, "timeout")
	})

	ms.mu.Lock()
	ms.interactions[id] = pi
	ms.mu.Unlock()

	ms.emit(protocol.Event{
		TurnID:      turnID,
		Type:        protocol.EventInteractionRequest,
		Interaction: &payload,
	})

	go func() {
		<-turnCtx.Done()
		_ = ms.resolveConfirm(id, protocol.DecisionDeny, "canceled")
	}()
}

func (ms *managedSession) registerAskInteraction(turnCtx context.Context, turnID string, ev ui.StreamEvent) {
	id := "int-" + uuid.NewString()
	deadline := time.Now().UTC().Add(ms.confirmTimeout)
	opts := make([]protocol.AskOption, 0, len(ev.AskOptions))
	for _, o := range ev.AskOptions {
		opts = append(opts, protocol.AskOption{Label: o.Label, Description: o.Description})
	}
	payload := protocol.InteractionPayload{
		InteractionID: id,
		Kind:          protocol.InteractionAsk,
		Question:      ev.AskQuestion,
		Options:       opts,
		Recommended:   ev.AskRecommended,
		Deadline:      deadline.Format(time.RFC3339Nano),
	}

	pi := &pendingInteraction{
		payload:  payload,
		askReply: ev.AskReply,
	}
	pi.timer = time.AfterFunc(ms.confirmTimeout, func() {
		_ = ms.resolveAsk(id, protocol.AskAnswerPayload{Index: -1}, "timeout")
	})

	ms.mu.Lock()
	ms.interactions[id] = pi
	ms.mu.Unlock()

	ms.emit(protocol.Event{
		TurnID:      turnID,
		Type:        protocol.EventInteractionRequest,
		Interaction: &payload,
	})

	go func() {
		<-turnCtx.Done()
		_ = ms.resolveAsk(id, protocol.AskAnswerPayload{Index: -1}, "canceled")
	}()
}

func (ms *managedSession) RespondInteraction(in protocol.InteractionRespondParams) error {
	ms.mu.Lock()
	pi, ok := ms.interactions[in.InteractionID]
	ms.mu.Unlock()
	if !ok {
		return &jsonrpc.RPCError{Code: protocol.ErrCodeAlreadyResolved, Message: "unknown or expired interaction"}
	}
	by := strings.TrimSpace(in.ClientID)
	if by == "" {
		by = "client"
	}
	if pi.payload.Kind == protocol.InteractionAsk {
		ans := protocol.AskAnswerPayload{Index: -1}
		if in.Answer != nil {
			ans = *in.Answer
		}
		return ms.resolveAsk(in.InteractionID, ans, by)
	}
	return ms.resolveConfirm(in.InteractionID, in.Decision, by)
}

func (ms *managedSession) resolveConfirm(id, rawDecision, by string) error {
	ms.mu.Lock()
	pi, ok := ms.interactions[id]
	if !ok || pi.resolved {
		ms.mu.Unlock()
		return &jsonrpc.RPCError{Code: protocol.ErrCodeAlreadyResolved, Message: "interaction already resolved"}
	}
	pi.resolved = true
	delete(ms.interactions, id)
	ms.mu.Unlock()

	if pi.timer != nil {
		pi.timer.Stop()
	}

	decision := ui.ConfirmDeny
	norm := protocol.DecisionDeny
	switch strings.ToLower(strings.TrimSpace(rawDecision)) {
	case protocol.DecisionOnce:
		decision = ui.ConfirmOnce
		norm = protocol.DecisionOnce
	case protocol.DecisionSession:
		decision = ui.ConfirmSession
		norm = protocol.DecisionSession
	}

	if pi.confirmReply != nil {
		select {
		case pi.confirmReply <- decision:
		default:
		}
	}

	ms.emit(protocol.Event{
		Type:          protocol.EventInteractionResolved,
		InteractionID: id,
		Decision:      norm,
		AnsweredBy:    by,
	})
	return nil
}

func (ms *managedSession) resolveAsk(id string, ans protocol.AskAnswerPayload, by string) error {
	ms.mu.Lock()
	pi, ok := ms.interactions[id]
	if !ok || pi.resolved {
		ms.mu.Unlock()
		return &jsonrpc.RPCError{Code: protocol.ErrCodeAlreadyResolved, Message: "interaction already resolved"}
	}
	pi.resolved = true
	delete(ms.interactions, id)
	ms.mu.Unlock()

	if pi.timer != nil {
		pi.timer.Stop()
	}

	if pi.askReply != nil {
		select {
		case pi.askReply <- ui.AskAnswer{Index: ans.Index, Text: ans.Text}:
		default:
		}
	}

	ms.emit(protocol.Event{
		Type:          protocol.EventInteractionResolved,
		InteractionID: id,
		Decision:      ans.Text,
		AnsweredBy:    by,
	})
	return nil
}

func (ms *managedSession) CancelTurn(turnID string) {
	ms.mu.Lock()
	if turnID != "" && ms.activeTurnID != "" && ms.activeTurnID != turnID {
		ms.mu.Unlock()
		return
	}
	cancel := ms.turnCancel
	ms.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (ms *managedSession) Rebuild(ctx context.Context) {
	ms.opMu.Lock()
	defer ms.opMu.Unlock()
	if ms.HasActiveTurn() {
		return
	}
	_, _, _ = ms.app.RebuildRunner(ctx)
}

func (ms *managedSession) InvokeOperation(ctx context.Context, path []string, args string) (protocol.OpsInvokeResult, error) {
	ms.opMu.Lock()
	defer ms.opMu.Unlock()
	res := ms.app.InvokeOperation(ctx, path, args)
	if res.Err != nil {
		return protocol.OpsInvokeResult{}, res.Err
	}
	out := protocol.OpsInvokeResult{
		Handled:    res.Handled,
		Messages:   strings.Join(res.Messages, "\n"),
		OpenDialog: string(res.OpenDialog),
		Quit:       res.Quit,
		ThemeName:  res.ThemeName,
		Clipboard:  res.Clipboard,
	}
	if res.ClearScrollback {
		ms.emit(protocol.Event{Type: protocol.EventScrollbackReset})
	}
	for _, entry := range res.Scrollback {
		role := "user"
		switch entry.Role {
		case slash.ScrollAssistant:
			role = "assistant"
		case slash.ScrollInfo:
			role = "info"
		}
		ms.emit(protocol.Event{Type: protocol.EventScrollback, ScrollbackRole: role, Text: entry.Text})
	}
	if out.Messages != "" {
		ms.emit(protocol.Event{Type: protocol.EventInfo, Text: out.Messages + "\n"})
	}
	if res.SubmitPrompt != "" {
		tid, err := ms.startFollowUpTurn(res.SubmitPrompt)
		if err != nil {
			return out, err
		}
		out.TurnID = tid
	}
	st := ms.app.Status()
	ms.emit(protocol.Event{
		Type: protocol.EventStatus,
		Status: &protocol.StatusSnapshot{
			Mode:   st.Mode,
			Left:   st.Left,
			Right:  st.Right,
			Detail: st.Detail,
		},
	})
	return out, nil
}

func (ms *managedSession) Close(reason string) error {
	ms.mu.Lock()
	if ms.closed {
		ms.mu.Unlock()
		return nil
	}
	cancel := ms.turnCancel
	pendingIDs := make([]string, 0, len(ms.interactions))
	for id := range ms.interactions {
		pendingIDs = append(pendingIDs, id)
	}
	ms.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	for _, id := range pendingIDs {
		_ = ms.resolveConfirm(id, protocol.DecisionDeny, "closed")
	}

	ms.emit(protocol.Event{
		Type: protocol.EventSessionClosed,
		Text: reason,
	})

	ms.mu.Lock()
	ms.closed = true
	subs := make([]*subscriber, 0, len(ms.subs))
	for id, sub := range ms.subs {
		subs = append(subs, sub)
		delete(ms.subs, id)
	}
	clear(ms.connSubs)
	ms.mu.Unlock()

	// Brief yield so subscriber pumps flush session_closed before teardown.
	time.Sleep(10 * time.Millisecond)
	for _, sub := range subs {
		sub.Close()
	}
	ms.cancel()
	return ms.eng.Close()
}

func decodePromptBlocks(blocks []protocol.ContentBlock) (ui.Prompt, error) {
	var p ui.Prompt
	for _, b := range blocks {
		switch b.Type {
		case protocol.ContentText, "":
			if p.Text != "" && b.Text != "" {
				p.Text += "\n"
			}
			p.Text += b.Text
		case protocol.ContentResource:
			if p.Text != "" && b.Text != "" {
				p.Text += "\n"
			}
			p.Text += b.Text
		case protocol.ContentImage:
			normMIME := promptimg.NormalizeMIME(b.MIMEType)
			if !promptimg.Allowed(normMIME) {
				return p, &jsonrpc.RPCError{
					Code:    protocol.ErrCodeInvalidImage,
					Message: fmt.Sprintf("unsupported image MIME type %q", b.MIMEType),
				}
			}
			raw, err := base64.StdEncoding.DecodeString(b.Data)
			if err != nil {
				return p, &jsonrpc.RPCError{
					Code:    protocol.ErrCodeInvalidImage,
					Message: fmt.Sprintf("invalid base64 image payload: %v", err),
				}
			}
			if err := promptimg.Validate(normMIME, len(raw)); err != nil {
				return p, &jsonrpc.RPCError{
					Code:    protocol.ErrCodeInvalidImage,
					Message: err.Error(),
				}
			}
			p.Images = append(p.Images, ui.Image{MIMEType: normMIME, Data: raw})
		default:
			return p, &jsonrpc.RPCError{
				Code:    jsonrpc.ErrInvalidParams,
				Message: fmt.Sprintf("unsupported content block type %q", b.Type),
			}
		}
	}
	return p, nil
}
