// Package host constructs a workspace-bound Sagittarius session.
//
// Open is the single factory used by the TUI, headless paths, and serve.
// Callers pass an explicit Root; the factory never calls os.Getwd itself.
package host
