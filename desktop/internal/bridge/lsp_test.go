package bridge_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

// TestLSPBridgeErrorsKeepRPCCode pins the contract the desktop editor relies
// on: Wails hands the frontend only err.Error(), and the LSP client detects an
// unknown session or a full server cap by finding the numeric JSON-RPC code in
// that string.
func TestLSPBridgeErrorsKeepRPCCode(t *testing.T) {
	t.Parallel()
	codes := []int{protocol.ErrCodeUnknownLSPSession, protocol.ErrCodeLSPLimit}
	tests := []struct {
		name   string
		method string
		call   func(t *testing.T, code int) error
	}{
		{
			name:   "start",
			method: protocol.MethodLSPStart,
			call: func(t *testing.T, code int) error {
				ctx, svc := newOpsFixture(t, protocol.MethodLSPStart, replyWith(nil, code))
				_, err := svc.LSPStart(ctx, protocol.LSPStartParams{Ref: protocol.FSRef{Root: "/srv/proj"}, LanguageID: "go"})
				return err
			},
		},
		{
			name:   "send",
			method: protocol.MethodLSPSend,
			call: func(t *testing.T, code int) error {
				ctx, svc := newOpsFixture(t, protocol.MethodLSPSend, replyWith(nil, code))
				_, err := svc.LSPSend(ctx, protocol.LSPSendParams{SessionID: "lsp_x", Message: `{"jsonrpc":"2.0","method":"exit"}`})
				return err
			},
		},
		{
			name:   "stop",
			method: protocol.MethodLSPStop,
			call: func(t *testing.T, code int) error {
				ctx, svc := newOpsFixture(t, protocol.MethodLSPStop, replyWith(nil, code))
				_, err := svc.LSPStop(ctx, protocol.LSPStopParams{SessionID: "lsp_x"})
				return err
			},
		},
	}
	for _, tc := range tests {
		for _, code := range codes {
			t.Run(tc.name+"/"+strconv.Itoa(code), func(t *testing.T) {
				t.Parallel()
				err := tc.call(t, code)
				if err == nil {
					t.Fatalf("%s: expected error", tc.method)
				}
				if !strings.Contains(err.Error(), strconv.Itoa(code)) {
					t.Fatalf("%s error %q lost code %d", tc.method, err.Error(), code)
				}
			})
		}
	}
}

func TestLSPBridgeStartPassthrough(t *testing.T) {
	t.Parallel()
	want := protocol.LSPStartResult{Available: true, SessionID: "lsp_1", RootURI: "file:///srv/proj", Server: "gopls"}
	ctx, svc := newOpsFixture(t, protocol.MethodLSPStart, replyWith(want, 0))
	got, err := svc.LSPStart(ctx, protocol.LSPStartParams{Ref: protocol.FSRef{Root: "/srv/proj"}, LanguageID: "go"})
	if err != nil {
		t.Fatalf("LSPStart: %v", err)
	}
	if *got != want {
		t.Fatalf("LSPStart = %+v, want %+v", *got, want)
	}
}
