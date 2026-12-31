package slash

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	stdpath "path"
	"path/filepath"
	"strings"
	"time"

	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/internal/tools"
)

// chatCommand returns the /chat command tree: conversation checkpoints
// (save/resume/load/delete), a Markdown/JSON export (share), and a last-request
// debug dump to file (debug). It is independent of /resume, which is left
// untouched.
func chatCommand() Command {
	tagComplete := func(deps Deps, argPrefix string) []string {
		if deps.Hooks == nil {
			return nil
		}
		tags, err := deps.Hooks.ListCheckpoints()
		if err != nil {
			return nil
		}
		return filterByPrefix(tags, argPrefix)
	}
	return Command{
		Name:        "chat",
		Description: "Manage conversation checkpoints, export the chat, and debug the last request",
		SubCommands: []Command{
			{
				Name:        "list",
				Description: "List saved checkpoints and recent sessions (pass --archived for archived chats)",
				Args:        "[--archived]",
				Handler:     handleChatList,
			},
			{
				Name:        "save",
				Description: "Save the current conversation as a named checkpoint",
				Args:        "<tag> [force]",
				Handler:     handleChatSave,
			},
			{
				Name:        "resume",
				Description: "Switch session or restore a checkpoint; no argument opens the menu",
				Args:        "[<n|id|tag>]",
				Interactive: true,
				Handler:     handleChatResume,
				ArgComplete: tagComplete,
				OptionalArg: true,
			},
			{
				Name:        "load",
				Description: "Alias for /chat resume",
				Args:        "[<n|id|tag>]",
				Interactive: true,
				Handler:     handleChatResume,
				ArgComplete: tagComplete,
				OptionalArg: true,
			},
			{
				Name:        "delete",
				Description: "Delete a saved checkpoint",
				Args:        "<tag>",
				Handler:     handleChatDelete,
				ArgComplete: tagComplete,
			},
			{
				Name:        "rename",
				Description: "Set the current session's title shown in session lists",
				Args:        "<title>",
				Handler:     handleChatRename,
			},
			{
				Name:        "archive",
				Description: "Archive the current chat or a listed session without deleting it",
				Args:        "[<n|id>]",
				OptionalArg: true,
				Handler:     handleChatArchive,
			},
			{
				Name:        "unarchive",
				Description: "Restore an archived session back to default lists",
				Args:        "[<n|id>]",
				OptionalArg: true,
				Handler:     handleChatUnarchive,
			},
			{
				Name:        "temp",
				Description: "Mark this chat temporary so it is deleted when you close it (works mid-turn)",
				MidTurn:     true,
				Handler:     handleChatTemp,
			},
			{
				Name:        "keep",
				Description: "Promote a temporary chat to a permanent saved chat (works mid-turn)",
				MidTurn:     true,
				Handler:     handleChatKeep,
			},
			{
				Name:        "fork",
				Description: "Copy the current conversation into a new session and switch to it",
				Handler:     handleChatFork,
			},
			{
				Name:        "debug",
				Description: "Write the most recent provider request to a JSON file (works mid-turn)",
				MidTurn:     true,
				Handler:     handleChatDebug,
			},
			{
				Name:        "share",
				Description: "Write the conversation to a Markdown or JSON file",
				Args:        "[<file.md|file.json>]",
				Handler:     handleChatShare,
			},
		},
		Handler: handleChatList,
	}
}

// filterByPrefix returns the entries of values that have argPrefix as a prefix.
func filterByPrefix(values []string, argPrefix string) []string {
	if argPrefix == "" {
		return values
	}
	out := make([]string, 0, len(values))
	for _, v := range values {
		if strings.HasPrefix(v, argPrefix) {
			out = append(out, v)
		}
	}
	return out
}

