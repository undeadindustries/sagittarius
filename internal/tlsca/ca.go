package tlsca

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"strings"
	"time"
)

const (
	// DefaultCATTL is the default validity window of a newly generated local CA.
	DefaultCATTL = 10 * 365 * 24 * time.Hour
	// DefaultServerTTL is the default validity window of the daemon server cert.
	DefaultServerTTL = 365 * 24 * time.Hour
	// DefaultClientTTL is the default validity window of an enrolled client cert.
	DefaultClientTTL = 365 * 24 * time.Hour
	// MaxClientTTL caps client certificate lifetimes so stolen certs cannot be
	// minted with effectively infinite validity.
	MaxClientTTL = 5 * 365 * 24 * time.Hour
	// ServerRenewBefore is the remaining-lifetime threshold at which the daemon
	// attempts to auto-renew its server certificate on startup.
	ServerRenewBefore = 30 * 24 * time.Hour

	clockSkewGrace     = 5 * time.Minute
	minRSAKeyBits      = 2048
	maxEntityNameLen   = 64
	pemTypeCertificate = "CERTIFICATE"
	pemTypePrivateKey  = "PRIVATE KEY"
	pemTypeECPrivate   = "EC PRIVATE KEY"
	pemTypeCSR         = "CERTIFICATE REQUEST"
	pemTypeCACert      = "SAGITTARIUS CA CERTIFICATE"
)

// CA holds a loaded local Certificate Authority certificate and ECDSA signing key.
type CA struct {
	Cert    *x509.Certificate
	CertPEM []byte
	Key     *ecdsa.PrivateKey
	KeyPEM  []byte
}

// InitCA creates a new self-signed ECDSA P-256 local Certificate Authority.
// MaxPathLen is pinned to 0 so the CA can issue leaf certificates only and
// cannot delegate sub-CAs.
func InitCA(commonName string, now time.Time) (*CA, error) {
	commonName = strings.TrimSpace(commonName)
	if commonName == "" {
		commonName = "sagittarius-daemon-ca"
	}
	if err := ValidateName(commonName); err != nil {
		return nil, fmt.Errorf("tlsca: invalid CA name: %w", err)
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("tlsca: generate CA key: %w", err)
	}
	serial, err := randomSerial()
	if err != nil {
		return nil, err
	}
	ski, err := subjectKeyID(&key.PublicKey)
	if err != nil {
		return nil, err
	}

	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   commonName,
			Organization: []string{"Sagittarius Local Daemon CA"},
		},
		NotBefore:             now.Add(-clockSkewGrace),
		NotAfter:              now.Add(DefaultCATTL),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLen:            0,
		MaxPathLenZero:        true,
		SubjectKeyId:          ski,
	}

	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, fmt.Errorf("tlsca: sign CA certificate: %w", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, fmt.Errorf("tlsca: parse CA certificate: %w", err)
	}
	keyPEM, err := encodePrivateKeyPEM(key)
	if err != nil {
		return nil, err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: pemTypeCertificate, Bytes: der})
	return &CA{
		Cert:    cert,
		CertPEM: certPEM,
		Key:     key,
		KeyPEM:  keyPEM,
	}, nil
}

// LoadCA parses and verifies a CA certificate and matching ECDSA private key.
func LoadCA(certPEM, keyPEM []byte) (*CA, error) {
	cert, err := ParseCertificatePEM(certPEM)
	if err != nil {
		return nil, fmt.Errorf("tlsca: parse CA cert: %w", err)
	}
	if !cert.IsCA {
		return nil, errors.New("tlsca: certificate is not a CA")
	}
	signer, err := ParsePrivateKeyPEM(keyPEM)
	if err != nil {
		return nil, fmt.Errorf("tlsca: parse CA key: %w", err)
	}
	ecKey, ok := signer.(*ecdsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("tlsca: unsupported CA key type %T (expected ECDSA)", signer)
	}
	pub, ok := cert.PublicKey.(*ecdsa.PublicKey)
	if !ok || !pub.Equal(&ecKey.PublicKey) {
		return nil, errors.New("tlsca: CA private key does not match CA certificate")
	}
	return &CA{
		Cert:    cert,
		CertPEM: bytes.Clone(certPEM),
		Key:     ecKey,
		KeyPEM:  bytes.Clone(keyPEM),
	}, nil
}

