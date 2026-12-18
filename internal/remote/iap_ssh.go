package remote

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/undeadindustries/sagittarius/internal/config"
)

const (
	iapSSHHandshakeTimeout  = 25 * time.Second
	iapSSHKeepAliveInterval = 15 * time.Second
	iapSSHKeepAliveTimeout  = 10 * time.Second
	iapSSHKeepAliveMaxMiss  = 3
	maxIAPAuthSigners       = 4
)

var defaultMetadataRetryDelays = []time.Duration{
	1500 * time.Millisecond,
	2 * time.Second,
	3 * time.Second,
	4 * time.Second,
}

type iapDialCall struct {
	done  chan struct{}
	entry *iapSSHClientEntry
	err   error
}

type iapSSHClientEntry struct {
	key      string
	client   *ssh.Client
	doneCh   chan struct{}
	closeErr error
}

// iapSSHPool shares one multiplexed in-process *ssh.Client (over one IAP v4
// WebSocket tunnel) across concurrent StartSSH and ExecSSH operations to the
// same GCE VM instance.
type iapSSHPool struct {
	tokens   *GCPTokenProvider
	resolver *GCEResolver
	dialIAP  func(ctx context.Context, cfg IAPDialConfig) (net.Conn, error)

	// Optional test overrides; default to package constants/implementations when unset.
	keepAliveInterval   time.Duration
	keepAliveTimeout    time.Duration
	metadataRetryDelays []time.Duration
	collectAgentSigners func() ([]ssh.Signer, io.Closer)

	mu       sync.Mutex
	clients  map[string]*iapSSHClientEntry
	inflight map[string]*iapDialCall
}

var defaultIAPSSHPool = newIAPSSHPool()

func newIAPSSHPool() *iapSSHPool {
	tokens := NewGCPTokenProvider()
	return &iapSSHPool{
		tokens:   tokens,
		resolver: NewGCEResolver(tokens),
		dialIAP:  DialIAP,
		clients:  make(map[string]*iapSSHClientEntry),
		inflight: make(map[string]*iapDialCall),
	}
}

func iapClientPoolKey(cfg *config.GCPIAPConfig, port int) string {
	p := port
	if p <= 0 {
		p = 22
	}
	return strings.Join([]string{
		strings.TrimSpace(cfg.Project),
		strings.TrimSpace(cfg.Zone),
		strings.TrimSpace(cfg.Instance),
		strings.ToLower(strings.TrimSpace(cfg.Account)),
		strings.TrimSpace(cfg.SSHUser),
		normalizedIAPNIC(cfg.NIC),
		normalizedIAPCredentialsFile(cfg.CredentialsFile),
		strconv.Itoa(p),
	}, "\x00")
}

