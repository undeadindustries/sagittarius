package config

// defaultMaxImageBytes is the compiled-in image cap (5 MiB). Keep in lockstep
// with protocol.DefaultMaxImageBytes.
const defaultMaxImageBytes = 5 * 1024 * 1024

// ServeEnabled reports whether the TUI should listen for GUI attach.
// Project wins over global. Default is false (opt-in; --serve still enables it).
func ServeEnabled(global, project *Settings) bool {
	if v, ok := serveBoolValue(project); ok {
		return v
	}
	if v, ok := serveBoolValue(global); ok {
		return v
	}
	return false
}

func serveBoolValue(s *Settings) (bool, bool) {
	if s == nil || s.Sagittarius == nil || s.Sagittarius.Serve == nil || s.Sagittarius.Serve.Enabled == nil {
		return false, false
	}
	return *s.Sagittarius.Serve.Enabled, true
}

// MaxImageBytes returns the per-image cap for session/prompt image blocks.
// Project wins over global. Default is 5 MiB.
func MaxImageBytes(global, project *Settings) int {
	if v, ok := promptMaxImageBytes(project); ok {
		return v
	}
	if v, ok := promptMaxImageBytes(global); ok {
		return v
	}
	return defaultMaxImageBytes
}

func promptMaxImageBytes(s *Settings) (int, bool) {
	if s == nil || s.Sagittarius == nil || s.Sagittarius.Prompt == nil || s.Sagittarius.Prompt.MaxImageBytes == nil {
		return 0, false
	}
	n := *s.Sagittarius.Prompt.MaxImageBytes
	if n <= 0 {
		return 0, false
	}
	return n, true
}