// IssueServer mints a P-256 TLS server leaf certificate signed by ca for the
// given DNS names and IP addresses. When sans is empty, loopback defaults
// ("localhost", 127.0.0.1, ::1) are used.
func (ca *CA) IssueServer(sans []string, now time.Time, ttl time.Duration) (certPEM, keyPEM []byte, cert *x509.Certificate, err error) {
	if ca == nil || ca.Cert == nil || ca.Key == nil {
		return nil, nil, nil, errors.New("tlsca: CA is not initialized")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if ttl <= 0 {
		ttl = DefaultServerTTL
	}

	dnsNames, ips, err := splitSANs(sans)
	if err != nil {
		return nil, nil, nil, err
	}
	if len(dnsNames) == 0 && len(ips) == 0 {
		dnsNames = []string{"localhost"}
		ips = []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")}
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("tlsca: generate server key: %w", err)
	}
	serial, err := randomSerial()
	if err != nil {
		return nil, nil, nil, err
	}
	ski, err := subjectKeyID(&key.PublicKey)
	if err != nil {
		return nil, nil, nil, err
	}

	cn := "sagittarius-daemon"
	if len(dnsNames) > 0 {
		cn = dnsNames[0]
	} else if len(ips) > 0 {
		cn = ips[0].String()
	}

	notAfter := now.Add(ttl)
	if notAfter.After(ca.Cert.NotAfter) {
		notAfter = ca.Cert.NotAfter
	}

	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   cn,
			Organization: []string{"Sagittarius Daemon"},
		},
		NotBefore:             now.Add(-clockSkewGrace),
		NotAfter:              notAfter,
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  false,
		DNSNames:              dnsNames,
		IPAddresses:           ips,
		SubjectKeyId:          ski,
	}

	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.Cert, &key.PublicKey, ca.Key)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("tlsca: sign server certificate: %w", err)
	}
	cert, err = x509.ParseCertificate(der)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("tlsca: parse server certificate: %w", err)
	}
	keyPEM, err = encodePrivateKeyPEM(key)
	if err != nil {
		return nil, nil, nil, err
	}
	certPEM = pem.EncodeToMemory(&pem.Block{Type: pemTypeCertificate, Bytes: der})
	return certPEM, keyPEM, cert, nil
}

// GenerateClientKeyAndCSR creates a fresh ECDSA P-256 client private key and
// PKCS#10 certificate signing request so the private key never needs to leave
// the client device.
func GenerateClientKeyAndCSR(name string) (keyPEM, csrPEM []byte, err error) {
	name = strings.TrimSpace(name)
	if err := ValidateName(name); err != nil {
		return nil, nil, fmt.Errorf("tlsca: invalid client name: %w", err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, fmt.Errorf("tlsca: generate client key: %w", err)
	}
	csrDER, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
		Subject: pkix.Name{
			CommonName:   name,
			Organization: []string{"Sagittarius Client"},
		},
	}, key)
	if err != nil {
		return nil, nil, fmt.Errorf("tlsca: create CSR: %w", err)
	}
	keyPEM, err = encodePrivateKeyPEM(key)
	if err != nil {
		return nil, nil, err
	}
	csrPEM = pem.EncodeToMemory(&pem.Block{Type: pemTypeCSR, Bytes: csrDER})
	return keyPEM, csrPEM, nil
}

// IssueClient verifies csrPEM and signs a client authentication leaf
// certificate with the requested name and capabilities. Any extensions or SANs
// embedded in the CSR are ignored so clients cannot escalate capabilities.
func (ca *CA) IssueClient(csrPEM []byte, name string, caps []Cap, now time.Time, ttl time.Duration) ([]byte, *x509.Certificate, error) {
	if ca == nil || ca.Cert == nil || ca.Key == nil {
		return nil, nil, errors.New("tlsca: CA is not initialized")
	}
	block, _ := pem.Decode(csrPEM)
	if block == nil || block.Type != pemTypeCSR {
		return nil, nil, errors.New("tlsca: invalid CSR PEM")
	}
	csr, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil {
		return nil, nil, fmt.Errorf("tlsca: parse CSR: %w", err)
	}
	if err := csr.CheckSignature(); err != nil {
		return nil, nil, fmt.Errorf("tlsca: CSR signature invalid: %w", err)
	}
	if err := validatePublicKey(csr.PublicKey); err != nil {
		return nil, nil, err
	}

	name = strings.TrimSpace(name)
	if name == "" {
		name = strings.TrimSpace(csr.Subject.CommonName)
	}
	if err := ValidateName(name); err != nil {
		return nil, nil, fmt.Errorf("tlsca: invalid client name: %w", err)
	}
	expandedCaps := ExpandCaps(caps)
	if len(expandedCaps) == 0 {
		return nil, nil, errors.New("tlsca: at least one valid capability is required")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if ttl <= 0 {
		ttl = DefaultClientTTL
	}
	if ttl > MaxClientTTL {
		return nil, nil, fmt.Errorf("tlsca: client TTL %s exceeds maximum %s", ttl, MaxClientTTL)
	}

	serial, err := randomSerial()
	if err != nil {
		return nil, nil, err
	}
	ski, err := subjectKeyID(csr.PublicKey)
	if err != nil {
		return nil, nil, err
	}

	notAfter := now.Add(ttl)
	if notAfter.After(ca.Cert.NotAfter) {
		notAfter = ca.Cert.NotAfter
	}

	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   name,
			Organization: []string{"Sagittarius Client"},
		},
		NotBefore:             now.Add(-clockSkewGrace),
		NotAfter:              notAfter,
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
		IsCA:                  false,
		URIs:                  EncodeCapURIs(expandedCaps),
		SubjectKeyId:          ski,
	}

	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.Cert, csr.PublicKey, ca.Key)
	if err != nil {
		return nil, nil, fmt.Errorf("tlsca: sign client certificate: %w", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, nil, fmt.Errorf("tlsca: parse client certificate: %w", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: pemTypeCertificate, Bytes: der})
	return certPEM, cert, nil
}

