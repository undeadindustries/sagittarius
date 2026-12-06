package remote

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"sort"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

// ProbeOptions configures an SSH connectivity and remote binary check.
type ProbeOptions struct {
	Profile       config.RemoteHostProfile
	ClientVersion string
	BatchMode     bool
	ControlDir    string
	SSHBinary     string
	BaseEnv       []string
	// LocalBuildResolver overrides ResolveLocalBuild when deciding whether a
	// dev build can be uploaded and what its hash is.
	LocalBuildResolver LocalBuildResolver
}

// Provision source values reported in RemoteTestResult.ProvisionSource.
const (
	provisionSourceLocalPrefix      = "local:"
	provisionSourceLocalBuildPrefix = "local-build:"
	provisionSourceRelease          = "github-release"
	provisionSourceRemotePath       = "remote-path"
	provisionSourceLocalRequired    = "local-binary-required"
)

// probeHashScript prints SHA=<hex> for $cand using whichever hasher exists.
// An empty value (no hasher) makes callers fall back to version comparison.
const probeHashScript = "  sha=$( (sha256sum \"$cand\" 2>/dev/null || shasum -a 256 \"$cand\" 2>/dev/null) | awk '{print $1}' || true)\n" +
	"  printf 'SHA=%s\\n' \"$sha\"\n"

