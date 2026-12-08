package daemon

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"time"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/tlsca"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

const (
	defaultTCPHandshakeTimeout = 10 * time.Second
	defaultMaxTCPConns         = 32
	defaultMaxTCPHandshakes    = 16
	tcpAcceptBackoffMin        = 5 * time.Millisecond
	tcpAcceptBackoffMax        = 500 * time.Millisecond
)

type tcpConnEntry struct {
	conn          *jsonrpc.Conn
	certName      string
	fingerprint   string
	certCaps      []tlsca.Cap
	effectiveCaps []tlsca.Cap
}

// startConfiguredTCPListener initializes and starts the opt-in TCP + mTLS
// listener when enabled in global settings (or ServerOptions.TCPConfig in
// tests). Listener errors are logged and surfaced in DaemonDescriptor.TCP
// without preventing the Unix domain socket from serving.
func (s *Server) startConfiguredTCPListener(ctx context.Context) {
	var (
		cfg *config.DaemonTCPSettings
		err error
	)
	if s.opts.TCPConfig != nil {
		cp := *s.opts.TCPConfig
		cfg = &cp
		if cfg.Enabled {
			_, _, _, err = config.ValidateDaemonTCPListen(cfg.Listen)
		}
	} else {
		cfg, err = config.GlobalDaemonTCPFromStore(s.storeReg.Global())
	}
	if err != nil {
		s.logger.Error("daemon tcp listener configuration invalid", "error", err)
		s.setTCPStatus(&protocol.TCPListenerInfo{
			Active: false,
			Error:  err.Error(),
		})
		return
	}
	if cfg == nil || !cfg.Enabled {
		s.setTCPStatus(nil)
		return
	}

	if err := s.StartTCPListener(ctx, *cfg); err != nil {
		s.logger.Error("daemon tcp listener failed to start", "listen", cfg.Listen, "error", err)
		s.setTCPStatus(&protocol.TCPListenerInfo{
			Listen: cfg.Listen,
			Active: false,
			Error:  err.Error(),
		})
	}
}

// StartTCPListener binds cfg.Listen with mutual TLS 1.3 authentication backed
// by the daemon's local CA and pinned client registry, and begins serving
// accepted connections in a tracked background goroutine.
func (s *Server) StartTCPListener(ctx context.Context, cfg config.DaemonTCPSettings) error {
	host, _, warnAll, err := config.ValidateDaemonTCPListen(cfg.Listen)
	if err != nil {
		return err
	}

	store := s.opts.TLSStore
	if store == nil {
		store = tlsca.NewStore(tlsca.DefaultDir(s.homeDir), nil)
	}
	reg, err := store.Registry()
	if err != nil {
		return fmt.Errorf("open tls client registry: %w", err)
	}

	_, caPEM, err := store.LoadCACert()
	if err != nil {
		return fmt.Errorf("load daemon CA certificate: %w", err)
	}
	caPool := x509.NewCertPool()
	if !caPool.AppendCertsFromPEM(caPEM) {
		return errors.New("daemon CA certificate PEM could not be parsed into pool")
	}

	// Best-effort auto-renewal when server.crt is within 30 days of expiry or
	// missing newly configured SANs. If the CA key is locked/unavailable, keep
	// serving with the existing server certificate and log a warning.
	requiredSANs := slices.Clone(cfg.ServerNames)
	if ip := net.ParseIP(host); ip == nil || !ip.IsUnspecified() {
		requiredSANs = append(requiredSANs, host)
	}
	if renewed, renewErr := store.MaybeRenewServerCert(ctx, requiredSANs, time.Now().UTC()); renewErr != nil {
		s.logger.Warn("server certificate auto-renewal skipped", "error", renewErr)
	} else if renewed {
		s.logger.Info("renewed daemon TLS server certificate", "sans", requiredSANs)
	}

	serverCert, _, err := store.LoadServerCertificate()
	if err != nil {
		return fmt.Errorf("load daemon server certificate: %w", err)
	}

	tlsCfg := &tls.Config{
		MinVersion:             tls.VersionTLS13,
		ClientAuth:             tls.RequireAndVerifyClientCert,
		ClientCAs:              caPool,
		Certificates:           []tls.Certificate{serverCert},
		SessionTicketsDisabled: true,
		VerifyConnection: func(cs tls.ConnectionState) error {
			return verifyEnrolledPeer(cs, reg, time.Now().UTC())
		},
	}

	rawLn, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return fmt.Errorf("listen tcp %q: %w", cfg.Listen, err)
	}

	if warnAll {
		s.logger.Warn("daemon TCP+mTLS listener bound to all network interfaces; prefer an explicit loopback, LAN, or Tailscale IP",
			"listen", rawLn.Addr().String(),
		)
	} else {
		s.logger.Info("daemon TCP+mTLS listener active", "listen", rawLn.Addr().String())
	}

	s.mu.Lock()
	if s.closed.Load() {
		s.mu.Unlock()
		_ = rawLn.Close()
		return errors.New("daemon server is closed")
	}
	s.tlsStore = store
	s.tlsReg = reg
	s.tcpLn = rawLn
	s.tcpStatus = &protocol.TCPListenerInfo{
		Listen:            rawLn.Addr().String(),
		Active:            true,
		WarnAllInterfaces: warnAll,
	}
	s.mu.Unlock()

	maxConns := s.opts.MaxTCPConns
	if maxConns <= 0 {
		maxConns = defaultMaxTCPConns
	}
	hsTimeout := s.opts.TCPHandshakeTimeout
	if hsTimeout <= 0 {
		hsTimeout = defaultTCPHandshakeTimeout
	}

	s.spawnBackground(func(bgCtx context.Context) {
		s.serveTCPAcceptLoop(bgCtx, rawLn, tlsCfg, reg, maxConns, hsTimeout)
	})
	return nil
}

