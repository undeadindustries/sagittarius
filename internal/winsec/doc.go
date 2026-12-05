// Package winsec holds the Windows security primitives Sagittarius needs to
// replace POSIX ownership and mode bits: the current user's SID, the token
// user of a peer process, and owner-only protected DACLs.
//
// It exists because 0600/0700 chmod calls are effectively no-ops on NTFS, so
// every place that relies on them for secrecy (daemon socket directory, TLS
// private keys) needs an explicit ACL on Windows. On other platforms the
// package is empty; callers use it only from _windows.go files.
package winsec
