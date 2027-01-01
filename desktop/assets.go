package main

import (
	"bytes"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"net/http"
	"strings"
	"sync"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/undeadindustries/sagittarius/desktop/internal/bridge"
)

var (
	cspOnce   sync.Once
	cspNonce  string
	cspHeader string
)

// buildCSPHeader enforces AD-199 / AD-203 / AD-254 WebView isolation: strict
// script-src 'self' (no inline scripts, no script nonces, no unsafe-inline),
// while permitting a per-process cryptographic nonce on style-src so CodeMirror
// 6's style-mod <style nonce="..."> tags mount without unsafe-inline.
func buildCSPHeader(styleNonce string) string {
	styleSrc := "style-src 'self'"
	if styleNonce != "" {
		styleSrc = fmt.Sprintf("style-src 'self' 'nonce-%s'", styleNonce)
	}
	return "default-src 'self'; " +
		"script-src 'self'; " +
		styleSrc + "; " +
		"img-src 'self' data:; " +
		"font-src 'self' data:; " +
		"frame-src 'none'; " +
		"child-src 'none'; " +
		"object-src 'none'; " +
		"base-uri 'self'; " +
		"form-action 'none'; " +
		"connect-src 'self'"
}

func activeCSP() (nonce, header string) {
	cspOnce.Do(func() {
		var b [16]byte
		if _, err := rand.Read(b[:]); err == nil {
			cspNonce = hex.EncodeToString(b[:])
		}
		cspHeader = buildCSPHeader(cspNonce)
	})
	return cspNonce, cspHeader
}

//go:embed all:frontend/dist
var embeddedDist embed.FS

func assetOptions() (application.AssetOptions, error) {
	sub, err := fs.Sub(embeddedDist, "frontend/dist")
	if err != nil {
		return application.AssetOptions{}, err
	}
	nonce, header := activeCSP()
	rawIndex, err := fs.ReadFile(sub, "index.html")
	if err != nil {
		return application.AssetOptions{}, fmt.Errorf("read embedded index.html: %w", err)
	}
	renderedIndex := renderNoncedIndexHTML(rawIndex, nonce, header)
	baseServer := application.AssetFileServerFS(sub)

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if p == "" || p == "/" || p == "/index.html" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			if r.Method == http.MethodHead {
				w.WriteHeader(http.StatusOK)
				return
			}
			// Response headers are already committed; client disconnect write errors are non-actionable.
			_, _ = w.Write(renderedIndex)
			return
		}
		baseServer.ServeHTTP(w, r)
	})

	return application.AssetOptions{
		Handler:        handler,
		Middleware:     withStrictCSP,
		DisableLogging: true,
	}, nil
}

func renderNoncedIndexHTML(raw []byte, nonce, fullCSP string) []byte {
	out := bytes.Replace(
		raw,
		[]byte(`content="__SAG_CSP__"`),
		[]byte(fmt.Sprintf(`content="%s"`, fullCSP)),
		1,
	)
	return bytes.Replace(
		out,
		[]byte(`content="__SAG_STYLE_NONCE__"`),
		[]byte(fmt.Sprintf(`content="%s"`, nonce)),
		1,
	)
}

func withStrictCSP(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, header := activeCSP()
		h := w.Header()
		h.Set("Content-Security-Policy", header)
		h.Set("X-Frame-Options", "DENY")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		if strings.HasSuffix(r.URL.Path, ".js") || strings.HasSuffix(r.URL.Path, ".mjs") {
			h.Set("Content-Type", "text/javascript; charset=utf-8")
		}
		if cid := strings.TrimSpace(r.Header.Get("x-wails-client-id")); cid != "" {
			r = r.WithContext(bridge.WithRuntimeClientID(r.Context(), cid))
		}
		next.ServeHTTP(w, r)
	})
}
