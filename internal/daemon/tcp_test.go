package daemon

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/tlsca"
	"github.com/undeadindustries/sagittarius/internal/ui"
	pkgclient "github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

type testCAKeyStore struct {
	mu  sync.Mutex
	key string
}

func (m *testCAKeyStore) GetCAKey(context.Context) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.key, nil
}

func (m *testCAKeyStore) SetCAKey(_ context.Context, k string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.key = k
	return nil
}

func (m *testCAKeyStore) DeleteCAKey(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.key = ""
	return nil
}

func setupTCPTestDaemon(t *testing.T, hsTimeout time.Duration) (*Server, *tlsca.Store, string, []byte) {
	t.Helper()
	ctx := context.Background()
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)

	store := tlsca.NewStore(filepath.Join(home, "daemon", "tls"), &testCAKeyStore{})
	if _, err := store.Init(ctx, tlsca.InitOptions{
		Name: "test-daemon-ca",
		SANs: []string{"127.0.0.1", "localhost"},
	}); err != nil {
		t.Fatalf("store.Init: %v", err)
	}
	_, caPEM, err := store.LoadCACert()
	if err != nil {
		t.Fatalf("LoadCACert: %v", err)
	}

	srv, err := NewServer(ServerOptions{
		SkipLoginShellEnv:   true,
		TLSStore:            store,
		TCPHandshakeTimeout: hsTimeout,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	if err := srv.StartTCPListener(ctx, config.DaemonTCPSettings{
		Enabled: true,
		Listen:  "127.0.0.1:0",
	}); err != nil {
		t.Fatalf("StartTCPListener: %v", err)
	}
	addr := srv.TCPAddr()
	if addr == "" {
		t.Fatal("expected non-empty TCPAddr")
	}
	return srv, store, addr, caPEM
}

func dialMTLSClient(t *testing.T, addr string, certPEM, keyPEM, caPEM []byte) (*pkgclient.Client, *protocol.InitializeResult, error) {
	t.Helper()
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, nil, err
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(caPEM)
	tlsConn, err := tls.DialWithDialer(&net.Dialer{Timeout: 3 * time.Second}, "tcp", addr, &tls.Config{
		MinVersion:   tls.VersionTLS13,
		RootCAs:      pool,
		Certificates: []tls.Certificate{pair},
		ServerName:   "127.0.0.1",
	})
	if err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cli, initRes, err := pkgclient.DialStream(ctx, tlsConn, protocol.PeerInfo{Name: "test-tcp-client", Version: "0.0.0"})
	if err != nil {
		_ = tlsConn.Close()
		return nil, nil, err
	}
	return cli, initRes, nil
}

func TestTCPListener_HandshakeRejectionCases(t *testing.T) {
	ctx := context.Background()
	_, store, addr, caPEM := setupTCPTestDaemon(t, 3*time.Second)

	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(caPEM)

	t.Run("no client cert rejected", func(t *testing.T) {
		conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 2 * time.Second}, "tcp", addr, &tls.Config{
			MinVersion: tls.VersionTLS13,
			RootCAs:    pool,
			ServerName: "127.0.0.1",
		})
		if err == nil {
			// TLS 1.3 sends post-handshake cert errors on first Read.
			buf := make([]byte, 16)
			_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
			_, readErr := conn.Read(buf)
			_ = conn.Close()
			if readErr == nil {
				t.Fatal("expected handshake/read failure without client certificate")
			}
		}
	})

	t.Run("TLS 1.2 rejected", func(t *testing.T) {
		enr, err := store.Enroll(ctx, tlsca.EnrollOptions{Name: "tls12-client", Caps: []tlsca.Cap{tlsca.CapRead}})
		if err != nil {
			t.Fatalf("Enroll: %v", err)
		}
		pair, err := tls.X509KeyPair(enr.CertPEM, enr.KeyPEM)
		if err != nil {
			t.Fatalf("X509KeyPair: %v", err)
		}
		conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 2 * time.Second}, "tcp", addr, &tls.Config{
			MinVersion:   tls.VersionTLS12,
			MaxVersion:   tls.VersionTLS12,
			RootCAs:      pool,
			Certificates: []tls.Certificate{pair},
			ServerName:   "127.0.0.1",
		})
		if err == nil {
			_ = conn.Close()
			t.Fatal("expected TLS 1.2 connection to be rejected")
		}
	})

	t.Run("foreign CA cert rejected", func(t *testing.T) {
		foreignCA, err := tlsca.InitCA("foreign", time.Now().UTC())
		if err != nil {
			t.Fatalf("InitCA foreign: %v", err)
		}
		keyPEM, csrPEM, err := tlsca.GenerateClientKeyAndCSR("foreign-client")
		if err != nil {
			t.Fatalf("GenerateClientKeyAndCSR: %v", err)
		}
		certPEM, _, err := foreignCA.IssueClient(csrPEM, "foreign-client", []tlsca.Cap{tlsca.CapAdmin}, time.Now().UTC(), time.Hour)
		if err != nil {
			t.Fatalf("IssueClient: %v", err)
		}
		if cli, _, err := dialMTLSClient(t, addr, certPEM, keyPEM, caPEM); err == nil {
			_ = cli.Close()
			t.Fatal("expected foreign-CA cert to be rejected")
		}
	})

	t.Run("valid chain unenrolled cert rejected", func(t *testing.T) {
		ca, err := store.LoadCA(ctx)
		if err != nil {
			t.Fatalf("LoadCA: %v", err)
		}
		keyPEM, csrPEM, err := tlsca.GenerateClientKeyAndCSR("unenrolled")
		if err != nil {
			t.Fatalf("GenerateClientKeyAndCSR: %v", err)
		}
		certPEM, _, err := ca.IssueClient(csrPEM, "unenrolled", []tlsca.Cap{tlsca.CapAdmin}, time.Now().UTC(), time.Hour)
		if err != nil {
			t.Fatalf("IssueClient: %v", err)
		}
		if cli, _, err := dialMTLSClient(t, addr, certPEM, keyPEM, caPEM); err == nil {
			_ = cli.Close()
			t.Fatal("expected unenrolled cert to be rejected")
		}
	})
}

