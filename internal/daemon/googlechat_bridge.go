package daemon

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/undeadindustries/sagittarius/internal/config"
	gcapi "github.com/undeadindustries/sagittarius/internal/googlechat"
	"github.com/undeadindustries/sagittarius/internal/modes"
	"github.com/undeadindustries/sagittarius/internal/planflow"
	"github.com/undeadindustries/sagittarius/internal/promptimg"
	"github.com/undeadindustries/sagittarius/internal/redact"
	"github.com/undeadindustries/sagittarius/internal/slash"
	"github.com/undeadindustries/sagittarius/internal/version"
	pkgclient "github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

const (
	googleChatClientID         = "google_chat"
	googleChatOrigin           = "google_chat"
	googleChatAnsweredBy       = "Google Chat"
	googleChatStatusDebounce   = 1500 * time.Millisecond
	googleChatMaxQueueCap      = 10
	googleChatStaleBacklogAge  = 5 * time.Minute
	googleChatRPCTimeout       = 15 * time.Second
	googleChatBtwTimeout       = 10 * time.Minute
	googleChatCardPreviewBytes = 4000
)

// GoogleChatFactory optionally overrides Google Chat client and Pub/Sub
// subscriber construction on ServerOptions (used by deterministic tests).
type GoogleChatFactory func(ctx context.Context, cfg config.GoogleChatResolved) (gcapi.Client, gcapi.Subscriber, error)

type queuedChatPrompt struct {
	text   string
	blocks []protocol.ContentBlock
}

type openChatCard struct {
	msgName         string
	interactionID   string
	targetSessionID string
	kind            string // "confirm" or "ask"
	toolName        string
	memberName      string
	question        string
	resolved        bool
	resolvedSummary string
}

type openPlanCard struct {
	msgName string
	path    string
	title   string
}

// googleChatSupervisor owns the daemon's single 1:1 Google Chat DM bridge.
// It communicates with Server over an in-memory net.Pipe() Protocol v2 client
// so bridged chats inherit 100% of Desktop GUI capabilities (Team Lead, /goal,
// bubbled member approvals, Plan cards, /btw, Brain-Remote sessions) without
// diverging handlers or artificial turn caps.
type googleChatSupervisor struct {
	srv     *Server
	logger  *slog.Logger
	factory GoogleChatFactory
	dedupe  *gcapi.Deduplicator

	mu                 sync.Mutex
	closed             bool
	cfg                config.GoogleChatResolved
	state              gcapi.ConnState
	lastErr            string
	bridgedSessionID   string
	bridgedTitle       string
	bridgedMode        string
	activeTurnID       string
	lastGoalStatus     string
	lastTeamPauseState string
	startedAt          time.Time

	chatClient gcapi.Client
	subCancel  context.CancelFunc
	subDone    chan struct{}

	rpcCli     *pkgclient.Client
	rpcUnsub   func()
	rpcCancel  context.CancelFunc
	rpcDone    chan struct{}
	serverPipe net.Conn

	// Per-turn outbound rendering state (guarded by mu).
	turnBuf         strings.Builder
	statusEpoch     uint64
	statusCreating  bool
	statusMsgName   string
	statusLastPatch time.Time
	statusTimer     *time.Timer
	statusPending   string

	// Open interactive cards & FIFO busy-turn queue (guarded by mu).
	openCards map[string]*openChatCard // interactionID -> card
	openPlan  *openPlanCard
	queue     []queuedChatPrompt

	// Serializes outbound Google Chat API calls in event order.
	outMu   sync.Mutex
	outQ    []func()
	outWake chan struct{}
	outStop chan struct{}
	outDone chan struct{}

	wg sync.WaitGroup
}

func newGoogleChatSupervisor(srv *Server) *googleChatSupervisor {
	g := &googleChatSupervisor{
		srv:       srv,
		logger:    srv.logger,
		factory:   srv.opts.GoogleChatFactory,
		dedupe:    gcapi.NewDeduplicator(2000, time.Hour),
		state:     gcapi.ConnStateOff,
		openCards: make(map[string]*openChatCard),
		outWake:   make(chan struct{}, 1),
		outStop:   make(chan struct{}),
		outDone:   make(chan struct{}),
	}
	go g.runOutboundWorker()
	return g
}

// spawn runs fn in a tracked goroutine synchronized with Close under g.mu so
// g.wg.Add never races g.wg.Wait.
func (g *googleChatSupervisor) spawn(fn func()) bool {
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return false
	}
	g.wg.Add(1)
	g.mu.Unlock()
	go func() {
		defer g.wg.Done()
		fn()
	}()
	return true
}

func (g *googleChatSupervisor) Close() {
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return
	}
	g.closed = true
	g.statusEpoch++
	g.statusCreating = false
	g.stopStatusTimerLocked()
	subCancel := g.subCancel
	subDone := g.subDone
	g.subCancel = nil
	g.subDone = nil
	rpcUnsub := g.rpcUnsub
	rpcCli := g.rpcCli
	rpcCancel := g.rpcCancel
	rpcDone := g.rpcDone
	srvPipe := g.serverPipe
	g.rpcUnsub = nil
	g.rpcCli = nil
	g.rpcCancel = nil
	g.rpcDone = nil
	g.serverPipe = nil
	g.bridgedSessionID = ""
	g.state = gcapi.ConnStateOff
	g.mu.Unlock()

	if rpcUnsub != nil {
		rpcUnsub()
	}
	if subCancel != nil {
		subCancel()
	}
	if rpcCancel != nil {
		rpcCancel()
	}
	if rpcCli != nil {
		_ = rpcCli.Close()
		<-rpcCli.Done()
	}
	if srvPipe != nil {
		_ = srvPipe.Close()
	}
	if subDone != nil {
		<-subDone
	}
	if rpcDone != nil {
		<-rpcDone
	}
	close(g.outStop)
	<-g.outDone
	g.wg.Wait()
}

func (g *googleChatSupervisor) enqueueOut(fn func()) {
	g.outMu.Lock()
	g.outQ = append(g.outQ, fn)
	g.outMu.Unlock()
	select {
	case g.outWake <- struct{}{}:
	default:
	}
}

func (g *googleChatSupervisor) runOutboundWorker() {
	defer close(g.outDone)
	for {
		select {
		case <-g.outStop:
			return
		case <-g.outWake:
		}
		for {
			g.outMu.Lock()
			if len(g.outQ) == 0 {
				g.outMu.Unlock()
				break
			}
			fn := g.outQ[0]
			g.outQ[0] = nil
			g.outQ = g.outQ[1:]
			g.outMu.Unlock()

			fn()
			select {
			case <-g.outStop:
				return
			default:
			}
		}
	}
}

func (g *googleChatSupervisor) loadGlobalConfig() config.GoogleChatResolved {
	if g.srv == nil || g.srv.storeReg == nil {
		return config.ResolveDaemonGoogleChat(nil)
	}
	globalSettings, _ := g.srv.storeReg.Global().Snapshot()
	return config.ResolveDaemonGoogleChat(globalSettings)
}

// HasBridgedSession reports whether any session currently owns the Google Chat
// DM bridge (used by daemon idle-exit watchdog and temporary-session orphan timer).
func (g *googleChatSupervisor) HasBridgedSession() bool {
	if g == nil {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return !g.closed && g.bridgedSessionID != ""
}

// IsSessionBridged reports whether sessionID currently owns the DM bridge.
func (g *googleChatSupervisor) IsSessionBridged(sessionID string) bool {
	if g == nil || sessionID == "" {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return !g.closed && g.bridgedSessionID == sessionID
}

// SessionStatus returns the StatusSnapshot Google Chat fields for sessionID.
func (g *googleChatSupervisor) SessionStatus(sessionID string) (bridged, configured bool, state, errText string) {
	if g == nil {
		return false, false, "", ""
	}
	cfg := g.loadGlobalConfig()
	configured = cfg.IsConfigured()
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.bridgedSessionID == sessionID && sessionID != "" {
		return true, configured, string(g.state), g.lastErr
	}
	return false, configured, string(gcapi.ConnStateOff), ""
}

// Status returns the daemon-wide Google Chat bridge status.
func (g *googleChatSupervisor) Status() protocol.GoogleChatStatusResult {
	cfg := g.loadGlobalConfig()
	missing := cfg.MissingFields()
	g.mu.Lock()
	defer g.mu.Unlock()
	return protocol.GoogleChatStatusResult{
		Configured:       len(missing) == 0,
		MissingFields:    missing,
		State:            string(g.state),
		SpaceID:          cfg.SpaceID,
		BridgedSessionID: g.bridgedSessionID,
		BridgedTitle:     g.bridgedTitle,
		LastError:        g.lastErr,
	}
}

// SetBridgedSession enables or disables the 1:1 DM bridge on sessionID.
// Enabling on a new session automatically hands over the DM from any previously
// bridged session and replays currently pending interactions to Google Chat.
func (g *googleChatSupervisor) SetBridgedSession(ctx context.Context, sessionID string, enabled bool) (protocol.GoogleChatStatusResult, error) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return g.Status(), &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "sessionId is required"}
	}

	if !enabled {
		g.mu.Lock()
		wasBridged := g.bridgedSessionID == sid
		var prevStatus string
		client := g.chatClient
		space := normalizeSpaceName(g.cfg.SpaceID)
		if wasBridged {
			prevStatus = g.statusMsgName
			g.statusMsgName = ""
			g.statusCreating = false
			g.statusEpoch++
			g.stopStatusTimerLocked()
			g.detachBridgedSessionLocked()
		}
		g.mu.Unlock()

		if wasBridged {
			if prevStatus != "" && client != nil {
				g.enqueueOut(func() {
					_ = client.DeleteMessage(context.Background(), prevStatus)
				})
			}
			if client != nil && space != "" {
				g.enqueueOut(func() {
					_, _ = client.CreateMessage(context.Background(), space, &gcapi.Message{
						Text: "Disconnected from this chat. Send `//sessions` to attach to another open chat.",
					})
				})
			}
			g.emitSessionStatus(sid)
		}
		return g.Status(), nil
	}

	cfg := g.loadGlobalConfig()
	if !cfg.IsConfigured() {
		return g.Status(), &jsonrpc.RPCError{
			Code: jsonrpc.ErrInvalidParams,
			Message: fmt.Sprintf(
				"Google Chat is not configured in global settings (~/.sagittarius/settings.json); missing: %s. Configure under Settings -> General -> Google Chat.",
				strings.Join(cfg.MissingFields(), ", "),
			),
		}
	}

	if err := g.ensureTransportRunning(ctx, cfg); err != nil {
		return g.Status(), err
	}

	g.mu.Lock()
	cli := g.rpcCli
	g.mu.Unlock()
	if cli == nil {
		return g.Status(), errors.New("google chat bridge rpc client is not initialized")
	}

	snap, err := cli.SessionSnapshotWithParams(ctx, protocol.SessionSnapshotParams{
		SessionID:      sid,
		OmitTranscript: true,
	})
	if err != nil {
		return g.Status(), fmt.Errorf("snapshot session for google chat bridge: %w", err)
	}

	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return g.Status(), errors.New("daemon is shutting down")
	}
	prevSID := g.bridgedSessionID
	prevStatus := g.statusMsgName
	g.statusMsgName = ""
	g.statusCreating = false
	g.statusEpoch++
	g.stopStatusTimerLocked()
	if prevSID != "" && prevSID != sid {
		g.detachBridgedSessionLocked()
	}
	g.bridgedSessionID = sid
	g.bridgedTitle = sessionDisplayTitle(snap.Session)
	g.bridgedMode = snap.Session.Status.Mode
	g.activeTurnID = snap.ActiveTurn
	g.lastGoalStatus = snap.Session.Status.GoalStatus
	g.turnBuf.Reset()
	g.openCards = make(map[string]*openChatCard)
	g.openPlan = nil
	g.queue = nil
	if g.rpcUnsub != nil {
		g.rpcUnsub()
	}
	g.rpcUnsub = cli.SubscribeSession(sid, g.onSessionEvent)
	client := g.chatClient
	space := normalizeSpaceName(g.cfg.SpaceID)
	title := g.bridgedTitle
	mode := g.bridgedMode
	g.mu.Unlock()

	if _, err := cli.SessionAttach(ctx, sid, snap.LatestSeq); err != nil {
		g.mu.Lock()
		if g.bridgedSessionID == sid {
			g.detachBridgedSessionLocked()
		}
		g.mu.Unlock()
		return g.Status(), fmt.Errorf("attach google chat bridge to session: %w", err)
	}

	if prevStatus != "" && client != nil {
		g.enqueueOut(func() {
			_ = client.DeleteMessage(context.Background(), prevStatus)
		})
	}
	if prevSID != "" && prevSID != sid {
		g.emitSessionStatus(prevSID)
	}
	g.emitSessionStatus(sid)

	if client != nil && space != "" {
		badge := strings.ToUpper(strings.TrimSpace(mode))
		if mode == "team-lead" {
			badge = "Team Lead"
		} else if badge == "" {
			badge = "Chat"
		}
		banner := fmt.Sprintf("*Connected to [%s] %s*\nReplies here mirror live with Desktop. Use `//stop`, `//btw <question>`, `//sessions`, or `//google-chat off`.", badge, title)
		g.enqueueOut(func() {
			_, _ = client.CreateMessage(context.Background(), space, &gcapi.Message{Text: banner})
		})
	}

	g.replayPendingInteractions(snap)
	return g.Status(), nil
}