// Fingerprint returns the lowercase hex SHA-256 digest of cert's DER bytes.
func Fingerprint(cert *x509.Certificate) string {
	if cert == nil || len(cert.Raw) == 0 {
		return ""
	}
	sum := sha256.Sum256(cert.Raw)
	return hex.EncodeToString(sum[:])
}

// ShortFingerprint returns a 12-character display prefix of a hex fingerprint.
func ShortFingerprint(fp string) string {
	if len(fp) <= 12 {
		return fp
	}
	return fp[:12]
}

// ParseCertificatePEM decodes the first CERTIFICATE PEM block and parses it.
func ParseCertificatePEM(data []byte) (*x509.Certificate, error) {
	block, _ := pem.Decode(data)
	if block == nil || (block.Type != pemTypeCertificate && block.Type != pemTypeCACert) {
		return nil, errors.New("tlsca: no CERTIFICATE PEM block found")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("tlsca: parse x509 certificate: %w", err)
	}
	return cert, nil
}

// ParsePrivateKeyPEM decodes a PKCS#8 or SEC1 EC private key PEM block.
func ParsePrivateKeyPEM(data []byte) (crypto.Signer, error) {
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, errors.New("tlsca: no private key PEM block found")
	}
	switch block.Type {
	case pemTypePrivateKey:
		k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("tlsca: parse PKCS#8 key: %w", err)
		}
		signer, ok := k.(crypto.Signer)
		if !ok {
			return nil, fmt.Errorf("tlsca: unsupported key type %T", k)
		}
		return signer, nil
	case pemTypeECPrivate:
		k, err := x509.ParseECPrivateKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("tlsca: parse EC key: %w", err)
		}
		return k, nil
	default:
		return nil, fmt.Errorf("tlsca: unexpected key PEM block %q", block.Type)
	}
}

// EncodeBundlePEM concatenates a client private key, leaf certificate, and CA
// certificate into a single portable PEM bundle for out-of-band device transfer.
func EncodeBundlePEM(keyPEM, certPEM, caPEM []byte) []byte {
	var buf bytes.Buffer
	buf.Write(bytes.TrimSpace(keyPEM))
	buf.WriteByte('\n')
	buf.Write(bytes.TrimSpace(certPEM))
	buf.WriteByte('\n')
	// Tag the CA block distinctively while also supporting standard two-cert
	// bundles in DecodeBundlePEM.
	if blk, _ := pem.Decode(caPEM); blk != nil {
		buf.Write(pem.EncodeToMemory(&pem.Block{Type: pemTypeCACert, Bytes: blk.Bytes}))
	} else {
		buf.Write(bytes.TrimSpace(caPEM))
		buf.WriteByte('\n')
	}
	return buf.Bytes()
}

// DecodeBundlePEM splits a PEM bundle produced by EncodeBundlePEM (or a
// standard key + leaf cert + CA cert concatenation) into its three components.
func DecodeBundlePEM(bundle []byte) (keyPEM, certPEM, caPEM []byte, err error) {
	rest := bundle
	var certs []*pem.Block
	for {
		var blk *pem.Block
		blk, rest = pem.Decode(rest)
		if blk == nil {
			break
		}
		switch blk.Type {
		case pemTypePrivateKey, pemTypeECPrivate:
			if keyPEM != nil {
				return nil, nil, nil, errors.New("tlsca: bundle contains multiple private keys")
			}
			keyPEM = pem.EncodeToMemory(blk)
		case pemTypeCACert:
			if caPEM != nil {
				return nil, nil, nil, errors.New("tlsca: bundle contains multiple CA certificates")
			}
			caPEM = pem.EncodeToMemory(&pem.Block{Type: pemTypeCertificate, Bytes: blk.Bytes})
		case pemTypeCertificate:
			certs = append(certs, blk)
		}
	}

	for _, cblk := range certs {
		parsed, pErr := x509.ParseCertificate(cblk.Bytes)
		if pErr != nil {
			return nil, nil, nil, fmt.Errorf("tlsca: parse certificate in bundle: %w", pErr)
		}
		encoded := pem.EncodeToMemory(&pem.Block{Type: pemTypeCertificate, Bytes: cblk.Bytes})
		if parsed.IsCA {
			if caPEM == nil {
				caPEM = encoded
			}
		} else {
			if certPEM != nil {
				return nil, nil, nil, errors.New("tlsca: bundle contains multiple client certificates")
			}
			certPEM = encoded
		}
	}

	if len(keyPEM) == 0 || len(certPEM) == 0 || len(caPEM) == 0 {
		return nil, nil, nil, errors.New("tlsca: bundle must contain private key, client certificate, and CA certificate")
	}
	return keyPEM, certPEM, caPEM, nil
}

