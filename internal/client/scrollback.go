package client

import (
	"context"
	"fmt"

	"github.com/undeadindustries/sagittarius/internal/planflow"
	"github.com/undeadindustries/sagittarius/internal/ui"
	pkgclient "github.com/undeadindustries/sagittarius/pkg/client"
	"github.com/undeadindustries/sagittarius/pkg/protocol"
)

// TranscriptSnapshot fetches a snapshot with the largest transcript tail one
// page allows. The TUI has no "load earlier" control, so it takes the biggest
// page that still fits a frame instead of the GUI's smaller default.
func TranscriptSnapshot(ctx context.Context, c *pkgclient.Client, sessionID string) (*protocol.SessionSnapshotResult, error) {
	snap, err := c.SessionSnapshotWithParams(ctx, protocol.SessionSnapshotParams{
		SessionID: sessionID,
		Limit:     protocol.MaxTranscriptPageLimit,
	})
	if err != nil {
		return nil, fmt.Errorf("session snapshot: %w", err)
	}
	return snap, nil
}

// ScrollbackEntries converts a snapshot transcript into TUI scrollback. Tool
// cards are skipped because the terminal renders tools only while they run;
// when the snapshot is a tail page, a leading note says how much is hidden so
// the user knows the full chat still exists (the model context is unaffected).
func ScrollbackEntries(snap *protocol.SessionSnapshotResult) []ui.ScrollbackEntry {
	if snap == nil {
		return nil
	}
	out := make([]ui.ScrollbackEntry, 0, len(snap.Transcript)+1)
	if snap.TranscriptStart > 0 && snap.TotalTranscript > 0 {
		out = append(out, ui.ScrollbackEntry{
			Role: ui.ScrollbackInfo,
			Text: fmt.Sprintf("Showing the last %d of %d messages. Open the chat in the desktop app to scroll further back.",
				snap.TotalTranscript-snap.TranscriptStart, snap.TotalTranscript),
		})
	}
	for _, entry := range snap.Transcript {
		if e, ok := scrollbackEntry(entry); ok {
			out = append(out, e)
		}
	}
	return out
}

func scrollbackEntry(entry protocol.TranscriptEntry) (ui.ScrollbackEntry, bool) {
	if entry.Role == "plan" && entry.Plan != nil {
		card := planflow.Card{Path: entry.Plan.Path, Title: entry.Plan.Title, Summary: entry.Plan.Summary}
		return ui.ScrollbackEntry{Role: ui.ScrollbackInfo, Text: entry.Text, Plan: &card}, true
	}
	text := entry.Text
	switch entry.Role {
	case "tool":
		return ui.ScrollbackEntry{}, false
	case "assistant":
		if text == "" {
			return ui.ScrollbackEntry{}, false // reasoning-only round
		}
		return ui.ScrollbackEntry{Role: ui.ScrollbackAssistant, Text: text}, true
	case "info":
		return ui.ScrollbackEntry{Role: ui.ScrollbackInfo, Text: text}, true
	}
	if entry.ImageCount > 0 {
		note := fmt.Sprintf("[%d image(s) attached]", entry.ImageCount)
		if text == "" {
			text = note
		} else {
			text += "\n" + note
		}
	}
	if entry.Origin == "team_lead" {
		return ui.ScrollbackEntry{Role: ui.ScrollbackTeamLead, Text: text}, true
	}
	return ui.ScrollbackEntry{Role: ui.ScrollbackUser, Text: text}, true
}
