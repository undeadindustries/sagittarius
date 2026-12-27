package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
)

const (
	// DaemonTCPEnabledKey is the global-only dotted settings key enabling the
	// opt-in TCP + mTLS daemon listener (AD-204).
	DaemonTCPEnabledKey = "daemon.tcp.enabled"
	// DaemonTCPListenKey is the global-only dotted settings key naming the
	// explicit host:port bind address for the TCP + mTLS listener.
	DaemonTCPListenKey = "daemon.tcp.listen"
	// DefaultDaemonTCPPort is the documented default TCP port when configuring
	// an explicit bind address (e.g. 127.0.0.1:7464).
	DefaultDaemonTCPPort = 7464
)

// DaemonSettings holds daemon-wide configuration under the top-level "daemon"
// key in global settings.json. It is ignored in project settings files so a
// cloned repository can never open a network listener.
type DaemonSettings struct {
	TCP *DaemonTCPSettings `json:"tcp,omitempty"`
}

// DaemonTCPSettings configures the opt-in TCP + mutual TLS 1.3 daemon listener.
type DaemonTCPSettings struct {
	// Enabled activates the TCP + mTLS listener at daemon startup. Off by default.
	Enabled bool `json:"enabled,omitempty"`
	// Listen is the explicit host:port bind address (e.g. "100.64.0.1:7464").
	// Implicit all-interfaces binds (":7464") are rejected; explicit "0.0.0.0:port"
	// or "[::]:port" bind with a warning.
	Listen string `json:"listen,omitempty"`
	// ServerNames lists optional extra DNS names or IP addresses to ensure are
	// covered by the daemon's server certificate SANs.
	ServerNames []string `json:"serverNames,omitempty"`
}

// IsGlobalOnlySettingKey reports whether key may only be read from and written
// to global settings (~/.sagittarius/settings.json).
func IsGlobalOnlySettingKey(key string) bool {
	return key == BraveAPIKeySettingKey ||
		key == FilesHotExitKey ||
		key == EditorMinimapKey ||
		key == GlobalDirSettingKey ||
		key == "sagittarius.chat.googleChat.enabled" ||
		key == "sagittarius.chat.googleChat.spaceId" ||
		key == "sagittarius.chat.googleChat.authorizedUsers" ||
		key == "sagittarius.chat.googleChat.projectId" ||
		key == "sagittarius.chat.googleChat.subscriptionId" ||
		key == "sagittarius.chat.googleChat.credentialsFile" ||
		strings.HasPrefix(key, "paths.projectDirOverrides") ||
		strings.HasPrefix(key, "paths.runAsUserByWorkspace") ||
		strings.HasPrefix(key, "daemon.")
}

// ValidateDaemonTCPListen validates an explicit host:port bind address for the
// TCP + mTLS daemon listener. Empty addresses and implicit wildcard binds like
// ":7464" are rejected; explicit unspecified IPs ("0.0.0.0:port", "[::]:port")
// succeed with warnAllInterfaces=true so the daemon can surface a loud warning.
func ValidateDaemonTCPListen(raw string) (host, port string, warnAllInterfaces bool, err error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", "", false, errors.New("daemon.tcp.listen is required when TCP listener is enabled")
	}
	if strings.ContainsAny(trimmed, " \t\r\n") {
		return "", "", false, fmt.Errorf("daemon.tcp.listen %q must not contain whitespace", raw)
	}
	host, port, err = net.SplitHostPort(trimmed)
	if err != nil {
		return "", "", false, fmt.Errorf("invalid daemon.tcp.listen %q (expected host:port): %w", raw, err)
	}
	host = strings.TrimSpace(host)
	if host == "" {
		return "", "", false, fmt.Errorf("daemon.tcp.listen %q must specify an explicit bind host or IP; implicit ':port' is rejected", raw)
	}
	portNum, err := strconv.Atoi(port)
	if err != nil || portNum < 0 || portNum > 65535 {
		return "", "", false, fmt.Errorf("invalid port %q in daemon.tcp.listen %q", port, raw)
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsUnspecified() {
		warnAllInterfaces = true
	}
	return host, port, warnAllInterfaces, nil
}