// ProbeHost checks SSH reachability, remote OS/arch, $HOME, and any installed
// sagittarius binary on opts.Profile, and classifies that binary as missing,
// outdated, or current relative to the client.
//
// When a local upload source exists (`proxyPath: "local:..."` or, for dev
// builds, ResolveLocalBuild), "outdated" means the SHA-256 differs, which
// catches rebuilds that kept the same version string. Otherwise it falls back
// to comparing version strings.
func ProbeHost(ctx context.Context, opts ProbeOptions) (protocol.RemoteTestResult, error) {
	prof := opts.Profile
	if err := ValidateSSHDestination(prof.SSH); err != nil {
		return protocol.RemoteTestResult{OK: false, Error: err.Error()}, err
	}

	proxySpec := strings.TrimSpace(prof.ProxyPath)
	remoteOverride := ""
	localUploadSource := ""
	if after, ok := strings.CutPrefix(proxySpec, "local:"); ok {
		localUploadSource = strings.TrimSpace(after)
	} else if proxySpec != "" {
		remoteOverride = proxySpec
	}

	var script strings.Builder
	script.WriteString("set -eu\n")
	script.WriteString("os_name=$(uname -s 2>/dev/null | tr '[:upper:]' '[:lower:]' || echo unknown)\n")
	script.WriteString("arch_name=$(uname -m 2>/dev/null || echo unknown)\n")
	script.WriteString("printf 'OS=%s\\nARCH=%s\\nHOME=%s\\n' \"$os_name\" \"$arch_name\" \"${HOME:-}\"\n")
	if remoteOverride != "" {
		quotedCand, qErr := ShellQuote(remoteOverride)
		if qErr != nil {
			return protocol.RemoteTestResult{OK: false, Error: qErr.Error()}, qErr
		}
		script.WriteString("cand=" + quotedCand + "\n")
		script.WriteString("if [ -x \"$cand\" ]; then\n")
		script.WriteString("  printf 'BIN=%s\\n' \"$cand\"\n")
		script.WriteString("  ver=$(\"$cand\" --version </dev/null 2>/dev/null || true)\n")
		script.WriteString("  printf 'VER=%s\\n' \"$ver\"\n")
		script.WriteString(probeHashScript)
		script.WriteString("fi\n")
	} else {
		script.WriteString("cand=\"${HOME:-}/.sagittarius/bin/sagittarius\"\n")
		script.WriteString("if [ ! -x \"$cand\" ]; then cand=$(command -v sagittarius 2>/dev/null || true); fi\n")
		script.WriteString("if [ -n \"$cand\" ] && [ -x \"$cand\" ]; then\n")
		script.WriteString("  printf 'BIN=%s\\n' \"$cand\"\n")
		script.WriteString("  ver=$(\"$cand\" --version </dev/null 2>/dev/null || true)\n")
		script.WriteString("  printf 'VER=%s\\n' \"$ver\"\n")
		script.WriteString(probeHashScript)
		script.WriteString("fi\n")
	}

	quotedScript, err := ShellQuote(script.String())
	if err != nil {
		return protocol.RemoteTestResult{OK: false, Error: err.Error()}, err
	}
	controlMaster := true
	if prof.ControlMaster != nil {
		controlMaster = *prof.ControlMaster
	}
	stdout, stderr, err := ExecSSH(ctx, SSHDialOptions{
		Destination:   prof.SSH,
		Port:          prof.Port,
		RemoteCommand: "sh -c " + quotedScript,
		BatchMode:     opts.BatchMode,
		ControlMaster: controlMaster,
		ControlDir:    opts.ControlDir,
		SSHBinary:     opts.SSHBinary,
		BaseEnv:       opts.BaseEnv,
	}, nil)
	if err != nil {
		msg := strings.TrimSpace(stderr)
		if msg == "" {
			msg = err.Error()
		}
		if opts.BatchMode && (strings.Contains(strings.ToLower(msg), "host key verification failed") || strings.Contains(strings.ToLower(msg), "permission denied")) {
			msg += fmt.Sprintf(" (hint: run `ssh %s` in a terminal once to verify keys/agent)", prof.SSH)
		}
		return protocol.RemoteTestResult{
			OK:            false,
			ClientVersion: opts.ClientVersion,
			Error:         msg,
		}, fmt.Errorf("remote probe %q: %s", prof.SSH, msg)
	}

	res := protocol.RemoteTestResult{
		OK:            true,
		ClientVersion: strings.TrimSpace(opts.ClientVersion),
	}
	for _, line := range strings.Split(stdout, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "OS="):
			res.OS = normalizeGOOS(strings.TrimPrefix(line, "OS="))
		case strings.HasPrefix(line, "ARCH="):
			res.Arch = normalizeGOARCH(strings.TrimPrefix(line, "ARCH="))
		case strings.HasPrefix(line, "HOME="):
			res.Home = strings.TrimPrefix(line, "HOME=")
		case strings.HasPrefix(line, "BIN="):
			res.RemoteBinaryPath = strings.TrimPrefix(line, "BIN=")
		case strings.HasPrefix(line, "VER="):
			res.RemoteVersion = parseVersionOutput(strings.TrimPrefix(line, "VER="))
		case strings.HasPrefix(line, "SHA="):
			if sum := strings.ToLower(strings.TrimPrefix(line, "SHA=")); hexSHA256Re.MatchString(sum) {
				res.RemoteSHA256 = sum
			}
		}
	}

	localSource := classifyProvisionSource(&res, opts, provisionInputs{localUpload: localUploadSource, remoteOverride: remoteOverride})
	classifyBinaryStatus(&res, localSource)
	return res, nil
}

// provisionInputs carries the parsed proxyPath override for classification.
type provisionInputs struct {
	localUpload    string
	remoteOverride string
}

// classifyProvisionSource fills ProvisionSource and Installable and returns the
// local file that would be uploaded ("" for release downloads or none).
func classifyProvisionSource(res *protocol.RemoteTestResult, opts ProbeOptions, in provisionInputs) string {
	switch {
	case in.localUpload != "":
		res.ProvisionSource = provisionSourceLocalPrefix + in.localUpload
		if st, err := os.Stat(in.localUpload); err == nil && st.Mode().IsRegular() {
			res.Installable = true
			return in.localUpload
		}
		return ""
	case in.remoteOverride != "":
		// A user-managed remote path: provisioning installs to
		// ~/.sagittarius/bin, which this profile would never execute.
		res.ProvisionSource = provisionSourceRemotePath
		return ""
	case IsReleaseTag(res.ClientVersion):
		res.ProvisionSource = provisionSourceRelease
		res.Installable = true
		return ""
	}
	if !supportedRemotePlatform(res.OS, res.Arch) {
		res.ProvisionSource = provisionSourceLocalRequired
		return ""
	}
	local, err := resolveLocalBuild(opts.LocalBuildResolver, res.OS, res.Arch, res.ClientVersion)
	if err != nil || local == "" {
		res.ProvisionSource = provisionSourceLocalRequired
		return ""
	}
	res.ProvisionSource = provisionSourceLocalBuildPrefix + local
	res.Installable = true
	return local
}

