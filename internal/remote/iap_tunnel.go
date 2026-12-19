package remote

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"

	"github.com/undeadindustries/sagittarius/internal/version"
)

const (
	iapDefaultBaseURL   = "wss://tunnel.cloudproxy.app/v4"
	iapSubprotocol      = "relay.tunnel.cloudproxy.app"
	iapOriginHeader     = "bot:iap-tunneler"
	iapMaxDataFrameSize = 16384
	iapAckThreshold     = 2 * iapMaxDataFrameSize // 32 KiB delayed ACK window
	iapOutboundQueueCap = 64

	iapTagConnectSuccessSID   uint16 = 0x0001
	iapTagReconnectSuccessAck uint16 = 0x0002
	iapTagData                uint16 = 0x0004
	iapTagAck                 uint16 = 0x0007

	iapClosePortDenied  = 4003
	iapCloseReauthReq   = 4004
	iapDialHandshakeMax = 30 * time.Second
	iapWriteWait        = 15 * time.Second
	iapReconnectMaxWait = 90 * time.Second
	iapReconnectInit    = 500 * time.Millisecond
	iapReconnectCap     = 10 * time.Second
)

var (
	// ErrIAPAuthNonRetryable marks OAuth/IAM failures (HTTP 401/403 or invalid_grant)
	// that retrying cannot resolve.
	ErrIAPAuthNonRetryable = errors.New("iap authentication/permission error")
	// ErrIAPFirewallOrPort marks WebSocket close 4003 (target VM port unreachable
	// or VPC firewall missing 35.235.240.0/20 -> TCP port).
	ErrIAPFirewallOrPort = errors.New("iap failed to reach target VM port")
)

// IAPDialConfig configures an in-process Google Cloud IAP v4 TCP tunnel.
type IAPDialConfig struct {
	Project         string
	Zone            string
	Instance        string
	NIC             string
	Port            int
	UserAgent       string
	BaseURL         string // optional override for offline tests (e.g. ws://127.0.0.1:.../v4)
	TokenFunc       func(ctx context.Context) (string, error)
	InvalidateToken func() // optional callback invoked before reconnecting after close 4004
	Dialer          *websocket.Dialer
}

type iapAddr struct {
	label string
}

func (a iapAddr) Network() string { return "gcp-iap" }
func (a iapAddr) String() string  { return a.label }

type iapReconnectSignal struct {
	gen  uint64
	code int
	err  error
}

// iapConn implements net.Conn over Google Cloud's Identity-Aware Proxy v4
// WebSocket relay (`relay.tunnel.cloudproxy.app`). It maintains a single
// dedicated writer goroutine so Gorilla WebSocket write serialization is
// guaranteed, buffers unconfirmed outbound DATA payloads for lossless
// `/v4/reconnect` replay, and exposes standard net.Conn deadlines.
type iapConn struct {
	cfg        IAPDialConfig
	sid        string
	localAddr  net.Addr
	remoteAddr net.Addr

	readMu       sync.Mutex
	readCond     *sync.Cond
	rxBuf        bytes.Buffer
	rxTotal      uint64
	rxAcked      uint64
	rxClosed     bool
	readErr      error
	readDeadline time.Time
	readTimer    *time.Timer

	stateMu       sync.Mutex
	closed        bool
	fatalErr      error
	writeDeadline time.Time

	connCtx     context.Context
	connCancel  context.CancelFunc
	closedCh    chan struct{}
	closeOnce   sync.Once
	outboundCh  chan []byte
	ackCh       chan struct{}
	serverAck   atomic.Uint64
	serverAckCh chan struct{}
	reconnectCh chan iapReconnectSignal
	sendDoneCh  chan struct{}
}

