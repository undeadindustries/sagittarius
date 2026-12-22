// Command sagittarius is the Sagittarius CLI — a Go port of the gemini-cli fork.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/undeadindustries/sagittarius/internal/agent"
	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/credentials"
	"github.com/undeadindustries/sagittarius/internal/engine"
	gcapi "github.com/undeadindustries/sagittarius/internal/googlechat"
	"github.com/undeadindustries/sagittarius/internal/launcher"
	"github.com/undeadindustries/sagittarius/internal/modes"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/remote"
	"github.com/undeadindustries/sagittarius/internal/selfupdate"
	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/internal/slash"
	"github.com/undeadindustries/sagittarius/internal/storage"
	"github.com/undeadindustries/sagittarius/internal/toolhost"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/internal/trajectory"
	"github.com/undeadindustries/sagittarius/internal/ui"
	"github.com/undeadindustries/sagittarius/internal/ui/bubbletea"
	"github.com/undeadindustries/sagittarius/internal/ui/googlechat"
	"github.com/undeadindustries/sagittarius/internal/ui/hub"
	"github.com/undeadindustries/sagittarius/internal/version"
	"github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

// outputFormat controls the headless output encoding.
type outputFormat string

const (
	outputFormatText       outputFormat = "text"
	outputFormatJSON       outputFormat = "json"
	outputFormatStreamJSON outputFormat = "stream-json"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) > 0 && args[0] == "daemon" {
		return runDaemonCommand(args[1:])
	}
	if len(args) > 0 && args[0] == "proxy" {
		return runProxyCommand(args[1:])
	}
	if len(args) > 0 && args[0] == "remote" {
		return runRemoteCommand(args[1:])
	}
	if len(args) > 0 && args[0] == "tls" {
		return runClientTLSCommand(args[1:])
	}
	if len(args) > 0 && args[0] == "attach" {
		return runAttachCommand(args[1:])
	}
	if len(args) > 0 && args[0] == "version" {
		return runVersionCommand(args[1:])
	}
	forceSubcmdGUI := false
	if len(args) > 0 && args[0] == "gui" {
		forceSubcmdGUI = true
		args = args[1:]
	}

	args = normalizeResumeArgs(args)

	fs := flag.NewFlagSet("sagittarius", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.Usage = func() {
		out := fs.Output()
		// Best-effort stderr usage output.
		_, _ = fmt.Fprintln(out, `Usage:
  sagittarius [flags] [prompt]
  sagittarius <subcommand> [args]

Subcommands:
  gui       Open a session in the Sagittarius desktop GUI
  daemon    Manage the per-user background daemon (run, status, stop, install, uninstall, bridge, tls)
  remote    Manage SSH and GCP IAP remote host profiles
  attach    Attach the terminal UI to a running daemon session
  tls       Manage client mTLS identities for remote daemons
  proxy     Run the workspace-confined remote ToolHost server over stdio
  version   Print build version information

Flags:`)
		fs.PrintDefaults()
	}

	showVersion := fs.Bool("version", false, "print version and exit")
	showVersionShort := fs.Bool("v", false, "print version and exit")
	daemonProtocol := fs.Bool(strings.TrimPrefix(client.DaemonProtocolFlag, "--"), false, "print the daemon protocol version this binary serves and exit (used by the desktop app to vet the CLI)")
	selfUpdate := fs.Bool("self-update", false, "download and install the latest update, then exit")
	skipDaemonNotify := fs.Bool("skip-daemon-notify", false, "skip notifying the background daemon after --self-update (used by interactive sudo handoff)")
	screenReader := fs.Bool("screen-reader", false, "plain terminal mode for screen readers (reduced TUI)")
	screenFlag := fs.String("screen", "", "terminal layout for this run: fullscreen|inline|auto (default: ui.screen, or fullscreen)")
	prompt := fs.String("prompt", "", "non-interactive prompt; writes streamed text to stdout")
	promptShort := fs.String("p", "", "shorthand for --prompt")
	modelFlag := fs.String("model", "", "override active provider model")
	modelShort := fs.String("m", "", "shorthand for --model")
	debug := fs.Bool("debug", false, "enable debug logging")
	debugShort := fs.Bool("d", false, "shorthand for --debug")
	logVerbose := fs.Bool("log-verbose", false, "log the full chat (every request sent to the model, every response, and every tool result) to ~/.sagittarius/logs/chat-verbose-<session>.log; independent of --debug, rarely needed outside bug reports")

	// Approval policy (fork-aligned) and Sagittarius interaction mode overrides.
	approvalModeFlag := fs.String("approval-mode", "", "tool approval policy: default|autoEdit|yolo")
	yoloFlag := fs.Bool("yolo", false, "auto-approve all tools (shorthand for --approval-mode=yolo)")
	yoloShort := fs.Bool("y", false, "shorthand for --yolo")
	modeFlag := fs.String("mode", "", "interaction mode for this run: agent|plan|ask|debug")
	slashFlag := fs.String("slash", "", "run a single slash command headlessly (e.g. \"/mode show\", \"/diff\") and exit")

	// Phase 13: session management flags.
	resumeFlag := fs.String("resume", "", "resume a session by id, index, or 'latest' (omit value for latest)")
	resumeShort := fs.String("r", "", "shorthand for --resume")
	attachFlag := fs.String("attach", "", "attach TUI to the per-user daemon session by id or 'latest' (omit value for latest)")
	tlsFlag := fs.String("tls", "", "connect to a remote daemon TCP+mTLS listener (host:port; requires --identity)")
	identityFlag := fs.String("identity", "", "client TLS identity name under ~/.sagittarius/client-tls/<name> (used with --tls)")
	tlsServerNameFlag := fs.String("tls-server-name", "", "override TLS SNI server name when using --tls")
	sshFlag := fs.String("ssh", "", "open a remote workspace over SSH: <profile-or-host>[:/abs/path]")
	proxyBinaryFlag := fs.String("proxy-binary", "", "local cross-compiled sagittarius binary to upload when provisioning a remote host")
	tuiFlag := fs.Bool("tui", false, "force interactive terminal UI mode (override GUI auto-launch)")
	guiFlag := fs.Bool("gui", false, "open session in the Sagittarius desktop GUI")
	newWindowFlag := fs.Bool("new-window", false, "open project (or --resume chat) in its own desktop GUI window")
	listSessions := fs.Bool("list-sessions", false, "list available sessions for the current project and exit")
	archivedFlag := fs.Bool("archived", false, "with --list-sessions, list archived sessions instead of active ones")
	tempFlag := fs.Bool("temp", false, "start a temporary chat that is deleted when you close it (cannot combine with --resume)")
	deleteSession := fs.String("delete-session", "", "delete a session by id or index and exit")
	outputFmt := fs.String("output-format", "text", "headless output format: text|json|stream-json")
	worktreeFlag := fs.String("worktree", "", "start in an isolated git worktree (not yet implemented; requires experimental.worktrees: true in settings)")
	worktreeShort := fs.String("w", "", "shorthand for --worktree")
	readOnlyFlag := fs.Bool("read-only", false, "force the agent into a read-only inspection posture")
	googleChatFlag := fs.Bool("google-chat", false, "attach Google Chat bridge alongside TUI")
	googleChatOnlyFlag := fs.Bool("google-chat-only", false, "run headless Google Chat bridge without TUI")

	// ATIF trajectory export and analysis flags.
	exportAtifFlag := fs.String("export-atif", "", "export a session as an ATIF v1.7 trajectory by session ID, index, or 'latest'")
	atifOutFlag := fs.String("atif-out", "", "destination path for ATIF trajectory export (default: stdout for --export-atif, or file with -p)")
	analyzeTrajectoryFlag := fs.String("analyze-trajectory", "", "analyze an ATIF trajectory file or session ID for efficiency and failure patterns")
	compareFlag := fs.String("compare", "", "compare the trajectory from --analyze-trajectory against a second trajectory file")
	noRedactFlag := fs.Bool("no-redact", false, "disable automatic secret redaction during ATIF export")

	// Benchmark isolation and per-session subagent overrides.
	isolatedFlag := fs.Bool("isolated", false, "clean-room benchmark mode: keep configured providers/credentials, but skip global/ancestor AGENTS.md, MEMORY.md, user skills, MCP servers, and global hooks")
	subagentsFlag := fs.String("subagents", "", "override enabled subagent classes for this session without editing settings.json: none, all, or comma-separated research,coding,review (unlisted classes off)")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	// Answer the capability probe before any filesystem side effect so the
	// probe stays cheap and pure.
	if *daemonProtocol {
		fmt.Println(protocol.ProtocolVersion)
		return 0
	}

	// Ensure the global home (~/.sagittarius) exists on first run. Best-effort:
	// a failure here should not block --version or interactive use.
	if _, err := storage.EnsureGlobalHome(); err != nil {
		slog.Warn("could not create sagittarius home directory", "error", err)
	}

	if *showVersion || *showVersionShort {
		fmt.Println(version.String())
		return 0
	}

	if *debug || *debugShort {
		slog.SetLogLoggerLevel(slog.LevelDebug)
	}

	// Resolve the process working directory once at CLI entry; every downstream
	// helper and engine.OpenSession receives the explicit path.
	workDir, cwdErr := os.Getwd()

	var sshTarget *remote.ResolvedTarget
	sessionWorkspaceKey := workDir
	if strings.TrimSpace(*sshFlag) != "" {
		resolved, err := resolveCLISSHTarget(*sshFlag, *proxyBinaryFlag)
		if err != nil {
			fmt.Fprintln(os.Stderr, "sagittarius:", err)
			return 2
		}
		sshTarget = &resolved
		sessionWorkspaceKey = resolved.Workspace.Key()
	}

	// Worktree flag: stub — check experimental gate but don't execute.
	worktree := strings.TrimSpace(*worktreeFlag)
	if worktree == "" {
		worktree = strings.TrimSpace(*worktreeShort)
	}
	if worktree != "" {
		return runWorktreeStub(workDir, worktree)
	}

	// --list-sessions: print and exit.
	if *listSessions {
		return runListSessions(sessionWorkspaceKey, cwdErr, *archivedFlag)
	}

	// --delete-session: delete and exit.
	if *deleteSession != "" {
		return runDeleteSession(sessionWorkspaceKey, cwdErr, *deleteSession)
	}

	// --export-atif: export session trajectory and exit.
	if *exportAtifFlag != "" {
		return runExportATIF(sessionWorkspaceKey, cwdErr, *exportAtifFlag, *atifOutFlag, !*noRedactFlag)
	}

	// --analyze-trajectory: analyze ATIF trajectory and exit.
	if *analyzeTrajectoryFlag != "" {
		return runAnalyzeTrajectory(sessionWorkspaceKey, cwdErr, *analyzeTrajectoryFlag, *compareFlag, outputFormat(strings.ToLower(strings.TrimSpace(*outputFmt))))
	}

	query := strings.TrimSpace(*prompt)
	if query == "" {
		query = strings.TrimSpace(*promptShort)
	}
	// With --new-window, a positional argument specifies the local project
	// directory to open (e.g. `sagittarius --new-window /path/to/repo`) rather
	// than a headless prompt.
	if *newWindowFlag && query == "" && fs.NArg() > 0 {
		if fs.NArg() > 1 {
			fmt.Fprintln(os.Stderr, "sagittarius: --new-window accepts at most one project directory path")
			return 2
		}
		if sshTarget != nil {
			fmt.Fprintln(os.Stderr, "sagittarius: --new-window with --ssh takes the remote path in --ssh host:/path, not as a positional argument")
			return 2
		}
		rawPath := strings.TrimSpace(fs.Arg(0))
		targetPath := rawPath
		if !filepath.IsAbs(targetPath) && workDir != "" {
			targetPath = filepath.Join(workDir, targetPath)
		}
		absPath, err := filepath.Abs(targetPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "sagittarius: invalid --new-window path %q: %v\n", rawPath, err)
			return 2
		}
		info, err := os.Stat(absPath)
		if err != nil || !info.IsDir() {
			fmt.Fprintf(os.Stderr, "sagittarius: --new-window path %q is not an existing directory\n", rawPath)
			return 2
		}
		workDir = absPath
		cwdErr = nil
	} else if query == "" && fs.NArg() > 0 {
		// Support positional argument as prompt (e.g. sagittarius "hello").
		query = strings.TrimSpace(fs.Arg(0))
	}

	modelOverride := strings.TrimSpace(*modelFlag)
	if modelOverride == "" {
		modelOverride = strings.TrimSpace(*modelShort)
	}

	resume := strings.TrimSpace(*resumeFlag)
	if resume == "" {
		resume = strings.TrimSpace(*resumeShort)
	}
	if *tempFlag {
		switch {
		case resume != "":
			fmt.Fprintln(os.Stderr, "sagittarius: cannot use --temp together with --resume")
			return 2
		case strings.TrimSpace(*attachFlag) != "" || strings.TrimSpace(*tlsFlag) != "":
			fmt.Fprintln(os.Stderr, "sagittarius: cannot use --temp together with --attach or --tls (start a temporary chat from the attached client)")
			return 2
		case *guiFlag || forceSubcmdGUI || *newWindowFlag:
			fmt.Fprintln(os.Stderr, "sagittarius: cannot use --temp together with --gui or --new-window (use File -> New Temporary Chat in the app)")
			return 2
		}
	}

	// Resolve approval policy: --yolo/-y is shorthand for --approval-mode=yolo and
	// the two cannot be combined (matches fork config validation).
	yolo := *yoloFlag || *yoloShort
	approvalMode := agent.ApprovalDefault
	if yolo && strings.TrimSpace(*approvalModeFlag) != "" {
		fmt.Fprintln(os.Stderr, "sagittarius: cannot use both --yolo and --approval-mode together (use --approval-mode=yolo)")
		return 2
	}
	if yolo {
		approvalMode = agent.ApprovalYolo
	} else if raw := strings.TrimSpace(*approvalModeFlag); raw != "" {
		parsed, err := agent.ParseApprovalMode(raw)
		if err != nil {
			fmt.Fprintln(os.Stderr, "sagittarius:", err)
			return 2
		}
		approvalMode = parsed
	}

	// Resolve optional interaction-mode override. When unset, buildRunner falls
	// back to sagittarius.defaultMode (then agent).
	var modeOverride *modes.Mode
	if raw := strings.TrimSpace(*modeFlag); raw != "" {
		parsed, err := modes.ParseMode(raw)
		if err != nil {
			fmt.Fprintln(os.Stderr, "sagittarius:", err)
			return 2
		}
		modeOverride = &parsed
	}

	// Normalise output format.
	fmt_ := outputFormat(strings.ToLower(strings.TrimSpace(*outputFmt)))
	if fmt_ == "" {
		fmt_ = outputFormatText
	}
	switch fmt_ {
	case outputFormatText, outputFormatJSON, outputFormatStreamJSON:
	default:
		fmt.Fprintf(os.Stderr, "sagittarius: unknown --output-format %q (use: text|json|stream-json)\n", fmt_)
		return 2
	}

	screenOverride := ""
	if raw := strings.TrimSpace(*screenFlag); raw != "" {
		parsed, err := config.ParseUIScreen(raw)
		if err != nil {
			fmt.Fprintln(os.Stderr, "sagittarius:", err)
			return 2
		}
		screenOverride = parsed
	}

	subagentsOverride, err := parseSubagentsFlag(*subagentsFlag)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius:", err)
		return 2
	}
	if *isolatedFlag || subagentsOverride != nil {
		if err := validateSessionOverrideFlags(*attachFlag, *tlsFlag, *guiFlag || forceSubcmdGUI, *newWindowFlag, sshTarget); err != nil {
			fmt.Fprintln(os.Stderr, "sagittarius:", err)
			return 2
		}
	}

	opts := runnerOptions{
		root:              workDir,
		rootErr:           cwdErr,
		sshTarget:         sshTarget,
		tlsAddr:           strings.TrimSpace(*tlsFlag),
		tlsIdentity:       strings.TrimSpace(*identityFlag),
		tlsServerName:     strings.TrimSpace(*tlsServerNameFlag),
		proxyBinary:       strings.TrimSpace(*proxyBinaryFlag),
		modelOverride:     modelOverride,
		resume:            resume,
		temporary:         *tempFlag,
		approvalMode:      approvalMode,
		modeOverride:      modeOverride,
		screenOverride:    screenOverride,
		logVerbose:        *logVerbose,
		readOnly:          readOnlyFlag,
		googleChat:        *googleChatFlag,
		atifOut:           *atifOutFlag,
		noRedact:          *noRedactFlag,
		isolated:          *isolatedFlag,
		subagentsOverride: subagentsOverride,
	}

	googleChat := *googleChatFlag
	googleChatOnly := *googleChatOnlyFlag

	// Check the resolved approval mode, not just the --yolo flags:
	// --approval-mode=yolo is the same policy and must be refused too,
	// especially on the --google-chat-only daemon path, which has no later
	// approval-mode check.
	if (googleChat || googleChatOnly) && approvalMode == agent.ApprovalYolo {
		fmt.Fprintln(os.Stderr, "sagittarius: yolo approval (--yolo or --approval-mode=yolo) is refused when Google Chat is enabled (interactive approval cards required for remote safety)")
		return 2
	}

	if (googleChat || googleChatOnly) && os.Getenv(tools.NestedAgentEnvVar) != "" {
		fmt.Fprintln(os.Stderr, "sagittarius: refusing to start Google Chat bridge inside a sagittarius tool call")
		return 2
	}

	if opts.tlsAddr != "" && opts.tlsIdentity == "" {
		fmt.Fprintln(os.Stderr, "sagittarius: --identity is required when --tls is set")
		return 2
	}
	if opts.tlsIdentity != "" && opts.tlsAddr == "" {
		fmt.Fprintln(os.Stderr, "sagittarius: --identity requires --tls")
		return 2
	}
	if opts.tlsAddr != "" {
		if opts.sshTarget != nil {
			fmt.Fprintln(os.Stderr, "sagittarius: --tls and --ssh are mutually exclusive")
			return 2
		}
		if *guiFlag || forceSubcmdGUI || *newWindowFlag {
			fmt.Fprintln(os.Stderr, "sagittarius: --tls cannot be combined with --gui or --new-window")
			return 2
		}
		if googleChat || googleChatOnly {
			fmt.Fprintln(os.Stderr, "sagittarius: --tls cannot be combined with Google Chat flags")
			return 2
		}
		if strings.TrimSpace(*worktreeFlag) != "" || strings.TrimSpace(*worktreeShort) != "" {
			fmt.Fprintln(os.Stderr, "sagittarius: --tls cannot be combined with --worktree")
			return 2
		}
		if strings.TrimSpace(*slashFlag) != "" {
			fmt.Fprintln(os.Stderr, "sagittarius: --tls cannot be combined with --slash")
			return 2
		}
		if query != "" {
			opts.interactive = false
			opts.root = ""
			return runAttachTLSHeadlessCommand(strings.TrimSpace(*attachFlag), query, *debug || *debugShort, opts)
		}
		if !shouldRunInteractive(fs) {
			fmt.Fprintln(os.Stderr, "sagittarius: --tls requires a terminal (pass -p for a headless one-shot prompt)")
			return 1
		}
		opts.interactive = true
		opts.root = ""
		return runAttach(strings.TrimSpace(*attachFlag), *screenReader, *debug || *debugShort, opts)
	}

	if *selfUpdate {
		return runSelfUpdate(*skipDaemonNotify)
	}

	// Sweep stale shell log/pid artifacts once per CLI invocation rather than
	// repeating the directory scan on every session construction.
	_ = tools.SweepStaleShellArtifacts("", 0)

	// --google-chat-only: run headless Google Chat bridge without requiring a TTY.
	if googleChatOnly {
		opts.interactive = true
		return runGoogleChatOnly(*debug || *debugShort, opts)
	}

	if *newWindowFlag {
		if strings.TrimSpace(*slashFlag) != "" {
			fmt.Fprintln(os.Stderr, "sagittarius: --new-window cannot be combined with --slash")
			return 2
		}
		if query != "" {
			fmt.Fprintln(os.Stderr, "sagittarius: --new-window cannot be combined with a headless prompt (-p)")
			return 2
		}
	}

	// --slash: run a single slash command headlessly and exit. Mutually
	// exclusive with a prompt (the two are different headless entry points).
	if slashCmd := strings.TrimSpace(*slashFlag); slashCmd != "" {
		if query != "" {
			fmt.Fprintln(os.Stderr, "sagittarius: --slash cannot be combined with a prompt (-p)")
			return 2
		}
		opts.interactive = false
		return runSlash(slashCmd, opts)
	}

	if query != "" {
		opts.interactive = false
		return runHeadless(query, opts, fmt_)
	}

	// Every headless path has returned by now, so an invocation reaching here is
	// asking for an interactive session — which can never work inside a tool
	// call. Commands run in a PTY, so stdin and stdout are TTYs and the usual
	// terminal detection happily says "interactive"; the child would then paint a
	// full alt-screen TUI over its parent's, block the turn until the
	// auto-background threshold, and survive as an orphaned headless TUI. The
	// check does not consult shouldRunInteractive: a nested run deserves this
	// message rather than the generic "requires a terminal" even when its output
	// happens to be piped.
	if os.Getenv(tools.NestedAgentEnvVar) != "" {
		fmt.Fprintln(os.Stderr, "sagittarius: refusing to start an interactive session inside a sagittarius tool call")
		fmt.Fprintln(os.Stderr, "  try: sagittarius -p \"your prompt\"")
		return 2
	}

	forceGUI := *guiFlag || forceSubcmdGUI || *newWindowFlag
	if *tuiFlag && forceGUI {
		if *newWindowFlag && !*guiFlag && !forceSubcmdGUI {
			fmt.Fprintln(os.Stderr, "sagittarius: cannot use both --tui and --new-window together")
		} else {
			fmt.Fprintln(os.Stderr, "sagittarius: cannot use both --tui and --gui together")
		}
		return 2
	}

	if attachRef := strings.TrimSpace(*attachFlag); attachRef != "" {
		if forceGUI {
			if *newWindowFlag && !*guiFlag && !forceSubcmdGUI {
				fmt.Fprintln(os.Stderr, "sagittarius: cannot use both --attach and --new-window together")
			} else {
				fmt.Fprintln(os.Stderr, "sagittarius: cannot use both --attach and --gui together")
			}
			return 2
		}
		if !shouldRunInteractive(fs) {
			fmt.Fprintln(os.Stderr, "sagittarius: --attach requires a terminal (stdin and stdout must be TTYs)")
			return 1
		}
		opts.interactive = true
		return runAttach(attachRef, *screenReader, *debug || *debugShort, opts)
	}

	var uiLaunchPref string
	if docs, dErr := config.LoadDocuments(workDir); dErr == nil && docs.Merged() != nil {
		uiLaunchPref = docs.Merged().UI().Launch
	}
	probe := launcher.ProbeHost()
	// Google Chat alongside TUI, --temp, --isolated, and --subagents require in-process TUI unless explicitly --gui.
	forceTUI := *tuiFlag || googleChat || *screenReader || *tempFlag || *isolatedFlag || subagentsOverride != nil
	surface, surfErr := launcher.ResolveSurface(forceTUI, forceGUI, os.Getenv(launcher.EnvSagittariusUI), uiLaunchPref, probe)
	if surfErr != nil {
		fmt.Fprintln(os.Stderr, "sagittarius:", surfErr)
		return 2
	}

	if surface == launcher.SurfaceGUI && (forceGUI || shouldRunInteractive(fs)) {
		guiWorkDir := workDir
		guiHostID := ""
		if sshTarget != nil {
			guiWorkDir = sshTarget.Workspace.Root
			guiHostID = sshTarget.Workspace.HostID
			if sshTarget.Ephemeral {
				if err := ensureEphemeralRemoteSaved(*sshTarget); err != nil {
					fmt.Fprintln(os.Stderr, "sagittarius:", err)
					return 1
				}
			}
		} else if strings.TrimSpace(guiWorkDir) == "" {
			fmt.Fprintln(os.Stderr, "sagittarius: cannot determine working directory:", cwdErr)
			return 1
		}
		modeStr := ""
		if modeOverride != nil {
			modeStr = modeOverride.String()
		}
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
		defer cancel()
		if _, err := launcher.LaunchDesktop(ctx, launcher.HandOffRequest{
			DesktopBinary: probe.DesktopBinary,
			WorkDir:       guiWorkDir,
			HostID:        guiHostID,
			Resume:        resume,
			ModelOverride: modelOverride,
			Mode:          modeStr,
			Approval:      string(approvalMode),
			Yolo:          yolo,
			ReadOnly:      *readOnlyFlag,
			NewWindow:     *newWindowFlag,
		}); err != nil {
			if isSignalCanceled(ctx) {
				return 130
			}
			fmt.Fprintln(os.Stderr, "sagittarius:", err)
			return 1
		}
		return 0
	}

	// With --resume but no prompt: open interactive mode on the resumed session.
	if shouldRunInteractive(fs) {
		opts.interactive = true
		return runInteractive(*screenReader, *debug || *debugShort, opts)
	}

	fmt.Fprintln(os.Stderr, "sagittarius: interactive mode requires a terminal (stdin and stdout must be TTYs)")
	fmt.Fprintln(os.Stderr, "  try: sagittarius -p \"your prompt\"")
	return 1
}

