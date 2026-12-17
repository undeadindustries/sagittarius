package bubbletea

import (
	"errors"
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"

	"github.com/undeadindustries/sagittarius/internal/ui"
	"github.com/undeadindustries/sagittarius/internal/ui/theme"
)

func TestRenderFooterSudoBadge(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name         string
		status       ui.StatusBar
		width        int
		wantContains []string
		wantAbsent   []string
	}{
		{
			name: "no badge when RunAsUser empty",
			status: ui.StatusBar{
				Left:  "~/src/app",
				Right: "gemini - gemini-flash",
			},
			width:        80,
			wantContains: []string{"~/src/app", "gemini - gemini-flash"},
			wantAbsent:   []string{"sudo:"},
		},
		{
			name: "renders compact sudo badge alongside workspace",
			status: ui.StatusBar{
				Left:      "~/src/app",
				Right:     "gemini - gemini-flash",
				RunAsUser: "www-data",
			},
			width:        80,
			wantContains: []string{"sudo:www-data", "~/src/app", "gemini - gemini-flash"},
		},
		{
			name: "renders sudo badge even when Left is empty",
			status: ui.StatusBar{
				Left:      "",
				Right:     "gemini - gemini-flash",
				RunAsUser: "deploy",
			},
			width:        80,
			wantContains: []string{"sudo:deploy", "gemini - gemini-flash"},
		},
		{
			name: "narrow terminal keeps sudo badge ahead of workspace path without overflow",
			status: ui.StatusBar{
				Left:      "~/src/very/long/project/workspace/path",
				Right:     "gemini - gemini-flash  ·  50% ctx",
				RunAsUser: "www-data",
			},
			width:        50,
			wantContains: []string{"sudo:www-data", "gemini - gemini-flash"},
		},
	}

	th := theme.Resolve("default", false)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			out := renderFooter(tc.status, th, tc.width)
			line1 := strings.SplitN(out, "\n", 2)[0]
			if w := lipgloss.Width(line1); w > tc.width {
				t.Fatalf("footer line 1 width = %d, exceeds terminal width %d: %q", w, tc.width, stripANSI(line1))
			}
			plain := stripANSI(line1)
			for _, want := range tc.wantContains {
				if !strings.Contains(plain, want) {
					t.Errorf("footer line 1 %q missing %q", plain, want)
				}
			}
			for _, banned := range tc.wantAbsent {
				if strings.Contains(plain, banned) {
					t.Errorf("footer line 1 %q unexpectedly contains %q", plain, banned)
				}
			}
		})
	}
}

func TestStatusMsgPersistsRunAsUserAcrossTurnDone(t *testing.T) {
	t.Parallel()

	m := newModel(ui.Options{ThemeName: "greyscale"}, quitApp{}, NewTerminal(ui.Options{}))
	updated, _ := m.Update(statusMsg{
		status: ui.StatusBar{
			Left:      "~/src/app",
			Right:     "mock - model",
			Mode:      "agent",
			RunAsUser: "postgres",
		},
	})
	got := updated.(*model)
	if got.status.RunAsUser != "postgres" || got.idleStatus.RunAsUser != "postgres" {
		t.Fatalf("after statusMsg: status=%q idle=%q, want postgres", got.status.RunAsUser, got.idleStatus.RunAsUser)
	}

	got.handleStream(ui.StreamEvent{Type: ui.StreamDone})
	if got.status.RunAsUser != "postgres" {
		t.Fatalf("after StreamDone: status.RunAsUser = %q, want postgres", got.status.RunAsUser)
	}
}

