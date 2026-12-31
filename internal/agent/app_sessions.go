package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	stdpath "path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/undeadindustries/sagittarius/internal/config"
	"github.com/undeadindustries/sagittarius/internal/modes"
	"github.com/undeadindustries/sagittarius/internal/provider"
	"github.com/undeadindustries/sagittarius/internal/session"
	"github.com/undeadindustries/sagittarius/internal/tools"
	"github.com/undeadindustries/sagittarius/internal/trajectory"
)

// Temporary reports whether the active session is temporary (deleted on close).
func (a *App) Temporary() bool {
	if a == nil || a.runner == nil {
		return false
	}
	return a.runner.Temporary()
}

// chatsDir returns the session storage directory for the active workspace,
// preferring the live recorder's directory so remote SSH workspaces stay
// keyed under their ssh://<host>/<root> slug.
func (h *appHooks) chatsDir() (string, error) {
	if h.app != nil && h.app.runner != nil && h.app.runner.sessionRecorder != nil {
		if dir := strings.TrimSpace(h.app.runner.sessionRecorder.ChatsDir()); dir != "" {
			return dir, nil
		}
	}
	projectRoot, err := h.projectRoot()
	if err != nil {
		return "", err
	}
	return session.ChatsDir(projectRoot)
}

// ListSessions lists visible (non-archived, live-only temporary) sessions for
// the current workspace.
func (h *appHooks) ListSessions() ([]session.SessionInfo, error) {
	chatsDir, err := h.chatsDir()
	if err != nil {
		return nil, err
	}
	curID := h.currentSessionID()
	infos, err := session.ListSessions(chatsDir, curID)
	if err != nil {
		return nil, err
	}
	return session.FilterSessions(infos, session.ListFilter{
		IsLive: func(id string) bool {
			return curID != "" && id == curID
		},
	}), nil
}

// ListSessionsArchived lists archived sessions for the current workspace.
func (h *appHooks) ListSessionsArchived() ([]session.SessionInfo, error) {
	chatsDir, err := h.chatsDir()
	if err != nil {
		return nil, err
	}
	curID := h.currentSessionID()
	infos, err := session.ListSessions(chatsDir, curID)
	if err != nil {
		return nil, err
	}
	return session.FilterSessions(infos, session.ListFilter{
		OnlyArchived: true,
		IsLive: func(id string) bool {
			return curID != "" && id == curID
		},
	}), nil
}

// ArchiveSession archives or unarchives the current session (when ref is empty)
// or a session resolved by exact ID or 1-based index from the matching list.
func (h *appHooks) ArchiveSession(ref string, archived bool) (bool, string, error) {
	if h.app == nil || h.app.runner == nil {
		return false, "", fmt.Errorf("runner not available")
	}
	curID := h.currentSessionID()
	ref = strings.TrimSpace(ref)
	if ref == "" {
		if err := h.app.runner.ArchiveCurrent(archived); err != nil {
			return false, "", err
		}
		return true, curID, nil
	}

	chatsDir, err := h.chatsDir()
	if err != nil {
		return false, "", err
	}
	all, err := session.ListSessions(chatsDir, curID)
	if err != nil {
		return false, "", err
	}

	var target *session.SessionInfo
	for i := range all {
		if all[i].Temporary && all[i].ID != curID {
			continue
		}
		if all[i].ID == ref {
			info := all[i]
			target = &info
			break
		}
	}
	if target == nil {
		var list []session.SessionInfo
		if archived {
			list = session.FilterSessions(all, session.ListFilter{
				IsLive: func(id string) bool { return curID != "" && id == curID },
			})
		} else {
			list = session.FilterSessions(all, session.ListFilter{
				OnlyArchived: true,
				IsLive:       func(id string) bool { return curID != "" && id == curID },
			})
		}
		if n, convErr := strconv.Atoi(ref); convErr == nil && n >= 1 && n <= len(list) {
			info := list[n-1]
			target = &info
		}
	}
	if target == nil {
		if archived {
			return false, "", fmt.Errorf("no session matches %q (see /chat list)", ref)
		}
		return false, "", fmt.Errorf("no archived session matches %q (see /chat list --archived)", ref)
	}

	label := target.DisplayName
	if label == "" {
		label = target.ID
	}
	if target.ID == curID {
		if err := h.app.runner.ArchiveCurrent(archived); err != nil {
			return false, "", err
		}
		return true, label, nil
	}

	if livenessDir := strings.TrimSpace(h.app.runner.livenessDir); livenessDir != "" {
		state, info := session.Probe(livenessDir, target.ID)
		switch state {
		case session.ProbeLive:
			if info.PID != 0 {
				return false, "", fmt.Errorf("session is open in another process (pid %d)", info.PID)
			}
			return false, "", fmt.Errorf("session is open in another process")
		case session.ProbeUnknown:
			return false, "", fmt.Errorf("cannot verify the session is idle; it may be open elsewhere")
		}
	}
	n, err := session.SetArchivedByID(chatsDir, target.ID, archived)
	if err != nil {
		return false, "", err
	}
	if n == 0 {
		return false, "", fmt.Errorf("session %q not found", target.ID)
	}
	return false, label, nil
}

