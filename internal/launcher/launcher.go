// Package launcher resolves whether an interactive CLI invocation should open
// the desktop GUI or the terminal UI (AD-202) and hands CLI session arguments
// into a daemon-managed session when launching the GUI.
package launcher

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/daemon"
	"github.com/undeadindustries/sagittarius/internal/version"
	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

// Surface identifies the interactive frontend chosen for a CLI launch.
type Surface string

const (
	SurfaceTUI Surface = "tui"
	SurfaceGUI Surface = "gui"

	// EnvSagittariusUI overrides ui.launch ("auto", "tui", or "gui").
	EnvSagittariusUI = "SAGITTARIUS_UI"
	// EnvDesktopBin overrides desktop binary discovery (used by tests and dev
	// builds).
	EnvDesktopBin = "SAGITTARIUS_DESKTOP_BIN"
	// EnvAssumeDisplay forces HasDisplay=true in headless CI tests exercising
	// the GUI launcher hand-off.
	EnvAssumeDisplay = "SAGITTARIUS_ASSUME_DISPLAY"

	// orphanCloseTimeout bounds the cleanup call after a failed desktop start,
	// which runs even when the caller's context is already done.
	orphanCloseTimeout = 5 * time.Second
	// desktopEarlyExitGrace is how long LaunchDesktop waits after cmd.Start() to
	// detect an immediate non-zero exit (such as CLI/desktop flag version skew).
	desktopEarlyExitGrace = 500 * time.Millisecond
)

// EnvProbe captures host environment signals consulted by ResolveSurface.
type EnvProbe struct {
	IsSSH         bool
	HasDisplay    bool
	DesktopBinary string
}

// ProbeHost inspects the current OS environment and filesystem for SSH session
// markers, local graphical display availability, and an installed desktop
// binary.
func ProbeHost() EnvProbe {
	isSSH := os.Getenv("SSH_CONNECTION") != "" ||
		os.Getenv("SSH_TTY") != "" ||
		os.Getenv("SSH_CLIENT") != ""

	hasDisplay := os.Getenv(EnvAssumeDisplay) == "1"
	if !hasDisplay {
		switch runtime.GOOS {
		case "linux":
			hasDisplay = os.Getenv("DISPLAY") != "" || os.Getenv("WAYLAND_DISPLAY") != ""
		case "darwin", "windows":
			hasDisplay = !isSSH && os.Getenv("TERM") != "dumb"
		}
	}

	return EnvProbe{
		IsSSH:         isSSH,
		HasDisplay:    hasDisplay,
		DesktopBinary: FindDesktopBinary(),
	}
}

// FindDesktopBinary locates an installed Sagittarius desktop executable, or
// returns "" when none is installed.
func FindDesktopBinary() string {
	if override := strings.TrimSpace(os.Getenv(EnvDesktopBin)); override != "" {
		if isExecutable(override) {
			return override
		}
		return ""
	}

	if exe, err := os.Executable(); err == nil {
		sibling := filepath.Join(filepath.Dir(exe), "sagittarius-desktop")
		if runtime.GOOS == "windows" {
			sibling += ".exe"
		}
		if isExecutable(sibling) {
			return sibling
		}
	}

	home, homeErr := os.UserHomeDir()
	if homeErr != nil {
		home = ""
	}
	for _, c := range desktopCandidates(runtime.GOOS, home, os.Getenv) {
		if isExecutable(c) {
			return c
		}
	}

	if p, err := exec.LookPath("sagittarius-desktop"); err == nil {
		return p
	}
	return ""
}

