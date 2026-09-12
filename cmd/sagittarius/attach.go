package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"

	"github.com/undeadindustries/sagittarius/internal/host"
	"github.com/undeadindustries/sagittarius/internal/tools"
)

func runAttach(args []string) int {
	if os.Getenv(tools.NestedAgentEnvVar) != "" {
		fmt.Fprintln(os.Stderr, "sagittarius attach: refused inside a tool child")
		return 2
	}
	fs := flag.NewFlagSet("attach", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	stdio := fs.Bool("stdio", false, "bridge stdin/stdout to the session Unix socket")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if !*stdio {
		return usageSubcommand("attach", "pass --stdio <session-id|latest>")
	}
	sid := fs.Arg(0)
	if sid == "" {
		sid = "latest"
	}
	path, err := host.FindSocket(sid)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius attach:", err)
		return 1
	}
	conn, err := net.Dial("unix", path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius attach: dial:", err)
		return 1
	}
	defer func() { _ = conn.Close() }()

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()

	errCh := make(chan error, 2)
	go func() {
		_, copyErr := io.Copy(conn, os.Stdin)
		errCh <- copyErr
	}()
	go func() {
		_, copyErr := io.Copy(os.Stdout, conn)
		errCh <- copyErr
	}()
	select {
	case <-ctx.Done():
		return 0
	case err := <-errCh:
		if err != nil && err != io.EOF {
			fmt.Fprintln(os.Stderr, "sagittarius attach:", err)
			return 1
		}
		return 0
	}
}
