package main

import (
	"testing"
	"time"
)

func TestDaemonIdleExitFromEnv(t *testing.T) {
	tests := []struct {
		name    string
		value   string
		want    time.Duration
		wantErr bool
	}{
		{name: "unset means never", value: "", want: 0},
		{name: "whitespace means never", value: "  ", want: 0},
		{name: "minutes", value: "30m", want: 30 * time.Minute},
		{name: "explicit zero", value: "0s", want: 0},
		{name: "malformed is an error", value: "30", wantErr: true},
		{name: "negative is an error", value: "-1m", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(daemonIdleExitEnv, tt.value)
			got, err := daemonIdleExitFromEnv()
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if got != tt.want {
				t.Fatalf("got %v, want %v", got, tt.want)
			}
		})
	}
}
