package tools

import (
	"strings"
)

// ShellVerdict represents the classification of a shell command's safety for execution during a read-only inspection.
type ShellVerdict int

const (
	VerdictReadOnly ShellVerdict = iota
	VerdictUnknown
	VerdictMutating
)

func (v ShellVerdict) String() string {
	switch v {
	case VerdictReadOnly:
		return "ReadOnly"
	case VerdictMutating:
		return "Mutating"
	case VerdictUnknown:
		return "Unknown"
	default:
		return "Unknown"
	}
}

type shellToken struct {
	text                string
	isOperator          bool
	hasUnquotedRedirect bool
}

// tokenizeShellCommand splits command into quote-aware tokens so attached
// operators ("ls;rm", "ls&&rm"), newlines ("ls\nrm"), and attached output
// redirects ("echo hi>out.txt") cannot hide behind whitespace splitting, while
// quoted literals ("a>b", 'foo;bar') stay ordinary arguments. Unclosed quotes
// and process substitutions (<(, >() flag suspicious=true so the caller never
// returns VerdictReadOnly.
func tokenizeShellCommand(command string) ([]shellToken, bool) {
	var tokens []shellToken
	var buf strings.Builder
	hasToken := false
	hasUnquotedRedirect := false
	suspicious := false
	inSingle := false
	inDouble := false

	flush := func() {
		if !hasToken {
			return
		}
		tokens = append(tokens, shellToken{
			text:                buf.String(),
			hasUnquotedRedirect: hasUnquotedRedirect,
		})
		buf.Reset()
		hasToken = false
		hasUnquotedRedirect = false
	}

	for i := 0; i < len(command); i++ {
		ch := command[i]
		if inSingle {
			if ch == '\'' {
				inSingle = false
				hasToken = true
			} else {
				buf.WriteByte(ch)
				hasToken = true
			}
			continue
		}
		if inDouble {
			if ch == '\\' && i+1 < len(command) {
				next := command[i+1]
				if next == '"' || next == '\\' || next == '$' || next == '`' {
					buf.WriteByte(next)
					hasToken = true
					i++
					continue
				}
			}
			if ch == '"' {
				inDouble = false
				hasToken = true
			} else {
				buf.WriteByte(ch)
				hasToken = true
			}
			continue
		}

		switch ch {
		case ' ', '\t':
			flush()
		case '\n', '\r':
			flush()
			if len(tokens) == 0 || !tokens[len(tokens)-1].isOperator {
				tokens = append(tokens, shellToken{text: ";", isOperator: true})
			}
		case '\'':
			inSingle = true
			hasToken = true
		case '"':
			inDouble = true
			hasToken = true
		case ';':
			flush()
			tokens = append(tokens, shellToken{text: ";", isOperator: true})
		case '|':
			flush()
			if i+1 < len(command) && command[i+1] == '|' {
				tokens = append(tokens, shellToken{text: "||", isOperator: true})
				i++
			} else {
				tokens = append(tokens, shellToken{text: "|", isOperator: true})
			}
		case '&':
			if i+1 < len(command) && command[i+1] == '>' {
				if buf.Len() > 0 {
					flush()
				}
				buf.WriteString("&>")
				if i+2 < len(command) && command[i+2] == '>' {
					buf.WriteByte('>')
					i++
				}
				i++
				hasToken = true
				hasUnquotedRedirect = true
				continue
			}
			flush()
			if i+1 < len(command) && command[i+1] == '&' {
				tokens = append(tokens, shellToken{text: "&&", isOperator: true})
				i++
			} else {
				tokens = append(tokens, shellToken{text: "&", isOperator: true})
			}
		case '<':
			if i+1 < len(command) && command[i+1] == '(' {
				suspicious = true
			}
			buf.WriteByte(ch)
			hasToken = true
		case '>':
			if i+1 < len(command) && command[i+1] == '(' {
				suspicious = true
				buf.WriteByte('>')
				hasToken = true
				continue
			}
			if !isRedirectPrefix(buf.String()) {
				flush()
			}
			buf.WriteByte('>')
			if i+1 < len(command) && (command[i+1] == '>' || command[i+1] == '|' || command[i+1] == '&') {
				buf.WriteByte(command[i+1])
				i++
			}
			hasToken = true
			hasUnquotedRedirect = true
		default:
			buf.WriteByte(ch)
			hasToken = true
		}
	}
	flush()
	if inSingle || inDouble {
		suspicious = true
	}
	return tokens, suspicious
}

