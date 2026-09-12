package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"

	"github.com/undeadindustries/sagittarius/internal/agent"
	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/credentials"
	"github.com/undeadindustries/sagittarius/internal/host"
	"github.com/undeadindustries/sagittarius/internal/modes"
	"github.com/undeadindustries/sagittarius/internal/protocol"
	"github.com/undeadindustries/sagittarius/internal/protocol/jsonrpc"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/ui"
	"github.com/undeadindustries/sagittarius/internal/ui/hub"
	rpcui "github.com/undeadindustries/sagittarius/internal/ui/rpc"
	"github.com/undeadindustries/sagittarius/internal/version"
)

// Options configures Serve.
type Options struct {
	Root          string
	Yolo          bool
	Resume        string
	Mode          string
	AllowAnyPath  bool
	AllowOverlays bool
	ListenAttach  bool
}

// Serve runs the session protocol on rw until the peer closes or ctx ends.
func Serve(ctx context.Context, rw io.ReadWriteCloser, opts Options) error {
	conn := jsonrpc.New(rw)
	s := &srv{
		conn: conn,
		opts: opts,
	}
	s.register()

	serveCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	defer cancel()
	defer s.closeSession()

	err := conn.Serve(serveCtx)
	if errors.Is(err, io.EOF) || errors.Is(err, context.Canceled) {
		if s.turnCancel != nil {
			s.turnCancel()
		}
		return nil
	}
	return err
}

type srv struct {
	conn   *jsonrpc.Conn
	opts   Options
	cancel context.CancelFunc

	mu         sync.Mutex
	ready      bool
	hostSess   *host.Session
	app        *agent.App
	hub        *hub.Hub
	rpcUI      *rpcui.UI
	turnCancel context.CancelFunc
	hubCancel  context.CancelFunc
	attachLn   net.Listener
}

func (s *srv) register() {
	s.conn.Handle(protocol.MethodInitialize, s.handleInitialize)
	s.conn.Handle(protocol.MethodSessionNew, s.handleSessionNew)
	s.conn.Handle(protocol.MethodSessionResume, s.handleSessionResume)
	s.conn.Handle(protocol.MethodSessionList, s.handleSessionList)
	s.conn.Handle(protocol.MethodSessionPrompt, s.handlePrompt)
	s.conn.Handle(protocol.MethodSessionCancel, s.handleCancel)
	s.conn.Handle(protocol.MethodSessionSetMode, s.handleSetMode)
	s.conn.Handle(protocol.MethodSessionComplete, s.handleComplete)
	s.conn.Handle(protocol.MethodWorkspaceList, s.handleWorkspaceList)
	s.conn.Handle(protocol.MethodWorkspaceOpen, s.handleWorkspaceOpen)
	s.conn.Handle(protocol.MethodWorkspaceCreate, s.handleWorkspaceCreate)
	s.conn.Handle(protocol.MethodFSListDir, s.handleFSListDir)
	s.conn.Handle(protocol.MethodSettingsList, s.handleSettingsList)
	s.conn.Handle(protocol.MethodSettingsSet, s.handleSettingsSet)
	s.conn.Handle(protocol.MethodSettingsClear, s.handleSettingsClear)
	s.conn.Handle(protocol.MethodProvidersList, s.handleProvidersList)
	s.conn.Handle(protocol.MethodModelsList, s.handleModelsList)
	s.conn.Handle(protocol.MethodMCPList, s.handleMCPList)
	s.conn.Handle(protocol.MethodToolsList, s.handleToolsList)
	s.conn.Handle(protocol.MethodToolsSet, s.handleToolsSet)
}

func (s *srv) handleInitialize(ctx context.Context, params json.RawMessage) (any, error) {
	var in protocol.InitializeParams
	if len(params) > 0 {
		if err := json.Unmarshal(params, &in); err != nil {
			return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
		}
	}
	if in.ProtocolVersion != 0 && in.ProtocolVersion != protocol.ProtocolVersion {
		return nil, &jsonrpc.RPCError{
			Code:    protocol.ErrCodeVersionMismatch,
			Message: fmt.Sprintf("protocol version mismatch: client %d, server %d. Update with sagittarius --self-update", in.ProtocolVersion, protocol.ProtocolVersion),
		}
	}
	s.mu.Lock()
	s.ready = true
	s.mu.Unlock()

	caps := protocol.Capabilities{
		Prompt:    protocol.PromptCapabilities{Image: true, EmbeddedContext: true},
		Session:   protocol.SessionCapabilities{Resume: true, List: true, Complete: true},
		Workspace: protocol.WorkspaceCapabilities{List: true, Open: true, Create: true},
		Overlays:  s.opts.AllowOverlays,
	}
	return protocol.InitializeResult{
		ProtocolVersion:   protocol.ProtocolVersion,
		ServerInfo:        protocol.ImplementationInfo{Name: "sagittarius", Version: version.String()},
		Capabilities:      caps,
		CredentialBackend: credentials.DescribeStorage(ctx),
		SelfUpdateHint:    "sagittarius --self-update",
	}, nil
}

