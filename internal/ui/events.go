package ui

import (
	"context"

	"github.com/undeadindustries/sagittarius/internal/planflow"
)

// StreamEventType identifies a streaming UI update from the agent loop.
type StreamEventType int

const (
	// StreamTextDelta appends incremental model output text.
	StreamTextDelta StreamEventType = iota
	// StreamReasoningDelta appends incremental model reasoning ("thinking")
	// text, shown in the optional thinking view rather than the answer body.
	StreamReasoningDelta
	// StreamToolStart announces a tool invocation.
	StreamToolStart
	// StreamToolConfirm prompts the user to approve a destructive tool (interactive mode).
	StreamToolConfirm
	// StreamToolResult reports tool execution outcome text.
	StreamToolResult
	// StreamToolOutput provides live incremental output from a long-running tool.
	StreamToolOutput
	// StreamError carries a non-fatal stream error for display.
	StreamError
	// StreamInfo carries non-model system text (slash command output).
	StreamInfo
	// StreamQuit signals the TUI should exit the session.
	StreamQuit
	// StreamOpenDialog asks the TUI to open an interactive dialog overlay.
	StreamOpenDialog
	// StreamDone marks the end of a single assistant turn stream.
	StreamDone
	// StreamClearScrollback clears the scrollback before a restored conversation
	// is repainted, so /chat resume replaces the visible history instead of
	// appending to it.
	StreamClearScrollback
	// StreamScrollback repaints a restored conversation block (role + text) into
	// the scrollback, used by /chat resume.
	StreamScrollback
	// StreamCopyToClipboard asks the UI to copy Text to the system clipboard
	// (used by /copy).
	StreamCopyToClipboard
	// StreamSetTheme asks the TUI to switch its active theme to Text live
	// ("default" or "greyscale"), used by /theme.
	StreamSetTheme
	// StreamSetMouse asks the TUI to enable/disable mouse-wheel reporting live;
	// Text is "on", "off", or "toggle". Used by the /mouse command.
	StreamSetMouse
	// StreamSetScreen asks the TUI to change the terminal layout live. Text is
	// "fullscreen", "inline", or "show". Used by /screen. show does not switch.
	StreamSetScreen
	// StreamAskUser prompts the user to answer a structured question posed by
	// the ask_user tool during grill-me interrogation: AskQuestion + AskOptions
	// describe the prompt, and the TUI sends the answer via AskReply.
	StreamAskUser
	// StreamThinkingBudget reports that a model's reasoning was cut short
	// because it spent its configured thinking budget, and that the round is
	// being retried with thinking disabled. Text carries the explanation.
	//
	// It is distinct from StreamInfo because the reasoning it interrupted is
	// still buffered in the thinking view: a UI showing that buffer has to
	// retire it, or the display keeps claiming the model is thinking after it
	// has been told to stop.
	StreamThinkingBudget
	// StreamPromptResolved tells the UI that the pending StreamToolConfirm or
	// StreamAskUser prompt was answered elsewhere (another client attached to
	// the same daemon session, or a timeout), so it must stop waiting for local
	// input. Text is a short note for the scrollback; ResolvedDecision carries
	// the decision for a tool confirmation.
	StreamPromptResolved
	// StreamPlanReady announces that the model finished writing a plan under
	// docs/plans/ and called present_plan. Plan carries the normalized card
	// metadata so UIs can render a plan review card instead of a generic tool box.
	StreamPlanReady
	// StreamExecSudoUpdate asks the interactive TUI to suspend the terminal
	// cleanly and run `sudo -- <Text> --self-update --skip-daemon-notify` so
	// sudo prompts the user directly for their password on the real TTY.
	StreamExecSudoUpdate
	// StreamStatusSync notifies daemon-attached UIs that live session status
	// (such as /goal or /grill state, spec path, or turn/criteria progress)
	// changed mid-turn; optional Paths announce workspace file mutations.
	StreamStatusSync
)

// AskOption is one selectable answer for a StreamAskUser prompt.
type AskOption struct {
	Label       string
	Description string
}