// ClassifyShellReadOnly evaluates a shell command to determine if it is safe to execute automatically
// during a read-only inspection turn. It evaluates each command segment independently; the weakest verdict wins.
// The fallback verdict is VerdictUnknown (deny-by-default allowlist polarity), which will escalate for user confirmation.
func ClassifyShellReadOnly(command string) (ShellVerdict, string) {
	command = strings.TrimSpace(command)
	if command == "" {
		return VerdictReadOnly, ""
	}

	// Check for command substitution - $(...) or backticks.
	if strings.Contains(command, "$(") || strings.Contains(command, "`") {
		return VerdictUnknown, "Command substitution may hide mutations"
	}

	tokens, suspicious := tokenizeShellCommand(command)
	rawTexts := make([]string, len(tokens))
	for i, tok := range tokens {
		rawTexts[i] = tok.text
	}

	// Unquoted output redirections are mutating (fd dups & /dev/null sinks excluded).
	for i, tok := range tokens {
		if !tok.hasUnquotedRedirect {
			continue
		}
		if _, ok := redirectTarget(tok.text, rawTexts, i); ok {
			return VerdictMutating, "Output redirection is mutating"
		}
	}

	var overallVerdict = VerdictReadOnly
	var overallReason = "Command appears to be read-only"

	downgrade := func(v ShellVerdict, reason string) {
		if v > overallVerdict {
			overallVerdict = v
			overallReason = reason
		}
	}
	if suspicious {
		downgrade(VerdictUnknown, "Shell expression uses unclosed quotes or process substitution")
	}

	atSegmentStart := true
	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		if tok.isOperator {
			atSegmentStart = true
			continue
		}
		if !atSegmentStart {
			continue
		}
		atSegmentStart = false

		segEnd := i + 1
		for segEnd < len(tokens) && !tokens[segEnd].isOperator {
			segEnd++
		}
		segmentTokens := rawTexts[i:segEnd]

		v, reason := classifySegment(segmentTokens)
		downgrade(v, reason)
		if overallVerdict == VerdictMutating {
			break // Cannot get any worse
		}
	}

	return overallVerdict, overallReason
}

