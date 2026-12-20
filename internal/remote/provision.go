package remote

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/selfupdate"
	"github.com/undeadindustries/sagittarius/internal/storage"
	"github.com/undeadindustries/sagittarius/internal/version"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

const (
	defaultReleaseBaseURL = "https://github.com/undeadindustries/sagittarius/releases/download"
	exitCodeNoDownloader  = 41
	exitCodeBadChecksum   = 42
	exitCodeNoGzip        = 43
)

var hexSHA256Re = regexp.MustCompile(`^[0-9a-f]{64}$`)

// ErrConfirmRequired is returned when Provision is invoked without Confirm=true.
var ErrConfirmRequired = errors.New("remote provisioning requires explicit user confirmation")

// ErrChecksumMismatch is returned when release or uploaded binary SHA-256 verification fails.
var ErrChecksumMismatch = errors.New("remote binary SHA-256 checksum verification failed")

// ProvisionOptions configures AD-201 remote binary installation.
type ProvisionOptions struct {
	Profile             config.RemoteHostProfile
	Confirm             bool
	ClientVersion       string
	LocalBinaryOverride string
	ReleaseBaseURL      string
	CacheDir            string
	HTTPClient          *http.Client
	DisableHostDownload bool
	BatchMode           bool
	ControlDir          string
	SSHBinary           string
	BaseEnv             []string
	// UploadReaderHook optionally wraps the binary upload reader in tests (for
	// example to simulate a mid-stream network truncation).
	UploadReaderHook func(io.Reader) io.Reader
	// LocalBuildResolver overrides ResolveLocalBuild for dev-build uploads.
	LocalBuildResolver LocalBuildResolver
}

