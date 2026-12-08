package daemon

import (
	"context"
	"encoding/json"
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
}