func classifySegment(tokens []string) (ShellVerdict, string) {
	if len(tokens) == 0 {
		return VerdictReadOnly, ""
	}

	cmd := normalizeCommandName(tokens[0])
	args := tokens[1:]
	if cmd == powerShellCallOperator {
		return classifySegment(args)
	}

	hasSudo := false
	if cmd == "sudo" {
		hasSudo = true
		if len(args) == 0 {
			return VerdictReadOnly, ""
		}
		cmd = normalizeCommandName(args[0])
		args = args[1:]
	}

	if v, reason, ok := classifyWindowsCommand(cmd, args); ok {
		if hasSudo && v == VerdictReadOnly {
			return VerdictUnknown, "sudo prefix requires interactive confirmation for inspection"
		}
		return v, reason
	}

	// Default verdict for a recognized command is Unknown unless it matches a specific read-only pattern.
	// But let's build the logic properly.
	var v ShellVerdict
	var reason string

	switch cmd {
	case "sh", "bash", "zsh", "python", "python3", "node", "ruby", "perl", "awk", "tee", "xargs", "eval":
		v, reason = VerdictUnknown, "Execution of an interpreter, shell, or arbitrary script is unknown"

	case "kill", "pkill", "killall", "rm", "rmdir", "truncate", "chmod", "chown", "mkdir", "dd", "ln", "touch", "cp", "mv", "install":
		v, reason = VerdictMutating, "Command is explicitly mutating"

	case "systemctl":
		v, reason = classifySubcommand(args, map[string]ShellVerdict{
			"status": VerdictReadOnly, "show": VerdictReadOnly, "cat": VerdictReadOnly, "list-units": VerdictReadOnly, "is-enabled": VerdictReadOnly, "is-active": VerdictReadOnly,
			"start": VerdictMutating, "stop": VerdictMutating, "restart": VerdictMutating, "reload": VerdictMutating, "daemon-reload": VerdictMutating, "enable": VerdictMutating, "mask": VerdictMutating,
		})

	case "git":
		v, reason = classifyGit(args)

	case "bq":
		v, reason = classifyBQ(args)

	case "gcloud":
		v, reason = classifyGCloud(args)

	case "gh":
		v, reason = classifyGH(args)

	case "docker":
		v, reason = classifySubcommand(args, map[string]ShellVerdict{
			"ps": VerdictReadOnly, "logs": VerdictReadOnly, "inspect": VerdictReadOnly,
			"run": VerdictMutating, "exec": VerdictMutating, "rm": VerdictMutating, "build": VerdictMutating, "push": VerdictMutating, "pull": VerdictMutating, "rmi": VerdictMutating,
		})
		// Special case for docker compose
		if len(args) > 0 && args[0] == "compose" {
			v, reason = classifySubcommand(args[1:], map[string]ShellVerdict{
				"config": VerdictReadOnly, "logs": VerdictReadOnly, "ps": VerdictReadOnly,
				"up": VerdictMutating, "down": VerdictMutating, "build": VerdictMutating, "rm": VerdictMutating,
			})
		}

	case "kubectl":
		v, reason = classifySubcommand(args, map[string]ShellVerdict{
			"get": VerdictReadOnly, "describe": VerdictReadOnly, "logs": VerdictReadOnly, "top": VerdictReadOnly,
			"apply": VerdictMutating, "delete": VerdictMutating, "patch": VerdictMutating, "exec": VerdictMutating, "create": VerdictMutating, "replace": VerdictMutating,
		})

	case "apt", "apt-get", "yum", "dpkg", "dnf", "pacman", "zypper", "apk", "brew", "npm", "yarn", "pnpm", "pip", "pip3", "pipx", "gem", "cargo", "go":
		v, reason = classifySubcommand(args, map[string]ShellVerdict{
			"list": VerdictReadOnly, "search": VerdictReadOnly, "show": VerdictReadOnly, "info": VerdictReadOnly,
			"install": VerdictMutating, "remove": VerdictMutating, "upgrade": VerdictMutating, "update": VerdictMutating, "add": VerdictMutating, "get": VerdictMutating,
		})

	case "sed":
		if hasInPlaceFlag(args) {
			v, reason = VerdictMutating, "sed with in-place flag is mutating"
		} else {
			v, reason = VerdictReadOnly, ""
		}

	case "find":
		if hasFindMutatingFlag(args) {
			v, reason = VerdictMutating, "find with mutating flag (-exec, -delete, etc) is mutating"
		} else {
			v, reason = VerdictReadOnly, ""
		}

	case "curl":
		if hasCurlMutatingFlag(args) {
			v, reason = VerdictUnknown, "curl with data/upload flags is unknown/mutating"
		} else {
			v, reason = VerdictReadOnly, ""
		}

	case "wget":
		if hasFlag(args, "-O") {
			v, reason = VerdictMutating, "wget saving to output file is mutating"
		} else {
			v, reason = VerdictReadOnly, ""
		}

	case "nginx":
		if hasFlag(args, "-t") {
			v, reason = VerdictReadOnly, ""
		} else {
			v, reason = VerdictUnknown, "nginx command without -t validator flag"
		}
	case "sshd":
		if hasFlag(args, "-t") {
			v, reason = VerdictReadOnly, ""
		} else {
			v, reason = VerdictUnknown, "sshd command without -t validator flag"
		}
	case "apachectl":
		if len(args) > 0 && args[0] == "configtest" {
			v, reason = VerdictReadOnly, ""
		} else {
			v, reason = VerdictUnknown, "apachectl command without configtest"
		}
	case "named-checkconf", "unbound-checkconf", "postfix":
		if cmd == "postfix" && len(args) > 0 && args[0] == "check" {
			v, reason = VerdictReadOnly, ""
		} else if cmd != "postfix" {
			v, reason = VerdictReadOnly, ""
		} else {
			v, reason = VerdictUnknown, "postfix without check"
		}
	case "haproxy":
		if hasFlag(args, "-c") {
			v, reason = VerdictReadOnly, ""
		} else {
			v, reason = VerdictUnknown, "haproxy without -c validator flag"
		}
	case "visudo":
		if hasFlag(args, "-c") {
			v, reason = VerdictReadOnly, ""
		} else {
			v, reason = VerdictUnknown, "visudo without -c validator flag"
		}
	case "systemd-analyze":
		if len(args) > 0 && args[0] == "verify" {
			v, reason = VerdictReadOnly, ""
		} else {
			v, reason = VerdictUnknown, "systemd-analyze without verify"
		}

	case "psql", "mysql", "sqlite3":
		v, reason = classifySQL(args)

	case "yq":
		if hasInPlaceFlag(args) {
			v, reason = VerdictMutating, "yq with in-place flag is mutating"
		} else {
			v, reason = VerdictReadOnly, ""
		}

	case "sort", "base64":
		if hasOutputFileFlag(args) {
			v, reason = VerdictMutating, cmd+" writing to output file is mutating"
		} else {
			v, reason = VerdictReadOnly, ""
		}

	case "ls", "cat", "tail", "head", "less", "more", "grep", "rg", "ag", "ack", "stat", "file", "wc", "du", "df", "free", "uptime", "top", "htop", "ps", "pgrep", "netstat", "ss", "lsof", "ip", "ifconfig", "ping", "traceroute", "dig", "host", "nslookup", "whoami", "id", "groups", "pwd", "date", "cal", "echo", "printf", "dmesg", "journalctl", "test", "[",
		"jq", "cut", "tr", "diff", "cmp", "comm", "basename", "dirname", "realpath", "readlink", "which", "uname", "hostname", "tree", "sha256sum", "shasum", "md5", "md5sum", "strings", "column", "nl", "rev", "true", "false":
		v, reason = VerdictReadOnly, ""

	default:
		v, reason = VerdictUnknown, "Command not explicitly recognized as read-only"
	}

	if hasSudo && v == VerdictReadOnly {
		return VerdictUnknown, "sudo prefix requires interactive confirmation for inspection"
	}

	return v, reason
}

