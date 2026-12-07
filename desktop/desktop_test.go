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

	got, err := ParseLaunchFlags([]string{
		"-psn_0_123456",
		"-NSDocumentRevisionsDebugMode", "YES",
		"--socket", "/tmp/sag.sock",
		"--session", "sess-42",
		"--cwd", "/tmp/project",
	})
	if err != nil {
		t.Fatalf("ParseLaunchFlags: %v", err)
	}
	if got.SocketPath != "/tmp/sag.sock" || got.SessionID != "sess-42" || got.WorkDir != "/tmp/project" {
		t.Fatalf("ParseLaunchFlags = %+v", got)
	}

	// Wails hands over the second process's full os.Args (argv[0] included);
	// AdditionalData wins over parsed args.
	second := LaunchFlagsFromSecondInstance(
		[]string{"/Applications/Sagittarius.app/Contents/MacOS/Sagittarius", "--session", "fallback"},
		got.ToAdditionalData(),
	)
	if second != got {
		t.Fatalf("LaunchFlagsFromSecondInstance = %+v, want %+v", second, got)
	}
}

// TestParseLaunchFlagsRejectsForeignInvocations guards the runaway spawn
// loop: the GUI exec'd as a daemon must fail fast, not boot another GUI.
func TestParseLaunchFlagsRejectsForeignInvocations(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		args []string
	}{
		{"daemon subcommand", []string{"daemon", "--socket", "/tmp/s.sock"}},
		{"unknown flag", []string{"--yolo"}},
		{"trailing positional", []string{"--session", "s1", "extra"}},
		{"missing flag value", []string{"--socket"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got, err := ParseLaunchFlags(tc.args); err == nil {
				t.Fatalf("ParseLaunchFlags(%q) = %+v, want error", tc.args, got)
			}
		})
	}
}

// TestSecondInstanceWithoutFlagsIsFocusOnly verifies a Finder/Dock re-open
// (cwd "/", no args) yields empty flags so the frontend only focuses.
func TestSecondInstanceWithoutFlagsIsFocusOnly(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		args []string
	}{
		{"no args", nil},
		{"argv0 only", []string{"/Applications/Sagittarius.app/Contents/MacOS/Sagittarius"}},
		{"psn only", []string{"Sagittarius", "-psn_0_42"}},
		{"garbage args ignored", []string{"Sagittarius", "daemon", "--socket", "/tmp/x"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := LaunchFlagsFromSecondInstance(tc.args, map[string]string{}); got != (LaunchFlags{}) {
				t.Fatalf("LaunchFlagsFromSecondInstance(%q) = %+v, want zero", tc.args, got)
			}
		})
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
		"script-src 'self';",
		"style-src 'self' 'nonce-",
		"frame-src 'none'",
		"child-src 'none'",
		"object-src 'none'",
	} {
		if !strings.Contains(csp, want) {
			t.Fatalf("CSP header %q missing %q", csp, want)
		}
	}
	if strings.Contains(csp, "unsafe-inline") {
		t.Fatalf("CSP header %q must never permit unsafe-inline", csp)
	}
	if rec.Header().Get("X-Frame-Options") != "DENY" {
		t.Fatalf("X-Frame-Options = %q, want DENY", rec.Header().Get("X-Frame-Options"))
	}

	opts, err := assetOptions()
	if err != nil {
		t.Fatalf("assetOptions: %v", err)
	}
	wrapped := opts.Middleware(opts.Handler)
	idxRec := httptest.NewRecorder()
	wrapped.ServeHTTP(idxRec, httptest.NewRequest(http.MethodGet, "/", nil))
	body := idxRec.Body.String()
	nonce, _ := activeCSP()
	if nonce == "" || !strings.Contains(body, `name="sag-csp-nonce" content="`+nonce+`"`) {
		t.Fatalf("rendered index.html missing sag-csp-nonce %q:\n%s", nonce, body)
	}
	if strings.Contains(body, "__SAG_") {
		t.Fatalf("unexpanded placeholder in rendered index.html:\n%s", body)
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
