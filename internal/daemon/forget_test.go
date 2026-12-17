package daemon_test

import (
	"context"
	"errors"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/daemon"
	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/internal/storage"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

func wantRPCCode(t *testing.T, err error, code int, what string) {
	t.Helper()
	var rpcErr *jsonrpc.RPCError
	if !errors.As(err, &rpcErr) {
		t.Fatalf("%s: err = %v, want RPC error %d", what, err, code)
	}
	if rpcErr.Code != code {
		t.Fatalf("%s: code = %d (%s), want %d", what, rpcErr.Code, rpcErr.Message, code)
	}
}

func listedRoots(t *testing.T, ctx context.Context, client *jsonrpc.Conn) map[string]bool {
	t.Helper()
	var res protocol.ProjectListResult
	if err := client.Call(ctx, protocol.MethodProjectList, struct{}{}, &res); err != nil {
		t.Fatalf("ProjectList: %v", err)
	}
	out := make(map[string]bool, len(res.Projects))
	for _, p := range res.Projects {
		out[p.Root] = true
	}
	return out
}

// TestSessionDeleteAndProjectForget covers the GUI sidebar's destructive
// actions: exact-ID delete, refusal while live, no registration side effect
// for unknown roots, and forget leaving chats recoverable.
func TestSessionDeleteAndProjectForget(t *testing.T) {
	home := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")
	t.Setenv("DAEMON_TEST_KEY", "test-secret")
	seedDaemonSettings(t, home)

	srv, err := daemon.NewServer(daemon.ServerOptions{SkipLoginShellEnv: true, CoalesceWindow: 5 * time.Millisecond})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer func() { _ = srv.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	client := dialInMemoryServer(t, ctx, srv)
	if err := client.Call(ctx, protocol.MethodInitialize, protocol.InitializeParams{
		ProtocolVersions: []int{protocol.ProtocolVersion},
		Client:           protocol.PeerInfo{Name: "test", Version: "1"},
	}, &protocol.InitializeResult{}); err != nil {
		t.Fatalf("Initialize: %v", err)
	}

	repo, err := storage.CanonicalRoot(t.TempDir())
	if err != nil {
		t.Fatalf("CanonicalRoot: %v", err)
	}
	var live protocol.SessionHandle
	if err := client.Call(ctx, protocol.MethodSessionNew, protocol.SessionNewParams{Root: repo}, &live); err != nil {
		t.Fatalf("SessionNew: %v", err)
	}

	chatsDir, err := session.ChatsDir(repo)
	if err != nil {
		t.Fatalf("ChatsDir: %v", err)
	}
	const savedID = "saved-chat-0001"
	rec := session.NewRecorder(chatsDir, savedID, session.ProjectHash(repo), "main")
	rec.RecordUserMessage("an old conversation")
	if rec.FilePath() == "" {
		t.Fatal("recorder disabled")
	}

	var ok protocol.OKResult
	err = client.Call(ctx, protocol.MethodSessionDelete, protocol.SessionDeleteParams{Root: repo, SessionID: live.SessionID}, &ok)
	wantRPCCode(t, err, protocol.ErrCodeSessionLive, "delete live session")
	err = client.Call(ctx, protocol.MethodProjectForget, protocol.ProjectForgetParams{Root: repo}, &ok)
	wantRPCCode(t, err, protocol.ErrCodeSessionLive, "forget project with live session")

	// A list index must never resolve to a session.
	err = client.Call(ctx, protocol.MethodSessionDelete, protocol.SessionDeleteParams{Root: repo, SessionID: "1"}, &ok)
	wantRPCCode(t, err, protocol.ErrCodeUnknownSession, "delete by index")

	if err := client.Call(ctx, protocol.MethodSessionDelete, protocol.SessionDeleteParams{Root: repo, SessionID: savedID}, &ok); err != nil {
		t.Fatalf("delete saved session: %v", err)
	}
	if !ok.OK {
		t.Fatalf("delete saved session: ok = false")
	}
	var list protocol.SessionListResult
	if err := client.Call(ctx, protocol.MethodSessionList, protocol.SessionListParams{Root: repo}, &list); err != nil {
		t.Fatalf("SessionList: %v", err)
	}
	for _, s := range list.Sessions {
		if s.SessionID == savedID {
			t.Fatalf("deleted session still listed: %+v", list.Sessions)
		}
	}
	err = client.Call(ctx, protocol.MethodSessionDelete, protocol.SessionDeleteParams{Root: repo, SessionID: savedID}, &ok)
	wantRPCCode(t, err, protocol.ErrCodeUnknownSession, "delete twice")

	// Deleting against an unknown root must not register it.
	stranger := filepath.Join(home, "never-opened")
	err = client.Call(ctx, protocol.MethodSessionDelete, protocol.SessionDeleteParams{Root: stranger, SessionID: savedID}, &ok)
	wantRPCCode(t, err, protocol.ErrCodeUnknownSession, "delete in unknown root")
	if listedRoots(t, ctx, client)[stranger] {
		t.Fatalf("session/delete registered an unknown root")
	}

	if err := client.Call(ctx, protocol.MethodSessionClose, protocol.SessionIDParams{SessionID: live.SessionID}, &map[string]bool{}); err != nil {
		t.Fatalf("SessionClose: %v", err)
	}
	wantRepo := repo
	if runtime.GOOS == "windows" {
		wantRepo = strings.ToLower(repo)
	}
	if !listedRoots(t, ctx, client)[wantRepo] {
		t.Fatalf("project missing before forget")
	}
	if err := client.Call(ctx, protocol.MethodProjectForget, protocol.ProjectForgetParams{Root: repo}, &ok); err != nil {
		t.Fatalf("ProjectForget: %v", err)
	}
	if listedRoots(t, ctx, client)[wantRepo] {
		t.Fatalf("forgotten project still listed")
	}
	// Forget is idempotent.
	if err := client.Call(ctx, protocol.MethodProjectForget, protocol.ProjectForgetParams{Root: repo}, &ok); err != nil {
		t.Fatalf("ProjectForget twice: %v", err)
	}
}