func classifySubcommand(args []string, actions map[string]ShellVerdict) (ShellVerdict, string) {
	if len(args) == 0 {
		return VerdictReadOnly, ""
	}
	subcmd := args[0]
	// If the first argument is a flag, ignore it for subcommand classification if possible,
	// but realistically many commands take flags before the subcommand.
	// For simplicity, we just scan args until we find a non-flag.
	for _, arg := range args {
		if !strings.HasPrefix(arg, "-") {
			subcmd = arg
			break
		}
	}

	if verdict, ok := actions[subcmd]; ok {
		if verdict == VerdictMutating {
			return VerdictMutating, "Mutating subcommand: " + subcmd
		}
		return VerdictReadOnly, ""
	}
	return VerdictUnknown, "Unknown subcommand: " + subcmd
}

func hasFindMutatingFlag(args []string) bool {
	for _, t := range args {
		if t == "-exec" || t == "-execdir" || t == "-delete" || t == "-ok" || t == "-okdir" {
			return true
		}
	}
	return false
}

func hasCurlMutatingFlag(args []string) bool {
	for i, t := range args {
		if t == "-X" && i+1 < len(args) && (strings.ToUpper(args[i+1]) != "GET" && strings.ToUpper(args[i+1]) != "HEAD" && strings.ToUpper(args[i+1]) != "OPTIONS") {
			return true
		}
		if strings.HasPrefix(t, "-X") && len(t) > 2 {
			method := strings.ToUpper(t[2:])
			if method != "GET" && method != "HEAD" && method != "OPTIONS" {
				return true
			}
		}
		if t == "-d" || t == "--data" || strings.HasPrefix(t, "--data-") || t == "--upload-file" || t == "-o" || t == "--output" || t == "-O" || t == "--remote-name" || t == "-T" {
			return true
		}
	}
	return false
}

func hasFlag(args []string, flag string) bool {
	for _, t := range args {
		if t == flag {
			return true
		}
	}
	return false
}

