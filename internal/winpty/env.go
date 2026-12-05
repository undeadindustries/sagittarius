package winpty

import (
	"strings"
	"unicode/utf16"
)

// systemRootVar must be present in a Windows child environment: without it
// Winsock and many system DLLs fail to initialise. os/exec adds it for the
// same reason.
const systemRootVar = "SYSTEMROOT"

// envBlock encodes env as a CREATE_UNICODE_ENVIRONMENT block: UTF-16
// "KEY=VALUE\0" entries followed by a final "\0". Windows variable names are
// case-insensitive, so duplicates are collapsed with the last entry winning
// (matching os/exec). Entries with an empty name are dropped, except the
// "=C:=C:\dir" per-drive cwd entries cmd.exe uses, which are kept verbatim.
// systemRoot is appended when env lacks SYSTEMROOT and systemRoot is non-empty.
// A nil return means "inherit the parent environment".
func envBlock(env []string, systemRoot string) []uint16 {
	if env == nil {
		return nil
	}
	order := make([]string, 0, len(env))
	latest := make(map[string]string, len(env))
	for _, kv := range env {
		key := envKey(kv)
		if key == "" {
			continue
		}
		fold := strings.ToUpper(key)
		if _, seen := latest[fold]; !seen {
			order = append(order, fold)
		}
		latest[fold] = kv
	}
	if _, ok := latest[systemRootVar]; !ok && systemRoot != "" {
		order = append(order, systemRootVar)
		latest[systemRootVar] = systemRootVar + "=" + systemRoot
	}
	var block []uint16
	for _, fold := range order {
		kv := latest[fold]
		if strings.IndexByte(kv, 0) >= 0 {
			// An embedded NUL would terminate the entry early and silently
			// splice the remainder into the next variable.
			continue
		}
		block = append(block, utf16.Encode([]rune(kv))...)
		block = append(block, 0)
	}
	if len(block) == 0 {
		// An empty block still needs its double terminator.
		block = append(block, 0)
	}
	return append(block, 0)
}

// envKey returns the variable name of a KEY=VALUE entry. A leading '=' is part
// of the name (cmd.exe stores "=C:=C:\dir"), so the search starts at index 1.
func envKey(kv string) string {
	if kv == "" {
		return ""
	}
	if i := strings.IndexByte(kv[1:], '='); i >= 0 {
		return kv[:i+1]
	}
	return ""
}