// normalizeResumeArgs rewrites bare --resume/-r and bare --attach (with no
// value: either last argument or immediately followed by another flag) into
// explicit =latest form. Arguments after a "--" terminator are copied verbatim.
func normalizeResumeArgs(args []string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			out = append(out, args[i:]...)
			break
		}
		if a == "--resume" || a == "-r" || a == "--attach" {
			bare := i == len(args)-1 || strings.HasPrefix(args[i+1], "-")
			if bare {
				out = append(out, a+"="+session.ResumeLatest)
				continue
			}
		}
		out = append(out, a)
	}
	return out
}

func shouldRunInteractive(fs *flag.FlagSet) bool {
	if fs.NArg() > 0 {
		return false
	}
	return term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))
}

// runListSessions prints sessions for projectRoot and exits. By default it
// hides archived and non-live temporary sessions; when archivedOnly is true it
// prints only archived sessions.
func runListSessions(projectRoot string, cwdErr error, archivedOnly bool) int {
	if projectRoot == "" {
		fmt.Fprintln(os.Stderr, "sagittarius: cannot determine working directory:", cwdErr)
		return 1
	}
	chatsDir, err := session.ChatsDir(projectRoot)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius:", err)
		return 1
	}
	all, err := session.ListSessions(chatsDir, "")
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius: list sessions:", err)
		return 1
	}
	if archivedOnly {
		infos := session.FilterSessions(all, session.ListFilter{OnlyArchived: true})
		if len(infos) == 0 {
			fmt.Println("No archived sessions found for this project.")
			return 0
		}
		fmt.Printf("\nArchived sessions for this project (%d):\n\n", len(infos))
		for _, s := range infos {
			title := s.DisplayName
			if len(title) > 100 {
				title = title[:97] + "..."
			}
			idShort := s.ID
			if len(idShort) > 8 {
				idShort = idShort[:8]
			}
			fmt.Printf("  %d. %s (%s) [%s]\n", s.Index, title, session.FormatRelativeTime(s.LastUpdated), idShort)
		}
		return 0
	}
	infos := session.FilterSessions(all, session.ListFilter{})
	fmt.Print(session.FormatSessionList(infos))
	return 0
}

