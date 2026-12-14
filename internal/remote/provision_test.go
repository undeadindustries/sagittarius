package remote_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/remote"
	"github.com/undeadindustries/sagittarius/internal/selfupdate"
)

func buildFakeReleaseArchive(t *testing.T, ver string) []byte {
	t.Helper()
	script := fmt.Sprintf("#!/bin/sh\nif [ \"${1:-}\" = \"version\" ] || [ \"${1:-}\" = \"--version\" ]; then printf '{\"version\":%q}\\n'; exit 0; fi\necho ok\n", ver)
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	hdr := &tar.Header{
		Name:     "sagittarius",
		Mode:     0o755,
		Size:     int64(len(script)),
		Typeflag: tar.TypeReg,
	}
	if err := tw.WriteHeader(hdr); err != nil {
		t.Fatalf("WriteHeader: %v", err)
	}
	if _, err := tw.Write([]byte(script)); err != nil {
		t.Fatalf("tw.Write: %v", err)
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tw.Close: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("gz.Close: %v", err)
	}
	return buf.Bytes()
}

func writeBareFakeSSH(t *testing.T, dir, remoteHome string) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	scriptPath := filepath.Join(dir, "fake-ssh")
	script := fmt.Sprintf("#!/bin/sh\nexport SAGITTARIUS_TEST_ROLE=fake-ssh\nexport FAKE_SSH_REMOTE_HOME=%q\nexec %q \"$@\"\n", remoteHome, exe)
	if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake-ssh: %v", err)
	}
	return scriptPath
}

