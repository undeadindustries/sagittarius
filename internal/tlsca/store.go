package tlsca

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/undeadindustries/sagittarius/internal/credentials"
)

const (
	caCertFilename     = "ca.crt"
	serverCertFilename = "server.crt"
	serverKeyFilename  = "server.key"
	registryFilename   = "clients.json"
)

// ErrAlreadyInitialized indicates the daemon TLS directory already holds a CA
// certificate and ForceRotate was not requested.
var ErrAlreadyInitialized = errors.New("tlsca: daemon TLS CA is already initialized (pass --force-rotate to replace)")

// ErrNotInitialized indicates the daemon TLS directory has not been initialized
// with `sagittarius daemon tls init`.
var ErrNotInitialized = errors.New("tlsca: daemon TLS CA is not initialized (run 'sagittarius daemon tls init')")

// CAKeyStore abstracts secure storage for the daemon CA private key so tests
// can inject an in-memory store without touching the OS keychain.
type CAKeyStore interface {
	GetCAKey(ctx context.Context) (string, error)
	SetCAKey(ctx context.Context, keyPEM string) error
	DeleteCAKey(ctx context.Context) error
}

type credentialsCAKeyStore struct{}

func (credentialsCAKeyStore) GetCAKey(ctx context.Context) (string, error) {
	return credentials.GetDaemonCAKey(ctx)
}

func (credentialsCAKeyStore) SetCAKey(ctx context.Context, keyPEM string) error {
	return credentials.SetDaemonCAKey(ctx, keyPEM)
}

func (credentialsCAKeyStore) DeleteCAKey(ctx context.Context) error {
	return credentials.DeleteDaemonCAKey(ctx)
}

// Store manages the on-disk daemon TLS directory (<home>/daemon/tls) and the
// CA private key stored in CAKeyStore.
type Store struct {
	dir      string
	keyStore CAKeyStore
}

// DefaultDir returns the canonical daemon TLS directory under sagittariusHome.
func DefaultDir(sagittariusHome string) string {
	return filepath.Join(sagittariusHome, "daemon", "tls")
}

// NewStore creates a Store rooted at dir. When keyStore is nil, the default
// credentials keychain/encrypted-file backend is used.
func NewStore(dir string, keyStore CAKeyStore) *Store {
	if keyStore == nil {
		keyStore = credentialsCAKeyStore{}
	}
	return &Store{dir: dir, keyStore: keyStore}
}

// Dir returns the store's backing directory.
func (s *Store) Dir() string { return s.dir }

// CACertPath returns the path to ca.crt.
func (s *Store) CACertPath() string { return filepath.Join(s.dir, caCertFilename) }

// ServerCertPath returns the path to server.crt.
func (s *Store) ServerCertPath() string { return filepath.Join(s.dir, serverCertFilename) }

// ServerKeyPath returns the path to server.key.
func (s *Store) ServerKeyPath() string { return filepath.Join(s.dir, serverKeyFilename) }

// RegistryPath returns the path to clients.json.
func (s *Store) RegistryPath() string { return filepath.Join(s.dir, registryFilename) }

// Initialized reports whether ca.crt, server.crt, and server.key all exist.
func (s *Store) Initialized() bool {
	for _, p := range []string{s.CACertPath(), s.ServerCertPath(), s.ServerKeyPath()} {
		if _, err := os.Stat(p); err != nil {
			return false
		}
	}
	return true
}

// InitOptions configures Store.Init.
type InitOptions struct {
	Name        string
	SANs        []string
	ForceRotate bool
	Now         time.Time
}

// InitResult summarizes the artifacts written by Store.Init.
type InitResult struct {
	Dir               string
	CAFingerprint     string
	ServerFingerprint string
	ServerNotAfter    time.Time
	ServerDNSNames    []string
	ServerIPs         []string
}