// OnSessionClosed detaches the bridge cleanly if the bridged session closes.
func (g *googleChatSupervisor) OnSessionClosed(sessionID string) {
	if g == nil || sessionID == "" {
		return
	}
	g.mu.Lock()
	if g.bridgedSessionID != sessionID {
		g.mu.Unlock()
		return
	}
	prevStatus := g.statusMsgName
	g.statusMsgName = ""
	g.statusCreating = false
	g.statusEpoch++
	g.stopStatusTimerLocked()
	client := g.chatClient
	space := normalizeSpaceName(g.cfg.SpaceID)
	g.detachBridgedSessionLocked()
	g.mu.Unlock()

	if prevStatus != "" && client != nil {
		g.enqueueOut(func() {
			_ = client.DeleteMessage(context.Background(), prevStatus)
		})
	}
	if client != nil && space != "" {
		g.enqueueOut(func() {
			_, _ = client.CreateMessage(context.Background(), space, &gcapi.Message{
				Text: "Disconnected: bridged session was closed. Send `//sessions` to attach to another open chat.",
			})
		})
	}
}

// OnGlobalSettingsChanged refreshes Google Chat configuration when global
// settings.json changes, restarting the Pub/Sub subscriber if credentials or
// subscription coordinates changed while a session is bridged.
func (g *googleChatSupervisor) OnGlobalSettingsChanged() {
	if g == nil {
		return
	}
	cfg := g.loadGlobalConfig()
	g.mu.Lock()
	bridged := g.bridgedSessionID
	changed := g.cfg.SpaceID != cfg.SpaceID ||
		g.cfg.ProjectID != cfg.ProjectID ||
		g.cfg.SubscriptionID != cfg.SubscriptionID ||
		g.cfg.CredentialsFile != cfg.CredentialsFile ||
		!slices.Equal(g.cfg.AuthorizedUsers, cfg.AuthorizedUsers)
	g.mu.Unlock()

	if bridged != "" && changed {
		g.restartSubscriber(cfg)
	}
	g.emitAllSessionsStatus()
}

func (g *googleChatSupervisor) detachBridgedSessionLocked() {
	prevSID := g.bridgedSessionID
	unsub := g.rpcUnsub
	cli := g.rpcCli
	g.rpcUnsub = nil
	g.bridgedSessionID = ""
	g.bridgedTitle = ""
	g.bridgedMode = ""
	g.activeTurnID = ""
	g.lastGoalStatus = ""
	g.turnBuf.Reset()
	g.openCards = make(map[string]*openChatCard)
	g.openPlan = nil
	g.queue = nil
	if unsub != nil {
		unsub()
	}
	if cli != nil && prevSID != "" {
		go func() {
			dCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = cli.SessionDetach(dCtx, prevSID)
		}()
	}
}

func (g *googleChatSupervisor) ensureTransportRunning(ctx context.Context, cfg config.GoogleChatResolved) error {
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return errors.New("daemon is shutting down")
	}
	needRPC := g.rpcCli == nil
	needSub := g.subCancel == nil || g.chatClient == nil ||
		g.cfg.SpaceID != cfg.SpaceID ||
		g.cfg.ProjectID != cfg.ProjectID ||
		g.cfg.SubscriptionID != cfg.SubscriptionID ||
		g.cfg.CredentialsFile != cfg.CredentialsFile ||
		!slices.Equal(g.cfg.AuthorizedUsers, cfg.AuthorizedUsers)
	g.mu.Unlock()

	if needRPC {
		if err := g.startLoopbackRPC(ctx); err != nil {
			return err
		}
	}
	if needSub {
		if err := g.startSubscriber(cfg); err != nil {
			return err
		}
	}
	return nil
}

func (g *googleChatSupervisor) startLoopbackRPC(ctx context.Context) error {
	clientSide, serverSide := net.Pipe()
	rpcCtx, rpcCancel := context.WithCancel(g.srv.bgCtx)
	done := make(chan struct{})

	go func() {
		defer close(done)
		g.srv.serveInternalBridgeStream(rpcCtx, serverSide)
	}()

	cli := pkgclient.New(clientSide)
	go func() {
		_ = cli.Serve(rpcCtx)
	}()

	initCtx, cancel := context.WithTimeout(ctx, googleChatRPCTimeout)
	defer cancel()
	if _, err := cli.Initialize(initCtx, protocol.PeerInfo{
		Name:    "sagittarius-google-chat-bridge",
		Version: version.String(),
	}); err != nil {
		rpcCancel()
		_ = cli.Close()
		_ = serverSide.Close()
		<-done
		return fmt.Errorf("initialize internal google chat rpc client: %w", err)
	}

	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		rpcCancel()
		_ = cli.Close()
		_ = serverSide.Close()
		<-done
		return errors.New("daemon is shutting down")
	}
	g.rpcCli = cli
	g.rpcCancel = rpcCancel
	g.rpcDone = done
	g.serverPipe = serverSide
	g.mu.Unlock()
	return nil
}

func (g *googleChatSupervisor) startSubscriber(cfg config.GoogleChatResolved) error {
	var (
		client gcapi.Client
		sub    gcapi.Subscriber
		err    error
	)
	baseCtx := g.srv.bgCtx
	if g.factory != nil {
		client, sub, err = g.factory(baseCtx, cfg)
	} else {
		httpClient, authErr := gcapi.NewOAuthHTTPClient(baseCtx, cfg.CredentialsFile)
		if authErr != nil {
			g.setConnState(gcapi.ConnStateError, authErr)
			return fmt.Errorf("google chat oauth credentials: %w", authErr)
		}
		client = gcapi.NewRESTClient(httpClient, "")
		sub = gcapi.NewPubSubSubscriber(cfg.ProjectID, cfg.SubscriptionID, cfg.CredentialsFile)
	}
	if err != nil {
		g.setConnState(gcapi.ConnStateError, err)
		return err
	}

	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return errors.New("daemon is shutting down")
	}
	oldCancel := g.subCancel
	oldDone := g.subDone
	subCtx, subCancel := context.WithCancel(baseCtx)
	subDone := make(chan struct{})
	g.cfg = cfg
	g.chatClient = client
	g.subCancel = subCancel
	g.subDone = subDone
	g.startedAt = time.Now().UTC()
	g.state = gcapi.ConnStateConnecting
	g.lastErr = ""
	g.mu.Unlock()

	if oldCancel != nil {
		oldCancel()
	}
	if oldDone != nil {
		<-oldDone
	}

	if !g.spawn(func() {
		defer close(subDone)
		_ = gcapi.RunWithReconnect(
			subCtx,
			sub,
			func(msgCtx context.Context, ev *gcapi.Event) error {
				return g.handleInboundEvent(subCtx, ev)
			},
			func(st gcapi.ConnState, connErr error) {
				g.setConnState(st, connErr)
			},
			1*time.Second,
			30*time.Second,
		)
	}) {
		subCancel()
		close(subDone)
	}
	return nil
}

func (g *googleChatSupervisor) restartSubscriber(cfg config.GoogleChatResolved) {
	if !cfg.IsConfigured() {
		g.mu.Lock()
		oldCancel := g.subCancel
		g.subCancel = nil
		g.state = gcapi.ConnStateOff
		g.lastErr = ""
		g.mu.Unlock()
		if oldCancel != nil {
			oldCancel()
		}
		return
	}
	_ = g.startSubscriber(cfg)
}

func (g *googleChatSupervisor) setConnState(st gcapi.ConnState, err error) {
	errMsg := ""
	if err != nil {
		errMsg = err.Error()
	}
	g.mu.Lock()
	if g.closed || (g.state == st && g.lastErr == errMsg) {
		g.mu.Unlock()
		return
	}
	g.state = st
	g.lastErr = errMsg
	sid := g.bridgedSessionID
	g.mu.Unlock()

	if sid != "" {
		g.emitSessionStatus(sid)
	}
}

func (g *googleChatSupervisor) emitSessionStatus(sessionID string) {
	if g.srv == nil || sessionID == "" {
		return
	}
	if ms, err := g.srv.lookupSession(sessionID); err == nil && ms != nil {
		ms.emitCurrentStatus()
		return
	}
	if ps := g.srv.lookupProxiedSession(sessionID); ps != nil {
		ps.emitCurrentStatus()
	}
}

