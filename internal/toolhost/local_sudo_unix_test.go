//go:build !windows

package toolhost

import (
	"errors"
	"strings"
	"testing"
)

func TestFormatLocalSudoError(t *testing.T) {
	t.Parallel()

	baseErr := errors.New("eof")
	cases := []struct {
		name     string
		stderr   string
		wantHint bool
	}{
		{name: "password required", stderr: "sudo: a password is required", wantHint: true},
		{name: "not allowed", stderr: "Sorry, user alice is not allowed to execute '/usr/local/bin/sagittarius proxy --root /srv' as appuser", wantHint: true},
		{name: "generic stderr", stderr: "unknown user: nobody99", wantHint: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := formatLocalSudoError(baseErr, "appuser", "/usr/local/bin/sagittarius", tc.stderr)
			if !errors.Is(err, baseErr) {
				t.Fatalf("formatted error did not wrap baseErr: %v", err)
			}
			msg := err.Error()
			hasHint := strings.Contains(msg, "NOPASSWD") && strings.Contains(msg, "ALL=(appuser)")
			if tc.wantHint && !hasHint {
				t.Fatalf("formatLocalSudoError = %q, want NOPASSWD sudoers hint", msg)
			}
			if !tc.wantHint && strings.Contains(msg, "NOPASSWD") {
				t.Fatalf("formatLocalSudoError = %q, unexpected NOPASSWD hint", msg)
			}
		})
	}
}
