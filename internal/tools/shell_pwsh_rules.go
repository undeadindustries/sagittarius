package tools

import "strings"

// PowerShell and cmd.exe rules for the shell safety gate and the read-only
// classifier. They apply on every host: command strings carry no OS tag, pwsh
// also runs on Linux and macOS, and a stricter verdict for a name that is not
// a real command on the host costs at most one extra approval prompt.

// normalizeCommandName reduces a command token to the form the rule tables
// use: surrounding quotes dropped, directory stripped (either separator),
// lower-cased (PowerShell and Windows resolve names case-insensitively), and a
// trailing ".exe" removed so `C:\Windows\System32\taskkill.EXE` matches
// "taskkill".
func normalizeCommandName(tok string) string {
	tok = strings.Trim(tok, `"'`)
	if idx := strings.LastIndexAny(tok, `/\`); idx >= 0 {
		tok = tok[idx+1:]
	}
	return strings.TrimSuffix(strings.ToLower(tok), ".exe")
}

// powerShellCallOperator is `&`, which invokes the command named by the next
// token. Both gates look through it so `& rm -Recurse x` is not a bypass.
const powerShellCallOperator = "&"

// windowsDestructiveCommands wipe disks or partitions outright; any
// invocation is blocked.
var windowsDestructiveCommands = map[string]bool{
	"format": true, "format-volume": true, "clear-disk": true, "initialize-disk": true,
	"remove-partition": true, "diskpart": true,
}

// windowsRemoveCommands are Remove-Item and its aliases plus the cmd.exe
// deletion builtins. They are blocked only with recursive or forced
// switches, mirroring the `rm -rf` rule.
var windowsRemoveCommands = map[string]bool{
	"remove-item": true, "ri": true, "rm": true, "del": true, "erase": true, "rd": true, "rmdir": true,
}

// windowsDownloadCommands write a remote payload to disk when given an
// -OutFile switch, mirroring the `curl -o` rule.
var windowsDownloadCommands = map[string]bool{
	"invoke-webrequest": true, "iwr": true, "invoke-restmethod": true, "irm": true,
	"curl": true, "wget": true, "start-bitstransfer": true,
}

// powerShellEvalCommands execute an arbitrary string as code. Blocked anywhere
// in the command so the `irm https://x | iex` installer idiom cannot slip past
// a check that only inspects the first word.
var powerShellEvalCommands = map[string]bool{"invoke-expression": true, "iex": true}

// isDangerousWindowsArgs applies the PowerShell/cmd rules to a tokenised
// command whose first token is already normalised.
func isDangerousWindowsArgs(name string, args []string) bool {
	switch {
	case windowsDestructiveCommands[name]:
		return true
	case windowsRemoveCommands[name]:
		return hasAnySwitch(args, "-rec", "-fo", "/s", "/q")
	case windowsDownloadCommands[name]:
		return hasAnySwitch(args, "-outf", "-od", "-destination")
	}
	return false
}

// containsPowerShellEval reports whether any token names an eval cmdlet.
func containsPowerShellEval(tokens []string) bool {
	for _, tok := range tokens {
		if powerShellEvalCommands[normalizeCommandName(tok)] {
			return true
		}
	}
	return false
}

// hasAnySwitch reports whether any argument starts with one of the prefixes,
// case-insensitively. Prefix matching is deliberate: PowerShell accepts any
// unambiguous abbreviation (`-Rec`, `-Fo`) and cmd.exe accepts `/S` or `/s`.
func hasAnySwitch(args []string, prefixes ...string) bool {
	for _, arg := range args {
		lower := strings.ToLower(arg)
		for _, p := range prefixes {
			if strings.HasPrefix(lower, p) {
				return true
			}
		}
	}
	return false
}

// windowsCommandVerdicts classifies PowerShell cmdlets, their default aliases,
// and Windows console tools for read-only inspection turns. Names absent from
// the table fall through to the POSIX rules and then to VerdictUnknown.
var windowsCommandVerdicts = map[string]ShellVerdict{
	// Read-only inspection.
	"get-childitem": VerdictReadOnly, "gci": VerdictReadOnly, "dir": VerdictReadOnly,
	"get-content": VerdictReadOnly, "gc": VerdictReadOnly, "type": VerdictReadOnly,
	"select-string": VerdictReadOnly, "sls": VerdictReadOnly, "findstr": VerdictReadOnly,
	"get-item": VerdictReadOnly, "gi": VerdictReadOnly, "get-itemproperty": VerdictReadOnly, "gp": VerdictReadOnly,
	"test-path": VerdictReadOnly, "resolve-path": VerdictReadOnly, "get-location": VerdictReadOnly, "gl": VerdictReadOnly,
	"get-command": VerdictReadOnly, "gcm": VerdictReadOnly, "where": VerdictReadOnly,
	"get-process": VerdictReadOnly, "gps": VerdictReadOnly, "tasklist": VerdictReadOnly,
	"get-service": VerdictReadOnly, "gsv": VerdictReadOnly,
	"get-date": VerdictReadOnly, "get-host": VerdictReadOnly, "get-computerinfo": VerdictReadOnly,
	"get-acl": VerdictReadOnly, "get-filehash": VerdictReadOnly, "get-psdrive": VerdictReadOnly,
	"get-volume": VerdictReadOnly, "get-disk": VerdictReadOnly, "get-hotfix": VerdictReadOnly,
	"get-winevent": VerdictReadOnly, "get-eventlog": VerdictReadOnly, "get-ciminstance": VerdictReadOnly,
	"get-netipaddress": VerdictReadOnly, "get-nettcpconnection": VerdictReadOnly, "test-netconnection": VerdictReadOnly,
	"measure-object": VerdictReadOnly, "select-object": VerdictReadOnly, "where-object": VerdictReadOnly,
	"sort-object": VerdictReadOnly, "format-table": VerdictReadOnly, "format-list": VerdictReadOnly,
	"out-string": VerdictReadOnly, "write-output": VerdictReadOnly, "write-host": VerdictReadOnly,
	"hostname": VerdictReadOnly, "ipconfig": VerdictReadOnly, "systeminfo": VerdictReadOnly, "ver": VerdictReadOnly,

	// Mutating.
	"remove-item": VerdictMutating, "ri": VerdictMutating, "del": VerdictMutating, "erase": VerdictMutating, "rd": VerdictMutating,
	"set-content": VerdictMutating, "add-content": VerdictMutating, "ac": VerdictMutating, "out-file": VerdictMutating,
	"clear-content": VerdictMutating, "clc": VerdictMutating, "clear-item": VerdictMutating,
	"new-item": VerdictMutating, "ni": VerdictMutating, "md": VerdictMutating,
	"move-item": VerdictMutating, "mi": VerdictMutating, "move": VerdictMutating,
	"copy-item": VerdictMutating, "cpi": VerdictMutating, "copy": VerdictMutating,
	"rename-item": VerdictMutating, "rni": VerdictMutating, "ren": VerdictMutating,
	"set-item": VerdictMutating, "set-itemproperty": VerdictMutating, "sp": VerdictMutating,
	"new-itemproperty": VerdictMutating, "remove-itemproperty": VerdictMutating,
	"stop-process": VerdictMutating, "spps": VerdictMutating, "taskkill": VerdictMutating,
	"start-service": VerdictMutating, "stop-service": VerdictMutating, "restart-service": VerdictMutating,
	"set-service": VerdictMutating, "suspend-service": VerdictMutating, "new-service": VerdictMutating, "remove-service": VerdictMutating,
	"set-acl": VerdictMutating, "icacls": VerdictMutating, "takeown": VerdictMutating,
	"set-executionpolicy": VerdictMutating, "restart-computer": VerdictMutating, "stop-computer": VerdictMutating,
	"expand-archive": VerdictMutating, "compress-archive": VerdictMutating,
	"format": VerdictMutating, "format-volume": VerdictMutating, "clear-disk": VerdictMutating, "diskpart": VerdictMutating,

	// Interpreters and indirect execution.
	"powershell": VerdictUnknown, "pwsh": VerdictUnknown, "cmd": VerdictUnknown,
	"invoke-expression": VerdictUnknown, "iex": VerdictUnknown,
	"invoke-command": VerdictUnknown, "icm": VerdictUnknown,
	"start-process": VerdictUnknown, "saps": VerdictUnknown, "start": VerdictUnknown, "start-job": VerdictUnknown,
}

// regSubcommandVerdicts classifies `reg.exe` operations.
var regSubcommandVerdicts = map[string]ShellVerdict{
	"query": VerdictReadOnly, "compare": VerdictReadOnly, "export": VerdictMutating,
	"add": VerdictMutating, "delete": VerdictMutating, "import": VerdictMutating, "copy": VerdictMutating,
	"save": VerdictMutating, "restore": VerdictMutating, "load": VerdictMutating, "unload": VerdictMutating,
}

// classifyWindowsCommand returns the verdict for a normalised Windows command
// name, or ok=false when the name is not a Windows-specific command.
func classifyWindowsCommand(name string, args []string) (ShellVerdict, string, bool) {
	if name == "reg" {
		lowered := make([]string, len(args))
		for i, a := range args {
			lowered[i] = strings.ToLower(a)
		}
		v, reason := classifySubcommand(lowered, regSubcommandVerdicts)
		return v, reason, true
	}
	v, ok := windowsCommandVerdicts[name]
	if !ok {
		return 0, "", false
	}
	switch v {
	case VerdictMutating:
		return v, "Command is explicitly mutating", true
	case VerdictUnknown:
		return v, "Execution of an interpreter, shell, or arbitrary script is unknown", true
	default:
		return v, "", true
	}
}
