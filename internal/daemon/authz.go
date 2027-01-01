package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/undeadindustries/sagittarius/internal/agent"
	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/internal/slash"
	"github.com/undeadindustries/sagittarius/internal/storage"
	"github.com/undeadindustries/sagittarius/internal/tlsca"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

type transportKind string

const (
	transportUnix       transportKind = "unix"
	transportTCP        transportKind = "tcp"
	transportStream     transportKind = "stream"
	transportGoogleChat transportKind = "google_chat"
)

// principal identifies the authenticated caller attached to a JSON-RPC
// connection context. Unix and in-process streams belong to the local user and
// receive all capabilities; TCP + mTLS peers carry their enrolled certificate
// name, fingerprint, validity, capabilities, and connection handle for per-RPC
// revocation/expiry enforcement.
type principal struct {
	transport    transportKind
	certName     string
	fingerprint  string
	remoteAddr   string
	caps         []tlsca.Cap
	certCaps     []tlsca.Cap
	certNotAfter time.Time
	conn         *jsonrpc.Conn
}

func localPrincipal(kind transportKind) principal {
	return principal{
		transport: kind,
		certName:  "local",
		caps:      tlsca.AllCaps(),
	}
}

func googleChatPrincipal() principal {
	return principal{
		transport: transportGoogleChat,
		certName:  "google_chat",
		caps:      tlsca.AllCaps(),
	}
}

func (p principal) isLocal() bool {
	return p.transport == transportUnix || p.transport == transportStream || p.transport == transportGoogleChat
}

func (p principal) isGoogleChat() bool {
	return p.transport == transportGoogleChat
}

func (p principal) hasCap(need tlsca.Cap) bool {
	if p.isLocal() {
		return true
	}
	return tlsca.HasCap(p.caps, need)
}

type principalCtxKey struct{}

func withPrincipal(ctx context.Context, p principal) context.Context {
	return context.WithValue(ctx, principalCtxKey{}, p)
}

// principalFrom returns the authenticated principal attached to ctx. If a
// caller invokes ServeStream directly without attaching a principal, it
// defaults to localPrincipal(transportStream) (used by in-process tests and
// pipes); TCP connections always explicitly attach a transportTCP principal.
func principalFrom(ctx context.Context) principal {
	if p, ok := ctx.Value(principalCtxKey{}).(principal); ok && p.transport != "" {
		return p
	}
	return localPrincipal(transportStream)
}

// methodPolicyKind classifies how a daemon JSON-RPC method is authorized over
// the TCP + mTLS listener.
type methodPolicyKind int

const (
	policyDeny methodPolicyKind = iota
	policyCap
	policyLocalOnly
)

type methodPolicy struct {
	kind methodPolicyKind
	cap  tlsca.Cap
}

// promptSafeOps lists read-only or session-local slash operations that a
// prompt-capable TCP certificate may invoke through ops/invoke or a slash
// prompt. Every other slash operation requires CapAdmin because slash commands
// can mutate settings, MCP servers, hooks, or memory.
var promptSafeOps = map[string]bool{
	"diff":     true,
	"compress": true,
	"clear":    true,
	"stats":    true,
}

