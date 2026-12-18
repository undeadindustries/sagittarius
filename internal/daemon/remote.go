package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/undeadindustries/sagittarius/internal/config"
	creds "github.com/undeadindustries/sagittarius/internal/credentials"
	"github.com/undeadindustries/sagittarius/internal/remote"
	"github.com/undeadindustries/sagittarius/internal/storage"
	"github.com/undeadindustries/sagittarius/internal/version"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

func init() {
	remote.RegisterGCPAccountCredentialResolver(creds.ResolveGCPAccountCredentials)
}

func (s *Server) registerRemoteHandlers(conn *jsonrpc.Conn) {
	s.registerGuarded(conn, protocol.MethodRemoteList, s.handleRemoteList)
	s.registerGuarded(conn, protocol.MethodRemoteSave, s.handleRemoteSave)
	s.registerGuarded(conn, protocol.MethodRemoteRemove, s.handleRemoteRemove)
	s.registerGuarded(conn, protocol.MethodRemoteTest, s.handleRemoteTest)
	s.registerGuarded(conn, protocol.MethodRemoteProvision, s.handleRemoteProvision)
	s.registerGuarded(conn, protocol.MethodRemoteBrowse, s.handleRemoteBrowse)
	s.registerGuarded(conn, protocol.MethodRemoteDiscoverGCP, s.handleRemoteDiscoverGCP)
	s.registerGuarded(conn, protocol.MethodRemoteAcceptSkew, s.handleRemoteAcceptSkew)
	s.registerGuarded(conn, protocol.MethodRemoteImportComputeINI, s.handleRemoteImportComputeINI)
}

func (s *Server) onRemoteStateChange(ev remote.StateEvent) {
	s.mu.Lock()
	var matched []*managedSession
	conns := make([]*jsonrpc.Conn, 0, len(s.conns))
	for c := range s.conns {
		conns = append(conns, c)
	}
	for _, ms := range s.sessions {
		if ms.eng.Workspace.HostID == ev.HostID && (ms.leasedRoot == ev.Root || ms.eng.Root == ev.Root) {
			matched = append(matched, ms)
		}
	}
	s.mu.Unlock()

	stateStr := string(ev.State)
	for _, ms := range matched {
		ms.setHostState(stateStr)
		ms.emit(protocol.Event{
			Type:      protocol.EventRemoteState,
			HostID:    ev.HostID,
			Root:      ms.eng.Root,
			HostState: stateStr,
			Text:      ev.LastError,
		})
		ms.emitCurrentStatus()
	}

	// Push connection-level aggregate remote_state to all connected daemon
	// clients so Desktop's sidebar host indicator stays accurate across multiple
	// workspaces and even before a client attaches to a session.
	if len(conns) > 0 {
		aggState := stateStr
		aggErr := ev.LastError
		if s.remotePool != nil {
			if snap, ok := s.remotePool.HostSnapshot()[ev.HostID]; ok && snap.State != "" {
				aggState = string(snap.State)
				aggErr = snap.LastError
			}
		}
		evMsg := protocol.Event{
			Type:      protocol.EventRemoteState,
			HostID:    ev.HostID,
			Root:      ev.Root,
			HostState: aggState,
			Text:      aggErr,
		}
		for _, c := range conns {
			_ = c.Notify(context.Background(), protocol.NotifyEvent, evMsg)
		}
	}
}

// broadcastRemoteHostState pushes a host-level remote_state event to every
// connected daemon client so sidebar and session indicators reflect brain-remote
// disconnects, reconnects, and recoveries immediately.
func (s *Server) broadcastRemoteHostState(hostID, root string, state remote.ConnState, lastErr string) {
	s.mu.Lock()
	conns := make([]*jsonrpc.Conn, 0, len(s.conns))
	for c := range s.conns {
		conns = append(conns, c)
	}
	s.mu.Unlock()
	if len(conns) == 0 {
		return
	}
	evMsg := protocol.Event{
		Type:      protocol.EventRemoteState,
		HostID:    hostID,
		Root:      root,
		HostState: string(state),
		Text:      lastErr,
	}
	for _, c := range conns {
		_ = c.Notify(context.Background(), protocol.NotifyEvent, evMsg)
	}
}

