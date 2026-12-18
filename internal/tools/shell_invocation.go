package tools

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"runtime"
	"strings"
	"unicode/utf16"
)

// targetOSWindows is the GOOS value that switches the shell tool from bash to
// PowerShell. The decision follows the host the command runs on, not the
// client: a Windows client driving a Linux proxy over --ssh still uses bash.
const targetOSWindows = "windows"

// PowerShell executables, in preference order. pwsh (PowerShell 7+) has sane
// UTF-8 defaults and native-command exit codes; Windows PowerShell 5.1 ships
// with every supported Windows release, so it is the guaranteed fallback.
const (
	pwshExecutable           = "pwsh"
	windowsPowerShell        = "powershell"
	windowsPowerShellDefault = "powershell.exe"
)

// powerShellFlags make PowerShell behave like `bash -c`: no banner, no user
// profile (profiles are slow and can print or prompt), and no interactive
// host prompts that would hang a tool call. -EncodedCommand takes base64
// UTF-16LE, which sidesteps every Windows command-line quoting rule; with
// -Command, PowerShell 5.1 re-tokenises embedded double quotes and mangles
// otherwise valid scripts.
var powerShellFlags = []string{"-NoLogo", "-NoProfile", "-NonInteractive", "-EncodedCommand"}

// maxWindowsCommandLine is CreateProcess's hard lpCommandLine limit in UTF-16
// code units, including the terminating NUL.
const maxWindowsCommandLine = 32767

// shellInvocation is the executable and argv that run one shell-tool command.
type shellInvocation struct {
	Path string
	Args []string
}

// HostTargetOS returns the GOOS of the machine that executes commands for h.
// LocalHost answers from runtime.GOOS without resolving the login-shell
// environment. Other hosts report the OS captured at connect time; when that
// is unavailable the result is "", which callers treat as POSIX because every
// non-local host Sagittarius ships (the SSH proxy) is reached over a POSIX
// transport.
func HostTargetOS(h Host) string {
	switch h.(type) {
	case nil, LocalHost, *LocalHost:
		return runtime.GOOS
	}
	info, err := h.Info(context.Background())
	if err != nil {
		return ""
	}
	return strings.TrimSpace(info.OS)
}

func hostTargetOS(h Host) string {
	return HostTargetOS(h)
}

// posixShellInvocation wraps command so bash records the PIDs of any jobs it
// left running into jobsPath on exit; captureJobs registers them with the
// background-process manager. In non-interactive bash (`bash -c`, job control
// off), `jobs -p` inside an EXIT trap can miss the last asynchronous `&` job on
// some Linux bash builds, so the trap also records `$!` when still alive; `set
// +eu` prevents a user's `set -u` from failing when `$!` is unset.
func posixShellInvocation(command, jobsPath string) shellInvocation {
	return shellInvocation{
		Path: "bash",
		Args: []string{"-c", fmt.Sprintf(`trap 'set +eu; { jobs -p; [ -n "$!" ] && kill -0 "$!" 2>/dev/null && printf "%%s\n" "$!"; } > %q' EXIT; %s`, jobsPath, command)},
	}
}

// windowsShellInvocation runs command under PowerShell. psPath is the resolved
// PowerShell executable. There is no jobs trap: PowerShell jobs live inside the
// PowerShell process, and the ConPTY job object already reaps descendants.
func windowsShellInvocation(psPath, command string) (shellInvocation, error) {
	encoded := encodePowerShellCommand(command)
	args := append(append([]string(nil), powerShellFlags...), encoded)
	// Conservative bound: path + flags + payload + separators, all ASCII so
	// byte length equals UTF-16 length for everything but psPath.
	if n := len(utf16.Encode([]rune(psPath))) + len(strings.Join(args, " ")) + len(args) + 3; n >= maxWindowsCommandLine {
		return shellInvocation{}, fmt.Errorf("shell: command is too long for Windows (%d UTF-16 units encoded, limit %d); write it to a .ps1 script and run that instead", n, maxWindowsCommandLine)
	}
	return shellInvocation{Path: psPath, Args: args}, nil
}

// encodePowerShellCommand returns command as base64 of its UTF-16LE bytes, the
// format -EncodedCommand requires.
func encodePowerShellCommand(command string) string {
	units := utf16.Encode([]rune(command))
	buf := make([]byte, 2*len(units))
	for i, u := range units {
		binary.LittleEndian.PutUint16(buf[2*i:], u)
	}
	return base64.StdEncoding.EncodeToString(buf)
}

// resolvePowerShell picks pwsh when the host has it on PATH, then Windows
// PowerShell, and finally the bare executable name so CreateProcess can still
// find it in System32 when PATH is unusual.
func resolvePowerShell(h Host, env []string) string {
	for _, name := range []string{pwshExecutable, windowsPowerShell} {
		if p, err := h.LookPath(env, name); err == nil && p != "" {
			return p
		}
	}
	return windowsPowerShellDefault
}