// daemonMethodPolicies classifies every client-to-daemon JSON-RPC method.
// Any method missing from this map is denied over TCP (fail-closed) with
// ErrCodePermissionDenied. TestEveryProtocolMethodClassified enforces full
// coverage against pkg/protocol/methods.go.
var daemonMethodPolicies = map[string]methodPolicy{
	protocol.MethodInitialize: {kind: policyCap, cap: tlsca.CapRead},

	protocol.MethodDaemonInfo:      {kind: policyCap, cap: tlsca.CapRead},
	protocol.MethodDaemonShutdown:  {kind: policyCap, cap: tlsca.CapAdmin},
	protocol.MethodDaemonTLSReload: {kind: policyLocalOnly},
	protocol.MethodAppCheckUpdate:  {kind: policyCap, cap: tlsca.CapRead},

	protocol.MethodProjectList:     {kind: policyCap, cap: tlsca.CapRead},
	protocol.MethodProjectOpen:     {kind: policyCap, cap: tlsca.CapPrompt},
	protocol.MethodProjectCreate:   {kind: policyCap, cap: tlsca.CapApprove},
	protocol.MethodProjectForget:   {kind: policyCap, cap: tlsca.CapAdmin},
	protocol.MethodProjectSetRunAs: {kind: policyCap, cap: tlsca.CapAdmin},

	protocol.MethodSessionList:     {kind: policyCap, cap: tlsca.CapRead},
	protocol.MethodSessionNew:      {kind: policyCap, cap: tlsca.CapPrompt},
	protocol.MethodSessionResume:   {kind: policyCap, cap: tlsca.CapPrompt},
	protocol.MethodSessionFork:     {kind: policyCap, cap: tlsca.CapPrompt},
	protocol.MethodSessionPromote:  {kind: policyCap, cap: tlsca.CapPrompt},
	protocol.MethodSessionRewind:   {kind: policyCap, cap: tlsca.CapPrompt},
	protocol.MethodSessionAttach:   {kind: policyCap, cap: tlsca.CapRead},
	protocol.MethodSessionDetach:   {kind: policyCap, cap: tlsca.CapRead},
	protocol.MethodSessionClose:    {kind: policyCap, cap: tlsca.CapPrompt},
	protocol.MethodSessionSnapshot: {kind: policyCap, cap: tlsca.CapRead},
	protocol.MethodSessionHistory:  {kind: policyCap, cap: tlsca.CapRead},
	// session/delete is irreversible, so it needs admin even though
	// session/close only needs prompt.
	protocol.MethodSessionDelete:  {kind: policyCap, cap: tlsca.CapAdmin},
	protocol.MethodSessionArchive: {kind: policyCap, cap: tlsca.CapAdmin},

	protocol.MethodSessionPrompt:       {kind: policyCap, cap: tlsca.CapPrompt},
	protocol.MethodSessionCancel:       {kind: policyCap, cap: tlsca.CapPrompt},
	protocol.MethodSessionPause:        {kind: policyCap, cap: tlsca.CapPrompt},
	protocol.MethodSessionResumePaused: {kind: policyCap, cap: tlsca.CapPrompt},

	protocol.MethodInteractionRespond: {kind: policyCap, cap: tlsca.CapPrompt},

	protocol.MethodOpsList:   {kind: policyCap, cap: tlsca.CapRead},
	protocol.MethodOpsInvoke: {kind: policyCap, cap: tlsca.CapAdmin},
	protocol.MethodComplete:  {kind: policyCap, cap: tlsca.CapRead},

	protocol.MethodSettingsSchema: {kind: policyCap, cap: tlsca.CapRead},
	protocol.MethodSettingsGet:    {kind: policyCap, cap: tlsca.CapRead},
	protocol.MethodSettingsSet:    {kind: policyCap, cap: tlsca.CapAdmin},
	protocol.MethodSettingsClear:  {kind: policyCap, cap: tlsca.CapAdmin},

	protocol.MethodSessionYolo:    {kind: policyCap, cap: tlsca.CapApprove},
	protocol.MethodShellInput:     {kind: policyCap, cap: tlsca.CapApprove},
	protocol.MethodSubagentCancel: {kind: policyCap, cap: tlsca.CapPrompt},

	protocol.MethodProvidersList:         {kind: policyCap, cap: tlsca.CapRead},
	protocol.MethodProvidersSwitch:       {kind: policyCap, cap: tlsca.CapAdmin},
	protocol.MethodProvidersSaveCustom:   {kind: policyCap, cap: tlsca.CapAdmin},
	protocol.MethodProvidersRemoveCustom: {kind: policyCap, cap: tlsca.CapAdmin},
	protocol.MethodProvidersSecret:       {kind: policyCap, cap: tlsca.CapAdmin},
	protocol.MethodProvidersSetting:      {kind: policyCap, cap: tlsca.CapAdmin},
	protocol.MethodProvidersDiscover:     {kind: policyCap, cap: tlsca.CapAdmin},
	protocol.MethodProvidersCurate:       {kind: policyCap, cap: tlsca.CapAdmin},
	protocol.MethodProvidersTest:         {kind: policyCap, cap: tlsca.CapAdmin},

	protocol.MethodOnboardingPrepare:  {kind: policyCap, cap: tlsca.CapAdmin},
	protocol.MethodOnboardingComplete: {kind: policyCap, cap: tlsca.CapAdmin},

	protocol.MethodModelsList:     {kind: policyCap, cap: tlsca.CapRead},
	protocol.MethodModelsSelect:   {kind: policyCap, cap: tlsca.CapAdmin},
	protocol.MethodModelsSetting:  {kind: policyCap, cap: tlsca.CapAdmin},
	protocol.MethodReasoningCycle: {kind: policyCap, cap: tlsca.CapAdmin},

	protocol.MethodModesGet: {kind: policyCap, cap: tlsca.CapRead},
	protocol.MethodModesSet: {kind: policyCap, cap: tlsca.CapAdmin},

	protocol.MethodPlanGet:     {kind: policyCap, cap: tlsca.CapRead},
	protocol.MethodPlanSave:    {kind: policyCap, cap: tlsca.CapApprove},
	protocol.MethodPlanRespond: {kind: policyCap, cap: tlsca.CapPrompt},

	protocol.MethodTeamConfigure: {kind: policyCap, cap: tlsca.CapApprove},
	protocol.MethodTeamTakeOver:  {kind: policyCap, cap: tlsca.CapPrompt},

	protocol.MethodGoogleChatStatus: {kind: policyCap, cap: tlsca.CapRead},
	protocol.MethodGoogleChatSet:    {kind: policyCap, cap: tlsca.CapApprove},

	protocol.MethodMCPList:          {kind: policyCap, cap: tlsca.CapRead},
	protocol.MethodMCPSave:          {kind: policyCap, cap: tlsca.CapAdmin},
	protocol.MethodMCPRemove:        {kind: policyCap, cap: tlsca.CapAdmin},
	protocol.MethodMCPToggle:        {kind: policyCap, cap: tlsca.CapAdmin},
	protocol.MethodMCPReload:        {kind: policyCap, cap: tlsca.CapAdmin},
	protocol.MethodMCPOAuthStart:    {kind: policyCap, cap: tlsca.CapAdmin},
	protocol.MethodMCPOAuthWait:     {kind: policyCap, cap: tlsca.CapAdmin},
	protocol.MethodMCPOAuthComplete: {kind: policyCap, cap: tlsca.CapAdmin},
	protocol.MethodMCPOAuthCancel:   {kind: policyCap, cap: tlsca.CapAdmin},
	protocol.MethodMCPOAuthLogout:   {kind: policyCap, cap: tlsca.CapAdmin},

	protocol.MethodToolsList:   {kind: policyCap, cap: tlsca.CapRead},
	protocol.MethodToolsToggle: {kind: policyCap, cap: tlsca.CapAdmin},
	protocol.MethodToolsReload: {kind: policyCap, cap: tlsca.CapAdmin},

	protocol.MethodPromptsList:   {kind: policyCap, cap: tlsca.CapRead},
	protocol.MethodPromptsGet:    {kind: policyCap, cap: tlsca.CapRead},
	protocol.MethodPromptsSelect: {kind: policyCap, cap: tlsca.CapAdmin},
	protocol.MethodPromptsSave:   {kind: policyCap, cap: tlsca.CapAdmin},
	protocol.MethodPromptsDelete: {kind: policyCap, cap: tlsca.CapAdmin},

	protocol.MethodMemoryGet:     {kind: policyCap, cap: tlsca.CapRead},
	protocol.MethodMemoryMutate:  {kind: policyCap, cap: tlsca.CapAdmin},
	protocol.MethodHooksList:     {kind: policyCap, cap: tlsca.CapRead},
	protocol.MethodHooksMutate:   {kind: policyCap, cap: tlsca.CapAdmin},
	protocol.MethodCatalogGet:    {kind: policyCap, cap: tlsca.CapRead},
	protocol.MethodCatalogReload: {kind: policyCap, cap: tlsca.CapAdmin},

	protocol.MethodBgProcList:   {kind: policyCap, cap: tlsca.CapRead},
	protocol.MethodBgProcOutput: {kind: policyCap, cap: tlsca.CapRead},
	protocol.MethodBgProcKill:   {kind: policyCap, cap: tlsca.CapPrompt},

	protocol.MethodRemoteList:             {kind: policyCap, cap: tlsca.CapRead},
	protocol.MethodRemoteSave:             {kind: policyCap, cap: tlsca.CapAdmin},
	protocol.MethodRemoteRemove:           {kind: policyCap, cap: tlsca.CapAdmin},
	protocol.MethodRemoteTest:             {kind: policyCap, cap: tlsca.CapApprove},
	protocol.MethodRemoteProvision:        {kind: policyCap, cap: tlsca.CapAdmin},
	protocol.MethodRemoteBrowse:           {kind: policyCap, cap: tlsca.CapApprove},
	protocol.MethodRemoteDiscoverGCP:      {kind: policyCap, cap: tlsca.CapAdmin},
	protocol.MethodRemoteAcceptSkew:       {kind: policyCap, cap: tlsca.CapApprove},
	protocol.MethodRemoteImportComputeINI: {kind: policyCap, cap: tlsca.CapAdmin},

	protocol.MethodFSList:        {kind: policyCap, cap: tlsca.CapRead},
	protocol.MethodFSStat:        {kind: policyCap, cap: tlsca.CapRead},
	protocol.MethodFSStatBatch:   {kind: policyCap, cap: tlsca.CapRead},
	protocol.MethodFSRead:        {kind: policyCap, cap: tlsca.CapRead},
	protocol.MethodFSIndex:       {kind: policyCap, cap: tlsca.CapRead},
	protocol.MethodFSGitStatus:   {kind: policyCap, cap: tlsca.CapRead},
	protocol.MethodFSGitDiff:     {kind: policyCap, cap: tlsca.CapRead},
	protocol.MethodFSGitBranches: {kind: policyCap, cap: tlsca.CapRead},
	protocol.MethodFSGitCheckout: {kind: policyCap, cap: tlsca.CapApprove},
	protocol.MethodFSTrashList:   {kind: policyCap, cap: tlsca.CapRead},
	protocol.MethodFSWatch:       {kind: policyCap, cap: tlsca.CapRead},
	protocol.MethodFSUnwatch:     {kind: policyCap, cap: tlsca.CapRead},
	protocol.MethodFSCreate:      {kind: policyCap, cap: tlsca.CapApprove},
	protocol.MethodFSWrite:       {kind: policyCap, cap: tlsca.CapApprove},
	protocol.MethodFSWriteBegin:  {kind: policyCap, cap: tlsca.CapApprove},
	protocol.MethodFSWriteChunk:  {kind: policyCap, cap: tlsca.CapApprove},
	protocol.MethodFSWriteCommit: {kind: policyCap, cap: tlsca.CapApprove},
	protocol.MethodFSWriteAbort:  {kind: policyCap, cap: tlsca.CapApprove},
	protocol.MethodFSRename:      {kind: policyCap, cap: tlsca.CapApprove},
	protocol.MethodFSCopy:        {kind: policyCap, cap: tlsca.CapApprove},
	protocol.MethodFSCopyAcross:  {kind: policyCap, cap: tlsca.CapApprove},
	protocol.MethodFSTrash:       {kind: policyCap, cap: tlsca.CapApprove},
	protocol.MethodFSRestore:     {kind: policyCap, cap: tlsca.CapApprove},
	protocol.MethodFSTrashPurge:  {kind: policyCap, cap: tlsca.CapApprove},

	protocol.MethodChangesList:       {kind: policyCap, cap: tlsca.CapRead},
	protocol.MethodChangesDiff:       {kind: policyCap, cap: tlsca.CapRead},
	protocol.MethodChangesReject:     {kind: policyCap, cap: tlsca.CapApprove},
	protocol.MethodChangesRejectTurn: {kind: policyCap, cap: tlsca.CapApprove},
	protocol.MethodChangesAccept:     {kind: policyCap, cap: tlsca.CapPrompt},
	protocol.MethodChangesUndo:       {kind: policyCap, cap: tlsca.CapApprove},

	protocol.MethodTerminalCreate:     {kind: policyCap, cap: tlsca.CapAdmin},
	protocol.MethodTerminalList:       {kind: policyCap, cap: tlsca.CapAdmin},
	protocol.MethodTerminalAttach:     {kind: policyCap, cap: tlsca.CapAdmin},
	protocol.MethodTerminalDetach:     {kind: policyCap, cap: tlsca.CapAdmin},
	protocol.MethodTerminalWrite:      {kind: policyCap, cap: tlsca.CapAdmin},
	protocol.MethodTerminalResize:     {kind: policyCap, cap: tlsca.CapAdmin},
	protocol.MethodTerminalRename:     {kind: policyCap, cap: tlsca.CapAdmin},
	protocol.MethodTerminalAck:        {kind: policyCap, cap: tlsca.CapAdmin},
	protocol.MethodTerminalKill:       {kind: policyCap, cap: tlsca.CapAdmin},
	protocol.MethodTerminalKillClient: {kind: policyCap, cap: tlsca.CapAdmin},

	// Editor language servers run project tooling (build scripts, module
	// loaders) much like an approved agent tool call, so they need the
	// approve capability; lsp/send and lsp/stop are further limited to the
	// owning connection in the handlers.
	protocol.MethodLSPStart: {kind: policyCap, cap: tlsca.CapApprove},
	protocol.MethodLSPSend:  {kind: policyCap, cap: tlsca.CapApprove},
	protocol.MethodLSPStop:  {kind: policyCap, cap: tlsca.CapApprove},
}

