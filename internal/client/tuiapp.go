package client

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/undeadindustries/sagittarius/internal/modes"
	"github.com/undeadindustries/sagittarius/internal/planflow"
	"github.com/undeadindustries/sagittarius/internal/selfupdate"
	"github.com/undeadindustries/sagittarius/internal/slash"
	"github.com/undeadindustries/sagittarius/internal/ui"
	pkgclient "github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

const (
	// deliveryQueueCap bounds events buffered for a slow consumer. Past it,
	// non-terminal events are dropped and a resync is scheduled instead of
	// growing memory without limit.
	deliveryQueueCap = 8192
	// turnStreamBuffer is the channel buffer handed to the TUI per turn.
	turnStreamBuffer = 64
	// backgroundRPCTimeout bounds resync and ops-refresh calls that run off
	// any caller's context.
	backgroundRPCTimeout = 10 * time.Second
)

// AttachedApp adapts a daemon-managed Protocol v2 session to ui.App,
// ui.PromptApp, and ui.Completer so Bubble Tea (and headless callers) can
// drive a remote or local daemon session with zero Charm dependencies in
// internal/client.
type AttachedApp struct {
	client       *pkgclient.Client
	ownsClient   bool
	dialDaemonFn func(ctx context.Context, opts pkgclient.DialOptions) (*pkgclient.Client, *protocol.InitializeResult, error)
	clientID     string
	root         string
	hostID       string
	targetUI     ui.UI
	closeOnce    sync.Once

	mu          sync.Mutex
	closed      bool
	sessionID   string
	unsub       func()
	latestSeq   uint64
	activeTurn  string
	turnOut     chan ui.StreamEvent
	openOuts    map[chan ui.StreamEvent]struct{}
	cachedOps   []protocol.OperationDescriptor
	statusCache ui.StatusBar
	statusSnap  protocol.StatusSnapshot
	// prompts maps an open interaction ID to the channel that releases its
	// reply goroutine when the daemon reports it resolved (by any client or a
	// timeout) before this TUI answers. Nil after Close.
	prompts map[string]openPrompt

	// Events reach the TUI through an ordered queue drained by one goroutine.
	// onEvent runs on the JSON-RPC notification worker; blocking it on a slow
	// consumer (a full turn channel, Bubble Tea's unbuffered Send, a Google Chat
	// HTTP call) would stall the connection's read loop and every pending Call.
	deliverMu   sync.Mutex
	deliverQ    []func()
	needResync  bool
	deliverWake chan struct{}
	deliverStop chan struct{}
	deliverDone chan struct{}

	opsRefreshing atomic.Bool
	opsDirty      atomic.Bool
}

// AttachSession subscribes client to sessionID, prefetches slash operations
// for non-blocking TUI completion, and returns a ready AttachedApp plus
// initial snapshot metadata.
func AttachSession(ctx context.Context, c *pkgclient.Client, sessionID, clientID string, targetUI ui.UI) (*AttachedApp, *protocol.SessionSnapshotResult, error) {
	// Callers render scrollback from their own TranscriptSnapshot; this one
	// only needs the sequence cursor and status, so skip the transcript.
	snap, err := c.SessionSnapshotWithParams(ctx, protocol.SessionSnapshotParams{SessionID: sessionID, OmitTranscript: true})
	if err != nil {
		return nil, nil, err
	}
	opsRes, err := c.OpsList(ctx, sessionID)
	if err != nil {
		return nil, nil, fmt.Errorf("list session operations: %w", err)
	}

	app := &AttachedApp{
		client:      c,
		sessionID:   sessionID,
		clientID:    clientID,
		root:        snap.Session.Root,
		hostID:      snap.Session.HostID,
		targetUI:    targetUI,
		latestSeq:   snap.LatestSeq,
		openOuts:    make(map[chan ui.StreamEvent]struct{}),
		prompts:     make(map[string]openPrompt),
		statusCache: statusBarFromSnapshot(snap.Session.Status, snap.Session.RunAsUser),
		statusSnap:  snap.Session.Status,
		cachedOps:   opsRes.Operations,
		deliverWake: make(chan struct{}, 1),
		deliverStop: make(chan struct{}),
		deliverDone: make(chan struct{}),
	}
	go app.runDelivery()

	app.mu.Lock()
	app.unsub = c.SubscribeSession(sessionID, app.onEvent)
	app.mu.Unlock()
	if _, err := c.SessionAttach(ctx, sessionID, snap.LatestSeq); err != nil {
		app.Close()
		return nil, nil, err
	}
	app.enqueuePendingInteractions(nil, targetUI, snap)
	return app, snap, nil
}

// currentSessionID returns the active daemon session ID safely under a.mu.
func (a *AttachedApp) currentSessionID() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.sessionID
}

// currentClient returns the active daemon client safely under a.mu.
func (a *AttachedApp) currentClient() *pkgclient.Client {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.client
}

// SetDaemonDialer overrides the function used by ReconnectAfterDaemonRestart to
// dial the replacement local daemon. Passing nil restores pkgclient.DialOrStartDaemon.
func (a *AttachedApp) SetDaemonDialer(fn func(ctx context.Context, opts pkgclient.DialOptions) (*pkgclient.Client, *protocol.InitializeResult, error)) {
	a.mu.Lock()
	a.dialDaemonFn = fn
	a.mu.Unlock()
}

// SessionID returns the currently attached daemon session ID.
func (a *AttachedApp) SessionID() string {
	return a.currentSessionID()
}

// Close detaches the subscription, stops event delivery, and closes any turn
// stream still open so a consumer ranging over it does not wait forever.
func (a *AttachedApp) Close() {
	a.closeOnce.Do(func() {
		a.mu.Lock()
		a.closed = true
		unsub := a.unsub
		a.unsub = nil
		var ownedCli *pkgclient.Client
		if a.ownsClient {
			ownedCli = a.client
			a.ownsClient = false
		}
		a.mu.Unlock()
		if unsub != nil {
			unsub()
		}
		if ownedCli != nil {
			_ = ownedCli.Close()
		}
		close(a.deliverStop)
		<-a.deliverDone

		a.mu.Lock()
		outs := make([]chan ui.StreamEvent, 0, len(a.openOuts))
		for out := range a.openOuts {
			outs = append(outs, out)
		}
		clear(a.openOuts)
		a.turnOut = nil
		a.activeTurn = ""
		for _, p := range a.prompts {
			close(p.release)
		}
		a.prompts = nil
		a.mu.Unlock()
		for _, out := range outs {
			close(out)
		}
	})
}

// enqueue appends fn to the ordered delivery queue. When the queue is full,
// non-terminal deliveries are dropped and a resync is scheduled; terminal ones
// (turn end, session close) are always kept so turn streams still close.
func (a *AttachedApp) enqueue(fn func(), mustKeep bool) {
	a.deliverMu.Lock()
	if len(a.deliverQ) >= deliveryQueueCap && !mustKeep {
		a.needResync = true
	} else {
		a.deliverQ = append(a.deliverQ, fn)
	}
	a.deliverMu.Unlock()
	select {
	case a.deliverWake <- struct{}{}:
	default:
	}
}

