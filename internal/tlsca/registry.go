package tlsca

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

const registrySchemaVersion = 1

var (
	// ErrNotEnrolled indicates a certificate's SHA-256 fingerprint is absent
	// from the daemon's pinned client registry even if its CA chain is valid.
	ErrNotEnrolled = errors.New("tlsca: client certificate is not enrolled")
	// ErrRevoked indicates an enrolled client certificate has been revoked.
	ErrRevoked = errors.New("tlsca: client certificate has been revoked")
	// ErrExpired indicates an enrolled client certificate is past its expiry.
	ErrExpired = errors.New("tlsca: client certificate has expired")
	// ErrDuplicateName indicates an active enrolled client already uses the name.
	ErrDuplicateName = errors.New("tlsca: client name is already enrolled")
	// ErrClientNotFound indicates no client entry matches the requested ID or name.
	ErrClientNotFound = errors.New("tlsca: client not found")
)

// ClientEntry records one enrolled client certificate pinned by SHA-256 DER
// fingerprint in clients.json.
type ClientEntry struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Fingerprint string     `json:"fingerprint"`
	Caps        []Cap      `json:"caps"`
	IssuedAt    time.Time  `json:"issuedAt"`
	ExpiresAt   time.Time  `json:"expiresAt"`
	RevokedAt   *time.Time `json:"revokedAt,omitempty"`
}

// Active reports whether the entry is neither revoked nor expired at now.
func (e ClientEntry) Active(now time.Time) bool {
	if e.RevokedAt != nil {
		return false
	}
	if !e.ExpiresAt.IsZero() && !now.Before(e.ExpiresAt) {
		return false
	}
	return true
}

type registryFile struct {
	Version int           `json:"version"`
	Clients []ClientEntry `json:"clients"`
}

// Registry provides mtime-cached read access and atomic 0600 updates to the
// daemon's pinned client certificate registry (clients.json).
type Registry struct {
	path string

	mu      sync.RWMutex
	modTime time.Time
	size    int64
	loaded  bool
	entries []ClientEntry
	byFP    map[string]ClientEntry
}

// OpenRegistry opens or prepares a Registry backed by path. A missing file is
// treated as an empty registry until the first write.
func OpenRegistry(path string) (*Registry, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, errors.New("tlsca: registry path is required")
	}
	r := &Registry{
		path: path,
		byFP: make(map[string]ClientEntry),
	}
	if err := r.Reload(); err != nil {
		return nil, err
	}
	return r, nil
}

// Path returns the backing file path of the registry.
func (r *Registry) Path() string { return r.path }

// Reload unconditionally reloads clients.json from disk.
func (r *Registry) Reload() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.loadLocked()
}

func (r *Registry) refreshIfChangedLocked() error {
	info, err := os.Stat(r.path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			r.entries = nil
			r.byFP = make(map[string]ClientEntry)
			r.modTime = time.Time{}
			r.size = 0
			r.loaded = true
			return nil
		}
		return fmt.Errorf("tlsca: stat registry %q: %w", r.path, err)
	}
	if r.loaded && info.ModTime().Equal(r.modTime) && info.Size() == r.size {
		return nil
	}
	return r.loadLocked()
}

func (r *Registry) loadLocked() error {
	info, err := os.Stat(r.path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			r.entries = nil
			r.byFP = make(map[string]ClientEntry)
			r.modTime = time.Time{}
			r.size = 0
			r.loaded = true
			return nil
		}
		return fmt.Errorf("tlsca: stat registry %q: %w", r.path, err)
	}
	data, err := os.ReadFile(r.path)
	if err != nil {
		return fmt.Errorf("tlsca: read registry %q: %w", r.path, err)
	}
	var rf registryFile
	if len(strings.TrimSpace(string(data))) > 0 {
		if err := json.Unmarshal(data, &rf); err != nil {
			return fmt.Errorf("tlsca: decode registry %q: %w", r.path, err)
		}
	}
	byFP := make(map[string]ClientEntry, len(rf.Clients))
	entries := make([]ClientEntry, 0, len(rf.Clients))
	for _, e := range rf.Clients {
		e.Fingerprint = strings.ToLower(strings.TrimSpace(e.Fingerprint))
		e.Caps = ExpandCaps(e.Caps)
		entries = append(entries, e)
		if e.Fingerprint != "" {
			byFP[e.Fingerprint] = e
		}
	}
	r.entries = entries
	r.byFP = byFP
	r.modTime = info.ModTime()
	r.size = info.Size()
	r.loaded = true
	return nil
}

// Lookup verifies that fingerprint is enrolled, unrevoked, and unexpired at now.
// It uses an mtime+size stat check so steady-state handshakes avoid disk reads.
func (r *Registry) Lookup(fingerprint string, now time.Time) (ClientEntry, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	fp := strings.ToLower(strings.TrimSpace(fingerprint))
	if fp == "" {
		return ClientEntry{}, ErrNotEnrolled
	}

	// Stat outside the lock so disk I/O never blocks concurrent readers/writers.
	info, statErr := os.Stat(r.path)

	// Fast path under read lock if file stat matches cache.
	r.mu.RLock()
	cacheHit := false
	if statErr == nil && r.loaded && info.ModTime().Equal(r.modTime) && info.Size() == r.size {
		cacheHit = true
	} else if errors.Is(statErr, fs.ErrNotExist) && r.loaded && r.modTime.IsZero() && r.size == 0 {
		cacheHit = true
	}
	if cacheHit {
		e, ok := r.byFP[fp]
		r.mu.RUnlock()
		return validateEntry(e, ok, now)
	}
	r.mu.RUnlock()

	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.refreshIfChangedLocked(); err != nil {
		return ClientEntry{}, err
	}
	e, ok := r.byFP[fp]
	return validateEntry(e, ok, now)
}

