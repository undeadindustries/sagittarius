package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// noDesktopSentinel is a SAGITTARIUS_DESKTOP_BIN value that is never an
// executable. A non-empty override short-circuits launcher.FindDesktopBinary,
// so no test in this package can discover and launch a Sagittarius.app that
// is installed on the developer's machine.
var noDesktopSentinel = filepath.Join(os.TempDir(), "sagittarius-test-no-desktop", "absent")

// TestMain pins desktop discovery to "not installed" for the whole package.
// Without it, any test reaching the GUI hand-off would open the real
// /Applications/Sagittarius.app with a temporary SAGITTARIUS_HOME and attach
// the user's running app to a throwaway daemon. Tests that need a desktop
// binary still override the variable with t.Setenv.
func TestMain(m *testing.M) {
	if err := os.Setenv("SAGITTARIUS_DESKTOP_BIN", noDesktopSentinel); err != nil {
		fmt.Fprintf(os.Stderr, "pin SAGITTARIUS_DESKTOP_BIN: %v\n", err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}
