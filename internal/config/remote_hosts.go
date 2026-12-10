package config

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

const (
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

// RemoteHostProfile configures an SSH remote host in global settings.json under
// top-level "remoteHosts". Secrets are never stored here; authentication is
// delegated to the system ssh client and ssh-agent.
type RemoteHostProfile struct {
	// SSH is the ssh destination ("[user@]host" or ~/.ssh/config Host alias).
	SSH string `json:"ssh"`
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
	BrainRemote BrainRemoteConfig `json:"brainRemote,omitempty"`
	// Settings holds optional per-host settings overrides layered between
	// client global settings and remote project .sagittarius/settings.json.
	Settings json.RawMessage `json:"settings,omitempty"`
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
	profile.SSH = strings.TrimSpace(profile.SSH)
	if profile.SSH == "" {
		return fmt.Errorf("remote host %q requires an ssh destination", id)
	}
	if prov := strings.TrimSpace(profile.Provisioning); prov != "" &&
		!strings.EqualFold(prov, ProvisioningAsk) && !strings.EqualFold(prov, ProvisioningNever) &&
		!strings.EqualFold(prov, ProvisioningAuto) {
		return fmt.Errorf("remote host %q provisioning must be %q, %q, or %q", id, ProvisioningAsk, ProvisioningAuto, ProvisioningNever)
	}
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
	return findings
}