// AskAnswer is the user's response to a StreamAskUser prompt. Index is the
// chosen option's position; -1 means the user typed a free-text answer via the
// automatic "Other" escape hatch (Text always carries the answer text either way).
type AskAnswer struct {
	Index int
	Text  string
}

// ScrollbackRole classifies a StreamScrollback block so the TUI applies the
// matching user / assistant / info styling.
type ScrollbackRole int

const (
	// ScrollbackUser is a user turn.
	ScrollbackUser ScrollbackRole = iota
	// ScrollbackAssistant is a model turn.
	ScrollbackAssistant
	// ScrollbackInfo is system / informational text.
	ScrollbackInfo
	// ScrollbackTeamLead is a prompt dispatched into a Team Member session by a
	// Team Lead session.
	ScrollbackTeamLead
)

// ScrollbackEntry is one restored conversation block used to seed the TUI
// scrollback on startup (e.g. when --resume loads a prior session).
type ScrollbackEntry struct {
	Role ScrollbackRole
	Text string
	Plan *planflow.Card
}

// DialogKind identifies an interactive TUI dialog requested by the agent layer.
type DialogKind string

const (
	// DialogProviders opens the providers management wizard.
	DialogProviders DialogKind = "providers"
	// DialogModels opens the per-model settings editor.
	DialogModels DialogKind = "models"
	// DialogModelPick opens the global {Provider}/{Model} current-model picker.
	DialogModelPick DialogKind = "model-pick"
	// DialogModes opens the mode-override editor.
	DialogModes DialogKind = "modes"
	// DialogSubagents opens the subagent routing editor.
	DialogSubagents DialogKind = "subagents"
	// DialogSystemPrompt opens the project system-prompt preset picker.
	DialogSystemPrompt DialogKind = "system-prompt"
	// DialogMCP opens the MCP server management wizard.
	DialogMCP DialogKind = "mcp"
	// DialogTools opens the tool inventory.
	DialogTools DialogKind = "tools"
	// DialogBackground opens the background process viewer.
	DialogBackground DialogKind = "background"
	// DialogSettings opens the curated settings browser.
	DialogSettings DialogKind = "settings"
	// DialogSessionPick opens the session/checkpoint switcher for /chat resume.
	DialogSessionPick DialogKind = "session-pick"
	// DialogBtw requests the interactive /btw side-question surface.
	DialogBtw DialogKind = "btw"
)

