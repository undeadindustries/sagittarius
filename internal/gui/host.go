package gui

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/undeadindustries/sagittarius/internal/client"
	"github.com/undeadindustries/sagittarius/internal/protocol"
)

// Options configures the localhost GUI host.
type Options struct {
	Remote     string
	Root       string
	Attach     string
	Yolo       bool
	Open       bool
	Binary     string
	ListenAddr string
	Assets     fs.FS
}

// Host serves the browser UI and bridges it to a session-protocol peer.
type Host struct {
	opts   Options
	token  string
	client *client.Client
	mu     sync.Mutex
	subs   map[chan protocol.Update]struct{}
}

// Run starts the browser host and blocks until ctx is cancelled.
func Run(ctx context.Context, opts Options) (string, error) {
	if opts.Binary == "" {
		opts.Binary = "sagittarius"
	}
	if opts.ListenAddr == "" {
		opts.ListenAddr = "127.0.0.1:0"
	}
	token, err := randomToken()
	if err != nil {
		return "", err
	}
	rw, cmd, err := dialPeer(ctx, opts)
	if err != nil {
		return "", err
	}
	if cmd != nil {
		go func() { _ = cmd.Wait() }()
	}

	h := &Host{opts: opts, token: token, client: client.New(rw), subs: map[chan protocol.Update]struct{}{}}
	h.client.OnUpdate(h.broadcast)
	h.client.OnStatus(h.broadcast)
	go func() { _ = h.client.Serve(ctx) }()

	initCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	_, err = h.client.Initialize(initCtx, protocol.ImplementationInfo{Name: "sagittarius-gui", Version: "1"})
	cancel()
	if err != nil {
		_ = h.client.Close()
		return "", fmt.Errorf("initialize: %w", err)
	}
	if opts.Attach == "" && opts.Root != "" {
		if _, err := h.client.SessionNew(ctx, protocol.SessionNewParams{Root: opts.Root, Yolo: opts.Yolo}); err != nil {
			slog.Warn("gui session/new", "error", err)
		}
	}

	ln, err := net.Listen("tcp", opts.ListenAddr)
	if err != nil {
		_ = h.client.Close()
		return "", err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/rpc", h.handleRPC)
	mux.HandleFunc("/events", h.handleSSE)
	if opts.Assets != nil {
		mux.Handle("/", http.FileServer(http.FS(opts.Assets)))
	}
	srv := &http.Server{Handler: h.guard(mux)}
	go func() {
		<-ctx.Done()
		shutCtx, c := context.WithTimeout(context.Background(), 2*time.Second)
		defer c()
		_ = srv.Shutdown(shutCtx)
		_ = h.client.Close()
	}()
	go func() { _ = srv.Serve(ln) }()

	url := fmt.Sprintf("http://%s/?token=%s", ln.Addr().String(), token)
	if opts.Open {
		_ = exec.Command("xdg-open", url).Start()
	}
	return url, nil
}

func (h *Host) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Host, "127.0.0.1") && !strings.HasPrefix(r.Host, "localhost") {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" && !strings.Contains(origin, "127.0.0.1") && !strings.Contains(origin, "localhost") {
			http.Error(w, "forbidden origin", http.StatusForbidden)
			return
		}
		tok := r.URL.Query().Get("token")
		if tok == "" {
			tok = r.Header.Get("X-Sagittarius-Token")
		}
		if tok != h.token && r.URL.Path != "/" && !strings.HasPrefix(r.URL.Path, "/index") && !strings.HasSuffix(r.URL.Path, ".js") && !strings.HasSuffix(r.URL.Path, ".css") {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (h *Host) handleRPC(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var result any
	if err := h.client.Call(r.Context(), body.Method, body.Params, &result); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadGateway)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"result": result})
}

func (h *Host) handleSSE(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	ch := make(chan protocol.Update, 32)
	h.mu.Lock()
	h.subs[ch] = struct{}{}
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.subs, ch)
		h.mu.Unlock()
	}()
	for {
		select {
		case <-r.Context().Done():
			return
		case up := <-ch:
			data, _ := json.Marshal(up)
			_, _ = fmt.Fprintf(w, "data: %s\n\n", data)
			flusher.Flush()
		}
	}
}

func (h *Host) broadcast(up protocol.Update) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs {
		select {
		case ch <- up:
		default:
		}
	}
}

func dialPeer(ctx context.Context, opts Options) (io.ReadWriteCloser, *exec.Cmd, error) {
	args := []string{}
	if opts.Remote != "" {
		remoteArgs := []string{opts.Remote, opts.Binary}
		if opts.Attach != "" {
			remoteArgs = append(remoteArgs, "attach", "--stdio", opts.Attach)
		} else {
			remoteArgs = append(remoteArgs, "serve", "--stdio")
			if opts.Root != "" {
				remoteArgs = append(remoteArgs, "--root", opts.Root)
			}
			if opts.Yolo {
				remoteArgs = append(remoteArgs, "--yolo")
			}
		}
		cmd := exec.CommandContext(ctx, "ssh", remoteArgs...)
		return startStdio(cmd)
	}
	if opts.Attach != "" {
		cmd := exec.CommandContext(ctx, opts.Binary, "attach", "--stdio", opts.Attach)
		return startStdio(cmd)
	}
	args = append(args, "serve", "--stdio")
	if opts.Root != "" {
		args = append(args, "--root", opts.Root)
	}
	if opts.Yolo {
		args = append(args, "--yolo")
	}
	cmd := exec.CommandContext(ctx, opts.Binary, args...)
	return startStdio(cmd)
}

func startStdio(cmd *exec.Cmd) (io.ReadWriteCloser, *exec.Cmd, error) {
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, err
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	return &cmdPipe{r: stdout, w: stdin, cmd: cmd}, cmd, nil
}

type cmdPipe struct {
	r   io.ReadCloser
	w   io.WriteCloser
	cmd *exec.Cmd
}

func (p *cmdPipe) Read(b []byte) (int, error)  { return p.r.Read(b) }
func (p *cmdPipe) Write(b []byte) (int, error) { return p.w.Write(b) }
func (p *cmdPipe) Close() error {
	_ = p.w.Close()
	_ = p.r.Close()
	return nil
}

func randomToken() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}