// classifyBinaryStatus sets BinaryStatus and NeedsProvision. Hash comparison
// wins when both sides are known; a "dev" client without a local source cannot
// judge staleness, so only a missing binary needs provisioning.
func classifyBinaryStatus(res *protocol.RemoteTestResult, localSource string) {
	switch {
	case res.RemoteBinaryPath == "":
		res.BinaryStatus = protocol.RemoteBinaryMissing
	case localSource != "" && res.RemoteSHA256 != "":
		localSum, err := FileSHA256(localSource)
		if err == nil && localSum != res.RemoteSHA256 {
			res.BinaryStatus = protocol.RemoteBinaryOutdated
		} else if err != nil && versionDiffers(res) {
			res.BinaryStatus = protocol.RemoteBinaryOutdated
		} else {
			res.BinaryStatus = protocol.RemoteBinaryCurrent
		}
	case versionDiffers(res):
		res.BinaryStatus = protocol.RemoteBinaryOutdated
	default:
		res.BinaryStatus = protocol.RemoteBinaryCurrent
	}
	res.NeedsProvision = res.BinaryStatus != protocol.RemoteBinaryCurrent
}

// versionDiffers compares stamped version strings, ignoring unstamped clients.
func versionDiffers(res *protocol.RemoteTestResult) bool {
	return res.ClientVersion != "" && res.ClientVersion != devVersion &&
		res.RemoteVersion != "" && res.RemoteVersion != res.ClientVersion
}

// supportedRemotePlatform reports whether Provision can target goos/goarch.
func supportedRemotePlatform(goos, goarch string) bool {
	return (goos == "linux" || goos == "darwin") && (goarch == "amd64" || goarch == "arm64")
}

func validateRemoteAbsPath(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || !strings.HasPrefix(trimmed, "/") || strings.ContainsRune(trimmed, 0) {
		return "", fmt.Errorf("remote path %q must be a non-empty absolute path", raw)
	}
	return CleanRemotePath(trimmed), nil
}

// ResolveRemoteDir verifies targetPath exists as a directory on the remote host
// and returns its canonical (`pwd -P`) path.
func ResolveRemoteDir(ctx context.Context, opts ProbeOptions, targetPath string) (string, error) {
	clean, err := validateRemoteAbsPath(targetPath)
	if err != nil {
		return "", err
	}
	quoted, err := ShellQuote(clean)
	if err != nil {
		return "", err
	}
	controlMaster := true
	if opts.Profile.ControlMaster != nil {
		controlMaster = *opts.Profile.ControlMaster
	}
	cmd := "cd -- " + quoted + " && pwd -P"
	stdout, stderr, err := ExecSSH(ctx, SSHDialOptions{
		Destination:   opts.Profile.SSH,
		Port:          opts.Profile.Port,
		RemoteCommand: cmd,
		BatchMode:     opts.BatchMode,
		ControlMaster: controlMaster,
		ControlDir:    opts.ControlDir,
		SSHBinary:     opts.SSHBinary,
		BaseEnv:       opts.BaseEnv,
	}, nil)
	if err != nil {
		msg := strings.TrimSpace(stderr)
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("remote directory %q on %s: %s", clean, opts.Profile.SSH, msg)
	}
	resolved := strings.TrimSpace(stdout)
	if resolved == "" || !strings.HasPrefix(resolved, "/") {
		return clean, nil
	}
	return path.Clean(resolved), nil
}

