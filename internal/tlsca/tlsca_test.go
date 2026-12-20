package tlsca

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"
)

type memCAKeyStore struct {
	mu  sync.Mutex
	key string
}

func (m *memCAKeyStore) GetCAKey(context.Context) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.key, nil
}

func (m *memCAKeyStore) SetCAKey(_ context.Context, k string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.key = k
	return nil
}

func (m *memCAKeyStore) DeleteCAKey(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.key = ""
	return nil
}

func TestCapsExpansionAndIntersection(t *testing.T) {
	cases := []struct {
		name    string
		in      []string
		want    []Cap
		wantErr bool
	}{
		{name: "read", in: []string{"read"}, want: []Cap{CapRead}},
		{name: "prompt implies read", in: []string{"prompt"}, want: []Cap{CapRead, CapPrompt}},
		{name: "approve implies prompt and read", in: []string{"approve"}, want: []Cap{CapRead, CapPrompt, CapApprove}},
		{name: "admin implies prompt and read only", in: []string{"admin"}, want: []Cap{CapRead, CapPrompt, CapAdmin}},
		{name: "comma separated", in: []string{"approve,admin"}, want: []Cap{CapRead, CapPrompt, CapApprove, CapAdmin}},
		{name: "unknown fails", in: []string{"superuser"}, wantErr: true},
		{name: "empty fails", in: nil, wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseCaps(tc.in)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %v", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseCaps(%v): %v", tc.in, err)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}

	t.Run("intersection downgrades cleanly", func(t *testing.T) {
		certCaps := []Cap{CapApprove}
		regCaps := []Cap{CapPrompt}
		got := IntersectCaps(certCaps, regCaps)
		want := []Cap{CapRead, CapPrompt}
		if !slices.Equal(got, want) {
			t.Fatalf("IntersectCaps = %v, want %v", got, want)
		}
		if HasCap(got, CapApprove) {
			t.Fatal("downgraded intersection must not satisfy approve")
		}
	})

	t.Run("intersection cannot escalate beyond cert", func(t *testing.T) {
		certCaps := []Cap{CapPrompt}
		regCaps := []Cap{CapAdmin, CapApprove}
		got := IntersectCaps(certCaps, regCaps)
		want := []Cap{CapRead, CapPrompt}
		if !slices.Equal(got, want) {
			t.Fatalf("IntersectCaps = %v, want %v", got, want)
		}
	})
}

