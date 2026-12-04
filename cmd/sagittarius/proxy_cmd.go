package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	"github.com/undeadindustries/sagittarius/internal/storage"
	"github.com/undeadindustries/sagittarius/internal/toolhost"
	"github.com/undeadindustries/sagittarius/internal/version"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

type stdioReadWriteCloser struct {
	r io.Reader
	w io.WriteCloser
}

func (s stdioReadWriteCloser) Read(p []byte) (int, error)  { return s.r.Read(p) }
func (s stdioReadWriteCloser) Write(p []byte) (int, error) { return s.w.Write(p) }
func (s stdioReadWriteCloser) Close() error                { return s.w.Close() }

func runProxyCommand(args []string) int {
	fs := flag.NewFlagSet("sagittarius proxy", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	rootFlag := fs.String("root", "", "required absolute workspace directory on this host")
	allowUnconfined := fs.Bool("allow-unconfined", false, "permit unconfined host paths when client policy disables boundary enforcement")
	allowTTY := fs.Bool("allow-tty", false, "do not reject interactive terminal stdin (for manual debugging)")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	root := strings.TrimSpace(*rootFlag)
	if root == "" {
		fmt.Fprintln(os.Stderr, "sagittarius proxy: --root <abs-path> is required")
		return 2
	}
	if !filepath.IsAbs(root) {
		fmt.Fprintf(os.Stderr, "sagittarius proxy: --root %q must be an absolute path\n", root)
		return 2
	}
	if !*allowTTY && isCharDevice(os.Stdin) {
		fmt.Fprintln(os.Stderr, "sagittarius proxy: refusing to run on an interactive TTY (intended for ssh stdio NDJSON)")
		return 2
	}

	logFile := openProxyLogFile()
	if logFile != nil {
		defer func() { _ = logFile.Close() }()
		slog.SetDefault(slog.New(slog.NewTextHandler(logFile, &slog.HandlerOptions{Level: slog.LevelInfo})))
	} else {
		slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	}

	srv, err := toolhost.NewServer(toolhost.ServerOptions{
		Root:            root,
		AllowUnconfined: *allowUnconfined,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius proxy:", err)
		return 1
	}
	defer func() { _ = srv.Close() }()

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	rw := stdioReadWriteCloser{r: os.Stdin, w: os.Stdout}
	if err := srv.Serve(ctx, rw); err != nil && ctx.Err() == nil {
		slog.Error("proxy serve exited with error", "error", err)
		return 1
	}
	return 0
}

func isCharDevice(f *os.File) bool {
	if f == nil {
		return false
	}
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	return fi.Mode()&os.ModeCharDevice != 0
}

func openProxyLogFile() *os.File {
	dir, err := storage.EnsureGlobalHome()
	if err != nil {
		return nil
	}
	logsDir := filepath.Join(dir, "logs")
	if err := os.MkdirAll(logsDir, 0o700); err != nil {
		return nil
	}
	f, err := os.OpenFile(filepath.Join(logsDir, "proxy.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil
	}
	return f
}

func runVersionCommand(args []string) int {
	fs := flag.NewFlagSet("sagittarius version", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	asJSON := fs.Bool("json", false, "output version metadata as JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if !*asJSON {
		fmt.Println(version.String())
		return 0
	}
	payload := map[string]any{
		"version":         version.String(),
		"protocolVersion": protocol.ProtocolVersion,
		"os":              runtime.GOOS,
		"arch":            runtime.GOARCH,
	}
	b, err := json.Marshal(payload)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius version:", err)
		return 1
	}
	fmt.Println(string(b))
	return 0
}
