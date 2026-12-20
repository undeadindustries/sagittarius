package selfupdate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// ErrAppBundleTarget reports an attempt to overwrite an executable inside a
// signed macOS .app bundle, which would break code signing and leave the GUI
// executable out of sync with its helper CLI.
var ErrAppBundleTarget = errors.New("cannot self-update inside a macOS .app bundle; update Sagittarius.app (or via Homebrew) instead")

// PermissionError reports that replacing TargetPath (or staging a temporary
// file in its parent directory) was denied by OS permissions and requires
// elevation. It unwraps to fs.ErrPermission so callers can check either
// errors.Is(err, fs.ErrPermission) or errors.As(err, &permErr).
type PermissionError struct {
	Path       string
	TargetPath string
	Version    string
	Err        error
}

func (e *PermissionError) Error() string {
	bin := strings.TrimSpace(e.TargetPath)
	if bin == "" {
		bin = "sagittarius"
	}
	return fmt.Sprintf("no write permission for %s; re-run: sudo %s --self-update", e.Path, bin)
}

func (e *PermissionError) Unwrap() []error {
	if e.Err != nil {
		return []error{fs.ErrPermission, e.Err}
	}
	return []error{fs.ErrPermission}
}

// CheckWritable verifies that the current user can create and remove a staging
// file inside targetPath's parent directory so Install can fail fast before
// downloading the release archive.
func CheckWritable(targetPath string) error {
	if isMacAppBundlePath(targetPath) {
		return ErrAppBundleTarget
	}
	dir := filepath.Dir(targetPath)
	tmpf, err := os.CreateTemp(dir, ".sagittarius-permcheck-*")
	if err != nil {
		if os.IsPermission(err) {
			return &PermissionError{Path: dir, TargetPath: targetPath, Err: err}
		}
		return fmt.Errorf("check write permission for %s: %w", dir, err)
	}
	tmpName := tmpf.Name()
	_ = tmpf.Close() // best-effort cleanup of permission probe file
	_ = os.Remove(tmpName)
	return nil
}

// ValidateSudoTarget verifies that targetPath is a safe local sagittarius
// executable before passing it to `sudo -- <targetPath> --self-update`.
// Rejecting relative paths, symlinks, app bundles, non-sagittarius basenames,
// and world-writable files prevents untrusted elevation targets.
func ValidateSudoTarget(targetPath string) (string, error) {
	if runtime.GOOS == "windows" {
		return "", errors.New("sudo elevation is not supported on Windows")
	}
	if strings.TrimSpace(targetPath) == "" {
		return "", errors.New("update target path is empty")
	}
	if strings.ContainsAny(targetPath, "\x00\r\n") {
		return "", errors.New("update target path contains invalid control characters")
	}
	clean := filepath.Clean(targetPath)
	if !filepath.IsAbs(clean) {
		return "", fmt.Errorf("update target path must be absolute: %q", targetPath)
	}
	if isMacAppBundlePath(clean) {
		return "", ErrAppBundleTarget
	}
	if filepath.Base(clean) != "sagittarius" {
		return "", fmt.Errorf("refusing sudo elevation for unexpected binary name %q", filepath.Base(clean))
	}
	info, err := os.Lstat(clean)
	if err != nil {
		return "", fmt.Errorf("stat update target %s: %w", clean, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("update target %s is not a regular file", clean)
	}
	perm := info.Mode().Perm()
	if perm&0o111 == 0 {
		return "", fmt.Errorf("update target %s is not executable", clean)
	}
	if perm&0o002 != 0 {
		return "", fmt.Errorf("refusing sudo elevation for world-writable binary %s", clean)
	}
	return clean, nil
}

type CheckResult struct {
	Available bool
	Current   string
	Latest    string
	URL       string
}

type InstallResult struct {
	Version      string
	DaemonStatus string
}

// CurrentExecutablePath returns the resolved path to the running executable.
func CurrentExecutablePath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("get executable path: %w", err)
	}
	resolved, err := filepath.EvalSymlinks(exe)
	if err != nil {
		return "", fmt.Errorf("eval symlinks: %w", err)
	}
	return resolved, nil
}

// ReplaceBinary atomically replaces targetPath with the file at newBinaryPath.
// It writes a temporary file in the same directory as targetPath to ensure
// os.Rename can be an atomic cross-filesystem operation.
func ReplaceBinary(newBinaryPath, targetPath string) error {
	if isMacAppBundlePath(targetPath) {
		return ErrAppBundleTarget
	}
	dir := filepath.Dir(targetPath)
	tmpf, err := os.CreateTemp(dir, ".sagittarius-new-*")
	if err != nil {
		if os.IsPermission(err) {
			return &PermissionError{Path: dir, TargetPath: targetPath, Err: err}
		}
		return fmt.Errorf("create temp replacement: %w", err)
	}
	tmpName := tmpf.Name()

	src, err := os.Open(newBinaryPath)
	if err != nil {
		_ = tmpf.Close()
		_ = os.Remove(tmpName)
		return fmt.Errorf("open new binary: %w", err)
	}
	defer func() { _ = src.Close() }()

	if _, err := io.Copy(tmpf, src); err != nil {
		_ = tmpf.Close()
		_ = os.Remove(tmpName)
		return fmt.Errorf("copy new binary: %w", err)
	}

	if err := tmpf.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("close temp replacement: %w", err)
	}

	if err := os.Chmod(tmpName, 0755); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("chmod new binary: %w", err)
	}

	if err := os.Rename(tmpName, targetPath); err != nil {
		_ = os.Remove(tmpName)
		if os.IsPermission(err) {
			return &PermissionError{Path: targetPath, TargetPath: targetPath, Err: err}
		}
		return fmt.Errorf("replace binary: %w", err)
	}

	return nil
}

