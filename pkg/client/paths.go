package client

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

const (
	// UnixSocketPathLimit is the conservative sun_path byte ceiling (macOS is
	// 104, Linux is 108).
	UnixSocketPathLimit = 104

	// DaemonProtocolFlag makes a CLI print the Protocol version its `daemon`
	// subcommand serves, then exit. Clients probe a candidate CLI with it
	// before spawning `<cli> daemon`: a legacy CLI without daemon support
	// rejects the unknown flag and exits non-zero without side effects,
	// whereas spawning `daemon` on it would run "daemon" as a headless LLM
	// prompt.
	DaemonProtocolFlag = "--daemon-protocol"

	sagittariusDirName = ".sagittarius"
	socketFileName     = "daemon.sock"
	socketEnvOverride  = "SAGITTARIUS_DAEMON_SOCKET"
	cliBinEnvOverride  = "SAGITTARIUS_BIN"
	cliBaseName        = "sagittarius"

	// macOSHelpersDirName is the bundle directory (sibling of Contents/MacOS)
	// where Sagittarius.app ships its CLI. A separate directory is required:
	// APFS is case-insensitive by default, so Contents/MacOS/sagittarius would
	// alias the GUI executable Contents/MacOS/Sagittarius.
	macOSHelpersDirName = "Helpers"

	// cliProbeTimeout bounds the DaemonProtocolFlag probe so a wedged
	// candidate binary cannot stall daemon auto-spawn.
	cliProbeTimeout = 5 * time.Second
	// cliProbeWaitDelay bounds how long the probe waits for inherited pipes
	// after the candidate exits or is killed.
	cliProbeWaitDelay = time.Second
)

// ErrNoDaemonCLI reports that no candidate CLI binary can safely serve
// `sagittarius daemon` for this client.
var ErrNoDaemonCLI = errors.New("client: no compatible sagittarius CLI found to start the daemon")

// errCandidateIsSelf reports a candidate that is the running executable
// itself (for example via a case-insensitive filesystem alias).
var errCandidateIsSelf = errors.New("candidate is the running executable")

// DefaultSocketPath returns the canonical Unix domain socket path for the
// current user's daemon, falling back to a short UID-scoped directory under
// os.TempDir() when the primary path would exceed UnixSocketPathLimit.
func DefaultSocketPath() (string, error) {
	if override := strings.TrimSpace(os.Getenv(socketEnvOverride)); override != "" {
		return filepath.Clean(override), nil
	}
	if runtime.GOOS == "linux" {
		if xdg := strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR")); xdg != "" && filepath.IsAbs(xdg) {
			candidate := filepath.Join(xdg, "sagittarius", socketFileName)
			if len(candidate) < UnixSocketPathLimit {
				return candidate, nil
			}
		}
	}
	if runtime.GOOS == "windows" {
		// %LOCALAPPDATA% is per-user, never roams, and is not synced by
		// OneDrive "Known Folder Move" the way the profile's .sagittarius can be.
		if local := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); local != "" && filepath.IsAbs(local) {
			candidate := filepath.Join(local, "Sagittarius", "run", socketFileName)
			if len(candidate) < UnixSocketPathLimit {
				return candidate, nil
			}
		}
	}
	home, err := ensureGlobalHome()
	if err == nil && home != "" {
		candidate := filepath.Join(home, "run", socketFileName)
		if len(candidate) < UnixSocketPathLimit {
			return candidate, nil
		}
	}
	fallback := filepath.Join(os.TempDir(), "sagittarius-"+fallbackScope(runtime.GOOS), socketFileName)
	if len(fallback) >= UnixSocketPathLimit {
		return "", fmt.Errorf("client: fallback socket path %q exceeds %d bytes", fallback, UnixSocketPathLimit)
	}
	return fallback, nil
}

// CLIProbe vets a candidate CLI path, returning nil only when the binary can
// serve this client's Protocol version via `daemon`.
type CLIProbe func(ctx context.Context, path string) error

// ResolveCLIBinary locates the `sagittarius` CLI used to spawn a background
// daemon. It exists because non-CLI clients (Sagittarius.app) must find a CLI
// that is (a) not themselves, since re-executing the GUI with `daemon` spawns
// another GUI, and (b) new enough to serve Protocol v2, since a legacy CLI
// treats `daemon` as a prompt. Every candidate except the running CLI itself
// is vetted with os.SameFile and a DaemonProtocolFlag probe.
func ResolveCLIBinary(ctx context.Context) (string, error) {
	exe, err := os.Executable()
	if err != nil {
		exe = ""
	}
	return resolveCLIBinary(ctx, exe, os.Getenv(cliBinEnvOverride), ProbeDaemonCLI)
}