func TestCAIssuanceVerificationAndCSRSmuggling(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	ca, err := InitCA("test-ca", now)
	if err != nil {
		t.Fatalf("InitCA: %v", err)
	}
	if !ca.Cert.IsCA || !ca.Cert.MaxPathLenZero || ca.Cert.MaxPathLen != 0 {
		t.Fatalf("unexpected CA basic constraints: isCA=%v maxPath=%d zero=%v", ca.Cert.IsCA, ca.Cert.MaxPathLen, ca.Cert.MaxPathLenZero)
	}

	// Reload round-trip.
	reloaded, err := LoadCA(ca.CertPEM, ca.KeyPEM)
	if err != nil {
		t.Fatalf("LoadCA: %v", err)
	}
	if Fingerprint(reloaded.Cert) != Fingerprint(ca.Cert) {
		t.Fatal("reloaded CA fingerprint mismatch")
	}

	// Server cert verification against CA pool.
	srvCertPEM, _, srvCert, err := ca.IssueServer([]string{"100.64.0.1", "mac.tailnet.ts.net"}, now, DefaultServerTTL)
	if err != nil {
		t.Fatalf("IssueServer: %v", err)
	}
	caPool := x509.NewCertPool()
	caPool.AppendCertsFromPEM(ca.CertPEM)
	if _, err := srvCert.Verify(x509.VerifyOptions{
		Roots:       caPool,
		DNSName:     "mac.tailnet.ts.net",
		CurrentTime: now.Add(time.Hour),
		KeyUsages:   []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}); err != nil {
		t.Fatalf("server cert verify failed: %v", err)
	}
	if len(srvCertPEM) == 0 {
		t.Fatal("empty server cert PEM")
	}

	// Foreign CA must fail verification.
	otherCA, err := InitCA("foreign-ca", now)
	if err != nil {
		t.Fatalf("InitCA foreign: %v", err)
	}
	otherPool := x509.NewCertPool()
	otherPool.AppendCertsFromPEM(otherCA.CertPEM)
	if _, err := srvCert.Verify(x509.VerifyOptions{
		Roots:       otherPool,
		DNSName:     "mac.tailnet.ts.net",
		CurrentTime: now.Add(time.Hour),
	}); err == nil {
		t.Fatal("expected foreign CA verification to fail")
	}

	// CSR smuggling test: client puts sagittarius:cap:admin in CSR URIs, CA grants only CapRead.
	clientKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("gen client key: %v", err)
	}
	smuggledURI, _ := url.Parse("sagittarius:cap:admin")
	csrDER, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
		Subject: pkix.Name{CommonName: "sneaky-client"},
		URIs:    []*url.URL{smuggledURI},
	}, clientKey)
	if err != nil {
		t.Fatalf("CreateCertificateRequest: %v", err)
	}
	csrPEM := pem.EncodeToMemory(&pem.Block{Type: pemTypeCSR, Bytes: csrDER})

	clientCertPEM, clientCert, err := ca.IssueClient(csrPEM, "sneaky-client", []Cap{CapRead}, now, 24*time.Hour)
	if err != nil {
		t.Fatalf("IssueClient: %v", err)
	}
	if _, err := clientCert.Verify(x509.VerifyOptions{
		Roots:       caPool,
		CurrentTime: now.Add(time.Hour),
		KeyUsages:   []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}); err != nil {
		t.Fatalf("client cert verify failed: %v", err)
	}
	caps := ExtractCertCaps(clientCert)
	if !slices.Equal(caps, []Cap{CapRead}) {
		t.Fatalf("CSR smuggled capabilities: got %v, want [read]", caps)
	}

	// Expired cert fails x509.Verify.
	if _, err := clientCert.Verify(x509.VerifyOptions{
		Roots:       caPool,
		CurrentTime: now.Add(48 * time.Hour),
		KeyUsages:   []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}); err == nil {
		t.Fatal("expected expired client cert verification to fail")
	}

	// Bundle encode/decode round-trip.
	keyPEM, err := encodePrivateKeyPEM(clientKey)
	if err != nil {
		t.Fatalf("encodePrivateKeyPEM: %v", err)
	}
	bundle := EncodeBundlePEM(keyPEM, clientCertPEM, ca.CertPEM)
	gotKey, gotCert, gotCA, err := DecodeBundlePEM(bundle)
	if err != nil {
		t.Fatalf("DecodeBundlePEM: %v", err)
	}
	parsedCert, err := ParseCertificatePEM(gotCert)
	if err != nil || Fingerprint(parsedCert) != Fingerprint(clientCert) {
		t.Fatalf("bundle cert mismatch: err=%v", err)
	}
	parsedCA, err := ParseCertificatePEM(gotCA)
	if err != nil || Fingerprint(parsedCA) != Fingerprint(ca.Cert) {
		t.Fatalf("bundle CA mismatch: err=%v", err)
	}
	if _, err := ParsePrivateKeyPEM(gotKey); err != nil {
		t.Fatalf("bundle key parse failed: %v", err)
	}
}

