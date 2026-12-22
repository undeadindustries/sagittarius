package goal

import (
	"regexp"
	"strings"
)

var backtickCommandRE = regexp.MustCompile("`([^`]+)`")

// ExtractCheckCommands parses objective for backtick-enclosed verification
// commands that match a strict read-only/test allowlist with zero shell,
// PowerShell, quote, or redirection metacharacters. Callers execute the
// parsed argv directly via ParseCheckCommandArgv without invoking a shell.
func ExtractCheckCommands(objective string) []string {
	matches := backtickCommandRE.FindAllStringSubmatch(objective, -1)
	var cmds []string
	for _, m := range matches {
		if argv, ok := ParseCheckCommandArgv(m[1]); ok {
			cmds = append(cmds, strings.Join(argv, " "))
		}
	}
	return cmds
}

// ParseCheckCommandArgv validates cmd against the deterministic check allowlist
// and returns a plain executable+arguments slice suitable for direct process
// execution (no `sh -c` or `powershell -Command`). Any shell/PowerShell
// metacharacter, quote, variable/subexpression syntax, or mutating/exec flag
// is rejected.
func ParseCheckCommandArgv(cmd string) ([]string, bool) {
	trimmed := strings.TrimSpace(cmd)
	if trimmed == "" || containsUnsafeCheckChars(trimmed) {
		return nil, false
	}
	argv := strings.Fields(trimmed)
	if len(argv) == 0 || !hasAllowedCheckPrefix(argv) {
		return nil, false
	}
	if hasUnsafeCheckFlag(argv) {
		return nil, false
	}
	return argv, true
}

func containsUnsafeCheckChars(cmd string) bool {
	return strings.ContainsAny(cmd, ";|&><`$\n\r'\"\\()@{}!*?[]~")
}

func hasAllowedCheckPrefix(argv []string) bool {
	allowed := [][]string{
		{"npm", "test"},
		{"yarn", "test"},
		{"pnpm", "test"},
		{"go", "test"},
		{"make", "test"},
		{"make", "build"},
		{"cargo", "test"},
		{"cargo", "check"},
		{"pytest"},
		{"git", "status"},
		{"git", "diff"},
	}
	for _, prefix := range allowed {
		if len(argv) < len(prefix) {
			continue
		}
		match := true
		for i, tok := range prefix {
			if argv[i] != tok {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

func hasUnsafeCheckFlag(argv []string) bool {
	switch argv[0] {
	case "go":
		for _, a := range argv[2:] {
			low := strings.ToLower(a)
			if low == "-exec" || low == "--exec" || strings.HasPrefix(low, "-exec=") || strings.HasPrefix(low, "--exec=") ||
				low == "-o" || low == "--o" || strings.HasPrefix(low, "-o=") || strings.HasPrefix(low, "--o=") ||
				strings.Contains(low, "profile") || strings.Contains(low, "outputdir") || strings.Contains(low, "trace") {
				return true
			}
		}
	case "git":
		for _, a := range argv[2:] {
			low := strings.ToLower(a)
			if low == "--output" || strings.HasPrefix(low, "--output=") || low == "--ext-diff" || low == "-c" {
				return true
			}
		}
	case "make":
		for _, a := range argv[2:] {
			low := strings.ToLower(a)
			if strings.Contains(a, "=") || low == "-f" || low == "--file" || low == "--makefile" ||
				low == "-c" || low == "--directory" || low == "-e" || low == "--eval" || low == "-o" || low == "-w" {
				return true
			}
		}
	case "pytest":
		for _, a := range argv[1:] {
			low := strings.ToLower(a)
			if low == "-o" || strings.HasPrefix(low, "--override-ini") || strings.HasPrefix(low, "--basetemp") ||
				strings.HasPrefix(low, "--junitxml") || strings.HasPrefix(low, "--result-log") {
				return true
			}
		}
	case "cargo":
		for _, a := range argv[2:] {
			low := strings.ToLower(a)
			if low == "--target-dir" || strings.HasPrefix(low, "--target-dir=") ||
				low == "--out-dir" || strings.HasPrefix(low, "--out-dir=") ||
				low == "--config" || strings.HasPrefix(low, "--config=") {
				return true
			}
		}
	case "npm", "yarn", "pnpm":
		for _, a := range argv[2:] {
			low := strings.ToLower(a)
			if low == "--prefix" || strings.HasPrefix(low, "--prefix=") ||
				low == "--dir" || strings.HasPrefix(low, "--dir=") ||
				strings.HasPrefix(low, "--script-shell") {
				return true
			}
		}
	}
	return false
}
