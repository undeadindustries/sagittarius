package main

import (
	"testing"

	"github.com/wailsapp/wails/v3/pkg/application"
)

func TestParseLinuxGPUPolicy(t *testing.T) {
	t.Parallel()

	tests := []struct {
		raw     string
		want    application.WebviewGpuPolicy
		wantOK  bool
		wantErr bool
	}{
		{raw: "", want: application.WebviewGpuPolicyAlways},
		{raw: "never", want: application.WebviewGpuPolicyNever, wantOK: true},
		{raw: " Software ", want: application.WebviewGpuPolicyNever, wantOK: true},
		{raw: "ondemand", want: application.WebviewGpuPolicyOnDemand, wantOK: true},
		{raw: "ALWAYS", want: application.WebviewGpuPolicyAlways, wantOK: true},
		{raw: "maybe", want: application.WebviewGpuPolicyAlways, wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.raw, func(t *testing.T) {
			t.Parallel()
			got, ok, err := parseLinuxGPUPolicy(tc.raw)
			if (err != nil) != tc.wantErr || ok != tc.wantOK || got != tc.want {
				t.Fatalf("parse(%q) = %v,%v,%v; want %v,%v,err=%v", tc.raw, got, ok, err, tc.want, tc.wantOK, tc.wantErr)
			}
		})
	}
}

func TestTrayColorIconRenders(t *testing.T) {
	t.Parallel()
	if len(trayColorIcon()) == 0 {
		t.Fatal("trayColorIcon returned no bytes")
	}
}