// registerGuarded registers method on conn wrapped in authorization middleware.
func (s *Server) registerGuarded(conn *jsonrpc.Conn, method string, h jsonrpc.Handler) {
	conn.Handle(method, s.guard(method, h))
}

func (s *Server) guard(method string, h jsonrpc.Handler) jsonrpc.Handler {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		if err := s.authorize(ctx, method, raw); err != nil {
			return nil, err
		}
		return h(ctx, raw)
	}
}

func (s *Server) authorize(ctx context.Context, method string, raw json.RawMessage) error {
	p := principalFrom(ctx)
	if p.isLocal() {
		return nil
	}

	// Enforce live certificate expiry and registry status on every RPC so an
	// expired or un-reloaded revoked certificate cannot keep executing on an
	// already-open connection.
	if err := s.verifyLiveTCPPrincipal(p, method); err != nil {
		return err
	}

	pol, ok := daemonMethodPolicies[method]
	if !ok {
		s.auditDenied(p, method, "unclassified method")
		return &jsonrpc.RPCError{
			Code:    protocol.ErrCodePermissionDenied,
			Message: fmt.Sprintf("method %q is not permitted over TCP", method),
		}
	}
	if pol.kind == policyLocalOnly || pol.kind == policyDeny {
		s.auditDenied(p, method, "local-only method")
		return &jsonrpc.RPCError{
			Code:    protocol.ErrCodePermissionDenied,
			Message: fmt.Sprintf("method %q is permitted only on the local Unix socket", method),
		}
	}

	needed, err := s.requiredCapsForCall(method, pol.cap, raw)
	if err != nil {
		return err
	}
	for _, need := range needed {
		if !p.hasCap(need) {
			s.auditDenied(p, method, "missing capability "+string(need))
			return &jsonrpc.RPCError{
				Code:    protocol.ErrCodeCapabilityRequired,
				Message: fmt.Sprintf("method %q requires capability %q (client cert %q has %v)", method, need, p.certName, tlsca.CapStrings(p.caps)),
			}
		}
	}
	if slices.Contains(needed, tlsca.CapApprove) || slices.Contains(needed, tlsca.CapAdmin) {
		s.logger.Info("tcp privileged rpc allowed",
			"cert", p.certName,
			"fingerprint", tlsca.ShortFingerprint(p.fingerprint),
			"remote", p.remoteAddr,
			"method", method,
			"requiredCaps", tlsca.CapStrings(needed),
		)
	}
	return nil
}