// SetTemporary marks the current session temporary or permanent.
func (h *appHooks) SetTemporary(enabled bool) error {
	if h.app == nil || h.app.runner == nil {
		return fmt.Errorf("runner not available")
	}
	return h.app.runner.SetTemporary(enabled)
}

// IsTemporary reports whether the current session is temporary.
func (h *appHooks) IsTemporary() bool {
	if h.app == nil || h.app.runner == nil {
		return false
	}
	return h.app.runner.Temporary()
}

// projectRoot is the workspace the session list and switcher read from. It is
// projectRoot resolves the session's workspace directory from the runner. It
// never falls back to the process cwd so multi-project hosts cannot mix up
// projects across sessions.
func (h *appHooks) projectRoot() (string, error) {
	if h.app != nil && h.app.runner != nil {
		if wd := strings.TrimSpace(h.app.runner.WorkDir()); wd != "" {
			return wd, nil
		}
	}
	return "", fmt.Errorf("no workspace available")
}

// currentSessionID is the id the runner is recording to right now. The startup
// id goes stale after /clear, /chat resume, or an in-process switch, so the
// "current" marker must come from the runner, not from app.sessionID.
func (h *appHooks) currentSessionID() string {
	if h.app == nil {
		return ""
	}
	if h.app.runner != nil {
		return h.app.runner.CurrentSessionID()
	}
	return h.app.sessionID
}

// ResumeSession switches the live session to another session in this project.
// ref is a 1-based index from /chat list or a full session id. It returns a
// confirmation and the target's history for the scrollback repaint.
func (h *appHooks) ResumeSession(ctx context.Context, ref string) (string, []provider.Message, error) {
	if h.app == nil || h.app.runner == nil {
		return "", nil, fmt.Errorf("runner not available")
	}
	chatsDir, err := h.chatsDir()
	if err != nil {
		return "", nil, err
	}
	selector := session.NewSelector(chatsDir, h.currentSessionID())
	res, err := selector.ResolveSession(ref)
	if err != nil {
		return "", nil, err
	}
	if tc := h.app.runner.TeamController(); tc != nil {
		// Detach in-memory team state before rotating the recorder so A.jsonl's
		// persisted TeamState and Pause snapshot are never overwritten on disk.
		tc.DetachForSessionSwitch()
	}
	if err := h.app.runner.SwitchSession(res); err != nil {
		return "", nil, err
	}
	if merged := h.app.mergedSettings(); merged != nil {
		h.app.setProvidersState(config.NormalizeProviderID(merged.ActiveProvider()), "")
	}
	if _, _, rebuildErr := h.RebuildRunner(ctx); rebuildErr != nil {
		slog.Warn("resume session: rebuild runner after chat settings restore failed", "err", rebuildErr)
	}
	if tc := h.app.runner.TeamController(); tc != nil {
		if res.Record != nil && res.Record.TeamState.IsActive() {
			if _, modeErr := h.app.SetInteractionModeByLead(ctx, modes.ModeTeamLead); modeErr != nil {
				slog.Warn("resume session: restore team-lead mode failed", "err", modeErr)
			} else if reloadErr := tc.ReloadAfterSessionSwitch(ctx); reloadErr != nil {
				slog.Warn("resume session: reload persisted team members failed", "err", reloadErr)
			}
		} else if h.app.runner.InteractionMode() == modes.ModeTeamLead {
			fallback := modes.DefaultFromSettings(h.app.effectiveSettings())
			if fallback == modes.ModeTeamLead {
				fallback = modes.ModeAgent
			}
			_, _ = h.app.SetInteractionModeByLead(ctx, fallback)
		}
	}
	history := h.app.runner.History()
	title := strings.TrimSpace(res.Record.Summary)
	if title == "" {
		title = res.Record.SessionID
	}
	// Snapshots are bound to this process, not to a session, so /undo does not
	// follow the switch. Say so rather than let it look like it does.
	return fmt.Sprintf("Switched to %q (%d messages). New turns record to that session. /undo still reverts this process's earlier writes.", title, len(history)), history, nil
}

