//go:build !windows

package toolhost

import (
	"errors"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestFormatLocalSudoError(t *testing.T) {
	t.Parallel()

	baseErr := errors.New("eof")
	cases := []struct {
		name     string
		stderr   string
		wantHint bool
	}{
		{name: "password required", stderr: "sudo: a password is required", wantHint: true},
		{name: "not allowed", stderr: "Sorry, user alice is not allowed to execute '/usr/local/bin/sagittarius proxy --root /srv' as appuser", wantHint: true},
		{name: "generic stderr", stderr: "unknown user: nobody99", wantHint: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := formatLocalSudoError(baseErr, "appuser", "/usr/local/bin/sagittarius", tc.stderr)
			if !errors.Is(err, baseErr) {
				t.Fatalf("formatted error did not wrap baseErr: %v", err)
			}
			msg := err.Error()
			hasHint := strings.Contains(msg, "NOPASSWD") && strings.Contains(msg, "ALL=(appuser)")
			if tc.wantHint && !hasHint {
				t.Fatalf("formatLocalSudoError = %q, want NOPASSWD sudoers hint", msg)
			}
			if !tc.wantHint && strings.Contains(msg, "NOPASSWD") {
				t.Fatalf("formatLocalSudoError = %q, unexpected NOPASSWD hint", msg)
			}
		})
	}
}

func TestScrubbedLocalSudoEnv(t *testing.T) {
	t.Parallel()

	dirty := []string{
		"PATH=/usr/local/bin:/usr/bin:/bin",
		"TERM=xterm-256color",
		"LANG=en_US.UTF-8",
		"LC_ALL=C.UTF-8",
		"LC_CTYPE=UTF-8",
		"TZ=UTC",
		"HOME=/Users/alice",
		"USER=alice",
		"LOGNAME=alice",
		"SAGITTARIUS_DIR=/Users/alice/.sagittarius",
		"OPENAI_API_KEY=sk-secret",
		"GEMINI_API_KEY=AIzaSecret",
		"ANTHROPIC_API_KEY=sk-ant-secret",
	}

	got := scrubbedLocalSudoEnv(dirty)
	want := []string{
		"PATH=/usr/local/bin:/usr/bin:/bin",
		"TERM=xterm-256color",
		"LANG=en_US.UTF-8",
		"LC_ALL=C.UTF-8",
		"LC_CTYPE=UTF-8",
		"TZ=UTC",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("scrubbedLocalSudoEnv = %v, want %v", got, want)
	}
}

func TestLocalSudoStreamClose_BoundedAndClosesPipes(t *testing.T) {
	t.Parallel()

	cmd := exec.Command("sh", "-c", "sleep 30")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		t.Fatal(err)
	}

	stream := &localSudoStream{
		cmd:       cmd,
		stdin:     stdin,
		stdout:    stdout,
		closeWait: 50 * time.Millisecond,
		killWait:  100 * time.Millisecond,
	}

	start := time.Now()
	_ = stream.Close()
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("Close() took %v, want bounded teardown", elapsed)
	}
	// Both pipes must already be closed.
	if _, wErr := stream.Write([]byte("x")); wErr == nil {
		t.Fatal("expected Write after Close to fail")
	}
	buf := make([]byte, 4)
	if _, rErr := stream.Read(buf); rErr == nil {
		t.Fatal("expected Read after Close to fail")
	}
}