// desktopCandidates lists well-known desktop install locations for goos in
// preference order. Menu- and Explorer-launched processes get a minimal PATH,
// so LookPath alone misses the locations our packages install to. getenv is
// injected for tests.
func desktopCandidates(goos, home string, getenv func(string) string) []string {
	var out []string
	switch goos {
	case "darwin":
		out = append(out, "/Applications/Sagittarius.app/Contents/MacOS/Sagittarius")
		if home != "" {
			out = append(out, filepath.Join(home, "Applications", "Sagittarius.app", "Contents", "MacOS", "Sagittarius"))
		}
	case "windows":
		const exe = "sagittarius-desktop.exe"
		if local := getenv("LOCALAPPDATA"); local != "" {
			out = append(out, filepath.Join(local, "Programs", "Sagittarius", exe))
		}
		if pf := getenv("ProgramFiles"); pf != "" {
			out = append(out, filepath.Join(pf, "Sagittarius", exe))
		}
	default:
		out = append(out, "/usr/bin/sagittarius-desktop", "/usr/local/bin/sagittarius-desktop")
		if home != "" {
			out = append(out, filepath.Join(home, ".local", "bin", "sagittarius-desktop"))
		}
	}
	return out
}

// desktopInstallHint names the install route for goos so the --gui error
// tells the user what to run rather than only what is missing.
func desktopInstallHint(goos string) string {
	switch goos {
	case "darwin":
		return "install Sagittarius.app in /Applications from GitHub Releases or build with `make desktop-app`"
	case "windows":
		return "install sagittarius-desktop.exe from the GitHub release zip next to sagittarius.exe"
	default:
		return "install the sagittarius-desktop .deb or tar.gz from the GitHub release"
	}
}

func isExecutable(path string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return false
	}
	if runtime.GOOS == "windows" {
		return true
	}
	return info.Mode()&0o111 != 0
}

// ResolveSurface decides whether an interactive invocation should run the TUI
// or hand off to the desktop GUI (AD-202).
func ResolveSurface(forceTUI, forceGUI bool, envUI, settingsLaunch string, probe EnvProbe) (Surface, error) {
	if forceTUI && forceGUI {
		return "", errors.New("cannot use both --tui and --gui together")
	}

	desired := config.UILaunchAuto
	explicitGUI := false

	switch {
	case forceTUI:
		return SurfaceTUI, nil
	case forceGUI:
		desired = config.UILaunchGUI
		explicitGUI = true
	case strings.TrimSpace(envUI) != "":
		parsed, err := config.ParseUILaunch(envUI)
		if err != nil {
			return "", fmt.Errorf("%s: %w", EnvSagittariusUI, err)
		}
		desired = parsed
		explicitGUI = parsed == config.UILaunchGUI
	case strings.TrimSpace(settingsLaunch) != "":
		parsed, err := config.ParseUILaunch(settingsLaunch)
		if err == nil {
			desired = parsed
			explicitGUI = parsed == config.UILaunchGUI
		}
	}

	if desired == config.UILaunchTUI {
		return SurfaceTUI, nil
	}

	if probe.IsSSH {
		if explicitGUI {
			return "", errors.New("desktop GUI cannot launch over SSH; use --tui (or omit --gui)")
		}
		return SurfaceTUI, nil
	}
	if !probe.HasDisplay {
		if explicitGUI {
			return "", errors.New("desktop GUI requires a local graphical display; use --tui")
		}
		return SurfaceTUI, nil
	}
	if strings.TrimSpace(probe.DesktopBinary) == "" {
		if explicitGUI {
			return "", fmt.Errorf("sagittarius desktop app is not installed (%s, or run with --tui)", desktopInstallHint(runtime.GOOS))
		}
		return SurfaceTUI, nil
	}
	return SurfaceGUI, nil
}

// HandOffRequest carries the CLI startup arguments forwarded into a daemon
// session before spawning the desktop app.
type HandOffRequest struct {
	DesktopBinary string
	SocketPath    string
	WorkDir       string
	HostID        string
	Resume        string
	ModelOverride string
	Mode          string
	Approval      string
	Yolo          bool
	ReadOnly      bool
	NewWindow     bool
}

