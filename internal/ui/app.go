package ui

import "context"

// BangCallIDPrefix marks StreamEvent.ToolCallID values for a user `!` command
// so the TUI can offer Tab-focus without treating agent shell calls the same.
const BangCallIDPrefix = "bang-"

// App handles user input during an interactive session.
// Phase 07 replaces the demo echo implementation with the agent loop.
type App interface {
	// HandleInput processes one user line and streams assistant output via events.
	// The channel must be closed after StreamDone or an error event.
	HandleInput(ctx context.Context, input string) (<-chan StreamEvent, error)
}

// Image is a validated in-memory image attached to a structured user Prompt.
type Image struct {
	MIMEType string
	Data     []byte
	Width    int
	Height   int
}

// Prompt represents a structured user turn carrying text, optional images,
// and an optional message origin ("user" when blank, or "team_lead").
type Prompt struct {
	Text   string
	Images []Image
	Origin string
}

// PromptApp optionally handles structured multimodal prompts; callers fall
// back to HandleInput(prompt.Text) when an App does not implement PromptApp.
type PromptApp interface {
	HandlePrompt(ctx context.Context, prompt Prompt) (<-chan StreamEvent, error)
}

// ShellInputWriter writes keystrokes into an in-flight shell PTY and manages
// focus state to suspend auto-backgrounding timers while interactive.
// Implemented by the agent App; TUI stubs may omit it.
type ShellInputWriter interface {
	WriteShellInput(callID string, p []byte) error
	SetShellFocus(callID string, on bool)
}

// ForceCanceler is an optional capability notified when the user presses Esc a
// second time in the TUI to force-abandon a turn, allowing daemon-attached
// clients to send an immediate second Cancel RPC.
type ForceCanceler interface {
	ForceCancel()
}