func (s *Server) verifyLiveTCPPrincipal(p principal, method string) error {
	now := time.Now().UTC()
	if !p.certNotAfter.IsZero() && !now.Before(p.certNotAfter) {
		s.auditDenied(p, method, "client certificate expired")
		if p.conn != nil {
			go func() { _ = p.conn.Close() }()
		}
		return &jsonrpc.RPCError{
			Code:    protocol.ErrCodePermissionDenied,
			Message: "client certificate has expired",
		}
	}

	s.mu.Lock()
	reg := s.tlsReg
	s.mu.Unlock()
	if reg != nil {
		regEntry, err := reg.Lookup(p.fingerprint, now)
		if err != nil {
			s.auditDenied(p, method, "registry rejected: "+err.Error())
			if p.conn != nil {
				go func() { _ = p.conn.Close() }()
			}
			return &jsonrpc.RPCError{
				Code:    protocol.ErrCodePermissionDenied,
				Message: err.Error(),
			}
		}
		if len(p.certCaps) > 0 && !slices.Equal(tlsca.IntersectCaps(p.certCaps, regEntry.Caps), p.caps) {
			s.auditDenied(p, method, "client capabilities changed in registry")
			if p.conn != nil {
				go func() { _ = p.conn.Close() }()
			}
			return &jsonrpc.RPCError{
				Code:    protocol.ErrCodePermissionDenied,
				Message: "client certificate capabilities changed; reconnect required",
			}
		}
	}
	return nil
}