type InstallOptions struct {
	Repo           string
	CurrentVersion string
	TargetPath     string
}

// Install orchestrates the full download, verify, extract, and replace sequence.
func Install(ctx context.Context, opts InstallOptions) (*InstallResult, error) {
	if isMacAppBundlePath(opts.TargetPath) {
		return nil, ErrAppBundleTarget
	}
	rel, err := CheckLatest(ctx, opts.Repo)
	if err != nil {
		return nil, fmt.Errorf("check latest: %w", err)
	}
	if !IsNewer(opts.CurrentVersion, rel.TagName) {
		return nil, fmt.Errorf("already at latest version")
	}

	// Fail fast on read-only install directories before downloading ~20 MB.
	if err := CheckWritable(opts.TargetPath); err != nil {
		var permErr *PermissionError
		if errors.As(err, &permErr) {
			permErr.Version = rel.TagName
		}
		return nil, err
	}

	assetName := AssetName(rel.TagName, runtime.GOOS, runtime.GOARCH)
	var assetURL string
	var checksumsURL string

	for _, a := range rel.Assets {
		if a.Name == assetName {
			assetURL = a.BrowserDownloadURL
		}
		if a.Name == "checksums.txt" {
			checksumsURL = a.BrowserDownloadURL
		}
	}

	if assetURL == "" {
		return nil, fmt.Errorf("asset %s not found in release", assetName)
	}
	if checksumsURL == "" {
		return nil, fmt.Errorf("checksums.txt not found in release")
	}

	// Download files
	dir, err := os.MkdirTemp("", "sagittarius-update-dl-*")
	if err != nil {
		return nil, fmt.Errorf("create download dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()

	tarPath := filepath.Join(dir, assetName)
	if err := downloadFile(ctx, assetURL, tarPath); err != nil {
		return nil, fmt.Errorf("download asset: %w", err)
	}

	sumsPath := filepath.Join(dir, "checksums.txt")
	if err := downloadFile(ctx, checksumsURL, sumsPath); err != nil {
		return nil, fmt.Errorf("download checksums: %w", err)
	}

	// Verify checksum
	if err := VerifySHA256(tarPath, sumsPath, assetName); err != nil {
		return nil, fmt.Errorf("verify checksum: %w", err)
	}

	// Extract
	newBin, err := ExtractBinary(tarPath)
	if err != nil {
		return nil, fmt.Errorf("extract binary: %w", err)
	}
	defer func() { _ = os.Remove(newBin) }()

	// Replace
	if err := ReplaceBinary(newBin, opts.TargetPath); err != nil {
		var permErr *PermissionError
		if errors.As(err, &permErr) && permErr.Version == "" {
			permErr.Version = rel.TagName
		}
		return nil, err
	}

	return &InstallResult{Version: rel.TagName}, nil
}

const maxReleaseDownloadBytes = 256 << 20

var selfupdateDownloadHTTPClient = &http.Client{
	Timeout: 5 * time.Minute,
}

func downloadFile(ctx context.Context, url, path string) error {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "SagittariusBot/1.0 (+https://github.com/undeadindustries/sagittarius)")

	resp, err := selfupdateDownloadHTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("http %d", resp.StatusCode)
	}

	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	n, err := io.Copy(f, io.LimitReader(resp.Body, maxReleaseDownloadBytes+1))
	if err != nil {
		return err
	}
	if n > maxReleaseDownloadBytes {
		return fmt.Errorf("release download exceeded %d byte cap", maxReleaseDownloadBytes)
	}
	return nil
}

// isMacAppBundlePath reports whether path sits inside a `<Name>.app/Contents/...`
// bundle directory, where in-place binary replacement would invalidate the
// bundle signature and leave the GUI binary out of sync.
func isMacAppBundlePath(path string) bool {
	if strings.TrimSpace(path) == "" {
		return false
	}
	parts := strings.Split(filepath.ToSlash(filepath.Clean(path)), "/")
	for i := 0; i+1 < len(parts); i++ {
		if strings.HasSuffix(strings.ToLower(parts[i]), ".app") && strings.EqualFold(parts[i+1], "Contents") {
			return true
		}
	}
	return false
}
