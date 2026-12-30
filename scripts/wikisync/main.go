// Command wikisync compiles user-facing Markdown documentation under docs/
// into a flat GitHub Wiki tree (Home.md, _Sidebar.md, _Footer.md, and topic
// pages) with verified, fence-safe link rewriting.
//
// docs/ in the main repository remains the single source of truth. Running
// `go test ./scripts/wikisync/...` validates manifest completeness and every
// relative link across docs/ on every PR before changes merge.
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

const (
	defaultRepoURL = "https://github.com/undeadindustries/sagittarius"
	defaultBranch  = "master"
	docsImagesDir  = "docs/images"
)

// wikiPage describes one docs/ Markdown source mapped to a flat GitHub Wiki page.
type wikiPage struct {
	Section string // Sidebar section heading.
	Source  string // Repo-relative slash path, e.g. "docs/desktop.md".
	Slug    string // Wiki filename without .md, e.g. "Desktop-App".
	Title   string // Human-readable sidebar and Home link label.
	Summary string // One-line description rendered on Home.md.
}

// sectionOrder defines the exact display order of sidebar and Home sections.
var sectionOrder = []string{
	"Getting Started",
	"Providers & Auth",
	"Modes & Workflows",
	"Tools, Remote & Integrations",
	"Reference & Automation",
}

