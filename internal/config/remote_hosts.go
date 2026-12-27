package config

import (
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
)

const (
	// TransportSSH connects via OpenSSH (`ssh` / ControlMaster).
	TransportSSH = "ssh"
	// TransportGCPIAP connects natively in-process via Google Cloud IAP TCP
	// forwarding (WebSocket relay) and in-process SSH.
	TransportGCPIAP = "gcp-iap"
	// ProvisioningAsk prompts before installing or upgrading sagittarius on a remote host.
	ProvisioningAsk = "ask"
	// ProvisioningNever disables remote binary installation for a host profile.
	ProvisioningNever = "never"
	// ProvisioningAuto installs or updates sagittarius on a remote host without
	// asking whenever it is missing or does not match the client, the way
	// editor remote servers keep themselves in sync.
	ProvisioningAuto = "auto"

	// CurrentBrainRemoteConsentVersion is bumped if the security boundary of
	// brain-remote execution changes, requiring fresh user consent.
	CurrentBrainRemoteConsentVersion = 1
)

// BrainRemoteConfig records per-host opt-in and explicit user consent for
// attaching directly to the remote host's daemon (using only the remote host's
// own credentials).
type BrainRemoteConfig struct {
	Enabled        bool   `json:"enabled,omitempty"`
	ConsentedAt    string `json:"consentedAt,omitempty"`
	ConsentVersion int    `json:"consentVersion,omitempty"`
}

// HasValidConsent reports whether c enables brain-remote mode and carries a
// consent record for CurrentBrainRemoteConsentVersion.
func (c BrainRemoteConfig) HasValidConsent() bool {
	return c.Enabled && strings.TrimSpace(c.ConsentedAt) != "" && c.ConsentVersion >= CurrentBrainRemoteConsentVersion
}

// GCPIAPConfig configures a native Google Cloud Identity-Aware Proxy (IAP) TCP
// forwarding SSH tunnel to a Compute Engine VM without shelling out to gcloud.
type GCPIAPConfig struct {
	Project         string `json:"project"`
	Zone            string `json:"zone,omitempty"`
	Instance        string `json:"instance"`
	Account         string `json:"account,omitempty"`
	SSHUser         string `json:"sshUser,omitempty"`
	NIC             string `json:"nic,omitempty"`
	CredentialsFile string `json:"credentialsFile,omitempty"`
}