// Provision installs or updates ~/.sagittarius/bin/sagittarius on opts.Profile
// after verifying SHA-256 integrity end-to-end (AD-201).
//
// Order of preference:
//  1. Local binary override (`--proxy-binary` or `proxyPath: "local:<path>"`) ->
//     hash locally, stream over SSH stdin, verify SHA-256 on host, atomic rename.
//  2. Release tag (`vX.Y.Z`) -> download-on-host from GitHub Releases + verify
//     against checksums.txt; if the host lacks curl/wget or outbound HTTPS, fall
//     back to downloading & caching on the client, verifying with
//     selfupdate.VerifySHA256, streaming over SSH stdin, and verifying SHA-256
//     again on the host before atomic rename.
//  3. Dev build -> upload the matching local build (the running executable or a
//     cross-compiled companion from `make remote-binaries`, see
//     ResolveLocalBuild). When none exists, fail with the paths searched.
func Provision(ctx context.Context, opts ProvisionOptions) (protocol.RemoteProvisionResult, error) {
	if !opts.Confirm {
		return protocol.RemoteProvisionResult{}, ErrConfirmRequired
	}
	prof := opts.Profile
	if prof.EffectiveProvisioning() == config.ProvisioningNever {
		return protocol.RemoteProvisionResult{}, fmt.Errorf("provisioning is disabled (`provisioning: never`) for %s", prof.TargetSummary())
	}

	targetVer := extractVersionToken(opts.ClientVersion)
	if targetVer == "" {
		targetVer = extractVersionToken(version.Version)
	}

	probe, err := ProbeHost(ctx, ProbeOptions{
		Profile:       prof,
		ClientVersion: targetVer,
		BatchMode:     opts.BatchMode,
		ControlDir:    opts.ControlDir,
		SSHBinary:     opts.SSHBinary,
		BaseEnv:       opts.BaseEnv,
		// Provision only needs OS/arch from this probe; a no-op resolver skips
		// hashing the local build twice.
		LocalBuildResolver: func(string, string) (string, error) { return "", ErrLocalBuildNotFound },
	})
	if err != nil {
		return protocol.RemoteProvisionResult{}, err
	}
	if probe.OS != "linux" && probe.OS != "darwin" {
		return protocol.RemoteProvisionResult{}, fmt.Errorf("unsupported remote OS %q on %s (Phase 4 supports linux and darwin)", probe.OS, prof.TargetSummary())
	}
	if probe.Arch != "amd64" && probe.Arch != "arm64" {
		return protocol.RemoteProvisionResult{}, fmt.Errorf("unsupported remote architecture %q on %s (Phase 4 supports amd64 and arm64)", probe.Arch, prof.TargetSummary())
	}

	localBin := strings.TrimSpace(opts.LocalBinaryOverride)
	if localBin == "" {
		if after, ok := strings.CutPrefix(strings.TrimSpace(prof.ProxyPath), "local:"); ok {
			localBin = strings.TrimSpace(after)
		}
	}
	if localBin != "" {
		return uploadVerifiedBinaryFile(ctx, opts, localBin, "upload-local")
	}

	if !IsReleaseTag(targetVer) {
		devBin, rErr := resolveLocalBuild(opts.LocalBuildResolver, probe.OS, probe.Arch, targetVer)
		if rErr != nil {
			return protocol.RemoteProvisionResult{}, fmt.Errorf(
				"client version %q is a dev build with no published release archive and no local %s/%s build to upload: %w; run `make desktop-app` or `make remote-binaries`, pass --proxy-binary <path>, or set remoteHosts.<id>.proxyPath to \"local:<path>\"",
				targetVer, probe.OS, probe.Arch, rErr,
			)
		}
		return uploadVerifiedBinaryFile(ctx, opts, devBin, "upload-local-build")
	}

	tag := targetVer
	if !strings.HasPrefix(tag, "v") {
		tag = "v" + tag
	}
	baseURL := strings.TrimRight(strings.TrimSpace(opts.ReleaseBaseURL), "/")
	if baseURL == "" {
		baseURL = defaultReleaseBaseURL
	}
	assetName := selfupdate.AssetName(tag, probe.OS, probe.Arch)
	assetURL := fmt.Sprintf("%s/%s/%s", baseURL, tag, assetName)
	checksumsURL := fmt.Sprintf("%s/%s/checksums.txt", baseURL, tag)

	if !opts.DisableHostDownload {
		res, hostErr, canFallback := provisionDownloadOnHost(ctx, opts, assetURL, checksumsURL, assetName)
		if hostErr == nil {
			return res, nil
		}
		if !canFallback {
			return protocol.RemoteProvisionResult{}, hostErr
		}
	}

	if err := ctx.Err(); err != nil {
		return protocol.RemoteProvisionResult{}, err
	}
	return provisionViaClientUpload(ctx, opts, tag, assetURL, checksumsURL, assetName)
}