// wikiManifest is the authoritative list of docs/ pages published to the Wiki.
// Every Markdown file under docs/ (outside docs/plans/) must appear either here
// or in excludedDocs; unit tests enforce this invariant.
var wikiManifest = []wikiPage{
	// Getting Started
	{
		Section: "Getting Started",
		Source:  "docs/desktop.md",
		Slug:    "Desktop-App",
		Title:   "Desktop App",
		Summary: "macOS, Linux, and Windows GUI, Files explorer, CodeMirror editor, Changes review, and shortcuts.",
	},
	{
		Section: "Getting Started",
		Source:  "docs/terminal-and-keyboard.md",
		Slug:    "Terminal-and-Keyboard",
		Title:   "Terminal & Keyboard",
		Summary: "Bubble Tea TUI shortcuts, screen layouts, mouse selection, and OSC 52 copy over SSH.",
	},
	{
		Section: "Getting Started",
		Source:  "docs/home-directory.md",
		Slug:    "Home-Directory",
		Title:   "Home Directory & Config",
		Summary: "~/.sagittarius layout, credential storage, and Chat > Project > Global settings merge rules.",
	},
	{
		Section: "Getting Started",
		Source:  "docs/tui-themes.md",
		Slug:    "TUI-Themes",
		Title:   "TUI Themes",
		Summary: "Default and greyscale themes, NO_COLOR support, and terminal presentation options.",
	},

	// Providers & Auth
	{
		Section: "Providers & Auth",
		Source:  "docs/vertex-ai.md",
		Slug:    "Vertex-AI",
		Title:   "Vertex AI & Model Garden",
		Summary: "Pay-as-you-go Google Cloud Vertex AI and serverless Model Garden partner models.",
	},
	{
		Section: "Providers & Auth",
		Source:  "docs/gemini-enterprise.md",
		Slug:    "Gemini-Enterprise",
		Title:   "Gemini Enterprise",
		Summary: "Per-seat Discovery Engine :streamAssist setup with human OAuth or Workforce Identity ADC.",
	},

	// Modes & Workflows
	{
		Section: "Modes & Workflows",
		Source:  "docs/interaction-modes.md",
		Slug:    "Interaction-Modes",
		Title:   "Interaction Modes & Team Lead",
		Summary: "agent, plan, ask, debug, Team Lead multi-project coordination, and Orchestrator routing.",
	},
	{
		Section: "Modes & Workflows",
		Source:  "docs/system-prompts.md",
		Slug:    "System-Prompts",
		Title:   "System Prompts & Personas",
		Summary: "Built-in personas, full and lite variants, custom prompts, and per-chat scope.",
	},
	{
		Section: "Modes & Workflows",
		Source:  "docs/subagents.md",
		Slug:    "Subagents",
		Title:   "Subagents",
		Summary: "Research, coding, and review subagents, write leases, and batch review.",
	},
	{
		Section: "Modes & Workflows",
		Source:  "docs/working-memory.md",
		Slug:    "Working-Memory",
		Title:   "Working Memory & Search",
		Summary: "Session scratchpad, MEMORY.md separation, and full-text session search.",
	},
	{
		Section: "Modes & Workflows",
		Source:  "docs/snapshots-and-undo.md",
		Slug:    "Snapshots-and-Undo",
		Title:   "Snapshots, Diff & Undo",
		Summary: "Pre-write file snapshots, /diff inspection, and /undo rollback.",
	},
	{
		Section: "Modes & Workflows",
		Source:  "docs/code-quality.md",
		Slug:    "Code-Quality",
		Title:   "Code Quality & Diagnostics",
		Summary: "Post-write project checks, scoped linter feedback, and LSP diagnostics.",
	},

	// Tools, Remote & Integrations
	{
		Section: "Tools, Remote & Integrations",
		Source:  "docs/shell-execution.md",
		Slug:    "Shell-Execution",
		Title:   "Shell Execution & PTY",
		Summary: "Interactive PTY shell, Tab stdin forwarding, and background process management.",
	},
	{
		Section: "Tools, Remote & Integrations",
		Source:  "docs/web-tools.md",
		Slug:    "Web-Tools",
		Title:   "Web Search & Fetch",
		Summary: "google_web_search backends (Gemini, Brave, DuckDuckGo) and SSRF-safe web_fetch.",
	},
	{
		Section: "Tools, Remote & Integrations",
		Source:  "docs/tools/mcp-server.md",
		Slug:    "MCP-Servers",
		Title:   "MCP Servers & OAuth",
		Summary: "Stdio, Streamable HTTP, and SSE MCP servers with native OAuth 2.1 + PKCE.",
	},
	{
		Section: "Tools, Remote & Integrations",
		Source:  "docs/hooks.md",
		Slug:    "Hooks",
		Title:   "Lifecycle Hooks",
		Summary: "BeforeTool and AfterTool hooks, trust fingerprints, and host placement.",
	},
	{
		Section: "Tools, Remote & Integrations",
		Source:  "docs/remote.md",
		Slug:    "Remote-Workspaces",
		Title:   "Remote Workspaces (SSH & IAP)",
		Summary: "OpenSSH and Google Cloud IAP workspaces, binary provisioning, and sudo elevation.",
	},
	{
		Section: "Tools, Remote & Integrations",
		Source:  "docs/tcp-listener.md",
		Slug:    "TCP-mTLS-Listener",
		Title:   "TCP + mTLS Listener",
		Summary: "Opt-in mutual TLS 1.3 daemon listener, local CA enrollment, and capability tiers.",
	},
	{
		Section: "Tools, Remote & Integrations",
		Source:  "docs/google-chat.md",
		Slug:    "Google-Chat-Bridge",
		Title:   "Google Chat Bridge",
		Summary: "Daemon-managed 1:1 Google Chat DM bridge for live chats and Team Lead sessions.",
	},

	// Reference & Automation
	{
		Section: "Reference & Automation",
		Source:  "docs/reference/commands.md",
		Slug:    "Commands-and-Flags",
		Title:   "Commands & Flags",
		Summary: "Complete slash command tree, CLI flags, and daemon subcommands.",
	},
	{
		Section: "Reference & Automation",
		Source:  "docs/reference/settings.md",
		Slug:    "Settings-Reference",
		Title:   "Settings Reference",
		Summary: "Every settings.json key, default value, and Global vs. Project scope rule.",
	},
	{
		Section: "Reference & Automation",
		Source:  "docs/agent-testing.md",
		Slug:    "Agent-Testing",
		Title:   "Headless Scripting & Testing",
		Summary: "Headless -p / --slash automation, stream-json output, and E2E testing.",
	},
	{
		Section: "Reference & Automation",
		Source:  "docs/trajectory-analysis.md",
		Slug:    "Trajectory-Analysis",
		Title:   "Trajectory Analysis (ATIF)",
		Summary: "Harbor ATIF v1.7 trajectory export, validation, and diagnostic analysis.",
	},
	{
		Section: "Reference & Automation",
		Source:  "docs/benchmarks.md",
		Slug:    "Benchmarks",
		Title:   "Harbor Benchmarks",
		Summary: "Running isolated multi-arm Harbor evaluation trials.",
	},
	{
		Section: "Reference & Automation",
		Source:  "docs/protocol/v2.md",
		Slug:    "Protocol-v2",
		Title:   "Daemon & ToolHost Protocol v2",
		Summary: "NDJSON JSON-RPC 2.0 wire specification for daemon clients and remote proxies.",
	},
}

