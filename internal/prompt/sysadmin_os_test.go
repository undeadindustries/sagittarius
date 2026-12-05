package prompt

import (
	"strings"
	"testing"
)

func TestSysadminScriptingFollowsHostShell(t *testing.T) {
	tests := []struct {
		name    string
		goos    string
		want    string
		notWant string
	}{
		{"linux keeps bash", "linux", "Your commands run as `bash -c`", "Your commands run in PowerShell"},
		{"darwin keeps bash", "darwin", "set -euo pipefail", "$LASTEXITCODE"},
		{"windows uses PowerShell", windowsOS, "Your commands run in PowerShell", "Your commands run as `bash -c`"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := Build(Options{Personality: PersonalitySysadmin, Variant: VariantFull, OS: tt.goos})
			if !strings.Contains(out, tt.want) {
				t.Fatalf("prompt for %s missing %q", tt.goos, tt.want)
			}
			if strings.Contains(out, tt.notWant) {
				t.Fatalf("prompt for %s unexpectedly contains %q", tt.goos, tt.notWant)
			}
		})
	}
}