func (g *googleChatSupervisor) emitAllSessionsStatus() {
	if g.srv == nil {
		return
	}
	g.srv.mu.Lock()
	list := make([]*managedSession, 0, len(g.srv.sessions))
	for _, ms := range g.srv.sessions {
		list = append(list, ms)
	}
	proxied := make([]*proxiedRemoteSession, 0, len(g.srv.proxiedSessions))
	for _, ps := range g.srv.proxiedSessions {
		proxied = append(proxied, ps)
	}
	g.srv.mu.Unlock()
	for _, ms := range list {
		ms.emitCurrentStatus()
	}
	for _, ps := range proxied {
		ps.emitCurrentStatus()
	}
}

// --- Outbound: Daemon Protocol v2 Events -> Google Chat ---

func (g *googleChatSupervisor) replayPendingInteractions(snap *protocol.SessionSnapshotResult) {
	if snap == nil {
		return
	}
	seen := make(map[string]bool)
	for i := range snap.Pending {
		p := snap.Pending[i]
		seen[p.InteractionID] = true
		g.postInteractionCard(p)
	}
	if snap.Session.Status.Team != nil {
		for _, pc := range snap.Session.Status.Team.PendingConfirms {
			if seen[pc.Interaction.InteractionID] {
				continue
			}
			seen[pc.Interaction.InteractionID] = true
			in := pc.Interaction
			if in.SessionID == "" {
				in.SessionID = pc.MemberSessionID
			}
			if in.MemberName == "" {
				in.MemberName = pc.MemberName
			}
			g.postInteractionCard(in)
		}
	}
}

func (g *googleChatSupervisor) onSessionEvent(ev protocol.Event) {
	g.mu.Lock()
	if g.closed || ev.SessionID != g.bridgedSessionID {
		g.mu.Unlock()
		return
	}
	if ev.TurnID != "" && ev.Type != protocol.EventTurnDone && ev.Type != protocol.EventSessionClosed {
		g.activeTurnID = ev.TurnID
	}
	g.mu.Unlock()

	switch ev.Type {
	case protocol.EventScrollback:
		switch ev.ScrollbackRole {
		case "user":
			g.handlePeerUserScrollback(ev)
		case "plan_proceed", "plan_feedback":
			g.resolveOpenPlanFromDesktop(ev.ScrollbackRole)
		}
	case protocol.EventText:
		g.mu.Lock()
		g.turnBuf.WriteString(ev.Text)
		g.mu.Unlock()
	case protocol.EventReasoning:
		g.updateStatusCard("Thinking…")
	case protocol.EventToolStart:
		g.updateStatusCard(formatToolStartStatus(ev.ToolName, ev.Badge, ev.Text))
	case protocol.EventToolResult:
		if len(ev.ToolImages) > 0 {
			g.postImageMetadataNote(ev.ToolName, ev.ToolImages)
		}
	case protocol.EventInteractionRequest:
		if ev.Interaction != nil {
			g.postInteractionCard(*ev.Interaction)
		}
	case protocol.EventInteractionResolved:
		g.resolveInteractionCard(ev.InteractionID, ev.Decision, ev.AnsweredBy)
	case protocol.EventPlanReady:
		if ev.Plan != nil {
			g.postPlanReadyCard(*ev.Plan)
		}
	case protocol.EventStatus:
		if ev.Status != nil {
			g.handleStatusChange(*ev.Status)
		}
	case protocol.EventError:
		if strings.TrimSpace(ev.Text) != "" {
			g.postPlainText(fmt.Sprintf("⚠️ %s", redact.Secrets(strings.TrimSpace(ev.Text))))
		}
	case protocol.EventTurnDone:
		g.handleTurnDone(ev.Paused)
	case protocol.EventSessionClosed:
		g.OnSessionClosed(ev.SessionID)
	}
}

func (g *googleChatSupervisor) handlePeerUserScrollback(ev protocol.Event) {
	// Historical scrollback replay (/chat resume, /chat load) carries empty
	// TurnID, Origin, and ClientID; never echo historical turns as live messages.
	if ev.TurnID == "" && ev.Origin == "" && ev.ClientID == "" {
		return
	}
	if ev.Origin == googleChatOrigin || ev.ClientID == googleChatClientID {
		g.ensureStatusCard("Working…")
		return
	}
	label := "Desktop"
	if ev.Origin == "team_lead" {
		label = "Team Lead"
	} else if ev.ClientID != "" && !strings.HasPrefix(ev.ClientID, "desktop-") {
		label = ev.ClientID
	}
	body := strings.TrimSpace(ev.Text)
	if ev.ImageCount > 0 && body != "(attachment)" {
		suffix := fmt.Sprintf("[%d image(s) attached]", ev.ImageCount)
		if body != "" {
			body += "\n" + suffix
		} else {
			body = suffix
		}
	}
	if body != "" {
		g.postPlainText(fmt.Sprintf("*[%s]* %s", label, body))
	}
	g.ensureStatusCard("Working…")
}

func (g *googleChatSupervisor) resolveOpenPlanFromDesktop(role string) {
	g.mu.Lock()
	openPlan := g.openPlan
	g.openPlan = nil
	client := g.chatClient
	g.mu.Unlock()
	if openPlan == nil || openPlan.msgName == "" || client == nil {
		return
	}
	label := "Plan approved (via Desktop)."
	if role == "plan_feedback" {
		label = "Plan feedback submitted (via Desktop)."
	}
	msgName := openPlan.msgName
	g.enqueueOut(func() {
		_, _ = client.PatchMessage(context.Background(), msgName, &gcapi.Message{
			Text: fmt.Sprintf("✅ *%s*: %s", openPlan.title, label),
		}, "text,cardsV2")
	})
}

func (g *googleChatSupervisor) handleStatusChange(st protocol.StatusSnapshot) {
	curPauseState := ""
	if st.Team != nil {
		curPauseState = st.Team.PauseState
	}
	g.mu.Lock()
	prevGoal := g.lastGoalStatus
	prevPause := g.lastTeamPauseState
	g.lastGoalStatus = st.GoalStatus
	g.lastTeamPauseState = curPauseState
	g.bridgedMode = st.Mode
	activeTurn := g.activeTurnID
	var heldQueued int
	if prevPause == teamPauseStatePausing && curPauseState == teamPauseStatePaused && activeTurn == "" {
		heldQueued = len(g.queue)
		g.queue = nil
	}
	g.mu.Unlock()

	if curPauseState == teamPauseStatePausing {
		if w := strings.TrimSpace(st.Team.PauseWaitingOn); w != "" {
			g.updateStatusCard(fmt.Sprintf("Pausing — waiting on %s…", w))
		} else {
			g.updateStatusCard("Pausing after current step…")
		}
	} else if prevPause == teamPauseStatePausing && curPauseState == teamPauseStatePaused && activeTurn == "" {
		// Async wait=false member drain finished while Lead itself had no active turn.
		g.postTeamPausedCard(heldQueued)
	}

	if st.GoalStatus == prevGoal || strings.TrimSpace(st.GoalStatus) == "" {
		return
	}
	lower := strings.ToLower(st.GoalStatus)
	switch {
	case strings.Contains(lower, "paused"):
		// When Team Lead is pausing or paused, suppress duplicate Goal Paused
		// cards (suspendGoalIfInterrupted emits StatusSync while PauseState is
		// still "pausing" right before CompletePause posts Team Lead Paused).
		if curPauseState == teamPauseStatePaused || curPauseState == teamPauseStatePausing {
			return
		}
		g.postGoalPausedCard(st.GoalStatus, st.GoalReason)
	case strings.Contains(lower, "done") || strings.Contains(lower, "complete") || strings.Contains(lower, "achieved"):
		msg := fmt.Sprintf("✅ *Goal update:* %s", st.GoalStatus)
		if strings.TrimSpace(st.GoalReason) != "" {
			msg += "\n" + strings.TrimSpace(st.GoalReason)
		}
		g.postPlainText(msg)
	}
}

func (g *googleChatSupervisor) handleTurnDone(paused bool) {
	g.mu.Lock()
	answer := strings.TrimSpace(g.turnBuf.String())
	g.turnBuf.Reset()
	g.activeTurnID = ""
	g.statusEpoch++
	g.statusCreating = false
	statusName := g.statusMsgName
	g.statusMsgName = ""
	g.stopStatusTimerLocked()
	var nextPrompt *queuedChatPrompt
	var heldQueued int
	if paused {
		heldQueued = len(g.queue)
		g.queue = nil
	} else if len(g.queue) > 0 {
		p := g.queue[0]
		g.queue = g.queue[1:]
		nextPrompt = &p
	}
	client := g.chatClient
	space := normalizeSpaceName(g.cfg.SpaceID)
	g.mu.Unlock()

	if statusName != "" && client != nil {
		g.enqueueOut(func() {
			_ = client.DeleteMessage(context.Background(), statusName)
		})
	}
	if answer != "" && client != nil && space != "" {
		chunks := gcapi.SplitMarkdownMessage(answer, gcapi.DefaultMaxMessageRunes, gcapi.DefaultMaxMessageBytes)
		g.enqueueOut(func() {
			for _, chunk := range chunks {
				_, _ = client.CreateMessage(context.Background(), space, &gcapi.Message{Text: chunk})
			}
		})
	}
	if paused {
		g.postTeamPausedCard(heldQueued)
		return
	}
	if nextPrompt != nil {
		g.spawn(func() {
			g.dispatchQueuedPrompt(*nextPrompt)
		})
	}
}

func (g *googleChatSupervisor) postTeamPausedCard(clearedQueue int) {
	g.mu.Lock()
	client := g.chatClient
	space := normalizeSpaceName(g.cfg.SpaceID)
	g.mu.Unlock()
	if client == nil || space == "" {
		return
	}
	body := "Team Lead paused safely after completing the current step. Click *Resume* (or send `//resume`) whenever you are ready to continue."
	if clearedQueue > 0 {
		body += fmt.Sprintf("\n_(Cleared %d queued prompt(s) so the session stays paused.)_", clearedQueue)
	}
	card := gcapi.CardV2{
		CardID: "team-paused",
		Card: &gcapi.Card{
			Header: &gcapi.CardHeader{
				Title:    "Team Lead Paused",
				Subtitle: "Safe to quit or reboot",
			},
			Sections: []gcapi.Section{
				{
					Widgets: []gcapi.Widget{
						{TextParagraph: &gcapi.TextParagraph{Text: body}},
						{
							ButtonList: &gcapi.ButtonList{
								Buttons: []gcapi.Button{
									{
										Text: "Resume",
										OnClick: &gcapi.OnClick{
											Action: &gcapi.Action{Function: "team_resume"},
										},
									},
								},
							},
						},
					},
				},
			},
		},
	}
	g.enqueueOut(func() {
		_, _ = client.CreateMessage(context.Background(), space, &gcapi.Message{
			Text:    "⏸ Team Lead paused safely. Send `//resume` to continue.",
			CardsV2: []gcapi.CardV2{card},
		})
	})
}