// excludedDocs lists Markdown files under docs/ intentionally kept repo-only.
// Links to these files from Wiki pages are rewritten to canonical GitHub blob URLs.
var excludedDocs = map[string]bool{
	"docs/PARITY_CHECKLIST.md":               true,
	"docs/lite-prompt-ab.md":                 true,
	"docs/skills/verify-after-edit/SKILL.md": true,
}

// options configures a single wikisync run.
type options struct {
	RepoRoot string
	DocsDir  string
	OutDir   string
	RepoURL  string
	Branch   string
	Check    bool
}

// buildResult holds all rendered Wiki pages and static image copies in memory
// so dry-run checks and filesystem writes share the exact same pipeline.
type buildResult struct {
	Pages  map[string]string // filename (e.g. "Desktop-App.md") -> Markdown contents
	Assets map[string][]byte // output-relative path (e.g. "images/hero.png") -> bytes
}

func main() {
	var opts options
	flag.StringVar(&opts.RepoRoot, "repo-root", ".", "repository root directory")
	flag.StringVar(&opts.DocsDir, "docs", "docs", "docs directory relative to repo-root (or absolute)")
	flag.StringVar(&opts.OutDir, "out", "", "output directory for generated Wiki files (required unless -check)")
	flag.StringVar(&opts.RepoURL, "repo-url", defaultRepoURL, "canonical GitHub repository URL")
	flag.StringVar(&opts.Branch, "branch", defaultBranch, "default Git branch for fallback blob/tree links")
	flag.BoolVar(&opts.Check, "check", false, "validate manifest and links without writing output")
	flag.Parse()

	if err := run(opts); err != nil {
		fmt.Fprintf(os.Stderr, "wikisync: %v\n", err)
		os.Exit(1)
	}
}

func run(opts options) error {
	if !opts.Check && strings.TrimSpace(opts.OutDir) == "" {
		return errors.New("must specify -out <dir> or -check")
	}

	res, err := compileWiki(opts, wikiManifest, excludedDocs)
	if err != nil {
		return err
	}
	if opts.Check {
		return nil
	}
	return syncOutputDir(opts.OutDir, res)
}

func compileWiki(opts options, manifest []wikiPage, excluded map[string]bool) (*buildResult, error) {
	if opts.RepoRoot == "" {
		return nil, errors.New("repo-root is required")
	}
	repoURL := strings.TrimRight(strings.TrimSpace(opts.RepoURL), "/")
	if repoURL == "" {
		repoURL = defaultRepoURL
	}
	branch := strings.TrimSpace(opts.Branch)
	if branch == "" {
		branch = defaultBranch
	}

	docsRel, err := resolveDocsRel(opts.RepoRoot, opts.DocsDir)
	if err != nil {
		return nil, err
	}

	root, err := os.OpenRoot(opts.RepoRoot)
	if err != nil {
		return nil, fmt.Errorf("open repo root %q: %w", opts.RepoRoot, err)
	}
	defer func() { _ = root.Close() }() // read-only root handle

	slugBySource, err := indexManifest(manifest)
	if err != nil {
		return nil, err
	}

	if err := verifyDocsCoverage(root, docsRel, slugBySource, excluded); err != nil {
		return nil, err
	}

	res := &buildResult{
		Pages:  make(map[string]string, len(manifest)+3),
		Assets: make(map[string][]byte),
	}

	rc := rewriteContext{
		root:         root,
		slugBySource: slugBySource,
		repoURL:      repoURL,
		branch:       branch,
		assets:       res.Assets,
	}

	for _, page := range manifest {
		raw, err := readRootFile(root, page.Source)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", page.Source, err)
		}
		body := stripLeadingH1(normalizeNewlines(string(raw)))
		rewritten, err := rewriteMarkdownLinks(body, page.Source, &rc)
		if err != nil {
			return nil, fmt.Errorf("rewrite links in %s: %w", page.Source, err)
		}
		header := fmt.Sprintf("> Source: [`%s`](%s/blob/%s/%s)\n\n", page.Source, repoURL, branch, page.Source)
		res.Pages[page.Slug+".md"] = header + strings.TrimLeft(rewritten, "\n")
	}

	// Copy any static images under docs/images/ even if referenced by Home/README.
	if err := collectStaticImages(root, res.Assets); err != nil {
		return nil, err
	}

	res.Pages["Home.md"] = renderHome(manifest, repoURL)
	res.Pages["_Sidebar.md"] = renderSidebar(manifest)
	res.Pages["_Footer.md"] = renderFooter(repoURL, branch)

	return res, nil
}

