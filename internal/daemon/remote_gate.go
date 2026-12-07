package daemon

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/remote"
	"github.com/undeadindustries/sagittarius/internal/version"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

// remoteGateCall is one in-flight pre-connect binary check. Concurrent session
// opens for the same host wait on done instead of probing (and possibly
// uploading) twice, which also avoids holding a mutex across SSH I/O.
type remoteGateCall struct {
	done chan struct{}
	err  error
}

// remoteGate remembers, for the daemon's lifetime, which hosts already passed
// the binary check and which outdated hosts the user chose to keep. The daemon
// restarts when its own binary is replaced, so the cache never outlives the
// build it compared against.
type remoteGate struct {
	checked  map[string]bool
	accepted map[string]bool
	inflight map[string]*remoteGateCall
}

func (g *remoteGate) init() {
	if g.checked == nil {
		g.checked = make(map[string]bool)
		g.accepted = make(map[string]bool)
		g.inflight = make(map[string]*remoteGateCall)
	}
}

// forgetRemoteHost drops cached gate results for hostID so the next open
// re-probes (after a profile edit, a provision, or a failing test).
func (s *Server) forgetRemoteHost(hostID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.remoteGate.init()
	delete(s.remoteGate.checked, hostID)
	delete(s.remoteGate.accepted, hostID)
}

// uncheckRemoteHost forces the next open of hostID to re-probe while keeping
// any "use installed version" choice.
func (s *Server) uncheckRemoteHost(hostID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.remoteGate.init()
	delete(s.remoteGate.checked, hostID)
}

// markRemoteHostChecked records that hostID's binary matched this build.
func (s *Server) markRemoteHostChecked(hostID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.remoteGate.init()
	s.remoteGate.checked[hostID] = true
}