// resolveCLIBinary is the pure resolution core behind ResolveCLIBinary,
// parameterized on the executable path, override, and probe for tests.
func resolveCLIBinary(ctx context.Context, exe, override string, probe CLIProbe) (string, error) {
	if override = strings.TrimSpace(override); override != "" {
		if err := vetCLICandidate(ctx, exe, override, probe); err != nil {
			return "", fmt.Errorf("%w: %s=%s: %w", ErrNoDaemonCLI, cliBinEnvOverride, override, err)
		}
		return override, nil
	}
	// The running process is the CLI itself; it serves its own Protocol.
	// The comparison is deliberately case-sensitive so the macOS GUI binary
	// "Sagittarius" never matches.
	if exe != "" && isCLIBaseName(filepath.Base(exe)) {
		return exe, nil
	}
	var rejected []string
	for _, candidate := range cliCandidates(exe) {
		if err := vetCLICandidate(ctx, exe, candidate, probe); err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				rejected = append(rejected, fmt.Sprintf("%s (%v)", candidate, err))
			}
			continue
		}
		return candidate, nil
	}
	if len(rejected) == 0 {
		return "", ErrNoDaemonCLI
	}
	return "", fmt.Errorf("%w; rejected: %s", ErrNoDaemonCLI, strings.Join(rejected, "; "))
}

// cliCandidates lists de-duplicated CLI locations in priority order: the
// macOS bundle helper, an executable sibling, PATH, then well-known installs.
func cliCandidates(exe string) []string {
	name := cliBaseName
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	var out []string
	if exe != "" {
		dir := filepath.Dir(exe)
		out = append(out,
			filepath.Join(filepath.Dir(dir), macOSHelpersDirName, name),
			filepath.Join(dir, name),
		)
	}
	if p, err := exec.LookPath(name); err == nil && p != "" {
		if abs, absErr := filepath.Abs(p); absErr == nil {
			p = abs
		}
		out = append(out, p)
	}
	home, homeErr := resolveUserHome()
	if homeErr != nil {
		home = ""
	}
	for _, dir := range platformCLIDirs(runtime.GOOS, home, os.Getenv) {
		out = append(out, filepath.Join(dir, name))
	}
	seen := make(map[string]struct{}, len(out))
	deduped := out[:0]
	for _, c := range out {
		c = filepath.Clean(c)
		if _, dup := seen[c]; dup {
			continue
		}
		seen[c] = struct{}{}
		deduped = append(deduped, c)
	}
	return deduped
}

// vetCLICandidate rejects missing or non-executable files, the running
// executable itself (case-insensitive aliases and hard links included) unless
// the running executable is the CLI, and binaries that fail the Protocol
// probe.
func vetCLICandidate(ctx context.Context, exe, candidate string, probe CLIProbe) error {
	info, err := os.Stat(candidate)
	if err != nil {
		return err
	}
	if info.IsDir() || (runtime.GOOS != "windows" && info.Mode()&0o111 == 0) {
		return errors.New("not an executable file")
	}
	if exe != "" && !isCLIBaseName(filepath.Base(exe)) {
		if self, selfErr := os.Stat(exe); selfErr == nil && os.SameFile(self, info) {
			return errCandidateIsSelf
		}
	}
	if probe == nil {
		return nil
	}
	return probe(ctx, candidate)
}

// ProbeDaemonCLI runs `<path> --daemon-protocol` and requires it to print
// protocol.ProtocolVersion. Legacy CLIs exit non-zero on the unknown flag.
func ProbeDaemonCLI(ctx context.Context, path string) error {
	ctx, cancel := context.WithTimeout(ctx, cliProbeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, DaemonProtocolFlag)
	cmd.Stdin = nil
	cmd.Stderr = nil
	cmd.WaitDelay = cliProbeWaitDelay
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("probe %s: CLI predates the daemon (upgrade it): %w", DaemonProtocolFlag, err)
	}
	got, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		return fmt.Errorf("probe %s: unexpected output %q: %w", DaemonProtocolFlag, strings.TrimSpace(string(out)), err)
	}
	if got != protocol.ProtocolVersion {
		return fmt.Errorf("probe %s: CLI serves protocol %d, client needs %d", DaemonProtocolFlag, got, protocol.ProtocolVersion)
	}
	return nil
}

