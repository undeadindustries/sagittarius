package remote

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/undeadindustries/sagittarius/internal/config"
)

func newInProcessSSHClient(
	t *testing.T,
	handleGlobal func(reqs <-chan *ssh.Request),
	execExitStatus uint32,
) *ssh.Client {
	t.Helper()

	_, srvPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	hostSigner, err := ssh.NewSignerFromKey(srvPriv)
	if err != nil {
		t.Fatal(err)
	}
	_, cliPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cliSigner, err := ssh.NewSignerFromKey(cliPriv)
	if err != nil {
		t.Fatal(err)
	}

	srvCfg := &ssh.ServerConfig{
		PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if keysEqual(key, cliSigner.PublicKey()) {
				return &ssh.Permissions{}, nil
			}
			return nil, fmt.Errorf("unauthorized")
		},
	}
	srvCfg.AddHostKey(hostSigner)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		srvRaw, aErr := ln.Accept()
		if aErr != nil {
			return
		}
		defer func() { _ = srvRaw.Close() }()
		sConn, chans, reqs, sErr := ssh.NewServerConn(srvRaw, srvCfg)
		if sErr != nil {
			return
		}
		defer func() { _ = sConn.Close() }()
		if handleGlobal != nil {
			go handleGlobal(reqs)
		} else {
			go ssh.DiscardRequests(reqs)
		}
		for chReq := range chans {
			if chReq.ChannelType() != "session" {
				_ = chReq.Reject(ssh.UnknownChannelType, "unsupported")
				continue
			}
			ch, cReqs, accErr := chReq.Accept()
			if accErr != nil {
				continue
			}
			go func(c ssh.Channel, in <-chan *ssh.Request) {
				defer func() { _ = c.Close() }()
				for req := range in {
					if req.Type == "exec" {
						_ = req.Reply(true, nil)
						var statusBuf [4]byte
						binary.BigEndian.PutUint32(statusBuf[:], execExitStatus)
						_, _ = c.SendRequest("exit-status", false, statusBuf[:])
						return
					}
					if req.WantReply {
						_ = req.Reply(false, nil)
					}
				}
			}(ch, cReqs)
		}
	}()

	cliRaw, err := net.DialTimeout("tcp", ln.Addr().String(), 5*time.Second)
	if err != nil {
		t.Fatalf("net.DialTimeout: %v", err)
	}
	t.Cleanup(func() { _ = cliRaw.Close() })

	cliCfg := &ssh.ClientConfig{
		User:            "tester",
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(cliSigner)},
		HostKeyCallback: ssh.FixedHostKey(hostSigner.PublicKey()),
		Timeout:         5 * time.Second,
	}
	c, chans, reqs, err := ssh.NewClientConn(cliRaw, "compute.1:22", cliCfg)
	if err != nil {
		t.Fatalf("ssh.NewClientConn: %v", err)
	}
	client := ssh.NewClient(c, chans, reqs)
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func TestIAPClientPoolKeyIsolation(t *testing.T) {
	t.Parallel()

	base := &config.GCPIAPConfig{
		Project:  "proj-1",
		Zone:     "us-central1-a",
		Instance: "vm-1",
		Account:  "alice@example.com",
		SSHUser:  "alice",
	}
	sameDefault := &config.GCPIAPConfig{
		Project:  "proj-1",
		Zone:     "us-central1-a",
		Instance: "vm-1",
		Account:  "ALICE@example.com",
		SSHUser:  "alice",
		NIC:      "nic0",
	}
	if iapClientPoolKey(base, 0) != iapClientPoolKey(sameDefault, 22) {
		t.Fatalf("default port/NIC/account case should match: %q vs %q",
			iapClientPoolKey(base, 0), iapClientPoolKey(sameDefault, 22))
	}

	withCredA := *base
	withCredA.CredentialsFile = "/tmp/cred-a.json"
	withCredB := *base
	withCredB.CredentialsFile = "/tmp/cred-b.json"
	if iapClientPoolKey(base, 22) == iapClientPoolKey(&withCredA, 22) ||
		iapClientPoolKey(&withCredA, 22) == iapClientPoolKey(&withCredB, 22) {
		t.Fatal("distinct CredentialsFile values collided in iapClientPoolKey")
	}

	withUncleanCredA := *base
	withUncleanCredA.CredentialsFile = "/tmp/dir/../cred-a.json"
	if iapClientPoolKey(&withCredA, 22) != iapClientPoolKey(&withUncleanCredA, 22) {
		t.Fatal("equivalent CredentialsFile paths should produce identical pool key")
	}
}

