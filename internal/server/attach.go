package server

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"os"

	"github.com/undeadindustries/sagittarius/internal/host"
	"github.com/undeadindustries/sagittarius/internal/protocol"
	"github.com/undeadindustries/sagittarius/internal/protocol/jsonrpc"
	rpcui "github.com/undeadindustries/sagittarius/internal/ui/rpc"
)

func (s *srv) startAttachListener(ctx context.Context, root, sessionID string) {
	path, err := host.SocketPath(root, sessionID)
	if err != nil {
		slog.Warn("attach socket disabled", "error", err)
		return
	}
	ln, err := host.ListenSocket(path)
	if err != nil {
		slog.Warn("attach listen failed", "path", path, "error", err)
		return
	}
	s.mu.Lock()
	s.attachLn = ln
	s.mu.Unlock()
	go func() {
		<-ctx.Done()
		_ = ln.Close()
		_ = os.Remove(path)
	}()
	go s.acceptAttach(ctx, ln, sessionID)
}

func (s *srv) acceptAttach(ctx context.Context, ln net.Listener, sessionID string) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go s.serveAttach(ctx, conn, sessionID)
	}
}

func (s *srv) serveAttach(ctx context.Context, conn net.Conn, sessionID string) {
	defer func() { _ = conn.Close() }()
	s.mu.Lock()
	h := s.hub
	app := s.app
	s.mu.Unlock()
	if h == nil || app == nil {
		return
	}
	peer := jsonrpc.New(conn)
	ui := rpcui.New(peer, sessionID, 0)
	h.AddChild(ui, "(via GUI) ")
	ui.Bind(h.AppFor(ui))
	go func() { _ = ui.Run(ctx, h.AppFor(ui)) }()

	as := &attachPeer{parent: s, conn: peer, rpcUI: ui}
	as.register()
	_ = peer.Serve(ctx)
}

type attachPeer struct {
	parent *srv
	conn   *jsonrpc.Conn
	rpcUI  *rpcui.UI
}

func (a *attachPeer) register() {
	a.conn.Handle(protocol.MethodInitialize, a.parent.handleInitialize)
	a.conn.Handle(protocol.MethodSessionNew, a.parent.handleSessionNew)
	a.conn.Handle(protocol.MethodSessionResume, a.parent.handleSessionResume)
	a.conn.Handle(protocol.MethodSessionList, a.parent.handleSessionList)
	a.conn.Handle(protocol.MethodSessionPrompt, a.handlePrompt)
	a.conn.Handle(protocol.MethodSessionCancel, a.parent.handleCancel)
	a.conn.Handle(protocol.MethodSessionSetMode, a.parent.handleSetMode)
	a.conn.Handle(protocol.MethodSessionComplete, a.parent.handleComplete)
	a.conn.Handle(protocol.MethodWorkspaceList, a.parent.handleWorkspaceList)
	a.conn.Handle(protocol.MethodWorkspaceOpen, a.parent.handleWorkspaceOpen)
	a.conn.Handle(protocol.MethodWorkspaceCreate, a.parent.handleWorkspaceCreate)
	a.conn.Handle(protocol.MethodFSListDir, a.parent.handleFSListDir)
	a.conn.Handle(protocol.MethodSettingsList, a.parent.handleSettingsList)
	a.conn.Handle(protocol.MethodSettingsSet, a.parent.handleSettingsSet)
	a.conn.Handle(protocol.MethodSettingsClear, a.parent.handleSettingsClear)
	a.conn.Handle(protocol.MethodProvidersList, a.parent.handleProvidersList)
	a.conn.Handle(protocol.MethodModelsList, a.parent.handleModelsList)
	a.conn.Handle(protocol.MethodMCPList, a.parent.handleMCPList)
	a.conn.Handle(protocol.MethodToolsList, a.parent.handleToolsList)
	a.conn.Handle(protocol.MethodToolsSet, a.parent.handleToolsSet)
}

func (a *attachPeer) handlePrompt(ctx context.Context, params json.RawMessage) (any, error) {
	saved := a.parent.rpcUI
	a.parent.mu.Lock()
	a.parent.rpcUI = a.rpcUI
	a.parent.mu.Unlock()
	defer func() {
		a.parent.mu.Lock()
		a.parent.rpcUI = saved
		a.parent.mu.Unlock()
	}()
	return a.parent.handlePrompt(ctx, params)
}
