package remote

import (
	"bufio"
	"fmt"
	"strings"

	"github.com/undeadindustries/sagittarius/internal/config"
)

// ComputeINIEntry represents one parsed section from compute.ini.
type ComputeINIEntry struct {
	ID      string
	Profile config.RemoteHostProfile
}

// ComputeINIImport holds parsed entries and any non-fatal line warnings from
// ParseComputeINI.
type ComputeINIImport struct {
	Entries  []ComputeINIEntry
	Warnings []string
}

// ParseComputeINI parses a Google Cloud VM INI file (matching the ~/compute.ini
// convention: [instance] sections with project=, username=, zone=, connection=iap).
// Malformed lines inside a section emit structured warnings instead of silently
// dropping values.
func ParseComputeINI(content string) (ComputeINIImport, error) {
	type rawSection struct {
		name     string
		project  string
		username string
		zone     string
		conn     string
		sshUser  string
		root     string
	}

	var sections []*rawSection
	byName := make(map[string]*rawSection)
	var current *rawSection
	var out ComputeINIImport

	sc := bufio.NewScanner(strings.NewReader(content))
	lineNum := 0
	for sc.Scan() {
		lineNum++
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			name := strings.TrimSpace(line[1 : len(line)-1])
			if name == "" {
				out.Warnings = append(out.Warnings, fmt.Sprintf("line %d: empty section header ignored", lineNum))
				current = nil
				continue
			}
			if prev, exists := byName[name]; exists {
				out.Warnings = append(out.Warnings, fmt.Sprintf("line %d: duplicate section [%s] merges with previous definition", lineNum, name))
				current = prev
				continue
			}
			sec := &rawSection{name: name}
			byName[name] = sec
			sections = append(sections, sec)
			current = sec
			continue
		}
		if current == nil {
			out.Warnings = append(out.Warnings, fmt.Sprintf("line %d: key/value outside any [section]: %q", lineNum, line))
			continue
		}
		k, v, hasEq := strings.Cut(line, "=")
		if !hasEq {
			out.Warnings = append(out.Warnings, fmt.Sprintf("line %d [%s]: ignored line without '=' (%q)", lineNum, current.name, line))
			continue
		}
		key := strings.ToLower(strings.TrimSpace(k))
		val := strings.TrimSpace(v)
		switch key {
		case "project":
			current.project = val
		case "username", "account":
			current.username = val
		case "zone":
			current.zone = val
		case "connection":
			current.conn = strings.ToLower(val)
		case "ssh_user", "sshuser":
			current.sshUser = val
		case "default_root", "root":
			current.root = val
		default:
			out.Warnings = append(out.Warnings, fmt.Sprintf("line %d [%s]: unknown key %q ignored", lineNum, current.name, key))
		}
	}
	if err := sc.Err(); err != nil {
		return ComputeINIImport{}, fmt.Errorf("scan compute.ini: %w", err)
	}

	for _, sec := range sections {
		if sec.project == "" {
			out.Warnings = append(out.Warnings, fmt.Sprintf("[%s]: skipped (missing required project=)", sec.name))
			continue
		}
		// compute.ini sections represent GCE instances; connection=iap enables IAP
		// natively, and if omitted we still default compute.ini entries to gcp-iap
		// when project= is set unless overridden with connection=ssh.
		if sec.conn != "" && sec.conn != "iap" && sec.conn != "ssh" {
			out.Warnings = append(out.Warnings, fmt.Sprintf("[%s]: unknown connection=%q (treating as iap)", sec.name, sec.conn))
		}
		if sec.conn == "ssh" {
			out.Warnings = append(out.Warnings, fmt.Sprintf("[%s]: connection=ssh without host address skipped (use standard SSH profile)", sec.name))
			continue
		}
		iapCfg := &config.GCPIAPConfig{
			Project:  sec.project,
			Zone:     sec.zone,
			Instance: sec.name,
			Account:  sec.username,
			SSHUser:  sec.sshUser,
		}
		if err := config.ValidateGCPIAPConfig(iapCfg); err != nil {
			out.Warnings = append(out.Warnings, fmt.Sprintf("[%s]: skipped (%v)", sec.name, err))
			continue
		}
		cleanRoot, rootErr := config.NormalizeRemoteDefaultRoot(sec.root)
		if rootErr != nil {
			out.Warnings = append(out.Warnings, fmt.Sprintf("[%s]: ignored invalid default_root %q (%v)", sec.name, sec.root, rootErr))
			cleanRoot = ""
		}
		prof := config.RemoteHostProfile{
			Transport:   config.TransportGCPIAP,
			IAP:         iapCfg,
			DefaultRoot: cleanRoot,
		}
		out.Entries = append(out.Entries, ComputeINIEntry{
			ID:      sec.name,
			Profile: prof,
		})
	}
	return out, nil
}