// fixedDownloadOnHostScript is a parameter-safe POSIX sh bootstrap script that
// reads all inputs strictly from positional parameters ($1=assetURL,
// $2=checksumsURL, $3=assetName).
const fixedDownloadOnHostScript = `set -eu
asset_url="$1"
checksums_url="$2"
asset_name="$3"

fetch_file() {
  url="$1"
  dst="$2"
  if command -v curl >/dev/null 2>&1; then
    curl -fsSL --connect-timeout 5 --max-time 60 --retry 1 --retry-max-time 15 -o "$dst" "$url" || return 41
  elif command -v wget >/dev/null 2>&1; then
    wget -q --dns-timeout=5 --connect-timeout=5 --read-timeout=30 --tries=1 -O "$dst" "$url" || return 41
  else
    return 41
  fi
}

sha256_file() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$1" | awk '{print $1}'
  else
    return 41
  fi
}

workdir=$(mktemp -d "${TMPDIR:-/tmp}/sag-prov.XXXXXX")
cleanup() { rm -rf "$workdir"; }
trap cleanup EXIT INT TERM

fetch_file "$checksums_url" "$workdir/checksums.txt" || exit $?
fetch_file "$asset_url" "$workdir/$asset_name" || exit $?

expected=$(awk -v name="$asset_name" 'NF==2 && $2==name {print tolower($1); exit}' "$workdir/checksums.txt")
if [ -z "$expected" ]; then
  echo "missing SHA-256 entry for $asset_name in checksums.txt" >&2
  exit 42
fi
actual=$(sha256_file "$workdir/$asset_name" | tr '[:upper:]' '[:lower:]') || exit $?
if [ "$actual" != "$expected" ]; then
  echo "SHA-256 mismatch for $asset_name: expected $expected, got $actual" >&2
  exit 42
fi

mkdir -p "$workdir/extract"
tar -xzf "$workdir/$asset_name" -C "$workdir/extract" sagittarius
if [ ! -f "$workdir/extract/sagittarius" ]; then
  echo "archive $asset_name did not contain sagittarius binary" >&2
  exit 42
fi

mkdir -p "$HOME/.sagittarius" "$HOME/.sagittarius/bin"
chmod 700 "$HOME/.sagittarius"
stage="$HOME/.sagittarius/bin/.sagittarius.new.$$"
cp "$workdir/extract/sagittarius" "$stage"
chmod 755 "$stage"
mv -f "$stage" "$HOME/.sagittarius/bin/sagittarius"
ver=$("$HOME/.sagittarius/bin/sagittarius" --version </dev/null 2>/dev/null || true)
printf 'PATH=%s\nVER=%s\n' "$HOME/.sagittarius/bin/sagittarius" "$ver"
`

func provisionDownloadOnHost(ctx context.Context, opts ProvisionOptions, assetURL, checksumsURL, assetName string) (protocol.RemoteProvisionResult, error, bool) {
	qScript, err := ShellQuote(fixedDownloadOnHostScript)
	if err != nil {
		return protocol.RemoteProvisionResult{}, err, false
	}
	qAssetURL, err := ShellQuote(assetURL)
	if err != nil {
		return protocol.RemoteProvisionResult{}, err, false
	}
	qChecksumsURL, err := ShellQuote(checksumsURL)
	if err != nil {
		return protocol.RemoteProvisionResult{}, err, false
	}
	qAssetName, err := ShellQuote(assetName)
	if err != nil {
		return protocol.RemoteProvisionResult{}, err, false
	}

	remoteCmd := fmt.Sprintf("sh -c %s sh %s %s %s", qScript, qAssetURL, qChecksumsURL, qAssetName)
	controlMaster := true
	if opts.Profile.ControlMaster != nil {
		controlMaster = *opts.Profile.ControlMaster
	}
	stdout, stderr, runErr := ExecSSH(ctx, SSHDialOptions{
		Destination:   opts.Profile.SSH,
		IAP:           opts.Profile.IAP,
		Port:          opts.Profile.Port,
		RemoteCommand: remoteCmd,
		BatchMode:     opts.BatchMode,
		ControlMaster: controlMaster,
		ControlDir:    opts.ControlDir,
		SSHBinary:     opts.SSHBinary,
		BaseEnv:       opts.BaseEnv,
	}, nil)
	if runErr != nil {
		if isExitStatus(runErr, exitCodeBadChecksum) {
			return protocol.RemoteProvisionResult{}, fmt.Errorf("%w: %s", ErrChecksumMismatch, strings.TrimSpace(stderr)), false
		}
		if isExitStatus(runErr, exitCodeNoDownloader) {
			return protocol.RemoteProvisionResult{}, runErr, true
		}
		return protocol.RemoteProvisionResult{}, runErr, true
	}

	return parseProvisionOutput(stdout, "download-on-host"), nil, false
}

