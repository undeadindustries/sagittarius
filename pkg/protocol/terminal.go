package protocol

// Wire budgets for terminal/* RPCs.
const (
	MaxTerminalWriteBytes  = 64 * 1024
	MaxTerminalReplayBytes = 256 * 1024
)

// TerminalInfo describes one interactive workspace PTY session managed by the daemon.
//
// CreatedAt and ExitedAt are RFC 3339 (nanosecond) UTC strings rather than
// time.Time so the generated JSON Schema describes them accurately and a
// still-running terminal omits exitedAt instead of sending the zero time.
type TerminalInfo struct {
	ID         string `json:"id"`
	HostID     string `json:"hostId,omitempty"`
	Root       string `json:"root"`
	Cwd        string `json:"cwd,omitempty"`
	Title      string `json:"title"`
	Shell      string `json:"shell,omitempty"`
	Rows       uint16 `json:"rows"`
	Cols       uint16 `json:"cols"`
	PID        int    `json:"pid,omitempty"`
	Running    bool   `json:"running"`
	ExitCode   *int   `json:"exitCode,omitempty"`
	ExitReason string `json:"exitReason,omitempty"`
	CreatedAt  string `json:"createdAt,omitempty"`
	ExitedAt   string `json:"exitedAt,omitempty"`
}

// TerminalCreateParams spawns a new interactive shell PTY inside Ref.
type TerminalCreateParams struct {
	Ref   FSRef  `json:"ref"`
	Cwd   string `json:"cwd,omitempty"`
	Title string `json:"title,omitempty"`
	Rows  uint16 `json:"rows,omitempty"`
	Cols  uint16 `json:"cols,omitempty"`
}

// TerminalCreateResult is the reply to terminal/create.
type TerminalCreateResult struct {
	Terminal TerminalInfo `json:"terminal"`
}

// TerminalListParams lists active and recently exited terminals for Ref.
type TerminalListParams struct {
	Ref FSRef `json:"ref"`
}

// TerminalListResult is the reply to terminal/list.
type TerminalListResult struct {
	Terminals []TerminalInfo `json:"terminals"`
}

// TerminalAttachParams subscribes the calling connection to live output/exit
// events for TermID and returns its buffered scrollback replay.
type TerminalAttachParams struct {
	Ref    FSRef  `json:"ref"`
	TermID string `json:"termId"`
	Rows   uint16 `json:"rows,omitempty"`
	Cols   uint16 `json:"cols,omitempty"`
}

// TerminalAttachResult is the reply to terminal/attach. Replay is raw PTY
// bytes (base64-encoded in JSON) so split UTF-8 and ANSI sequences stay exact.
type TerminalAttachResult struct {
	Terminal TerminalInfo `json:"terminal"`
	Replay   []byte       `json:"replay,omitempty"`
}

// TerminalIDParams identifies one terminal inside a workspace.
type TerminalIDParams struct {
	Ref    FSRef  `json:"ref"`
	TermID string `json:"termId"`
}

// TerminalWriteParams forwards raw stdin bytes (base64-encoded in JSON) to a PTY.
type TerminalWriteParams struct {
	Ref    FSRef  `json:"ref"`
	TermID string `json:"termId"`
	Data   []byte `json:"data"`
}

// TerminalResizeParams updates a live PTY's grid dimensions.
type TerminalResizeParams struct {
	Ref    FSRef  `json:"ref"`
	TermID string `json:"termId"`
	Rows   uint16 `json:"rows"`
	Cols   uint16 `json:"cols"`
}

// TerminalRenameParams changes a terminal's display label.
type TerminalRenameParams struct {
	Ref    FSRef  `json:"ref"`
	TermID string `json:"termId"`
	Title  string `json:"title"`
}

// TerminalAckParams credits consumed output bytes back to the daemon's
// per-subscriber flow-control window.
type TerminalAckParams struct {
	Ref    FSRef  `json:"ref"`
	TermID string `json:"termId"`
	Bytes  int    `json:"bytes"`
}