// CreateRemoteDir creates targetPath (`mkdir -p`) on the remote host (with
// optional `git init -q`) and returns its canonical (`pwd -P`) path.
func CreateRemoteDir(ctx context.Context, opts ProbeOptions, targetPath string, gitInit bool) (string, error) {
	clean, err := validateRemoteAbsPath(targetPath)
	if err != nil {
		return "", err
	}
	quoted, err := ShellQuote(clean)
	if err != nil {
		return "", err
	}
	controlMaster := true
	if opts.Profile.ControlMaster != nil {
		controlMaster = *opts.Profile.ControlMaster
	}
	cmd := "mkdir -p -- " + quoted
	if gitInit {
		cmd += " && git init -q -- " + quoted
	}
	cmd += " && cd -- " + quoted + " && pwd -P"
	stdout, stderr, err := ExecSSH(ctx, SSHDialOptions{
		Destination:   opts.Profile.SSH,
		Port:          opts.Profile.Port,
		RemoteCommand: cmd,
		BatchMode:     opts.BatchMode,
		ControlMaster: controlMaster,
		ControlDir:    opts.ControlDir,
		SSHBinary:     opts.SSHBinary,
		BaseEnv:       opts.BaseEnv,
	}, nil)
	if err != nil {
		msg := strings.TrimSpace(stderr)
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("create remote directory %q on %s: %s", clean, opts.Profile.SSH, msg)
	}
	resolved := strings.TrimSpace(stdout)
	if resolved == "" || !strings.HasPrefix(resolved, "/") {
		return clean, nil
	}
	return path.Clean(resolved), nil
}

// BrowseRemoteDir lists immediate entries inside targetPath (or remote $HOME
// when targetPath is empty) on opts.Profile using NUL-delimited POSIX shell
// output so arbitrary filenames never corrupt parsing.
func BrowseRemoteDir(ctx context.Context, opts ProbeOptions, targetPath string) (protocol.RemoteBrowseResult, error) {
	trimmed := strings.TrimSpace(targetPath)
	var cdExpr string
	switch {
	case trimmed == "" || trimmed == "~":
		cdExpr = `cd -- "${HOME:-/}"`
	case strings.HasPrefix(trimmed, "~/"):
		quotedSub, qErr := ShellQuote(strings.TrimPrefix(trimmed, "~/"))
		if qErr != nil {
			return protocol.RemoteBrowseResult{}, qErr
		}
		cdExpr = `cd -- "${HOME:-/}/"` + quotedSub
	default:
		clean, vErr := validateRemoteAbsPath(trimmed)
		if vErr != nil {
			return protocol.RemoteBrowseResult{}, vErr
		}
		quoted, qErr := ShellQuote(clean)
		if qErr != nil {
			return protocol.RemoteBrowseResult{}, qErr
		}
		cdExpr = "cd -- " + quoted
	}

	script := strings.Join([]string{
		"set -eu",
		cdExpr,
		"cur=$(pwd -P)",
		"printf 'H\\000%s\\000P\\000%s\\000' \"${HOME:-}\" \"$cur\"",
		"for f in * .[!.]* ..?*; do",
		"  [ -e \"$f\" ] || [ -L \"$f\" ] || continue",
		"  if [ -d \"$f\" ]; then",
		"    printf 'D\\000%s\\000' \"$f\"",
		"  else",
		"    printf 'F\\000%s\\000' \"$f\"",
		"  fi",
		"done",
	}, "\n")
	quotedScript, err := ShellQuote(script)
	if err != nil {
		return protocol.RemoteBrowseResult{}, err
	}

	controlMaster := true
	if opts.Profile.ControlMaster != nil {
		controlMaster = *opts.Profile.ControlMaster
	}
	stdout, stderr, err := ExecSSH(ctx, SSHDialOptions{
		Destination:   opts.Profile.SSH,
		Port:          opts.Profile.Port,
		RemoteCommand: "sh -c " + quotedScript,
		BatchMode:     opts.BatchMode,
		ControlMaster: controlMaster,
		ControlDir:    opts.ControlDir,
		SSHBinary:     opts.SSHBinary,
		BaseEnv:       opts.BaseEnv,
	}, nil)
	if err != nil {
		msg := strings.TrimSpace(stderr)
		if msg == "" {
			msg = err.Error()
		}
		return protocol.RemoteBrowseResult{}, fmt.Errorf("browse remote directory on %s: %s", opts.Profile.SSH, msg)
	}

	tokens := strings.Split(stdout, "\x00")
	out := protocol.RemoteBrowseResult{}
	var entries []protocol.RemoteDirEntry
	for i := 0; i+1 < len(tokens); i += 2 {
		tag := tokens[i]
		val := tokens[i+1]
		switch tag {
		case "H":
			out.Home = val
		case "P":
			out.Path = path.Clean(val)
		case "D", "F":
			if val == "" || val == "." || val == ".." {
				continue
			}
			base := out.Path
			if base == "" {
				base = "/"
			}
			entries = append(entries, protocol.RemoteDirEntry{
				Name:  val,
				Path:  path.Join(base, val),
				IsDir: tag == "D",
			})
		}
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})
	out.Entries = entries
	return out, nil
}