func resolveDocsRel(repoRoot, docsDir string) (string, error) {
	if docsDir == "" {
		return "docs", nil
	}
	if filepath.IsAbs(docsDir) {
		absRoot, err := filepath.Abs(repoRoot)
		if err != nil {
			return "", fmt.Errorf("abs repo root: %w", err)
		}
		rel, err := filepath.Rel(absRoot, docsDir)
		if err != nil {
			return "", fmt.Errorf("rel docs dir: %w", err)
		}
		rel = filepath.ToSlash(rel)
		if rel == ".." || strings.HasPrefix(rel, "../") {
			return "", fmt.Errorf("docs dir %q escapes repo root %q", docsDir, repoRoot)
		}
		return path.Clean(rel), nil
	}
	cleaned := path.Clean(filepath.ToSlash(docsDir))
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", fmt.Errorf("docs dir %q escapes repo root", docsDir)
	}
	return cleaned, nil
}

func indexManifest(manifest []wikiPage) (map[string]string, error) {
	slugBySource := make(map[string]string, len(manifest))
	seenSlugs := map[string]string{
		"Home":     "(generated)",
		"_Sidebar": "(generated)",
		"_Footer":  "(generated)",
	}
	validSections := make(map[string]bool, len(sectionOrder))
	for _, s := range sectionOrder {
		validSections[s] = true
	}

	for _, page := range manifest {
		if !validSections[page.Section] {
			return nil, fmt.Errorf("page %q uses unknown section %q", page.Source, page.Section)
		}
		src := path.Clean(page.Source)
		if prev, dup := slugBySource[src]; dup {
			return nil, fmt.Errorf("duplicate manifest source %q (slugs %q and %q)", src, prev, page.Slug)
		}
		if page.Slug == "" || strings.Contains(page.Slug, "/") || strings.HasSuffix(page.Slug, ".md") {
			return nil, fmt.Errorf("invalid wiki slug %q for %q", page.Slug, src)
		}
		if prev, dup := seenSlugs[page.Slug]; dup {
			return nil, fmt.Errorf("duplicate wiki slug %q (%s and %s)", page.Slug, prev, src)
		}
		slugBySource[src] = page.Slug
		seenSlugs[page.Slug] = src
	}
	return slugBySource, nil
}

func verifyDocsCoverage(root *os.Root, docsRel string, slugBySource map[string]string, excluded map[string]bool) error {
	var unmapped []string
	err := fs.WalkDir(root.FS(), docsRel, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if p == path.Join(docsRel, "plans") || p == path.Join(docsRel, "images") {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(strings.ToLower(p), ".md") {
			return nil
		}
		if _, ok := slugBySource[p]; ok {
			return nil
		}
		if excluded[p] {
			return nil
		}
		unmapped = append(unmapped, p)
		return nil
	})
	if err != nil {
		return fmt.Errorf("walk %s: %w", docsRel, err)
	}
	if len(unmapped) > 0 {
		slices.Sort(unmapped)
		return fmt.Errorf("unmapped Markdown files under %s (add to wikiManifest or excludedDocs): %s", docsRel, strings.Join(unmapped, ", "))
	}
	return nil
}

func collectStaticImages(root *os.Root, assets map[string][]byte) error {
	if _, err := root.Stat(docsImagesDir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("stat %s: %w", docsImagesDir, err)
	}
	return fs.WalkDir(root.FS(), docsImagesDir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return walkErr
		}
		data, err := readRootFile(root, p)
		if err != nil {
			return fmt.Errorf("read image %s: %w", p, err)
		}
		rel := strings.TrimPrefix(p, docsImagesDir+"/")
		assets[path.Join("images", rel)] = data
		return nil
	})
}

func readRootFile(root *os.Root, rel string) ([]byte, error) {
	f, err := root.Open(rel)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }() // read-only file handle
	return io.ReadAll(f)
}

