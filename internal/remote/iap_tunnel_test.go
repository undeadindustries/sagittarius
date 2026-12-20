package remote

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/crypto/ssh"

	"github.com/undeadindustries/sagittarius/internal/config"
)

// testWSConn adapts coder/websocket.Conn to a compact helper for mock IAP
// relay servers in this test file.
type testWSConn struct {
	*websocket.Conn
}

func (c *testWSConn) ReadMessage() (websocket.MessageType, []byte, error) {
	return c.Read(context.Background())
}

func (c *testWSConn) WriteMessage(mt websocket.MessageType, data []byte) error {
	return c.Write(context.Background(), mt, data)
}

func (c *testWSConn) Close() error {
	return c.CloseNow()
}

type testWSUpgrader struct {
	Subprotocols []string
}

func (u testWSUpgrader) Upgrade(w http.ResponseWriter, r *http.Request, _ http.Header) (*testWSConn, error) {
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		Subprotocols:       u.Subprotocols,
		InsecureSkipVerify: true,
	})
	if err != nil {
		return nil, err
	}
	ws.SetReadLimit(1 << 20)
	return &testWSConn{Conn: ws}, nil
}

func encodeIAPTestFrame(tag uint16, payload []byte) []byte {
	switch tag {
	case iapTagConnectSuccessSID, iapTagData:
		out := make([]byte, 6+len(payload))
		binary.BigEndian.PutUint16(out[0:2], tag)
		binary.BigEndian.PutUint32(out[2:6], uint32(len(payload)))
		copy(out[6:], payload)
		return out
	case iapTagReconnectSuccessAck, iapTagAck:
		out := make([]byte, 10)
		binary.BigEndian.PutUint16(out[0:2], tag)
		copy(out[2:10], payload)
		return out
	default:
		return nil
	}
}

