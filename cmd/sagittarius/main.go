// Command sagittarius is the Sagittarius CLI — a Go port of the gemini-cli fork.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/undeadindustries/sagittarius/internal/agent"
	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/credentials"
	"github.com/undeadindustries/sagittarius/internal/goal"
	gcapi "github.com/undeadindustries/sagittarius/internal/googlechat"
	"github.com/undeadindustries/sagittarius/internal/grill"
	"github.com/undeadindustries/sagittarius/internal/hooks"
	"github.com/undeadindustries/sagittarius/internal/modes"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/selfupdate"
	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/internal/slash"
	"github.com/undeadindustries/sagittarius/internal/snapshot"
	"github.com/undeadindustries/sagittarius/internal/storage"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/internal/trajectory"
	"github.com/undeadindustries/sagittarius/internal/ui"
	"github.com/undeadindustries/sagittarius/internal/ui/bubbletea"
	"github.com/undeadindustries/sagittarius/internal/ui/googlechat"
	"github.com/undeadindustries/sagittarius/internal/ui/hub"
	"github.com/undeadindustries/sagittarius/internal/version"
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
	args = normalizeResumeArgs(args)

	fs := flag.NewFlagSet("sagittarius", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)

	showVersion := fs.Bool("version", false, "print version and exit")
	showVersionShort := fs.Bool("v", false, "print version and exit")
	selfUpdate := fs.Bool("self-update", false, "download and install the latest update, then exit")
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
	listSessions := fs.Bool("list-sessions", false, "list available sessions for the current project and exit")
	deleteSession := fs.String("delete-session", "", "delete a session by id or index and exit")
	outputFmt := fs.String("output-format", "text", "headless output format: text|json|stream-json")
	worktreeFlag := fs.String("worktree", "", "start in an isolated git worktree (experimental; requires experimental.worktrees: true in settings)")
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

	if err := fs.Parse(args); err != nil {
		return 2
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

	// Worktree flag: stub — check experimental gate but don't execute.
	worktree := strings.TrimSpace(*worktreeFlag)
	if worktree == "" {
		worktree = strings.TrimSpace(*worktreeShort)
	}
	if worktree != "" {
		return runWorktreeStub(worktree)
	}

	// --list-sessions: print and exit.
	if *listSessions {
		return runListSessions()
	}

	// --delete-session: delete and exit.
	if *deleteSession != "" {
		return runDeleteSession(*deleteSession)
	}

	// --export-atif: export session trajectory and exit.
	if *exportAtifFlag != "" {
		return runExportATIF(*exportAtifFlag, *atifOutFlag, !*noRedactFlag)
	}

	// --analyze-trajectory: analyze ATIF trajectory and exit.
	if *analyzeTrajectoryFlag != "" {
		return runAnalyzeTrajectory(*analyzeTrajectoryFlag, *compareFlag, outputFormat(strings.ToLower(strings.TrimSpace(*outputFmt))))
	}

	query := strings.TrimSpace(*prompt)
	if query == "" {
		query = strings.TrimSpace(*promptShort)
	}
	// Support positional argument as prompt (e.g. sagittarius "hello").
	if query == "" && fs.NArg() > 0 {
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

	opts := runnerOptions{
		modelOverride:  modelOverride,
		resume:         resume,
		approvalMode:   approvalMode,
		modeOverride:   modeOverride,
		screenOverride: screenOverride,
		logVerbose:     *logVerbose,
		readOnly:       readOnlyFlag,
		googleChat:     *googleChatFlag,
		atifOut:        *atifOutFlag,
		noRedact:       *noRedactFlag,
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

	if *selfUpdate {
		return runSelfUpdate()
	}

	// --google-chat-only: run headless Google Chat bridge without requiring a TTY.
	if googleChatOnly {
		opts.interactive = true
		return runGoogleChatOnly(*debug || *debugShort, opts)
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

	// With --resume but no prompt: open interactive mode on the resumed session.
	if shouldRunInteractive(fs) {
		opts.interactive = true
		return runInteractive(*screenReader, *debug || *debugShort, opts)
	}

	fmt.Fprintln(os.Stderr, "sagittarius: interactive mode requires a terminal (stdin and stdout must be TTYs)")
	fmt.Fprintln(os.Stderr, "  try: sagittarius -p \"your prompt\"")
	return 1
}

// normalizeResumeArgs rewrites a bare --resume/-r (one with no value: either the
// last argument or immediately followed by another flag) into the explicit
// --resume=latest form. The stdlib flag package cannot express an optional-value
// flag, so without this a bare --resume would either fail parsing or swallow the
// next token. The space-separated value forms the fork accepts (`-r 1`,
// `--resume <uuid>`, `-r latest "query"`) are left untouched for normal parsing.
// Arguments after a "--" terminator are copied verbatim.
func normalizeResumeArgs(args []string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			out = append(out, args[i:]...)
			break
		}
		if a == "--resume" || a == "-r" {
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

// runListSessions prints all sessions for the current project and exits.
func runListSessions() int {
	projectRoot, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius: cannot determine working directory:", err)
		return 1
	}
	chatsDir, err := session.ChatsDir(projectRoot)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius:", err)
		return 1
	}
	infos, err := session.ListSessions(chatsDir, "")
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius: list sessions:", err)
		return 1
	}
	fmt.Print(session.FormatSessionList(infos))
	return 0
}

// runDeleteSession deletes a session by id or index and exits.
func runDeleteSession(identifier string) int {
	projectRoot, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius: cannot determine working directory:", err)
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

func exportSessionATIF(sessionID, outPath string, redactSecrets bool) error {
	wd, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("resolve cwd: %w", err)
	}
	chatsDir, err := session.ChatsDir(wd)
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
		outPath = filepath.Join(wd, outPath)
	}
	if err := os.WriteFile(outPath, b, 0644); err != nil {
		return fmt.Errorf("write atif: %w", err)
	}
	return nil
}