// handleChatList renders saved checkpoints followed by the project session list.
// Passing --archived lists only archived sessions for the current project.
func handleChatList(ctx *Context) Result {
	if ctx.Deps.Hooks == nil {
		return InfoResult("Chat commands unavailable.")
	}
	arg := strings.TrimSpace(ctx.Args)
	if arg == "--archived" || arg == "-a" {
		infos, err := ctx.Deps.Hooks.ListSessionsArchived()
		if err != nil {
			return ErrorResult(fmt.Errorf("could not list archived sessions: %w", err))
		}
		if len(infos) == 0 {
			return InfoResult("No archived sessions for this project.")
		}
		var b strings.Builder
		fmt.Fprintf(&b, "Archived sessions for this project (%d):\n\n", len(infos))
		for _, s := range infos {
			title := s.DisplayName
			if len(title) > 100 {
				title = title[:97] + "..."
			}
			idShort := s.ID
			if len(idShort) > 8 {
				idShort = idShort[:8]
			}
			fmt.Fprintf(&b, "  %d. %s (%s) [%s]\n",
				s.Index,
				title,
				session.FormatRelativeTime(s.LastUpdated),
				idShort,
			)
		}
		b.WriteString("\n  Unarchive with /chat unarchive <n|id>, or resume by ID with /chat resume <id>.")
		return InfoResult(b.String())
	}
	if arg != "" {
		return InfoResult("Usage: /chat list [--archived]")
	}
	var b strings.Builder
	b.WriteString("Checkpoints:\n")
	tags, err := ctx.Deps.Hooks.ListCheckpoints()
	switch {
	case err != nil:
		fmt.Fprintf(&b, "  (error listing checkpoints: %v)\n", err)
	case len(tags) == 0:
		b.WriteString("  (none)\n")
	default:
		for _, tag := range tags {
			fmt.Fprintf(&b, "  %s\n", tag)
		}
	}

	b.WriteString("\n")
	infos, err := ctx.Deps.Hooks.ListSessions()
	if err != nil {
		fmt.Fprintf(&b, "(could not list sessions: %v)", err)
	} else {
		b.WriteString(session.FormatSessionList(infos))
		if len(infos) > 0 {
			b.WriteString("  Switch with /chat resume <n>, or /chat resume for a menu.\n")
		}
	}
	return InfoResult(strings.TrimRight(b.String(), "\n"))
}

// normalizeCheckpointTag joins a multi-word name with dashes so "sglang
// testing" becomes the tag "sglang-testing". Checkpoint tags are filenames
// ("checkpoint-<tag>.jsonl") and are validated against [A-Za-z0-9._-], so a
// space can never be part of one; naming a checkpoint in two words is still a
// reasonable thing to type. Only whitespace is rewritten — any other illegal
// character is left alone so validation reports it instead of silently
// mangling the name into something the user did not ask for.
func normalizeCheckpointTag(args string) string {
	return strings.Join(strings.Fields(args), "-")
}

// isForceToken reports whether s is the overwrite flag.
func isForceToken(s string) bool {
	switch strings.ToLower(s) {
	case "force", "--force", "-f":
		return true
	}
	return false
}

// handleChatSave saves the current conversation as a named checkpoint. A
// trailing "force" (or "--force"/"-f") token overwrites an existing checkpoint;
// everything before it is the tag, joined with dashes.
func handleChatSave(ctx *Context) Result {
	if ctx.Deps.Hooks == nil {
		return InfoResult("Chat commands unavailable.")
	}
	fields := strings.Fields(ctx.Args)
	if len(fields) == 0 {
		return InfoResult("Usage: /chat save <tag> [force]")
	}
	// Only a trailing token is the flag. Scanning every token would eat the
	// word from a name like "my force checkpoint", and dropping the tokens it
	// did not recognize is what made "/chat save sglang testing" save "sglang".
	overwrite := len(fields) > 1 && isForceToken(fields[len(fields)-1])
	if overwrite {
		fields = fields[:len(fields)-1]
	}
	tag := normalizeCheckpointTag(strings.Join(fields, " "))
	path, err := ctx.Deps.Hooks.SaveCheckpoint(tag, overwrite)
	if err != nil {
		return ErrorResult(err)
	}
	msg := fmt.Sprintf("Saved checkpoint %q → %s", tag, path)
	if isAllDigits(tag) {
		// /chat resume checks checkpoint tags before session indexes, so an
		// all-digit tag would hide the session with that index from /chat resume <n>.
		msg += fmt.Sprintf("\nNote: a numeric tag shadows session #%s in /chat resume; use a name to avoid that.", tag)
	}
	return InfoResult(msg)
}

// isAllDigits reports whether s is a non-empty run of ASCII digits. Such a tag
// is also a valid session index, which is why checkpoint-first resolution makes
// it shadow that index.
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

