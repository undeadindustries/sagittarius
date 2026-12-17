package client_test

import (
	"context"
	"encoding/json"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/client"
	"github.com/undeadindustries/sagittarius/internal/slash"
	"github.com/undeadindustries/sagittarius/internal/ui"
	pkgclient "github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
	"github.com/undeadindustries/sagittarius/pkg/protocol/jsonrpc"
)

type recordingStatusUI struct {
	mu       sync.Mutex
	statuses []ui.StatusBar
	gotCh    chan ui.StatusBar
}

func newRecordingStatusUI() *recordingStatusUI {
	return &recordingStatusUI{gotCh: make(chan ui.StatusBar, 16)}
}

func (r *recordingStatusUI) Run(context.Context, ui.App) error { return ui.ErrNotRunning }
func (r *recordingStatusUI) RenderStream(ui.StreamEvent) error { return nil }
func (r *recordingStatusUI) PromptInput() (string, error)      { return "", ui.ErrNotRunning }
func (r *recordingStatusUI) ShowError(error) error             { return nil }
func (r *recordingStatusUI) SetStatus(st ui.StatusBar) error {
	r.mu.Lock()
	r.statuses = append(r.statuses, st)
	r.mu.Unlock()
	select {
	case r.gotCh <- st:
	default:
	}
	return nil
}