func (s *Server) auditDenied(p principal, method, reason string) {
	s.logger.Warn("tcp rpc denied",
		"cert", p.certName,
		"fingerprint", tlsca.ShortFingerprint(p.fingerprint),
		"remote", p.remoteAddr,
		"method", method,
		"reason", reason,
	)
}

func (s *Server) requiredCapsForCall(method string, base tlsca.Cap, raw json.RawMessage) ([]tlsca.Cap, error) {
	needed := []tlsca.Cap{base}
	require := func(c tlsca.Cap) {
		if c != "" && !slices.Contains(needed, c) {
			needed = append(needed, c)
		}
	}

	switch method {
	case protocol.MethodSessionNew:
		var in protocol.SessionNewParams
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
			}
		}
		if in.Yolo || isElevatedApproval(in.Approval) || isRemoteWorkspaceRef(in.HostID, in.Root) {
			require(tlsca.CapApprove)
		}

	case protocol.MethodSessionResume:
		var in protocol.SessionResumeParams
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
			}
		}
		if in.Yolo || isElevatedApproval(in.Approval) || isRemoteWorkspaceRef(in.HostID, in.Root) {
			require(tlsca.CapApprove)
		}
		if s.resumeTargetsElevatedOrRemoteSession(in) {
			require(tlsca.CapApprove)
		}

	case protocol.MethodSessionFork:
		var in protocol.SessionForkParams
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
			}
		}
		if pid := strings.TrimSpace(in.ParentSessionID); pid != "" {
			if s.lookupProxiedSession(pid) != nil {
				require(tlsca.CapApprove)
			} else {
				s.mu.Lock()
				parent := s.sessions[pid]
				s.mu.Unlock()
				if parent != nil && (parent.isRemoteWorkspace() || parent.isElevatedApproval()) {
					require(tlsca.CapApprove)
				}
			}
		}

	case protocol.MethodSessionRewind:
		var in protocol.SessionRewindParams
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
			}
		}
		if sid := strings.TrimSpace(in.SessionID); sid != "" {
			if s.lookupProxiedSession(sid) != nil {
				require(tlsca.CapApprove)
			} else {
				s.mu.Lock()
				ms := s.sessions[sid]
				s.mu.Unlock()
				if ms != nil && (ms.isRemoteWorkspace() || ms.isElevatedApproval()) {
					require(tlsca.CapApprove)
				}
			}
		}

	case protocol.MethodTeamTakeOver:
		var in protocol.TeamTakeOverParams
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
			}
		}
		if strings.TrimSpace(in.UnlockRoot) != "" || isRemoteWorkspaceRef(in.HostID, in.UnlockRoot) {
			require(tlsca.CapApprove)
		}
		if sid := strings.TrimSpace(in.SessionID); sid != "" {
			if s.lookupProxiedSession(sid) != nil {
				require(tlsca.CapApprove)
			} else {
				s.mu.Lock()
				ms := s.sessions[sid]
				s.mu.Unlock()
				if ms != nil && (ms.isRemoteWorkspace() || ms.isElevatedApproval()) {
					require(tlsca.CapApprove)
				}
			}
		}

	case protocol.MethodSessionList:
		var in protocol.SessionListParams
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
			}
		}
		if isRemoteWorkspaceRef(in.HostID, in.Root) {
			require(tlsca.CapApprove)
		}

	case protocol.MethodProjectOpen:
		var in protocol.ProjectOpenParams
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
			}
		}
		if isRemoteWorkspaceRef(in.HostID, in.Root) {
			require(tlsca.CapApprove)
		}

	case protocol.MethodProjectForget:
		var in protocol.ProjectForgetParams
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
			}
		}
		if isRemoteWorkspaceRef(in.HostID, in.Root) {
			require(tlsca.CapApprove)
		}

	case protocol.MethodProjectSetRunAs:
		var in protocol.ProjectSetRunAsParams
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
			}
		}
		if isRemoteWorkspaceRef(in.HostID, in.Root) {
			require(tlsca.CapApprove)
		}

	case protocol.MethodSessionDelete:
		var in protocol.SessionDeleteParams
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
			}
		}
		if isRemoteWorkspaceRef(in.HostID, in.Root) {
			require(tlsca.CapApprove)
		}

	case protocol.MethodSessionArchive:
		var in protocol.SessionArchiveParams
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
			}
		}
		if isRemoteWorkspaceRef(in.HostID, in.Root) {
			require(tlsca.CapApprove)
		}

	case protocol.MethodSettingsGet:
		var in protocol.SettingsGetParams
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
			}
		}
		if isRemoteWorkspaceRef(in.HostID, in.Root) {
			require(tlsca.CapApprove)
		}

	case protocol.MethodSettingsSet:
		var in protocol.SettingsSetParams
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
			}
		}
		if isRemoteWorkspaceRef(in.HostID, in.Root) {
			require(tlsca.CapApprove)
		}

	case protocol.MethodSettingsClear:
		var in protocol.SettingsClearParams
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
			}
		}
		if isRemoteWorkspaceRef(in.HostID, in.Root) {
			require(tlsca.CapApprove)
		}

	case protocol.MethodFSList, protocol.MethodFSStat, protocol.MethodFSStatBatch,
		protocol.MethodFSRead, protocol.MethodFSIndex, protocol.MethodFSGitStatus,
		protocol.MethodFSGitDiff, protocol.MethodFSGitBranches, protocol.MethodFSTrashList,
		protocol.MethodFSWatch, protocol.MethodFSUnwatch:
		var probe struct {
			Ref protocol.FSRef `json:"ref"`
		}
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &probe); err != nil {
				return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
			}
		}
		if isRemoteWorkspaceRef(probe.Ref.HostID, probe.Ref.Root) {
			require(tlsca.CapApprove)
		}

	case protocol.MethodSessionPrompt:
		var in protocol.PromptParams
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
			}
		}
		prompt, err := decodePromptBlocksNoStage(in.Content)
		if err != nil {
			return nil, err
		}
		// Prevent CapPrompt certs from executing raw host shell commands
		// (`!cmd` / `/run cmd`) or admin slash commands (`/hooks`, `/mcp`, etc.)
		// through session/prompt.
		if slash.IsBangInput(prompt.Text) {
			require(tlsca.CapAdmin)
		} else if slash.IsSlashInput(prompt.Text) {
			if isApproveOp(nil, prompt.Text, "") {
				require(tlsca.CapApprove)
			} else if !isPromptSafeOp(nil, prompt.Text, "") {
				require(tlsca.CapAdmin)
			}
		}

	case protocol.MethodInteractionRespond:
		var in protocol.InteractionRespondParams
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
			}
		}
		// Only a verified local non-remote InteractionAsk may be answered with
		// CapPrompt. Confirmations, remote workspaces, proxied brain-remote
		// interactions, and unknown IDs fail closed to CapApprove.
		if kind, ok := s.lookupLocalInteractionKind(in.SessionID, in.InteractionID); ok && kind == protocol.InteractionAsk {
			require(tlsca.CapPrompt)
		} else {
			require(tlsca.CapApprove)
		}

	case protocol.MethodOpsInvoke:
		var in protocol.OpsInvokeParams
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
			}
		}
		if isApproveOp(in.Path, in.Op, in.Args) {
			needed = []tlsca.Cap{tlsca.CapApprove}
		} else if isPromptSafeOp(in.Path, in.Op, in.Args) {
			needed = []tlsca.Cap{tlsca.CapPrompt}
		} else {
			needed = []tlsca.Cap{tlsca.CapAdmin}
		}

	case protocol.MethodTerminalCreate,
		protocol.MethodTerminalList,
		protocol.MethodTerminalAttach,
		protocol.MethodTerminalDetach,
		protocol.MethodTerminalWrite,
		protocol.MethodTerminalResize,
		protocol.MethodTerminalRename,
		protocol.MethodTerminalAck,
		protocol.MethodTerminalKill:
		var probe struct {
			Ref protocol.FSRef `json:"ref"`
		}
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &probe); err != nil {
				return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
			}
		}
		if isRemoteWorkspaceRef(probe.Ref.HostID, probe.Ref.Root) {
			require(tlsca.CapApprove)
		}
	}

	// Any session-targeted RPC targeting a remote/brain-remote session or a
	// live elevated-approval (yolo/autoEdit) session also requires CapApprove,
	// preserving CapAdmin orthogonality when both apply.
	if floor := s.sessionTargetCapFloor(method, raw); floor != "" {
		require(floor)
	}
	return needed, nil
}

