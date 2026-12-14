package remote

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"net"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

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
