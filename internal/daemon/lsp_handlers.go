package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/diagnostics"
	"github.com/undeadindustries/sagittarius/internal/storage"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

// editorLSPServer is the language server chosen for an editor languageId.
type editorLSPServer struct {
	Command     string
	Args        []string
	InstallHint string
}

// editorLSPLanguageToRegistry maps LSP languageId values (as editors send
// them) onto diagnostics registry language IDs. The editor and the agent's
// post-write diagnostics deliberately share one server registry so a user
// installs each server once.
var editorLSPLanguageToRegistry = map[string]string{
	"go":              "go",
	"python":          "python",
	"typescript":      "typescript",
	"typescriptreact": "typescript",
	"javascript":      "javascript",
	"javascriptreact": "javascript",
	"rust":            "rust",
	"c":               "c/c++",
	"cpp":             "c/c++",
	"java":            "java",
	"kotlin":          "kotlin",
	"php":             "php",
	"ruby":            "ruby",
	"shellscript":     "bash",
}

// editorLSPServerForLanguage resolves languageID through the diagnostics
// registry. Registry preconditions (for example "has tsconfig.json") are
// ignored on purpose: they gate the agent's background checks, while an
// editor user who opened a file wants language features regardless.
func editorLSPServerForLanguage(languageID string) (editorLSPServer, bool) {
	regID, ok := editorLSPLanguageToRegistry[languageID]
	if !ok {
		return editorLSPServer{}, false
	}
	for _, lang := range diagnostics.Registry() {
		if lang.ID != regID || lang.Server == nil || lang.Server.Command == "" {
			continue
		}
		return editorLSPServer{
			Command:     lang.Server.Command,
			Args:        slices.Clone(lang.Server.Args),
			InstallHint: lang.Server.InstallHint,
		}, true
	}
	return editorLSPServer{}, false
}

func lspUnavailable(reason, server, hint string) protocol.LSPStartResult {
	return protocol.LSPStartResult{Available: false, Reason: reason, Server: server, InstallHint: hint}
}

func (s *Server) registerLSPHandlers(conn *jsonrpc.Conn, connID string) {
	s.registerGuarded(conn, protocol.MethodLSPStart, func(ctx context.Context, raw json.RawMessage) (any, error) {
		return s.handleLSPStart(ctx, conn, connID, raw)
	})
	s.registerGuarded(conn, protocol.MethodLSPSend, func(ctx context.Context, raw json.RawMessage) (any, error) {
		return s.handleLSPSend(ctx, connID, raw)
	})
	s.registerGuarded(conn, protocol.MethodLSPStop, func(ctx context.Context, raw json.RawMessage) (any, error) {
		return s.handleLSPStop(ctx, connID, raw)
	})
}

func (s *Server) handleLSPStart(ctx context.Context, conn *jsonrpc.Conn, connID string, raw json.RawMessage) (any, error) {
	var in protocol.LSPStartParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	ws, prof, isBrain, err := s.resolveTerminalWorkspace(in.Ref)
	if err != nil {
		return nil, err
	}
	if isBrain {
		return s.startBrainLSP(ctx, conn, connID, ws, prof, in)
	}
	server, ok := s.editorLSP.resolveServer(in.LanguageID)
	if !ok {
		return lspUnavailable(protocol.LSPUnavailableNoServer, "", ""), nil
	}

	host, releaseHost, hostDone, err := s.openTerminalHost(ctx, ws, prof)
	if err != nil {
		return nil, err
	}
	// The host lease passes to a newly spawned session; every other return
	// path (unavailable, reuse, error) releases it here.
	handedOff := false
	defer func() {
		if !handedOff && releaseHost != nil {
			releaseHost()
		}
	}()

	enabled, err := s.editorLSPEnabledFor(ws, host)
	if err != nil {
		return nil, err
	}
	if !enabled {
		return lspUnavailable(protocol.LSPUnavailableDisabled, server.Command, ""), nil
	}

	key := editorLSPKey{connID: connID, workspace: ws.Key(), server: server.Command}
	if sess := s.editorLSP.existing(key); sess != nil {
		return protocol.LSPStartResult{Available: true, SessionID: sess.SessionID(), RootURI: sess.filter.RootURI(), Server: sess.server}, nil
	}

	env, err := host.Env(ctx)
	if err != nil {
		return nil, fmt.Errorf("lsp/start: read environment: %w", err)
	}
	if _, err := host.LookPath(env, server.Command); err != nil {
		return lspUnavailable(protocol.LSPUnavailableNotInstalled, server.Command, server.InstallHint), nil
	}
	w, err := tools.NewWorkspace(ws.Root, host)
	if err != nil {
		return nil, &jsonrpc.RPCError{Code: protocol.ErrCodeWorkspaceReq, Message: err.Error()}
	}
	filter := newLSPFilter(w.Root(), ws.Root, tools.HostTargetOS(host) == "windows", w.ResolvePath)
	sess, err := s.editorLSP.Start(ctx, editorLSPSpawn{
		key:      key,
		conn:     conn,
		host:     host,
		env:      env,
		root:     w.Root(),
		command:  server.Command,
		args:     server.Args,
		filter:   filter,
		release:  releaseHost,
		hostDone: hostDone,
	})
	if err != nil {
		return nil, fmt.Errorf("lsp/start %s: %w", server.Command, err)
	}
	if sess.filter == filter {
		handedOff = true
	}
	return protocol.LSPStartResult{Available: true, SessionID: sess.SessionID(), RootURI: sess.filter.RootURI(), Server: sess.server}, nil
}