func (a *AttachedApp) runDelivery() {
	defer close(a.deliverDone)
	for {
		select {
		case <-a.deliverStop:
			return
		case <-a.deliverWake:
		}
		for {
			a.deliverMu.Lock()
			if len(a.deliverQ) == 0 {
				resync := a.needResync
				a.needResync = false
				a.deliverMu.Unlock()
				if !resync {
					break
				}
				a.resync()
				continue
			}
			fn := a.deliverQ[0]
			a.deliverQ[0] = nil
			a.deliverQ = a.deliverQ[1:]
			a.deliverMu.Unlock()

			fn()
			select {
			case <-a.deliverStop:
				return
			default:
			}
		}
	}
}

// deliver hands one event to the active turn stream, or to the target UI when
// no turn from this client is streaming. It runs only on the delivery
// goroutine.
func (a *AttachedApp) deliver(out chan ui.StreamEvent, tUI ui.UI, ev ui.StreamEvent, terminal, forwardIdle bool) {
	if out != nil {
		a.mu.Lock()
		_, open := a.openOuts[out]
		a.mu.Unlock()
		if !open {
			return
		}
		select {
		case out <- ev:
		case <-a.deliverStop:
			return
		}
		if terminal {
			a.closeOut(out)
		}
		return
	}
	if tUI != nil && (!terminal || forwardIdle) {
		_ = tUI.RenderStream(ev)
	}
}

func (a *AttachedApp) closeOut(out chan ui.StreamEvent) {
	a.mu.Lock()
	_, open := a.openOuts[out]
	delete(a.openOuts, out)
	a.mu.Unlock()
	if open {
		close(out)
	}
}

// refreshOpsAsync re-fetches the slash-operation list after events that can
// change it (turn end, slash operations, settings changes) so completion stays
// current for long-lived attachments. Overlapping triggers coalesce into one
// extra fetch.
func (a *AttachedApp) refreshOpsAsync() {
	a.opsDirty.Store(true)
	if !a.opsRefreshing.CompareAndSwap(false, true) {
		return
	}
	go func() {
		for {
			for a.opsDirty.Swap(false) {
				if !a.fetchOps() {
					a.opsRefreshing.Store(false)
					return
				}
			}
			a.opsRefreshing.Store(false)
			// A trigger that landed after the last Swap but before the Store
			// lost its CAS; pick it up here.
			if !a.opsDirty.Load() || !a.opsRefreshing.CompareAndSwap(false, true) {
				return
			}
		}
	}()
}

func (a *AttachedApp) fetchOps() bool {
	ctx, cancel := context.WithTimeout(context.Background(), backgroundRPCTimeout)
	defer cancel()
	cli := a.currentClient()
	if cli == nil {
		return false
	}
	res, err := cli.OpsList(ctx, a.currentSessionID())
	if err != nil || res == nil {
		return false
	}
	a.mu.Lock()
	a.cachedOps = res.Operations
	a.mu.Unlock()
	return true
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

var (
	_ ui.BtwAsker                = (*AttachedApp)(nil)
	_ ui.DaemonUpdateReconnector = (*AttachedApp)(nil)
	_ ui.ForceCanceler           = (*AttachedApp)(nil)
)

// CycleInteractionMode advances agent -> plan -> ask -> debug -> agent via the
// daemon's /mode operation, keeping Ctrl+Shift+M and Shift+Tab working in --attach.
func (a *AttachedApp) CycleInteractionMode(ctx context.Context) (<-chan ui.StreamEvent, error) {
	a.mu.Lock()
	rawMode := a.statusSnap.Mode
	if a.statusSnap.Pending != nil && strings.TrimSpace(a.statusSnap.Pending.Mode) != "" {
		rawMode = a.statusSnap.Pending.Mode
	}
	a.mu.Unlock()
	cur, err := modes.ParseMode(rawMode)
	if err != nil {
		cur = modes.ModeAgent
	}
	next := modes.CycleMode(cur)
	return a.SetModeByName(ctx, next.String())
}

// SetModeByName switches directly to the named interaction mode via the daemon.
func (a *AttachedApp) SetModeByName(ctx context.Context, name string) (<-chan ui.StreamEvent, error) {
	return a.invokeSlash(ctx, "/mode "+strings.TrimSpace(name))
}

// ForceCancel implements ui.ForceCanceler by sending a second Cancel RPC to the
// daemon asynchronously when the user presses Esc again during cancellation.
func (a *AttachedApp) ForceCancel() {
	a.mu.Lock()
	sid := a.sessionID
	turnID := a.activeTurn
	cli := a.client
	a.mu.Unlock()
	if cli == nil || sid == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), backgroundRPCTimeout)
		defer cancel()
		_ = cli.Cancel(ctx, sid, turnID)
	}()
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

	a.mu.Lock()
	leased := a.statusSnap.LeasedBy
	a.mu.Unlock()
	if leased != nil && leased.LeadBusy {
		leadLabel := strings.TrimSpace(leased.LeadTitle)
		if leadLabel == "" {
			leadLabel = leased.LeadSessionID
		}
		return nil, fmt.Errorf("team lead %q is actively working — wait for it to pause/finish, use /btw <question>, or run /team detach", leadLabel)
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

	out := make(chan ui.StreamEvent, turnStreamBuffer)
	a.mu.Lock()
	if a.turnOut != nil {
		a.mu.Unlock()
		return nil, errors.New("a turn is already in progress")
	}
	sid := a.sessionID
	cli := a.client
	a.turnOut = out
	a.openOuts[out] = struct{}{}
	a.mu.Unlock()

	turnID, err := cli.PromptWithMeta(ctx, sid, blocks, a.clientID, "")
	if err != nil {
		a.mu.Lock()
		if a.turnOut == out {
			a.turnOut = nil
		}
		a.mu.Unlock()
		a.enqueue(func() { a.closeOut(out) }, true)
		return nil, err
	}

	a.mu.Lock()
	a.activeTurn = turnID
	a.mu.Unlock()

	go func() {
		<-ctx.Done()
		a.mu.Lock()
		stillActive := a.activeTurn == turnID && a.sessionID == sid && a.client == cli
		a.mu.Unlock()
		if stillActive {
			_ = cli.Cancel(context.Background(), sid, turnID)
		}
	}()

	return out, nil
}

