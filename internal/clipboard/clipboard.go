// Package clipboard copies text to the system clipboard, preferring a local
// clipboard mechanism (pbcopy/wl-copy/xclip/xsel/clip.exe via os/exec) and
// exposing an OSC 52 terminal escape sequence for remote sessions, where the
// local mechanism (if any) belongs to the wrong machine.
package clipboard

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// ErrUnavailable indicates no local clipboard mechanism is available; callers
// should fall back to the OSC 52 escape sequence (see OSC52Sequence).
var ErrUnavailable = errors.New("no local clipboard mechanism available")

// screenChunkSize is the largest payload GNU screen forwards inside a single
// DCS string; longer payloads are split across consecutive DCS strings.
const screenChunkSize = 76

const clipboardWriteTimeout = 5 * time.Second

func resolveClipboardCommand() (string, []string, bool) {
	switch runtime.GOOS {
	case "darwin":
		if p, err := exec.LookPath("pbcopy"); err == nil {
			return p, nil, true
		}
	case "windows":
		if p, err := exec.LookPath("clip.exe"); err == nil {
			return p, nil, true
		}
		if p, err := exec.LookPath("clip"); err == nil {
			return p, nil, true
		}
	default:
		if os.Getenv("WAYLAND_DISPLAY") != "" {
			if p, err := exec.LookPath("wl-copy"); err == nil {
				return p, nil, true
			}
		}
		if p, err := exec.LookPath("xclip"); err == nil {
			return p, []string{"-in", "-selection", "clipboard"}, true
		}
		if p, err := exec.LookPath("xsel"); err == nil {
			return p, []string{"--input", "--clipboard"}, true
		}
	}
	return "", nil, false
}

// Available reports whether a local clipboard mechanism is present.
func Available() bool {
	_, _, ok := resolveClipboardCommand()
	return ok
}

// Copy writes text to the local system clipboard. It returns ErrUnavailable
// when no local mechanism exists, so the caller can fall back to OSC 52.
func Copy(text string) error {
	bin, args, ok := resolveClipboardCommand()
	if !ok {
		return ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(context.Background(), clipboardWriteTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Stdin = strings.NewReader(text)
	// Leave Stdout/Stderr nil so os/exec binds them to /dev/null. On Linux/X11,
	// xclip forks a background child holding the selection that inherits open
	// stdout/stderr pipes; CombinedOutput() would block indefinitely waiting for
	// pipe EOF even after the parent exits.
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("write clipboard (%s): %w", bin, err)
	}
	return nil
}

// IsRemoteSession reports whether the process runs inside an SSH session. In
// that case a local clipboard binary (xclip, wl-copy) writes to the server's
// display, not the user's, so OSC 52 is the only path to the user's clipboard.
func IsRemoteSession(getenv func(string) string) bool {
	if getenv == nil {
		return false
	}
	return getenv("SSH_CONNECTION") != "" || getenv("SSH_TTY") != "" || getenv("SSH_CLIENT") != ""
}

// Native-selection phrases. Each one is meant to drop into "select with %s".
const (
	nativeSelectITerm   = "Option"
	nativeSelectApple   = "Fn, or Cmd-R"
	nativeSelectUnknown = "Fn in Terminal.app, Option in iTerm2, Shift in most others"
)

// NativeSelectionHint names how to select text with the terminal instead of the
// program. iTerm2 is recognized from LC_TERMINAL, which OpenSSH forwards, or
// from TERM_PROGRAM when the process is local. Terminal.app is recognized only
// from TERM_PROGRAM, which SSH does not forward. Anything else gets the list
// of keys, because the local terminal is unknown.
func NativeSelectionHint(getenv func(string) string) string {
	if getenv == nil {
		return nativeSelectUnknown
	}
	switch {
	case strings.EqualFold(getenv("LC_TERMINAL"), "iTerm2"), getenv("TERM_PROGRAM") == "iTerm.app":
		return nativeSelectITerm
	case getenv("TERM_PROGRAM") == "Apple_Terminal":
		return nativeSelectApple
	default:
		return nativeSelectUnknown
	}
}

// OSC52Sequence returns the OSC 52 terminal escape sequence that instructs a
// supporting terminal emulator to set its clipboard to text.
func OSC52Sequence(text string) string {
	return "\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte(text)) + "\a"
}

// OSC52SequenceForEnv returns the OSC 52 sequence wrapped for the terminal
// multiplexer the environment reports. Inside tmux it emits the plain sequence
// (honored when tmux's set-clipboard is on/external, the default) followed by a
// DCS passthrough copy (honored when allow-passthrough is on), so either tmux
// configuration reaches the outer terminal without user changes; a terminal
// that receives both sets the same text twice. Inside GNU screen the payload is
// split into chunked DCS strings, which screen forwards unchanged.
func OSC52SequenceForEnv(text string, getenv func(string) string) string {
	plain := OSC52Sequence(text)
	switch {
	case getenv("TMUX") != "":
		// tmux passthrough requires every ESC inside the DCS body to be doubled.
		return plain + "\x1bPtmux;" + strings.ReplaceAll(plain, "\x1b", "\x1b\x1b") + "\x1b\\"
	case getenv("STY") != "" || strings.HasPrefix(getenv("TERM"), "screen"):
		return screenWrap(base64.StdEncoding.EncodeToString([]byte(text)))
	default:
		return plain
	}
}

// screenWrap builds <DCS><OSC52 start><chunk><ST><DCS><chunk>...<BEL><ST>.
func screenWrap(b64 string) string {
	var b strings.Builder
	b.WriteString("\x1bP\x1b]52;c;")
	for i := 0; i < len(b64); i += screenChunkSize {
		if i > 0 {
			b.WriteString("\x1b\\\x1bP")
		}
		b.WriteString(b64[i:min(i+screenChunkSize, len(b64))])
	}
	b.WriteString("\a\x1b\\")
	return b.String()
}

// WriteOSC52 writes the environment-appropriate OSC 52 sequence for text to w.
// Callers inside a full-screen renderer must write to the terminal directly:
// Bubble Tea drops tea.Printf output while the alternate screen is active.
func WriteOSC52(w io.Writer, text string, getenv func(string) string) error {
	if _, err := io.WriteString(w, OSC52SequenceForEnv(text, getenv)); err != nil {
		return fmt.Errorf("write osc52: %w", err)
	}
	return nil
}
