package toolhost

import (
	"errors"
	"io/fs"
	"os"
	"testing"

	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

// TestMapErrorPreservesRPCError locks in that proxy failures stay matchable
// both as fs sentinels and as the original *jsonrpc.RPCError, so callers such
// as the daemon fs-watch path can detect ErrMethodNotFound (old proxy) and
// degrade to polling instead of surfacing a hard error.
func TestMapErrorPreservesRPCError(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		in           *jsonrpc.RPCError
		wantSentinel error // nil: no fs sentinel expected
		wantRPC      bool  // RPCError must be reachable via errors.As
		wantCode     int
		wantText     string
		wantIsNotExt bool // os.IsNotExist compatibility
	}{
		{
			name:     "method not found keeps RPCError",
			in:       &jsonrpc.RPCError{Code: jsonrpc.ErrMethodNotFound, Message: "method not found: fs.watch"},
			wantRPC:  true,
			wantCode: jsonrpc.ErrMethodNotFound,
			wantText: "fs.watch : method not found: fs.watch",
		},
		{
			name:         "permission code keeps both",
			in:           &jsonrpc.RPCError{Code: protocol.ErrCodePermissionDenied, Message: "outside root"},
			wantSentinel: fs.ErrPermission,
			wantRPC:      true,
			wantCode:     protocol.ErrCodePermissionDenied,
			wantText:     "fs.watch : permission denied: outside root",
		},
		{
			name:         "permission kind keeps both",
			in:           &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "denied", Data: map[string]any{"kind": "permission"}},
			wantSentinel: fs.ErrPermission,
			wantRPC:      true,
			wantCode:     jsonrpc.ErrInvalidParams,
			wantText:     "fs.watch : permission denied: denied",
		},
		{
			name:         "not_exist stays bare for os.IsNotExist",
			in:           &jsonrpc.RPCError{Code: jsonrpc.ErrInvalidParams, Message: "gone", Data: map[string]any{"kind": "not_exist"}},
			wantSentinel: fs.ErrNotExist,
			wantText:     "fs.watch : file does not exist",
			wantIsNotExt: true,
		},
	}

	h := &RemoteHost{}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := h.mapError("fs.watch", "", tc.in)
			if got == nil {
				t.Fatal("mapError returned nil")
			}
			var pathErr *fs.PathError
			if !errors.As(got, &pathErr) {
				t.Fatalf("mapError = %T, want *fs.PathError", got)
			}
			if got.Error() != tc.wantText {
				t.Errorf("Error() = %q, want %q", got.Error(), tc.wantText)
			}
			if tc.wantSentinel != nil && !errors.Is(got, tc.wantSentinel) {
				t.Errorf("errors.Is(%v, %v) = false", got, tc.wantSentinel)
			}
			var rpcErr *jsonrpc.RPCError
			if gotRPC := errors.As(got, &rpcErr); gotRPC != tc.wantRPC {
				t.Fatalf("errors.As RPCError = %v, want %v", gotRPC, tc.wantRPC)
			}
			if tc.wantRPC && rpcErr.Code != tc.wantCode {
				t.Errorf("RPCError.Code = %d, want %d", rpcErr.Code, tc.wantCode)
			}
			if os.IsNotExist(got) != tc.wantIsNotExt {
				t.Errorf("os.IsNotExist = %v, want %v", os.IsNotExist(got), tc.wantIsNotExt)
			}
		})
	}
}