// AskBtw implements ui.BtwAsker by forking an isolated Side Question session on
// the daemon, streaming its single turn into a dedicated event channel without
// touching the attached main session's stream, auto-denying any interactive
// tool confirmations, and closing/deleting the ephemeral fork on completion or
// cancellation.
func (a *AttachedApp) AskBtw(ctx context.Context, question string) (<-chan ui.StreamEvent, error) {
	q := strings.TrimSpace(question)
	if q == "" {
		return nil, errors.New("side question cannot be empty")
	}

	cli := a.currentClient()
	forkRes, err := cli.SessionFork(ctx, protocol.SessionForkParams{
		ParentSessionID:       a.currentSessionID(),
		SideQuestion:          true,
		AutoDenyConfirmations: true,
	})
	if err != nil {
		return nil, fmt.Errorf("fork side question: %w", err)
	}
	child := forkRes.Session
	childID := child.SessionID

	cleanupChild := func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), backgroundRPCTimeout)
		defer cancel()
		_ = cli.SessionClose(cleanCtx, childID)
		if !child.Status.Temporary {
			_, _ = cli.SessionDelete(cleanCtx, protocol.SessionDeleteParams{
				Root:      child.Root,
				HostID:    child.HostID,
				SessionID: childID,
			})
		}
	}

	var qMu sync.Mutex
	var evQueue []protocol.Event
	wake := make(chan struct{}, 1)
	enqueue := func(ev protocol.Event) {
		qMu.Lock()
		evQueue = append(evQueue, ev)
		qMu.Unlock()
		select {
		case wake <- struct{}{}:
		default:
		}
	}

	unsub := cli.SubscribeSession(childID, enqueue)
	if _, err := cli.SessionAttach(ctx, childID, 0); err != nil {
		unsub()
		cleanupChild()
		return nil, fmt.Errorf("attach side question: %w", err)
	}
	turnID, err := cli.Prompt(ctx, childID, []protocol.ContentBlock{
		{Type: protocol.ContentText, Text: q},
	})
	if err != nil {
		unsub()
		cleanupChild()
		return nil, fmt.Errorf("prompt side question: %w", err)
	}

	out := make(chan ui.StreamEvent, turnStreamBuffer)
	go func() {
		defer close(out)
		defer cleanupChild()
		defer unsub()

		send := func(ev ui.StreamEvent) bool {
			select {
			case out <- ev:
				return true
			case <-ctx.Done():
				return false
			}
		}

		for {
			select {
			case <-ctx.Done():
				cancelCtx, cancel := context.WithTimeout(context.Background(), backgroundRPCTimeout)
				_ = cli.Cancel(cancelCtx, childID, turnID)
				cancel()
				return
			case <-wake:
			}

			for {
				qMu.Lock()
				if len(evQueue) == 0 {
					qMu.Unlock()
					break
				}
				ev := evQueue[0]
				evQueue = evQueue[1:]
				qMu.Unlock()

				switch ev.Type {
				case protocol.EventText:
					if !send(ui.StreamEvent{Type: ui.StreamTextDelta, Text: ev.Text}) {
						return
					}
				case protocol.EventReasoning:
					if !send(ui.StreamEvent{Type: ui.StreamReasoningDelta, Text: ev.Text}) {
						return
					}
				case protocol.EventToolStart:
					if !send(ui.StreamEvent{
						Type:       ui.StreamToolStart,
						ToolName:   ev.ToolName,
						ToolCallID: ev.ToolCallID,
						Text:       ev.Text,
						Badge:      ev.Badge,
					}) {
						return
					}
				case protocol.EventToolOutput:
					if !send(ui.StreamEvent{
						Type:       ui.StreamToolOutput,
						ToolName:   ev.ToolName,
						ToolCallID: ev.ToolCallID,
						Text:       ev.Text,
					}) {
						return
					}
				case protocol.EventToolResult:
					if !send(ui.StreamEvent{
						Type:       ui.StreamToolResult,
						ToolName:   ev.ToolName,
						ToolCallID: ev.ToolCallID,
						Text:       ev.Text,
						Diff:       ev.Diff,
						ExitCode:   ev.ExitCode,
						IsError:    ev.IsError,
					}) {
						return
					}
				case protocol.EventInfo:
					if !send(ui.StreamEvent{Type: ui.StreamInfo, Text: ev.Text}) {
						return
					}
				case protocol.EventError:
					if !send(ui.StreamEvent{Type: ui.StreamError, Text: ev.Text, IsError: true}) {
						return
					}
				case protocol.EventInteractionRequest:
					// TUI /btw cards auto-deny interactive approvals so the
					// lightweight overlay never blocks waiting for prompts.
					if ev.Interaction != nil && ev.Interaction.InteractionID != "" {
						in := *ev.Interaction
						go func() {
							resp := protocol.InteractionRespondParams{
								SessionID:     childID,
								InteractionID: in.InteractionID,
								ClientID:      a.clientID,
							}
							if in.Kind == protocol.InteractionAsk {
								resp.Answer = &protocol.AskAnswerPayload{Index: -1, Text: ""}
							} else {
								resp.Decision = protocol.DecisionDeny
							}
							a.respond(resp)
						}()
					}
				case protocol.EventTurnDone, protocol.EventSessionClosed:
					send(ui.StreamEvent{Type: ui.StreamDone})
					return
				}
			}
		}
	}()

	return out, nil
}

