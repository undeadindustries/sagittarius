package daemon

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/remote"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

func TestHandleRemoteSaveCreateOnly(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")

	srv, err := NewServer(ServerOptions{SkipLoginShellEnv: true})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer func() { _ = srv.Close() }()

	callSave := func(p protocol.RemoteSaveParams) (any, error) {
		raw, mErr := json.Marshal(p)
		if mErr != nil {
			t.Fatalf("marshal params: %v", mErr)
		}
		return srv.handleRemoteSave(context.Background(), raw)
	}

	// Seed an existing host with custom ProxyPath, Port, and Label.
	if _, err := callSave(protocol.RemoteSaveParams{
		ID:           "spark1",
		SSH:          "rob@spark1",
		Port:         2222,
		Label:        "DGX Spark",
		DefaultRoot:  "/home/rob/src",
		ProxyPath:    "/opt/bin/sagittarius",
		Provisioning: config.ProvisioningAuto,
		CreateOnly:   true,
	}); err != nil {
		t.Fatalf("initial createOnly save failed: %v", err)
	}

	tests := []struct {
		name    string
		params  protocol.RemoteSaveParams
		wantErr bool
	}{
		{
			name: "createOnly rejects existing explicit ID",
			params: protocol.RemoteSaveParams{
				ID:         "spark1",
				SSH:        "rob@spark1",
				CreateOnly: true,
			},
			wantErr: true,
		},
		{
			name: "createOnly rejects existing derived ID",
			params: protocol.RemoteSaveParams{
				SSH:        "spark1",
				CreateOnly: true,
			},
			wantErr: true,
		},
		{
			name: "createOnly allows distinct new ID",
			params: protocol.RemoteSaveParams{
				ID:         "spark2",
				SSH:        "rob@spark2",
				CreateOnly: true,
			},
			wantErr: false,
		},
		{
			name: "upsert without createOnly updates existing host",
			params: protocol.RemoteSaveParams{
				ID:           "spark1",
				SSH:          "rob@spark1",
				Port:         2222,
				Label:        "DGX Spark Updated",
				DefaultRoot:  "/home/rob/src",
				ProxyPath:    "/opt/bin/sagittarius",
				Provisioning: config.ProvisioningAuto,
			},
			wantErr: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := callSave(tc.params)
			if tc.wantErr && err == nil {
				t.Fatalf("expected error, got nil")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}

	// Verify spark1 retained its ProxyPath and Port (not clobbered by rejected calls).
	snap, _ := srv.storeReg.Global().Snapshot()
	hosts, _ := snap.RemoteHosts()
	got := hosts["spark1"]
	if got.ProxyPath != "/opt/bin/sagittarius" || got.Port != 2222 || got.Label != "DGX Spark Updated" {
		t.Fatalf("spark1 profile corrupted: %+v", got)
	}

	// Verify gcp-iap save derives account+project+instance ID, accepts ~/repo defaultRoot,
	// and preserves distinct IDs for distinct accounts/projects targeting the same VM name.
	iapResAny, err := callSave(protocol.RemoteSaveParams{
		Transport:   config.TransportGCPIAP,
		DefaultRoot: "~/repo/",
		IAP: &protocol.GCPIAPConfig{
			Project:  "example-proj-123",
			Zone:     "us-central1-a",
			Instance: "worker-vm-01",
			Account:  "alice@example.com",
		},
		CreateOnly: true,
	})
	if err != nil {
		t.Fatalf("save gcp-iap failed: %v", err)
	}
	iapItem := iapResAny.(protocol.RemoteHostItem)
	wantDerivedID := remote.DeriveIAPHostID("alice@example.com", "example-proj-123", "worker-vm-01")
	if iapItem.ID != wantDerivedID || iapItem.Transport != config.TransportGCPIAP || iapItem.IAP == nil || iapItem.IAP.Project != "example-proj-123" || iapItem.DefaultRoot != "~/repo" {
		t.Fatalf("unexpected saved IAP item: %+v (want id=%q defaultRoot=~/repo)", iapItem, wantDerivedID)
	}

	// Second account targeting the same VM name gets its own derived ID without collision.
	iapBobAny, err := callSave(protocol.RemoteSaveParams{
		Transport:   config.TransportGCPIAP,
		DefaultRoot: "~",
		IAP: &protocol.GCPIAPConfig{
			Project:  "example-proj-123",
			Zone:     "us-central1-a",
			Instance: "worker-vm-01",
			Account:  "bob@example.com",
		},
		CreateOnly: true,
	})
	if err != nil {
		t.Fatalf("save second account gcp-iap failed: %v", err)
	}
	iapBob := iapBobAny.(protocol.RemoteHostItem)
	if iapBob.ID == iapItem.ID || iapBob.DefaultRoot != "~" {
		t.Fatalf("second account IAP item collided or bad defaultRoot: %+v vs %+v", iapBob, iapItem)
	}

	// Invalid defaultRoot values are still rejected cleanly.
	for _, badRoot := range []string{"relative/path", "~/../escape"} {
		if _, err := callSave(protocol.RemoteSaveParams{
			ID:          "bad-root-host",
			SSH:         "rob@spark1",
			DefaultRoot: badRoot,
		}); err == nil {
			t.Fatalf("expected error for invalid defaultRoot %q", badRoot)
		}
	}

	// Seed an explicit worker-vm-01 profile so duplicate ID without Overwrite in
	// importComputeIni skips worker-vm-01 and imports worker-vm-02.
	if _, err := callSave(protocol.RemoteSaveParams{
		ID:        "worker-vm-01",
		Transport: config.TransportGCPIAP,
		IAP: &protocol.GCPIAPConfig{
			Project:  "example-proj-123",
			Zone:     "us-central1-a",
			Instance: "worker-vm-01",
			Account:  "alice@example.com",
		},
		CreateOnly: true,
	}); err != nil {
		t.Fatalf("seed explicit worker-vm-01: %v", err)
	}

	// Duplicate ID without Overwrite in importComputeIni skips worker-vm-01 and imports worker-vm-02.
	iniRaw, _ := json.Marshal(protocol.RemoteImportComputeINIParams{
		Content: "[worker-vm-01]\nproject=other-proj\nusername=alice@example.com\nconnection=iap\n\n[worker-vm-02]\nproject=example-proj-456\nusername=bob@example.com\nzone=us-west1-b\nconnection=iap\n",
	})
	impAny, err := srv.handleRemoteImportComputeINI(context.Background(), iniRaw)
	if err != nil {
		t.Fatalf("handleRemoteImportComputeINI failed: %v", err)
	}
	impRes := impAny.(protocol.RemoteImportComputeINIResult)
	if len(impRes.Imported) != 1 || impRes.Imported[0].ID != "worker-vm-02" {
		t.Fatalf("Imported = %+v, want [worker-vm-02]", impRes.Imported)
	}
	if len(impRes.Skipped) != 1 || impRes.Skipped[0] != "worker-vm-01" {
		t.Fatalf("Skipped = %+v, want [worker-vm-01]", impRes.Skipped)
	}

	// Oversized INI rejected cleanly.
	hugeRaw, _ := json.Marshal(protocol.RemoteImportComputeINIParams{
		Content: strings.Repeat("a", protocol.MaxComputeINIBytes+1),
	})
	if _, err := srv.handleRemoteImportComputeINI(context.Background(), hugeRaw); err == nil {
		t.Fatal("expected error for oversized compute.ini")
	}
}

func TestIsGCPInstanceConfiguredDistinguishesAccountAndCredentialsFile(t *testing.T) {
	hosts := map[string]config.RemoteHostProfile{
		"vm-alice": {
			Transport: config.TransportGCPIAP,
			IAP: &config.GCPIAPConfig{
				Project:         "demo-proj",
				Zone:            "us-central1-a",
				Instance:        "vm-1",
				Account:         "alice@example.com",
				CredentialsFile: "/keys/alice.json",
			},
		},
	}
	inst := remote.DiscoveredGCEInstance{
		Project: "demo-proj",
		Zone:    "us-central1-a",
		Name:    "vm-1",
	}

	tests := []struct {
		name      string
		account   string
		credsFile string
		want      bool
	}{
		{name: "exact account and creds match", account: "Alice@Example.com", credsFile: "/keys/alice.json", want: true},
		{name: "different account does not match", account: "bob@example.com", credsFile: "/keys/alice.json", want: false},
		{name: "empty account does not match", account: "", credsFile: "/keys/alice.json", want: false},
		{name: "different credsFile does not match", account: "alice@example.com", credsFile: "/keys/other.json", want: false},
		{name: "empty credsFile does not match", account: "alice@example.com", credsFile: "", want: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := isGCPInstanceConfigured(hosts, inst, tc.account, tc.credsFile)
			if got != tc.want {
				t.Fatalf("isGCPInstanceConfigured(%q, %q) = %v, want %v", tc.account, tc.credsFile, got, tc.want)
			}
		})
	}
}
