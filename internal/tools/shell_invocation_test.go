package tools

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"runtime"
	"slices"
	"strings"
	"testing"
	"unicode/utf16"
)

func decodePowerShellCommand(t *testing.T, encoded string) string {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatalf("decode base64: %v", err)
	}
	if len(raw)%2 != 0 {
		t.Fatalf("UTF-16LE payload has odd length %d", len(raw))
	}
	units := make([]uint16, len(raw)/2)
	for i := range units {
		units[i] = binary.LittleEndian.Uint16(raw[2*i:])
	}
	return string(utf16.Decode(units))
}

func TestEncodePowerShellCommandRoundTrip(t *testing.T) {
	tests := []struct {
		name, command string
	}{
		{"empty", ""},
		{"ascii", "Get-ChildItem -Force"},
		{"double quotes survive", `Write-Output "a ""b"" c"; git commit -m "x y"`},
		{"non-BMP rune uses surrogate pair", "Write-Output 'héllo 🚀'"},
		{"newlines", "$a = 1\r\n$b = 2\nWrite-Output ($a + $b)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := decodePowerShellCommand(t, encodePowerShellCommand(tt.command)); got != tt.command {
				t.Fatalf("round trip = %q, want %q", got, tt.command)
			}
		})
	}
}

func TestWindowsShellInvocation(t *testing.T) {
	inv, err := windowsShellInvocation(`C:\Program Files\PowerShell\7\pwsh.exe`, "Get-Location")
	if err != nil {
		t.Fatalf("windowsShellInvocation: %v", err)
	}
	if inv.Path != `C:\Program Files\PowerShell\7\pwsh.exe` {
		t.Fatalf("Path = %q", inv.Path)
	}
	wantFlags := []string{"-NoLogo", "-NoProfile", "-NonInteractive", "-EncodedCommand"}
	if len(inv.Args) != len(wantFlags)+1 || !slices.Equal(inv.Args[:len(wantFlags)], wantFlags) {
		t.Fatalf("Args = %q, want %q + payload", inv.Args, wantFlags)
	}
	if got := decodePowerShellCommand(t, inv.Args[len(wantFlags)]); got != "Get-Location" {
		t.Fatalf("payload = %q", got)
	}
	// The shared flag slice must not be aliased into the result.
	inv.Args[0] = "mutated"
	if powerShellFlags[0] != "-NoLogo" {
		t.Fatalf("powerShellFlags was mutated through the invocation args")
	}
}

func TestWindowsShellInvocationRejectsOverlongCommand(t *testing.T) {
	// base64 of UTF-16 inflates each ASCII byte to ~2.67 characters, so a
	// 13k-character command overflows CreateProcess's 32767-unit limit.
	_, err := windowsShellInvocation("pwsh.exe", strings.Repeat("a", 13000))
	if err == nil || !strings.Contains(err.Error(), "too long for Windows") {
		t.Fatalf("err = %v, want too-long error", err)
	}
	if _, err := windowsShellInvocation("pwsh.exe", strings.Repeat("a", 8000)); err != nil {
		t.Fatalf("8000-char command rejected: %v", err)
	}
}

func TestPosixShellInvocationUnchanged(t *testing.T) {
	inv := posixShellInvocation("echo hi", "/tmp/jobs")
	if inv.Path != "bash" {
		t.Fatalf("Path = %q, want bash", inv.Path)
	}
	want := []string{"-c", `trap 'set +eu; { jobs -p; [ -n "$!" ] && kill -0 "$!" 2>/dev/null && printf "%s\n" "$!"; } > "/tmp/jobs"' EXIT; echo hi`}
	if !slices.Equal(inv.Args, want) {
		t.Fatalf("Args = %q, want %q", inv.Args, want)
	}
}

func TestResolvePowerShell(t *testing.T) {
	tests := []struct {
		name     string
		binaries map[string]string
		want     string
	}{
		{"prefers pwsh", map[string]string{"pwsh": `C:\pwsh.exe`, "powershell": `C:\ps.exe`}, `C:\pwsh.exe`},
		{"falls back to Windows PowerShell", map[string]string{"powershell": `C:\ps.exe`}, `C:\ps.exe`},
		{"bare name when PATH has neither", map[string]string{}, "powershell.exe"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fh := newFakeHost("/w")
			fh.binaries = tt.binaries
			if got := resolvePowerShell(fh, nil); got != tt.want {
				t.Fatalf("resolvePowerShell = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestShellToolTargetsHostOS(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX /virtual/workspace root")
	}
	tests := []struct {
		name         string
		goos         string
		wantPath     string
		wantDescPart string
	}{
		{"linux host keeps bash", "linux", "bash", "`bash -c <command>`"},
		{"windows host uses PowerShell", "windows", `C:\pwsh.exe`, "PowerShell"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			const root = "/virtual/workspace"
			fh := newFakeHost(root)
			fh.goos = tt.goos
			fh.binaries["pwsh"] = `C:\pwsh.exe`
			ws, err := NewWorkspace(root, fh)
			if err != nil {
				t.Fatalf("NewWorkspace: %v", err)
			}
			sh := newShellTool(ws, nil, "")
			if desc := sh.Declaration().Description; !strings.Contains(desc, tt.wantDescPart) {
				t.Fatalf("Description %q missing %q", desc, tt.wantDescPart)
			}
			if _, err := sh.Execute(context.Background(), map[string]any{ShellParamCommand: "echo hi"}); err != nil {
				t.Fatalf("Execute: %v", err)
			}
			if fh.lastPTYSpec.Path != tt.wantPath {
				t.Fatalf("StartPTY Path = %q, want %q", fh.lastPTYSpec.Path, tt.wantPath)
			}
		})
	}
}

func TestShellDeclarationPOSIXIsStable(t *testing.T) {
	// LocalHost on a non-Windows test machine must keep the exact historic
	// text: providers cache tool schemas and prompt evals pin it.
	sh := &shellTool{}
	if hostTargetOS(nil) == targetOSWindows {
		t.Skip("POSIX declaration check")
	}
	if got := sh.Declaration().Description; got != shellDescPOSIX {
		t.Fatalf("POSIX description changed:\n%s", got)
	}
}