// DialIAP opens a bidirectional stream to a GCE instance port via the Google
// Cloud IAP v4 TCP forwarding WebSocket relay and waits for CONNECT_SUCCESS_SID.
func DialIAP(ctx context.Context, cfg IAPDialConfig) (net.Conn, error) {
	if strings.TrimSpace(cfg.Project) == "" || strings.TrimSpace(cfg.Zone) == "" || strings.TrimSpace(cfg.Instance) == "" {
		return nil, errors.New("iap dial requires project, zone, and instance")
	}
	if cfg.TokenFunc == nil {
		return nil, errors.New("iap dial requires TokenFunc")
	}
	if strings.TrimSpace(cfg.NIC) == "" {
		cfg.NIC = "nic0"
	}
	if cfg.Port <= 0 {
		cfg.Port = 22
	}
	if strings.TrimSpace(cfg.UserAgent) == "" {
		cfg.UserAgent = "sagittarius/" + strings.TrimSpace(version.String())
	}

	ws, sid, firstRx, err := openInitialIAPWebSocket(ctx, cfg)
	if err != nil {
		return nil, err
	}

	connCtx, connCancel := context.WithCancel(context.Background())
	c := &iapConn{
		cfg:         cfg,
		sid:         sid,
		localAddr:   iapAddr{label: "local"},
		remoteAddr:  iapAddr{label: net.JoinHostPort(fmt.Sprintf("%s.%s.%s.iap", cfg.Instance, cfg.Zone, cfg.Project), strconv.Itoa(cfg.Port))},
		connCtx:     connCtx,
		connCancel:  connCancel,
		closedCh:    make(chan struct{}),
		outboundCh:  make(chan []byte, iapOutboundQueueCap),
		ackCh:       make(chan struct{}, 1),
		serverAckCh: make(chan struct{}, 1),
		reconnectCh: make(chan iapReconnectSignal, 1),
		sendDoneCh:  make(chan struct{}),
	}
	c.readCond = sync.NewCond(&c.readMu)
	if len(firstRx) > 0 {
		_, _ = c.rxBuf.Write(firstRx)
		c.rxTotal = uint64(len(firstRx))
	}

	go c.sendLoop(ws)
	return c, nil
}

func openInitialIAPWebSocket(ctx context.Context, cfg IAPDialConfig) (*websocket.Conn, string, []byte, error) {
	dialCtx, cancel := context.WithTimeout(ctx, iapDialHandshakeMax)
	defer cancel()

	connectURL, err := buildIAPURL(cfg.BaseURL, "connect", url.Values{
		"project":      {cfg.Project},
		"zone":         {cfg.Zone},
		"instance":     {cfg.Instance},
		"interface":    {cfg.NIC},
		"port":         {strconv.Itoa(cfg.Port)},
		"newWebsocket": {"True"},
	})
	if err != nil {
		return nil, "", nil, err
	}

	retried401 := false
	for {
		token, err := cfg.TokenFunc(dialCtx)
		if err != nil {
			return nil, "", nil, fmt.Errorf("acquire IAP token: %w", err)
		}

		ws, err := dialIAPWS(dialCtx, cfg, connectURL, token)
		if err != nil {
			if !retried401 && isIAPHTTPStatus(err, http.StatusUnauthorized) && cfg.InvalidateToken != nil {
				retried401 = true
				cfg.InvalidateToken()
				continue
			}
			return nil, "", nil, err
		}

		// Read frames until CONNECT_SUCCESS_SID arrives (or fail if closed/errored).
		sid, extra, err := awaitIAPConnectSID(dialCtx, ws, cfg.Port)
		if err != nil {
			_ = ws.Close()
			return nil, "", nil, err
		}
		return ws, sid, extra, nil
	}
}

