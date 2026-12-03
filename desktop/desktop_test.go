package main

import (
	"bytes"
	"image/png"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/desktop/internal/bridge"
)

func TestParseLaunchFlagsAndMacPSNIgnore(t *testing.T) {
	t.Parallel()

	got := ParseLaunchFlags([]string{
		"-psn_0_123456",
		"--socket", "/tmp/sag.sock",
		"--session", "sess-42",
		"--cwd", "/tmp/project",
	})
	if got.SocketPath != "/tmp/sag.sock" || got.SessionID != "sess-42" || got.WorkDir != "/tmp/project" {
		t.Fatalf("ParseLaunchFlags = %+v", got)
	}

	second := LaunchFlagsFromSecondInstance(
		[]string{"--session", "fallback"},
		"/tmp/fallback-dir",
		got.ToAdditionalData(),
	)
	if second != got {
		t.Fatalf("LaunchFlagsFromSecondInstance = %+v, want %+v", second, got)
	}
}

func TestStrictCSPMiddlewareHeaders(t *testing.T) {
	t.Parallel()

	h := withStrictCSP(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/index.html", nil)
	h.ServeHTTP(rec, req)

	csp := rec.Header().Get("Content-Security-Policy")
	for _, want := range []string{
		"default-src 'self'",
		"frame-src 'none'",
		"child-src 'none'",
		"object-src 'none'",
	} {
		if !strings.Contains(csp, want) {
			t.Fatalf("CSP header %q missing %q", csp, want)
		}
	}
	if rec.Header().Get("X-Frame-Options") != "DENY" {
		t.Fatalf("X-Frame-Options = %q, want DENY", rec.Header().Get("X-Frame-Options"))
	}
}

func TestTrayTemplateIconValidPNG(t *testing.T) {
	t.Parallel()

	raw := buildTrayTemplateIcon()
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("png.Decode: %v", err)
	}
	if img.Bounds().Dx() != 36 || img.Bounds().Dy() != 36 {
		t.Fatalf("icon bounds = %v, want 36x36", img.Bounds())
	}
}

func TestBridgeServicePkgPathMatchesFrontendRPCConstant(t *testing.T) {
	t.Parallel()

	typ := reflect.TypeFor[bridge.Service]()
	got := typ.PkgPath() + "." + typ.Name()
	const want = "github.com/undeadindustries/sagittarius/desktop/internal/bridge.Service"
	if got != want {
		t.Fatalf("Service FQN prefix = %q, want %q", got, want)
	}
}