func TestIAPSSHMonitorClientEvictsHungKeepalive(t *testing.T) {
	t.Parallel()

	// Peer intentionally accepts keepalive@openssh.com requests and never
	// replies, simulating a silent NAT/firewall blackhole.
	client := newInProcessSSHClient(t, func(reqs <-chan *ssh.Request) {
		for req := range reqs {
			_ = req // intentionally never call req.Reply
		}
	}, 0)

	pool := &iapSSHPool{
		clients:           make(map[string]*iapSSHClientEntry),
		keepAliveInterval: 15 * time.Millisecond,
		keepAliveTimeout:  25 * time.Millisecond,
	}
	entry := &iapSSHClientEntry{
		key:    "hung-keepalive-test",
		client: client,
		doneCh: make(chan struct{}),
	}
	pool.clients[entry.key] = entry

	go pool.monitorClient(entry)

	select {
	case <-entry.doneCh:
	case <-time.After(2 * time.Second):
		t.Fatal("monitorClient hung indefinitely on silent keepalive instead of timing out and evicting")
	}

	if entry.closeErr == nil {
		t.Fatal("expected non-nil closeErr after missed keepalive timeouts")
	}
	pool.mu.Lock()
	_, stillPooled := pool.clients[entry.key]
	pool.mu.Unlock()
	if stillPooled {
		t.Fatal("expected timed-out client entry to be evicted from pool")
	}
}

func TestIsExitStatusWithSSHExitError(t *testing.T) {
	t.Parallel()

	client := newInProcessSSHClient(t, nil, exitCodeNoGzip)
	sess, err := client.NewSession()
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	defer func() { _ = sess.Close() }()

	runErr := sess.Run("no-gzip-cmd")
	if runErr == nil {
		t.Fatal("expected non-nil *ssh.ExitError from exit status 43")
	}
	wrapped := fmt.Errorf("ssh iap://proj/zone/vm: %w (neither gzip nor gunzip)", runErr)

	tests := []struct {
		name string
		err  error
		code int
		want bool
	}{
		{"direct ssh.ExitError 43", runErr, 43, true},
		{"wrapped ssh.ExitError 43", wrapped, 43, true},
		{"wrapped ssh.ExitError wrong code", wrapped, 42, false},
		{"string exit status 43", fmt.Errorf("command failed: exit status 43"), 43, true},
		{"string status 43", fmt.Errorf("Process exited with status 43 (no gzip)"), 43, true},
		{"string status 430 does not match 43", fmt.Errorf("Process exited with status 430"), 43, false},
		{"nil error", nil, 43, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := isExitStatus(tc.err, tc.code); got != tc.want {
				t.Fatalf("isExitStatus(%v, %d) = %v, want %v", tc.err, tc.code, got, tc.want)
			}
		})
	}
}

