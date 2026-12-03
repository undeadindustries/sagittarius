// Package client implements the pure Sagittarius Protocol v2 Go client, Unix
// socket path resolver, and background daemon spawner.
//
// Architectural boundary: this package imports only the Go standard library and
// pkg/protocol/... (enforced by internal/archtest) so external modules such as
// desktop/ never transitively depend on the agent engine or Charm TUI packages.
package client