// TCPAddr returns the bound host:port of the active TCP+mTLS listener, or ""
// when inactive.
func (s *Server) TCPAddr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tcpLn == nil {
		return ""
	}
	return s.tcpLn.Addr().String()
}

func (s *Server) setTCPStatus(info *protocol.TCPListenerInfo) {
	s.mu.Lock()
	s.tcpStatus = info
	s.mu.Unlock()
}

func (s *Server) tcpStatusCopy() *protocol.TCPListenerInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tcpStatus == nil {
		return nil
	}
	cp := *s.tcpStatus
	return &cp
}

func verifyEnrolledPeer(cs tls.ConnectionState, reg *tlsca.Registry, now time.Time) error {
	if len(cs.VerifiedChains) == 0 || len(cs.PeerCertificates) == 0 {
		return errors.New("client certificate chain not verified")
	}
	leaf := cs.PeerCertificates[0]
	fp := tlsca.Fingerprint(leaf)
	entry, err := reg.Lookup(fp, now)
	if err != nil {
		return err
	}
	certCaps := tlsca.ExtractCertCaps(leaf)
	effCaps := tlsca.IntersectCaps(certCaps, entry.Caps)
	if len(effCaps) == 0 {
		return errors.New("client certificate has no effective capabilities")
	}
	return nil
}

func (s *Server) serveTCPAcceptLoop(
	ctx context.Context,
	ln net.Listener,
	tlsCfg *tls.Config,
	reg *tlsca.Registry,
	maxConns int,
	hsTimeout time.Duration,
) {
	// Separate pre-auth handshake slots from authenticated active sessions so
	// unauthenticated slowloris peers cannot starve legitimate mTLS clients.
	hsSem := make(chan struct{}, defaultMaxTCPHandshakes)
	activeSem := make(chan struct{}, maxConns)
	backoff := tcpAcceptBackoffMin

	for {
		rawConn, err := ln.Accept()
		if err != nil {
			if s.closed.Load() || ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			s.logger.Warn("tcp accept error", "error", err, "backoff", backoff)
			timer := time.NewTimer(backoff)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			backoff = min(backoff*2, tcpAcceptBackoffMax)
			continue
		}
		backoff = tcpAcceptBackoffMin

		select {
		case hsSem <- struct{}{}:
		default:
			s.logger.Warn("rejected tcp connection: pre-auth handshake limit reached",
				"remote", rawConn.RemoteAddr().String(),
				"limit", defaultMaxTCPHandshakes,
			)
			_ = rawConn.Close()
			continue
		}

		if !s.spawnBackground(func(connCtx context.Context) {
			s.serveTCPConn(connCtx, rawConn, tlsCfg, reg, hsTimeout, hsSem, activeSem)
		}) {
			<-hsSem
			_ = rawConn.Close()
			return
		}
	}
}

