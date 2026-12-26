package agent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/undeadindustries/sagittarius/internal/hooks"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/internal/ui"
)

// RecordUsage records token counts for an external caller (e.g. the compression
// summarizer). model and mode identify the (model,mode) pair; costUSD/costKnown
// carry the optional OpenRouter cost. Attributed as auxiliary (compression) usage
// so it does not overwrite the last-turn footer snapshot.
func (r *Runner) RecordUsage(prov, model, mode string, inTok, outTok int, costUSD float64, costKnown bool) {
	r.metrics.recordAuxUsage(
		usageKey{provider: prov, model: model, mode: mode, agentType: r.agentKind()},
		provider.Usage{InputTokens: inTok, OutputTokens: outTok, CostUSD: costUSD, CostKnown: costKnown},
	)
}

// setTitleAnnouncement records the title to announce to the user in prompt
// mode (see maybeAutoTitle). It is read by the UI layer via TitleAnnouncement
// and rendered as a passive composer line; it never blocks the composer.
func (r *Runner) setTitleAnnouncement(title string) {
	r.autoTitleMu.Lock()
	r.titleAnnouncement = title
	r.autoTitleMu.Unlock()
}

// TitleAnnouncement returns the pending auto-title announcement ("" when none)
// without consuming it, so the composer can render it on every frame. The TUI
// owns the shown-once / dismissed lifecycle: it latches the first non-empty
// value locally and clears the latch when the user acts (Ctrl+E rename,
// Enter-on-empty-input, or starting the next message). Peek semantics keep the
// value available even if a turn-end render races the latch setup.
func (r *Runner) TitleAnnouncement() string {
	r.autoTitleMu.Lock()
	defer r.autoTitleMu.Unlock()
	return r.titleAnnouncement
}

func (r *Runner) Stats() ui.SessionStats {
	stats := r.metrics.snapshot()
	stats.Model = r.Model()
	stats.ContextLimit = r.contextManager().ContextLimit()
	return stats
}

// RotateSession starts a new session-recording file, abandoning the current
// one. Paired with ClearHistory by /clear so post-clear turns are recorded to a
// fresh session instead of being appended to the cleared conversation. No-op
// when session recording is disabled.
func (r *Runner) RotateSession() {
	r.resetSessionScopedRuntime()
	_ = r.SetChatSettings(nil, false)
	if r.sessionRecorder != nil {
		r.sessionRecorder.Rotate()
		r.followRecorderLiveness()

		r.autoTitleMu.Lock()
		r.autoTitleDone = false
		r.titleAnnouncement = ""
		r.autoTitleMu.Unlock()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = r.FireHookEvent(ctx, hooks.EventSessionStart, "clear", func(inp *hooks.HookInput) {
			inp.SessionStartSource = "clear"
		}, nil)
	}
}