func TestAttachedAppSudoRPCAndStatusPropagation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	c1, c2 := net.Pipe()
	srv := jsonrpc.New(c1)
	cli := pkgclient.New(c2)

	var (
		rpcMu      sync.Mutex
		setCalls   []protocol.ProjectSetRunAsParams
		opsCalls   int
		currentRun = "initialuser"
	)

	const (
		sessID = "sess-sudo-1"
		root   = "/srv/webapp"
		hostID = "web-01"
	)

	srv.Handle(protocol.MethodSessionSnapshot, func(_ context.Context, _ json.RawMessage) (any, error) {
		rpcMu.Lock()
		u := currentRun
		rpcMu.Unlock()
		return protocol.SessionSnapshotResult{
			Session: protocol.SessionHandle{
				SessionID: sessID,
				Root:      root,
				HostID:    hostID,
				Mode:      "agent",
				RunAsUser: u,
				Status: protocol.StatusSnapshot{
					Mode:      "agent",
					Left:      "/srv/webapp",
					Right:     "mock - mock-model",
					RunAsUser: u,
				},
			},
			LatestSeq: 1,
		}, nil
	})
	srv.Handle(protocol.MethodOpsList, func(_ context.Context, _ json.RawMessage) (any, error) {
		var ops []protocol.OperationDescriptor
		for _, op := range slash.NewRegistry().Operations() {
			ops = append(ops, protocol.OperationDescriptor{
				Op:          strings.Join(op.Path, " "),
				Path:        op.Path,
				Description: op.Description,
				Args:        op.Args,
				Interactive: op.Interactive,
				MidTurn:     op.MidTurn,
				Hidden:      op.Hidden,
			})
		}
		return protocol.OpsListResult{Operations: ops}, nil
	})
	srv.Handle(protocol.MethodSessionAttach, func(_ context.Context, _ json.RawMessage) (any, error) {
		return protocol.SessionAttachResult{}, nil
	})
	srv.Handle(protocol.MethodOpsInvoke, func(_ context.Context, _ json.RawMessage) (any, error) {
		rpcMu.Lock()
		opsCalls++
		rpcMu.Unlock()
		return protocol.OpsInvokeResult{Handled: true}, nil
	})
	srv.Handle(protocol.MethodProjectSetRunAs, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p protocol.ProjectSetRunAsParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		rpcMu.Lock()
		setCalls = append(setCalls, p)
		currentRun = p.User
		rpcMu.Unlock()
		return protocol.ProjectSetRunAsResult{
			Root:        p.Root,
			HostID:      p.HostID,
			User:        p.User,
			Reconnected: 1,
		}, nil
	})

	go func() { _ = srv.Serve(ctx) }()
	go func() { _ = cli.Serve(ctx) }()
	t.Cleanup(func() {
		_ = cli.Close()
		_ = srv.Close()
	})

	recUI := newRecordingStatusUI()
	app, _, err := client.AttachSession(ctx, cli, sessID, "tui-test", recUI)
	if err != nil {
		t.Fatalf("AttachSession: %v", err)
	}
	defer app.Close()

	// 1. Initial StatusSnapshot.RunAsUser propagates onto ui.StatusBar.
	if got := app.Status().RunAsUser; got != "initialuser" {
		t.Fatalf("initial Status().RunAsUser = %q, want initialuser", got)
	}

	// 2. Completion exposes /sudo, /sudo off, /sudo status from OpsList.
	comps := app.Complete("/sudo")
	var compLabels []string
	for _, item := range comps.Items {
		compLabels = append(compLabels, item.Label)
	}
	for _, want := range []string{"/sudo", "/sudo off", "/sudo status"} {
		found := false
		for _, got := range compLabels {
			if got == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("Complete(/sudo) = %v, missing %q", compLabels, want)
		}
	}

	drain := func(input string) (info string, errText string) {
		t.Helper()
		ch, err := app.HandleInput(ctx, input)
		if err != nil {
			t.Fatalf("HandleInput(%q): %v", input, err)
		}
		var infos, errs strings.Builder
		for ev := range ch {
			switch ev.Type {
			case ui.StreamInfo:
				infos.WriteString(ev.Text)
			case ui.StreamError:
				if ev.Err != nil {
					errs.WriteString(ev.Err.Error())
				} else {
					errs.WriteString(ev.Text)
				}
			}
		}
		return infos.String(), errs.String()
	}

	// 3. /sudo status reports current user without hitting project/setRunAs.
	info, errText := drain("/sudo status")
	if errText != "" || !strings.Contains(info, "sudo -u initialuser") {
		t.Fatalf("/sudo status = (%q, %q), want sudo -u initialuser", info, errText)
	}

	// 4. Invalid user rejected locally without RPC.
	_, errText = drain("/sudo -root")
	if !strings.Contains(errText, "invalid runAsUser") {
		t.Fatalf("/sudo -root err = %q, want invalid runAsUser", errText)
	}
	rpcMu.Lock()
	if len(setCalls) != 0 {
		t.Fatalf("invalid /sudo should not invoke project/setRunAs; got %+v", setCalls)
	}
	rpcMu.Unlock()

	// 5. /sudo www-data invokes ProjectSetRunAs and updates statusCache + UI.
	info, errText = drain("/sudo www-data")
	if errText != "" {
		t.Fatalf("/sudo www-data error = %q", errText)
	}
	if !strings.Contains(info, "www-data") || !strings.Contains(info, "reconnected 1 session") {
		t.Fatalf("/sudo www-data info = %q", info)
	}
	if got := app.Status().RunAsUser; got != "www-data" {
		t.Fatalf("Status().RunAsUser = %q, want www-data", got)
	}
	select {
	case st := <-recUI.gotCh:
		if st.RunAsUser != "www-data" {
			t.Fatalf("pushed SetStatus RunAsUser = %q, want www-data", st.RunAsUser)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for SetStatus after /sudo www-data")
	}

	// 6. /sudo off calls ProjectSetRunAs with empty User.
	info, errText = drain("/sudo off")
	if errText != "" || !strings.Contains(info, "disabled") {
		t.Fatalf("/sudo off = (%q, %q), want disabled", info, errText)
	}
	if got := app.Status().RunAsUser; got != "" {
		t.Fatalf("Status().RunAsUser after /sudo off = %q, want empty", got)
	}

	// 7. Daemon EventStatus notification propagates RunAsUser onto ui.StatusBar.
	if err := srv.Notify(ctx, protocol.NotifyEvent, protocol.Event{
		SessionID: sessID,
		Seq:       2,
		Type:      protocol.EventStatus,
		Status: &protocol.StatusSnapshot{
			Mode:      "agent",
			Left:      "/srv/webapp",
			Right:     "mock - mock-model",
			RunAsUser: "postgres",
		},
	}); err != nil {
		t.Fatalf("Notify EventStatus: %v", err)
	}
	deadline := time.After(3 * time.Second)
	for {
		select {
		case st := <-recUI.gotCh:
			if st.RunAsUser == "postgres" {
				goto verifiedEvent
			}
		case <-deadline:
			t.Fatalf("timed out waiting for EventStatus RunAsUser=postgres (cached=%q)", app.Status().RunAsUser)
		}
	}

verifiedEvent:
	if got := app.Status().RunAsUser; got != "postgres" {
		t.Fatalf("Status().RunAsUser after EventStatus = %q, want postgres", got)
	}

	rpcMu.Lock()
	defer rpcMu.Unlock()
	if opsCalls != 0 {
		t.Fatalf("/sudo should route via project/setRunAs, not ops/invoke (opsCalls=%d)", opsCalls)
	}
	if len(setCalls) != 2 {
		t.Fatalf("project/setRunAs calls = %d, want 2 (%+v)", len(setCalls), setCalls)
	}
	if setCalls[0] != (protocol.ProjectSetRunAsParams{Root: root, HostID: hostID, User: "www-data"}) {
		t.Fatalf("first project/setRunAs params = %+v", setCalls[0])
	}
	if setCalls[1] != (protocol.ProjectSetRunAsParams{Root: root, HostID: hostID, User: ""}) {
		t.Fatalf("second project/setRunAs params = %+v", setCalls[1])
	}
}
