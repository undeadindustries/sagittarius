package bubbletea

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/charmbracelet/lipgloss"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/ui"
	"github.com/undeadindustries/sagittarius/internal/ui/theme"
)

// logoLines is the compact Sagittarius launch banner: an arrow in flight (the
// archer's motif) above the spaced wordmark. Original art — not a port of the
// fork's Gemini logos.
var logoLines = []string{
	"     · ✦ ·",
	"  »»»»»»———➤",
	"  S A G I T T A R I U S",
}

// logoGradient is a light→deep purple ramp applied per logo line in color mode.
var logoGradient = []string{"#D7AFFF", "#9B7EDE", "#6C5CE7"}

// welcomeTips mirrors the fork Tips component: the few commands a new user needs.
var welcomeTips = []string{
	"/help for a list of commands",
	"/providers and /models to choose your endpoint and model",
	"/mode or Ctrl+Shift+M to switch interaction modes",
	"Be specific in your requests for the best results",
}

// welcomeText composes the launch banner: ASCII logo, version, optional active
// provider/model line, tips, and any startup notice. The banner and tips are
// independently gated by ui.hideBanner / ui.hideTips.
func welcomeText(opts ui.Options, th theme.Theme) string {
	var sections []string

	if !opts.HideBanner {
		sections = append(sections, renderLogo(opts, th))
	} else {
		sections = append(sections, renderPlainTitle(opts, th))
	}

	if status := strings.TrimSpace(opts.InitialStatus.Left); status != "" {
		sections = append(sections, th.Secondary.Render(status))
	}

	if !opts.HideTips {
		sections = append(sections, renderTips(th))
	}

	if line := renderContextualHints(opts, th); line != "" {
		sections = append(sections, line)
	}

	if line := renderLoadedMemory(opts, th); line != "" {
		sections = append(sections, line)
	}

	if opts.Notice != "" {
		sections = append(sections, th.Warning.Render(opts.Notice))
	}

	return strings.Join(sections, "\n\n") + "\n\n"
}

// renderLoadedMemory reports which AGENTS.md and MEMORY.md files were loaded
// into the system instruction. It returns "" when none were loaded.
func renderLoadedMemory(opts ui.Options, th theme.Theme) string {
	if len(opts.LoadedMemoryFiles) == 0 {
		return ""
	}
	shortened := make([]string, 0, len(opts.LoadedMemoryFiles))
	for _, p := range opts.LoadedMemoryFiles {
		shortened = append(shortened, shortenMemoryPath(p, opts.WorkDir))
	}
	agentsCount, memoryCount := countLoadedFileKinds(opts.LoadedMemoryFiles)
	var summary string
	switch {
	case agentsCount > 0 && memoryCount == 0:
		summary = fmt.Sprintf("%d AGENTS.md %s", agentsCount, plural(agentsCount, "file", "files"))
	case agentsCount == 0 && memoryCount > 0:
		summary = fmt.Sprintf("%d memory %s", memoryCount, plural(memoryCount, "file", "files"))
	default:
		summary = fmt.Sprintf("%d AGENTS.md + %d memory", agentsCount, memoryCount)
	}
	line := fmt.Sprintf("Loaded %s: %s", summary, strings.Join(shortened, ", "))
	return th.Secondary.Render(line)
}

// shortenMemoryPath renders an absolute memory path compactly: remote SSH
// global paths become "<host>:~/.sagittarius/…", paths under workDir become
// "./…", and paths under the home directory become "~/…"; otherwise the
// absolute path is returned unchanged.
func shortenMemoryPath(p, workDir string) string {
	if rest, ok := strings.CutPrefix(p, "ssh://"); ok {
		if slash := strings.IndexByte(rest, '/'); slash > 0 {
			hostID := rest[:slash]
			remotePath := rest[slash:]
			if _, tail, found := strings.Cut(remotePath, "/.sagittarius/"); found && tail != "" {
				return hostID + ":~/.sagittarius/" + tail
			}
			return hostID + ":" + remotePath
		}
	}
	if cwd := strings.TrimSpace(workDir); cwd != "" {
		if rel, err := filepath.Rel(cwd, p); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			if rel == "." {
				return "."
			}
			return "./" + rel
		}
	}
	if home, err := config.ResolveHome(); err == nil && home != "" && strings.HasPrefix(p, home+string(os.PathSeparator)) {
		return "~" + p[len(home):]
	}
	if home, err := os.UserHomeDir(); err == nil && strings.HasPrefix(p, home+string(os.PathSeparator)) {
		return "~" + p[len(home):]
	}
	return p
}

func renderLogo(opts ui.Options, th theme.Theme) string {
	var b strings.Builder
	for i, line := range logoLines {
		style := th.Title
		if th.Colored && i < len(logoGradient) {
			style = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(logoGradient[i]))
		}
		b.WriteString(style.Render(line))
		b.WriteString("\n")
	}
	b.WriteString(renderVersionLine(opts, th))
	return strings.TrimRight(b.String(), "\n")
}

func renderPlainTitle(opts ui.Options, th theme.Theme) string {
	title := opts.BannerTitle
	if title == "" {
		title = "Sagittarius"
	}
	return th.Title.Render(title) + "  " + renderVersionLine(opts, th)
}

func renderVersionLine(opts ui.Options, th theme.Theme) string {
	if opts.Version == "" {
		return th.Secondary.Render("the archer's CLI")
	}
	return th.Secondary.Render(opts.Version + " · the archer's CLI")
}

func renderTips(th theme.Theme) string {
	var b strings.Builder
	b.WriteString(th.Accent.Render("Tips for getting started:"))
	for _, tip := range welcomeTips {
		b.WriteString("\n")
		b.WriteString(th.Secondary.Render("  • " + tip))
	}
	return b.String()
}

// renderContextualHints renders startup hints that apply only in specific
// states — a resume line only when something is resumable, a rename nudge only
// when the session has content but no title. It returns "" when neither applies
// so constant "tips you cannot use right now" never crowd the banner.
func renderContextualHints(opts ui.Options, th theme.Theme) string {
	var lines []string
	if hint := strings.TrimSpace(opts.ResumeHint); hint != "" {
		lines = append(lines, "Resume a previous conversation: "+hint)
	}
	if opts.RenameNudge {
		lines = append(lines, "Name this session for easier recall: /chat rename <title>")
	}
	if len(lines) == 0 {
		return ""
	}
	var b strings.Builder
	for i, l := range lines {
		if i > 0 {
			b.WriteString("\n")
		}
		b.WriteString(th.Secondary.Render(l))
	}
	return b.String()
}