// RotateSessionWithHistory rotates the session recorder onto a fresh session
// file pre-populated with history (used by /chat resume <checkpoint> so daemon
// session/snapshot, session/list MessageCount, and post-resume turns retain the
// restored conversation on disk). Falls back to RotateSession when history is
// empty or recording is disabled.
func (r *Runner) RotateSessionWithHistory(summary string, history []provider.Message, grants []string) {
	if r.sessionRecorder == nil || len(history) == 0 {
		r.RotateSession()
		return
	}
	chatsDir := strings.TrimSpace(r.sessionRecorder.ChatsDir())
	if chatsDir == "" {
		if wd := strings.TrimSpace(r.WorkDir()); wd != "" {
			chatsDir, _ = session.ChatsDir(wd)
		}
	}
	if chatsDir == "" {
		r.RotateSession()
		return
	}
	if err := os.MkdirAll(chatsDir, 0o700); err != nil {
		r.RotateSession()
		return
	}
	newID := session.NewSessionID()
	filename := session.FilenameForSessionID(newID)
	path := filepath.Join(chatsDir, filename)
	if err := session.WriteHistory(path, newID, "", summary, history, grants); err != nil {
		slog.Warn("session: write checkpoint history on rotate failed; rotating empty", "err", err)
		r.RotateSession()
		return
	}

	r.resetSessionScopedRuntime()
	r.sessionRecorder.RotateToFile(newID, filename)
	r.followRecorderLiveness()
	if strings.TrimSpace(summary) != "" {
		if sErr := r.sessionRecorder.SetSummary(summary); sErr != nil && !errors.Is(sErr, session.ErrRecordingDisabled) {
			slog.Debug("re-assert checkpoint summary failed", "session", newID, "err", sErr)
		}
	}
	if r.lastBranch != "" {
		if bErr := r.sessionRecorder.SetBranch(r.lastBranch); bErr != nil {
			slog.Debug("re-assert checkpoint branch failed", "session", newID, "err", bErr)
		}
	}

	r.autoTitleMu.Lock()
	r.autoTitleDone = strings.TrimSpace(summary) != ""
	r.titleAnnouncement = ""
	r.autoTitleMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _ = r.FireHookEvent(ctx, hooks.EventSessionStart, "resume", func(inp *hooks.HookInput) {
		inp.SessionStartSource = "resume"
	}, nil)
}

// CurrentSessionID returns the session ID currently being recorded. After a
// Rotate (e.g. /clear or /chat resume) the recorder issues a new UUID; this
// always reflects that latest ID so the exit summary and resume hint stay
// accurate.
func (r *Runner) CurrentSessionID() string {
	if r.sessionRecorder != nil {
		return r.sessionRecorder.SessionID()
	}
	return ""
}

// SessionFilePath returns the JSONL file path of the current session, or "".
func (r *Runner) SessionFilePath() string {
	if r == nil {
		return ""
	}
	if r.sessionRecorder != nil {
		return r.sessionRecorder.FilePath()
	}
	return ""
}

// TurnCounter returns the number of user turns in this conversation, reported to
// hooks as turn_index. It continues across --resume and /chat resume.
func (r *Runner) TurnCounter() int {
	if r == nil {
		return 0
	}
	r.historyMu.RLock()
	defer r.historyMu.RUnlock()
	return r.hookTurnIndex
}

// countUserTurns counts genuine user prompts in history. Tool results are also
// recorded with the user role, so a message whose parts are all function
// responses is not a turn.
func countUserTurns(h []provider.Message) int {
	n := 0
	for _, m := range h {
		if m.Role != provider.RoleUser {
			continue
		}
		for _, p := range m.Parts {
			if p.FunctionResponse == nil {
				n++
				break
			}
		}
	}
	return n
}

// SessionSummary returns the current session title ("" when untitled), used by
// the startup rename-nudge hint to know whether a content-bearing session has
// a name yet.
func (r *Runner) SessionSummary() string {
	if r.sessionRecorder != nil {
		return r.sessionRecorder.Summary()
	}
	return ""
}

