package main

import "github.com/undeadindustries/sagittarius/desktop/internal/bridge"

// LaunchFlags aliases bridge.LaunchFlags for main-package callers and tests.
type LaunchFlags = bridge.LaunchFlags

func ParseLaunchFlags(args []string) LaunchFlags {
	return bridge.ParseLaunchFlags(args)
}

func LaunchFlagsFromSecondInstance(args []string, workingDir string, data map[string]string) LaunchFlags {
	return bridge.LaunchFlagsFromSecondInstance(args, workingDir, data)
}