func (g *googleChatSupervisor) pauseActiveTurn(ctx context.Context, note string) {
	g.mu.Lock()
	cli := g.rpcCli
	sid := g.bridgedSessionID
	turnID := g.activeTurnID
	g.mu.Unlock()
	if cli == nil || sid == "" {
		return
	}
	rpcCtx, cancel := context.WithTimeout(ctx, googleChatRPCTimeout)
	defer cancel()
	state, err := cli.Pause(rpcCtx, sid, turnID, note)
	if err != nil {
		g.postPlainText(fmt.Sprintf("⚠️ Pause failed: %v", err))
		return
	}
	switch state {
	case teamPauseStatePausing:
		g.postPlainText("⏸ Pausing Team Lead after the current step finishes…")
	case teamPauseStatePaused:
		g.postTeamPausedCard(0)
	}
}

func (g *googleChatSupervisor) resumePausedTurn(ctx context.Context, note string) {
	g.mu.Lock()
	cli := g.rpcCli
	sid := g.bridgedSessionID
	g.mu.Unlock()
	if cli == nil || sid == "" {
		return
	}
	rpcCtx, cancel := context.WithTimeout(ctx, googleChatRPCTimeout)
	defer cancel()
	turnID, err := cli.ResumePaused(rpcCtx, protocol.ResumePausedParams{
		SessionID: sid,
		Note:      note,
		ClientID:  googleChatClientID,
		Origin:    "google_chat",
	})
	if err != nil {
		g.postPlainText(fmt.Sprintf("⚠️ Resume failed: %v", err))
		return
	}
	g.mu.Lock()
	if g.bridgedSessionID == sid {
		g.activeTurnID = turnID
	}
	g.mu.Unlock()
	g.ensureStatusCard("Resuming Team Lead…")
}

func (g *googleChatSupervisor) postPlainText(text string) {
	if strings.TrimSpace(text) == "" {
		return
	}
	g.mu.Lock()
	client := g.chatClient
	space := normalizeSpaceName(g.cfg.SpaceID)
	g.mu.Unlock()
	if client == nil || space == "" {
		return
	}
	chunks := gcapi.SplitMarkdownMessage(text, gcapi.DefaultMaxMessageRunes, gcapi.DefaultMaxMessageBytes)
	g.enqueueOut(func() {
		for _, chunk := range chunks {
			_, _ = client.CreateMessage(context.Background(), space, &gcapi.Message{Text: chunk})
		}
	})
}

func (g *googleChatSupervisor) postImageMetadataNote(toolName string, imgs []protocol.ToolImagePreview) {
	var lines []string
	for _, img := range imgs {
		desc := img.MIMEType
		if img.Width > 0 && img.Height > 0 {
			desc = fmt.Sprintf("%s %dx%d", desc, img.Width, img.Height)
		}
		if img.Path != "" {
			lines = append(lines, fmt.Sprintf("• `%s` (%s)", img.Path, desc))
		} else {
			lines = append(lines, fmt.Sprintf("• image (%s)", desc))
		}
	}
	if len(lines) == 0 {
		return
	}
	g.postPlainText(fmt.Sprintf("🖼️ *%s captured visual output* (view in Desktop):\n%s", toolName, strings.Join(lines, "\n")))
}

func (g *googleChatSupervisor) ensureStatusCard(initialText string) {
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return
	}
	if g.statusMsgName != "" {
		g.mu.Unlock()
		g.updateStatusCard(initialText)
		return
	}
	if g.statusCreating {
		g.statusPending = initialText
		g.mu.Unlock()
		return
	}
	client := g.chatClient
	space := normalizeSpaceName(g.cfg.SpaceID)
	if client == nil || space == "" {
		g.mu.Unlock()
		return
	}
	g.statusCreating = true
	epoch := g.statusEpoch
	isTeamLead := g.bridgedMode == modes.ModeTeamLead.String()
	g.mu.Unlock()

	g.enqueueOut(func() {
		card := buildWorkingStatusCard(initialText, isTeamLead)
		msg, err := client.CreateMessage(context.Background(), space, &gcapi.Message{
			CardsV2: []gcapi.CardV2{card},
		})
		g.mu.Lock()
		if g.statusEpoch != epoch {
			g.mu.Unlock()
			if err == nil && msg != nil && msg.Name != "" {
				_ = client.DeleteMessage(context.Background(), msg.Name)
			}
			return
		}
		g.statusCreating = false
		if err != nil || msg == nil {
			g.mu.Unlock()
			return
		}
		if g.closed || (g.activeTurnID == "" && g.turnBuf.Len() == 0) {
			g.mu.Unlock()
			_ = client.DeleteMessage(context.Background(), msg.Name)
			return
		}
		g.statusMsgName = msg.Name
		g.statusLastPatch = time.Now()
		pending := g.statusPending
		g.statusPending = ""
		g.mu.Unlock()

		if pending != "" && pending != initialText {
			g.updateStatusCard(pending)
		}
	})
}

func (g *googleChatSupervisor) updateStatusCard(text string) {
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return
	}
	if g.statusMsgName == "" {
		if g.statusCreating {
			g.statusPending = text
			g.mu.Unlock()
			return
		}
		g.mu.Unlock()
		g.ensureStatusCard(text)
		return
	}
	now := time.Now()
	elapsed := now.Sub(g.statusLastPatch)
	if elapsed >= googleChatStatusDebounce {
		g.stopStatusTimerLocked()
		g.statusLastPatch = now
		statusName := g.statusMsgName
		client := g.chatClient
		isTeamLead := g.bridgedMode == modes.ModeTeamLead.String()
		g.mu.Unlock()
		if client != nil && statusName != "" {
			g.enqueueOut(func() {
				card := buildWorkingStatusCard(text, isTeamLead)
				_, _ = client.PatchMessage(context.Background(), statusName, &gcapi.Message{
					CardsV2: []gcapi.CardV2{card},
				}, "cardsV2")
			})
		}
		return
	}
	g.statusPending = text
	if g.statusTimer == nil {
		rem := googleChatStatusDebounce - elapsed
		epoch := g.statusEpoch
		g.statusTimer = time.AfterFunc(rem, func() {
			g.mu.Lock()
			if g.closed || g.statusEpoch != epoch {
				g.statusTimer = nil
				g.mu.Unlock()
				return
			}
			pending := g.statusPending
			g.statusPending = ""
			statusName := g.statusMsgName
			client := g.chatClient
			isTeamLead := g.bridgedMode == modes.ModeTeamLead.String()
			g.statusLastPatch = time.Now()
			g.statusTimer = nil
			g.mu.Unlock()
			if client != nil && statusName != "" && pending != "" {
				g.enqueueOut(func() {
					card := buildWorkingStatusCard(pending, isTeamLead)
					_, _ = client.PatchMessage(context.Background(), statusName, &gcapi.Message{
						CardsV2: []gcapi.CardV2{card},
					}, "cardsV2")
				})
			}
		})
	}
	g.mu.Unlock()
}

func (g *googleChatSupervisor) stopStatusTimerLocked() {
	if g.statusTimer != nil {
		g.statusTimer.Stop()
		g.statusTimer = nil
	}
	g.statusPending = ""
}

func (g *googleChatSupervisor) postInteractionCard(in protocol.InteractionPayload) {
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return
	}
	if _, exists := g.openCards[in.InteractionID]; exists {
		g.mu.Unlock()
		return
	}
	targetSID := strings.TrimSpace(in.SessionID)
	if targetSID == "" {
		targetSID = g.bridgedSessionID
	}
	rec := &openChatCard{
		interactionID:   in.InteractionID,
		targetSessionID: targetSID,
		kind:            in.Kind,
		toolName:        in.ToolName,
		memberName:      strings.TrimSpace(in.MemberName),
		question:        in.Question,
	}
	g.openCards[in.InteractionID] = rec
	client := g.chatClient
	space := normalizeSpaceName(g.cfg.SpaceID)
	g.mu.Unlock()

	if client == nil || space == "" {
		return
	}

	var card gcapi.CardV2
	if in.Kind == protocol.InteractionAsk {
		card = buildAskCard(in)
	} else {
		card = buildConfirmCard(in, targetSID)
	}

	g.enqueueOut(func() {
		g.mu.Lock()
		alreadyResolved := rec.resolved
		summary := rec.resolvedSummary
		if alreadyResolved {
			delete(g.openCards, in.InteractionID)
		}
		g.mu.Unlock()

		if alreadyResolved {
			if summary != "" {
				_, _ = client.CreateMessage(context.Background(), space, &gcapi.Message{Text: summary})
			}
			return
		}

		msg, err := client.CreateMessage(context.Background(), space, &gcapi.Message{
			CardsV2: []gcapi.CardV2{card},
		})
		if err != nil || msg == nil {
			return
		}

		g.mu.Lock()
		if rec.resolved {
			summary = rec.resolvedSummary
			delete(g.openCards, in.InteractionID)
			g.mu.Unlock()
			_, _ = client.PatchMessage(context.Background(), msg.Name, &gcapi.Message{
				Text: summary,
			}, "text,cardsV2")
			return
		}
		rec.msgName = msg.Name
		g.mu.Unlock()
	})
}

func (g *googleChatSupervisor) resolveInteractionCard(interactionID, decision, answeredBy string) {
	g.mu.Lock()
	rec, ok := g.openCards[interactionID]
	if !ok {
		g.mu.Unlock()
		return
	}
	summary := formatResolvedSummary(rec, decision, answeredBy)
	if rec.msgName == "" {
		// CreateMessage is still queued or in flight on outQ; mark resolved so
		// the create worker suppresses or strips buttons deterministically.
		rec.resolved = true
		rec.resolvedSummary = summary
		g.mu.Unlock()
		return
	}
	msgName := rec.msgName
	delete(g.openCards, interactionID)
	client := g.chatClient
	g.mu.Unlock()

	if client == nil {
		return
	}
	g.enqueueOut(func() {
		_, _ = client.PatchMessage(context.Background(), msgName, &gcapi.Message{
			Text: summary,
		}, "text,cardsV2")
	})
}

func (g *googleChatSupervisor) postPlanReadyCard(plan protocol.PlanCard) {
	g.mu.Lock()
	client := g.chatClient
	space := normalizeSpaceName(g.cfg.SpaceID)
	rec := &openPlanCard{path: plan.Path, title: plan.Title}
	g.openPlan = rec
	g.mu.Unlock()
	if client == nil || space == "" {
		return
	}

	title := strings.TrimSpace(plan.Title)
	if title == "" {
		title = plan.Path
	}
	summary := gcapi.CapCardText(redact.Secrets(strings.TrimSpace(plan.Summary)), googleChatCardPreviewBytes)
	widgets := []gcapi.Widget{}
	if summary != "" {
		widgets = append(widgets, gcapi.Widget{TextParagraph: &gcapi.TextParagraph{Text: summary}})
	}
	widgets = append(widgets,
		gcapi.Widget{TextParagraph: &gcapi.TextParagraph{Text: "Tap *Proceed* to execute in Agent mode, or reply with feedback text."}},
		gcapi.Widget{
			ButtonList: &gcapi.ButtonList{
				Buttons: []gcapi.Button{
					{
						Text: "Proceed",
						Type: "FILLED",
						OnClick: &gcapi.OnClick{
							Action: &gcapi.Action{
								Function: "plan_proceed",
								Parameters: []gcapi.ActionParameter{
									{Key: "path", Value: plan.Path},
								},
							},
						},
					},
				},
			},
		},
	)
	card := gcapi.CardV2{
		CardID: "plan-" + sanitizeCardID(plan.Path),
		Card: &gcapi.Card{
			Header: &gcapi.CardHeader{
				Title:    "Plan Ready: " + title,
				Subtitle: plan.Path,
			},
			Sections: []gcapi.Section{{Widgets: widgets}},
		},
	}

	g.enqueueOut(func() {
		msg, err := client.CreateMessage(context.Background(), space, &gcapi.Message{
			CardsV2: []gcapi.CardV2{card},
		})
		if err == nil && msg != nil {
			g.mu.Lock()
			if g.openPlan == rec {
				rec.msgName = msg.Name
			}
			g.mu.Unlock()
		}
	})
}

