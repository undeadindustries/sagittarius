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
	"time"
)

// startLoopbackCallbackServer binds a one-shot HTTP server strictly to IPv4
// loopback (127.0.0.1) to receive an OAuth 2.1 authorization redirect per
// RFC 8252 §7.3. Passing port == 0 selects an ephemeral port.
func startLoopbackCallbackServer(port int, onCallback func(q url.Values) error) (redirectURL string, closeFn func(), err error) {
	if port < 0 || port > 65535 {
		return "", nil, fmt.Errorf("invalid loopback redirect port %d", port)
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		return "", nil, fmt.Errorf("listen loopback oauth callback: %w", err)
	}
	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		_ = ln.Close()
		return "", nil, errors.New("unexpected non-TCP listener address")
	}

	mux := http.NewServeMux()
	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}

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
			_, _ = fmt.Fprint(w, oauthCallbackHTML("Sign-in failed", html.EscapeString(cbErr.Error()), true))
			return
		}
		w.WriteHeader(http.StatusOK)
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

	go func() {
		_ = srv.Serve(ln)
	}()

	closeServer := func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
		_ = ln.Close()
	}

	return fmt.Sprintf("http://127.0.0.1:%d/callback", tcpAddr.Port), closeServer, nil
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