func TestIAPDialAndReconnectReplayWithMultiplexedSSH(t *testing.T) {
	t.Parallel()

	// Generate an SSH server host key and client user key for an end-to-end
	// multiplexed SSH test directly over our mock IAP v4 relay.
	_, serverPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	hostSigner, err := ssh.NewSignerFromKey(serverPriv)
	if err != nil {
		t.Fatal(err)
	}
	_, clientPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	clientSigner, err := ssh.NewSignerFromKey(clientPriv)
	if err != nil {
		t.Fatal(err)
	}

	sshCfg := &ssh.ServerConfig{
		PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if keysEqual(key, clientSigner.PublicKey()) {
				return &ssh.Permissions{}, nil
			}
			return nil, errors.New("unauthorized test key")
		},
	}
	sshCfg.AddHostKey(hostSigner)

	backendListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = backendListener.Close() }()

	// Background SSH server answering `echo <n>` or echoing stdin cleanly.
	go func() {
		for {
			rawConn, aErr := backendListener.Accept()
			if aErr != nil {
				return
			}
			go func(nc net.Conn) {
				defer func() { _ = nc.Close() }()
				sConn, chans, reqs, sErr := ssh.NewServerConn(nc, sshCfg)
				if sErr != nil {
					return
				}
				defer func() { _ = sConn.Close() }()
				go ssh.DiscardRequests(reqs)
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
							if req.Type == "exec" && len(req.Payload) >= 4 {
								cmdLen := binary.BigEndian.Uint32(req.Payload[:4])
								cmd := ""
								if int(4+cmdLen) <= len(req.Payload) {
									cmd = string(req.Payload[4 : 4+cmdLen])
								}
								_ = req.Reply(true, nil)
								switch {
								case strings.HasPrefix(cmd, "echo "):
									_, _ = io.WriteString(c, strings.TrimPrefix(cmd, "echo ")+"\n")
								case cmd == "cat-upper":
									raw, _ := io.ReadAll(c)
									_, _ = c.Write(bytes.ToUpper(raw))
								default:
									_, _ = io.WriteString(c, "ok:"+cmd)
								}
								_, _ = c.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
								return
							}
							if req.WantReply {
								_ = req.Reply(false, nil)
							}
						}
					}(ch, cReqs)
				}
			}(rawConn)
		}
	}()

	// Mock IAP v4 relay bridging to backendListener; after 1st auth & first command
	// we force a 4004 close to exercise token invalidation + /v4/reconnect + frame replay.
	upgrader := testWSUpgrader{
		Subprotocols: []string{iapSubprotocol},
	}

	var (
		mu             sync.Mutex
		backendConn    net.Conn
		serverAcked    uint64
		totalToClient  uint64
		clientAcked    uint64
		connectCount   atomic.Int32
		reconnectCount atomic.Int32
		invalidated    atomic.Int32
		wsMu           sync.Mutex
		activeWS       *testWSConn
	)

	relaySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/v4/connect"):
			if r.Header.Get("Origin") != iapOriginHeader {
				http.Error(w, "bad origin", http.StatusBadRequest)
				return
			}
			auth := r.Header.Get("Authorization")
			if auth != "Bearer token-gen-1" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			ws, uErr := upgrader.Upgrade(w, r, nil)
			if uErr != nil {
				return
			}
			connectCount.Add(1)
			bc, dErr := net.Dial("tcp", backendListener.Addr().String())
			if dErr != nil {
				_ = ws.Close()
				return
			}
			mu.Lock()
			backendConn = bc
			activeWS = ws
			mu.Unlock()

			wsMu.Lock()
			_ = ws.WriteMessage(websocket.MessageBinary, encodeIAPTestFrame(iapTagConnectSuccessSID, []byte("sid-test-1")))
			wsMu.Unlock()

			// Forward backend -> client.
			go func(curWS *testWSConn) {
				buf := make([]byte, 8192)
				for {
					n, rErr := bc.Read(buf)
					if n > 0 {
						chunk := append([]byte(nil), buf[:n]...)
						wsMu.Lock()
						mu.Lock()
						targetWS := activeWS
						totalToClient += uint64(len(chunk))
						mu.Unlock()
						if targetWS != nil {
							_ = targetWS.WriteMessage(websocket.MessageBinary, encodeIAPTestFrame(iapTagData, chunk))
						}
						wsMu.Unlock()
					}
					if rErr != nil {
						return
					}
				}
			}(ws)

			// Read client -> backend.
			for {
				mt, payload, rErr := ws.ReadMessage()
				if rErr != nil {
					return
				}
				if mt != websocket.MessageBinary || len(payload) < 2 {
					continue
				}
				tag := binary.BigEndian.Uint16(payload[:2])
				switch tag {
				case iapTagData:
					data, _, _ := decodeIAPVarBytes(payload[2:])
					_, _ = bc.Write(data)
					mu.Lock()
					serverAcked += uint64(len(data))
					ackedNow := serverAcked
					mu.Unlock()
					var ackBuf [8]byte
					binary.BigEndian.PutUint64(ackBuf[:], ackedNow)
					wsMu.Lock()
					_ = ws.WriteMessage(websocket.MessageBinary, encodeIAPTestFrame(iapTagAck, ackBuf[:]))
					wsMu.Unlock()
				case iapTagAck:
					val, _, _ := decodeIAPUint64(payload[2:])
					mu.Lock()
					clientAcked = val
					mu.Unlock()
				}
			}

		case strings.HasSuffix(r.URL.Path, "/v4/reconnect"):
			if r.URL.Query().Get("sid") != "sid-test-1" {
				http.Error(w, "unknown sid", http.StatusBadRequest)
				return
			}
			// Require fresh token after 4004 invalidation.
			if r.Header.Get("Authorization") != "Bearer token-gen-2" {
				http.Error(w, "stale token reused", http.StatusUnauthorized)
				return
			}
			ws, uErr := upgrader.Upgrade(w, r, nil)
			if uErr != nil {
				return
			}
			reconnectCount.Add(1)
			mu.Lock()
			activeWS = ws
			acked := serverAcked
			bc := backendConn
			mu.Unlock()

			var ackBuf [8]byte
			binary.BigEndian.PutUint64(ackBuf[:], acked)
			wsMu.Lock()
			_ = ws.WriteMessage(websocket.MessageBinary, encodeIAPTestFrame(iapTagReconnectSuccessAck, ackBuf[:]))
			wsMu.Unlock()

			for {
				mt, payload, rErr := ws.ReadMessage()
				if rErr != nil {
					return
				}
				if mt != websocket.MessageBinary || len(payload) < 2 {
					continue
				}
				tag := binary.BigEndian.Uint16(payload[:2])
				switch tag {
				case iapTagData:
					data, _, _ := decodeIAPVarBytes(payload[2:])
					_, _ = bc.Write(data)
					mu.Lock()
					serverAcked += uint64(len(data))
					ackedNow := serverAcked
					mu.Unlock()
					var b [8]byte
					binary.BigEndian.PutUint64(b[:], ackedNow)
					wsMu.Lock()
					_ = ws.WriteMessage(websocket.MessageBinary, encodeIAPTestFrame(iapTagAck, b[:]))
					wsMu.Unlock()
				case iapTagAck:
					val, _, _ := decodeIAPUint64(payload[2:])
					mu.Lock()
					clientAcked = val
					mu.Unlock()
				}
			}
		}
	}))
	defer func() {
		mu.Lock()
		if backendConn != nil {
			_ = backendConn.Close()
		}
		mu.Unlock()
		relaySrv.Close()
	}()

	wsBaseURL := "ws" + strings.TrimPrefix(relaySrv.URL, "http") + "/v4"
	var tokenGen atomic.Int32
	tokenGen.Store(1)

	// Build a custom pooled client using our mock IAP relay + pre-resolved GCE config.
	pool := &iapSSHPool{
		tokens:   NewGCPTokenProvider(),
		resolver: NewGCEResolver(nil),
		clients:  make(map[string]*iapSSHClientEntry),
		dialIAP: func(ctx context.Context, cfg IAPDialConfig) (net.Conn, error) {
			cfg.BaseURL = wsBaseURL
			cfg.TokenFunc = func(context.Context) (string, error) {
				return "token-gen-" + strconv.Itoa(int(tokenGen.Load())), nil
			}
			cfg.InvalidateToken = func() {
				invalidated.Add(1)
				tokenGen.Store(2)
			}
			return DialIAP(ctx, cfg)
		},
	}

	iapCfg := &config.GCPIAPConfig{
		Project:  "example-proj-123",
		Zone:     "us-central1-a",
		Instance: "worker-vm-01",
		SSHUser:  "alice",
	}
	resKey := gceResolverCacheKey(iapCfg)
	pool.resolver.mu.Lock()
	pool.resolver.cache[resKey] = &resolvedGCEInstance{
		Project:        iapCfg.Project,
		Zone:           iapCfg.Zone,
		Instance:       iapCfg.Instance,
		InstanceID:     "999000111",
		NIC:            "nic0",
		SSHUser:        "alice",
		OSLoginEnabled: true,
		Signers:        []ssh.Signer{clientSigner},
		GuestHostKeys:  []ssh.PublicKey{hostSigner.PublicKey()},
		FetchedAt:      time.Now(),
	}
	pool.resolver.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// 1. First ExecSSH over initial WS connection.
	out1, _, err := execIAPSSHWithPool(ctx, pool, SSHDialOptions{
		IAP:           iapCfg,
		RemoteCommand: "echo hello-iap",
	}, nil)
	if err != nil {
		t.Fatalf("exec 1 failed: %v", err)
	}
	if strings.TrimSpace(out1) != "hello-iap" {
		t.Fatalf("exec 1 stdout = %q, want hello-iap", out1)
	}

	// 2. Inject WebSocket close 4004 (OAuth reauth required) while the multiplexed
	// *ssh.Client stays alive!
	wsMu.Lock()
	mu.Lock()
	curWS := activeWS
	mu.Unlock()
	if curWS != nil {
		_ = curWS.Conn.Close(websocket.StatusCode(iapCloseReauthReq), "token expired")
	}
	wsMu.Unlock()

	// Give readLoop a moment to observe 4004 and trigger transparent /v4/reconnect.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if reconnectCount.Load() >= 1 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if reconnectCount.Load() < 1 {
		t.Fatalf("expected /v4/reconnect to be invoked after close 4004 (connects=%d, invalidated=%d)", connectCount.Load(), invalidated.Load())
	}
	if invalidated.Load() == 0 {
		t.Fatal("expected InvalidateToken callback on 4004 reconnect")
	}

	// 3. Second ExecSSH + large (>64 KiB) StartSSH stream reuse the SAME SSH client
	// transparently across the reconnected IAP tunnel.
	bigPayload := bytes.Repeat([]byte("abc12345"), 9000) // 72 KiB (> 4x 16 KiB frame cap)
	stream, err := startIAPSSHWithPool(ctx, pool, SSHDialOptions{
		IAP:           iapCfg,
		RemoteCommand: "cat-upper",
	})
	if err != nil {
		t.Fatalf("startIAPSSHWithPool after reconnect failed: %v", err)
	}
	go func() {
		_, _ = stream.Write(bigPayload)
		_ = stream.stdin.Close()
	}()
	gotBig, err := io.ReadAll(stream)
	if err != nil {
		t.Fatalf("read big stream: %v", err)
	}
	_ = stream.Close()
	if !bytes.Equal(gotBig, bytes.ToUpper(bigPayload)) {
		t.Fatalf("large payload mismatch: got %d bytes, want %d", len(gotBig), len(bigPayload))
	}

	// Verify delayed ACK emitted by client after receiving > 32 KiB.
	waitAck := time.Now().Add(3 * time.Second)
	for time.Now().Before(waitAck) {
		mu.Lock()
		acked := clientAcked
		mu.Unlock()
		if acked > iapAckThreshold {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	finalAck := clientAcked
	mu.Unlock()
	if finalAck == 0 {
		t.Fatalf("expected non-zero delayed client ACK after >32KiB transfer")
	}
	if connectCount.Load() != 1 {
		t.Fatalf("expected 1 initial /v4/connect (multiplexed reuse), got %d", connectCount.Load())
	}

	pool.evictByConfig(iapCfg, 22)
}

func TestIAPErrorClassification(t *testing.T) {
	t.Parallel()

	// HTTP 403 -> ErrIAPAuthNonRetryable.
	forbidSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "forbidden", http.StatusForbidden)
	}))
	defer forbidSrv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_, err := DialIAP(ctx, IAPDialConfig{
		Project:   "example-proj-123",
		Zone:      "us-central1-a",
		Instance:  "worker-vm-01",
		BaseURL:   "ws" + strings.TrimPrefix(forbidSrv.URL, "http") + "/v4",
		TokenFunc: func(context.Context) (string, error) { return "tok", nil },
	})
	if !errors.Is(err, ErrIAPAuthNonRetryable) {
		t.Fatalf("expected ErrIAPAuthNonRetryable for 403, got %v", err)
	}

	// WS 4003 during handshake -> ErrIAPFirewallOrPort.
	upgrader := testWSUpgrader{
		Subprotocols: []string{iapSubprotocol},
	}
	denySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, uErr := upgrader.Upgrade(w, r, nil)
		if uErr != nil {
			return
		}
		_ = ws.Conn.Close(websocket.StatusCode(iapClosePortDenied), "port refused")
	}))
	defer denySrv.Close()

	_, err = DialIAP(ctx, IAPDialConfig{
		Project:   "example-proj-123",
		Zone:      "us-central1-a",
		Instance:  "worker-vm-01",
		Port:      22,
		BaseURL:   "ws" + strings.TrimPrefix(denySrv.URL, "http") + "/v4",
		TokenFunc: func(context.Context) (string, error) { return "tok", nil },
	})
	if !errors.Is(err, ErrIAPFirewallOrPort) {
		t.Fatalf("expected ErrIAPFirewallOrPort for 4003, got %v", err)
	}
}

