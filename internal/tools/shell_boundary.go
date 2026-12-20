package tools

import "strings"

// mutatorAllArgs are commands whose every non-flag path argument is a mutation
// target. mv is included here because moving a file out of an external
// directory mutates (unlinks) the source path as well as the destination.
var mutatorAllArgs = map[string]bool{
	"rm": true, "rmdir": true, "truncate": true, "chmod": true,
	"chown": true, "mkdir": true, "dd": true, "ln": true,
	"tee": true, "touch": true, "mv": true,
}

// mutatorDestOnly are commands where only the destination (final non-flag
// argument, or explicit -t/--target-directory) is the mutation target; earlier
// path args are sources (reads).
var mutatorDestOnly = map[string]bool{
	"cp": true, "install": true,
}

// shellSeparators delimit command segments inside a single command string.
var shellSeparators = map[string]bool{
	";": true, "&&": true, "||": true, "|": true, "&": true, "\n": true,
}

// shellPrefixWrappers are commands that execute a wrapped command as their
// operand; peeling them reveals the underlying mutator.
var shellPrefixWrappers = map[string]bool{
	"sudo": true, "env": true, "command": true, "nohup": true,
	"time": true, "nice": true, "doas": true, "exec": true, "builtin": true,
}

// wrapperFlagsWithArg lists single-letter flags on prefix wrappers that consume
// the following token as their argument (e.g. `sudo -u root rm /outside`).
var wrapperFlagsWithArg = map[string]map[string]bool{
	"sudo": {"-u": true, "-g": true, "-h": true, "-p": true, "-r": true, "-t": true, "-C": true, "-T": true, "-U": true},
	"env":  {"-u": true, "-C": true, "-S": true},
	"nice": {"-n": true},
	"doas": {"-u": true, "-C": true},
}

// ShellMutatesOutsideRoot heuristically reports whether command writes to or
// deletes a path outside root, returning the offending target. It scans for
// output redirections and known mutator commands with out-of-root path
// arguments. It is intentionally conservative and cannot defeat obfuscation
// (eval, variable indirection, cd into another dir); those limits are
// documented in SECURITY.md.
func ShellMutatesOutsideRoot(command, root string) (bool, string) {
	command = strings.TrimSpace(command)
	if command == "" {
		return false, ""
	}
	tokens := tokenizeShell(command)

	// 1. Output redirections (>, >>, 1>, 2>, &>, >|).
	for i, tok := range tokens {
		if target, ok := redirectTarget(tok, tokens, i); ok && resolvesOutsideRoot(target, root) {
			return true, target
		}
	}

	// 2. Mutator commands with out-of-root path arguments, per command segment.
	for i := 0; i < len(tokens); {
		if shellSeparators[tokens[i]] {
			i++
			continue
		}
		segEnd := segmentEnd(tokens, i)
		cmdIdx := unwrapCommandStart(tokens, i, segEnd)
		if cmdIdx >= segEnd {
			i = segEnd
			continue
		}

		cmd := commandBase(tokens[cmdIdx])
		segArgs := stripRedirections(tokens[cmdIdx+1 : segEnd])

		switch {
		case cmd == "dd":
			for _, arg := range segArgs {
				if val, ok := strings.CutPrefix(arg, "of="); ok && val != "" {
					if !harmlessRedirectSinks[val] && resolvesOutsideRoot(val, root) {
						return true, val
					}
				}
			}
		case mutatorAllArgs[cmd]:
			for _, arg := range nonFlagArgs(segArgs) {
				if resolvesOutsideRoot(arg, root) {
					return true, arg
				}
			}
		case mutatorDestOnly[cmd]:
			if targetDir, ok := targetDirectoryFlag(segArgs); ok {
				if resolvesOutsideRoot(targetDir, root) {
					return true, targetDir
				}
			} else if args := nonFlagArgs(segArgs); len(args) > 0 {
				dest := args[len(args)-1]
				if resolvesOutsideRoot(dest, root) {
					return true, dest
				}
			}
		case cmd == "sed":
			if hasInPlaceFlag(segArgs) {
				for _, arg := range nonFlagArgs(segArgs) {
					if resolvesOutsideRoot(arg, root) {
						return true, arg
					}
				}
			}
		}

		i = segEnd
	}
	return false, ""
}

