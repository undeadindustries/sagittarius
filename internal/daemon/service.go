package daemon

import (
	"fmt"
	"html"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	LaunchdLabel    = "com.undeadindustries.sagittarius.daemon"
	SystemdUnitName = "sagittarius-daemon.service"
	// WindowsStartupScript is the per-user Startup-folder launcher. Windows has
	// no user-level service manager that needs no elevation, so the Startup
	// folder is the least-privilege equivalent of a launchd agent.
	WindowsStartupScript = "sagittarius-daemon.cmd"
	serviceFilePerm      = 0o644
	serviceParentPerm    = 0o755
)

// ServiceManifestPath returns the user-level launchd plist, systemd unit, or
// Windows Startup-folder script path
// for targetOS and userHome.
func ServiceManifestPath(targetOS, userHome string) (string, error) {
	if strings.TrimSpace(userHome) == "" {
		return "", fmt.Errorf("daemon service: home directory is required")
	}
	switch targetOS {
	case "darwin":
		return filepath.Join(userHome, "Library", "LaunchAgents", LaunchdLabel+".plist"), nil
	case "linux":
		return filepath.Join(userHome, ".config", "systemd", "user", SystemdUnitName), nil
	case "windows":
		// %APPDATA% is <home>\AppData\Roaming for every non-roaming-redirected
		// profile; deriving it from home keeps the function pure and testable.
		return filepath.Join(userHome, "AppData", "Roaming", "Microsoft", "Windows",
			"Start Menu", "Programs", "Startup", WindowsStartupScript), nil
	default:
		return "", errUnsupportedServiceOS(targetOS)
	}
}

func errUnsupportedServiceOS(targetOS string) error {
	return fmt.Errorf("daemon service install is supported on darwin, linux, and windows (got %s)", targetOS)
}

// renderWindowsStartup renders a CRLF batch file that launches the daemon
// minimised. Windows paths cannot contain '"', so rejecting it closes the only
// quoting escape; '%' is doubled so cmd.exe does not expand it as a variable.
func renderWindowsStartup(bin string) (string, error) {
	if strings.ContainsAny(bin, "\"\r\n") {
		return "", fmt.Errorf("daemon service: binary path %q contains characters cmd.exe cannot quote", bin)
	}
	quoted := strings.ReplaceAll(bin, "%", "%%")
	lines := []string{
		"@echo off",
		"rem Sagittarius per-user AI coding daemon (installed by `sagittarius daemon install`).",
		`start "Sagittarius daemon" /min "` + quoted + `" daemon`,
		"",
	}
	return strings.Join(lines, "\r\n"), nil
}

// RenderServiceManifest renders the launchd plist or systemd --user unit for
// binaryPath and logPath.
func RenderServiceManifest(targetOS, binaryPath, logPath string) (string, error) {
	bin := strings.TrimSpace(binaryPath)
	if bin == "" {
		return "", fmt.Errorf("daemon service: binary path is required")
	}
	switch targetOS {
	case "darwin":
		escapedBin := html.EscapeString(bin)
		escapedLog := html.EscapeString(logPath)
		return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>%s</string>
  <key>ProgramArguments</key>
  <array>
    <string>%s</string>
    <string>daemon</string>
  </array>
  <key>RunAtLoad</key>
  <true/>
  <key>StandardOutPath</key>
  <string>%s</string>
  <key>StandardErrorPath</key>
  <string>%s</string>
</dict>
</plist>
`, LaunchdLabel, escapedBin, escapedLog, escapedLog), nil
	case "linux":
		return fmt.Sprintf(`[Unit]
Description=Sagittarius per-user AI coding daemon

[Service]
Type=simple
ExecStart=%q daemon
Restart=on-failure
RestartSec=2

[Install]
WantedBy=default.target
`, bin), nil
	case "windows":
		return renderWindowsStartup(bin)
	default:
		return "", errUnsupportedServiceOS(targetOS)
	}
}

// InstallUserService writes the launchd or systemd --user unit file for the
// current user and returns its path.
func InstallUserService(binaryPath, sagittariusHome string) (string, error) {
	userHome, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve user home: %w", err)
	}
	return InstallUserServiceAt(runtime.GOOS, userHome, binaryPath, filepath.Join(sagittariusHome, "logs", "daemon.log"))
}

// InstallUserServiceAt writes the user service manifest for targetOS under
// userHome (testable across OS targets).
func InstallUserServiceAt(targetOS, userHome, binaryPath, logPath string) (string, error) {
	unitPath, err := ServiceManifestPath(targetOS, userHome)
	if err != nil {
		return "", err
	}
	body, err := RenderServiceManifest(targetOS, binaryPath, logPath)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(unitPath), serviceParentPerm); err != nil {
		return "", fmt.Errorf("create service dir: %w", err)
	}
	if err := os.WriteFile(unitPath, []byte(body), serviceFilePerm); err != nil {
		return "", fmt.Errorf("write service unit %q: %w", unitPath, err)
	}
	return unitPath, nil
}

// UninstallUserService removes the user-level launchd or systemd unit file
// installed by InstallUserService.
func UninstallUserService() (string, error) {
	userHome, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve user home: %w", err)
	}
	unitPath, err := ServiceManifestPath(runtime.GOOS, userHome)
	if err != nil {
		return "", err
	}
	if err := os.Remove(unitPath); err != nil && !os.IsNotExist(err) {
		return "", fmt.Errorf("remove service unit %q: %w", unitPath, err)
	}
	return unitPath, nil
}
