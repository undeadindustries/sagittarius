package main

import (
	"embed"
	"io/fs"
	"net/http"

	"github.com/wailsapp/wails/v3/pkg/application"
)

// ContentSecurityPolicy enforces AD-199 / AD-203 WebView isolation, blocking
// all external origins, inline scripts, plugins, and child/iframe contexts
// (mitigating GHSA-2p5f-2gx8-mh8m defense-in-depth).
const ContentSecurityPolicy = "default-src 'self'; " +
	"script-src 'self'; " +
	"style-src 'self'; " +
	"img-src 'self' data:; " +
	"font-src 'self' data:; " +
	"frame-src 'none'; " +
	"child-src 'none'; " +
	"object-src 'none'; " +
	"base-uri 'self'; " +
	"form-action 'none'; " +
	"connect-src 'self'"

//go:embed all:frontend/dist
var embeddedDist embed.FS

func assetOptions() (application.AssetOptions, error) {
	sub, err := fs.Sub(embeddedDist, "frontend/dist")
	if err != nil {
		return application.AssetOptions{}, err
	}
	return application.AssetOptions{
		Handler:        application.AssetFileServerFS(sub),
		Middleware:     withStrictCSP,
		DisableLogging: true,
	}, nil
}

func withStrictCSP(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", ContentSecurityPolicy)
		h.Set("X-Frame-Options", "DENY")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}