func newTestEd25519Signer(t *testing.T) ssh.Signer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestIAPSSHRealServerMultiHostKeyNegotiation(t *testing.T) {
	// Generate all three host key types offered by Ubuntu 24.04 OpenSSH 9.6.
	ecdsaPriv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ecdsaHost, err := ssh.NewSignerFromKey(ecdsaPriv)
	if err != nil {
		t.Fatal(err)
	}
	edHost := newTestEd25519Signer(t)
	rsaPriv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	rsaHost, err := ssh.NewSignerFromKey(rsaPriv)
	if err != nil {
		t.Fatal(err)
	}
	cliSigner := newTestEd25519Signer(t)

	// Add ECDSA first (matching OpenSSH's default server order where Go's
	// default HostKeyAlgorithms previously picked ECDSA and mismatched an
	// Ed25519/RSA entry in google_compute_known_hosts).
	srvCfg := &ssh.ServerConfig{
		PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if keysEqual(key, cliSigner.PublicKey()) {
				return &ssh.Permissions{}, nil
			}
			return nil, errors.New("unauthorized")
		},
	}
	srvCfg.AddHostKey(ecdsaHost)
	srvCfg.AddHostKey(edHost)
	srvCfg.AddHostKey(rsaHost)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			raw, aErr := ln.Accept()
			if aErr != nil {
				return
			}
			go func(nc net.Conn) {
				defer func() { _ = nc.Close() }()
				sc, chans, reqs, sErr := ssh.NewServerConn(nc, srvCfg)
				if sErr != nil {
					return
				}
				defer func() { _ = sc.Close() }()
				go ssh.DiscardRequests(reqs)
				for ch := range chans {
					_ = ch.Reject(ssh.Prohibited, "test")
				}
			}(raw)
		}
	}()

	cases := []struct {
		name           string
		instanceID     string
		port           int
		knownHostsLine string
	}{
		{
			name:           "pinned ssh-ed25519 in google_compute_known_hosts",
			instanceID:     "50001",
			port:           22,
			knownHostsLine: knownhosts.Line([]string{"compute.50001"}, edHost.PublicKey()) + "\n",
		},
		{
			name:           "pinned ssh-rsa negotiates rsa-sha2 in google_compute_known_hosts",
			instanceID:     "50002",
			port:           22,
			knownHostsLine: knownhosts.Line([]string{"compute.50002"}, rsaHost.PublicKey()) + "\n",
		},
		{
			name:           "cert-authority only line falls through to TOFU ssh-ed25519",
			instanceID:     "50003",
			port:           22,
			knownHostsLine: "@cert-authority compute.50003 " + strings.TrimSpace(string(ssh.MarshalAuthorizedKey(rsaHost.PublicKey()))) + "\n",
		},
		{
			name:           "custom port 2222 pinned as [compute.<id>]:2222",
			instanceID:     "50004",
			port:           2222,
			knownHostsLine: knownhosts.Line([]string{"[compute.50004]:2222"}, edHost.PublicKey()) + "\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("SAGITTARIUS_HOME", home)
			t.Setenv("HOME", home)

			sshDir := filepath.Join(home, ".ssh")
			if err := os.MkdirAll(sshDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(sshDir, "google_compute_known_hosts"), []byte(tc.knownHostsLine), 0o600); err != nil {
				t.Fatal(err)
			}

			tp := NewGCPTokenProvider()
			pool := &iapSSHPool{
				tokens:   tp,
				resolver: NewGCEResolver(tp),
				clients:  make(map[string]*iapSSHClientEntry),
				inflight: make(map[string]*iapDialCall),
				dialIAP: func(ctx context.Context, _ IAPDialConfig) (net.Conn, error) {
					return (&net.Dialer{}).DialContext(ctx, "tcp", ln.Addr().String())
				},
				collectAgentSigners: func() ([]ssh.Signer, io.Closer) { return nil, nil },
			}

			cfg := &config.GCPIAPConfig{Project: "proj", Zone: "us-central1-a", Instance: "vm"}
			res := &resolvedGCEInstance{
				Project:    "proj",
				Zone:       "us-central1-a",
				Instance:   "vm",
				InstanceID: tc.instanceID,
				NIC:        "nic0",
				SSHUser:    "rob",
				SagSigner:  cliSigner,
				Signers:    []ssh.Signer{cliSigner},
			}

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			cli, err := pool.dialSSHOverIAP(ctx, cfg, res, tc.port, false)
			if err != nil {
				t.Fatalf("dialSSHOverIAP failed: %v", err)
			}
			_ = cli.Close()
		})
	}
}

