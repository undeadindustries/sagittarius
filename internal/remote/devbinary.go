package remote

import (
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	// companionDirName is the directory next to the running executable where
	// `make remote-binaries` drops cross-compiled builds (bin/remote/). Dev
	// builds have no published release archive, so these companions are the
	// only way a dev daemon can install a matching binary on a host whose
	// OS/arch differs from the client's.
	companionDirName = "remote"

	// bundleCompanionRelDir is the macOS .app layout: the daemon runs from
	// Contents/Helpers/sagittarius and `make desktop-app` copies companions
	// into Contents/Resources/remote/.
	bundleCompanionRelDir = "../Resources/remote"

	// companionNamePrefix forms companion file names: sagittarius-<os>-<arch>.
	companionNamePrefix = "sagittarius-"

	// versionLDFlagSuffix is the -X ldflag key the Makefile stamps. Companion
	// validation requires an exact `...internal/version.Version=<ver>` token so
	// a stale companion left over from an older build is never uploaded.
	versionLDFlagSuffix = "/internal/version.Version="

	// devVersion is the unstamped version of `go run` / `go test` builds. It
	// identifies no specific source tree, so it can never vouch for a companion.
	devVersion = "dev"
)

// ErrLocalBuildNotFound is returned when no local binary matching the
// requested OS/arch and client version exists to upload to a remote host.
var ErrLocalBuildNotFound = errors.New("no matching local sagittarius build found")

// LocalBuildResolver locates a local binary for goos/goarch that matches the
// running client version. Tests inject one to avoid depending on the layout
// of the test executable.
type LocalBuildResolver func(goos, goarch string) (string, error)

// CompanionFileName returns the companion binary name for goos/goarch.
func CompanionFileName(goos, goarch string) string {
	return companionNamePrefix + goos + "-" + goarch
}

// ResolveLocalBuild finds a local sagittarius binary for goos/goarch built from
// the same version as clientVersion, so dev builds (no published release) can
// install themselves on remote hosts.
//
// Search order: the running executable when it already targets goos/goarch;
// then <exeDir>/remote/; then <exeDir>/../Resources/remote/ (the .app bundle).
// Companions must carry matching GOOS, GOARCH, and version ldflag in their
// embedded build info. It returns the paths it searched so callers can print
// actionable errors.
func ResolveLocalBuild(goos, goarch, clientVersion string) (string, []string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", nil, fmt.Errorf("resolve running executable: %w", err)
	}
	if resolved, evalErr := filepath.EvalSymlinks(exe); evalErr == nil {
		exe = resolved
	}
	return resolveLocalBuildFrom(exe, runtime.GOOS, runtime.GOARCH, localBuildTarget{goos: goos, goarch: goarch, version: clientVersion})
}

// localBuildTarget names the binary a resolver must find.
type localBuildTarget struct {
	goos    string
	goarch  string
	version string
}

// resolveLocalBuildFrom is ResolveLocalBuild with the executable path and its
// platform injected for tests.
func resolveLocalBuildFrom(exe, selfGOOS, selfGOARCH string, want localBuildTarget) (string, []string, error) {
	ver := extractVersionToken(want.version)
	if ver == "" || ver == devVersion {
		return "", nil, fmt.Errorf("%w: client version %q is unstamped (build with make)", ErrLocalBuildNotFound, want.version)
	}
	var searched []string
	if selfGOOS == want.goos && selfGOARCH == want.goarch {
		// The running binary is by definition the client version.
		return exe, []string{exe}, nil
	}
	exeDir := filepath.Dir(exe)
	name := CompanionFileName(want.goos, want.goarch)
	candidates := []string{
		filepath.Join(exeDir, companionDirName, name),
		filepath.Clean(filepath.Join(exeDir, bundleCompanionRelDir, name)),
	}
	var rejections []string
	for _, cand := range candidates {
		searched = append(searched, cand)
		st, err := os.Stat(cand)
		if err != nil || !st.Mode().IsRegular() {
			continue
		}
		if err := validateCompanion(cand, want.goos, want.goarch, ver); err != nil {
			rejections = append(rejections, err.Error())
			continue
		}
		return cand, searched, nil
	}
	if len(rejections) > 0 {
		return "", searched, fmt.Errorf("%w for %s/%s version %s: %s", ErrLocalBuildNotFound, want.goos, want.goarch, ver, strings.Join(rejections, "; "))
	}
	return "", searched, fmt.Errorf("%w for %s/%s version %s", ErrLocalBuildNotFound, want.goos, want.goarch, ver)
}

