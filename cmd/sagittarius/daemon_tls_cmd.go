package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/undeadindustries/sagittarius/internal/daemon"
	"github.com/undeadindustries/sagittarius/internal/storage"
	"github.com/undeadindustries/sagittarius/internal/tlsca"
	"github.com/undeadindustries/sagittarius/pkg/client"
)

type stringSliceFlag []string

func (f *stringSliceFlag) String() string { return strings.Join(*f, ",") }

func (f *stringSliceFlag) Set(v string) error {
	*f = append(*f, v)
	return nil
}

func runDaemonTLSCommand(args []string) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		printDaemonTLSUsage()
		return 0
	}
	sub := strings.ToLower(strings.TrimSpace(args[0]))
	rest := args[1:]

	switch sub {
	case "init":
		return runDaemonTLSInit(rest)
	case "enroll":
		return runDaemonTLSEnroll(rest)
	case "list":
		return runDaemonTLSList(rest)
	case "revoke":
		return runDaemonTLSRevoke(rest)
	default:
		fmt.Fprintf(os.Stderr, "sagittarius daemon tls: unknown subcommand %q (expected init|enroll|list|revoke)\n", sub)
		return 2
	}
}

func printDaemonTLSUsage() {
	fmt.Fprintln(os.Stderr, `Usage: sagittarius daemon tls <command> [flags]

Commands:
  init    Create the per-daemon local CA, server certificate, and empty client registry
  enroll  Issue and pin a client certificate (--csr FILE or --out BUNDLE)
  list    List enrolled client certificates and their status
  revoke  Revoke a client certificate by ID or name and drop live connections`)
}

func openDaemonTLSStore() (*tlsca.Store, error) {
	home, err := storage.EnsureGlobalHome()
	if err != nil {
		return nil, err
	}
	return tlsca.NewStore(tlsca.DefaultDir(home), nil), nil
}

