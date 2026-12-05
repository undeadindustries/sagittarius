package main

import (
	"crypto"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/storage"
	"github.com/undeadindustries/sagittarius/internal/tlsca"
	"github.com/undeadindustries/sagittarius/pkg/client"
)

func runClientTLSCommand(args []string) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		printClientTLSUsage()
		return 0
	}
	sub := strings.ToLower(strings.TrimSpace(args[0]))
	rest := args[1:]

	switch sub {
	case "csr":
		return runClientTLSCSR(rest)
	case "import":
		return runClientTLSImport(rest)
	default:
		fmt.Fprintf(os.Stderr, "sagittarius tls: unknown subcommand %q (expected csr|import)\n", sub)
		return 2
	}
}

func printClientTLSUsage() {
	fmt.Fprintln(os.Stderr, `Usage: sagittarius tls <command> [flags]

Commands:
  csr     Generate a client private key (kept locally, 0600) and a CSR PEM
  import  Import a signed certificate + CA (or a PEM bundle) into ~/.sagittarius/client-tls/<name>`)
}

func runClientTLSCSR(args []string) int {
	fs := flag.NewFlagSet("sagittarius tls csr", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	nameFlag := fs.String("name", "", "local identity name (required)")
	outFlag := fs.String("out", "", "optional path to write CSR PEM (default: stdout)")
	forceFlag := fs.Bool("force", false, "overwrite an existing private key for this identity")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	name := strings.TrimSpace(*nameFlag)
	if err := tlsca.ValidateName(name); err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius tls csr:", err)
		return 2
	}

	home, err := storage.EnsureGlobalHome()
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius tls csr:", err)
		return 1
	}
	idDir := client.DefaultClientTLSDir(home, name)
	keyPath := filepath.Join(idDir, "key.pem")
	if !*forceFlag {
		if _, err := os.Stat(keyPath); err == nil {
			fmt.Fprintf(os.Stderr, "sagittarius tls csr: private key already exists at %s (pass --force to overwrite)\n", keyPath)
			return 1
		}
	}

	keyPEM, csrPEM, err := tlsca.GenerateClientKeyAndCSR(name)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius tls csr:", err)
		return 1
	}
	if err := ensureClientTLSDir(idDir); err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius tls csr:", err)
		return 1
	}
	if err := writeSecretFile0600(keyPath, keyPEM); err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius tls csr: write key:", err)
		return 1
	}

	if out := strings.TrimSpace(*outFlag); out != "" {
		if err := os.WriteFile(out, csrPEM, 0o644); err != nil {
			fmt.Fprintln(os.Stderr, "sagittarius tls csr: write CSR:", err)
			return 1
		}
		fmt.Printf("Saved private key to %s (0600) and CSR to %s\n", keyPath, out)
		fmt.Printf("Next: copy %s to the daemon host and run 'sagittarius daemon tls enroll --name %s --cap prompt --csr %s'.\n", out, name, filepath.Base(out))
		return 0
	}

	fmt.Fprintf(os.Stderr, "Saved private key to %s (0600). Copy the CSR below to the daemon host:\n", keyPath)
	_, _ = os.Stdout.Write(csrPEM)
	return 0
}

