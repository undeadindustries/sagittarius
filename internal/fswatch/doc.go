// Package fswatch implements a focused, workspace-confined filesystem watcher
// backed by github.com/fsnotify/fsnotify.
//
// Why this package exists as a standalone leaf (importing only stdlib and
// fsnotify): both the local daemon (internal/daemon) and remote SSH proxies
// (internal/toolhost) need identical workspace confinement, macOS kqueue FD
// guards, git-sentinel detection, and burst debouncing without circular imports
// or duplicated filtering logic.
package fswatch