func provisionViaClientUpload(ctx context.Context, opts ProvisionOptions, tag, assetURL, checksumsURL, assetName string) (protocol.RemoteProvisionResult, error) {
	cacheBase := strings.TrimSpace(opts.CacheDir)
	if cacheBase == "" {
		home, err := storage.EnsureGlobalHome()
		if err != nil {
			return protocol.RemoteProvisionResult{}, fmt.Errorf("resolve local release cache: %w", err)
		}
		cacheBase = filepath.Join(home, "cache", "releases")
	}
	relDir := filepath.Join(cacheBase, tag)
	if err := os.MkdirAll(relDir, 0o700); err != nil {
		return protocol.RemoteProvisionResult{}, fmt.Errorf("create release cache dir: %w", err)
	}

	checksumsPath := filepath.Join(relDir, "checksums.txt")
	archivePath := filepath.Join(relDir, assetName)

	httpCli := opts.HTTPClient
	if httpCli == nil {
		httpCli = &http.Client{Timeout: 5 * time.Minute}
	}

	if err := downloadURLToFile(ctx, httpCli, checksumsURL, checksumsPath); err != nil {
		return protocol.RemoteProvisionResult{}, fmt.Errorf("download checksums.txt: %w", err)
	}
	// Reuse cached archive if it already passes SHA-256 verification.
	if selfupdate.VerifySHA256(archivePath, checksumsPath, assetName) != nil {
		tmpArchive := archivePath + ".part"
		if err := downloadURLToFile(ctx, httpCli, assetURL, tmpArchive); err != nil {
			_ = os.Remove(tmpArchive)
			return protocol.RemoteProvisionResult{}, fmt.Errorf("download release archive %s: %w", assetName, err)
		}
		if err := selfupdate.VerifySHA256(tmpArchive, checksumsPath, assetName); err != nil {
			_ = os.Remove(tmpArchive)
			return protocol.RemoteProvisionResult{}, fmt.Errorf("%w: %v", ErrChecksumMismatch, err)
		}
		if err := os.Rename(tmpArchive, archivePath); err != nil {
			_ = os.Remove(tmpArchive)
			return protocol.RemoteProvisionResult{}, fmt.Errorf("stage verified archive: %w", err)
		}
	}

	extractedBin, err := selfupdate.ExtractBinary(archivePath)
	if err != nil {
		return protocol.RemoteProvisionResult{}, fmt.Errorf("extract release binary: %w", err)
	}
	defer func() { _ = os.Remove(extractedBin) }()

	return uploadVerifiedBinaryFile(ctx, opts, extractedBin, "upload-cached-release")
}

// fixedUploadInstallScript streams stdin into a staged temp file inside
// ~/.sagittarius/bin, verifies its SHA-256 matches $1 BEFORE touching any
// existing binary, sets 0755 permissions, and atomically renames into place.
const fixedUploadInstallScript = `set -eu
expected="$1"
encoding="${2:-raw}"

sha256_file() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$1" | awk '{print $1}'
  else
    echo "neither sha256sum nor shasum found on remote host" >&2
    exit 41
  fi
}

mkdir -p "$HOME/.sagittarius" "$HOME/.sagittarius/bin"
chmod 700 "$HOME/.sagittarius"
stage="$HOME/.sagittarius/bin/.sagittarius.new.$$"
cleanup() { rm -f "$stage"; }
trap cleanup EXIT INT TERM

if [ "$encoding" = "gzip" ]; then
  if command -v gzip >/dev/null 2>&1; then
    if ! gzip -dc > "$stage"; then
      echo "uploaded compressed binary stream was corrupted or truncated" >&2
      exit 42
    fi
  elif command -v gunzip >/dev/null 2>&1; then
    if ! gunzip -c > "$stage"; then
      echo "uploaded compressed binary stream was corrupted or truncated" >&2
      exit 42
    fi
  else
    echo "neither gzip nor gunzip found on remote host" >&2
    exit 43
  fi
else
  cat > "$stage"
fi

if [ ! -s "$stage" ]; then
  echo "uploaded binary stream was empty" >&2
  exit 42
fi
actual=$(sha256_file "$stage" | tr '[:upper:]' '[:lower:]')
if [ "$actual" != "$expected" ]; then
  echo "uploaded binary SHA-256 mismatch: expected $expected, got $actual" >&2
  exit 42
fi
chmod 755 "$stage"
mv -f "$stage" "$HOME/.sagittarius/bin/sagittarius"
trap - EXIT INT TERM
ver=$("$HOME/.sagittarius/bin/sagittarius" --version </dev/null 2>/dev/null || true)
printf 'PATH=%s\nVER=%s\n' "$HOME/.sagittarius/bin/sagittarius" "$ver"
`