func TestIAPConnRemoteAddrValidHostPort(t *testing.T) {
	t.Parallel()

	upgrader := testWSUpgrader{
		Subprotocols: []string{iapSubprotocol},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = ws.Close() }()
		_ = ws.WriteMessage(websocket.MessageBinary, encodeIAPTestFrame(iapTagConnectSuccessSID, []byte("sid-addr")))
		for {
			if _, _, err := ws.ReadMessage(); err != nil {
				return
			}
		}
	}))
	defer srv.Close()

	baseURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/v4"
	tests := []struct {
		name     string
		project  string
		zone     string
		instance string
		port     int
		wantHost string
		wantPort string
	}{
		{
			name:     "standard project",
			project:  "example-proj-123",
			zone:     "us-central1-a",
			instance: "worker-vm-01",
			port:     22,
			wantHost: "worker-vm-01.us-central1-a.example-proj-123.iap",
			wantPort: "22",
		},
		{
			name:     "domain-scoped project containing colon",
			project:  "example.com:legacy-proj",
			zone:     "us-west1-b",
			instance: "vm-2",
			port:     2222,
			wantHost: "vm-2.us-west1-b.example.com:legacy-proj.iap",
			wantPort: "2222",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			conn, err := DialIAP(ctx, IAPDialConfig{
				Project:   tc.project,
				Zone:      tc.zone,
				Instance:  tc.instance,
				Port:      tc.port,
				BaseURL:   baseURL,
				TokenFunc: func(context.Context) (string, error) { return "tok", nil },
			})
			if err != nil {
				t.Fatalf("DialIAP: %v", err)
			}
			defer func() { _ = conn.Close() }()

			host, port, err := net.SplitHostPort(conn.RemoteAddr().String())
			if err != nil {
				t.Fatalf("net.SplitHostPort(%q) failed: %v", conn.RemoteAddr().String(), err)
			}
			if host != tc.wantHost || port != tc.wantPort {
				t.Fatalf("SplitHostPort(%q) = (%q, %q), want (%q, %q)", conn.RemoteAddr().String(), host, port, tc.wantHost, tc.wantPort)
			}
		})
	}
}