func classifySQL(args []string) (ShellVerdict, string) {
	// Look for -c, -e, or just passing a query inline.
	// We also need to check for -f or < file.
	query := ""
	for i, arg := range args {
		if arg == "-f" || arg == "--file" {
			return VerdictUnknown, "SQL script file contents cannot be verified"
		}
		// If using -c (psql) or -e (mysql)
		if (arg == "-c" || arg == "-e" || arg == "--command") && i+1 < len(args) {
			query = strings.Join(args[i+1:], " ")
			break
		}
		// In sqlite3, usually it's `sqlite3 db.sqlite "SELECT * FROM table"`
		if !strings.HasPrefix(arg, "-") && i > 0 { // Assume the rest is query
			query = strings.Join(args[i:], " ")
			break
		}
	}

	if query == "" {
		// Just interactive shell or unknown usage
		return VerdictUnknown, "No inline SQL query found to verify"
	}

	// Strip quotes
	query = strings.TrimSpace(query)
	query = strings.Trim(query, `"'`)
	query = strings.TrimSpace(query)

	upperQuery := strings.ToUpper(query)
	// Must begin with SELECT, SHOW, or EXPLAIN
	if !strings.HasPrefix(upperQuery, "SELECT") && !strings.HasPrefix(upperQuery, "SHOW") && !strings.HasPrefix(upperQuery, "EXPLAIN") {
		return VerdictUnknown, "SQL query does not start with SELECT, SHOW, or EXPLAIN"
	}

	if strings.Contains(upperQuery, "EXPLAIN ANALYZE") {
		return VerdictMutating, "EXPLAIN ANALYZE executes the statement"
	}

	mutatingKeywords := []string{"INSERT", "UPDATE", "DELETE", "DROP", "ALTER", "CREATE", "GRANT", "REVOKE", "TRUNCATE", "REPLACE", "MERGE", "INTO"}
	if kw := firstMutatingSQLKeyword(upperQuery, mutatingKeywords); kw != "" {
		return VerdictMutating, "SQL query contains mutating keyword: " + kw
	}

	return VerdictReadOnly, ""
}

func firstMutatingSQLKeyword(upperQuery string, keywords []string) string {
	for _, kw := range keywords {
		if strings.Contains(upperQuery, " "+kw+" ") || strings.Contains(upperQuery, "\t"+kw+" ") || strings.Contains(upperQuery, "\n"+kw+" ") || strings.HasPrefix(upperQuery, kw+" ") || strings.HasSuffix(upperQuery, " "+kw) {
			return kw
		}
	}
	return ""
}

func hasOutputFileFlag(args []string) bool {
	for _, t := range args {
		if t == "-o" || t == "--output" || strings.HasPrefix(t, "--output=") || (strings.HasPrefix(t, "-o") && len(t) > 2) {
			return true
		}
	}
	return false
}

// extractPositionals returns non-flag arguments in order while skipping value
// tokens consumed by flags named in valueFlags.
func extractPositionals(args []string, valueFlags map[string]bool) []string {
	var pos []string
	skipNext := false
	for i, arg := range args {
		if skipNext {
			skipNext = false
			continue
		}
		if arg == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if strings.HasPrefix(arg, "-") {
			if !strings.Contains(arg, "=") && valueFlags[arg] {
				skipNext = true
			}
			continue
		}
		pos = append(pos, arg)
	}
	return pos
}

func classifyGit(args []string) (ShellVerdict, string) {
	gitValueFlags := map[string]bool{
		"-C": true, "-c": true, "--git-dir": true, "--work-tree": true, "--namespace": true, "--super-prefix": true,
	}
	pos := extractPositionals(args, gitValueFlags)
	if len(pos) == 0 {
		return VerdictReadOnly, ""
	}
	subcmd := pos[0]
	// Preserve trailing args after the subcommand for branch/tag/config checks.
	var rest []string
	subIdx := -1
	skipNext := false
	for i, arg := range args {
		if skipNext {
			skipNext = false
			continue
		}
		if strings.HasPrefix(arg, "-") {
			if !strings.Contains(arg, "=") && gitValueFlags[arg] {
				skipNext = true
			}
			continue
		}
		subIdx = i
		break
	}
	if subIdx >= 0 && subIdx+1 < len(args) {
		rest = args[subIdx+1:]
	}

	switch subcmd {
	case "branch":
		return classifyGitBranch(rest)
	case "tag":
		return classifyGitTag(rest)
	case "config":
		return classifyGitConfig(rest)
	}

	actions := map[string]ShellVerdict{
		"status": VerdictReadOnly, "log": VerdictReadOnly, "diff": VerdictReadOnly, "show": VerdictReadOnly,
		"blame": VerdictReadOnly, "rev-parse": VerdictReadOnly, "describe": VerdictReadOnly, "ls-files": VerdictReadOnly,
		"ls-tree": VerdictReadOnly, "cat-file": VerdictReadOnly, "shortlog": VerdictReadOnly, "merge-base": VerdictReadOnly,
		"grep":     VerdictReadOnly,
		"checkout": VerdictMutating, "switch": VerdictMutating, "reset": VerdictMutating, "clean": VerdictMutating,
		"commit": VerdictMutating, "push": VerdictMutating, "pull": VerdictMutating, "fetch": VerdictMutating,
		"add": VerdictMutating, "rm": VerdictMutating, "mv": VerdictMutating, "merge": VerdictMutating,
		"rebase": VerdictMutating, "cherry-pick": VerdictMutating, "revert": VerdictMutating, "restore": VerdictMutating,
	}
	if verdict, ok := actions[subcmd]; ok {
		if verdict == VerdictMutating {
			return VerdictMutating, "Mutating git subcommand: " + subcmd
		}
		return VerdictReadOnly, ""
	}
	return VerdictUnknown, "Unknown subcommand: " + subcmd
}