// ValidateName ensures a CA or client identity name is non-empty, bounded, and
// safe for filenames, audit logs, and X.509 CommonName fields.
func ValidateName(name string) error {
	if name == "" {
		return errors.New("name must not be empty")
	}
	if len(name) > maxEntityNameLen {
		return fmt.Errorf("name %q exceeds %d characters", name, maxEntityNameLen)
	}
	if name == "." || name == ".." || strings.HasPrefix(name, "-") {
		return fmt.Errorf("invalid name %q", name)
	}
	for _, r := range name {
		ok := (r >= 'a' && r <= 'z') ||
			(r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') ||
			r == '-' || r == '_' || r == '.'
		if !ok {
			return fmt.Errorf("name %q contains disallowed character %q (use letters, digits, '-', '_', '.')", name, r)
		}
	}
	return nil
}

func validatePublicKey(pub crypto.PublicKey) error {
	switch k := pub.(type) {
	case *ecdsa.PublicKey:
		switch k.Curve {
		case elliptic.P256(), elliptic.P384(), elliptic.P521():
			return nil
		default:
			return fmt.Errorf("tlsca: unsupported ECDSA curve %s", k.Curve.Params().Name)
		}
	case ed25519.PublicKey:
		return nil
	case *rsa.PublicKey:
		if k.N.BitLen() < minRSAKeyBits {
			return fmt.Errorf("tlsca: RSA key size %d bits is below minimum %d", k.N.BitLen(), minRSAKeyBits)
		}
		return nil
	default:
		return fmt.Errorf("tlsca: unsupported public key type %T", pub)
	}
}

func splitSANs(sans []string) (dnsNames []string, ips []net.IP, err error) {
	seenDNS := make(map[string]bool)
	seenIP := make(map[string]bool)
	for _, raw := range sans {
		for _, part := range strings.Split(raw, ",") {
			s := strings.TrimSpace(part)
			if s == "" {
				continue
			}
			// Strip optional bracketed IPv6 or port? Reject port explicitly so
			// operators do not accidentally put host:port into a SAN.
			if ip := net.ParseIP(s); ip != nil {
				key := ip.String()
				if !seenIP[key] {
					seenIP[key] = true
					ips = append(ips, ip)
				}
				continue
			}
			if strings.ContainsAny(s, ":/ \t\r\n") {
				return nil, nil, fmt.Errorf("tlsca: invalid SAN %q (pass DNS name or IP without port)", s)
			}
			lower := strings.ToLower(s)
			if !seenDNS[lower] {
				seenDNS[lower] = true
				dnsNames = append(dnsNames, lower)
			}
		}
	}
	return dnsNames, ips, nil
}

// CertCoversSANs reports whether cert covers every DNS name and IP in sans.
func CertCoversSANs(cert *x509.Certificate, sans []string) bool {
	if cert == nil {
		return false
	}
	dnsNames, ips, err := splitSANs(sans)
	if err != nil {
		return false
	}
	haveDNS := make(map[string]bool, len(cert.DNSNames))
	for _, d := range cert.DNSNames {
		haveDNS[strings.ToLower(d)] = true
	}
	for _, d := range dnsNames {
		if !haveDNS[d] {
			return false
		}
	}
	for _, want := range ips {
		matched := false
		for _, have := range cert.IPAddresses {
			if have.Equal(want) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

func randomSerial() (*big.Int, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return nil, fmt.Errorf("tlsca: generate serial number: %w", err)
	}
	// Clear the top bit so the ASN.1 integer is positive; set the LSB so it is
	// guaranteed non-zero.
	b[0] &= 0x7f
	b[15] |= 0x01
	return new(big.Int).SetBytes(b[:]), nil
}

func subjectKeyID(pub crypto.PublicKey) ([]byte, error) {
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return nil, fmt.Errorf("tlsca: marshal public key: %w", err)
	}
	sum := sha256.Sum256(der)
	return sum[:20], nil
}

func encodePrivateKeyPEM(key crypto.PrivateKey) ([]byte, error) {
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, fmt.Errorf("tlsca: marshal private key: %w", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: pemTypePrivateKey, Bytes: der}), nil
}