// isRemoteWorkspaceRef matches resolveWorkspaceArg 1:1: any non-empty hostId
// OR an ssh:// workspace URI targets a remote host.
func isRemoteWorkspaceRef(hostID, rootOrPath string) bool {
	return strings.TrimSpace(hostID) != "" || storage.IsRemoteWorkspaceKey(strings.TrimSpace(rootOrPath))
}

func isElevatedApproval(raw string) bool {
	v := strings.ToLower(strings.TrimSpace(raw))
	return v != "" && v != "default"
}

func isPromptSafeOp(path []string, rawOp, rawArgs string) bool {
	parts := parseOpParts(path, rawOp)
	if extra := strings.Fields(strings.TrimSpace(rawArgs)); len(extra) > 0 && len(parts) == 1 {
		combined := make([]string, 0, len(parts)+len(extra))
		combined = append(combined, parts...)
		combined = append(combined, extra...)
		parts = combined
	}
	if len(parts) == 0 {
		return false
	}
	head := strings.ToLower(strings.TrimSpace(parts[0]))
	if len(parts) == 1 {
		return promptSafeOps[head]
	}
	sub := strings.ToLower(strings.TrimSpace(parts[1]))
	if (head == "team" || head == "goal") && (sub == "pause" || sub == "resume" || sub == "status") {
		return true
	}
	return false
}