func dialIAPWS(ctx context.Context, cfg IAPDialConfig, wsURL, token string) (*websocket.Conn, error) {
	dialer := cfg.Dialer
	if dialer == nil {
		dialer = &websocket.Dialer{
			Proxy:            http.ProxyFromEnvironment,
			HandshakeTimeout: iapDialHandshakeMax,
			Subprotocols:     []string{iapSubprotocol},
		}
	} else {
		cp := *dialer
		if len(cp.Subprotocols) == 0 {
			cp.Subprotocols = []string{iapSubprotocol}
		}
		dialer = &cp
	}

	headers := http.Header{}
	headers.Set("Authorization", "Bearer "+token)
	headers.Set("Origin", iapOriginHeader)
	headers.Set("User-Agent", cfg.UserAgent)

	// gorilla/websocket only honors ctx.Deadline() (not ctx cancellation) once
	// the underlying TCP socket is open and reading the HTTP upgrade response.
	// Track the dialed net.Conn and close it via context.AfterFunc so cancelling
	// ctx (e.g. from iapConn.Close) aborts an in-flight handshake immediately.
	var (
		connMu     sync.Mutex
		dialedConn net.Conn
	)
	stopCancel := context.AfterFunc(ctx, func() {
		connMu.Lock()
		nc := dialedConn
		connMu.Unlock()
		if nc != nil {
			_ = nc.Close()
		}
	})
	trackConn := func(nc net.Conn) net.Conn {
		connMu.Lock()
		dialedConn = nc
		connMu.Unlock()
		if ctx.Err() != nil {
			_ = nc.Close()
		}
		return nc
	}
	baseNetDial := dialer.NetDialContext
	if baseNetDial == nil {
		if dialer.NetDial != nil {
			nd := dialer.NetDial
			baseNetDial = func(_ context.Context, network, addr string) (net.Conn, error) {
				return nd(network, addr)
			}
		} else {
			baseNetDial = (&net.Dialer{}).DialContext
		}
	}
	dialer.NetDialContext = func(dCtx context.Context, network, addr string) (net.Conn, error) {
		nc, err := baseNetDial(dCtx, network, addr)
		if err != nil {
			return nil, err
		}
		return trackConn(nc), nil
	}
	if dialer.NetDialTLSContext != nil {
		baseTLSDial := dialer.NetDialTLSContext
		dialer.NetDialTLSContext = func(dCtx context.Context, network, addr string) (net.Conn, error) {
			nc, err := baseTLSDial(dCtx, network, addr)
			if err != nil {
				return nil, err
			}
			return trackConn(nc), nil
		}
	}

	ws, resp, err := dialer.DialContext(ctx, wsURL, headers)
	if !stopCancel() {
		if ws != nil {
			_ = ws.Close()
		}
		if err == nil {
			err = ctx.Err()
		}
		return nil, classifyIAPHandshakeError(resp, cfg.Project, cfg.Zone, cfg.Instance, err)
	}
	if err != nil {
		return nil, classifyIAPHandshakeError(resp, cfg.Project, cfg.Zone, cfg.Instance, err)
	}
	return ws, nil
}

type iapHTTPStatusError struct {
	statusCode int
	err        error
}

func (e iapHTTPStatusError) Error() string { return e.err.Error() }
func (e iapHTTPStatusError) Unwrap() error { return e.err }

func isIAPHTTPStatus(err error, statusCode int) bool {
	se, ok := errors.AsType[iapHTTPStatusError](err)
	return ok && se.statusCode == statusCode
}

func classifyIAPHandshakeError(resp *http.Response, project, zone, instance string, err error) error {
	if resp == nil {
		return fmt.Errorf("connect IAP relay for %s/%s/%s: %w", project, zone, instance, err)
	}
	var wrapped error
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		wrapped = fmt.Errorf("%w (HTTP %d for %s/%s/%s — check IAM role roles/iap.tunnelResourceAccessor): %w",
			ErrIAPAuthNonRetryable, resp.StatusCode, project, zone, instance, err)
	case http.StatusBadRequest, http.StatusNotFound:
		wrapped = fmt.Errorf("%w (HTTP %d for %s/%s/%s — verify project, zone, instance, and IAP permissions): %w",
			ErrIAPAuthNonRetryable, resp.StatusCode, project, zone, instance, err)
	default:
		wrapped = fmt.Errorf("connect IAP relay (HTTP %d) for %s/%s/%s: %w", resp.StatusCode, project, zone, instance, err)
	}
	return iapHTTPStatusError{statusCode: resp.StatusCode, err: wrapped}
}