// handleChatResume switches the live session. With no argument it opens the
// session/checkpoint menu. With an argument it restores a checkpoint when the
// argument names one, and otherwise switches to the project session it names
// (index from /chat list, or full id). Checkpoints win on a clash so existing
// `/chat resume <tag>` usage keeps its meaning. Also serves /chat load.
func handleChatResume(ctx *Context) Result {
	if ctx.Deps.Hooks == nil {
		return InfoResult("Chat commands unavailable.")
	}
	// Normalize the same way save does, so a name typed in two words resumes
	// the checkpoint it created.
	ref := normalizeCheckpointTag(ctx.Args)
	if ref == "" {
		return DialogResult(DialogSessionPick)
	}
	if isCheckpointTag(ctx.Deps.Hooks, ref) {
		summary, history, err := ctx.Deps.Hooks.ResumeCheckpoint(ctx.Ctx, ref)
		return restoredResult(summary, history, err)
	}
	summary, history, err := ctx.Deps.Hooks.ResumeSession(ctx.Ctx, ref)
	if err != nil {
		if _, ok := errors.AsType[*session.ErrInvalidSessionIdentifier](err); ok || errors.Is(err, session.ErrNoSessions) {
			return ErrorResult(fmt.Errorf("no checkpoint or session matches %q (see /chat list, or /chat resume for the menu)", ref))
		}
		return ErrorResult(err)
	}
	return restoredResult(summary, history, nil)
}

// isCheckpointTag reports whether ref names a saved checkpoint. A listing error
// is treated as "no checkpoints" so a broken checkpoints dir cannot block
// switching sessions.
func isCheckpointTag(hooks Hooks, ref string) bool {
	tags, err := hooks.ListCheckpoints()
	if err != nil {
		return false
	}
	for _, tag := range tags {
		if tag == ref {
			return true
		}
	}
	return false
}

// restoredResult renders a completed restore: the summary line, and the restored
// conversation replacing the visible scrollback.
func restoredResult(summary string, history []provider.Message, err error) Result {
	if err != nil {
		return ErrorResult(err)
	}
	res := InfoResult(summary)
	res.ClearScrollback = true
	res.Scrollback = conversationScrollback(history)
	return res
}

// conversationScrollback maps restored history into role-tagged scrollback
// entries, skipping turns that carry no visible text (e.g. tool-only model
// turns and tool responses).
func conversationScrollback(history []provider.Message) []ScrollbackEntry {
	entries := make([]ScrollbackEntry, 0, len(history))
	for _, msg := range history {
		text := messageText(msg)
		if strings.TrimSpace(text) == "" {
			continue
		}
		role := ScrollUser
		if msg.Role == provider.RoleModel {
			role = ScrollAssistant
		}
		entries = append(entries, ScrollbackEntry{Role: role, Text: text})
	}
	return entries
}