// isApproveOp reports whether the invoked slash operation mutates workspace
// files on disk (/undo) or Team Lead project grants/members (/team grant|revoke|attach|release|plan-gate|create-members),
// requiring CapApprove rather than CapPrompt or CapAdmin-only.
func isApproveOp(path []string, rawOp, rawArgs string) bool {
	parts := parseOpParts(path, rawOp)
	if extra := strings.Fields(strings.TrimSpace(rawArgs)); len(extra) > 0 && len(parts) > 0 {
		combined := make([]string, 0, len(parts)+len(extra))
		combined = append(combined, parts...)
		combined = append(combined, extra...)
		parts = combined
	}
	if len(parts) == 0 {
		return false
	}
	head := strings.ToLower(strings.TrimSpace(parts[0]))
	if head == "undo" {
		return true
	}
	if head == "team" && len(parts) >= 2 {
		switch strings.ToLower(strings.TrimSpace(parts[1])) {
		case "grant", "revoke", "attach", "release", "plan-gate", "create-members":
			return true
		}
	}
	return false
}

func parseOpParts(path []string, rawOp string) []string {
	if len(path) > 0 {
		return path
	}
	if strings.TrimSpace(rawOp) == "" {
		return nil
	}
	trimmed := strings.TrimPrefix(strings.TrimSpace(rawOp), "/")
	return strings.Fields(trimmed)
}