func awaitIAPConnectSID(ctx context.Context, ws *websocket.Conn, port int) (string, []byte, error) {
	if deadline, ok := ctx.Deadline(); ok {
		_ = ws.SetReadDeadline(deadline)
	}
	defer func() { _ = ws.SetReadDeadline(time.Time{}) }()

	stopCancel := context.AfterFunc(ctx, func() {
		_ = ws.Close()
	})
	defer stopCancel()

	var buffered []byte
	for {
		mt, payload, err := ws.ReadMessage()
		if err != nil {
			if ctx.Err() != nil {
				return "", nil, classifyIAPCloseError(ctx.Err(), port, "await CONNECT_SUCCESS_SID")
			}
			return "", nil, classifyIAPCloseError(err, port, "await CONNECT_SUCCESS_SID")
		}
		if mt != websocket.BinaryMessage {
			continue
		}
		tag, body, err := decodeIAPTag(payload)
		if err != nil {
			return "", nil, fmt.Errorf("invalid IAP handshake frame: %w", err)
		}
		switch tag {
		case iapTagConnectSuccessSID:
			sidBytes, _, err := decodeIAPVarBytes(body)
			if err != nil {
				return "", nil, fmt.Errorf("invalid CONNECT_SUCCESS_SID frame: %w", err)
			}
			if !stopCancel() {
				return "", nil, classifyIAPCloseError(ctx.Err(), port, "await CONNECT_SUCCESS_SID")
			}
			return string(sidBytes), buffered, nil
		case iapTagData:
			data, _, err := decodeIAPVarBytes(body)
			if err != nil {
				return "", nil, fmt.Errorf("invalid early DATA frame: %w", err)
			}
			buffered = append(buffered, data...)
		default:
			return "", nil, fmt.Errorf("unexpected IAP subprotocol tag 0x%04x before CONNECT_SUCCESS_SID", tag)
		}
	}
}

func classifyIAPCloseError(err error, port int, stage string) error {
	if ce, ok := errors.AsType[*websocket.CloseError](err); ok {
		switch ce.Code {
		case iapClosePortDenied:
			return fmt.Errorf("%w (close 4003 reaching port %d: verify sshd is running and VPC ingress firewall allows 35.235.240.0/20 to TCP/%d): %s",
				ErrIAPFirewallOrPort, port, port, ce.Text)
		case iapCloseReauthReq:
			return fmt.Errorf("IAP relay requested reauthentication (close 4004): %s", ce.Text)
		}
		return fmt.Errorf("%s: IAP WebSocket closed (%d %s)", stage, ce.Code, ce.Text)
	}
	return fmt.Errorf("%s: %w", stage, err)
}