// runDeleteSession deletes a session by id or index and exits.
func runDeleteSession(projectRoot string, cwdErr error, identifier string) int {
	if projectRoot == "" {
		fmt.Fprintln(os.Stderr, "sagittarius: cannot determine working directory:", cwdErr)
		return 1
	}
	chatsDir, err := session.ChatsDir(projectRoot)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius:", err)
		return 1
	}

	sel := session.NewSelector(chatsDir, "")
	info, err := sel.Find(identifier)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius:", err)
		return 1
	}

	if err := session.DeleteSession(chatsDir, info.FileName); err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius: delete session:", err)
		return 1
	}
	fmt.Printf("Deleted session %d: %s (%s)\n",
		info.Index,
		info.FirstUserMessage,
		session.FormatRelativeTime(info.LastUpdated),
	)
	return 0
}

func exportSessionATIF(projectRoot, sessionID, outPath string, redactSecrets bool) error {
	if projectRoot == "" {
		return fmt.Errorf("resolve cwd: working directory is required")
	}
	chatsDir, err := session.ChatsDir(projectRoot)
	if err != nil {
		return fmt.Errorf("resolve chats dir: %w", err)
	}
	sel := session.NewSelector(chatsDir, "")
	res, err := sel.ResolveSession(sessionID)
	if err != nil {
		return fmt.Errorf("load session %s: %w", sessionID, err)
	}
	rec := res.Record

	children, err := trajectory.IndexChildren(chatsDir, rec.SessionID)
	if err != nil {
		slog.Warn("export atif: could not index child sessions", "err", err)
	}

	traj, err := trajectory.FromSession(rec, children, trajectory.Options{
		RedactSecrets: redactSecrets,
	})
	if err != nil {
		return fmt.Errorf("convert session to atif: %w", err)
	}

	b, err := json.MarshalIndent(traj, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal atif trajectory: %w", err)
	}

	if outPath == "" {
		fmt.Println(string(b))
		return nil
	}
	if !filepath.IsAbs(outPath) {
		outPath = filepath.Join(projectRoot, outPath)
	}
	if err := writeFileAtomic(outPath, b, 0o644); err != nil {
		return fmt.Errorf("write atif: %w", err)
	}
	return nil
}

