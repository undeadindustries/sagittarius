package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"

	"github.com/undeadindustries/sagittarius/internal/server"
	"github.com/undeadindustries/sagittarius/internal/tools"
)

func runServe(args []string) int {
	if os.Getenv(tools.NestedAgentEnvVar) != "" {
		fmt.Fprintln(os.Stderr, "sagittarius serve: refused inside a tool child; use -p for headless work")
		return 2
	}
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	stdio := fs.Bool("stdio", false, "speak the session protocol on stdin/stdout")
	root := fs.String("root", "", "workspace root (required for a single-workspace serve unless the client opens one)")
	yolo := fs.Bool("yolo", false, "auto-approve tools")
	resume := fs.String("resume", "", "resume session id, index, or latest")
	mode := fs.String("mode", "", "initial interaction mode")
	allowAny := fs.Bool("allow-any-path", false, "allow workspace/open outside $HOME")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if !*stdio {
		return usageSubcommand("serve", "pass --stdio (Unix-socket attach is sagittarius attach --stdio)")
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()

	rw := stdioStream{in: os.Stdin, out: os.Stdout}
	err := server.Serve(ctx, rw, server.Options{
		Root:          *root,
		Yolo:          *yolo,
		Resume:        *resume,
		Mode:          *mode,
		AllowAnyPath:  *allowAny,
		AllowOverlays: true,
		ListenAttach:  true,
	})
	if err != nil && err != io.EOF && ctx.Err() == nil {
		fmt.Fprintln(os.Stderr, "sagittarius serve:", err)
		return 1
	}
	return 0
}

type stdioStream struct {
	in  *os.File
	out *os.File
}

func (s stdioStream) Read(p []byte) (int, error)  { return s.in.Read(p) }
func (s stdioStream) Write(p []byte) (int, error) { return s.out.Write(p) }
func (s stdioStream) Close() error                { return nil }