func (s *Server) serveTCPConn(
	ctx context.Context,
	rawConn net.Conn,
	tlsCfg *tls.Config,
	reg *tlsca.Registry,
	hsTimeout time.Duration,
	hsSem chan struct{},
	activeSem chan struct{},
) {
	remoteAddr := rawConn.RemoteAddr().String()
	tlsConn := tls.Server(rawConn, tlsCfg)

	hsCtx, hsCancel := context.WithTimeout(ctx, hsTimeout)
	_ = tlsConn.SetDeadline(time.Now().Add(hsTimeout))
	err := tlsConn.HandshakeContext(hsCtx)
	hsCancel()
	// Release the pre-auth handshake slot immediately once the handshake ends.
	<-hsSem
	if err != nil {
		s.logger.Warn("rejected tcp tls handshake", "remote", remoteAddr, "error", err)
		_ = tlsConn.Close()
		return
	}
	// Clear the handshake deadline so idle long-lived JSON-RPC sessions remain
	// open until closed, cancelled, or revoked.
	_ = tlsConn.SetDeadline(time.Time{})

	select {
	case activeSem <- struct{}{}:
		defer func() { <-activeSem }()
	default:
		s.logger.Warn("rejected authenticated tcp connection: active session limit reached",
			"remote", remoteAddr,
			"limit", cap(activeSem),
		)
		_ = tlsConn.Close()
		return
	}

	cs := tlsConn.ConnectionState()
	if len(cs.PeerCertificates) == 0 {
		s.logger.Warn("rejected tcp peer without certificate", "remote", remoteAddr)
		_ = tlsConn.Close()
		return
	}
	leaf := cs.PeerCertificates[0]
	fp := tlsca.Fingerprint(leaf)
	entry, err := reg.Lookup(fp, time.Now().UTC())
	if err != nil {
		s.logger.Warn("rejected tcp peer after handshake",
			"remote", remoteAddr,
			"fingerprint", tlsca.ShortFingerprint(fp),
			"error", err,
		)
		_ = tlsConn.Close()
		return
	}
	certCaps := tlsca.ExtractCertCaps(leaf)
	effCaps := tlsca.IntersectCaps(certCaps, entry.Caps)
	if len(effCaps) == 0 {
		s.logger.Warn("rejected tcp peer with empty effective capabilities",
			"remote", remoteAddr,
			"cert", entry.Name,
			"fingerprint", tlsca.ShortFingerprint(fp),
		)
		_ = tlsConn.Close()
		return
	}

	p := principal{
		transport:    transportTCP,
		certName:     entry.Name,
		fingerprint:  fp,
		remoteAddr:   remoteAddr,
		caps:         effCaps,
		certCaps:     certCaps,
		certNotAfter: leaf.NotAfter.UTC(),
	}
	s.logger.Info("tcp client authenticated",
		"cert", p.certName,
		"fingerprint", tlsca.ShortFingerprint(fp),
		"remote", remoteAddr,
		"caps", tlsca.CapStrings(effCaps),
	)

	s.serveAuthenticatedTCPStream(ctx, tlsConn, p, certCaps, reg)
}