func (g *googleChatSupervisor) postGoalPausedCard(status, reason string) {
	g.mu.Lock()
	client := g.chatClient
	space := normalizeSpaceName(g.cfg.SpaceID)
	g.mu.Unlock()
	if client == nil || space == "" {
		return
	}
	body := strings.TrimSpace(reason)
	if body == "" {
		body = "Goal paused. Resume or mark done below."
	}
	card := gcapi.CardV2{
		CardID: "goal-paused",
		Card: &gcapi.Card{
			Header: &gcapi.CardHeader{
				Title:    "Goal Paused",
				Subtitle: status,
			},
			Sections: []gcapi.Section{
				{
					Widgets: []gcapi.Widget{
						{TextParagraph: &gcapi.TextParagraph{Text: gcapi.CapCardText(redact.Secrets(body), googleChatCardPreviewBytes)}},
						{
							ButtonList: &gcapi.ButtonList{
								Buttons: []gcapi.Button{
									{
										Text: "Resume Goal",
										Type: "FILLED",
										OnClick: &gcapi.OnClick{
											Action: &gcapi.Action{Function: "goal_resume"},
										},
									},
									{
										Text: "Mark Done",
										OnClick: &gcapi.OnClick{
											Action: &gcapi.Action{Function: "goal_done"},
										},
									},
								},
							},
						},
					},
				},
			},
		},
	}
	g.enqueueOut(func() {
		_, _ = client.CreateMessage(context.Background(), space, &gcapi.Message{
			CardsV2: []gcapi.CardV2{card},
		})
	})
}

// --- Inbound: Google Chat DM Events -> Daemon ---

func (g *googleChatSupervisor) handleInboundEvent(ctx context.Context, ev *gcapi.Event) error {
	if ev == nil {
		return nil
	}
	g.mu.Lock()
	cfg := g.cfg
	startedAt := g.startedAt
	g.mu.Unlock()

	if !gcapi.IsSingleUserBotDm(ev.Space) {
		return nil
	}
	if cfg.SpaceID != "" {
		want := strings.TrimPrefix(strings.TrimSpace(cfg.SpaceID), "spaces/")
		got := ""
		if ev.Space != nil {
			got = strings.TrimPrefix(strings.TrimSpace(ev.Space.Name), "spaces/")
		}
		if got != want {
			return nil
		}
	}
	if !gcapi.IsAuthorizedSender(ev.User, cfg.AuthorizedUsers) {
		return nil
	}

	switch ev.Type {
	case gcapi.EventMessage:
		if ev.Message == nil {
			return nil
		}
		if ev.Message.Name != "" && g.dedupe.SeenOrAdd(ev.Message.Name) {
			return nil
		}
		if isStaleBacklogEvent(ev.EventTime, startedAt, googleChatStaleBacklogAge) {
			g.logger.Warn("googlechat: ignoring stale backlog message", "eventTime", ev.EventTime, "message", ev.Message.Name)
			return nil
		}
		g.spawn(func() {
			g.handleInboundMessage(ctx, ev.Message)
		})
	case gcapi.EventCardClicked:
		if ev.Action == nil {
			return nil
		}
		if isStaleBacklogEvent(ev.EventTime, startedAt, googleChatStaleBacklogAge) {
			g.logger.Warn("googlechat: ignoring stale backlog card click", "eventTime", ev.EventTime, "action", ev.Action.ActionMethodName)
			return nil
		}
		if key := buildCardClickDedupeKey(ev); key != "" && g.dedupe.SeenOrAdd(key) {
			return nil
		}
		g.spawn(func() {
			g.handleCardClick(ctx, ev)
		})
	}
	return nil
}

func buildCardClickDedupeKey(ev *gcapi.Event) string {
	if ev == nil || ev.Action == nil {
		return ""
	}
	msgName := messageNameOf(ev.Message)
	if msgName == "" && strings.TrimSpace(ev.EventTime) == "" {
		return ""
	}
	pm := ev.Action.ParameterMap()
	target := pm["id"]
	if target == "" {
		target = pm["sessionId"]
	}
	if target == "" {
		target = pm["path"]
	}
	return fmt.Sprintf("card:%s|%s|%s|%s", msgName, ev.EventTime, ev.Action.ActionMethodName, target)
}

func (g *googleChatSupervisor) handleInboundMessage(ctx context.Context, msg *gcapi.Message) {
	text := strings.TrimSpace(msg.ArgumentText)
	if text == "" {
		text = strings.TrimSpace(msg.Text)
	}
	normalized := normalizeGoogleChatCommand(text)

	// 1. Block direct host shell (!cmd) and dangerous host-admin slash commands.
	if slash.IsBangInput(normalized) {
		g.postPlainText("⛔ Direct host shell execution (`!cmd`) from Google Chat is blocked for security.")
		return
	}
	if isRemoteYoloEnableCommand(normalized) {
		g.postPlainText("⛔ Enabling YOLO mode from Google Chat is blocked for security. Enable YOLO in Desktop or a local terminal (turning YOLO off via `//yolo off` is allowed).")
		return
	}
	if blockedOp := blockedSlashOpName(normalized); blockedOp != "" {
		g.postPlainText(fmt.Sprintf("⛔ `/%s` is blocked from Google Chat for security. Run it in Desktop or a local terminal.", blockedOp))
		return
	}

	// 2. Bridge meta-commands work even mid-turn or when no session is bridged.
	if handled := g.tryHandleMetaCommand(ctx, normalized); handled {
		return
	}

	g.mu.Lock()
	sid := g.bridgedSessionID
	cli := g.rpcCli
	openAsk := g.findOpenAskLocked()
	busy := g.activeTurnID != ""
	g.mu.Unlock()

	if sid == "" || cli == nil {
		g.postPlainText("No Sagittarius chat is currently connected. Send `//sessions` to pick an open chat, or toggle *Google Chat* in the Desktop header.")
		return
	}

	// 3. If an ask_user question is pending and the user sent plain text, route
	// the message directly to RespondInteraction instead of starting a new turn.
	if openAsk != nil && normalized != "" && !slash.IsSlashInput(normalized) {
		rpcCtx, cancel := context.WithTimeout(ctx, googleChatRPCTimeout)
		defer cancel()
		err := cli.RespondInteraction(rpcCtx, protocol.InteractionRespondParams{
			SessionID:     openAsk.targetSessionID,
			InteractionID: openAsk.interactionID,
			Answer:        &protocol.AskAnswerPayload{Index: -1, Text: normalized},
			ClientID:      googleChatAnsweredBy,
		})
		if err != nil {
			g.postPlainText(fmt.Sprintf("⚠️ Could not submit answer: %v", err))
		}
		return
	}

	// 4. Slash commands route through OpsInvoke (full parity with GUI & TUI).
	if len(msg.Attachments) == 0 && slash.IsSlashInput(normalized) {
		g.invokeSessionSlash(ctx, cli, sid, normalized)
		return
	}

	// 5. Build multimodal ContentBlocks (text + downloaded image attachments).
	blocks, attErr := g.buildInboundBlocks(ctx, text, msg.Attachments)
	if attErr != nil {
		g.postPlainText(fmt.Sprintf("⚠️ Attachment error: %v", attErr))
		if len(blocks) == 0 {
			return
		}
	}
	if len(blocks) == 0 {
		return
	}

	// 6. If a turn is already active, queue FIFO (matching Desktop's composer queue).
	if busy {
		g.mu.Lock()
		if g.activeTurnID != "" {
			if len(g.queue) >= googleChatMaxQueueCap {
				g.mu.Unlock()
				g.postPlainText(fmt.Sprintf("Queue is full (%d pending). Send `//stop` to cancel the current turn and clear the queue.", googleChatMaxQueueCap))
				return
			}
			g.queue = append(g.queue, queuedChatPrompt{text: text, blocks: blocks})
			pos := len(g.queue)
			g.mu.Unlock()
			g.postQueuedCard(pos)
			return
		}
		g.mu.Unlock()
	}

	g.dispatchQueuedPrompt(queuedChatPrompt{text: text, blocks: blocks})
}

func (g *googleChatSupervisor) dispatchQueuedPrompt(p queuedChatPrompt) {
	g.mu.Lock()
	sid := g.bridgedSessionID
	cli := g.rpcCli
	g.mu.Unlock()
	if sid == "" || cli == nil {
		return
	}

	rpcCtx, cancel := context.WithTimeout(g.srv.bgCtx, googleChatRPCTimeout)
	defer cancel()
	turnID, err := cli.PromptWithMeta(rpcCtx, sid, p.blocks, googleChatClientID, googleChatOrigin)
	if err != nil {
		g.postPlainText(fmt.Sprintf("⚠️ Cannot send prompt: %v", err))
		return
	}
	g.mu.Lock()
	if g.bridgedSessionID == sid {
		g.activeTurnID = turnID
	}
	g.mu.Unlock()
	g.ensureStatusCard("Working…")
}

func (g *googleChatSupervisor) tryHandleMetaCommand(ctx context.Context, normalized string) bool {
	if !slash.IsSlashInput(normalized) {
		return false
	}
	raw := strings.TrimSpace(strings.TrimPrefix(normalized, "/"))
	fields := strings.Fields(raw)
	if len(fields) == 0 {
		return false
	}
	cmd := strings.ToLower(fields[0])
	rest := strings.TrimSpace(strings.TrimPrefix(raw, fields[0]))

	switch cmd {
	case "stop":
		g.cancelActiveTurnAndQueue(ctx)
		return true
	case "pause":
		g.pauseActiveTurn(ctx, rest)
		return true
	case "resume":
		g.resumePausedTurn(ctx, rest)
		return true
	case "yolo":
		sub := strings.ToLower(strings.TrimSpace(rest))
		if sub == "off" || sub == "false" || sub == "0" || sub == "disable" {
			g.disableYoloOnBridgedSession(ctx)
			return true
		}
		return false
	case "btw":
		if rest == "" {
			g.postPlainText("Usage: `//btw <question>` — asks a read-only side question without interrupting the active turn.")
			return true
		}
		g.spawn(func() {
			g.runSideQuestion(g.srv.bgCtx, rest)
		})
		return true
	case "sessions":
		g.postSessionsPickerCard(ctx)
		return true
	case "switch":
		g.switchSessionByArg(ctx, rest)
		return true
	case "google-chat", "gchat":
		sub := strings.ToLower(strings.TrimSpace(rest))
		switch sub {
		case "off":
			g.mu.Lock()
			sid := g.bridgedSessionID
			g.mu.Unlock()
			if sid == "" {
				g.postPlainText("Google Chat is already disconnected.")
				return true
			}
			_, _ = g.SetBridgedSession(ctx, sid, false)
			return true
		case "list":
			g.postSessionsPickerCard(ctx)
			return true
		case "", "status":
			st := g.Status()
			if st.BridgedSessionID == "" {
				g.postPlainText("Google Chat bridge: not connected to any chat. Send `//sessions` to connect.")
			} else {
				g.postPlainText(fmt.Sprintf("Google Chat bridge: *%s* — connected to *%s* (`%s`).", st.State, st.BridgedTitle, st.BridgedSessionID))
			}
			return true
		}
	}
	return false
}