// tokenizeShell splits a POSIX shell command string into words, command
// separators (;, &&, ||, |, &, \n), and redirection operators (>, >>, >|, &>,
// >&, optionally preceded by a file-descriptor number), honoring single quotes,
// double quotes, and backslash escapes.
func tokenizeShell(command string) []string {
	var tokens []string
	var cur strings.Builder
	hasCur := false

	flush := func() {
		if hasCur {
			tokens = append(tokens, cur.String())
			cur.Reset()
			hasCur = false
		}
	}

	n := len(command)
	for i := 0; i < n; {
		ch := command[i]

		// Whitespace (other than newline, which is a command separator).
		if ch == ' ' || ch == '\t' || ch == '\r' {
			flush()
			i++
			continue
		}
		if ch == '\n' {
			flush()
			tokens = append(tokens, "\n")
			i++
			continue
		}

		// Single-quoted literal span.
		if ch == '\'' {
			hasCur = true
			i++
			for i < n && command[i] != '\'' {
				cur.WriteByte(command[i])
				i++
			}
			if i < n {
				i++ // consume closing quote
			}
			continue
		}

		// Double-quoted span with backslash escapes for ", \, $, `.
		if ch == '"' {
			hasCur = true
			i++
			for i < n && command[i] != '"' {
				if command[i] == '\\' && i+1 < n {
					next := command[i+1]
					if next == '"' || next == '\\' || next == '$' || next == '`' {
						cur.WriteByte(next)
						i += 2
						continue
					}
				}
				cur.WriteByte(command[i])
				i++
			}
			if i < n {
				i++ // consume closing quote
			}
			continue
		}

		// Backslash escape outside quotes.
		if ch == '\\' && i+1 < n {
			hasCur = true
			cur.WriteByte(command[i+1])
			i += 2
			continue
		}

		// Unquoted redirections: ">", ">>", ">|", ">&", "&>", "&>>", or "<fd>>...".
		if ch == '>' || (ch == '&' && i+1 < n && command[i+1] == '>') {
			prefix := ""
			if hasCur && isAllDigits(cur.String()) {
				prefix = cur.String()
				cur.Reset()
				hasCur = false
			} else {
				flush()
			}
			var op strings.Builder
			op.WriteString(prefix)
			if ch == '&' {
				op.WriteByte('&')
				i++
			}
			op.WriteByte('>')
			i++
			if i < n && (command[i] == '>' || command[i] == '|' || command[i] == '&') {
				op.WriteByte(command[i])
				i++
			}
			tokens = append(tokens, op.String())
			continue
		}

		// Unquoted command separators: ;, &&, &, ||, |.
		if ch == ';' {
			flush()
			tokens = append(tokens, ";")
			i++
			continue
		}
		if ch == '&' || ch == '|' {
			flush()
			if i+1 < n && command[i+1] == ch {
				tokens = append(tokens, command[i:i+2])
				i += 2
			} else {
				tokens = append(tokens, command[i:i+1])
				i++
			}
			continue
		}

		hasCur = true
		cur.WriteByte(ch)
		i++
	}
	flush()
	return tokens
}

// unwrapCommandStart advances past leading VAR=value env assignments and prefix
// wrapper commands (sudo, env, command, nohup, time, nice, doas, exec, builtin)
// within tokens[start:end] to return the index of the actual command word.
func unwrapCommandStart(tokens []string, start, end int) int {
	i := start
	for i < end {
		tok := tokens[i]
		if isEnvAssignment(tok) {
			i++
			continue
		}
		base := commandBase(tok)
		if !shellPrefixWrappers[base] {
			break
		}
		i++
		argFlags := wrapperFlagsWithArg[base]
		for i < end {
			t := tokens[i]
			if t == "--" {
				i++
				break
			}
			if strings.HasPrefix(t, "-") && len(t) > 1 {
				i++
				if argFlags[t] && i < end {
					i++
				}
				continue
			}
			if isEnvAssignment(t) {
				i++
				continue
			}
			break
		}
	}
	return i
}

// isEnvAssignment reports whether tok has the form NAME=VALUE where NAME is a
// valid POSIX shell identifier.
func isEnvAssignment(tok string) bool {
	eq := strings.IndexByte(tok, '=')
	if eq <= 0 {
		return false
	}
	name := tok[:eq]
	for idx, r := range name {
		if idx == 0 {
			if !isIdentStart(r) {
				return false
			}
		} else if !isIdentChar(r) {
			return false
		}
	}
	return true
}

func isIdentStart(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == '_'
}

func isIdentChar(r rune) bool {
	return isIdentStart(r) || (r >= '0' && r <= '9')
}