func (a *AttachedApp) invokeSlash(ctx context.Context, line string) (<-chan ui.StreamEvent, error) {
	raw := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "/"))
	fields := strings.Fields(raw)

	// Client-side slash handlers (/sudo, /takeover, bare /) never start a daemon
	// turn and /sudo intentionally closes + reattaches the session; keep their
	// stream private so EventSessionClosed cannot close out underneath them.
	if len(fields) == 0 || strings.EqualFold(fields[0], "sudo") || strings.EqualFold(fields[0], "takeover") {
		out := make(chan ui.StreamEvent, 64)
		a.mu.Lock()
		sid := a.sessionID
		cli := a.client
		a.mu.Unlock()
		go func() {
			defer close(out)
			defer a.refreshOpsAsync()
			if len(fields) == 0 {
				out <- ui.StreamEvent{Type: ui.StreamDone}
				return
			}
			if strings.EqualFold(fields[0], "sudo") {
				a.invokeSudo(ctx, line, out)
				return
			}
			res, err := cli.TeamTakeOver(ctx, protocol.TeamTakeOverParams{
				SessionID:  sid,
				CancelTurn: true,
			})
			if err != nil {
				out <- ui.StreamEvent{Type: ui.StreamError, Err: err}
				out <- ui.StreamEvent{Type: ui.StreamDone}
				return
			}
			if res.Status != nil {
				stBar := statusBarFromSnapshot(*res.Status, a.Status().RunAsUser)
				a.mu.Lock()
				a.statusSnap = *res.Status
				a.statusCache = stBar
				tUI := a.targetUI
				a.mu.Unlock()
				if tUI != nil {
					_ = tUI.SetStatus(stBar)
				}
			}
			out <- ui.StreamEvent{Type: ui.StreamInfo, Text: "Manual control restored. Team Lead lease released.\n"}
			out <- ui.StreamEvent{Type: ui.StreamDone}
		}()
		return out, nil
	}

	out := make(chan ui.StreamEvent, turnStreamBuffer)
	a.mu.Lock()
	preRegistered := false
	if a.turnOut == nil && !a.closed {
		a.turnOut = out
		a.openOuts[out] = struct{}{}
		preRegistered = true
	}
	sid := a.sessionID
	cli := a.client
	a.mu.Unlock()

	emitSlash := func(ev ui.StreamEvent, mustKeep bool) {
		if !preRegistered {
			select {
			case out <- ev:
			case <-ctx.Done():
			}
			return
		}
		a.enqueue(func() { a.deliver(out, nil, ev, false, false) }, mustKeep)
	}
	closeNonTurnOut := func() {
		if !preRegistered {
			close(out)
			return
		}
		a.mu.Lock()
		if a.turnOut == out {
			a.turnOut = nil
		}
		a.mu.Unlock()
		a.enqueue(func() { a.closeOut(out) }, true)
	}

	go func() {
		defer a.refreshOpsAsync()
		path, args := a.matchOpPath(fields)
		res, err := cli.OpsInvoke(ctx, protocol.OpsInvokeParams{
			SessionID: sid,
			Path:      path,
			Args:      args,
		})
		if err != nil {
			emitSlash(ui.StreamEvent{Type: ui.StreamError, Err: err}, true)
			emitSlash(ui.StreamEvent{Type: ui.StreamDone}, true)
			closeNonTurnOut()
			return
		}
		if res.UpdateNeedsSudo != nil {
			defer closeNonTurnOut()
			sudoCh := make(chan ui.StreamEvent, 16)
			go func() {
				defer close(sudoCh)
				a.handleSudoUpdate(ctx, res.UpdateNeedsSudo, sudoCh)
			}()
			for ev := range sudoCh {
				emitSlash(ev, ev.Type == ui.StreamDone || ev.Type == ui.StreamError)
			}
			return
		}
		if res.Quit {
			emitSlash(ui.StreamEvent{Type: ui.StreamQuit}, true)
			emitSlash(ui.StreamEvent{Type: ui.StreamDone}, true)
			closeNonTurnOut()
			return
		}
		if res.Clipboard != "" {
			emitSlash(ui.StreamEvent{Type: ui.StreamCopyToClipboard, Text: res.Clipboard}, true)
		}
		if res.ThemeName != "" {
			emitSlash(ui.StreamEvent{Type: ui.StreamSetTheme, Text: res.ThemeName}, true)
		}
		if res.Messages != "" {
			emitSlash(ui.StreamEvent{Type: ui.StreamInfo, Text: res.Messages + "\n"}, true)
		}
		if res.OpenDialog != "" {
			emitSlash(ui.StreamEvent{
				Type: ui.StreamInfo,
				Text: fmt.Sprintf("Dialog %q is managed by the host session; pass arguments directly (see /help) or run in-process without --attach.\n", res.OpenDialog),
			}, true)
		}
		// Turn-starting slash operations (such as /team resume, /goal resume,
		// /goal <new>, /proceed) stream until EventTurnDone closes out.
		if preRegistered && res.TurnID != "" {
			turnID := res.TurnID
			a.mu.Lock()
			stillOpen := a.turnOut == out
			if stillOpen {
				a.activeTurn = turnID
			}
			a.mu.Unlock()
			if stillOpen {
				go func() {
					<-ctx.Done()
					a.mu.Lock()
					stillActive := a.activeTurn == turnID && a.sessionID == sid && a.client == cli
					a.mu.Unlock()
					if stillActive {
						_ = cli.Cancel(context.Background(), sid, turnID)
					}
				}()
			}
			return
		}
		emitSlash(ui.StreamEvent{Type: ui.StreamDone}, true)
		closeNonTurnOut()
	}()
	return out, nil
}

func (a *AttachedApp) handleSudoUpdate(ctx context.Context, info *protocol.UpdateSudoInfo, out chan<- ui.StreamEvent) {
	bin := strings.TrimSpace(info.TargetPath)
	if bin == "" {
		bin = "sagittarius"
	}
	dir := strings.TrimSpace(info.Dir)
	if dir == "" {
		dir = filepath.Dir(bin)
	}
	// Never run local sudo when attached to a remote daemon (--tls or
	// brain-remote proxy) or on Windows: surface the manual host command.
	cli := a.currentClient()
	if runtime.GOOS == "windows" || cli == nil || !cli.IsLocalUnix() || info.Remote {
		out <- ui.StreamEvent{
			Type: ui.StreamError,
			Err:  fmt.Errorf("no write permission for %s on the daemon host; run on that host: sudo %s --self-update", dir, bin),
		}
		out <- ui.StreamEvent{Type: ui.StreamDone}
		return
	}
	cleanPath, err := selfupdate.ValidateSudoTarget(bin)
	if err != nil {
		out <- ui.StreamEvent{
			Type: ui.StreamError,
			Err:  fmt.Errorf("no write permission for %s; re-run: sudo %s --self-update (%w)", dir, bin, err),
		}
		out <- ui.StreamEvent{Type: ui.StreamDone}
		return
	}
	versionLabel := strings.TrimSpace(info.Version)
	if versionLabel == "" {
		versionLabel = "the latest update"
	}
	const callID = "self_update"
	prompt := fmt.Sprintf(
		"No write permission for %s.\nRun `sudo -- %s --self-update` interactively to install %s? (sudo will prompt for your password directly in the terminal.)",
		dir, cleanPath, versionLabel,
	)
	replyCh := make(chan ui.ConfirmDecision, 1)
	out <- ui.StreamEvent{
		Type:         ui.StreamToolConfirm,
		ToolName:     "self_update",
		ToolCallID:   callID,
		Text:         prompt,
		ConfirmReply: replyCh,
		OneShotOnly:  true,
	}
	var decision ui.ConfirmDecision
	select {
	case decision = <-replyCh:
	case <-ctx.Done():
		decision = ui.ConfirmDeny
	}
	if decision == ui.ConfirmOnce {
		out <- ui.StreamEvent{
			Type:          ui.StreamExecSudoUpdate,
			ToolName:      "self_update",
			ToolCallID:    callID,
			Text:          cleanPath,
			UpdateVersion: info.Version,
		}
		out <- ui.StreamEvent{Type: ui.StreamDone}
		return
	}
	out <- ui.StreamEvent{
		Type:       ui.StreamToolResult,
		ToolName:   "self_update",
		ToolCallID: callID,
		IsError:    true,
		Text:       "Update canceled.",
	}
	out <- ui.StreamEvent{
		Type: ui.StreamInfo,
		Text: fmt.Sprintf("Update canceled. You can run `sudo %s --self-update` manually.\n", cleanPath),
	}
	out <- ui.StreamEvent{Type: ui.StreamDone}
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
	if ev.SessionID != "" && ev.SessionID != a.sessionID {
		a.mu.Unlock()
		return
	}
	if ev.Seq > a.latestSeq {
		a.latestSeq = ev.Seq
	}
	out := a.turnOut
	tUI := a.targetUI
	if ev.Type == protocol.EventStatus && ev.Status != nil {
		a.statusCache = statusBarFromSnapshot(*ev.Status, "")
		a.statusSnap = *ev.Status
	} else if ev.Type == protocol.EventRemoteState && ev.SessionID == a.sessionID && ev.HostID != "" {
		a.statusSnap.HostID = ev.HostID
		a.statusSnap.HostState = ev.HostState
	}
	terminal := ev.Type == protocol.EventTurnDone || ev.Type == protocol.EventSessionClosed
	if terminal {
		a.turnOut = nil
		a.activeTurn = ""
	}
	a.mu.Unlock()

	switch ev.Type {
	case protocol.EventStatus:
		if ev.Status != nil && tUI != nil {
			st := statusBarFromSnapshot(*ev.Status, "")
			a.enqueue(func() { _ = tUI.SetStatus(st) }, false)
		}
		return
	case protocol.EventResyncRequired:
		a.deliverMu.Lock()
		a.needResync = true
		a.deliverMu.Unlock()
		a.enqueue(func() {}, true)
		return
	case protocol.EventTurnDone, protocol.EventSettingsChanged:
		a.refreshOpsAsync()
	case protocol.EventInteractionResolved:
		if mapped, ok := a.promptResolved(ev); ok {
			a.enqueue(func() { a.deliver(out, tUI, mapped, false, false) }, false)
		}
		return
	}

	mapped, ok := a.toStreamEvent(ev)
	if !ok {
		return
	}
	forwardIdle := ev.Type == protocol.EventTurnDone
	a.enqueue(func() { a.deliver(out, tUI, mapped, terminal, forwardIdle) }, terminal)
}