// writeFileAtomic writes data to a sibling temp file and renames it into place
// so an abrupt SIGKILL after SIGTERM can never leave a half-written ATIF file.
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".sagittarius-atif-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := f.Name()
	cleanup := func() { _ = os.Remove(tmpPath) }
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		cleanup()
		return err
	}
	if err := f.Chmod(perm); err != nil {
		_ = f.Close()
		cleanup()
		return err
	}
	if err := f.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		cleanup()
		return err
	}
	return nil
}

func runExportATIF(projectRoot string, cwdErr error, identifier, outPath string, redactSecrets bool) int {
	if projectRoot == "" {
		fmt.Fprintln(os.Stderr, "sagittarius:", cwdErr)
		return 1
	}
	chatsDir, err := session.ChatsDir(projectRoot)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius:", err)
		return 1
	}

	sel := session.NewSelector(chatsDir, "")
	res, err := sel.ResolveSession(identifier)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius: resolve session:", err)
		return 1
	}

	if err := exportSessionATIF(projectRoot, res.Record.SessionID, outPath, redactSecrets); err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius: export atif:", err)
		return 1
	}
	if outPath != "" {
		fmt.Printf("Exported ATIF trajectory for session %s to %s\n", res.Record.SessionID, outPath)
	}
	return 0
}

func runAnalyzeTrajectory(projectRoot string, cwdErr error, target, compareTarget string, fmt_ outputFormat) int {
	trajA, err := loadOrResolveTrajectory(projectRoot, cwdErr, target)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius: analyze:", err)
		return 1
	}

	analysisA := trajectory.Analyze(trajA)

	if compareTarget != "" {
		trajB, err := loadOrResolveTrajectory(projectRoot, cwdErr, compareTarget)
		if err != nil {
			fmt.Fprintln(os.Stderr, "sagittarius: compare target:", err)
			return 1
		}
		analysisB := trajectory.Analyze(trajB)

		if fmt_ == outputFormatJSON {
			data := map[string]any{
				"target_a": analysisA,
				"target_b": analysisB,
			}
			b, _ := json.MarshalIndent(data, "", "  ")
			fmt.Println(string(b))
			return 0
		}
		fmt.Println(trajectory.Compare(analysisA, analysisB))
		return 0
	}

	if fmt_ == outputFormatJSON {
		b, _ := json.MarshalIndent(analysisA, "", "  ")
		fmt.Println(string(b))
		return 0
	}

	fmt.Println(trajectory.RenderText(analysisA))
	return 0
}

func loadOrResolveTrajectory(projectRoot string, cwdErr error, target string) (*trajectory.Trajectory, error) {
	// Try loading as file first
	if b, err := os.ReadFile(target); err == nil {
		var traj trajectory.Trajectory
		if err := json.Unmarshal(b, &traj); err == nil && traj.SchemaVersion != "" {
			return &traj, nil
		}
	}

	// Try resolving as session ID or index
	if projectRoot == "" {
		if cwdErr != nil {
			return nil, fmt.Errorf("resolve cwd: %w", cwdErr)
		}
		return nil, fmt.Errorf("resolve cwd: working directory is required")
	}
	chatsDir, err := session.ChatsDir(projectRoot)
	if err != nil {
		return nil, fmt.Errorf("resolve chats dir: %w", err)
	}
	sel := session.NewSelector(chatsDir, "")
	res, err := sel.ResolveSession(target)
	if err != nil {
		return nil, fmt.Errorf("target is neither valid ATIF file nor session: %w", err)
	}

	children, _ := trajectory.IndexChildren(chatsDir, res.Record.SessionID)
	return trajectory.FromSession(res.Record, children, trajectory.Options{RedactSecrets: false})
}

// runWorktreeStub handles the --worktree flag. It checks the experimental gate
// in settings and fails with a clear error if the feature is not enabled.
// Full git worktree setup is deferred to a later phase (AD-020).
func runWorktreeStub(projectRoot, name string) int {
	docs, err := config.LoadDocuments(projectRoot)
	if err != nil {
		writeStartupError(err)
		return 1
	}
	settings := docs.Merged()

	// Check experimental.worktrees in raw settings JSON.
	if settings != nil {
		if expRaw, ok := settings.Raw["experimental"]; ok {
			var exp map[string]interface{}
			if json.Unmarshal(expRaw, &exp) == nil {
				if v, ok := exp["worktrees"]; ok {
					if enabled, ok := v.(bool); ok && enabled {
						fmt.Fprintf(os.Stderr,
							"sagittarius: --worktree is experimental and not yet implemented.\n"+
								"  Automatic git worktree creation is not available yet.\n"+
								"  To manually set up a worktree: git worktree add .sagittarius/worktrees/%s -b %s\n",
							name, name,
						)
						return 1
					}
				}
			}
		}
	}

	fmt.Fprintf(os.Stderr,
		"sagittarius: --worktree requires experimental.worktrees: true in settings.json\n"+
			"  Add: { \"experimental\": { \"worktrees\": true } }\n",
	)
	return 1
}

func isBtwHeadlessPrompt(prompt string) bool {
	trimmed := strings.TrimSpace(prompt)
	if strings.EqualFold(trimmed, "/btw") {
		return true
	}
	return len(trimmed) > 4 && strings.EqualFold(trimmed[:4], "/btw") && (trimmed[4] == ' ' || trimmed[4] == '\t')
}