// ensureRemoteBinary runs before a ToolHost lease or brain-remote dial so a
// missing or stale remote binary is installed (provisioning "auto"), reported
// as ErrCodeHostVersionSkew for the client to ask about ("ask"), or left alone
// ("never"). Probe failures return nil so the connect attempt reports its own,
// more specific error.
func (s *Server) ensureRemoteBinary(ctx context.Context, hostID string, prof config.RemoteHostProfile) error {
	if prof.EffectiveProvisioning() == config.ProvisioningNever {
		return nil
	}
	s.mu.Lock()
	s.remoteGate.init()
	if s.remoteGate.checked[hostID] {
		s.mu.Unlock()
		return nil
	}
	if call := s.remoteGate.inflight[hostID]; call != nil {
		s.mu.Unlock()
		select {
		case <-call.done:
			return call.err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	call := &remoteGateCall{done: make(chan struct{})}
	s.remoteGate.inflight[hostID] = call
	accepted := s.remoteGate.accepted[hostID]
	s.mu.Unlock()

	checked, err := s.checkRemoteBinary(ctx, hostID, prof, accepted)
	call.err = err

	s.mu.Lock()
	delete(s.remoteGate.inflight, hostID)
	if checked {
		s.remoteGate.checked[hostID] = true
	}
	s.mu.Unlock()
	close(call.done)
	return err
}

// checkRemoteBinary probes hostID and applies its provisioning policy. It
// reports whether the host may skip the check for the rest of this daemon's
// lifetime.
func (s *Server) checkRemoteBinary(ctx context.Context, hostID string, prof config.RemoteHostProfile, accepted bool) (bool, error) {
	res, err := s.probeRemote(ctx, prof)
	if err != nil || !res.OK {
		s.logger.Warn("remote binary pre-check failed; connecting anyway", "host", hostID, "error", firstNonEmpty(errString(err), res.Error))
		return false, nil
	}
	if !res.NeedsProvision {
		return true, nil
	}
	if accepted && res.BinaryStatus != protocol.RemoteBinaryMissing {
		return true, nil
	}
	// Never silently downgrade a remote host that is already newer than this
	// client, even under provisioning="auto".
	if prof.EffectiveProvisioning() == config.ProvisioningAuto && res.Installable && res.BinaryStatus != protocol.RemoteBinaryNewer {
		if _, pErr := s.provisionRemote(ctx, hostID, prof); pErr != nil {
			return false, fmt.Errorf("auto-install sagittarius on host %q: %w", hostID, pErr)
		}
		s.logger.Info("auto-provisioned remote binary", "host", hostID, "reason", res.BinaryStatus)
		return true, nil
	}
	return false, remoteSkewError(hostID, res)
}

// probeRemote probes prof through the optional test hook or remote.ProbeHost.
func (s *Server) probeRemote(ctx context.Context, prof config.RemoteHostProfile) (protocol.RemoteTestResult, error) {
	opts := s.probeOpts(prof)
	if s.opts.ProbeFunc != nil {
		return s.opts.ProbeFunc(ctx, opts)
	}
	return remote.ProbeHost(ctx, opts)
}

// provisionRemote installs or updates the remote binary through the optional
// test hook or remote.Provision. Callers own the consent decision.
func (s *Server) provisionRemote(ctx context.Context, hostID string, prof config.RemoteHostProfile) (protocol.RemoteProvisionResult, error) {
	var (
		res protocol.RemoteProvisionResult
		err error
	)
	if s.opts.ProvisionFunc != nil {
		res, err = s.opts.ProvisionFunc(ctx, hostID, prof)
	} else {
		res, err = remote.Provision(ctx, remote.ProvisionOptions{
			Profile:       prof,
			Confirm:       true,
			ClientVersion: version.Version,
			BatchMode:     true,
			SSHBinary:     s.opts.SSHBinary,
			BaseEnv:       s.opts.SSHBaseEnv,
		})
	}
	if err != nil {
		return res, err
	}
	s.forgetRemoteHost(hostID)
	s.markRemoteHostChecked(hostID)
	return res, nil
}

// remoteSkewError builds the ErrCodeHostVersionSkew reply clients turn into an
// Install / Use installed version / Cancel prompt.
func remoteSkewError(hostID string, res protocol.RemoteTestResult) error {
	var msg string
	switch {
	case res.BinaryStatus == protocol.RemoteBinaryMissing:
		msg = fmt.Sprintf("Sagittarius is not installed on host %q", hostID)
	case res.BinaryStatus == protocol.RemoteBinaryNewer:
		msg = fmt.Sprintf("host %q runs a newer Sagittarius (%s) than this app (%s)", hostID, firstNonEmpty(res.RemoteVersion, "unknown"), res.ClientVersion)
	case res.RemoteVersion != "" && res.RemoteVersion == res.ClientVersion:
		msg = fmt.Sprintf("host %q runs a different build of Sagittarius %s than this app", hostID, res.RemoteVersion)
	default:
		msg = fmt.Sprintf("host %q runs Sagittarius %s; this app is %s", hostID, firstNonEmpty(res.RemoteVersion, "unknown"), res.ClientVersion)
	}
	if !res.Installable {
		msg += "; no matching build is available to install (run `make desktop-app` or `make remote-binaries`, or set the host's binary path to local:<path>)"
	}
	return &jsonrpc.RPCError{
		Code:    protocol.ErrCodeHostVersionSkew,
		Message: msg,
		Data: protocol.RemoteSkewData{
			HostID:          hostID,
			Reason:          res.BinaryStatus,
			RemoteVersion:   res.RemoteVersion,
			ClientVersion:   res.ClientVersion,
			OS:              res.OS,
			Arch:            res.Arch,
			ProvisionSource: res.ProvisionSource,
			Installable:     res.Installable,
		},
	}
}

// handleRemoteAcceptSkew records that the user keeps hostID's outdated binary
// for this daemon's lifetime. A missing binary cannot be accepted.
func (s *Server) handleRemoteAcceptSkew(_ context.Context, raw json.RawMessage) (any, error) {
	var in protocol.RemoteIDParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: err.Error()}
	}
	_, id, err := s.lookupRemoteProfile(in.ID)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.remoteGate.init()
	s.remoteGate.accepted[id] = true
	s.mu.Unlock()
	return protocol.OKResult{OK: true}, nil
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