// ClearHistory wipes the in-memory conversation history of the runner and
// rotates the session recorder so subsequent turns are written to a new session
// file rather than appended to the cleared conversation.
func (h *appHooks) ClearHistory() error {
	if h.app == nil || h.app.runner == nil {
		return fmt.Errorf("runner not available")
	}
	wasTeamLead := h.app.runner.InteractionMode() == modes.ModeTeamLead
	tc := h.app.runner.TeamController()
	if wasTeamLead && tc != nil {
		_ = tc.DeactivateLead(context.Background())
	}
	h.app.runner.ClearHistory()
	h.app.runner.RotateSession()
	if merged := h.app.mergedSettings(); merged != nil {
		h.app.setProvidersState(config.NormalizeProviderID(merged.ActiveProvider()), "")
	}
	if _, _, rebuildErr := h.RebuildRunner(context.Background()); rebuildErr != nil {
		slog.Warn("clear history: rebuild runner after clearing chat settings failed", "err", rebuildErr)
	}
	if wasTeamLead && tc != nil {
		_ = tc.EnsureInitialized(context.Background())
	}
	return nil
}

// checkpointTagRE constrains user-supplied checkpoint tags to a filesystem-safe
// charset so a tag can never escape the checkpoints directory or collide with
// the "checkpoint-<tag>.jsonl" naming scheme.
var checkpointTagRE = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

const maxExportCollisionSuffix = 99

func usesRemotePOSIXPath(root string) bool {
	return filepath.Separator != '/' && strings.HasPrefix(root, "/")
}

func joinWorkspaceRootPath(root, elem string) string {
	if usesRemotePOSIXPath(root) || strings.HasPrefix(root, "/") {
		return stdpath.Join(root, elem)
	}
	return filepath.Join(root, elem)
}

