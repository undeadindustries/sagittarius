package remote

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/storage"
)

var sanitizeHostIDRe = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// ResolvedTarget holds a parsed remote host profile and target workspace path.
type ResolvedTarget struct {
	Workspace storage.Workspace
	Profile   config.RemoteHostProfile
	Ephemeral bool
}

// ParseSSHTarget resolves a `--ssh <host-or-profile>[:<abs-path>]` or ad-hoc
// `iap://[account@]project/[zone/]instance:<abs-path>` specification against
// settings' configured `remoteHosts`. When `<host>` is not yet saved in
// settings, an ephemeral profile is synthesized so ad-hoc `--ssh` works
// immediately.
func ParseSSHTarget(spec string, settings *config.Settings) (ResolvedTarget, error) {
	raw := strings.TrimSpace(spec)
	if raw == "" {
		return ResolvedTarget{}, fmt.Errorf("ssh target is required (expected <host>:<abs-path>)")
	}
	if strings.HasPrefix(raw, "iap://") {
		return parseAdHocIAPTarget(raw)
	}

	hostPart, pathPart, hasColon, err := splitSSHTargetHostPath(raw, spec)
	if err != nil {
		return ResolvedTarget{}, err
	}
	if hostPart == "" {
		return ResolvedTarget{}, fmt.Errorf("invalid --ssh target %q: missing host before ':'", spec)
	}

	var configured map[string]config.RemoteHostProfile
	if settings != nil {
		configured, _ = settings.RemoteHosts()
	}

	if prof, ok := configured[hostPart]; ok {
		root := pathPart
		if !hasColon || root == "" {
			root = strings.TrimSpace(prof.DefaultRoot)
		}
		if root == "" {
			return ResolvedTarget{}, fmt.Errorf("ssh profile %q has no defaultRoot; specify %s:/abs/path", hostPart, hostPart)
		}
		ws, err := storage.NewRemoteWorkspace(hostPart, root)
		if err != nil {
			return ResolvedTarget{}, err
		}
		return ResolvedTarget{
			Workspace: ws,
			Profile:   prof,
		}, nil
	}

	if !hasColon || pathPart == "" {
		return ResolvedTarget{}, fmt.Errorf("invalid --ssh target %q: expected <host>:/abs/path", spec)
	}
	if err := ValidateSSHDestination(hostPart); err != nil {
		return ResolvedTarget{}, err
	}
	hostID := DeriveHostID(hostPart)
	ws, err := storage.NewRemoteWorkspace(hostID, pathPart)
	if err != nil {
		return ResolvedTarget{}, err
	}
	return ResolvedTarget{
		Workspace: ws,
		Profile: config.RemoteHostProfile{
			SSH: hostPart,
		},
		Ephemeral: true,
	}, nil
}

// splitSSHTargetHostPath splits `<host>[:<path>]` while preserving bracketed
// IPv6 literals (`[::1]:/srv/app`, `user@[2001:db8::1]:/srv/app`) and stripping
// brackets from the returned OpenSSH destination.
func splitSSHTargetHostPath(raw, origSpec string) (hostPart, pathPart string, hasColon bool, err error) {
	userPrefix := ""
	rest := raw
	if atIdx := strings.IndexByte(raw, '@'); atIdx >= 0 && atIdx+1 < len(raw) && raw[atIdx+1] == '[' && !strings.ContainsAny(raw[:atIdx], ":[]") {
		userPrefix = strings.TrimSpace(raw[:atIdx]) + "@"
		rest = raw[atIdx+1:]
	}
	if strings.HasPrefix(rest, "[") {
		closeIdx := strings.IndexByte(rest, ']')
		if closeIdx < 0 {
			return "", "", false, fmt.Errorf("invalid --ssh target %q: missing closing ']'", origSpec)
		}
		innerHost := strings.TrimSpace(rest[1:closeIdx])
		if innerHost == "" {
			return "", "", false, fmt.Errorf("invalid --ssh target %q: empty bracketed host", origSpec)
		}
		hostPart = userPrefix + innerHost
		after := rest[closeIdx+1:]
		if after == "" {
			return hostPart, "", false, nil
		}
		if !strings.HasPrefix(after, ":") {
			return "", "", false, fmt.Errorf("invalid --ssh target %q: expected ':/abs/path' after ']'", origSpec)
		}
		return hostPart, strings.TrimSpace(after[1:]), true, nil
	}
	h, p, ok := strings.Cut(raw, ":")
	return strings.TrimSpace(h), strings.TrimSpace(p), ok, nil
}

// parseAdHocIAPTarget parses `iap://[account@]project/[zone/]instance:/abs/path`.
func parseAdHocIAPTarget(raw string) (ResolvedTarget, error) {
	body := strings.TrimPrefix(raw, "iap://")
	targetPart, pathPart, hasColon := strings.Cut(body, ":")
	targetPart = strings.TrimSpace(targetPart)
	pathPart = strings.TrimSpace(pathPart)
	if !hasColon || pathPart == "" {
		return ResolvedTarget{}, fmt.Errorf("invalid iap --ssh target %q: expected iap://[account@]project/[zone/]instance:/abs/path", raw)
	}
	var account string
	if atIdx := strings.LastIndexByte(targetPart, '@'); atIdx >= 0 {
		account = strings.TrimSpace(targetPart[:atIdx])
		targetPart = strings.TrimSpace(targetPart[atIdx+1:])
	}
	segs := strings.Split(strings.Trim(targetPart, "/"), "/")
	var project, zone, instance string
	switch len(segs) {
	case 2:
		project, instance = segs[0], segs[1]
	case 3:
		project, zone, instance = segs[0], segs[1], segs[2]
	default:
		return ResolvedTarget{}, fmt.Errorf("invalid iap --ssh target %q: expected iap://[account@]project/[zone/]instance:/abs/path", raw)
	}
	iapCfg := &config.GCPIAPConfig{
		Project:  project,
		Zone:     zone,
		Instance: instance,
		Account:  account,
	}
	if err := config.ValidateGCPIAPConfig(iapCfg); err != nil {
		return ResolvedTarget{}, fmt.Errorf("invalid iap --ssh target %q: %w", raw, err)
	}
	hostID := deriveIAPHostID(account, project, instance)
	ws, err := storage.NewRemoteWorkspace(hostID, pathPart)
	if err != nil {
		return ResolvedTarget{}, err
	}
	return ResolvedTarget{
		Workspace: ws,
		Profile: config.RemoteHostProfile{
			Transport: config.TransportGCPIAP,
			IAP:       iapCfg,
		},
		Ephemeral: true,
	}, nil
}