func classifyGitBranch(args []string) (ShellVerdict, string) {
	valueFlags := map[string]bool{
		"--contains": true, "--no-contains": true, "--merged": true, "--no-merged": true,
		"--points-at": true, "--format": true, "--sort": true, "--color": true, "--abbrev": true,
	}
	var pos []string
	skipNext := false
	for _, a := range args {
		if skipNext {
			skipNext = false
			continue
		}
		if strings.HasPrefix(a, "-") {
			switch a {
			case "-d", "-D", "-m", "-M", "-c", "-C", "--delete", "--move", "--copy", "--unset-upstream", "-u", "--set-upstream-to":
				return VerdictMutating, "Mutating git branch flag: " + a
			}
			if strings.HasPrefix(a, "--set-upstream-to=") {
				return VerdictMutating, "Mutating git branch flag: " + a
			}
			if !strings.Contains(a, "=") && valueFlags[a] {
				skipNext = true
			}
			continue
		}
		pos = append(pos, a)
	}
	if len(pos) > 0 {
		return VerdictMutating, "git branch with positional argument creates a branch"
	}
	return VerdictReadOnly, ""
}

func classifyGitTag(args []string) (ShellVerdict, string) {
	hasList := false
	for _, a := range args {
		if a == "-d" || a == "--delete" || a == "-a" || a == "-s" || a == "-u" || a == "-f" || a == "--force" || a == "-m" || a == "-F" {
			return VerdictMutating, "Mutating git tag flag: " + a
		}
		if a == "-l" || a == "--list" {
			hasList = true
		}
	}
	if hasList || len(args) == 0 {
		return VerdictReadOnly, ""
	}
	if len(extractPositionals(args, map[string]bool{"--sort": true, "--contains": true, "--no-contains": true, "--merged": true, "--no-merged": true, "--points-at": true, "--format": true})) == 0 {
		return VerdictReadOnly, ""
	}
	return VerdictMutating, "git tag with name creates a tag"
}

func classifyGitConfig(args []string) (ShellVerdict, string) {
	hasReadFlag := false
	for _, a := range args {
		switch a {
		case "--unset", "--unset-all", "--replace-all", "--add",
			"--remove-section", "--rename-section", "-e", "--edit":
			return VerdictMutating, "Mutating git config flag: " + a
		case "--get", "--get-all", "--get-regexp", "--list", "-l":
			hasReadFlag = true
		}
	}
	if hasReadFlag {
		return VerdictReadOnly, ""
	}
	return VerdictUnknown, "git config without explicit read flag"
}

func classifyBQ(args []string) (ShellVerdict, string) {
	bqValueFlags := map[string]bool{
		"--project_id": true, "--format": true, "--location": true, "--max_rows": true,
		"--max_rows_per_request": true, "--job_id": true, "--dataset_id": true, "--apilog": true,
		"--use_legacy_sql": true, "--parameter": true, "--destination_table": true, "-n": true,
	}
	pos := extractPositionals(args, bqValueFlags)
	if len(pos) == 0 {
		return VerdictUnknown, "bq command without subcommand"
	}
	sub := pos[0]
	switch sub {
	case "ls", "show", "head", "version", "help":
		return VerdictReadOnly, ""
	case "mk", "rm", "cp", "load", "extract", "update", "insert", "cancel":
		return VerdictMutating, "Mutating bq subcommand: " + sub
	case "query":
		dryRun := false
		for _, a := range args {
			if a == "--destination_table" || strings.HasPrefix(a, "--destination_table=") ||
				a == "--replace" || a == "--append_table" {
				return VerdictMutating, "bq query writing to destination table is mutating"
			}
			if a == "--dry_run" || a == "--dry-run" || a == "--dry_run=true" || a == "--dry-run=true" {
				dryRun = true
			}
		}
		if len(pos) > 1 {
			upperSQL := strings.ToUpper(strings.Join(pos[1:], " "))
			if kw := firstMutatingSQLKeyword(upperSQL, []string{
				"INSERT", "UPDATE", "DELETE", "DROP", "ALTER", "CREATE", "MERGE", "TRUNCATE", "GRANT", "REVOKE",
			}); kw != "" {
				return VerdictMutating, "bq query contains mutating SQL keyword: " + kw
			}
		}
		if dryRun {
			return VerdictReadOnly, ""
		}
		return VerdictUnknown, "bq query requires confirmation unless --dry_run is set"
	default:
		return VerdictUnknown, "Unknown bq subcommand: " + sub
	}
}