func TestIAPSSHSignerOrderingMaxAuthTriesAndEncryptedGCEAgentPromotion(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("HOME", home)

	hostSigner := newTestEd25519Signer(t)
	gceAgentSigner := newTestEd25519Signer(t)
	sagSigner := newTestEd25519Signer(t)

	// 8 unrelated ssh-agent keys before the unlocked GCE key in the agent list.
	agentSigners := make([]ssh.Signer, 0, 9)
	for range 8 {
		agentSigners = append(agentSigners, newTestEd25519Signer(t))
	}
	agentSigners = append(agentSigners, gceAgentSigner)

	// Enforce sshd MaxAuthTries=6 strictly!
	var attempts atomic.Int32
	srvCfg := &ssh.ServerConfig{
		MaxAuthTries: 6,
		PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			attempts.Add(1)
			if keysEqual(key, gceAgentSigner.PublicKey()) {
				return &ssh.Permissions{}, nil
			}
			return nil, errors.New("rejected")
		},
	}
	srvCfg.AddHostKey(hostSigner)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			raw, aErr := ln.Accept()
			if aErr != nil {
				return
			}
			go func(nc net.Conn) {
				defer func() { _ = nc.Close() }()
				sc, chans, reqs, sErr := ssh.NewServerConn(nc, srvCfg)
				if sErr != nil {
					return
				}
				defer func() { _ = sc.Close() }()
				go ssh.DiscardRequests(reqs)
				for ch := range chans {
					_ = ch.Reject(ssh.Prohibited, "test")
				}
			}(raw)
		}
	}()

	tp := NewGCPTokenProvider()
	pool := &iapSSHPool{
		tokens:   tp,
		resolver: NewGCEResolver(tp),
		clients:  make(map[string]*iapSSHClientEntry),
		inflight: make(map[string]*iapDialCall),
		dialIAP: func(ctx context.Context, _ IAPDialConfig) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", ln.Addr().String())
		},
		collectAgentSigners: func() ([]ssh.Signer, io.Closer) { return agentSigners, nil },
	}

	// Simulate encrypted ~/.ssh/google_compute_engine (GCESigner == nil) with
	// ~/.ssh/google_compute_engine.pub loaded into GCEPubKey and unlocked in ssh-agent.
	res := &resolvedGCEInstance{
		Project:       "proj",
		Zone:          "us-central1-a",
		Instance:      "vm",
		InstanceID:    "60001",
		NIC:           "nic0",
		SSHUser:       "rob",
		SagSigner:     sagSigner,
		GCESigner:     nil,
		GCEPubKey:     gceAgentSigner.PublicKey(),
		Signers:       []ssh.Signer{sagSigner},
		GuestHostKeys: []ssh.PublicKey{hostSigner.PublicKey()},
	}

	// Verify ordering and cap directly.
	orderedInit := orderIAPAuthSigners(res, agentSigners, false)
	if len(orderedInit) != maxIAPAuthSigners {
		t.Fatalf("len(orderedInit) = %d, want cap %d", len(orderedInit), maxIAPAuthSigners)
	}
	if !keysEqual(orderedInit[0].PublicKey(), gceAgentSigner.PublicKey()) {
		t.Fatal("expected GCE key matched via google_compute_engine.pub to be promoted to position #1")
	}
	if !keysEqual(orderedInit[1].PublicKey(), sagSigner.PublicKey()) {
		t.Fatal("expected gcp_ed25519 to be position #2 on initial dial")
	}

	orderedRetry := orderIAPAuthSigners(res, agentSigners, true)
	if !keysEqual(orderedRetry[0].PublicKey(), sagSigner.PublicKey()) || !keysEqual(orderedRetry[1].PublicKey(), gceAgentSigner.PublicKey()) {
		t.Fatal("expected preferSagKey=true to place gcp_ed25519 #1 and GCE key #2")
	}

	osLoginRes := *res
	osLoginRes.OSLoginEnabled = true
	orderedOSLogin := orderIAPAuthSigners(&osLoginRes, agentSigners, false)
	if len(orderedOSLogin) != maxIAPAuthSigners ||
		!keysEqual(orderedOSLogin[0].PublicKey(), sagSigner.PublicKey()) ||
		!keysEqual(orderedOSLogin[1].PublicKey(), gceAgentSigner.PublicKey()) {
		t.Fatal("expected OS Login mode to offer gcp_ed25519 #1, GCE key #2, and capped agent fallbacks")
	}

	// Real handshake must succeed on attempt #1 (never hitting MaxAuthTries=6).
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cli, err := pool.dialSSHOverIAP(ctx, &config.GCPIAPConfig{Project: "proj", Zone: "us-central1-a", Instance: "vm"}, res, 22, false)
	if err != nil {
		t.Fatalf("dialSSHOverIAP failed under MaxAuthTries=6: %v", err)
	}
	_ = cli.Close()
	if got := attempts.Load(); got != 1 {
		t.Fatalf("server saw %d auth attempts, want 1 (GCE key promoted first)", got)
	}

	if !isSSHAuthFailed(errors.New("ssh: disconnect, reason 2: Too many authentication failures")) {
		t.Fatal("isSSHAuthFailed should match 'too many authentication failures'")
	}
}