func TestStoreRegistryPinningRevocationAndPermissions(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	dir := filepath.Join(t.TempDir(), "daemon", "tls")
	ks := &memCAKeyStore{}
	store := NewStore(dir, ks)

	res, err := store.Init(ctx, InitOptions{
		Name: "dev-ca",
		SANs: []string{"127.0.0.1", "localhost"},
		Now:  now,
	})
	if err != nil {
		t.Fatalf("Store.Init: %v", err)
	}
	if res.CAFingerprint == "" || res.ServerFingerprint == "" {
		t.Fatalf("expected non-empty fingerprints: %+v", res)
	}

	// Second init without ForceRotate must fail.
	if _, err := store.Init(ctx, InitOptions{Now: now}); !errors.Is(err, ErrAlreadyInitialized) {
		t.Fatalf("expected ErrAlreadyInitialized, got %v", err)
	}

	// File and directory permissions on Unix.
	if runtime.GOOS != "windows" {
		dirInfo, err := os.Stat(dir)
		if err != nil {
			t.Fatalf("stat dir: %v", err)
		}
		if got := dirInfo.Mode().Perm(); got != 0o700 {
			t.Fatalf("dir mode = %04o, want 0700", got)
		}
		for _, p := range []string{store.ServerKeyPath(), store.RegistryPath(), store.CACertPath(), store.ServerCertPath()} {
			fi, err := os.Stat(p)
			if err != nil {
				t.Fatalf("stat %s: %v", p, err)
			}
			if got := fi.Mode().Perm(); got != 0o600 {
				t.Fatalf("%s mode = %04o, want 0600", p, got)
			}
		}
	}

	// Enroll a client via CSR.
	_, csrPEM, err := GenerateClientKeyAndCSR("laptop")
	if err != nil {
		t.Fatalf("GenerateClientKeyAndCSR: %v", err)
	}
	enr, err := store.Enroll(ctx, EnrollOptions{
		Name:   "laptop",
		Caps:   []Cap{CapPrompt},
		CSRPEM: csrPEM,
		TTL:    24 * time.Hour,
		Now:    now,
	})
	if err != nil {
		t.Fatalf("Enroll: %v", err)
	}
	if len(enr.KeyPEM) != 0 {
		t.Fatal("CSR enroll must not generate a key")
	}

	// Duplicate active name rejected.
	if _, err := store.Enroll(ctx, EnrollOptions{
		Name: "laptop",
		Caps: []Cap{CapRead},
		Now:  now,
	}); !errors.Is(err, ErrDuplicateName) {
		t.Fatalf("expected ErrDuplicateName, got %v", err)
	}

	// Valid chain NOT in registry must fail Lookup with ErrNotEnrolled.
	ca, err := store.LoadCA(ctx)
	if err != nil {
		t.Fatalf("LoadCA: %v", err)
	}
	_, rogueCSR, err := GenerateClientKeyAndCSR("rogue")
	if err != nil {
		t.Fatalf("GenerateClientKeyAndCSR rogue: %v", err)
	}
	_, rogueCert, err := ca.IssueClient(rogueCSR, "rogue", []Cap{CapAdmin}, now, 24*time.Hour)
	if err != nil {
		t.Fatalf("IssueClient rogue: %v", err)
	}

	reg, err := store.Registry()
	if err != nil {
		t.Fatalf("Registry: %v", err)
	}
	if _, err := reg.Lookup(Fingerprint(rogueCert), now.Add(time.Hour)); !errors.Is(err, ErrNotEnrolled) {
		t.Fatalf("expected ErrNotEnrolled for rogue cert, got %v", err)
	}

	// Enrolled cert succeeds before expiry and fails after expiry.
	entry, err := reg.Lookup(enr.Entry.Fingerprint, now.Add(time.Hour))
	if err != nil {
		t.Fatalf("Lookup enrolled: %v", err)
	}
	if entry.Name != "laptop" || !slices.Equal(entry.Caps, []Cap{CapRead, CapPrompt}) {
		t.Fatalf("unexpected entry: %+v", entry)
	}
	if _, err := reg.Lookup(enr.Entry.Fingerprint, now.Add(48*time.Hour)); !errors.Is(err, ErrExpired) {
		t.Fatalf("expected ErrExpired, got %v", err)
	}

	// Revoke and check Lookup fails with ErrRevoked.
	if _, err := store.Revoke("laptop", now.Add(2*time.Hour)); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if _, err := reg.Lookup(enr.Entry.Fingerprint, now.Add(3*time.Hour)); !errors.Is(err, ErrRevoked) {
		t.Fatalf("expected ErrRevoked after revoke, got %v", err)
	}

	// Insecure permissions on server.key rejected.
	if runtime.GOOS != "windows" {
		if err := os.Chmod(store.ServerKeyPath(), 0o644); err != nil {
			t.Fatalf("chmod server.key: %v", err)
		}
		if _, _, err := store.LoadServerCertificate(); err == nil {
			t.Fatal("expected insecure server.key permissions to be rejected")
		}
		if err := os.Chmod(store.ServerKeyPath(), 0o600); err != nil {
			t.Fatalf("restore server.key mode: %v", err)
		}
	}

	// Auto-renewal triggers when remaining validity < ServerRenewBefore or new SAN requested.
	renewed, err := store.MaybeRenewServerCert(ctx, []string{"127.0.0.1"}, now.Add(time.Hour))
	if err != nil || renewed {
		t.Fatalf("expected no renewal yet: renewed=%v err=%v", renewed, err)
	}
	renewed, err = store.MaybeRenewServerCert(ctx, []string{"100.64.0.9"}, now.Add(time.Hour))
	if err != nil || !renewed {
		t.Fatalf("expected renewal for new SAN: renewed=%v err=%v", renewed, err)
	}
	_, newLeaf, err := store.LoadServerCertificate()
	if err != nil {
		t.Fatalf("LoadServerCertificate after renew: %v", err)
	}
	if !CertCoversSANs(newLeaf, []string{"127.0.0.1", "localhost", "100.64.0.9"}) {
		t.Fatalf("renewed server cert missing SANs: dns=%v ips=%v", newLeaf.DNSNames, newLeaf.IPAddresses)
	}
}

