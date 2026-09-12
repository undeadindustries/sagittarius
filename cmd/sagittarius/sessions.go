package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"github.com/undeadindustries/sagittarius/internal/host"
	"github.com/undeadindustries/sagittarius/internal/protocol"
)

func runSessionsCmd(args []string) int {
	fs := flag.NewFlagSet("sessions", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	asJSON := fs.Bool("json", false, "print session list as JSON")
	prune := fs.Bool("prune", false, "remove Unix sockets whose session flock is free")
	root := fs.String("root", "", "limit listing to this workspace (default: all known projects)")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	refs, err := host.ListSessionRefs(*root)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sagittarius sessions:", err)
		return 1
	}

	if *prune {
		n, err := host.PruneFreeSockets()
		if err != nil {
			fmt.Fprintln(os.Stderr, "sagittarius sessions --prune:", err)
			return 1
		}
		if !*asJSON {
			fmt.Printf("pruned %d socket(s)\n", n)
		}
	}

	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(protocol.SessionListResult{Sessions: refs}); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	}
	if len(refs) == 0 {
		fmt.Println("No sessions.")
		return 0
	}
	for _, r := range refs {
		live := ""
		if r.Live {
			live = " live"
		}
		title := r.Title
		if title == "" {
			title = r.SessionID
		}
		fmt.Printf("%s\t%s\t%s%s\n", r.SessionID, r.Slug, title, live)
	}
	return 0
}
