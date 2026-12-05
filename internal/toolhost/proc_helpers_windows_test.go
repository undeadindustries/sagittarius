//go:build windows

package toolhost_test

import "os"

// processGone is never reached on Windows: the only caller skips there. It
// exists so the shared conformance file compiles for GOOS=windows.
func processGone(int) bool { return true }

// forceKill is best-effort cleanup; see the Unix variant.
func forceKill(pid int) {
	if p, err := os.FindProcess(pid); err == nil {
		_ = p.Kill() // best effort: the test is already failing
	}
}