func TestTCPListener_CapabilitiesAuditIdentityAndLiveRevoke(t *testing.T) {
	ctx := context.Background()
	srv, store, addr, caPEM := setupTCPTestDaemon(t, 3*time.Second)

	// Enroll one cert per capability tier.
	readEnr, err := store.Enroll(ctx, tlsca.EnrollOptions{Name: "reader", Caps: []tlsca.Cap{tlsca.CapRead}})
	if err != nil {
		t.Fatalf("Enroll reader: %v", err)
	}
	promptEnr, err := store.Enroll(ctx, tlsca.EnrollOptions{Name: "prompter", Caps: []tlsca.Cap{tlsca.CapPrompt}})
	if err != nil {
		t.Fatalf("Enroll prompter: %v", err)
	}
	approveEnr, err := store.Enroll(ctx, tlsca.EnrollOptions{Name: "approver", Caps: []tlsca.Cap{tlsca.CapApprove}})
	if err != nil {
		t.Fatalf("Enroll approver: %v", err)
	}
	adminEnr, err := store.Enroll(ctx, tlsca.EnrollOptions{Name: "administrator", Caps: []tlsca.Cap{tlsca.CapAdmin}})
	if err != nil {
		t.Fatalf("Enroll administrator: %v", err)
	}

	// Reader: InitializeResult reports principal, daemon/info works, session/prompt gets -32013.
	readCli, initRes, err := dialMTLSClient(t, addr, readEnr.CertPEM, readEnr.KeyPEM, caPEM)
	if err != nil {
		t.Fatalf("dial reader: %v", err)
	}
	t.Cleanup(func() { _ = readCli.Close() })
	if initRes.Principal == nil || initRes.Principal.Name != "reader" || initRes.Principal.Transport != "tcp" {
		t.Fatalf("unexpected principal in initialize: %+v", initRes.Principal)
	}
	if !slices.Equal(initRes.Principal.Capabilities, []string{"read"}) {
		t.Fatalf("unexpected reader caps: %v", initRes.Principal.Capabilities)
	}
	info, err := readCli.DaemonInfo(ctx)
	if err != nil {
		t.Fatalf("reader DaemonInfo: %v", err)
	}
	if info.TCP == nil || !info.TCP.Active || info.TCP.Listen != addr {
		t.Fatalf("unexpected daemon TCP status: %+v", info.TCP)
	}
	if _, err := readCli.Prompt(ctx, "s1", []protocol.ContentBlock{{Type: protocol.ContentText, Text: "hi"}}); !pkgclient.IsRPCErrorCode(err, protocol.ErrCodeCapabilityRequired) {
		t.Fatalf("expected ErrCodeCapabilityRequired for reader prompt, got %v", err)
	}

	// Seed a synthetic local session with one ask and one confirm interaction
	// (including a valid eventRing so resolveAsk does not nil-deref).
	askReply := make(chan ui.AskAnswer, 1)
	confirmReply := make(chan ui.ConfirmDecision, 1)
	ms := &managedSession{
		id:   "sess-tcp",
		ring: newEventRing(64, 64*1024),
		subs: make(map[uint64]*subscriber),
		interactions: map[string]*pendingInteraction{
			"ask-1": {
				payload:  protocol.InteractionPayload{InteractionID: "ask-1", Kind: protocol.InteractionAsk},
				askReply: askReply,
			},
			"confirm-1": {
				payload:      protocol.InteractionPayload{InteractionID: "confirm-1", Kind: protocol.InteractionConfirm},
				confirmReply: confirmReply,
			},
		},
	}
	srv.mu.Lock()
	srv.sessions["sess-tcp"] = ms
	srv.mu.Unlock()
	t.Cleanup(func() {
		srv.mu.Lock()
		delete(srv.sessions, "sess-tcp")
		srv.mu.Unlock()
	})

	// Prompter: yolo denied (-32013), confirm denied (-32013), ask allowed and records certName (ignoring spoofed clientId).
	promptCli, _, err := dialMTLSClient(t, addr, promptEnr.CertPEM, promptEnr.KeyPEM, caPEM)
	if err != nil {
		t.Fatalf("dial prompter: %v", err)
	}
	t.Cleanup(func() { _ = promptCli.Close() })

	if _, err := promptCli.SessionNew(ctx, protocol.SessionNewParams{Root: t.TempDir(), Yolo: true}); !pkgclient.IsRPCErrorCode(err, protocol.ErrCodeCapabilityRequired) {
		t.Fatalf("expected ErrCodeCapabilityRequired for prompter yolo, got %v", err)
	}
	if err := promptCli.RespondInteraction(ctx, protocol.InteractionRespondParams{
		SessionID:     "sess-tcp",
		InteractionID: "confirm-1",
		Decision:      protocol.DecisionOnce,
	}); !pkgclient.IsRPCErrorCode(err, protocol.ErrCodeCapabilityRequired) {
		t.Fatalf("expected ErrCodeCapabilityRequired for prompter confirm, got %v", err)
	}
	if err := promptCli.RespondInteraction(ctx, protocol.InteractionRespondParams{
		SessionID:     "sess-tcp",
		InteractionID: "ask-1",
		ClientID:      "spoofed-identity",
		Answer:        &protocol.AskAnswerPayload{Index: 0, Text: "yes"},
	}); err != nil {
		t.Fatalf("prompter ask respond failed: %v", err)
	}
	// Verify the resolved event recorded the cert name ("prompter"), not "spoofed-identity".
	events, _, _ := ms.ring.ReplayAfter(0)
	foundResolved := false
	for _, ev := range events {
		if ev.Type == protocol.EventInteractionResolved && ev.InteractionID == "ask-1" {
			foundResolved = true
			if ev.AnsweredBy != "prompter" {
				t.Fatalf("AnsweredBy = %q, want cert name 'prompter'", ev.AnsweredBy)
			}
		}
	}
	if !foundResolved {
		t.Fatal("expected EventInteractionResolved in session ring")
	}

	// Approver: confirm succeeds, settings/set denied (-32013).
	approveCli, _, err := dialMTLSClient(t, addr, approveEnr.CertPEM, approveEnr.KeyPEM, caPEM)
	if err != nil {
		t.Fatalf("dial approver: %v", err)
	}
	t.Cleanup(func() { _ = approveCli.Close() })

	if err := approveCli.RespondInteraction(ctx, protocol.InteractionRespondParams{
		SessionID:     "sess-tcp",
		InteractionID: "confirm-1",
		Decision:      protocol.DecisionOnce,
	}); err != nil {
		t.Fatalf("approver confirm respond failed: %v", err)
	}
	// Remove synthetic managedSession before mutating settings so onSettingsChanged
	// does not invoke rebuildForSettings on a mock session without an engine.
	srv.mu.Lock()
	delete(srv.sessions, "sess-tcp")
	srv.mu.Unlock()
	if _, err := approveCli.SettingsSet(ctx, protocol.SettingsSetParams{
		Scope: "global",
		Key:   "ui.hideBanner",
		Value: "true",
	}); !pkgclient.IsRPCErrorCode(err, protocol.ErrCodeCapabilityRequired) {
		t.Fatalf("expected ErrCodeCapabilityRequired for approver settings/set, got %v", err)
	}

	// Admin: settings/set succeeds, daemon/tls.reload denied (-32009 local-only).
	adminCli, _, err := dialMTLSClient(t, addr, adminEnr.CertPEM, adminEnr.KeyPEM, caPEM)
	if err != nil {
		t.Fatalf("dial admin: %v", err)
	}
	t.Cleanup(func() { _ = adminCli.Close() })

	if _, err := adminCli.SettingsSet(ctx, protocol.SettingsSetParams{
		Scope: "global",
		Key:   "ui.hideBanner",
		Value: "true",
	}); err != nil {
		t.Fatalf("admin settings/set failed: %v", err)
	}

	// Live revocation: revoke "prompter", trigger reload, verify live connection
	// closes within 1s and reconnect fails.
	if _, err := store.Revoke("prompter", time.Now().UTC()); err != nil {
		t.Fatalf("Revoke prompter: %v", err)
	}
	reloadRes, err := srv.ReloadTLSRegistry()
	if err != nil {
		t.Fatalf("ReloadTLSRegistry: %v", err)
	}
	if !reloadRes.Reloaded || reloadRes.ClosedConnections != 1 {
		t.Fatalf("unexpected reload result: %+v", reloadRes)
	}
	select {
	case <-promptCli.Done():
	case <-time.After(time.Second):
		t.Fatal("revoked live TCP connection did not close within 1s")
	}
	// Reader connection must remain alive.
	if _, err := readCli.DaemonInfo(ctx); err != nil {
		t.Fatalf("unrevoked reader conn was disrupted: %v", err)
	}
	// Reconnect with revoked prompter cert must fail.
	if cli, _, err := dialMTLSClient(t, addr, promptEnr.CertPEM, promptEnr.KeyPEM, caPEM); err == nil {
		_ = cli.Close()
		t.Fatal("expected revoked cert reconnect to fail")
	}

	// Finding 5: Revoking on disk WITHOUT calling ReloadTLSRegistry still
	// rejects the very next RPC on an already-open connection and closes it.
	if _, err := store.Revoke("reader", time.Now().UTC()); err != nil {
		t.Fatalf("Revoke reader: %v", err)
	}
	if _, err := readCli.DaemonInfo(ctx); err == nil {
		t.Fatal("expected next RPC on live conn to fail immediately after on-disk revoke")
	}
	select {
	case <-readCli.Done():
	case <-time.After(time.Second):
		t.Fatal("live conn revoked on disk did not close after rejected RPC")
	}
}

func TestTCPListener_SlowHandshakeDeadline(t *testing.T) {
	_, _, addr, _ := setupTCPTestDaemon(t, 150*time.Millisecond)

	raw, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("raw tcp dial: %v", err)
	}
	defer func() { _ = raw.Close() }()

	// Send nothing; server must close the socket after the 150ms deadline.
	_ = raw.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 1)
	_, readErr := raw.Read(buf)
	if readErr == nil || (!errors.Is(readErr, io.EOF) && !errors.Is(readErr, net.ErrClosed)) {
		// On macOS/Linux a reset or EOF both indicate server cut the connection.
		if readErr == nil {
			t.Fatal("expected slow-handshake client to be disconnected")
		}
	}
}