func uploadVerifiedBinaryFile(ctx context.Context, opts ProvisionOptions, localBinPath, method string) (protocol.RemoteProvisionResult, error) {
	st, err := os.Stat(localBinPath)
	if err != nil {
		return protocol.RemoteProvisionResult{}, fmt.Errorf("read local binary %q: %w", localBinPath, err)
	}
	if !st.Mode().IsRegular() || st.Size() == 0 {
		return protocol.RemoteProvisionResult{}, fmt.Errorf("local binary %q is empty or not a regular file", localBinPath)
	}
	expectedHex, err := FileSHA256(localBinPath)
	if err != nil {
		return protocol.RemoteProvisionResult{}, fmt.Errorf("read local binary %q: %w", localBinPath, err)
	}
	if !hexSHA256Re.MatchString(expectedHex) {
		return protocol.RemoteProvisionResult{}, fmt.Errorf("invalid sha256 digest %q", expectedHex)
	}

	res, noGzip, err := streamBinaryOnce(ctx, opts, localBinPath, expectedHex, method, true)
	if err != nil && noGzip {
		res, _, err = streamBinaryOnce(ctx, opts, localBinPath, expectedHex, method, false)
	}
	return res, err
}

// streamBinaryOnce streams localBinPath over SSH stdin (gzip-compressed when
// compressed=true so WAN links send ~15 MB instead of ~70 MB) and verifies the
// uncompressed SHA-256 digest on the remote host before atomic rename.
func streamBinaryOnce(
	ctx context.Context,
	opts ProvisionOptions,
	localBinPath, expectedHex, method string,
	compressed bool,
) (protocol.RemoteProvisionResult, bool, error) {
	f, err := os.Open(localBinPath)
	if err != nil {
		return protocol.RemoteProvisionResult{}, false, fmt.Errorf("open local binary %q: %w", localBinPath, err)
	}
	defer func() { _ = f.Close() }() // read-only handle; close error carries no data loss

	qScript, err := ShellQuote(fixedUploadInstallScript)
	if err != nil {
		return protocol.RemoteProvisionResult{}, false, err
	}
	qExpected, err := ShellQuote(expectedHex)
	if err != nil {
		return protocol.RemoteProvisionResult{}, false, err
	}
	encoding := "raw"
	if compressed {
		encoding = "gzip"
	}
	qEncoding, err := ShellQuote(encoding)
	if err != nil {
		return protocol.RemoteProvisionResult{}, false, err
	}

	var src io.Reader = f
	if opts.UploadReaderHook != nil {
		src = opts.UploadReaderHook(src)
	}

	wireReader := src
	var pipeCloser io.Closer
	if compressed {
		pr, pw := io.Pipe()
		wireReader = pr
		pipeCloser = pr
		go func() {
			gz := gzip.NewWriter(pw)
			if _, cErr := io.Copy(gz, src); cErr != nil {
				_ = gz.Close()
				_ = pw.CloseWithError(cErr)
				return
			}
			if cErr := gz.Close(); cErr != nil {
				_ = pw.CloseWithError(cErr)
				return
			}
			_ = pw.Close()
		}()
	}
	defer func() {
		if pipeCloser != nil {
			_ = pipeCloser.Close()
		}
	}()

	controlMaster := true
	if opts.Profile.ControlMaster != nil {
		controlMaster = *opts.Profile.ControlMaster
	}
	stdout, stderr, runErr := ExecSSH(ctx, SSHDialOptions{
		Destination:   opts.Profile.SSH,
		IAP:           opts.Profile.IAP,
		Port:          opts.Profile.Port,
		RemoteCommand: fmt.Sprintf("sh -c %s sh %s %s", qScript, qExpected, qEncoding),
		BatchMode:     opts.BatchMode,
		ControlMaster: controlMaster,
		ControlDir:    opts.ControlDir,
		SSHBinary:     opts.SSHBinary,
		BaseEnv:       opts.BaseEnv,
	}, wireReader)
	if runErr != nil {
		lower := strings.ToLower(stderr + " " + runErr.Error())
		if compressed && isExitStatus(runErr, exitCodeNoGzip) {
			return protocol.RemoteProvisionResult{}, true, runErr
		}
		if isExitStatus(runErr, exitCodeBadChecksum) ||
			strings.Contains(lower, "mismatch") ||
			strings.Contains(lower, "empty") ||
			strings.Contains(lower, "corrupted") ||
			strings.Contains(lower, "truncated") {
			return protocol.RemoteProvisionResult{}, false, fmt.Errorf("%w: %s", ErrChecksumMismatch, strings.TrimSpace(stderr))
		}
		return protocol.RemoteProvisionResult{}, false, runErr
	}
	return parseProvisionOutput(stdout, method), false, nil
}