func runDaemonTLSInit(args []string) int {
	fs := flag.NewFlagSet("sagittarius daemon tls init", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	nameFlag := fs.String("name", "sagittarius-daemon-ca", "CommonName for the local CA")
	var sans stringSliceFlag
	fs.Var(&sans, "san", "server certificate SAN (DNS name or IP; repeatable or comma-separated)")
	forceRotate := fs.Bool("force-rotate", false, "replace an existing CA and invalidate all previously enrolled clients")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	store, err := openDaemonTLSStore()
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius daemon tls init:", err)
		return 1
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	res, err := store.Init(ctx, tlsca.InitOptions{
		Name:        *nameFlag,
		SANs:        sans,
		ForceRotate: *forceRotate,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius daemon tls init:", err)
		return 1
	}

	fmt.Printf("Initialized daemon TLS CA in %s\n", res.Dir)
	fmt.Printf("  CA fingerprint:     %s\n", tlsca.ShortFingerprint(res.CAFingerprint))
	fmt.Printf("  Server fingerprint: %s\n", tlsca.ShortFingerprint(res.ServerFingerprint))
	fmt.Printf("  Server SANs (DNS):  %s\n", joinOrNone(res.ServerDNSNames))
	fmt.Printf("  Server SANs (IP):   %s\n", joinOrNone(res.ServerIPs))
	fmt.Printf("  Server expires:     %s\n", res.ServerNotAfter.Format(time.RFC3339))
	fmt.Println("Next: set global daemon.tcp.listen and daemon.tcp.enabled=true, then restart the daemon.")
	return 0
}

func runDaemonTLSEnroll(args []string) int {
	fs := flag.NewFlagSet("sagittarius daemon tls enroll", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	nameFlag := fs.String("name", "", "client identity name (required)")
	var capFlags stringSliceFlag
	fs.Var(&capFlags, "cap", "granted capabilities: read, prompt, approve, admin (repeatable or comma-separated; required)")
	csrFile := fs.String("csr", "", "path to a client CSR PEM file (preferred; keeps private key on client)")
	certOut := fs.String("cert-out", "", "path to write the signed client cert PEM when using --csr (default: stdout)")
	bundleOut := fs.String("out", "", "path to write a 0600 key+cert+CA PEM bundle (fallback for devices without CLI)")
	daysFlag := fs.Int("days", 365, "certificate validity in days (max 1825)")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	name := strings.TrimSpace(*nameFlag)
	if name == "" {
		fmt.Fprintln(os.Stderr, "sagittarius daemon tls enroll: --name is required")
		return 2
	}
	caps, err := tlsca.ParseCaps(capFlags)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius daemon tls enroll:", err)
		return 2
	}
	csrPath := strings.TrimSpace(*csrFile)
	outPath := strings.TrimSpace(*bundleOut)
	if (csrPath == "" && outPath == "") || (csrPath != "" && outPath != "") {
		fmt.Fprintln(os.Stderr, "sagittarius daemon tls enroll: pass exactly one of --csr <file> or --out <bundle-file>")
		return 2
	}
	if *daysFlag <= 0 {
		fmt.Fprintln(os.Stderr, "sagittarius daemon tls enroll: --days must be positive")
		return 2
	}
	ttl := time.Duration(*daysFlag) * 24 * time.Hour

	var csrPEM []byte
	if csrPath != "" {
		csrPEM, err = os.ReadFile(csrPath)
		if err != nil {
			fmt.Fprintln(os.Stderr, "sagittarius daemon tls enroll: read CSR:", err)
			return 1
		}
	}

	store, err := openDaemonTLSStore()
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius daemon tls enroll:", err)
		return 1
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	res, err := store.Enroll(ctx, tlsca.EnrollOptions{
		Name:   name,
		Caps:   caps,
		CSRPEM: csrPEM,
		TTL:    ttl,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius daemon tls enroll:", err)
		return 1
	}

	if outPath != "" {
		bundle := tlsca.EncodeBundlePEM(res.KeyPEM, res.CertPEM, res.CAPEM)
		if err := writeSecretFile0600(outPath, bundle); err != nil {
			fmt.Fprintln(os.Stderr, "sagittarius daemon tls enroll: write bundle:", err)
			return 1
		}
		fmt.Printf("Enrolled client %q (id=%s caps=%s expires=%s fp=%s)\n",
			res.Entry.Name, res.Entry.ID, strings.Join(tlsca.CapStrings(res.Entry.Caps), ","),
			res.Entry.ExpiresAt.Format(time.RFC3339), tlsca.ShortFingerprint(res.Entry.Fingerprint))
		fmt.Printf("Wrote 0600 PEM bundle to %s. Transfer it securely and delete the copy after running 'sagittarius tls import --name %s --bundle ...'.\n", outPath, res.Entry.Name)
		return 0
	}

	certOutPath := strings.TrimSpace(*certOut)
	if certOutPath != "" {
		if err := writeSecretFile0600(certOutPath, res.CertPEM); err != nil {
			fmt.Fprintln(os.Stderr, "sagittarius daemon tls enroll: write cert:", err)
			return 1
		}
		fmt.Printf("Enrolled client %q (id=%s caps=%s expires=%s fp=%s)\n",
			res.Entry.Name, res.Entry.ID, strings.Join(tlsca.CapStrings(res.Entry.Caps), ","),
			res.Entry.ExpiresAt.Format(time.RFC3339), tlsca.ShortFingerprint(res.Entry.Fingerprint))
		fmt.Printf("Signed certificate: %s\n", certOutPath)
		fmt.Printf("Daemon CA cert:     %s\n", store.CACertPath())
		return 0
	}

	fmt.Fprintf(os.Stderr, "Enrolled client %q (id=%s caps=%s expires=%s fp=%s)\n",
		res.Entry.Name, res.Entry.ID, strings.Join(tlsca.CapStrings(res.Entry.Caps), ","),
		res.Entry.ExpiresAt.Format(time.RFC3339), tlsca.ShortFingerprint(res.Entry.Fingerprint))
	fmt.Fprintf(os.Stderr, "Daemon CA cert path: %s\n", store.CACertPath())
	_, _ = os.Stdout.Write(res.CertPEM)
	return 0
}

func runDaemonTLSList(args []string) int {
	fs := flag.NewFlagSet("sagittarius daemon tls list", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}

	store, err := openDaemonTLSStore()
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius daemon tls list:", err)
		return 1
	}
	reg, err := store.Registry()
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius daemon tls list:", err)
		return 1
	}
	entries, err := reg.List()
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius daemon tls list:", err)
		return 1
	}
	if len(entries) == 0 {
		fmt.Println("No enrolled TLS clients.")
		return 0
	}

	now := time.Now().UTC()
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "ID\tNAME\tCAPS\tSTATUS\tEXPIRES\tFINGERPRINT")
	for _, e := range entries {
		status := "active"
		switch {
		case e.RevokedAt != nil:
			status = "revoked"
		case !e.ExpiresAt.IsZero() && !now.Before(e.ExpiresAt):
			status = "expired"
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n",
			e.ID,
			e.Name,
			strings.Join(tlsca.CapStrings(e.Caps), ","),
			status,
			e.ExpiresAt.Format(time.RFC3339),
			tlsca.ShortFingerprint(e.Fingerprint),
		)
	}
	_ = tw.Flush()
	return 0
}