func validateEntry(e ClientEntry, ok bool, now time.Time) (ClientEntry, error) {
	if !ok {
		return ClientEntry{}, ErrNotEnrolled
	}
	if e.RevokedAt != nil {
		return e, ErrRevoked
	}
	if !e.ExpiresAt.IsZero() && !now.Before(e.ExpiresAt) {
		return e, ErrExpired
	}
	return e, nil
}

// Add appends a new client entry and persists clients.json atomically with 0600
// permissions. Duplicate active names or duplicate fingerprints are rejected.
func (r *Registry) Add(entry ClientEntry) error {
	if err := ValidateName(entry.Name); err != nil {
		return fmt.Errorf("tlsca: invalid client name: %w", err)
	}
	entry.Fingerprint = strings.ToLower(strings.TrimSpace(entry.Fingerprint))
	if len(entry.Fingerprint) != 64 {
		return fmt.Errorf("tlsca: invalid SHA-256 fingerprint %q", entry.Fingerprint)
	}
	entry.Caps = ExpandCaps(entry.Caps)
	if len(entry.Caps) == 0 {
		return errors.New("tlsca: client entry must have at least one capability")
	}
	if strings.TrimSpace(entry.ID) == "" {
		id, err := randomClientID()
		if err != nil {
			return err
		}
		entry.ID = id
	}
	if entry.IssuedAt.IsZero() {
		entry.IssuedAt = time.Now().UTC()
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.loadLocked(); err != nil {
		return err
	}
	if _, dup := r.byFP[entry.Fingerprint]; dup {
		return fmt.Errorf("tlsca: certificate fingerprint %s already enrolled", ShortFingerprint(entry.Fingerprint))
	}
	now := entry.IssuedAt
	for _, existing := range r.entries {
		if existing.Name == entry.Name && existing.Active(now) {
			return fmt.Errorf("%w: %q (revoke it first or choose another name)", ErrDuplicateName, entry.Name)
		}
	}

	r.entries = append(r.entries, entry)
	r.byFP[entry.Fingerprint] = entry
	return r.saveLocked()
}

// Revoke marks the client matching idOrName (exact ID or active Name) as
// revoked at now and persists clients.json atomically.
func (r *Registry) Revoke(idOrName string, now time.Time) (ClientEntry, error) {
	target := strings.TrimSpace(idOrName)
	if target == "" {
		return ClientEntry{}, errors.New("tlsca: client id or name is required")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.loadLocked(); err != nil {
		return ClientEntry{}, err
	}

	matchIdx := -1
	for i, e := range r.entries {
		if e.ID == target {
			matchIdx = i
			break
		}
	}
	if matchIdx == -1 {
		for i, e := range r.entries {
			if e.Name == target && e.RevokedAt == nil {
				if matchIdx != -1 {
					return ClientEntry{}, fmt.Errorf("tlsca: multiple active clients named %q; revoke by ID", target)
				}
				matchIdx = i
			}
		}
	}
	if matchIdx == -1 {
		// Check if an already-revoked entry has this name so the caller gets a
		// clear message instead of not-found.
		for _, e := range r.entries {
			if e.Name == target && e.RevokedAt != nil {
				return e, ErrRevoked
			}
		}
		return ClientEntry{}, fmt.Errorf("%w: %q", ErrClientNotFound, target)
	}
	if r.entries[matchIdx].RevokedAt != nil {
		return r.entries[matchIdx], ErrRevoked
	}

	ts := now.UTC()
	r.entries[matchIdx].RevokedAt = &ts
	updated := r.entries[matchIdx]
	r.byFP[updated.Fingerprint] = updated
	if err := r.saveLocked(); err != nil {
		return ClientEntry{}, err
	}
	return updated, nil
}

// List returns a sorted copy of all enrolled client entries (active and revoked).
func (r *Registry) List() ([]ClientEntry, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.refreshIfChangedLocked(); err != nil {
		return nil, err
	}
	out := make([]ClientEntry, len(r.entries))
	copy(out, r.entries)
	slices.SortFunc(out, func(a, b ClientEntry) int {
		if a.IssuedAt.Before(b.IssuedAt) {
			return -1
		}
		if a.IssuedAt.After(b.IssuedAt) {
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out, nil
}

// Reset clears all entries and persists an empty registry atomically (used when
// force-rotating the CA).
func (r *Registry) Reset() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.entries = nil
	r.byFP = make(map[string]ClientEntry)
	return r.saveLocked()
}

func (r *Registry) saveLocked() error {
	rf := registryFile{
		Version: registrySchemaVersion,
		Clients: r.entries,
	}
	if rf.Clients == nil {
		rf.Clients = []ClientEntry{}
	}
	raw, err := json.MarshalIndent(rf, "", "  ")
	if err != nil {
		return fmt.Errorf("tlsca: encode registry: %w", err)
	}
	raw = append(raw, '\n')
	if err := writeFileAtomic0600(r.path, raw); err != nil {
		return fmt.Errorf("tlsca: write registry: %w", err)
	}
	if info, err := os.Stat(r.path); err == nil {
		r.modTime = info.ModTime()
		r.size = info.Size()
		r.loaded = true
	}
	return nil
}

func randomClientID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("tlsca: generate client id: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}