// resync rebuilds this client's view after the daemon dropped its event
// subscription (or local delivery overflowed): it re-attaches at the current
// sequence, redraws the transcript, re-presents pending approvals and
// questions, and ends this client's turn stream if that turn finished while
// events were being dropped. It runs only on the delivery goroutine.
func (a *AttachedApp) resync() {
	ctx, cancel := context.WithTimeout(context.Background(), backgroundRPCTimeout)
	defer cancel()
	sid := a.currentSessionID()
	cli := a.currentClient()
	if cli == nil {
		return
	}
	snap, err := TranscriptSnapshot(ctx, cli, sid)
	if err != nil {
		return
	}
	if _, err := cli.SessionAttach(ctx, sid, snap.LatestSeq); err != nil {
		return
	}

	a.mu.Lock()
	if a.sessionID != sid {
		a.mu.Unlock()
		return
	}
	if snap.LatestSeq > a.latestSeq {
		a.latestSeq = snap.LatestSeq
	}
	st := statusBarFromSnapshot(snap.Session.Status, snap.Session.RunAsUser)
	a.statusCache = st
	a.statusSnap = snap.Session.Status
	out := a.turnOut
	tUI := a.targetUI
	turnEnded := out != nil && a.activeTurn != "" && snap.ActiveTurn != a.activeTurn
	if turnEnded {
		a.turnOut = nil
		a.activeTurn = ""
	}
	a.mu.Unlock()

	if tUI != nil {
		// Push refreshed status (including RunAsUser) before replaying scrollback.
		_ = tUI.SetStatus(st)
		_ = tUI.RenderStream(ui.StreamEvent{Type: ui.StreamClearScrollback})
		for _, entry := range ScrollbackEntries(snap) {
			_ = tUI.RenderStream(ui.StreamEvent{
				Type:           ui.StreamScrollback,
				ScrollbackRole: entry.Role,
				Text:           entry.Text,
				Plan:           entry.Plan,
			})
		}
	}

	if turnEnded {
		a.deliver(out, tUI, ui.StreamEvent{Type: ui.StreamDone}, true, false)
		out = nil
	}
	a.enqueuePendingInteractions(out, tUI, snap)
}

