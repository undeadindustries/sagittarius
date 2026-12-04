// Package remote manages OpenSSH subprocess transports, host profile
// resolution, checksum-verified binary provisioning (AD-201), and refcounted
// ToolHost connection pooling for Phase 4 remote workspaces.
//
// `internal/archtest` enforces that this package never imports
// `internal/credentials`, `internal/provider`, or `internal/agent`, and child
// `ssh` environments are scrubbed to a minimal allowlist so provider API keys
// never cross the wire.
package remote