var (
	gcpProjectRe  = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$|^[A-Za-z0-9._:-]+$`)
	gcpZoneRe     = regexp.MustCompile(`^[a-z0-9-]+$`)
	gcpInstanceRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)
	gcpNICRe      = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)
)

// ValidateGCPIAPConfig checks that cfg identifies a valid GCP Compute Engine
// instance without path traversal, whitespace, control characters, or URL
// query injection.
func ValidateGCPIAPConfig(cfg *GCPIAPConfig) error {
	if cfg == nil {
		return fmt.Errorf("gcp-iap configuration is required")
	}
	project := strings.TrimSpace(cfg.Project)
	if project == "" || strings.Contains(project, "..") || strings.ContainsAny(project, " \t\r\n/?#&") || !gcpProjectRe.MatchString(project) {
		return fmt.Errorf("invalid gcp-iap project %q", cfg.Project)
	}
	instance := strings.TrimSpace(cfg.Instance)
	if instance == "" || len(instance) > 63 || !gcpInstanceRe.MatchString(instance) {
		return fmt.Errorf("invalid gcp-iap instance %q", cfg.Instance)
	}
	if zone := strings.TrimSpace(cfg.Zone); zone != "" {
		if strings.Contains(zone, "..") || !gcpZoneRe.MatchString(zone) {
			return fmt.Errorf("invalid gcp-iap zone %q", cfg.Zone)
		}
	}
	if nic := strings.TrimSpace(cfg.NIC); nic != "" {
		if !gcpNICRe.MatchString(nic) {
			return fmt.Errorf("invalid gcp-iap nic %q", cfg.NIC)
		}
	}
	if acc := strings.TrimSpace(cfg.Account); acc != "" {
		if strings.HasPrefix(acc, "-") || strings.ContainsAny(acc, " \t\r\n\x00/?#") || !strings.Contains(acc, "@") {
			return fmt.Errorf("invalid gcp-iap account %q", cfg.Account)
		}
	}
	if user := strings.TrimSpace(cfg.SSHUser); user != "" {
		if strings.ContainsAny(user, " \t\r\n\x00:") || strings.HasPrefix(user, "-") {
			return fmt.Errorf("invalid gcp-iap sshUser %q", cfg.SSHUser)
		}
	}
	if credsFile := strings.TrimSpace(cfg.CredentialsFile); credsFile != "" {
		if strings.ContainsRune(credsFile, 0) {
			return fmt.Errorf("invalid gcp-iap credentialsFile")
		}
	}
	return nil
}

// RemoteHostProfile configures a remote host in global settings.json under
// top-level "remoteHosts". Secrets are never stored here; SSH authentication is
// delegated to ssh/ssh-agent and GCP IAP authentication uses OAuth2/ADC/Keychain.
type RemoteHostProfile struct {
	// Transport is "ssh" (default) or "gcp-iap".
	Transport string `json:"transport,omitempty"`
	// SSH is the ssh destination ("[user@]host" or ~/.ssh/config Host alias)
	// when Transport is "ssh".
	SSH string `json:"ssh,omitempty"`
	// IAP configures native Google Cloud IAP tunneling when Transport is "gcp-iap".
	IAP *GCPIAPConfig `json:"iap,omitempty"`
	// Port optionally overrides the SSH port when > 0.
	Port int `json:"port,omitempty"`
	// Label is an optional human-friendly display name in the UI.
	Label string `json:"label,omitempty"`
	// DefaultRoot is an optional default remote workspace path.
	DefaultRoot string `json:"defaultRoot,omitempty"`
	// ProxyPath overrides the remote sagittarius binary path (default
	// ~/.sagittarius/bin/sagittarius) or points dev builds at a local
	// cross-compiled binary when prefixed with "local:".
	ProxyPath string `json:"proxyPath,omitempty"`
	// Provisioning is "ask" (default), "auto", or "never".
	Provisioning string `json:"provisioning,omitempty"`
	// ControlMaster controls managed OpenSSH connection multiplexing (nil = true).
	ControlMaster *bool `json:"controlMaster,omitempty"`
	// BrainRemote holds opt-in state and consent metadata for remote-daemon mode.
	BrainRemote BrainRemoteConfig `json:"brainRemote,omitzero"`
	// Settings holds optional per-host settings overrides layered between
	// client global settings and remote project .sagittarius/settings.json.
	Settings json.RawMessage `json:"settings,omitempty"`
}

// EffectiveTransport returns "gcp-iap" when configured, otherwise "ssh".
func (p RemoteHostProfile) EffectiveTransport() string {
	if strings.EqualFold(strings.TrimSpace(p.Transport), TransportGCPIAP) || (strings.TrimSpace(p.Transport) == "" && p.IAP != nil && strings.TrimSpace(p.SSH) == "") {
		return TransportGCPIAP
	}
	return TransportSSH
}

// IsGCPIAP reports whether p connects via native Google Cloud IAP.
func (p RemoteHostProfile) IsGCPIAP() bool {
	return p.EffectiveTransport() == TransportGCPIAP
}

// NormalizeRemoteDefaultRoot validates and cleans an optional remote workspace
// defaultRoot path. Empty values are allowed; non-empty values must be an
// absolute POSIX path ("/...") or home-relative ("~" or "~/...") without NUL,
// newline, or above-home traversal segments.
func NormalizeRemoteDefaultRoot(raw string) (string, error) {
	if strings.ContainsAny(raw, "\x00\r\n") {
		return "", fmt.Errorf("defaultRoot contains invalid control characters")
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if trimmed == "~" {
		return "~", nil
	}
	if after, ok := strings.CutPrefix(trimmed, "~/"); ok {
		rel := path.Clean(after)
		if rel == "." || rel == "" {
			return "~", nil
		}
		if rel == ".." || strings.HasPrefix(rel, "../") {
			return "", fmt.Errorf("defaultRoot %q must not traverse above ~", raw)
		}
		return "~/" + rel, nil
	}
	if !path.IsAbs(trimmed) {
		return "", fmt.Errorf("defaultRoot %q must be an absolute POSIX path or start with ~/", raw)
	}
	return path.Clean(trimmed), nil
}

// TargetSummary returns a concise human-readable connection target for logs and
// error messages without exposing credentials.
func (p RemoteHostProfile) TargetSummary() string {
	if p.IsGCPIAP() && p.IAP != nil {
		zone := strings.TrimSpace(p.IAP.Zone)
		if zone == "" {
			zone = "auto"
		}
		if acct := strings.TrimSpace(p.IAP.Account); acct != "" {
			return fmt.Sprintf("iap://%s@%s/%s/%s", acct, strings.TrimSpace(p.IAP.Project), zone, strings.TrimSpace(p.IAP.Instance))
		}
		return fmt.Sprintf("iap://%s/%s/%s", strings.TrimSpace(p.IAP.Project), zone, strings.TrimSpace(p.IAP.Instance))
	}
	return strings.TrimSpace(p.SSH)
}

// EffectiveProvisioning returns "never" or "auto" when configured, otherwise
// "ask" (unknown values fail safe to asking).
func (p RemoteHostProfile) EffectiveProvisioning() string {
	switch {
	case strings.EqualFold(strings.TrimSpace(p.Provisioning), ProvisioningNever):
		return ProvisioningNever
	case strings.EqualFold(strings.TrimSpace(p.Provisioning), ProvisioningAuto):
		return ProvisioningAuto
	}
	return ProvisioningAsk
}

// RemoteHosts decodes top-level "remoteHosts" from s.
func (s *Settings) RemoteHosts() (map[string]RemoteHostProfile, error) {
	if s == nil || s.Raw == nil {
		return nil, nil
	}
	raw, ok := s.Raw["remoteHosts"]
	if !ok || len(raw) == 0 {
		return nil, nil
	}
	var hosts map[string]RemoteHostProfile
	if err := json.Unmarshal(raw, &hosts); err != nil {
		return nil, fmt.Errorf("decode remoteHosts: %w", err)
	}
	return hosts, nil
}

// SetRemoteHost inserts or updates a host profile under top-level "remoteHosts".
func (s *Settings) SetRemoteHost(id string, profile RemoteHostProfile) error {
	if s == nil {
		return fmt.Errorf("set remote host: nil settings")
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return fmt.Errorf("remote host id must not be empty")
	}
	if strings.ContainsAny(id, " \t\n/\\") || strings.Contains(id, "..") {
		return fmt.Errorf("remote host id %q contains invalid characters", id)
	}
	switch {
	case profile.Transport == "" || strings.EqualFold(strings.TrimSpace(profile.Transport), TransportSSH):
		if profile.IAP != nil && strings.TrimSpace(profile.SSH) == "" && strings.TrimSpace(profile.Transport) == "" {
			profile.Transport = TransportGCPIAP
		} else {
			profile.Transport = TransportSSH
		}
	case strings.EqualFold(strings.TrimSpace(profile.Transport), TransportGCPIAP):
		profile.Transport = TransportGCPIAP
	default:
		return fmt.Errorf("remote host %q transport must be %q or %q", id, TransportSSH, TransportGCPIAP)
	}
	if profile.Transport == TransportGCPIAP {
		if profile.IAP == nil {
			return fmt.Errorf("remote host %q with transport %q requires iap config", id, TransportGCPIAP)
		}
		cleaned := *profile.IAP
		cleaned.Project = strings.TrimSpace(cleaned.Project)
		cleaned.Zone = strings.TrimSpace(cleaned.Zone)
		cleaned.Instance = strings.TrimSpace(cleaned.Instance)
		cleaned.Account = strings.TrimSpace(cleaned.Account)
		cleaned.SSHUser = strings.TrimSpace(cleaned.SSHUser)
		cleaned.NIC = strings.TrimSpace(cleaned.NIC)
		cleaned.CredentialsFile = strings.TrimSpace(cleaned.CredentialsFile)
		if err := ValidateGCPIAPConfig(&cleaned); err != nil {
			return fmt.Errorf("remote host %q: %w", id, err)
		}
		profile.IAP = &cleaned
		profile.SSH = ""
	} else {
		profile.SSH = strings.TrimSpace(profile.SSH)
		if profile.SSH == "" {
			return fmt.Errorf("remote host %q requires an ssh destination", id)
		}
		profile.IAP = nil
		if profile.Transport == TransportSSH {
			profile.Transport = ""
		}
	}
	if prov := strings.TrimSpace(profile.Provisioning); prov != "" &&
		!strings.EqualFold(prov, ProvisioningAsk) && !strings.EqualFold(prov, ProvisioningNever) &&
		!strings.EqualFold(prov, ProvisioningAuto) {
		return fmt.Errorf("remote host %q provisioning must be %q, %q, or %q", id, ProvisioningAsk, ProvisioningAuto, ProvisioningNever)
	}
	cleanRoot, err := NormalizeRemoteDefaultRoot(profile.DefaultRoot)
	if err != nil {
		return fmt.Errorf("remote host %q: %w", id, err)
	}
	profile.DefaultRoot = cleanRoot
	hosts, err := s.RemoteHosts()
	if err != nil {
		return err
	}
	if hosts == nil {
		hosts = make(map[string]RemoteHostProfile)
	}
	hosts[id] = profile
	return s.writeRemoteHosts(hosts)
}

// RemoveRemoteHost deletes id from top-level "remoteHosts" (no-op if absent).
func (s *Settings) RemoveRemoteHost(id string) error {
	if s == nil {
		return fmt.Errorf("remove remote host: nil settings")
	}
	hosts, err := s.RemoteHosts()
	if err != nil {
		return err
	}
	if _, ok := hosts[id]; !ok {
		return nil
	}
	delete(hosts, id)
	return s.writeRemoteHosts(hosts)
}

func (s *Settings) writeRemoteHosts(hosts map[string]RemoteHostProfile) error {
	if s.Raw == nil {
		s.Raw = make(map[string]json.RawMessage)
	}
	if len(hosts) == 0 {
		delete(s.Raw, "remoteHosts")
		return nil
	}
	b, err := json.Marshal(hosts)
	if err != nil {
		return fmt.Errorf("encode remoteHosts: %w", err)
	}
	s.Raw["remoteHosts"] = b
	return nil
}

func hostProfileSettingsOverlay(global *Settings, hostID string) *Settings {
	if global == nil || strings.TrimSpace(hostID) == "" {
		return nil
	}
	hosts, err := global.RemoteHosts()
	if err != nil || len(hosts) == 0 {
		return nil
	}
	prof, ok := hosts[hostID]
	if !ok || len(prof.Settings) == 0 {
		return nil
	}
	cleaned, _, err := StripSecretsFromDocument(prof.Settings)
	if err != nil {
		return nil
	}
	decoded, err := decodeSettingsDocument(cleaned)
	if err != nil {
		return nil
	}
	return decoded
}

// enforceRemoteProjectMCPHostOnly ensures MCP servers declared in a remote
// project's .sagittarius/settings.json can never force runsOn: "client" to
// spawn a local process on the user's workstation.
func enforceRemoteProjectMCPHostOnly(proj *Settings) *Settings {
	if proj == nil || proj.Raw == nil {
		return proj
	}
	servers, err := proj.MCPServers()
	if err != nil || len(servers) == 0 {
		return proj
	}
	cp, err := cloneSettingsSnapshot(proj)
	if err != nil || cp == nil {
		return proj
	}
	changed := false
	for name, cfg := range servers {
		if !strings.EqualFold(strings.TrimSpace(cfg.RunsOn), "host") {
			cfg.RunsOn = "host"
			servers[name] = cfg
			changed = true
		}
	}
	if changed {
		_ = cp.writeMCPServers(servers)
	}
	return cp
}

// AuditDisallowedProjectSettings returns human-readable descriptions of any
// global-only fields (AD-174 connection fields, custom providers, or
// remoteHosts) present in a project-scoped settings document that were ignored.
func AuditDisallowedProjectSettings(proj *Settings) []string {
	if proj == nil {
		return nil
	}
	var findings []string
	if proj.Raw != nil {
		if raw, ok := proj.Raw["remoteHosts"]; ok && len(raw) > 0 && string(raw) != "null" {
			findings = append(findings, "remoteHosts")
		}
	}
	if p := proj.Providers; p != nil {
		if len(p.Custom) > 0 {
			findings = append(findings, "providers.custom")
		}
		checkInst := func(id string, inst *ProviderInstanceConfig) {
			if inst == nil {
				return
			}
			for _, pair := range []struct {
				name string
				val  string
			}{
				{"baseUrl", inst.BaseURL},
				{"wireFormat", string(inst.WireFormat)},
				{"workspaceId", inst.WorkspaceID},
				{"project", inst.Project},
				{"location", inst.Location},
				{"engine", inst.Engine},
				{"assistant", inst.Assistant},
				{"collection", inst.Collection},
				{"dataStores", inst.DataStores},
				{"credentialsFile", inst.CredentialsFile},
			} {
				if strings.TrimSpace(pair.val) != "" {
					findings = append(findings, fmt.Sprintf("providers.%s.%s", id, pair.name))
				}
			}
		}
		checkInst("gemini-apikey", p.GeminiAPIKey)
		checkInst("openai", p.OpenAI)
		checkInst("openai-responses", p.OpenAIResponses)
		extraKeys := make([]string, 0, len(p.Extra))
		for k := range p.Extra {
			extraKeys = append(extraKeys, k)
		}
		sort.Strings(extraKeys)
		for _, k := range extraKeys {
			var inst ProviderInstanceConfig
			if err := json.Unmarshal(p.Extra[k], &inst); err == nil {
				checkInst(k, &inst)
			}
		}
	}
	if proj.Sagittarius != nil && proj.Sagittarius.Chat != nil && proj.Sagittarius.Chat.GoogleChat != nil {
		gc := proj.Sagittarius.Chat.GoogleChat
		if gc.Enabled != nil {
			findings = append(findings, "sagittarius.chat.googleChat.enabled")
		}
		if strings.TrimSpace(gc.SpaceID) != "" {
			findings = append(findings, "sagittarius.chat.googleChat.spaceId")
		}
		if len(gc.AuthorizedUsers) > 0 {
			findings = append(findings, "sagittarius.chat.googleChat.authorizedUsers")
		}
		if strings.TrimSpace(gc.ProjectID) != "" {
			findings = append(findings, "sagittarius.chat.googleChat.projectId")
		}
		if strings.TrimSpace(gc.SubscriptionID) != "" {
			findings = append(findings, "sagittarius.chat.googleChat.subscriptionId")
		}
		if strings.TrimSpace(gc.CredentialsFile) != "" {
			findings = append(findings, "sagittarius.chat.googleChat.credentialsFile")
		}
	}
	return findings
}
