// Package engine constructs and tears down host-agnostic Sagittarius sessions.
//
// Callers supply an explicit absolute workspace root and session identifier via
// Options so multiple project sessions can coexist in a single process without
// consulting the process working directory.
package engine
