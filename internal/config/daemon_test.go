package config

import (
	"encoding/json"
	"testing"
)

func TestValidateDaemonTCPListen(t *testing.T) {
	cases := []struct {
		name     string
		in       string
		wantHost string
		wantPort string
		wantWarn bool
		wantErr  bool
	}{
		{name: "loopback v4", in: "127.0.0.1:7464", wantHost: "127.0.0.1", wantPort: "7464"},
		{name: "loopback ephemeral", in: "127.0.0.1:0", wantHost: "127.0.0.1", wantPort: "0"},
		{name: "loopback v6", in: "[::1]:7464", wantHost: "::1", wantPort: "7464"},
		{name: "tailscale ip", in: "100.64.0.42:7464", wantHost: "100.64.0.42", wantPort: "7464"},
		{name: "explicit all v4 warns", in: "0.0.0.0:7464", wantHost: "0.0.0.0", wantPort: "7464", wantWarn: true},
		{name: "explicit all v6 warns", in: "[::]:7464", wantHost: "::", wantPort: "7464", wantWarn: true},
		{name: "empty rejected", in: "", wantErr: true},
		{name: "implicit wildcard rejected", in: ":7464", wantErr: true},
		{name: "missing port rejected", in: "127.0.0.1", wantErr: true},
		{name: "bad port rejected", in: "127.0.0.1:99999", wantErr: true},
		{name: "whitespace rejected", in: "127.0.0.1 :7464", wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			host, port, warn, err := ValidateDaemonTCPListen(tc.in)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error for %q, got host=%q port=%q", tc.in, host, port)
				}
				return
			}
			if err != nil {
				t.Fatalf("ValidateDaemonTCPListen(%q): %v", tc.in, err)
			}
			if host != tc.wantHost || port != tc.wantPort || warn != tc.wantWarn {
				t.Fatalf("got (%q, %q, warn=%v), want (%q, %q, warn=%v)", host, port, warn, tc.wantHost, tc.wantPort, tc.wantWarn)
			}
		})
	}
}

func TestGlobalDaemonTCP_IgnoresProjectSettings(t *testing.T) {
	global := &Settings{}
	project := &Settings{
		Raw: map[string]json.RawMessage{
			"daemon": json.RawMessage(`{"tcp":{"enabled":true,"listen":"0.0.0.0:7464"}}`),
		},
	}
	docs := &Documents{
		Global:  global,
		Project: project,
		merged:  mergeSettings(global, project),
	}

	// GlobalDaemonTCP must read global only.
	got, err := GlobalDaemonTCP(docs)
	if err != nil {
		t.Fatalf("GlobalDaemonTCP: %v", err)
	}
	if got != nil && got.Enabled {
		t.Fatalf("expected project daemon.tcp to be ignored, got %+v", got)
	}

	// Defense in depth: merged settings must also strip project daemon section.
	mergedTCP, err := ParseDaemonTCP(docs.Merged())
	if err != nil {
		t.Fatalf("ParseDaemonTCP(merged): %v", err)
	}
	if mergedTCP != nil && mergedTCP.Enabled {
		t.Fatalf("expected merged settings to ignore project daemon.tcp, got %+v", mergedTCP)
	}

	// Setting daemon.tcp on global works and is returned by GlobalDaemonTCP.
	if err := global.SetDaemonTCPListen("127.0.0.1:7464"); err != nil {
		t.Fatalf("SetDaemonTCPListen: %v", err)
	}
	if err := global.SetDaemonTCPEnabled(true); err != nil {
		t.Fatalf("SetDaemonTCPEnabled: %v", err)
	}
	got, err = GlobalDaemonTCP(docs)
	if err != nil {
		t.Fatalf("GlobalDaemonTCP after global set: %v", err)
	}
	if got == nil || !got.Enabled || got.Listen != "127.0.0.1:7464" {
		t.Fatalf("unexpected global daemon.tcp: %+v", got)
	}
}

func TestParseDaemonTCP_RejectsInvalidEnabledListen(t *testing.T) {
	s := &Settings{
		Raw: map[string]json.RawMessage{
			"daemon": json.RawMessage(`{"tcp":{"enabled":true,"listen":":7464"}}`),
		},
	}
	if _, err := ParseDaemonTCP(s); err == nil {
		t.Fatal("expected implicit :7464 to be rejected when enabled")
	}
}