// ProbeCLIVersion runs `<path> --version` and returns its normalized build
// version so DialOrStartDaemon can confirm a candidate binary differs from an
// already-running daemon before rotating it.
func ProbeCLIVersion(ctx context.Context, path string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, cliProbeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "--version")
	cmd.Stdin = nil
	cmd.Stderr = nil
	cmd.WaitDelay = cliProbeWaitDelay
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("probe --version: %w", err)
	}
	return NormalizeBuildVersion(string(out)), nil
}

// NormalizeBuildVersion strips `version.String()` build metadata (" (commit ...)")
// and optional "sagittarius " prefixes so CLI and desktop versions compare on
// their shared semantic/describe tag.
func NormalizeBuildVersion(raw string) string {
	v := strings.TrimSpace(raw)
	if idx := strings.IndexByte(v, '\n'); idx >= 0 {
		v = strings.TrimSpace(v[:idx])
	}
	if strings.HasPrefix(strings.ToLower(v), "sagittarius ") {
		v = strings.TrimSpace(v[len("sagittarius "):])
	}
	if idx := strings.Index(v, " (commit "); idx >= 0 {
		v = strings.TrimSpace(v[:idx])
	}
	return v
}

// VersionsCompatible reports whether a client and daemon build version match.
// Empty or "dev" versions on either peer are treated as compatible so local
// `go run` and test binaries do not churn background daemons.
func VersionsCompatible(clientVersion, daemonVersion string) bool {
	cv := NormalizeBuildVersion(clientVersion)
	dv := NormalizeBuildVersion(daemonVersion)
	if cv == "" || cv == "dev" || dv == "" || dv == "dev" {
		return true
	}
	return cv == dv
}

func isCLIBaseName(base string) bool {
	return base == cliBaseName || base == cliBaseName+".exe"
}

func resolveUserHome() (string, error) {
	if envHome := os.Getenv("SAGITTARIUS_HOME"); envHome != "" {
		return envHome, nil
	}
	return os.UserHomeDir()
}

func ensureGlobalHome() (string, error) {
	dir, err := ResolveGlobalHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve global home: %w", err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create sagittarius home %q: %w", dir, err)
	}
	return dir, nil
}

// platformCLIDirs lists the well-known install directories for the CLI on
// goos, in preference order. GUI apps launched from a desktop menu inherit a
// minimal PATH (launchd, systemd user sessions, Explorer), so LookPath alone
// misses user-local installs; these directories cover the package managers
// and installers Sagittarius ships through. getenv is injected for tests.
func platformCLIDirs(goos, home string, getenv func(string) string) []string {
	var dirs []string
	switch goos {
	case "windows":
		if local := getenv("LOCALAPPDATA"); local != "" {
			dirs = append(dirs, filepath.Join(local, "Programs", "Sagittarius"))
		}
		if pf := getenv("ProgramFiles"); pf != "" {
			dirs = append(dirs, filepath.Join(pf, "Sagittarius"))
		}
	case "darwin":
		dirs = append(dirs, "/opt/homebrew/bin", "/usr/local/bin")
	default:
		dirs = append(dirs, "/usr/bin", "/usr/local/bin")
		if home != "" {
			dirs = append(dirs, filepath.Join(home, ".local", "bin"))
		}
	}
	if globalDir, err := resolveGlobalHomeDirWith(home, nil, getenv); err == nil && globalDir != "" {
		dirs = append(dirs, filepath.Join(globalDir, "bin"))
	}
	return dirs
}

// fallbackScope names the per-user temp socket directory. Unix uses the
// effective UID; Windows has no UID (Geteuid is -1), so it uses the account
// name, and %TEMP% is already per-user there. The daemon still verifies the
// directory owner and peer identity, so the name only avoids collisions.
func fallbackScope(goos string) string {
	if goos != "windows" {
		return strconv.Itoa(os.Geteuid())
	}
	name := strings.TrimSpace(os.Getenv("USERNAME"))
	if name == "" || strings.ContainsAny(name, `\/:*?"<>|`) {
		return "user"
	}
	return name
}
