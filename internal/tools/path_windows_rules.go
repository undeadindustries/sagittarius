package tools

import (
	"fmt"
	"strings"
)

// windowsReservedNames are DOS device names. Win32 maps them to devices in any
// directory and with any extension (`src\nul.txt` is the NUL device on
// Windows 10), so a write there silently discards data or talks to hardware.
// The superscript digits are real: Windows also reserves COM¹ through LPT³.
var windowsReservedNames = map[string]bool{
	"con": true, "prn": true, "aux": true, "nul": true, "conin$": true, "conout$": true,
	"com0": true, "com1": true, "com2": true, "com3": true, "com4": true,
	"com5": true, "com6": true, "com7": true, "com8": true, "com9": true,
	"com¹": true, "com²": true, "com³": true,
	"lpt0": true, "lpt1": true, "lpt2": true, "lpt3": true, "lpt4": true,
	"lpt5": true, "lpt6": true, "lpt7": true, "lpt8": true, "lpt9": true,
	"lpt¹": true, "lpt²": true, "lpt³": true,
}

// validateWindowsPath rejects path spellings that Win32 resolves to something
// other than the file they appear to name: alternate data streams
// (`file.txt:hidden`, `dir::$INDEX_ALLOCATION`), device names, and device or
// extended-length namespaces (`\\.\`, `\\?\`) that skip normalisation. It
// exists so a model-supplied path cannot smuggle data into a stream that
// directory listings never show, or bypass prefix-based boundary checks.
func validateWindowsPath(p string) error {
	slashed := strings.ReplaceAll(p, `\`, "/")
	if strings.HasPrefix(slashed, "//./") || strings.HasPrefix(slashed, "//?/") {
		return fmt.Errorf("path uses a Windows device namespace prefix, which is not allowed")
	}
	rest := slashed
	if len(rest) >= 2 && rest[1] == ':' && isASCIILetter(rest[0]) {
		rest = rest[2:] // drive letter, e.g. C:
	}
	if strings.Contains(rest, ":") {
		return fmt.Errorf("path contains ':' outside the drive letter (NTFS alternate data stream), which is not allowed")
	}
	for _, component := range strings.Split(rest, "/") {
		stem := strings.TrimRight(component, ". ")
		if idx := strings.IndexByte(stem, '.'); idx >= 0 {
			stem = stem[:idx]
		}
		if windowsReservedNames[strings.ToLower(strings.TrimRight(stem, " "))] {
			return fmt.Errorf("path component %q is a reserved Windows device name", component)
		}
	}
	return nil
}

func isASCIILetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}
