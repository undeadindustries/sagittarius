package launcher_test

import (
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/launcher"
)

func TestResolveSurfaceMatrix(t *testing.T) {
	t.Parallel()

	guiReady := launcher.EnvProbe{
		IsSSH:         false,
		HasDisplay:    true,
		DesktopBinary: "/Applications/Sagittarius.app/Contents/MacOS/Sagittarius",
	}
	sshSession := launcher.EnvProbe{
		IsSSH:         true,
		HasDisplay:    true,
		DesktopBinary: "/usr/local/bin/sagittarius-desktop",
	}
	noGUIInstalled := launcher.EnvProbe{
		IsSSH:         false,
		HasDisplay:    true,
		DesktopBinary: "",
	}
	headlessHost := launcher.EnvProbe{
		IsSSH:         false,
		HasDisplay:    false,
		DesktopBinary: "/usr/local/bin/sagittarius-desktop",
	}

	cases := []struct {
		name        string
		tui         bool
		gui         bool
		envUI       string
		cfgLaunch   string
		probe       launcher.EnvProbe
		want        launcher.Surface
		errContains string
	}{
		{name: "auto prefers GUI when ready", probe: guiReady, want: launcher.SurfaceGUI},
		{name: "auto falls back to TUI over SSH", probe: sshSession, want: launcher.SurfaceTUI},
		{name: "auto falls back to TUI when no GUI binary", probe: noGUIInstalled, want: launcher.SurfaceTUI},
		{name: "auto falls back to TUI without display", probe: headlessHost, want: launcher.SurfaceTUI},
		{name: "--tui overrides ready GUI", tui: true, probe: guiReady, want: launcher.SurfaceTUI},
		{name: "SAGITTARIUS_UI=tui overrides ready GUI", envUI: "tui", probe: guiReady, want: launcher.SurfaceTUI},
		{name: "ui.launch=tui overrides ready GUI", cfgLaunch: "tui", probe: guiReady, want: launcher.SurfaceTUI},
		{name: "--gui succeeds when ready", gui: true, probe: guiReady, want: launcher.SurfaceGUI},
		{name: "--gui errors with install hint when missing", gui: true, probe: noGUIInstalled, errContains: "not installed"},
		{name: "--gui errors over SSH", gui: true, probe: sshSession, errContains: "SSH"},
		{name: "--gui errors without display", gui: true, probe: headlessHost, errContains: "display"},
		{name: "--tui and --gui conflict", tui: true, gui: true, probe: guiReady, errContains: "cannot use both"},
		{name: "invalid SAGITTARIUS_UI rejected", envUI: "ncurses", probe: guiReady, errContains: "SAGITTARIUS_UI"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := launcher.ResolveSurface(tc.tui, tc.gui, tc.envUI, tc.cfgLaunch, tc.probe)
			if tc.errContains != "" {
				if err == nil || !strings.Contains(err.Error(), tc.errContains) {
					t.Fatalf("ResolveSurface error = %v, want substring %q", err, tc.errContains)
				}
				return
			}
			if err != nil {
				t.Fatalf("ResolveSurface unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("ResolveSurface = %q, want %q", got, tc.want)
			}
		})
	}
}