func classifyGCloud(args []string) (ShellVerdict, string) {
	if hasFlag(args, "--version") {
		return VerdictReadOnly, ""
	}
	gcloudValueFlags := map[string]bool{
		"--project": true, "--zone": true, "--region": true, "--format": true, "--filter": true,
		"--account": true, "--configuration": true, "--impersonate-service-account": true,
		"--billing-project": true, "--limit": true, "--sort-by": true, "--page-size": true,
		"--flatten": true, "--verbosity": true,
	}
	pos := extractPositionals(args, gcloudValueFlags)
	if len(pos) == 0 {
		return VerdictUnknown, "gcloud command without subcommand"
	}
	// Never auto-run `gcloud auth ...` (e.g. print-access-token, login).
	if pos[0] == "auth" {
		return VerdictUnknown, "gcloud auth commands require explicit confirmation"
	}
	if pos[0] == "version" || pos[0] == "info" {
		return VerdictReadOnly, ""
	}
	if pos[0] == "init" {
		return VerdictMutating, "Mutating gcloud action: init"
	}
	readActions := map[string]bool{
		"list": true, "describe": true, "get-iam-policy": true, "get-value": true,
		"version": true, "info": true, "lookup": true, "read": true, "tail": true,
	}
	mutActions := map[string]bool{
		"create": true, "delete": true, "update": true, "set": true, "add": true, "remove": true,
		"deploy": true, "destroy": true, "start": true, "stop": true, "reset": true,
		"ssh": true, "scp": true, "copy": true, "cp": true, "mv": true, "rm": true, "rsync": true,
		"import": true, "export": true, "enable": true, "disable": true, "patch": true, "replace": true,
		"set-iam-policy": true, "add-iam-policy-binding": true, "remove-iam-policy-binding": true,
		"revoke": true, "login": true, "resize": true, "migrate": true, "restore": true,
		"submit": true, "run": true,
	}
	// Scan after pos[0] so top-level group names like `gcloud run services describe`
	// are not mistaken for verbs like `gcloud workflows run`.
	for _, tok := range pos[1:] {
		if mutActions[tok] {
			return VerdictMutating, "Mutating gcloud action: " + tok
		}
		if readActions[tok] {
			return VerdictReadOnly, ""
		}
	}
	return VerdictUnknown, "Unrecognized gcloud command"
}

func classifyGH(args []string) (ShellVerdict, string) {
	ghValueFlags := map[string]bool{
		"--repo": true, "-R": true, "--jq": true, "-q": true, "--template": true, "-t": true,
		"--hostname": true, "--limit": true, "-L": true, "--state": true, "--author": true,
		"--assignee": true, "--label": true, "--search": true, "-S": true, "--json": true,
	}
	pos := extractPositionals(args, ghValueFlags)
	if len(pos) == 0 {
		return VerdictUnknown, "gh command without subcommand"
	}
	if pos[0] == "status" || pos[0] == "search" {
		return VerdictReadOnly, ""
	}
	readResources := map[string]bool{
		"pr": true, "issue": true, "repo": true, "run": true, "release": true, "workflow": true, "label": true,
	}
	if readResources[pos[0]] && len(pos) >= 2 {
		switch pos[1] {
		case "list", "view", "diff", "checks", "status":
			return VerdictReadOnly, ""
		case "create", "delete", "edit", "merge", "close", "reopen", "comment", "review", "push", "clone", "rerun", "cancel":
			return VerdictMutating, "Mutating gh action: " + pos[0] + " " + pos[1]
		}
	}
	return VerdictUnknown, "Unrecognized gh command"
}