// editorLSPEnabledFor resolves sagittarius.editorLsp.enabled with project
// overrides for ws. Remote and elevated local sudo -u workspaces read their
// project file through host so permission-restricted roots are accessible.
func (s *Server) editorLSPEnabledFor(ws storage.Workspace, host tools.Host) (bool, error) {
	var (
		docs *config.Documents
		rel  func()
		err  error
	)
	var pfs config.ProjectFS
	if host != nil {
		if _, isLocalDefault := host.(tools.LocalHost); !isLocalDefault || ws.IsRemote() {
			if hfs, ok := host.(config.ProjectFS); ok {
				pfs = hfs
			}
		}
	}
	if pfs != nil {
		docs, rel, err = s.storeReg.OpenDocumentsWithHost(ws.Key(), ws.Root, ws.HostID, pfs)
	} else {
		docs, rel, err = s.storeReg.OpenDocuments(ws.Root)
	}
	if err != nil {
		return false, fmt.Errorf("lsp/start: open settings: %w", err)
	}
	defer rel()
	return config.EditorLSPEnabled(docs.Merged()), nil
}

func (s *Server) handleLSPSend(ctx context.Context, connID string, raw json.RawMessage) (any, error) {
	var in protocol.LSPSendParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	if n := len(in.Message); n > protocol.MaxLSPClientMessageBytes {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: lspMessageTooLarge(n).Error()}
	}
	if sess := s.editorLSP.lookup(in.SessionID, connID); sess != nil {
		if err := sess.Send([]byte(in.Message)); err != nil {
			return nil, err
		}
		return protocol.OKResult{OK: true}, nil
	}
	if b := s.brainLSP.lookup(in.SessionID, connID); b != nil {
		fwd := in
		fwd.SessionID = b.remoteID
		if _, err := b.peer.cli.LSPSend(ctx, fwd); err != nil {
			return nil, mapBrainRemoteLSPErr(b.hostID, err)
		}
		return protocol.OKResult{OK: true}, nil
	}
	return nil, unknownLSPSession(in.SessionID)
}

func (s *Server) handleLSPStop(ctx context.Context, connID string, raw json.RawMessage) (any, error) {
	var in protocol.LSPStopParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	if sess := s.editorLSP.lookup(in.SessionID, connID); sess != nil {
		sess.terminate(protocol.LSPExitStopped, "", true, true)
		return protocol.OKResult{OK: true}, nil
	}
	if b := s.brainLSP.lookup(in.SessionID, connID); b != nil {
		fwd := in
		fwd.SessionID = b.remoteID
		if _, err := b.peer.cli.LSPStop(ctx, fwd); err != nil {
			// The peer will not send lsp_exit for a session it cannot stop,
			// so finish locally and the editor still sees exactly one.
			s.brainLSP.finish(b, protocol.LSPExitStopped, "")
			if client.IsRPCErrorCode(err, protocol.ErrCodeUnknownLSPSession) {
				return protocol.OKResult{OK: true}, nil
			}
			return nil, mapBrainRemoteLSPErr(b.hostID, err)
		}
		return protocol.OKResult{OK: true}, nil
	}
	return nil, unknownLSPSession(in.SessionID)
}

func unknownLSPSession(id string) error {
	return &jsonrpc.RPCError{Code: protocol.ErrCodeUnknownLSPSession, Message: fmt.Sprintf("unknown editor language server session %q", id)}
}