func (a *AttachedApp) enqueuePendingInteractions(out chan ui.StreamEvent, tUI ui.UI, snap *protocol.SessionSnapshotResult) {
	if snap == nil {
		return
	}
	seenPending := make(map[string]bool, len(snap.Pending))
	for i := range snap.Pending {
		pending := snap.Pending[i]
		seenPending[pending.InteractionID] = true
		mapped, ok := a.toStreamEvent(protocol.Event{Type: protocol.EventInteractionRequest, Interaction: &pending})
		if ok {
			a.deliver(out, tUI, mapped, false, false)
		}
	}
	if snap.Session.Status.Team != nil {
		for _, pc := range snap.Session.Status.Team.PendingConfirms {
			if seenPending[pc.Interaction.InteractionID] {
				continue
			}
			seenPending[pc.Interaction.InteractionID] = true
			in := pc.Interaction
			if in.SessionID == "" {
				in.SessionID = pc.MemberSessionID
			}
			if in.MemberName == "" {
				in.MemberName = pc.MemberName
			}
			mapped, ok := a.toStreamEvent(protocol.Event{Type: protocol.EventInteractionRequest, Interaction: &in})
			if ok {
				a.deliver(out, tUI, mapped, false, false)
			}
		}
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
		var imgs []ui.ToolImage
		if len(ev.ToolImages) > 0 {
			imgs = make([]ui.ToolImage, 0, len(ev.ToolImages))
			for _, p := range ev.ToolImages {
				imgs = append(imgs, ui.ToolImage{
					MIMEType: p.MIMEType,
					Width:    p.Width,
					Height:   p.Height,
					Bytes:    p.Bytes,
					Path:     p.Path,
				})
			}
		}
		return ui.StreamEvent{
			Type:       ui.StreamToolResult,
			ToolName:   ev.ToolName,
			ToolCallID: ev.ToolCallID,
			Text:       ev.Text,
			Diff:       ev.Diff,
			ExitCode:   ev.ExitCode,
			IsError:    ev.IsError,
			Images:     imgs,
		}, true
	case protocol.EventInfo:
		return ui.StreamEvent{Type: ui.StreamInfo, Text: ev.Text}, true
	case protocol.EventError:
		return ui.StreamEvent{Type: ui.StreamError, Text: ev.Text, IsError: true}, true
	case protocol.EventThinkingBudget:
		return ui.StreamEvent{Type: ui.StreamThinkingBudget, Text: ev.Text}, true
	case protocol.EventScrollbackReset:
		return ui.StreamEvent{Type: ui.StreamClearScrollback}, true
	case protocol.EventPlanReady:
		if ev.Plan == nil {
			return ui.StreamEvent{}, false
		}
		card := planflow.Card{
			Path:    ev.Plan.Path,
			Title:   ev.Plan.Title,
			Summary: ev.Plan.Summary,
		}
		return ui.StreamEvent{
			Type:       ui.StreamPlanReady,
			ToolName:   ev.ToolName,
			ToolCallID: ev.ToolCallID,
			Plan:       &card,
		}, true
	case protocol.EventScrollback:
		if ev.ScrollbackRole == "user" && ev.ClientID != "" && ev.ClientID == a.clientID {
			return ui.StreamEvent{}, false
		}
		role := ui.ScrollbackUser
		text := ev.Text
		switch ev.ScrollbackRole {
		case "assistant":
			role = ui.ScrollbackAssistant
		case "info":
			role = ui.ScrollbackInfo
		case "user":
			if text == "" && ev.ImageCount > 0 {
				text = "(attachment)"
			}
			switch ev.Origin {
			case "team_lead":
				role = ui.ScrollbackTeamLead
			case "google_chat":
				text = "(via Google Chat) " + text
			}
		}
		return ui.StreamEvent{Type: ui.StreamScrollback, ScrollbackRole: role, Text: text}, true
	case protocol.EventCopyToClipboard:
		return ui.StreamEvent{Type: ui.StreamCopyToClipboard, Text: ev.Text}, true
	case protocol.EventThemeChanged:
		return ui.StreamEvent{Type: ui.StreamSetTheme, Text: ev.Text}, true
	case protocol.EventInteractionRequest:
		if ev.Interaction == nil {
			return ui.StreamEvent{}, false
		}
		in := ev.Interaction
		targetSessID := strings.TrimSpace(in.SessionID)
		if targetSessID == "" {
			targetSessID = ev.SessionID
		}
		if targetSessID == "" {
			targetSessID = a.currentSessionID()
		}
		// When spectating a leased member session, ask_user prompts are routed to
		// Team Lead rather than the terminal spectator.
		a.mu.Lock()
		isLeasedSpectator := a.statusSnap.LeasedBy != nil && targetSessID == a.sessionID
		a.mu.Unlock()
		if in.Kind == protocol.InteractionAsk && isLeasedSpectator {
			return ui.StreamEvent{
				Type: ui.StreamInfo,
				Text: fmt.Sprintf("Question for Team Lead: %s", strings.TrimSpace(in.Question)),
			}, true
		}
		release := a.openPrompt(in.InteractionID, in.Kind)
		if in.Kind == protocol.InteractionAsk {
			replyCh := make(chan ui.AskAnswer, 1)
			opts := make([]ui.AskOption, 0, len(in.Options))
			for _, o := range in.Options {
				opts = append(opts, ui.AskOption{Label: o.Label, Description: o.Description})
			}
			go func(id, sid string) {
				var ans ui.AskAnswer
				select {
				case ans = <-replyCh:
				case <-release:
					return
				}
				if !a.takePrompt(id, release) {
					return
				}
				a.respond(protocol.InteractionRespondParams{
					SessionID:     sid,
					InteractionID: id,
					Answer:        &protocol.AskAnswerPayload{Index: ans.Index, Text: ans.Text},
					ClientID:      a.clientID,
				})
			}(in.InteractionID, targetSessID)
			return ui.StreamEvent{
				Type:           ui.StreamAskUser,
				InteractionID:  in.InteractionID,
				AskQuestion:    in.Question,
				AskOptions:     opts,
				AskRecommended: in.Recommended,
				AskReply:       replyCh,
			}, true
		}
		replyCh := make(chan ui.ConfirmDecision, 1)
		go func(id, sid string) {
			var d ui.ConfirmDecision
			select {
			case d = <-replyCh:
			case <-release:
				return
			}
			if !a.takePrompt(id, release) {
				return
			}
			dec := protocol.DecisionDeny
			switch d {
			case ui.ConfirmOnce:
				dec = protocol.DecisionOnce
			case ui.ConfirmSession:
				dec = protocol.DecisionSession
			}
			a.respond(protocol.InteractionRespondParams{
				SessionID:     sid,
				InteractionID: id,
				Decision:      dec,
				ClientID:      a.clientID,
			})
		}(in.InteractionID, targetSessID)
		return ui.StreamEvent{
			Type:            ui.StreamToolConfirm,
			InteractionID:   in.InteractionID,
			ToolName:        in.ToolName,
			ToolCallID:      in.ToolCallID,
			Text:            in.Text,
			Diff:            in.Diff,
			ConfirmReply:    replyCh,
			OneShotOnly:     in.OneShotOnly,
			MemberName:      strings.TrimSpace(in.MemberName),
			MirroredConfirm: targetSessID != a.currentSessionID(),
		}, true
	case protocol.EventTurnDone, protocol.EventSessionClosed:
		return ui.StreamEvent{Type: ui.StreamDone, Paused: ev.Paused}, true
	default:
		return ui.StreamEvent{}, false
	}
}

// openPrompt is an interaction this client is showing and has not answered.
type openPrompt struct {
	kind    string
	release chan struct{}
}

// openPrompt registers interactionID as shown and returns the channel that
// releases its reply goroutine. A re-presented prompt (after resync) replaces
// and releases the earlier registration. After Close it returns an already
// closed channel so no reply goroutine outlives the app.
func (a *AttachedApp) openPrompt(interactionID, kind string) chan struct{} {
	release := make(chan struct{})
	a.mu.Lock()
	if a.prompts == nil {
		a.mu.Unlock()
		close(release)
		return release
	}
	if prev, ok := a.prompts[interactionID]; ok {
		close(prev.release)
	}
	a.prompts[interactionID] = openPrompt{kind: kind, release: release}
	a.mu.Unlock()
	return release
}

// takePrompt claims interactionID for a local answer. It returns false when
// the prompt was already resolved or re-presented, so the stale answer is not
// sent.
func (a *AttachedApp) takePrompt(interactionID string, release chan struct{}) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	p, ok := a.prompts[interactionID]
	if !ok || p.release != release {
		return false
	}
	delete(a.prompts, interactionID)
	return true
}

// respond sends a local answer. already_resolved is expected when another
// client answers in the same instant and needs no handling.
func (a *AttachedApp) respond(p protocol.InteractionRespondParams) {
	ctx, cancel := context.WithTimeout(context.Background(), backgroundRPCTimeout)
	defer cancel()
	if cli := a.currentClient(); cli != nil {
		_ = cli.RespondInteraction(ctx, p)
	}
}

// promptResolved releases the reply goroutine for a prompt resolved by the
// daemon and, when the answer did not come from this client, returns a
// StreamPromptResolved event so the UI stops waiting for local input.
func (a *AttachedApp) promptResolved(ev protocol.Event) (ui.StreamEvent, bool) {
	a.mu.Lock()
	p, open := a.prompts[ev.InteractionID]
	if open {
		delete(a.prompts, ev.InteractionID)
		close(p.release)
	}
	a.mu.Unlock()
	if !open || ev.AnsweredBy == a.clientID {
		return ui.StreamEvent{}, false
	}
	out := ui.StreamEvent{
		Type:          ui.StreamPromptResolved,
		InteractionID: ev.InteractionID,
		Text:          resolvedPromptNote(p.kind, ev.Decision, ev.AnsweredBy),
	}
	if p.kind != protocol.InteractionAsk {
		out.ResolvedDecision = confirmDecisionFromWire(ev.Decision)
	}
	return out, true
}

func confirmDecisionFromWire(decision string) ui.ConfirmDecision {
	switch decision {
	case protocol.DecisionOnce:
		return ui.ConfirmOnce
	case protocol.DecisionSession:
		return ui.ConfirmSession
	default:
		return ui.ConfirmDeny
	}
}