func TestIAPStalePreReconnectACKIgnored(t *testing.T) {
	t.Parallel()

	upgrader := testWSUpgrader{
		Subprotocols: []string{iapSubprotocol},
	}

	reconnected := make(chan struct{})
	var (
		mu          sync.Mutex
		serverAcked uint64
		ws1         *testWSConn
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = ws.Close() }()

		switch {
		case strings.HasSuffix(r.URL.Path, "/v4/connect"):
			mu.Lock()
			ws1 = ws
			mu.Unlock()
			_ = ws.WriteMessage(websocket.MessageBinary, encodeIAPTestFrame(iapTagConnectSuccessSID, []byte("sid-stale-ack")))
			for {
				mt, payload, rErr := ws.ReadMessage()
				if rErr != nil {
					return
				}
				if mt != websocket.MessageBinary || len(payload) < 2 {
					continue
				}
				if binary.BigEndian.Uint16(payload[:2]) == iapTagData {
					data, _, _ := decodeIAPVarBytes(payload[2:])
					mu.Lock()
					serverAcked += uint64(len(data))
					acked := serverAcked
					mu.Unlock()
					var ackBuf [8]byte
					binary.BigEndian.PutUint64(ackBuf[:], acked)
					_ = ws.WriteMessage(websocket.MessageBinary, encodeIAPTestFrame(iapTagAck, ackBuf[:]))
					// Drop the first socket right after accepting the initial payload.
					_ = ws.Close()
					return
				}
			}

		case strings.HasSuffix(r.URL.Path, "/v4/reconnect"):
			mu.Lock()
			acked := serverAcked
			mu.Unlock()
			var ackBuf [8]byte
			binary.BigEndian.PutUint64(ackBuf[:], acked)
			_ = ws.WriteMessage(websocket.MessageBinary, encodeIAPTestFrame(iapTagReconnectSuccessAck, ackBuf[:]))
			select {
			case <-reconnected:
			default:
				close(reconnected)
			}
			// Echo subsequent DATA frames back to verify the tunnel stays healthy.
			for {
				mt, payload, rErr := ws.ReadMessage()
				if rErr != nil {
					return
				}
				if mt != websocket.MessageBinary || len(payload) < 2 {
					continue
				}
				if binary.BigEndian.Uint16(payload[:2]) == iapTagData {
					data, _, _ := decodeIAPVarBytes(payload[2:])
					_ = ws.WriteMessage(websocket.MessageBinary, encodeIAPTestFrame(iapTagData, data))
				}
			}
		}
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rawConn, err := DialIAP(ctx, IAPDialConfig{
		Project:   "example-proj-123",
		Zone:      "us-central1-a",
		Instance:  "worker-vm-01",
		Port:      22,
		BaseURL:   "ws" + strings.TrimPrefix(srv.URL, "http") + "/v4",
		TokenFunc: func(context.Context) (string, error) { return "tok", nil },
	})
	if err != nil {
		t.Fatalf("DialIAP: %v", err)
	}
	defer func() { _ = rawConn.Close() }()

	if _, err := rawConn.Write([]byte("initial-payload-16")); err != nil {
		t.Fatalf("initial Write: %v", err)
	}
	select {
	case <-reconnected:
	case <-ctx.Done():
		t.Fatal("timed out waiting for /v4/reconnect")
	}
	_ = ws1

	// Inject a stale pre-reconnect ACK with a smaller byte count than confirmed (18).
	// recordServerAck advances monotonically via CAS so stale smaller ACKs are
	// ignored without killing the reconnected tunnel.
	ic := rawConn.(*iapConn)
	ic.recordServerAck(1)

	// Send and read back a frame on gen=2 to prove the tunnel is still alive.
	want := []byte("post-reconnect-ok")
	if _, err := rawConn.Write(want); err != nil {
		t.Fatalf("post-reconnect Write failed: %v", err)
	}
	_ = rawConn.SetReadDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, len(want))
	if _, err := io.ReadFull(rawConn, buf); err != nil {
		t.Fatalf("post-reconnect Read failed (stale ACK killed tunnel?): %v", err)
	}
	if !bytes.Equal(buf, want) {
		t.Fatalf("echoed payload = %q, want %q", buf, want)
	}
}

