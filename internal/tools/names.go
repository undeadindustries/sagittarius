package tools

// Wire names and parameter keys match the frozen gemini-cli fork (base-declarations.ts).

const (
	ReadFileToolName         = "read_file"
	WriteFileToolName        = "write_file"
	ListDirectoryToolName    = "list_directory"
	ShellToolName            = "run_shell_command"
	GrepToolName             = "grep_search"
	FindSymbolToolName       = "find_symbol"
	ProjectChecksToolName    = "run_project_checks"
	GoogleWebSearchToolName  = "google_web_search"
	WebFetchToolName         = "web_fetch"
	EditToolName             = "edit"
	TaskToolName             = "task"
	CodeTaskToolName         = "code_task"
	SaveMemoryToolName       = "save_memory"
	ScriptToolName           = "run_script"
	UpdateScratchpadToolName = "update_scratchpad"
	SearchSessionToolName    = "search_session"
	WaitUntilToolName        = "wait_until"
	// AskUserToolName is the grill-mode structured question tool (registered by
	// internal/agent, not NewBuiltinRegistry, but its name must be known here so
	// the scheduler's read-only gate can special-case it).
	AskUserToolName = "ask_user"
	// PresentPlanToolName is the plan-mode handoff tool (registered by
	// internal/agent, not NewBuiltinRegistry, so its name lives here for the
	// scheduler's interaction-mode gate).
	PresentPlanToolName = "present_plan"

	// Team Lead orchestration tools (registered by internal/agent when a daemon
	// TeamController is bound; gated strictly to ModeTeamLead by Scheduler).
	TeamStatusToolName          = "team_status"
	TeamCreateMemberToolName    = "team_create_member"
	TeamConfigureMemberToolName = "team_configure_member"
	TeamSendToolName            = "team_send"
	TeamWaitToolName            = "team_wait"
	TeamReleaseMemberToolName   = "team_release_member"
)

const (
	ParamFilePath = "file_path"
	ParamDirPath  = "dir_path"
	ParamPattern  = "pattern"
	ParamQuery    = "query"
	ParamPrompt   = "prompt"
	ParamURL      = "url"

	ReadFileParamStartLine = "start_line"
	ReadFileParamEndLine   = "end_line"
	WriteFileParamContent  = "content"

	EditParamOldString  = "old_string"
	EditParamNewString  = "new_string"
	EditParamReplaceAll = "replace_all"

	TaskParamDescription = "description"
	TaskParamPrompt      = "prompt"

	CodeTaskParamWritePaths = "write_paths"
	CodeTaskParamContract   = "contract"

	SaveMemoryParamText  = "text"
	SaveMemoryParamScope = "scope"

	ScratchpadParamContent = "content"

	SearchSessionParamQuery      = "query"
	SearchSessionParamMaxResults = "max_results"
	SearchSessionParamRole       = "role"

	GrepParamIncludePattern    = "include_pattern"
	GrepParamExcludePattern    = "exclude_pattern"
	GrepParamNamesOnly         = "names_only"
	GrepParamMaxMatchesPerFile = "max_matches_per_file"
	GrepParamTotalMaxMatches   = "total_max_matches"
	GrepParamFixedStrings      = "fixed_strings"
	GrepParamContext           = "context"
	GrepParamAfter             = "after"
	GrepParamBefore            = "before"
	GrepParamNoIgnore          = "no_ignore"
	ParamCaseSensitive         = "case_sensitive"

	FindSymbolParamSymbol     = "symbol"
	FindSymbolParamKind       = "kind"
	FindSymbolParamMaxResults = "max_results"

	ShellParamCommand        = "command"
	ShellParamIsBackground   = "is_background"
	ShellParamTimeoutSeconds = "timeout_seconds"

	WaitUntilParamCommand     = "command"
	WaitUntilParamInterval    = "interval_seconds"
	WaitUntilParamTimeout     = "timeout_seconds"
	WaitUntilParamDescription = "description"

	ListDirParamIgnore = "ignore"

	ProjectChecksParamPaths = "paths"
	ProjectChecksParamFix   = "fix"

	ScriptParamScript = "script"

	PresentPlanParamPath    = "path"
	PresentPlanParamTitle   = "title"
	PresentPlanParamSummary = "summary"
)

// legacyAliases maps alternate tool names to canonical wire names.
var legacyAliases = map[string]string{
	"search_file_content": GrepToolName,
	"grep":                GrepToolName,
	"shell":               ShellToolName,
	"run_shell":           ShellToolName,
}

// IsFileMutatingTool reports whether name mutates a single file whose path is
// in the file_path argument, so snapshotting, diffing, and post-write
// diagnostics apply.
func IsFileMutatingTool(name string) bool {
	c := canonicalToolName(name)
	return c == WriteFileToolName || c == EditToolName
}

// IsSubagentTool reports whether name launches a child agent. These run
// concurrently in the scheduler fan-out and cannot be nested.
func IsSubagentTool(name string) bool {
	c := canonicalToolName(name)
	return c == TaskToolName || c == CodeTaskToolName
}

// IsTeamTool reports whether name is one of the Team Lead session-coordination
// tools gated strictly to ModeTeamLead.
func IsTeamTool(name string) bool {
	switch canonicalToolName(name) {
	case TeamStatusToolName,
		TeamCreateMemberToolName,
		TeamConfigureMemberToolName,
		TeamSendToolName,
		TeamWaitToolName,
		TeamReleaseMemberToolName:
		return true
	default:
		return false
	}
}