func (p *iapSSHPool) acquireClient(ctx context.Context, cfg *config.GCPIAPConfig, port int) (*iapSSHClientEntry, error) {
	key := iapClientPoolKey(cfg, port)
	for {
		p.mu.Lock()
		entry := p.clients[key]
		if entry != nil {
			select {
			case <-entry.doneCh:
				delete(p.clients, key)
				entry = nil
			default:
			}
		}
		if entry != nil {
			p.mu.Unlock()
			return entry, nil
		}
		if p.inflight == nil {
			p.inflight = make(map[string]*iapDialCall)
		}
		if call, waiting := p.inflight[key]; waiting {
			p.mu.Unlock()
			select {
			case <-call.done:
				if call.err != nil {
					if ctx.Err() == nil && (errors.Is(call.err, context.Canceled) || errors.Is(call.err, context.DeadlineExceeded)) {
						continue
					}
					return nil, call.err
				}
				return call.entry, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		call := &iapDialCall{done: make(chan struct{})}
		p.inflight[key] = call
		p.mu.Unlock()

		var dialEntry *iapSSHClientEntry
		var dialErr error
		func() {
			defer func() {
				call.entry = dialEntry
				call.err = dialErr
				p.mu.Lock()
				if p.inflight[key] == call {
					delete(p.inflight, key)
				}
				p.mu.Unlock()
				close(call.done)
			}()
			dialEntry, dialErr = p.dialAndStoreClient(ctx, key, cfg, port)
		}()
		return dialEntry, dialErr
	}
}

func (p *iapSSHPool) dialAndStoreClient(ctx context.Context, key string, cfg *config.GCPIAPConfig, port int) (*iapSSHClientEntry, error) {
	resolved, err := p.resolver.Resolve(ctx, cfg)
	if err != nil {
		return nil, err
	}
	portNum := normalizeIAPPort(port)

	client, err := p.dialSSHOverIAP(ctx, cfg, resolved, portNum, false)
	if err != nil && !resolved.OSLoginEnabled && isSSHAuthFailed(err) {
		// Legacy metadata mode fallback: push a 24-hour expiring google-ssh
		// metadata key and poll with bounded backoff for guest-agent sync.
		pushErr := p.resolver.PushExpiringInstanceSSHKey(ctx, cfg, resolved)
		if pushErr != nil {
			return nil, wrapIAPAuthError(err, pushErr, resolved.ProjectsGetErr)
		}
		delays := p.metadataRetryDelays
		if len(delays) == 0 {
			delays = defaultMetadataRetryDelays
		}
		for _, d := range delays {
			if d > 0 {
				timer := time.NewTimer(d)
				select {
				case <-timer.C:
				case <-ctx.Done():
					timer.Stop()
					return nil, ctx.Err()
				}
			}
			client, err = p.dialSSHOverIAP(ctx, cfg, resolved, portNum, true)
			if err == nil || !isSSHAuthFailed(err) {
				break
			}
		}
	}
	if err != nil {
		if isSSHAuthFailed(err) && resolved.ProjectsGetErr != nil {
			return nil, wrapIAPAuthError(err, nil, resolved.ProjectsGetErr)
		}
		return nil, err
	}

	newEntry := &iapSSHClientEntry{
		key:    key,
		client: client,
		doneCh: make(chan struct{}),
	}
	go p.monitorClient(newEntry)

	p.mu.Lock()
	if p.clients == nil {
		p.clients = make(map[string]*iapSSHClientEntry)
	}
	if cur := p.clients[key]; cur != nil {
		select {
		case <-cur.doneCh:
			p.clients[key] = newEntry
		default:
			p.mu.Unlock()
			_ = client.Close()
			return cur, nil
		}
	} else {
		p.clients[key] = newEntry
	}
	p.mu.Unlock()
	return newEntry, nil
}

func wrapIAPAuthError(authErr, pushErr, projectsGetErr error) error {
	switch {
	case pushErr != nil && projectsGetErr != nil:
		return fmt.Errorf("%w (fallback metadata ssh-key push failed: %w; note: compute.projects.get also failed so project-level enable-oslogin could not be verified: %v)",
			authErr, pushErr, projectsGetErr)
	case pushErr != nil:
		return fmt.Errorf("%w (fallback metadata ssh-key push failed: %w)", authErr, pushErr)
	case projectsGetErr != nil:
		return fmt.Errorf("%w (note: compute.projects.get failed so project-level enable-oslogin could not be verified: %v)",
			authErr, projectsGetErr)
	default:
		return authErr
	}
}

func (p *iapSSHPool) dialSSHOverIAP(
	ctx context.Context,
	cfg *config.GCPIAPConfig,
	res *resolvedGCEInstance,
	port int,
	preferSagKey bool,
) (*ssh.Client, error) {
	dialCtx, cancel := context.WithTimeout(ctx, iapSSHHandshakeTimeout)
	defer cancel()

	rawConn, err := p.dialIAP(dialCtx, IAPDialConfig{
		Project:  res.Project,
		Zone:     res.Zone,
		Instance: res.Instance,
		NIC:      res.NIC,
		Port:     port,
		TokenFunc: func(tCtx context.Context) (string, error) {
			return p.tokens.Token(tCtx, cfg)
		},
		InvalidateToken: func() {
			p.tokens.Invalidate(cfg)
		},
	})
	if err != nil {
		return nil, err
	}

	collectAgent := p.collectAgentSigners
	if collectAgent == nil {
		collectAgent = collectSSHAgentSigners
	}
	agentSigners, agentCloser := collectAgent()
	if agentCloser != nil {
		defer func() { _ = agentCloser.Close() }()
	}
	signers := orderIAPAuthSigners(res, agentSigners, preferSagKey)

	sshCfg := &ssh.ClientConfig{
		User: res.SSHUser,
		Auth: []ssh.AuthMethod{
			ssh.PublicKeys(signers...),
		},
		HostKeyAlgorithms: p.resolver.HostKeyAlgorithms(res, port),
		HostKeyCallback:   p.resolver.HostKeyCallback(res, port),
		Timeout:           iapSSHHandshakeTimeout,
	}

	targetAddr := net.JoinHostPort("compute."+res.InstanceID, strconv.Itoa(port))
	stopCancel := context.AfterFunc(dialCtx, func() {
		_ = rawConn.Close()
	})
	c, chans, reqs, err := ssh.NewClientConn(rawConn, targetAddr, sshCfg)
	if !stopCancel() {
		if c != nil {
			_ = c.Close()
		}
		_ = rawConn.Close()
		if err == nil {
			err = dialCtx.Err()
		}
		return nil, fmt.Errorf("SSH handshake over IAP (%s/%s/%s as %s): %w", res.Project, res.Zone, res.Instance, res.SSHUser, err)
	}
	if err != nil {
		_ = rawConn.Close()
		return nil, fmt.Errorf("SSH handshake over IAP (%s/%s/%s as %s): %w", res.Project, res.Zone, res.Instance, res.SSHUser, err)
	}
	return ssh.NewClient(c, chans, reqs), nil
}

// orderIAPAuthSigners orders and deduplicates SSH signers deterministically and
// caps the offered set at maxIAPAuthSigners so sshd's default MaxAuthTries=6
// never disconnects before GCE keys are attempted.
func orderIAPAuthSigners(res *resolvedGCEInstance, agentSigners []ssh.Signer, preferSagKey bool) []ssh.Signer {
	if res == nil {
		return nil
	}
	gceSigner := res.GCESigner
	if gceSigner == nil && res.GCEPubKey != nil {
		for _, as := range agentSigners {
			if as != nil && keysEqual(as.PublicKey(), res.GCEPubKey) {
				gceSigner = as
				break
			}
		}
	}

	seen := make(map[string]struct{}, maxIAPAuthSigners)
	out := make([]ssh.Signer, 0, maxIAPAuthSigners)
	add := func(s ssh.Signer) {
		if s == nil || s.PublicKey() == nil || len(out) >= maxIAPAuthSigners {
			return
		}
		k := string(s.PublicKey().Marshal())
		if _, exists := seen[k]; exists {
			return
		}
		seen[k] = struct{}{}
		out = append(out, s)
	}

	if preferSagKey || res.OSLoginEnabled {
		add(res.SagSigner)
		add(gceSigner)
	} else {
		add(gceSigner)
		add(res.SagSigner)
	}
	for _, s := range res.Signers {
		add(s)
	}
	for _, as := range agentSigners {
		add(as)
	}
	return out
}

func (p *iapSSHPool) monitorClient(entry *iapSSHClientEntry) {
	missed := 0
	interval := p.keepAliveInterval
	if interval <= 0 {
		interval = iapSSHKeepAliveInterval
	}
	probeTimeout := p.keepAliveTimeout
	if probeTimeout <= 0 {
		probeTimeout = iapSSHKeepAliveTimeout
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	defer close(entry.doneCh)

	waitErrCh := make(chan error, 1)
	go func() {
		waitErrCh <- entry.client.Wait()
	}()

	for {
		select {
		case err := <-waitErrCh:
			entry.closeErr = err
			p.evict(entry)
			return
		case <-ticker.C:
			probeCh := make(chan error, 1)
			go func() {
				_, _, err := entry.client.SendRequest("keepalive@openssh.com", true, nil)
				probeCh <- err
			}()
			timer := time.NewTimer(probeTimeout)
			var probeErr error
			select {
			case err := <-waitErrCh:
				timer.Stop()
				entry.closeErr = err
				p.evict(entry)
				return
			case probeErr = <-probeCh:
				timer.Stop()
			case <-timer.C:
				probeErr = fmt.Errorf("IAP SSH keepalive timed out after %s", probeTimeout)
			}
			if probeErr != nil {
				missed++
				if missed >= iapSSHKeepAliveMaxMiss {
					_ = entry.client.Close()
					entry.closeErr = probeErr
					p.evict(entry)
					return
				}
			} else {
				missed = 0
			}
		}
	}
}

func (p *iapSSHPool) evictByConfig(cfg *config.GCPIAPConfig, port int) {
	if cfg == nil {
		return
	}
	key := iapClientPoolKey(cfg, port)
	p.mu.Lock()
	entry := p.clients[key]
	if entry != nil {
		delete(p.clients, key)
	}
	p.mu.Unlock()
	if entry != nil {
		_ = entry.client.Close()
	}
	p.resolver.Invalidate(cfg)
	p.tokens.Invalidate(cfg)
}

// EvictIAPClient closes any pooled multiplexed SSH client and clears cached
// GCE/token state matching (cfg, port) after host configuration changes or
// removal.
func EvictIAPClient(cfg *config.GCPIAPConfig, port int) {
	defaultIAPSSHPool.evictByConfig(cfg, port)
}

func (p *iapSSHPool) evict(entry *iapSSHClientEntry) {
	p.mu.Lock()
	if p.clients[entry.key] == entry {
		delete(p.clients, entry.key)
	}
	p.mu.Unlock()
}

func isSSHAuthFailed(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unable to authenticate") ||
		strings.Contains(msg, "no supported methods remain") ||
		strings.Contains(msg, "too many authentication failures")
}

func startIAPSSHWithPool(ctx context.Context, pool *iapSSHPool, opts SSHDialOptions) (*SSHStream, error) {
	if opts.IAP == nil {
		return nil, errors.New("startIAPSSH requires IAP configuration")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	entry, err := pool.acquireClient(ctx, opts.IAP, opts.Port)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sess, err := entry.client.NewSession()
	if err != nil {
		// Stale multiplexed client: evict and retry once with a fresh IAP tunnel.
		pool.evict(entry)
		_ = entry.client.Close()
		entry, err = pool.acquireClient(ctx, opts.IAP, opts.Port)
		if err != nil {
			return nil, err
		}
		sess, err = entry.client.NewSession()
		if err != nil {
			return nil, fmt.Errorf("open IAP SSH session: %w", err)
		}
	}

	stdin, err := sess.StdinPipe()
	if err != nil {
		_ = sess.Close()
		return nil, fmt.Errorf("ssh session stdin pipe: %w", err)
	}
	stdout, err := sess.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		_ = sess.Close()
		return nil, fmt.Errorf("ssh session stdout pipe: %w", err)
	}
	stderr := newRingBuffer(stderrRingCap)
	sess.Stderr = stderr

	if err := sess.Start(opts.RemoteCommand); err != nil {
		_ = stdin.Close()
		_ = sess.Close()
		return nil, fmt.Errorf("start remote command over IAP SSH: %w", err)
	}

	return &SSHStream{
		sess:      sess,
		stdin:     stdin,
		stdout:    io.NopCloser(stdout),
		stderr:    stderr,
		dest:      fmt.Sprintf("iap://%s/%s/%s", opts.IAP.Project, opts.IAP.Zone, opts.IAP.Instance),
		runAsUser: strings.TrimSpace(opts.RunAsUser),
	}, nil
}

func execIAPSSHWithPool(ctx context.Context, pool *iapSSHPool, opts SSHDialOptions, stdin io.Reader) (string, string, error) {
	if opts.IAP == nil {
		return "", "", errors.New("execIAPSSH requires IAP configuration")
	}
	entry, err := pool.acquireClient(ctx, opts.IAP, opts.Port)
	if err != nil {
		return "", "", err
	}
	sess, err := entry.client.NewSession()
	if err != nil {
		pool.evict(entry)
		_ = entry.client.Close()
		entry, err = pool.acquireClient(ctx, opts.IAP, opts.Port)
		if err != nil {
			return "", "", err
		}
		sess, err = entry.client.NewSession()
		if err != nil {
			return "", "", fmt.Errorf("open IAP SSH session: %w", err)
		}
	}
	defer func() { _ = sess.Close() }()

	var outBuf bytes.Buffer
	errRing := newRingBuffer(stderrRingCap)
	sess.Stdout = &outBuf
	sess.Stderr = errRing
	sess.Stdin = stdin

	doneCh := make(chan struct{})
	var runErr error
	go func() {
		runErr = sess.Run(opts.RemoteCommand)
		close(doneCh)
	}()

	select {
	case <-doneCh:
	case <-ctx.Done():
		_ = sess.Signal(ssh.SIGTERM)
		_ = sess.Close()
		<-doneCh
		runErr = ctx.Err()
	}

	stderrStr := strings.TrimSpace(errRing.String())
	target := fmt.Sprintf("iap://%s/%s/%s", opts.IAP.Project, opts.IAP.Zone, opts.IAP.Instance)
	if runErr != nil {
		if stderrStr != "" {
			return outBuf.String(), stderrStr, fmt.Errorf("ssh %s: %w (%s)", target, runErr, stderrStr)
		}
		return outBuf.String(), "", fmt.Errorf("ssh %s: %w", target, runErr)
	}
	return outBuf.String(), stderrStr, nil
}
