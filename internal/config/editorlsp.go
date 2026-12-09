package config

// EditorLSPEnabled reports whether the desktop editor may start language
// servers through the daemon for a workspace. merged is the workspace's
// resolved settings (global with the project overlay applied), so a project
// file setting false opts that one workspace out. The default is true: the
// relay is filtered and confined, and a missing server binary already
// degrades to "not installed" instead of an error.
func EditorLSPEnabled(merged *Settings) bool {
	if merged == nil || merged.Sagittarius == nil || merged.Sagittarius.EditorLSP == nil {
		return true
	}
	if v := merged.Sagittarius.EditorLSP.Enabled; v != nil {
		return *v
	}
	return true
}