// ParseDaemonTCP decodes and validates daemon.tcp from s. Returns nil, nil when
// unset. When enabled is true, Listen is validated strictly so misconfigurations
// fail closed.
func ParseDaemonTCP(s *Settings) (*DaemonTCPSettings, error) {
	if s == nil || len(s.Raw) == 0 {
		return nil, nil
	}
	rawDaemon, ok := s.Raw["daemon"]
	if !ok || len(rawDaemon) == 0 {
		return nil, nil
	}
	var ds DaemonSettings
	if err := json.Unmarshal(rawDaemon, &ds); err != nil {
		return nil, fmt.Errorf("decode daemon settings: %w", err)
	}
	if ds.TCP == nil {
		return nil, nil
	}
	out := &DaemonTCPSettings{
		Enabled: ds.TCP.Enabled,
		Listen:  strings.TrimSpace(ds.TCP.Listen),
	}
	for _, san := range ds.TCP.ServerNames {
		if t := strings.TrimSpace(san); t != "" {
			out.ServerNames = append(out.ServerNames, t)
		}
	}
	if out.Enabled {
		if _, _, _, err := ValidateDaemonTCPListen(out.Listen); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// GlobalDaemonTCP reads daemon.tcp strictly from the global document in docs,
// never from project settings or merged settings.
func GlobalDaemonTCP(docs *Documents) (*DaemonTCPSettings, error) {
	if docs == nil {
		return nil, nil
	}
	docs.mu.RLock()
	global := docs.Global
	docs.mu.RUnlock()
	return ParseDaemonTCP(global)
}

// GlobalDaemonTCPFromStore reads daemon.tcp strictly from the global settings
// store snapshot.
func GlobalDaemonTCPFromStore(gs *GlobalStore) (*DaemonTCPSettings, error) {
	if gs == nil {
		return nil, nil
	}
	snap, _ := gs.Snapshot()
	return ParseDaemonTCP(snap)
}

// SetDaemonTCPEnabled writes daemon.tcp.enabled into s.Raw["daemon"].
func (s *Settings) SetDaemonTCPEnabled(enabled bool) error {
	return s.mutateDaemonTCPSection(func(tcp map[string]json.RawMessage) error {
		if !enabled {
			tcp["enabled"] = []byte("false")
			return nil
		}
		tcp["enabled"] = []byte("true")
		return nil
	})
}

// ClearDaemonTCPEnabled removes daemon.tcp.enabled so it reverts to false.
func (s *Settings) ClearDaemonTCPEnabled() error {
	return s.mutateDaemonTCPSection(func(tcp map[string]json.RawMessage) error {
		delete(tcp, "enabled")
		return nil
	})
}

// SetDaemonTCPListen validates and writes daemon.tcp.listen into s.Raw["daemon"].
// Passing an empty string clears the key.
func (s *Settings) SetDaemonTCPListen(listen string) error {
	trimmed := strings.TrimSpace(listen)
	if trimmed == "" {
		return s.ClearDaemonTCPListen()
	}
	if _, _, _, err := ValidateDaemonTCPListen(trimmed); err != nil {
		return err
	}
	encoded, err := json.Marshal(trimmed)
	if err != nil {
		return fmt.Errorf("encode daemon.tcp.listen: %w", err)
	}
	return s.mutateDaemonTCPSection(func(tcp map[string]json.RawMessage) error {
		tcp["listen"] = encoded
		return nil
	})
}

// ClearDaemonTCPListen removes daemon.tcp.listen from s.Raw["daemon"].
func (s *Settings) ClearDaemonTCPListen() error {
	return s.mutateDaemonTCPSection(func(tcp map[string]json.RawMessage) error {
		delete(tcp, "listen")
		return nil
	})
}

func (s *Settings) mutateDaemonTCPSection(fn func(tcp map[string]json.RawMessage) error) error {
	if s == nil {
		return errors.New("settings is nil")
	}
	if s.Raw == nil {
		s.Raw = make(map[string]json.RawMessage)
	}
	daemonObj := make(map[string]json.RawMessage)
	if raw, ok := s.Raw["daemon"]; ok && len(raw) > 0 {
		if err := json.Unmarshal(raw, &daemonObj); err != nil {
			return fmt.Errorf("parse daemon section: %w", err)
		}
	}
	tcpObj := make(map[string]json.RawMessage)
	if rawTCP, ok := daemonObj["tcp"]; ok && len(rawTCP) > 0 {
		if err := json.Unmarshal(rawTCP, &tcpObj); err != nil {
			return fmt.Errorf("parse daemon.tcp section: %w", err)
		}
	}
	if err := fn(tcpObj); err != nil {
		return err
	}
	if len(tcpObj) == 0 {
		delete(daemonObj, "tcp")
	} else {
		encodedTCP, err := json.Marshal(tcpObj)
		if err != nil {
			return fmt.Errorf("encode daemon.tcp section: %w", err)
		}
		daemonObj["tcp"] = encodedTCP
	}
	if len(daemonObj) == 0 {
		delete(s.Raw, "daemon")
		return nil
	}
	encodedDaemon, err := json.Marshal(daemonObj)
	if err != nil {
		return fmt.Errorf("encode daemon section: %w", err)
	}
	s.Raw["daemon"] = encodedDaemon
	return nil
}