func normalizeNewlines(s string) string {
	return strings.ReplaceAll(s, "\r\n", "\n")
}

// stripLeadingH1 removes a top-level `# Title` heading (and one immediately
// following blank line) because GitHub Wiki renders the page title as an H1.
func stripLeadingH1(s string) string {
	first, rest, hasNL := strings.Cut(s, "\n")
	if !strings.HasPrefix(first, "# ") {
		return s
	}
	if !hasNL {
		return ""
	}
	if strings.TrimSpace(rest) == "" {
		return ""
	}
	if strings.HasPrefix(rest, "\n") {
		return rest[1:]
	}
	return rest
}

type rewriteContext struct {
	root         *os.Root
	slugBySource map[string]string
	repoURL      string
	branch       string
	assets       map[string][]byte
}

// rewriteMarkdownLinks rewrites relative Markdown links outside fenced code
// blocks and inline backtick code spans.
func rewriteMarkdownLinks(content, srcRepoPath string, rc *rewriteContext) (string, error) {
	lines := strings.Split(content, "\n")
	var out strings.Builder
	out.Grow(len(content) + 256)

	var fenceChar byte
	var fenceLen int

	for i, line := range lines {
		if i > 0 {
			out.WriteByte('\n')
		}

		if fenceLen > 0 {
			out.WriteString(line)
			if isClosingFence(line, fenceChar, fenceLen) {
				fenceChar = 0
				fenceLen = 0
			}
			continue
		}

		if ch, n := openingFence(line); n > 0 {
			fenceChar = ch
			fenceLen = n
			out.WriteString(line)
			continue
		}

		rewritten, err := rewriteLineLinks(line, srcRepoPath, rc)
		if err != nil {
			return "", fmt.Errorf("line %d: %w", i+1, err)
		}
		out.WriteString(rewritten)
	}
	return out.String(), nil
}

func openingFence(line string) (byte, int) {
	i := 0
	for i < len(line) && i < 3 && line[i] == ' ' {
		i++
	}
	if i >= len(line) || (line[i] != '`' && line[i] != '~') {
		return 0, 0
	}
	ch := line[i]
	j := i
	for j < len(line) && line[j] == ch {
		j++
	}
	n := j - i
	if n < 3 {
		return 0, 0
	}
	// Per CommonMark, backtick fence info strings cannot contain backticks.
	if ch == '`' && strings.IndexByte(line[j:], '`') >= 0 {
		return 0, 0
	}
	return ch, n
}

func isClosingFence(line string, ch byte, minLen int) bool {
	i := 0
	for i < len(line) && i < 3 && line[i] == ' ' {
		i++
	}
	j := i
	for j < len(line) && line[j] == ch {
		j++
	}
	if j-i < minLen {
		return false
	}
	return strings.Trim(line[j:], " \t") == ""
}

func rewriteLineLinks(line, srcRepoPath string, rc *rewriteContext) (string, error) {
	var out strings.Builder
	out.Grow(len(line))

	for i := 0; i < len(line); {
		// Preserve inline code spans verbatim.
		if line[i] == '`' {
			end := consumeCodeSpan(line, i)
			out.WriteString(line[i:end])
			i = end
			continue
		}

		// Skip escaped characters outside code spans.
		if line[i] == '\\' && i+1 < len(line) {
			out.WriteString(line[i : i+2])
			i += 2
			continue
		}

		if line[i] == '[' {
			labelEnd := findClosingBracket(line, i)
			if labelEnd > i && labelEnd+1 < len(line) && line[labelEnd+1] == '(' {
				destEnd := findClosingParen(line, labelEnd+1)
				if destEnd > labelEnd+1 {
					rawInner := line[labelEnd+2 : destEnd]
					newInner, err := rewriteLinkDestination(rawInner, srcRepoPath, rc)
					if err != nil {
						return "", err
					}
					out.WriteString(line[i : labelEnd+2])
					out.WriteString(newInner)
					out.WriteByte(')')
					i = destEnd + 1
					continue
				}
			}
		}

		out.WriteByte(line[i])
		i++
	}
	return out.String(), nil
}

