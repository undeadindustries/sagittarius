package mcp

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"
)

// loopbackShutdownTimeout bounds graceful shutdown of the callback server.
// Shutdown runs in the background, so this only caps goroutine lifetime.
const loopbackShutdownTimeout = 2 * time.Second

// loopbackCallbackServer is a bound-but-not-yet-serving OAuth redirect
// receiver. Binding and serving are split so StartFlow can reserve the port
// (and learn the redirect URL for client registration) before the flow is
// fully initialized, and only start accepting callbacks once a callback can
// safely observe a complete flow.
type loopbackCallbackServer struct {
	ln          net.Listener
	srv         *http.Server
	redirectURL string
	serveOnce   sync.Once
	closeOnce   sync.Once
}

// bindLoopbackCallbackServer binds a one-shot HTTP server strictly to IPv4
// loopback (127.0.0.1) to receive an OAuth 2.1 authorization redirect per
// RFC 8252 §7.3. Passing port == 0 selects an ephemeral port. The returned
// server does not accept connections until serve is called.
func bindLoopbackCallbackServer(port int, onCallback func(q url.Values) error) (*loopbackCallbackServer, error) {
	if port < 0 || port > 65535 {
		return nil, fmt.Errorf("invalid loopback redirect port %d", port)
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		return nil, fmt.Errorf("listen loopback oauth callback: %w", err)
	}
	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		if closeErr := ln.Close(); closeErr != nil {
			return nil, fmt.Errorf("unexpected non-TCP listener address (close: %w)", closeErr)
		}
		return nil, errors.New("unexpected non-TCP listener address")
	}

	mux := http.NewServeMux()
	handle := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		cbErr := onCallback(r.URL.Query())
		if cbErr != nil {
			w.WriteHeader(http.StatusBadRequest)
			// Write errors mean the browser went away; nothing left to report to.
			_, _ = fmt.Fprint(w, oauthCallbackHTML("Sign-in failed", html.EscapeString(cbErr.Error()), true))
			return
		}
		w.WriteHeader(http.StatusOK)
		// Write errors mean the browser went away; the flow already completed.
		_, _ = fmt.Fprint(w, oauthCallbackHTML(
			"Signed in to MCP server",
			"Authorization succeeded. You can close this browser tab and return to Sagittarius.",
			false,
		))
	}
	mux.HandleFunc("/callback", handle)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		handle(w, r)
	})

	return &loopbackCallbackServer{
		ln: ln,
		srv: &http.Server{
			Handler:           mux,
			ReadHeaderTimeout: 10 * time.Second,
		},
		redirectURL: fmt.Sprintf("http://127.0.0.1:%d/callback", tcpAddr.Port),
	}, nil
}

// serve starts accepting callbacks. It is idempotent.
func (s *loopbackCallbackServer) serve() {
	s.serveOnce.Do(func() {
		go func() {
			// Serve returns http.ErrServerClosed / net.ErrClosed once close
			// runs; there is no caller left to report either to.
			_ = s.srv.Serve(s.ln)
		}()
	})
}

// close releases the port synchronously so a follow-up sign-in on the same
// fixed oauth.redirectPort can bind immediately, then drains in-flight
// handlers in the background. Draining must not block because close is
// reached from inside the callback handler itself (flow completion), where a
// synchronous Shutdown would wait on its own request forever.
func (s *loopbackCallbackServer) close() {
	s.closeOnce.Do(func() {
		// A close error on an already-closed listener is expected after
		// Shutdown; the port is released either way.
		_ = s.ln.Close()
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), loopbackShutdownTimeout)
			defer cancel()
			// Shutdown only reports the context deadline; handlers are bounded
			// by the flow's own timeouts.
			_ = s.srv.Shutdown(ctx)
		}()
	})
}

func oauthCallbackHTML(title, detail string, isErr bool) string {
	accent := "#5fd7af"
	if isErr {
		accent = "#ff6b6b"
	}
	return "<!doctype html><html lang=\"en\"><head><meta charset=\"utf-8\"><title>" + title + "</title>" +
		"<style>body{background:#0f1117;color:#e6edf3;font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',sans-serif;" +
		"display:flex;align-items:center;justify-content:center;min-height:100vh;margin:0;padding:24px;box-sizing:border-box}" +
		".card{max-width:460px;border:1px solid #30363d;border-radius:12px;padding:28px;background:#161b22}" +
		"h1{font-size:18px;margin:0 0 10px;color:" + accent + "}p{font-size:14px;line-height:1.5;color:#9da7b3;margin:0}</style>" +
		"</head><body><div class=\"card\"><h1>" + title + "</h1><p>" + detail + "</p></div></body></html>"
}