// isExitStatus reports whether err represents a remote or subprocess exit with
// the given numeric code across both native Go SSH (*ssh.ExitError, formatted
// as "Process exited with status N") and OpenSSH subprocesses (*exec.ExitError,
// formatted as "exit status N").
func isExitStatus(err error, code int) bool {
	if err == nil {
		return false
	}
	if sshExit, ok := errors.AsType[*ssh.ExitError](err); ok {
		return sshExit.ExitStatus() == code
	}
	if execExit, ok := errors.AsType[*exec.ExitError](err); ok {
		return execExit.ExitCode() == code
	}
	lower := strings.ToLower(err.Error())
	return containsExitStatusToken(lower, "exit status ", code) ||
		containsExitStatusToken(lower, "status ", code)
}

func containsExitStatusToken(lower, prefix string, code int) bool {
	needle := prefix + strconv.Itoa(code)
	idx := 0
	for {
		pos := strings.Index(lower[idx:], needle)
		if pos < 0 {
			return false
		}
		end := idx + pos + len(needle)
		if end >= len(lower) || lower[end] < '0' || lower[end] > '9' {
			return true
		}
		idx = end
	}
}

func parseProvisionOutput(stdout, method string) protocol.RemoteProvisionResult {
	res := protocol.RemoteProvisionResult{
		OK:     true,
		Method: method,
	}
	for line := range strings.SplitSeq(stdout, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "PATH="):
			res.InstalledPath = strings.TrimPrefix(line, "PATH=")
		case strings.HasPrefix(line, "VER="):
			res.Version = parseVersionOutput(strings.TrimPrefix(line, "VER="))
		}
	}
	return res
}

func downloadURLToFile(ctx context.Context, cli *http.Client, url, dst string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := cli.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s returned HTTP %d", url, resp.StatusCode)
	}
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, resp.Body); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// resolveLocalBuild runs the injected resolver or ResolveLocalBuild and folds
// the searched paths into the error so users know where to put a binary.
func resolveLocalBuild(resolver LocalBuildResolver, goos, goarch, clientVersion string) (string, error) {
	if resolver != nil {
		p, err := resolver(goos, goarch)
		if err != nil {
			return "", fmt.Errorf("local build resolver: %w", err)
		}
		return p, nil
	}
	p, searched, err := ResolveLocalBuild(goos, goarch, clientVersion)
	if err != nil {
		if len(searched) > 0 {
			return "", fmt.Errorf("%w (searched %s)", err, strings.Join(searched, ", "))
		}
		return "", err
	}
	return p, nil
}
