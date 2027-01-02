package config

import (
	"slices"
	"strconv"
)

// SettingKind classifies a curated setting row for schema export and UI form
// generation.
type SettingKind int

const (
	// KindHeader marks a non-editable category header row.
	KindHeader SettingKind = iota
	// KindBool marks a boolean toggle row.
	KindBool
	// KindInt marks an integer input row.
	KindInt
	// KindString marks a free-text string row.
	KindString
	// KindEnum marks a finite-choice selector row.
	KindEnum
	// KindSecret marks a write-only credential row backed by secure storage
	// rather than settings.json.
	KindSecret
)

// String returns the stable wire/schema kind name for k.
func (k SettingKind) String() string {
	switch k {
	case KindHeader:
		return "header"
	case KindBool:
		return "bool"
	case KindInt:
		return "int"
	case KindString:
		return "string"
	case KindEnum:
		return "enum"
	case KindSecret:
		return "secret"
	default:
		return "string"
	}
}

// Defaults shared between SettingsSchema and sibling packages (verified for
// equality by cross-package parity tests so internal/config stays stdlib-only).
const (
	DefaultMaxToolRounds               = 100
	DefaultInteractionMode             = "agent"
	DefaultGoalMaxTurns                = 25
	DefaultGoalEvaluatorTimeoutSeconds = 600
	DefaultGoalEvaluatorMaxToolRounds  = 12
	EnvBraveAPIKey                     = "BRAVE_API_KEY"
	BraveAPIKeySettingKey              = "secrets.braveApiKey"
)

// SettingSurface identifies which interactive UI surface displays a curated
// setting. The empty value (SurfaceAll) means the setting is shown on all
// surfaces.
type SettingSurface string

const (
	// SurfaceAll marks a setting visible in both TUI and Desktop GUI.
	SurfaceAll SettingSurface = ""
	// SurfaceTUI marks a terminal-UI-only setting hidden from Desktop GUI.
	SurfaceTUI SettingSurface = "tui"
	// SurfaceGUI marks a Desktop-GUI-only setting hidden from TUI /settings.
	SurfaceGUI SettingSurface = "gui"
)

// VisibleOn reports whether a setting scoped to s should appear on target.
func (s SettingSurface) VisibleOn(target SettingSurface) bool {
	return s == SurfaceAll || target == SurfaceAll || s == target
}

// SettingDescriptor holds the static schema metadata for one curated row in
// /settings and protocol settings forms.
type SettingDescriptor struct {
	Key          string         `json:"key,omitempty"`
	Label        string         `json:"label"`
	Description  string         `json:"description,omitempty"`
	DefaultValue string         `json:"defaultValue,omitempty"`
	Kind         SettingKind    `json:"kind"`
	Choices      []string       `json:"choices,omitempty"`
	ReadOnly     bool           `json:"readOnly,omitempty"`
	GlobalOnly   bool           `json:"globalOnly,omitempty"`
	Surface      SettingSurface `json:"surface,omitempty"`
}

// ActiveProviderIDForSettings returns the normalized active provider id in
// docs.Merged(), falling back to BuiltInOpenAI when unset.
func ActiveProviderIDForSettings(docs *Documents) string {
	if docs != nil && docs.Merged() != nil {
		if id := NormalizeProviderID(docs.Merged().ActiveProvider()); id != "" {
			return id
		}
	}
	return string(BuiltInOpenAI)
}

// ActiveProviderReasoningHistoryKey returns the dotted settings key for the
// active provider's reasoningHistory policy.
func ActiveProviderReasoningHistoryKey(docs *Documents) string {
	return "providers." + ActiveProviderIDForSettings(docs) + ".reasoningHistory"
}