// StreamEvent is a single streaming update rendered in the scrollback viewport.
type StreamEvent struct {
	Type     StreamEventType
	Text     string
	ToolName string
	Err      error
	// Paused is set on StreamDone when a turn parked cleanly via user Pause.
	Paused bool
	// Diff is set for StreamToolConfirm on write_file: a git-style unified diff
	// previewing the pending change. The TUI colorizes it in the confirm band.
	Diff string
	// ConfirmReply is set for StreamToolConfirm; the TUI sends the user's
	// decision (deny / once / session) when the user responds.
	ConfirmReply chan ConfirmDecision
	// Dialog is set for StreamOpenDialog and names the overlay to open.
	Dialog DialogKind
	// ScrollbackRole is set for StreamScrollback and selects the block styling.
	ScrollbackRole ScrollbackRole
	// ToolCallID correlates the StreamToolStart / StreamToolOutput /
	// StreamToolConfirm / StreamToolResult events for a single tool invocation
	// so the TUI can update one tool card in place rather than appending
	// separate lifecycle lines. Empty for providers that don't supply call ids.
	ToolCallID string
	// InteractionID uniquely identifies a daemon-managed StreamToolConfirm,
	// StreamAskUser, or StreamPromptResolved interaction so multi-member
	// confirmations settle the exact matching card even out of order.
	InteractionID string
	// ExitCode is set on StreamToolResult for run_shell_command (nil otherwise)
	// so the card can show the command's exit status.
	ExitCode *int
	// IsError marks a StreamToolResult as a failure (denied, boundary block,
	// tool error, non-zero exit) so the card renders with the error icon/color.
	IsError bool
	// Badge is an optional dim "(badge)" label in the tool card border, set on
	// StreamToolStart by tools implementing tools.StartBadger — e.g. a subagent
	// routed to a different provider/model than the parent shows its pair.
	Badge string
	// AskQuestion is the question text for StreamAskUser.
	AskQuestion string
	// AskOptions are the selectable answers for StreamAskUser (2-4 entries);
	// the TUI appends an automatic "Other" entry for free-text answers.
	AskOptions []AskOption
	// AskRecommended is the 0-based index of the recommended AskOptions entry.
	AskRecommended int
	// AskReply is set for StreamAskUser; the TUI sends the user's answer here.
	AskReply chan AskAnswer
	// ResolvedDecision is set for StreamPromptResolved when the resolved
	// prompt was a tool confirmation.
	ResolvedDecision ConfirmDecision
	// Plan is set for StreamPlanReady and carries the presented plan's path,
	// title, and summary.
	Plan *planflow.Card
	// Paths carries root-relative slash paths mutated by a file-writing tool on
	// StreamToolResult so desktop editors and trees can refresh or flag drift.
	Paths []string
	// OneShotOnly disables "Allow for session" on StreamToolConfirm so
	// escalated unverified shell commands in read-only modes require approval
	// every time they run.
	OneShotOnly bool
	// MemberName identifies the leased Team Member that originated a mirrored
	// StreamToolConfirm on a Team Lead session.
	MemberName string
	// MirroredConfirm marks a StreamToolConfirm mirrored from another session
	// (Team Member -> Team Lead). No StreamToolResult arrives on the Lead's
	// stream for it, so the TUI settles the card immediately upon resolution.
	MirroredConfirm bool
	// UpdateVersion carries the target release tag for StreamExecSudoUpdate.
	UpdateVersion string
	// Images carries validated tool-returned image metadata (and bounded inline
	// preview bytes for live Desktop cards) on StreamToolResult.
	Images []ToolImage
}

// ToolImage describes one image returned by a multimodal tool invocation.
type ToolImage struct {
	MIMEType string
	Width    int
	Height   int
	Bytes    int
	Path     string
	Data     []byte
}

// SidebarAsker answers a question without disturbing the in-flight turn.
// Implemented by *agent.App. The hub does not implement it, so Google Chat
// keeps its existing queued-input behavior during a wait.
type SidebarAsker interface {
	AskSidebar(ctx context.Context, question string) (<-chan StreamEvent, error)
}

// BtwAsker answers an isolated /btw side question branched from the current
// conversation without interrupting an in-flight main turn or mutating the main
// conversation history. Implemented by *agent.App and *client.AttachedApp.
type BtwAsker interface {
	AskBtw(ctx context.Context, question string) (<-chan StreamEvent, error)
}

// DaemonUpdateReconnector is optionally implemented by daemon-attached UI
// apps (*client.AttachedApp) so the TUI can seamlessly reconnect to the
// replacement daemon after an interactive sudo self-update restarts it.
type DaemonUpdateReconnector interface {
	ReconnectAfterDaemonRestart(ctx context.Context) error
}

// ConfirmDecision is the user's answer to a tool confirmation prompt.
type ConfirmDecision int

const (
	// ConfirmDeny rejects the tool invocation.
	ConfirmDeny ConfirmDecision = iota
	// ConfirmOnce approves this single invocation.
	ConfirmOnce
	// ConfirmSession approves this and all future invocations of the same tool
	// for the rest of the session.
	ConfirmSession
	// ConfirmTimeout indicates the approval prompt expired with no response from
	// the user (distinct from an explicit user refusal).
	ConfirmTimeout
)

// StatusBar holds footer metadata shown below the input area.
type StatusBar struct {
	Left      string // transient UI state (e.g. "confirm tool", "mode"); empty when idle
	Right     string // "{provider} - {model}" plus usage stats (footer line 1, right)
	Detail    string // system-prompt preset label + session totals (footer line 2)
	Mode      string // interaction mode id for the input prompt (agent, plan, ask, debug)
	RunAsUser string // active per-workspace sudo -u target user; empty when elevation is off
}