// canonicalizeReadablePrefix resolves symlinks on the longest readable ancestor
// prefix of absPath and rejoins the remaining tail segments verbatim. It is
// used when EvalSymlinks on the full path fails with EACCES (for example a
// mode-0700 directory owned by a sudo -u target user beneath /var -> /private/var
// on macOS).
func canonicalizeReadablePrefix(absPath string) string {
	clean := filepath.Clean(absPath)
	var tail []string
	cur := clean
	for {
		resolved, err := filepath.EvalSymlinks(cur)
		if err == nil {
			if len(tail) == 0 {
				return filepath.Clean(resolved)
			}
			parts := make([]string, 0, 1+len(tail))
			parts = append(parts, resolved)
			for i := len(tail) - 1; i >= 0; i-- {
				parts = append(parts, tail[i])
			}
			return filepath.Clean(filepath.Join(parts...))
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return clean
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

// workspaceKeysMatch reports whether two workspace keys refer to the same
// workspace, accounting for symlinks, trailing slashes, and Windows case folding.
func workspaceKeysMatch(a, b string) bool {
	ta := strings.TrimSpace(a)
	tb := strings.TrimSpace(b)
	if ta == "" || tb == "" {
		return false
	}
	if ta == tb {
		return true
	}
	if storage.IsRemoteWorkspaceKey(ta) || storage.IsRemoteWorkspaceKey(tb) {
		wa, errA := storage.ParseWorkspace(ta)
		wb, errB := storage.ParseWorkspace(tb)
		if errA != nil || errB != nil {
			return false
		}
		return wa.Key() == wb.Key()
	}
	ca := canonicalizeReadablePrefix(ta)
	cb := canonicalizeReadablePrefix(tb)
	if ca == cb {
		return true
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(ca, cb)
	}
	return false
}

func (s *Server) resolveWorkspaceArg(rawHostID, rawRoot, what string) (storage.Workspace, error) {
	hostID := strings.TrimSpace(rawHostID)
	root := strings.TrimSpace(rawRoot)
	if hostID == "" && !storage.IsRemoteWorkspaceKey(root) {
		canonical, err := canonicalProjectRoot(root, what)
		if err != nil {
			// When a local workspace is configured with runAsUser, the daemon's
			// unprivileged user may lack execute permission on a parent folder
			// during EvalSymlinks. Canonicalize the longest readable ancestor
			// prefix before falling back so symlinks like /var -> /private/var
			// resolve consistently and subsequent operations route through the
			// sudo -n -u ToolHost.
			if errors.Is(err, fs.ErrPermission) && filepath.IsAbs(root) {
				clean := canonicalizeReadablePrefix(root)
				if s.resolveRunAsUser(clean) != "" || s.resolveRunAsUser(filepath.Clean(root)) != "" {
					return storage.Workspace{Root: clean}, nil
				}
			}
			return storage.Workspace{}, err
		}
		return storage.Workspace{Root: canonical}, nil
	}
	if storage.IsRemoteWorkspaceKey(root) {
		ws, err := storage.ParseWorkspace(root)
		if err != nil {
			return storage.Workspace{}, &jsonrpc.RPCError{Code: protocol.ErrCodeWorkspaceReq, Message: fmt.Sprintf("%s: %v", what, err)}
		}
		if hostID != "" && hostID != ws.HostID {
			return storage.Workspace{}, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: fmt.Sprintf("conflicting hostId %q and %q", hostID, ws.HostID)}
		}
		return ws, nil
	}
	ws, err := storage.NewRemoteWorkspace(hostID, root)
	if err != nil {
		return storage.Workspace{}, &jsonrpc.RPCError{Code: protocol.ErrCodeWorkspaceReq, Message: fmt.Sprintf("%s: %v", what, err)}
	}
	return ws, nil
}

func (s *Server) lookupRemoteProfile(hostOrAlias string) (config.RemoteHostProfile, string, error) {
	id := strings.TrimSpace(hostOrAlias)
	gSnap, _ := s.storeReg.Global().Snapshot()
	prof, _, err := remote.ResolveHostProfile(id, gSnap)
	if err != nil {
		return config.RemoteHostProfile{}, "", &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	return prof, id, nil
}

func (s *Server) probeOpts(prof config.RemoteHostProfile) remote.ProbeOptions {
	return remote.ProbeOptions{
		Profile:       prof,
		ClientVersion: version.Version,
		BatchMode:     true,
		SSHBinary:     s.opts.SSHBinary,
		BaseEnv:       s.opts.SSHBaseEnv,
	}
}

func (s *Server) handleRemoteList(_ context.Context, _ json.RawMessage) (any, error) {
	gSnap, _ := s.storeReg.Global().Snapshot()
	var hosts map[string]config.RemoteHostProfile
	if gSnap != nil {
		var err error
		hosts, err = gSnap.RemoteHosts()
		if err != nil {
			return nil, err
		}
	}

	poolStates := make(map[string]remote.StateEvent)
	if s.remotePool != nil {
		for hostID, st := range s.remotePool.HostSnapshot() {
			poolStates[hostID] = st
		}
	}
	s.mu.Lock()
	for id, peer := range s.brainPeers {
		if peer != nil && peer.alive() {
			if _, exists := poolStates[id]; !exists {
				poolStates[id] = remote.StateEvent{HostID: id, State: remote.StateReady}
			}
		}
	}
	s.mu.Unlock()

	ids := make([]string, 0, len(hosts))
	for id := range hosts {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	items := make([]protocol.RemoteHostItem, 0, len(ids))
	for _, id := range ids {
		items = append(items, remoteHostItemFromProfile(id, hosts[id], poolStates[id]))
	}
	aliases := remote.DiscoverSSHAliases("")
	return protocol.RemoteListResult{
		Hosts:      items,
		SSHAliases: aliases,
	}, nil
}

func protocolIAPFromConfig(cfg *config.GCPIAPConfig) *protocol.GCPIAPConfig {
	if cfg == nil {
		return nil
	}
	return &protocol.GCPIAPConfig{
		Project:         cfg.Project,
		Zone:            cfg.Zone,
		Instance:        cfg.Instance,
		Account:         cfg.Account,
		SSHUser:         cfg.SSHUser,
		NIC:             cfg.NIC,
		CredentialsFile: cfg.CredentialsFile,
	}
}

func configIAPFromProtocol(cfg *protocol.GCPIAPConfig) *config.GCPIAPConfig {
	if cfg == nil {
		return nil
	}
	return &config.GCPIAPConfig{
		Project:         strings.TrimSpace(cfg.Project),
		Zone:            strings.TrimSpace(cfg.Zone),
		Instance:        strings.TrimSpace(cfg.Instance),
		Account:         strings.TrimSpace(cfg.Account),
		SSHUser:         strings.TrimSpace(cfg.SSHUser),
		NIC:             strings.TrimSpace(cfg.NIC),
		CredentialsFile: strings.TrimSpace(cfg.CredentialsFile),
	}
}

func remoteHostItemFromProfile(id string, prof config.RemoteHostProfile, st remote.StateEvent) protocol.RemoteHostItem {
	state := string(st.State)
	if state == "" {
		state = string(remote.StateIdle)
	}
	return protocol.RemoteHostItem{
		ID:                   id,
		Transport:            prof.EffectiveTransport(),
		SSH:                  prof.SSH,
		IAP:                  protocolIAPFromConfig(prof.IAP),
		Port:                 prof.Port,
		Label:                prof.Label,
		DefaultRoot:          prof.DefaultRoot,
		ProxyPath:            prof.ProxyPath,
		Provisioning:         prof.EffectiveProvisioning(),
		BrainRemoteEnabled:   prof.BrainRemote.Enabled,
		BrainRemoteConsented: prof.BrainRemote.HasValidConsent(),
		State:                state,
		LastError:            st.LastError,
		RemoteOS:             st.RemoteOS,
		RemoteArch:           st.RemoteArch,
		RemoteVersion:        st.RemoteVersion,
	}
}

func (s *Server) handleRemoteSave(_ context.Context, raw json.RawMessage) (any, error) {
	var in protocol.RemoteSaveParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	transport := strings.ToLower(strings.TrimSpace(in.Transport))
	if transport == "" && in.IAP != nil && strings.TrimSpace(in.SSH) == "" {
		transport = config.TransportGCPIAP
	}
	if transport == "" {
		transport = config.TransportSSH
	}
	if transport != config.TransportSSH && transport != config.TransportGCPIAP {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: fmt.Sprintf("transport must be %q or %q", config.TransportSSH, config.TransportGCPIAP)}
	}

	sshDest := strings.TrimSpace(in.SSH)
	iapCfg := configIAPFromProtocol(in.IAP)
	id := strings.TrimSpace(in.ID)

	if transport == config.TransportGCPIAP {
		if err := config.ValidateGCPIAPConfig(iapCfg); err != nil {
			return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
		}
		if id == "" {
			id = remote.DeriveIAPHostID(iapCfg.Account, iapCfg.Project, iapCfg.Instance)
		}
	} else {
		if err := remote.ValidateSSHDestination(sshDest); err != nil {
			return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
		}
		if id == "" {
			id = remote.DeriveHostID(sshDest)
		}
	}
	defaultRoot, err := config.NormalizeRemoteDefaultRoot(in.DefaultRoot)
	if err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}

	var prevProf, savedProf config.RemoteHostProfile
	_, _, err = s.storeReg.Global().Mutate(0, func(gs *config.Settings) error {
		existing, _ := gs.RemoteHosts()
		if _, exists := existing[id]; exists && in.CreateOnly {
			return fmt.Errorf("a host named %q already exists; select it from the list or choose another Profile ID", id)
		}
		prevProf = existing[id]
		prof := prevProf
		prof.Transport = transport
		if transport == config.TransportGCPIAP {
			prof.IAP = iapCfg
			prof.SSH = ""
		} else {
			prof.SSH = sshDest
			prof.IAP = nil
		}
		prof.Port = in.Port
		prof.Label = strings.TrimSpace(in.Label)
		prof.DefaultRoot = defaultRoot
		prof.ProxyPath = strings.TrimSpace(in.ProxyPath)
		if strings.TrimSpace(in.Provisioning) != "" {
			prof.Provisioning = strings.ToLower(strings.TrimSpace(in.Provisioning))
		}
		if in.BrainRemoteEnabled != nil {
			prof.BrainRemote.Enabled = *in.BrainRemoteEnabled
			if !*in.BrainRemoteEnabled {
				prof.BrainRemote.ConsentedAt = ""
				prof.BrainRemote.ConsentVersion = 0
			}
		}
		if in.GrantBrainConsent {
			prof.BrainRemote.ConsentedAt = time.Now().UTC().Format(time.RFC3339)
			prof.BrainRemote.ConsentVersion = config.CurrentBrainRemoteConsentVersion
		}
		if err := gs.SetRemoteHost(id, prof); err != nil {
			return err
		}
		savedProf = prof
		return nil
	})
	if err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	endpointChanged := prevProf.TargetSummary() != savedProf.TargetSummary() ||
		prevProf.Port != savedProf.Port ||
		prevProf.EffectiveTransport() != savedProf.EffectiveTransport() ||
		iapCredentialsChanged(prevProf.IAP, savedProf.IAP)
	proxyPathChanged := strings.TrimSpace(prevProf.ProxyPath) != strings.TrimSpace(savedProf.ProxyPath)
	brainRemoteChanged := prevProf.BrainRemote.Enabled != savedProf.BrainRemote.Enabled
	// If brain-remote consent was revoked or the endpoint changed, tear down
	// any cached peer and active proxied sessions immediately.
	if !savedProf.BrainRemote.HasValidConsent() || endpointChanged {
		s.evictBrainHost(id)
	}
	if endpointChanged || proxyPathChanged || brainRemoteChanged {
		// Tear down sessions, pooled proxies, watchers, terminals, LSPs,
		// uploads, and cached project stores BEFORE evicting the shared IAP
		// client so watchHost/reconnectLoop cannot immediately redial stale
		// targets.
		s.evictRemoteHostTransport(id)
		if prevProf.IsGCPIAP() {
			remote.EvictIAPClient(prevProf.IAP, prevProf.Port)
		}
		if savedProf.IsGCPIAP() {
			remote.EvictIAPClient(savedProf.IAP, savedProf.Port)
		}
	}
	s.forgetRemoteHost(id)
	return remoteHostItemFromProfile(id, savedProf, remote.StateEvent{}), nil
}

// closeRemoteHostSessions closes and removes every live local-brain session
// bound to remote hostID so editing or removing the host profile releases all
// pooled ToolHost leases before transport teardown.
func (s *Server) closeRemoteHostSessions(hostID string) {
	id := strings.TrimSpace(hostID)
	if id == "" {
		return
	}
	s.mu.Lock()
	var victims []*managedSession
	for sid, ms := range s.sessions {
		if ms != nil && ms.eng != nil && ms.eng.Workspace.HostID == id {
			victims = append(victims, ms)
			delete(s.sessions, sid)
		}
	}
	s.mu.Unlock()

	reason := fmt.Sprintf("remote host %q updated or removed", id)
	for _, ms := range victims {
		_ = ms.Close(reason)
	}
}

// evictRemoteHostTransport tears down every live session, pooled ToolHost,
// watcher, terminal, LSP, staged upload, and cached project store bound to
// hostID so reconnect loops stop before any underlying IAP tunnel is evicted.
func (s *Server) evictRemoteHostTransport(hostID string) {
	id := strings.TrimSpace(hostID)
	if id == "" {
		return
	}
	s.closeRemoteHostSessions(id)
	if s.remotePool != nil {
		s.remotePool.EvictHost(id)
	}
	if s.fsWatchMgr != nil {
		s.fsWatchMgr.CloseRemoteHost(id)
	}
	if s.termMgr != nil {
		s.termMgr.KillHost(id)
	}
	if s.editorLSP != nil {
		s.editorLSP.StopRemoteHost(id)
	}
	s.abortFSUploadsForHost(id)
	if s.storeReg != nil {
		s.storeReg.EvictHostProjects(id)
	}
}

func iapCredentialsChanged(a, b *config.GCPIAPConfig) bool {
	if a == nil && b == nil {
		return false
	}
	if a == nil || b == nil {
		return true
	}
	return a.Account != b.Account || a.SSHUser != b.SSHUser || a.NIC != b.NIC || a.CredentialsFile != b.CredentialsFile
}

func (s *Server) handleRemoteImportComputeINI(_ context.Context, raw json.RawMessage) (any, error) {
	var in protocol.RemoteImportComputeINIParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	if len(in.Content) > protocol.MaxComputeINIBytes {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: fmt.Sprintf("compute.ini exceeds %d bytes", protocol.MaxComputeINIBytes)}
	}
	parsed, err := remote.ParseComputeINI(in.Content)
	if err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	res := protocol.RemoteImportComputeINIResult{
		Imported: make([]protocol.RemoteHostItem, 0, len(parsed.Entries)),
		Warnings: parsed.Warnings,
	}
	if len(parsed.Entries) == 0 {
		return res, nil
	}

	var saved []remote.ComputeINIEntry
	var evicted []config.RemoteHostProfile
	_, _, err = s.storeReg.Global().Mutate(0, func(gs *config.Settings) error {
		existing, _ := gs.RemoteHosts()
		for _, entry := range parsed.Entries {
			if prev, exists := existing[entry.ID]; exists {
				if !in.Overwrite {
					res.Skipped = append(res.Skipped, entry.ID)
					continue
				}
				evicted = append(evicted, prev)
			}
			if err := gs.SetRemoteHost(entry.ID, entry.Profile); err != nil {
				return err
			}
			saved = append(saved, entry)
		}
		return nil
	})
	if err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	for _, entry := range saved {
		s.evictBrainHost(entry.ID)
		s.evictRemoteHostTransport(entry.ID)
		if entry.Profile.IsGCPIAP() {
			remote.EvictIAPClient(entry.Profile.IAP, entry.Profile.Port)
		}
		s.forgetRemoteHost(entry.ID)
		res.Imported = append(res.Imported, remoteHostItemFromProfile(entry.ID, entry.Profile, remote.StateEvent{}))
	}
	for _, prev := range evicted {
		if prev.IsGCPIAP() {
			remote.EvictIAPClient(prev.IAP, prev.Port)
		}
	}
	return res, nil
}

func (s *Server) handleRemoteRemove(_ context.Context, raw json.RawMessage) (any, error) {
	var in protocol.RemoteIDParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	id := strings.TrimSpace(in.ID)
	if id == "" {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "id is required"}
	}
	var prevProf config.RemoteHostProfile
	prefix := "ssh://" + id + "/"
	_, _, err := s.storeReg.Global().Mutate(0, func(gs *config.Settings) error {
		hosts, _ := gs.RemoteHosts()
		prevProf = hosts[id]
		if err := gs.RemoveRemoteHost(id); err != nil {
			return err
		}
		for wsKey := range gs.GetPaths().RunAsUserByWorkspace {
			if strings.HasPrefix(wsKey, prefix) {
				if cErr := gs.ClearRunAsUserForWorkspace(wsKey); cErr != nil {
					return cErr
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.evictBrainHost(id)
	s.evictRemoteHostTransport(id)
	if prevProf.IsGCPIAP() {
		remote.EvictIAPClient(prevProf.IAP, prevProf.Port)
	}
	s.forgetRemoteHost(id)
	return protocol.OKResult{OK: true}, nil
}

func (s *Server) handleRemoteTest(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.RemoteIDParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	prof, id, err := s.lookupRemoteProfile(in.ID)
	if err != nil {
		return nil, err
	}
	// A probe error is already reported in res.OK/res.Error for the client.
	res, _ := s.probeRemote(ctx, prof)
	if res.OK {
		if res.NeedsProvision {
			s.uncheckRemoteHost(id)
		} else {
			s.markRemoteHostChecked(id)
			if s.remotePool != nil {
				s.remotePool.TryReconnectHost(id)
			}
		}
	}
	return res, nil
}

func (s *Server) handleRemoteBrowse(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.RemoteBrowseParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	prof, _, err := s.lookupRemoteProfile(in.ID)
	if err != nil {
		return nil, err
	}
	return remote.BrowseRemoteDir(ctx, s.probeOpts(prof), in.Path)
}

func (s *Server) handleRemoteDiscoverGCP(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.RemoteDiscoverGCPParams
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
		}
	}
	defaultProject := remote.DefaultGCPProject()
	project := strings.TrimSpace(in.Project)
	if project == "" {
		project = defaultProject
	}
	account := strings.TrimSpace(in.Account)
	credsFile := strings.TrimSpace(in.CredentialsFile)
	validateProject := project
	if validateProject == "" {
		validateProject = "discover-probe"
	}
	if err := config.ValidateGCPIAPConfig(&config.GCPIAPConfig{
		Project:         validateProject,
		Instance:        "discover-probe",
		Account:         account,
		CredentialsFile: credsFile,
	}); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	if strings.ContainsAny(credsFile, "\r\n") {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "invalid gcp-iap credentialsFile"}
	}
	if project == "" {
		return &protocol.RemoteDiscoverGCPResult{
			DefaultProject: "",
			Instances:      []protocol.RemoteGCPInstance{},
		}, nil
	}

	cfg := &config.GCPIAPConfig{
		Project:         project,
		Account:         account,
		CredentialsFile: credsFile,
	}
	var (
		discovered []remote.DiscoveredGCEInstance
		err        error
	)
	if s.opts.DiscoverGCPFunc != nil {
		discovered, err = s.opts.DiscoverGCPFunc(ctx, project, cfg)
	} else {
		resolver := s.gceResolver
		if resolver == nil {
			resolver = remote.NewGCEResolver(nil)
		}
		discovered, err = resolver.ListInstances(ctx, project, cfg)
	}
	if err != nil {
		return nil, fmt.Errorf("remote/discoverGCP: %w", err)
	}

	var hosts map[string]config.RemoteHostProfile
	if gSnap := s.globalSettings(); gSnap != nil {
		hosts, _ = gSnap.RemoteHosts()
	}

	items := make([]protocol.RemoteGCPInstance, 0, len(discovered))
	for _, inst := range discovered {
		items = append(items, protocol.RemoteGCPInstance{
			Name:              inst.Name,
			Zone:              inst.Zone,
			Project:           inst.Project,
			Status:            inst.Status,
			MachineType:       inst.MachineType,
			InternalIP:        inst.InternalIP,
			ExternalIP:        inst.ExternalIP,
			AlreadyConfigured: isGCPInstanceConfigured(hosts, inst, account, credsFile),
		})
	}
	return &protocol.RemoteDiscoverGCPResult{
		Project:        project,
		DefaultProject: defaultProject,
		Instances:      items,
	}, nil
}

func isGCPInstanceConfigured(hosts map[string]config.RemoteHostProfile, inst remote.DiscoveredGCEInstance, account, credsFile string) bool {
	wantAccount := strings.TrimSpace(account)
	wantCreds := strings.TrimSpace(credsFile)
	for _, prof := range hosts {
		if prof.EffectiveTransport() != config.TransportGCPIAP || prof.IAP == nil {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(prof.IAP.Project), strings.TrimSpace(inst.Project)) {
			continue
		}
		if strings.TrimSpace(prof.IAP.Instance) != strings.TrimSpace(inst.Name) {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(prof.IAP.Account), wantAccount) {
			continue
		}
		if strings.TrimSpace(prof.IAP.CredentialsFile) != wantCreds {
			continue
		}
		zone := strings.TrimSpace(prof.IAP.Zone)
		if zone == "" || zone == strings.TrimSpace(inst.Zone) {
			return true
		}
	}
	return false
}

func (s *Server) handleRemoteProvision(ctx context.Context, raw json.RawMessage) (any, error) {
	var in protocol.RemoteProvisionParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	if !in.Confirm {
		return nil, &jsonrpc.RPCError{
			Code:    protocol.ErrCodePermissionDenied,
			Message: "remote provisioning requires explicit user confirmation (confirm=true)",
		}
	}
	prof, id, err := s.lookupRemoteProfile(in.ID)
	if err != nil {
		return nil, err
	}
	if prof.EffectiveProvisioning() == config.ProvisioningNever {
		return nil, &jsonrpc.RPCError{
			Code:    protocol.ErrCodePermissionDenied,
			Message: fmt.Sprintf("provisioning is disabled (`provisioning: never`) for host %q", id),
		}
	}
	res, err := s.provisionRemote(ctx, id, prof)
	if err == nil && s.remotePool != nil {
		s.remotePool.TryReconnectHost(id)
	}
	return res, err
}