func fmtSchemaBool(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

// SettingsSchema returns the ordered list of curated setting descriptors for
// docs (nil uses compiled-in defaults). Slice fields are cloned so callers
// cannot mutate shared choices.
func SettingsSchema(docs *Documents) []SettingDescriptor {
	rows := []SettingDescriptor{
		{Label: "General", Kind: KindHeader},
		{
			Key:          "sagittarius.maxToolRounds",
			Label:        "Max tool rounds",
			Description:  "Maximum number of tool-use rounds per turn (0 = unlimited)",
			DefaultValue: strconv.Itoa(ResolveMaxToolRounds(nil, DefaultMaxToolRounds)),
			Kind:         KindInt,
		},
		{
			Key:          "sagittarius.modelSwitchConfirm",
			Label:        "Warn before model switch resets prompt cache",
			Description:  "Ask for confirmation before switching models when live context exceeds the threshold and would reset the prompt cache",
			DefaultValue: fmtSchemaBool(ResolveModelSwitchConfirm(nil)),
			Kind:         KindBool,
		},
		{
			Key:          "sagittarius.modelSwitchConfirmTokens",
			Label:        "Model switch cache warning threshold (tokens)",
			Description:  "Live-context token threshold above which interactive model switches warn about resetting the prompt cache (0 = disable)",
			DefaultValue: strconv.Itoa(DefaultModelSwitchConfirmTokens),
			Kind:         KindInt,
		},
		{
			Key:          "sagittarius.contextLimitPreferDiscovered",
			Label:        "Prefer discovered context limits",
			Description:  "Ignore manual pins and use API-reported limits (context_length)",
			DefaultValue: fmtSchemaBool(ResolveContextLimitPreferDiscovered(nil)),
			Kind:         KindBool,
		},
		{
			Key:         "sagittarius.compression.model",
			Label:       "Context compression model",
			Description: "Optional model override used for context summarization/compression (empty follows the active model)",
			Kind:        KindString,
		},
		{
			Key:          "sagittarius.defaultMode",
			Label:        "Default interaction mode",
			Description:  "Interaction mode a new session starts in (compiled-in fallback is agent)",
			DefaultValue: DefaultInteractionMode,
			Kind:         KindEnum,
			Choices:      []string{"agent", "plan", "ask", "debug"},
		},
		{
			Key:          "sagittarius.update.autoCheck",
			Label:        "Auto-check for updates",
			Description:  "Check for new Sagittarius releases in the background at startup",
			DefaultValue: fmtSchemaBool(UpdateAutoCheckEnabled(nil, nil)),
			Kind:         KindBool,
		},
		{
			Key:          ActiveProviderReasoningHistoryKey(docs),
			Label:        "Reasoning history (active provider)",
			Description:  "Replay assistant reasoning_content on openai-chat and prune older reasoning turns (auto, keep, keep-all, none)",
			DefaultValue: string(ReasoningHistoryAuto),
			Kind:         KindEnum,
			Choices:      slices.Clone(ValidReasoningHistoryPolicies),
		},

		{Label: "UI", Kind: KindHeader},
		{
			Key:          "ui.launch",
			Label:        "Launch surface",
			Description:  "auto, tui, or gui. auto opens the desktop app when installed on a local display and falls back to the terminal UI (--tui / --gui / SAGITTARIUS_UI override).",
			DefaultValue: UILaunchAuto,
			Kind:         KindEnum,
			Choices:      slices.Clone(ValidUILaunches),
		},
		{
			Key:          "ui.theme",
			Label:        "Theme",
			Description:  "Color theme: default (purple) or greyscale",
			DefaultValue: "default",
			Kind:         KindEnum,
			Choices:      []string{"default", "greyscale"},
		},
		{
			Key:          "ui.fontSize",
			Label:        "Font size (px)",
			Description:  "Desktop UI and chat text size in pixels (10-22, default 13). Use Cmd/Ctrl + / - / 0 to zoom.",
			DefaultValue: strconv.Itoa(DefaultUIFontSize),
			Kind:         KindInt,
			Surface:      SurfaceGUI,
		},
		{
			Key:          "ui.codeFontSize",
			Label:        "Code font size (px)",
			Description:  "Desktop code block, diff, and terminal output text size in pixels (10-22, default 12).",
			DefaultValue: strconv.Itoa(DefaultUICodeFontSize),
			Kind:         KindInt,
			Surface:      SurfaceGUI,
		},
		{
			Key:          "ui.screen",
			Label:        "Screen layout",
			Description:  "fullscreen, inline, or auto. fullscreen is the default. auto is inline over SSH unless the terminal allows OSC 52, and full screen locally. /screen changes this session. This setting applies on the next launch.",
			DefaultValue: UIScreenFullscreen,
			Kind:         KindEnum,
			Choices:      slices.Clone(ValidUIScreens),
			Surface:      SurfaceTUI,
		},
		{
			Key:          "ui.mouse",
			Label:        "Mouse selection",
			Description:  "Start full-screen sessions with in-app drag selection. Off uses the terminal's own selection. Applies on next launch.",
			DefaultValue: "true",
			Kind:         KindBool,
			Surface:      SurfaceTUI,
		},
		{
			Key:          "ui.showThinking",
			Label:        "Show thinking box",
			Description:  "Show the reasoning/thinking box when the model supports it",
			DefaultValue: fmtSchemaBool(ResolveShowThinking(nil, "", "")),
			Kind:         KindBool,
		},
		{
			Key:          "ui.hideBanner",
			Label:        "Hide launch banner",
			Description:  "Suppress the ASCII art banner at startup",
			DefaultValue: "false",
			Kind:         KindBool,
			Surface:      SurfaceTUI,
		},
		{
			Key:          "ui.toolkitChecklistDismissed",
			Label:        "Dismiss toolkit checklist",
			Description:  "Never show the host toolkit checklist on startup",
			DefaultValue: "false",
			Kind:         KindBool,
			Surface:      SurfaceTUI,
		},
		{
			Key:          "ui.escapeAtOnPaste",
			Label:        "Escape @ on paste",
			Description:  "Auto-escape @ to \\@ when pasting into composer to prevent unwanted file expansion",
			DefaultValue: "false",
			Kind:         KindBool,
		},

		{Label: "Files", Kind: KindHeader},
		{
			Key:          FilesUndoStepsKey,
			Label:        "File undo history steps",
			Description:  "Maximum number of file explorer undo steps kept per workspace until the app quits (1-500)",
			DefaultValue: strconv.Itoa(DefaultFilesUndoSteps),
			Kind:         KindInt,
			Surface:      SurfaceGUI,
		},
		{
			Key:          FilesTrashRetentionDaysKey,
			Label:        "Trash retention (days)",
			Description:  "Days deleted items stay in .sagittarius/trash before local OS-trash hand-off or remote purge (1-90)",
			DefaultValue: strconv.Itoa(DefaultFilesTrashRetentionDays),
			Kind:         KindInt,
			Surface:      SurfaceGUI,
		},
		{
			Key:          FilesTrashMaxMBKey,
			Label:        "Trash size cap (MB)",
			Description:  "Maximum per-project trash size in MiB before oldest items are swept (64-65536)",
			DefaultValue: strconv.Itoa(DefaultFilesTrashMaxMB),
			Kind:         KindInt,
			Surface:      SurfaceGUI,
		},
		{
			Key:          FilesExcludeKey,
			Label:        "Excluded file globs",
			Description:  "Comma-separated names or globs hidden from the file tree and Quick Open",
			DefaultValue: DefaultFilesExcludeCSV,
			Kind:         KindString,
			Surface:      SurfaceGUI,
		},
		{
			Key:          FilesHotExitKey,
			Label:        "Hot exit",
			Description:  "Back up unsaved desktop editor buffers and terminal composer drafts on quit and restore them on startup (global only)",
			DefaultValue: DefaultFilesHotExit,
			Kind:         KindEnum,
			Choices:      []string{FilesHotExitOff, FilesHotExitOnExit},
			GlobalOnly:   true,
		},
		{
			Key:          FilesAutoSaveKey,
			Label:        "Auto save (desktop)",
			Description:  "Desktop editor autosave mode (off, afterDelay, onFocusChange, or onWindowChange)",
			DefaultValue: DefaultFilesAutoSave,
			Kind:         KindEnum,
			Choices:      []string{FilesAutoSaveOff, FilesAutoSaveAfterDelay, FilesAutoSaveOnFocusChange, FilesAutoSaveOnWindowChange},
			Surface:      SurfaceGUI,
		},
		{
			Key:          FilesAutoSaveDelayKey,
			Label:        "Auto save delay (ms)",
			Description:  "Delay in milliseconds before saving when files.autoSave is afterDelay (1000-60000)",
			DefaultValue: strconv.Itoa(DefaultFilesAutoSaveDelay),
			Kind:         KindInt,
			Surface:      SurfaceGUI,
		},

		{Label: "Paths", Kind: KindHeader},
		{
			Key:          GlobalDirSettingKey,
			Label:        "Global directory (restart required)",
			Description:  "Override ~/.sagittarius with a custom global directory (e.g. ~/.agent). Moves global Sagittarius files there and leaves a tiny ~/.sagittarius/home.json pointer; clear to move files back. Requires a restart.",
			DefaultValue: "~/" + SagittariusDir,
			Kind:         KindString,
			GlobalOnly:   true,
		},
		{
			Key:          ProjectDirSettingKey,
			Label:        "Project directory name",
			Description:  "Override the per-project .sagittarius folder name (e.g. .agent). Global sets the default for all projects; Project overrides only this workspace without leaving .sagittarius/ in the repo.",
			DefaultValue: SagittariusDir,
			Kind:         KindString,
		},

		{Label: "Secrets", Kind: KindHeader},
		{
			Key:         BraveAPIKeySettingKey,
			Label:       "Brave Search API key",
			Description: "Key for the Brave Search backend of google_web_search. Stored in the OS keychain (encrypted file fallback), never in settings.json. " + EnvBraveAPIKey + " overrides it.",
			Kind:        KindSecret,
			GlobalOnly:  true,
		},

		{Label: "Security", Kind: KindHeader},
		{
			Key:          "security.projectBoundary.enforce",
			Label:        "Project boundary",
			Description:  "Prevent file writes and risky shell commands outside the project root",
			DefaultValue: fmtSchemaBool(ProjectBoundaryEnforced(nil, nil)),
			Kind:         KindBool,
		},
		{
			Key:          "sagittarius.readOnly",
			Label:        "Read-only posture",
			Description:  "Force sessions into read-only inspection mode (blocks file writes and mutating shell commands)",
			DefaultValue: "false",
			Kind:         KindBool,
		},

		{Label: "Snapshots", Kind: KindHeader},
		{
			Key:          "sagittarius.snapshots.enabled",
			Label:        "Snapshots enabled",
			Description:  "Capture file snapshots before write_file for /diff and /undo",
			DefaultValue: fmtSchemaBool(SnapshotsEnabled(nil, nil)),
			Kind:         KindBool,
		},
		{
			Key:          "sagittarius.snapshots.maxFileBytes",
			Label:        "Snapshot max file size",
			Description:  "Maximum file size to snapshot (bytes; 0 = no limit)",
			DefaultValue: strconv.Itoa(SnapshotMaxFileBytes(nil, nil)),
			Kind:         KindInt,
		},

		{Label: "Verify", Kind: KindHeader},
		{
			Key:          "sagittarius.verify.allowFix",
			Label:        "Allow fix mode",
			Description:  "Allow run_project_checks to apply auto-fixes (mutates files)",
			DefaultValue: fmtSchemaBool(VerifyAllowFix(nil, nil)),
			Kind:         KindBool,
		},
		{
			Key:          "sagittarius.verify.suggestAfterWrite",
			Label:        "Suggest verify after write",
			Description:  "Emit a one-line hint to run checks after write_file edits",
			DefaultValue: fmtSchemaBool(VerifySuggestAfterWrite(nil, nil)),
			Kind:         KindBool,
		},
		{
			Key:          "sagittarius.verify.autoCheckAfterWrite",
			Label:        "Auto-check after write",
			Description:  "Automatically run read-only lint/format checks on files after edits",
			DefaultValue: fmtSchemaBool(VerifyAutoCheckAfterWrite(nil, nil)),
			Kind:         KindBool,
		},
		{
			Key:          "sagittarius.verify.autoCheckModuleWide",
			Label:        "Auto-check module-wide",
			Description:  "Include whole-module checks (vet, tsc) in automatic post-write checks",
			DefaultValue: fmtSchemaBool(VerifyAutoCheckModuleWide(nil, nil)),
			Kind:         KindBool,
		},
		{
			Key:          "sagittarius.verify.autoCheckTimeoutSeconds",
			Label:        "Auto-check timeout (sec)",
			Description:  "Maximum time allowed for post-write checks before aborting",
			DefaultValue: strconv.Itoa(VerifyAutoCheckTimeoutSeconds(nil, nil)),
			Kind:         KindInt,
		},
		{
			Key:          "sagittarius.verify.repoLocalTools",
			Label:        "Repo-local tools policy",
			Description:  "Policy for running repo-local linters (e.g. node_modules/.bin)",
			DefaultValue: string(VerifyRepoLocalTools(nil, nil)),
			Kind:         KindEnum,
			Choices:      []string{"prompt", "allow", "deny"},
		},
		{
			Key:          "sagittarius.verify.editLoopThreshold",
			Label:        "Edit loop threshold",
			Description:  "Number of failing edits to a single file before triggering a stop-and-re-evaluate nudge (0 to disable)",
			DefaultValue: strconv.Itoa(VerifyEditLoopThreshold(nil, nil)),
			Kind:         KindInt,
		},

		{Label: "Goal", Kind: KindHeader},
		{
			Key:          "sagittarius.goal.maxTurns",
			Label:        "Max goal turns",
			Description:  "Cap on autonomous /goal loop iterations (default 25)",
			DefaultValue: strconv.Itoa(DefaultGoalMaxTurns),
			Kind:         KindInt,
		},
		{
			Key:         "sagittarius.goal.evaluatorProvider",
			Label:       "Evaluator provider",
			Description: "Provider for the /goal judge. Prefer a different family from the worker — same-family models share self-approval. Empty uses the worker.",
			Kind:        KindString,
		},
		{
			Key:         "sagittarius.goal.evaluatorModel",
			Label:       "Evaluator model",
			Description: "Model that judges goal completion. Prefer a different family from your worker — it catches self-approval a same-family model shares. Stronger helps; empty means the worker grades its own work.",
			Kind:        KindString,
		},
		{
			Key:          "sagittarius.goal.evaluatorTimeout",
			Label:        "Evaluator timeout (sec)",
			Description:  "Cap on the judge's tool loop (default 600)",
			DefaultValue: strconv.Itoa(DefaultGoalEvaluatorTimeoutSeconds),
			Kind:         KindInt,
		},
		{
			Key:          "sagittarius.goal.evaluatorMaxToolRounds",
			Label:        "Evaluator max tool rounds",
			Description:  "Max read-only tool rounds for the /goal judge per turn (default 6, max 30)",
			DefaultValue: strconv.Itoa(DefaultGoalEvaluatorMaxToolRounds),
			Kind:         KindInt,
		},
		{
			Key:          "sagittarius.goal.defaultBudget",
			Label:        "Default token budget",
			Description:  "Default token budget for /goal runs when not specified on the command line (0 = unlimited)",
			DefaultValue: "0",
			Kind:         KindInt,
		},

		{Label: "Grill", Kind: KindHeader},
		{
			Key:          "sagittarius.grill.specDir",
			Label:        "Spec output directory",
			Description:  "Directory where /grill writes finalized specification markdown files",
			DefaultValue: "docs/specs",
			Kind:         KindString,
		},
		{
			Key:          "sagittarius.grill.maxQuestions",
			Label:        "Max questions (soft cap)",
			Description:  "Advisory question count before /grill nudges toward wrapping up (0 = no cap)",
			DefaultValue: "0",
			Kind:         KindInt,
		},
		{
			Key:          "sagittarius.grill.recommend",
			Label:        "Require recommended option",
			Description:  "Require ask_user calls during /grill to highlight a recommended default option",
			DefaultValue: "true",
			Kind:         KindBool,
		},

		{Label: "Team Lead", Kind: KindHeader},
		{
			Key:          "sagittarius.team.requirePlanBeforeEdits",
			Label:        "Require plan before member edits",
			Description:  "Require Team Members to write and get Team Lead approval on a plan before entering agent or debug mode",
			DefaultValue: fmtSchemaBool(DefaultTeamRequirePlanBeforeEdits),
			Kind:         KindBool,
		},
		{
			Key:          "sagittarius.team.allowCreateMembers",
			Label:        "Allow Team Lead to create members",
			Description:  "Allow Team Lead to create or adopt Team Member chats itself; when off, only user-attached chats may be used",
			DefaultValue: fmtSchemaBool(DefaultTeamAllowCreateMembers),
			Kind:         KindBool,
		},
		{
			Key:          "sagittarius.team.maxMemberTurns",
			Label:        "Max delegated member turns",
			Description:  "Cap on delegated Team Member turns per Team Lead session before pausing for check-in (default 60, 0 = unlimited)",
			DefaultValue: strconv.Itoa(DefaultTeamMaxMemberTurns),
			Kind:         KindInt,
		},

		{Label: "Web", Kind: KindHeader},
		{
			Key:          "sagittarius.web.searchEnabled",
			Label:        "Web search (google_web_search)",
			Description:  "Enable the built-in google_web_search tool",
			DefaultValue: fmtSchemaBool(WebSearchEnabled(nil, nil)),
			Kind:         KindBool,
		},
		{
			Key:          "sagittarius.web.searchBackend",
			Label:        "Web search backend",
			Description:  "Backend for google_web_search: auto (Gemini -> Brave -> DuckDuckGo), gemini, brave, or duckduckgo",
			DefaultValue: string(WebSearchBackendAuto),
			Kind:         KindEnum,
			Choices:      slices.Clone(ValidWebSearchBackends),
		},
		{
			Key:          "sagittarius.web.fetchEnabled",
			Label:        "Web fetch (web_fetch)",
			Description:  "Enable the built-in web_fetch tool",
			DefaultValue: fmtSchemaBool(WebFetchEnabled(nil, nil)),
			Kind:         KindBool,
		},
		{
			Key:          "sagittarius.web.directWebFetch",
			Label:        "Direct web fetch (raw text)",
			Description:  "Return raw converted page text from web_fetch without LLM summarization",
			DefaultValue: fmtSchemaBool(WebDirectFetch(nil, nil)),
			Kind:         KindBool,
		},
		{
			Key:         "sagittarius.web.utilityModel",
			Label:       "Web utility model",
			Description: "Optional Gemini model override for web_fetch summarization and grounded search (leave empty to auto-select the cheapest available Gemini model)",
			Kind:        KindString,
		},
		{
			Key:          "sagittarius.web.maxFetchBytes",
			Label:        "Max web fetch bytes",
			Description:  "Per-request download cap in bytes for Go HTTP web_fetch",
			DefaultValue: strconv.Itoa(DefaultMaxFetchBytes),
			Kind:         KindInt,
		},

		{Label: "Subagents", Kind: KindHeader},
		{
			Key:          "sagittarius.orchestrator.enabled",
			Label:        "Orchestrator (multi-model auto-routing)",
			Description:  "Use configured per-mode, subagent, and utility model overrides automatically; turn off to run all roles on the active single model without erasing saved overrides (default on)",
			DefaultValue: fmtSchemaBool(OrchestratorEnabled(nil)),
			Kind:         KindBool,
		},
		{
			Key:          "sagittarius.subagents.research.enabled",
			Label:        "Research subagents (task)",
			Description:  "Enable the task tool for launching read-only context-isolated research subagents (default off)",
			DefaultValue: fmtSchemaBool(ResearchSubagentsEnabled(nil, nil)),
			Kind:         KindBool,
		},
		{
			Key:          "sagittarius.subagents.coding.enabled",
			Label:        "Coding subagents (code_task)",
			Description:  "Enable the code_task tool for launching write-capable subagents. Each declares the paths it may write and siblings run in parallel, so a wrong lease is a wrong edit (default off)",
			DefaultValue: fmtSchemaBool(CodingSubagentsEnabled(nil, nil)),
			Kind:         KindBool,
		},
		{
			Key:          "sagittarius.subagents.reviewer.enabled",
			Label:        "Batch review after code_task",
			Description:  "After a code_task batch changes files, one reviewer child checks every sibling's diff against the shared contract — the cross-file seams no per-child view can see. Adds one child run per batch (default: on when coding subagents are on)",
			DefaultValue: fmtSchemaBool(ReviewSubagentsEnabled(nil, nil)),
			Kind:         KindBool,
		},
		{
			Key:          "sagittarius.subagents.reviewer.maxFixRounds",
			Label:        "Batch review fix rounds",
			Description:  "How many automatic fix-and-re-review rounds follow a failed batch review before the parent must fix the findings itself (0 = review only, default 1, max 3)",
			DefaultValue: strconv.Itoa(ResolveSubagentMaxFixRounds(nil, DefaultSubagentMaxFixRounds)),
			Kind:         KindInt,
		},
		{
			Key:          "sagittarius.subagents.default.reasoningEffort",
			Label:        "Default subagent reasoning effort",
			Description:  "Fallback reasoning effort override for subagent classes without their own pin; default inherits each child's model setting",
			DefaultValue: SubagentReasoningEffortDefault,
			Kind:         KindEnum,
			Choices:      append([]string{SubagentReasoningEffortDefault}, ValidReasoningEffortLevels...),
		},
		{
			Key:          "sagittarius.subagents.research.reasoningEffort",
			Label:        "Research subagent reasoning effort",
			Description:  "Optional reasoning effort override for research subagents (task); default uses the model setting, unset inherits subagents.default.reasoningEffort",
			DefaultValue: SubagentReasoningEffortDefault,
			Kind:         KindEnum,
			Choices:      append([]string{SubagentReasoningEffortDefault}, ValidReasoningEffortLevels...),
		},
		{
			Key:          "sagittarius.subagents.coding.reasoningEffort",
			Label:        "Coding subagent reasoning effort",
			Description:  "Optional reasoning effort override for coding subagents (code_task); default uses the model setting, unset inherits subagents.default.reasoningEffort",
			DefaultValue: SubagentReasoningEffortDefault,
			Kind:         KindEnum,
			Choices:      append([]string{SubagentReasoningEffortDefault}, ValidReasoningEffortLevels...),
		},
		{
			Key:          "sagittarius.subagents.reviewer.reasoningEffort",
			Label:        "Batch reviewer reasoning effort",
			Description:  "Optional reasoning effort override for batch review subagents; default uses the model setting, unset inherits subagents.default.reasoningEffort",
			DefaultValue: SubagentReasoningEffortDefault,
			Kind:         KindEnum,
			Choices:      append([]string{SubagentReasoningEffortDefault}, ValidReasoningEffortLevels...),
		},
		{
			Key:          "sagittarius.subagents.maxAttempts",
			Label:        "Subagent max attempts",
			Description:  "How many times the same task may be delegated per session before the parent must finish it directly (0 = unlimited, default 2)",
			DefaultValue: strconv.Itoa(ResolveSubagentMaxAttempts(nil, DefaultSubagentMaxAttempts)),
			Kind:         KindInt,
		},
		{
			Key:          "sagittarius.subagents.maxConcurrent",
			Label:        "Subagent max concurrent",
			Description:  "How many subagents run at once (1 = serial, default 8)",
			DefaultValue: strconv.Itoa(ResolveSubagentMaxConcurrent(nil, DefaultSubagentMaxConcurrent)),
			Kind:         KindInt,
		},
		{
			Key:          "sagittarius.subagents.maxToolRounds",
			Label:        "Subagent max tool rounds",
			Description:  "Override max tool rounds for all subagents (0 = unlimited; unset uses per-class defaults: research 30, coding 45, reviewer 20)",
			DefaultValue: "",
			Kind:         KindInt,
		},
		{
			Key:          "sagittarius.subagents.enabled",
			Label:        "Subagents (deprecated alias)",
			Description:  "Old single switch. It now only stands in for research subagents when the research row above is unset, and never enables coding subagents",
			DefaultValue: fmtSchemaBool(false),
			Kind:         KindBool,
		},
		{
			Key:          "sagittarius.scriptToolEnabled",
			Label:        "Script collapsing (run_script)",
			Description:  "Enable run_script to batch read-only tools in one turn (default off)",
			DefaultValue: fmtSchemaBool(ScriptToolEnabled(nil, nil)),
			Kind:         KindBool,
		},
		{
			Key:          "sagittarius.scratchpadEnabled",
			Label:        "Scratchpad (update_scratchpad)",
			Description:  "Let the model keep a short working note that survives context compression. Costs about 1k tokens per request once it has written one (default on)",
			DefaultValue: fmtSchemaBool(ScratchpadEnabled(nil, nil)),
			Kind:         KindBool,
		},
		{
			Key:          "sagittarius.skillsEnabled",
			Label:        "Skills (activate_skill)",
			Description:  "Advertise discovered skills to the model and allow @skill: mentions (default on)",
			DefaultValue: fmtSchemaBool(SkillsEnabled(nil, nil)),
			Kind:         KindBool,
		},

		{Label: "Google Chat", Kind: KindHeader},
		{
			Key:          "sagittarius.chat.googleChat.enabled",
			Label:        "Google Chat bridge enabled",
			Description:  "Enable the Google Chat DM bridge (default false; requires Pub/Sub pull and ADC)",
			DefaultValue: "false",
			Kind:         KindBool,
			GlobalOnly:   true,
		},
		{
			Key:         "sagittarius.chat.googleChat.spaceId",
			Label:       "Google Chat space ID",
			Description: "Resource name of the 1:1 DM space (e.g. spaces/AAAA...)",
			Kind:        KindString,
			GlobalOnly:  true,
		},
		{
			Key:         "sagittarius.chat.googleChat.authorizedUsers",
			Label:       "Authorized users",
			Description: "Comma-separated list of allowed user resource names or emails (e.g. users/12345, you@example.com)",
			Kind:        KindString,
			GlobalOnly:  true,
		},
		{
			Key:         "sagittarius.chat.googleChat.projectId",
			Label:       "GCP project ID",
			Description: "Google Cloud Project ID hosting the Pub/Sub subscription",
			Kind:        KindString,
			GlobalOnly:  true,
		},
		{
			Key:         "sagittarius.chat.googleChat.subscriptionId",
			Label:       "Pub/Sub subscription ID",
			Description: "Pub/Sub pull subscription ID receiving Google Chat events",
			Kind:        KindString,
			GlobalOnly:  true,
		},
		{
			Key:         "sagittarius.chat.googleChat.credentialsFile",
			Label:       "Credentials file path",
			Description: "Optional path to service-account JSON credentials (empty falls back to ADC)",
			Kind:        KindString,
			GlobalOnly:  true,
		},
		{
			Key:          "sagittarius.chat.googleChat.maxResultRunes",
			Label:        "Max result runes",
			Description:  "Cap on tool execution output runes before posting to chat (default 2000)",
			DefaultValue: strconv.Itoa(DefaultGoogleChatMaxResultRunes),
			Kind:         KindInt,
		},
		{
			Key:          "sagittarius.chat.googleChat.confirmTimeout",
			Label:        "Confirmation timeout (sec)",
			Description:  "Seconds before an interactive card approval times out and denies (default 300)",
			DefaultValue: strconv.Itoa(DefaultGoogleChatConfirmTimeout),
			Kind:         KindInt,
		},

		{Label: "Sessions", Kind: KindHeader},
		{
			Key:          "sagittarius.sessions.autoTitle",
			Label:        "Auto-title sessions",
			Description:  "Title the conversation after the first exchange: prompt (confirm), auto (silent), or off",
			DefaultValue: string(SessionsAutoTitle(nil, nil)),
			Kind:         KindEnum,
			Choices:      []string{"prompt", "auto", "off"},
		},
		{
			Key:          "sagittarius.sessions.recordReasoning",
			Label:        "Record reasoning text",
			Description:  "Persist full model reasoning/thinking text to session JSONL (default false; token counts are always recorded)",
			DefaultValue: fmtSchemaBool(SessionsRecordReasoning(nil, nil)),
			Kind:         KindBool,
		},

		{Label: "Memory", Kind: KindHeader},
		{
			Key:          "sagittarius.memory.maxRunes",
			Label:        "Memory cap (runes per file)",
			Description:  "Ceiling for each MEMORY.md, which is sent on every request (0 = unlimited). Nothing is ever deleted to make room; an add at the ceiling is refused",
			DefaultValue: strconv.Itoa(DefaultMemoryMaxRunes),
			Kind:         KindInt,
		},

		{Label: "Edit Tool", Kind: KindHeader},
		{
			Key:          "sagittarius.edit.enabled",
			Label:        "Edit file (edit)",
			Description:  "Register the edit tool (default on; off to fall back to full write_file only)",
			DefaultValue: fmtSchemaBool(EditEnabled(nil, nil)),
			Kind:         KindBool,
		},

		{Label: "Symbols", Kind: KindHeader},
		{
			Key:          "sagittarius.symbols.enabled",
			Label:        "Symbol navigation (find_symbol)",
			Description:  "Register the find_symbol code-navigation tool (default on; off to use an external MCP)",
			DefaultValue: fmtSchemaBool(SymbolsEnabled(nil, nil)),
			Kind:         KindBool,
		},
		{
			Key:          "sagittarius.symbols.preferGopls",
			Label:        "Prefer gopls for Go",
			Description:  "Note gopls MCP tools in find_symbol's description on Go modules (prompt-only)",
			DefaultValue: fmtSchemaBool(SymbolsPreferGopls(nil, nil)),
			Kind:         KindBool,
		},

		{Label: "Editor", Kind: KindHeader},
		{
			Key:          "sagittarius.editorLsp.enabled",
			Label:        "Editor language features",
			Description:  "Start language servers for hover, completion, and diagnostics in the desktop editor (default on)",
			DefaultValue: fmtSchemaBool(EditorLSPEnabled(nil)),
			Kind:         KindBool,
			Surface:      SurfaceGUI,
		},
		{
			Key:          EditorMinimapKey,
			Label:        "Code minimap (desktop)",
			Description:  "Show code minimap in the desktop file editor (never, auto, always)",
			DefaultValue: DefaultEditorMinimap,
			Kind:         KindEnum,
			Choices:      []string{EditorMinimapNever, EditorMinimapAuto, EditorMinimapAlways},
			GlobalOnly:   true,
			Surface:      SurfaceGUI,
		},

		{Label: "MCP", Kind: KindHeader},
		{
			Key:          "sagittarius.mcp.pruneToolSchemas",
			Label:        "Prune tool schemas",
			Description:  "Truncate descriptions of MCP tools sent to the model to save tokens",
			DefaultValue: fmtSchemaBool(PruneToolSchemasEnabled(nil, nil)),
			Kind:         KindBool,
		},

		{Label: "Daemon (Global Only)", Kind: KindHeader},
		{
			Key:          DaemonTCPEnabledKey,
			Label:        "TCP + mTLS listener (restart required)",
			Description:  "Opt-in TCP + mutual TLS 1.3 daemon listener (off by default; global only; requires 'sagittarius daemon tls init' and a daemon restart)",
			DefaultValue: "false",
			Kind:         KindBool,
			GlobalOnly:   true,
		},
		{
			Key:         DaemonTCPListenKey,
			Label:       "TCP bind address (restart required)",
			Description: "Explicit host:port to bind when TCP listener is enabled (e.g. 127.0.0.1:7464 or <tailscale-ip>:7464; global only; implicit ':port' is rejected)",
			Kind:        KindString,
			GlobalOnly:  true,
		},
	}
	return rows
}