func runDaemonTLSRevoke(args []string) int {
	fs := flag.NewFlagSet("sagittarius daemon tls revoke", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	socketFlag := fs.String("socket", "", "override Unix domain socket path")
	// Allow `<id|name>` before or after flags (e.g. `revoke laptop --socket ...`).
	var positional []string
	var flagArgs []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--socket" || a == "-socket" {
			flagArgs = append(flagArgs, a)
			if i+1 < len(args) {
				i++
				flagArgs = append(flagArgs, args[i])
			}
			continue
		}
		if strings.HasPrefix(a, "-") {
			flagArgs = append(flagArgs, a)
			continue
		}
		positional = append(positional, a)
	}
	if err := fs.Parse(flagArgs); err != nil {
		return 2
	}
	positional = append(positional, fs.Args()...)
	if len(positional) != 1 {
		fmt.Fprintln(os.Stderr, "Usage: sagittarius daemon tls revoke <id|name> [--socket PATH]")
		return 2
	}
	target := strings.TrimSpace(positional[0])

	store, err := openDaemonTLSStore()
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius daemon tls revoke:", err)
		return 1
	}
	entry, err := store.Revoke(target, time.Now().UTC())
	if err != nil {
		if errors.Is(err, tlsca.ErrRevoked) {
			fmt.Printf("Client %q (id=%s) is already revoked.\n", entry.Name, entry.ID)
			return 0
		}
		fmt.Fprintln(os.Stderr, "sagittarius daemon tls revoke:", err)
		return 1
	}

	fmt.Printf("Revoked client %q (id=%s fp=%s)\n", entry.Name, entry.ID, tlsca.ShortFingerprint(entry.Fingerprint))

	sockPath := strings.TrimSpace(*socketFlag)
	if sockPath == "" {
		sockPath, _ = daemon.ResolveSocketPath()
	}
	if sockPath != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		cli, dialErr := client.Dial(ctx, sockPath)
		if dialErr != nil {
			fmt.Fprintf(os.Stderr, "note: could not signal running daemon at %s (%v); new handshakes and RPCs will still reject the revoked cert\n", sockPath, dialErr)
		} else {
			defer func() { _ = cli.Close() }()
			if res, rErr := cli.DaemonTLSReload(ctx); rErr == nil {
				if res.Reloaded {
					fmt.Printf("Reloaded daemon TLS registry (closed %d live connection(s)).\n", res.ClosedConnections)
				}
			} else {
				fmt.Fprintf(os.Stderr, "warning: daemon reload failed (%v); restart daemon to drop any active connections\n", rErr)
			}
		}
	}
	return 0
}

func writeSecretFile0600(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".sagittarius-tls-*")
	if err != nil {
		return err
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
			return err
		}
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func joinOrNone(items []string) string {
	if len(items) == 0 {
		return "(none)"
	}
	return strings.Join(items, ", ")
}