// BuildDesktopArgs constructs the argv passed to the desktop executable for a
// daemon-backed session hand-off.
func BuildDesktopArgs(sockPath string, handle *protocol.SessionHandle, req HandOffRequest) []string {
	args := []string{
		"--socket", sockPath,
		"--session", handle.SessionID,
		"--cwd", handle.Root,
	}
	if req.NewWindow {
		hostID := strings.TrimSpace(handle.HostID)
		if hostID == "" {
			hostID = strings.TrimSpace(req.HostID)
		}
		if hostID != "" {
			args = append(args, "--host", hostID)
		}
		args = append(args, "--new-window")
		if strings.TrimSpace(req.Resume) != "" {
			args = append(args, "--window-kind", "chat")
		} else {
			args = append(args, "--window-kind", "project")
		}
	}
	return args
}

// LaunchDesktop connects (or auto-spawns) the local daemon, opens or resumes
// the target session with the CLI's resolved flags, and starts the desktop
// executable pointed at that session.
func LaunchDesktop(ctx context.Context, req HandOffRequest) (*protocol.SessionHandle, error) {
	sockPath := strings.TrimSpace(req.SocketPath)
	if sockPath == "" {
		var err error
		sockPath, err = daemon.ResolveSocketPath()
		if err != nil {
			return nil, err
		}
	}

	cli, _, err := client.DialOrStartDaemon(ctx, client.DialOptions{
		SocketPath:    sockPath,
		ClientName:    "sagittarius-launcher",
		ClientVersion: version.String(),
		AutoSpawn:     true,
	})
	if err != nil {
		return nil, err
	}
	defer func() { _ = cli.Close() }()

	var handle *protocol.SessionHandle
	if strings.TrimSpace(req.Resume) != "" {
		handle, err = cli.SessionResume(ctx, protocol.SessionResumeParams{
			Root:     req.WorkDir,
			HostID:   req.HostID,
			Ref:      req.Resume,
			Mode:     req.Mode,
			Model:    req.ModelOverride,
			Approval: req.Approval,
			Yolo:     req.Yolo,
			ReadOnly: req.ReadOnly,
		})
	} else {
		handle, err = cli.SessionNew(ctx, protocol.SessionNewParams{
			Root:     req.WorkDir,
			HostID:   req.HostID,
			Mode:     req.Mode,
			Model:    req.ModelOverride,
			Approval: req.Approval,
			Yolo:     req.Yolo,
			ReadOnly: req.ReadOnly,
		})
	}
	if err != nil {
		return nil, err
	}

	cmd := exec.Command(req.DesktopBinary, BuildDesktopArgs(sockPath, handle, req)...)
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	detachDesktopProcess(cmd)
	if err := cmd.Start(); err != nil {
		startErr := fmt.Errorf("launch desktop app %q: %w", req.DesktopBinary, err)
		return nil, closeOrphanedSession(ctx, cli, handle, startErr)
	}

	// Catch immediate startup failures (for example version skew where an older
	// desktop binary exits non-zero on --new-window) without blocking normal GUI
	// startup or a fast exit-0 single-instance hand-off.
	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
	}()
	timer := time.NewTimer(desktopEarlyExitGrace)
	defer timer.Stop()
	select {
	case waitErr := <-waitCh:
		if waitErr != nil {
			exitErr := fmt.Errorf("desktop app %q exited immediately (%w); ensure the desktop app is up to date", req.DesktopBinary, waitErr)
			return nil, closeOrphanedSession(ctx, cli, handle, exitErr)
		}
	case <-timer.C:
	case <-ctx.Done():
	}
	return handle, nil
}

// closeOrphanedSession closes a session this launch opened when the desktop app
// it was opened for never started, so the daemon does not keep an unattached
// session (and its LSP pool) alive. A session that was already live belongs to
// other clients and is left alone.
func closeOrphanedSession(ctx context.Context, cli *client.Client, handle *protocol.SessionHandle, cause error) error {
	if !handle.Created {
		return cause
	}
	closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), orphanCloseTimeout)
	defer cancel()
	if err := cli.SessionClose(closeCtx, handle.SessionID); err != nil {
		return errors.Join(cause, fmt.Errorf("close orphaned session %s: %w", handle.SessionID, err))
	}
	return cause
}
