// Package termservice manages workspace-scoped interactive PTY terminal
// sessions backed by tools.Host (local creack/pty on Unix, ConPTY on Windows,
// and RemoteHost over SSH sagittarius proxy). It provides bounded scrollback
// replay rings, credit-controlled subscriber delivery, workspace cwd
// confinement, and orphan-grace reaping without importing daemon or UI layers.
package termservice