// messageText joins the text parts of a message, dropping tool-call and
// tool-response parts which are not meaningful as restored scrollback.
func messageText(msg provider.Message) string {
	var parts []string
	for _, p := range msg.Parts {
		if p.Text != "" {
			parts = append(parts, p.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// handleChatDelete deletes a saved checkpoint.
func handleChatDelete(ctx *Context) Result {
	if ctx.Deps.Hooks == nil {
		return InfoResult("Chat commands unavailable.")
	}
	tag := normalizeCheckpointTag(ctx.Args)
	if tag == "" {
		return InfoResult("Usage: /chat delete <tag>")
	}
	if err := ctx.Deps.Hooks.DeleteCheckpoint(tag); err != nil {
		return ErrorResult(err)
	}
	return InfoResult(fmt.Sprintf("Deleted checkpoint %q", tag))
}

// sessionTitleMaxRunes caps a session title so it can never bloat a JSONL
// metadata line.
const sessionTitleMaxRunes = 80

// handleChatRename sets the current session's title. The title is sanitized
// (trimmed, control characters stripped, length-capped) so it can never corrupt
// a JSONL metadata line.
func handleChatRename(ctx *Context) Result {
	if ctx.Deps.Hooks == nil {
		return InfoResult("Chat commands unavailable.")
	}
	title, err := sanitizeSessionTitle(ctx.Args)
	if err != nil {
		return ErrorResult(err)
	}
	if err := ctx.Deps.Hooks.RenameSession(title); err != nil {
		return ErrorResult(err)
	}
	return InfoResult(fmt.Sprintf("Session renamed to %q", title))
}

// handleChatArchive archives the current chat (no arg) or a listed session.
// Archiving the current chat sets CloseSession so multi-session hosts (daemon
// and GUI) close it immediately while standalone TUI leaves it open with a note.
func handleChatArchive(ctx *Context) Result {
	if ctx.Deps.Hooks == nil {
		return InfoResult("Chat commands unavailable.")
	}
	isCurrent, label, err := ctx.Deps.Hooks.ArchiveSession(strings.TrimSpace(ctx.Args), true)
	if err != nil {
		return ErrorResult(err)
	}
	if isCurrent {
		res := InfoResult("Archived.")
		res.CloseSession = true
		return res
	}
	return InfoResult(fmt.Sprintf("Archived session %q.", label))
}

// handleChatUnarchive restores an archived chat back to default session lists.
func handleChatUnarchive(ctx *Context) Result {
	if ctx.Deps.Hooks == nil {
		return InfoResult("Chat commands unavailable.")
	}
	isCurrent, label, err := ctx.Deps.Hooks.ArchiveSession(strings.TrimSpace(ctx.Args), false)
	if err != nil {
		return ErrorResult(err)
	}
	if isCurrent {
		return InfoResult("Unarchived this session.")
	}
	return InfoResult(fmt.Sprintf("Unarchived session %q.", label))
}

// handleChatTemp marks the active chat temporary so it is deleted on close.
func handleChatTemp(ctx *Context) Result {
	if ctx.Deps.Hooks == nil {
		return InfoResult("Chat commands unavailable.")
	}
	if err := ctx.Deps.Hooks.SetTemporary(true); err != nil {
		return ErrorResult(err)
	}
	return InfoResult("This chat will be deleted when you close it.")
}

// handleChatKeep promotes a temporary chat to a normal saved chat.
func handleChatKeep(ctx *Context) Result {
	if ctx.Deps.Hooks == nil {
		return InfoResult("Chat commands unavailable.")
	}
	if err := ctx.Deps.Hooks.SetTemporary(false); err != nil {
		return ErrorResult(err)
	}
	return InfoResult("This chat is now permanent and will be kept when you close it.")
}

// handleChatFork copies the current conversation into a new session and
// switches the recorder onto it, reporting the new session id.
func handleChatFork(ctx *Context) Result {
	if ctx.Deps.Hooks == nil {
		return InfoResult("Chat commands unavailable.")
	}
	newID, _, err := ctx.Deps.Hooks.ForkSession()
	if err != nil {
		return ErrorResult(err)
	}
	return InfoResult(fmt.Sprintf("Forked session → new session %s (recording continues there)", newID))
}

// sanitizeSessionTitle validates and cleans a session title: it must be
// non-empty after trimming, is capped at sessionTitleMaxRunes, and has newlines
// and control characters stripped so it can never corrupt a JSONL line.
func sanitizeSessionTitle(raw string) (string, error) {
	t := strings.TrimSpace(raw)
	// Strip newlines and control characters.
	var b strings.Builder
	b.Grow(len(t))
	for _, r := range t {
		if r == '\n' || r == '\r' || (r < 0x20 && r != ' ') || r == 0x7f {
			continue
		}
		b.WriteRune(r)
	}
	t = strings.TrimSpace(b.String())
	if t == "" {
		return "", fmt.Errorf("session title cannot be empty: /chat rename <title>")
	}
	runes := []rune(t)
	if len(runes) > sessionTitleMaxRunes {
		t = string(runes[:sessionTitleMaxRunes])
	}
	return t, nil
}

// handleChatDebug writes the most recent provider request to a JSON file in the
// working directory and reports the path.
func handleChatDebug(ctx *Context) Result {
	if ctx.Deps.Hooks == nil {
		return InfoResult("Chat commands unavailable.")
	}
	path, err := ctx.Deps.Hooks.WriteRequestDebug()
	if err != nil {
		return ErrorResult(err)
	}
	return InfoResult(fmt.Sprintf("Wrote last request to %s", path))
}

// handleChatShare writes the current conversation to a Markdown (default) or
// JSON file inside the workspace. The output path is constrained to the
// workspace root to prevent writing outside the project boundary.
func handleChatShare(ctx *Context) Result {
	if ctx.Deps.Hooks == nil {
		return InfoResult("Chat commands unavailable.")
	}
	rawName := strings.TrimSpace(ctx.Args)
	autoNamed := rawName == ""
	stem := "sagittarius-conversation-" + time.Now().Format("20060102-150405")
	name := rawName
	if autoNamed {
		name = stem + ".json"
	}

	ext := strings.ToLower(stdpath.Ext(strings.ReplaceAll(name, `\`, "/")))
	if ext != ".md" && ext != ".json" {
		return ErrorResult(fmt.Errorf("invalid file format %q: only .md and .json are supported", ext))
	}

	history, err := ctx.Deps.Hooks.CurrentHistory()
	if err != nil {
		return ErrorResult(err)
	}
	if len(history) == 0 {
		return InfoResult("No conversation found to share.")
	}

	workDir := ctx.Deps.Hooks.WorkDir()
	host := ctx.Deps.Hooks.WorkspaceHost()
	if host == nil {
		host = tools.LocalHost{}
	}

	var target string
	if autoNamed {
		for i := 1; i <= maxAutoShareCollisions; i++ {
			candidateName := stem + ".json"
			if i > 1 {
				candidateName = fmt.Sprintf("%s-%d.json", stem, i)
			}
			candidate, rErr := resolveSharePath(workDir, candidateName)
			if rErr != nil {
				return ErrorResult(rErr)
			}
			_, statErr := host.Stat(candidate)
			if errors.Is(statErr, fs.ErrNotExist) {
				target = candidate
				break
			}
			if statErr != nil {
				return ErrorResult(fmt.Errorf("write conversation: %w", statErr))
			}
		}
		if target == "" {
			return ErrorResult(fmt.Errorf("write conversation: too many existing %s*.json files", stem))
		}
	} else {
		target, err = resolveSharePath(workDir, name)
		if err != nil {
			return ErrorResult(err)
		}
		switch info, statErr := host.Stat(target); {
		case statErr == nil:
			if info.IsDir() {
				return ErrorResult(fmt.Errorf("write conversation: %q is a directory", target))
			}
			return ErrorResult(fmt.Errorf("write conversation: file %q already exists; choose a different path", target))
		case !errors.Is(statErr, fs.ErrNotExist):
			return ErrorResult(fmt.Errorf("write conversation: %w", statErr))
		}
	}

	var data []byte
	if ext == ".json" {
		data, err = json.MarshalIndent(history, "", "  ")
		if err != nil {
			return ErrorResult(fmt.Errorf("marshal conversation: %w", err))
		}
	} else {
		data = []byte(renderConversationMarkdown(history))
	}

	if err := host.WriteFile(target, data, 0o600); err != nil {
		return ErrorResult(fmt.Errorf("write conversation: %w", err))
	}
	return InfoResult(fmt.Sprintf("Wrote conversation to %s", target))
}

const maxAutoShareCollisions = 99

// resolveSharePath resolves name against workDir and rejects any path that
// escapes the workspace root. Remote POSIX roots (/...) are resolved with
// slash semantics even on Windows clients. When workDir is empty (no runner)
// the cleaned name is returned as-is, written relative to the current directory.
func resolveSharePath(workDir, name string) (string, error) {
	if workDir == "" {
		return filepath.Clean(name), nil
	}
	if filepath.Separator != '/' && strings.HasPrefix(workDir, "/") {
		cleanRoot := stdpath.Clean(workDir)
		if strings.Contains(name, `\`) {
			return "", fmt.Errorf("refusing to write %q outside the workspace", name)
		}
		target := name
		if !strings.HasPrefix(target, "/") {
			target = stdpath.Join(cleanRoot, target)
		} else {
			target = stdpath.Clean(target)
		}
		if target == cleanRoot || !strings.HasPrefix(target, cleanRoot+"/") {
			return "", fmt.Errorf("refusing to write %q outside the workspace", name)
		}
		return target, nil
	}
	cleanRoot := filepath.Clean(workDir)
	target := name
	if !filepath.IsAbs(target) {
		target = filepath.Join(cleanRoot, target)
	}
	target = filepath.Clean(target)
	rel, err := filepath.Rel(cleanRoot, target)
	if err != nil {
		return "", fmt.Errorf("resolve share path: %w", err)
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("refusing to write %q outside the workspace", name)
	}
	return target, nil
}

// renderConversationMarkdown renders the conversation history as Markdown,
// emitting user and assistant turns with fenced blocks for tool calls and
// their results.
func renderConversationMarkdown(history []provider.Message) string {
	var b strings.Builder
	b.WriteString("# Conversation\n\n")
	for _, msg := range history {
		switch msg.Role {
		case provider.RoleModel:
			b.WriteString("## Assistant\n\n")
		default:
			b.WriteString("## You\n\n")
		}
		for _, part := range msg.Parts {
			writeMarkdownPart(&b, part)
		}
		b.WriteString("\n")
	}
	return b.String()
}

// writeMarkdownPart renders a single message part: text verbatim, tool calls and
// tool results as labelled fenced JSON blocks.
func writeMarkdownPart(b *strings.Builder, part provider.Part) {
	if part.Text != "" {
		b.WriteString(part.Text)
		b.WriteString("\n\n")
	}
	if part.FunctionCall != nil {
		fmt.Fprintf(b, "```tool call: %s\n%s\n```\n\n",
			part.FunctionCall.Name, compactJSON(part.FunctionCall.Args))
	}
	if part.FunctionResponse != nil {
		fmt.Fprintf(b, "```tool result: %s\n%s\n```\n\n",
			part.FunctionResponse.Name, compactJSON(part.FunctionResponse.Response))
	}
}

// compactJSON marshals v to compact JSON, falling back to a Go-syntax rendering
// when marshalling fails so the export never silently drops content.
func compactJSON(v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%v", v)
	}
	return string(data)
}