func TestCAIssueClientMLDSAAndAutoSerials(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	ca, err := InitCA("pq-ca", now)
	if err != nil {
		t.Fatalf("InitCA: %v", err)
	}
	if ca.Cert.SerialNumber == nil || ca.Cert.SerialNumber.Sign() <= 0 {
		t.Fatalf("expected positive auto-generated CA serial, got %v", ca.Cert.SerialNumber)
	}

	_, _, srvCert, err := ca.IssueServer([]string{"localhost"}, now, DefaultServerTTL)
	if err != nil {
		t.Fatalf("IssueServer: %v", err)
	}
	if srvCert.SerialNumber == nil || srvCert.SerialNumber.Sign() <= 0 || srvCert.SerialNumber.Cmp(ca.Cert.SerialNumber) == 0 {
		t.Fatalf("expected distinct positive server serial, got %v", srvCert.SerialNumber)
	}

	pqKey, err := mldsa.GenerateKey(mldsa.MLDSA65())
	if err != nil {
		t.Fatalf("mldsa.GenerateKey: %v", err)
	}
	csrDER, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
		Subject: pkix.Name{CommonName: "pq-client"},
	}, pqKey)
	if err != nil {
		t.Fatalf("CreateCertificateRequest(ML-DSA): %v", err)
	}
	csrPEM := pem.EncodeToMemory(&pem.Block{Type: pemTypeCSR, Bytes: csrDER})

	_, clientCert, err := ca.IssueClient(csrPEM, "pq-client", []Cap{CapRead}, now, 24*time.Hour)
	if err != nil {
		t.Fatalf("IssueClient(ML-DSA): %v", err)
	}
	if clientCert.SerialNumber == nil || clientCert.SerialNumber.Sign() <= 0 {
		t.Fatalf("expected positive client serial, got %v", clientCert.SerialNumber)
	}
	if _, ok := clientCert.PublicKey.(*mldsa.PublicKey); !ok {
		t.Fatalf("clientCert.PublicKey = %T, want *mldsa.PublicKey", clientCert.PublicKey)
	}
}

func TestStoreOpenRootBlocksSymlinkEscape(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlink test")
	}
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	dir := filepath.Join(t.TempDir(), "tls")
	outside := filepath.Join(t.TempDir(), "outside.crt")
	store := NewStore(dir, &memCAKeyStore{})
	if _, err := store.Init(ctx, InitOptions{Name: "escape-ca", Now: now}); err != nil {
		t.Fatalf("Init: %v", err)
	}
	// Move ca.crt outside the store dir and replace with an escaping symlink.
	raw, err := os.ReadFile(store.CACertPath())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outside, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(store.CACertPath()); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, store.CACertPath()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.LoadCACert(); err == nil {
		t.Fatal("expected LoadCACert to reject escaping symlink via os.OpenRoot")
	}
}

func TestDecodeBundlePEM_RejectsDuplicateCACert(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	store := NewStore(filepath.Join(t.TempDir(), "tls"), &memCAKeyStore{})
	if _, err := store.Init(ctx, InitOptions{Name: "dup-ca", Now: now}); err != nil {
		t.Fatalf("Init: %v", err)
	}
	enr, err := store.Enroll(ctx, EnrollOptions{
		Name: "client-1",
		Caps: []Cap{CapRead},
		TTL:  24 * time.Hour,
		Now:  now,
	})
	if err != nil {
		t.Fatalf("Enroll: %v", err)
	}
	_, caPEM, err := store.LoadCACert()
	if err != nil {
		t.Fatalf("LoadCACert: %v", err)
	}

	// Duplicate CERTIFICATE blocks that are both IsCA must be rejected.
	var dupBundle []byte
	dupBundle = append(dupBundle, enr.KeyPEM...)
	dupBundle = append(dupBundle, enr.CertPEM...)
	dupBundle = append(dupBundle, caPEM...)
	dupBundle = append(dupBundle, caPEM...)

	if _, _, _, err := DecodeBundlePEM(dupBundle); err == nil {
		t.Fatal("expected DecodeBundlePEM to reject bundle containing duplicate CA certificates")
	}
}
