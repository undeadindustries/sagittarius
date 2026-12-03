package main

import "github.com/undeadindustries/sagittarius/desktop/internal/bridge"

// LaunchFlags aliases bridge.LaunchFlags for main-package callers and tests.
type LaunchFlags = bridge.LaunchFlags

// ParseLaunchFlags strictly parses the desktop binary's own arguments; see
// bridge.ParseLaunchFlags for why unknown input is an error.
func ParseLaunchFlags(args []string) (LaunchFlags, error) {
	return bridge.ParseLaunchFlags(args)
}

// LaunchFlagsFromSecondInstance decodes a Wails single-instance hand-off.
func LaunchFlagsFromSecondInstance(args []string, data map[string]string) LaunchFlags {
	return bridge.LaunchFlagsFromSecondInstance(args, data)
}