func TestIAPCloseCancelsInFlightReconnectPromptly(t *testing.T) {
	t.Parallel()

	upgrader := testWSUpgrader{
		Subprotocols: []string{iapSubprotocol},
	}

	reconnectStarted := make(chan struct{})
	releaseReconnect := make(chan struct{})
	defer close(releaseReconnect)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/v4/connect"):
			ws, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			_ = ws.WriteMessage(websocket.MessageBinary, encodeIAPTestFrame(iapTagConnectSuccessSID, []byte("sid-cancel-close")))
			// Close immediately to force sendLoop into reconnect().
			_ = ws.Close()
		case strings.HasSuffix(r.URL.Path, "/v4/reconnect"):
			select {
			case <-reconnectStarted:
			default:
				close(reconnectStarted)
			}
			// Stall the reconnect handshake until either the client cancels or test ends.
			select {
			case <-r.Context().Done():
			case <-releaseReconnect:
			}
		}
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := DialIAP(ctx, IAPDialConfig{
		Project:   "example-proj-123",
		Zone:      "us-central1-a",
		Instance:  "worker-vm-01",
		Port:      22,
		BaseURL:   "ws" + strings.TrimPrefix(srv.URL, "http") + "/v4",
		TokenFunc: func(context.Context) (string, error) { return "tok", nil },
	})
	if err != nil {
		t.Fatalf("DialIAP: %v", err)
	}

	select {
	case <-reconnectStarted:
	case <-ctx.Done():
		t.Fatal("timed out waiting for reconnect() to start")
	}

	start := time.Now()
	if err := conn.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("Close() blocked for %s waiting on in-flight reconnect (expected prompt cancel)", elapsed)
	}
}