func (g *googleChatSupervisor) disableYoloOnBridgedSession(ctx context.Context) {
	g.mu.Lock()
	sid := g.bridgedSessionID
	cli := g.rpcCli
	g.mu.Unlock()
	if sid == "" || cli == nil {
		g.postPlainText("No chat is currently connected.")
		return
	}
	rpcCtx, cancel := context.WithTimeout(ctx, googleChatRPCTimeout)
	defer cancel()
	snap, err := cli.SessionSnapshotWithParams(rpcCtx, protocol.SessionSnapshotParams{
		SessionID:      sid,
		OmitTranscript: true,
	})
	if err != nil {
		g.postPlainText(fmt.Sprintf("⚠️ Could not check YOLO state: %v", err))
		return
	}
	if !snap.Session.Yolo {
		g.postPlainText("YOLO mode is already off for this chat.")
		return
	}
	res, err := cli.SessionYolo(rpcCtx, sid)
	if err != nil {
		g.postPlainText(fmt.Sprintf("⚠️ Could not disable YOLO: %v", err))
		return
	}
	if !res.Yolo {
		g.postPlainText("YOLO mode disabled for this chat.")
	}
}

func (g *googleChatSupervisor) cancelActiveTurnAndQueue(ctx context.Context) {
	g.mu.Lock()
	sid := g.bridgedSessionID
	turnID := g.activeTurnID
	cli := g.rpcCli
	cleared := len(g.queue)
	g.queue = nil
	g.mu.Unlock()

	if sid == "" || cli == nil {
		g.postPlainText("No chat is currently connected.")
		return
	}
	rpcCtx, cancel := context.WithTimeout(ctx, googleChatRPCTimeout)
	defer cancel()
	if err := cli.Cancel(rpcCtx, sid, turnID); err != nil {
		g.postPlainText(fmt.Sprintf("⚠️ Stop failed: %v", err))
		return
	}
	if cleared > 0 {
		g.postPlainText(fmt.Sprintf("Stopping active turn (and cleared %d queued prompt(s)).", cleared))
	} else {
		g.postPlainText("Stopping active turn…")
	}
}

func (g *googleChatSupervisor) runSideQuestion(ctx context.Context, question string) {
	g.mu.Lock()
	sid := g.bridgedSessionID
	cli := g.rpcCli
	g.mu.Unlock()
	if sid == "" || cli == nil {
		g.postPlainText("No chat is connected for `/btw`.")
		return
	}

	btwCtx, cancel := context.WithTimeout(ctx, googleChatBtwTimeout)
	defer cancel()
	forkRes, err := cli.SessionFork(btwCtx, protocol.SessionForkParams{
		ParentSessionID:       sid,
		SideQuestion:          true,
		AutoDenyConfirmations: true,
	})
	if err != nil {
		g.postPlainText(fmt.Sprintf("⚠️ `/btw` failed: %v", err))
		return
	}
	childID := forkRes.Session.SessionID
	defer func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cleanCancel()
		_ = cli.SessionClose(cleanCtx, childID)
		if !forkRes.Session.Status.Temporary {
			_, _ = cli.SessionDelete(cleanCtx, protocol.SessionDeleteParams{
				Root:      forkRes.Session.Root,
				HostID:    forkRes.Session.HostID,
				SessionID: childID,
			})
		}
	}()

	var (
		bufMu sync.Mutex
		buf   strings.Builder
		done  = make(chan struct{})
		once  sync.Once
	)
	unsub := cli.SubscribeSession(childID, func(ev protocol.Event) {
		switch ev.Type {
		case protocol.EventText:
			bufMu.Lock()
			buf.WriteString(ev.Text)
			bufMu.Unlock()
		case protocol.EventError:
			if ev.Text != "" {
				bufMu.Lock()
				buf.WriteString("\n⚠️ " + ev.Text)
				bufMu.Unlock()
			}
		case protocol.EventTurnDone, protocol.EventSessionClosed:
			once.Do(func() { close(done) })
		}
	})
	defer unsub()

	if _, err := cli.SessionAttach(btwCtx, childID, 0); err != nil {
		g.postPlainText(fmt.Sprintf("⚠️ `/btw` attach failed: %v", err))
		return
	}
	if _, err := cli.Prompt(btwCtx, childID, []protocol.ContentBlock{
		{Type: protocol.ContentText, Text: question},
	}); err != nil {
		g.postPlainText(fmt.Sprintf("⚠️ `/btw` prompt failed: %v", err))
		return
	}

	select {
	case <-done:
	case <-btwCtx.Done():
		g.postPlainText("⚠️ `/btw` timed out.")
		return
	}
	bufMu.Lock()
	ans := strings.TrimSpace(buf.String())
	bufMu.Unlock()
	if ans == "" {
		ans = "(no response)"
	}
	g.postPlainText("*[Side Question]*\n" + ans)
}

func (g *googleChatSupervisor) invokeSessionSlash(ctx context.Context, cli *pkgclient.Client, sid, line string) {
	raw := strings.TrimSpace(strings.TrimPrefix(line, "/"))
	fields := strings.Fields(raw)
	if len(fields) == 0 {
		return
	}
	rpcCtx, cancel := context.WithTimeout(ctx, googleChatRPCTimeout)
	defer cancel()

	if strings.EqualFold(fields[0], "takeover") {
		if _, err := cli.TeamTakeOver(rpcCtx, protocol.TeamTakeOverParams{
			SessionID:  sid,
			CancelTurn: true,
		}); err != nil {
			g.postPlainText(fmt.Sprintf("⚠️ `/takeover` failed: %v", err))
			return
		}
		g.postPlainText("Manual control restored. Team Lead lease released.")
		return
	}

	opsRes, err := cli.OpsList(rpcCtx, sid)
	path := fields[:1]
	args := strings.Join(fields[1:], " ")
	if err == nil && opsRes != nil {
		bestLen := 0
		for _, op := range opsRes.Operations {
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
				path = op.Path
				args = strings.Join(fields[bestLen:], " ")
			}
		}
	}

	res, err := cli.OpsInvoke(rpcCtx, protocol.OpsInvokeParams{
		SessionID: sid,
		Path:      path,
		Args:      args,
	})
	if err != nil {
		g.postPlainText(fmt.Sprintf("⚠️ `/%s` failed: %v", strings.Join(path, " "), err))
		return
	}
	if strings.TrimSpace(res.Messages) != "" {
		g.postPlainText(strings.TrimSpace(res.Messages))
	} else if res.OpenDialog != "" {
		g.postPlainText(fmt.Sprintf("Dialog `%s` is Desktop/TUI only; pass arguments directly (e.g. `//mode plan`).", res.OpenDialog))
	} else if res.TurnID != "" {
		g.mu.Lock()
		if g.bridgedSessionID == sid {
			g.activeTurnID = res.TurnID
		}
		g.mu.Unlock()
		g.ensureStatusCard("Working…")
	}
}

func (g *googleChatSupervisor) buildInboundBlocks(ctx context.Context, text string, atts []gcapi.Attachment) ([]protocol.ContentBlock, error) {
	var blocks []protocol.ContentBlock
	if strings.TrimSpace(text) != "" {
		blocks = append(blocks, protocol.ContentBlock{
			Type: protocol.ContentText,
			Text: text,
		})
	}
	g.mu.Lock()
	client := g.chatClient
	g.mu.Unlock()

	var firstErr error
	for _, att := range atts {
		if client == nil {
			break
		}
		if att.Source != "" && !strings.EqualFold(att.Source, "UPLOADED_CONTENT") {
			continue
		}
		resName := ""
		if att.AttachmentDataRef != nil {
			resName = strings.TrimSpace(att.AttachmentDataRef.ResourceName)
		}
		if resName == "" && strings.TrimSpace(att.Name) == "" {
			continue
		}
		dlCtx, cancel := context.WithTimeout(ctx, googleChatRPCTimeout)
		data, ct, err := client.DownloadAttachment(dlCtx, att.Name, resName, promptimg.DefaultMaxBytes)
		cancel()
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if ct == "" {
			ct = att.ContentType
		}
		mime, _, _, vErr := promptimg.SniffAndValidate(ct, data)
		if vErr != nil {
			if firstErr == nil {
				firstErr = vErr
			}
			continue
		}
		blocks = append(blocks, protocol.ContentBlock{
			Type:     protocol.ContentImage,
			MIMEType: mime,
			Data:     base64.StdEncoding.EncodeToString(data),
		})
	}
	return blocks, firstErr
}