func consumeCodeSpan(s string, start int) int {
	n := 0
	for start+n < len(s) && s[start+n] == '`' {
		n++
	}
	i := start + n
	for i < len(s) {
		if s[i] == '`' {
			run := 0
			for i+run < len(s) && s[i+run] == '`' {
				run++
			}
			if run == n {
				return i + run
			}
			i += run
			continue
		}
		i++
	}
	return start + n
}

func findClosingBracket(s string, start int) int {
	depth := 0
	for i := start; i < len(s); {
		switch s[i] {
		case '\\':
			i += 2
			continue
		case '`':
			i = consumeCodeSpan(s, i)
			continue
		case '[':
			depth++
		case ']':
			depth--
			if depth == 0 {
				return i
			}
		}
		i++
	}
	return -1
}

func findClosingParen(s string, start int) int {
	depth := 0
	inAngle := false
	for i := start; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
			continue
		case '<':
			if depth == 1 {
				inAngle = true
			}
		case '>':
			inAngle = false
		case '(':
			if !inAngle {
				depth++
			}
		case ')':
			if !inAngle {
				depth--
				if depth == 0 {
					return i
				}
			}
		}
	}
	return -1
}

func rewriteLinkDestination(rawInner, srcRepoPath string, rc *rewriteContext) (string, error) {
	trimmed := strings.TrimSpace(rawInner)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") {
		return rawInner, nil
	}

	dest, suffix := splitDestAndTitle(trimmed)
	wrappedAngle := strings.HasPrefix(dest, "<") && strings.HasSuffix(dest, ">")
	if wrappedAngle {
		dest = dest[1 : len(dest)-1]
	}

	if hasURIScheme(dest) {
		return rawInner, nil
	}

	targetPath, frag, hasFrag := strings.Cut(dest, "#")
	if targetPath == "" {
		return rawInner, nil
	}

	srcDir := path.Dir(srcRepoPath)
	resolved := path.Clean(path.Join(srcDir, targetPath))
	if resolved == ".." || strings.HasPrefix(resolved, "../") || strings.HasPrefix(resolved, "/") {
		return "", fmt.Errorf("relative link %q escapes repository root", dest)
	}

	info, err := rc.root.Stat(resolved)
	if err != nil {
		return "", fmt.Errorf("broken relative link %q (resolved %q): %w", dest, resolved, err)
	}

	var rewritten string
	switch {
	case rc.slugBySource[resolved] != "":
		rewritten = rc.slugBySource[resolved]
	case !info.IsDir() && strings.HasPrefix(resolved, docsImagesDir+"/"):
		relImg := strings.TrimPrefix(resolved, docsImagesDir+"/")
		outKey := path.Join("images", relImg)
		if _, exists := rc.assets[outKey]; !exists {
			data, err := readRootFile(rc.root, resolved)
			if err != nil {
				return "", fmt.Errorf("read linked image %q: %w", resolved, err)
			}
			rc.assets[outKey] = data
		}
		rewritten = outKey
	case info.IsDir():
		rewritten = fmt.Sprintf("%s/tree/%s/%s", rc.repoURL, rc.branch, resolved)
	default:
		rewritten = fmt.Sprintf("%s/blob/%s/%s", rc.repoURL, rc.branch, resolved)
	}

	if hasFrag {
		rewritten += "#" + frag
	}
	if wrappedAngle {
		rewritten = "<" + rewritten + ">"
	}
	return rewritten + suffix, nil
}

func splitDestAndTitle(trimmed string) (dest, suffix string) {
	if strings.HasPrefix(trimmed, "<") {
		if end := strings.IndexByte(trimmed, '>'); end > 0 {
			return trimmed[:end+1], trimmed[end+1:]
		}
	}
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] == ' ' || trimmed[i] == '\t' {
			return trimmed[:i], trimmed[i:]
		}
	}
	return trimmed, ""
}

func hasURIScheme(dest string) bool {
	colon := strings.IndexByte(dest, ':')
	if colon <= 0 {
		return false
	}
	for i := 0; i < colon; i++ {
		c := dest[i]
		isLetter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		isDigit := c >= '0' && c <= '9'
		if i == 0 && !isLetter {
			return false
		}
		if !isLetter && !isDigit && c != '+' && c != '-' && c != '.' {
			return false
		}
	}
	return true
}