// resolvedPromptNote describes, for the scrollback, who answered a prompt this
// client was showing. Cancellation and session close need no note: the turn
// ends on its own right after.
func resolvedPromptNote(kind, decision, by string) string {
	isAsk := kind == protocol.InteractionAsk
	switch by {
	case "canceled", "closed":
		return ""
	case "timeout":
		if isAsk {
			return "No answer before the deadline, so the question was skipped."
		}
		return "No answer before the deadline, so the tool call was denied."
	}
	if isAsk {
		if decision == "" {
			return fmt.Sprintf("Question answered by %s.", by)
		}
		return fmt.Sprintf("Question answered by %s: %s", by, decision)
	}
	switch decision {
	case protocol.DecisionOnce:
		return fmt.Sprintf("Tool call approved once by %s.", by)
	case protocol.DecisionSession:
		return fmt.Sprintf("Tool call approved for this session by %s.", by)
	default:
		return fmt.Sprintf("Tool call denied by %s.", by)
	}
}

// ComposerStatus implements ui.ComposerStatusProvider for attached TUI sessions.
func (a *AttachedApp) ComposerStatus() ui.ComposerStatus {
	a.mu.Lock()
	st := a.statusSnap
	a.mu.Unlock()
	teamText := ""
	if st.Team != nil {
		mCount := len(st.Team.Members)
		gCount := len(st.Team.Grants)
		teamText = fmt.Sprintf("Team: %d %s · %d %s",
			mCount, pluralWord(mCount, "member", "members"),
			gCount, pluralWord(gCount, "project", "projects"))
		switch st.Team.PauseState {
		case "pausing":
			if w := strings.TrimSpace(st.Team.PauseWaitingOn); w != "" {
				teamText = fmt.Sprintf("Team: Pausing (waiting on %s)…", w)
			} else {
				teamText = "Team: Pausing…"
			}
		case "paused":
			teamText = "Team: Paused (/team resume)"
		}
	}
	leasedText := ""
	if st.LeasedBy != nil {
		role := strings.TrimSpace(st.LeasedBy.MemberName)
		if role != "" {
			leasedText = fmt.Sprintf("Leased (%s) · /takeover", role)
		} else {
			leasedText = "Leased by Team Lead · /takeover"
		}
	} else if st.ProjectLockedBy != nil {
		leasedText = "Project write-locked · Ask only"
	}
	return ui.ComposerStatus{
		SkillCount:            st.SkillCount,
		SkillsDisabled:        st.SkillsDisabled,
		ShowThinking:          st.ShowThinking,
		ReasoningEffort:       st.ReasoningEffort,
		ReadOnlyPosture:       st.ReadOnly,
		Temporary:             st.Temporary,
		GoalActive:            st.GoalStatus != "",
		GoalStatusText:        st.GoalStatus,
		GoalSpecPath:          st.GoalSpecPath,
		GoalReason:            st.GoalReason,
		GrillActive:           st.GrillStatus != "",
		GrillStatusText:       st.GrillStatus,
		TitleAnnouncementText: st.TitleNotice,
		RemoteHostID:          st.HostID,
		RemoteHostState:       st.HostState,
		TeamStatusText:        teamText,
		LeasedStatusText:      leasedText,
	}
}

func pluralWord(n int, singular, plural string) string {
	if n == 1 {
		return singular
	}
	return plural
}

// statusBarFromSnapshot projects a wire StatusSnapshot onto ui.StatusBar,
// falling back to fallbackRunAs when the snapshot itself omits RunAsUser.
func statusBarFromSnapshot(st protocol.StatusSnapshot, fallbackRunAs string) ui.StatusBar {
	runAs := strings.TrimSpace(st.RunAsUser)
	if runAs == "" {
		runAs = strings.TrimSpace(fallbackRunAs)
	}
	return ui.StatusBar{
		Mode:      st.Mode,
		Left:      st.Left,
		Right:     st.Right,
		Detail:    st.Detail,
		RunAsUser: runAs,
	}
}

// invokeSudo routes /sudo through the daemon's project/setRunAs RPC so the
// daemon immediately recycles the workspace ToolHost, while reusing the slash
// processor for argument parsing, validation, and status formatting.
func (a *AttachedApp) invokeSudo(ctx context.Context, line string, out chan<- ui.StreamEvent) {
	deps := slash.Deps{
		GetRunAsUser: func() string {
			a.mu.Lock()
			defer a.mu.Unlock()
			return a.statusCache.RunAsUser
		},
		SetRunAsUser: func(callCtx context.Context, user string) (string, error) {
			cli := a.currentClient()
			res, err := cli.ProjectSetRunAs(callCtx, protocol.ProjectSetRunAsParams{
				Root:   a.root,
				HostID: a.hostID,
				User:   user,
			})
			if err != nil {
				return "", fmt.Errorf("set workspace sudo user: %w", err)
			}
			if res.Reconnected > 0 {
				if err := a.reattachAfterRunAs(callCtx, res.User); err != nil {
					return "", err
				}
			} else {
				a.applyRunAsUser(res.User)
			}
			return formatAttachedSudoConfirmation(res), nil
		},
	}
	res := slash.NewProcessor().Process(ctx, line, deps)
	for _, msg := range res.Messages {
		out <- ui.StreamEvent{Type: ui.StreamInfo, Text: msg + "\n"}
	}
	if res.Err != nil {
		out <- ui.StreamEvent{Type: ui.StreamError, Err: res.Err}
	}
	out <- ui.StreamEvent{Type: ui.StreamDone}
}

// reattachAfterRunAs opens and attaches a replacement daemon session after
// project/setRunAs closes the prior session with "run_as_changed". It resumes
// the prior persisted session when possible and falls back to session/new for
// temporary or unpersisted conversations so subsequent prompts succeed.
func (a *AttachedApp) reattachAfterRunAs(ctx context.Context, runAsUser string) error {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return errors.New("attached session closed")
	}
	prevSessID := a.sessionID
	prevUnsub := a.unsub
	a.unsub = nil
	prevSnap := a.statusSnap
	cli := a.client
	a.mu.Unlock()

	if prevUnsub != nil {
		prevUnsub()
	}

	var (
		newHandle *protocol.SessionHandle
		resumeErr error
	)
	if !prevSnap.Temporary && prevSessID != "" {
		newHandle, resumeErr = cli.SessionResume(ctx, protocol.SessionResumeParams{
			Root:     a.root,
			HostID:   a.hostID,
			Ref:      prevSessID,
			Mode:     prevSnap.Mode,
			Model:    prevSnap.Model,
			ReadOnly: prevSnap.ReadOnly,
		})
	}
	if newHandle == nil {
		var newErr error
		newHandle, newErr = cli.SessionNew(ctx, protocol.SessionNewParams{
			Root:      a.root,
			HostID:    a.hostID,
			Mode:      prevSnap.Mode,
			Model:     prevSnap.Model,
			ReadOnly:  prevSnap.ReadOnly,
			Temporary: prevSnap.Temporary,
		})
		if newErr != nil {
			if resumeErr != nil {
				return fmt.Errorf("re-attach session after sudo change (resume: %w; new: %w)", resumeErr, newErr)
			}
			return fmt.Errorf("re-attach session after sudo change: %w", newErr)
		}
	}

	newUnsub := cli.SubscribeSession(newHandle.SessionID, a.onEvent)
	effectiveRunAs := strings.TrimSpace(newHandle.RunAsUser)
	if effectiveRunAs == "" {
		effectiveRunAs = strings.TrimSpace(newHandle.Status.RunAsUser)
	}
	if effectiveRunAs == "" {
		effectiveRunAs = strings.TrimSpace(runAsUser)
	}
	stSnap := newHandle.Status
	stSnap.RunAsUser = effectiveRunAs
	stBar := statusBarFromSnapshot(stSnap, effectiveRunAs)

	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		newUnsub()
		return errors.New("attached session closed")
	}
	a.sessionID = newHandle.SessionID
	a.unsub = newUnsub
	a.latestSeq = newHandle.LatestSeq
	a.statusSnap = stSnap
	a.statusCache = stBar
	tUI := a.targetUI
	a.mu.Unlock()

	if _, err := cli.SessionAttach(ctx, newHandle.SessionID, newHandle.LatestSeq); err != nil {
		return fmt.Errorf("attach reopened session after sudo change: %w", err)
	}
	if tUI != nil {
		a.enqueue(func() {
			_ = tUI.SetStatus(stBar)
		}, false)
	}
	return nil
}