func runHeadless(prompt string, opts runnerOptions, fmt_ outputFormat) int {
	if isBtwHeadlessPrompt(prompt) {
		fmt.Fprintln(os.Stderr, "/btw requires an interactive session and cannot run in headless -p mode")
		return 1
	}
	if opts.sshTarget != nil && opts.sshTarget.Profile.BrainRemote.Enabled {
		return runBrainRemoteHeadless(prompt, opts, fmt_)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	sess, err := openCLISessionWithState(ctx, &opts)
	if err != nil {
		if isSignalCanceled(ctx) {
			return signalExitCode(ctx)
		}
		writeStartupError(err)
		return 1
	}
	defer func() { _ = sess.Close() }()

	exitCode := 0
	if slash.IsBangInput(prompt) {
		app := newCLIApp(sess)
		events, err := app.HandleInput(ctx, prompt)
		if err != nil {
			if isSignalCanceled(ctx) {
				exitCode = signalExitCode(ctx)
			} else {
				fmt.Fprintln(os.Stderr, err.Error())
				exitCode = 1
			}
		} else {
			switch fmt_ {
			case outputFormatJSON:
				exitCode = consumeHeadlessJSON(ctx, events, false)
			case outputFormatStreamJSON:
				exitCode = consumeHeadlessJSON(ctx, events, true)
			default:
				exitCode = consumeHeadlessBangText(ctx, events)
			}
		}
	} else {
		switch fmt_ {
		case outputFormatJSON:
			exitCode = runHeadlessJSON(ctx, sess.Runner, prompt, false)
		case outputFormatStreamJSON:
			exitCode = runHeadlessJSON(ctx, sess.Runner, prompt, true)
		default:
			if err := sess.Runner.RunHeadless(ctx, prompt, os.Stdout); err != nil {
				if isSignalCanceled(ctx) {
					exitCode = signalExitCode(ctx)
				} else {
					fmt.Fprintln(os.Stderr, err.Error())
					exitCode = 1
				}
			}
		}
	}

	// Restore default signal disposition before teardown so a second SIGTERM or
	// SIGINT exits immediately if ATIF export or session close ever stalls.
	cancel()

	if opts.atifOut != "" {
		if err := exportSessionATIF(sess.Workspace.Key(), sess.SessionID, opts.atifOut, !opts.noRedact); err != nil {
			fmt.Fprintf(os.Stderr, "sagittarius: failed to export ATIF trajectory: %v\n", err)
		}
	}
	return exitCode
}

// runSlash executes a single slash command headlessly and exits. StreamInfo
// (and any text) output goes to stdout; handler errors go to stderr. Slash
// commands that open an interactive TUI dialog (e.g. bare /providers, /models)
// cannot run without a terminal: they print a clear message and exit 2.
func runSlash(command string, opts runnerOptions) int {
	if opts.sshTarget != nil && opts.sshTarget.Profile.BrainRemote.Enabled {
		return runBrainRemoteSlash(command, opts)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()

	if !strings.HasPrefix(command, "/") {
		command = "/" + command
	}

	sess, err := openCLISessionWithState(ctx, &opts)
	if err != nil {
		if isSignalCanceled(ctx) {
			return 130
		}
		writeStartupError(err)
		return 1
	}
	defer func() { _ = sess.Close() }()

	app := newCLIApp(sess)

	events, err := app.HandleInput(ctx, command)
	if err != nil {
		if isSignalCanceled(ctx) {
			return 130
		}
		fmt.Fprintln(os.Stderr, "sagittarius:", err)
		return 1
	}

	exit := 0
	for {
		select {
		case <-ctx.Done():
			if isSignalCanceled(ctx) {
				return 130
			}
			fmt.Fprintln(os.Stderr, "sagittarius:", ctx.Err())
			return 1
		case ev, ok := <-events:
			if !ok {
				if isSignalCanceled(ctx) {
					return 130
				}
				return exit
			}
			if isSignalCanceled(ctx) {
				return 130
			}
			switch ev.Type {
			case ui.StreamInfo, ui.StreamTextDelta, ui.StreamToolResult:
				fmt.Print(ev.Text)
				if ev.Type == ui.StreamToolResult && ev.IsError {
					exit = 1
				}
			case ui.StreamError:
				switch {
				case ev.Err != nil:
					fmt.Fprintln(os.Stderr, "sagittarius:", ev.Err.Error())
				case ev.Text != "":
					fmt.Fprintln(os.Stderr, "sagittarius:", ev.Text)
				}
				exit = 1
			case ui.StreamOpenDialog:
				fmt.Fprintf(os.Stderr, "sagittarius: %q requires an interactive TUI and cannot run headlessly\n", command)
				exit = 2
			}
		}
	}
}

// runHeadlessJSON emits events as JSON. streaming=true writes one JSON object
// per line (stream-json); streaming=false writes a single JSON object at the end.
func runHeadlessJSON(ctx context.Context, runner *agent.Runner, prompt string, streaming bool) int {
	events, err := runner.RunTurn(ctx, prompt)
	if err != nil {
		if isSignalCanceled(ctx) {
			return signalExitCode(ctx)
		}
		writeJSONError(err, streaming)
		return 1
	}
	// Always drain events until runAgentLoop's defer finishes writing session
	// outcome metadata and closes the channel, including on ctx cancellation,
	// so exportSessionATIF never races in-flight JSONL writes.
	defer func() {
		for range events {
		}
	}()
	return consumeHeadlessJSON(ctx, events, streaming)
}

func newCLIApp(sess *engine.Session) *agent.App {
	providerLabel := "ready"
	activeID := config.NormalizeProviderID(sess.Runner.ActiveProviderID())
	if activeID != "" {
		providerLabel = config.ProviderDisplayID(activeID)
	} else if sess.Docs != nil {
		if endpoint, epErr := provider.ResolveEndpointConfig(sess.Docs.Merged()); epErr == nil {
			providerLabel = config.ProviderDisplayID(endpoint.ProviderID)
		}
	}
	runtimeProviderID := engine.StartupRuntimeProviderID(sess.Docs, activeID, sess.BaseProviderID)
	cfg := agent.AppConfig{
		Runner:            sess.Runner,
		Runtime:           sess.Runtime,
		ProviderLabel:     providerLabel,
		Model:             sess.Runner.Model(),
		SessionID:         sess.SessionID,
		BaseProviderID:    sess.BaseProviderID,
		RuntimeProviderID: runtimeProviderID,
		SettingsOverlay:   sess.SettingsOverlay,
	}
	if sess.Docs != nil {
		cfg.Loader = sess.Docs.Loader()
		cfg.Settings = sess.Docs.Global
		cfg.Documents = sess.Docs
	}
	return agent.NewApp(cfg)
}

// isSignalCanceled reports whether ctx was canceled by an OS signal via
// signal.NotifyContext rather than an internal context.Canceled or deadline.
//
// In Go's os/signal package, NotifyContext cancels with an unexported
// signalError whose Is(context.Canceled) method returns true, while stop() and
// context.WithCancel set the cause to the sentinel context.Canceled itself.
// Checking cause != context.Canceled (with ctx.Err() == context.Canceled)
// distinguishes a real OS signal from clean stop(), internal cancellation, and
// expired deadlines.
func isSignalCanceled(ctx context.Context) bool {
	if ctx == nil || ctx.Err() != context.Canceled {
		return false
	}
	cause := context.Cause(ctx)
	//nolint:errorlint // Go 1.27 signal.NotifyContext wraps context.Canceled; exact identity distinguishes OS signals from plain cancel.
	return cause != nil && cause != context.Canceled && !errors.Is(cause, context.DeadlineExceeded)
}

const (
	exitCodeSIGINT  = 130
	exitCodeSIGTERM = 143
)

// signalExitCode maps a signal-canceled NotifyContext to its POSIX shell exit
// status (143 for SIGTERM, 130 for SIGINT / other caught signals).
func signalExitCode(ctx context.Context) int {
	if ctx == nil {
		return exitCodeSIGINT
	}
	if cause := context.Cause(ctx); cause != nil && strings.Contains(cause.Error(), syscall.SIGTERM.String()) {
		return exitCodeSIGTERM
	}
	return exitCodeSIGINT
}

func consumeHeadlessBangText(ctx context.Context, events <-chan ui.StreamEvent) int {
	exit := 0
	for {
		select {
		case <-ctx.Done():
			if isSignalCanceled(ctx) {
				return signalExitCode(ctx)
			}
			fmt.Fprintln(os.Stderr, ctx.Err().Error())
			return 1
		case ev, ok := <-events:
			if !ok {
				if isSignalCanceled(ctx) {
					return signalExitCode(ctx)
				}
				return exit
			}
			if isSignalCanceled(ctx) {
				return signalExitCode(ctx)
			}
			switch ev.Type {
			case ui.StreamToolResult:
				fmt.Print(ev.Text)
				if ev.Text != "" && !strings.HasSuffix(ev.Text, "\n") {
					fmt.Println()
				}
				if ev.IsError {
					exit = 1
				}
				if ev.ExitCode != nil && *ev.ExitCode != 0 {
					exit = *ev.ExitCode
					if exit < 0 {
						exit = 1
					}
				}
			case ui.StreamInfo:
				fmt.Print(ev.Text)
			case ui.StreamThinkingBudget:
				// Diagnostic, not part of the answer: keep it off stdout so a
				// scripted `-p` caller's output stays clean.
				fmt.Fprintln(os.Stderr, ev.Text)
			case ui.StreamError:
				switch {
				case ev.Err != nil:
					fmt.Fprintln(os.Stderr, ev.Err.Error())
				case ev.Text != "":
					fmt.Fprintln(os.Stderr, ev.Text)
				}
				exit = 1
			}
		}
	}
}

func consumeHeadlessJSON(ctx context.Context, events <-chan ui.StreamEvent, streaming bool) int {
	var textBuf strings.Builder
	exitCode := 0
	emitted := false
	for {
		select {
		case <-ctx.Done():
			if isSignalCanceled(ctx) {
				return signalExitCode(ctx)
			}
			if !emitted {
				writeJSONError(ctx.Err(), streaming)
				exitCode = 1
			}
			return exitCode
		case ev, ok := <-events:
			if !ok {
				if isSignalCanceled(ctx) {
					return signalExitCode(ctx)
				}
				return exitCode
			}
			if isSignalCanceled(ctx) {
				return signalExitCode(ctx)
			}
			if emitted {
				continue
			}
			switch ev.Type {
			case ui.StreamTextDelta:
				if streaming {
					emitJSONLine(map[string]string{"type": "text", "text": ev.Text})
				} else {
					textBuf.WriteString(ev.Text)
				}
			case ui.StreamToolStart:
				if streaming {
					emitJSONLine(map[string]string{"type": "tool_start", "tool": ev.ToolName})
				}
			case ui.StreamToolResult:
				if streaming {
					emitJSONLine(map[string]string{"type": "tool_result", "tool": ev.ToolName, "text": ev.Text})
				} else {
					textBuf.WriteString(ev.Text)
				}
			case ui.StreamInfo:
				if streaming {
					emitJSONLine(map[string]string{"type": "info", "text": ev.Text})
				} else {
					textBuf.WriteString(ev.Text)
				}
			case ui.StreamThinkingBudget:
				// Never buffered into textBuf: it is a diagnostic about the turn,
				// not part of the model's answer.
				if streaming {
					emitJSONLine(map[string]string{"type": "info", "text": ev.Text})
				}
			case ui.StreamError:
				if ev.Err != nil {
					writeJSONError(ev.Err, streaming)
				} else {
					writeJSONError(fmt.Errorf("%s", ev.Text), streaming)
				}
				exitCode = 1
				emitted = true
			case ui.StreamDone:
				if !streaming {
					emitJSONLine(map[string]string{"type": "text", "text": textBuf.String()})
				}
				exitCode = 0
				emitted = true
			}
		}
	}
}

// noColorEnv reports whether the NO_COLOR convention (any non-empty value)
// requests monochrome output. See https://no-color.org.
func noColorEnv() bool {
	return os.Getenv("NO_COLOR") != ""
}

func emitJSONLine(v interface{}) {
	b, _ := json.Marshal(v)
	fmt.Println(string(b))
}

func writeJSONError(err error, streaming bool) {
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	emitJSONLine(map[string]string{"type": "error", "error": msg})
}

// configureInteractiveLogging redirects slog away from stderr while the Bubble
// Tea alt-screen owns the terminal. Without this, any log line (e.g. a late
// cancel-path error) is written to stderr and overwrites the bottom row of the
// alt-screen, leaving stray artifacts like `error="...: context canceled"`.
// Logs go to ~/.sagittarius/logs/sagittarius.log; if that cannot be opened we
// fall back to slog.DiscardHandler — never stderr — so the display stays clean.
// The returned closer releases the log file descriptor on shutdown.
func configureInteractiveLogging(debug bool) func() error {
	level := slog.LevelInfo
	if debug {
		level = slog.LevelDebug
	}
	if dir, err := storage.EnsureGlobalHome(); err == nil {
		logsDir := filepath.Join(dir, "logs")
		if mkErr := os.MkdirAll(logsDir, 0o700); mkErr == nil {
			if f, openErr := os.OpenFile(filepath.Join(logsDir, "sagittarius.log"),
				os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); openErr == nil {
				slog.SetDefault(slog.New(slog.NewTextHandler(f, &slog.HandlerOptions{Level: level})))
				return f.Close
			}
		}
	}
	slog.SetDefault(slog.New(slog.DiscardHandler))
	return func() error { return nil }
}

func runInteractive(screenReader bool, debug bool, opts runnerOptions) int {
	if opts.sshTarget != nil && opts.sshTarget.Profile.BrainRemote.Enabled {
		return runBrainRemoteInteractive(screenReader, debug, opts)
	}
	closeLog := configureInteractiveLogging(debug)
	defer func() { _ = closeLog() }()

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()

	sess, err := openCLISessionWithState(ctx, &opts)
	if err != nil {
		writeStartupError(err)
		return 1
	}
	defer func() { _ = sess.Close() }()

	runner := sess.Runner
	docs := sess.Docs
	runtime := sess.Runtime
	sessID := sess.SessionID
	baseProviderID := sess.BaseProviderID

	needsOnboarding := engine.StartupNeedsOnboarding(ctx, docs, runner)

	providerLabel := "Setup required"
	runtimeProviderID := ""
	if !needsOnboarding {
		activeID := config.NormalizeProviderID(runner.ActiveProviderID())
		if activeID != "" {
			providerLabel = config.ProviderDisplayID(activeID)
			runtimeProviderID = engine.StartupRuntimeProviderID(docs, activeID, baseProviderID)
		} else {
			endpoint, endpointErr := provider.ResolveEndpointConfig(docs.Merged())
			if endpointErr != nil {
				writeStartupError(endpointErr)
				return 1
			}
			providerLabel = config.ProviderDisplayID(endpoint.ProviderID)
		}
	}

	resolvedChat := config.ResolveGoogleChat(docs.Global, docs.Project)
	googleChatEnabled := opts.googleChat || (!opts.isolated && resolvedChat.Enabled)
	app := agent.NewApp(agent.AppConfig{
		Runner:                 runner,
		Runtime:                runtime,
		ProviderLabel:          providerLabel,
		Model:                  runner.Model(),
		Loader:                 docs.Loader(),
		Settings:               docs.Global,
		Documents:              docs,
		SessionID:              sessID,
		BaseProviderID:         baseProviderID,
		RuntimeProviderID:      runtimeProviderID,
		ScreenReader:           screenReader,
		RemoteHostState:        opts.remoteStateFn,
		RunAsUser:              opts.runAsUser,
		DisableInteractiveSudo: googleChatEnabled,
		SettingsOverlay:        sess.SettingsOverlay,
	})

	var notice string
	if !needsOnboarding {
		if genErr := runner.GeneratorError(); genErr != nil {
			notice = "⚠ " + genErr.Error()
		}
	}

	// Resume-after-unclean-exit banner: only on a fresh interactive launch (not
	// --resume, which already restored a conversation, and not onboarding).
	if notice == "" && opts.resume == "" && !needsOnboarding {
		notice = computeResumeOffer(sess.Workspace.Key(), sessID)
	}

	// Contextual startup hints: a rename nudge only when the (resumed) session
	// has content but no title yet; a resume hint only when the banner flagged
	// something resumable.
	renameNudge := opts.resume != "" && len(runner.History()) > 0 && runner.SessionSummary() == ""
	resumeHint := ""
	if notice != "" && strings.Contains(notice, "--resume latest") {
		resumeHint = "--resume latest"
	}

	uiCfg := docs.Merged().UI()
	screenMode := uiCfg.Screen
	if opts.screenOverride != "" {
		screenMode = opts.screenOverride
	}
	if parsed, err := config.ParseUIScreen(screenMode); err != nil {
		slog.Warn("ignoring invalid ui.screen", "value", screenMode, "error", err)
		screenMode = config.UIScreenFullscreen
	} else {
		screenMode = parsed
	}
	mouseOff := uiCfg.Mouse != nil && !*uiCfg.Mouse
	termUI := bubbletea.NewTerminal(ui.Options{
		ScreenReader:              screenReader,
		ScreenMode:                screenMode,
		MouseOff:                  mouseOff,
		SSHCopyTipShown:           uiCfg.SSHCopyTipShown,
		HotExitEnabled:            docs.Merged().EffectiveFilesHotExit() == config.FilesHotExitOnExit,
		BannerTitle:               "Sagittarius",
		Version:                   version.String(),
		InitialStatus:             app.Status(),
		Notice:                    notice,
		ThemeName:                 uiCfg.Theme,
		NoColor:                   noColorEnv(),
		HideBanner:                uiCfg.HideBanner,
		HideTips:                  uiCfg.HideTips,
		ToolkitChecklistDismissed: uiCfg.ToolkitChecklistDismissed,
		ShowThinking:              uiCfg.ShowThinking,
		NeedsOnboarding:           needsOnboarding,
		WorkDir:                   runner.WorkDir(),
		LoadedMemoryFiles:         runner.LoadedMemoryFiles(),
		ResumeHint:                resumeHint,
		RenameNudge:               renameNudge,
		InitialScrollback:         historyToScrollback(runner.History()),
	})

	if googleChatEnabled {
		if opts.approvalMode == agent.ApprovalYolo {
			fmt.Fprintln(os.Stderr, "sagittarius: yolo approval (--yolo or --approval-mode=yolo) is refused when Google Chat is enabled (interactive approval cards required for remote safety)")
			return 2
		}
		gcUI, gcErr := buildGoogleChatUI(ctx, docs)
		if gcErr != nil {
			writeStartupError(gcErr)
			return 1
		}
		compositeUI := hub.New(
			hub.Child{UI: termUI, Attribution: "(via Terminal) "},
			hub.Child{UI: gcUI, Attribution: "(via Google Chat) "},
		)
		defer compositeUI.Close()
		if err := compositeUI.Run(ctx, app); err != nil {
			if ctx.Err() != nil {
				return 0
			}
			slog.Error("interactive session failed", "error", err)
			return 1
		}
		return 0
	}

	if err := termUI.Run(ctx, app); err != nil {
		if ctx.Err() != nil {
			return 0
		}
		slog.Error("interactive session failed", "error", err)
		return 1
	}
	return 0
}

func buildGoogleChatUI(ctx context.Context, docs *config.Documents) (*googlechat.UI, error) {
	chatCfg := config.ResolveGoogleChat(docs.Global, docs.Project)
	if chatCfg.ProjectID == "" || chatCfg.SubscriptionID == "" || chatCfg.SpaceID == "" {
		return nil, fmt.Errorf("google chat: projectId, subscriptionId, and spaceId are required in settings (sagittarius.chat.googleChat)")
	}
	if len(chatCfg.AuthorizedUsers) == 0 {
		return nil, fmt.Errorf("google chat: authorizedUsers cannot be empty")
	}

	httpClient, err := gcapi.NewOAuthHTTPClient(ctx, chatCfg.CredentialsFile)
	if err != nil {
		return nil, fmt.Errorf("google chat auth: %w", err)
	}

	client := gcapi.NewRESTClient(httpClient, "")
	subscriber := gcapi.NewPubSubSubscriber(chatCfg.ProjectID, chatCfg.SubscriptionID, chatCfg.CredentialsFile)

	return googlechat.New(googlechat.Config{
		SpaceID:         chatCfg.SpaceID,
		AuthorizedUsers: chatCfg.AuthorizedUsers,
		MaxResultRunes:  chatCfg.MaxResultRunes,
		ConfirmTimeout:  time.Duration(chatCfg.ConfirmTimeout) * time.Second,
		Client:          client,
		Subscriber:      subscriber,
	}), nil
}

func runGoogleChatOnly(debug bool, opts runnerOptions) int {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()

	sess, err := openCLISessionWithState(ctx, &opts)
	if err != nil {
		writeStartupError(err)
		return 1
	}
	defer func() { _ = sess.Close() }()

	runner := sess.Runner
	docs := sess.Docs
	runtime := sess.Runtime
	sessID := sess.SessionID
	baseProviderID := sess.BaseProviderID

	activeID := config.NormalizeProviderID(runner.ActiveProviderID())
	providerLabel := config.ProviderDisplayID(activeID)
	runtimeProviderID := engine.StartupRuntimeProviderID(docs, activeID, baseProviderID)
	if providerLabel == "" {
		endpoint, endpointErr := provider.ResolveEndpointConfig(docs.Merged())
		if endpointErr != nil {
			writeStartupError(endpointErr)
			return 1
		}
		providerLabel = config.ProviderDisplayID(endpoint.ProviderID)
	}
	app := agent.NewApp(agent.AppConfig{
		Runner:                 runner,
		Runtime:                runtime,
		ProviderLabel:          providerLabel,
		Model:                  runner.Model(),
		Loader:                 docs.Loader(),
		Settings:               docs.Global,
		Documents:              docs,
		SessionID:              sessID,
		BaseProviderID:         baseProviderID,
		RuntimeProviderID:      runtimeProviderID,
		DisableInteractiveSudo: true,
		RunAsUser:              opts.runAsUser,
		SettingsOverlay:        sess.SettingsOverlay,
	})

	gcUI, err := buildGoogleChatUI(ctx, docs)
	if err != nil {
		writeStartupError(err)
		return 1
	}

	compositeUI := hub.New(hub.Child{UI: gcUI, Attribution: "(via Google Chat) "})
	defer compositeUI.Close()

	slog.Info("sagittarius google chat bridge started", "space", docs.Merged().Sagittarius.Chat.GoogleChat.SpaceID)
	if err := compositeUI.Run(ctx, app); err != nil {
		if ctx.Err() != nil {
			return 0
		}
		slog.Error("google chat bridge exited with error", "error", err)
		return 1
	}
	return 0
}

// runnerOptions carries the resolved CLI inputs openCLISession needs.
type runnerOptions struct {
	root              string
	rootErr           error
	sshTarget         *remote.ResolvedTarget
	tlsAddr           string
	tlsIdentity       string
	tlsServerName     string
	proxyBinary       string
	remoteStateFn     func() string
	runAsUser         string
	modelOverride     string
	interactive       bool
	resume            string
	temporary         bool
	approvalMode      agent.ApprovalMode
	modeOverride      *modes.Mode
	logVerbose        bool
	screenOverride    string
	readOnly          *bool
	googleChat        bool
	atifOut           string
	noRedact          bool
	isolated          bool
	subagentsOverride *engine.SubagentsOverride
}

// validateSessionOverrideFlags rejects --isolated and --subagents on multi-client
// daemon surfaces (--attach, --tls, --gui, --new-window, and brain-remote --ssh)
// whose RPC session open calls do not carry per-invocation clean-room overrides.
// Confined ToolHost --ssh (BrainRemote.Enabled == false) runs OpenSession locally
// and is permitted.
func validateSessionOverrideFlags(attachRef, tlsAddr string, forceGUI, newWindow bool, sshTarget *remote.ResolvedTarget) error {
	switch {
	case strings.TrimSpace(attachRef) != "" || strings.TrimSpace(tlsAddr) != "":
		return fmt.Errorf("--isolated and --subagents cannot be combined with --attach or --tls")
	case forceGUI || newWindow:
		return fmt.Errorf("--isolated and --subagents cannot be combined with --gui or --new-window")
	case sshTarget != nil && sshTarget.Profile.BrainRemote.Enabled:
		return fmt.Errorf("--isolated and --subagents cannot be combined with brain-remote --ssh host %q (disable brain-remote on the host profile to use confined ToolHost SSH)", sshTarget.Workspace.HostID)
	default:
		return nil
	}
}

// parseSubagentsFlag parses --subagents (empty = no override; "none" = all off;
// "all" = research+coding+review on; or comma-separated subset of
// research, coding, review/reviewer with unlisted classes explicitly off).
func parseSubagentsFlag(raw string) (*engine.SubagentsOverride, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	var research, coding, reviewer bool
	seenNone := false
	seenOther := false
	for part := range strings.SplitSeq(trimmed, ",") {
		tok := strings.ToLower(strings.TrimSpace(part))
		if tok == "" {
			return nil, fmt.Errorf("invalid --subagents %q: empty token (use: none, all, or comma-separated research,coding,review)", raw)
		}
		switch tok {
		case "none":
			seenNone = true
		case "all":
			research, coding, reviewer = true, true, true
			seenOther = true
		case "research":
			research = true
			seenOther = true
		case "coding":
			coding = true
			seenOther = true
		case "review", "reviewer":
			reviewer = true
			seenOther = true
		default:
			return nil, fmt.Errorf("unknown --subagents class %q (use: none, all, research, coding, review)", tok)
		}
	}
	if seenNone && seenOther {
		return nil, fmt.Errorf("invalid --subagents %q: cannot combine 'none' with other classes", raw)
	}
	return &engine.SubagentsOverride{
		Research: new(research),
		Coding:   new(coding),
		Reviewer: new(reviewer),
	}, nil
}

func openCLISession(ctx context.Context, opts runnerOptions) (*engine.Session, error) {
	return openCLISessionWithState(ctx, &opts)
}

func openCLISessionWithState(ctx context.Context, opts *runnerOptions) (*engine.Session, error) {
	if opts.sshTarget != nil {
		lease, cleanup, err := openRemoteHostLease(ctx, *opts.sshTarget, opts.proxyBinary, opts.interactive)
		if err != nil {
			return nil, err
		}
		opts.remoteStateFn = func() string {
			return string(lease.State().State)
		}
		if loader, lErr := config.NewLoader(); lErr == nil {
			if global, gErr := loader.Load(); gErr == nil {
				opts.runAsUser = config.ResolveRunAsUser(global, opts.sshTarget.Workspace.Key())
			}
		}
		if _, sErr := engine.SweepTemporaryForProject(opts.sshTarget.Workspace.Key(), nil); sErr != nil {
			slog.Debug("temporary session sweep failed", "workspace", opts.sshTarget.Workspace.Key(), "err", sErr)
		}
		sess, err := engine.OpenSession(ctx, engine.Options{
			Root:              opts.sshTarget.Workspace.Root,
			Workspace:         opts.sshTarget.Workspace,
			SessionID:         persistentSessionID(),
			Interactive:       opts.interactive,
			ModelOverride:     opts.modelOverride,
			Resume:            opts.resume,
			Temporary:         opts.temporary,
			ApprovalMode:      opts.approvalMode,
			ModeOverride:      opts.modeOverride,
			ReadOnly:          opts.readOnly,
			LogVerbose:        opts.logVerbose,
			Host:              lease,
			OnClose:           cleanup,
			Isolated:          opts.isolated,
			SubagentsOverride: opts.subagentsOverride,
		})
		if err != nil {
			cleanup()
			return nil, err
		}
		return sess, nil
	}
	if strings.TrimSpace(opts.root) == "" {
		if opts.rootErr != nil {
			return nil, fmt.Errorf("resolve working directory: %w", opts.rootErr)
		}
		return nil, fmt.Errorf("resolve working directory: workspace root is required")
	}
	if _, sErr := engine.SweepTemporaryForProject(opts.root, nil); sErr != nil {
		slog.Debug("temporary session sweep failed", "workspace", opts.root, "err", sErr)
	}
	var host tools.Host
	var onClose func()
	if runtime.GOOS != "windows" {
		var global *config.Settings
		if loader, lErr := config.NewLoader(); lErr == nil {
			global, _ = loader.Load()
		}
		if runAsUser := config.ResolveRunAsUser(global, opts.root); runAsUser != "" {
			policy := protocol.HostPolicy{
				BoundaryEnforced: config.ProjectBoundaryEnforced(global, nil),
				ProjectDirName:   config.ResolveProjectDirName(global, opts.root),
			}
			sudoPool := toolhost.NewLocalSudoPool()
			lease, lErr := sudoPool.Acquire(ctx, opts.root, runAsUser, policy)
			if lErr != nil {
				_ = sudoPool.Close()
				return nil, lErr
			}
			opts.runAsUser = runAsUser
			host = lease
			onClose = func() {
				lease.Release()
				_ = sudoPool.Close()
			}
		}
	}
	sess, err := engine.OpenSession(ctx, engine.Options{
		Root:              opts.root,
		SessionID:         persistentSessionID(),
		Interactive:       opts.interactive,
		ModelOverride:     opts.modelOverride,
		Resume:            opts.resume,
		Temporary:         opts.temporary,
		ApprovalMode:      opts.approvalMode,
		ModeOverride:      opts.modeOverride,
		ReadOnly:          opts.readOnly,
		LogVerbose:        opts.logVerbose,
		Host:              host,
		OnClose:           onClose,
		Isolated:          opts.isolated,
		SubagentsOverride: opts.subagentsOverride,
	})
	if err != nil {
		if onClose != nil {
			onClose()
		}
		return nil, err
	}
	return sess, nil
}

// resumeWindow bounds how long ago the most recent session may have been
// updated to still be worth offering a resume. A session older than this is
// stale context, not an in-progress conversation.
const resumeWindow = 24 * time.Hour

// computeResumeOffer inspects the project's sessions and decides what the
// startup banner should say about resuming. It offers a resume only when the
// newest session was updated recently, lacks a clean-exit marker, and its
// liveness lock is not held (ProbeFree). When the lock is held or indeterminate
// it returns an informational line instead — never an offer, so two processes
// never interleave one JSONL. "" means nothing to say (no resumable session, or
// the newest session ended cleanly).
func computeResumeOffer(projectRoot, currentSessionID string) string {
	if strings.TrimSpace(projectRoot) == "" {
		return ""
	}
	chatsDir, err := session.ChatsDir(projectRoot)
	if err != nil {
		return ""
	}
	infos, err := session.ListSessions(chatsDir, currentSessionID)
	if err != nil || len(infos) == 0 {
		return ""
	}
	// Find the newest session by LastUpdated, skipping the session we are
	// currently recording (a fresh launch has no turns yet).
	var newest *session.SessionInfo
	for i := range infos {
		info := &infos[i]
		if info.IsCurrentSession || info.Archived || info.Temporary {
			continue
		}
		if newest == nil || sessionInfoTime(info.LastUpdated).After(sessionInfoTime(newest.LastUpdated)) {
			newest = info
		}
	}
	if newest == nil {
		return ""
	}
	if newest.CleanExit {
		return ""
	}
	last := sessionInfoTime(newest.LastUpdated)
	if last.IsZero() || time.Since(last) > resumeWindow {
		return ""
	}

	tmpDir, err := storage.ProjectTmpDir(projectRoot)
	if err != nil {
		return ""
	}
	state, info := session.Probe(tmpDir, newest.ID)
	label := sessionLabel(newest)
	switch state {
	case session.ProbeFree:
		// Abandoned: safe to offer a resume.
		return fmt.Sprintf("Last session %s ended without a clean exit — resume it with: sagittarius --resume %s (or --resume latest)", label, newest.ID)
	case session.ProbeLive:
		// Live elsewhere: informational only, never an offer.
		if info.PID != 0 {
			return fmt.Sprintf("A Sagittarius session %s is already running here (pid %d). Two sessions can share a project; that conversation continues in the other terminal.", label, info.PID)
		}
		return fmt.Sprintf("A Sagittarius session %s is already running here. Two sessions can share a project; that conversation continues in the other terminal.", label)
	default:
		// Indeterminate (e.g. NFS): assume live; never offer.
		return fmt.Sprintf("A Sagittarius session %s may still be running (its state could not be confirmed). It will not be offered for resume.", label)
	}
}

// sessionInfoTime parses a session timestamp, tolerating both RFC3339 and
// RFC3339Nano (the recorder writes the latter). Zero time on parse failure.
func sessionInfoTime(ts string) time.Time {
	if t, err := time.Parse(time.RFC3339Nano, ts); err == nil {
		return t
	}
	t, _ := time.Parse(time.RFC3339, ts)
	return t
}

// sessionLabel renders a session for a banner line: the title when present,
// otherwise the truncated id.
func sessionLabel(info *session.SessionInfo) string {
	if t := strings.TrimSpace(info.DisplayName); t != "" {
		const maxLabel = 40
		runes := []rune(t)
		if len(runes) > maxLabel {
			t = string(runes[:maxLabel])
		}
		return fmt.Sprintf("%q", t)
	}
	id := info.ID
	if len(id) > 8 {
		id = id[:8]
	}
	return fmt.Sprintf("%q", id)
}

// persistentSessionID returns a stable per-process identifier.
// It is reused for context-manager state, session file naming, and offload dirs.
// persistentSessionID returns the session id used for recording and snapshots.
// SAGITTARIUS_SESSION_ID pins it across separate invocations so a headless write
// and a later `--slash /diff` or `--slash /undo` (or a resumed session) share the
// same snapshot index. When unset it defaults to a per-process id.
func persistentSessionID() string {
	if id := strings.TrimSpace(os.Getenv("SAGITTARIUS_SESSION_ID")); id != "" {
		return id
	}
	return fmt.Sprintf("sagittarius-%d", os.Getpid())
}

func runSelfUpdate(skipDaemonNotify bool) int {
	if version.Version == "dev" {
		fmt.Fprintln(os.Stderr, "Cannot self-update a dev build.")
		return 1
	}
	targetPath, err := selfupdate.CurrentExecutablePath()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error getting executable path: %v\n", err)
		return 1
	}

	opts := selfupdate.InstallOptions{
		Repo:           "undeadindustries/sagittarius",
		CurrentVersion: version.Version,
		TargetPath:     targetPath,
	}

	fmt.Printf("Checking for updates (current: %s)...\n", version.Version)
	updateCtx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stopSignals()
	res, err := selfupdate.Install(updateCtx, opts)
	if err != nil {
		if err.Error() == "already at latest version" {
			fmt.Println("Sagittarius is up to date.")
			return 0
		}
		fmt.Fprintf(os.Stderr, "Update failed: %v\n", err)
		return 1
	}

	if skipDaemonNotify {
		fmt.Printf("Successfully installed %s.\n", res.Version)
		return 0
	}

	notifyCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	daemonStatus := client.NotifyDaemonUpdated(notifyCtx, "", targetPath)
	cancel()

	switch daemonStatus {
	case client.DaemonUpdateRestarted:
		fmt.Printf("Successfully installed %s and restarted the background daemon.\n", res.Version)
	case client.DaemonUpdateScheduled:
		fmt.Printf("Successfully installed %s. The background daemon will restart once active turns finish.\n", res.Version)
	default:
		fmt.Printf("Successfully installed %s. Restart sagittarius to use it.\n", res.Version)
	}
	return 0
}

// historyToScrollback converts a provider message history into ui.ScrollbackEntry
// blocks for seeding the TUI on startup (e.g. after --resume). Only text-bearing
// user and model turns are included; tool calls and tool responses are skipped.
func historyToScrollback(history []provider.Message) []ui.ScrollbackEntry {
	if len(history) == 0 {
		return nil
	}
	byID := make(map[string]map[string]any)
	var byOrder []map[string]any
	for _, msg := range history {
		for _, p := range msg.Parts {
			if p.FunctionResponse != nil && p.FunctionResponse.Name == tools.PresentPlanToolName {
				if p.FunctionResponse.CallID != "" {
					byID[p.FunctionResponse.CallID] = p.FunctionResponse.Response
				} else {
					byOrder = append(byOrder, p.FunctionResponse.Response)
				}
			}
		}
	}
	orderIdx := 0

	entries := make([]ui.ScrollbackEntry, 0, len(history))
	for _, msg := range history {
		var text string
		for _, p := range msg.Parts {
			if p.Text != "" {
				if text != "" {
					text += "\n"
				}
				text += p.Text
			}
		}
		if strings.TrimSpace(text) != "" {
			role := ui.ScrollbackUser
			if msg.Role == provider.RoleModel {
				role = ui.ScrollbackAssistant
			}
			entries = append(entries, ui.ScrollbackEntry{Role: role, Text: text})
		}
		if msg.Role == provider.RoleModel {
			for _, p := range msg.Parts {
				if p.FunctionCall == nil || p.FunctionCall.Name != tools.PresentPlanToolName {
					continue
				}
				var resp map[string]any
				if p.FunctionCall.ID != "" {
					resp = byID[p.FunctionCall.ID]
				} else if orderIdx < len(byOrder) {
					resp = byOrder[orderIdx]
					orderIdx++
				}
				if card, ok := agent.PlanCardFromCallAndResponse(p.FunctionCall, resp); ok {
					cardCopy := card
					entries = append(entries, ui.ScrollbackEntry{
						Role: ui.ScrollbackInfo,
						Text: cardCopy.Title,
						Plan: &cardCopy,
					})
				}
			}
		}
	}
	return entries
}

func writeStartupError(err error) {
	if errors.Is(err, credentials.ErrAPIKeyMissing) {
		fmt.Fprintln(os.Stderr, err.Error())
		return
	}
	fmt.Fprintln(os.Stderr, "sagittarius:", err.Error())
}