func (g *googleChatSupervisor) handleCardClick(ctx context.Context, ev *gcapi.Event) {
	action := ev.Action
	params := action.ParameterMap()
	g.mu.Lock()
	cli := g.rpcCli
	sid := g.bridgedSessionID
	g.mu.Unlock()

	switch action.ActionMethodName {
	case "stop_turn":
		g.cancelActiveTurnAndQueue(ctx)
	case "pause_turn":
		g.pauseActiveTurn(ctx, "")
	case "team_resume":
		g.resumePausedTurn(ctx, "")
	case "clear_queue":
		g.mu.Lock()
		n := len(g.queue)
		g.queue = nil
		g.mu.Unlock()
		g.postPlainText(fmt.Sprintf("Cleared %d queued prompt(s).", n))
	case "confirm_tool":
		if cli == nil {
			return
		}
		id := params["id"]
		targetSID := params["sessionId"]
		if targetSID == "" {
			targetSID = sid
		}
		decision := protocol.DecisionDeny
		switch params["decision"] {
		case "once":
			decision = protocol.DecisionOnce
		case "session":
			decision = protocol.DecisionSession
		}
		rpcCtx, cancel := context.WithTimeout(ctx, googleChatRPCTimeout)
		defer cancel()
		if err := cli.RespondInteraction(rpcCtx, protocol.InteractionRespondParams{
			SessionID:     targetSID,
			InteractionID: id,
			Decision:      decision,
			ClientID:      googleChatAnsweredBy,
		}); err != nil && !pkgclient.IsRPCErrorCode(err, protocol.ErrCodeAlreadyResolved) {
			g.postPlainText(fmt.Sprintf("⚠️ Could not submit decision: %v", err))
		}
	case "ask_user":
		if cli == nil {
			return
		}
		id := params["id"]
		targetSID := params["sessionId"]
		if targetSID == "" {
			targetSID = sid
		}
		idx, _ := strconv.Atoi(params["index"])
		rpcCtx, cancel := context.WithTimeout(ctx, googleChatRPCTimeout)
		defer cancel()
		if err := cli.RespondInteraction(rpcCtx, protocol.InteractionRespondParams{
			SessionID:     targetSID,
			InteractionID: id,
			Answer:        &protocol.AskAnswerPayload{Index: idx, Text: params["text"]},
			ClientID:      googleChatAnsweredBy,
		}); err != nil && !pkgclient.IsRPCErrorCode(err, protocol.ErrCodeAlreadyResolved) {
			g.postPlainText(fmt.Sprintf("⚠️ Could not submit answer: %v", err))
		}
	case "plan_proceed":
		if cli == nil || sid == "" {
			return
		}
		rpcCtx, cancel := context.WithTimeout(ctx, googleChatRPCTimeout)
		defer cancel()
		res, err := cli.PlanRespond(rpcCtx, protocol.PlanRespondParams{
			SessionID: sid,
			Action:    planflow.ActionProceed,
			Path:      params["path"],
		})
		if err != nil {
			g.postPlainText(fmt.Sprintf("⚠️ Plan Proceed failed: %v", err))
			return
		}
		g.mu.Lock()
		if g.bridgedSessionID == sid {
			g.activeTurnID = res.TurnID
		}
		openPlan := g.openPlan
		g.openPlan = nil
		client := g.chatClient
		g.mu.Unlock()
		if openPlan != nil && openPlan.msgName != "" && client != nil {
			msgName := openPlan.msgName
			approvedText := fmt.Sprintf("✅ Plan *%s* approved — executing in Agent mode.", openPlan.title)
			if res.Mode == "team-lead" {
				approvedText = fmt.Sprintf("✅ Plan *%s* approved — coordinating Team Members.", openPlan.title)
			}
			g.enqueueOut(func() {
				_, _ = client.PatchMessage(context.Background(), msgName, &gcapi.Message{
					Text: approvedText,
				}, "text,cardsV2")
			})
		}
		g.ensureStatusCard("Executing plan…")
	case "goal_resume":
		if cli != nil && sid != "" {
			g.invokeSessionSlash(ctx, cli, sid, "/goal resume")
		}
	case "goal_done":
		if cli != nil && sid != "" {
			g.invokeSessionSlash(ctx, cli, sid, "/goal done")
		}
	case "switch_session":
		target := strings.TrimSpace(params["sessionId"])
		if target != "" {
			if _, err := g.SetBridgedSession(ctx, target, true); err != nil {
				g.postPlainText(fmt.Sprintf("⚠️ Could not switch chat: %v", err))
			}
		}
	}
}

func (g *googleChatSupervisor) listOpenSessions() []protocol.SessionHandle {
	if g.srv == nil {
		return nil
	}
	g.srv.mu.Lock()
	list := make([]protocol.SessionHandle, 0, len(g.srv.sessions)+len(g.srv.proxiedSessions))
	for _, ms := range g.srv.sessions {
		list = append(list, ms.Handle())
	}
	for _, ps := range g.srv.proxiedSessions {
		list = append(list, ps.Handle())
	}
	g.srv.mu.Unlock()
	slices.SortFunc(list, func(a, b protocol.SessionHandle) int {
		return strings.Compare(a.SessionID, b.SessionID)
	})
	return list
}

func (g *googleChatSupervisor) postSessionsPickerCard(_ context.Context) {
	sessions := g.listOpenSessions()
	if len(sessions) == 0 {
		g.postPlainText("No open Sagittarius chats in the daemon.")
		return
	}
	g.mu.Lock()
	bridgedID := g.bridgedSessionID
	client := g.chatClient
	space := normalizeSpaceName(g.cfg.SpaceID)
	g.mu.Unlock()
	if client == nil || space == "" {
		return
	}

	var widgets []gcapi.Widget
	for i, s := range sessions {
		if i >= 10 {
			break
		}
		tags := []string{}
		if s.SessionID == bridgedID {
			tags = append(tags, "Connected")
		}
		if s.Status.Mode == "team-lead" {
			tags = append(tags, "Team Lead")
		}
		title := fmt.Sprintf("%d. %s", i+1, sessionDisplayTitle(s))
		if len(tags) > 0 {
			title += " [" + strings.Join(tags, ", ") + "]"
		}
		widgets = append(widgets, gcapi.Widget{
			DecoratedText: &gcapi.DecoratedText{
				Text:        title,
				BottomLabel: s.Root,
			},
		})
		if s.SessionID != bridgedID {
			widgets = append(widgets, gcapi.Widget{
				ButtonList: &gcapi.ButtonList{
					Buttons: []gcapi.Button{
						{
							Text: "Connect",
							OnClick: &gcapi.OnClick{
								Action: &gcapi.Action{
									Function: "switch_session",
									Parameters: []gcapi.ActionParameter{
										{Key: "sessionId", Value: s.SessionID},
									},
								},
							},
						},
					},
				},
			})
		}
	}
	card := gcapi.CardV2{
		CardID: "sessions-picker",
		Card: &gcapi.Card{
			Header: &gcapi.CardHeader{
				Title:    "Open Sagittarius Chats",
				Subtitle: "Tap Connect or send //switch <number|id>",
			},
			Sections: []gcapi.Section{{Widgets: widgets}},
		},
	}
	g.enqueueOut(func() {
		_, _ = client.CreateMessage(context.Background(), space, &gcapi.Message{CardsV2: []gcapi.CardV2{card}})
	})
}

func (g *googleChatSupervisor) switchSessionByArg(ctx context.Context, arg string) {
	sessions := g.listOpenSessions()
	if len(sessions) == 0 {
		g.postPlainText("No open Sagittarius chats in the daemon.")
		return
	}
	trimmed := strings.TrimSpace(arg)
	if trimmed == "" {
		g.postSessionsPickerCard(ctx)
		return
	}
	var targetID string
	if idx, err := strconv.Atoi(trimmed); err == nil && idx >= 1 && idx <= len(sessions) {
		targetID = sessions[idx-1].SessionID
	} else {
		for _, s := range sessions {
			if s.SessionID == trimmed || strings.HasPrefix(s.SessionID, trimmed) {
				targetID = s.SessionID
				break
			}
		}
	}
	if targetID == "" {
		g.postPlainText(fmt.Sprintf("No open chat matched %q. Send `//sessions` to list open chats.", trimmed))
		return
	}
	if _, err := g.SetBridgedSession(ctx, targetID, true); err != nil {
		g.postPlainText(fmt.Sprintf("⚠️ Switch failed: %v", err))
	}
}

func (g *googleChatSupervisor) postQueuedCard(pos int) {
	g.mu.Lock()
	client := g.chatClient
	space := normalizeSpaceName(g.cfg.SpaceID)
	g.mu.Unlock()
	if client == nil || space == "" {
		return
	}
	card := gcapi.CardV2{
		CardID: fmt.Sprintf("queued-%d", pos),
		Card: &gcapi.Card{
			Header: &gcapi.CardHeader{
				Title:    fmt.Sprintf("Queued (#%d)", pos),
				Subtitle: "Will run automatically when the active turn completes",
			},
			Sections: []gcapi.Section{
				{
					Widgets: []gcapi.Widget{
						{
							ButtonList: &gcapi.ButtonList{
								Buttons: []gcapi.Button{
									{
										Text: "Clear Queue",
										OnClick: &gcapi.OnClick{
											Action: &gcapi.Action{Function: "clear_queue"},
										},
									},
									{
										Text: "Stop Active Turn",
										OnClick: &gcapi.OnClick{
											Action: &gcapi.Action{Function: "stop_turn"},
										},
									},
								},
							},
						},
					},
				},
			},
		},
	}
	g.enqueueOut(func() {
		_, _ = client.CreateMessage(context.Background(), space, &gcapi.Message{CardsV2: []gcapi.CardV2{card}})
	})
}

func (g *googleChatSupervisor) findOpenAskLocked() *openChatCard {
	for _, c := range g.openCards {
		if !c.resolved && c.kind == protocol.InteractionAsk {
			return c
		}
	}
	return nil
}

// --- Pure helpers ---

func normalizeSpaceName(space string) string {
	s := strings.TrimSpace(space)
	if s == "" {
		return ""
	}
	if !strings.HasPrefix(s, "spaces/") {
		return "spaces/" + s
	}
	return s
}

func normalizeGoogleChatCommand(text string) string {
	t := strings.TrimSpace(text)
	if strings.HasPrefix(t, "//") && len(t) > 2 && t[2] != '/' && t[2] != ' ' {
		return t[1:]
	}
	return t
}

func isBlockedGoogleChatOp(head string) bool {
	switch strings.ToLower(strings.TrimSpace(head)) {
	case "run", "sudo", "hooks", "quit", "exit":
		return true
	default:
		return false
	}
}

func blockedSlashOpName(normalized string) string {
	if !slash.IsSlashInput(normalized) {
		return ""
	}
	fields := strings.Fields(strings.TrimPrefix(strings.TrimSpace(normalized), "/"))
	if len(fields) == 0 {
		return ""
	}
	if isBlockedGoogleChatOp(fields[0]) {
		return strings.ToLower(fields[0])
	}
	return ""
}

func isRemoteYoloEnableCommand(normalized string) bool {
	if !slash.IsSlashInput(normalized) {
		return false
	}
	fields := strings.Fields(strings.TrimPrefix(strings.TrimSpace(normalized), "/"))
	if len(fields) == 0 {
		return false
	}
	cmd := strings.ToLower(fields[0])
	switch cmd {
	case "yolo":
		if len(fields) == 1 {
			return true
		}
		arg := strings.ToLower(fields[1])
		return arg != "off" && arg != "false" && arg != "0" && arg != "disable"
	case "approval":
		return len(fields) >= 2 && strings.EqualFold(fields[1], "yolo")
	case "settings":
		joined := strings.ToLower(strings.Join(fields[1:], " "))
		return strings.Contains(joined, "yolo") && !strings.Contains(joined, "false")
	}
	return false
}

func isStaleBacklogEvent(eventTime string, startedAt time.Time, maxAge time.Duration) bool {
	if strings.TrimSpace(eventTime) == "" || startedAt.IsZero() {
		return false
	}
	t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(eventTime))
	if err != nil {
		t, err = time.Parse(time.RFC3339, strings.TrimSpace(eventTime))
		if err != nil {
			return false
		}
	}
	return startedAt.Sub(t) > maxAge
}

func messageNameOf(m *gcapi.Message) string {
	if m == nil {
		return ""
	}
	return m.Name
}

