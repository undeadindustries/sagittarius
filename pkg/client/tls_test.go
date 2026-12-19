package client_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

func makeSelfSignedBundle(t *testing.T, cn string) (caPEM, srvCertPEM, srvKeyPEM, cliCertPEM, cliKeyPEM []byte) {
	t.Helper()
	now := time.Now().UTC()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("gen ca key: %v", err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: cn},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create ca cert: %v", err)
	}
	caCert, _ := x509.ParseCertificate(caDER)
	caPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})

	mkLeaf := func(serial int64, eku x509.ExtKeyUsage, ips []net.IP) ([]byte, []byte) {
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatalf("gen leaf key: %v", err)
		}
		tmpl := &x509.Certificate{
			SerialNumber:          big.NewInt(serial),
			Subject:               pkix.Name{CommonName: cn + "-leaf"},
			NotBefore:             now.Add(-time.Hour),
			NotAfter:              now.Add(24 * time.Hour),
			KeyUsage:              x509.KeyUsageDigitalSignature,
			ExtKeyUsage:           []x509.ExtKeyUsage{eku},
			BasicConstraintsValid: true,
			IPAddresses:           ips,
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, caCert, &k.PublicKey, caKey)
		if err != nil {
			t.Fatalf("create leaf: %v", err)
		}
		kDER, _ := x509.MarshalPKCS8PrivateKey(k)
		return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
			pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kDER})
	}

	srvCertPEM, srvKeyPEM = mkLeaf(2, x509.ExtKeyUsageServerAuth, []net.IP{net.ParseIP("127.0.0.1")})
	cliCertPEM, cliKeyPEM = mkLeaf(3, x509.ExtKeyUsageClientAuth, nil)
	return caPEM, srvCertPEM, srvKeyPEM, cliCertPEM, cliKeyPEM
}

func TestLoadIdentity_PermissionChecks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX mode checks")
	}
	caPEM, _, _, cliCertPEM, cliKeyPEM := makeSelfSignedBundle(t, "perm-test")
	dir := filepath.Join(t.TempDir(), "id")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ca.pem"), caPEM, 0o600); err != nil {
		t.Fatalf("write ca: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cert.pem"), cliCertPEM, 0o600); err != nil {
		t.Fatalf("write cert: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "key.pem"), cliKeyPEM, 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}

	if _, err := client.LoadIdentity(dir); err != nil {
		t.Fatalf("LoadIdentity(0700/0600): %v", err)
	}

	// Non-0600 key.pem must be rejected.
	if err := os.Chmod(filepath.Join(dir, "key.pem"), 0o644); err != nil {
		t.Fatalf("chmod key: %v", err)
	}
	if _, err := client.LoadIdentity(dir); err == nil {
		t.Fatal("expected LoadIdentity to reject 0644 key.pem")
	}
	_ = os.Chmod(filepath.Join(dir, "key.pem"), 0o600)

	// Group-readable dir must be rejected.
	if err := os.Chmod(dir, 0o750); err != nil {
		t.Fatalf("chmod dir: %v", err)
	}
	if _, err := client.LoadIdentity(dir); err == nil {
		t.Fatal("expected LoadIdentity to reject 0750 dir")
	}
	_ = os.Chmod(dir, 0o700)

	// Escaping symlink for cert.pem must be rejected by os.OpenRoot.
	outsideCert := filepath.Join(t.TempDir(), "outside-cert.pem")
	if err := os.WriteFile(outsideCert, cliCertPEM, 0o600); err != nil {
		t.Fatalf("write outside cert: %v", err)
	}
	if err := os.Remove(filepath.Join(dir, "cert.pem")); err != nil {
		t.Fatalf("remove cert.pem: %v", err)
	}
	if err := os.Symlink(outsideCert, filepath.Join(dir, "cert.pem")); err != nil {
		t.Fatalf("symlink cert.pem: %v", err)
	}
	if _, err := client.LoadIdentity(dir); err == nil {
		t.Fatal("expected LoadIdentity to reject escaping symlink cert.pem")
	}
}

func TestDialTLS_RejectsForeignServerCA(t *testing.T) {
	ca1, srvCert1, srvKey1, _, _ := makeSelfSignedBundle(t, "ca-1")
	ca2, _, _, cliCert2, cliKey2 := makeSelfSignedBundle(t, "ca-2")
	_ = ca1

	srvPair, err := tls.X509KeyPair(srvCert1, srvKey1)
	if err != nil {
		t.Fatalf("X509KeyPair: %v", err)
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{srvPair},
	})
	if err != nil {
		t.Fatalf("tls.Listen: %v", err)
	}
	defer func() { _ = ln.Close() }()

	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		buf := make([]byte, 16)
		_, _ = conn.Read(buf)
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, _, err = client.DialTLS(ctx, ln.Addr().String(), client.Identity{
		CertPEM: cliCert2,
		KeyPEM:  cliKey2,
		CAPEM:   ca2, // pinned to ca2, server presents ca1
	}, protocol.PeerInfo{Name: "test", Version: "0.0.0"})
	if err == nil {
		t.Fatal("expected DialTLS to reject server signed by foreign CA")
	}
}