// ReconnectAfterDaemonRestart implements ui.DaemonUpdateReconnector by dialing
// the replacement local daemon after an interactive sudo self-update restarts
// it, resuming (or reopening) the workspace session, refreshing snapshot and
// slash operations, swapping the active client and event subscription, and
// closing the superseded daemon connection.
func (a *AttachedApp) ReconnectAfterDaemonRestart(ctx context.Context) error {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return errors.New("attached session closed")
	}
	prevSessID := a.sessionID
	prevSnap := a.statusSnap
	dialFn := a.dialDaemonFn
	a.mu.Unlock()

	if dialFn == nil {
		dialFn = pkgclient.DialOrStartDaemon
	}

	newCli, _, err := dialFn(ctx, pkgclient.DialOptions{
		ClientName:          "sagittarius-tui-attach",
		AutoSpawn:           true,
		PreserveLiveSession: true,
	})
	if err != nil {
		return fmt.Errorf("dial replacement daemon: %w", err)
	}

	closeNew := true
	defer func() {
		if closeNew {
			_ = newCli.Close()
		}
	}()

	var (
		newHandle *protocol.SessionHandle
		resumeErr error
	)
	if !prevSnap.Temporary && prevSessID != "" {
		newHandle, resumeErr = newCli.SessionResume(ctx, protocol.SessionResumeParams{
			Root:     a.root,
			HostID:   a.hostID,
			Ref:      prevSessID,
			Mode:     prevSnap.Mode,
			Model:    prevSnap.Model,
			ReadOnly: prevSnap.ReadOnly,
		})
	}
	if newHandle == nil {
		var newErr error
		newHandle, newErr = newCli.SessionNew(ctx, protocol.SessionNewParams{
			Root:      a.root,
			HostID:    a.hostID,
			Mode:      prevSnap.Mode,
			Model:     prevSnap.Model,
			ReadOnly:  prevSnap.ReadOnly,
			Temporary: prevSnap.Temporary,
		})
		if newErr != nil {
			if resumeErr != nil {
				return fmt.Errorf("reopen session after daemon restart (resume: %w; new: %w)", resumeErr, newErr)
			}
			return fmt.Errorf("reopen session after daemon restart: %w", newErr)
		}
	}

	snap, err := newCli.SessionSnapshotWithParams(ctx, protocol.SessionSnapshotParams{
		SessionID:      newHandle.SessionID,
		OmitTranscript: true,
	})
	if err != nil {
		return fmt.Errorf("snapshot reconnected session: %w", err)
	}
	opsRes, err := newCli.OpsList(ctx, newHandle.SessionID)
	if err != nil {
		return fmt.Errorf("list reconnected session operations: %w", err)
	}

	latestSeq := snap.LatestSeq
	if latestSeq == 0 {
		latestSeq = newHandle.LatestSeq
	}
	stSnap := snap.Session.Status
	if stSnap.Mode == "" && newHandle.Status.Mode != "" {
		stSnap = newHandle.Status
	}
	effectiveRunAs := strings.TrimSpace(snap.Session.RunAsUser)
	if effectiveRunAs == "" {
		effectiveRunAs = strings.TrimSpace(stSnap.RunAsUser)
	}
	if effectiveRunAs == "" {
		effectiveRunAs = strings.TrimSpace(newHandle.RunAsUser)
	}
	if effectiveRunAs == "" {
		effectiveRunAs = strings.TrimSpace(prevSnap.RunAsUser)
	}
	stSnap.RunAsUser = effectiveRunAs
	stBar := statusBarFromSnapshot(stSnap, effectiveRunAs)

	newUnsub := newCli.SubscribeSession(newHandle.SessionID, a.onEvent)

	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		newUnsub()
		return errors.New("attached session closed")
	}
	prevUnsub := a.unsub
	prevCli := a.client
	a.client = newCli
	a.ownsClient = true
	a.sessionID = newHandle.SessionID
	a.unsub = newUnsub
	a.latestSeq = latestSeq
	a.statusSnap = stSnap
	a.statusCache = stBar
	a.cachedOps = opsRes.Operations
	tUI := a.targetUI
	a.mu.Unlock()

	closeNew = false

	if prevUnsub != nil {
		prevUnsub()
	}
	if prevCli != nil && prevCli != newCli {
		_ = prevCli.Close()
	}

	if _, err := newCli.SessionAttach(ctx, newHandle.SessionID, latestSeq); err != nil {
		return fmt.Errorf("attach reconnected session: %w", err)
	}
	if tUI != nil {
		a.enqueue(func() {
			_ = tUI.SetStatus(stBar)
		}, false)
	}
	return nil
}

// applyRunAsUser updates the cached status bar and pushes it to targetUI so
// the TUI footer reflects /sudo immediately without waiting for another turn.
func (a *AttachedApp) applyRunAsUser(user string) {
	clean := strings.TrimSpace(user)
	a.mu.Lock()
	a.statusCache.RunAsUser = clean
	a.statusSnap.RunAsUser = clean
	st := a.statusCache
	tUI := a.targetUI
	a.mu.Unlock()
	if tUI != nil {
		a.enqueue(func() {
			// Best-effort status refresh; TUI also polls Status() on StreamDone.
			_ = tUI.SetStatus(st)
		}, false)
	}
}

func formatAttachedSudoConfirmation(res *protocol.ProjectSetRunAsResult) string {
	if res == nil {
		return "Workspace sudo elevation updated."
	}
	unit := "sessions"
	if res.Reconnected == 1 {
		unit = "session"
	}
	if strings.TrimSpace(res.User) == "" {
		if res.Reconnected > 0 {
			return fmt.Sprintf("Workspace sudo elevation disabled (reconnected %d %s).", res.Reconnected, unit)
		}
		return "Workspace sudo elevation disabled."
	}
	if res.Reconnected > 0 {
		return fmt.Sprintf("Workspace sudo elevation set to %s (reconnected %d %s).", res.User, res.Reconnected, unit)
	}
	return fmt.Sprintf("Workspace sudo elevation set to %s.", res.User)
}
