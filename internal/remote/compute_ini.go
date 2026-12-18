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
		lineNum  int
		project  string
		account  string
		username string
		zone     string
		conn     string
		sshUser  string
		root     string
	}

	var rawSections []*rawSection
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
			sec := &rawSection{name: name, lineNum: lineNum}
			rawSections = append(rawSections, sec)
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
		case "account":
			current.account = val
		case "username":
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

	// Merge duplicate sections only when they target the same project (or the
	// later block omits project= as a continuation). Colliding [section] names
	// across different projects are kept distinct and disambiguated below.
	var sections []*rawSection
	byNameLast := make(map[string]*rawSection)
	for _, sec := range rawSections {
		if prev, exists := byNameLast[sec.name]; exists && (sec.project == "" || prev.project == "" || sec.project == prev.project) {
			out.Warnings = append(out.Warnings, fmt.Sprintf("line %d: duplicate section [%s] merges with previous definition", sec.lineNum, sec.name))
			if sec.project != "" {
				prev.project = sec.project
			}
			if sec.account != "" {
				prev.account = sec.account
			}
			if sec.username != "" {
				prev.username = sec.username
			}
			if sec.zone != "" {
				prev.zone = sec.zone
			}
			if sec.conn != "" {
				prev.conn = sec.conn
			}
			if sec.sshUser != "" {
				prev.sshUser = sec.sshUser
			}
			if sec.root != "" {
				prev.root = sec.root
			}
			continue
		}
		sections = append(sections, sec)
		byNameLast[sec.name] = sec
	}

	nameCounts := make(map[string]int, len(sections))
	type parsedEntry struct {
		sectionName string
		profile     config.RemoteHostProfile
	}
	var parsed []parsedEntry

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
		// Route username= containing '@' as a Google account email; bare POSIX
		// usernames without '@' map to IAP.SSHUser instead of polluting IAP.Account.
		account := sec.account
		sshUser := sec.sshUser
		if sec.username != "" {
			if strings.Contains(sec.username, "@") {
				if account == "" {
					account = sec.username
				}
			} else if sshUser == "" {
				sshUser = sec.username
			}
		}
		iapCfg := &config.GCPIAPConfig{
			Project:  sec.project,
			Zone:     sec.zone,
			Instance: sec.name,
			Account:  account,
			SSHUser:  sshUser,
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
		nameCounts[sec.name]++
		parsed = append(parsed, parsedEntry{
			sectionName: sec.name,
			profile:     prof,
		})
	}

	for _, item := range parsed {
		id := item.sectionName
		if nameCounts[item.sectionName] > 1 {
			id = deriveIAPHostID(item.profile.IAP.Account, item.profile.IAP.Project, item.profile.IAP.Instance)
		}
		out.Entries = append(out.Entries, ComputeINIEntry{
			ID:      id,
			Profile: item.profile,
		})
	}
	return out, nil
}