func TestProvision_ConfirmationGateAndHappyPaths(t *testing.T) {
	ctx := context.Background()
	remoteHome := filepath.Join(t.TempDir(), "remote-home")
	if err := os.MkdirAll(remoteHome, 0o755); err != nil {
		t.Fatal(err)
	}
	sshBin := writeBareFakeSSH(t, t.TempDir(), remoteHome)
	prof := config.RemoteHostProfile{SSH: "devbox"}

	// 1. Unconfirmed call must refuse without touching remoteHome.
	if _, err := remote.Provision(ctx, remote.ProvisionOptions{
		Profile:       prof,
		Confirm:       false,
		ClientVersion: "v0.29.7",
		SSHBinary:     sshBin,
	}); !errors.Is(err, remote.ErrConfirmRequired) {
		t.Fatalf("Provision(Confirm=false) err = %v, want ErrConfirmRequired", err)
	}

	archiveBytes := buildFakeReleaseArchive(t, "v0.29.7")
	sum := sha256.Sum256(archiveBytes)
	sumHex := hex.EncodeToString(sum[:])
	assetName := selfupdate.AssetName("v0.29.7", runtime.GOOS, runtime.GOARCH)
	checksumsBody := fmt.Sprintf("%s  %s\n", sumHex, assetName)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v0.29.7/checksums.txt":
			_, _ = w.Write([]byte(checksumsBody))
		case "/v0.29.7/" + assetName:
			_, _ = w.Write(archiveBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	// 2. Download-on-host installs verified 0755 binary under 0700 ~/.sagittarius.
	res, err := remote.Provision(ctx, remote.ProvisionOptions{
		Profile:        prof,
		Confirm:        true,
		ClientVersion:  "v0.29.7",
		ReleaseBaseURL: srv.URL,
		SSHBinary:      sshBin,
		ControlDir:     t.TempDir(),
	})
	if err != nil {
		t.Fatalf("Provision(download-on-host): %v", err)
	}
	if !res.OK || res.Version != "v0.29.7" || res.Method != "download-on-host" {
		t.Fatalf("Provision result = %+v", res)
	}
	sagInfo, err := os.Stat(filepath.Join(remoteHome, ".sagittarius"))
	if err != nil || sagInfo.Mode().Perm() != 0o700 {
		t.Fatalf("remote ~/.sagittarius mode = %v, err = %v (want 0700)", sagInfo.Mode().Perm(), err)
	}
	binInfo, err := os.Stat(filepath.Join(remoteHome, ".sagittarius", "bin", "sagittarius"))
	if err != nil || binInfo.Mode().Perm() != 0o755 {
		t.Fatalf("remote binary mode = %v, err = %v (want 0755)", binInfo.Mode().Perm(), err)
	}

	// 3. Client-cached upload fallback verifies archive locally and again on host.
	remoteHome2 := filepath.Join(t.TempDir(), "remote-home-2")
	if err := os.MkdirAll(remoteHome2, 0o755); err != nil {
		t.Fatal(err)
	}
	sshBin2 := writeBareFakeSSH(t, t.TempDir(), remoteHome2)
	res2, err := remote.Provision(ctx, remote.ProvisionOptions{
		Profile:             prof,
		Confirm:             true,
		ClientVersion:       "v0.29.7",
		ReleaseBaseURL:      srv.URL,
		CacheDir:            t.TempDir(),
		DisableHostDownload: true,
		SSHBinary:           sshBin2,
		ControlDir:          t.TempDir(),
	})
	if err != nil {
		t.Fatalf("Provision(upload-cached-release): %v", err)
	}
	if !res2.OK || res2.Version != "v0.29.7" || res2.Method != "upload-cached-release" {
		t.Fatalf("Provision upload fallback result = %+v", res2)
	}
}

func TestProvision_RefusesTamperedArchiveBadChecksumsAndInterruptedUpload(t *testing.T) {
	ctx := context.Background()
	remoteHome := filepath.Join(t.TempDir(), "remote-home")
	binDir := filepath.Join(remoteHome, ".sagittarius", "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	existingBin := filepath.Join(binDir, "sagittarius")
	originalContent := "#!/bin/sh\nprintf '{\"version\":\"v0.29.0\"}\\n'\n"
	if err := os.WriteFile(existingBin, []byte(originalContent), 0o755); err != nil {
		t.Fatal(err)
	}

	sshBin := writeBareFakeSSH(t, t.TempDir(), remoteHome)
	prof := config.RemoteHostProfile{SSH: "devbox"}

	validArchive := buildFakeReleaseArchive(t, "v0.29.7")
	tamperedArchive := bytes.Clone(validArchive)
	tamperedArchive[len(tamperedArchive)/2] ^= 0xff

	sum := sha256.Sum256(validArchive)
	validHash := hex.EncodeToString(sum[:])
	assetName := selfupdate.AssetName("v0.29.7", runtime.GOOS, runtime.GOARCH)

	var mode atomic.Value
	mode.Store("tampered-archive")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		curMode, _ := mode.Load().(string)
		switch r.URL.Path {
		case "/v0.29.7/checksums.txt":
			if curMode == "bad-checksums" {
				_, _ = w.Write([]byte("0000000000000000000000000000000000000000000000000000000000000000  unrelated.tar.gz\n"))
				return
			}
			_, _ = fmt.Fprintf(w, "%s  %s\n", validHash, assetName)
		case "/v0.29.7/" + assetName:
			if curMode == "tampered-archive" {
				_, _ = w.Write(tamperedArchive)
				return
			}
			_, _ = w.Write(validArchive)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	assertExistingIntact := func(step string) {
		t.Helper()
		got, err := os.ReadFile(existingBin)
		if err != nil || string(got) != originalContent {
			t.Fatalf("%s clobbered existing binary: got %q, err=%v", step, string(got), err)
		}
		entries, _ := os.ReadDir(binDir)
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".sagittarius.new") {
				t.Fatalf("%s left staged temp file behind: %s", step, e.Name())
			}
		}
	}

	// 1. Tampered archive rejected on download-on-host without falling back or clobbering.
	_, err := remote.Provision(ctx, remote.ProvisionOptions{
		Profile:        prof,
		Confirm:        true,
		ClientVersion:  "v0.29.7",
		ReleaseBaseURL: srv.URL,
		SSHBinary:      sshBin,
		ControlDir:     t.TempDir(),
	})
	if !errors.Is(err, remote.ErrChecksumMismatch) {
		t.Fatalf("tampered download-on-host err = %v, want ErrChecksumMismatch", err)
	}
	assertExistingIntact("tampered download-on-host")

	// 2. Tampered archive rejected on client upload path too.
	_, err = remote.Provision(ctx, remote.ProvisionOptions{
		Profile:             prof,
		Confirm:             true,
		ClientVersion:       "v0.29.7",
		ReleaseBaseURL:      srv.URL,
		CacheDir:            t.TempDir(),
		DisableHostDownload: true,
		SSHBinary:           sshBin,
		ControlDir:          t.TempDir(),
	})
	if !errors.Is(err, remote.ErrChecksumMismatch) {
		t.Fatalf("tampered client-upload err = %v, want ErrChecksumMismatch", err)
	}
	assertExistingIntact("tampered client-upload")

	// 3. Missing/bad checksums.txt entry rejected.
	mode.Store("bad-checksums")
	_, err = remote.Provision(ctx, remote.ProvisionOptions{
		Profile:        prof,
		Confirm:        true,
		ClientVersion:  "v0.29.7",
		ReleaseBaseURL: srv.URL,
		SSHBinary:      sshBin,
		ControlDir:     t.TempDir(),
	})
	if !errors.Is(err, remote.ErrChecksumMismatch) {
		t.Fatalf("bad checksums.txt err = %v, want ErrChecksumMismatch", err)
	}
	assertExistingIntact("bad checksums.txt")

	// 4. Interrupted upload (truncated stream) rejected on host and preserves old binary.
	localBin := filepath.Join(t.TempDir(), "sagittarius-dev-bin")
	if err := os.WriteFile(localBin, []byte("#!/bin/sh\necho new-binary-payload-long-enough-to-truncate\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err = remote.Provision(ctx, remote.ProvisionOptions{
		Profile:             prof,
		Confirm:             true,
		ClientVersion:       "dev",
		LocalBinaryOverride: localBin,
		SSHBinary:           sshBin,
		ControlDir:          t.TempDir(),
		UploadReaderHook: func(r io.Reader) io.Reader {
			return io.LimitReader(r, 10)
		},
	})
	if !errors.Is(err, remote.ErrChecksumMismatch) {
		t.Fatalf("interrupted upload err = %v, want ErrChecksumMismatch", err)
	}
	assertExistingIntact("interrupted upload")
}

func TestProbeHostUsesFlagVersionAgainstLegacyBinary(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fake ssh test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	remoteHome := t.TempDir()
	binDir := filepath.Join(remoteHome, ".sagittarius", "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Simulate pre-2.0 sagittarius (v0.29.7): only --version is a flag; a
	// positional "version" argument would run an LLM prompt and emit markdown.
	legacyBin := filepath.Join(binDir, "sagittarius")
	legacyScript := "#!/bin/sh\nif [ \"${1:-}\" = \"--version\" ]; then\n  echo 'v0.29.7 (commit 1234abc, built 2026-11-28T00:00:00Z)'\n  exit 0\nfi\necho '- **Sagittarius** llm prompt output'\n"
	if err := os.WriteFile(legacyBin, []byte(legacyScript), 0o755); err != nil {
		t.Fatal(err)
	}

	sshBin := writeBareFakeSSH(t, t.TempDir(), remoteHome)
	res, err := remote.ProbeHost(ctx, remote.ProbeOptions{
		Profile:       config.RemoteHostProfile{SSH: "alice@devbox"},
		ClientVersion: "v0.30.0",
		SSHBinary:     sshBin,
		ControlDir:    t.TempDir(),
	})
	if err != nil {
		t.Fatalf("ProbeHost: %v", err)
	}
	if res.RemoteVersion != "v0.29.7" {
		t.Fatalf("RemoteVersion = %q, want %q", res.RemoteVersion, "v0.29.7")
	}
}

func TestProvisionGzippedUploadDecompressesAndVerifiesSHA256(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fake ssh test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	remoteHome := t.TempDir()
	sshBin := writeBareFakeSSH(t, t.TempDir(), remoteHome)

	// Build a highly compressible ~256 KiB payload so we verify gzip transfer +
	// exact uncompressed installation and execution.
	localBin := filepath.Join(t.TempDir(), "sagittarius-dev-large")
	payload := "#!/bin/sh\nif [ \"${1:-}\" = \"--version\" ]; then echo 'v0.30.0-dev'; exit 0; fi\n# " + strings.Repeat("A", 256*1024) + "\n"
	if err := os.WriteFile(localBin, []byte(payload), 0o755); err != nil {
		t.Fatal(err)
	}

	res, err := remote.Provision(ctx, remote.ProvisionOptions{
		Profile:             config.RemoteHostProfile{SSH: "alice@devbox"},
		Confirm:             true,
		ClientVersion:       "v0.30.0-dev",
		LocalBinaryOverride: localBin,
		SSHBinary:           sshBin,
		ControlDir:          t.TempDir(),
	})
	if err != nil {
		t.Fatalf("Provision(gzip upload): %v", err)
	}
	if !res.OK || res.Version != "v0.30.0-dev" {
		t.Fatalf("Provision result = %+v, want OK and v0.30.0-dev", res)
	}
	installed, err := os.ReadFile(filepath.Join(remoteHome, ".sagittarius", "bin", "sagittarius"))
	if err != nil {
		t.Fatalf("read installed binary: %v", err)
	}
	if string(installed) != payload {
		t.Fatalf("installed binary len = %d, want exact uncompressed len %d", len(installed), len(payload))
	}
}

func TestProvisionGzipMissingExit43FallsBackToRawUpload(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fake ssh test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	remoteHome := t.TempDir()
	// Create a restricted PATH directory with sh, awk, tr, cat, mkdir, chmod,
	// mv, rm, and sha256sum/shasum symlinks — intentionally omitting gzip/gunzip
	// so the remote install script exits 43 on the first (gzip) attempt and
	// succeeds on the uncompressed fallback attempt.
	noGzipBinDir := filepath.Join(t.TempDir(), "nogzip-bin")
	if err := os.MkdirAll(noGzipBinDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"sh", "uname", "awk", "tr", "cat", "mkdir", "chmod", "mv", "rm", "sha256sum", "shasum", "printf"} {
		for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
			cand := filepath.Join(dir, tool)
			if st, err := os.Stat(cand); err == nil && !st.IsDir() {
				_ = os.Symlink(cand, filepath.Join(noGzipBinDir, tool))
				break
			}
		}
	}

	sshBin := writeBareFakeSSH(t, t.TempDir(), remoteHome)
	localBin := filepath.Join(t.TempDir(), "sagittarius-dev-nogzip")
	payload := "#!/bin/sh\nif [ \"${1:-}\" = \"--version\" ]; then echo 'v0.30.0-nogzip'; exit 0; fi\necho ok\n"
	if err := os.WriteFile(localBin, []byte(payload), 0o755); err != nil {
		t.Fatal(err)
	}

	res, err := remote.Provision(ctx, remote.ProvisionOptions{
		Profile:             config.RemoteHostProfile{SSH: "alice@devbox"},
		Confirm:             true,
		ClientVersion:       "v0.30.0-nogzip",
		LocalBinaryOverride: localBin,
		SSHBinary:           sshBin,
		ControlDir:          t.TempDir(),
		BaseEnv:             []string{"PATH=" + noGzipBinDir, "HOME=" + remoteHome},
	})
	if err != nil {
		t.Fatalf("Provision(gzip-less fallback): %v", err)
	}
	if !res.OK || res.Version != "v0.30.0-nogzip" {
		t.Fatalf("Provision result = %+v, want OK and v0.30.0-nogzip", res)
	}
	installed, err := os.ReadFile(filepath.Join(remoteHome, ".sagittarius", "bin", "sagittarius"))
	if err != nil {
		t.Fatalf("read installed binary: %v", err)
	}
	if string(installed) != payload {
		t.Fatalf("installed binary mismatch after raw fallback")
	}
}