func resolveATIFOutputPath(root, outPath string) (string, error) {
	if usesRemotePOSIXPath(root) {
		cleanRoot := stdpath.Clean(root)
		if strings.Contains(outPath, `\`) {
			return "", fmt.Errorf("refusing to write %q outside the workspace", outPath)
		}
		if strings.HasPrefix(outPath, "/") {
			return stdpath.Clean(outPath), nil
		}
		joined := stdpath.Join(cleanRoot, outPath)
		if joined == cleanRoot || !strings.HasPrefix(joined, cleanRoot+"/") {
			return "", fmt.Errorf("refusing to write %q outside the workspace", outPath)
		}
		return joined, nil
	}
	if filepath.IsAbs(outPath) {
		return filepath.Clean(outPath), nil
	}
	cleanRoot := filepath.Clean(root)
	joined := filepath.Clean(filepath.Join(cleanRoot, outPath))
	rel, err := filepath.Rel(cleanRoot, joined)
	if err != nil {
		return "", fmt.Errorf("resolve output path: %w", err)
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("refusing to write %q outside the workspace", outPath)
	}
	return joined, nil
}

func nextAvailableWorkspaceFile(host tools.Host, root, stem, ext string) (string, error) {
	for i := 1; i <= maxExportCollisionSuffix; i++ {
		name := stem + ext
		if i > 1 {
			name = fmt.Sprintf("%s-%d%s", stem, i, ext)
		}
		candidate := joinWorkspaceRootPath(root, name)
		_, err := host.Stat(candidate)
		if errors.Is(err, fs.ErrNotExist) {
			return candidate, nil
		}
		if err != nil {
			return "", err
		}
	}
	return "", fmt.Errorf("too many existing files matching %s*%s in %s", stem, ext, root)
}

// WriteRequestDebug writes the most recent provider request to a timestamped
// JSON file in the working directory (via the workspace Host so remote SSH
// workspaces write onto the remote machine) and returns its path, for /chat debug.
func (h *appHooks) WriteRequestDebug() (string, error) {
	if h.app == nil || h.app.runner == nil {
		return "", fmt.Errorf("runner not available")
	}
	wd, err := h.projectRoot()
	if err != nil {
		return "", err
	}
	data, err := h.app.runner.DebugRequest()
	if err != nil {
		return "", err
	}
	host := h.WorkspaceHost()
	if host == nil {
		host = tools.LocalHost{}
	}
	stem := "sagittarius-request-" + time.Now().Format("20060102-150405")
	target, err := nextAvailableWorkspaceFile(host, wd, stem, ".json")
	if err != nil {
		return "", fmt.Errorf("write debug request: %w", err)
	}
	if err := host.WriteFile(target, data, 0o600); err != nil {
		return "", fmt.Errorf("write debug request: %w", err)
	}
	return target, nil
}

// CurrentHistory returns a copy of the live conversation history for /chat share.
func (h *appHooks) CurrentHistory() ([]provider.Message, error) {
	if h.app == nil || h.app.runner == nil {
		return nil, fmt.Errorf("runner not available")
	}
	return h.app.runner.History(), nil
}

// checkpointsDir resolves the per-project checkpoints directory
// (~/.sagittarius/tmp/<slug>/chats/checkpoints) from the runner's workspace,
// preferring the recorder's chats directory so remote SSH workspaces resolve
// under their ssh://<host>/<root> slug.
func (h *appHooks) checkpointsDir() (string, error) {
	dir, err := h.chatsDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "checkpoints"), nil
}

// checkpointFileName maps a validated tag to its on-disk checkpoint filename.
func checkpointFileName(tag string) string {
	return "checkpoint-" + tag + ".jsonl"
}

// checkpointMetaFileName maps a validated tag to its provider/model sidecar
// filename. The ".meta.json" suffix keeps it out of the ".jsonl" tag listing.
func checkpointMetaFileName(tag string) string {
	return "checkpoint-" + tag + ".meta.json"
}

// validCheckpointTag validates a user-supplied checkpoint tag, rejecting empty
// strings, path traversal, and any character outside [A-Za-z0-9._-].
func validCheckpointTag(tag string) error {
	tag = strings.TrimSpace(tag)
	if tag == "" {
		return fmt.Errorf("checkpoint tag is required")
	}
	if tag == "." || tag == ".." {
		return fmt.Errorf("invalid checkpoint tag %q: use letters, digits, '.', '_' or '-'", tag)
	}
	if !checkpointTagRE.MatchString(tag) {
		return fmt.Errorf("invalid checkpoint tag %q: use letters, digits, '.', '_' or '-'", tag)
	}
	return nil
}

// checkpointMeta records the provider and model a checkpoint was saved under, so
// /chat resume can warn when restoring it into a different provider.
type checkpointMeta struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	SavedAt  string `json:"savedAt"`
}

// SaveCheckpoint serialises the live in-memory conversation to a named
// checkpoint and returns the destination path. It refuses to overwrite an
// existing checkpoint unless overwrite is true and guards against saving an
// empty conversation. A best-effort metadata sidecar records the active
// provider/model for the resume-mismatch warning.
//
// The checkpoint is written from runner.History() rather than copied from the
// active session file: after a session rotation (/chat resume, /clear) or a
// context compression the on-disk file no longer matches the in-memory history,
// and the in-memory history is the conversation the user means to save.
func (h *appHooks) SaveCheckpoint(tag string, overwrite bool) (string, error) {
	if h.app == nil || h.app.runner == nil {
		return "", fmt.Errorf("runner not available")
	}
	if err := validCheckpointTag(tag); err != nil {
		return "", err
	}
	history := h.app.runner.History()
	if len(history) == 0 {
		return "", fmt.Errorf("no conversation to save yet — send a message first")
	}
	dir, err := h.checkpointsDir()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create checkpoints directory: %w", err)
	}
	trimmed := strings.TrimSpace(tag)
	dst := filepath.Join(dir, checkpointFileName(trimmed))
	if !overwrite {
		if _, statErr := os.Stat(dst); statErr == nil {
			return "", fmt.Errorf("checkpoint %q already exists; add 'force' to overwrite: /chat save %s force", trimmed, trimmed)
		}
	}
	if err := session.WriteHistory(dst, h.app.sessionID, "", "", history, h.app.runner.SessionGrants()); err != nil {
		return "", err
	}
	h.writeCheckpointMeta(dir, trimmed)
	return dst, nil
}

// writeCheckpointMeta persists the provider/model sidecar next to a checkpoint.
// Failures are non-fatal (logged): the sidecar only powers a resume-time warning.
func (h *appHooks) writeCheckpointMeta(dir, tag string) {
	meta := checkpointMeta{
		Provider: h.app.providerDisplayLabel(),
		Model:    h.app.runner.Model(),
		SavedAt:  time.Now().UTC().Format(time.RFC3339),
	}
	data, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		slog.Warn("checkpoint metadata marshal failed", "tag", tag, "error", err)
		return
	}
	if err := os.WriteFile(filepath.Join(dir, checkpointMetaFileName(tag)), data, 0o600); err != nil {
		slog.Warn("checkpoint metadata write failed", "tag", tag, "error", err)
	}
}

// readCheckpointMeta returns the provider/model sidecar for a checkpoint, or nil
// when it is absent or unreadable (older checkpoints predate the sidecar).
func (h *appHooks) readCheckpointMeta(dir, tag string) *checkpointMeta {
	data, err := os.ReadFile(filepath.Join(dir, checkpointMetaFileName(tag)))
	if err != nil {
		return nil
	}
	var meta checkpointMeta
	if err := json.Unmarshal(data, &meta); err != nil {
		return nil
	}
	return &meta
}

// ListCheckpoints returns the sorted tags of saved checkpoints. A missing
// checkpoints directory yields an empty list, not an error.
func (h *appHooks) ListCheckpoints() ([]string, error) {
	dir, err := h.checkpointsDir()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read checkpoints directory: %w", err)
	}
	const prefix, suffix = "checkpoint-", ".jsonl"
	var tags []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, suffix) {
			continue
		}
		tag := strings.TrimSuffix(strings.TrimPrefix(name, prefix), suffix)
		if tag != "" {
			tags = append(tags, tag)
		}
	}
	sort.Strings(tags)
	return tags, nil
}

// ResumeCheckpoint restores a saved checkpoint into the live runner history and
// rotates the session recorder. It returns a human-readable summary.
//
// v1 limitation: the resumed prior turns remain only in the checkpoint file.
// After resume the recorder rotates to a fresh session file, so new turns are
// recorded from the resume point forward rather than appended to the
// checkpoint's history.
func (h *appHooks) ResumeCheckpoint(ctx context.Context, tag string) (string, []provider.Message, error) {
	_ = ctx
	if h.app == nil || h.app.runner == nil {
		return "", nil, fmt.Errorf("runner not available")
	}
	if err := validCheckpointTag(tag); err != nil {
		return "", nil, err
	}
	dir, err := h.checkpointsDir()
	if err != nil {
		return "", nil, err
	}
	trimmed := strings.TrimSpace(tag)
	path := filepath.Join(dir, checkpointFileName(trimmed))
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return "", nil, fmt.Errorf("checkpoint %q not found", tag)
		}
		return "", nil, fmt.Errorf("stat checkpoint: %w", err)
	}
	record, err := session.LoadSession(path)
	if err != nil {
		return "", nil, fmt.Errorf("load checkpoint %q: %w", tag, err)
	}
	wasTeamLead := h.app.runner.InteractionMode() == modes.ModeTeamLead
	tc := h.app.runner.TeamController()
	if wasTeamLead && tc != nil {
		_ = tc.DeactivateLead(context.Background())
	}
	history := session.ConvertToProviderHistory(record)
	h.app.runner.ReplaceHistory(history, record.SessionGrants)
	h.app.runner.SeedCalibrationFromRecord(record)
	h.app.runner.RotateSessionWithHistory("Checkpoint: "+trimmed, history, record.SessionGrants)
	if wasTeamLead && tc != nil {
		_ = tc.EnsureInitialized(context.Background())
	}

	var b strings.Builder
	// Sagittarius history is provider-neutral, so cross-provider resume is safe;
	// we still warn (rather than block, as gemini-cli does) because thought
	// signatures and reasoning state are provider-specific and not replayed.
	curProv := h.app.providerDisplayLabel()
	if meta := h.readCheckpointMeta(dir, trimmed); meta != nil && meta.Provider != "" && meta.Provider != curProv {
		fmt.Fprintf(&b, "Note: checkpoint was saved under %q; you are now on %q.\n", meta.Provider, curProv)
	}
	fmt.Fprintf(&b, "Resumed checkpoint %q (%d messages). New turns record to a fresh session.", trimmed, len(history))
	return b.String(), history, nil
}

// DeleteCheckpoint removes a saved checkpoint file.
func (h *appHooks) DeleteCheckpoint(tag string) error {
	if err := validCheckpointTag(tag); err != nil {
		return err
	}
	dir, err := h.checkpointsDir()
	if err != nil {
		return err
	}
	trimmed := strings.TrimSpace(tag)
	path := filepath.Join(dir, checkpointFileName(trimmed))
	if err := os.Remove(path); err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("checkpoint %q not found", tag)
		}
		return fmt.Errorf("delete checkpoint %q: %w", tag, err)
	}
	// Best-effort sidecar cleanup; absence is fine (older checkpoints have none).
	if err := os.Remove(filepath.Join(dir, checkpointMetaFileName(trimmed))); err != nil && !os.IsNotExist(err) {
		slog.Warn("checkpoint metadata delete failed", "tag", trimmed, "error", err)
	}
	return nil
}

// RenameSession sets the current session's title in its JSONL metadata.
func (h *appHooks) RenameSession(title string) error {
	if h.app == nil || h.app.runner == nil {
		return fmt.Errorf("runner not available")
	}
	return h.app.runner.RenameSession(title)
}

// ForkSession copies the current conversation into a new session and switches
// the recorder onto it.
func (h *appHooks) ForkSession() (string, string, error) {
	if h.app == nil || h.app.runner == nil {
		return "", "", fmt.Errorf("runner not available")
	}
	return h.app.runner.ForkSession()
}

func (h *appHooks) SnapshotDiff(pathFilter string) (string, error) {
	if h.app == nil || h.app.runner == nil {
		return "", fmt.Errorf("runner not available")
	}
	return h.app.runner.SnapshotDiff(pathFilter)
}

func (h *appHooks) SnapshotUndo(n int, force bool) ([]string, error) {
	if h.app == nil || h.app.runner == nil {
		return nil, fmt.Errorf("runner not available")
	}
	return h.app.runner.SnapshotUndo(n, force)
}

// ExportATIF implements slash.Hooks.
func (h *appHooks) ExportATIF(outPath string) (string, error) {
	if h.app == nil || h.app.runner == nil {
		return "", fmt.Errorf("runner not available")
	}
	sessID := h.app.runner.CurrentSessionID()
	root, err := h.projectRoot()
	if err != nil {
		return "", err
	}
	chatsDir, err := h.chatsDir()
	if err != nil {
		return "", fmt.Errorf("resolve chats dir: %w", err)
	}
	sel := session.NewSelector(chatsDir, "")
	res, err := sel.ResolveSession(sessID)
	if err != nil {
		return "", fmt.Errorf("load session %s: %w", sessID, err)
	}
	rec := res.Record

	children, err := trajectory.IndexChildren(chatsDir, sessID)
	if err != nil {
		slog.Warn("export atif: could not index child sessions", "err", err)
	}

	traj, err := trajectory.FromSession(rec, children, trajectory.Options{
		RedactSecrets: true,
	})
	if err != nil {
		return "", fmt.Errorf("convert to atif: %w", err)
	}

	b, err := json.MarshalIndent(traj, "", "  ")
	if err != nil {
		return "", fmt.Errorf("marshal atif: %w", err)
	}

	host := h.WorkspaceHost()
	if host == nil {
		host = tools.LocalHost{}
	}

	trimmedOut := strings.TrimSpace(outPath)
	var target string
	if trimmedOut == "" {
		target, err = nextAvailableWorkspaceFile(host, root, "trajectory-"+sessID, ".json")
		if err != nil {
			return "", fmt.Errorf("write atif: %w", err)
		}
	} else {
		target, err = resolveATIFOutputPath(root, trimmedOut)
		if err != nil {
			return "", err
		}
		switch info, statErr := host.Stat(target); {
		case statErr == nil:
			if info.IsDir() {
				return "", fmt.Errorf("write atif: %q is a directory", target)
			}
			return "", fmt.Errorf("write atif: file %q already exists; choose a different path", target)
		case !errors.Is(statErr, fs.ErrNotExist):
			return "", fmt.Errorf("write atif: %w", statErr)
		}
	}

	if err := host.WriteFile(target, b, 0o644); err != nil {
		return "", fmt.Errorf("write atif: %w", err)
	}
	return target, nil
}
