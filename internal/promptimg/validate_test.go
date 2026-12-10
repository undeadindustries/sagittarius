package promptimg_test

import (
	"testing"

	"github.com/undeadindustries/sagittarius/internal/promptimg"
)

func TestValidateCap(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		mime    string
		size    int
		cap     int
		wantErr bool
	}{
		{name: "png ok", mime: "image/png", size: 128, cap: 1024},
		{name: "jpg alias ok", mime: "IMAGE/JPG", size: 128, cap: 1024},
		{name: "webp ok", mime: "image/webp", size: 128, cap: 1024},
		{name: "gif ok", mime: "image/gif", size: 128, cap: 1024},
		{name: "svg rejected", mime: "image/svg+xml", size: 128, cap: 1024, wantErr: true},
		{name: "empty rejected", mime: "image/png", size: 0, cap: 1024, wantErr: true},
		{name: "over cap rejected", mime: "image/png", size: 2048, cap: 1024, wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := promptimg.ValidateCap(tc.mime, tc.size, tc.cap)
			if tc.wantErr && err == nil {
				t.Fatalf("ValidateCap(%q, %d, %d) succeeded, want error", tc.mime, tc.size, tc.cap)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("ValidateCap(%q, %d, %d) unexpected error: %v", tc.mime, tc.size, tc.cap, err)
			}
		})
	}
}

func TestValidateInline(t *testing.T) {
	t.Parallel()

	if !promptimg.AllowedInlineMIME("application/pdf") {
		t.Fatal("AllowedInlineMIME(application/pdf) = false, want true")
	}
	if promptimg.Allowed("application/pdf") {
		t.Fatal("Allowed(application/pdf) = true, want false for image-only guard")
	}
	if err := promptimg.ValidateInline("APPLICATION/PDF", 1024); err != nil {
		t.Fatalf("ValidateInline(PDF) unexpected error: %v", err)
	}
	if err := promptimg.ValidateInline("application/pdf", promptimg.DefaultMaxBytes+1); err == nil {
		t.Fatal("ValidateInline(oversize PDF) succeeded, want error")
	}
	if err := promptimg.ValidateInline("application/zip", 64); err == nil {
		t.Fatal("ValidateInline(zip) succeeded, want error")
	}
}
