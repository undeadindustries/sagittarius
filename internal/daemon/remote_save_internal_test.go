package daemon

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

func TestHandleRemoteSaveCreateOnly(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SAGITTARIUS_HOME", home)
	t.Setenv("SAGITTARIUS_FORCE_FILE_STORAGE", "true")

	srv, err := NewServer(ServerOptions{})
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

	// Verify gcp-iap save + validation + remote/list + remote/importComputeIni.
	iapResAny, err := callSave(protocol.RemoteSaveParams{
		Transport: config.TransportGCPIAP,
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
	if iapItem.ID != "worker-vm-01" || iapItem.Transport != config.TransportGCPIAP || iapItem.IAP == nil || iapItem.IAP.Project != "example-proj-123" {
		t.Fatalf("unexpected saved IAP item: %+v", iapItem)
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