func TestIAPTunnelAckFloodDuringReconnectReplayNoDeadlock(t *testing.T) {
	t.Parallel()

	upgrader := testWSUpgrader{
		Subprotocols: []string{iapSubprotocol},
	}

	var (
		mu          sync.Mutex
		serverAcked uint64
		reconnected = make(chan struct{})
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = ws.Close() }()

		switch {
		case strings.HasSuffix(r.URL.Path, "/v4/connect"):
			_ = ws.WriteMessage(websocket.MessageBinary, encodeIAPTestFrame(iapTagConnectSuccessSID, []byte("sid-ack-flood")))
			// Read the first chunk, do NOT ack it, and drop the socket to force
			// reconnect replay with unconfirmed data.
			_, _, _ = ws.ReadMessage()
			_ = ws.Close()

		case strings.HasSuffix(r.URL.Path, "/v4/reconnect"):
			var ackBuf [8]byte
			binary.BigEndian.PutUint64(ackBuf[:], 0)
			_ = ws.WriteMessage(websocket.MessageBinary, encodeIAPTestFrame(iapTagReconnectSuccessAck, ackBuf[:]))
			select {
			case <-reconnected:
			default:
				close(reconnected)
			}

			var wsMu sync.Mutex
			// Flood 300 inbound iapTagAck frames concurrently while reading
			// replayed DATA frames — previously blocked readLoop on 1-buffered
			// reconnectCh and deadlocked sendLoop.
			for {
				mt, payload, rErr := ws.ReadMessage()
				if rErr != nil {
					return
				}
				if mt != websocket.MessageBinary || len(payload) < 2 {
					continue
				}
				if binary.BigEndian.Uint16(payload[:2]) == iapTagData {
					data, _, _ := decodeIAPVarBytes(payload[2:])
					mu.Lock()
					startAck := serverAcked
					serverAcked += uint64(len(data))
					endAck := serverAcked
					mu.Unlock()

					wsMu.Lock()
					for step := uint64(1); step <= 300; step++ {
						v := startAck + (uint64(len(data))*step)/300
						if v > endAck {
							v = endAck
						}
						var b [8]byte
						binary.BigEndian.PutUint64(b[:], v)
						_ = ws.WriteMessage(websocket.MessageBinary, encodeIAPTestFrame(iapTagAck, b[:]))
					}
					_ = ws.WriteMessage(websocket.MessageBinary, encodeIAPTestFrame(iapTagData, data))
					wsMu.Unlock()
				}
			}
		}
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := DialIAP(ctx, IAPDialConfig{
		Project:   "example-proj-123",
		Zone:      "us-central1-a",
		Instance:  "worker-vm-01",
		Port:      22,
		BaseURL:   "ws" + strings.TrimPrefix(srv.URL, "http") + "/v4",
		TokenFunc: func(context.Context) (string, error) { return "tok", nil },
	})
	if err != nil {
		t.Fatalf("DialIAP: %v", err)
	}
	defer func() { _ = conn.Close() }()

	// Write several chunks (total > 64 KiB) that must be replayed on reconnect.
	payload := bytes.Repeat([]byte("replay-flood-test-"), 4000)
	if _, err := conn.Write(payload); err != nil {
		t.Fatalf("Write: %v", err)
	}
	select {
	case <-reconnected:
	case <-ctx.Done():
		t.Fatal("timed out waiting for reconnect")
	}

	_ = conn.SetReadDeadline(time.Now().Add(8 * time.Second))
	got := make([]byte, len(payload))
	if _, err := io.ReadFull(conn, got); err != nil {
		t.Fatalf("ReadFull during ACK flood failed (deadlock?): %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("replayed payload mismatch (got %d bytes, want %d)", len(got), len(payload))
	}
}

func TestIAPTunnelHTTP401SingleRetryInitialAndReconnect(t *testing.T) {
	t.Parallel()

	upgrader := testWSUpgrader{
		Subprotocols: []string{iapSubprotocol},
	}

	t.Run("initial dial retries once on HTTP 401 after InvalidateToken", func(t *testing.T) {
		var attempts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attempts.Add(1)
			if r.Header.Get("Authorization") != "Bearer fresh-token" {
				http.Error(w, "expired", http.StatusUnauthorized)
				return
			}
			ws, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer func() { _ = ws.Close() }()
			_ = ws.WriteMessage(websocket.MessageBinary, encodeIAPTestFrame(iapTagConnectSuccessSID, []byte("sid-401-ok")))
			for {
				if _, _, err := ws.ReadMessage(); err != nil {
					return
				}
			}
		}))
		defer srv.Close()

		var tokenVal atomic.Value
		tokenVal.Store("stale-token")
		var invalidated atomic.Int32

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn, err := DialIAP(ctx, IAPDialConfig{
			Project:  "proj",
			Zone:     "us-central1-a",
			Instance: "vm-1",
			BaseURL:  "ws" + strings.TrimPrefix(srv.URL, "http") + "/v4",
			TokenFunc: func(context.Context) (string, error) {
				return tokenVal.Load().(string), nil
			},
			InvalidateToken: func() {
				invalidated.Add(1)
				tokenVal.Store("fresh-token")
			},
		})
		if err != nil {
			t.Fatalf("DialIAP failed after 401 retry: %v", err)
		}
		_ = conn.Close()
		if invalidated.Load() != 1 || attempts.Load() != 2 {
			t.Fatalf("invalidated=%d attempts=%d, want 1 and 2", invalidated.Load(), attempts.Load())
		}
	})

	t.Run("persistent HTTP 401 fails closed after single retry", func(t *testing.T) {
		var attempts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attempts.Add(1)
			http.Error(w, "always unauthorized", http.StatusUnauthorized)
		}))
		defer srv.Close()

		var invalidated atomic.Int32
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := DialIAP(ctx, IAPDialConfig{
			Project:   "proj",
			Zone:      "us-central1-a",
			Instance:  "vm-1",
			BaseURL:   "ws" + strings.TrimPrefix(srv.URL, "http") + "/v4",
			TokenFunc: func(context.Context) (string, error) { return "still-bad", nil },
			InvalidateToken: func() {
				invalidated.Add(1)
			},
		})
		if !errors.Is(err, ErrIAPAuthNonRetryable) {
			t.Fatalf("expected ErrIAPAuthNonRetryable, got %v", err)
		}
		if invalidated.Load() != 1 || attempts.Load() != 2 {
			t.Fatalf("invalidated=%d attempts=%d, want 1 and 2", invalidated.Load(), attempts.Load())
		}
	})

	t.Run("reconnect retries once on HTTP 401 after InvalidateToken", func(t *testing.T) {
		var reconnectAttempts atomic.Int32
		reconnected := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case strings.HasSuffix(r.URL.Path, "/v4/connect"):
				ws, err := upgrader.Upgrade(w, r, nil)
				if err != nil {
					return
				}
				_ = ws.WriteMessage(websocket.MessageBinary, encodeIAPTestFrame(iapTagConnectSuccessSID, []byte("sid-rec-401")))
				// Drop immediately to trigger reconnect without 4004 (so initial token is still cached).
				_ = ws.Close()
			case strings.HasSuffix(r.URL.Path, "/v4/reconnect"):
				reconnectAttempts.Add(1)
				if r.Header.Get("Authorization") != "Bearer refreshed-tok" {
					http.Error(w, "token expired", http.StatusUnauthorized)
					return
				}
				ws, err := upgrader.Upgrade(w, r, nil)
				if err != nil {
					return
				}
				defer func() { _ = ws.Close() }()
				var b [8]byte
				_ = ws.WriteMessage(websocket.MessageBinary, encodeIAPTestFrame(iapTagReconnectSuccessAck, b[:]))
				select {
				case <-reconnected:
				default:
					close(reconnected)
				}
				for {
					mt, payload, err := ws.ReadMessage()
					if err != nil {
						return
					}
					if mt == websocket.MessageBinary && len(payload) >= 2 && binary.BigEndian.Uint16(payload[:2]) == iapTagData {
						data, _, _ := decodeIAPVarBytes(payload[2:])
						_ = ws.WriteMessage(websocket.MessageBinary, encodeIAPTestFrame(iapTagData, data))
					}
				}
			}
		}))
		defer srv.Close()

		var tok atomic.Value
		tok.Store("initial-tok")
		var invalidated atomic.Int32

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn, err := DialIAP(ctx, IAPDialConfig{
			Project:  "proj",
			Zone:     "us-central1-a",
			Instance: "vm-1",
			BaseURL:  "ws" + strings.TrimPrefix(srv.URL, "http") + "/v4",
			TokenFunc: func(context.Context) (string, error) {
				return tok.Load().(string), nil
			},
			InvalidateToken: func() {
				invalidated.Add(1)
				tok.Store("refreshed-tok")
			},
		})
		if err != nil {
			t.Fatalf("DialIAP: %v", err)
		}
		defer func() { _ = conn.Close() }()

		select {
		case <-reconnected:
		case <-ctx.Done():
			t.Fatal("timed out waiting for reconnect after HTTP 401 retry")
		}
		if invalidated.Load() != 1 || reconnectAttempts.Load() != 2 {
			t.Fatalf("invalidated=%d reconnectAttempts=%d, want 1 and 2", invalidated.Load(), reconnectAttempts.Load())
		}

		want := []byte("alive-after-401")
		if _, err := conn.Write(want); err != nil {
			t.Fatalf("Write: %v", err)
		}
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		buf := make([]byte, len(want))
		if _, err := io.ReadFull(conn, buf); err != nil {
			t.Fatalf("ReadFull: %v", err)
		}
		if !bytes.Equal(buf, want) {
			t.Fatalf("got %q, want %q", buf, want)
		}
	})
}