func (s *Server) serveAuthenticatedTCPStream(
	ctx context.Context,
	tlsConn *tls.Conn,
	p principal,
	certCaps []tlsca.Cap,
	reg *tlsca.Registry,
) {
	conn := jsonrpc.New(tlsConn, jsonrpc.WithMaxFrameBytes(protocol.MaxFrameBytes))
	connID := fmt.Sprintf("conn_%d", s.connSeq.Add(1))
	p.conn = conn
	s.registerHandlers(conn, connID)

	entry := &tcpConnEntry{
		conn:          conn,
		certName:      p.certName,
		fingerprint:   p.fingerprint,
		certCaps:      certCaps,
		effectiveCaps: p.caps,
	}

	s.mu.Lock()
	if s.closed.Load() {
		s.mu.Unlock()
		_ = conn.Close()
		return
	}
	s.conns[conn] = struct{}{}
	s.tcpConns[p.fingerprint] = append(s.tcpConns[p.fingerprint], entry)
	s.mu.Unlock()

	defer func() {
		s.detachConnFromAllSessions(conn)
		s.detachConnFromAllTerminals(conn, connID)
		s.detachConnFromAllFSWatches(conn)
		s.mu.Lock()
		delete(s.conns, conn)
		list := s.tcpConns[p.fingerprint]
		for i, e := range list {
			if e == entry {
				list = append(list[:i], list[i+1:]...)
				break
			}
		}
		if len(list) == 0 {
			delete(s.tcpConns, p.fingerprint)
		} else {
			s.tcpConns[p.fingerprint] = list
		}
		s.mu.Unlock()
		_ = conn.Close()
	}()

	// Re-verify once after registering in s.tcpConns so a revoke racing with
	// HandshakeContext cannot leave a revoked connection alive.
	if regEntry, err := reg.Lookup(p.fingerprint, time.Now().UTC()); err != nil ||
		!slices.Equal(tlsca.IntersectCaps(certCaps, regEntry.Caps), p.caps) {
		s.logger.Info("closing tcp connection revoked during handshake",
			"cert", p.certName,
			"fingerprint", tlsca.ShortFingerprint(p.fingerprint),
		)
		return
	}

	_ = conn.Serve(withPrincipal(ctx, p))
}

// ReloadTLSRegistry reloads clients.json from disk and immediately closes any
// active TCP connections whose certificates were revoked, expired, removed, or
// had their capabilities downgraded.
func (s *Server) ReloadTLSRegistry() (protocol.DaemonTLSReloadResult, error) {
	s.mu.Lock()
	reg := s.tlsReg
	s.mu.Unlock()
	if reg == nil {
		return protocol.DaemonTLSReloadResult{Reloaded: false, ClosedConnections: 0}, nil
	}
	if err := reg.Reload(); err != nil {
		return protocol.DaemonTLSReloadResult{}, fmt.Errorf("reload tls registry: %w", err)
	}

	now := time.Now().UTC()
	s.mu.Lock()
	var active []*tcpConnEntry
	for _, list := range s.tcpConns {
		active = append(active, list...)
	}
	s.mu.Unlock()

	closed := 0
	for _, e := range active {
		regEntry, err := reg.Lookup(e.fingerprint, now)
		reason := ""
		if err != nil {
			reason = err.Error()
		} else {
			newEff := tlsca.IntersectCaps(e.certCaps, regEntry.Caps)
			if !slices.Equal(newEff, e.effectiveCaps) {
				reason = fmt.Sprintf("capabilities changed (%v -> %v)", tlsca.CapStrings(e.effectiveCaps), tlsca.CapStrings(newEff))
			}
		}
		if reason != "" {
			s.logger.Info("closing live tcp connection after tls registry reload",
				"cert", e.certName,
				"fingerprint", tlsca.ShortFingerprint(e.fingerprint),
				"reason", reason,
			)
			_ = e.conn.Close()
			closed++
		}
	}
	return protocol.DaemonTLSReloadResult{
		Reloaded:          true,
		ClosedConnections: closed,
	}, nil
}

func (s *Server) handleDaemonTLSReload(_ context.Context, _ json.RawMessage) (any, error) {
	return s.ReloadTLSRegistry()
}

func principalInfoFor(p principal) *protocol.PrincipalInfo {
	name := strings.TrimSpace(p.certName)
	if name == "" {
		name = string(p.transport)
	}
	return &protocol.PrincipalInfo{
		Transport:    string(p.transport),
		Name:         name,
		Capabilities: tlsca.CapStrings(p.caps),
	}
}