// validateCompanion checks the embedded Go build info of path: GOOS and GOARCH
// must match, and the stamped version must equal ver or be a strictly newer
// build on the same major version (for example, when `make desktop-app` rebuilt
// the app bundle while an older daemon process is still running). Stale (older)
// or incomparable companions are rejected so an outdated binary is never
// uploaded to a remote host.
func validateCompanion(path, goos, goarch, ver string) error {
	info, err := buildinfo.ReadFile(path)
	if err != nil {
		return fmt.Errorf("%s: read build info: %w", path, err)
	}
	settings := make(map[string]string, len(info.Settings))
	for _, s := range info.Settings {
		settings[s.Key] = s.Value
	}
	if got := settings["GOOS"]; got != goos {
		return fmt.Errorf("%s: GOOS is %q, want %q", path, got, goos)
	}
	if got := settings["GOARCH"]; got != goarch {
		return fmt.Errorf("%s: GOARCH is %q, want %q", path, got, goarch)
	}
	got := stampedVersion(settings["-ldflags"])
	if got == ver {
		return nil
	}
	if !isNewerSameMajorCompanion(got, ver) {
		return fmt.Errorf("%s: built as version %q, want %q (rebuild with make remote-binaries)", path, got, ver)
	}
	return nil
}

// isNewerSameMajorCompanion reports whether companionVer is a valid stamped
// version that is strictly newer than clientVer on the same major version.
func isNewerSameMajorCompanion(companionVer, clientVer string) bool {
	if companionVer == "" {
		return false
	}
	cmp, ok := compareVersions(companionVer, clientVer)
	if !ok || cmp <= 0 {
		return false
	}
	gotParsed, okGot := parseVersion(companionVer)
	wantParsed, okWant := parseVersion(clientVer)
	return okGot && okWant && gotParsed.major == wantParsed.major
}

// stampedVersion extracts the internal/version.Version value from a -ldflags
// build setting, or "" when the binary was not stamped.
func stampedVersion(ldflags string) string {
	for field := range strings.FieldsSeq(ldflags) {
		field = strings.Trim(field, `"'`)
		if _, val, ok := strings.Cut(field, versionLDFlagSuffix); ok {
			return val
		}
	}
	return ""
}

// fileHashKey identifies one on-disk version of a file. Size plus mtime is
// enough to invalidate the cache on every rebuild without re-hashing ~70 MB
// binaries on each probe.
type fileHashKey struct {
	path    string
	size    int64
	modTime time.Time
}

var fileHashCache sync.Map // fileHashKey -> string

// FileSHA256 returns the lowercase hex SHA-256 of path, cached by path, size,
// and modification time.
func FileSHA256(path string) (string, error) {
	st, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("stat %q: %w", path, err)
	}
	key := fileHashKey{path: path, size: st.Size(), modTime: st.ModTime()}
	if v, ok := fileHashCache.Load(key); ok {
		if sum, isStr := v.(string); isStr {
			return sum, nil
		}
	}
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("open %q: %w", path, err)
	}
	defer func() { _ = f.Close() }() // read-only handle; close error carries no data loss
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("hash %q: %w", path, err)
	}
	sum := hex.EncodeToString(h.Sum(nil))
	fileHashCache.Store(key, sum)
	return sum, nil
}
