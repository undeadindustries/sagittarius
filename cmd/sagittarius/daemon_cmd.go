package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/daemon"
	"github.com/undeadindustries/sagittarius/internal/storage"
	"github.com/undeadindustries/sagittarius/pkg/client"
)

func runDaemonCommand(args []string) int {
	if len(args) > 0 {
		switch strings.ToLower(strings.TrimSpace(args[0])) {
		case "help", "-h", "--help":
			printDaemonUsage()
			return 0
		}
	}
	sub := "run"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub = strings.ToLower(strings.TrimSpace(args[0]))
		args = args[1:]
	}
	if sub == "tls" {
		return runDaemonTLSCommand(args)
	}

	fs := flag.NewFlagSet("sagittarius daemon "+sub, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	socketFlag := fs.String("socket", "", "override Unix domain socket path")
	whenIdleFlag := fs.Bool("when-idle", false, "wait for in-flight turns to finish before stopping")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	sockPath := strings.TrimSpace(*socketFlag)
	if sockPath == "" {
		var err error
		sockPath, err = daemon.ResolveSocketPath()
		if err != nil {
			fmt.Fprintln(os.Stderr, "sagittarius daemon:", err)
			return 1
		}
	}

	switch sub {
	case "run", "start":
		return runDaemonForeground(sockPath)
	case "status":
		return runDaemonStatus(sockPath)
	case "stop":
		return runDaemonStop(sockPath, *whenIdleFlag)
	case "install":
		return runDaemonInstall()
	case "uninstall":
		return runDaemonUninstall()
	case "bridge":
		return runDaemonBridge(sockPath)
	default:
		fmt.Fprintf(os.Stderr, "sagittarius daemon: unknown subcommand %q (expected run|status|stop|install|uninstall|bridge|tls)\n", sub)
		return 2
	}
}

func printDaemonUsage() {
	fmt.Fprintln(os.Stderr, `Usage: sagittarius daemon [subcommand] [flags]

Subcommands:
  run        Run the per-user daemon in the foreground (default)
  status     Show running daemon PID, version, active sessions, and socket
  stop       Stop the running daemon (--when-idle waits for active turns)
  install    Install the per-user background service manifest
  uninstall  Remove the per-user background service manifest
  bridge     Bridge stdin/stdout to the local Unix daemon socket
  tls        Manage daemon TCP+mTLS certificates and enrolled clients

Flags:
  --socket string   override Unix domain socket path
  --when-idle       wait for in-flight turns to finish before stopping`)
}

// configureDaemonLogging routes daemon structured logs to
// ~/.sagittarius/logs/daemon.log. Interactive foreground runs fan out to both
// stderr and daemon.log via slog.NewMultiHandler; auto-spawned runs already
// have stderr redirected to daemon.log, so they write only via fileHandler to
// avoid duplicating every log line.
func configureDaemonLogging() func() error {
	opts := &slog.HandlerOptions{Level: slog.LevelInfo}
	var logFile *os.File
	if dir, err := storage.EnsureGlobalHome(); err == nil {
		logsDir := filepath.Join(dir, "logs")
		if mkErr := os.MkdirAll(logsDir, 0o700); mkErr == nil {
			if f, openErr := os.OpenFile(filepath.Join(logsDir, "daemon.log"),
				os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); openErr == nil {
				logFile = f
			}
		}
	}
	interactive := os.Getenv(client.DaemonAutoSpawnedEnv) == ""
	switch {
	case logFile != nil && interactive:
		stderrHandler := slog.NewTextHandler(os.Stderr, opts)
		fileHandler := slog.NewTextHandler(logFile, opts)
		slog.SetDefault(slog.New(slog.NewMultiHandler(stderrHandler, fileHandler)))
		return logFile.Close
	case logFile != nil:
		slog.SetDefault(slog.New(slog.NewTextHandler(logFile, opts)))
		return logFile.Close
	default:
		slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, opts)))
		return func() error { return nil }
	}
}

func runDaemonForeground(sockPath string) int {
	closeLog := configureDaemonLogging()
	defer func() { _ = closeLog() }()

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	cleanupRedirectedCanonicalRunDir()

	idleExit, idleExplicit, err := daemonIdleExitFromEnv()
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius daemon:", err)
		return 1
	}
	srv, err := daemon.NewServer(daemon.ServerOptions{
		SocketPath:       sockPath,
		IdleExitAfter:    idleExit,
		IdleExitExplicit: idleExplicit,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius daemon:", err)
		return 1
	}
	defer func() { _ = srv.Close() }()

	if err := srv.ListenAndServe(ctx); err != nil {
		if errors.Is(err, daemon.ErrDaemonAlreadyRunning) {
			return 0
		}
		fmt.Fprintln(os.Stderr, "sagittarius daemon:", err)
		return 1
	}
	return 0
}

// cleanupRedirectedCanonicalRunDir removes an empty leftover <canonical>/run
// directory when home.json redirects the global home away from ~/.sagittarius.
// os.Remove only succeeds when the directory is empty, so an in-use socket or
// lock file is never touched.
func cleanupRedirectedCanonicalRunDir() {
	ptrPath, err := config.HomePointerPath()
	if err != nil {
		return
	}
	if _, statErr := os.Stat(ptrPath); statErr != nil {
		return
	}
	canonicalDir, err := config.CanonicalSagittariusDir()
	if err != nil {
		return
	}
	activeDir, err := config.ResolveSagittariusDir()
	if err != nil {
		return
	}
	if filepath.Clean(activeDir) == filepath.Clean(canonicalDir) {
		return
	}
	// Best-effort cleanup of an empty directory left by a pre-restart daemon.
	_ = os.Remove(filepath.Join(canonicalDir, "run"))
}