func buildIAPURL(baseOverride, endpoint string, query url.Values) (string, error) {
	base := strings.TrimSpace(baseOverride)
	if base == "" {
		base = iapDefaultBaseURL
	}
	u, err := url.Parse(base)
	if err != nil {
		return "", fmt.Errorf("invalid IAP relay base URL %q: %w", base, err)
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/" + endpoint
	u.RawQuery = query.Encode()
	return u.String(), nil
}

func encodeIAPDataFrame(payload []byte) []byte {
	frame := make([]byte, 6+len(payload))
	binary.BigEndian.PutUint16(frame[0:2], iapTagData)
	binary.BigEndian.PutUint32(frame[2:6], uint32(len(payload)))
	copy(frame[6:], payload)
	return frame
}

func encodeIAPAckFrame(totalBytes uint64) []byte {
	frame := make([]byte, 10)
	binary.BigEndian.PutUint16(frame[0:2], iapTagAck)
	binary.BigEndian.PutUint64(frame[2:10], totalBytes)
	return frame
}

func decodeIAPTag(raw []byte) (uint16, []byte, error) {
	if len(raw) < 2 {
		return 0, nil, io.ErrUnexpectedEOF
	}
	return binary.BigEndian.Uint16(raw[:2]), raw[2:], nil
}

func decodeIAPVarBytes(raw []byte) ([]byte, []byte, error) {
	if len(raw) < 4 {
		return nil, nil, io.ErrUnexpectedEOF
	}
	n := binary.BigEndian.Uint32(raw[:4])
	if uint64(len(raw)-4) < uint64(n) {
		return nil, nil, io.ErrUnexpectedEOF
	}
	return raw[4 : 4+n], raw[4+n:], nil
}

func decodeIAPUint64(raw []byte) (uint64, []byte, error) {
	if len(raw) < 8 {
		return 0, nil, io.ErrUnexpectedEOF
	}
	return binary.BigEndian.Uint64(raw[:8]), raw[8:], nil
}

func (c *iapConn) readLoop(ws *websocket.Conn, gen uint64) {
	for {
		mt, payload, err := ws.ReadMessage()
		if err != nil {
			code := 0
			if ce, ok := errors.AsType[*websocket.CloseError](err); ok {
				code = ce.Code
			}
			select {
			case c.reconnectCh <- iapReconnectSignal{gen: gen, code: code, err: err}:
			case <-c.closedCh:
			}
			return
		}
		if mt != websocket.BinaryMessage {
			continue
		}
		tag, body, err := decodeIAPTag(payload)
		if err != nil {
			c.failFatal(fmt.Errorf("decode IAP frame: %w", err))
			return
		}
		switch tag {
		case iapTagData:
			data, _, err := decodeIAPVarBytes(body)
			if err != nil {
				c.failFatal(fmt.Errorf("decode IAP DATA frame: %w", err))
				return
			}
			if len(data) == 0 {
				continue
			}
			needAck := false
			c.readMu.Lock()
			_, _ = c.rxBuf.Write(data)
			c.rxTotal += uint64(len(data))
			if c.rxTotal-c.rxAcked >= iapAckThreshold {
				needAck = true
			}
			c.readCond.Broadcast()
			c.readMu.Unlock()
			if needAck {
				select {
				case c.ackCh <- struct{}{}:
				default:
				}
			}
		case iapTagAck:
			ackBytes, _, err := decodeIAPUint64(body)
			if err != nil {
				c.failFatal(fmt.Errorf("decode IAP ACK frame: %w", err))
				return
			}
			c.recordServerAck(ackBytes)
		}
	}
}

// advanceServerAck monotonically raises c.serverAck to at least ackBytes and
// reports whether the value actually advanced.
func (c *iapConn) advanceServerAck(ackBytes uint64) bool {
	for {
		cur := c.serverAck.Load()
		if ackBytes <= cur {
			return false
		}
		if c.serverAck.CompareAndSwap(cur, ackBytes) {
			return true
		}
	}
}

// recordServerAck updates c.serverAck monotonically and notifies sendLoop
// without ever blocking readLoop on reconnect replay or TCP backpressure.
func (c *iapConn) recordServerAck(ackBytes uint64) {
	if !c.advanceServerAck(ackBytes) {
		return
	}
	select {
	case c.serverAckCh <- struct{}{}:
	default:
	}
}

func (c *iapConn) sendLoop(initialWS *websocket.Conn) {
	defer func() {
		if c.connCancel != nil {
			c.connCancel()
		}
		close(c.sendDoneCh)
	}()

	ws := initialWS
	var gen uint64 = 1
	go c.readLoop(ws, gen)

	var (
		unconfirmed [][]byte
		confirmed   uint64
	)

	confirmUpTo := func(ackBytes uint64) error {
		if ackBytes < confirmed {
			return fmt.Errorf("out-of-order IAP ACK %d < %d", ackBytes, confirmed)
		}
		toDrop := ackBytes - confirmed
		for toDrop > 0 && len(unconfirmed) > 0 {
			front := unconfirmed[0]
			if uint64(len(front)) > toDrop {
				unconfirmed[0] = front[toDrop:]
				confirmed += toDrop
				toDrop = 0
			} else {
				unconfirmed = unconfirmed[1:]
				confirmed += uint64(len(front))
				toDrop -= uint64(len(front))
			}
		}
		if toDrop > 0 {
			return fmt.Errorf("IAP ACK %d exceeds sent bytes", ackBytes)
		}
		return nil
	}

	writeFrame := func(frame []byte) error {
		_ = ws.SetWriteDeadline(time.Now().Add(iapWriteWait))
		return ws.WriteMessage(websocket.BinaryMessage, frame)
	}

	sendAckIfNeeded := func() error {
		c.readMu.Lock()
		rxTotal := c.rxTotal
		rxAcked := c.rxAcked
		c.readMu.Unlock()
		if rxTotal <= rxAcked {
			return nil
		}
		if err := writeFrame(encodeIAPAckFrame(rxTotal)); err != nil {
			return err
		}
		c.readMu.Lock()
		if rxTotal > c.rxAcked {
			c.rxAcked = rxTotal
		}
		c.readMu.Unlock()
		return nil
	}

	reconnect := func(cause error, code int) bool {
		if ws != nil {
			_ = ws.Close()
			ws = nil
		}
		if code == iapClosePortDenied {
			c.failFatal(classifyIAPCloseError(&websocket.CloseError{Code: code}, c.cfg.Port, "tunnel"))
			return false
		}
		if code == iapCloseReauthReq && c.cfg.InvalidateToken != nil {
			c.cfg.InvalidateToken()
		}
		deadline := time.Now().Add(iapReconnectMaxWait)
		backoff := iapReconnectInit
		lastErr := cause
		retried401 := false
		for {
			select {
			case <-c.closedCh:
				return false
			default:
			}
			rem := time.Until(deadline)
			if rem <= 0 {
				c.failFatal(fmt.Errorf("IAP tunnel reconnect timed out: %w", lastErr))
				return false
			}
			rCtx, rCancel := context.WithTimeout(c.connCtx, min(rem, iapDialHandshakeMax))
			newWS, acked, err := c.dialReconnect(rCtx)
			rCancel()
			if err == nil {
				if cErr := confirmUpTo(acked); cErr != nil {
					_ = newWS.Close()
					c.failFatal(cErr)
					return false
				}
				c.advanceServerAck(acked)
				ws = newWS
				gen++
				go c.readLoop(ws, gen)

				replayOK := true
				for _, chunk := range unconfirmed {
					if wErr := writeFrame(encodeIAPDataFrame(chunk)); wErr != nil {
						lastErr = wErr
						replayOK = false
						_ = ws.Close()
						ws = nil
						break
					}
				}
				if replayOK {
					return true
				}
			} else {
				if !retried401 && isIAPHTTPStatus(err, http.StatusUnauthorized) && c.cfg.InvalidateToken != nil {
					retried401 = true
					c.cfg.InvalidateToken()
					continue
				}
				lastErr = err
				if errors.Is(err, ErrIAPAuthNonRetryable) || errors.Is(err, ErrIAPFirewallOrPort) {
					c.failFatal(err)
					return false
				}
			}

			wait := min(backoff, time.Until(deadline))
			if wait <= 0 {
				continue
			}
			timer := time.NewTimer(wait)
			select {
			case <-c.closedCh:
				timer.Stop()
				return false
			case <-timer.C:
			}
			backoff = min(backoff*2, iapReconnectCap)
		}
	}

	// Periodic idle ACK ticker ensures small inbound transfers (such as interactive
	// keystrokes or RPC replies) are acknowledged before relay windows fill.
	ackTicker := time.NewTicker(2 * time.Second)
	defer ackTicker.Stop()

	for {
		select {
		case <-c.closedCh:
			if ws != nil {
				_ = ws.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(time.Second))
				_ = ws.Close()
			}
			return

		case <-c.serverAckCh:
			ackVal := c.serverAck.Load()
			if ackVal > confirmed {
				if err := confirmUpTo(ackVal); err != nil {
					c.failFatal(err)
					return
				}
			}

		case sig := <-c.reconnectCh:
			if sig.gen != gen {
				continue
			}
			if !reconnect(sig.err, sig.code) {
				return
			}

		case <-c.ackCh:
			if err := sendAckIfNeeded(); err != nil {
				if !reconnect(err, 0) {
					return
				}
			}

		case <-ackTicker.C:
			if err := sendAckIfNeeded(); err != nil {
				if !reconnect(err, 0) {
					return
				}
			}

		case chunk := <-c.outboundCh:
			if len(chunk) == 0 {
				continue
			}
			unconfirmed = append(unconfirmed, chunk)
			if err := writeFrame(encodeIAPDataFrame(chunk)); err != nil {
				if !reconnect(err, 0) {
					return
				}
			}
		}
	}
}