func renderHome(manifest []wikiPage, repoURL string) string {
	var b strings.Builder
	b.WriteString("Welcome to the **Sagittarius** documentation. Sagittarius is a native Go AI coding and systems-administration agent with a Bubble Tea TUI, a native Wails v3 Desktop app, OpenSSH/IAP remote workspaces, multi-provider Orchestrator routing, and Team Lead coordination.\n\n")
	b.WriteString("> All Wiki pages are generated automatically from [`docs/`](" + repoURL + "/tree/master/docs). Open pull requests against `docs/` rather than editing Wiki pages directly.\n\n")

	bySection := groupBySection(manifest)
	for _, section := range sectionOrder {
		pages := bySection[section]
		if len(pages) == 0 {
			continue
		}
		fmt.Fprintf(&b, "## %s\n\n", section)
		for _, p := range pages {
			fmt.Fprintf(&b, "- **[%s](%s):** %s\n", p.Title, p.Slug, p.Summary)
		}
		b.WriteByte('\n')
	}
	return strings.TrimRight(b.String(), "\n") + "\n"
}

func renderSidebar(manifest []wikiPage) string {
	var b strings.Builder
	b.WriteString("**[Home](Home)**\n\n")

	bySection := groupBySection(manifest)
	for _, section := range sectionOrder {
		pages := bySection[section]
		if len(pages) == 0 {
			continue
		}
		fmt.Fprintf(&b, "### %s\n", section)
		for _, p := range pages {
			fmt.Fprintf(&b, "- [%s](%s)\n", p.Title, p.Slug)
		}
		b.WriteByte('\n')
	}
	return strings.TrimRight(b.String(), "\n") + "\n"
}

func renderFooter(repoURL, branch string) string {
	return fmt.Sprintf(
		"[Repository](%s) · [Releases](%s/releases) · [Source Docs (`docs/`)](%s/tree/%s/docs) · [Security](%s/blob/%s/SECURITY.md) · [Issues](%s/issues)\n",
		repoURL, repoURL, repoURL, branch, repoURL, branch, repoURL,
	)
}

func groupBySection(manifest []wikiPage) map[string][]wikiPage {
	grouped := make(map[string][]wikiPage, len(sectionOrder))
	for _, p := range manifest {
		grouped[p.Section] = append(grouped[p.Section], p)
	}
	return grouped
}

// syncOutputDir writes rendered pages and assets into outDir, pruning stale
// top-level *.md files and images/ while preserving .git metadata.
func syncOutputDir(outDir string, res *buildResult) error {
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return fmt.Errorf("create output dir %q: %w", outDir, err)
	}

	entries, err := os.ReadDir(outDir)
	if err != nil {
		return fmt.Errorf("read output dir %q: %w", outDir, err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == ".git" {
			continue
		}
		if !entry.IsDir() && strings.HasSuffix(strings.ToLower(name), ".md") {
			if _, keep := res.Pages[name]; !keep {
				if err := os.Remove(filepath.Join(outDir, name)); err != nil {
					return fmt.Errorf("remove stale page %q: %w", name, err)
				}
			}
		}
		if entry.IsDir() && name == "images" {
			if err := os.RemoveAll(filepath.Join(outDir, name)); err != nil {
				return fmt.Errorf("reset images dir: %w", err)
			}
		}
	}

	pageNames := make([]string, 0, len(res.Pages))
	for name := range res.Pages {
		pageNames = append(pageNames, name)
	}
	slices.Sort(pageNames)
	for _, name := range pageNames {
		if err := writeFileIfChanged(filepath.Join(outDir, name), []byte(res.Pages[name])); err != nil {
			return fmt.Errorf("write %s: %w", name, err)
		}
	}

	assetNames := make([]string, 0, len(res.Assets))
	for name := range res.Assets {
		assetNames = append(assetNames, name)
	}
	slices.Sort(assetNames)
	for _, rel := range assetNames {
		dst := filepath.Join(outDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return fmt.Errorf("mkdir for asset %s: %w", rel, err)
		}
		if err := writeFileIfChanged(dst, res.Assets[rel]); err != nil {
			return fmt.Errorf("write asset %s: %w", rel, err)
		}
	}
	return nil
}

func writeFileIfChanged(dst string, want []byte) error {
	if existing, err := os.ReadFile(dst); err == nil && bytes.Equal(existing, want) {
		return nil
	}
	return os.WriteFile(dst, want, 0o644)
}