func TestPermissionDeniedSudoTip(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		goos      string
		isRemote  bool
		runAsUser string
		errText   string
		wantTip   bool
	}{
		{
			name:    "permission denied triggers tip when inactive on Unix",
			goos:    "linux",
			errText: "open /var/www/index.html: permission denied",
			wantTip: true,
		},
		{
			name:    "EACCES triggers tip when inactive on Unix",
			goos:    "darwin",
			errText: "write failed (EACCES)",
			wantTip: true,
		},
		{
			name:      "suppressed when RunAsUser is active",
			goos:      "linux",
			runAsUser: "www-data",
			errText:   "open /var/www/index.html: permission denied",
			wantTip:   false,
		},
		{
			name:    "unrelated error untouched",
			goos:    "linux",
			errText: "file not found",
			wantTip: false,
		},
		{
			name:    "not duplicated if tip already mentions /sudo",
			goos:    "linux",
			errText: "permission denied; run /sudo www-data",
			wantTip: false,
		},
		{
			name:     "suppressed on local Windows session",
			goos:     "windows",
			isRemote: false,
			errText:  "open C:\\locked\\file.txt: permission denied",
			wantTip:  false,
		},
		{
			name:     "shown on Windows when connected to remote Unix host",
			goos:     "windows",
			isRemote: true,
			errText:  "open /var/www/index.html: permission denied",
			wantTip:  true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := appendSudoPermissionTipForOS(tc.goos, tc.errText, tc.runAsUser, tc.isRemote)
			hasTip := strings.Contains(got, sudoPermissionTip)
			if hasTip != tc.wantTip {
				t.Fatalf("appendSudoPermissionTipForOS(%q, %q, %q, %v) = %q (hasTip=%v, want %v)", tc.goos, tc.errText, tc.runAsUser, tc.isRemote, got, hasTip, tc.wantTip)
			}
		})
	}
}

func TestStreamToolResultAndStreamErrorPermissionTip(t *testing.T) {
	t.Parallel()

	m := newModel(ui.Options{ThemeName: "greyscale"}, quitApp{}, NewTerminal(ui.Options{}))

	// Tool error with permission denied appends the tip.
	m.handleStream(ui.StreamEvent{Type: ui.StreamToolStart, ToolCallID: "c1", ToolName: "write_file", Text: "/var/www/a"})
	m.handleStream(ui.StreamEvent{
		Type:       ui.StreamToolResult,
		ToolCallID: "c1",
		ToolName:   "write_file",
		Text:       "open /var/www/a: permission denied",
		IsError:    true,
	})
	if body := m.cardByID["c1"].body; !strings.Contains(body, sudoPermissionTip) {
		t.Fatalf("tool error card body = %q, want sudo tip", body)
	}

	// Non-error tool output mentioning "permission denied" must NOT append tip.
	m.handleStream(ui.StreamEvent{Type: ui.StreamToolStart, ToolCallID: "c2", ToolName: "read_file", Text: "notes.txt"})
	m.handleStream(ui.StreamEvent{
		Type:       ui.StreamToolResult,
		ToolCallID: "c2",
		ToolName:   "read_file",
		Text:       "example log: permission denied",
		IsError:    false,
	})
	if body := m.cardByID["c2"].body; strings.Contains(body, sudoPermissionTip) {
		t.Fatalf("non-error tool card body unexpectedly received sudo tip: %q", body)
	}

	// StreamError with EACCES appends the tip when RunAsUser == "".
	m.handleStream(ui.StreamEvent{Type: ui.StreamError, Err: errors.New("stat /etc/shadow: EACCES")})
	last := m.blocks[len(m.blocks)-1]
	if last.role != roleError || !strings.Contains(last.text, sudoPermissionTip) {
		t.Fatalf("StreamError block = %+v, want roleError with sudo tip", last)
	}

	// Once RunAsUser is active, StreamError does not append the tip.
	m.status.RunAsUser = "www-data"
	m.handleStream(ui.StreamEvent{Type: ui.StreamError, Text: "permission denied"})
	last = m.blocks[len(m.blocks)-1]
	if strings.Contains(last.text, sudoPermissionTip) {
		t.Fatalf("StreamError with active RunAsUser should not append sudo tip: %q", last.text)
	}
}