func (c *iapConn) dialReconnect(ctx context.Context) (*websocket.Conn, uint64, error) {
	token, err := c.cfg.TokenFunc(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("refresh IAP token for reconnect: %w", err)
	}
	c.readMu.Lock()
	rxTotal := c.rxTotal
	c.readMu.Unlock()

	recURL, err := buildIAPURL(c.cfg.BaseURL, "reconnect", url.Values{
		"sid":          {c.sid},
		"ack":          {strconv.FormatUint(rxTotal, 10)},
		"zone":         {c.cfg.Zone},
		"newWebsocket": {"True"},
	})
	if err != nil {
		return nil, 0, err
	}
	ws, err := dialIAPWS(ctx, c.cfg, recURL, token)
	if err != nil {
		return nil, 0, err
	}

	if deadline, ok := ctx.Deadline(); ok {
		_ = ws.SetReadDeadline(deadline)
	}
	defer func() { _ = ws.SetReadDeadline(time.Time{}) }()

	stopCancel := context.AfterFunc(ctx, func() {
		_ = ws.Close()
	})
	keepWS := false
	defer func() {
		if !keepWS {
			stopCancel()
			_ = ws.Close()
		}
	}()

	for {
		mt, payload, err := ws.ReadMessage()
		if err != nil {
			if ctx.Err() != nil {
				return nil, 0, classifyIAPCloseError(ctx.Err(), c.cfg.Port, "reconnect")
			}
			return nil, 0, classifyIAPCloseError(err, c.cfg.Port, "reconnect")
		}
		if mt != websocket.BinaryMessage {
			continue
		}
		tag, body, err := decodeIAPTag(payload)
		if err != nil {
			return nil, 0, fmt.Errorf("invalid IAP reconnect frame: %w", err)
		}
		if tag == iapTagReconnectSuccessAck {
			acked, _, err := decodeIAPUint64(body)
			if err != nil {
				return nil, 0, fmt.Errorf("invalid RECONNECT_SUCCESS_ACK: %w", err)
			}
			if !stopCancel() {
				return nil, 0, classifyIAPCloseError(ctx.Err(), c.cfg.Port, "reconnect")
			}
			keepWS = true
			return ws, acked, nil
		}
		if tag == iapTagData {
			data, _, err := decodeIAPVarBytes(body)
			if err == nil && len(data) > 0 {
				c.readMu.Lock()
				_, _ = c.rxBuf.Write(data)
				c.rxTotal += uint64(len(data))
				c.readCond.Broadcast()
				c.readMu.Unlock()
			}
			continue
		}
		return nil, 0, fmt.Errorf("unexpected tag 0x%04x on reconnect", tag)
	}
}

