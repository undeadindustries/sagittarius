package main

import (
	"fmt"
	"os"
	"strings"
)

// reservedSubcommands are dispatched before flag parsing so a positional
// "hello" prompt still works.
var reservedSubcommands = map[string]func([]string) int{
	"serve":    runServe,
	"attach":   runAttach,
	"gui":      runGUI,
	"sessions": runSessionsCmd,
	"protocol": runProtocolCmd,
}

func dispatchSubcommand(args []string) (code int, handled bool) {
	if len(args) == 0 {
		return 0, false
	}
	name := args[0]
	if strings.HasPrefix(name, "-") {
		return 0, false
	}
	fn, ok := reservedSubcommands[name]
	if !ok {
		return 0, false
	}
	return fn(args[1:]), true
}

func usageSubcommand(name, msg string) int {
	fmt.Fprintln(os.Stderr, "sagittarius "+name+": "+msg)
	return 2
}
