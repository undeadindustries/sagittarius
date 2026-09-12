package e2e

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/client"
	"github.com/undeadindustries/sagittarius/internal/host"
	"github.com/undeadindustries/sagittarius/internal/protocol"
)

func TestE2E_ServeStdioPromptAndDenyConfirm(t *testing.T) {
	skipUnlessMock(t)
	bin := sagittariusBin(t)
	srv := mockChatServer(t, mockModel, "e2e.txt", "ok")
	home := mockHome(t, srv.URL, mockModel)
	work := t.TempDir()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, bin, "serve", "--stdio", "--root", work)
	cmd.Dir = work
	cmd.Env = mockEnv(home, "e2e-serve")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill() }()

	cli := client.New(&stdioPair{r: stdout, w: stdin})
	go func() { _ = cli.Serve(ctx) }()
	cli.AutoDenyConfirms()

	if _, err := cli.Initialize(ctx, protocol.ImplementationInfo{Name: "e2e", Version: "1"}); err != nil {
		t.Fatalf("initialize: %v", err)
	}
	h, err := cli.SessionNew(ctx, protocol.SessionNewParams{Root: work})
	if err != nil {
		t.Fatalf("session/new: %v", err)
	}
	if err := cli.Prompt(ctx, h.SessionID, []protocol.ContentBlock{{Type: protocol.ContentText, Text: "write e2e.txt with content ok"}}); err != nil {
		t.Fatalf("prompt: %v", err)
	}
	if _, err := os.Stat(filepath.Join(work, "e2e.txt")); err == nil {
		t.Fatal("denied confirm still wrote e2e.txt")
	}
}

type stdioPair struct {
	r io.ReadCloser
	w io.WriteCloser
}

func (p *stdioPair) Read(b []byte) (int, error)  { return p.r.Read(b) }
func (p *stdioPair) Write(b []byte) (int, error) { return p.w.Write(b) }
func (p *stdioPair) Close() error {
	_ = p.r.Close()
	return p.w.Close()
}

func TestE2E_AttachUnixPromptAndDenyConfirm(t *testing.T) {
	skipUnlessMock(t)
	bin := sagittariusBin(t)
	srv := mockChatServer(t, mockModel, "e2e.txt", "ok")
	home := mockHome(t, srv.URL, mockModel)
	work := t.TempDir()
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("HOME", home)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, bin, "serve", "--stdio", "--root", work)
	cmd.Dir = work
	cmd.Env = mockEnv(home, "e2e-unix")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill() }()

	owner := client.New(&stdioPair{r: stdout, w: stdin})
	go func() { _ = owner.Serve(ctx) }()
	if _, err := owner.Initialize(ctx, protocol.ImplementationInfo{Name: "e2e-owner", Version: "1"}); err != nil {
		t.Fatalf("initialize: %v", err)
	}
	h, err := owner.SessionNew(ctx, protocol.SessionNewParams{Root: work})
	if err != nil {
		t.Fatalf("session/new: %v", err)
	}
	sock, err := host.SocketPath(work, h.SessionID)
	if err != nil {
		t.Fatalf("socket path: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(sock); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("attach socket never appeared at %s", sock)
		}
		time.Sleep(50 * time.Millisecond)
	}

	att := exec.CommandContext(ctx, bin, "attach", "--stdio", h.SessionID)
	att.Env = mockEnv(home, "")
	attIn, err := att.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	attOut, err := att.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	att.Stderr = os.Stderr
	if err := att.Start(); err != nil {
		t.Fatalf("attach start: %v", err)
	}
	defer func() { _ = att.Process.Kill() }()

	peer := client.New(&stdioPair{r: attOut, w: attIn})
	go func() { _ = peer.Serve(ctx) }()
	peer.AutoDenyConfirms()
	if _, err := peer.Initialize(ctx, protocol.ImplementationInfo{Name: "e2e-attach", Version: "1"}); err != nil {
		t.Fatalf("attach initialize: %v", err)
	}
	if err := peer.Prompt(ctx, h.SessionID, []protocol.ContentBlock{{Type: protocol.ContentText, Text: "write e2e.txt with content ok"}}); err != nil {
		t.Fatalf("attach prompt: %v", err)
	}
	if _, err := os.Stat(filepath.Join(work, "e2e.txt")); err == nil {
		t.Fatal("denied confirm still wrote e2e.txt")
	}
}