func (c *iapConn) failFatal(err error) {
	c.stateMu.Lock()
	if c.fatalErr == nil {
		c.fatalErr = err
	}
	c.stateMu.Unlock()

	c.readMu.Lock()
	if c.readErr == nil {
		c.readErr = err
	}
	c.rxClosed = true
	c.readCond.Broadcast()
	c.readMu.Unlock()

	c.closeOnce.Do(func() {
		if c.connCancel != nil {
			c.connCancel()
		}
		close(c.closedCh)
	})
}

func (c *iapConn) Read(p []byte) (int, error) {
	c.readMu.Lock()
	defer c.readMu.Unlock()

	for c.rxBuf.Len() == 0 {
		if c.readErr != nil {
			return 0, c.readErr
		}
		if c.rxClosed {
			return 0, io.EOF
		}
		if !c.readDeadline.IsZero() && !time.Now().Before(c.readDeadline) {
			return 0, iapTimeoutError{}
		}
		c.readCond.Wait()
	}
	return c.rxBuf.Read(p)
}

func (c *iapConn) Write(p []byte) (int, error) {
	total := len(p)
	if total == 0 {
		return 0, nil
	}
	for len(p) > 0 {
		n := min(len(p), iapMaxDataFrameSize)
		chunk := make([]byte, n)
		copy(chunk, p[:n])
		p = p[n:]

		c.stateMu.Lock()
		closed := c.closed
		fatal := c.fatalErr
		wd := c.writeDeadline
		c.stateMu.Unlock()
		if fatal != nil {
			return total - len(p) - n, fatal
		}
		if closed {
			return total - len(p) - n, net.ErrClosed
		}

		var dlTimer *time.Timer
		var dlCh <-chan time.Time
		if !wd.IsZero() {
			rem := time.Until(wd)
			if rem <= 0 {
				return total - len(p) - n, iapTimeoutError{}
			}
			dlTimer = time.NewTimer(rem)
			dlCh = dlTimer.C
		}

		select {
		case c.outboundCh <- chunk:
			if dlTimer != nil {
				dlTimer.Stop()
			}
		case <-c.closedCh:
			if dlTimer != nil {
				dlTimer.Stop()
			}
			c.stateMu.Lock()
			fErr := c.fatalErr
			c.stateMu.Unlock()
			if fErr != nil {
				return total - len(p) - n, fErr
			}
			return total - len(p) - n, net.ErrClosed
		case <-dlCh:
			return total - len(p) - n, iapTimeoutError{}
		}
	}
	return total, nil
}

