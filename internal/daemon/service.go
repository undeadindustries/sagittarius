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
	LaunchdLabel      = "com.undeadindustries.sagittarius.daemon"
	SystemdUnitName   = "sagittarius-daemon.service"
	serviceFilePerm   = 0o644
	serviceParentPerm = 0o755
)

// ServiceManifestPath returns the user-level launchd or systemd unit file path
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
	default:
		return "", fmt.Errorf("daemon service install is supported on darwin and linux (got %s)", targetOS)
	}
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
	default:
		return "", fmt.Errorf("daemon service install is supported on darwin and linux (got %s)", targetOS)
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
