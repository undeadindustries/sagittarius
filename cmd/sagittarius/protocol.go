package main

import (
	"fmt"
	"os"

	"github.com/undeadindustries/sagittarius/internal/protocol"
	"github.com/undeadindustries/sagittarius/internal/protocol/conformance"
)

func runProtocolCmd(args []string) int {
	if len(args) == 0 {
		return usageSubcommand("protocol", "usage: sagittarius protocol schema|conformance")
	}
	switch args[0] {
	case "schema":
		b, err := protocol.GenerateSchema()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if _, err := os.Stdout.Write(b); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if len(b) == 0 || b[len(b)-1] != '\n' {
			fmt.Println()
		}
		return 0
	case "conformance":
		if err := conformance.Run(); err != nil {
			fmt.Fprintln(os.Stderr, "conformance failed:", err)
			return 1
		}
		fmt.Println("protocol conformance: ok")
		return 0
	default:
		return usageSubcommand("protocol", "usage: sagittarius protocol schema|conformance")
	}
}