// stripRedirections removes output redirection operators and their target words
// from a command segment's argument list so a trailing `>/dev/null` cannot mask
// the destination operand of commands like `cp` or `install`.
func stripRedirections(args []string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		tok := args[i]
		if idx := strings.IndexByte(tok, '>'); idx >= 0 && isRedirectPrefix(tok[:idx]) {
			rest := strings.TrimPrefix(tok[idx:], ">")
			rest = strings.TrimPrefix(rest, ">")
			rest = strings.TrimPrefix(rest, "|")
			rest = strings.TrimPrefix(rest, "&")
			if rest == "" && i+1 < len(args) {
				i++ // skip the redirect target token too
			}
			continue
		}
		out = append(out, tok)
	}
	return out
}

// targetDirectoryFlag extracts the destination directory from GNU-style
// `-t DIR` / `--target-directory=DIR` / `--target-directory DIR` flags.
func targetDirectoryFlag(args []string) (string, bool) {
	for i := 0; i < len(args); i++ {
		tok := args[i]
		if tok == "--" {
			break
		}
		if tok == "-t" || tok == "--target-directory" {
			if i+1 < len(args) {
				return args[i+1], true
			}
			return "", false
		}
		if val, ok := strings.CutPrefix(tok, "--target-directory="); ok && val != "" {
			return val, true
		}
		if strings.HasPrefix(tok, "-t") && len(tok) > 2 {
			return tok[2:], true
		}
	}
	return "", false
}

// redirectTarget extracts the file a redirection writes from a token (and
// possibly the following token), e.g. ">", ">>", "2>", "&>", ">|", or
// ">/abs/path". File-descriptor duplication ("2>&1", ">&2", "2>&-") and the
// standard device sinks write no file, so they are not targets: treating them
// as writes denied ordinary commands like "ls 2>&1" in read-only sessions.
func redirectTarget(tok string, tokens []string, i int) (string, bool) {
	idx := strings.Index(tok, ">")
	if idx < 0 {
		return "", false
	}
	if !isRedirectPrefix(tok[:idx]) {
		return "", false
	}
	rest := tok[idx:]
	rest = strings.TrimPrefix(rest, ">")
	rest = strings.TrimPrefix(rest, ">") // handle ">>"
	rest = strings.TrimPrefix(rest, "|") // handle ">|"
	dup := strings.HasPrefix(rest, "&")  // ">&word": a descriptor, or bash's file form
	rest = strings.TrimSpace(strings.TrimPrefix(rest, "&"))

	target := rest
	if target == "" {
		if i+1 >= len(tokens) || shellSeparators[tokens[i+1]] {
			return "", false
		}
		target = tokens[i+1]
	}
	target = strings.TrimRight(target, ";)")
	if target == "" {
		return "", false
	}
	if dup && isDescriptorWord(target) {
		return "", false
	}
	if harmlessRedirectSinks[target] {
		return "", false
	}
	return target, true
}

// harmlessRedirectSinks are device paths a redirection may name without
// writing any file.
var harmlessRedirectSinks = map[string]bool{
	"/dev/null":   true,
	"/dev/stdout": true,
	"/dev/stderr": true,
}

// isDescriptorWord reports whether s is the word after ">&" that names a file
// descriptor ("1", "2") or closes one ("-"), rather than a file.
func isDescriptorWord(s string) bool {
	if s == "-" {
		return true
	}
	return isAllDigits(s)
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// isRedirectPrefix reports whether s is a valid prefix before a '>' redirection
// operator: empty, "&", or a file-descriptor number.
func isRedirectPrefix(s string) bool {
	if s == "" || s == "&" {
		return true
	}
	return isAllDigits(s)
}

func commandBase(tok string) string {
	if idx := strings.LastIndex(tok, "/"); idx >= 0 {
		return tok[idx+1:]
	}
	return tok
}

func segmentEnd(tokens []string, start int) int {
	for j := start; j < len(tokens); j++ {
		if shellSeparators[tokens[j]] {
			return j
		}
	}
	return len(tokens)
}

func nonFlagArgs(tokens []string) []string {
	out := make([]string, 0, len(tokens))
	afterEndOfFlags := false
	for _, t := range tokens {
		if !afterEndOfFlags && t == "--" {
			afterEndOfFlags = true
			continue
		}
		if !afterEndOfFlags && strings.HasPrefix(t, "-") {
			continue
		}
		out = append(out, t)
	}
	return out
}

func hasInPlaceFlag(tokens []string) bool {
	for _, t := range tokens {
		if t == "--" {
			break
		}
		if t == "-i" || strings.HasPrefix(t, "-i") || strings.HasPrefix(t, "--in-place") {
			return true
		}
	}
	return false
}