func runExportATIF(identifier, outPath string, redactSecrets bool) int {
	wd, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius:", err)
		return 1
	}
	chatsDir, err := session.ChatsDir(wd)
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

	if err := exportSessionATIF(res.Record.SessionID, outPath, redactSecrets); err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius: export atif:", err)
		return 1
	}
	if outPath != "" {
		fmt.Printf("Exported ATIF trajectory for session %s to %s\n", res.Record.SessionID, outPath)
	}
	return 0
}

func runAnalyzeTrajectory(target, compareTarget string, fmt_ outputFormat) int {
	trajA, err := loadOrResolveTrajectory(target)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius: analyze:", err)
		return 1
	}

	analysisA := trajectory.Analyze(trajA)

	if compareTarget != "" {
		trajB, err := loadOrResolveTrajectory(compareTarget)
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

func loadOrResolveTrajectory(target string) (*trajectory.Trajectory, error) {
	// Try loading as file first
	if b, err := os.ReadFile(target); err == nil {
		var traj trajectory.Trajectory
		if err := json.Unmarshal(b, &traj); err == nil && traj.SchemaVersion != "" {
			return &traj, nil
		}
	}

	// Try resolving as session ID or index
	wd, err := os.Getwd()
	if err != nil {
		return nil, fmt.Errorf("resolve cwd: %w", err)
	}
	chatsDir, err := session.ChatsDir(wd)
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
func runWorktreeStub(name string) int {
	wd, _ := os.Getwd()
	docs, err := config.LoadDocuments(wd)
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
							"sagittarius: --worktree is experimental and not yet fully implemented.\n"+
								"  The flag is accepted but git worktree creation is deferred (see AD-020).\n"+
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

func runHeadless(prompt string, opts runnerOptions, fmt_ outputFormat) int {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()

	runner, docs, runtime, sessID, baseProviderID, err := buildRunner(ctx, opts)
	if err != nil {
		writeStartupError(err)
		return 1
	}
	defer func() { _ = runtime.Close() }()
	defer func() { _ = runner.Close() }()

	if slash.IsBangInput(prompt) {
		app := newCLIApp(runner, docs, runtime, sessID, baseProviderID)
		events, err := app.HandleInput(ctx, prompt)
		if err != nil {
			fmt.Fprintln(os.Stderr, err.Error())
			return 1
		}
		switch fmt_ {
		case outputFormatJSON:
			return consumeHeadlessJSON(ctx, events, false)
		case outputFormatStreamJSON:
			return consumeHeadlessJSON(ctx, events, true)
		default:
			return consumeHeadlessBangText(events)
		}
	}

	exitCode := 0
	switch fmt_ {
	case outputFormatJSON:
		exitCode = runHeadlessJSON(ctx, runner, prompt, false)
	case outputFormatStreamJSON:
		exitCode = runHeadlessJSON(ctx, runner, prompt, true)
	default:
		if err := runner.RunHeadless(ctx, prompt, os.Stdout); err != nil {
			if errors.Is(err, context.Canceled) {
				return 130
			}
			fmt.Fprintln(os.Stderr, err.Error())
			return 1
		}
	}

	if opts.atifOut != "" {
		if err := exportSessionATIF(sessID, opts.atifOut, !opts.noRedact); err != nil {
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
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()

	if !strings.HasPrefix(command, "/") {
		command = "/" + command
	}

	runner, docs, runtime, sessID, baseProviderID, err := buildRunner(ctx, opts)
	if err != nil {
		writeStartupError(err)
		return 1
	}
	defer func() { _ = runtime.Close() }()
	defer func() { _ = runner.Close() }()

	app := newCLIApp(runner, docs, runtime, sessID, baseProviderID)

	events, err := app.HandleInput(ctx, command)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius:", err)
		return 1
	}

	exit := 0
	for ev := range events {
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
	return exit
}

// runHeadlessJSON emits events as JSON. streaming=true writes one JSON object
// per line (stream-json); streaming=false writes a single JSON object at the end.
func runHeadlessJSON(ctx context.Context, runner *agent.Runner, prompt string, streaming bool) int {
	events, err := runner.RunTurn(ctx, prompt)
	if err != nil {
		writeJSONError(err, streaming)
		return 1
	}
	return consumeHeadlessJSON(ctx, events, streaming)
}

func newCLIApp(runner *agent.Runner, docs *config.Documents, runtime *agent.Runtime, sessID, baseProviderID string) *agent.App {
	providerLabel := "ready"
	activeID := config.NormalizeProviderID(runner.ActiveProviderID())
	if activeID != "" {
		providerLabel = config.ProviderDisplayID(activeID)
	} else if docs != nil {
		if endpoint, epErr := provider.ResolveEndpointConfig(docs.Merged()); epErr == nil {
			providerLabel = config.ProviderDisplayID(endpoint.ProviderID)
		}
	}
	runtimeProviderID := startupRuntimeProviderID(docs, activeID, baseProviderID)
	cfg := agent.AppConfig{
		Runner:            runner,
		Runtime:           runtime,
		ProviderLabel:     providerLabel,
		Model:             runner.Model(),
		SessionID:         sessID,
		BaseProviderID:    baseProviderID,
		RuntimeProviderID: runtimeProviderID,
	}
	if docs != nil {
		cfg.Loader = docs.Loader()
		cfg.Settings = docs.Global
		cfg.Documents = docs
	}
	return agent.NewApp(cfg)
}

func consumeHeadlessBangText(events <-chan ui.StreamEvent) int {
	exit := 0
	for ev := range events {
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
	return exit
}

func consumeHeadlessJSON(ctx context.Context, events <-chan ui.StreamEvent, streaming bool) int {
	var textBuf strings.Builder
	for ev := range events {
		select {
		case <-ctx.Done():
			return 130
		default:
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
				return 1
			}
			writeJSONError(fmt.Errorf("%s", ev.Text), streaming)
			return 1
		case ui.StreamDone:
			if !streaming {
				emitJSONLine(map[string]string{"type": "text", "text": textBuf.String()})
			}
			return 0
		}
	}
	return 0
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
// fall back to io.Discard — never stderr — so the display stays clean.
func configureInteractiveLogging(debug bool) {
	level := slog.LevelInfo
	if debug {
		level = slog.LevelDebug
	}
	w := io.Discard
	if dir, err := storage.EnsureGlobalHome(); err == nil {
		logsDir := filepath.Join(dir, "logs")
		if mkErr := os.MkdirAll(logsDir, 0o700); mkErr == nil {
			if f, openErr := os.OpenFile(filepath.Join(logsDir, "sagittarius.log"),
				os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); openErr == nil {
				w = f
			}
		}
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: level})))
}

// openVerboseChatLog opens (creating if needed) the --log-verbose transcript
// file for sessionID under ~/.sagittarius/logs/, appending across resumes of
// the same session. Distinct from configureInteractiveLogging's
// sagittarius.log: this file is a full record of every request sent to the
// model and every response/tool result received (see internal/agent/verboselog.go),
// not operational log lines, so it stays separate and human-readable even when
// --debug is off.
func openVerboseChatLog(sessionID string) (*os.File, error) {
	dir, err := storage.EnsureGlobalHome()
	if err != nil {
		return nil, fmt.Errorf("resolve sagittarius home: %w", err)
	}
	logsDir := filepath.Join(dir, "logs")
	if err := os.MkdirAll(logsDir, 0o700); err != nil {
		return nil, fmt.Errorf("create logs dir: %w", err)
	}
	name := strings.TrimSpace(sessionID)
	if name == "" {
		name = time.Now().Format("20060102-150405")
	}
	path := filepath.Join(logsDir, fmt.Sprintf("chat-verbose-%s.log", name))
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	// Best-effort header line: this is a debug transcript, so a write
	// failure here must not abort startup.
	_, _ = fmt.Fprintf(f, "\n########## sagittarius --log-verbose started %s (session %s) ##########\n",
		time.Now().Format(time.RFC3339), sessionID)
	return f, nil
}

func runInteractive(screenReader bool, debug bool, opts runnerOptions) int {
	configureInteractiveLogging(debug)

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()

	runner, docs, runtime, sessID, baseProviderID, err := buildRunner(ctx, opts)
	if err != nil {
		writeStartupError(err)
		return 1
	}
	defer func() { _ = runtime.Close() }()
	defer func() { _ = runner.Close() }()

	needsOnboarding := startupNeedsOnboarding(ctx, docs, runner)

	providerLabel := "Setup required"
	runtimeProviderID := ""
	if !needsOnboarding {
		activeID := config.NormalizeProviderID(runner.ActiveProviderID())
		if activeID != "" {
			providerLabel = config.ProviderDisplayID(activeID)
			runtimeProviderID = startupRuntimeProviderID(docs, activeID, baseProviderID)
		} else {
			endpoint, endpointErr := provider.ResolveEndpointConfig(docs.Merged())
			if endpointErr != nil {
				writeStartupError(endpointErr)
				return 1
			}
			providerLabel = config.ProviderDisplayID(endpoint.ProviderID)
		}
	}

	app := agent.NewApp(agent.AppConfig{
		Runner:            runner,
		Runtime:           runtime,
		ProviderLabel:     providerLabel,
		Model:             runner.Model(),
		Loader:            docs.Loader(),
		Settings:          docs.Global,
		Documents:         docs,
		SessionID:         sessID,
		BaseProviderID:    baseProviderID,
		RuntimeProviderID: runtimeProviderID,
		ScreenReader:      screenReader,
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
		if wd, _ := os.Getwd(); wd != "" {
			notice = computeResumeOffer(wd, sessID)
		}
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

	resolvedChat := config.ResolveGoogleChat(docs.Global, docs.Project)
	if opts.googleChat || resolvedChat.Enabled {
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

	runner, docs, runtime, sessID, baseProviderID, err := buildRunner(ctx, opts)
	if err != nil {
		writeStartupError(err)
		return 1
	}
	defer func() { _ = runtime.Close() }()
	defer func() { _ = runner.Close() }()

	activeID := config.NormalizeProviderID(runner.ActiveProviderID())
	providerLabel := config.ProviderDisplayID(activeID)
	runtimeProviderID := startupRuntimeProviderID(docs, activeID, baseProviderID)
	if providerLabel == "" {
		endpoint, endpointErr := provider.ResolveEndpointConfig(docs.Merged())
		if endpointErr != nil {
			writeStartupError(endpointErr)
			return 1
		}
		providerLabel = config.ProviderDisplayID(endpoint.ProviderID)
	}
	app := agent.NewApp(agent.AppConfig{
		Runner:            runner,
		Runtime:           runtime,
		ProviderLabel:     providerLabel,
		Model:             runner.Model(),
		Loader:            docs.Loader(),
		Settings:          docs.Global,
		Documents:         docs,
		SessionID:         sessID,
		BaseProviderID:    baseProviderID,
		RuntimeProviderID: runtimeProviderID,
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

// runnerOptions carries the resolved CLI inputs buildRunner needs. Zero values
// are valid: empty modelOverride/resume disable those features, approvalMode
// defaults to ApprovalDefault, and a nil modeOverride falls back to the settings
// default mode.
type runnerOptions struct {
	modelOverride string
	interactive   bool
	resume        string
	approvalMode  agent.ApprovalMode
	modeOverride  *modes.Mode
	// logVerbose enables --log-verbose: a full request/response/tool-result
	// transcript written to disk for bug reports (see openVerboseChatLog).
	logVerbose bool
	// screenOverride is --screen for this process. Empty uses ui.screen.
	screenOverride string
	readOnly       *bool
	googleChat     bool
	atifOut        string
	noRedact       bool
}

// buildRunner constructs a Runner, optionally loading a resumed session.
// The returned session ID keys snapshots, context-manager state, and UI telemetry.
// baseProviderID is the canonical provider id that was active before any mode-driven
// startup override; callers should seed App.BaseProviderID with it.
func buildRunner(ctx context.Context, opts runnerOptions) (*agent.Runner, *config.Documents, *agent.Runtime, string, string, error) {
	modelOverride := opts.modelOverride
	interactive := opts.interactive
	resume := opts.resume

	wd, err := os.Getwd()
	if err != nil {
		return nil, nil, nil, "", "", fmt.Errorf("resolve working directory: %w", err)
	}
	docs, err := config.LoadDocuments(wd)
	if err != nil {
		return nil, nil, nil, "", "", err
	}

	// Clean up any stale (provider, model) pins (e.g. from older unqualified configs)
	// on startup. Project pins are validated against docs.Merged() so pins to
	// global custom providers or global curated activeModels are preserved.
	if provider.PruneModelOverrides(docs.Global) {
		_ = docs.Save(config.ScopeGlobal)
	}
	if docs.ProjectAvailable() && docs.Project != nil {
		if provider.PruneModelOverridesAgainst(docs.Project, docs.Merged()) {
			_ = docs.Save(config.ScopeProject)
		}
	}

	// settings is the merged view (project wins); dialogs still mutate docs.Global.
	settings := docs.Merged()

	// Resolve the initial mode and any CLI --model / mode-provider override
	// before checking NeedsProviderSetup, so `-m <provider>/<model>` targeting
	// a configured provider skips onboarding even when persisted providers.active
	// has no API key (or is unset).
	initialMode := modes.DefaultFromSettings(settings)
	if opts.modeOverride != nil {
		initialMode = *opts.modeOverride
	}
	baseProviderID := config.NormalizeProviderID(settings.ActiveProvider())
	effectiveSettings := settings
	cliModel := ""
	if modelOverride != "" {
		// An explicit --model / -m pins the startup model and takes
		// precedence over a mode's provider override so the model is never
		// sent to a different provider's endpoint.
		cliProv, resolvedCLIModel := resolveCLIModelOverride(settings, baseProviderID, modelOverride)
		cliModel = resolvedCLIModel
		if cliProv != "" && cliProv != baseProviderID {
			effectiveSettings = provider.WithActiveProvider(settings, cliProv)
			if baseProviderID == "" {
				baseProviderID = cliProv
			}
		}
	} else if modeProvider, _ := modes.ResolveModeOverride(initialMode, settings.Sagittarius); modeProvider != "" {
		modeProvider = config.NormalizeProviderID(modeProvider)
		if modeProvider != baseProviderID {
			// Apply on a shallow copy so docs.Global / docs.Merged() are
			// never mutated in place by a mode's temporary provider.
			effectiveSettings = provider.WithActiveProvider(settings, modeProvider)
		}
	}

	needsSetup := interactive && agent.NeedsProviderSetup(ctx, effectiveSettings)

	var endpoint provider.EndpointConfig
	var endpointErr error
	if !needsSetup {
		endpoint, endpointErr = provider.ResolveEndpointConfig(effectiveSettings)
		if endpointErr != nil {
			return nil, nil, nil, "", "", endpointErr
		}
	}

	providerDefaultModel := agent.PlaceholderModel()
	if !needsSetup {
		providerDefaultModel = endpoint.Model
	}
	model := providerDefaultModel
	modelPinned := !needsSetup && cliModel != ""
	if modelPinned {
		model = cliModel
	}

	gen, genErr := provider.NewContentGenerator(ctx, effectiveSettings)
	if genErr != nil {
		if !needsSetup && (!interactive || !errors.Is(genErr, credentials.ErrAPIKeyMissing)) {
			return nil, nil, nil, "", "", genErr
		}
	}

	sessID := persistentSessionID()

	allowFix := config.VerifyAllowFix(settings, nil)
	symbolsEnabled, symbolsPreferGopls := resolveSymbolsFlags(settings)
	webSearchEnabled, webFetchEnabled := resolveWebFlags(ctx, settings)

	spillDir := ""
	if tmpDir, tmpErr := storage.ProjectTmpDir(wd); tmpErr == nil {
		spillDir = filepath.Join(tmpDir, "spill")
	}

	skillsEnabled := config.SkillsEnabled(settings, nil)
	runtime, err := agent.NewRuntime(ctx, agent.RuntimeConfig{
		Settings:                 settings,
		WorkDir:                  wd,
		ClientName:               "sagittarius",
		ClientVersion:            version.String(),
		Trusted:                  true,
		AllowFix:                 allowFix,
		EditEnabled:              config.EditEnabled(settings, nil),
		ResearchSubagentsEnabled: config.ResearchSubagentsEnabled(settings, nil),
		CodingSubagentsEnabled:   config.CodingSubagentsEnabled(settings, nil),
		PruneToolSchemas:         config.PruneToolSchemasEnabled(settings, nil),
		SymbolsEnabled:           symbolsEnabled,
		SymbolsPreferGopls:       symbolsPreferGopls,
		WebSearchEnabled:         webSearchEnabled,
		WebFetchEnabled:          webFetchEnabled,
		SpillDir:                 spillDir,
		ScriptToolEnabled:        config.ScriptToolEnabled(settings, nil),
		ScratchpadEnabled:        config.ScratchpadEnabled(settings, nil),
		SkillsEnabled:            &skillsEnabled,
	})
	if err != nil {
		return nil, nil, nil, "", "", err
	}

	// Resolve session (resume or fresh).
	var sessRecorder *session.Recorder
	var initialHistory []provider.Message
	var initialGrants []string
	var initialGoal *goal.Snapshot
	var initialGrill *grill.Snapshot
	var initialConstraints []string
	var initialReadOnly *bool
	var initialScratchpad string

	projectRoot := wd
	if projectRoot == "" {
		// A failed working-directory lookup is fatal when the user explicitly
		// asked to resume — silently starting a fresh session would discard the
		// request. Otherwise it only disables recording, which we log and skip.
		if resume != "" {
			_ = runtime.Close()
			return nil, nil, nil, "", "", fmt.Errorf("resume session: resolve working directory: cannot determine cwd")
		}
		slog.Warn("session recording disabled: cannot determine working directory")
	}
	if projectRoot != "" && resume != "" {
		chatsDir, cdErr := session.ChatsDir(projectRoot)
		if cdErr != nil {
			_ = runtime.Close()
			return nil, nil, nil, "", "", fmt.Errorf("resume session: %w", cdErr)
		}
		sel := session.NewSelector(chatsDir, sessID)
		result, selErr := sel.ResolveSession(resume)
		if selErr != nil {
			_ = runtime.Close()
			return nil, nil, nil, "", "", fmt.Errorf("resume session: %w", selErr)
		}
		if id := strings.TrimSpace(result.Record.SessionID); id != "" {
			sessID = id
		}
		slog.Info("resuming session", "info", result.DisplayInfo)
		initialHistory = session.ConvertToProviderHistory(result.Record)
		initialGrants = result.Record.SessionGrants
		initialGoal = result.Record.Goal
		initialGrill = result.Record.Grill
		initialConstraints = result.Record.Constraints
		initialReadOnly = result.Record.ReadOnly
		initialScratchpad = result.Record.Scratchpad
		effectivePreset := ""
		if effectiveSettings != nil {
			effectivePreset = config.EffectiveSystemPromptID(effectiveSettings, effectiveSettings.ActiveProvider(), model)
		}
		mgr, mgrErr := session.NewManagerForResumeWithConfig(projectRoot, sessID, result, session.RecorderConfig{
			AgentVersion:  version.String(),
			PersonaPreset: effectivePreset,
		})
		if mgrErr != nil {
			slog.Warn("session recording disabled: cannot open recorder for resumed session", "err", mgrErr)
		} else {
			sessRecorder = mgr.Recorder()
		}
	} else if projectRoot != "" {
		hash := session.ProjectHash(projectRoot)
		chatsDir, cdErr := session.ChatsDir(projectRoot)
		if cdErr != nil {
			slog.Warn("session recording disabled: cannot resolve chats dir", "err", cdErr)
		} else {
			preset := ""
			if effectiveSettings != nil {
				preset = config.EffectiveSystemPromptID(effectiveSettings, effectiveSettings.ActiveProvider(), model)
			}
			sessRecorder = session.NewRecorderWithConfig(chatsDir, sessID, hash, "main", session.RecorderConfig{
				AgentVersion:  version.String(),
				PersonaPreset: preset,
			})
		}
	}

	// Resolve project-boundary + snapshot policy from the already-merged settings.
	boundary, snapMgr := resolveBoundaryAndSnapshots(settings, projectRoot, sessID)

	// Resolve read-only posture overrides (CLI flag beats config setting beats resume)
	if opts.readOnly != nil && *opts.readOnly {
		ro := true
		initialReadOnly = &ro
	} else if initialReadOnly == nil {
		ro := config.ResolveReadOnly(settings, false)
		if ro {
			initialReadOnly = &ro
		}
	}

	if sessRecorder != nil && initialReadOnly != nil {
		_ = sessRecorder.SetReadOnly(*initialReadOnly)
	}

	// Acquire the session liveness lock so a later launch can tell this running
	// process apart from an abandoned session. Best-effort: a nil release means
	// we are simply not registered as the live holder (the process still runs).
	var livenessRelease func()
	var livenessDir string
	if projectRoot != "" {
		if tmpDir, err := storage.ProjectTmpDir(projectRoot); err == nil {
			livenessDir = tmpDir
			livenessRelease = session.Acquire(tmpDir, session.LivenessInfo{SessionID: sessID})
		}
	}

	// --log-verbose is opt-in and rarely used (bug reports only); a failure to
	// open the transcript file is never fatal to the run.
	var verboseLog *os.File
	if opts.logVerbose {
		verboseLog, err = openVerboseChatLog(sessID)
		if err != nil {
			slog.Warn("verbose chat logging disabled", "error", err)
			verboseLog = nil
		}
	}

	globalHome, _ := storage.EnsureGlobalHome()
	plansDir := filepath.Join(wd, "docs", "plans")
	hooksReg := hooks.NewRegistry(globalHome, wd, plansDir)
	var globalHooks, projectHooks *config.HooksConfig
	if docs.Global != nil {
		globalHooks = docs.Global.GetHooks()
	}
	if docs.Project != nil {
		projectHooks = docs.Project.GetHooks()
	}
	hooksReg.LoadConfig(globalHooks, projectHooks)

	runnerCfg := agent.RunnerConfig{
		Runtime:              runtime,
		Generator:            gen,
		Model:                model,
		WorkDir:              wd,
		Interactive:          interactive,
		ApprovalMode:         opts.approvalMode,
		SessionRecorder:      sessRecorder,
		InitialHistory:       initialHistory,
		InitialSessionGrants: initialGrants,
		InitialGoal:          initialGoal,
		InitialGrill:         initialGrill,
		InitialConstraints:   initialConstraints,
		InitialReadOnly:      initialReadOnly,
		InitialScratchpad:    initialScratchpad,
		Settings:             effectiveSettings,
		InitialMode:          initialMode,
		ModelPinned:          modelPinned,
		ProviderDefaultModel: providerDefaultModel,
		ProjectBoundary:      boundary,
		Snapshotter:          snapMgr,
		AllowFix:             allowFix,
		LivenessRelease:      livenessRelease,
		LivenessDir:          livenessDir,
		LivenessKey:          sessID,
		HooksRegistry:        hooksReg,
		SpillDir:             spillDir,
		ScriptToolEnabled:    config.ScriptToolEnabled(settings, nil),
	}
	// Assign only when non-nil: a nil *os.File stored in the io.WriteCloser
	// field would be a non-nil interface wrapping a nil pointer, breaking the
	// nil-safety contract verboseLog.go relies on.
	if verboseLog != nil {
		runnerCfg.VerboseLog = verboseLog
	}
	runner, err := agent.NewRunner(runnerCfg)
	if err != nil {
		if verboseLog != nil {
			_ = verboseLog.Close()
		}
		_ = runtime.Close()
		return nil, nil, nil, "", "", err
	}
	// Build the context manager after the runner so its summarizer reads the
	// runner's live (mode-resolved) model rather than the startup default.
	runner.SetContextManager(agent.NewContextManager(effectiveSettings, gen,
		runner.Model,
		runner.CompressionModel,
		runner.ActiveProviderID,
		func() string { return runner.InteractionMode().String() },
		sessID,
		runner.RecordUsage,
		runner.OnWillCompress))
	if reg := runtime.Registry(); reg != nil {
		runner.SetRegistry(reg)
	}
	if genErr != nil {
		runner.SetGeneratorError(genErr)
	}

	startSource := "startup"
	if resume != "" {
		startSource = "resume"
	}
	_, _ = runner.FireHookEvent(ctx, hooks.EventSessionStart, startSource, func(inp *hooks.HookInput) {
		inp.SessionStartSource = startSource
	}, nil)

	return runner, docs, runtime, sessID, baseProviderID, nil
}

// startupNeedsOnboarding checks whether interactive onboarding is required
// against the runner's effective startup provider (accounting for CLI
// `--model <provider>/<model>` and mode-provider overrides) rather than raw
// docs.Merged().
func startupNeedsOnboarding(ctx context.Context, docs *config.Documents, runner *agent.Runner) bool {
	var effective *config.Settings
	if docs != nil {
		effective = docs.Merged()
	}
	if runner != nil {
		if activeID := config.NormalizeProviderID(runner.ActiveProviderID()); activeID != "" {
			effective = provider.WithActiveProvider(effective, activeID)
		}
	}
	return agent.NeedsProviderSetup(ctx, effective)
}

// startupRuntimeProviderID returns activeID when the live startup provider
// differs from either baseProviderID or the persisted active provider in docs,
// so App.effectiveSettings() keeps routing to the CLI/mode-selected provider.
func startupRuntimeProviderID(docs *config.Documents, activeID, baseProviderID string) string {
	activeID = config.NormalizeProviderID(activeID)
	if activeID == "" {
		return ""
	}
	persistedActive := ""
	if docs != nil && docs.Merged() != nil {
		persistedActive = config.NormalizeProviderID(docs.Merged().ActiveProvider())
	}
	if activeID != config.NormalizeProviderID(baseProviderID) || activeID != persistedActive {
		return activeID
	}
	return ""
}

// resolveCLIModelOverride parses a CLI --model / -m value into a canonical
// provider id and model name. It supports `<provider>/<model>` qualification
// (e.g. `anthropic/claude-opus-5-5` or `gemini/gemini-4-carbon`) while keeping
// slash-bearing model ids on the active provider (e.g. OpenRouter's
// `anthropic/claude-opus-5.5`) intact when they match the active provider.
func resolveCLIModelOverride(settings *config.Settings, baseProviderID, raw string) (providerID, model string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return baseProviderID, ""
	}
	prefix, rest, hasSlash := strings.Cut(raw, "/")
	if !hasSlash || prefix == "" || rest == "" {
		return baseProviderID, raw
	}

	pairs := provider.AllActiveModels(settings)
	baseNorm := config.NormalizeProviderID(baseProviderID)
	// First, if the full slash-bearing string is already an active model on the
	// current provider (typical for OpenRouter), do not split it.
	for _, p := range pairs {
		if config.NormalizeProviderID(p.ProviderID) == baseNorm && p.Model == raw {
			return baseNorm, raw
		}
	}
	// Next, match `<provider>/<model>` against any curated active pair.
	for _, p := range pairs {
		if (p.DisplayID == prefix || p.ProviderID == prefix) && p.Model == rest {
			return config.NormalizeProviderID(p.ProviderID), p.Model
		}
	}
	// Finally, if the prefix names a configured provider (built-in or custom)
	// and the active provider is not an OpenRouter-style slash aggregator,
	// route to that provider.
	if baseNorm != "openrouter" {
		if _, ok := config.LookupBuiltInProvider(prefix); ok {
			return config.NormalizeProviderID(prefix), rest
		}
		normPrefix := config.NormalizeProviderID(prefix)
		if settings != nil && settings.Providers != nil {
			if _, ok := settings.Providers.Custom[normPrefix]; ok {
				return normPrefix, rest
			}
		}
	}
	return baseNorm, raw
}

// resolveBoundaryAndSnapshots reads the boundary + snapshot policy from the
// already-merged settings and constructs the per-session snapshot manager.
// projectRoot may be "" (working dir unknown), in which case snapshots are
// disabled and the merged boundary flag still applies.
func resolveBoundaryAndSnapshots(merged *config.Settings, projectRoot, sessID string) (bool, *snapshot.Manager) {
	boundary := config.ProjectBoundaryEnforced(merged, nil)

	if projectRoot == "" || !config.SnapshotsEnabled(merged, nil) {
		return boundary, nil
	}

	mgr, err := snapshot.NewManager(projectRoot, sessID, snapshot.Options{
		MaxFileBytes: config.SnapshotMaxFileBytes(merged, nil),
	})
	if err != nil {
		slog.Warn("file snapshots disabled", "error", err)
		return boundary, nil
	}
	return boundary, mgr
}

// resolveSymbolsFlags reads the find_symbol tool flags from the already-merged
// settings. Both default to true (feature on).
func resolveSymbolsFlags(merged *config.Settings) (enabled, preferGopls bool) {
	return config.SymbolsEnabled(merged, nil),
		config.SymbolsPreferGopls(merged, nil)
}

// resolveWebFlags reads the web-tool flags from the already-merged settings.
func resolveWebFlags(_ context.Context, merged *config.Settings) (searchEnabled, fetchEnabled bool) {
	return config.WebSearchEnabled(merged, nil), config.WebFetchEnabled(merged, nil)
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
		if info.IsCurrentSession {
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

func runSelfUpdate() int {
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
	res, err := selfupdate.Install(context.Background(), opts)
	if err != nil {
		if err.Error() == "already at latest version" {
			fmt.Println("Sagittarius is up to date.")
			return 0
		}
		fmt.Fprintf(os.Stderr, "Update failed: %v\n", err)
		return 1
	}

	fmt.Printf("Successfully installed %s. Restart sagittarius to use it.\n", res.Version)
	return 0
}

// historyToScrollback converts a provider message history into ui.ScrollbackEntry
// blocks for seeding the TUI on startup (e.g. after --resume). Only text-bearing
// user and model turns are included; tool calls and tool responses are skipped.
func historyToScrollback(history []provider.Message) []ui.ScrollbackEntry {
	if len(history) == 0 {
		return nil
	}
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
		if strings.TrimSpace(text) == "" {
			continue
		}
		role := ui.ScrollbackUser
		if msg.Role == provider.RoleModel {
			role = ui.ScrollbackAssistant
		}
		entries = append(entries, ui.ScrollbackEntry{Role: role, Text: text})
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
