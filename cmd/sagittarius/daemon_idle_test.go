package main

import (
	"testing"
	"time"

	"github.com/undeadindustries/sagittarius/pkg/client"
)

func TestDaemonIdleExitFromEnv(t *testing.T) {
	tests := []struct {
		name         string
		value        string
		autoSpawned  string
		want         time.Duration
		wantExplicit bool
		wantErr      bool
	}{
		{name: "unset foreground means never", value: "", autoSpawned: "", want: 0, wantExplicit: false},
		{name: "whitespace foreground means never", value: "  ", autoSpawned: "", want: 0, wantExplicit: false},
		{name: "unset auto-spawned defaults to 3h", value: "", autoSpawned: "1", want: defaultAutoSpawnIdleExit, wantExplicit: false},
		{name: "auto-spawned disabled with 0", value: "0", autoSpawned: "1", want: 0, wantExplicit: true},
		{name: "auto-spawned disabled with off", value: "off", autoSpawned: "1", want: 0, wantExplicit: true},
		{name: "auto-spawned disabled with never", value: "never", autoSpawned: "1", want: 0, wantExplicit: true},
		{name: "explicit zero duration", value: "0s", autoSpawned: "1", want: 0, wantExplicit: true},
		{name: "minutes override", value: "30m", autoSpawned: "1", want: 30 * time.Minute, wantExplicit: true},
		{name: "malformed is an error", value: "30", autoSpawned: "", wantErr: true},
		{name: "negative is an error", value: "-1m", autoSpawned: "", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(daemonIdleExitEnv, tt.value)
			t.Setenv(client.DaemonAutoSpawnedEnv, tt.autoSpawned)
			got, explicit, err := daemonIdleExitFromEnv()
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if got != tt.want || explicit != tt.wantExplicit {
				t.Fatalf("got (%v, explicit=%v), want (%v, explicit=%v)", got, explicit, tt.want, tt.wantExplicit)
			}
		})
	}
}