// Init creates a new local CA, saves the CA private key in secure storage,
// issues the daemon server cert/key (0600), and initializes an empty pinned
// client registry. It refuses to overwrite an existing CA unless ForceRotate is
// true.
func (s *Store) Init(ctx context.Context, opts InitOptions) (*InitResult, error) {
	if !opts.ForceRotate {
		if _, err := os.Stat(s.CACertPath()); err == nil {
			return nil, ErrAlreadyInitialized
		}
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if err := ensureSecureDir(s.dir); err != nil {
		return nil, err
	}

	ca, err := InitCA(opts.Name, now)
	if err != nil {
		return nil, err
	}
	srvCertPEM, srvKeyPEM, srvCert, err := ca.IssueServer(opts.SANs, now, DefaultServerTTL)
	if err != nil {
		return nil, err
	}

	// Store the CA private key in secure storage BEFORE publishing ca.crt so
	// we never leave an initialized directory whose CA key failed to persist.
	if err := s.keyStore.SetCAKey(ctx, string(ca.KeyPEM)); err != nil {
		return nil, fmt.Errorf("tlsca: persist CA key: %w", err)
	}
	if err := writeFileAtomic0600(s.CACertPath(), ca.CertPEM); err != nil {
		return nil, fmt.Errorf("tlsca: write ca.crt: %w", err)
	}
	if err := writeFileAtomic0600(s.ServerKeyPath(), srvKeyPEM); err != nil {
		return nil, fmt.Errorf("tlsca: write server.key: %w", err)
	}
	if err := writeFileAtomic0600(s.ServerCertPath(), srvCertPEM); err != nil {
		return nil, fmt.Errorf("tlsca: write server.crt: %w", err)
	}
	reg, err := OpenRegistry(s.RegistryPath())
	if err != nil {
		return nil, err
	}
	if err := reg.Reset(); err != nil {
		return nil, err
	}

	ips := make([]string, len(srvCert.IPAddresses))
	for i, ip := range srvCert.IPAddresses {
		ips[i] = ip.String()
	}
	return &InitResult{
		Dir:               s.dir,
		CAFingerprint:     Fingerprint(ca.Cert),
		ServerFingerprint: Fingerprint(srvCert),
		ServerNotAfter:    srvCert.NotAfter,
		ServerDNSNames:    srvCert.DNSNames,
		ServerIPs:         ips,
	}, nil
}

// LoadCACert loads and parses the public CA certificate without touching the CA
// private key in secure storage.
func (s *Store) LoadCACert() (*x509.Certificate, []byte, error) {
	raw, err := os.ReadFile(s.CACertPath())
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil, ErrNotInitialized
		}
		return nil, nil, fmt.Errorf("tlsca: read ca.crt: %w", err)
	}
	cert, err := ParseCertificatePEM(raw)
	if err != nil {
		return nil, nil, err
	}
	if !cert.IsCA {
		return nil, nil, errors.New("tlsca: ca.crt is not a CA certificate")
	}
	return cert, raw, nil
}

// LoadCA loads the public CA certificate and its private key from secure storage.
func (s *Store) LoadCA(ctx context.Context) (*CA, error) {
	_, certPEM, err := s.LoadCACert()
	if err != nil {
		return nil, err
	}
	keyPEM, err := s.keyStore.GetCAKey(ctx)
	if err != nil {
		return nil, fmt.Errorf("tlsca: load CA private key: %w", err)
	}
	if strings.TrimSpace(keyPEM) == "" {
		return nil, errors.New("tlsca: CA private key missing from secure storage")
	}
	return LoadCA(certPEM, []byte(keyPEM))
}

// LoadServerCertificate verifies permissions on server.key and loads the server
// TLS keypair and parsed leaf certificate.
func (s *Store) LoadServerCertificate() (tls.Certificate, *x509.Certificate, error) {
	if err := verifyStrictKeyFile(s.ServerKeyPath()); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return tls.Certificate{}, nil, ErrNotInitialized
		}
		return tls.Certificate{}, nil, err
	}
	certPEM, err := os.ReadFile(s.ServerCertPath())
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return tls.Certificate{}, nil, ErrNotInitialized
		}
		return tls.Certificate{}, nil, fmt.Errorf("tlsca: read server.crt: %w", err)
	}
	keyPEM, err := os.ReadFile(s.ServerKeyPath())
	if err != nil {
		return tls.Certificate{}, nil, fmt.Errorf("tlsca: read server.key: %w", err)
	}
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return tls.Certificate{}, nil, fmt.Errorf("tlsca: load server keypair: %w", err)
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return tls.Certificate{}, nil, fmt.Errorf("tlsca: parse server leaf: %w", err)
	}
	pair.Leaf = leaf
	return pair, leaf, nil
}

// MaybeRenewServerCert re-issues server.crt/server.key when the current server
// certificate expires within ServerRenewBefore or does not cover requiredSANs.
func (s *Store) MaybeRenewServerCert(ctx context.Context, requiredSANs []string, now time.Time) (bool, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	_, leaf, err := s.LoadServerCertificate()
	if err != nil {
		return false, err
	}
	needsRenew := leaf.NotAfter.Sub(now) < ServerRenewBefore
	if !needsRenew && len(requiredSANs) > 0 && !CertCoversSANs(leaf, requiredSANs) {
		needsRenew = true
	}
	if !needsRenew {
		return false, nil
	}

	// Preserve existing SANs while adding any newly required ones.
	mergedSANs := make([]string, 0, len(leaf.DNSNames)+len(leaf.IPAddresses)+len(requiredSANs))
	mergedSANs = append(mergedSANs, leaf.DNSNames...)
	for _, ip := range leaf.IPAddresses {
		mergedSANs = append(mergedSANs, ip.String())
	}
	mergedSANs = append(mergedSANs, requiredSANs...)

	ca, err := s.LoadCA(ctx)
	if err != nil {
		return false, fmt.Errorf("tlsca: renew server cert (load CA): %w", err)
	}
	certPEM, keyPEM, _, err := ca.IssueServer(mergedSANs, now, DefaultServerTTL)
	if err != nil {
		return false, err
	}
	if err := writeFileAtomic0600(s.ServerKeyPath(), keyPEM); err != nil {
		return false, fmt.Errorf("tlsca: write renewed server.key: %w", err)
	}
	if err := writeFileAtomic0600(s.ServerCertPath(), certPEM); err != nil {
		return false, fmt.Errorf("tlsca: write renewed server.crt: %w", err)
	}
	return true, nil
}