// deriveIAPHostID builds a collision-resistant workspace HostID for an ad-hoc
// IAP target incorporating account, project, and instance so distinct Google
// accounts or projects targeting identically named VMs never share a saved
// ephemeral profile.
func deriveIAPHostID(account, project, instance string) string {
	var parts []string
	if acc := strings.ToLower(strings.TrimSpace(account)); acc != "" {
		parts = append(parts, acc)
	}
	if proj := strings.TrimSpace(project); proj != "" {
		parts = append(parts, proj)
	}
	if inst := strings.TrimSpace(instance); inst != "" {
		parts = append(parts, inst)
	}
	raw := strings.Join(parts, "-")
	sanitized := strings.Trim(sanitizeHostIDRe.ReplaceAllString(strings.TrimSpace(raw), "-"), "-._")
	if len(sanitized) > 64 {
		sum := sha256.Sum256([]byte(raw))
		suffix := "-" + hex.EncodeToString(sum[:4])
		prefix := strings.TrimRight(sanitized[:64-len(suffix)], "-._")
		if prefix == "" {
			return "iap" + suffix
		}
		return prefix + suffix
	}
	return DeriveHostID(raw)
}

// DeriveIAPHostID builds a collision-resistant workspace HostID for a Google
// Cloud IAP target incorporating account, project, and instance so distinct
// Google accounts or projects targeting identically named VMs never collide.
func DeriveIAPHostID(account, project, instance string) string {
	return deriveIAPHostID(account, project, instance)
}

// DeriveHostID converts an SSH destination like `alice@build-01.local` into a
// valid workspace HostID (`alice-build-01.local`), preserving the user component
// so distinct accounts on the same host never collapse onto one profile ID.
func DeriveHostID(sshDest string) string {
	s := strings.TrimSpace(sshDest)
	s = sanitizeHostIDRe.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-._")
	if s == "" {
		return "remote"
	}
	if len(s) > 64 {
		s = s[:64]
	}
	return s
}

// ResolveHostProfile looks up hostID in settings' `remoteHosts`, falling back to
// treating hostID itself as an SSH alias when valid.
func ResolveHostProfile(hostID string, settings *config.Settings) (config.RemoteHostProfile, bool, error) {
	id := strings.TrimSpace(hostID)
	if err := storage.ValidateHostID(id); err != nil {
		return config.RemoteHostProfile{}, false, err
	}
	if settings != nil {
		hosts, err := settings.RemoteHosts()
		if err != nil {
			return config.RemoteHostProfile{}, false, err
		}
		if prof, ok := hosts[id]; ok {
			return prof, true, nil
		}
	}
	if err := ValidateSSHDestination(id); err != nil {
		return config.RemoteHostProfile{}, false, err
	}
	return config.RemoteHostProfile{SSH: id}, false, nil
}

// CleanRemotePath normalizes a POSIX path on a remote host.
func CleanRemotePath(p string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return "/"
	}
	return path.Clean("/" + strings.TrimPrefix(trimmed, "/"))
}

// DiscoverSSHAliases parses concrete Host aliases from `<homeDir>/.ssh/config`
// (defaulting to os.UserHomeDir when homeDir is empty), skipping wildcard and
// negated patterns (`*`, `?`, `!`).
func DiscoverSSHAliases(homeDir string) []string {
	if strings.TrimSpace(homeDir) == "" {
		var err error
		homeDir, err = os.UserHomeDir()
		if err != nil || homeDir == "" {
			return nil
		}
	}
	cfgPath := filepath.Join(homeDir, ".ssh", "config")
	return parseSSHConfigAliases(cfgPath)
}

func parseSSHConfigAliases(cfgPath string) []string {
	f, err := os.Open(cfgPath)
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()

	seen := make(map[string]struct{})
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if idx := strings.IndexByte(line, '#'); idx >= 0 {
			line = strings.TrimSpace(line[:idx])
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		key := fields[0]
		var patterns []string
		if k, v, hasEq := strings.Cut(key, "="); hasEq {
			key = k
			patterns = append([]string{v}, fields[1:]...)
		} else {
			patterns = fields[1:]
		}
		if !strings.EqualFold(key, "Host") {
			continue
		}
		for _, pat := range patterns {
			pat = strings.Trim(pat, `"`)
			if pat == "" || strings.ContainsAny(pat, "*?!") || strings.HasPrefix(pat, "-") {
				continue
			}
			if ValidateSSHDestination(pat) == nil {
				seen[pat] = struct{}{}
			}
		}
	}
	out := make([]string, 0, len(seen))
	for alias := range seen {
		out = append(out, alias)
	}
	sort.Strings(out)
	return out
}
