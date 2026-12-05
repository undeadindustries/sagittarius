// Package tlsca manages the per-daemon local Certificate Authority, server and
// client X.509 certificates, capability URI SANs, and pinned client registry
// for the opt-in TCP + mutual TLS 1.3 daemon listener (AD-204).
//
// It uses only the Go standard library crypto stack and internal/credentials
// for CA private-key storage so no third-party PKI dependencies are introduced.
package tlsca