func (c *iapConn) Close() error {
	c.stateMu.Lock()
	c.closed = true
	c.stateMu.Unlock()

	c.readMu.Lock()
	c.rxClosed = true
	if c.readTimer != nil {
		c.readTimer.Stop()
		c.readTimer = nil
	}
	c.readCond.Broadcast()
	c.readMu.Unlock()

	c.closeOnce.Do(func() {
		if c.connCancel != nil {
			c.connCancel()
		}
		close(c.closedCh)
	})
	<-c.sendDoneCh
	return nil
}

func (c *iapConn) LocalAddr() net.Addr  { return c.localAddr }
func (c *iapConn) RemoteAddr() net.Addr { return c.remoteAddr }

func (c *iapConn) SetDeadline(t time.Time) error {
	_ = c.SetReadDeadline(t)
	_ = c.SetWriteDeadline(t)
	return nil
}

func (c *iapConn) SetReadDeadline(t time.Time) error {
	c.readMu.Lock()
	defer c.readMu.Unlock()
	c.readDeadline = t
	if c.readTimer != nil {
		c.readTimer.Stop()
		c.readTimer = nil
	}
	if !t.IsZero() {
		d := time.Until(t)
		if d <= 0 {
			c.readCond.Broadcast()
		} else {
			c.readTimer = time.AfterFunc(d, func() {
				c.readMu.Lock()
				c.readCond.Broadcast()
				c.readMu.Unlock()
			})
		}
	}
	return nil
}

func (c *iapConn) SetWriteDeadline(t time.Time) error {
	c.stateMu.Lock()
	c.writeDeadline = t
	c.stateMu.Unlock()
	return nil
}

type iapTimeoutError struct{}

func (iapTimeoutError) Error() string   { return "i/o timeout" }
func (iapTimeoutError) Timeout() bool   { return true }
func (iapTimeoutError) Temporary() bool { return true }