func normalizeGOOS(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch {
	case strings.Contains(s, "linux"):
		return "linux"
	case strings.Contains(s, "darwin"):
		return "darwin"
	default:
		return s
	}
}

func normalizeGOARCH(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "x86_64", "amd64":
		return "amd64"
	case "aarch64", "arm64":
		return "arm64"
	default:
		return strings.ToLower(strings.TrimSpace(raw))
	}
}

func parseVersionOutput(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if strings.HasPrefix(raw, "{") {
		var payload struct {
			Version string `json:"version"`
		}
		if err := json.Unmarshal([]byte(raw), &payload); err == nil && payload.Version != "" {
			return sanitizeVersionToken(extractVersionToken(payload.Version))
		}
	}
	fields := strings.Fields(raw)
	if len(fields) >= 2 && strings.EqualFold(fields[0], "sagittarius") {
		return sanitizeVersionToken(fields[1])
	}
	return sanitizeVersionToken(fields[0])
}

// sanitizeVersionToken rejects non-version punctuation tokens (such as "-"
// from unexpected command output) so callers treat unrecognized output as unknown.
func sanitizeVersionToken(tok string) string {
	tok = strings.TrimSpace(tok)
	if tok == "" {
		return ""
	}
	c := tok[0]
	if (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
		return tok
	}
	return ""
}

// extractVersionToken extracts the leading version token from strings like
// "0.30.0 (commit abc1234, built 2026-12-05T00:00:00Z)" as returned by
// version.String(), leaving bare tags like "v0.30.0" or "0.30.0" unchanged.
func extractVersionToken(ver string) string {
	ver = strings.TrimSpace(ver)
	if tok, _, ok := strings.Cut(ver, " "); ok {
		return strings.TrimSpace(tok)
	}
	return ver
}

// IsReleaseTag reports whether ver looks like an immutable release tag (vX.Y.Z
// or a version.String() line starting with one) rather than a git-describe dev
// suffix (vX.Y.Z-N-gHASH or "dev").
func IsReleaseTag(ver string) bool {
	ver = extractVersionToken(ver)
	if ver == "" || ver == "dev" || strings.HasSuffix(ver, "-dirty") {
		return false
	}
	ver = strings.TrimPrefix(ver, "v")
	if ver == "" || strings.Contains(ver, "-") {
		return false
	}
	parts := strings.Split(ver, ".")
	if len(parts) != 3 {
		return false
	}
	for _, p := range parts {
		if p == "" {
			return false
		}
		for i := 0; i < len(p); i++ {
			if p[i] < '0' || p[i] > '9' {
				return false
			}
		}
	}
	return true
}
