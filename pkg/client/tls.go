package client

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

const (
	clientCertFile        = "cert.pem"
	clientKeyFile         = "key.pem"
	clientCAFile          = "ca.pem"
	defaultTLSDialTimeout = 10 * time.Second
)

// Identity holds the PEM-encoded client certificate, private key, pinned daemon
// CA certificate, and optional TLS SNI server name used by DialTLS.
type Identity struct {
	CertPEM    []byte
	KeyPEM     []byte
	CAPEM      []byte
	ServerName string
}

// DefaultClientTLSDir returns the standard directory storing an imported client
// mTLS identity under sagittariusHome (<home>/client-tls/<name>).
func DefaultClientTLSDir(sagittariusHome, name string) string {
	return filepath.Join(sagittariusHome, "client-tls", name)
}

// LoadIdentity loads cert.pem, key.pem, and ca.pem from dir after enforcing
// strict permissions (directory must not be group/other-accessible and key.pem
// must be a regular 0600 file on Unix).
func LoadIdentity(dir string) (Identity, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return Identity{}, errors.New("client: TLS identity directory is required")
	}
	dirInfo, err := os.Lstat(dir)
	if err != nil {
		return Identity{}, fmt.Errorf("client: stat TLS identity dir %q: %w", dir, err)
	}
	if dirInfo.Mode()&fs.ModeSymlink != 0 || !dirInfo.IsDir() {
		return Identity{}, fmt.Errorf("client: TLS identity path %q must be a real directory", dir)
	}
	if runtime.GOOS != "windows" && dirInfo.Mode().Perm()&0o077 != 0 {
		return Identity{}, fmt.Errorf("client: TLS identity dir %q has insecure permissions %04o (require 0700)", dir, dirInfo.Mode().Perm())
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		return Identity{}, fmt.Errorf("client: open TLS identity dir %q: %w", dir, err)
	}
	defer func() { _ = root.Close() }()

	if runtime.GOOS != "windows" {
		rootInfo, sErr := root.Stat(".")
		if sErr != nil {
			return Identity{}, fmt.Errorf("client: stat TLS identity dir %q: %w", dir, sErr)
		}
		if rootInfo.Mode().Perm()&0o077 != 0 {
			return Identity{}, fmt.Errorf("client: TLS identity dir %q has insecure permissions %04o (require 0700)", dir, rootInfo.Mode().Perm())
		}
	}

	keyPath := filepath.Join(dir, clientKeyFile)
	keyInfo, err := root.Lstat(clientKeyFile)
	if err != nil {
		return Identity{}, fmt.Errorf("client: stat client key %q: %w", keyPath, err)
	}
	if keyInfo.Mode()&fs.ModeSymlink != 0 || !keyInfo.Mode().IsRegular() {
		return Identity{}, fmt.Errorf("client: client key %q must be a regular file", keyPath)
	}
	if runtime.GOOS != "windows" && keyInfo.Mode().Perm()&0o077 != 0 {
		return Identity{}, fmt.Errorf("client: client key %q has insecure permissions %04o (require 0600)", keyPath, keyInfo.Mode().Perm())
	}

	keyFile, err := root.Open(clientKeyFile)
	if err != nil {
		return Identity{}, fmt.Errorf("client: read %q: %w", keyPath, err)
	}
	defer func() { _ = keyFile.Close() }()
	openKeyInfo, err := keyFile.Stat()
	if err != nil {
		return Identity{}, fmt.Errorf("client: stat client key %q: %w", keyPath, err)
	}
	if !openKeyInfo.Mode().IsRegular() {
		return Identity{}, fmt.Errorf("client: client key %q must be a regular file", keyPath)
	}
	if runtime.GOOS != "windows" && openKeyInfo.Mode().Perm()&0o077 != 0 {
		return Identity{}, fmt.Errorf("client: client key %q has insecure permissions %04o (require 0600)", keyPath, openKeyInfo.Mode().Perm())
	}
	keyPEM, err := io.ReadAll(keyFile)
	if err != nil {
		return Identity{}, fmt.Errorf("client: read %q: %w", keyPath, err)
	}
	certPEM, err := root.ReadFile(clientCertFile)
	if err != nil {
		return Identity{}, fmt.Errorf("client: read %q: %w", filepath.Join(dir, clientCertFile), err)
	}
	caPEM, err := root.ReadFile(clientCAFile)
	if err != nil {
		return Identity{}, fmt.Errorf("client: read %q: %w", filepath.Join(dir, clientCAFile), err)
	}

	if _, err := tls.X509KeyPair(certPEM, keyPEM); err != nil {
		return Identity{}, fmt.Errorf("client: invalid client certificate/key pair in %q: %w", dir, err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return Identity{}, fmt.Errorf("client: invalid CA certificate in %q", filepath.Join(dir, clientCAFile))
	}

	return Identity{
		CertPEM: certPEM,
		KeyPEM:  keyPEM,
		CAPEM:   caPEM,
	}, nil
}

// DialTLS connects to a Sagittarius daemon's TCP + mutual TLS 1.3 listener at
// addr using only the pinned daemon CA in id (never system roots) and completes
// the Protocol v2 initialize handshake. It never auto-spawns a daemon.
func DialTLS(ctx context.Context, addr string, id Identity, peer protocol.PeerInfo) (*Client, *protocol.InitializeResult, error) {
	addr = strings.TrimSpace(addr)
	host, port, err := net.SplitHostPort(addr)
	if err != nil || strings.TrimSpace(host) == "" || strings.TrimSpace(port) == "" {
		return nil, nil, fmt.Errorf("client: invalid TCP address %q (expected host:port)", addr)
	}

	pair, err := tls.X509KeyPair(id.CertPEM, id.KeyPEM)
	if err != nil {
		return nil, nil, fmt.Errorf("client: invalid TLS client identity: %w", err)
	}
	caPool := x509.NewCertPool()
	if !caPool.AppendCertsFromPEM(id.CAPEM) {
		return nil, nil, errors.New("client: invalid pinned daemon CA PEM")
	}

	serverName := strings.TrimSpace(id.ServerName)
	if serverName == "" {
		serverName = host
	}

	tlsCfg := &tls.Config{
		MinVersion:   tls.VersionTLS13,
		RootCAs:      caPool,
		Certificates: []tls.Certificate{pair},
		ServerName:   serverName,
	}

	dialer := &tls.Dialer{
		NetDialer: &net.Dialer{Timeout: defaultTLSDialTimeout},
		Config:    tlsCfg,
	}
	rawConn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, nil, fmt.Errorf("client: dial tls %s: %w", addr, err)
	}

	cli, initRes, err := DialStream(ctx, rawConn, peer)
	if err != nil {
		_ = rawConn.Close()
		return nil, nil, err
	}
	return cli, initRes, nil
}