// ForkSession copies the current conversation into a new session and switches
// the recorder onto it, returning the new session id and file path. The forked
// session carries the same history, the current summary with a " (fork)"
// suffix, the recorded branch, and any session grants. Fork-from-a-chosen-
// message is deferred; this is end-of-conversation only.
//
// The recorder is retargeted via Recorder.RotateTo(newID) so WriteHistory's
// metadata header stays the earliest line: the loader's latest-$set-wins merge
// means RotateTo's header (written after WriteHistory's) overrides only the
// header fields it carries (StartTime etc.), preserving the forked Summary.
func (r *Runner) ForkSession() (newSessionID, path string, err error) {
	if r.sessionRecorder == nil {
		return "", "", fmt.Errorf("no session recorder active")
	}
	history := r.History()
	if len(history) == 0 {
		return "", "", fmt.Errorf("no conversation to fork yet — send a message first")
	}
	chatsDir := strings.TrimSpace(r.sessionRecorder.ChatsDir())
	if chatsDir == "" {
		workDir := r.WorkDir()
		if strings.TrimSpace(workDir) == "" {
			return "", "", fmt.Errorf("no workspace available")
		}
		var cErr error
		chatsDir, cErr = session.ChatsDir(workDir)
		if cErr != nil {
			return "", "", cErr
		}
	}
	if err := os.MkdirAll(chatsDir, 0o700); err != nil {
		return "", "", fmt.Errorf("create chats dir: %w", err)
	}

	newID := session.NewSessionID()
	summary := r.sessionRecorder.Summary()
	if strings.TrimSpace(summary) != "" {
		summary += " (fork)"
	}
	filename := session.FilenameForSessionID(newID)
	path = filepath.Join(chatsDir, filename)
	if err := session.WriteHistory(path, newID, "", summary, history, r.SessionGrants()); err != nil {
		return "", "", err
	}
	// Retarget the recorder onto the new file; subsequent turns append there.
	r.sessionRecorder.RotateToFile(newID, filename)
	r.followRecorderLiveness()
	// Re-assert the forked summary and branch via $set lines so they survive
	// regardless of the recorder's fresh header.
	if summary != "" {
		if sErr := r.sessionRecorder.SetSummary(summary); sErr != nil && !errors.Is(sErr, session.ErrRecordingDisabled) {
			slog.Debug("re-assert forked summary failed", "session", newID, "err", sErr)
		}
	}
	if r.lastBranch != "" {
		if bErr := r.sessionRecorder.SetBranch(r.lastBranch); bErr != nil {
			slog.Debug("re-assert forked branch failed", "session", newID, "err", bErr)
		}
	}
	return newID, path, nil
}

// RenameSession sets the current session's title in its JSONL metadata.
// The caller (slash handler) sanitizes the title before invoking this.
// RenameSession sets the session title. An explicit rename supersedes any
// pending auto-title announcement (so the GUI/TUI banner does not keep showing
// the stale generated name) and marks auto-titling done so a later turn cannot
// overwrite the user's choice.
func (r *Runner) RenameSession(title string) error {
	if r.sessionRecorder == nil {
		return fmt.Errorf("no session recorder active")
	}
	if err := r.sessionRecorder.SetSummary(title); err != nil {
		return fmt.Errorf("set session summary: %w", err)
	}
	r.autoTitleMu.Lock()
	r.autoTitleDone = true
	r.titleAnnouncement = ""
	r.autoTitleMu.Unlock()
	return nil
}

// Temporary reports whether the active session is temporary (marked for
// deletion on close).
func (r *Runner) Temporary() bool {
	if r == nil || r.sessionRecorder == nil {
		return false
	}
	return r.sessionRecorder.Temporary()
}

// SetTemporary marks the active session (and any already-written child
// transcripts under its root) as temporary or permanent.
func (r *Runner) SetTemporary(enabled bool) error {
	if r == nil || r.sessionRecorder == nil {
		return fmt.Errorf("no session recorder active")
	}
	if err := r.sessionRecorder.SetTemporary(enabled); err != nil {
		return fmt.Errorf("set session temporary: %w", err)
	}
	chatsDir := r.sessionRecorder.ChatsDir()
	rootID := r.sessionRecorder.SessionID()
	if chatsDir != "" && rootID != "" {
		if _, err := session.SetTemporaryForChildren(chatsDir, rootID, enabled); err != nil {
			slog.Warn("set temporary on child records failed", "session", rootID, "temporary", enabled, "err", err)
		}
	}
	return nil
}

// ArchiveCurrent sets the archived flag on the active session's JSONL metadata.
func (r *Runner) ArchiveCurrent(archived bool) error {
	if r == nil || r.sessionRecorder == nil {
		return fmt.Errorf("no session recorder active")
	}
	if err := r.sessionRecorder.SetArchived(archived); err != nil {
		return fmt.Errorf("set session archived: %w", err)
	}
	return nil
}