func TestIAPSSHAcquireClientSingleflightMetadataPollingAndErrorWrapping(t *testing.T) {
	t.Run("singleflight deduplicates concurrent acquireClient calls", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("SAGITTARIUS_HOME", home)
		t.Setenv("HOME", home)

		hostSigner := newTestEd25519Signer(t)
		cliSigner := newTestEd25519Signer(t)
		srvCfg := &ssh.ServerConfig{
			PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
				if keysEqual(key, cliSigner.PublicKey()) {
					return &ssh.Permissions{}, nil
				}
				return nil, errors.New("denied")
			},
		}
		srvCfg.AddHostKey(hostSigner)
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ln.Close() })
		go func() {
			for {
				raw, aErr := ln.Accept()
				if aErr != nil {
					return
				}
				go func(nc net.Conn) {
					defer func() { _ = nc.Close() }()
					sc, chans, reqs, sErr := ssh.NewServerConn(nc, srvCfg)
					if sErr != nil {
						return
					}
					defer func() { _ = sc.Close() }()
					go ssh.DiscardRequests(reqs)
					for ch := range chans {
						_ = ch.Reject(ssh.Prohibited, "test")
					}
				}(raw)
			}
		}()

		dialEntered := make(chan struct{})
		releaseDial := make(chan struct{})
		var dialCount atomic.Int32

		tp := NewGCPTokenProvider()
		pool := &iapSSHPool{
			tokens:   tp,
			resolver: NewGCEResolver(tp),
			clients:  make(map[string]*iapSSHClientEntry),
			inflight: make(map[string]*iapDialCall),
			dialIAP: func(ctx context.Context, _ IAPDialConfig) (net.Conn, error) {
				if dialCount.Add(1) == 1 {
					close(dialEntered)
					<-releaseDial
				}
				return (&net.Dialer{}).DialContext(ctx, "tcp", ln.Addr().String())
			},
			collectAgentSigners: func() ([]ssh.Signer, io.Closer) { return nil, nil },
		}

		cfg := &config.GCPIAPConfig{Project: "proj-sf", Zone: "us-central1-a", Instance: "vm-sf", SSHUser: "rob"}
		pool.resolver.mu.Lock()
		pool.resolver.cache[gceResolverCacheKey(cfg)] = &resolvedGCEInstance{
			Project:       "proj-sf",
			Zone:          "us-central1-a",
			Instance:      "vm-sf",
			InstanceID:    "70001",
			NIC:           "nic0",
			SSHUser:       "rob",
			SagSigner:     cliSigner,
			Signers:       []ssh.Signer{cliSigner},
			GuestHostKeys: []ssh.PublicKey{hostSigner.PublicKey()},
			FetchedAt:     time.Now(),
		}
		pool.resolver.mu.Unlock()

		const workers = 8
		entries := make([]*iapSSHClientEntry, workers)
		errs := make([]error, workers)
		var wg sync.WaitGroup
		for i := range workers {
			wg.Go(func() {
				entries[i], errs[i] = pool.acquireClient(context.Background(), cfg, 22)
			})
		}

		<-dialEntered
		// Wait briefly for sibling goroutines to queue on inflight before releasing.
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			pool.mu.Lock()
			_, hasInflight := pool.inflight[iapClientPoolKey(cfg, 22)]
			pool.mu.Unlock()
			if hasInflight {
				break
			}
		}
		close(releaseDial)
		wg.Wait()

		if dialCount.Load() != 1 {
			t.Fatalf("dialIAP called %d times for %d concurrent callers, want 1", dialCount.Load(), workers)
		}
		for i := range workers {
			if errs[i] != nil {
				t.Fatalf("worker %d failed: %v", i, errs[i])
			}
			if entries[i] != entries[0] {
				t.Fatalf("worker %d received distinct pool entry from worker 0", i)
			}
		}
		pool.evictByConfig(cfg, 22)
	})

	t.Run("polls metadata propagation after PushExpiringInstanceSSHKey", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("SAGITTARIUS_HOME", home)
		t.Setenv("HOME", home)

		_, sagSigner, pubLine, err := ensureGCPSshKeyPair()
		if err != nil {
			t.Fatal(err)
		}
		hostSigner := newTestEd25519Signer(t)

		var sshAttempts atomic.Int32
		srvCfg := &ssh.ServerConfig{
			PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
				// Reject initial dial (#1) and 1st post-push poll (#2), accept on #3.
				if sshAttempts.Add(1) >= 3 && keysEqual(key, sagSigner.PublicKey()) {
					return &ssh.Permissions{}, nil
				}
				return nil, errors.New("key not propagated yet")
			},
		}
		srvCfg.AddHostKey(hostSigner)
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ln.Close() })
		go func() {
			for {
				raw, aErr := ln.Accept()
				if aErr != nil {
					return
				}
				go func(nc net.Conn) {
					defer func() { _ = nc.Close() }()
					sc, chans, reqs, sErr := ssh.NewServerConn(nc, srvCfg)
					if sErr != nil {
						return
					}
					defer func() { _ = sc.Close() }()
					go ssh.DiscardRequests(reqs)
					for ch := range chans {
						_ = ch.Reject(ssh.Prohibited, "test")
					}
				}(raw)
			}
		}()

		var setMetadataCalls atomic.Int32
		computeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/instances/vm-poll"):
				_, _ = w.Write([]byte(`{"id":"70002","name":"vm-poll","metadata":{"fingerprint":"fp1","items":[]}}`))
			case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/setMetadata"):
				setMetadataCalls.Add(1)
				_, _ = w.Write([]byte(`{"name":"op-poll"}`))
			case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/operations/op-poll/wait"):
				_, _ = w.Write([]byte(`{"status":"DONE"}`))
			default:
				http.NotFound(w, r)
			}
		}))
		defer computeSrv.Close()

		tp := NewGCPTokenProvider()
		cfg := &config.GCPIAPConfig{Project: "proj-poll", Zone: "us-central1-a", Instance: "vm-poll", Account: "rob@example.com", SSHUser: "rob"}
		tp.storeCache(gcpTokenCacheKey(cfg), cachedGCPToken{token: "tok", email: "rob@example.com"})

		resolver := NewGCEResolver(tp)
		resolver.computeEndpoint = computeSrv.URL + "/"
		resolver.mu.Lock()
		resolver.cache[gceResolverCacheKey(cfg)] = &resolvedGCEInstance{
			Project:       "proj-poll",
			Zone:          "us-central1-a",
			Instance:      "vm-poll",
			InstanceID:    "70002",
			NIC:           "nic0",
			SSHUser:       "rob",
			PubKeyEntry:   pubLine,
			SagSigner:     sagSigner,
			Signers:       []ssh.Signer{sagSigner},
			GuestHostKeys: []ssh.PublicKey{hostSigner.PublicKey()},
			FetchedAt:     time.Now(),
		}
		resolver.mu.Unlock()

		pool := &iapSSHPool{
			tokens:              tp,
			resolver:            resolver,
			clients:             make(map[string]*iapSSHClientEntry),
			inflight:            make(map[string]*iapDialCall),
			metadataRetryDelays: []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond},
			dialIAP: func(ctx context.Context, _ IAPDialConfig) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "tcp", ln.Addr().String())
			},
			collectAgentSigners: func() ([]ssh.Signer, io.Closer) { return nil, nil },
		}

		entry, err := pool.acquireClient(context.Background(), cfg, 22)
		if err != nil {
			t.Fatalf("acquireClient failed after metadata polling: %v", err)
		}
		if setMetadataCalls.Load() != 1 {
			t.Fatalf("setMetadataCalls = %d, want 1", setMetadataCalls.Load())
		}
		if sshAttempts.Load() != 3 {
			t.Fatalf("sshAttempts = %d, want 3", sshAttempts.Load())
		}
		pool.evictByConfig(cfg, 22)
		_ = entry
	})

	t.Run("wraps pushErr and ProjectsGetErr into returned SSH auth error", func(t *testing.T) {
		authErr := errors.New("ssh: unable to authenticate")
		pushErr := errors.New("403 compute.instances.setMetadata denied")
		projErr := errors.New("403 compute.projects.get denied")

		wrapped := wrapIAPAuthError(authErr, pushErr, projErr)
		if !errors.Is(wrapped, authErr) || !errors.Is(wrapped, pushErr) {
			t.Fatalf("wrapped error must preserve both authErr and pushErr: %v", wrapped)
		}
		if !strings.Contains(wrapped.Error(), "compute.projects.get") {
			t.Fatalf("wrapped error missing ProjectsGetErr hint: %v", wrapped)
		}
	})
}