func runClientTLSImport(args []string) int {
	fs := flag.NewFlagSet("sagittarius tls import", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	nameFlag := fs.String("name", "", "local identity name (required)")
	certFlag := fs.String("cert", "", "path to signed client certificate PEM")
	caFlag := fs.String("ca", "", "path to daemon CA certificate PEM")
	bundleFlag := fs.String("bundle", "", "path to PEM bundle created by 'daemon tls enroll --out'")
	forceFlag := fs.Bool("force", false, "overwrite an existing certificate or key")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	name := strings.TrimSpace(*nameFlag)
	if err := tlsca.ValidateName(name); err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius tls import:", err)
		return 2
	}
	bundlePath := strings.TrimSpace(*bundleFlag)
	certPath := strings.TrimSpace(*certFlag)
	caPath := strings.TrimSpace(*caFlag)

	hasBundle := bundlePath != ""
	hasPair := certPath != "" || caPath != ""
	if hasBundle == hasPair || (hasPair && (certPath == "" || caPath == "")) {
		fmt.Fprintln(os.Stderr, "sagittarius tls import: pass either --bundle <file> OR both --cert <file> and --ca <file>")
		return 2
	}

	home, err := storage.EnsureGlobalHome()
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius tls import:", err)
		return 1
	}
	idDir := client.DefaultClientTLSDir(home, name)
	if err := ensureClientTLSDir(idDir); err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius tls import:", err)
		return 1
	}

	dstKey := filepath.Join(idDir, "key.pem")
	dstCert := filepath.Join(idDir, "cert.pem")
	dstCA := filepath.Join(idDir, "ca.pem")

	var keyPEM, certPEM, caPEM []byte
	if hasBundle {
		if !*forceFlag {
			if _, err := os.Stat(dstKey); err == nil {
				fmt.Fprintf(os.Stderr, "sagittarius tls import: identity %q already exists at %s (pass --force to overwrite)\n", name, idDir)
				return 1
			}
		}
		raw, err := os.ReadFile(bundlePath)
		if err != nil {
			fmt.Fprintln(os.Stderr, "sagittarius tls import: read bundle:", err)
			return 1
		}
		keyPEM, certPEM, caPEM, err = tlsca.DecodeBundlePEM(raw)
		if err != nil {
			fmt.Fprintln(os.Stderr, "sagittarius tls import:", err)
			return 1
		}
		if err := verifyKeyMatchesCert(keyPEM, certPEM); err != nil {
			fmt.Fprintln(os.Stderr, "sagittarius tls import:", err)
			return 1
		}
		caCert, err := tlsca.ParseCertificatePEM(caPEM)
		if err != nil || !caCert.IsCA {
			fmt.Fprintln(os.Stderr, "sagittarius tls import: bundle CA certificate is invalid")
			return 1
		}
		if err := writeSecretFile0600(dstKey, keyPEM); err != nil {
			fmt.Fprintln(os.Stderr, "sagittarius tls import: write key:", err)
			return 1
		}
	} else {
		keyPEM, err = os.ReadFile(dstKey)
		if err != nil {
			fmt.Fprintf(os.Stderr, "sagittarius tls import: existing private key %s not found (run 'sagittarius tls csr --name %s' first or pass --bundle): %v\n", dstKey, name, err)
			return 1
		}
		certPEM, err = os.ReadFile(certPath)
		if err != nil {
			fmt.Fprintln(os.Stderr, "sagittarius tls import: read cert:", err)
			return 1
		}
		caPEM, err = os.ReadFile(caPath)
		if err != nil {
			fmt.Fprintln(os.Stderr, "sagittarius tls import: read ca:", err)
			return 1
		}
		if err := verifyKeyMatchesCert(keyPEM, certPEM); err != nil {
			fmt.Fprintln(os.Stderr, "sagittarius tls import:", err)
			return 1
		}
	}

	if err := writeSecretFile0600(dstCert, certPEM); err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius tls import: write cert:", err)
		return 1
	}
	if err := writeSecretFile0600(dstCA, caPEM); err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius tls import: write ca:", err)
		return 1
	}

	// Verify the final directory loads cleanly through pkg/client.LoadIdentity.
	if _, err := client.LoadIdentity(idDir); err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius tls import: verification failed:", err)
		return 1
	}
	parsedCert, err := tlsca.ParseCertificatePEM(certPEM)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius tls import:", err)
		return 1
	}
	fmt.Printf("Imported TLS identity %q into %s (caps=%s expires=%s fp=%s)\n",
		name, idDir, strings.Join(tlsca.CapStrings(tlsca.ExtractCertCaps(parsedCert)), ","),
		parsedCert.NotAfter.Format("2006-01-02"), tlsca.ShortFingerprint(tlsca.Fingerprint(parsedCert)))
	return 0
}

func ensureClientTLSDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if info.Mode()&fs.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("client TLS path %q must be a real directory, not a symlink", dir)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(dir, 0o700); err != nil {
			return err
		}
	}
	return nil
}

func verifyKeyMatchesCert(keyPEM, certPEM []byte) error {
	signer, err := tlsca.ParsePrivateKeyPEM(keyPEM)
	if err != nil {
		return fmt.Errorf("parse local private key: %w", err)
	}
	cert, err := tlsca.ParseCertificatePEM(certPEM)
	if err != nil {
		return fmt.Errorf("parse client certificate: %w", err)
	}
	type equalKey interface {
		Equal(crypto.PublicKey) bool
	}
	eq, ok := cert.PublicKey.(equalKey)
	if !ok || !eq.Equal(signer.Public()) {
		return fmt.Errorf("certificate public key does not match local private key")
	}
	return nil
}