// Registry opens the store's pinned client registry.
func (s *Store) Registry() (*Registry, error) {
	return OpenRegistry(s.RegistryPath())
}

// EnrollOptions configures Store.Enroll. When CSRPEM is empty, a fresh client
// keypair is generated and returned in EnrollResult.KeyPEM for bundle export.
type EnrollOptions struct {
	Name   string
	Caps   []Cap
	CSRPEM []byte
	TTL    time.Duration
	Now    time.Time
}

// EnrollResult holds the newly issued certificate, CA certificate, optional
// private key (bundle mode only), and pinned registry entry.
type EnrollResult struct {
	Entry   ClientEntry
	CertPEM []byte
	CAPEM   []byte
	KeyPEM  []byte
}

// Enroll signs a client certificate and pins its SHA-256 fingerprint in the
// registry atomically.
func (s *Store) Enroll(ctx context.Context, opts EnrollOptions) (*EnrollResult, error) {
	now := opts.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	ca, err := s.LoadCA(ctx)
	if err != nil {
		return nil, err
	}

	csrPEM := opts.CSRPEM
	var keyPEM []byte
	if len(csrPEM) == 0 {
		keyPEM, csrPEM, err = GenerateClientKeyAndCSR(opts.Name)
		if err != nil {
			return nil, err
		}
	}

	certPEM, cert, err := ca.IssueClient(csrPEM, opts.Name, opts.Caps, now, opts.TTL)
	if err != nil {
		return nil, err
	}

	reg, err := s.Registry()
	if err != nil {
		return nil, err
	}
	entry := ClientEntry{
		Name:        cert.Subject.CommonName,
		Fingerprint: Fingerprint(cert),
		Caps:        ExtractCertCaps(cert),
		IssuedAt:    now.UTC(),
		ExpiresAt:   cert.NotAfter.UTC(),
	}
	if err := reg.Add(entry); err != nil {
		return nil, err
	}
	// Reload entry with assigned ID.
	entries, err := reg.List()
	if err == nil {
		for _, e := range entries {
			if e.Fingerprint == entry.Fingerprint {
				entry = e
				break
			}
		}
	}

	return &EnrollResult{
		Entry:   entry,
		CertPEM: certPEM,
		CAPEM:   ca.CertPEM,
		KeyPEM:  keyPEM,
	}, nil
}

// Revoke marks an enrolled client revoked in clients.json.
func (s *Store) Revoke(idOrName string, now time.Time) (ClientEntry, error) {
	reg, err := s.Registry()
	if err != nil {
		return ClientEntry{}, err
	}
	return reg.Revoke(idOrName, now)
}

func ensureSecureDir(dir string) error {
	if err := os.MkdirAll(dir, secureDirMode); err != nil {
		return fmt.Errorf("tlsca: create dir %q: %w", dir, err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("tlsca: lstat dir %q: %w", dir, err)
	}
	if info.Mode()&fs.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("tlsca: %q must be a real directory, not a symlink", dir)
	}
	if err := restrictDirToOwner(dir); err != nil {
		return fmt.Errorf("tlsca: restrict dir %q to owner: %w", dir, err)
	}
	return nil
}

// secureDirMode is the POSIX mode for directories holding private keys.
const secureDirMode = 0o700

func verifyStrictKeyFile(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&fs.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return fmt.Errorf("tlsca: key file %q must be a regular file", path)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("tlsca: key file %q has insecure permissions %04o (require 0600)", path, info.Mode().Perm())
	}
	return nil
}

func writeFileAtomic0600(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := ensureSecureDir(dir); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if runtime.GOOS != "windows" {
		if err := tmp.Chmod(0o600); err != nil {
			_ = tmp.Close()
			return fmt.Errorf("chmod temp file: %w", err)
		}
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("rename temp file to %q: %w", path, err)
	}
	cleanup = false
	return nil
}
