package slash

import (
	"fmt"
	"strconv"
	"strings"
)

func diffCommand() Command {
	return Command{
		Name:        "diff",
		Description: "Show file changes made this session (optionally /diff <path> to filter)",
		Args:        "[<path>]",
		Handler:     handleDiff,
	}
}

func undoCommand() Command {
	return Command{
		Name:        "undo",
		Description: "Revert the last file change (/undo [--force] [<n>] reverts the last n)",
		Args:        "[--force] [<n>]",
		Handler:     handleUndo,
	}
}

func handleDiff(ctx *Context) Result {
	if ctx.Deps.Hooks == nil {
		return InfoResult("Diff unavailable.")
	}
	out, err := ctx.Deps.Hooks.SnapshotDiff(strings.TrimSpace(ctx.Args))
	if err != nil {
		return ErrorResult(fmt.Errorf("diff: %w", err))
	}
	if strings.TrimSpace(out) == "" {
		return InfoResult("No file changes recorded this session.")
	}
	return InfoResult(out)
}

func handleUndo(ctx *Context) Result {
	if ctx.Deps.Hooks == nil {
		return InfoResult("Undo unavailable.")
	}
	n := 1
	force := false
	seenN := false
	for tok := range strings.FieldsSeq(ctx.Args) {
		switch tok {
		case "--force", "-f":
			force = true
		default:
			if seenN {
				return ErrorResult(fmt.Errorf("undo: unexpected argument %q (usage: /undo [--force] [<n>])", tok))
			}
			parsed, err := strconv.Atoi(tok)
			if err != nil || parsed < 1 {
				return ErrorResult(fmt.Errorf("undo: expected a positive number, got %q", tok))
			}
			n = parsed
			seenN = true
		}
	}
	restored, err := ctx.Deps.Hooks.SnapshotUndo(n, force)
	if err != nil {
		// Surface the underlying error verbatim; some files may still have been
		// restored (reported in restored).
		if len(restored) > 0 {
			res := InfoResult(
				fmt.Sprintf("Restored %d file(s): %s\n%v",
					len(restored), strings.Join(restored, ", "), err),
			)
			res.ChangedPaths = restored
			return res
		}
		return ErrorResult(fmt.Errorf("undo: %w", err))
	}
	if len(restored) == 0 {
		return InfoResult("Nothing to undo.")
	}
	res := InfoResult(fmt.Sprintf("Reverted %d file(s): %s",
		len(restored), strings.Join(restored, ", ")))
	res.ChangedPaths = restored
	return res
}
