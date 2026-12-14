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

	"github.com/gorilla/websocket"
	"golang.org/x/crypto/ssh"

	"github.com/undeadindustries/sagittarius/internal/config"
)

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
	upgrader := websocket.Upgrader{
		Subprotocols: []string{iapSubprotocol},
		CheckOrigin:  func(*http.Request) bool { return true },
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
		activeWS       *websocket.Conn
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
			_ = ws.WriteMessage(websocket.BinaryMessage, encodeIAPTestFrame(iapTagConnectSuccessSID, []byte("sid-test-1")))
			wsMu.Unlock()

			// Forward backend -> client.
			go func(curWS *websocket.Conn) {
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
							_ = targetWS.WriteMessage(websocket.BinaryMessage, encodeIAPTestFrame(iapTagData, chunk))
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
				if mt != websocket.BinaryMessage || len(payload) < 2 {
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
					_ = ws.WriteMessage(websocket.BinaryMessage, encodeIAPTestFrame(iapTagAck, ackBuf[:]))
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
			_ = ws.WriteMessage(websocket.BinaryMessage, encodeIAPTestFrame(iapTagReconnectSuccessAck, ackBuf[:]))
			wsMu.Unlock()

			for {
				mt, payload, rErr := ws.ReadMessage()
				if rErr != nil {
					return
				}
				if mt != websocket.BinaryMessage || len(payload) < 2 {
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
					_ = ws.WriteMessage(websocket.BinaryMessage, encodeIAPTestFrame(iapTagAck, b[:]))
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
		_ = curWS.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(iapCloseReauthReq, "token expired"), time.Now().Add(time.Second))
		_ = curWS.Close()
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
	upgrader := websocket.Upgrader{
		Subprotocols: []string{iapSubprotocol},
		CheckOrigin:  func(*http.Request) bool { return true },
	}
	denySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, uErr := upgrader.Upgrade(w, r, nil)
		if uErr != nil {
			return
		}
		_ = ws.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(iapClosePortDenied, "port refused"), time.Now().Add(time.Second))
		_ = ws.Close()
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
