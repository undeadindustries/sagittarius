package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"

	"github.com/undeadindustries/sagittarius/internal/gui"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/web"
)

func runGUI(args []string) int {
	if os.Getenv(tools.NestedAgentEnvVar) != "" {
		fmt.Fprintln(os.Stderr, "sagittarius gui: refused inside a tool child")
		return 2
	}
	fs := flag.NewFlagSet("gui", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	remote := fs.String("remote", "", "ssh host (user@host) to spawn serve/attach on")
	root := fs.String("root", "", "workspace root passed to serve")
	attach := fs.String("attach", "", "attach to a live session id instead of spawning serve")
	yolo := fs.Bool("yolo", false, "auto-approve tools on the spawned server")
	open := fs.Bool("open", false, "open the URL in the default browser")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	exe, err := os.Executable()
	if err != nil {
		exe = "sagittarius"
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	url, err := gui.Run(ctx, gui.Options{
		Remote: *remote,
		Root:   *root,
		Attach: *attach,
		Yolo:   *yolo,
		Open:   *open,
		Binary: exe,
		Assets: web.FS,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius gui:", err)
		return 1
	}
	fmt.Println(url)
	<-ctx.Done()
	return 0
}