const (
	// daemonIdleExitEnv names the idle timeout override. It is an environment
	// variable rather than a flag because daemons are usually auto-spawned by a
	// client, and the environment passes across CLI version skew cleanly.
	daemonIdleExitEnv = "SAGITTARIUS_DAEMON_IDLE_EXIT"
	// defaultAutoSpawnIdleExit reaps client-spawned daemons after 3 hours with
	// no clients, no turns, and no background processes, while explicit
	// `sagittarius daemon` runs and installed services stay up indefinitely.
	defaultAutoSpawnIdleExit = 3 * time.Hour
)

// daemonIdleExitFromEnv resolves the idle timeout from SAGITTARIUS_DAEMON_IDLE_EXIT
// (a Go duration such as "30m", or "0"/"off"/"never" to disable) and falls back
// to defaultAutoSpawnIdleExit when SAGITTARIUS_DAEMON_AUTOSPAWNED=1. A malformed
// value is an error so a typo cannot silently disable the timeout.
func daemonIdleExitFromEnv() (d time.Duration, explicit bool, err error) {
	raw := strings.TrimSpace(os.Getenv(daemonIdleExitEnv))
	if raw != "" {
		switch strings.ToLower(raw) {
		case "0", "off", "never", "false":
			return 0, true, nil
		}
		d, err := time.ParseDuration(raw)
		if err != nil {
			return 0, false, fmt.Errorf("%s=%q: %w", daemonIdleExitEnv, raw, err)
		}
		if d < 0 {
			return 0, false, fmt.Errorf("%s=%q: must not be negative", daemonIdleExitEnv, raw)
		}
		return d, true, nil
	}
	auto := strings.TrimSpace(os.Getenv(client.DaemonAutoSpawnedEnv))
	if auto == "1" || strings.EqualFold(auto, "true") {
		return defaultAutoSpawnIdleExit, false, nil
	}
	return 0, false, nil
}

func runDaemonStatus(sockPath string) int {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	cli, err := client.Dial(ctx, sockPath)
	if err != nil {
		fmt.Printf("stopped (socket %s)\n", sockPath)
		return 1
	}
	defer func() { _ = cli.Close() }()

	info, err := cli.DaemonInfo(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius daemon status:", err)
		return 1
	}
	fmt.Printf("running pid=%d version=%s sessions=%d active_turns=%d socket=%s\n",
		info.PID, info.Version, info.ActiveSessions, info.ActiveTurns, sockPath)
	if info.TCP != nil {
		if info.TCP.Active {
			fmt.Printf("tcp=active listen=%s\n", info.TCP.Listen)
			if info.TCP.WarnAllInterfaces {
				fmt.Fprintln(os.Stderr, "WARNING: TCP+mTLS listener is bound to all network interfaces (0.0.0.0 / ::)")
			}
		} else if info.TCP.Error != "" {
			fmt.Printf("tcp=error listen=%s error=%s\n", info.TCP.Listen, info.TCP.Error)
		}
	}
	return 0
}

func runDaemonStop(sockPath string, whenIdle bool) int {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	cli, err := client.Dial(ctx, sockPath)
	if err != nil {
		fmt.Printf("daemon is not running (%s)\n", sockPath)
		return 0
	}
	defer func() { _ = cli.Close() }()

	res, err := cli.DaemonShutdown(ctx, whenIdle)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius daemon stop:", err)
		return 1
	}
	if res.ShuttingDown {
		fmt.Println("Stopped sagittarius daemon.")
	} else if res.RestartPending {
		fmt.Println("Scheduled daemon shutdown once active turns finish.")
	}
	return 0
}

func runDaemonInstall() int {
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius daemon install:", err)
		return 1
	}
	home, err := storage.EnsureGlobalHome()
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius daemon install:", err)
		return 1
	}
	unitPath, err := daemon.InstallUserService(exe, home)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius daemon install:", err)
		return 1
	}
	fmt.Printf("Installed user service manifest at %s\n", unitPath)
	return 0
}

func runDaemonUninstall() int {
	unitPath, err := daemon.UninstallUserService()
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius daemon uninstall:", err)
		return 1
	}
	fmt.Printf("Removed user service manifest %s\n", unitPath)
	return 0
}

// runDaemonBridge pipes stdin/stdout to the user's Unix daemon socket (starting
// the daemon if needed) so `ssh <host> sagittarius daemon bridge` gives remote
// Protocol v2 clients peer-UID-authenticated access without opening any TCP port.
func runDaemonBridge(sockPath string) int {
	if term.IsTerminal(int(os.Stdin.Fd())) {
		fmt.Fprintln(os.Stderr, "sagittarius daemon bridge: stdin is a terminal; expected an SSH stdio pipe")
		return 2
	}
	dialCtx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	exe, _ := os.Executable()
	conn, err := client.DialRawDaemonConn(dialCtx, sockPath, exe)
	cancel()
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius daemon bridge:", err)
		return 1
	}
	defer func() { _ = conn.Close() }()

	doneOut := make(chan struct{})
	go func() {
		defer close(doneOut)
		_, _ = io.Copy(os.Stdout, conn)
	}()

	doneIn := make(chan struct{})
	go func() {
		defer close(doneIn)
		_, _ = io.Copy(conn, os.Stdin)
		if cw, ok := conn.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		} else if uc, ok := conn.(*net.UnixConn); ok {
			_ = uc.CloseWrite()
		} else {
			_ = conn.Close()
		}
	}()

	select {
	case <-doneOut:
		// Remote daemon closed the socket; close conn and exit immediately so
		// the SSH child closes stdout and local clients observe EOF instead of
		// hanging on os.Stdin.
		_ = conn.Close()
		return 0
	case <-doneIn:
		<-doneOut
		return 0
	}
}