func (s *Server) sessionTargetCapFloor(method string, raw json.RawMessage) tlsca.Cap {
	if len(raw) == 0 {
		return ""
	}
	var probe struct {
		SessionID string `json:"sessionId"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		return ""
	}
	sid := strings.TrimSpace(probe.SessionID)
	if sid == "" {
		return ""
	}

	// Any interaction with a proxied brain-remote session requires CapApprove.
	if s.lookupProxiedSession(sid) != nil {
		return tlsca.CapApprove
	}

	s.mu.Lock()
	ms := s.sessions[sid]
	s.mu.Unlock()
	if ms == nil {
		return ""
	}
	if ms.isRemoteWorkspace() {
		return tlsca.CapApprove
	}
	if ms.isElevatedApproval() && isMutatingSessionMethod(method) {
		return tlsca.CapApprove
	}
	return ""
}

func (s *Server) resumeTargetsElevatedOrRemoteSession(in protocol.SessionResumeParams) bool {
	ref := strings.TrimSpace(in.Ref)
	if ref != "" && ref != session.ResumeLatest {
		if s.lookupProxiedSession(ref) != nil {
			return true
		}
		s.mu.Lock()
		ms := s.sessions[ref]
		s.mu.Unlock()
		if ms != nil && (ms.isRemoteWorkspace() || ms.isElevatedApproval()) {
			return true
		}
		return false
	}
	// Resuming "latest" on a local root may attach to an already-live yolo session.
	if root := strings.TrimSpace(in.Root); root != "" && !storage.IsRemoteWorkspaceKey(root) {
		if canon, err := canonicalProjectRoot(root, "root"); err == nil {
			s.mu.Lock()
			ms := s.latestLiveSessionLocked(canon)
			s.mu.Unlock()
			if ms != nil && (ms.isRemoteWorkspace() || ms.isElevatedApproval()) {
				return true
			}
		}
	}
	return false
}

func isMutatingSessionMethod(method string) bool {
	switch method {
	case protocol.MethodSessionPrompt,
		protocol.MethodSessionCancel,
		protocol.MethodSessionPause,
		protocol.MethodSessionResumePaused,
		protocol.MethodSessionClose,
		protocol.MethodSessionResume,
		protocol.MethodSessionPromote,
		protocol.MethodOpsInvoke,
		protocol.MethodShellInput,
		protocol.MethodBgProcKill,
		protocol.MethodSubagentCancel,
		protocol.MethodChangesReject,
		protocol.MethodChangesRejectTurn,
		protocol.MethodChangesAccept,
		protocol.MethodChangesUndo:
		return true
	default:
		return false
	}
}

func (ms *managedSession) isRemoteWorkspace() bool {
	if ms == nil {
		return false
	}
	if ms.eng != nil && ms.eng.Workspace.IsRemote() {
		return true
	}
	return false
}

func (ms *managedSession) isElevatedApproval() bool {
	if ms == nil {
		return false
	}
	if ms.eng != nil && ms.eng.Runner != nil && ms.eng.Runner.ApprovalMode() != agent.ApprovalDefault {
		return true
	}
	return ms.testElevatedApproval
}

func (s *Server) lookupLocalInteractionKind(sessionID, interactionID string) (string, bool) {
	interactionID = strings.TrimSpace(interactionID)
	if interactionID == "" {
		return "", false
	}
	if sid := strings.TrimSpace(sessionID); sid != "" {
		s.mu.Lock()
		ms := s.sessions[sid]
		s.mu.Unlock()
		if ms == nil || ms.isRemoteWorkspace() {
			return "", false
		}
		return ms.PendingInteractionKind(interactionID)
	}

	s.mu.Lock()
	list := make([]*managedSession, 0, len(s.sessions))
	for _, ms := range s.sessions {
		if !ms.isRemoteWorkspace() {
			list = append(list, ms)
		}
	}
	s.mu.Unlock()

	for _, ms := range list {
		if kind, ok := ms.PendingInteractionKind(interactionID); ok {
			return kind, true
		}
	}
	return "", false
}

// rewriteInteractionClientID replaces clientId in a JSON-RPC interaction/respond
// payload with certName when forwarding over TCP so remote daemons record the
// authenticated certificate identity rather than a client-supplied string.
func rewriteInteractionClientID(raw json.RawMessage, certName string) json.RawMessage {
	if len(raw) == 0 || strings.TrimSpace(certName) == "" {
		return raw
	}
	var in protocol.InteractionRespondParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return raw
	}
	in.ClientID = certName
	encoded, err := json.Marshal(in)
	if err != nil {
		return raw
	}
	return encoded
}