func sessionDisplayTitle(h protocol.SessionHandle) string {
	if name := strings.TrimSpace(h.TeamMemberName); name != "" {
		return name
	}
	if r := strings.TrimSpace(h.Root); r != "" {
		return r
	}
	return h.SessionID
}

func formatToolStartStatus(toolName, badge, summary string) string {
	detail := strings.TrimSpace(summary)
	switch toolName {
	case "team_send":
		if detail != "" {
			return fmt.Sprintf("Directing %s…", detail)
		}
		return "Directing team member…"
	case "team_wait":
		if detail != "" {
			return fmt.Sprintf("Waiting on %s…", detail)
		}
		return "Waiting on team member…"
	case "team_create_member":
		if detail != "" {
			return fmt.Sprintf("Adding team member %s…", detail)
		}
		return "Adding team member…"
	case "team_configure_member":
		if detail != "" {
			return fmt.Sprintf("Configuring %s…", detail)
		}
		return "Configuring team member…"
	case "team_status":
		return "Checking team status…"
	case "team_release_member":
		if detail != "" {
			return fmt.Sprintf("Releasing %s…", detail)
		}
		return "Releasing team member…"
	}
	if badge != "" {
		return fmt.Sprintf("Running %s (%s)…", toolName, badge)
	}
	if toolName != "" {
		return fmt.Sprintf("Running %s…", toolName)
	}
	return "Working…"
}

func buildWorkingStatusCard(text string, teamLead bool) gcapi.CardV2 {
	buttons := make([]gcapi.Button, 0, 2)
	if teamLead && !strings.HasPrefix(strings.ToLower(strings.TrimSpace(text)), "pausing") {
		buttons = append(buttons, gcapi.Button{
			Text: "Pause",
			OnClick: &gcapi.OnClick{
				Action: &gcapi.Action{Function: "pause_turn"},
			},
		})
	}
	stopLabel := "Stop"
	if teamLead && strings.HasPrefix(strings.ToLower(strings.TrimSpace(text)), "pausing") {
		stopLabel = "Stop Now"
	}
	buttons = append(buttons, gcapi.Button{
		Text: stopLabel,
		OnClick: &gcapi.OnClick{
			Action: &gcapi.Action{Function: "stop_turn"},
		},
	})
	return gcapi.CardV2{
		CardID: "status-card",
		Card: &gcapi.Card{
			Header: &gcapi.CardHeader{
				Title:    "Sagittarius",
				Subtitle: "Working…",
			},
			Sections: []gcapi.Section{
				{
					Widgets: []gcapi.Widget{
						{TextParagraph: &gcapi.TextParagraph{Text: text}},
						{
							ButtonList: &gcapi.ButtonList{
								Buttons: buttons,
							},
						},
					},
				},
			},
		},
	}
}

func buildConfirmCard(in protocol.InteractionPayload, targetSID string) gcapi.CardV2 {
	subtitle := "Confirmation Required"
	if name := strings.TrimSpace(in.MemberName); name != "" {
		subtitle = fmt.Sprintf("Team Member: %s", name)
	}
	preview := in.Text
	if in.Diff != "" {
		preview = in.Diff
	}
	preview = gcapi.CapCardText(redact.Secrets(preview), googleChatCardPreviewBytes)

	buttons := []gcapi.Button{
		{
			Text: "Allow once",
			Type: "FILLED",
			OnClick: &gcapi.OnClick{
				Action: &gcapi.Action{
					Function: "confirm_tool",
					Parameters: []gcapi.ActionParameter{
						{Key: "id", Value: in.InteractionID},
						{Key: "sessionId", Value: targetSID},
						{Key: "decision", Value: "once"},
					},
				},
			},
		},
	}
	if !in.OneShotOnly {
		buttons = append(buttons, gcapi.Button{
			Text: "Allow session",
			OnClick: &gcapi.OnClick{
				Action: &gcapi.Action{
					Function: "confirm_tool",
					Parameters: []gcapi.ActionParameter{
						{Key: "id", Value: in.InteractionID},
						{Key: "sessionId", Value: targetSID},
						{Key: "decision", Value: "session"},
					},
				},
			},
		})
	}
	buttons = append(buttons, gcapi.Button{
		Text: "Deny",
		OnClick: &gcapi.OnClick{
			Action: &gcapi.Action{
				Function: "confirm_tool",
				Parameters: []gcapi.ActionParameter{
					{Key: "id", Value: in.InteractionID},
					{Key: "sessionId", Value: targetSID},
					{Key: "decision", Value: "deny"},
				},
			},
		},
	})

	return gcapi.CardV2{
		CardID: sanitizeCardID(in.InteractionID),
		Card: &gcapi.Card{
			Header: &gcapi.CardHeader{
				Title:    fmt.Sprintf("Approve %s", in.ToolName),
				Subtitle: subtitle,
			},
			Sections: []gcapi.Section{
				{
					Widgets: []gcapi.Widget{
						{TextParagraph: &gcapi.TextParagraph{Text: fmt.Sprintf("```\n%s\n```", preview)}},
						{ButtonList: &gcapi.ButtonList{Buttons: buttons}},
					},
				},
			},
		},
	}
}

func buildAskCard(in protocol.InteractionPayload) gcapi.CardV2 {
	var widgets []gcapi.Widget
	if len(in.Options) > 0 {
		buttons := make([]gcapi.Button, 0, len(in.Options))
		for i, opt := range in.Options {
			label := opt.Label
			if i == in.Recommended {
				label += " (Recommended)"
			}
			buttons = append(buttons, gcapi.Button{
				Text: label,
				OnClick: &gcapi.OnClick{
					Action: &gcapi.Action{
						Function: "ask_user",
						Parameters: []gcapi.ActionParameter{
							{Key: "id", Value: in.InteractionID},
							{Key: "sessionId", Value: in.SessionID},
							{Key: "index", Value: strconv.Itoa(i)},
							{Key: "text", Value: opt.Label},
						},
					},
				},
			})
		}
		widgets = append(widgets,
			gcapi.Widget{ButtonList: &gcapi.ButtonList{Buttons: buttons}},
			gcapi.Widget{TextParagraph: &gcapi.TextParagraph{Text: "Tap an option or reply with custom text."}},
		)
	} else {
		widgets = append(widgets, gcapi.Widget{
			TextParagraph: &gcapi.TextParagraph{Text: "Reply with a message in this chat to answer."},
		})
	}
	return gcapi.CardV2{
		CardID: sanitizeCardID(in.InteractionID),
		Card: &gcapi.Card{
			Header: &gcapi.CardHeader{
				Title: "Question",
			},
			Sections: []gcapi.Section{
				{
					Header:  gcapi.CapCardText(in.Question, 1000),
					Widgets: widgets,
				},
			},
		},
	}
}

func formatResolvedSummary(rec *openChatCard, decision, answeredBy string) string {
	actor := strings.TrimSpace(answeredBy)
	if strings.HasPrefix(actor, "desktop-") {
		actor = "Desktop"
	}
	via := ""
	if actor != "" {
		via = fmt.Sprintf(" (via %s)", actor)
	}
	if rec.kind == protocol.InteractionAsk {
		if strings.TrimSpace(decision) != "" {
			return fmt.Sprintf("Answered%s: *%s*", via, decision)
		}
		return fmt.Sprintf("Question answered%s.", via)
	}
	label := "Denied"
	switch decision {
	case protocol.DecisionOnce:
		label = "Approved once"
	case protocol.DecisionSession:
		label = "Approved for session"
	}
	target := fmt.Sprintf("`%s`", rec.toolName)
	if rec.memberName != "" {
		target = fmt.Sprintf("`%s` (%s)", rec.toolName, rec.memberName)
	}
	return fmt.Sprintf("%s %s%s.", label, target, via)
}

func sanitizeCardID(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	if b.Len() == 0 {
		return "card"
	}
	return b.String()
}

// --- RPC Handlers on Server ---

func (s *Server) handleGoogleChatStatus(_ context.Context, _ json.RawMessage) (any, error) {
	if s.gchat == nil {
		return protocol.GoogleChatStatusResult{State: string(gcapi.ConnStateOff)}, nil
	}
	return s.gchat.Status(), nil
}

func (s *Server) handleGoogleChatSet(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.GoogleChatSetParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	if s.gchat == nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInternal, Message: "google chat supervisor unavailable"}
	}
	return s.gchat.SetBridgedSession(ctx, in.SessionID, in.Enabled)
}

func (s *Server) handleGoogleChatSlashOp(ctx context.Context, sid, args string) (protocol.OpsInvokeResult, error) {
	if s.gchat == nil {
		return protocol.OpsInvokeResult{Handled: true, Messages: "Google Chat supervisor is unavailable."}, nil
	}
	sub := strings.ToLower(strings.TrimSpace(args))
	switch sub {
	case "on":
		st, err := s.gchat.SetBridgedSession(ctx, sid, true)
		if err != nil {
			return protocol.OpsInvokeResult{}, err
		}
		return protocol.OpsInvokeResult{
			Handled:  true,
			Messages: fmt.Sprintf("Google Chat connected to this chat (%s).", st.SpaceID),
		}, nil
	case "off":
		_, err := s.gchat.SetBridgedSession(ctx, sid, false)
		if err != nil {
			return protocol.OpsInvokeResult{}, err
		}
		return protocol.OpsInvokeResult{
			Handled:  true,
			Messages: "Google Chat disconnected from this chat.",
		}, nil
	case "list":
		sessions := s.gchat.listOpenSessions()
		bridged := s.gchat.Status().BridgedSessionID
		var lines []string
		for i, h := range sessions {
			mark := " "
			if h.SessionID == bridged {
				mark = "*"
			}
			lines = append(lines, fmt.Sprintf("%s %d. %s (%s) — %s", mark, i+1, sessionDisplayTitle(h), h.Status.Mode, h.SessionID))
		}
		if len(lines) == 0 {
			return protocol.OpsInvokeResult{Handled: true, Messages: "No open daemon chats."}, nil
		}
		return protocol.OpsInvokeResult{Handled: true, Messages: strings.Join(lines, "\n")}, nil
	case "", "status":
		st := s.gchat.Status()
		if !st.Configured {
			return protocol.OpsInvokeResult{
				Handled:  true,
				Messages: fmt.Sprintf("Google Chat not configured in global settings (missing: %s).", strings.Join(st.MissingFields, ", ")),
			}, nil
		}
		if st.BridgedSessionID == "" {
			return protocol.OpsInvokeResult{
				Handled:  true,
				Messages: fmt.Sprintf("Google Chat configured (%s), not connected to any chat. Run `/google-chat on` to connect.", st.SpaceID),
			}, nil
		}
		return protocol.OpsInvokeResult{
			Handled:  true,
			Messages: fmt.Sprintf("Google Chat: %s — connected to %s (%s).", st.State, st.BridgedTitle, st.BridgedSessionID),
		}, nil
	default:
		return protocol.OpsInvokeResult{Handled: true, Messages: "Usage: /google-chat [on|off|status|list]"}, nil
	}
}