func (s *srv) handleSessionNew(ctx context.Context, params json.RawMessage) (any, error) {
	var in protocol.SessionNewParams
	if len(params) > 0 {
		_ = json.Unmarshal(params, &in)
	}
	root := strings.TrimSpace(in.Root)
	if root == "" {
		root = s.opts.Root
	}
	if root == "" {
		return nil, &jsonrpc.RPCError{Code: protocol.ErrCodeWorkspaceRequired, Message: "workspace root is required"}
	}
	yolo := s.opts.Yolo || in.Yolo
	mode := strings.TrimSpace(in.Mode)
	if mode == "" {
		mode = s.opts.Mode
	}
	return s.openSession(ctx, host.Options{
		Root:         root,
		Interactive:  true,
		ApprovalMode: approval(yolo),
		ModeOverride: parseMode(mode),
		Resume:       s.opts.Resume,
	})
}

func (s *srv) handleSessionResume(ctx context.Context, params json.RawMessage) (any, error) {
	var in protocol.SessionResumeParams
	if err := json.Unmarshal(params, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	root := strings.TrimSpace(in.Root)
	if root == "" {
		root = s.opts.Root
	}
	if root == "" {
		return nil, &jsonrpc.RPCError{Code: protocol.ErrCodeWorkspaceRequired, Message: "workspace root is required"}
	}
	return s.openSession(ctx, host.Options{
		Root:         root,
		Interactive:  true,
		ApprovalMode: approval(s.opts.Yolo),
		Resume:       in.SessionID,
	})
}

func (s *srv) handleSessionList(_ context.Context, params json.RawMessage) (any, error) {
	root := s.opts.Root
	var in struct {
		Root string `json:"root"`
	}
	if len(params) > 0 {
		_ = json.Unmarshal(params, &in)
		if in.Root != "" {
			root = in.Root
		}
	}
	refs, err := host.ListSessionRefs(root)
	if err != nil {
		return nil, err
	}
	return protocol.SessionListResult{Sessions: refs}, nil
}

func (s *srv) handlePrompt(ctx context.Context, params json.RawMessage) (any, error) {
	var in protocol.PromptParams
	if err := json.Unmarshal(params, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	s.mu.Lock()
	uiRPC := s.rpcUI
	if uiRPC == nil {
		s.mu.Unlock()
		return nil, &jsonrpc.RPCError{Code: protocol.ErrCodeWorkspaceRequired, Message: "open a session first"}
	}
	if s.turnCancel != nil {
		s.mu.Unlock()
		return nil, &jsonrpc.RPCError{Code: protocol.ErrCodeTurnInProgress, Message: "a turn is already in progress"}
	}
	turnCtx, cancel := context.WithCancel(ctx)
	s.turnCancel = cancel
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.turnCancel = nil
		s.mu.Unlock()
		cancel()
	}()

	p, err := s.promptFromBlocks(in.Prompt)
	if err != nil {
		return nil, err
	}
	if err := uiRPC.SubmitPrompt(turnCtx, p); err != nil {
		return nil, err
	}
	return map[string]string{"stopReason": "end_turn"}, nil
}

func (s *srv) handleCancel(_ context.Context, _ json.RawMessage) (any, error) {
	s.mu.Lock()
	cancel := s.turnCancel
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return map[string]bool{"ok": true}, nil
}

func (s *srv) handleSetMode(ctx context.Context, params json.RawMessage) (any, error) {
	var in protocol.SetModeParams
	if err := json.Unmarshal(params, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	s.mu.Lock()
	app := s.app
	uiRPC := s.rpcUI
	s.mu.Unlock()
	if app == nil {
		return nil, &jsonrpc.RPCError{Code: protocol.ErrCodeWorkspaceRequired, Message: "open a session first"}
	}
	ch, err := app.SetModeByName(ctx, in.Mode)
	if err != nil {
		return nil, err
	}
	if uiRPC != nil {
		for ev := range ch {
			_ = uiRPC.RenderStream(ev)
		}
	} else {
		for range ch {
		}
	}
	return map[string]string{"mode": in.Mode}, nil
}

func (s *srv) handleComplete(_ context.Context, params json.RawMessage) (any, error) {
	var in protocol.CompleteParams
	if err := json.Unmarshal(params, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	s.mu.Lock()
	app := s.app
	s.mu.Unlock()
	if app == nil {
		return protocol.CompleteResult{}, nil
	}
	comps := app.Complete(in.Input)
	if in.Cursor > 0 {
		if mc, ok := any(app).(ui.MentionCompleter); ok {
			comps = mc.CompleteMention(in.Input, in.Cursor)
		}
	}
	items := make([]protocol.CompleteItem, 0, len(comps.Items))
	for _, it := range comps.Items {
		items = append(items, protocol.CompleteItem{
			Label: it.Label, Description: it.Description, Insert: it.Insert, AppendSpace: it.AppendSpace,
		})
	}
	return protocol.CompleteResult{Items: items, ReplaceFrom: comps.ReplaceFrom}, nil
}

func (s *srv) openSession(ctx context.Context, opts host.Options) (*protocol.SessionHandle, error) {
	s.mu.Lock()
	s.closeSessionLocked()
	s.mu.Unlock()

	hs, err := host.Open(ctx, opts)
	if err != nil {
		return nil, err
	}
	endpoint, _ := provider.ResolveEndpointConfig(hs.Docs.Merged())
	app := agent.NewApp(agent.AppConfig{
		Runner:         hs.Runner,
		Runtime:        hs.Runtime,
		ProviderLabel:  config.ProviderDisplayID(endpoint.ProviderID),
		Model:          hs.Runner.Model(),
		Loader:         hs.Docs.Loader(),
		Settings:       hs.Docs.Global,
		Documents:      hs.Docs,
		SessionID:      hs.SessionID,
		BaseProviderID: hs.BaseProviderID,
	})
	rpcUI := rpcui.NewWithOverlays(s.conn, hs.SessionID, 0, s.opts.AllowOverlays)
	h := hub.New(hub.Child{UI: rpcUI, Attribution: "(via GUI) "})
	h.SetApp(app)
	rpcUI.Bind(h.AppFor(rpcUI))
	hubCtx, hubCancel := context.WithCancel(ctx)
	go func() { _ = h.Run(hubCtx, app) }()

	s.mu.Lock()
	s.hostSess = hs
	s.app = app
	s.hub = h
	s.hubCancel = hubCancel
	s.rpcUI = rpcUI
	s.opts.Root = hs.Root
	s.mu.Unlock()

	if s.opts.ListenAttach {
		s.startAttachListener(ctx, hs.Root, hs.SessionID)
	}

	return &protocol.SessionHandle{
		SessionID: hs.SessionID,
		Root:      hs.Root,
		Mode:      hs.Runner.InteractionMode().String(),
		Model:     hs.Runner.Model(),
		Provider:  config.ProviderDisplayID(endpoint.ProviderID),
	}, nil
}

func (s *srv) closeSession() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closeSessionLocked()
}

func (s *srv) closeSessionLocked() {
	if s.turnCancel != nil {
		s.turnCancel()
		s.turnCancel = nil
	}
	if s.attachLn != nil {
		_ = s.attachLn.Close()
		s.attachLn = nil
	}
	if s.hubCancel != nil {
		s.hubCancel()
		s.hubCancel = nil
	}
	if s.hub != nil {
		s.hub.Close()
		s.hub = nil
	}
	if s.hostSess != nil {
		_ = s.hostSess.Close()
		s.hostSess = nil
	}
	s.app = nil
	s.rpcUI = nil
}

func approval(yolo bool) agent.ApprovalMode {
	if yolo {
		return agent.ApprovalYolo
	}
	return agent.ApprovalDefault
}

func parseMode(raw string) *modes.Mode {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	m, err := modes.ParseMode(raw)
	if err != nil {
		return nil
	}
	return &m
}

func (s *srv) imageByteCap() int {
	s.mu.Lock()
	hs := s.hostSess
	s.mu.Unlock()
	if hs != nil && hs.Docs != nil {
		return config.MaxImageBytes(hs.Docs.Merged(), nil)
	}
	return config.MaxImageBytes(nil, nil)
}

func (s *srv) promptFromBlocks(blocks []protocol.ContentBlock) (ui.Prompt, error) {
	max := s.imageByteCap()
	var p ui.Prompt
	for _, b := range blocks {
		switch b.Type {
		case protocol.ContentText, "":
			if p.Text != "" && b.Text != "" {
				p.Text += "\n"
			}
			p.Text += b.Text
		case protocol.ContentImage:
			data, err := decodeImage(b, max)
			if err != nil {
				return p, err
			}
			p.Images = append(p.Images, ui.Image{MIMEType: b.MIMEType, Data: data})
		case protocol.ContentResource:
			if p.Text != "" && b.Text != "" {
				p.Text += "\n"
			}
			p.Text += b.Text
		}
	}
	return p, nil
}
