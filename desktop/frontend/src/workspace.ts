import { renderAnsiInto } from "./ansi.ts";
import {
  attachmentChipInfo,
  browserFileToContentBlock,
  extractClipboardFiles,
  isWailsNativeFileDropEnabled,
  openAttachModal,
  type AttachModalHandle,
  type AttachModalOutcome,
} from "./attach_modal.ts";
import { closeBranchPopover, openBranchPopover } from "./branch_popover.ts";
import { renderGitBranchIcon } from "./file_icons.ts";
import {
  computeWindowTitle,
  filterProjectsForWindow,
  hasPendingSessionCreationAction,
  rebindScopedWindowSpecRoot,
  shellWindowModeAttr,
} from "./window_mode_model.ts";
import { RightPanel } from "./right_panel.ts";
import { listLeaves, normalizePersistedLayout, type EditorGroupId } from "./split_tree.ts";
import { ChangesTab, type ChangesOpenTarget } from "./changes_tab.ts";
import {
  CHANGES_TAB_ID,
  FILES_TAB_ID,
  TERMINAL_TAB_ID,
  baseNameOfRel,
  btwTabId,
  fileTabId,
  isUntitledTabId,
  parseBtwTabId,
  parseFileTabPath,
  untitledTabId,
} from "./panel_tabs.ts";
import { AutoSaveController, clampAutoSaveDelay, parseAutoSaveMode } from "./autosave_model.ts";
import {
  HotExitScheduler,
  parseHotExitMode,
  type HotExitBufferSnapshot,
} from "./hot_exit_model.ts";
import { TerminalTab } from "./terminal_tab.ts";
import { isTerminalEscapeShortcut } from "./terminal_model.ts";
import { buildSudoUpdateCommand, canRunSudoUpdateInTerminal } from "./update_sudo.ts";
import { FileEditorTab } from "./editor.ts";
import { parseMinimapMode, type MinimapMode } from "./minimap.ts";
import { FileDocument } from "./file_document.ts";
import { editorLsp } from "./lsp/facade.ts";
import { ExplorerActionsController } from "./explorer_actions.ts";
import { FileTree } from "./file_tree.ts";
import { WorkspaceFSClient } from "./fs_client.ts";
import { classifyExternalChange } from "./fs_watch_model.ts";
import {
  bindImmediatePress,
  btn,
  clearNode,
  el,
  formatError,
  isIMEComposing,
  setTextIfChanged,
} from "./dom.ts";
import {
  combineQueued,
  composerHeightPx,
  escapeAtSymbols,
  formatDeadline,
  FORCE_STOP_DELAY_MS,
  hasFileEdits,
  historyCursorOffset,
  notificationAuthToast,
  queuedPreview,
  shouldNavigateHistoryDown,
  shouldNavigateHistoryUp,
  type QueuedPrompt,
} from "./composer.ts";
import { buildInteractionCardDom } from "./interaction_card.ts";
import { chooseAction, confirmAction, promptInput, type ChoiceButton } from "./confirm.ts";
import {
  confirmForkFromTurnModal,
  confirmRewindToTurnModal,
} from "./prompt_actions_modal.ts";
import {
  JUMP_TO_BOTTOM_THRESHOLD_PX,
  canRewindTurn,
  computeVisibleDotWindow,
  deriveSessionTurns,
  nextAutoFollowFromScroll,
  resolveActiveTurnFromScroll,
  type MeasuredTurnOffset,
  type TurnNavItem,
} from "./turn_nav.ts";
import {
  brailleSpinnerFrame,
  clampFontSizePx,
  configuredModelEffort,
  DEFAULT_CODE_FONT_SIZE_PX,
  DEFAULT_FONT_SIZE_PX,
  defaultModelEffortLabel,
  effectiveModelEffortLabel,
  filterProjectSessions,
  formatEffortLabel,
  formatEffortMenuOption,
  formatHostStateBadge,
  formatLoadedContextSummary,
  formatMetricsSummary,
  formatProjectLabel,
  formatProviderModelLabel,
  formatSessionSubtitleParts,
  groupPromptPresets,
  looksLikeUnifiedDiff,
  modelEffortOptions,
  pickStartupLiveSession,
  planReconnectRecovery,
  projectWorkspaceKey,
  sortActiveModels,
  sortSessionsNewestFirst,
  spinnerColorHex,
  stepFontSizes,
} from "./format.ts";
import { InputHistory } from "./history.ts";
import { createCopyButton, patchMarkdownInto, renderUnifiedDiff } from "./markdown.ts";
import {
  filterPlanExecModels,
  pendingPlanItem,
  planCardState,
  resolvePlanExecSelection,
  shouldShortcutProceed,
  type PlanCardStatus,
  type PlanExecModelChoice,
  type ResolvedPlanExecModel,
} from "./plan_card.ts";
import { toPayload, type DraftComment } from "./plan_comments.ts";
import { PlanViewerTab } from "./plan_viewer.ts";
import {
  DEFAULT_SIDE_QUESTION_TITLE,
  deriveSideQuestionTitle,
  extractLatestSideQuestionAnswer,
  formatQuotedSelectionForBtw,
} from "./side_question_model.ts";
import { SideQuestionTab } from "./side_question_tab.ts";
import { QuickOpenController } from "./quick_open.ts";
import { openRunAsUserModal } from "./dialogs_remote.ts";
import {
  MAX_COMPOSER_DRAFT_QUEUE_ITEMS,
  buildComposerDraftRecord,
  canPersistSessionComposerDraft,
  clampPopoverSubmenuTop,
  classifyRunSlashInput,
  composerDraftKey,
  computeAttachmentsSignature,
  computeQueuedSignature,
  createDocIconSvg,
  defaultPopoverScopeForWorkspace,
  filterActiveModels,
  goalBadgeChoices,
  goalBadgeModalBody,
  goalBadgeTooltip,
  grillBadgeChoices,
  parseLeavingTeamLeadModeOp,
  resolveCancelButtonDisplay,
  resolveLeasedComposerState,
  resolveQueueDrain,
  resolveWorkspaceLinkTarget,
  shouldRestoreQueueOnTurnDone,
  teamPauseModalChoices,
  hostCollapseKey,
  isCanonicalMode,
  createGearIconSvg,
  createOrchestratorIconSvg,
  isEffectivePopoverModel,
  isLiveAssistant,
  isLiveShell,
  isLiveSubagent,
  isMidTurnModeInvoke,
  isModalSafeShortcutAction,
  isUnknownSessionError,
  matchesOrchestratorFilter,
  matchesPendingProvider,
  mergeEffectivePendingInteractions,
  normalizeCanonicalMode,
  normalizeProviderDisplayId,
  parseSudoSlashOp,
  planStatusLabel,
  promptResetLabelForScope,
  reconcileKeyedCards,
  recordDeferredParentBtwTab,
  resolveDisplayedFooterState,
  resolveEffectiveModelPopoverSelection,
  resolveEffectivePromptPopoverId,
  type CanonicalMode,
  type DisplayedFooterState,
  type EffectiveModelPopoverSelection,
  type SudoSlashAction,
} from "./workspace_helpers.ts";
export {
  buildComposerDraftRecord,
  canPersistSessionComposerDraft,
  clampPopoverSubmenuTop,
  classifyRunSlashInput,
  composerDraftKey,
  computeAttachmentsSignature,
  computeQueuedSignature,
  defaultPopoverScopeForWorkspace,
  filterActiveModels,
  goalBadgeChoices,
  goalBadgeModalBody,
  goalBadgeTooltip,
  grillBadgeChoices,
  parseLeavingTeamLeadModeOp,
  resolveCancelButtonDisplay,
  shouldRestoreQueueOnTurnDone,
  teamPauseModalChoices,
  isCanonicalMode,
  isEffectivePopoverModel,
  isMidTurnModeInvoke,
  isModalSafeShortcutAction,
  matchesOrchestratorFilter,
  matchesPendingProvider,
  mergeEffectivePendingInteractions,
  normalizeCanonicalMode,
  normalizeProviderDisplayId,
  parseSudoSlashOp,
  promptResetLabelForScope,
  reconcileKeyedCards,
  recordDeferredParentBtwTab,
  resolveDisplayedFooterState,
  resolveEffectiveModelPopoverSelection,
  resolveEffectivePromptPopoverId,
  type CanonicalMode,
  type DisplayedFooterState,
  type EffectiveModelPopoverSelection,
  type SudoSlashAction,
};
import { openRowMenu, type RowMenuItem, type RowMenuPosition } from "./rowmenu.ts";
import {
  extractPermissionDeniedInfo,
  isValidPosixUsername,
  parseSkewError,
  skewPrompt,
} from "./remote_status.ts";
import { rpc } from "./rpc.ts";
import {
  addComposerChip,
  buildChipSubmission,
  decodeComposerDraftText,
  extractLeadingSlashChain,
  extractSlashTrigger,
  popupItemToChip,
  rankSlashPopupItems,
  reconcileSlashPopupSelection,
  removeComposerChip,
  shouldFallThroughToArgCompletion,
  slashSkillCatalogEqual,
  spliceSlashTrigger,
  splitChipSlots,
  type ComposerSlashChip,
  type SlashPopupItem,
  type SlashTrigger,
} from "./slash_chips_model.ts";
import {
  appendDescSnippet,
  appendHighlightedText,
  createSlashIconSvg,
} from "./slash_icons.ts";
import {
  matchSlashOp,
  normalizeOpPath,
  opAllowedMidTurn,
  opReplacesTranscript,
  serverDialogTarget,
  tuiOnlyOpNotice,
} from "./slashops.ts";
import { ptyBytesForKey } from "./ptykeys.ts";
import {
  clientIsMac,
  cycleModelTarget,
  nextMode,
  primaryShortcutLabel,
  ShortcutDeduper,
  type ShortcutSource,
  shortcutAction,
} from "./shortcuts.ts";
import { TranscriptReconciler, type TranscriptEntry } from "./transcript.ts";
import {
  abandonTurn,
  activateTurn,
  appendOptimisticUserItem,
  applyDaemonEvent,
  applySnapshotToSession,
  applyStatusSnapshot,
  computeSessionDotState,
  createSessionState,
  effectiveShowThinking,
  HISTORY_LOAD_ALL_MAX,
  HISTORY_MAX_PAGE_LIMIT,
  HISTORY_PAGE_LIMIT,
  isHostReconnectingState,
  prependHistoryPage,
  removeTranscriptItem,
  resolveWorkingIndicator,
  resyncTranscriptLimit,
  type SessionViewState,
  type TranscriptItem,
} from "./state.ts";
import type {
  ActiveModelItem,
  BgProcItem,
  BootstrapResult,
  CompleteItem,
  ComposerDraftRecord,
  ContentBlock,
  DaemonEvent,
  InitializeResult,
  InteractionPayload,
  LaunchFlags,
  ModelsListResult,
  OperationDescriptor,
  PanelUIState,
  PlanRespondParams,
  ProjectRef,
  ProjectSetRunAsResult,
  PromptsListResult,
  SkillInfoItem,
  WorkspacePanelState,
  FSRef,
  FSStatBatchResult,
  HotExitMode,
  RemoteHostItem,
  RemoteSkewData,
  SessionAttachResult,
  SessionHandle,
  SessionSummary,
  StatusSnapshot,
  TeamMemberSummary,
  WindowSpec,
} from "./types.ts";

export type DialogName =
  | "command-palette"
  | "settings"
  | "onboarding"
  | "providers"
  | "model-picker"
  | "models"
  | "modes"
  | "subagents"
  | "mcp"
  | "tools"
  | "prompts"
  | "memory"
  | "hooks"
  | "bgproc"
  | "sessions"
  | "open-project"
  | "new-project"
  | "remote-hosts"
  | "remote-browse";

export interface WorkspaceCallbacks {
  openDialog: (name: DialogName) => void;
}

interface SideQuestionRecord {
  key: string;
  parentSessionId: string;
  sessionId: string;
  title: string;
  branchedDuringTurn: boolean;
  branchedFromPreview: string;
  originItemId: string;
  quotedSnippet: string;
  sessionView: SessionViewState | null;
  running: boolean;
  stopping: boolean;
  startedAtMs: number;
  cancelRequestedAtMs: number;
  sendAbortSeq: number;
  updatedAtMs: number;
  tab: SideQuestionTab | null;
}

/** How long a go to definition waits for the target file tab to load. */
const LSP_OPEN_FILE_TIMEOUT_MS = 5_000;
const PTY_WAITING_TEXT = "(waiting for terminal output...)";
/** settings.json key for the TUI-shared paste @ escaping preference. */
const ESCAPE_AT_ON_PASTE_KEY = "ui.escapeAtOnPaste";
const UI_FONT_SIZE_KEY = "ui.fontSize";
const UI_CODE_FONT_SIZE_KEY = "ui.codeFontSize";
const FILES_EXCLUDE_KEY = "files.exclude";
const FILES_UNDO_STEPS_KEY = "files.undoSteps";
const FILES_HOT_EXIT_KEY = "files.hotExit";
const FILES_AUTO_SAVE_KEY = "files.autoSave";
const FILES_AUTO_SAVE_DELAY_KEY = "files.autoSaveDelay";
const EDITOR_MINIMAP_KEY = "editor.minimap";
const DEFAULT_GLOBAL_DIR_DISPLAY = "~/.sagittarius";
const DEFAULT_PROJECT_DIR_NAME = ".sagittarius";

/** Initial Stop button label before renderCancelButton updates it. */
const CANCEL_LABEL_STOP = "Stop";
/** Mirrors sessionTitleMaxRunes in internal/slash/chat.go (the daemon truncates too). */
const SESSION_TITLE_MAX_CHARS = 80;
/** How often the BG pill re-checks running background processes. */
const BG_POLL_INTERVAL_MS = 5000;
/** Debounce delay before persisting unsent chat composer drafts. */
const COMPOSER_DRAFT_DEBOUNCE_MS = 1000;

/** chooseAction id for the remote binary install/update prompt. */
const SKEW_CHOICE_INSTALL = "install";
const SKEW_CHOICE_ACCEPT = "accept";

/**
 * Raised when the user declines to install or update a remote host's binary.
 * Callers treat it as a deliberate cancel, not a failure worth a toast.
 */
class RemoteSkewCancelled extends Error {
  constructor() {
    super("Remote binary install was cancelled.");
    this.name = "RemoteSkewCancelled";
  }
}

interface ModePillRefs {
  btn: HTMLButtonElement;
  labelSpan: HTMLElement;
  pendingSpan: HTMLElement;
}

export class WorkspaceController {
  private readonly rootEl: HTMLElement;
  private readonly callbacks: WorkspaceCallbacks;

  private initInfo: BootstrapResult["init"] | null = null;
  private selfClientId = "";
  private pendingSettingsSearch = "";
  private userHome = "";
  private projects: ProjectRef[] = [];
  private remoteHosts: RemoteHostItem[] = [];
  private sshAliases: string[] = [];
  private collapsedProjects = new Set<string>();
  /** Folded server groups; see hostCollapseKey for the key scheme. */
  private collapsedHosts = new Set<string>();
  private showArchivedProjects = new Set<string>();
  private sessionSummaries: SessionSummary[] = [];
  private sessions = new Map<string, SessionViewState>();
  private activeSessionId = "";
  private activeRoot = "";
  private activeHostId = "";
  private selectedHostFilter = "";
  private pendingBrowseHostId = "";
  private pendingBrowseTemporary = false;
  private pendingOpenTemporary = false;
  /** Monotonic counter so only the newest attachAndActivate commits focus. */
  private attachGeneration = 0;
  private operations: OperationDescriptor[] = [];
  private sessionSkills: SkillInfoItem[] = [];
  private sessionSkillsEnabled = true;

  private openPopover: "model" | "prompt" | null = null;
  private activePopoverMenuEl: HTMLElement | null = null;
  private activePopoverCleanup: (() => void) | null = null;
  private repositionPopoverSubmenu: (() => void) | null = null;
  private popoverScope: "global" | "project" = "project";
  private popoverScopePinnedForWs = "";
  private modelPopoverScope: "chat" | "project" | "global" = "chat";
  private modelPopoverScopeSessionId = "";
  private promptPopoverScope: "chat" | "project" | "global" = "chat";
  private promptPopoverScopeSessionId = "";
  private modelPopoverFilter = "";
  private popoverModelsData: ModelsListResult | null = null;
  private popoverPromptsData: PromptsListResult | null = null;

  private attachedImages: ContentBlock[] = [];
  private readonly sessionAttachedImages = new Map<string, ContentBlock[]>();
  private activeAttachModal: AttachModalHandle | null = null;
  private completions: CompleteItem[] = [];
  private slashPopupItems: SlashPopupItem[] = [];
  private slashTrigger: SlashTrigger | null = null;
  private completionMode: "at" | "slash" = "at";
  private completionReplaceFrom = 0;
  private completionIndex = 0;
  private completeSeq = 0;
  private composerChips: ComposerSlashChip[] = [];
  private readonly sessionComposerChips = new Map<string, ComposerSlashChip[]>();
  private expandedProjectLists = new Set<string>();
  private readonly workspaceBranchCache = new Map<string, { isRepo: boolean; branch: string }>();
  private readonly workspaceBranchProbing = new Set<string>();
  private windowSpec: WindowSpec = { name: "main", kind: "all" };
  private lastWindowTitle = "";
  private listsChangedTimer: number | null = null;
  private readonly sessionInputHistory = new Map<string, InputHistory>();
  private readonly fallbackInputHistory = new InputHistory();
  private submittingComposer = false;
  private spinnerTimer: number | null = null;
  /** Polls bgproc/list while the BG pill shows; see syncBgPollTimer. */
  private bgPollTimer: number | null = null;
  /** Collapses the menu accelerator + keydown double fire into one run. */
  private readonly shortcutDeduper = new ShortcutDeduper();
  /** Labels and modifier routing follow the GUI's OS, not the daemon host's. */
  private readonly isMac = clientIsMac(navigator.userAgent);
  /** Tool call IDs whose PTY input forwards every key instead of lines. */
  private readonly ptyRawMode = new Set<string>();
  /** User-toggled <details> open state keyed by `${sessionId}:${kind}:${itemId}` so live rebuilds keep it. */
  private readonly detailsOpenState = new Map<string, boolean>();
  private announcedTitles = new Map<string, string>();
  /** Mirrors ui.escapeAtOnPaste so GUI paste matches the TUI. */
  private escapeAtOnPaste = false;
  private globalDirDisplay = DEFAULT_GLOBAL_DIR_DISPLAY;
  private projectDirName = DEFAULT_PROJECT_DIR_NAME;
  private uiFontSize = DEFAULT_FONT_SIZE_PX;
  private codeFontSize = DEFAULT_CODE_FONT_SIZE_PX;

  private renderQueued = false;
  private notificationWarningShown = false;
  /**
   * Set when a session is activated so the next render lands on the newest
   * message regardless of where the previous chat was scrolled; it also keeps
   * the scroll-to-top loader from firing on the stale offset.
   */
  private forceScrollBottom = false;
  /** Explicit auto-follow-bottom latch; disengaged immediately on upward user scroll. */
  private autoFollowBottom = true;
  private lastTranscriptScrollTop = 0;
  private programmaticScrollPending = false;
  private lastActiveTurnIdx = -1;
  private transcript!: TranscriptReconciler<HTMLElement>;

  // Persistent layout nodes so focus and scroll position are preserved across updates.
  private sidebarHostEl!: HTMLElement;
  private sidebarListEl!: HTMLElement;
  private topbarEl!: HTMLElement;
  private transcriptStageEl!: HTMLElement;
  private stickyPromptBarEl!: HTMLElement;
  private stickyPromptShowPillEl!: HTMLButtonElement;
  private turnRailEl!: HTMLElement;
  private turnRailTooltipEl!: HTMLElement;
  private jumpBottomBtnEl!: HTMLButtonElement;
  private transcriptEl!: HTMLElement;
  private stickyPromptHidden = false;
  private stickyPromptExpanded = false;
  private cachedNavTurns: TurnNavItem[] = [];
  private lastTurnRailSig = "";
  private lastStickyPromptSig = "";
  private navScrollRafId: number | null = null;
  private loadingEl!: HTMLElement;
  private loadingLabelEl!: HTMLElement;
  /** Active session/provision loading tasks; the top entry drives the overlay. */
  private loadingStack: Array<{ id: number; label: string; startedAtMs: number }> = [];
  private nextLoadingId = 0;
  private loadingTimer: number | null = null;
  private transcriptItemsEl!: HTMLElement;
  private workingEl!: HTMLElement;
  private workingGlyphEl!: HTMLElement;
  private workingTextEl!: HTMLElement;
  private interactionsEl!: HTMLElement;
  private readonly interactionCardNodes = new Map<string, HTMLElement>();
  private interactionCardSessionId = "";
  private lastSidebarHostSig: string | null = null;
  private lastSidebarSig: string | null = null;
  private lastTopbarSig: string | null = null;
  private lastQueuedSig: string | null = null;
  private lastPostureSig: string | null = null;
  private lastTeamBarSig: string | null = null;
  private lastAttachmentsSig: string | null = null;
  private postureStripEl!: HTMLElement;
  private teamBarEl!: HTMLElement;
  private attachmentsEl!: HTMLElement;
  private queuedEl!: HTMLElement;
  private completionsEl!: HTMLElement;
  private composerBoxEl!: HTMLElement;
  private composerChipsEl!: HTMLElement;
  private composerInput!: HTMLTextAreaElement;
  private sendBtn!: HTMLButtonElement;
  private cancelBtn!: HTMLButtonElement;
  private attachBtn!: HTMLButtonElement;
  private statusFooterEl!: HTMLElement;
  private readonly modePillRefs = new Map<CanonicalMode, ModePillRefs>();
  private modelAnchorEl!: HTMLElement;
  private modelTriggerBtn!: HTMLButtonElement;
  private modelOrchSpan!: HTMLElement;
  private modelNameSpan!: HTMLElement;
  private modelEffortSpan!: HTMLElement;
  private modelPendingSpan!: HTMLElement;
  private promptAnchorEl!: HTMLElement;
  private promptTriggerBtn!: HTMLButtonElement;
  private promptLabelSpan!: HTMLElement;
  private promptVariantSpan!: HTMLElement;
  private promptPendingSpan!: HTMLElement;
  private yoloBtn!: HTMLButtonElement;
  private thinkingBtn!: HTMLButtonElement;
  private metricsEl!: HTMLElement;
  private toastBannerEl!: HTMLElement;
  private rightPanel!: RightPanel;
  private changesTab!: ChangesTab;
  private terminalTab!: TerminalTab;
  private terminalActivityTimer: number | null = null;
  private watchGitRefreshTimer: number | null = null;
  private watchBranchRefreshTimer: number | null = null;
  private editorGutterTimer: number | null = null;
  private editorGutterSeq = 0;
  private fsClient!: WorkspaceFSClient;
  private fileTree!: FileTree;
  private explorerActions!: ExplorerActionsController;
  private quickOpen!: QuickOpenController;
  private dirMtimes = new Map<string, number>();
  private panelWorkspaces = new Map<string, WorkspacePanelState>();
  /** Per-workspace shared FileDocument models keyed by relPath. */
  private workspaceFileDocs = new Map<string, Map<string, FileDocument>>();
  /** Per-workspace live FileEditorTab instances so switching projects preserves unsaved buffers. */
  private workspaceFileEditors = new Map<string, Map<string, FileEditorTab>>();
  private readonly workspaceRefs = new Map<string, FSRef>();
  private readonly hotExitRestoredWorkspaces = new Set<string>();
  private readonly lastActiveFileTabByWs = new Map<string, string>();
  private hotExitMode: HotExitMode = "onExit";
  private editorMinimapMode: MinimapMode = "auto";
  private readonly hotExitScheduler: HotExitScheduler;
  private readonly autoSave: AutoSaveController;
  private syncedWorkspaceKey = "";
  private fileTreeLoadedWsKey = "";
  private uiStateSaveTimer: ReturnType<typeof setTimeout> | null = null;
  /** Per-session open plan viewer tabs so switching sessions restores the right pane. */
  private sessionDocTabs = new Map<string, { tabs: PlanViewerTab[]; activeId: string | null }>();
  /** Monotonic per-session generation counter used to abort in-flight pre-turn sends (`Sending…` / `Reconnecting…`). */
  private readonly pendingSendAbortSeq = new Map<string, number>();
  /** Monotonic per-session token identifying the current owner of `cur.pendingOpLabel`. */
  private readonly pendingOpSeq = new Map<string, number>();
  /** Active pre-turn prompt RPC metadata so clicking `Stop` rolls back immediately without waiting for network timeout. */
  private readonly inFlightPreTurnPrompt = new Map<
    string,
    {
      abortGen: number;
      userItemId: string;
      prompt: QueuedPrompt;
      rawComposer: string | null;
      optimisticReconnect: boolean;
      resolveAbort: () => void;
    }
  >();
  /** Isolated Side Question (/btw) threads keyed by child sessionId or "draft:<n>". */
  private sideQuestions = new Map<string, SideQuestionRecord>();
  /** Open btw:* tab keys per parent conversation so switching chats swaps them cleanly. */
  private parentBtwTabState = new Map<string, { openKeys: string[]; activeKey: string | null }>();
  private nextSideQuestionDraftSeq = 0;
  /** Floating "Ask /btw" pill mounted on document.body for transcript text selections. */
  private btwSelectionPillEl: HTMLButtonElement | null = null;
  private btwSelectionRafId: number | null = null;
  private btwSelectionPending: {
    selectedText: string;
    originItemId: string;
    originSnippet: string;
  } | null = null;
  /** Tracks whether composer input currently starts with /btw to keep Send vs Queue accurate. */
  private lastComposerStartsWithBtw = false;
  /** Draft inline comments keyed by `${sessionId}::${path}`. */
  private planDrafts = new Map<string, DraftComment[]>();
  /** Sessions with an in-flight plan/respond RPC, blocking double-submit before turnId arrives. */
  private planRespondInFlight = new Set<string>();
  /** Cached models/list responses per session for Plan Card & PlanViewer execution pickers. */
  private readonly sessionModelsList = new Map<string, ModelsListResult>();
  /** Per-session explicit model choice for executing the next pending plan (null = agent default). */
  private readonly selectedPlanExecModel = new Map<string, PlanExecModelChoice | null>();
  /** Active floating Plan Execution Model selector cleanup handle, if open. */
  private planExecMenuCleanup: (() => void) | null = null;
  private planExecMenuAnchor: HTMLElement | null = null;
  /** Per-session unsent composer text kept across session switches in this window. */
  private readonly sessionComposerText = new Map<string, string>();
  /** Sessions whose persisted composer draft has already been checked in this window. */
  private readonly composerDraftRestoredSessions = new Set<string>();
  /** Sessions with a known persisted composer draft on disk (or save in flight). */
  private readonly composerDraftOnDisk = new Set<string>();
  /** Active 1s debounce timers for composer draft persistence, keyed by sessionId. */
  private readonly composerDraftTimers = new Map<string, ReturnType<typeof setTimeout>>();
  /** In-flight composerDraftSave promises keyed by sessionId so quit flush can await them. */
  private readonly composerDraftInFlight = new Map<string, Promise<void>>();
  /**
   * Active session + composer draft captured when `project/setRunAs` closes a
   * workspace's live sessions (`session_closed` with `text === "run_as_changed"`),
   * so both the initiating window and secondary / pinned chat windows resume
   * the same conversation without blanking out or losing unsent input.
   */
  private pendingRunAsResume: {
    wsKey: string;
    root: string;
    hostId: string;
    sessionRef: string;
    draftText: string;
    draftChips: ComposerSlashChip[];
    draftImages: ContentBlock[];
    fallbackTimer: ReturnType<typeof setTimeout> | null;
  } | null = null;
  /** Workspace keys whose `project/setRunAs` RPC was initiated directly by `/sudo` in this window. */
  private readonly runAsLocalUpdateKeys = new Set<string>();
  /** In-flight post-runAs reconnect promises keyed by workspace key to avoid double resumes. */
  private readonly activeRunAsResumePromise = new Map<string, Promise<void>>();

  constructor(rootEl: HTMLElement, callbacks: WorkspaceCallbacks) {
    this.rootEl = rootEl;
    this.callbacks = callbacks;
    this.rootEl.addEventListener("click", (ev) => {
      const target = ev.target;
      if (!(target instanceof Element)) return;
      const anchor = target.closest("a.sag-workspace-file-link");
      if (!(anchor instanceof HTMLAnchorElement)) return;
      ev.preventDefault();
      const rawKind = anchor.getAttribute("data-sag-link-kind");
      const rawPath = anchor.getAttribute("data-sag-file-path") ?? "";
      const rawLine = anchor.getAttribute("data-sag-file-line");
      const parsedLine = rawLine ? Number.parseInt(rawLine, 10) : Number.NaN;
      const line = Number.isSafeInteger(parsedLine) && parsedLine > 0 ? parsedLine : undefined;
      if (rawKind === "rel" || rawKind === "abs") {
        void this.openMarkdownWorkspaceLink(rawKind, rawPath, line);
      }
    });
    this.hotExitScheduler = new HotExitScheduler({
      saveRecord: (rec) => rpc.hotExitSave(rec),
      deleteRecord: (wsKey, relPath) => rpc.hotExitDelete(wsKey, relPath),
      renameRecord: (wsKey, fromRel, toRel) => rpc.hotExitRename(wsKey, fromRel, toRel),
      onStatusNote: (wsKey, relPath, note) => {
        const doc = this.workspaceFileDocs.get(wsKey)?.get(relPath);
        doc?.setStatusNotice(note, Boolean(note));
      },
    });
    this.autoSave = new AutoSaveController({
      isWorkspaceAgentBusy: (wsKey) => {
        for (const sess of this.sessions.values()) {
          if (!sess.activeTurnId || !sess.handle.root) continue;
          if (projectWorkspaceKey(sess.handle.hostId ?? "", sess.handle.root) === wsKey) {
            return true;
          }
        }
        return false;
      },
      getBufferState: (wsKey, relPath) => {
        const doc = this.workspaceFileDocs.get(wsKey)?.get(relPath);
        if (!doc || doc.isUntitled()) return null;
        return {
          dirty: doc.isDirtyBuffer(),
          conflict: doc.hasDiskConflict(),
          readOnly: doc.isReadOnlyBuffer(),
          truncated: doc.isTruncatedBuffer(),
          binary: doc.isBinaryBuffer(),
          restoredUnconfirmed: doc.isRestoredUnconfirmed(),
          hostConnected: this.isWorkspaceHostConnected(wsKey),
          agentWroteThisTurn: this.autoSave.isAgentWritingPath(wsKey, relPath),
        };
      },
      saveBuffer: async (wsKey, relPath) => {
        const doc = this.workspaceFileDocs.get(wsKey)?.get(relPath);
        if (!doc || doc.isUntitled()) return false;
        return doc.save(false, { quiet: true });
      },
    });
    this.rootEl.setAttribute("data-os", this.detectClientOS());
    this.mountSkeleton();
    this.transcript = new TranscriptReconciler<HTMLElement>(
      this.transcriptItemsEl,
      () => clearNode(this.transcriptItemsEl),
    );
    this.bindGlobalShortcuts();
    window.addEventListener("blur", () => {
      this.triggerWindowBlurAutoSave();
    });
    document.addEventListener("visibilitychange", () => {
      if (document.hidden) {
        this.triggerWindowBlurAutoSave();
      }
    });
    window.addEventListener("beforeunload", () => {
      this.flushUIStateNow();
      if (this.hotExitMode === "onExit") {
        void this.flushAllComposerDrafts();
      }
    });
  }

  private detectClientOS(): "mac" | "windows" | "linux" {
    if (this.isMac) return "mac";
    const ua = typeof navigator !== "undefined" ? navigator.userAgent : "";
    return /win/i.test(ua) ? "windows" : "linux";
  }

  public getActiveSession(): SessionViewState | undefined {
    return this.sessions.get(this.activeSessionId);
  }

  public getActiveRoot(): string {
    const cur = this.getActiveSession();
    if (cur) return cur.handle.root;
    if (this.activeRoot) return this.activeRoot;
    return this.projects[0]?.root ?? "";
  }

  public getActiveHostId(): string {
    const cur = this.getActiveSession();
    if (cur) return cur.handle.hostId ?? "";
    if (this.activeRoot) return this.activeHostId;
    return this.projects[0]?.hostId ?? "";
  }

  /**
   * Returns the workspace target for Settings dialogs. General Chat
   * (`~/.sagittarius/general`) and empty-window states have no project scope
   * and must never fall back to `projects[0]`.
   */
  public getSettingsTargetWorkspace(): { root: string; hostId: string } {
    const cur = this.getActiveSession();
    if (cur) {
      if (cur.handle.general) {
        return { root: "", hostId: "" };
      }
      return { root: cur.handle.root, hostId: cur.handle.hostId ?? "" };
    }
    if (this.activeRoot) {
      return { root: this.activeRoot, hostId: this.activeHostId };
    }
    return { root: "", hostId: "" };
  }

  public getRemoteHosts(): RemoteHostItem[] {
    return this.remoteHosts;
  }

  public getSSHAliases(): string[] {
    return this.sshAliases;
  }

  public setRemoteHosts(hosts: RemoteHostItem[], aliases?: string[]): void {
    this.remoteHosts = hosts;
    if (aliases !== undefined) {
      this.sshAliases = aliases;
    }
    this.renderSidebar();
  }

  public getPendingBrowseHostId(): string {
    return this.pendingBrowseHostId || this.getSelectedRemoteHostId();
  }

  public getSelectedRemoteHostId(): string {
    if (this.selectedHostFilter === "local") {
      return "";
    }
    if (this.selectedHostFilter) {
      return this.selectedHostFilter;
    }
    return this.getActiveHostId();
  }

  public openRemoteHostsDialog(): void {
    this.callbacks.openDialog("remote-hosts");
  }

  public openRemoteBrowseDialog(hostId = "", opts?: { temporary?: boolean }): void {
    this.pendingBrowseHostId = hostId;
    this.pendingBrowseTemporary = Boolean(opts?.temporary);
    this.callbacks.openDialog("remote-browse");
  }

  public consumePendingBrowseTemporary(): boolean {
    const tmp = this.pendingBrowseTemporary;
    this.pendingBrowseTemporary = false;
    return tmp;
  }

  public consumePendingOpenTemporary(): boolean {
    const tmp = this.pendingOpenTemporary;
    this.pendingOpenTemporary = false;
    return tmp;
  }

  public consumePendingSettingsSearch(): string {
    const q = this.pendingSettingsSearch;
    this.pendingSettingsSearch = "";
    return q;
  }

  private syncBridgedSessionFlag(bridgedSessionId: string): void {
    for (const [sid, st] of this.sessions) {
      const isTarget = Boolean(bridgedSessionId && sid === bridgedSessionId);
      st.handle.status.googleChatBridged = isTarget;
      if (isTarget) {
        st.handle.googleChatBridged = true;
      } else {
        delete st.handle.googleChatBridged;
      }
    }
    for (const summary of this.sessionSummaries) {
      if (bridgedSessionId && summary.sessionId === bridgedSessionId) {
        summary.googleChatBridged = true;
      } else {
        delete summary.googleChatBridged;
      }
    }
  }

  public async toggleGoogleChatBridge(): Promise<void> {
    const cur = this.getActiveSession();
    if (!cur) {
      this.showToast("Open a chat session first.", false);
      return;
    }
    const sid = cur.handle.sessionId;
    const gchatBridged = Boolean(cur.handle.status.googleChatBridged);
    const gchatConfigured = Boolean(cur.handle.status.googleChatConfigured);

    if (!gchatBridged && !gchatConfigured) {
      let missingNote = "";
      try {
        const st = await rpc.googleChatStatus();
        if (st.configured) {
          cur.handle.status.googleChatConfigured = true;
        } else if (st.missingFields && st.missingFields.length > 0) {
          missingNote = ` (missing: ${st.missingFields.join(", ")})`;
        }
      } catch {
        // Fall through to opening General Settings filtered to Google Chat.
      }
      if (!cur.handle.status.googleChatConfigured) {
        this.showToast(
          `Configure Google Chat in Settings → General → Google Chat (Global)${missingNote}.`,
          false,
        );
        this.pendingSettingsSearch = "Google Chat";
        this.callbacks.openDialog("settings");
        return;
      }
    }

    try {
      const res = await rpc.googleChatSet({ sessionId: sid, enabled: !gchatBridged });
      const activeTarget = res.bridgedSessionId ?? "";
      this.syncBridgedSessionFlag(activeTarget);
      const targetState = this.sessions.get(sid);
      if (targetState) {
        targetState.handle.status.googleChatConfigured = res.configured;
        targetState.handle.status.googleChatState = res.state;
        if (res.lastError) {
          targetState.handle.status.googleChatError = res.lastError;
        } else {
          delete targetState.handle.status.googleChatError;
        }
      }
      this.renderSidebar();
      this.scheduleRender();
      if (!gchatBridged) {
        this.showToast(`Connected to Google Chat (${res.spaceId || "DM"}).`, false);
      } else {
        this.showToast("Disconnected from Google Chat.", false);
      }
    } catch (e) {
      this.showToast(`Google Chat failed: ${formatError(e)}`, true);
    }
  }

  public getOperations(): OperationDescriptor[] {
    return this.operations;
  }

  /**
   * Puts text in the composer with the caret at the end. The command palette
   * uses it for ops that need arguments, so the user types them in place
   * instead of the op running with empty args.
   */
  public prefillComposer(text: string): void {
    this.composerInput.value = text;
    this.composerInput.focus();
    const end = text.length;
    this.composerInput.setSelectionRange(end, end);
    this.composerInput.dispatchEvent(new Event("input"));
  }

  public getProjects(): ProjectRef[] {
    return this.projects;
  }

  public getSessionSummaries(): SessionSummary[] {
    return this.sessionSummaries;
  }

  public getCredentialBackend(): string {
    return this.initInfo?.credentialBackend ?? "";
  }

  /** Returns the display label for the active global directory (e.g. "~/.sagittarius" or "~/.agent"). */
  public getGlobalDirDisplay(): string {
    return this.globalDirDisplay;
  }

  /** Returns the active workspace's project directory name (e.g. ".sagittarius" or ".agent"). */
  public getProjectDirName(): string {
    return this.projectDirName;
  }

  private resolveWorkspaceRunAsUser(
    root: string,
    hostId: string,
    cur?: SessionViewState | null,
  ): string {
    const matchesCur = Boolean(
      cur &&
        cur.handle.root === root &&
        (cur.handle.hostId ?? cur.handle.status.hostId ?? "") === hostId,
    );
    const projRef = this.projects.find((p) => p.root === root && (p.hostId ?? "") === hostId);
    return (
      (matchesCur ? cur?.handle.status.runAsUser || cur?.handle.runAsUser : "") ||
      projRef?.runAsUser ||
      ""
    );
  }

  private captureActiveRunAsResume(
    root: string,
    hostId: string,
  ): {
    sessionRef: string;
    draftText: string;
    draftChips: ComposerSlashChip[];
    draftImages: ContentBlock[];
  } | null {
    const cur = this.getActiveSession();
    if (!cur) return null;
    const curHostId = cur.handle.hostId ?? cur.handle.status.hostId ?? "";
    if (cur.handle.root !== root || curHostId !== hostId) return null;
    const isTemp = this.isTemporarySession(cur.handle.sessionId);
    const summary = this.sessionSummaries.find((s) => s.sessionId === cur.handle.sessionId);
    const sessionRef = isTemp ? "" : summary?.recordId || cur.handle.sessionId;
    return {
      sessionRef,
      draftText: this.composerInput.value,
      draftChips: [...this.composerChips],
      draftImages: [...this.attachedImages],
    };
  }

  private clearPendingRunAsResume(): void {
    if (this.pendingRunAsResume?.fallbackTimer !== null && this.pendingRunAsResume?.fallbackTimer !== undefined) {
      clearTimeout(this.pendingRunAsResume.fallbackTimer);
    }
    this.pendingRunAsResume = null;
  }

  private restoreSavedComposerDraft(draft: {
    draftText: string;
    draftChips: ComposerSlashChip[];
    draftImages: ContentBlock[];
  }): void {
    if (
      draft.draftText === "" &&
      draft.draftChips.length === 0 &&
      draft.draftImages.length === 0
    ) {
      return;
    }
    if (draft.draftChips.length > 0 && this.composerChips.length === 0) {
      this.composerChips = [...draft.draftChips];
      if (this.activeSessionId) {
        this.sessionComposerChips.set(this.activeSessionId, [...this.composerChips]);
      }
      this.renderComposerChips();
    }
    if (draft.draftText !== "" || draft.draftImages.length > 0) {
      this.restoreToComposer(draft.draftText, draft.draftImages);
    } else {
      this.noteActiveComposerChanged();
      this.renderComposerControls();
    }
  }

  private async runRunAsReconnect(
    wsKey: string,
    root: string,
    hostId: string,
    saved: {
      sessionRef: string;
      draftText: string;
      draftChips: ComposerSlashChip[];
      draftImages: ContentBlock[];
    } | null,
  ): Promise<void> {
    const existing = this.activeRunAsResumePromise.get(wsKey);
    if (existing) {
      await existing;
      return;
    }
    const task = (async () => {
      this.lastTopbarSig = "";
      await this.refreshLists();
      let resumed = false;
      if (saved?.sessionRef) {
        resumed = await this.resumeAndActivate(root, saved.sessionRef, hostId, {
          allowChatRebind: true,
          silentNotFound: true,
        });
      }
      if (!resumed && this.windowSpec.kind !== "chat") {
        await this.openAndSelectProject(root, hostId);
      }
      if (saved) {
        this.restoreSavedComposerDraft(saved);
      }
      void this.fileTree.refreshAllExpanded();
    })().finally(() => {
      if (this.activeRunAsResumePromise.get(wsKey) === task) {
        this.activeRunAsResumePromise.delete(wsKey);
      }
    });
    this.activeRunAsResumePromise.set(wsKey, task);
    await task;
  }

  private async flushPendingRunAsResume(): Promise<void> {
    const pending = this.pendingRunAsResume;
    if (!pending) return;
    this.clearPendingRunAsResume();
    await this.runRunAsReconnect(pending.wsKey, pending.root, pending.hostId, pending);
  }

  private async finishRunAsUpdate(
    res: ProjectSetRunAsResult,
    opts: {
      root: string;
      hostId: string;
      reopenOnSuccess?: boolean;
      savedResume: {
        sessionRef: string;
        draftText: string;
        draftChips: ComposerSlashChip[];
        draftImages: ContentBlock[];
      } | null;
      onUpdated?: () => void;
    },
  ): Promise<void> {
    const { root, hostId } = opts;
    const wsKey = projectWorkspaceKey(hostId, root);
    this.lastTopbarSig = "";
    this.showToast(
      res.user
        ? `Workspace now runs as sudo -u ${res.user}.`
        : "Disabled sudo -u elevation for workspace.",
      false,
    );

    const inflight = this.activeRunAsResumePromise.get(wsKey);
    if (inflight) {
      await inflight;
    } else if (this.pendingRunAsResume?.wsKey === wsKey) {
      const pending = this.pendingRunAsResume;
      this.clearPendingRunAsResume();
      const effectiveSaved = pending.sessionRef ? pending : (opts.savedResume ?? pending);
      await this.runRunAsReconnect(wsKey, root, hostId, effectiveSaved);
    } else {
      const shouldReopen =
        opts.reopenOnSuccess === true ||
        (opts.reopenOnSuccess !== false &&
          root === this.getActiveRoot() &&
          hostId === this.getActiveHostId());
      if (shouldReopen) {
        await this.runRunAsReconnect(wsKey, root, hostId, opts.savedResume);
      } else {
        await this.refreshLists();
        this.scheduleRender();
      }
    }
    opts.onUpdated?.();
  }

  public openRunAsModal(opts: {
    root: string;
    hostId?: string;
    suggestedUser?: string;
    reopenOnSuccess?: boolean;
    onUpdated?: () => void;
  }): void {
    const root = opts.root.trim();
    if (!root) return;
    const hostId = opts.hostId?.trim() ?? "";
    const cur = this.getActiveSession();
    const currentUser = this.resolveWorkspaceRunAsUser(root, hostId, cur);
    const savedResume = this.captureActiveRunAsResume(root, hostId);
    const hostLabel = hostId
      ? (this.remoteHosts.find((h) => h.id === hostId)?.label || hostId)
      : "";
    openRunAsUserModal({
      root,
      ...(hostId ? { hostId } : {}),
      ...(hostLabel ? { hostLabel } : {}),
      ...(currentUser ? { currentUser } : {}),
      ...(opts.suggestedUser ? { suggestedUser: opts.suggestedUser } : {}),
      onUpdated: async (res) => {
        await this.finishRunAsUpdate(res, {
          root,
          hostId,
          ...(opts.reopenOnSuccess !== undefined ? { reopenOnSuccess: opts.reopenOnSuccess } : {}),
          savedResume,
          ...(opts.onUpdated ? { onUpdated: opts.onUpdated } : {}),
        });
      },
    });
  }

  public showToast(
    msg: string,
    isError = false,
    action?: { label: string; onClick: () => void } | Array<{ label: string; onClick: () => void }>,
  ): void {
    clearNode(this.toastBannerEl);
    if (!msg) {
      this.toastBannerEl.hidden = true;
      return;
    }
    this.toastBannerEl.hidden = false;
    this.toastBannerEl.className = isError
      ? "alert alert-danger py-1 px-3 mb-0 rounded-0 small sag-toast-banner"
      : "alert alert-info py-1 px-3 mb-0 rounded-0 small sag-toast-banner";
    const rightControls: HTMLElement[] = [];
    const actions = action ? (Array.isArray(action) ? action : [action]) : [];
    for (let i = 0; i < actions.length; i += 1) {
      const act = actions[i];
      if (!act) continue;
      const variant = i === 0 ? "btn btn-sm btn-warning py-0" : "btn btn-sm btn-outline-light py-0";
      rightControls.push(
        btn(act.label, variant, () => {
          this.toastBannerEl.hidden = true;
          act.onClick();
        }),
      );
    }
    rightControls.push(
      btn("Dismiss", "btn btn-sm btn-link text-reset py-0", () => {
        this.toastBannerEl.hidden = true;
      }),
    );
    this.toastBannerEl.append(
      el("span", { text: msg }),
      el("div", { className: "d-flex align-items-center gap-2 flex-shrink-0" }, rightControls),
    );
  }

  public showPermissionAwareToast(
    msg: string,
    isError: boolean,
    err?: unknown,
    target?: { root: string; hostId?: string; reopenOnSuccess?: boolean },
  ): void {
    if (!isError) {
      this.showToast(msg, false);
      return;
    }
    const perm = extractPermissionDeniedInfo(err !== undefined ? err : msg);
    const root = perm?.root || target?.root || this.getActiveRoot();
    const hostId = perm?.hostId ?? target?.hostId ?? this.getActiveHostId();
    if (perm && root && !this.isHostWindows(hostId)) {
      this.showToast(msg, true, {
        label: "Run as user (sudo -u)…",
        onClick: () => {
          this.openRunAsModal({
            root,
            hostId,
            ...(perm.suggestedUser ? { suggestedUser: perm.suggestedUser } : {}),
            reopenOnSuccess: target?.reopenOnSuccess ?? true,
          });
        },
      });
      return;
    }
    this.showToast(msg, true);
  }

  public async start(): Promise<void> {
    rpc.onDaemonEvent((ev) => {
      this.handleDaemonEvent(ev);
    });
    rpc.onLaunchHandOff((flags) => {
      void this.handleLaunchHandOff(flags);
    });
    rpc.onMenuAction((action) => {
      void this.handleMenuAction(action);
    });
    rpc.onReconnected((initInfo) => {
      void this.handleDaemonReconnected(initInfo);
    });
    rpc.onConfirmQuit(() => {
      void this.handleConfirmUnsavedQuit("app");
    });
    rpc.onConfirmCloseWindow(() => {
      void this.handleConfirmUnsavedQuit("window");
    });
    rpc.onListsChanged(() => {
      this.scheduleCrossWindowListRefresh();
    });
    rpc.onFilesDropped((ev) => {
      void this.explorerActions.handleNativeFilesDropped(ev);
    });
    rpc.onPromptAttachmentsDropped((ev) => {
      if (ev.error) {
        if (this.activeAttachModal?.isOpen()) {
          this.activeAttachModal.showError(ev.error);
        }
        this.showToast(ev.error, true);
        return;
      }
      if (ev.blocks && ev.blocks.length > 0) {
        this.attachedImages.push(...ev.blocks);
        this.syncActiveAttachedImages();
        this.renderComposerControls();
        if (this.activeAttachModal?.isOpen()) {
          this.activeAttachModal.close();
        }
        this.composerInput.focus();
      }
    });
    rpc.onUploadProgress((ev) => {
      this.explorerActions.handleUploadProgress(ev);
    });
    rpc.onNotificationWarning((reason) => {
      const msg = notificationAuthToast(false, reason || "unavailable");
      if (msg) {
        this.showNotificationWarningOnce(msg);
      }
    });

    try {
      const boot = await rpc.bootstrap();
      const baseClientId = (boot.clientId ?? "").trim() || "desktop";
      const winSuffix =
        typeof crypto !== "undefined" && typeof crypto.randomUUID === "function"
          ? crypto.randomUUID().slice(0, 8)
          : Math.random().toString(36).slice(2, 10);
      this.selfClientId = `${baseClientId}:${winSuffix}`;
      this.windowSpec = boot.window ?? { name: "main", kind: "all" };
      this.rootEl.setAttribute("data-window-mode", shellWindowModeAttr(this.windowSpec));
      this.rightPanel.syncLayout();
      this.initInfo = boot.init;
      this.terminalTab.setSupported(Boolean(this.initInfo?.capabilities?.terminal ?? true));
      this.fsClient.setWatchSupported(Boolean(this.initInfo?.capabilities?.fsWatch));
      this.syncEditorLspSupport();
      this.userHome = boot.userHome ?? "";
      this.collapsedProjects = new Set(boot.uiState?.collapsedProjects ?? []);
      this.collapsedHosts = new Set(boot.uiState?.collapsedHosts ?? []);
      this.showArchivedProjects = new Set(boot.uiState?.showArchivedProjects ?? []);
      this.stickyPromptHidden = Boolean(boot.uiState?.stickyPromptHidden);
      this.hydratePanelUIState(boot.uiState?.panel);
      this.projects = boot.projects ?? [];
      this.sessionSummaries = boot.sessions ?? [];
      this.remoteHosts = boot.remoteHosts ?? [];
      this.sshAliases = boot.sshAliases ?? [];
      this.renderSidebar();

      void this.refreshUIPrefs();

      const skipProjectSession = hasPendingSessionCreationAction(boot.pendingMenuActions);
      await this.openInitialSession(boot.initialLaunch, { skipProjectSession });
      this.syncActiveWorkspacePanel();
      for (const action of boot.pendingMenuActions ?? []) {
        void this.handleMenuAction(action);
      }
      this.checkNotificationPermission();
    } catch (err) {
      this.showToast(`Failed to connect to Sagittarius daemon: ${formatError(err)}`, true);
    }
  }

  private showNotificationWarningOnce(msg: string): void {
    if (this.notificationWarningShown || !msg) {
      return;
    }
    this.notificationWarningShown = true;
    // Do not clobber an active error toast (such as a failed initial session open).
    if (!this.toastBannerEl.hidden && this.toastBannerEl.classList.contains("alert-danger")) {
      return;
    }
    this.showToast(msg, false);
  }

  private checkNotificationPermission(): void {
    void rpc
      .requestNotificationPermission()
      .then((granted) => {
        const msg = notificationAuthToast(granted);
        if (msg) {
          this.showNotificationWarningOnce(msg);
        }
      })
      .catch((err: unknown) => {
        const msg = notificationAuthToast(false, err);
        if (msg) {
          this.showNotificationWarningOnce(msg);
        }
      });
  }

  private scheduleCrossWindowListRefresh(): void {
    if (this.listsChangedTimer !== null) {
      window.clearTimeout(this.listsChangedTimer);
    }
    this.listsChangedTimer = window.setTimeout(() => {
      this.listsChangedTimer = null;
      void this.refreshLists();
    }, 100);
  }

  private async openProjectInNewWindow(
    root: string,
    hostId: string,
    label: string,
    temporary = false,
  ): Promise<void> {
    try {
      await rpc.openWindow({
        kind: "project",
        root,
        ...(hostId ? { hostId } : {}),
        title: `${label} — Sagittarius`,
        ...(temporary ? { action: "new-temp-session" } : {}),
      });
    } catch (err) {
      this.showToast(`Open project window failed: ${formatError(err)}`, true);
    }
  }

  private async openChatInNewWindow(
    root: string,
    hostId: string,
    sessionId: string,
    chatTitle: string,
    projLabel: string,
  ): Promise<void> {
    try {
      await rpc.openWindow({
        kind: "chat",
        root,
        sessionId,
        ...(hostId ? { hostId } : {}),
        title: computeWindowTitle({ name: "", kind: "chat", root, sessionId }, projLabel, chatTitle),
      });
    } catch (err) {
      this.showToast(`Open chat window failed: ${formatError(err)}`, true);
    }
  }

  private async openSummaryInNewWindow(
    root: string,
    hostId: string,
    s: SessionSummary,
    chatTitle: string,
    projLabel: string,
  ): Promise<void> {
    try {
      let sid = s.sessionId;
      if (!s.live) {
        const handle = await this.withRemoteBinaryCheck(() =>
          rpc.sessionResume({
            root,
            ref: s.sessionId,
            ...(hostId ? { hostId } : {}),
          }),
        );
        sid = handle.sessionId;
      }
      await this.openChatInNewWindow(root, hostId, sid, chatTitle, projLabel);
    } catch (err) {
      if (err instanceof RemoteSkewCancelled) return;
      this.showToast(`Open chat window failed: ${formatError(err)}`, true);
    }
  }

  public async refreshLists(): Promise<void> {
    try {
      const [projRes, sessRes, remRes] = await Promise.all([
        rpc.projectList(),
        rpc.sessionList("", ""),
        rpc.remoteList().catch(() => null),
      ]);
      this.projects = projRes.projects ?? [];
      this.sessionSummaries = sessRes.sessions ?? [];
      if (remRes) {
        this.remoteHosts = remRes.hosts ?? [];
        this.sshAliases = remRes.sshAliases ?? [];
      }
      this.renderSidebar();
      this.scheduleRender();
    } catch (err) {
      this.showToast(`Refresh failed: ${formatError(err)}`, true);
    }
  }

  /**
   * Refreshes the active session's status after a settings change (provider,
   * model, system prompt). Only the handle and pending prompts can change, so
   * the transcript is not refetched: loaded history, tool cards, and the
   * scroll position stay put.
   */
  public async refreshActiveSessionSnapshot(): Promise<void> {
    const sid = this.activeSessionId;
    if (!sid) return;
    try {
      const snap = await rpc.sessionSnapshotOpts(sid, 0, true);
      const cur = this.sessions.get(sid);
      if (!cur) return;
      const wasTemp = this.isTemporarySession(sid);
      applyStatusSnapshot(cur, snap);
      this.reconcileTemporaryComposerDraft(sid, wasTemp);
      this.scheduleRender();
    } catch (err) {
      this.showToast(`Session refresh failed: ${formatError(err)}`, true);
    }
  }

  /**
   * Synchronizes the main-screen model selector and active session status
   * immediately after providers, credentials, or curated models change.
   */
  public async notifyProvidersChanged(): Promise<void> {
    this.popoverModelsData = null;
    await this.refreshActiveSessionSnapshot();
    const sid = this.activeSessionId;
    if (sid) {
      void this.refreshSessionCatalog(sid);
      try {
        const data = await rpc.modelsList(sid);
        this.sessionModelsList.set(sid, data);
        if (this.openPopover === "model" && this.activeSessionId === sid) {
          this.popoverModelsData = data;
          const prevScrollTop =
            this.activePopoverMenuEl?.querySelector<HTMLElement>(".sag-popover-scroll")?.scrollTop ??
            0;
          const prevSearch =
            this.activePopoverMenuEl?.querySelector<HTMLInputElement>(".sag-popover-search") ??
            null;
          const hadSearchFocus = prevSearch !== null && document.activeElement === prevSearch;
          const prevSelStart = hadSearchFocus ? prevSearch.selectionStart : null;
          const prevSelEnd = hadSearchFocus ? prevSearch.selectionEnd : null;
          const built = this.buildModelPopoverMenu(sid);
          this.replaceActivePopoverMenu("model", built.menu, built.repositionSubmenu, {
            focusSearch: hadSearchFocus,
            preserveScrollTop: prevScrollTop,
          });
          if (hadSearchFocus && prevSelStart !== null && prevSelEnd !== null) {
            const nextSearch =
              this.activePopoverMenuEl?.querySelector<HTMLInputElement>(".sag-popover-search") ??
              null;
            nextSearch?.setSelectionRange(prevSelStart, prevSelEnd);
          }
        }
      } catch {
        // Ignore transient reload error; user can reopen the popover.
      }
      this.syncActivePlanViewerStatus();
      this.scheduleRender();
    } else {
      this.renderComposerControls();
    }
  }

  public async openAndSelectProject(
    root: string,
    hostId = "",
    opts?: {
      temporary?: boolean;
      preferLatest?: boolean;
      rebindWindowRoot?: boolean;
      skipSession?: boolean;
    },
  ): Promise<void> {
    try {
      const proj = await this.withRemoteBinaryCheck(() => rpc.projectOpen(root, hostId));
      const effHost = proj.hostId ?? hostId;
      // Pinned chat windows never swap away from their bound session: delegate
      // any project open (even for the same root) to the All-Projects window.
      if (this.windowSpec.kind === "chat") {
        await rpc
          .openWindow({
            kind: "all",
            ...(effHost ? { hostId: effHost } : {}),
            root: proj.root,
            ...(opts?.temporary ? { action: "new-temp-session" } : {}),
          })
          .catch((e) => this.showToast(`Open window failed: ${formatError(e)}`, true));
        return;
      }
      if (this.windowSpec.kind === "project" && opts?.rebindWindowRoot) {
        this.windowSpec = rebindScopedWindowSpecRoot(this.windowSpec, proj.root, effHost);
      }
      // Scoped project windows stay pinned to their workspace; route an
      // out-of-scope project open into its own project window instead.
      if (
        this.windowSpec.kind !== "all" &&
        this.windowSpec.root &&
        (proj.root !== this.windowSpec.root || effHost !== (this.windowSpec.hostId ?? ""))
      ) {
        const label = proj.general
          ? "General"
          : formatProjectLabel(proj.root, effHost ? "" : this.userHome);
        await this.openProjectInNewWindow(proj.root, effHost, label, Boolean(opts?.temporary));
        return;
      }
      this.activeRoot = proj.root;
      this.activeHostId = effHost;
      this.syncActiveWorkspacePanel();
      await this.refreshLists();
      if (opts?.skipSession) {
        return;
      }
      if (opts?.temporary) {
        await this.createNewSession(proj.root, effHost, true);
      } else {
        await this.createOrResumeInRoot(proj.root, Boolean(opts?.preferLatest), effHost);
      }
    } catch (err) {
      if (err instanceof RemoteSkewCancelled) return;
      this.showPermissionAwareToast(`Open project failed: ${formatError(err)}`, true, err, {
        root,
        hostId,
        reopenOnSuccess: true,
      });
    }
  }

  public async createNewSession(
    root?: string,
    hostId?: string,
    temporary = false,
  ): Promise<void> {
    if (this.windowSpec.kind === "chat") {
      const delegateRoot = root || this.windowSpec.root || this.getActiveRoot();
      const delegateHost =
        hostId !== undefined
          ? hostId
          : root
            ? ""
            : (this.windowSpec.hostId ?? this.getActiveHostId());
      await rpc
        .openWindow({
          kind: "all",
          ...(delegateHost ? { hostId: delegateHost } : {}),
          ...(delegateRoot ? { root: delegateRoot } : {}),
          action: temporary ? "new-temp-session" : "new-session",
        })
        .catch((e) => this.showToast(`Open window failed: ${formatError(e)}`, true));
      return;
    }
    const targetRoot = root || this.getActiveRoot();
    const targetHostId = hostId !== undefined ? hostId : root ? "" : this.getActiveHostId();
    if (!targetRoot) {
      await this.pickAndOpenProject(temporary ? { temporary: true } : undefined);
      return;
    }
    const done = this.beginLoading(
      temporary ? "Starting temporary chat…" : "Starting new session…",
    );
    let activated = false;
    try {
      const handle = await this.withRemoteBinaryCheck(() =>
        rpc.sessionNew({
          root: targetRoot,
          ...(targetHostId ? { hostId: targetHostId } : {}),
          ...(temporary ? { temporary: true } : {}),
        }),
      );
      await this.attachAndActivate(handle);
      activated = true;
    } catch (err) {
      if (!(err instanceof RemoteSkewCancelled)) {
        this.showPermissionAwareToast(`New session failed: ${formatError(err)}`, true, err, {
          root: targetRoot,
          hostId: targetHostId,
          reopenOnSuccess: true,
        });
      }
    } finally {
      done();
    }
    if (activated) {
      void this.refreshLists();
    }
  }

  /** Starts a workspace-less General chat backed by ~/.sagittarius/general. */
  public async createGeneralSession(temporary = false): Promise<void> {
    if (this.windowSpec.kind !== "all") {
      await rpc
        .openWindow({
          kind: "all",
          action: temporary ? "new-temp-general-session" : "new-general-session",
        })
        .catch((e) => this.showToast(`Open window failed: ${formatError(e)}`, true));
      return;
    }
    const done = this.beginLoading(
      temporary ? "Starting temporary general chat…" : "Starting general chat…",
    );
    let activated = false;
    try {
      const handle = await rpc.sessionNew({
        root: "",
        general: true,
        ...(temporary ? { temporary: true } : {}),
      });
      await this.attachAndActivate(handle);
      activated = true;
    } catch (err) {
      this.showToast(`General chat failed: ${formatError(err)}`, true);
    } finally {
      done();
    }
    if (activated) {
      void this.refreshLists();
    }
  }

  /** Resumes (or re-attaches) a session and makes it active. Resolves true on success. */
  public async resumeAndActivate(
    root: string,
    ref: string,
    hostId = "",
    opts?: { allowChatRebind?: boolean; silentNotFound?: boolean; rebindWindowRoot?: boolean },
  ): Promise<boolean> {
    const matchesChatWorkspace =
      (!this.windowSpec.root || root === this.windowSpec.root) &&
      hostId === (this.windowSpec.hostId ?? "");
    const outOfScopeChat =
      this.windowSpec.kind === "chat" &&
      Boolean(this.windowSpec.sessionId) &&
      ref !== this.windowSpec.sessionId &&
      !(opts?.allowChatRebind && matchesChatWorkspace);
    const outOfScopeProject =
      this.windowSpec.kind === "project" &&
      !opts?.rebindWindowRoot &&
      Boolean(this.windowSpec.root) &&
      (root !== this.windowSpec.root || hostId !== (this.windowSpec.hostId ?? ""));
    if (outOfScopeChat || outOfScopeProject) {
      await rpc
        .openWindow({
          kind: "all",
          ...(hostId ? { hostId } : {}),
          ...(root ? { root } : {}),
          sessionId: ref,
        })
        .catch((e) => this.showToast(`Open window failed: ${formatError(e)}`, true));
      return false;
    }
    const done = this.beginLoading("Loading session…");
    let activated = false;
    try {
      const handle = await this.withRemoteBinaryCheck(() =>
        rpc.sessionResume({
          root,
          ref,
          ...(hostId ? { hostId } : {}),
        }),
      );
      if (opts?.rebindWindowRoot && handle.root) {
        this.windowSpec = rebindScopedWindowSpecRoot(
          this.windowSpec,
          handle.root,
          handle.hostId ?? hostId,
        );
      }
      if (this.windowSpec.kind === "chat" && opts?.allowChatRebind) {
        this.windowSpec = { ...this.windowSpec, sessionId: handle.sessionId };
      }
      await this.attachAndActivate(handle);
      activated = true;
    } catch (err) {
      if (!(err instanceof RemoteSkewCancelled) && !(opts?.silentNotFound && isUnknownSessionError(err))) {
        this.showPermissionAwareToast(`Resume session failed: ${formatError(err)}`, true, err, {
          root,
          hostId,
          reopenOnSuccess: true,
        });
      }
    } finally {
      done();
    }
    if (activated) {
      void this.refreshLists();
    }
    return activated;
  }

  /**
   * Shows the loading overlay until the returned callback runs. Opening a
   * session spins up an engine in the daemon and can take seconds, so the
   * user needs feedback that the click registered. Counted so overlapping
   * opens don't hide it early; the callback is idempotent.
   */
  /**
   * Runs a daemon call that may connect to a remote host. When the daemon
   * reports that the host's Sagittarius binary is missing or does not match
   * this app, asks the user to install, update, or keep it, then retries the
   * call once. Throws RemoteSkewCancelled when the user backs out so callers
   * skip their error toast.
   */
  private async withRemoteBinaryCheck<T>(call: () => Promise<T>): Promise<T> {
    try {
      return await call();
    } catch (err) {
      const skew = parseSkewError(err);
      if (!skew) throw err;
      if (!(await this.resolveRemoteSkew(skew))) throw new RemoteSkewCancelled();
      return await call();
    }
  }

  /** Shows the install/update/skew prompt; resolves true when the caller should retry. */
  private async resolveRemoteSkew(skew: RemoteSkewData): Promise<boolean> {
    const host = this.remoteHosts.find((h) => h.id === skew.hostId);
    const hostName = host?.label || skew.hostId;
    const prompt = skewPrompt(skew, hostName);
    const isUpdate = skew.reason !== "missing";
    const choices: ChoiceButton[] = [];
    if (prompt.installIsDestructive) {
      if (prompt.canAcceptSkew) {
        choices.push({
          id: SKEW_CHOICE_ACCEPT,
          label: "Connect Anyway",
          className: "btn btn-sm btn-primary",
        });
      }
      if (prompt.installLabel) {
        choices.push({
          id: SKEW_CHOICE_INSTALL,
          label: prompt.installLabel,
          className: "btn btn-sm btn-outline-warning",
        });
      }
    } else {
      if (prompt.installLabel) {
        choices.push({
          id: SKEW_CHOICE_INSTALL,
          label: prompt.installLabel,
          className: "btn btn-sm btn-primary",
        });
      }
      if (prompt.canAcceptSkew) {
        choices.push({
          id: SKEW_CHOICE_ACCEPT,
          label: "Connect Anyway",
          className: "btn btn-sm btn-outline-secondary",
        });
      }
    }
    const choice = await chooseAction({ title: prompt.title, body: prompt.body, choices });
    if (choice === SKEW_CHOICE_ACCEPT) {
      try {
        await rpc.remoteAcceptSkew(skew.hostId);
        return true;
      } catch (err) {
        this.showToast(formatError(err), true);
        return false;
      }
    }
    if (choice === SKEW_CHOICE_INSTALL) {
      const done = this.beginLoading(
        `${isUpdate ? "Updating" : "Installing"} Sagittarius on ${hostName}...`,
      );
      try {
        await rpc.remoteProvision(skew.hostId, true);
        this.showToast(
          `${isUpdate ? "Updated" : "Installed"} Sagittarius on ${hostName}.`,
        );
      } catch (err) {
        this.showToast(
          `${isUpdate ? "Update" : "Install"} on ${hostName} failed: ${formatError(err)}`,
          true,
        );
        return false;
      } finally {
        done();
      }
      void this.refreshLists();
      return true;
    }
    return false;
  }

  private beginLoading(label: string): () => void {
    const id = ++this.nextLoadingId;
    this.loadingStack.push({ id, label, startedAtMs: Date.now() });
    this.syncLoadingOverlay();
    let finished = false;
    return () => {
      if (finished) return;
      finished = true;
      const idx = this.loadingStack.findIndex((entry) => entry.id === id);
      if (idx >= 0) {
        this.loadingStack.splice(idx, 1);
      }
      this.syncLoadingOverlay();
    };
  }

  private syncLoadingOverlay(): void {
    const top = this.loadingStack[this.loadingStack.length - 1];
    if (!top) {
      if (this.loadingTimer !== null) {
        window.clearInterval(this.loadingTimer);
        this.loadingTimer = null;
      }
      this.loadingEl.classList.remove("sag-loading-visible");
      this.loadingEl.setAttribute("aria-hidden", "true");
      return;
    }
    const elapsedSec = Math.max(0, Math.floor((Date.now() - top.startedAtMs) / 1000));
    this.loadingLabelEl.textContent =
      elapsedSec >= 2 ? `${top.label} (${elapsedSec}s)` : top.label;
    this.loadingEl.classList.add("sag-loading-visible");
    this.loadingEl.setAttribute("aria-hidden", "false");
    if (this.loadingTimer === null) {
      this.loadingTimer = window.setInterval(() => {
        this.syncLoadingOverlay();
      }, 1000);
    }
  }

  public async invokeSlashOp(
    op: string,
    args = "",
    opts?: { onError?: (msg: string) => void },
  ): Promise<boolean> {
    const cur = this.getActiveSession();
    if (!cur) return false;

    const rawOp = op.trim().replace(/^\//, "").trim();
    const trimmedArgs = args.trim();
    const rawSlashLine = trimmedArgs ? `/${rawOp} ${trimmedArgs}` : `/${rawOp}`;
    const runKind = classifyRunSlashInput(rawSlashLine);
    if (runKind === "usage") {
      const usageMsg = "Usage: /run <command>";
      opts?.onError?.(usageMsg);
      this.showToast(usageMsg);
      return false;
    }
    if (runKind === "bang") {
      const isPausing = cur.handle.status.team?.pauseState === "pausing";
      if (cur.activeTurnId || cur.pendingOpLabel || isPausing) {
        cur.queued.push({ text: rawSlashLine, images: [] });
        this.scheduleComposerDraftSync(cur.handle.sessionId);
        this.renderComposerControls();
        return true;
      }
      await this.sendPrompt(cur, { text: rawSlashLine, images: [] }, rawSlashLine);
      return true;
    }

    const cleanOp = normalizeOpPath(op);
    if (
      cur.handle.status.mode === "team-lead" &&
      cur.handle.status.team?.pauseState === "paused"
    ) {
      const leavingTarget = parseLeavingTeamLeadModeOp(cleanOp, trimmedArgs);
      if (leavingTarget !== null) {
        const memberCount = cur.handle.status.team?.members?.length ?? 0;
        const ok = await confirmAction({
          title: "Leave Team Lead mode while paused?",
          body:
            memberCount > 0
              ? `Switching to ${leavingTarget} mode clears the paused state and releases ${memberCount} attached team member${memberCount === 1 ? "" : "s"}.`
              : `Switching to ${leavingTarget} mode clears the paused Team Lead state.`,
          confirmLabel: `Switch to ${leavingTarget}`,
          danger: true,
        });
        if (!ok) return false;
      }
    }
    const sudoAction = parseSudoSlashOp(cleanOp, trimmedArgs);
    if (sudoAction !== null) {
      return await this.handleSudoSlashOp(cur, sudoAction, opts);
    }
    if (cleanOp === "btw") {
      await this.handleBtwSubmission(cur, trimmedArgs, []);
      return true;
    }
    if (cleanOp === "proceed" && trimmedArgs === "") {
      const pending = pendingPlanItem(cur.items);
      if (pending?.kind === "plan") {
        if (cur.activeTurnId || this.planRespondInFlight.has(cur.handle.sessionId)) {
          const busyMsg = "Wait for the current turn to finish before responding to the plan.";
          if (cur.activeTurnId) {
            opts?.onError?.(busyMsg);
            this.showToast(busyMsg, true);
          }
          return false;
        }
        await this.respondToPlan(cur.handle.sessionId, pending.plan.path, "proceed");
        return true;
      }
    }
    if (cleanOp === "copy btw" || (cleanOp === "copy" && trimmedArgs.toLowerCase() === "btw")) {
      return await this.copyLatestSideQuestionAnswer(cur.handle.sessionId);
    }
    const tuiNotice = tuiOnlyOpNotice(cleanOp);
    if (tuiNotice) {
      opts?.onError?.(tuiNotice);
      this.showToast(tuiNotice);
      return false;
    }
    const sessionId = cur.handle.sessionId;
    if (cleanOp === "chat rename" && !args.trim()) {
      // Bare /chat rename opens the same modal as the sidebar instead of
      // failing on a missing title.
      const next = await this.promptSessionTitle(this.sessionTitle(sessionId));
      if (next === null) return false;
      args = next;
    }

    const opLabel = cur.handle.status.warmingUp
      ? "Connecting MCP servers…"
      : `Running /${cleanOp}…`;
    const opToken = this.beginPendingOp(cur, opLabel);
    const abortGen = this.currentPendingSendAbort(sessionId);
    this.scheduleRender();

    try {
      const res = await rpc.opsInvoke({ sessionId, op, args });
      if (this.currentPendingSendAbort(sessionId) !== abortGen) {
        if (res.turnId) {
          void rpc.cancel(sessionId, res.turnId).catch(() => undefined);
        }
        return false;
      }
      if (res.updateNeedsSudo) {
        this.handleUpdateNeedsSudo(cur, res.updateNeedsSudo, opts);
        return false;
      }
      if (res.deferred) {
        const msg = (res.messages ?? "").trim();
        this.showToast(
          msg ||
            (cleanOp === "mode" && trimmedArgs
              ? `Mode set to ${trimmedArgs} for next turn`
              : "Queued for next turn"),
          false,
        );
        if (sessionId === this.activeSessionId) {
          await this.refreshActiveSessionSnapshot();
        }
        return true;
      }
      if (res.clipboard !== undefined) {
        await rpc.copyText(res.clipboard);
        this.showToast("Copied to clipboard.");
      }
      if (res.themeName) {
        this.applyTheme(res.themeName);
      }
      if (res.turnId) {
        activateTurn(cur, res.turnId);
      }
      if (res.openDialog) {
        this.mapServerDialog(res.openDialog);
      }
      if (res.quit) {
        // /quit and /exit end the TUI process; the desktop equivalent is
        // quitting the app (the daemon and its sessions keep running).
        await rpc.quitApp();
        return true;
      }
      await this.afterSlashOp(sessionId, cleanOp, args);
      return true;
    } catch (err) {
      if (this.currentPendingSendAbort(sessionId) !== abortGen) {
        return false;
      }
      const msg = formatError(err);
      if (
        cleanOp === "undo" &&
        !args.includes("--force") &&
        !args.includes("-f") &&
        msg.includes("modified since agent wrote it")
      ) {
        const forceArgs = args.trim() ? `--force ${args.trim()}` : "--force";
        this.clearPendingOpIfCurrent(cur, opToken);
        this.scheduleRender();
        const overwrite = await confirmAction({
          title: "File changed since Sagittarius edited it",
          body: `${msg}\n\nKeep your changes, or overwrite them with the pre-agent snapshot?`,
          confirmLabel: "Overwrite My Changes",
          danger: true,
        });
        if (overwrite) {
          return await this.invokeSlashOp("undo", forceArgs, opts);
        }
        return false;
      }
      opts?.onError?.(msg);
      this.showToast(msg, true);
      return false;
    } finally {
      const wasAborted = this.currentPendingSendAbort(sessionId) !== abortGen;
      const owned = this.clearPendingOpIfCurrent(cur, opToken);
      this.scheduleRender();
      if (wasAborted) {
        if (!cur.activeTurnId && cur.queued.length > 0) {
          this.restoreQueuedForSession(cur);
        }
      } else if (owned && !cur.activeTurnId && !cur.pendingOpLabel) {
        // An op that started no turn would otherwise strand prompts queued
        // while it ran; turn-starting ops drain on their turn_done instead.
        void this.drainQueue(cur);
      }
    }
  }

  /**
   * Handles `/sudo`, `/sudo status`, `/sudo off`, and `/sudo <user>` directly
   * via `project/setRunAs` instead of `ops/invoke` so the daemon tears down
   * and recreates the workspace `ToolHost` cleanly and the topbar pill stays
   * synchronized with the live elevation state.
   */
  private async handleSudoSlashOp(
    cur: SessionViewState,
    action: SudoSlashAction,
    opts?: { onError?: (msg: string) => void },
  ): Promise<boolean> {
    const root = cur.handle.root.trim();
    const hostId = cur.handle.hostId ?? cur.handle.status.hostId ?? "";
    if (!root) {
      const msg = "Open a project before configuring sudo -u.";
      opts?.onError?.(msg);
      this.showToast(msg, true);
      return false;
    }

    if (action.kind === "usage") {
      const usageMsg = "Usage: /sudo <user> | off | status";
      opts?.onError?.(usageMsg);
      this.showToast(usageMsg, true);
      return false;
    }

    if (action.kind === "status") {
      const currentUser = this.resolveWorkspaceRunAsUser(root, hostId, cur);
      this.showToast(
        currentUser
          ? `Workspace runs as sudo -u ${currentUser}.`
          : "Workspace sudo -u elevation is off.",
        false,
      );
      return true;
    }

    if (action.kind === "modal") {
      if (this.isHostWindows(hostId)) {
        const msg = "sudo -u is not supported on Windows";
        opts?.onError?.(msg);
        this.showToast(msg, true);
        return false;
      }
      this.openRunAsModal({ root, hostId });
      return true;
    }

    if (action.kind === "set") {
      if (this.isHostWindows(hostId)) {
        const msg = "sudo -u is not supported on Windows";
        opts?.onError?.(msg);
        this.showToast(msg, true);
        return false;
      }
      if (!isValidPosixUsername(action.user)) {
        const msg =
          "Enter a valid POSIX username (lowercase a-z or _, followed by a-z, 0-9, _, or -, up to 32 characters).";
        opts?.onError?.(msg);
        this.showToast(msg, true);
        return false;
      }
    }

    const targetUser = action.kind === "set" ? action.user : "";
    const wsKey = projectWorkspaceKey(hostId, root);
    const savedResume = this.captureActiveRunAsResume(root, hostId);
    this.runAsLocalUpdateKeys.add(wsKey);
    cur.pendingOpLabel = targetUser ? `Switching to sudo -u ${targetUser}…` : "Disabling sudo -u…";
    cur.pendingOpStartedAtMs = Date.now();
    this.scheduleRender();

    try {
      const res = await rpc.projectSetRunAs({
        root,
        ...(hostId ? { hostId } : {}),
        user: targetUser,
      });
      await this.finishRunAsUpdate(res, {
        root,
        hostId,
        reopenOnSuccess: true,
        savedResume,
      });
      return true;
    } catch (err) {
      const msg = formatError(err);
      opts?.onError?.(msg);
      this.showToast(msg, true);
      return false;
    } finally {
      this.runAsLocalUpdateKeys.delete(wsKey);
      cur.pendingOpLabel = "";
      cur.pendingOpStartedAtMs = 0;
      this.scheduleRender();
    }
  }

  /**
   * Brings GUI state the daemon does not push in line with a finished slash
   * op: sidebar titles and models, plan drafts, open plan tabs, and the
   * transcript for ops whose text-only replay drops plan and tool cards.
   */
  private async afterSlashOp(sessionId: string, cleanOp: string, args: string): Promise<void> {
    if (cleanOp === "chat temp") {
      this.discardComposerDraft(sessionId);
      await this.refreshSessionStatusById(sessionId);
    } else if (cleanOp === "chat keep") {
      await this.refreshSessionStatusById(sessionId);
    }
    if (cleanOp === "chat rename") {
      this.dismissTitleNotice(sessionId);
    }
    if (cleanOp === "proceed") {
      this.clearPlanDraftsForSession(sessionId);
    }
    if (cleanOp === "undo") {
      this.invalidateSessionPlanTabs(sessionId);
    }
    if (opReplacesTranscript(cleanOp) && !(cleanOp === "chat resume" && !args.trim())) {
      await this.resyncSession(sessionId);
    }
    if (this.sessions.has(sessionId)) {
      await this.refreshOperations(sessionId);
      const opRoot = cleanOp.split(" ")[0] ?? "";
      if (opRoot === "skills" || opRoot === "agents") {
        void this.refreshSessionCatalog(sessionId);
      }
      if (
        opRoot === "mode" ||
        opRoot === "modes" ||
        opRoot === "model" ||
        opRoot === "models" ||
        opRoot === "providers"
      ) {
        void this.refreshSessionModelsList(sessionId);
      }
    }
    await this.refreshLists();
  }

  /**
   * Runs an op against a live session that need not be the active one (the
   * sidebar's Rename on a background chat), then refreshes the sidebar.
   */
  private async runSlashOpOn(sessionId: string, op: string, args: string): Promise<void> {
    if (sessionId === this.activeSessionId) {
      await this.invokeSlashOp(op, args);
      return;
    }
    try {
      await rpc.opsInvoke({ sessionId, op, args });
      await this.afterSlashOp(sessionId, normalizeOpPath(op), args);
    } catch (err) {
      this.showToast(formatError(err), true);
    }
  }

  /** Current sidebar title for a session, or "" when it has none yet. */
  private sessionTitle(sessionId: string): string {
    return this.sessionSummaries.find((s) => s.sessionId === sessionId)?.title ?? "";
  }

  /** Shared Rename modal for the sidebar menu and bare /chat rename. */
  private promptSessionTitle(initial: string): Promise<string | null> {
    return promptInput({
      title: "Rename chat",
      label: "Title",
      initial,
      confirmLabel: "Rename",
      maxLength: SESSION_TITLE_MAX_CHARS,
    });
  }

  /**
   * Hides the auto-title banner after a manual rename so it no longer shows a
   * name the user just replaced. The daemon clears titleNotice too, so the
   * remembered value stops it from coming back.
   */
  private dismissTitleNotice(sessionId: string): void {
    const notice = this.announcedTitles.get(sessionId);
    if (
      notice &&
      sessionId === this.activeSessionId &&
      !this.toastBannerEl.hidden &&
      (this.toastBannerEl.textContent ?? "").includes(notice)
    ) {
      this.showToast("");
    }
  }

  public applySessionHandleUpdate(handle: SessionHandle, notice?: string): void {
    const wasTemp = this.isTemporarySession(handle.sessionId);
    const state = this.sessions.get(handle.sessionId);
    if (state) {
      state.handle = { ...handle, status: { ...handle.status } };
    }
    this.reconcileTemporaryComposerDraft(handle.sessionId, wasTemp);
    if (notice) {
      this.showToast(notice);
    }
    this.scheduleRender();
    void this.refreshLists();
  }

  public async pickAndOpenProject(opts?: { temporary?: boolean }): Promise<void> {
    this.pendingOpenTemporary = Boolean(opts?.temporary);
    this.callbacks.openDialog("open-project");
  }

  public async toggleYolo(): Promise<void> {
    const cur = this.getActiveSession();
    if (!cur) return;
    try {
      const res = await rpc.sessionYolo(cur.handle.sessionId);
      cur.handle.yolo = res.yolo;
      cur.handle.mode = res.mode;
      cur.handle.status = res.status;
      this.scheduleRender();
    } catch (err) {
      this.showToast(`Toggle yolo failed: ${formatError(err)}`, true);
    }
  }

  public async toggleShowThinking(): Promise<void> {
    const cur = this.getActiveSession();
    if (!cur) return;
    const prevOverride = cur.showThinkingOverride;
    const next = !effectiveShowThinking(cur);
    cur.showThinkingOverride = next;
    this.scheduleRender();
    try {
      const root = this.getActiveRoot();
      const hostId = this.getActiveHostId();
      await rpc.settingsSet({
        scope: "global",
        ...(root ? { root } : {}),
        ...(hostId ? { hostId } : {}),
        key: "ui.showThinking",
        value: next ? "true" : "false",
      });
    } catch (err) {
      cur.showThinkingOverride = prevOverride;
      this.scheduleRender();
      this.showToast(`Toggle thinking failed: ${formatError(err)}`, true);
    }
  }

  public async cycleReasoning(): Promise<void> {
    const cur = this.getActiveSession();
    if (!cur) return;
    try {
      const res = await rpc.reasoningCycle(cur.handle.sessionId);
      cur.handle.status = res.status;
      if (res.deferred) {
        const lvl = formatEffortLabel(res.level) || res.level;
        this.showToast(`Reasoning effort set to ${lvl} for next turn`);
      }
      this.scheduleRender();
    } catch (err) {
      this.showToast(formatError(err), true);
    }
  }

  private beginPendingOp(cur: SessionViewState, label: string, startedAtMs = Date.now()): number {
    const sid = cur.handle.sessionId;
    const token = (this.pendingOpSeq.get(sid) ?? 0) + 1;
    this.pendingOpSeq.set(sid, token);
    cur.pendingOpLabel = label;
    cur.pendingOpStartedAtMs = startedAtMs;
    return token;
  }

  private clearPendingOpIfCurrent(cur: SessionViewState, token: number): boolean {
    const sid = cur.handle.sessionId;
    if ((this.pendingOpSeq.get(sid) ?? 0) !== token) {
      return false;
    }
    cur.pendingOpLabel = "";
    cur.pendingOpStartedAtMs = 0;
    return true;
  }

  private currentPendingSendAbort(sessionId: string): number {
    return this.pendingSendAbortSeq.get(sessionId) ?? 0;
  }

  private bumpPendingSendAbort(sessionId: string): number {
    const next = (this.pendingSendAbortSeq.get(sessionId) ?? 0) + 1;
    this.pendingSendAbortSeq.set(sessionId, next);
    return next;
  }

  private restoreAbortedOrFailedPrompt(
    cur: SessionViewState,
    prompt: QueuedPrompt,
    rawComposer: string | null,
  ): void {
    const sid = cur.handle.sessionId;
    const canRestoreDirectly =
      rawComposer !== null &&
      sid === this.activeSessionId &&
      this.composerInput.value.trim() === "" &&
      this.attachedImages.length === 0 &&
      this.composerChips.length === 0;
    if (canRestoreDirectly) {
      this.restoreToComposer(rawComposer, prompt.images);
      return;
    }
    cur.queued.unshift(prompt);
    this.scheduleComposerDraftSync(sid);
  }

  private restoreQueuedForSession(cur: SessionViewState): void {
    const queued = combineQueued(cur.queued);
    cur.queued = [];
    const sid = cur.handle.sessionId;
    if (!queued) {
      this.scheduleComposerDraftSync(sid);
      return;
    }
    if (sid === this.activeSessionId) {
      this.scheduleComposerDraftSync(sid);
      this.restoreToComposer(queued.text, queued.images);
      return;
    }
    const existingText = this.sessionComposerText.get(sid) ?? "";
    const mergedText =
      existingText.trim() && queued.text
        ? `${existingText}\n\n${queued.text}`
        : existingText.trim()
          ? existingText
          : queued.text;
    this.sessionComposerText.set(sid, mergedText);
    if (queued.images.length > 0) {
      const prevImgs = this.sessionAttachedImages.get(sid) ?? [];
      this.sessionAttachedImages.set(sid, [...prevImgs, ...queued.images]);
    }
    this.scheduleComposerDraftSync(sid);
  }

  private pauseModalOpen = false;

  public async cancelActiveTurn(source: "button" | "escape" | "menu" = "button"): Promise<void> {
    const cur = this.getActiveSession();
    if (!cur) return;
    const sid = cur.handle.sessionId;
    const isPausing = cur.handle.status.team?.pauseState === "pausing";
    if (!cur.activeTurnId && !isPausing) {
      if (cur.pendingOpLabel) {
        this.bumpPendingSendAbort(sid);
        this.pendingOpSeq.set(sid, (this.pendingOpSeq.get(sid) ?? 0) + 1);
        cur.pendingOpLabel = "";
        cur.pendingOpStartedAtMs = 0;
        const inFlight = this.inFlightPreTurnPrompt.get(sid);
        if (inFlight) {
          this.inFlightPreTurnPrompt.delete(sid);
          if (
            inFlight.optimisticReconnect &&
            (cur.handle.status.hostState ?? "").toLowerCase() === "reconnecting"
          ) {
            cur.handle.status = { ...cur.handle.status, hostState: "down" };
            cur.hostReconnectStartedAtMs = 0;
          }
          removeTranscriptItem(cur, inFlight.userItemId);
          this.restoreAbortedOrFailedPrompt(cur, inFlight.prompt, inFlight.rawComposer);
          inFlight.resolveAbort();
        }
        if (cur.queued.length > 0 && !inFlight) {
          this.restoreQueuedForSession(cur);
        }
        this.renderComposerControls();
        this.scheduleRender();
        void rpc.cancel(sid).catch(() => undefined);
      }
      return;
    }
    if (cur.cancelRequestedAtMs > 0) {
      this.forceStopTurn(cur);
      return;
    }
    const isTeamLead = cur.handle.status.mode === "team-lead";
    if (isTeamLead && !isPausing) {
      await this.openTeamPauseOrStopModal(cur);
      return;
    }
    if (isPausing && source !== "button") {
      const ok = await confirmAction({
        title: "Stop immediately instead of pausing?",
        body: "Team Lead is finishing the current step to pause safely. Stop Now will immediately abort active team members.",
        confirmLabel: "Stop Now",
        danger: true,
      });
      if (!ok) return;
    }
    await this.executeImmediateCancelTurn(cur, cur.activeTurnId);
  }

  private async openTeamPauseOrStopModal(cur: SessionViewState): Promise<void> {
    if (this.pauseModalOpen) return;
    this.pauseModalOpen = true;
    const sid = cur.handle.sessionId;
    const turnId = cur.activeTurnId;
    const isTemp = Boolean(cur.handle.status.temporary);
    const bodyParts = [
      "Pause lets active team members finish their current step, saves team & /goal state to disk, and parks cleanly so you can quit or reboot and resume later.",
      "Stop immediately cancels the Team Lead and aborts all running team member turns right now.",
    ];
    if (isTemp) {
      bodyParts.push(
        "Warning: this is a Temporary chat and will be deleted if you quit the app. Click Keep first if you plan to resume after restarting.",
      );
    }
    let chosen: string | null = null;
    try {
      chosen = await chooseAction({
        title: "Pause or Stop Team Lead?",
        body: bodyParts.join("\n\n"),
        choices: teamPauseModalChoices(),
      });
    } finally {
      this.pauseModalOpen = false;
    }
    if (!chosen || chosen === "continue") {
      return;
    }
    const live = this.sessions.get(sid);
    if (!live) {
      return;
    }
    if (chosen === "stop") {
      const livePausing = live.handle.status.team?.pauseState === "pausing";
      if ((turnId && live.activeTurnId === turnId) || livePausing) {
        await this.executeImmediateCancelTurn(live, turnId);
      }
      return;
    }
    if (chosen === "pause") {
      try {
        const state = await rpc.pauseSession(sid, "");
        if (state === "pausing") {
          this.showToast("Pausing Team Lead after the current step finishes…");
        } else if (state === "paused") {
          this.showToast("Team Lead paused safely.");
        }
        await this.refreshSessionStatusById(sid);
        void this.refreshLists();
      } catch (err) {
        this.showToast(`Pause failed: ${formatError(err)}`, true);
      }
    }
  }

  private async executeImmediateCancelTurn(
    cur: SessionViewState,
    targetTurnId: string,
  ): Promise<void> {
    const sid = cur.handle.sessionId;
    const isPausing = cur.handle.status.team?.pauseState === "pausing";
    if (!cur.activeTurnId && !isPausing) return;
    if (cur.activeTurnId) {
      cur.cancelRequestedAtMs = Date.now();
      this.renderCancelButton(cur);
      this.scheduleRender();
      window.setTimeout(() => this.scheduleRender(), FORCE_STOP_DELAY_MS + 50);
    }
    try {
      await rpc.cancel(sid, targetTurnId);
      if (!cur.activeTurnId) {
        await this.refreshSessionStatusById(sid);
      }
    } catch (err) {
      const msg = formatError(err);
      const isGone = !cur.activeTurnId || /unknown session|no active turn/i.test(msg);
      if (isGone) {
        cur.cancelRequestedAtMs = 0;
      }
      this.renderCancelButton(cur);
      this.scheduleRender();
      this.showToast(
        isGone ? `Cancel failed: ${msg}` : `Cancel failed: ${msg}. Click Stop again to Force Stop.`,
        true,
      );
    }
  }

  /**
   * Gives up on a turn whose cancel has not drained. Queued prompts go back
   * into the composer (or inactive session draft) rather than being discarded,
   * so nothing the user typed is lost; they decide whether to resend.
   */
  private forceStopTurn(cur: SessionViewState): void {
    const turnId = cur.activeTurnId;
    if (!abandonTurn(cur)) return;
    this.restoreQueuedForSession(cur);
    this.scheduleRender();
    void rpc.cancel(cur.handle.sessionId, turnId).catch(() => undefined);
  }

  /** Loads the ui.* preferences the desktop honors (paste @ escaping and font sizes). */
  private async refreshUIPrefs(): Promise<void> {
    try {
      const root = this.getActiveRoot();
      const hostId = this.getActiveHostId();
      const wsKey = root ? projectWorkspaceKey(hostId, root) : "";
      // Font sizes live on local global settings so zooming on a brainRemote
      // session or a repo with overrides never snaps back on settings_changed.
      const localFontRes = hostId ? await rpc.settingsGet("global", "").catch(() => null) : null;
      const res = await rpc.settingsGet("global", root, hostId).catch((err) => {
        if (localFontRes) return localFontRes;
        throw err;
      });
      const valueOf = (key: string): string => {
        const row = res.rows.find((r) => r.key === key);
        return row?.mergedValue ?? row?.value ?? "";
      };
      const fontRows = (localFontRes ?? res).rows;
      const fontValueOf = (key: string): string => {
        const row = fontRows.find((r) => r.key === key);
        return row?.value || row?.mergedValue || "";
      };
      this.globalDirDisplay = (localFontRes ?? res).globalDirDisplay?.trim() || DEFAULT_GLOBAL_DIR_DISPLAY;
      this.projectDirName = res.projectDirName?.trim() || DEFAULT_PROJECT_DIR_NAME;
      this.escapeAtOnPaste = valueOf(ESCAPE_AT_ON_PASTE_KEY) === "true";
      const uiPx = clampFontSizePx(fontValueOf(UI_FONT_SIZE_KEY), DEFAULT_FONT_SIZE_PX);
      const codePx = clampFontSizePx(fontValueOf(UI_CODE_FONT_SIZE_KEY), DEFAULT_CODE_FONT_SIZE_PX);
      this.applyFontSizes(uiPx, codePx);

      const rawExclude = valueOf(FILES_EXCLUDE_KEY).trim();
      if (rawExclude) {
        this.applyFilesExcludeSetting(rawExclude);
      }
      const rawUndoSteps = Number.parseInt(valueOf(FILES_UNDO_STEPS_KEY), 10);
      if (Number.isFinite(rawUndoSteps) && rawUndoSteps > 0 && this.explorerActions) {
        this.explorerActions.history.setMaxSteps(rawUndoSteps);
      }

      this.hotExitMode = parseHotExitMode(valueOf(FILES_HOT_EXIT_KEY));
      this.hotExitScheduler.setEnabled(this.hotExitMode === "onExit");
      if (this.hotExitMode !== "onExit") {
        this.cancelPendingComposerDraftTimers();
      }
      this.syncUnsavedEditorCount();

      const nextMinimapMode = parseMinimapMode(valueOf(EDITOR_MINIMAP_KEY));
      if (nextMinimapMode !== this.editorMinimapMode) {
        this.editorMinimapMode = nextMinimapMode;
        for (const wsEditors of this.workspaceFileEditors.values()) {
          for (const ed of wsEditors.values()) {
            ed.setMinimapMode(nextMinimapMode);
          }
        }
      }

      if (wsKey) {
        const autoSaveMode = parseAutoSaveMode(valueOf(FILES_AUTO_SAVE_KEY));
        const autoSaveDelay = clampAutoSaveDelay(valueOf(FILES_AUTO_SAVE_DELAY_KEY));
        this.autoSave.setWorkspaceConfig(wsKey, autoSaveMode, autoSaveDelay);
        this.popoverScope = defaultPopoverScopeForWorkspace(
          wsKey,
          this.popoverScopePinnedForWs,
          this.popoverScope,
        );
      } else {
        this.popoverScope = defaultPopoverScopeForWorkspace(
          "",
          this.popoverScopePinnedForWs,
          this.popoverScope,
        );
      }
    } catch {
      // Non-fatal: keep previous preferences.
    }
  }

  private isWorkspaceHostConnected(wsKey: string): boolean {
    const ref = this.workspaceRefs.get(wsKey);
    const hostId = ref?.hostId ?? "";
    if (!hostId) return true;
    const host = this.remoteHosts.find((h) => h.id === hostId);
    if (!host?.state) return true;
    const st = host.state.toLowerCase();
    return st !== "disconnected" && st !== "offline" && st !== "error";
  }

  private triggerWindowBlurAutoSave(): void {
    const dirty = this.getDirtyFileDocuments().filter(({ doc }) => !doc.isUntitled());
    if (dirty.length === 0) return;
    this.autoSave.onWindowBlur(
      dirty.map(({ wsKey, doc }) => ({ wsKey, relPath: doc.relPath })),
    );
  }

  private applyFilesExcludeSetting(raw: string): void {
    let patterns: string[] = [];
    if (raw.startsWith("[")) {
      try {
        const parsed: unknown = JSON.parse(raw);
        if (Array.isArray(parsed)) {
          patterns = parsed
            .filter((x): x is string => typeof x === "string")
            .map((s) => s.trim())
            .filter(Boolean);
        }
      } catch {
        patterns = [];
      }
    } else {
      patterns = raw
        .split(",")
        .map((s) => s.trim())
        .filter(Boolean);
    }
    if (patterns.length > 0 && this.fileTree) {
      this.fileTree.model.setExcludePatterns(patterns);
      this.fileTree.scheduleRender();
    }
    if (patterns.length > 0 && this.quickOpen) {
      this.quickOpen.setExcludePatterns(patterns);
    }
  }

  private applyFontSizes(uiPx: number, codePx: number): void {
    this.uiFontSize = uiPx;
    this.codeFontSize = codePx;
    document.documentElement.style.setProperty("--sag-font-size", `${uiPx}px`);
    document.documentElement.style.setProperty("--sag-code-font-size", `${codePx}px`);
    this.terminalTab?.syncThemeAndFont();
  }

  private async adjustFontSize(delta: -1 | 0 | 1): Promise<void> {
    const next =
      delta === 0
        ? { fontSize: DEFAULT_FONT_SIZE_PX, codeFontSize: DEFAULT_CODE_FONT_SIZE_PX }
        : stepFontSizes(this.uiFontSize, this.codeFontSize, delta);
    if (next.fontSize === this.uiFontSize && next.codeFontSize === this.codeFontSize) {
      return;
    }
    this.applyFontSizes(next.fontSize, next.codeFontSize);
    this.showToast(
      delta === 0
        ? `Font size reset to default (${next.fontSize}px / code ${next.codeFontSize}px).`
        : `Font size: ${next.fontSize}px (code ${next.codeFontSize}px).`,
    );
    try {
      await rpc.settingsSet({
        scope: "global",
        key: UI_FONT_SIZE_KEY,
        value: String(next.fontSize),
      });
      await rpc.settingsSet({
        scope: "global",
        key: UI_CODE_FONT_SIZE_KEY,
        value: String(next.codeFontSize),
      });
    } catch (err) {
      this.showToast(`Failed to save font size: ${formatError(err)}`, true);
    }
  }

  private async openInitialSession(
    launch: LaunchFlags,
    opts?: { skipProjectSession?: boolean },
  ): Promise<void> {
    const allowRebind =
      this.windowSpec.kind === "project" || this.windowSpec.kind === "chat";
    if (launch.sessionId) {
      const matched = this.sessionSummaries.find(
        (s) => s.sessionId === launch.sessionId,
      );
      const root = launch.workDir || matched?.root || this.projects[0]?.root || "";
      const hostId = launch.hostId || matched?.hostId || "";
      if (root) {
        await this.resumeAndActivate(root, launch.sessionId, hostId, {
          rebindWindowRoot: allowRebind,
        });
        return;
      }
    }
    if (launch.workDir) {
      await this.openAndSelectProject(launch.workDir, launch.hostId ?? "", {
        preferLatest: true,
        rebindWindowRoot: this.windowSpec.kind === "project",
        ...(opts?.skipProjectSession ? { skipSession: true } : {}),
      });
      return;
    }
    const firstLive = pickStartupLiveSession(this.sessionSummaries);
    if (firstLive?.root) {
      await this.resumeAndActivate(firstLive.root, firstLive.sessionId, firstLive.hostId ?? "");
      return;
    }
    const firstProj = this.projects[0];
    if (firstProj) {
      await this.createOrResumeInRoot(firstProj.root, true, firstProj.hostId ?? "");
      return;
    }
    this.scheduleRender();
  }

  private async createOrResumeInRoot(
    root: string,
    preferLatest: boolean,
    hostId = "",
  ): Promise<void> {
    if (preferLatest) {
      try {
        const resumed = await this.withRemoteBinaryCheck(() =>
          rpc.sessionResume({
            root,
            ref: "latest",
            ...(hostId ? { hostId } : {}),
          }),
        );
        await this.attachAndActivate(resumed);
        void this.refreshLists();
        return;
      } catch (err) {
        // The user declined to install or update the remote binary, so a
        // fresh session would hit the same prompt again.
        if (err instanceof RemoteSkewCancelled) return;
        // Otherwise fall through to a fresh session when none exists on disk.
      }
    }
    await this.createNewSession(root, hostId);
  }

  /**
   * Snapshots and attaches handle's session, then activates it. Activation is
   * committed last and only by the newest call: a slow attach from an earlier
   * click must not steal focus from a session the user picked afterwards, and
   * a failed snapshot or attach must leave the previously active session (and
   * its transcript) in place instead of pointing the view at a dead session.
   */
  private async attachAndActivate(handle: SessionHandle): Promise<void> {
    const gen = ++this.attachGeneration;
    const wasTracked = this.sessions.has(handle.sessionId);
    let state: SessionViewState;
    let attachRes: SessionAttachResult;
    try {
      const prev = this.sessions.get(handle.sessionId);
      const snap = await rpc.sessionSnapshotOpts(
        handle.sessionId,
        resyncTranscriptLimit(prev),
        false,
      );
      state = applySnapshotToSession(prev, snap, this.selfClientId);
      this.sessions.set(handle.sessionId, state);
      attachRes = await rpc.sessionAttach(handle.sessionId, snap.latestSeq);
    } catch (err) {
      if (!wasTracked) this.sessions.delete(handle.sessionId);
      throw err;
    }
    state.handle = attachRes.session;
    this.reconcileTemporaryComposerDraft(handle.sessionId, false);
    if (attachRes.pending) {
      state.pendingInteractions = [...attachRes.pending];
    }
    if (attachRes.resyncRequired) {
      await this.resyncSession(handle.sessionId);
    }

    if (gen !== this.attachGeneration) {
      // A newer activation won; keep this session attached in the background.
      this.renderSidebar();
      return;
    }
    const prevSessionId = this.activeSessionId;
    if (prevSessionId && prevSessionId !== handle.sessionId) {
      this.stashSessionComposerText(prevSessionId);
    }
    this.activeRoot = handle.root;
    this.activeHostId = handle.hostId ?? "";
    this.activeSessionId = handle.sessionId;
    this.restoreInMemoryComposerText(prevSessionId, handle.sessionId);
    this.syncActiveWorkspacePanel();
    this.hideBtwSelectionPill();
    this.restoreSessionDocPane(handle.sessionId);
    void this.hydrateSessionSideQuestions(handle.sessionId, handle.root, handle.hostId ?? "");

    void this.refreshOperations(handle.sessionId);
    void this.refreshSessionCatalog(handle.sessionId);
    void this.refreshSessionModelsList(handle.sessionId);
    this.resetTranscriptView();
    this.forceScrollBottom = true;
    this.scheduleRender();

    if (!this.isTemporarySession(handle.sessionId)) {
      void this.maybeRestoreComposerDraft(handle.sessionId);
    }

    if (state.handle.needsOnboarding) {
      this.callbacks.openDialog("onboarding");
    } else if (gen === this.attachGeneration && !document.querySelector("dialog[open]")) {
      this.composerInput.focus({ preventScroll: true });
    }
  }

  private async resyncSession(sessionId: string): Promise<void> {
    try {
      const wasTemp = this.isTemporarySession(sessionId);
      const prev = this.sessions.get(sessionId);
      const snap = await rpc.sessionSnapshotOpts(sessionId, resyncTranscriptLimit(prev), false);
      const updated = applySnapshotToSession(prev, snap, this.selfClientId);
      this.sessions.set(sessionId, updated);
      this.reconcileTemporaryComposerDraft(sessionId, wasTemp);
      await rpc.sessionAttach(sessionId, snap.latestSeq);
      this.invalidateSessionPlanTabs(sessionId);
      if (sessionId === this.activeSessionId) {
        this.resetTranscriptView();
        this.lastQueuedSig = null;
        this.lastPostureSig = null;
        this.scheduleRender();
      }
    } catch (err) {
      this.showToast(`Session resync failed: ${formatError(err)}`, true);
    }
  }

  /**
   * Forces the next render to rebuild the transcript DOM from state, so a
   * resync or re-attach never appends a second copy of every item.
   */
  private resetTranscriptView(): void {
    this.transcript.reset();
    this.autoFollowBottom = true;
    this.lastTranscriptScrollTop = 0;
    this.lastActiveTurnIdx = -1;
  }

  private async refreshOperations(sessionId: string): Promise<void> {
    try {
      const res = await rpc.opsList(sessionId);
      if (sessionId === this.activeSessionId) {
        this.operations = res.operations ?? [];
        if (this.completionMode === "slash" && !this.completionsEl.hidden) {
          this.onComposerInput({ preserveSlashSelection: true });
        }
      }
    } catch {
      // Non-fatal; operations remain cached.
    }
  }

  private async refreshSessionCatalog(sessionId: string): Promise<void> {
    try {
      const res = await rpc.catalogGet(sessionId);
      if (sessionId === this.activeSessionId) {
        const nextSkills = res.skills ?? [];
        const changed = !slashSkillCatalogEqual(
          this.sessionSkillsEnabled,
          this.sessionSkills,
          res.skillsEnabled,
          nextSkills,
        );
        this.sessionSkillsEnabled = res.skillsEnabled;
        this.sessionSkills = nextSkills;
        if (changed && this.completionMode === "slash" && !this.completionsEl.hidden) {
          this.onComposerInput({ preserveSlashSelection: true });
        }
      }
    } catch {
      // Non-fatal; installed skills remain cached.
    }
  }

  private async refreshSessionModelsList(sessionId: string): Promise<ModelsListResult | null> {
    try {
      const data = await rpc.modelsList(sessionId);
      this.sessionModelsList.set(sessionId, data);
      if (sessionId === this.activeSessionId) {
        this.syncActivePlanViewerStatus();
        this.scheduleRender();
      }
      return data;
    } catch {
      return null;
    }
  }

  private handleDaemonEvent(ev: DaemonEvent): void {
    if (ev.type === "settings_changed") {
      void this.refreshUIPrefs();
      if (this.pendingRunAsResume) {
        const pending = this.pendingRunAsResume;
        const matchesPending =
          !ev.root ||
          (ev.root === pending.root && (ev.hostId ?? "") === pending.hostId);
        if (matchesPending) {
          void this.flushPendingRunAsResume();
          return;
        }
      }
      if (ev.scope === "global" || ev.root) {
        void this.refreshLists();
      }
      // Capture the session now: the user may switch sessions before the
      // snapshot resolves, and its handle must not land on the new one.
      const sid = this.activeSessionId;
      if (sid) {
        void this.refreshSessionCatalog(sid);
        void this.refreshSessionModelsList(sid);
        void rpc.sessionSnapshotOpts(sid, 0, true).then((snap) => {
          const cur = this.sessions.get(sid);
          if (cur) {
            const wasTemp = this.isTemporarySession(sid);
            applyStatusSnapshot(cur, snap);
            this.reconcileTemporaryComposerDraft(sid, wasTemp);
            // Settings now drive ui.showThinking again once the daemon reports
            // the same value (matching state.ts status handling).
            if (
              cur.showThinkingOverride !== null &&
              Boolean(snap.session.status.showThinking) === cur.showThinkingOverride
            ) {
              cur.showThinkingOverride = null;
            }
            this.scheduleRender();
          }
        }).catch(() => undefined);
      }
      return;
    }

    if (ev.type === "remote_state" && ev.hostId) {
      const hostItem = this.remoteHosts.find((h) => h.id === ev.hostId);
      if (hostItem && (!ev.sessionId || hostItem.brainRemoteEnabled)) {
        if (ev.hostState !== undefined) hostItem.state = ev.hostState;
        if (ev.text !== undefined) hostItem.lastError = ev.text;
      }
      if (!ev.sessionId) {
        this.renderSidebar();
        return;
      }
      if (hostItem?.brainRemoteEnabled) {
        this.renderSidebar();
      }
    }

    if (ev.type === "terminal_output" || ev.type === "terminal_exit") {
      this.terminalTab.handleDaemonEvent(ev);
      return;
    }

    if (ev.type === "files_changed" && !ev.sessionId) {
      if (
        ev.root === this.getActiveRoot() &&
        (ev.hostId ?? "") === this.getActiveHostId()
      ) {
        this.handleWorkspaceWatchEvent(ev);
      }
      return;
    }

    const sid = ev.sessionId ?? "";
    if (!sid) return;
    const sqRec = this.sideQuestions.get(sid);
    if (sqRec && !this.sessions.has(sid)) {
      this.handleSideQuestionDaemonEvent(sqRec, ev);
      return;
    }
    const state = this.sessions.get(sid);
    if (!state) return;

    const wasTemp = this.isTemporarySession(sid);
    const wasCancelRequested = ev.type === "turn_done" && state.cancelRequestedAtMs > 0;
    const prevDotState =
      sid !== this.activeSessionId ? computeSessionDotState({ live: true }, state) : null;
    const prevGChatBridged = Boolean(
      state.handle.status.googleChatBridged ?? state.handle.googleChatBridged,
    );
    const prevIsPaused = Boolean(state.handle.isPaused);
    const effects = applyDaemonEvent(state, ev);
    const nextIsPaused = Boolean(state.handle.isPaused);
    if (nextIsPaused !== prevIsPaused) {
      for (const summary of this.sessionSummaries) {
        if (summary.sessionId === sid) {
          if (nextIsPaused) {
            summary.isPaused = true;
          } else {
            delete summary.isPaused;
          }
        }
      }
      this.renderSidebar();
    }
    const nextGChatBridged = Boolean(
      state.handle.status.googleChatBridged ?? state.handle.googleChatBridged,
    );
    if (nextGChatBridged !== prevGChatBridged) {
      if (nextGChatBridged) {
        this.syncBridgedSessionFlag(sid);
      } else {
        for (const summary of this.sessionSummaries) {
          if (summary.sessionId === sid) {
            delete summary.googleChatBridged;
          }
        }
        this.scheduleCrossWindowListRefresh();
      }
      this.renderSidebar();
    }
    this.reconcileTemporaryComposerDraft(sid, wasTemp);
    if (effects.resyncSessionId) {
      void this.resyncSession(effects.resyncSessionId);
      return;
    }
    if (effects.copyToClipboard !== undefined) {
      void rpc.copyText(effects.copyToClipboard);
    }
    if (effects.themeChanged) {
      this.applyTheme(effects.themeChanged);
    }
    if (effects.openDialog && sid === this.activeSessionId) {
      this.mapServerDialog(effects.openDialog);
    }
    if (effects.sessionClosed) {
      const closedSid = effects.sessionClosed;
      const closedRoot = state.handle.root;
      const closedHostId = state.handle.hostId ?? state.handle.status.hostId ?? "";
      const closedWsKey = closedRoot ? projectWorkspaceKey(closedHostId, closedRoot) : "";
      if (
        ev.text === "run_as_changed" &&
        closedSid === this.activeSessionId &&
        closedRoot &&
        !this.runAsLocalUpdateKeys.has(closedWsKey)
      ) {
        const captured = this.captureActiveRunAsResume(closedRoot, closedHostId);
        this.clearPendingRunAsResume();
        const fallbackTimer = setTimeout(() => {
          void this.flushPendingRunAsResume();
        }, 250);
        this.pendingRunAsResume = {
          wsKey: closedWsKey,
          root: closedRoot,
          hostId: closedHostId,
          sessionRef: captured?.sessionRef ?? "",
          draftText: captured?.draftText ?? this.composerInput.value,
          draftChips: captured?.draftChips ?? [...this.composerChips],
          draftImages: captured?.draftImages ?? [...this.attachedImages],
          fallbackTimer,
        };
      }
      this.forgetLocalSession(closedSid);
      void this.refreshLists();
    } else if (ev.type === "turn_done") {
      if (state.handle.root) {
        const turnWsKey = projectWorkspaceKey(state.handle.hostId ?? "", state.handle.root);
        this.autoSave.onAgentTurnDone(turnWsKey);
      }
      if (pendingPlanItem(state.items)) {
        void this.refreshSessionModelsList(sid);
      }
      void this.refreshLists();
      if (
        shouldRestoreQueueOnTurnDone(
          wasCancelRequested,
          ev.paused,
          state.handle.status.team?.pauseState,
        )
      ) {
        if (state.queued.length > 0) {
          this.restoreQueuedForSession(state);
        }
      } else {
        void this.drainQueue(state);
      }
    }
    if (effects.planReady) {
      this.reloadOpenPlanTab(effects.planReady.sessionId, effects.planReady.path);
      void this.refreshSessionModelsList(effects.planReady.sessionId);
    }
    if (ev.type === "changes_updated" && sid === this.activeSessionId) {
      this.changesTab.onChangesUpdated(ev.pendingFiles);
      this.scheduleActiveEditorGutterRefresh();
    }
    if (
      (ev.type === "tool_result" || ev.type === "files_changed") &&
      ev.paths &&
      ev.paths.length > 0
    ) {
      if (state.handle.root) {
        const agentWsKey = projectWorkspaceKey(state.handle.hostId ?? "", state.handle.root);
        this.autoSave.markAgentWrote(agentWsKey, ev.paths);
      }
      if (
        state.handle.root === this.getActiveRoot() &&
        (state.handle.hostId ?? "") === this.getActiveHostId()
      ) {
        this.handleWorkspacePathsChanged(ev.paths);
      }
    }
    if (effects.scrollbackReset) {
      // /clear and /chat resume replace the conversation, so plan and side-question
      // tabs from the old one no longer apply.
      this.clearSessionDocPaneState(sid);
      this.parentBtwTabState.delete(sid);
      if (sid === this.activeSessionId) {
        this.rightPanel.replacePlanTabs([], null, false);
        this.rightPanel.replaceBtwTabs([], null, false);
      }
    }

    const titleNotice = (state.handle.status.titleNotice ?? "").trim();
    if (titleNotice && titleNotice !== this.announcedTitles.get(sid)) {
      this.announcedTitles.set(sid, titleNotice);
      if (sid === this.activeSessionId) {
        this.showToast(titleNotice, false);
        void this.refreshLists();
      }
    }

    if (ev.type === "interaction_request" && sid === this.activeSessionId) {
      this.forceScrollBottom = true;
    }

    if (sid === this.activeSessionId) {
      this.scheduleRender();
    } else {
      const isStreamDelta =
        ev.type === "text" || ev.type === "reasoning" || ev.type === "tool_output";
      const nextDotState = computeSessionDotState({ live: true }, state);
      if (!isStreamDelta || nextDotState !== prevDotState) {
        this.renderSidebar();
      }
    }
  }

  private async handleLaunchHandOff(flags: LaunchFlags): Promise<void> {
    // A Dock/Finder re-open carries no session or workspace: the Go side has
    // already focused the window, so do nothing else (no RPCs, no "/" project).
    if (!flags.sessionId && !flags.workDir) return;
    // Keep scoped windows pinned to their initial session/project by forwarding
    // out-of-scope hand-offs to the All-Projects main window.
    if (
      this.windowSpec.kind === "chat" &&
      flags.sessionId &&
      this.windowSpec.sessionId &&
      flags.sessionId !== this.windowSpec.sessionId
    ) {
      await rpc
        .openWindow({
          kind: "all",
          ...(flags.hostId ? { hostId: flags.hostId } : {}),
          ...(flags.workDir ? { root: flags.workDir } : {}),
          sessionId: flags.sessionId,
        })
        .catch(() => undefined);
      return;
    }
    if (
      this.windowSpec.kind === "project" &&
      flags.workDir &&
      this.windowSpec.root &&
      (flags.workDir !== this.windowSpec.root ||
        (flags.hostId ?? "") !== (this.windowSpec.hostId ?? ""))
    ) {
      await rpc
        .openWindow({
          kind: "all",
          ...(flags.hostId ? { hostId: flags.hostId } : {}),
          root: flags.workDir,
          ...(flags.sessionId ? { sessionId: flags.sessionId } : {}),
        })
        .catch(() => undefined);
      return;
    }
    await this.refreshLists();
    await this.openInitialSession(flags);
  }

  /**
   * Re-establishes event streams after the bridge reconnects to the daemon.
   * Transient socket hiccups re-attach silently; if the daemon restarted, the
   * active chat is reloaded automatically from disk without stranding the pane.
   */
  private async handleDaemonReconnected(initInfo?: InitializeResult): Promise<void> {
    if (initInfo) {
      this.initInfo = initInfo;
      this.terminalTab.setSupported(Boolean(this.initInfo?.capabilities?.terminal ?? true));
      this.fsClient.setWatchSupported(Boolean(this.initInfo?.capabilities?.fsWatch));
      this.syncEditorLspSupport();
    }
    this.terminalTab.handleReconnect();
    this.fsClient.handleReconnect();
    const prevActiveId = this.activeSessionId;
    const prevActiveState = prevActiveId ? this.sessions.get(prevActiveId) : undefined;
    const prevActiveRoot = prevActiveState?.handle.root || this.activeRoot;
    const prevActiveHostId = prevActiveState?.handle.hostId || this.activeHostId;
    const wasBusy = Boolean(prevActiveState?.activeTurnId);

    const lost: string[] = [];
    for (const sessionId of [...this.sessions.keys()]) {
      try {
        const prev = this.sessions.get(sessionId);
        const snap = await rpc.sessionSnapshotOpts(
          sessionId,
          resyncTranscriptLimit(prev),
          false,
        );
        this.sessions.set(sessionId, applySnapshotToSession(prev, snap, this.selfClientId));
        await rpc.sessionAttach(sessionId, snap.latestSeq);
      } catch {
        lost.push(sessionId);
        this.sessions.delete(sessionId);
        this.clearSessionDetailsState(sessionId);
      }
    }

    await this.refreshLists();

    const plan = planReconnectRecovery({
      prevActiveId,
      prevActiveRoot,
      prevActiveHostId,
      wasBusy,
      lostSessionIds: lost,
      summaries: this.sessionSummaries,
    });

    if (lost.includes(this.activeSessionId)) {
      this.activeSessionId = "";
    }

    if (plan.action === "resume") {
      await this.resumeAndActivate(plan.root, plan.sessionId, plan.hostId || undefined);
    } else if (plan.action === "new") {
      await this.createNewSession(plan.root, plan.hostId || undefined);
    } else {
      this.resetTranscriptView();
      this.scheduleRender();
    }

    if (plan.toast) {
      this.showToast(plan.toast.message, plan.toast.isError);
    }
    this.syncFSWatch();
    if (this.rightPanel.isOpen() && this.fsClient.getRef()) {
      this.handleWorkspaceWatchEvent({ type: "files_changed", overflow: true });
    }
  }

  private async handleMenuAction(action: string, source: ShortcutSource = "menu"): Promise<void> {
    if (document.querySelector("dialog[open]") && !isModalSafeShortcutAction(action)) {
      return;
    }
    if (!this.shortcutDeduper.shouldRun(action, Date.now(), source)) return;
    switch (action) {
      case "new-session":
        if (this.windowSpec.kind === "chat") {
          await rpc
            .openWindow({
              kind: "all",
              ...(this.windowSpec.hostId ? { hostId: this.windowSpec.hostId } : {}),
              ...(this.windowSpec.root ? { root: this.windowSpec.root } : {}),
              action: "new-session",
            })
            .catch((e) => this.showToast(`Open window failed: ${formatError(e)}`, true));
          break;
        }
        await this.createNewSession(
          this.windowSpec.kind === "project" ? this.windowSpec.root : undefined,
          this.windowSpec.kind === "project" ? this.windowSpec.hostId : undefined,
        );
        break;
      case "new-temp-session":
        if (this.windowSpec.kind === "chat") {
          await rpc
            .openWindow({
              kind: "all",
              ...(this.windowSpec.hostId ? { hostId: this.windowSpec.hostId } : {}),
              ...(this.windowSpec.root ? { root: this.windowSpec.root } : {}),
              action: "new-temp-session",
            })
            .catch((e) => this.showToast(`Open window failed: ${formatError(e)}`, true));
          break;
        }
        await this.createNewSession(
          this.windowSpec.kind === "project" ? this.windowSpec.root : undefined,
          this.windowSpec.kind === "project" ? this.windowSpec.hostId : undefined,
          true,
        );
        break;
      case "new-general-session":
        await this.createGeneralSession(false);
        break;
      case "new-temp-general-session":
        await this.createGeneralSession(true);
        break;
      case "open-project":
        await this.pickAndOpenProject();
        break;
      case "open-project-window": {
        const root = this.getActiveRoot();
        const hostId = this.getActiveHostId();
        if (!root) {
          this.showToast("Open a project first to launch it in a new window.", true);
          break;
        }
        const isGen = Boolean(
          this.getActiveSession()?.handle.general ||
            this.projects.find((p) => p.root === root && (p.hostId ?? "") === hostId)?.general,
        );
        const label = isGen ? "General" : formatProjectLabel(root, hostId ? "" : this.userHome);
        await this.openProjectInNewWindow(root, hostId, label);
        break;
      }
      case "open-chat-window": {
        const cur = this.getActiveSession();
        if (!cur) {
          this.showToast("Open a chat first to pop it out into a new window.", true);
          break;
        }
        const hostId = cur.handle.hostId ?? cur.handle.status.hostId ?? "";
        const label = cur.handle.general
          ? "General"
          : formatProjectLabel(cur.handle.root, hostId ? "" : this.userHome);
        const title =
          this.sessionSummaries.find((s) => s.sessionId === cur.handle.sessionId)?.title || "Chat";
        await this.openChatInNewWindow(cur.handle.root, hostId, cur.handle.sessionId, title, label);
        break;
      }
      case "open-main-window": {
        const cur = this.getActiveSession();
        const hostId = cur?.handle.hostId ?? cur?.handle.status.hostId ?? this.getActiveHostId();
        const root = cur?.handle.root ?? this.getActiveRoot();
        await rpc
          .openWindow({
            kind: "all",
            ...(hostId ? { hostId } : {}),
            ...(root ? { root } : {}),
            ...(cur?.handle.sessionId ? { sessionId: cur.handle.sessionId } : {}),
          })
          .catch((e) => this.showToast(`Open window failed: ${formatError(e)}`, true));
        break;
      }
      case "new-workspace":
        this.callbacks.openDialog("new-project");
        break;
      case "open-remote-project":
        this.openRemoteBrowseDialog(this.getSelectedRemoteHostId());
        break;
      case "open-remote-hosts":
        this.openRemoteHostsDialog();
        break;
      case "open-sessions":
        if (this.windowSpec.kind === "chat") {
          await rpc
            .openWindow({
              kind: "all",
              ...(this.windowSpec.hostId ? { hostId: this.windowSpec.hostId } : {}),
              ...(this.windowSpec.root ? { root: this.windowSpec.root } : {}),
              ...(this.windowSpec.sessionId ? { sessionId: this.windowSpec.sessionId } : {}),
              action: "open-sessions",
            })
            .catch((e) => this.showToast(`Open window failed: ${formatError(e)}`, true));
          break;
        }
        this.callbacks.openDialog("sessions");
        break;
      case "command-palette":
        this.callbacks.openDialog("command-palette");
        break;
      case "open-settings":
        this.callbacks.openDialog("settings");
        break;
      case "open-providers":
        this.callbacks.openDialog("providers");
        break;
      case "open-model-picker":
        this.callbacks.openDialog("model-picker");
        break;
      case "open-models":
        this.callbacks.openDialog("models");
        break;
      case "open-modes":
        this.callbacks.openDialog("modes");
        break;
      case "open-prompts":
        this.callbacks.openDialog("prompts");
        break;
      case "open-memory":
        this.callbacks.openDialog("memory");
        break;
      case "open-mcp":
        this.callbacks.openDialog("mcp");
        break;
      case "open-tools":
        this.callbacks.openDialog("tools");
        break;
      case "open-hooks":
        this.callbacks.openDialog("hooks");
        break;
      case "open-bgproc":
        this.callbacks.openDialog("bgproc");
        break;
      case "cycle-reasoning":
        await this.cycleReasoning();
        break;
      case "toggle-yolo":
        await this.toggleYolo();
        break;
      case "toggle-thinking":
        await this.toggleShowThinking();
        break;
      case "cancel-turn":
        await this.cancelActiveTurn("menu");
        break;
      case "mode-agent":
      case "mode-plan":
      case "mode-ask":
      case "mode-debug":
        await this.switchModeShortcut(action.slice("mode-".length));
        break;
      case "cycle-mode": {
        const cur = this.getActiveSession();
        if (cur) {
          const effective = cur.handle.status.pending?.mode || cur.handle.mode;
          await this.switchModeShortcut(nextMode(effective));
        }
        break;
      }
      case "next-model":
        await this.cycleModel(1);
        break;
      case "prev-model":
        await this.cycleModel(-1);
        break;
      case "toggle-theme": {
        const grey = document.documentElement.getAttribute("data-sag-theme") === "greyscale";
        await this.invokeSlashOp("theme", grey ? "default" : "greyscale");
        break;
      }
      case "request-debug":
        await this.invokeSlashOp("chat debug");
        break;
      case "zoom-in":
        await this.adjustFontSize(1);
        break;
      case "zoom-out":
        await this.adjustFontSize(-1);
        break;
      case "zoom-reset":
        await this.adjustFontSize(0);
        break;
      case "toggle-right-panel":
        this.rightPanel.toggleCollapsed();
        break;
      case "focus-files":
        this.rightPanel.openSurfaceTab(FILES_TAB_ID);
        this.rightPanel.setTreeHidden(false);
        this.fileTree.focus();
        break;
      case "focus-changes":
        this.rightPanel.openSurfaceTab(CHANGES_TAB_ID);
        this.changesTab.focus();
        break;
      case "focus-terminal":
        this.focusOrToggleTerminal();
        break;
      case "new-terminal":
        this.openNewTerminal();
        break;
      case "quick-open":
        await this.quickOpen.open();
        break;
      case "file-save": {
        const activeEd = this.getActiveFileEditor();
        if (activeEd) {
          const ok = await activeEd.save(false);
          if (ok) {
            this.rightPanel.announce(`Saved ${activeEd.title}`);
          }
        }
        break;
      }
      case "file:new-untitled":
        this.createUntitledBuffer();
        break;
      case "edit-undo":
        this.handleScopedUndoRedo(false);
        break;
      case "edit-redo":
        this.handleScopedUndoRedo(true);
        break;
      case "panel-back":
        this.rightPanel.navigateBack();
        break;
      case "panel-forward":
        this.rightPanel.navigateForward();
        break;
      case "view:split-editor":
        this.rightPanel.splitFocusedGroup("row");
        break;
      case "view:split-editor-down":
        this.rightPanel.splitFocusedGroup("col");
        break;
      case "view:close-editor-group":
        this.rightPanel.closeFocusedGroup();
        break;
      case "view:join-editor-groups":
        this.rightPanel.joinAllGroups();
        break;
      case "focus-group-0":
      case "focus-group-1":
      case "focus-group-2":
      case "focus-group-3":
      case "focus-group-4":
      case "focus-group-5":
      case "focus-group-6":
      case "focus-group-7":
      case "focus-group-8": {
        const groupIdx = Number(action.slice("focus-group-".length));
        this.rightPanel.focusGroupByIndex(groupIdx);
        break;
      }
      case "app:check-updates":
        await this.checkForAppUpdates();
        break;
      default:
        break;
    }
  }

  private async checkForAppUpdates(): Promise<void> {
    this.showToast("Checking for updates...");
    try {
      const res = await rpc.appCheckUpdate();
      if (!res.updateAvailable) {
        this.showToast(`Sagittarius is up to date (${res.currentVersion}).`);
        return;
      }
      this.showToast("");
      const lines = [
        `Current: ${res.currentVersion}`,
        `Latest: ${res.latestVersion}`,
        ...(res.releaseUrl ? ["", res.releaseUrl] : []),
      ];
      const choices: ChoiceButton[] = res.releaseUrl
        ? [{ id: "copy", label: "Copy Release URL", className: "btn btn-sm btn-primary" }]
        : [{ id: "ok", label: "OK", className: "btn btn-sm btn-primary" }];
      const chosen = await chooseAction({
        title: "Update Available",
        body: lines.join("\n"),
        choices,
      });
      if (chosen === "copy" && res.releaseUrl) {
        await rpc.copyText(res.releaseUrl);
        this.showToast("Release URL copied to clipboard.");
      }
    } catch (err) {
      this.showToast(`Update check failed: ${formatError(err)}`, true);
    }
  }

  /** Alt+1..4 and Ctrl+Shift+M: switch interaction mode (queues for next turn when busy). */
  private async switchModeShortcut(mode: string): Promise<void> {
    const cur = this.getActiveSession();
    if (!cur) return;
    if (cur.handle.status.leasedBy?.leadBusy) {
      this.showToast("Team Lead is actively working. Wait for it to pause/finish or Detach from Team to switch modes.");
      return;
    }
    const effective = (cur.handle.status.pending?.mode || cur.handle.mode).toLowerCase();
    if (effective === mode) return;
    await this.invokeSlashOp("mode", mode);
  }

  /**
   * Ctrl+/ and Ctrl+Shift+/: step through the curated model list, the GUI
   * counterpart of the TUI's model cycle keys. Large-context switch warnings
   * get a confirm because a keyboard switch is easy to trigger by accident.
   */
  private async cycleModel(step: 1 | -1): Promise<void> {
    const cur = this.getActiveSession();
    if (!cur) return;
    const sid = cur.handle.sessionId;
    let data: ModelsListResult;
    try {
      data = await rpc.modelsList(sid);
    } catch (err) {
      this.showToast(`Model list failed: ${formatError(err)}`, true);
      return;
    }
    const live = this.sessions.get(sid);
    if (!live) return;
    const sortedModels = sortActiveModels(data.models);
    const eff = resolveEffectiveModelPopoverSelection(data, live.handle.status);
    const target = cycleModelTarget(
      sortedModels,
      eff.providerId,
      eff.model,
      step,
    );
    if (!target) {
      this.showToast("No other models to switch to. Activate more in Providers -> Manage Models.");
      return;
    }
    await this.selectModelFromPopover(sid, data, target);
  }

  private mapServerDialog(serverDialog: string): void {
    if (serverDialog.trim().toLowerCase() === "btw") {
      const cur = this.getActiveSession();
      if (cur) {
        void this.handleBtwSubmission(cur, "", []);
      }
      return;
    }
    const target = serverDialogTarget(serverDialog);
    if (target === null) {
      this.showToast(`Dialog "${serverDialog}" is not available.`);
      return;
    }
    if (target === "screen") {
      this.showToast("Screen mode (/screen) applies to the terminal UI only.");
      return;
    }
    this.callbacks.openDialog(target);
  }

  private applyTheme(themeName: string): void {
    const normalized = themeName.trim().toLowerCase();
    if (normalized === "greyscale") {
      document.documentElement.setAttribute("data-sag-theme", "greyscale");
    } else {
      document.documentElement.removeAttribute("data-sag-theme");
    }
    this.terminalTab?.syncThemeAndFont();
  }

  /**
   * Opens or focuses the right-panel Terminal tab; if the terminal already has
   * focus, returns focus to the chat composer (matching VS Code / Cursor muscle memory).
   */
  public focusOrToggleTerminal(): void {
    if (
      this.rightPanel.isOpen() &&
      this.rightPanel.getActiveTabId() === TERMINAL_TAB_ID &&
      this.terminalTab.containsElement(document.activeElement)
    ) {
      this.composerInput.focus();
      return;
    }
    this.rightPanel.openSurfaceTab(TERMINAL_TAB_ID);
    this.terminalTab.focusActive();
  }

  /** Opens the Terminal tab and spawns a fresh shell (optionally in a subdirectory). */
  public openNewTerminal(cwdRel?: string): void {
    this.terminalTab.queueCreateInCwd(cwdRel);
    this.rightPanel.openSurfaceTab(TERMINAL_TAB_ID);
  }

  /**
   * Opens the Terminal tab and launches `command` in a fresh interactive PTY
   * so prompts like `sudo` receive passwords directly from the user.
   */
  public openNewTerminalWithCommand(command: string): void {
    this.terminalTab.runCommandInNewTerminal(command);
    this.rightPanel.openSurfaceTab(TERMINAL_TAB_ID);
  }

  private handleUpdateNeedsSudo(
    cur: SessionViewState,
    info: NonNullable<import("./types.ts").OpsInvokeResult["updateNeedsSudo"]>,
    opts?: { onError?: (msg: string) => void },
  ): void {
    const safeCmd = buildSudoUpdateCommand(info.targetPath);
    const copyCmd = safeCmd ?? "sudo sagittarius --self-update";
    const versionLabel = (info.version ?? "").trim() || "the latest update";
    const dirLabel = info.dir.trim() || info.targetPath;
    const msg = `No write permission for ${dirLabel}. Run \`${copyCmd}\` to install ${versionLabel}.`;
    opts?.onError?.(msg);

    const workspaceHostId = cur.handle.hostId ?? "";
    const canRun = canRunSudoUpdateInTerminal(info, {
      workspaceRoot: cur.handle.root,
      workspaceHostId,
      hostIsWindows: this.isHostWindows(workspaceHostId),
    });

    const actions: Array<{ label: string; onClick: () => void }> = [];
    if (canRun && safeCmd) {
      actions.push({
        label: "Run in Terminal (sudo)…",
        onClick: () => {
          void confirmAction({
            title: "Run elevated update in Terminal?",
            body: `This will open a new Terminal tab and run:\n\n${safeCmd}\n\nsudo will prompt for your password directly in the terminal.`,
            confirmLabel: "Run in Terminal",
          }).then((ok) => {
            if (!ok) return;
            const liveRoot = this.getActiveRoot();
            const liveHostId = this.getActiveHostId();
            const stillSameWorkspace = liveRoot === cur.handle.root && liveHostId === workspaceHostId;
            const stillCanRun = canRunSudoUpdateInTerminal(info, {
              workspaceRoot: liveRoot,
              workspaceHostId: liveHostId,
              hostIsWindows: this.isHostWindows(liveHostId),
            });
            if (!stillSameWorkspace || !stillCanRun) {
              this.showToast(
                "Active workspace changed before launching sudo update. Switch back to that workspace or copy the command instead.",
                true,
              );
              return;
            }
            this.openNewTerminalWithCommand(safeCmd);
          });
        },
      });
    }
    actions.push({
      label: "Copy command",
      onClick: () => {
        void rpc.copyText(copyCmd).then(
          () => this.showToast("Copied sudo update command to clipboard."),
          (copyErr) => this.showToast(`Copy failed: ${formatError(copyErr)}`, true),
        );
      },
    });
    this.showToast(msg, true, actions);
  }

  private handleTerminalWorkspaceActivity(): void {
    if (this.terminalActivityTimer !== null) {
      window.clearTimeout(this.terminalActivityTimer);
    }
    this.terminalActivityTimer = window.setTimeout(() => {
      this.terminalActivityTimer = null;
      if (this.rightPanel.isOpen()) {
        void this.fileTree.refreshAllExpanded();
        this.changesTab.refresh();
      }
      this.scheduleActiveEditorGutterRefresh();
    }, 350);
  }

  private mountSkeleton(): void {
    clearNode(this.rootEl);

    // Sidebar (<nav>)
    this.sidebarHostEl = el("div", {
      className: "px-3 pb-2 border-bottom border-secondary-subtle sag-no-drag",
    });
    this.sidebarListEl = el("div", {
      className: "sag-sidebar-scroll sag-no-drag",
    });
    const sidebar = el(
      "nav",
      {
        className: "sag-sidebar sag-titlebar-drag",
        attrs: { "aria-label": "Projects and sessions" },
      },
      [this.sidebarHostEl, this.sidebarListEl],
    );

    // Workspace (<header>, alerts, <main>, <footer>)
    this.topbarEl = el("header", {
      className:
        "sag-topbar sag-titlebar-drag d-flex flex-wrap align-items-center justify-content-between gap-2",
    });

    this.toastBannerEl = el("div", { attrs: { role: "alert" } });
    this.toastBannerEl.hidden = true;

    this.transcriptItemsEl = el("div", {
      attrs: { "aria-live": "polite" },
    });
    this.workingGlyphEl = el("span", {
      className: "sag-braille-glyph",
      attrs: { "aria-hidden": "true" },
    });
    this.workingTextEl = el("span");
    this.workingEl = el(
      "div",
      {
        className: "sag-working-row",
        attrs: { role: "status", "aria-live": "polite" },
      },
      [this.workingGlyphEl, this.workingTextEl],
    );
    this.workingEl.hidden = true;
    this.interactionsEl = el("div", {
      attrs: { "aria-live": "assertive" },
    });
    this.transcriptEl = el(
      "main",
      {
        id: "main-transcript",
        className: "sag-transcript",
        attrs: { tabindex: "-1" },
      },
      [this.transcriptItemsEl, this.workingEl, this.interactionsEl],
    );
    this.transcriptEl.addEventListener("wheel", (ev) => {
      if (ev.deltaY < 0) {
        this.autoFollowBottom = false;
        this.forceScrollBottom = false;
      }
    }, {
      passive: true,
    });
    this.transcriptEl.addEventListener("scroll", () => {
      this.onTranscriptScroll();
      this.hideBtwSelectionPill();
    }, {
      passive: true,
    });
    this.initBtwSelectionPill();

    // Composer footer
    this.completionsEl = el("div", {
      className: "sag-completions shadow",
      attrs: { role: "listbox", "aria-label": "Input completions" },
    });
    this.completionsEl.hidden = true;

    this.postureStripEl = el("div", { className: "sag-posture-strip" });
    this.postureStripEl.hidden = true;

    this.attachmentsEl = el("div", {
      className: "sag-attachments",
    });
    this.attachmentsEl.hidden = true;

    this.queuedEl = el("div", {
      className: "sag-queued",
      attrs: { role: "status", "aria-live": "polite" },
    });
    this.queuedEl.hidden = true;

    this.teamBarEl = el("div", {
      className: "sag-team-bar-slot",
      attrs: { role: "region", "aria-label": "Team Lead coordination" },
    });
    this.teamBarEl.hidden = true;

    const composerLabel = el("label", {
      className: "visually-hidden",
      text: "Prompt or slash command",
      attrs: { for: "composer-input" },
    });
    this.composerChipsEl = el("div", {
      className: "sag-composer-chips",
      attrs: { role: "list", "aria-label": "Active slash commands and skills" },
    });
    this.composerChipsEl.hidden = true;

    this.composerInput = el("textarea", {
      id: "composer-input",
      className: "sag-composer-textarea",
      attrs: {
        rows: "2",
        placeholder:
          "Ask Sagittarius, reference @file / @skill:, or run a /command (Enter to send, Shift+Enter for newline)",
      },
    });
    this.composerInput.addEventListener("input", () => {
      this.syncComposerHeight();
      this.noteActiveComposerChanged();
      this.onComposerInput();
    });
    this.composerInput.addEventListener("keydown", (ev) => {
      this.onComposerKeyDown(ev);
    });
    this.composerInput.addEventListener("paste", (ev) => {
      this.onComposerPaste(ev);
    });
    this.composerInput.addEventListener("blur", (ev) => {
      const nextFocus = ev.relatedTarget;
      if (nextFocus instanceof Node && this.completionsEl.contains(nextFocus)) {
        return;
      }
      this.completeSeq++;
      this.hideCompletions();
    });
    this.composerInput.addEventListener("click", () => {
      this.checkCompletionCaretBounds();
    });
    this.composerInput.addEventListener("keyup", (ev) => {
      if (
        ev.key === "ArrowLeft" ||
        ev.key === "ArrowRight" ||
        ev.key === "Home" ||
        ev.key === "End"
      ) {
        this.checkCompletionCaretBounds();
      }
    });

    this.composerBoxEl = el(
      "div",
      { className: "sag-composer-box", attrs: { "data-mode": "agent" } },
      [this.composerChipsEl, this.composerInput],
    );
    this.composerBoxEl.addEventListener("mousedown", (ev) => {
      const target = ev.target as HTMLElement | null;
      if (target && target.closest("button")) return;
      if (target !== this.composerInput) {
        ev.preventDefault();
        this.composerInput.focus();
      }
    });

    this.attachBtn = btn(
      "Attach",
      "btn btn-sm btn-outline-secondary",
      () => {
        this.onOpenAttachModal();
      },
      { title: "Attach images, PDFs, HTML, code, text, or binary files (max 5 MiB)" },
    );
    this.cancelBtn = el("button", {
      className: "btn btn-sm btn-outline-danger",
      text: CANCEL_LABEL_STOP,
      attrs: { type: "button", title: "Cancel active turn (Esc)" },
    });
    bindImmediatePress(this.cancelBtn, () => {
      void this.cancelActiveTurn();
    });
    this.cancelBtn.hidden = true;

    this.sendBtn = btn(
      "Send",
      "btn btn-sm sag-send-btn px-3",
      () => {
        void this.submitComposer();
      },
      { "data-mode": "agent" },
    );

    // Persistent bottom-bar controls patched in place during streaming.
    this.modePillRefs.clear();
    const modeGroup = el("div", {
      className: "sag-mode-pills",
      attrs: { role: "group", "aria-label": "Interaction mode" },
    });
    for (const m of ["agent", "plan", "ask", "debug", "team-lead"] as const) {
      const displayLabel = m === "team-lead" ? "lead" : m;
      const labelSpan = el("span", { text: displayLabel });
      const pendingSpan = el("span", { className: "sag-pending-pill", text: "Next" });
      pendingSpan.hidden = true;
      const pillBtn = el(
        "button",
        {
          className: "sag-mode-pill",
          attrs: {
            type: "button",
            "aria-pressed": m === "agent" ? "true" : "false",
            "data-mode": m,
          },
        },
        [labelSpan, pendingSpan],
      );
      pillBtn.addEventListener("click", () => {
        this.closePopover();
        const cur = this.getActiveSession();
        if (cur?.pendingOpLabel) {
          this.showToast("Wait for the current operation to finish.");
          return;
        }
        void this.invokeSlashOp("mode", m);
      });
      this.modePillRefs.set(m, { btn: pillBtn, labelSpan, pendingSpan });
      modeGroup.appendChild(pillBtn);
    }

    this.modelOrchSpan = el("span", { className: "sag-orch-pill" }, [
      createOrchestratorIconSvg(),
      el("span", { text: "Orchestrator" }),
    ]);
    this.modelOrchSpan.hidden = true;
    this.modelNameSpan = el("span", {
      className: "sag-trigger-model-name",
      text: "Select Model",
    });
    this.modelEffortSpan = el("span", { className: "sag-trigger-sub" });
    this.modelEffortSpan.hidden = true;
    this.modelPendingSpan = el("span", { className: "sag-pending-pill", text: "Next" });
    this.modelPendingSpan.hidden = true;
    const modelCaretSpan = el("span", {
      className: "sag-trigger-caret",
      text: "⌄",
      attrs: { "aria-hidden": "true" },
    });
    this.modelTriggerBtn = el(
      "button",
      {
        className: "sag-quiet-trigger sag-trigger-model",
        title: "Select model and reasoning effort",
        attrs: {
          type: "button",
          "aria-haspopup": "menu",
          "aria-expanded": "false",
        },
      },
      [
        this.modelOrchSpan,
        this.modelNameSpan,
        this.modelEffortSpan,
        this.modelPendingSpan,
        modelCaretSpan,
      ],
    );
    this.modelTriggerBtn.addEventListener("click", (ev) => {
      ev.stopPropagation();
      this.togglePopover("model");
    });
    this.modelAnchorEl = el("div", { className: "sag-popover-anchor" }, [this.modelTriggerBtn]);

    this.promptLabelSpan = el("span", { text: "Programmer" });
    this.promptVariantSpan = el("span", { className: "sag-trigger-sub" });
    this.promptVariantSpan.hidden = true;
    this.promptPendingSpan = el("span", { className: "sag-pending-pill", text: "Next" });
    this.promptPendingSpan.hidden = true;
    const promptCaretSpan = el("span", {
      className: "sag-trigger-caret",
      text: "⌄",
      attrs: { "aria-hidden": "true" },
    });
    this.promptTriggerBtn = el(
      "button",
      {
        className: "sag-quiet-trigger sag-trigger-prompt",
        title: "System Prompt: Programmer (Normal)",
        attrs: {
          type: "button",
          "aria-haspopup": "menu",
          "aria-expanded": "false",
        },
      },
      [this.promptLabelSpan, this.promptVariantSpan, this.promptPendingSpan, promptCaretSpan],
    );
    this.promptTriggerBtn.addEventListener("click", (ev) => {
      ev.stopPropagation();
      this.togglePopover("prompt");
    });
    this.promptAnchorEl = el("div", { className: "sag-popover-anchor" }, [this.promptTriggerBtn]);

    this.yoloBtn = btn(
      "Yolo",
      "sag-yolo-pill",
      () => {
        this.closePopover();
        void this.toggleYolo();
      },
      {
        "aria-pressed": "false",
        title: "Toggle session yolo auto-approval (Alt+Y)",
      },
    );

    this.thinkingBtn = btn(
      "Thinking",
      "sag-thinking-pill",
      () => {
        this.closePopover();
        void this.toggleShowThinking();
      },
      {
        "aria-pressed": "false",
        title: "Toggle reasoning display (Ctrl+T)",
      },
    );

    this.metricsEl = el("div", {
      className: "sag-metrics-strip font-monospace",
    });

    const footerControls = el("div", { className: "sag-composer-controls" }, [
      modeGroup,
      this.modelAnchorEl,
      this.promptAnchorEl,
      this.yoloBtn,
      this.thinkingBtn,
    ]);
    this.statusFooterEl = el("div", { className: "sag-composer-bar" }, [
      footerControls,
      this.metricsEl,
    ]);
    this.statusFooterEl.hidden = true;

    const composerFooter = el(
      "footer",
      {
        className: "sag-composer-wrap",
        attrs: {
          "data-file-drop-target": "",
          "data-attach-drop": "true",
        },
      },
      [
        this.completionsEl,
        this.postureStripEl,
        this.teamBarEl,
        this.attachmentsEl,
        this.queuedEl,
        composerLabel,
        el("div", { className: "d-flex gap-2 align-items-end" }, [
          this.composerBoxEl,
          el("div", { className: "d-flex flex-column gap-1" }, [
            this.attachBtn,
            this.cancelBtn,
            this.sendBtn,
          ]),
        ]),
        this.statusFooterEl,
      ],
    );
    composerFooter.addEventListener("dragover", (ev) => {
      if (ev.dataTransfer?.types.includes("Files")) {
        ev.preventDefault();
        ev.dataTransfer.dropEffect = "copy";
      }
    });
    composerFooter.addEventListener("drop", (ev) => {
      const dropped = ev.dataTransfer?.files ? Array.from(ev.dataTransfer.files) : [];
      if (dropped.length > 0) {
        ev.preventDefault();
        if (isWailsNativeFileDropEnabled()) {
          return;
        }
        ev.stopPropagation();
        void this.attachBrowserFiles(dropped);
      }
    });

    this.loadingLabelEl = el("span", { className: "sag-loading-label", text: "Loading…" });
    this.loadingEl = el(
      "div",
      {
        className: "sag-loading",
        attrs: { role: "status", "aria-live": "polite", "aria-hidden": "true" },
      },
      [
        el("div", { className: "sag-loading-card" }, [
          el("span", { className: "sag-spinner", attrs: { "aria-hidden": "true" } }),
          this.loadingLabelEl,
        ]),
      ],
    );

    this.stickyPromptBarEl = el("div", {
      className: "sag-sticky-prompt",
      attrs: { role: "region", "aria-label": "Current turn prompt" },
    });
    this.stickyPromptBarEl.hidden = true;

    this.stickyPromptShowPillEl = el("button", {
      className: "sag-sticky-prompt-show-pill",
      text: "Prompt ▾",
      attrs: {
        type: "button",
        title: "Show current turn prompt bar",
        "aria-label": "Show current turn prompt bar",
      },
    });
    this.stickyPromptShowPillEl.hidden = true;
    bindImmediatePress(this.stickyPromptShowPillEl, () => {
      this.stickyPromptHidden = false;
      this.lastStickyPromptSig = "";
      this.schedulePersistUIState();
      this.syncTurnNavigation();
    });

    this.turnRailTooltipEl = el("div", {
      className: "sag-turn-rail-tooltip",
      attrs: { role: "tooltip" },
    });
    this.turnRailTooltipEl.hidden = true;

    this.turnRailEl = el("nav", {
      className: "sag-turn-rail",
      attrs: { "aria-label": "Conversation turns" },
    });
    this.turnRailEl.hidden = true;
    this.turnRailEl.addEventListener("mouseleave", () => {
      this.turnRailTooltipEl.hidden = true;
    });
    this.turnRailEl.addEventListener("keydown", (ev) => {
      this.handleTurnRailKeydown(ev);
    });

    this.jumpBottomBtnEl = el(
      "button",
      {
        className: "sag-jump-bottom-btn",
        attrs: {
          type: "button",
          "aria-label": "Jump to latest response",
          title: "Jump to latest response",
        },
      },
      [
        this.createDownArrowSvg(),
        el("span", { className: "sag-jump-bottom-pulse", attrs: { "aria-hidden": "true" } }),
      ],
    );
    bindImmediatePress(this.jumpBottomBtnEl, () => {
      this.scrollToLatestBottom();
    });

    this.transcriptStageEl = el("div", { className: "sag-transcript-stage" }, [
      this.stickyPromptBarEl,
      this.stickyPromptShowPillEl,
      this.turnRailEl,
      this.turnRailTooltipEl,
      this.transcriptEl,
      this.jumpBottomBtnEl,
    ]);

    const workspace = el("div", { className: "sag-workspace" }, [
      this.topbarEl,
      this.toastBannerEl,
      this.transcriptStageEl,
      composerFooter,
      this.loadingEl,
    ]);

    // Support drag-and-drop image attachments onto workspace.
    workspace.addEventListener("dragover", (ev) => {
      ev.preventDefault();
    });
    workspace.addEventListener("drop", (ev) => {
      ev.preventDefault();
      if (
        isWailsNativeFileDropEnabled() &&
        ev.target instanceof Element &&
        ev.target.closest("[data-file-drop-target]") !== null
      ) {
        return;
      }
      if (ev.dataTransfer?.files && ev.dataTransfer.files.length > 0) {
        void this.attachBrowserFiles(ev.dataTransfer.files);
      }
    });

    this.rootEl.append(sidebar, workspace);
    this.rightPanel = new RightPanel(this.rootEl, {
      isMac: this.isMac,
      onGeometryChange: () => {
        this.repositionPopoverSubmenu?.();
        this.ensureFileTreeLoadedForActiveWorkspace();
        this.scheduleActiveEditorGutterRefresh();
        this.refreshVisibleEditorMinimaps();
        this.schedulePersistUIState();
      },
      onVisibilityChange: (open) => {
        editorLsp.setPanelOpen(open);
        const alreadyLoaded =
          this.fileTreeLoadedWsKey !== "" &&
          this.fileTreeLoadedWsKey === this.syncedWorkspaceKey;
        this.ensureFileTreeLoadedForActiveWorkspace();
        this.syncFSWatch();
        if (open && alreadyLoaded && this.fsClient.getRef()) {
          this.handleWorkspaceWatchEvent({ type: "files_changed", overflow: true });
        } else if (open) {
          // Fresh tree load covers the explorer, but cached editors (e.g.
          // restored by a workspace switch while collapsed) still need a
          // disk re-check because external-change events were skipped.
          this.notifyAllFileEditors();
        }
      },
      onTabsChange: (snap) => {
        const wsKey = this.currentWorkspaceKey();
        if (wsKey) {
          const prevRel = this.lastActiveFileTabByWs.get(wsKey);
          const focusedActiveId = this.rightPanel.getActiveTabId();
          const nextRel = parseFileTabPath(focusedActiveId) ?? "";
          if (prevRel && prevRel !== nextRel) {
            this.autoSave.onTabDeactivated(wsKey, prevRel);
          }
          if (nextRel) {
            this.lastActiveFileTabByWs.set(wsKey, nextRel);
          } else {
            this.lastActiveFileTabByWs.delete(wsKey);
          }
          const prev = this.panelWorkspaces.get(wsKey);
          const nextState: WorkspacePanelState = {
            ...prev,
            openTabs: snap.openFilePaths,
            activeTab: snap.activeTabId,
            groups: snap.groups,
            splitRatio: snap.splitRatio,
            focusedGroup: snap.focusedGroup,
            lastUsed: Date.now(),
          };
          if (snap.layout) {
            nextState.layout = snap.layout;
          } else {
            delete nextState.layout;
          }
          this.panelWorkspaces.set(wsKey, nextState);
          this.schedulePersistUIState();
        }
        this.scheduleActiveEditorGutterRefresh();
        this.refreshVisibleEditorMinimaps();
        this.syncFSWatch();
      },
      onTabDisposed: (_id, ctrl) => {
        const wsKey = this.currentWorkspaceKey();
        if (wsKey && ctrl instanceof FileEditorTab) {
          const wsMap = this.workspaceFileEditors.get(wsKey);
          if (wsMap) {
            for (const [key, candidate] of wsMap) {
              if (candidate === ctrl) {
                wsMap.delete(key);
              }
            }
          }
          const docMap = this.workspaceFileDocs.get(wsKey);
          const doc = docMap?.get(ctrl.relPath);
          if (doc && doc.viewCount() === 0) {
            doc.dispose();
            docMap?.delete(ctrl.relPath);
          }
        }
        this.syncUnsavedEditorCount();
        this.syncFSWatch();
      },
      onTabMoved: (_tabId, fromGroup, toGroup, ctrl) => {
        const wsKey = this.currentWorkspaceKey();
        if (wsKey && ctrl instanceof FileEditorTab) {
          const wsMap = this.workspaceFileEditors.get(wsKey);
          if (wsMap) {
            const oldKey = `${fromGroup}:${ctrl.relPath}`;
            if (wsMap.get(oldKey) === ctrl) {
              wsMap.delete(oldKey);
            }
            wsMap.set(`${toGroup}:${ctrl.relPath}`, ctrl);
          }
        }
      },
      onBuildFileController: (relPath, group) => {
        const ref = this.fsClient.getRef();
        const wsKey = this.currentWorkspaceKey();
        if (!ref || !wsKey) return null;
        return this.getOrCreateWorkspaceFileEditor(wsKey, ref, relPath, group);
      },
      onPlanTabsChange: (openPlanIds, activePlanId) => {
        if (!this.activeSessionId) return;
        const entry = this.sessionDocTabs.get(this.activeSessionId);
        if (entry) {
          const keep = new Set(openPlanIds);
          entry.tabs = entry.tabs.filter((t) => keep.has(t.id));
          entry.activeId = activePlanId;
        }
      },
      onBtwTabsChange: (openBtwIds, activeBtwId) => {
        if (!this.activeSessionId) return;
        this.recordParentBtwTabState(this.activeSessionId, openBtwIds, activeBtwId);
      },
      onRequestNewSideQuestion: () => {
        if (!this.activeSessionId) return;
        this.openNewDraftSideQuestion(this.activeSessionId);
      },
      getSessionSideQuestions: () => this.getSessionSideQuestionSummaries(this.activeSessionId),
      onOpenSideQuestion: (sessionId) => {
        void this.openSideQuestionById(sessionId);
      },
      onRequestQuickOpen: () => {
        void this.handleMenuAction("quick-open");
      },
      onRequestNewFile: (parentDirRel) => {
        void this.explorerActions.requestNewItem(parentDirRel, "file");
      },
      onRequestNewUntitledFile: () => {
        this.createUntitledBuffer();
      },
      onOpenRecentFile: (relPath, pin) => {
        this.openWorkspaceFile(relPath, pin);
      },
      onRevealInTree: (relPath) => {
        this.rightPanel.setCollapsed(false);
        this.rightPanel.setTreeHidden(false);
        void this.fileTree.revealPath(relPath);
      },
      onCopyActivePath: (relative) => {
        void this.copyActiveTabPath(relative);
      },
      onToggleWordWrap: () => {
        this.getActiveFileEditor()?.toggleWordWrap();
      },
      onOpenRecentlyDeleted: () => {
        this.explorerActions.openRecentlyDeleted();
      },
      onRefreshWorkspace: () => {
        void this.fileTree.refreshAllExpanded();
      },
    });
    this.changesTab = new ChangesTab({
      isPanelOpen: () => this.rightPanel.isOpen(),
      isFileDirty: (relPath) => {
        const wsKey = this.currentWorkspaceKey();
        if (!wsKey) return false;
        const doc = this.workspaceFileDocs.get(wsKey)?.get(relPath);
        return Boolean(doc?.isDirtyBuffer());
      },
      onOpenFile: (relPath, line) => {
        this.openWorkspaceFile(relPath, true, line);
      },
      onBadgeCountChange: (count) => {
        this.rightPanel.setChangesBadgeCount(count);
      },
      onShowToast: (message, isError) => {
        this.showToast(message, Boolean(isError));
      },
    });
    this.rightPanel.setChangesController(this.changesTab);
    this.terminalTab = new TerminalTab({
      isMac: this.isMac,
      onShowToast: (message) => this.showToast(message),
      onPromptRename: (currentTitle) =>
        promptInput({
          title: "Rename Terminal",
          label: "Terminal name",
          initial: currentTitle,
          confirmLabel: "Rename",
          maxLength: 64,
        }),
      onWorkspaceShellActivity: () => this.handleTerminalWorkspaceActivity(),
    });
    this.rightPanel.setTerminalController(this.terminalTab);
    this.fsClient = new WorkspaceFSClient({
      getTrackedPaths: () => this.collectTrackedFSPaths(),
      isPanelVisible: () => this.rightPanel.isOpen(),
      onStatBatch: (ref, res) => this.handleFSStatBatch(ref, res),
    });
    this.fileTree = new FileTree(this.rightPanel.getTreeSlot(), this.fsClient, {
      isMac: this.isMac,
      onOpenFile: (relPath, pin) => {
        this.openWorkspaceFile(relPath, pin);
      },
      onExpandedChange: (expandedPaths) => {
        const wsKey = this.currentWorkspaceKey();
        if (!wsKey) return;
        const prev = this.panelWorkspaces.get(wsKey);
        this.panelWorkspaces.set(wsKey, {
          ...prev,
          expanded: expandedPaths,
          lastUsed: Date.now(),
        });
        this.schedulePersistUIState();
        this.syncFSWatch();
      },
      onContextMenu: (ev, targetPath, selectedRoots) => {
        this.explorerActions.openContextMenu(ev, targetPath, selectedRoots);
      },
      onRequestNewItem: (parentDirRel, kind) => {
        void this.explorerActions.requestNewItem(parentDirRel, kind);
      },
      onRequestRename: (relPath) => {
        void this.explorerActions.requestRename(relPath);
      },
      onRequestDelete: (selectedRoots) => {
        void this.explorerActions.requestDelete(selectedRoots);
      },
      onInternalDrop: (sources, destDirRel, copy) => {
        this.explorerActions.handleInternalDrop(sources, destDirRel, copy);
      },
      onClipboardAction: (action, targetDirRel, selectedRoots) => {
        this.explorerActions.handleClipboard(action, targetDirRel, selectedRoots);
      },
      onCopyPathShortcut: (relative) => {
        this.explorerActions.copySelectedPath(relative);
      },
      onRevealShortcut: () => {
        this.explorerActions.revealSelectedLocal();
      },
      onDirsRefreshed: () => {
        this.quickOpen?.invalidateCache();
      },
    });
    this.explorerActions = new ExplorerActionsController({
      rootEl: this.rootEl,
      isMac: this.isMac,
      clientOS: this.detectClientOS(),
      rightPanel: this.rightPanel,
      fileTree: this.fileTree,
      fsClient: this.fsClient,
      getWorkspaceKey: () => this.currentWorkspaceKey(),
      getWorkspaceLabel: () => {
        const root = this.getActiveRoot();
        return root ? formatProjectLabel(root, this.userHome) : "Workspace";
      },
      isWindowsTargetHost: () => this.isTargetHostWindows(),
      openFile: (relPath, pin) => this.openWorkspaceFile(relPath, pin),
      insertPathsIntoChat: (relPaths) => this.insertAtMentionsIntoComposer(relPaths),
      onRevealLocal: (relPath) => {
        void this.revealWorkspacePathLocal(relPath);
      },
      onOpenExternalLocal: (relPath) => {
        void this.openWorkspacePathExternalLocal(relPath);
      },
      onOpenInTerminal: (dirRel) => {
        this.openNewTerminal(dirRel || undefined);
      },
      onDownloadPaths: (relPaths) => {
        void this.downloadWorkspacePaths(relPaths);
      },
      onRemapWorkspacePaths: (wsKey, fromRel, toRel) => {
        this.remapWorkspaceFileEditors(wsKey, fromRel, toRel);
      },
      onToast: (msg, isErr, err) =>
        this.showPermissionAwareToast(msg, Boolean(isErr), err, {
          root: this.getActiveRoot(),
          hostId: this.getActiveHostId(),
          reopenOnSuccess: true,
        }),
    });
    this.quickOpen = new QuickOpenController({
      fsClient: this.fsClient,
      isMac: this.isMac,
      getWorkspaceLabel: () => {
        const root = this.getActiveRoot();
        return root ? formatProjectLabel(root, this.userHome) : "Workspace";
      },
      getRecents: () => {
        const wsKey = this.currentWorkspaceKey();
        return wsKey ? (this.panelWorkspaces.get(wsKey)?.recents ?? []) : [];
      },
      onOpenFile: (relPath, pin) => this.openWorkspaceFile(relPath, pin),
      onRevealInTree: (relPath) => {
        this.rightPanel.setCollapsed(false);
        this.rightPanel.setTreeHidden(false);
        void this.fileTree.revealPath(relPath);
      },
      onToast: (msg, isErr) => this.showToast(msg, Boolean(isErr)),
    });
  }

  private bindGlobalShortcuts(): void {
    document.addEventListener(
      "mousedown",
      (ev) => {
        if (!this.openPopover) return;
        const target = ev.target;
        if (target instanceof Element && target.closest(".sag-popover-anchor")) {
          return;
        }
        this.closePopover();
      },
      true,
    );

    // If a native menu accelerator already handled Undo/Redo within 150ms,
    // block the trailing WebView keydown before CodeMirror or <textarea> runs a second undo.
    window.addEventListener(
      "keydown",
      (ev) => {
        if (ev.target instanceof Element && ev.target.closest(".sag-terminal-xterm") !== null) {
          return;
        }
        const rawAction = shortcutAction(
          {
            key: ev.key,
            code: ev.code,
            metaKey: ev.metaKey,
            ctrlKey: ev.ctrlKey,
            altKey: ev.altKey,
            shiftKey: ev.shiftKey,
            altGraph: ev.getModifierState("AltGraph"),
          },
          this.isMac,
          false,
        );
        if (
          !ev.repeat &&
          (rawAction === "edit-undo" || rawAction === "edit-redo") &&
          this.shortcutDeduper.consumeRecentFrom(rawAction, "menu", Date.now())
        ) {
          ev.preventDefault();
          ev.stopPropagation();
        }
      },
      true,
    );

    window.addEventListener("keydown", (ev) => {
      const t = ev.target;
      const inXterm = t instanceof Element && t.closest(".sag-terminal-xterm") !== null;
      const inTextField =
        t instanceof HTMLTextAreaElement ||
        t instanceof HTMLInputElement ||
        (t instanceof HTMLElement && t.isContentEditable);
      const keyDesc = {
        key: ev.key,
        code: ev.code,
        metaKey: ev.metaKey,
        ctrlKey: ev.ctrlKey,
        altKey: ev.altKey,
        shiftKey: ev.shiftKey,
        altGraph: ev.getModifierState("AltGraph"),
      };
      // Interactive shells own Ctrl+C/D/Z/R/L/B/T/W/P/N, Alt+keys, and Escape.
      // Only allow explicit escape chords out of the focused xterm viewport.
      if (inXterm && !isTerminalEscapeShortcut(keyDesc, this.isMac)) {
        return;
      }
      if (inTextField) {
        const rawAction = shortcutAction(keyDesc, this.isMac, false);
        if (rawAction === "edit-undo" || rawAction === "edit-redo") {
          // Record the keypress so a trailing native menu event will not double-apply Undo/Redo.
          this.shortcutDeduper.record(rawAction, Date.now(), "keydown");
        }
      }
      if (ev.defaultPrevented) {
        return;
      }
      const action = shortcutAction(keyDesc, this.isMac, inTextField);
      if (action) {
        if (document.querySelector("dialog[open]") && !isModalSafeShortcutAction(action)) {
          return;
        }
        ev.preventDefault();
        void this.handleMenuAction(action, "keydown");
        return;
      }
      if (
        (this.isMac ? ev.metaKey && !ev.ctrlKey : ev.ctrlKey && !ev.metaKey) &&
        !ev.altKey &&
        !ev.shiftKey &&
        ev.key.toLowerCase() === "w" &&
        !document.querySelector("dialog[open]") &&
        this.rightPanel.containsFocus()
      ) {
        ev.preventDefault();
        void this.rightPanel.requestCloseTab();
        return;
      }
      if (!inTextField && !document.querySelector("dialog[open]")) {
        const cur = this.getActiveSession();
        const pending = cur ? pendingPlanItem(cur.items) : null;
        if (
          cur &&
          !cur.handle.status.leasedBy?.leadBusy &&
          !cur.handle.status.projectLockedBy &&
          pending?.kind === "plan" &&
          this.composerChips.length === 0 &&
          shouldShortcutProceed(
            ev,
            this.isMac,
            this.composerInput.value,
            true,
            this.effectivePlanBusyId(cur),
          )
        ) {
          ev.preventDefault();
          void this.respondToPlan(cur.handle.sessionId, pending.plan.path, "proceed");
          return;
        }
      }
      if (ev.key === "Escape" && !document.querySelector("dialog[open]")) {
        if (isIMEComposing(ev) || ev.repeat) return;
        if (this.btwSelectionPillEl && !this.btwSelectionPillEl.hidden) {
          this.hideBtwSelectionPill();
        }
        if (this.planExecMenuCleanup) {
          ev.preventDefault();
          this.closePlanExecModelMenu({ restoreFocus: true });
          return;
        }
        if (this.openPopover) {
          ev.preventDefault();
          this.closePopover({ restoreFocus: true });
          return;
        }
        if (!this.completionsEl.hidden) {
          this.hideCompletions();
          return;
        }
        const activePlanTab = this.getActivePlanViewer();
        if (activePlanTab?.cancelOpenEditor()) {
          ev.preventDefault();
          return;
        }
        if (this.fileTree.cancelInlineEdit()) {
          ev.preventDefault();
          return;
        }
        if (this.rightPanel.handleEscape()) {
          ev.preventDefault();
          return;
        }
        const cur = this.getActiveSession();
        const isPausing = cur?.handle.status.team?.pauseState === "pausing";
        if (
          cur &&
          !cur.handle.status.leasedBy?.teamTurnActive &&
          (cur.activeTurnId || cur.pendingOpLabel || isPausing)
        ) {
          ev.preventDefault();
          void this.cancelActiveTurn("escape");
        }
      }
    });
  }

  private scheduleRender(): void {
    if (this.renderQueued) return;
    this.renderQueued = true;
    window.requestAnimationFrame(() => {
      this.renderQueued = false;
      this.renderAll();
    });
  }

  private renderAll(): void {
    this.renderSidebar();
    this.renderTopbarAndBanners();
    this.renderTranscriptAndInteractions();
    this.syncActivePlanViewerStatus();
    this.renderComposerControls();
    this.syncSpinnerTimer();
    this.syncBgPollTimer();
  }

  /**
   * The daemon emits status on turn and settings changes, not when a
   * background process exits on its own, so the BG pill would stay stale
   * while the session is idle. Poll only while the pill is visible; the
   * timer stops as soon as the count reaches zero or the session changes.
   */
  private syncBgPollTimer(): void {
    const cur = this.getActiveSession();
    const wanted = (cur?.handle.status.runningBgProcs ?? 0) > 0;
    if (wanted && this.bgPollTimer === null) {
      this.bgPollTimer = window.setInterval(() => {
        const active = this.getActiveSession();
        if (!active) return;
        void rpc
          .bgProcList(active.handle.sessionId)
          .then((res) => this.noteBgProcs(active.handle.sessionId, res.processes))
          .catch(() => undefined); // transient; the next tick or status event retries
      }, BG_POLL_INTERVAL_MS);
    } else if (!wanted && this.bgPollTimer !== null) {
      window.clearInterval(this.bgPollTimer);
      this.bgPollTimer = null;
    }
  }

  /** Updates the BG pill count from a fresh bgproc/list result. */
  public noteBgProcs(sessionId: string, processes: readonly BgProcItem[]): void {
    const state = this.sessions.get(sessionId);
    if (!state) return;
    const running = processes.filter((p) => p.status === "running").length;
    if ((state.handle.status.runningBgProcs ?? 0) === running) return;
    state.handle.status = { ...state.handle.status, runningBgProcs: running };
    this.scheduleRender();
  }

  private resolveRemoteEndpointName(cur: SessionViewState): string {
    const hostId = (cur.handle.hostId ?? cur.handle.status.hostId ?? "").trim();
    if (!hostId) return "";
    const host = this.remoteHosts.find((h) => h.id === hostId);
    return host?.label?.trim() || hostId;
  }

  private syncSpinnerTimer(): void {
    const cur = this.getActiveSession();
    const active = Boolean(
      cur &&
        (cur.activeTurnId ||
          cur.pendingOpLabel ||
          isHostReconnectingState(cur.handle.status.hostState)),
    );
    if (active && this.spinnerTimer === null) {
      this.spinnerTimer = window.setInterval(() => {
        this.updateLiveSpinners();
      }, 80);
    } else if (!active && this.spinnerTimer !== null) {
      window.clearInterval(this.spinnerTimer);
      this.spinnerTimer = null;
    }
    this.updateLiveSpinners();
  }

  private updateLiveSpinners(nowMs = Date.now()): void {
    const greyscale =
      document.documentElement.getAttribute("data-sag-theme") === "greyscale";
    const frame = brailleSpinnerFrame(nowMs);
    const color = spinnerColorHex(nowMs, greyscale);

    for (const node of this.transcriptItemsEl.querySelectorAll(".sag-live-braille")) {
      node.textContent = frame;
      if (node instanceof HTMLElement) {
        node.style.color = color;
      }
    }
    for (const node of document.querySelectorAll<HTMLElement>(".sag-deadline")) {
      setTextIfChanged(node, formatDeadline(node.dataset["deadline"], nowMs));
    }
    this.renderCancelButton(this.getActiveSession());

    const cur = this.getActiveSession();
    const endpointName = cur ? this.resolveRemoteEndpointName(cur) : "";
    const indicator = resolveWorkingIndicator(cur, endpointName, nowMs);
    if (!indicator.visible) {
      this.workingEl.hidden = true;
      this.workingEl.classList.remove("is-error");
      return;
    }

    const wasHidden = this.workingEl.hidden;
    const shouldFollow = wasHidden && Boolean(this.transcriptEl) && this.autoFollowBottom;

    this.workingEl.classList.toggle("is-error", indicator.isError);
    if (indicator.spinning) {
      this.workingGlyphEl.textContent = frame;
      this.workingGlyphEl.style.color = color;
    } else {
      this.workingGlyphEl.textContent = "!";
      this.workingGlyphEl.style.color = "";
    }
    this.workingTextEl.textContent = indicator.text;
    this.workingEl.hidden = false;
    if (shouldFollow) {
      this.scrollTranscriptToBottom();
    }
  }

  private renderSidebar(): void {
    const connected = this.initInfo !== null && this.initInfo !== undefined;
    const daemonMeta = this.initInfo
      ? `Local (${this.initInfo.hostOS}/${this.initInfo.hostArch}) · daemon pid ${this.initInfo.daemon.pid} · ${this.initInfo.daemon.version}`
      : "Connecting to daemon…";
    const hostSig = JSON.stringify([
      connected ? 1 : 0,
      daemonMeta,
      this.windowSpec.kind,
      this.selectedHostFilter,
      this.remoteHosts.map((h) => [
        h.id,
        h.label ?? "",
        h.state ?? "",
        h.brainRemoteEnabled ? 1 : 0,
      ]),
    ]);
    if (hostSig !== this.lastSidebarHostSig) {
      this.lastSidebarHostSig = hostSig;
      clearNode(this.sidebarHostEl);
      const brandRow = el(
        "div",
        { className: "d-flex align-items-center justify-content-between gap-2" },
        [
          el("div", { className: "sag-brand", title: daemonMeta }, [
            el("span", {
              className: connected ? "sag-status-dot sag-status-dot-ok" : "sag-status-dot",
              attrs: { "aria-hidden": "true" },
            }),
            el("span", { className: "sag-brand-name sag-gradient-text", text: "Sagittarius" }),
          ]),
          ...(this.windowSpec.kind === "all"
            ? [
                btn(
                  "SSH…",
                  "btn btn-sm btn-link text-secondary text-decoration-none py-0 px-1 small",
                  () => this.openRemoteHostsDialog(),
                  { title: "Manage Remote SSH Hosts", "aria-label": "Manage Remote SSH Hosts" },
                ),
              ]
            : []),
        ],
      );
      this.sidebarHostEl.appendChild(brandRow);

      // Primary project actions and host filter sit at the top of the All-Projects
      // window only; single-project windows keep the sidebar focused on that repo.
      if (this.windowSpec.kind === "all") {
        this.sidebarHostEl.appendChild(
          el("div", { className: "d-flex gap-2 mt-2 mb-1" }, [
            btn(
              "Open Project",
              "btn btn-sm btn-outline-light flex-grow-1",
              () => {
                void this.pickAndOpenProject();
              },
              { title: "Open an existing project folder" },
            ),
            btn(
              "New...",
              "btn btn-sm btn-outline-secondary",
              () => {
                this.callbacks.openDialog("new-project");
              },
              { title: "Create a new workspace folder" },
            ),
            btn(
              "General",
              "btn btn-sm btn-outline-info",
              () => {
                void this.createGeneralSession(false);
              },
              { title: "Start a General chat without opening a project" },
            ),
          ]),
        );
      }

      if (this.windowSpec.kind === "all" && this.remoteHosts.length > 0) {
        const switcher = el("div", {
          className: "sag-host-switcher",
          attrs: { role: "group", "aria-label": "Filter workspaces by host" },
        });
        const makeChip = (filterVal: string, labelText: string, dotCls = ""): HTMLButtonElement => {
          const active = this.selectedHostFilter === filterVal;
          const chip = el(
            "button",
            {
              className: "sag-host-chip",
              attrs: {
                type: "button",
                "aria-pressed": active ? "true" : "false",
              },
            },
            [
              ...(dotCls
                ? [el("span", { className: dotCls, attrs: { "aria-hidden": "true" } })]
                : []),
              el("span", { className: "text-truncate", text: labelText }),
            ],
          );
          chip.addEventListener("click", () => {
            this.selectedHostFilter = filterVal;
            this.renderSidebar();
          });
          return chip;
        };
        switcher.append(makeChip("", "All"), makeChip("local", "Local"));
        for (const h of this.remoteHosts) {
          const badge = formatHostStateBadge(h.id, h.state, h.brainRemoteEnabled);
          switcher.appendChild(
            makeChip(h.id, h.label || h.id, badge ? badge.dotClass : "sag-status-dot"),
          );
        }
        this.sidebarHostEl.appendChild(switcher);
      }
    }

    const windowProjects = filterProjectsForWindow(this.projects, this.windowSpec);
    const filteredProjects = windowProjects.filter((p) => {
      if (this.windowSpec.kind === "project") return true;
      const hid = p.hostId ?? "";
      if (!this.selectedHostFilter) return true;
      if (this.selectedHostFilter === "local") return hid === "";
      return hid === this.selectedHostFilter;
    });

    if (filteredProjects.length === 0) {
      const emptySig = JSON.stringify(["empty", this.windowSpec.kind, this.selectedHostFilter]);
      if (emptySig === this.lastSidebarSig) {
        return;
      }
      this.lastSidebarSig = emptySig;
      clearNode(this.sidebarListEl);
      const isRemoteFilter = Boolean(this.selectedHostFilter && this.selectedHostFilter !== "local");
      this.sidebarListEl.appendChild(
        el("div", { className: "px-2 py-3" }, [
          el("p", {
            className: "text-secondary small mb-2",
            text: isRemoteFilter
              ? `No remote workspaces opened on ${this.selectedHostFilter} yet.`
              : "No workspaces opened yet. Click Open Project to begin.",
          }),
          ...(isRemoteFilter
            ? [
                btn("Browse Remote Folder…", "btn btn-sm btn-outline-info", () => {
                  this.openRemoteBrowseDialog(this.selectedHostFilter);
                }),
              ]
            : []),
        ]),
      );
      return;
    }

    const sortedProjects = [...filteredProjects].sort((a, b) => {
      const ha = a.hostId ?? "";
      const hb = b.hostId ?? "";
      if (ha !== hb) {
        if (!ha) return -1;
        if (!hb) return 1;
        return ha.localeCompare(hb);
      }
      if (Boolean(a.general) !== Boolean(b.general)) {
        return a.general ? -1 : 1;
      }
      return a.root.localeCompare(b.root);
    });

    const isProjectScopedWindow = this.windowSpec.kind === "project";
    const sidebarNowMs = Date.now();
    const projectSigEntries: unknown[] = [];
    for (const proj of sortedProjects) {
      const projHostId = proj.hostId ?? "";
      const hostKey = hostCollapseKey(projHostId);
      const hostMeta = projHostId ? this.remoteHosts.find((h) => h.id === projHostId) : undefined;
      const hostCollapsed =
        !isProjectScopedWindow && this.remoteHosts.length > 0 && this.collapsedHosts.has(hostKey);
      const projKey = projectWorkspaceKey(projHostId, proj.root);
      if (hostCollapsed) {
        projectSigEntries.push([projKey, hostMeta?.label ?? "", 1]);
        continue;
      }
      const sortedAll = sortSessionsNewestFirst(
        this.sessionSummaries.filter(
          (s) => (s.hostId ?? "") === projHostId && s.root === proj.root,
        ),
      );
      const showArchived = this.showArchivedProjects.has(projKey);
      const { visible: sorted, archivedCount, activeCount } = filterProjectSessions(
        sortedAll,
        showArchived,
        this.activeSessionId,
      );
      const collapsed = !isProjectScopedWindow && this.collapsedProjects.has(projKey);
      const isExpanded = this.expandedProjectLists.has(projKey);
      const visible = collapsed
        ? []
        : (() => {
            const list = isExpanded ? [...sorted] : sorted.slice(0, 12);
            if (!isExpanded && sorted.length > 12 && this.activeSessionId) {
              const activeHidden = sorted
                .slice(12)
                .find((s) => s.sessionId === this.activeSessionId);
              if (activeHidden) list.push(activeHidden);
            }
            return list;
          })();
      const cachedWsBranch = this.workspaceBranchCache.get(projKey);
      const sessionSigRows = visible.map((s) => {
        const localState = this.sessions.get(s.sessionId);
        const subParts = formatSessionSubtitleParts(s, sidebarNowMs);
        let displayBranch = subParts.branch;
        if (s.live) {
          const liveStatusBranch = localState?.handle.status.branch ?? "";
          if (liveStatusBranch) {
            displayBranch = liveStatusBranch;
          } else if (cachedWsBranch?.isRepo && cachedWsBranch.branch) {
            displayBranch = cachedWsBranch.branch;
          }
        }
        const isLeadRow = localState
          ? Boolean(localState.handle.isTeamLead || localState.handle.status.team || localState.handle.mode === "team-lead")
          : Boolean(s.isTeamLead);
        const leasedBySid = localState
          ? (localState.handle.status.leasedBy?.leadSessionId ?? localState.handle.leasedBySessionId ?? "")
          : (s.leasedBySessionId ?? "");
        const memberTag = localState
          ? (localState.handle.status.leasedBy?.memberName ?? localState.handle.teamMemberName ?? "")
          : (s.teamMemberName ?? "");
        const effPendingCount = localState
          ? mergeEffectivePendingInteractions(
              s.sessionId,
              localState.pendingInteractions,
              localState.handle.status.team?.pendingConfirms,
            ).length
          : 0;
        const isGChatRow = localState
          ? Boolean(localState.handle.status.googleChatBridged ?? localState.handle.googleChatBridged)
          : Boolean(s.googleChatBridged);
        return [
          s.sessionId,
          s.recordId ?? "",
          s.title ?? "",
          s.live ? 1 : 0,
          s.sessionId === this.activeSessionId ? 1 : 0,
          localState?.activeTurnId ? 1 : 0,
          s.temporary || localState?.handle.status.temporary ? 1 : 0,
          s.archived ? 1 : 0,
          computeSessionDotState(s, localState),
          effPendingCount,
          isLeadRow ? 1 : 0,
          leasedBySid,
          memberTag,
          isGChatRow ? 1 : 0,
          displayBranch,
          subParts.model,
          subParts.date,
        ];
      });
      projectSigEntries.push([
        projKey,
        hostMeta?.label ?? "",
        0,
        collapsed ? 1 : 0,
        showArchived ? 1 : 0,
        isExpanded ? 1 : 0,
        archivedCount,
        activeCount,
        sorted.length,
        sessionSigRows,
      ]);
    }

    const sidebarSig = JSON.stringify([
      this.windowSpec.kind,
      this.windowSpec.root ?? "",
      this.windowSpec.hostId ?? "",
      this.selectedHostFilter,
      this.userHome,
      this.remoteHosts.length > 0 ? 1 : 0,
      projectSigEntries,
    ]);
    if (sidebarSig === this.lastSidebarSig) {
      return;
    }
    this.lastSidebarSig = sidebarSig;

    clearNode(this.sidebarListEl);
    let lastGroupHost = "__none__";
    for (const proj of sortedProjects) {
      const projHostId = proj.hostId ?? "";
      const hostKey = hostCollapseKey(projHostId);
      if (!isProjectScopedWindow && this.remoteHosts.length > 0 && projHostId !== lastGroupHost) {
        const isFirstHostGroup = lastGroupHost === "__none__";
        lastGroupHost = projHostId;
        const hostMeta = projHostId ? this.remoteHosts.find((h) => h.id === projHostId) : undefined;
        const groupTitle = projHostId
          ? `SSH · ${hostMeta?.label || projHostId}`
          : "Local";
        const hostCollapsed = this.collapsedHosts.has(hostKey);
        const hostProjectCount = sortedProjects.filter((p) => (p.hostId ?? "") === projHostId).length;
        const hostToggle = el(
          "button",
          {
            className: "sag-host-toggle",
            title: hostCollapsed ? `Show ${groupTitle}` : `Hide ${groupTitle}`,
            attrs: { type: "button", "aria-expanded": hostCollapsed ? "false" : "true" },
          },
          [
            el("span", {
              className: "sag-project-chevron",
              text: hostCollapsed ? "▸" : "▾",
              attrs: { "aria-hidden": "true" },
            }),
            el("span", { className: "text-truncate", text: groupTitle }),
            el("span", { className: "sag-project-count", text: `(${hostProjectCount})` }),
          ],
        );
        hostToggle.addEventListener("click", () => {
          this.toggleHostCollapsed(hostKey);
        });
        const groupHeader = el(
          "div",
          {
            className: isFirstHostGroup
              ? "sag-host-section-label"
              : "sag-host-section-label sag-host-section-sep",
          },
          [
            hostToggle,
            ...(projHostId
              ? [
                  btn(
                    "Browse…",
                    "btn btn-sm btn-link text-info text-decoration-none p-0 small",
                    () => this.openRemoteBrowseDialog(projHostId),
                  ),
                ]
              : []),
          ],
        );
        this.sidebarListEl.appendChild(groupHeader);
      }
      if (!isProjectScopedWindow && this.remoteHosts.length > 0 && this.collapsedHosts.has(hostKey)) {
        continue;
      }

      const projKey = projectWorkspaceKey(projHostId, proj.root);
      const sortedAll = sortSessionsNewestFirst(
        this.sessionSummaries.filter(
          (s) => (s.hostId ?? "") === projHostId && s.root === proj.root,
        ),
      );
      const showArchived = this.showArchivedProjects.has(projKey);
      const { visible: sorted, archivedCount, activeCount } = filterProjectSessions(
        sortedAll,
        showArchived,
        this.activeSessionId,
      );
      const collapsed = !isProjectScopedWindow && this.collapsedProjects.has(projKey);
      const projLabel = proj.general
        ? "General"
        : formatProjectLabel(proj.root, projHostId ? "" : this.userHome);
      const projTooltip = proj.general ? "General chats (no project)" : projKey;

      const headerLabelNode: HTMLElement = isProjectScopedWindow
        ? el(
            "div",
            {
              className: "sag-project-toggle",
              title: projTooltip,
            },
            [
              el("span", {
                className: "fw-semibold small text-truncate",
                text: projLabel,
              }),
              el("span", {
                className: "sag-project-count",
                text: `(${activeCount})`,
              }),
            ],
          )
        : (() => {
            const toggleBtn = el(
              "button",
              {
                className: "sag-project-toggle",
                title: projTooltip,
                attrs: {
                  type: "button",
                  "aria-expanded": collapsed ? "false" : "true",
                },
              },
              [
                el("span", {
                  className: "sag-project-chevron",
                  text: collapsed ? "▸" : "▾",
                  attrs: { "aria-hidden": "true" },
                }),
                el("span", {
                  className: "fw-semibold small text-truncate",
                  text: projLabel,
                }),
                el("span", {
                  className: "sag-project-count",
                  text: `(${activeCount})`,
                }),
              ],
            );
            toggleBtn.addEventListener("click", () => {
              this.toggleProjectCollapsed(projKey);
            });
            return toggleBtn;
          })();
      headerLabelNode.addEventListener("contextmenu", (ev) => {
        ev.preventDefault();
        this.openProjectMenu(headerLabelNode, proj.root, projHostId, projLabel, archivedCount, {
          x: ev.clientX,
          y: ev.clientY,
        });
      });

      const header = el("div", { className: "sag-project-header" }, [
        headerLabelNode,
        btn(
          "+ New",
          "btn btn-sm btn-link text-info text-decoration-none py-0 px-1 flex-shrink-0",
          () => {
            void this.createNewSession(proj.root, projHostId);
          },
          { "aria-label": `New session in ${projLabel}` },
        ),
        this.rowMenuButton(`Project actions for ${projLabel}`, (anchor) => {
          this.openProjectMenu(anchor, proj.root, projHostId, projLabel, archivedCount);
        }),
      ]);

      const sectionChildren: HTMLElement[] = [header];
      if (!collapsed) {
        if (archivedCount > 0) {
          sectionChildren.push(
            btn(
              showArchived
                ? `Hide archived (${archivedCount})`
                : `Show archived (${archivedCount})`,
              "sag-archived-toggle",
              () => {
                this.toggleShowArchived(projKey);
              },
              {
                "aria-pressed": showArchived ? "true" : "false",
                title: showArchived
                  ? "Hide archived chats in this project"
                  : "Show archived chats in this project",
              },
            ),
          );
        }
        const isExpanded = this.expandedProjectLists.has(projKey);
        const visible = isExpanded ? [...sorted] : sorted.slice(0, 12);
        if (!isExpanded && sorted.length > 12 && this.activeSessionId) {
          const activeHidden = sorted
            .slice(12)
            .find((s) => s.sessionId === this.activeSessionId);
          if (activeHidden) {
            visible.push(activeHidden);
          }
        }

        const list = el("div", { className: "sag-project-sessions d-flex flex-column gap-1" });
        for (const s of visible) {
          const isCurrent = s.sessionId === this.activeSessionId;
          const localState = this.sessions.get(s.sessionId);
          const isBusy = Boolean(localState?.activeTurnId);
          const isTemp = Boolean(s.temporary || localState?.handle.status.temporary);
          const isArchived = Boolean(s.archived);
          const titleText = s.title || (isTemp ? "Temporary chat" : "New chat");
          const subParts = formatSessionSubtitleParts(s);
          const dotState = computeSessionDotState(s, localState);

          let dotEl: HTMLElement;
          if (dotState === "disconnected") {
            dotEl = el("span", {
              className: "text-secondary small",
              text: "○",
              attrs: { "aria-hidden": "true" },
            });
          } else {
            const dotClass =
              dotState === "working"
                ? "sag-live-dot sag-dot-working"
                : dotState === "paused"
                  ? "sag-live-dot sag-dot-paused"
                  : dotState === "waiting"
                    ? "sag-live-dot sag-dot-waiting"
                    : dotState === "error"
                      ? "sag-live-dot sag-dot-error"
                      : "sag-live-dot sag-dot-done";
            const baseDotTitle =
              dotState === "working"
                ? "Working"
                : dotState === "paused"
                  ? "Paused — ready to resume"
                  : dotState === "waiting"
                    ? "Waiting for your input"
                    : dotState === "error"
                      ? "Last turn ended with an error"
                      : "Connected and ready";
            dotEl = el("span", {
              className: dotClass,
              title: isTemp
                ? `${baseDotTitle} (temporary chat, deleted when closed)`
                : baseDotTitle,
              attrs: { "aria-hidden": "true" },
            });
          }

          const titleRowChildren: HTMLElement[] = [
            dotEl,
            el("span", {
              className: isTemp
                ? "sag-session-title small text-truncate fst-italic"
                : "sag-session-title small text-truncate",
              text: isBusy ? `${titleText} (running)` : titleText,
            }),
          ];
          const isLeadRow = localState
            ? Boolean(localState.handle.isTeamLead || localState.handle.status.team || localState.handle.mode === "team-lead")
            : Boolean(s.isTeamLead);
          const leasedBySid = localState
            ? (localState.handle.status.leasedBy?.leadSessionId ?? localState.handle.leasedBySessionId ?? "")
            : (s.leasedBySessionId ?? "");
          const memberTag = localState
            ? (localState.handle.status.leasedBy?.memberName ?? localState.handle.teamMemberName ?? "")
            : (s.teamMemberName ?? "");
          if (isLeadRow) {
            titleRowChildren.push(
              el("span", {
                className: "sag-session-team-tag flex-shrink-0",
                text: "LEAD",
                title: "Team Lead session",
              }),
            );
          } else if (leasedBySid) {
            titleRowChildren.push(
              el("span", {
                className: "sag-session-member-tag text-truncate flex-shrink-0",
                text: memberTag ? `↳ ${memberTag}` : "↳ Team",
                title: "Controlled by Team Lead",
              }),
            );
          }
          const isGChatRow = localState
            ? Boolean(localState.handle.status.googleChatBridged ?? localState.handle.googleChatBridged)
            : Boolean(s.googleChatBridged);
          if (isGChatRow) {
            titleRowChildren.push(
              el("span", {
                className: "sag-session-gchat-tag flex-shrink-0",
                text: "GChat",
                title: "Connected to Google Chat 1:1 DM",
              }),
            );
          }
          const pendingCount = localState
            ? mergeEffectivePendingInteractions(
                s.sessionId,
                localState.pendingInteractions,
                localState.handle.status.team?.pendingConfirms,
              ).length
            : 0;
          if (pendingCount > 0) {
            titleRowChildren.push(
              el("span", {
                className: "sag-approval-tag ms-auto flex-shrink-0",
                text: pendingCount > 1 ? `Approval (${pendingCount})` : "Approval",
                title: "Waiting for your response",
              }),
            );
          }
          if (isArchived) {
            titleRowChildren.push(
              el("span", {
                className: pendingCount > 0 ? "sag-archived-tag flex-shrink-0" : "sag-archived-tag ms-auto flex-shrink-0",
                text: "Archived",
              }),
            );
          }

          const cachedWsBranch = this.workspaceBranchCache.get(projKey);
          let displayBranch = subParts.branch;
          if (s.live) {
            const liveStatusBranch = localState?.handle.status.branch ?? "";
            if (liveStatusBranch) {
              displayBranch = liveStatusBranch;
            } else if (cachedWsBranch?.isRepo && cachedWsBranch.branch) {
              displayBranch = cachedWsBranch.branch;
            }
          }

          const selectBtn = el(
            "button",
            {
              className: "sag-session-select-btn",
              attrs: {
                type: "button",
                ...(isCurrent ? { "aria-current": "true" } : {}),
              },
            },
            [el("div", { className: "d-flex align-items-center gap-2" }, titleRowChildren)],
          );
          selectBtn.addEventListener("click", () => {
            void this.resumeAndActivate(proj.root, s.sessionId, projHostId);
          });

          const cardContent: HTMLElement[] = [selectBtn];
          if (displayBranch || subParts.model || subParts.date) {
            const subChildren: HTMLElement[] = [];
            if (displayBranch) {
              const branchBtn = el(
                "button",
                {
                  className: "sag-session-branch-btn",
                  title: s.live
                    ? `Git branch: ${displayBranch} (click to switch branch in ${projLabel})`
                    : `Branch when chat ran: ${displayBranch} (click to switch branch in ${projLabel})`,
                  attrs: {
                    type: "button",
                    "aria-haspopup": "dialog",
                    "aria-expanded": "false",
                    "data-branch-anchor": `sidebar:${s.sessionId}`,
                  },
                },
                [
                  renderGitBranchIcon(11),
                  el("span", {
                    className: "sag-session-branch-name",
                    text: displayBranch,
                  }),
                ],
              );
              branchBtn.addEventListener("click", (ev) => {
                ev.stopPropagation();
                this.openWorkspaceBranchSwitcher(
                  branchBtn,
                  proj.root,
                  projHostId,
                  projLabel,
                  !s.live ? displayBranch : undefined,
                );
              });
              subChildren.push(branchBtn);
            }
            if (displayBranch && subParts.model) {
              subChildren.push(
                el("span", {
                  className: "sag-session-sub-sep",
                  text: "·",
                  attrs: { "aria-hidden": "true" },
                }),
              );
            }
            if (subParts.model) {
              subChildren.push(
                el("span", {
                  className: "sag-session-sub-meta",
                  text: subParts.model,
                }),
              );
            }
            if (subParts.date) {
              subChildren.push(
                el("span", {
                  className: "sag-session-sub-date",
                  text: subParts.date,
                }),
              );
            }
            cardContent.push(
              el(
                "div",
                { className: "sag-session-sub text-secondary small font-monospace" },
                subChildren,
              ),
            );
          }

          const rowCard = el(
            "div",
            {
              className: isArchived
                ? "sag-session-card sag-session-archived flex-grow-1"
                : "sag-session-card flex-grow-1",
              title: `${titleText} (${s.sessionId})`,
              attrs: {
                ...(isCurrent ? { "data-current": "true" } : {}),
              },
            },
            cardContent,
          );
          rowCard.addEventListener("contextmenu", (ev) => {
            ev.preventDefault();
            this.openSessionMenu(rowCard, proj.root, projHostId, s, {
              x: ev.clientX,
              y: ev.clientY,
            });
          });

          const rowWrap = el("div", { className: "sag-session-row d-flex align-items-center gap-1" }, [
            rowCard,
            this.rowMenuButton(`Actions for ${titleText}`, (anchor) => {
              this.openSessionMenu(anchor, proj.root, projHostId, s);
            }),
          ]);
          list.appendChild(rowWrap);
        }
        if (sorted.length > 12) {
          list.appendChild(
            btn(
              isExpanded ? "Show recent 12" : `Show all (${sorted.length})`,
              "sag-show-more-btn",
              () => {
                if (this.expandedProjectLists.has(projKey)) {
                  this.expandedProjectLists.delete(projKey);
                } else {
                  this.expandedProjectLists.add(projKey);
                }
                this.renderSidebar();
              },
            ),
          );
        }
        sectionChildren.push(list);
      }

      this.sidebarListEl.appendChild(
        el("section", { className: "sag-project-group" }, sectionChildren),
      );
    }
  }

  /** Builds the "⋯" trigger shared by session rows and project headers. */
  private rowMenuButton(label: string, open: (anchor: HTMLElement) => void): HTMLButtonElement {
    const trigger = btn(
      "⋯",
      "sag-row-menu-trigger btn btn-sm btn-link text-secondary text-decoration-none px-1 py-0 flex-shrink-0",
      (ev) => {
        ev.stopPropagation();
        open(trigger);
      },
      { "aria-label": label, title: label, "aria-haspopup": "menu", "aria-expanded": "false" },
    );
    return trigger;
  }

  /**
   * Resolves a live daemon sessionId for a sidebar row: returns s.sessionId
   * directly when already live, or resumes it on the daemon without stealing
   * focus from the user's currently active chat.
   */
  private async ensureMenuSessionId(
    root: string,
    hostId: string,
    s: SessionSummary,
  ): Promise<string | null> {
    if (s.live) return s.sessionId;
    try {
      const handle = await this.withRemoteBinaryCheck(() =>
        rpc.sessionResume({
          root,
          ref: s.sessionId,
          ...(hostId ? { hostId } : {}),
        }),
      );
      return handle.sessionId || null;
    } catch (err) {
      if (err instanceof RemoteSkewCancelled) return null;
      this.showToast(`Resume failed: ${formatError(err)}`, true);
      return null;
    }
  }

  private openSessionMenu(
    anchor: HTMLElement,
    root: string,
    hostId: string,
    s: SessionSummary,
    pos?: RowMenuPosition,
  ): void {
    const localState = this.sessions.get(s.sessionId);
    const isTemp = Boolean(s.temporary || localState?.handle.status.temporary);
    const title = s.title || (isTemp ? "Temporary chat" : "New chat");
    const projLabel = formatProjectLabel(root, hostId ? "" : this.userHome);
    const items: RowMenuItem[] = [
      {
        label: "Open in New Window",
        onSelect: () => void this.openSummaryInNewWindow(root, hostId, s, title, projLabel),
      },
      {
        label: "Rename...",
        separatorBefore: true,
        onSelect: () => void this.renameSession(root, hostId, s),
      },
      {
        label: "Fork Session",
        onSelect: () => void this.forkSessionFromMenu(root, hostId, s),
      },
      {
        label: "Save Checkpoint...",
        onSelect: () => void this.saveCheckpointFromMenu(root, hostId, s),
      },
      {
        label: "Export Markdown / JSON...",
        separatorBefore: true,
        onSelect: () => void this.exportChatShareFromMenu(root, hostId, s),
      },
      {
        label: "Export trajectory (ATIF)",
        onSelect: () => {
          void this.ensureMenuSessionId(root, hostId, s).then((targetId) => {
            if (targetId) return this.runSlashOpOn(targetId, "export atif", "");
            return undefined;
          });
        },
      },
      {
        label: "Toggle Temporary",
        shortcut: isTemp ? "✓" : undefined,
        separatorBefore: true,
        onSelect: () => void this.toggleTemporaryFromMenu(root, hostId, s, isTemp),
      },
    ];
    if (!isTemp) {
      items.push({
        label: s.archived ? "Unarchive" : "Archive",
        onSelect: () => void this.archiveSession(root, hostId, s, !s.archived),
      });
    }
    if (s.live) {
      items.push({
        label: "Close",
        separatorBefore: true,
        onSelect: () => {
          void this.closeSessionFromMenu(s, isTemp);
        },
      });
    }
    items.push({
      label: "Delete...",
      danger: true,
      separatorBefore: !s.live,
      onSelect: () => void this.deleteSession(root, hostId, s, title),
    });
    openRowMenu(anchor, items, pos);
  }

  private async closeSessionFromMenu(s: SessionSummary, isTemp: boolean): Promise<void> {
    if (isTemp) {
      const ok = await confirmAction({
        title: "Close temporary chat?",
        body: "Closing this temporary chat permanently deletes its history.",
        confirmLabel: "Close & Delete",
        danger: true,
      });
      if (!ok) return;
    } else {
      const local = this.sessions.get(s.sessionId);
      let isBusy = Boolean(
        local?.activeTurnId ||
          local?.pendingOpLabel ||
          local?.handle.status.team?.pauseState === "pausing",
      );
      if (!isBusy && s.live && !local) {
        const snap = await rpc.sessionSnapshotOpts(s.sessionId, 0, true).catch(() => null);
        isBusy = Boolean(
          snap?.activeTurn || snap?.session.status.team?.pauseState === "pausing",
        );
      }
      if (isBusy) {
        const ok = await confirmAction({
          title: "Close active chat?",
          body: "This chat has an active turn running. Closing it will cancel the turn and any running team members.",
          confirmLabel: "Close & Cancel",
          danger: true,
        });
        if (!ok) return;
      }
    }
    try {
      await rpc.sessionClose(s.sessionId);
      this.forgetLocalSession(s.sessionId);
      if (s.recordId && s.recordId !== s.sessionId) {
        this.forgetLocalSession(s.recordId);
      }
      await this.refreshLists();
    } catch (err) {
      this.showToast(formatError(err), true);
    }
  }

  private async forkSessionFromMenu(
    root: string,
    hostId: string,
    s: SessionSummary,
  ): Promise<void> {
    const targetId = await this.ensureMenuSessionId(root, hostId, s);
    if (!targetId) return;
    try {
      const res = await rpc.opsInvoke({ sessionId: targetId, path: ["chat", "fork"] });
      this.showToast((res.messages ?? "").trim() || "Session forked.");
      await this.refreshSessionStatusById(targetId);
    } catch (err) {
      this.showToast(`Fork failed: ${formatError(err)}`, true);
    }
    await this.refreshLists();
  }

  private async toggleTemporaryFromMenu(
    root: string,
    hostId: string,
    s: SessionSummary,
    currentlyTemporary: boolean,
  ): Promise<void> {
    const targetId = await this.ensureMenuSessionId(root, hostId, s);
    if (!targetId) return;
    const subcmd = currentlyTemporary ? "keep" : "temp";
    try {
      const res = await rpc.opsInvoke({ sessionId: targetId, path: ["chat", subcmd] });
      if (subcmd === "temp") {
        this.discardComposerDraft(targetId);
        if (s.sessionId !== targetId) {
          this.discardComposerDraft(s.sessionId);
        }
        if (s.recordId) {
          this.discardComposerDraft(s.recordId);
        }
      }
      const msg = (res.messages ?? "").trim();
      if (msg) this.showToast(msg);
      await this.refreshSessionStatusById(targetId);
    } catch (err) {
      this.showToast(`Toggle temporary failed: ${formatError(err)}`, true);
    }
    await this.refreshLists();
  }

  private async saveCheckpointFromMenu(
    root: string,
    hostId: string,
    s: SessionSummary,
  ): Promise<void> {
    const tag = await promptInput({
      title: "Save Checkpoint",
      label: "Checkpoint tag",
      initial: "",
      confirmLabel: "Save",
      maxLength: 80,
    });
    if (tag === null) return;
    const targetId = await this.ensureMenuSessionId(root, hostId, s);
    if (!targetId) return;
    try {
      const res = await rpc.opsInvoke({
        sessionId: targetId,
        path: ["chat", "save"],
        args: tag,
      });
      this.showToast((res.messages ?? "").trim() || `Saved checkpoint "${tag}".`);
      await this.refreshLists();
    } catch (err) {
      const msg = formatError(err);
      if (msg.toLowerCase().includes("already exists")) {
        const overwrite = await confirmAction({
          title: `Overwrite checkpoint "${tag}"?`,
          body: `${msg}\n\nReplace the existing checkpoint with the current conversation?`,
          confirmLabel: "Overwrite",
          danger: true,
        });
        if (!overwrite) return;
        try {
          const forced = await rpc.opsInvoke({
            sessionId: targetId,
            path: ["chat", "save"],
            args: `${tag} force`,
          });
          this.showToast((forced.messages ?? "").trim() || `Saved checkpoint "${tag}".`);
          await this.refreshLists();
        } catch (forceErr) {
          this.showToast(`Save checkpoint failed: ${formatError(forceErr)}`, true);
        }
        return;
      }
      this.showToast(`Save checkpoint failed: ${msg}`, true);
    }
  }

  private async exportChatShareFromMenu(
    root: string,
    hostId: string,
    s: SessionSummary,
  ): Promise<void> {
    const outPath = await promptInput({
      title: "Export Conversation",
      label: "Workspace-relative output path (.md or .json)",
      initial: "chat-export.md",
      confirmLabel: "Export",
      maxLength: 240,
    });
    if (outPath === null) return;
    const targetId = await this.ensureMenuSessionId(root, hostId, s);
    if (!targetId) return;
    try {
      const res = await rpc.opsInvoke({
        sessionId: targetId,
        path: ["chat", "share"],
        args: outPath,
      });
      this.showToast((res.messages ?? "").trim() || `Exported conversation to ${outPath}.`);
      if (
        this.rightPanel.isOpen() &&
        root === this.getActiveRoot() &&
        hostId === this.getActiveHostId()
      ) {
        void this.fileTree.refreshDirsForPaths([outPath]);
      }
    } catch (err) {
      this.showToast(`Export failed: ${formatError(err)}`, true);
    }
  }

  private async refreshSessionStatusById(sessionId: string): Promise<void> {
    const st = this.sessions.get(sessionId);
    if (!st) return;
    try {
      const snap = await rpc.sessionSnapshotOpts(sessionId, 0, true);
      const wasTemp = this.isTemporarySession(sessionId);
      applyStatusSnapshot(st, snap);
      this.reconcileTemporaryComposerDraft(sessionId, wasTemp);
      if (sessionId === this.activeSessionId) {
        this.scheduleRender();
      } else {
        this.renderSidebar();
      }
    } catch {
      // Non-fatal: status event or list refresh will catch up.
    }
  }

  private async archiveSession(
    root: string,
    hostId: string,
    s: SessionSummary,
    archived: boolean,
  ): Promise<void> {
    try {
      await rpc.sessionArchive(root, s.sessionId, archived, hostId);
      if (archived) {
        this.forgetLocalSession(s.sessionId);
        if (s.recordId) this.forgetLocalSession(s.recordId);
        this.showToast("Chat archived.");
      } else {
        this.showToast("Chat unarchived.");
      }
    } catch (err) {
      this.showToast(`${archived ? "Archive" : "Unarchive"} failed: ${formatError(err)}`, true);
    }
    await this.refreshLists();
  }

  private async renameSession(root: string, hostId: string, s: SessionSummary): Promise<void> {
    const next = await this.promptSessionTitle(s.title ?? "");
    if (next === null) return;
    const targetId = await this.ensureMenuSessionId(root, hostId, s);
    if (!targetId) return;
    await this.runSlashOpOn(targetId, "chat rename", next);
  }

  private async deleteSession(
    root: string,
    hostId: string,
    s: SessionSummary,
    title: string,
  ): Promise<void> {
    const isTemporary = Boolean(s.temporary || this.isTemporarySession(s.sessionId));
    const ok = await confirmAction({
      title: "Delete chat?",
      body: isTemporary
        ? `"${title}" is a temporary chat. Deleting it will close and permanently discard it. This can't be undone.`
        : s.live
          ? `"${title}" is open. It will be closed, then its saved history deleted. This can't be undone.`
          : `"${title}" and its saved history will be deleted. This can't be undone.`,
      confirmLabel: "Delete",
      danger: true,
    });
    if (!ok) return;
    try {
      if (s.live) {
        await rpc.sessionClose(s.sessionId);
        // Don't wait for session_closed: it can arrive late or not at all
        // (bridge reconnect, remote brain), and the main area must not
        // keep showing a chat that no longer exists.
        this.forgetLocalSession(s.sessionId);
      }
      if (!isTemporary) {
        try {
          await rpc.sessionDelete(root, s.recordId ?? s.sessionId, hostId);
        } catch (delErr) {
          // A live chat that was never persisted to disk (e.g. a brand-new empty
          // chat or a temporary chat) has no JSONL record to delete after close.
          if (!(s.live && isUnknownSessionError(delErr))) {
            throw delErr;
          }
        }
      }
      if (s.recordId) {
        this.discardComposerDraft(s.recordId);
        this.forgetLocalSession(s.recordId);
      }
      this.discardComposerDraft(s.sessionId);
      this.forgetLocalSession(s.sessionId);
      this.showToast("Chat deleted.");
    } catch (err) {
      this.showToast(`Delete failed: ${formatError(err)}`, true);
    }
    await this.refreshLists();
  }

  /**
   * Drops all client-side state for a session that was closed or deleted.
   * If it was the active chat, the main area falls back to the welcome view
   * right away; otherwise the stale transcript would stay on screen because
   * event-driven renders only repaint the main area for the active session.
   * Idempotent, so the delete path and the session_closed event can both call it.
   */
  private forgetLocalSession(sessionId: string): void {
    if (!sessionId) return;
    const prevState = this.sessions.get(sessionId);
    if (prevState?.handle.status.temporary) {
      this.discardComposerDraft(sessionId);
    }
    this.sessionComposerText.delete(sessionId);
    this.sessionComposerChips.delete(sessionId);
    this.sessionAttachedImages.delete(sessionId);
    this.sessionInputHistory.delete(sessionId);
    this.sessionModelsList.delete(sessionId);
    this.selectedPlanExecModel.delete(sessionId);
    this.sessions.delete(sessionId);
    this.clearSessionDocPaneState(sessionId);
    this.clearSessionSideQuestions(sessionId);
    this.clearSessionDetailsState(sessionId);
    if (this.activeSessionId !== sessionId) return;
    this.completeSeq++;
    this.hideCompletions();
    this.hideBtwSelectionPill();
    this.closePlanExecModelMenu();
    this.activeSessionId = "";
    this.composerInput.value = "";
    this.composerChips = [];
    this.attachedImages = [];
    this.renderComposerChips();
    this.syncComposerHeight();
    this.operations = [];
    this.sessionSkills = [];
    this.rightPanel.replacePlanTabs([], null, false);
    this.rightPanel.replaceBtwTabs([], null, false);
    this.resetTranscriptView();
    // Re-point Changes/Terminal/gutter at the no-session context so the right
    // panel stops issuing requests for the closed session.
    this.syncActiveWorkspacePanel();
    this.scheduleRender();
  }

  private openProjectMenu(
    anchor: HTMLElement,
    root: string,
    hostId: string,
    label: string,
    archivedCount: number,
    pos?: RowMenuPosition,
  ): void {
    const projKey = projectWorkspaceKey(hostId, root);
    const showArchived = this.showArchivedProjects.has(projKey);
    const items: RowMenuItem[] = [
      {
        label: "Open in New Window",
        onSelect: () => void this.openProjectInNewWindow(root, hostId, label),
      },
      {
        label: "New chat",
        separatorBefore: true,
        onSelect: () => void this.createNewSession(root, hostId),
      },
      {
        label: "New temporary chat",
        onSelect: () => void this.createNewSession(root, hostId, true),
      },
    ];
    if (archivedCount > 0) {
      items.push({
        label: showArchived
          ? `Hide archived (${archivedCount})`
          : `Show archived (${archivedCount})`,
        onSelect: () => this.toggleShowArchived(projKey),
      });
    }
    if (!this.isHostWindows(hostId)) {
      items.push({
        label: "Run as user (sudo -u)…",
        separatorBefore: true,
        onSelect: () => {
          this.openRunAsModal({ root, hostId });
        },
      });
    }
    if (this.windowSpec.kind !== "project") {
      items.push({
        label: "Remove from list…",
        danger: true,
        onSelect: () => void this.forgetProject(root, hostId, label),
      });
    }
    openRowMenu(anchor, items, pos);
  }

  private async forgetProject(root: string, hostId: string, label: string): Promise<void> {
    const key = projectWorkspaceKey(hostId, root);
    const dirtyCount = [...(this.workspaceFileDocs.get(key)?.values() ?? [])].filter((doc) =>
      doc.isDirtyBuffer(),
    ).length;
    const dirtyNote =
      dirtyCount > 0
        ? ` Unsaved edits in ${dirtyCount} open ${dirtyCount === 1 ? "file" : "files"} will be discarded.`
        : "";
    const ok = await confirmAction({
      title: "Remove project from list?",
      body: `${label} will disappear from the sidebar. Its files and saved chats stay where they are, and opening the folder again brings them back. Close any open chats in it first.${dirtyNote}`,
      confirmLabel: "Remove",
      danger: true,
    });
    if (!ok) return;
    try {
      await rpc.projectForget(root, hostId);
    } catch (err) {
      this.showToast(`Remove failed: ${formatError(err)}`, true);
      return;
    }
    this.expandedProjectLists.delete(key);
    const changedCollapsed = this.collapsedProjects.delete(key);
    const changedArchived = this.showArchivedProjects.delete(key);
    if (projectWorkspaceKey(this.activeHostId, this.activeRoot) === key) {
      this.activeRoot = "";
      this.activeHostId = "";
    }
    await this.refreshLists();
    // Move the right panel off the forgotten workspace first so its editors are
    // unmounted (disposeRemoved: false) before being disposed below. If a live
    // chat still pins the workspace, leave its editors and panel state alone.
    this.syncActiveWorkspacePanel();
    if (this.syncedWorkspaceKey !== key) {
      const wsEditors = this.workspaceFileEditors.get(key);
      if (wsEditors) {
        for (const ed of wsEditors.values()) {
          ed.dispose();
        }
        this.workspaceFileEditors.delete(key);
      }
      const wsDocs = this.workspaceFileDocs.get(key);
      if (wsDocs) {
        for (const doc of wsDocs.values()) {
          doc.dispose();
        }
        this.workspaceFileDocs.delete(key);
      }
      // Delete after the sync: retainDirtyTabsInWorkspaceState re-saves the
      // previous workspace's state while switching away from it.
      this.panelWorkspaces.delete(key);
      this.persistUIState();
    } else if (changedCollapsed || changedArchived) {
      this.persistUIState();
    }
    this.syncUnsavedEditorCount();
  }

  private toggleProjectCollapsed(root: string): void {
    if (this.collapsedProjects.has(root)) {
      this.collapsedProjects.delete(root);
    } else {
      this.collapsedProjects.add(root);
    }
    this.renderSidebar();
    this.persistUIState();
  }

  private toggleHostCollapsed(hostKey: string): void {
    if (this.collapsedHosts.has(hostKey)) {
      this.collapsedHosts.delete(hostKey);
    } else {
      this.collapsedHosts.add(hostKey);
    }
    this.renderSidebar();
    this.persistUIState();
  }

  private toggleShowArchived(projKey: string): void {
    if (this.showArchivedProjects.has(projKey)) {
      this.showArchivedProjects.delete(projKey);
    } else {
      this.showArchivedProjects.add(projKey);
    }
    this.renderSidebar();
    this.persistUIState();
  }

  /** Saves sidebar and right-panel state; always sends every field so none is wiped. */
  private persistUIState(): void {
    if (this.uiStateSaveTimer !== null) {
      clearTimeout(this.uiStateSaveTimer);
      this.uiStateSaveTimer = null;
    }
    void rpc
      .saveUIState(this.buildDesktopUIState())
      .catch(() => undefined);
  }

  private schedulePersistUIState(): void {
    if (this.uiStateSaveTimer !== null) {
      clearTimeout(this.uiStateSaveTimer);
    }
    this.uiStateSaveTimer = setTimeout(() => {
      this.uiStateSaveTimer = null;
      this.flushUIStateNow();
    }, 500);
  }

  private flushUIStateNow(): void {
    if (this.uiStateSaveTimer !== null) {
      clearTimeout(this.uiStateSaveTimer);
      this.uiStateSaveTimer = null;
    }
    void rpc.saveUIState(this.buildDesktopUIState()).catch(() => undefined);
  }

  private buildDesktopUIState(): {
    collapsedProjects: string[];
    collapsedHosts: string[];
    showArchivedProjects: string[];
    panel: PanelUIState;
    stickyPromptHidden: boolean;
  } {
    const geom = this.rightPanel.getPersistedSlice();
    const workspaces: Record<string, WorkspacePanelState> = {};
    for (const [k, v] of this.panelWorkspaces) {
      workspaces[k] = v;
    }
    return {
      collapsedProjects: [...this.collapsedProjects],
      collapsedHosts: [...this.collapsedHosts],
      showArchivedProjects: [...this.showArchivedProjects],
      stickyPromptHidden: this.stickyPromptHidden,
      panel: {
        collapsed: geom.collapsed,
        compactWidth: geom.compactWidth,
        editorWidth: geom.editorWidth,
        treeWidth: geom.treeWidth,
        treeHidden: geom.treeHidden,
        workspaces,
      },
    };
  }

  private hydratePanelUIState(saved: PanelUIState | undefined): void {
    this.panelWorkspaces.clear();
    if (saved?.workspaces) {
      for (const [k, ws] of Object.entries(saved.workspaces)) {
        this.panelWorkspaces.set(k, ws);
      }
    }
    let migratedEditorWidth = saved?.editorWidth ?? 0;
    try {
      const legacy = window.localStorage.getItem("sag.docPane.width");
      if (legacy) {
        const parsed = Number.parseInt(legacy, 10);
        if (!migratedEditorWidth && Number.isFinite(parsed) && parsed > 0) {
          migratedEditorWidth = parsed;
        }
        window.localStorage.removeItem("sag.docPane.width");
      }
    } catch {
      // Ignore storage access errors.
    }
    if (saved || migratedEditorWidth > 0) {
      this.rightPanel.applyPersistedSlice({
        collapsed: saved ? saved.collapsed : true,
        compactWidth: saved?.compactWidth,
        editorWidth: migratedEditorWidth || saved?.editorWidth,
        treeWidth: saved?.treeWidth,
        treeHidden: saved?.treeHidden,
      });
    }
  }

  private currentWorkspaceKey(): string {
    const root = this.getActiveRoot();
    if (!root) return "";
    return projectWorkspaceKey(this.getActiveHostId(), root);
  }

  private syncActiveWorkspacePanel(): void {
    const root = this.getActiveRoot();
    const hostId = this.getActiveHostId();
    const wsKey = root ? projectWorkspaceKey(hostId, root) : "";
    const label = root ? formatProjectLabel(root, this.userHome) : "Files";
    const curSess = this.getActiveSession();
    const activeRef: FSRef | null = root ? { root, ...(hostId ? { hostId } : {}) } : null;
    this.changesTab.setContext(
      curSess?.handle.sessionId ?? null,
      activeRef,
      hostId || "this host",
    );
    this.terminalTab.setWorkspace(activeRef, hostId || "this host");
    this.rightPanel.setChangesBadgeCount(curSess?.handle.status.pendingChangesCount ?? 0);
    // Cancel any in-flight gutter refresh for the previous session and clear
    // or refresh the active editor's diff markers for the newly active session.
    if (this.editorGutterTimer !== null) {
      window.clearTimeout(this.editorGutterTimer);
      this.editorGutterTimer = null;
    }
    this.editorGutterSeq++;
    if (!curSess || !this.rightPanel.isOpen()) {
      this.getActiveFileEditor()?.setPendingHunks([]);
    } else {
      this.scheduleActiveEditorGutterRefresh();
    }
    const wsState = wsKey ? this.panelWorkspaces.get(wsKey) : undefined;
    const fsSupported = Boolean(this.initInfo?.capabilities?.fs ?? true);
    const wsChanged = this.fsClient.setWorkspace(fsSupported ? root : "", hostId);

    this.rightPanel.setWorkspaceMeta(label, wsState?.recents ?? [], fsSupported);
    this.fileTree.setWorkspaceHeader(label, wsKey);
    if (wsKey !== this.syncedWorkspaceKey || wsChanged) {
      closeBranchPopover();
      const prevWsKey = this.syncedWorkspaceKey;
      if (prevWsKey) {
        this.retainDirtyTabsInWorkspaceState(prevWsKey);
      }
      this.syncedWorkspaceKey = wsKey;
      this.fileTreeLoadedWsKey = "";
      this.dirMtimes.clear();
      if (this.watchGitRefreshTimer !== null) {
        window.clearTimeout(this.watchGitRefreshTimer);
        this.watchGitRefreshTimer = null;
      }
      if (this.watchBranchRefreshTimer !== null) {
        window.clearTimeout(this.watchBranchRefreshTimer);
        this.watchBranchRefreshTimer = null;
      }
      this.quickOpen?.invalidateCache();
      this.syncEditorLspWorkspace(root && fsSupported ? wsKey : "");
      if (!root || !fsSupported) {
        this.rightPanel.replaceWorkspaceFileTabs([], undefined, undefined, {
          disposeRemoved: false,
        });
        this.syncUnsavedEditorCount();
        this.fileTree.cancelInlineEdit();
        this.fileTree.model.reset();
        this.fileTree.scheduleRender();
        this.syncFSWatch();
        return;
      }
      const pinnedRef: FSRef = { root, ...(hostId ? { hostId } : {}) };
      this.workspaceRefs.set(wsKey, pinnedRef);
      const nextState = wsKey ? this.panelWorkspaces.get(wsKey) : undefined;
      const norm = normalizePersistedLayout(nextState);
      const primaryGroup = norm.groups[0] ?? { id: "g0", openTabs: [], activeTab: "" };
      const secondaryTabs = norm.groups.slice(1).flatMap((g) => g.openTabs);
      const primaryPaths = this.collectTabsToMountForWorkspace(
        wsKey,
        primaryGroup.openTabs,
        secondaryTabs,
      );
      const mountSpecs = norm.groups.map((g, idx) => ({
        id: g.id,
        filePaths: idx === 0 ? primaryPaths : g.openTabs,
        activeTab: g.activeTab || undefined,
      }));
      const wasOpen = this.rightPanel.isOpen();
      this.rightPanel.replaceWorkspaceFileGroups(
        norm.tree,
        mountSpecs,
        norm.focusedGroupId,
        (rel, groupId) => this.getOrCreateWorkspaceFileEditor(wsKey, pinnedRef, rel, groupId),
        { disposeRemoved: false },
      );
      const wsDocs = this.workspaceFileDocs.get(wsKey);
      const wsEditors = this.workspaceFileEditors.get(wsKey);
      let remountedUntitled = false;
      if (wsDocs) {
        for (const [rel, doc] of wsDocs) {
          if (doc.isUntitled()) {
            const tabId = untitledTabId(rel);
            const dirty = doc.isDirtyBuffer();
            const restored = dirty && doc.isRestoredUnconfirmed();
            let mountedAny = false;
            for (const g of norm.groups) {
              const ed = wsEditors?.get(`${g.id}:${rel}`);
              if (!ed) continue;
              this.rightPanel.openBodyTab(
                {
                  id: tabId,
                  kind: "untitled",
                  title: doc.getUntitledTitle(),
                  preview: false,
                  dirty,
                  restored,
                  closable: true,
                },
                ed,
                false,
                g.id,
              );
              mountedAny = true;
              remountedUntitled = true;
            }
            if (!mountedAny) {
              const ed = this.getOrCreateWorkspaceFileEditor(wsKey, pinnedRef, rel, primaryGroup.id, {
                untitled: true,
                untitledTitle: doc.getUntitledTitle(),
              });
              this.rightPanel.openBodyTab(
                {
                  id: tabId,
                  kind: "untitled",
                  title: doc.getUntitledTitle(),
                  preview: false,
                  dirty,
                  restored,
                  closable: true,
                },
                ed,
                false,
                primaryGroup.id,
              );
              remountedUntitled = true;
            }
          } else if (doc.isDirtyBuffer()) {
            const tabId = this.tabIdForDoc(doc);
            this.rightPanel.setTabDirty(tabId, true);
            this.rightPanel.setTabRestored(tabId, doc.isRestoredUnconfirmed());
          }
        }
      }
      if (remountedUntitled) {
        for (const g of norm.groups) {
          const preferred = g.activeTab;
          if (!preferred || this.rightPanel.getActiveTabId(g.id) === preferred) continue;
          const rel = parseFileTabPath(preferred);
          const isUntitled = isUntitledTabId(preferred);
          if (!rel && !isUntitled) continue;
          const ctrl = this.rightPanel.getController(preferred, g.id);
          if (!ctrl) continue;
          const docKey = rel ?? preferred;
          const doc = wsDocs?.get(docKey);
          const dirty = doc?.isDirtyBuffer() ?? false;
          this.rightPanel.openBodyTab(
            {
              id: preferred,
              kind: isUntitled ? "untitled" : "file",
              title: ctrl.title,
              ...(rel ? { path: rel } : {}),
              preview: false,
              dirty,
              restored: dirty && (doc?.isRestoredUnconfirmed() ?? false),
              closable: true,
            },
            ctrl,
            false,
            g.id,
          );
        }
        if (!wasOpen) {
          this.rightPanel.setCollapsed(true, false);
        }
      }
      this.rightPanel.pruneEmptyGroups();
      const activeTabRel = parseFileTabPath(this.rightPanel.getActiveTabId());
      if (activeTabRel) {
        this.lastActiveFileTabByWs.set(wsKey, activeTabRel);
      } else {
        this.lastActiveFileTabByWs.delete(wsKey);
      }
      this.syncUnsavedEditorCount();
      this.fileTree.cancelInlineEdit();
      this.fileTree.model.reset();
      this.fileTree.scheduleRender();
      this.ensureFileTreeLoadedForActiveWorkspace();
      void this.refreshUIPrefs();
      void this.restoreHotExitForWorkspace(wsKey, pinnedRef);
    }
    this.syncFSWatch();
  }

  private async restoreHotExitForWorkspace(wsKey: string, ref: FSRef): Promise<void> {
    if (!wsKey || this.hotExitRestoredWorkspaces.has(wsKey)) return;
    this.hotExitRestoredWorkspaces.add(wsKey);
    try {
      const claimed = await rpc.claimHotExitWorkspace(wsKey).catch(() => true);
      if (!claimed) return;
      const records = await rpc.hotExitList(wsKey);
      if (!records || records.length === 0) return;
      const prev = this.panelWorkspaces.get(wsKey);
      const norm = normalizePersistedLayout(prev);
      const primaryGroup = norm.groups[0] ?? { id: "g0", openTabs: [], activeTab: "" };
      const mergedPrimary = [...primaryGroup.openTabs];
      const activeGroupBefore: EditorGroupId =
        this.currentWorkspaceKey() === wsKey ? this.rightPanel.getFocusedGroup() : primaryGroup.id;
      const activeBefore =
        this.currentWorkspaceKey() === wsKey ? this.rightPanel.getActiveTabId(activeGroupBefore) : "";

      for (const rec of records) {
        if (rec.untitled || isUntitledTabId(rec.relPath)) {
          const untitledKey = rec.relPath;
          if (!isUntitledTabId(untitledKey)) continue;
          const untitledTitle = rec.title || "Untitled";
          const ed = this.getOrCreateWorkspaceFileEditor(wsKey, ref, untitledKey, primaryGroup.id, {
            untitled: true,
            untitledTitle,
          });
          if (ed.document.isDirtyBuffer()) continue;
          ed.document.hydrateFromHotExit({ ...rec, untitled: true, title: untitledTitle });
          if (this.currentWorkspaceKey() === wsKey) {
            const id = untitledTabId(untitledKey);
            const dirty = ed.document.isDirtyBuffer();
            this.rightPanel.openBodyTab(
              {
                id,
                kind: "untitled",
                title: ed.document.getUntitledTitle(),
                preview: false,
                dirty,
                restored: true,
                closable: true,
              },
              ed,
              false,
              primaryGroup.id,
            );
            this.rightPanel.setTabDirty(id, dirty);
            this.rightPanel.setTabRestored(id, true);
          }
          continue;
        }
        const cleanRel = rec.relPath.replace(/^\/+|\/+$/g, "");
        if (!cleanRel) continue;
        const existingGroup = norm.groups.find((g, idx) =>
          idx === 0 ? mergedPrimary.includes(cleanRel) : g.openTabs.includes(cleanRel),
        );
        const targetGroup: EditorGroupId = existingGroup?.id ?? primaryGroup.id;
        const ed = this.getOrCreateWorkspaceFileEditor(wsKey, ref, cleanRel, targetGroup);
        if (ed.document.isDirtyBuffer()) continue;
        ed.document.hydrateFromHotExit({ ...rec, relPath: cleanRel });
        if (targetGroup === primaryGroup.id && !mergedPrimary.includes(cleanRel)) {
          mergedPrimary.push(cleanRel);
        }
        if (this.currentWorkspaceKey() === wsKey) {
          const id = fileTabId(cleanRel);
          this.rightPanel.openBodyTab(
            {
              id,
              kind: "file",
              title: baseNameOfRel(cleanRel),
              path: cleanRel,
              preview: false,
              dirty: true,
              restored: true,
              closable: true,
            },
            ed,
            false,
            targetGroup,
          );
          this.rightPanel.setTabDirty(id, true);
          this.rightPanel.setTabRestored(id, true);
        }
      }
      const nextGroups = norm.groups.map((g, idx) => ({
        id: g.id,
        openTabs: idx === 0 ? mergedPrimary : g.openTabs,
        activeTab: g.activeTab,
      }));
      const nextWsState: WorkspacePanelState = {
        ...prev,
        openTabs: mergedPrimary,
        groups: nextGroups,
        focusedGroup: norm.focusedGroupIndex,
        lastUsed: Date.now(),
      };
      if (listLeaves(norm.tree).length > 1) {
        nextWsState.layout = norm.tree;
      } else {
        delete nextWsState.layout;
      }
      this.panelWorkspaces.set(wsKey, nextWsState);
      if (this.currentWorkspaceKey() === wsKey && activeBefore && activeBefore !== FILES_TAB_ID) {
        const existing = this.rightPanel.getController(activeBefore, activeGroupBefore);
        if (existing) {
          const tab = this.rightPanel.getActiveTab(activeGroupBefore);
          if (tab.id !== activeBefore) {
            this.rightPanel.openBodyTab(
              {
                id: activeBefore,
                kind: "file",
                title: existing.title,
                path: parseFileTabPath(activeBefore) ?? undefined,
                preview: false,
                closable: true,
              },
              existing,
              false,
              activeGroupBefore,
            );
          }
        }
      }
      this.syncUnsavedEditorCount();
    } catch {
      // Non-fatal: startup continues even if backup store cannot be read.
    }
  }

  private ensureFileTreeLoadedForActiveWorkspace(): void {
    if (!this.rightPanel.isOpen()) return;
    const wsKey = this.syncedWorkspaceKey;
    if (!wsKey || this.fileTreeLoadedWsKey === wsKey) return;
    if (!(this.initInfo?.capabilities?.fs ?? true)) return;
    this.fileTreeLoadedWsKey = wsKey;
    const wsState = this.panelWorkspaces.get(wsKey);
    void this.fileTree.loadWorkspace(wsState?.expanded ?? []);
  }

  private retainDirtyTabsInWorkspaceState(wsKey: string): void {
    const docMap = this.workspaceFileDocs.get(wsKey);
    const edMap = this.workspaceFileEditors.get(wsKey);
    if (!docMap) return;
    const prev = this.panelWorkspaces.get(wsKey);
    const norm = normalizePersistedLayout(prev);
    const primaryGroup = norm.groups[0] ?? { id: "g0", openTabs: [], activeTab: "" };
    const mergedPrimary = [...primaryGroup.openTabs];
    const otherSet = new Set(norm.groups.slice(1).flatMap((g) => g.openTabs));
    for (const [rel, doc] of docMap) {
      if (doc.isUntitled()) continue;
      if (doc.isDirtyBuffer()) {
        if (!mergedPrimary.includes(rel) && !otherSet.has(rel)) {
          mergedPrimary.push(rel);
        }
      } else if (!mergedPrimary.includes(rel) && !otherSet.has(rel)) {
        // Dispose detached preview tabs that had no unsaved changes when leaving the workspace.
        if (edMap) {
          for (const [k, ed] of edMap) {
            if (ed.relPath === rel) {
              ed.dispose();
              edMap.delete(k);
            }
          }
        }
        doc.dispose();
        docMap.delete(rel);
      }
    }
    const nextGroups = norm.groups.map((g, idx) => ({
      id: g.id,
      openTabs: idx === 0 ? mergedPrimary : g.openTabs,
      activeTab: g.activeTab,
    }));
    const nextWsState: WorkspacePanelState = {
      ...prev,
      openTabs: mergedPrimary,
      groups: nextGroups,
      focusedGroup: norm.focusedGroupIndex,
      lastUsed: Date.now(),
    };
    if (listLeaves(norm.tree).length > 1) {
      nextWsState.layout = norm.tree;
    } else {
      delete nextWsState.layout;
    }
    this.panelWorkspaces.set(wsKey, nextWsState);
  }

  private collectTabsToMountForWorkspace(
    wsKey: string,
    persistedG0: readonly string[],
    persistedG1: readonly string[] = [],
  ): string[] {
    const out = [...persistedG0];
    const g1Set = new Set(persistedG1);
    const docMap = this.workspaceFileDocs.get(wsKey);
    if (docMap) {
      for (const [rel, doc] of docMap) {
        if (doc.isUntitled()) continue;
        if (doc.isDirtyBuffer() && !out.includes(rel) && !g1Set.has(rel)) {
          out.push(rel);
        }
      }
    }
    return out;
  }

  private remapWorkspaceFileEditors(wsKey: string, fromRel: string, toRel: string): void {
    const prefix = `${fromRel}/`;
    const docMap = this.workspaceFileDocs.get(wsKey);
    const edMap = this.workspaceFileEditors.get(wsKey);
    if (docMap) {
      const updates: Array<{ oldRel: string; newRel: string; doc: FileDocument }> = [];
      for (const [rel, doc] of docMap) {
        if (doc.isUntitled()) continue;
        if (rel === fromRel) {
          updates.push({ oldRel: rel, newRel: toRel, doc });
        } else if (rel.startsWith(prefix)) {
          updates.push({ oldRel: rel, newRel: `${toRel}/${rel.slice(prefix.length)}`, doc });
        }
      }
      for (const { oldRel, newRel, doc } of updates) {
        if (oldRel !== newRel) {
          const existingTarget = docMap.get(newRel);
          if (existingTarget && existingTarget !== doc) {
            if (existingTarget.isDirtyBuffer()) {
              let seq = 1;
              let detachedKey = `${newRel}#unsaved-${seq}`;
              while (docMap.has(detachedKey)) {
                seq++;
                detachedKey = `${newRel}#unsaved-${seq}`;
              }
              docMap.set(detachedKey, existingTarget);
              if (edMap) {
                for (const [k, existingEd] of [...edMap.entries()]) {
                  const sep = k.indexOf(":");
                  if (sep > 0 && k.slice(sep + 1) === newRel) {
                    const groupId = k.slice(0, sep);
                    edMap.set(`${groupId}:${detachedKey}`, existingEd);
                  }
                }
              }
            } else {
              if (edMap) {
                for (const [k, existingEd] of [...edMap.entries()]) {
                  const sep = k.indexOf(":");
                  if (sep > 0 && k.slice(sep + 1) === newRel) {
                    existingEd.dispose();
                    edMap.delete(k);
                  }
                }
              }
              existingTarget.dispose();
            }
          }
          docMap.delete(oldRel);
        }
        // Updating the document remaps all attached FileEditorTab views.
        doc.updateRelPath(newRel);
        docMap.set(newRel, doc);
        if (edMap && oldRel !== newRel) {
          for (const [k, movedEd] of [...edMap.entries()]) {
            const sep = k.indexOf(":");
            if (sep > 0 && k.slice(sep + 1) === oldRel) {
              const groupId = k.slice(0, sep);
              edMap.delete(k);
              edMap.set(`${groupId}:${newRel}`, movedEd);
            }
          }
        }
      }
      this.syncUnsavedEditorCount();
    }
    const prev = this.panelWorkspaces.get(wsKey);
    if (prev) {
      const remapPath = (p: string): string => {
        if (p === fromRel) return toRel;
        if (p.startsWith(prefix)) return `${toRel}/${p.slice(prefix.length)}`;
        return p;
      };
      const remapTabId = (tabId: string | undefined): string | undefined => {
        if (!tabId) return tabId;
        const rel = parseFileTabPath(tabId);
        return rel ? fileTabId(remapPath(rel)) : tabId;
      };
      const nextOpenTabs = prev.openTabs
        ? Array.from(new Set(prev.openTabs.map(remapPath)))
        : prev.openTabs;
      const nextGroups = prev.groups?.map((g) => ({
        ...(g.id ? { id: g.id } : {}),
        openTabs: g.openTabs ? Array.from(new Set(g.openTabs.map(remapPath))) : g.openTabs,
        activeTab: remapTabId(g.activeTab),
      }));
      this.panelWorkspaces.set(wsKey, {
        ...prev,
        openTabs: nextOpenTabs,
        activeTab: remapTabId(prev.activeTab),
        groups: nextGroups,
      });
    }
    if (this.currentWorkspaceKey() === wsKey) {
      this.rightPanel.remapPaths(fromRel, toRel);
    }
    void this.hotExitScheduler.remapPaths(wsKey, fromRel, toRel);
    this.autoSave.remapPaths(wsKey, fromRel, toRel);
  }

  private getActiveFileEditor(): FileEditorTab | null {
    const ctrl = this.rightPanel.getActiveController();
    return ctrl instanceof FileEditorTab ? ctrl : null;
  }

  private tabIdForDoc(doc: FileDocument): string {
    return doc.isUntitled() ? untitledTabId(doc.relPath) : fileTabId(doc.relPath);
  }

  private getOrCreateWorkspaceFileDocument(
    wsKey: string,
    ref: FSRef,
    relPath: string,
    untitledOpts?: { untitled: true; untitledTitle: string },
  ): FileDocument {
    let docMap = this.workspaceFileDocs.get(wsKey);
    if (!docMap) {
      docMap = new Map<string, FileDocument>();
      this.workspaceFileDocs.set(wsKey, docMap);
    }
    const existing = docMap.get(relPath);
    if (existing) {
      return existing;
    }
    const pinnedRef: FSRef = { root: ref.root, ...(ref.hostId ? { hostId: ref.hostId } : {}) };
    this.workspaceRefs.set(wsKey, pinnedRef);
    const doc: FileDocument = new FileDocument({
      relPath,
      editable: true,
      ...(untitledOpts ? { untitled: true, untitledTitle: untitledOpts.untitledTitle } : {}),
      readFile: (p, offset, length) =>
        rpc.fsRead({
          ref: pinnedRef,
          path: p,
          ...(offset !== undefined && offset > 0 ? { offset } : {}),
          ...(length !== undefined && length > 0 ? { length } : {}),
        }),
      statFile: async (p, includeHash) => {
        const st = await rpc.fsStat({
          ref: pinnedRef,
          path: p,
          ...(includeHash ? { includeHash: true } : {}),
        });
        return {
          size: st.entry.size,
          mtimeNano: st.entry.mtimeNano,
          hash: st.hash,
        };
      },
      saveFile: async (params) => {
        const res = await rpc.fsWrite({
          ref: pinnedRef,
          path: params.relPath,
          text: params.text,
          ...(params.eol ? { eol: params.eol } : {}),
          ...(params.bom ? { bom: true } : {}),
          ...(params.ifHash ? { ifHash: params.ifHash } : {}),
        });
        return {
          hash: res.hash,
          mtimeNano: res.entry.mtimeNano,
        };
      },
      onSaveUntitledAs: (untitledDoc) => this.saveUntitledDocumentAs(wsKey, pinnedRef, untitledDoc),
      onDirtyChange: (dirty) => {
        if (!dirty) {
          void this.hotExitScheduler.markClean(wsKey, doc.relPath);
          this.autoSave.cancelBuffer(wsKey, doc.relPath);
        }
        if (this.currentWorkspaceKey() === wsKey) {
          const id = this.tabIdForDoc(doc);
          if (dirty) {
            this.rightPanel.pinTab(id);
          }
          this.rightPanel.setTabDirty(id, dirty);
          this.rightPanel.setTabRestored(id, dirty && doc.isRestoredUnconfirmed());
        }
        this.syncUnsavedEditorCount();
      },
      onDocChanged: (snap) => {
        if (snap.dirty) {
          if (this.hotExitMode === "onExit") {
            this.hotExitScheduler.markDirty({
              wsKey,
              hostId: pinnedRef.hostId,
              root: pinnedRef.root,
              relPath: snap.relPath,
              ...(snap.untitled ? { untitled: true, title: snap.title } : {}),
              text: snap.text,
              eol: snap.eol,
              bom: snap.bom,
              baseHash: snap.baseHash,
              baseMtimeNano: snap.baseMtimeNano,
            });
          }
          if (!snap.untitled) {
            this.autoSave.onDocChanged(wsKey, snap.relPath);
          }
        } else {
          void this.hotExitScheduler.markClean(wsKey, snap.relPath);
          this.autoSave.cancelBuffer(wsKey, snap.relPath);
          if (!snap.untitled) {
            this.reloadOpenPlanTabsForPath(wsKey, snap.relPath);
          }
        }
      },
      onEditorBlur: () => {
        if (!doc.isUntitled()) {
          this.autoSave.onEditorBlur(wsKey, doc.relPath);
        }
      },
      onRestoredStateChange: (restored) => {
        if (this.currentWorkspaceKey() === wsKey) {
          this.rightPanel.setTabRestored(this.tabIdForDoc(doc), restored);
        }
      },
      onDiscardRestored: () => {
        void this.hotExitScheduler.markClean(wsKey, doc.relPath);
        this.autoSave.cancelBuffer(wsKey, doc.relPath);
        if (this.currentWorkspaceKey() === wsKey) {
          this.rightPanel.forceCloseTab(this.tabIdForDoc(doc));
        } else {
          const edMap = this.workspaceFileEditors.get(wsKey);
          if (edMap) {
            for (const [k, ed] of edMap) {
              if (ed.relPath === doc.relPath) {
                edMap.delete(k);
                ed.dispose();
              }
            }
          }
          const docs = this.workspaceFileDocs.get(wsKey);
          if (docs?.get(doc.relPath) === doc) {
            docs.delete(doc.relPath);
          }
          doc.dispose();
          this.syncUnsavedEditorCount();
        }
      },
      onExternalDelete: () => {
        if (this.currentWorkspaceKey() === wsKey) {
          this.rightPanel.setTabDeleted(this.tabIdForDoc(doc), true);
        }
      },
      onExternalRestore: () => {
        if (this.currentWorkspaceKey() === wsKey) {
          this.rightPanel.setTabDeleted(this.tabIdForDoc(doc), false);
        }
      },
      onConfirmCloseDirty: async (dirtyPath) => {
        const displayName = doc.isUntitled() ? doc.getUntitledTitle() : baseNameOfRel(dirtyPath);
        const displayTarget = doc.isUntitled() ? doc.getUntitledTitle() : dirtyPath;
        const choice = await chooseAction({
          title: `Save changes to "${displayName}"?`,
          body: `Your edits to "${displayTarget}" will be lost if you close this tab without saving.`,
          choices: [
            { id: "discard", label: "Don't Save", className: "btn btn-sm btn-outline-danger" },
            { id: "save", label: "Save", className: "btn btn-sm btn-primary" },
          ],
        });
        if (choice === "save") return "save";
        if (choice === "discard") {
          void this.hotExitScheduler.markClean(wsKey, dirtyPath);
          this.autoSave.cancelBuffer(wsKey, dirtyPath);
          return "discard";
        }
        return "cancel";
      },
      onToast: (msg, isErr, err) => {
        this.showPermissionAwareToast(msg, Boolean(isErr), err, {
          root: pinnedRef.root,
          ...(pinnedRef.hostId ? { hostId: pinnedRef.hostId } : {}),
          reopenOnSuccess: true,
        });
      },
    });
    docMap.set(relPath, doc);
    return doc;
  }

  private getOrCreateWorkspaceFileEditor(
    wsKey: string,
    ref: FSRef,
    relPath: string,
    group: EditorGroupId = "g0",
    untitledOpts?: { untitled: true; untitledTitle: string },
  ): FileEditorTab {
    let wsMap = this.workspaceFileEditors.get(wsKey);
    if (!wsMap) {
      wsMap = new Map<string, FileEditorTab>();
      this.workspaceFileEditors.set(wsKey, wsMap);
    }
    const mapKey = `${group}:${relPath}`;
    const existing = wsMap.get(mapKey);
    if (existing) {
      return existing;
    }
    const pinnedRef: FSRef = { root: ref.root, ...(ref.hostId ? { hostId: ref.hostId } : {}) };
    this.workspaceRefs.set(wsKey, pinnedRef);
    const doc = this.getOrCreateWorkspaceFileDocument(wsKey, pinnedRef, relPath, untitledOpts);
    const ctrl = new FileEditorTab({
      doc,
      isLocalWorkspace: !pinnedRef.hostId,
      minimapMode: this.editorMinimapMode,
      isEditorTier: () => this.rightPanel.isEditorTier(),
      onDownload: (p) => {
        void this.downloadWorkspacePaths([p], pinnedRef);
      },
      onReveal: (p) => {
        void this.revealWorkspacePathLocal(p, pinnedRef);
      },
      onOpenExternal: (p) => {
        void this.openWorkspacePathExternalLocal(p, pinnedRef);
      },
      onOpenChangesAt: (rel, hunkId) => {
        this.openChangesReview({ path: rel, hunkId });
      },
      lsp: {
        ref: pinnedRef,
        // Cross-file go to definition / references / rename: only within the
        // workspace this editor belongs to, and only while that workspace is active.
        openFile: (rel) => {
          if (this.currentWorkspaceKey() !== wsKey) return Promise.resolve(null);
          const targetGroup = this.rightPanel.getFocusedGroup();
          this.openWorkspaceFile(rel, true, undefined, targetGroup);
          const target = this.workspaceFileEditors.get(wsKey)?.get(`${targetGroup}:${rel}`);
          return target ? target.waitForView(LSP_OPEN_FILE_TIMEOUT_MS) : Promise.resolve(null);
        },
        getOpenFile: (rel) => {
          if (this.currentWorkspaceKey() !== wsKey) return null;
          const editors = this.workspaceFileEditors.get(wsKey);
          if (!editors) return null;
          const focusedGroup = this.rightPanel.getFocusedGroup();
          const preferred = editors.get(`${focusedGroup}:${rel}`);
          let mountedMatch: FileEditorTab | undefined =
            preferred && preferred.getEditorTarget() !== null ? preferred : undefined;
          let fallbackMatch: FileEditorTab | undefined = preferred;
          let lspTooLarge = preferred ? preferred.isLspTooLarge() : false;
          for (const tab of editors.values()) {
            if (tab.relPath !== rel) continue;
            if (!fallbackMatch) fallbackMatch = tab;
            if (!mountedMatch && tab.getEditorTarget() !== null) {
              mountedMatch = tab;
            }
            if (tab.isLspTooLarge()) lspTooLarge = true;
          }
          const match = mountedMatch ?? fallbackMatch;
          if (!match) return null;
          return {
            view: match.getEditorTarget(),
            readOnly: match.isReadOnlyBuffer(),
            lspTooLarge,
          };
        },
        showNotice: (msg, isError) => {
          this.showToast(msg, Boolean(isError));
        },
      },
    });
    wsMap.set(mapKey, ctrl);
    return ctrl;
  }

  private refreshVisibleEditorMinimaps(): void {
    for (const [, ctrl] of this.rightPanel.getControllers()) {
      if (ctrl instanceof FileEditorTab) {
        ctrl.refreshMinimap();
      }
    }
  }

  /**
   * Mirrors the daemon's editorLsp capability and the current right panel
   * state into the language-server facade (bootstrap and every reconnect).
   */
  private syncEditorLspSupport(): void {
    editorLsp.setSupported(Boolean(this.initInfo?.capabilities?.editorLsp));
    editorLsp.setPanelOpen(this.rightPanel.isOpen());
  }

  /**
   * Editors of background workspaces stay alive (unsaved buffers survive a
   * project switch) but release their language sessions, so those servers
   * idle out instead of holding the daemon's few server slots. Editors of
   * the active workspace rebind. `activeKey` is "" when no workspace is shown.
   */
  private syncEditorLspWorkspace(activeKey: string): void {
    for (const [wsKey, docMap] of this.workspaceFileDocs) {
      const active = wsKey === activeKey;
      for (const doc of docMap.values()) doc.setLspSuspended(!active);
    }
  }

  private async downloadWorkspacePaths(relPaths: string[], overrideRef?: FSRef): Promise<void> {
    const ref = overrideRef ?? this.fsClient.getRef();
    if (!ref || relPaths.length === 0) return;
    try {
      const res = await rpc.fsDownload({ ref, paths: relPaths });
      if (res.cancelled) return;
      if (res.savedName) {
        this.showToast(`Saved ${res.savedName}.`);
      }
    } catch (err) {
      this.showToast(`Download failed: ${formatError(err)}`, true);
    }
  }

  private async revealWorkspacePathLocal(relPath: string, overrideRef?: FSRef): Promise<void> {
    const ref = overrideRef ?? this.fsClient.getRef();
    if (!ref || ref.hostId) return;
    try {
      await rpc.fsReveal({ ref, path: relPath });
    } catch (err) {
      this.showToast(`Reveal failed: ${formatError(err)}`, true);
    }
  }

  private async openWorkspacePathExternalLocal(relPath: string, overrideRef?: FSRef): Promise<void> {
    const ref = overrideRef ?? this.fsClient.getRef();
    if (!ref || ref.hostId) return;
    try {
      await rpc.fsOpenDefault({ ref, path: relPath });
    } catch (err) {
      this.showToast(`Open failed: ${formatError(err)}`, true);
    }
  }

  private getDirtyFileDocuments(): Array<{ wsKey: string; doc: FileDocument }> {
    const out: Array<{ wsKey: string; doc: FileDocument }> = [];
    const seen = new Set<FileDocument>();
    for (const [wsKey, docMap] of this.workspaceFileDocs) {
      for (const [, doc] of docMap) {
        if (doc.isDirtyBuffer() && !seen.has(doc)) {
          seen.add(doc);
          out.push({ wsKey, doc });
        }
      }
    }
    const activeWsKey = this.currentWorkspaceKey();
    for (const [, ctrl] of this.rightPanel.getControllers()) {
      if (ctrl instanceof FileEditorTab && ctrl.document.isDirtyBuffer() && !seen.has(ctrl.document)) {
        seen.add(ctrl.document);
        out.push({ wsKey: activeWsKey, doc: ctrl.document });
      }
    }
    return out;
  }

  private syncUnsavedEditorCount(): void {
    const dirtyEditors = this.getDirtyFileDocuments().length;
    let pendingComposer = 0;
    if (this.hotExitMode === "onExit") {
      for (const sid of this.composerDraftTimers.keys()) {
        if (!this.isTemporarySession(sid)) {
          pendingComposer += 1;
        }
      }
    }
    void rpc.setUnsavedEditors(dirtyEditors + pendingComposer).catch(() => undefined);
  }

  private quitPromptOpen = false;

  private async handleConfirmUnsavedQuit(scope: "app" | "window" = "app"): Promise<void> {
    if (this.quitPromptOpen) return;
    const finishClose = async (): Promise<void> => {
      if (scope === "window") {
        await rpc.confirmCloseWindow();
      } else {
        await rpc.confirmForceQuit();
      }
    };
    if (this.hotExitMode === "onExit") {
      await this.flushAllComposerDrafts();
    }
    let dirty = this.getDirtyFileDocuments();
    if (dirty.length === 0) {
      await finishClose();
      return;
    }
    this.quitPromptOpen = true;
    try {
      if (this.hotExitMode === "onExit") {
        const snapshots: HotExitBufferSnapshot[] = [];
        for (const { wsKey, doc } of dirty) {
          const snap = doc.getBufferSnapshot();
          const ref = this.workspaceRefs.get(wsKey);
          if (!snap || !ref) continue;
          snapshots.push({
            wsKey,
            hostId: ref.hostId,
            root: ref.root,
            relPath: snap.relPath,
            ...(doc.isUntitled() ? { untitled: true, title: doc.getUntitledTitle() } : {}),
            text: snap.text,
            eol: snap.eol,
            bom: snap.bom,
            baseHash: snap.baseHash,
            baseMtimeNano: snap.baseMtimeNano,
          });
        }
        const flush = await this.hotExitScheduler.flushAll(snapshots);
        if (flush.ok) {
          await finishClose();
          return;
        }
        const failedKeys = new Set(flush.failures.map((f) => `${f.wsKey}\0${f.relPath}`));
        dirty = dirty.filter(({ wsKey, doc }) => failedKeys.has(`${wsKey}\0${doc.relPath}`));
        if (dirty.length === 0) {
          await finishClose();
          return;
        }
      }

      const names = dirty
        .slice(0, 8)
        .map(({ doc }) => `• ${doc.isUntitled() ? doc.getUntitledTitle() : doc.relPath}`)
        .join("\n");
      const more = dirty.length > 8 ? `\n…and ${dirty.length - 8} more` : "";
      const actionVerb = scope === "window" ? "closing this window" : "quitting Sagittarius";
      const buttonVerb = scope === "window" ? "Close" : "Quit";
      const promptBody =
        this.hotExitMode === "onExit"
          ? `Hot Exit could not back up ${dirty.length === 1 ? "this file" : "these files"}. Save before ${actionVerb}?\n\n${names}${more}`
          : `Save your changes before ${actionVerb}?\n\n${names}${more}`;
      const choice = await chooseAction({
        title: `You have ${dirty.length} unsaved ${dirty.length === 1 ? "file" : "files"}`,
        body: promptBody,
        choices: [
          { id: "discard", label: `Discard & ${buttonVerb}`, className: "btn btn-sm btn-outline-danger" },
          { id: "save-all", label: `Save All & ${buttonVerb}`, className: "btn btn-sm btn-primary" },
        ],
      });
      if (choice === "discard") {
        await Promise.all(
          dirty.map(({ wsKey, doc }) => this.hotExitScheduler.markClean(wsKey, doc.relPath)),
        );
        await finishClose();
        return;
      }
      if (choice === "save-all") {
        for (const { wsKey, doc } of dirty) {
          const ok = await doc.save(false);
          if (!ok) {
            if (wsKey === this.currentWorkspaceKey()) {
              const edMap = this.workspaceFileEditors.get(wsKey);
              let targetGroup: EditorGroupId = this.rightPanel.getFocusedGroup();
              let ed: FileEditorTab | undefined;
              if (edMap) {
                for (const [k, candidate] of edMap.entries()) {
                  if (candidate.relPath === doc.relPath) {
                    const sep = k.indexOf(":");
                    if (sep > 0) {
                      targetGroup = k.slice(0, sep);
                    }
                    ed = candidate;
                    break;
                  }
                }
              }
              if (ed) {
                const isDirty = doc.isDirtyBuffer();
                this.rightPanel.openBodyTab(
                  {
                    id: ed.id,
                    kind: doc.isUntitled() ? "untitled" : "file",
                    title: ed.title,
                    ...(doc.isUntitled() ? {} : { path: ed.relPath }),
                    dirty: isDirty,
                    restored: isDirty && doc.isRestoredUnconfirmed(),
                    closable: true,
                  },
                  ed,
                  true,
                  targetGroup,
                );
              }
            } else {
              this.showToast(`Conflict saving ${doc.relPath}; switch to that project to resolve it.`, true);
            }
            return;
          }
        }
        this.syncUnsavedEditorCount();
        await finishClose();
      }
    } finally {
      this.quitPromptOpen = false;
    }
  }

  private nextUntitledTitle(wsKey: string): string {
    const used = new Set<string>();
    const docMap = this.workspaceFileDocs.get(wsKey);
    if (docMap) {
      for (const doc of docMap.values()) {
        if (doc.isUntitled()) {
          used.add(doc.getUntitledTitle());
        }
      }
    }
    let n = 1;
    while (used.has(`Untitled-${n}`)) {
      n++;
    }
    return `Untitled-${n}`;
  }

  private allocateUntitledKey(): string {
    if (typeof crypto !== "undefined" && typeof crypto.randomUUID === "function") {
      return untitledTabId(crypto.randomUUID());
    }
    return untitledTabId(`${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 10)}`);
  }

  private createUntitledBuffer(group?: EditorGroupId): FileEditorTab | null {
    const ref = this.fsClient.getRef();
    const wsKey = this.currentWorkspaceKey();
    if (!ref || !wsKey) {
      this.showToast("Open a project to create an untitled file.");
      return null;
    }
    const key = this.allocateUntitledKey();
    const title = this.nextUntitledTitle(wsKey);
    const targetGroup = group ?? this.rightPanel.getFocusedGroup();
    const ctrl = this.getOrCreateWorkspaceFileEditor(wsKey, ref, key, targetGroup, {
      untitled: true,
      untitledTitle: title,
    });
    this.rightPanel.openBodyTab(
      {
        id: untitledTabId(key),
        kind: "untitled",
        title,
        preview: false,
        dirty: ctrl.isDirtyBuffer(),
        restored: ctrl.isRestoredUnconfirmed(),
        closable: true,
      },
      ctrl,
      true,
      targetGroup,
    );
    ctrl.focusEditor();
    return ctrl;
  }

  private validateSaveAsRelativePath(raw: string): { path: string; error?: string } {
    const trimmed = raw.trim();
    if (!trimmed) {
      return { path: "", error: "File path is required." };
    }
    if (trimmed.includes("\0")) {
      return { path: "", error: "File path cannot contain NUL bytes." };
    }
    if (trimmed.includes("\\")) {
      return { path: "", error: "Use forward slashes (/) in workspace-relative paths." };
    }
    if (trimmed.startsWith("/") || /^[A-Za-z]:/.test(trimmed)) {
      return { path: "", error: "Enter a workspace-relative path, not an absolute path." };
    }
    if (trimmed.endsWith("/")) {
      return { path: "", error: "File path cannot end with a slash." };
    }
    if (trimmed.startsWith("untitled:")) {
      return { path: "", error: "File path cannot start with the reserved 'untitled:' prefix." };
    }
    for (const seg of trimmed.split("/")) {
      if (!seg || seg === "." || seg === "..") {
        return { path: "", error: `Invalid path segment "${seg}".` };
      }
    }
    return { path: trimmed };
  }

  private async saveUntitledDocumentAs(
    wsKey: string,
    ref: FSRef,
    doc: FileDocument,
  ): Promise<boolean> {
    const liveText = doc.getLiveText();
    if (liveText === null) return false;
    const title = doc.getUntitledTitle();
    let initial = "";

    while (true) {
      const entered = await promptInput({
        title: `Save ${title} As`,
        label: "Workspace-relative file path (e.g. src/notes.md)",
        initial,
        confirmLabel: "Save",
        maxLength: 260,
      });
      if (entered === null) return false;
      const checked = this.validateSaveAsRelativePath(entered);
      if (checked.error) {
        this.showToast(checked.error, true);
        initial = entered.trim();
        continue;
      }
      const targetRel = checked.path;
      const existingDoc = this.workspaceFileDocs.get(wsKey)?.get(targetRel);
      let dirtyCollisionConfirmed = false;
      if (existingDoc && existingDoc !== doc && existingDoc.isDirtyBuffer()) {
        const decision = await chooseAction({
          title: `"${targetRel}" has unsaved changes`,
          body: `"${targetRel}" is currently open with unsaved edits. Saving here will overwrite the file and discard those unsaved changes.`,
          choices: [
            { id: "rename", label: "Choose Another Path", className: "btn btn-sm btn-outline-light" },
            { id: "overwrite", label: "Overwrite & Discard", className: "btn btn-sm btn-danger" },
          ],
        });
        if (decision === "rename") {
          initial = targetRel;
          continue;
        }
        if (decision !== "overwrite") {
          return false;
        }
        dirtyCollisionConfirmed = true;
      }
      let createOnly = !dirtyCollisionConfirmed;
      let res: { entry: { mtimeNano: number }; hash: string } | null = null;
      try {
        res = await rpc.fsWrite({
          ref,
          path: targetRel,
          text: liveText,
          eol: doc.getBaseEOL() || "lf",
          ...(doc.getBaseBOM() ? { bom: true } : {}),
          createOnly,
        });
      } catch (err) {
        const msg = formatError(err);
        const lower = msg.toLowerCase();
        const isConflict =
          msg.includes("-32016") ||
          lower.includes("exist") ||
          lower.includes("conflict");
        if (isConflict) {
          const decision = await chooseAction({
            title: `"${targetRel}" already exists`,
            body: `A file already exists at "${targetRel}". Overwrite it or choose a different path?`,
            choices: [
              { id: "rename", label: "Choose Another Path", className: "btn btn-sm btn-outline-light" },
              { id: "overwrite", label: "Overwrite", className: "btn btn-sm btn-danger" },
            ],
          });
          if (decision === "rename") {
            initial = targetRel;
            continue;
          }
          if (decision !== "overwrite") {
            return false;
          }
          createOnly = false;
          try {
            res = await rpc.fsWrite({
              ref,
              path: targetRel,
              text: liveText,
              eol: doc.getBaseEOL() || "lf",
              ...(doc.getBaseBOM() ? { bom: true } : {}),
              createOnly,
            });
          } catch (overwriteErr) {
            this.showPermissionAwareToast(
              `Save failed: ${formatError(overwriteErr)}`,
              true,
              overwriteErr,
              {
                root: ref.root,
                ...(ref.hostId ? { hostId: ref.hostId } : {}),
                reopenOnSuccess: true,
              },
            );
            return false;
          }
        } else {
          this.showPermissionAwareToast(`Save failed: ${msg}`, true, err, {
            root: ref.root,
            ...(ref.hostId ? { hostId: ref.hostId } : {}),
            reopenOnSuccess: true,
          });
          return false;
        }
      }
      if (!res) return false;

      const oldRel = doc.relPath;
      const oldTabId = untitledTabId(oldRel);
      const docMap = this.workspaceFileDocs.get(wsKey);
      const edMap = this.workspaceFileEditors.get(wsKey);

      // Dispose any existing clean (or user-confirmed overwritten) editor/document
      // at targetRel before promoting.
      const collidedDoc = docMap?.get(targetRel);
      const disposedCollision = Boolean(collidedDoc && collidedDoc !== doc);
      if (collidedDoc && collidedDoc !== doc) {
        if (edMap) {
          for (const [k, collidedEd] of [...edMap.entries()]) {
            const sep = k.indexOf(":");
            if (sep > 0 && k.slice(sep + 1) === targetRel) {
              collidedEd.dispose();
              edMap.delete(k);
            }
          }
        }
        collidedDoc.dispose();
      }
      if (disposedCollision || !createOnly) {
        void this.hotExitScheduler.markClean(wsKey, targetRel);
        this.autoSave.cancelBuffer(wsKey, targetRel);
      }

      doc.promoteFromUntitled(targetRel, res.hash, res.entry.mtimeNano);

      if (docMap) {
        docMap.delete(oldRel);
        docMap.set(targetRel, doc);
      }
      if (edMap) {
        for (const [k, movedEd] of [...edMap.entries()]) {
          const sep = k.indexOf(":");
          if (sep > 0 && k.slice(sep + 1) === oldRel) {
            const groupId = k.slice(0, sep);
            edMap.delete(k);
            edMap.set(`${groupId}:${targetRel}`, movedEd);
          }
        }
      }

      void this.hotExitScheduler.markClean(wsKey, oldRel);
      if (this.currentWorkspaceKey() === wsKey) {
        this.rightPanel.promoteUntitledTab(oldTabId, targetRel);
        this.quickOpen?.invalidateCache();
        void this.fileTree.refreshDirsForPaths([targetRel]);
        this.syncFSWatch();
      }
      this.syncUnsavedEditorCount();
      return true;
    }
  }

  private isPlanMarkdownPath(rawPath: string): boolean {
    const normalized = rawPath.trim().replace(/\\/g, "/");
    if (!normalized) return false;
    if (normalized.startsWith("~/") && normalized.includes("/plans/")) {
      return true;
    }
    if (normalized.startsWith("/") && normalized.includes("/plans/") && normalized.toLowerCase().endsWith(".md")) {
      return true;
    }
    return false;
  }

  private async openMarkdownWorkspaceLink(
    kind: "rel" | "abs",
    path: string,
    line?: number,
  ): Promise<void> {
    if (this.isPlanMarkdownPath(path)) {
      const cur = this.sessions.get(this.activeSessionId);
      if (cur) {
        this.openPlanInPane(cur, path, "");
        return;
      }
    }
    const root = this.getActiveRoot();
    const resolved = resolveWorkspaceLinkTarget({ kind, path, workspaceRoot: root });
    if (!resolved.ok) {
      if (resolved.reason === "no_workspace") {
        this.showToast("Open a project workspace before opening file links.", true);
      } else if (resolved.reason === "outside_workspace") {
        this.showToast(`Link points outside the current workspace: ${path}`, true);
      } else {
        this.showToast(`Invalid workspace file link: ${path}`, true);
      }
      return;
    }
    if (!this.fsClient.getRef()) {
      this.showToast("Workspace files are not available for this chat.", true);
      return;
    }
    try {
      const st = await this.fsClient.stat(resolved.relPath, false);
      if (!st) {
        return;
      }
      if (st.entry.kind === "dir") {
        this.rightPanel.openSurfaceTab("files");
        this.showToast(`Opened Files panel for directory: ${resolved.relPath}`);
        return;
      }
      this.openWorkspaceFile(resolved.relPath, true, line);
    } catch (err) {
      const msg = formatError(err);
      if (/not found|no such file|does not exist/i.test(msg)) {
        this.showToast(`File not found in workspace: ${resolved.relPath}`, true);
      } else {
        this.showToast(`Could not open ${resolved.relPath}: ${msg}`, true);
      }
    }
  }

  private openWorkspaceFile(
    relPath: string,
    pin: boolean,
    line?: number,
    group?: EditorGroupId,
  ): void {
    const clean = relPath.replace(/^\/+|\/+$/g, "");
    if (!clean) return;
    const ref = this.fsClient.getRef();
    const wsKey = this.currentWorkspaceKey();
    if (!ref || !wsKey) return;

    const prev = this.panelWorkspaces.get(wsKey);
    const nextRecents = [clean, ...(prev?.recents ?? []).filter((p) => p !== clean)].slice(0, 20);
    this.panelWorkspaces.set(wsKey, {
      ...prev,
      recents: nextRecents,
      lastUsed: Date.now(),
    });
    const root = this.getActiveRoot();
    const label = root ? formatProjectLabel(root, this.userHome) : "Files";
    this.rightPanel.setWorkspaceMeta(
      label,
      nextRecents,
      Boolean(this.initInfo?.capabilities?.fs ?? true),
    );
    this.schedulePersistUIState();

    const targetGroup = group ?? this.rightPanel.getFocusedGroup();
    const id = fileTabId(clean);
    const ctrl = this.getOrCreateWorkspaceFileEditor(wsKey, ref, clean, targetGroup);
    const isDirty = ctrl.isDirtyBuffer();
    const isRestored = isDirty && ctrl.isRestoredUnconfirmed();
    this.rightPanel.openBodyTab(
      {
        id,
        kind: "file",
        title: baseNameOfRel(clean),
        path: clean,
        preview: !pin && !isDirty,
        dirty: isDirty,
        restored: isRestored,
        closable: true,
      },
      ctrl,
      pin,
      targetGroup,
    );
    if (line !== undefined && line > 0) {
      ctrl.scrollToLine(line);
    }
    this.scheduleActiveEditorGutterRefresh();
  }

  /**
   * Refreshes pending diff gutter markers on the active editor tab only when
   * the right panel is open and an editor tab is active (never while collapsed).
   */
  private scheduleActiveEditorGutterRefresh(): void {
    if (this.editorGutterTimer !== null) {
      window.clearTimeout(this.editorGutterTimer);
      this.editorGutterTimer = null;
    }
    if (!this.rightPanel.isOpen()) return;
    const activeEd = this.getActiveFileEditor();
    const sid = this.activeSessionId;
    if (!activeEd || !sid || activeEd.document.isUntitled()) return;
    const targetPath = activeEd.relPath;
    const seq = ++this.editorGutterSeq;
    this.editorGutterTimer = window.setTimeout(() => {
      this.editorGutterTimer = null;
      if (!this.rightPanel.isOpen() || seq !== this.editorGutterSeq || sid !== this.activeSessionId) {
        return;
      }
      void rpc
        .changesDiff({ sessionId: sid, path: targetPath, mode: "session" })
        .then((res) => {
          if (seq !== this.editorGutterSeq || sid !== this.activeSessionId) return;
          const curEd = this.getActiveFileEditor();
          if (!curEd || curEd.relPath !== targetPath) return;
          curEd.document.setPendingHunks(
            res.pending && !res.binary && !res.tooLarge ? (res.hunks ?? []) : [],
          );
        })
        .catch(() => {
          if (seq !== this.editorGutterSeq || sid !== this.activeSessionId) return;
          const curEd = this.getActiveFileEditor();
          if (curEd && curEd.relPath === targetPath) {
            curEd.document.setPendingHunks([]);
          }
        });
    }, 220);
  }

  private async copyActiveTabPath(relative: boolean): Promise<void> {
    const active = this.rightPanel.getActiveTab();
    if (!active.path) return;
    try {
      if (relative) {
        await rpc.copyText(active.path);
        this.showToast("Copied relative path.");
        return;
      }
      const st = await this.fsClient.stat(active.path, false);
      if (st?.absPath) {
        await rpc.copyText(st.absPath);
        this.showToast("Copied path.");
      }
    } catch (err) {
      this.showToast(`Copy path failed: ${formatError(err)}`, true);
    }
  }

  private syncFSWatch(): void {
    if (!this.fsClient) return;
    const visible = this.rightPanel.isOpen();
    if (!visible) {
      this.fsClient.syncWatch({ visible: false, dirs: [], files: [], watchGit: false });
      return;
    }
    const dirs = ["", ...this.fileTree.model.getExpandedPaths()];
    const files = Array.from(this.collectOpenDocumentPaths());
    this.fsClient.syncWatch({
      visible: true,
      dirs,
      files,
      watchGit: true,
    });
  }

  private scheduleWatchGitRefresh(): void {
    if (this.watchGitRefreshTimer !== null) {
      window.clearTimeout(this.watchGitRefreshTimer);
    }
    this.watchGitRefreshTimer = window.setTimeout(() => {
      this.watchGitRefreshTimer = null;
      if (this.rightPanel.isOpen()) {
        void this.fileTree.refreshGitDecorations();
      }
    }, 250);
  }

  private scheduleWatchBranchRefresh(): void {
    if (this.watchBranchRefreshTimer !== null) {
      window.clearTimeout(this.watchBranchRefreshTimer);
    }
    const sid = this.activeSessionId;
    if (!sid) return;
    this.watchBranchRefreshTimer = window.setTimeout(() => {
      this.watchBranchRefreshTimer = null;
      if (sid !== this.activeSessionId) return;
      void rpc
        .sessionSnapshotOpts(sid, 0, true)
        .then((snap) => {
          const st = this.sessions.get(sid);
          if (!st) return;
          st.handle = snap.session;
          const hostId = st.handle.hostId ?? st.handle.status.hostId ?? "";
          const wsKey = projectWorkspaceKey(hostId, st.handle.root);
          if (st.handle.status.branch) {
            this.workspaceBranchCache.set(wsKey, {
              isRepo: true,
              branch: st.handle.status.branch,
            });
          } else if (hostId) {
            this.probeWorkspaceBranch(st.handle.root, hostId, true);
          }
          void this.refreshLists();
          if (sid === this.activeSessionId) {
            this.scheduleRender();
          }
        })
        .catch(() => undefined);
    }, 250);
  }

  private isWorkspaceTurnBusy(root: string, hostId: string): boolean {
    for (const st of this.sessions.values()) {
      const stHost = st.handle.hostId ?? st.handle.status.hostId ?? "";
      if (stHost === hostId && st.handle.root === root && st.activeTurnId) {
        return true;
      }
    }
    return false;
  }

  private getWorkspaceUnsavedFiles(root: string, hostId: string): string[] {
    const wsKey = projectWorkspaceKey(hostId, root);
    const docMap = this.workspaceFileDocs.get(wsKey);
    if (!docMap) return [];
    const dirty: string[] = [];
    for (const [rel, doc] of docMap) {
      if (doc.isDirtyBuffer()) {
        dirty.push(rel);
      }
    }
    return dirty;
  }

  private probeWorkspaceBranch(root: string, hostId: string, force = false): void {
    if (!root) return;
    const wsKey = projectWorkspaceKey(hostId, root);
    if (this.workspaceBranchProbing.has(wsKey)) return;
    if (!force && this.workspaceBranchCache.has(wsKey)) return;
    this.workspaceBranchProbing.add(wsKey);
    const ref: FSRef = { root, ...(hostId ? { hostId } : {}) };
    void rpc
      .fsGitBranches({ ref })
      .then((res) => {
        const nextBranch = res.current || (res.detached && res.headSha ? res.headSha : "");
        const prev = this.workspaceBranchCache.get(wsKey);
        this.workspaceBranchCache.set(wsKey, { isRepo: res.isRepo, branch: nextBranch });
        if (!prev || prev.isRepo !== res.isRepo || prev.branch !== nextBranch) {
          this.scheduleRender();
        }
      })
      .catch(() => undefined)
      .finally(() => {
        this.workspaceBranchProbing.delete(wsKey);
      });
  }

  private openWorkspaceBranchSwitcher(
    anchor: HTMLElement,
    root: string,
    hostId: string,
    projectLabel: string,
    preferredBranch?: string,
  ): void {
    const ref: FSRef = { root, ...(hostId ? { hostId } : {}) };
    const wsKey = projectWorkspaceKey(hostId, root);
    openBranchPopover({
      anchor,
      ref,
      projectLabel,
      preferredBranch,
      onBeforeOpen: () => {
        this.closePlanExecModelMenu();
        this.closePopover();
      },
      isWorkspaceBusy: () => this.isWorkspaceTurnBusy(root, hostId),
      getUnsavedFiles: () => this.getWorkspaceUnsavedFiles(root, hostId),
      loadBranches: () => this.withRemoteBinaryCheck(() => rpc.fsGitBranches({ ref })),
      checkout: (params) => this.withRemoteBinaryCheck(() => rpc.fsGitCheckout(params)),
      onSwitched: (res) => {
        const nextBranch = res.branch || res.headSha || "";
        this.workspaceBranchCache.set(wsKey, { isRepo: true, branch: nextBranch });
        for (const st of this.sessions.values()) {
          const stHost = st.handle.hostId ?? st.handle.status.hostId ?? "";
          if (stHost === hostId && st.handle.root === root) {
            st.handle.status.branch = nextBranch;
          }
        }
        if (nextBranch) {
          this.showToast(`Switched ${projectLabel} to ${nextBranch}`);
        }
        void this.refreshLists();
        const active = this.getActiveSession();
        const activeHost = active?.handle.hostId ?? active?.handle.status.hostId ?? "";
        if (active && active.handle.root === root && activeHost === hostId) {
          void this.refreshActiveSessionSnapshot();
          if (this.rightPanel.isOpen()) {
            this.notifyAllFileEditors();
            void this.fileTree.refreshAllExpanded();
            this.changesTab.refresh();
          }
        }
        this.scheduleRender();
      },
    });
  }

  private handleWorkspaceWatchEvent(ev: DaemonEvent): void {
    const plan = classifyExternalChange({
      paths: ev.paths,
      gitChanged: ev.gitChanged,
      overflow: ev.overflow,
    });
    this.quickOpen?.invalidateCache();

    if (plan.refreshBranch) {
      this.scheduleWatchBranchRefresh();
    }
    // Editors live inside the right panel. While it is collapsed the fs watch
    // is off (syncFSWatch) and nothing is visible, so skip editor stats; the
    // onVisibilityChange(open) handler replays an overflow event that
    // re-notifies every open editor, and saves are guarded by ifHash anyway.
    if (!this.rightPanel.isOpen()) {
      return;
    }

    if (plan.notifyAllEditors) {
      this.notifyAllFileEditors();
    } else {
      const wsKey = this.currentWorkspaceKey();
      const docMap = wsKey ? this.workspaceFileDocs.get(wsKey) : undefined;
      for (const rel of plan.notifyEditors) {
        const doc = docMap?.get(rel);
        if (doc && doc.viewCount() > 0) {
          void doc.notifyExternalChange();
        }
      }
    }

    if (plan.refreshAllExpanded) {
      void this.fileTree.refreshAllExpanded();
    } else {
      if (plan.refreshDirsForPaths.length > 0) {
        void this.fileTree.refreshDirsForPaths(plan.refreshDirsForPaths);
      }
      if (plan.refreshGit) {
        this.scheduleWatchGitRefresh();
      }
    }
    if (plan.refreshWorktreeChanges) {
      this.changesTab.refresh();
    }
    if (plan.refreshGutter) {
      this.scheduleActiveEditorGutterRefresh();
    }
  }

  /** Returns deduplicated open FileDocuments for the active right panel. */
  private collectOpenDocuments(): FileDocument[] {
    const seen = new Set<FileDocument>();
    for (const [, ctrl] of this.rightPanel.getControllers()) {
      if (ctrl instanceof FileEditorTab) {
        seen.add(ctrl.document);
      }
    }
    return Array.from(seen);
  }

  /** Returns deduplicated relative paths of open disk-backed FileDocuments in the active right panel. */
  private collectOpenDocumentPaths(): Set<string> {
    const out = new Set<string>();
    for (const doc of this.collectOpenDocuments()) {
      if (!doc.isUntitled()) {
        out.add(doc.relPath);
      }
    }
    return out;
  }

  /** Asks every open FileDocument (once per document) to re-stat and reconcile with disk. */
  private notifyAllFileEditors(): void {
    for (const doc of this.collectOpenDocuments()) {
      void doc.notifyExternalChange();
    }
  }

  private collectTrackedFSPaths(): string[] {
    const out = new Set<string>(["."]);
    for (const dir of this.fileTree.model.getExpandedPaths()) {
      out.add(dir);
    }
    for (const rel of this.collectOpenDocumentPaths()) {
      out.add(rel);
    }
    return Array.from(out);
  }

  private handleWorkspacePathsChanged(paths: readonly string[]): void {
    const cleanPaths = paths.map((p) => p.replace(/^\/+|\/+$/g, "")).filter(Boolean);
    if (cleanPaths.length === 0) return;
    this.quickOpen?.invalidateCache();
    // Collapsed panel: editors are hidden and get an overflow re-notify on
    // reopen (see handleWorkspaceWatchEvent), so skip per-path stats here.
    if (!this.rightPanel.isOpen()) {
      return;
    }
    const wsKey = this.currentWorkspaceKey();
    const docMap = wsKey ? this.workspaceFileDocs.get(wsKey) : undefined;
    for (const rel of new Set(cleanPaths)) {
      const doc = docMap?.get(rel);
      if (doc && doc.viewCount() > 0) {
        void doc.notifyExternalChange();
      }
    }
    void this.fileTree.refreshDirsForPaths(cleanPaths);
    void this.fsClient.pollNow(cleanPaths);
  }

  private handleFSStatBatch(_ref: FSRef, res: FSStatBatchResult): void {
    const wsKey = this.currentWorkspaceKey();
    const docMap = wsKey ? this.workspaceFileDocs.get(wsKey) : undefined;
    const missing = new Set(res.missing ?? []);
    for (const missRel of missing) {
      const id = fileTabId(missRel);
      if (this.rightPanel.getController(id) instanceof FileEditorTab) {
        this.rightPanel.setTabDeleted(id, true);
      }
    }

    const dirsToRefresh: string[] = [];
    for (const [rel, entry] of Object.entries(res.entries ?? {})) {
      const normRel = rel === "." ? "" : rel;
      const tabId = fileTabId(normRel);
      const doc = docMap?.get(normRel);
      if (doc && doc.viewCount() > 0) {
        this.rightPanel.setTabDeleted(tabId, false);
        if (entry.mtimeNano !== doc.getLastKnownMtime()) {
          void doc.notifyExternalChange(entry.mtimeNano);
        }
      }
      if (entry.kind === "dir" || (entry.kind === "symlink" && entry.target === "dir")) {
        const prevMtime = this.dirMtimes.get(normRel);
        this.dirMtimes.set(normRel, entry.mtimeNano);
        if (prevMtime !== undefined && prevMtime !== entry.mtimeNano) {
          dirsToRefresh.push(normRel);
        }
      }
    }

    if (dirsToRefresh.length > 0) {
      this.quickOpen?.invalidateCache();
      void (async () => {
        for (const d of dirsToRefresh) {
          const out = await this.fsClient.list(d);
          if (out) {
            this.fileTree.model.setDirEntries(
              d,
              out.res.entries ?? [],
              out.res.total,
              Boolean(out.res.truncated),
            );
          }
        }
        this.fileTree.scheduleRender();
        void this.fileTree.refreshGitDecorations();
      })();
    }
  }

  /** Opens the right-panel Changes tab optionally focused on a path/turn/hunk. */
  private openChangesReview(target?: ChangesOpenTarget): void {
    this.changesTab.navigateTo({ source: "session", ...target });
    this.rightPanel.openSurfaceTab(CHANGES_TAB_ID);
    this.changesTab.focus();
  }

  private handleScopedUndoRedo(redo: boolean): void {
    if (!redo && this.changesTab.isFocused() && this.changesTab.handleUndoShortcut()) {
      return;
    }
    const activeEditor = this.getActiveFileEditor();
    if (activeEditor?.hasFocus()) {
      if (redo) activeEditor.runRedo();
      else activeEditor.runUndo();
      return;
    }
    if (this.fileTree.hasFocus()) {
      if (redo) void this.explorerActions.runRedo();
      else void this.explorerActions.runUndo();
      return;
    }
    const active = document.activeElement;
    if (
      active instanceof HTMLTextAreaElement ||
      active instanceof HTMLInputElement ||
      (active instanceof HTMLElement && active.isContentEditable)
    ) {
      try {
        document.execCommand(redo ? "redo" : "undo");
      } catch {
        // Ignore unsupported environments.
      }
    }
  }

  public isHostWindows(hostId: string): boolean {
    if (hostId) {
      const host = this.remoteHosts.find((h) => h.id === hostId);
      return (host?.remoteOS ?? "").toLowerCase() === "windows";
    }
    return (this.initInfo?.hostOS ?? "").toLowerCase() === "windows";
  }

  private isTargetHostWindows(): boolean {
    return this.isHostWindows(this.getActiveHostId());
  }

  public insertAtMentionsIntoComposer(relPaths: readonly string[]): void {
    if (relPaths.length === 0) return;
    const tokens = relPaths
      .map((p) => {
        const clean = p.replace(/^\/+/, "");
        return clean.includes(" ") ? `@"${clean}"` : `@${clean}`;
      })
      .join(" ");

    const input = this.composerInput;
    const val = input.value;
    const start = input.selectionStart ?? val.length;
    const end = input.selectionEnd ?? val.length;
    const needLeadSpace = start > 0 && !/\s$/.test(val.slice(0, start));
    const needTrailSpace = end < val.length ? !/^\s/.test(val.slice(end)) : true;
    const insertion = `${needLeadSpace ? " " : ""}${tokens}${needTrailSpace ? " " : ""}`;

    input.value = `${val.slice(0, start)}${insertion}${val.slice(end)}`;
    const nextCaret = start + insertion.length;
    input.focus();
    input.setSelectionRange(nextCaret, nextCaret);
    input.dispatchEvent(new Event("input"));
  }

  private renderTopbarAndBanners(): void {
    const cur = this.getActiveSession();
    const curHostId = cur?.handle.hostId ?? cur?.handle.status.hostId ?? "";
    const curIsGeneral = Boolean(cur?.handle.general);
    const subtitleText = cur
      ? curIsGeneral
        ? "No project (General chat)"
        : projectWorkspaceKey(curHostId, cur.handle.root)
      : "Open a project to start a session";

    const curWsKey = cur ? projectWorkspaceKey(curHostId, cur.handle.root) : "";
    const curProjLabel = cur
      ? curIsGeneral
        ? "General"
        : formatProjectLabel(cur.handle.root, curHostId ? "" : this.userHome)
      : "Sagittarius";
    if (cur && cur.handle.status.branch) {
      this.workspaceBranchCache.set(curWsKey, {
        isRepo: true,
        branch: cur.handle.status.branch,
      });
    } else if (cur && curHostId && !this.workspaceBranchCache.has(curWsKey)) {
      this.probeWorkspaceBranch(cur.handle.root, curHostId);
    }
    const curCachedBranch = curWsKey ? this.workspaceBranchCache.get(curWsKey) : undefined;
    const curBranch =
      cur?.handle.status.branch || (curCachedBranch?.isRepo ? curCachedBranch.branch : "") || "";

    const curTitle = cur
      ? (this.sessionSummaries.find((s) => s.sessionId === cur.handle.sessionId)?.title ?? "")
      : "";
    const desiredTitle = computeWindowTitle(this.windowSpec, cur ? curProjLabel : "", curTitle);
    if (desiredTitle !== this.lastWindowTitle) {
      this.lastWindowTitle = desiredTitle;
      void rpc.setWindowTitle(desiredTitle).catch(() => undefined);
    }

    const activeProj = cur
      ? this.projects.find((p) => p.root === cur.handle.root && (p.hostId ?? "") === curHostId)
      : this.activeRoot
        ? this.projects.find(
            (p) => p.root === this.activeRoot && (p.hostId ?? "") === this.activeHostId,
          )
        : undefined;
    const curRunAsUser =
      cur?.handle.status.runAsUser || cur?.handle.runAsUser || activeProj?.runAsUser || "";

    const topbarSig = JSON.stringify([
      cur?.handle.sessionId ?? "",
      cur ? curHostId : this.activeHostId,
      cur?.handle.root || this.activeRoot,
      curProjLabel,
      curBranch,
      cur?.handle.status.temporary ? 1 : 0,
      curRunAsUser,
      curTitle,
      this.windowSpec.kind,
      this.isMac ? 1 : 0,
      cur?.handle.status.googleChatBridged ? 1 : 0,
      cur?.handle.status.googleChatConfigured ? 1 : 0,
      cur?.handle.status.googleChatState ?? "",
      cur?.handle.status.googleChatError ?? "",
    ]);
    if (topbarSig === this.lastTopbarSig) {
      return;
    }
    this.lastTopbarSig = topbarSig;
    clearNode(this.topbarEl);

    const branchBadgeNodes: HTMLElement[] = [];
    if (cur && curBranch) {
      const topBranchBtn = el(
        "button",
        {
          className:
            "sag-branch-badge sag-branch-badge-btn sag-no-drag small font-monospace flex-shrink-0",
          title: `Git branch: ${curBranch} (click to switch branch in ${curProjLabel})`,
          attrs: {
            type: "button",
            "aria-haspopup": "dialog",
            "aria-expanded": "false",
            "data-branch-anchor": `topbar:${cur.handle.sessionId}`,
          },
        },
        [
          renderGitBranchIcon(12),
          el("span", {
            className: "sag-branch-badge-label text-truncate",
            text: curBranch,
          }),
          el("span", {
            className: "sag-branch-badge-caret",
            text: "▾",
            attrs: { "aria-hidden": "true" },
          }),
        ],
      );
      topBranchBtn.addEventListener("click", () => {
        this.openWorkspaceBranchSwitcher(topBranchBtn, cur.handle.root, curHostId, curProjLabel);
      });
      branchBadgeNodes.push(topBranchBtn);
    }

    const titleWrap = el("div", { className: "d-flex flex-column min-w-0" }, [
      el("h1", {
        className: "h6 mb-0 fw-semibold text-truncate",
        text: curProjLabel,
      }),
      el("div", { className: "d-flex align-items-center gap-2 min-w-0" }, [
        el("span", {
          className: "text-secondary small font-monospace text-truncate",
          text: subtitleText,
        }),
        ...branchBadgeNodes,
      ]),
    ]);

    const controls = el("div", {
      className: "d-flex flex-wrap align-items-center gap-2 sag-no-drag",
    });

    if (curRunAsUser && (cur?.handle.root || this.activeRoot)) {
      const targetRoot = cur?.handle.root || this.activeRoot;
      const targetHost = cur ? curHostId : this.activeHostId;
      controls.append(
        btn(
          `sudo -u ${curRunAsUser}`,
          "btn btn-sm sag-sudo-pill font-monospace",
          () => {
            this.openRunAsModal({
              root: targetRoot,
              hostId: targetHost,
              reopenOnSuccess: true,
            });
          },
          {
            title: `Workspace runs file operations and shell commands as ${curRunAsUser} via sudo -u. Click to configure or disable.`,
            "aria-label": `Configure sudo -u ${curRunAsUser}`,
          },
        ),
      );
    }

    if (cur?.handle.status.temporary) {
      controls.append(
        el(
          "div",
          {
            className: "sag-temp-pill d-inline-flex align-items-center gap-2",
            title: "Temporary chat, deleted when you close the app or chat",
          },
          [
            el("span", { className: "small fw-medium", text: "Temporary" }),
            btn(
              "Keep",
              "btn btn-sm sag-temp-keep-btn",
              () => {
                if (cur.pendingOpLabel) {
                  this.showToast("Wait for the current operation to finish.");
                  return;
                }
                void this.invokeSlashOp("chat keep");
              },
              { title: "Save this chat permanently (/chat keep)" },
            ),
          ],
        ),
      );
    }

    if (this.windowSpec.kind !== "all") {
      controls.append(
        btn(
          "All Projects",
          "btn btn-sm btn-outline-secondary",
          () => {
            void rpc
              .openWindow({
                kind: "all",
                ...(curHostId ? { hostId: curHostId } : {}),
                ...(cur?.handle.root ? { root: cur.handle.root } : {}),
                ...(cur?.handle.sessionId ? { sessionId: cur.handle.sessionId } : {}),
              })
              .catch((e) => this.showToast(`Open window failed: ${formatError(e)}`, true));
          },
          { title: "Open or focus the combined All Projects window" },
        ),
      );
    } else if (cur) {
      controls.append(
        btn(
          "Pop Out ↗",
          "btn btn-sm btn-outline-secondary",
          () => {
            void this.openChatInNewWindow(
              cur.handle.root,
              curHostId,
              cur.handle.sessionId,
              curTitle || "Chat",
              curProjLabel,
            );
          },
          { title: "Open this chat in its own window" },
        ),
      );
    }

    if (cur) {
      const gchatBridged = Boolean(cur.handle.status.googleChatBridged);
      const gchatConfigured = Boolean(cur.handle.status.googleChatConfigured);
      const gchatState = cur.handle.status.googleChatState ?? "off";
      const gchatErr = (cur.handle.status.googleChatError ?? "").trim();
      const gchatLabel = gchatBridged
        ? gchatState === "error"
          ? "⚠ Google Chat"
          : gchatState === "reconnecting" || gchatState === "connecting"
            ? "◌ Google Chat"
            : "● Google Chat"
        : "Google Chat";
      const gchatClass = gchatBridged
        ? gchatState === "error"
          ? "btn btn-sm btn-outline-danger"
          : "btn btn-sm btn-outline-success"
        : "btn btn-sm btn-outline-secondary";
      const gchatTitle = gchatBridged
        ? gchatErr
          ? `Google Chat connected (${gchatState}: ${gchatErr}). Click to disconnect.`
          : `Google Chat connected (${gchatState}). Click to disconnect this chat.`
        : gchatConfigured
          ? "Connect this chat to your Google Chat 1:1 DM (hands over if active on another chat)"
          : "Configure Google Chat bridge in Settings → General → Google Chat";
      controls.append(
        btn(
          gchatLabel,
          gchatClass,
          () => {
            void this.toggleGoogleChatBridge();
          },
          { title: gchatTitle },
        ),
      );
    }

    controls.append(
      btn(
        `Commands (${primaryShortcutLabel("K", this.isMac)})`,
        "btn btn-sm btn-outline-light",
        () => {
          this.callbacks.openDialog("command-palette");
        },
      ),
      btn(
        "Settings",
        "btn btn-sm btn-outline-secondary",
        () => {
          this.callbacks.openDialog("settings");
        },
      ),
    );

    this.topbarEl.append(titleWrap, controls);
  }

  private renderTranscriptAndInteractions(): void {
    const cur = this.getActiveSession();
    if (!cur) {
      clearNode(this.transcriptItemsEl);
      clearNode(this.interactionsEl);
      this.interactionCardNodes.clear();
      this.interactionCardSessionId = "";
      // The welcome card now occupies the container; force a full rebuild
      // when any session (even the previous one) becomes active again.
      this.transcript.reset();
      this.transcriptItemsEl.appendChild(
        el("section", { className: "text-center py-5 text-secondary" }, [
          el("h2", { className: "h5 text-light mb-2", text: "Welcome to Sagittarius" }),
          el("p", {
            className: "mb-3",
            text: "Open a local project directory or resume an existing session from the sidebar.",
          }),
          el("div", { className: "d-flex justify-content-center gap-2" }, [
            btn(`Open Project (${primaryShortcutLabel("O", this.isMac)})`, "btn btn-primary", () => {
              void this.pickAndOpenProject();
            }),
            btn("General Chat", "btn btn-outline-info", () => {
              void this.createGeneralSession(false);
            }),
          ]),
        ]),
      );
      return;
    }

    const sessionId = cur.handle.sessionId;
    const entries: TranscriptEntry<HTMLElement>[] = [];
    // Banners prepend in this order, so the notice ends up above onboarding.
    if (cur.handle.needsOnboarding) {
      entries.push({
        id: "__onboarding__",
        signature: "onboarding",
        prepend: true,
        build: () =>
          this.buildBannerCard(
            "Provider Setup Required",
            "Configure Gemini, Vertex AI, Anthropic, OpenAI, OpenRouter, or a local server to start chatting.",
            "Configure Provider",
            () => this.callbacks.openDialog("onboarding"),
          ),
      });
    }
    const notice = cur.handle.notice;
    if (notice) {
      entries.push({
        id: "__notice__",
        signature: notice,
        prepend: true,
        build: () =>
          this.buildBannerCard("Provider Notice", notice, "Open Providers", () =>
            this.callbacks.openDialog("providers"),
          ),
      });
    }
    if (cur.historyStart > 0) {
      const earlier = cur.historyStart;
      const loading = cur.loadingHistory;
      entries.push({
        id: "__load_earlier__",
        signature: `${earlier}:${loading}`,
        build: () => this.buildLoadEarlierRow(sessionId, earlier, loading),
      });
    }
    const showThinking = effectiveShowThinking(cur);
    for (const item of cur.items) {
      if (
        item.kind === "assistant" &&
        !item.text &&
        !(showThinking && Boolean(item.reasoning))
      ) {
        continue;
      }
      entries.push({
        id: item.id,
        signature: this.itemSignature(cur, item),
        build: () => this.buildTranscriptItemNode(cur, item),
        ...this.liveItemPatch(cur, item),
      });
    }
    try {
      this.transcript.reconcile(sessionId, entries);
    } finally {
      // Render pending approvals and ask_user prompts even if a transcript row fails.
      // Reconcile by interactionId so active inputs and buttons survive streaming renders.
      const effectivePending = mergeEffectivePendingInteractions(
        sessionId,
        cur.pendingInteractions,
        cur.handle.status.team?.pendingConfirms,
      );
      this.reconcileInteractionCards(sessionId, effectivePending);

      if (this.autoFollowBottom || this.forceScrollBottom) {
        this.forceScrollBottom = false;
        this.scrollTranscriptToBottom();
      }
      this.syncTurnNavigation();
    }
  }

  private reconcileInteractionCards(
    sessionId: string,
    pending: readonly InteractionPayload[],
  ): void {
    if (this.interactionCardSessionId !== sessionId) {
      clearNode(this.interactionsEl);
      this.interactionCardNodes.clear();
      this.interactionCardSessionId = sessionId;
    }
    const cur = this.sessions.get(sessionId);
    const isTeamTurnActive = Boolean(cur?.handle.status.leasedBy?.teamTurnActive);
    reconcileKeyedCards(
      this.interactionsEl,
      this.interactionCardNodes,
      pending,
      (p) => `${p.interactionId}:${isTeamTurnActive && p.kind === "ask" ? "ro" : "rw"}`,
      (p) => this.buildInteractionCard(sessionId, p),
    );
  }

  /** Scroll offset (px) from the top at which the next history page loads. */
  private static readonly HISTORY_PREFETCH_PX = 180;

  private scrollTranscriptToBottom(smooth = false): void {
    if (!this.transcriptEl) return;
    this.autoFollowBottom = true;
    this.programmaticScrollPending = true;
    if (smooth) {
      this.transcriptEl.scrollTo({
        top: this.transcriptEl.scrollHeight,
        behavior: "smooth",
      });
    } else {
      this.transcriptEl.scrollTop = this.transcriptEl.scrollHeight;
    }
    this.lastTranscriptScrollTop = this.transcriptEl.scrollTop;
    window.requestAnimationFrame(() => {
      this.programmaticScrollPending = false;
      if (this.transcriptEl) {
        this.lastTranscriptScrollTop = this.transcriptEl.scrollTop;
      }
    });
  }

  /**
   * Loads the next older page as the user nears the top, so scrolling back
   * through a long chat feels continuous. The button row covers chats too
   * short to scroll.
   */
  private onTranscriptScroll(): void {
    const scrollTop = this.transcriptEl.scrollTop;
    if (!this.programmaticScrollPending) {
      this.autoFollowBottom = nextAutoFollowFromScroll({
        wasFollowing: this.autoFollowBottom,
        prevScrollTop: this.lastTranscriptScrollTop,
        scrollTop,
        clientHeight: this.transcriptEl.clientHeight,
        scrollHeight: this.transcriptEl.scrollHeight,
      });
    }
    this.lastTranscriptScrollTop = scrollTop;
    this.scheduleTurnNavSync();
    if (this.forceScrollBottom) return;
    if (scrollTop >= WorkspaceController.HISTORY_PREFETCH_PX) return;
    const cur = this.getActiveSession();
    if (!cur || cur.historyStart <= 0 || cur.loadingHistory) return;
    void this.loadEarlierHistory(cur.handle.sessionId, false);
  }

  private scheduleTurnNavSync(): void {
    if (this.navScrollRafId !== null) return;
    this.navScrollRafId = window.requestAnimationFrame(() => {
      this.navScrollRafId = null;
      this.syncTurnNavigation();
    });
  }

  private createDownArrowSvg(): SVGSVGElement {
    const ns = "http://www.w3.org/2000/svg";
    const svg = document.createElementNS(ns, "svg");
    svg.setAttribute("viewBox", "0 0 16 16");
    svg.setAttribute("width", "15");
    svg.setAttribute("height", "15");
    svg.setAttribute("fill", "none");
    svg.setAttribute("stroke", "currentColor");
    svg.setAttribute("stroke-width", "1.8");
    svg.setAttribute("stroke-linecap", "round");
    svg.setAttribute("stroke-linejoin", "round");
    svg.setAttribute("aria-hidden", "true");
    const path = document.createElementNS(ns, "path");
    path.setAttribute("d", "M8 3v9M4 8.5L8 12.5L12 8.5");
    svg.appendChild(path);
    return svg;
  }

  private scrollToLatestBottom(): void {
    this.forceScrollBottom = false;
    this.scrollTranscriptToBottom(true);
    this.scheduleTurnNavSync();
  }

  private measureLoadedTurnOffsets(turns: readonly TurnNavItem[]): MeasuredTurnOffset[] {
    const measured: MeasuredTurnOffset[] = [];
    for (let i = 0; i < turns.length; i++) {
      const t = turns[i]!;
      const domId = t.userDomItemId || t.firstResponseDomItemId;
      if (!domId) continue;
      const node = this.transcriptItemsEl.querySelector<HTMLElement>(
        `[data-item-id="${CSS.escape(domId)}"]`,
      );
      if (!node) continue;
      measured.push({ turnIndex: i, topPx: node.offsetTop });
    }
    return measured;
  }

  private syncTurnNavigation(): void {
    const cur = this.getActiveSession();
    if (!cur) {
      this.cachedNavTurns = [];
      this.lastActiveTurnIdx = -1;
      this.turnRailEl.hidden = true;
      this.turnRailTooltipEl.hidden = true;
      this.stickyPromptBarEl.hidden = true;
      this.stickyPromptShowPillEl.hidden = true;
      this.jumpBottomBtnEl.classList.remove("is-visible", "is-streaming");
      this.transcriptEl.classList.remove("has-turn-rail", "has-sticky-prompt");
      return;
    }

    const turns = deriveSessionTurns(cur);
    this.cachedNavTurns = turns;

    const distFromBottom =
      this.transcriptEl.scrollHeight -
      this.transcriptEl.scrollTop -
      this.transcriptEl.clientHeight;
    const showJump = distFromBottom > JUMP_TO_BOTTOM_THRESHOLD_PX;
    this.jumpBottomBtnEl.classList.toggle("is-visible", showJump);
    this.jumpBottomBtnEl.classList.toggle("is-streaming", Boolean(cur.activeTurnId));

    if (turns.length === 0) {
      this.lastActiveTurnIdx = -1;
      this.turnRailEl.hidden = true;
      this.turnRailTooltipEl.hidden = true;
      this.stickyPromptBarEl.hidden = true;
      this.stickyPromptShowPillEl.hidden = true;
      this.transcriptEl.classList.remove("has-turn-rail", "has-sticky-prompt");
      return;
    }

    const showStickyOverlay = !this.stickyPromptHidden;
    this.transcriptEl.classList.toggle("has-sticky-prompt", showStickyOverlay);
    const stickyReadingOffset = (showStickyOverlay ? 64 : 0) + 36;
    const measured = this.measureLoadedTurnOffsets(turns);
    const activeIdx = resolveActiveTurnFromScroll(
      measured,
      turns.length,
      this.transcriptEl.scrollTop,
      this.transcriptEl.clientHeight,
      this.transcriptEl.scrollHeight,
      stickyReadingOffset,
      this.lastActiveTurnIdx >= 0 ? this.lastActiveTurnIdx : undefined,
    );
    this.lastActiveTurnIdx = activeIdx;
    const activeTurn = turns[activeIdx] ?? turns[turns.length - 1]!;

    this.renderTurnRail(cur, turns, activeIdx);
    this.renderStickyPromptBar(cur, activeTurn, turns.length);
  }

  private renderTurnRail(
    cur: SessionViewState,
    turns: readonly TurnNavItem[],
    activeIdx: number,
  ): void {
    const showRail = turns.length >= 2;
    this.turnRailEl.hidden = !showRail;
    this.transcriptEl.classList.toggle("has-turn-rail", showRail);
    if (!showRail) {
      this.turnRailTooltipEl.hidden = true;
      this.lastTurnRailSig = "";
      return;
    }

    const dots = computeVisibleDotWindow(turns.length, activeIdx);
    const sig = `${cur.handle.sessionId}:${turns.length}:${activeIdx}:${dots.map((d) => `${d.turnIndex}:${d.fadeTier}`).join(",")}`;
    if (sig === this.lastTurnRailSig) return;
    this.lastTurnRailSig = sig;

    clearNode(this.turnRailEl);
    for (const spec of dots) {
      const turnItem = turns[spec.turnIndex]!;
      const dotEl = el("span", {
        className: "sag-turn-dot",
        attrs: { "aria-hidden": "true" },
      });
      const dotBtn = el(
        "button",
        {
          className: spec.isActive ? "sag-turn-dot-btn is-active" : "sag-turn-dot-btn",
          attrs: {
            type: "button",
            "data-turn-index": String(spec.turnIndex),
            "data-fade": String(spec.fadeTier),
            "aria-label": `Turn ${spec.turn} of ${turns.length}: ${turnItem.preview}`,
            ...(spec.isActive ? { "aria-current": "true" } : {}),
          },
        },
        [dotEl],
      );

      const showTip = (): void => {
        const prefix =
          spec.isEdgePager === "older"
            ? `↑ Turn #${spec.turn} (earlier)`
            : spec.isEdgePager === "newer"
              ? `↓ Turn #${spec.turn} (newer)`
              : `Turn #${spec.turn}`;
        setTextIfChanged(this.turnRailTooltipEl, `${prefix} · ${turnItem.preview}`);
        const stageRect = this.transcriptStageEl.getBoundingClientRect();
        const btnRect = dotBtn.getBoundingClientRect();
        const topPx = Math.max(8, Math.round(btnRect.top - stageRect.top + btnRect.height / 2 - 14));
        this.turnRailTooltipEl.style.top = `${topPx}px`;
        this.turnRailTooltipEl.hidden = false;
      };
      dotBtn.addEventListener("mouseenter", showTip);
      dotBtn.addEventListener("focus", showTip);
      dotBtn.addEventListener("blur", () => {
        this.turnRailTooltipEl.hidden = true;
      });

      bindImmediatePress(dotBtn, () => {
        this.turnRailTooltipEl.hidden = true;
        void this.scrollToTurn(cur, turnItem);
      });
      this.turnRailEl.appendChild(dotBtn);
    }
  }

  private handleTurnRailKeydown(ev: KeyboardEvent): void {
    const buttons = [...this.turnRailEl.querySelectorAll<HTMLButtonElement>(".sag-turn-dot-btn")];
    if (buttons.length === 0) return;
    const focusedIdx = buttons.indexOf(document.activeElement as HTMLButtonElement);
    let nextIdx = -1;
    if (ev.key === "ArrowUp") nextIdx = Math.max(0, focusedIdx - 1);
    else if (ev.key === "ArrowDown") nextIdx = Math.min(buttons.length - 1, focusedIdx + 1);
    else if (ev.key === "Home") nextIdx = 0;
    else if (ev.key === "End") nextIdx = buttons.length - 1;
    if (nextIdx >= 0 && nextIdx !== focusedIdx) {
      ev.preventDefault();
      buttons[nextIdx]?.focus();
    }
  }

  private async loadHistoryUntilIndex(sessionId: string, targetIndex: number): Promise<void> {
    const state = this.sessions.get(sessionId);
    if (!state || targetIndex < 0 || state.historyStart <= targetIndex) return;
    if (state.loadingHistory) return;
    state.loadingHistory = true;
    this.scheduleRender();
    try {
      while (state.historyStart > targetIndex && state.historyStart > 0) {
        const before = state.historyStart;
        const page = await rpc.sessionHistory(sessionId, before, HISTORY_MAX_PAGE_LIMIT);
        if (this.sessions.get(sessionId) !== state || state.historyStart !== before) return;
        if (page.start >= before) return;
        this.prependAnchored(sessionId, () => {
          prependHistoryPage(state, page);
          if (state.historyStart <= targetIndex || state.historyStart <= 0) {
            state.loadingHistory = false;
          }
        });
      }
    } catch (err) {
      this.showToast(`Loading earlier messages failed: ${formatError(err)}`, true);
    } finally {
      state.loadingHistory = false;
      if (this.sessions.get(sessionId) === state) this.scheduleRender();
    }
  }

  private async scrollToTurn(cur: SessionViewState, turn: TurnNavItem): Promise<void> {
    const sid = cur.handle.sessionId;
    if (!turn.userDomItemId && turn.transcriptIndex >= 0 && cur.historyStart > turn.transcriptIndex) {
      await this.loadHistoryUntilIndex(sid, turn.transcriptIndex);
      if (this.activeSessionId !== sid) return;
      const refreshed = deriveSessionTurns(cur);
      const updated = refreshed.find((t) => t.turn === turn.turn);
      if (updated) turn = updated;
    }

    // Prefer landing at the start of the agent's main response right beneath
    // the sticky prompt bar; fall back to the user prompt card if no response yet.
    const targetId = turn.firstResponseDomItemId || turn.userDomItemId;
    if (!targetId) return;
    const node = this.transcriptItemsEl.querySelector<HTMLElement>(
      `[data-item-id="${CSS.escape(targetId)}"]`,
    );
    if (!node) return;
    this.forceScrollBottom = false;
    this.autoFollowBottom = false;
    if (this.stickyPromptExpanded) {
      this.stickyPromptExpanded = false;
      this.lastStickyPromptSig = "";
    }
    const stickyOffset = !this.stickyPromptHidden ? 68 : 12;
    const destTop = Math.max(0, node.offsetTop - stickyOffset);
    this.programmaticScrollPending = true;
    this.transcriptEl.scrollTo({ top: destTop, behavior: "smooth" });
    window.requestAnimationFrame(() => {
      this.programmaticScrollPending = false;
    });
    this.scheduleTurnNavSync();
  }

  private renderStickyPromptBar(
    cur: SessionViewState,
    turn: TurnNavItem,
    totalTurns: number,
  ): void {
    const isBusy = Boolean(
      cur.activeTurnId ||
        cur.pendingOpLabel ||
        cur.handle.status.team?.pauseState === "pausing",
    );
    const sig = [
      cur.handle.sessionId,
      turn.turn,
      totalTurns,
      turn.promptText.length,
      turn.imageCount,
      this.stickyPromptHidden ? 1 : 0,
      this.stickyPromptExpanded ? 1 : 0,
      isBusy ? 1 : 0,
    ].join(":");
    if (sig === this.lastStickyPromptSig) return;
    this.lastStickyPromptSig = sig;

    if (this.stickyPromptHidden) {
      this.stickyPromptBarEl.hidden = true;
      setTextIfChanged(this.stickyPromptShowPillEl, `Prompt ${turn.turn}/${totalTurns} ▾`);
      this.stickyPromptShowPillEl.hidden = false;
      return;
    }

    this.stickyPromptShowPillEl.hidden = true;
    this.stickyPromptBarEl.hidden = false;
    this.stickyPromptBarEl.classList.toggle("is-expanded", this.stickyPromptExpanded);
    clearNode(this.stickyPromptBarEl);

    const turnBadge = el("span", {
      className: "sag-sticky-prompt-badge",
      text: `${turn.turn}/${totalTurns}`,
      title: `Turn ${turn.turn} of ${totalTurns}`,
    });

    const promptBtn = el(
      "button",
      {
        className: "sag-sticky-prompt-text-btn",
        attrs: {
          type: "button",
          "aria-expanded": this.stickyPromptExpanded ? "true" : "false",
          title: this.stickyPromptExpanded
            ? "Collapse prompt"
            : "Click to expand prompt & show Copy / Fork / Rewind actions",
        },
      },
      [
        el("span", {
          className: this.stickyPromptExpanded
            ? "sag-sticky-prompt-text is-expanded"
            : "sag-sticky-prompt-text",
          text: turn.promptText || turn.preview,
        }),
      ],
    );
    promptBtn.addEventListener("click", () => {
      this.stickyPromptExpanded = !this.stickyPromptExpanded;
      this.lastStickyPromptSig = "";
      this.syncTurnNavigation();
    });

    const actionsMenuBtn = el("button", {
      className: "btn btn-sm btn-link sag-sticky-prompt-icon-btn",
      text: "⋯",
      attrs: {
        type: "button",
        title: "Prompt actions (Copy, Fork, Rewind)",
        "aria-label": "Prompt actions",
        "aria-haspopup": "menu",
      },
    });
    actionsMenuBtn.addEventListener("click", (ev) => {
      ev.stopPropagation();
      this.openPromptActionsMenu(actionsMenuBtn, cur, turn, totalTurns);
    });

    const hideBtn = el("button", {
      className: "btn btn-sm btn-link sag-sticky-prompt-icon-btn",
      text: "×",
      attrs: {
        type: "button",
        title: "Hide prompt bar",
        "aria-label": "Hide prompt bar",
      },
    });
    hideBtn.addEventListener("click", (ev) => {
      ev.stopPropagation();
      this.stickyPromptHidden = true;
      this.stickyPromptExpanded = false;
      this.lastStickyPromptSig = "";
      this.schedulePersistUIState();
      this.syncTurnNavigation();
    });

    const topRowChildren: HTMLElement[] = [turnBadge, promptBtn];
    if (turn.imageCount > 0) {
      topRowChildren.push(
        el("span", {
          className: "badge text-bg-secondary flex-shrink-0",
          text: `${turn.imageCount} att`,
        }),
      );
    }
    topRowChildren.push(actionsMenuBtn, hideBtn);

    this.stickyPromptBarEl.appendChild(
      el("div", { className: "sag-sticky-prompt-row" }, topRowChildren),
    );

    if (this.stickyPromptExpanded) {
      const isLeasedBusy = Boolean(cur.handle.status.leasedBy?.leadBusy);
      const isWriteLocked = Boolean(isLeasedBusy || cur.handle.status.projectLockedBy);
      const canCopyInput = !isLeasedBusy || this.hasBtwComposerIntent();
      const rewindCheck = canRewindTurn(turn.turn, totalTurns, isBusy);
      const rewindAllowed = rewindCheck.allowed && !isWriteLocked;
      const rewindReason = isWriteLocked
        ? isLeasedBusy
          ? "Team Lead is actively working (wait for pause/finish or Detach from Team)"
          : "Project is write-locked while Team Lead is actively working"
        : rewindCheck.reason;
      const copyInputBtn = btn(
        "Copy to Input",
        "btn btn-sm btn-outline-light",
        () => {
          if (canCopyInput) this.copyPromptToComposer(turn.promptText);
        },
        {
          ...(!canCopyInput
            ? { title: "Team Lead is actively working (use Ask /btw or wait for pause/finish)" }
            : {}),
        },
      );
      copyInputBtn.disabled = !canCopyInput;
      const copyClipBtn = btn("Copy Text", "btn btn-sm btn-outline-secondary", () => {
        void this.copyCodeToClipboard(turn.promptText).then((ok) => {
          if (ok) this.showToast("Prompt copied to clipboard.");
        });
      });
      const forkBtn = btn("Fork from Here…", "btn btn-sm btn-outline-info", () => {
        void this.forkFromTurn(cur, turn);
      });
      const rewindBtn = btn(
        "Rewind to Here…",
        "btn btn-sm btn-outline-danger",
        () => {
          if (rewindAllowed) void this.rewindToTurn(cur, turn, totalTurns);
        },
        {
          ...(rewindReason ? { title: rewindReason } : {}),
        },
      );
      rewindBtn.disabled = !rewindAllowed;

      this.stickyPromptBarEl.appendChild(
        el("div", { className: "sag-sticky-prompt-actions" }, [
          copyInputBtn,
          copyClipBtn,
          forkBtn,
          rewindBtn,
        ]),
      );
    }
  }

  private openPromptActionsMenu(
    anchor: HTMLElement,
    cur: SessionViewState,
    turn: TurnNavItem,
    totalTurns: number,
  ): void {
    const isBusy = Boolean(
      cur.activeTurnId ||
        cur.pendingOpLabel ||
        cur.handle.status.team?.pauseState === "pausing",
    );
    const isLeasedBusy = Boolean(cur.handle.status.leasedBy?.leadBusy);
    const isWriteLocked = Boolean(isLeasedBusy || cur.handle.status.projectLockedBy);
    const canCopyInput = !isLeasedBusy || this.hasBtwComposerIntent();
    const rewindCheck = canRewindTurn(turn.turn, totalTurns, isBusy);
    const rewindAllowed = rewindCheck.allowed && !isWriteLocked;
    const items: RowMenuItem[] = [
      {
        label: "Copy to Input Box",
        disabled: !canCopyInput,
        onSelect: () => {
          if (canCopyInput) this.copyPromptToComposer(turn.promptText);
        },
      },
      {
        label: "Copy Text to Clipboard",
        onSelect: () => {
          void this.copyCodeToClipboard(turn.promptText).then((ok) => {
            if (ok) this.showToast("Prompt copied to clipboard.");
          });
        },
      },
      {
        label: `Fork from Turn #${turn.turn}…`,
        separatorBefore: true,
        onSelect: () => void this.forkFromTurn(cur, turn),
      },
      {
        label: rewindAllowed
          ? `Rewind to Turn #${turn.turn}…`
          : isWriteLocked
            ? `Rewind to Turn #${turn.turn} (locked by Team Lead)`
            : `Rewind to Turn #${turn.turn} (last 2 prompts only)`,
        danger: rewindAllowed,
        disabled: !rewindAllowed,
        onSelect: () => {
          if (rewindAllowed) {
            void this.rewindToTurn(cur, turn, totalTurns);
          }
        },
      },
    ];
    openRowMenu(anchor, items);
  }

  private copyPromptToComposer(text: string): void {
    const trimmed = text.trim();
    if (!trimmed) return;
    this.restoreToComposer(trimmed, []);
    this.showToast("Prompt copied to input box.");
  }

  private async forkFromTurn(cur: SessionViewState, turn: TurnNavItem): Promise<void> {
    const confirmed = await confirmForkFromTurnModal({
      turn: turn.turn,
      preview: turn.preview,
    });
    if (!confirmed) return;

    const parentSessionId = cur.handle.sessionId;
    try {
      const forked = await rpc.sessionFork({
        parentSessionId,
        sideQuestion: false,
        upToTurn: turn.turn,
        ...(turn.messageId ? { upToMessageId: turn.messageId } : {}),
        branchedFromPreview: turn.preview,
      });
      await this.refreshLists();
      const targetRoot = forked.session.root || cur.handle.root;
      const targetHost = forked.session.hostId ?? cur.handle.hostId ?? "";
      await this.resumeAndActivate(targetRoot, forked.session.sessionId, targetHost);
      this.showToast(`Forked conversation from Turn #${turn.turn}.`);
    } catch (err) {
      this.showToast(`Fork failed: ${formatError(err)}`, true);
    }
  }

  private async rewindToTurn(
    cur: SessionViewState,
    turn: TurnNavItem,
    totalTurns: number,
  ): Promise<void> {
    if (cur.handle.status.leasedBy?.leadBusy || cur.handle.status.projectLockedBy) {
      this.showToast("Cannot rewind while Team Lead is actively working in this project.", true);
      return;
    }
    const isBusy = Boolean(
      cur.activeTurnId ||
        cur.pendingOpLabel ||
        cur.handle.status.team?.pauseState === "pausing",
    );
    const check = canRewindTurn(turn.turn, totalTurns, isBusy);
    if (!check.allowed) {
      this.showToast(check.reason || "Cannot rewind this turn.", true);
      return;
    }

    const trackedFiles = this.cachedNavTurns
      .filter((t) => t.turn >= turn.turn)
      .reduce((acc, t) => acc + t.trackedFiles, 0);
    const snapshotsEnabled = cur.handle.status.hasPendingChanges !== undefined;

    const outcome = await confirmRewindToTurnModal({
      turn: turn.turn,
      turnsBack: check.turnsBack,
      preview: turn.preview,
      trackedFiles,
      snapshotsEnabled,
    });
    if (!outcome.confirmed) return;

    const sid = cur.handle.sessionId;
    try {
      const res = await rpc.sessionRewind({
        sessionId: sid,
        targetTurn: turn.turn,
        ...(turn.messageId ? { targetMessageId: turn.messageId } : {}),
        undoFiles: outcome.undoFiles,
      });
      const snap = await rpc.sessionSnapshotOpts(sid, resyncTranscriptLimit(cur), false);
      const updated = applySnapshotToSession(cur, snap, this.selfClientId);
      this.sessions.set(sid, updated);
      this.stickyPromptExpanded = false;
      this.lastTurnRailSig = "";
      this.lastStickyPromptSig = "";
      this.forceScrollBottom = true;
      this.scheduleRender();

      if (res.promptText && sid === this.activeSessionId) {
        this.restoreToComposer(res.promptText, []);
      }
      if (res.revertedFiles && res.revertedFiles.length > 0) {
        void this.fileTree.refreshDirsForPaths(res.revertedFiles);
        if (this.rightPanel.isOpen()) {
          this.changesTab.onChangesUpdated();
        }
      }
      void this.refreshLists();

      const parts: string[] = [
        `Rewound ${res.turnsRemoved} ${res.turnsRemoved === 1 ? "turn" : "turns"}`,
      ];
      if (res.revertedFiles && res.revertedFiles.length > 0) {
        parts.push(
          `reverted ${res.revertedFiles.length} ${res.revertedFiles.length === 1 ? "file" : "files"}`,
        );
      }
      if (res.undoWarnings && res.undoWarnings.length > 0) {
        parts.push(`skipped: ${res.undoWarnings.join("; ")}`);
      }
      this.showToast(parts.join(" · "), Boolean(res.undoWarnings && res.undoWarnings.length > 0));
    } catch (err) {
      this.showToast(`Rewind failed: ${formatError(err)}`, true);
    }
  }

  private buildLoadEarlierRow(sessionId: string, earlier: number, loading: boolean): HTMLElement {
    const noun = earlier === 1 ? "message" : "messages";
    const row = el("div", { className: "sag-load-earlier" }, [
      el("span", {
        className: "text-secondary small",
        text: loading ? "Loading earlier messages…" : `${earlier} earlier ${noun}`,
      }),
    ]);
    if (!loading) {
      row.appendChild(
        btn("Load earlier", "btn btn-sm btn-outline-secondary", () => {
          void this.loadEarlierHistory(sessionId, false);
        }),
      );
      if (earlier <= HISTORY_LOAD_ALL_MAX) {
        row.appendChild(
          btn("Load all", "btn btn-sm btn-link", () => {
            void this.loadEarlierHistory(sessionId, true);
          }),
        );
      }
    }
    return row;
  }

  /**
   * Fetches older transcript rows and prepends them while holding the
   * viewport on the message the user was reading. Single-flight per session;
   * a page that arrives after the session changed or after the cursor moved
   * (resync, /clear) is dropped. With all=true it keeps paging until the
   * start of the chat, stopping if the daemon stops making progress.
   */
  private async loadEarlierHistory(sessionId: string, all: boolean): Promise<void> {
    const state = this.sessions.get(sessionId);
    if (!state || state.loadingHistory || state.historyStart <= 0) return;
    state.loadingHistory = true;
    this.scheduleRender();
    try {
      do {
        const before = state.historyStart;
        const limit = all ? HISTORY_MAX_PAGE_LIMIT : HISTORY_PAGE_LIMIT;
        const page = await rpc.sessionHistory(sessionId, before, limit);
        if (this.sessions.get(sessionId) !== state || state.historyStart !== before) return;
        // No progress means the daemon has nothing older; stop, don't spin.
        if (page.start >= before) return;
        this.prependAnchored(sessionId, () => {
          prependHistoryPage(state, page);
          // Settle the row inside the anchored render so its final height
          // is measured, not swapped in a frame later above the viewport.
          if (!all || state.historyStart <= 0) state.loadingHistory = false;
        });
      } while (all && state.historyStart > 0);
    } catch (err) {
      this.showToast(`Loading earlier messages failed: ${formatError(err)}`, true);
    } finally {
      state.loadingHistory = false;
      if (this.sessions.get(sessionId) === state) this.scheduleRender();
    }
  }

  /**
   * Applies a mutation that adds rows above the viewport, renders it right
   * away, and shifts scrollTop by the height added so the visible message
   * does not move. Non-active sessions just mutate.
   */
  private prependAnchored(sessionId: string, mutate: () => void): void {
    if (sessionId !== this.activeSessionId) {
      mutate();
      return;
    }
    const prevHeight = this.transcriptEl.scrollHeight;
    const prevTop = this.transcriptEl.scrollTop;
    mutate();
    this.renderTranscriptAndInteractions();
    const grown = this.transcriptEl.scrollHeight - prevHeight;
    this.programmaticScrollPending = true;
    this.transcriptEl.scrollTop = prevTop + grown;
    this.lastTranscriptScrollTop = this.transcriptEl.scrollTop;
    window.requestAnimationFrame(() => {
      this.programmaticScrollPending = false;
    });
  }

  /**
   * Restores a user-toggled <details> element's open state across transcript
   * card rebuilds (e.g. while a polling tool streams status updates) and
   * records subsequent toggles.
   */
  private bindDetailsOpenState(
    details: HTMLDetailsElement,
    key: string,
    defaultOpen: boolean,
  ): void {
    details.open = this.detailsOpenState.get(key) ?? defaultOpen;
    details.addEventListener("toggle", () => {
      this.detailsOpenState.set(key, details.open);
    });
  }

  /** Drops cached <details> toggle state for a closed or deleted session. */
  private clearSessionDetailsState(sessionId: string): void {
    const prefix = `${sessionId}:`;
    for (const key of this.detailsOpenState.keys()) {
      if (key.startsWith(prefix)) this.detailsOpenState.delete(key);
    }
  }

  /**
   * Builds the input row under a running PTY. Line mode (default) suits
   * prompts like "Continue? [y/N]"; raw mode forwards every key so
   * full-screen programs and shell line editing work. The mode lives on the
   * controller so a structural card rebuild keeps the user's choice.
   */
  private buildPtyInputRow(sessionId: string, toolCallId: string): HTMLElement {
    const send = (data: string): void => {
      void rpc.shellInput({ sessionId, toolCallId, data });
    };
    const ptyInputId = `pty-in-${toolCallId}`;
    const rawId = `pty-raw-${toolCallId}`;
    const isRaw = (): boolean => this.ptyRawMode.has(toolCallId);
    const placeholderFor = (raw: boolean): string =>
      raw ? "Raw keys: every key goes to the terminal" : "Type a line and press Enter";

    const ptyInput = el("input", {
      id: ptyInputId,
      className:
        "form-control form-control-sm bg-dark text-light border-secondary font-monospace",
      attrs: { type: "text", placeholder: placeholderFor(isRaw()), autocomplete: "off" },
    });
    ptyInput.addEventListener("focus", () => {
      void rpc.shellInput({ sessionId, toolCallId, focus: true });
    });
    ptyInput.addEventListener("blur", () => {
      void rpc.shellInput({ sessionId, toolCallId, focus: false });
    });
    const sendLine = (): void => {
      const data = `${ptyInput.value}\n`;
      ptyInput.value = "";
      send(data);
    };
    ptyInput.addEventListener("keydown", (ev) => {
      if (ev.isComposing) return;
      if (isRaw()) {
        const bytes = ptyBytesForKey(ev);
        if (bytes === null) return;
        ev.preventDefault();
        ev.stopPropagation();
        send(bytes);
        return;
      }
      if (ev.key === "Enter") {
        ev.preventDefault();
        sendLine();
      }
    });
    ptyInput.addEventListener("paste", (ev) => {
      if (!isRaw()) return;
      const text = ev.clipboardData?.getData("text/plain") ?? "";
      ev.preventDefault();
      if (text) send(text);
    });

    const rawToggle = el("input", {
      id: rawId,
      className: "form-check-input",
      attrs: { type: "checkbox", role: "switch" },
    });
    rawToggle.checked = isRaw();
    rawToggle.addEventListener("change", () => {
      if (rawToggle.checked) this.ptyRawMode.add(toolCallId);
      else this.ptyRawMode.delete(toolCallId);
      ptyInput.value = "";
      ptyInput.placeholder = placeholderFor(rawToggle.checked);
      ptyInput.focus();
    });

    const enterBtn = el("button", {
      className: "btn btn-sm btn-outline-light",
      text: "Enter",
      attrs: { type: "button" },
    });
    bindImmediatePress(enterBtn, () => {
      if (isRaw()) send("\r");
      else sendLine();
    });
    const ctrlCBtn = el("button", {
      className: "btn btn-sm btn-outline-warning",
      text: "Ctrl+C",
      attrs: { type: "button" },
    });
    bindImmediatePress(ctrlCBtn, () => send("\x03"));
    const ctrlDBtn = el("button", {
      className: "btn btn-sm btn-outline-secondary",
      text: "Ctrl+D",
      attrs: { type: "button" },
    });
    bindImmediatePress(ctrlDBtn, () => send("\x04"));

    return el("div", { className: "d-flex gap-1 mt-2 align-items-center" }, [
      el("label", {
        className: "visually-hidden",
        text: "Interactive shell input",
        attrs: { for: ptyInputId },
      }),
      ptyInput,
      el("div", { className: "form-check form-switch mb-0 ms-1 text-nowrap small" }, [
        rawToggle,
        el("label", { className: "form-check-label", text: "Raw keys", attrs: { for: rawId } }),
      ]),
      enterBtn,
      ctrlCBtn,
      ctrlDBtn,
    ]);
  }

  private buildBannerCard(
    title: string,
    body: string,
    actionLabel: string,
    onAction: () => void,
  ): HTMLElement {
    return el(
      "div",
      {
        className:
          "alert alert-warning d-flex align-items-center justify-content-between gap-3",
      },
      [
        el("div", undefined, [
          el("div", { className: "fw-semibold", text: title }),
          el("div", { className: "small", text: body }),
        ]),
        btn(actionLabel, "btn btn-sm btn-warning", onAction),
      ],
    );
  }

  private copyCodeToClipboard(code: string): Promise<boolean> {
    return rpc.copyText(code).then(
      () => true,
      (err) => {
        this.showToast(`Copy failed: ${formatError(err)}`, true);
        return false;
      },
    );
  }

  /**
   * Reconciler fast path for rows whose outer shell and buttons must stay
   * mounted across streaming frames:
   * - Running shell tools: patch the PTY `<pre>` in place (preserves input focus).
   * - Running subagents: patch `.sag-subagent-live-status` in place (keeps Cancel Subagent clickable).
   * - Streaming assistant bubbles: patch `<details>` reasoning and markdown body in place
   *   (preserves `<details>` open state, message Copy, and already-completed code block Copy buttons).
   */
  private liveItemPatch(
    cur: SessionViewState,
    item: TranscriptItem,
  ): Pick<TranscriptEntry<HTMLElement>, "liveKey" | "patch"> {
    if (item.kind === "tool" && isLiveShell(item.tool)) {
      const t = item.tool;
      return {
        liveKey: String(t.outputRev),
        patch: (node) => {
          const screen = node.querySelector<HTMLElement>(".sag-pty-live");
          if (screen) renderAnsiInto(screen, t.output || PTY_WAITING_TEXT);
        },
      };
    }
    if (item.kind === "tool" && isLiveSubagent(item.tool)) {
      const t = item.tool;
      return {
        liveKey: t.liveStatus,
        patch: (node) => {
          const statusEl = node.querySelector<HTMLElement>(".sag-subagent-live-status");
          if (statusEl) {
            setTextIfChanged(statusEl, t.liveStatus);
            statusEl.hidden = !t.liveStatus;
          }
        },
      };
    }
    if (item.kind === "assistant" && isLiveAssistant(cur, item)) {
      const showThinking = effectiveShowThinking(cur);
      const lastItem = cur.items[cur.items.length - 1];
      const isActivelyThinking = Boolean(
        cur.activeTurnId && cur.stepThinking && lastItem?.id === item.id,
      );
      return {
        liveKey: `${isActivelyThinking ? 1 : 0}:${item.reasoning.length}:${item.text.length}`,
        patch: (node) => {
          const details = node.querySelector<HTMLDetailsElement>(".sag-thinking-box");
          if (details) {
            const visible = showThinking && Boolean(item.reasoning);
            details.hidden = !visible;
            if (visible) {
              const glyph = details.querySelector<HTMLElement>(".sag-live-braille");
              if (glyph) glyph.hidden = !isActivelyThinking;
              const label = details.querySelector<HTMLElement>(".sag-thinking-label");
              if (label) {
                setTextIfChanged(label, isActivelyThinking ? "Thinking" : "Thought process");
              }
              const pre = details.querySelector<HTMLElement>(".sag-thinking-pre");
              if (pre) setTextIfChanged(pre, item.reasoning);
            }
          }
          const footer = node.querySelector<HTMLElement>(".sag-msg-footer");
          if (footer) {
            footer.hidden = true;
          }
          const mdBody = node.querySelector<HTMLElement>(".sag-msg-md-body");
          if (mdBody) {
            mdBody.hidden = !item.text;
            if (item.text) {
              patchMarkdownInto(mdBody, item.text, (code) => this.copyCodeToClipboard(code));
            }
          }
        },
      };
    }
    return {};
  }

  private itemSignature(cur: SessionViewState, item: TranscriptItem): string {
    switch (item.kind) {
      case "user":
        return `u:${item.origin ?? ""}:${item.text.length}:${item.imageCount}`;
      case "assistant": {
        const showThinking = effectiveShowThinking(cur);
        if (isLiveAssistant(cur, item)) {
          return `a:live:${showThinking ? 1 : 0}`;
        }
        const lastItem = cur.items[cur.items.length - 1];
        const isActivelyThinking = Boolean(
          cur.activeTurnId && cur.stepThinking && lastItem?.id === item.id,
        );
        return `a:${showThinking ? 1 : 0}:${isActivelyThinking ? 1 : 0}:${item.reasoning.length}:${item.text.length}`;
      }
      case "tool": {
        const t = item.tool;
        // Running shell and subagent cards patch their live output/status in
        // place (see liveItemPatch); rebuilding per frame drops focus/clicks.
        const outputKey =
          isLiveShell(t) || isLiveSubagent(t) ? "live" : String(t.outputRev);
        const liveStatusKey = isLiveSubagent(t) ? "live" : t.liveStatus;
        const cancellingSub =
          isLiveSubagent(t) && cur.cancellingSubagentIds.has(t.id) ? 1 : 0;
        const curHostId = cur.handle.hostId ?? cur.handle.status.hostId ?? "";
        const runAsKey =
          t.state === "error"
            ? `${this.resolveWorkspaceRunAsUser(cur.handle.root, curHostId, cur)}:${this.isHostWindows(curHostId) ? 1 : 0}`
            : "";
        return `t:${t.state}:${t.badge}:${t.summary}:${liveStatusKey}:${outputKey}:${cancellingSub}:${t.resultText.length}:${t.diff.length}:${t.exitCode ?? ""}:${runAsKey}`;
      }
      case "plan": {
        const st = planCardState(item.id, cur.items);
        const draftCount = this.getPlanDrafts(cur.handle.sessionId, item.plan.path).length;
        const busy = this.isSessionPlanBusy(cur) ? 1 : 0;
        const execKey =
          st === "pending"
            ? (() => {
                const ex = this.resolvePlanExecForSession(cur);
                return `${ex.providerId}/${ex.model}:${ex.isAgentModeOverride ? 1 : 0}:${ex.toolsEnabled ? 1 : 0}`;
              })()
            : "";
        return `p:${st}:${busy}:${draftCount}:${execKey}:${item.plan.path}:${item.plan.title.length}:${(item.plan.summary ?? "").length}`;
      }
      case "plan_proceed":
      case "plan_feedback":
        return `${item.kind}:${item.plan.path}:${item.plan.title.length}:${item.plan.comments ?? 0}`;
      case "info":
      case "error":
      case "diff":
        return `${item.kind}:${item.text.length}`;
    }
  }

  private buildTranscriptItemNode(
    cur: SessionViewState,
    item: TranscriptItem,
  ): HTMLElement {
    const sessionId = cur.handle.sessionId;
    switch (item.kind) {
      case "user": {
        const rightMeta: HTMLElement[] = [];
        if (item.imageCount > 0) {
          rightMeta.push(
            el("span", {
              className: "badge text-bg-info",
              text: `${item.imageCount} ${item.imageCount === 1 ? "attachment" : "attachments"}`,
            }),
          );
        }
        const actionsBtn = el("button", {
          className: "btn btn-sm btn-link sag-user-prompt-menu-btn",
          text: "⋯",
          attrs: {
            type: "button",
            title: "Prompt actions (Copy, Fork, Rewind)",
            "aria-label": "Prompt actions",
            "aria-haspopup": "menu",
          },
        });
        actionsBtn.addEventListener("click", (ev) => {
          ev.stopPropagation();
          const turns = deriveSessionTurns(cur);
          const match =
            turns.find((t) => t.userDomItemId === item.id) ??
            (item.turn ? turns.find((t) => t.turn === item.turn) : undefined);
          if (match) {
            this.openPromptActionsMenu(actionsBtn, cur, match, turns.length);
          }
        });
        rightMeta.push(actionsBtn);

        const isTeamLeadOrigin = item.origin === "team_lead";
        const isGoogleChatOrigin = item.origin === "google_chat";
        const originBadgeClass = isTeamLeadOrigin
          ? "badge sag-badge-team-lead"
          : isGoogleChatOrigin
            ? "badge text-bg-success"
            : "badge text-bg-secondary";
        const originBadgeText = isTeamLeadOrigin
          ? "Team Lead"
          : isGoogleChatOrigin
            ? "You · Google Chat"
            : "You";
        const header = el(
          "div",
          { className: "d-flex align-items-center justify-content-between mb-1" },
          [
            el("span", {
              className: originBadgeClass,
              text: originBadgeText,
            }),
            el("div", { className: "d-flex align-items-center gap-2" }, rightMeta),
          ],
        );
        return el("article", { className: "sag-msg-user", attrs: { "data-item-id": item.id } }, [
          header,
          el("div", { text: item.text }),
        ]);
      }

      case "assistant": {
        const children: HTMLElement[] = [];
        const showThinking = effectiveShowThinking(cur);
        const lastItem = cur.items[cur.items.length - 1];
        const isActivelyThinking = Boolean(
          cur.activeTurnId && cur.stepThinking && lastItem?.id === item.id,
        );
        const live = isLiveAssistant(cur, item);
        if (showThinking && (live || item.reasoning)) {
          const nowMs = Date.now();
          const greyscale =
            document.documentElement.getAttribute("data-sag-theme") === "greyscale";
          const glyph = el("span", {
            className: "sag-braille-glyph sag-live-braille me-1",
            text: brailleSpinnerFrame(nowMs),
            attrs: { "aria-hidden": "true" },
          });
          glyph.style.color = spinnerColorHex(nowMs, greyscale);
          glyph.hidden = !isActivelyThinking;
          const labelSpan = el("span", {
            className: "sag-thinking-label",
            text: isActivelyThinking ? "Thinking" : "Thought process",
          });
          const summaryContent: HTMLElement[] = live
            ? [glyph, labelSpan]
            : isActivelyThinking
              ? [glyph, labelSpan]
              : [labelSpan];
          const details = el("details", { className: "sag-thinking-box" }, [
            el("summary", { className: "fw-medium text-info" }, summaryContent),
            el("pre", { className: "sag-thinking-pre font-monospace", text: item.reasoning }),
          ]);
          details.hidden = !item.reasoning;
          this.bindDetailsOpenState(details, `${sessionId}:thinking:${item.id}`, true);
          children.push(details);
        }
        if (live || item.text) {
          const mdBody = el("div", { className: "sag-msg-md-body" });
          if (item.text) {
            patchMarkdownInto(mdBody, item.text, (code) => this.copyCodeToClipboard(code));
          }
          mdBody.hidden = !item.text;
          children.push(mdBody);
          if (!live && item.text) {
            const staticText = item.text;
            const copyBtn = createCopyButton({
              className: "btn btn-sm btn-link sag-copy-btn sag-msg-copy",
              ariaLabel: "Copy full response",
              title: "Copy entire response as Markdown",
              label: "Copy all",
              copiedLabel: "Copied",
              onCopy: () => this.copyCodeToClipboard(staticText),
            });
            const footer = el("div", { className: "sag-msg-footer" }, [copyBtn]);
            children.push(footer);
          }
        }
        return el(
          "article",
          { className: "sag-msg-assistant", attrs: { "data-item-id": item.id } },
          children,
        );
      }

      case "tool": {
        const t = item.tool;
        const nowMs = Date.now();
        const greyscale =
          document.documentElement.getAttribute("data-sag-theme") === "greyscale";
        const stateLabel =
          t.state === "running"
            ? "Running"
            : t.state === "error"
              ? `Failed${t.exitCode !== undefined ? ` (exit ${t.exitCode})` : ""}`
              : `Done${t.exitCode !== undefined ? ` (exit ${t.exitCode})` : ""}`;
        const badgeClass =
          t.state === "running"
            ? "badge text-bg-warning"
            : t.state === "error"
              ? "badge text-bg-danger"
              : "badge text-bg-success";

        const leadingGlyph =
          t.state === "running"
            ? (() => {
                const g = el("span", {
                  className: "sag-braille-glyph sag-live-braille",
                  text: brailleSpinnerFrame(nowMs),
                  attrs: { "aria-hidden": "true" },
                });
                g.style.color = spinnerColorHex(nowMs, greyscale);
                return g;
              })()
            : t.state === "error"
              ? el("span", {
                  className: "text-danger fw-bold",
                  text: "✗",
                  attrs: { "aria-hidden": "true" },
                })
              : el("span", {
                  className: "text-success fw-bold",
                  text: "✓",
                  attrs: { "aria-hidden": "true" },
                });

        const headerLeft: HTMLElement[] = [
          leadingGlyph,
          el("span", { className: "fw-semibold text-light", text: t.displayName }),
        ];
        const toolHostId = cur?.handle.hostId ?? cur?.handle.status.hostId ?? "";
        if (toolHostId) {
          headerLeft.push(
            el("span", {
              className: "sag-host-tool-badge font-monospace",
              text: `ssh:${toolHostId}`,
              title: `Executed on remote host ${toolHostId}`,
            }),
          );
        }
        if (t.mcpServer) {
          headerLeft.push(
            el("span", {
              className: "sag-mcp-badge font-monospace",
              text: `(${t.mcpServer})`,
            }),
          );
        }
        if (t.badge) {
          headerLeft.push(
            el("span", {
              className: "text-secondary small font-monospace",
              text: `(${t.badge})`,
            }),
          );
        }
        if (t.summary) {
          headerLeft.push(
            el("code", {
              className: "sag-tool-summary text-truncate",
              title: t.summary,
              text: t.summary,
            }),
          );
        }

        const headerRight: HTMLElement[] = [
          el("span", { className: badgeClass, text: stateLabel }),
        ];
        const curRoot = cur.handle.root;
        const curHostId = cur.handle.hostId ?? cur.handle.status.hostId ?? "";
        const curRunAsUser = this.resolveWorkspaceRunAsUser(curRoot, curHostId, cur);
        if (
          t.state === "error" &&
          curRoot &&
          !curRunAsUser &&
          !this.isHostWindows(curHostId)
        ) {
          const perm =
            extractPermissionDeniedInfo(t.resultText) ?? extractPermissionDeniedInfo(t.output);
          if (perm) {
            headerRight.unshift(
              btn(
                "Run as user (sudo -u)…",
                "btn btn-sm btn-warning py-0 flex-shrink-0",
                (ev) => {
                  ev.stopPropagation();
                  this.openRunAsModal({
                    root: curRoot,
                    hostId: curHostId,
                    ...(perm.suggestedUser ? { suggestedUser: perm.suggestedUser } : {}),
                    reopenOnSuccess: true,
                  });
                },
              ),
            );
          }
        }
        const isFileEditTool =
          t.toolName === "write_file" || t.toolName === "edit" || t.toolName === "replace";
        if (t.state === "done" && isFileEditTool && sessionId === this.activeSessionId) {
          const pathMatch = t.diff ? /^\+\+\+ b\/(.+)$/m.exec(t.diff) : null;
          const pathHint = pathMatch?.[1]?.trim();
          headerRight.unshift(
            btn(
              "Review",
              "btn btn-sm btn-outline-secondary py-0 px-2 sag-tool-review-btn",
              (ev) => {
                ev.stopPropagation();
                this.openChangesReview({
                  callId: t.id,
                  ...(pathHint ? { path: pathHint } : {}),
                });
              },
              { title: "Review this edit in the Changes panel" },
            ),
          );
        }
        if (t.state === "running" && t.isSubagent) {
          const isCancelling = cur.cancellingSubagentIds.has(t.id);
          const cancelSubBtn = el("button", {
            className: "btn btn-sm btn-outline-danger py-0",
            text: isCancelling ? "Cancelling…" : "Cancel Subagent",
            attrs: { type: "button" },
          });
          cancelSubBtn.disabled = isCancelling;
          bindImmediatePress(cancelSubBtn, () => {
            if (cancelSubBtn.disabled || cur.cancellingSubagentIds.has(t.id)) return;
            cur.cancellingSubagentIds.add(t.id);
            cancelSubBtn.disabled = true;
            setTextIfChanged(cancelSubBtn, "Cancelling…");
            void rpc.subagentCancel(sessionId, t.id).catch((err) => {
              cur.cancellingSubagentIds.delete(t.id);
              cancelSubBtn.disabled = false;
              setTextIfChanged(cancelSubBtn, "Cancel Subagent");
              this.showToast(`Cancel subagent failed: ${formatError(err)}`, true);
            });
          });
          headerRight.push(cancelSubBtn);
        }

        const header = el(
          "div",
          { className: "d-flex align-items-center justify-content-between gap-2" },
          [
            el("div", { className: "d-flex align-items-center gap-2 min-w-0 flex-wrap" }, headerLeft),
            el("div", { className: "d-flex align-items-center gap-2 flex-shrink-0" }, headerRight),
          ],
        );

        const cardChildren: HTMLElement[] = [header];

        if (isLiveSubagent(t)) {
          const statusEl = el("div", {
            className: "sag-subagent-live-status small text-secondary font-monospace mt-1 text-truncate",
            text: t.liveStatus,
          });
          statusEl.hidden = !t.liveStatus;
          cardChildren.push(statusEl);
        }

        const diffText =
          t.diff || (looksLikeUnifiedDiff(t.resultText) ? t.resultText : "");
        if (diffText) {
          cardChildren.push(renderUnifiedDiff(diffText));
        }

        if (t.isShell && (t.output || t.state === "running")) {
          const ptyScreen = el("pre", {
            className: `sag-pty-screen font-monospace mt-2 mb-0${t.state === "running" ? " sag-pty-live" : ""}`,
          });
          renderAnsiInto(ptyScreen, t.output || PTY_WAITING_TEXT);
          cardChildren.push(ptyScreen);

          if (t.state === "running") {
            cardChildren.push(this.buildPtyInputRow(sessionId, t.id));
          }
        } else {
          const remainingResult = diffText === t.resultText ? "" : t.resultText;
          const outText = [t.output, remainingResult].filter(Boolean).join("\n");
          if (outText) {
            const lineCount = outText.split("\n").length;
            const outPre = el("pre", {
              className: "sag-pty-screen font-monospace mt-1 mb-0",
            });
            renderAnsiInto(outPre, outText);
            const details = el("details", { className: "mt-2" }, [
              el("summary", {
                className: "small text-secondary",
                text: `Output (${lineCount} ${lineCount === 1 ? "line" : "lines"})`,
              }),
              outPre,
            ]);
            this.bindDetailsOpenState(details, `${sessionId}:tool:${item.id}`, false);
            cardChildren.push(details);
          }
        }

        if (t.images && t.images.length > 0) {
          cardChildren.push(this.buildToolImagesStrip(t.images));
        }

        return el(
          "section",
          {
            className: `sag-tool-card sag-tool-${t.state}`,
            attrs: { "data-item-id": item.id },
          },
          cardChildren,
        );
      }

      case "plan":
        return this.buildPlanCardNode(cur, item);

      case "plan_proceed":
      case "plan_feedback":
        return this.buildPlanChipNode(cur, item);

      case "diff":
        return renderUnifiedDiff(item.text);

      case "info":
        return el("div", {
          className: "alert alert-secondary py-2 px-3 small font-monospace pre-wrap",
          text: item.text,
        });

      case "error": {
        const perm = extractPermissionDeniedInfo(item.text);
        const curHostId = cur.handle.hostId ?? "";
        if (perm && cur.handle.root && !this.isHostWindows(curHostId)) {
          return el(
            "div",
            {
              className:
                "alert alert-danger py-2 px-3 small font-monospace d-flex flex-wrap align-items-center justify-content-between gap-2",
            },
            [
              el("span", { className: "pre-wrap", text: item.text }),
              btn("Run as user (sudo -u)…", "btn btn-sm btn-warning py-0 flex-shrink-0", () => {
                this.openRunAsModal({
                  root: cur.handle.root,
                  hostId: curHostId,
                  ...(perm.suggestedUser ? { suggestedUser: perm.suggestedUser } : {}),
                  reopenOnSuccess: true,
                });
              }),
            ],
          );
        }
        return el("div", {
          className: "alert alert-danger py-2 px-3 small font-monospace",
          text: item.text,
        });
      }
    }
  }

  private buildToolImagesStrip(images: import("./types.ts").ToolImagePreview[]): HTMLElement {
    const cards = images.map((img) => {
      const mime = img.mimeType || "image/png";
      const labelMime = mime.replace(/^image\//i, "").toUpperCase();
      const sizeStr =
        img.bytes >= 1024 * 1024
          ? `${(img.bytes / (1024 * 1024)).toFixed(1)} MiB`
          : img.bytes >= 1024
            ? `${(img.bytes / 1024).toFixed(1)} KiB`
            : `${img.bytes} B`;
      const dims = img.width && img.height ? `${img.width}×${img.height}` : "";
      const metaParts = [labelMime, dims, sizeStr].filter(Boolean);
      const metaText = img.path ? `${metaParts.join(" · ")} · ${img.path}` : metaParts.join(" · ");
      const children: HTMLElement[] = [];

      const onOpen = (): void => {
        if (img.path) {
          this.openWorkspaceFile(img.path, true);
          return;
        }
        if (img.data) {
          this.openImageLightbox(`data:${mime};base64,${img.data}`, metaText);
        }
      };

      if (img.data) {
        const src = `data:${mime};base64,${img.data}`;
        const thumbImg = el("img", {
          className: "sag-tool-image-thumb",
          attrs: { src, alt: img.path || `Tool image (${labelMime})` },
        });
        const thumbBtn = el(
          "button",
          {
            className: "sag-tool-image-thumb-btn",
            attrs: { type: "button", title: img.path ? `Open ${img.path}` : "Preview image" },
          },
          [thumbImg],
        );
        thumbBtn.addEventListener("click", onOpen);
        children.push(thumbBtn);
      }

      const metaEl = el("div", { className: "sag-tool-image-meta text-truncate", text: metaText });
      if (img.path && !img.data) {
        const openBtn = btn(metaText, "btn btn-sm btn-link p-0 text-start sag-tool-image-meta", onOpen, {
          title: `Open ${img.path}`,
        });
        children.push(openBtn);
      } else {
        children.push(metaEl);
      }
      return el("div", { className: "sag-tool-image-card" }, children);
    });
    return el("div", { className: "sag-tool-images" }, cards);
  }

  private openImageLightbox(src: string, caption: string): void {
    const dlg = document.createElement("dialog");
    dlg.className = "sag-image-lightbox";
    const closeBtn = btn("Close", "btn btn-sm btn-outline-secondary", () => dlg.close());
    const header = el("div", { className: "d-flex align-items-center justify-content-between gap-3 mb-2" }, [
      el("span", { className: "sag-tool-image-meta text-truncate", text: caption }),
      closeBtn,
    ]);
    const fullImg = el("img", {
      className: "sag-image-lightbox-img",
      attrs: { src, alt: caption },
    });
    dlg.append(header, fullImg);
    dlg.addEventListener("click", (ev) => {
      if (ev.target === dlg) dlg.close();
    });
    dlg.addEventListener("close", () => dlg.remove());
    document.body.appendChild(dlg);
    dlg.showModal();
  }

  private buildInteractionCard(
    sessionId: string,
    p: InteractionPayload,
  ): HTMLElement {
    const targetSessionId = p.sessionId || sessionId;
    const cur = this.sessions.get(sessionId);
    const leasedAskReadOnly = Boolean(cur?.handle.status.leasedBy?.teamTurnActive && p.kind === "ask");
    return buildInteractionCardDom(
      p,
      {
        onConfirm: (decision) => {
          void rpc
            .respondInteraction({
              sessionId: targetSessionId,
              interactionId: p.interactionId,
              decision,
            })
            .catch((e) => this.showToast(formatError(e), true));
        },
        onAsk: (answer) => {
          void rpc
            .respondInteraction({
              sessionId: targetSessionId,
              interactionId: p.interactionId,
              answer,
            })
            .catch((e) => this.showToast(formatError(e), true));
        },
      },
      Date.now(),
      {
        leasedAskReadOnly,
        ...(targetSessionId !== sessionId
          ? {
              onViewMember: () => {
                const team = cur?.handle.status.team;
                const pc = team?.pendingConfirms?.find((x) => x.memberSessionId === targetSessionId);
                const mem = team?.members?.find((x) => x.sessionId === targetSessionId);
                void this.navigateToSessionById(
                  targetSessionId,
                  pc?.root ?? mem?.root ?? "",
                  pc?.hostId ?? mem?.hostId ?? "",
                );
              },
            }
          : {}),
      },
    );
  }

  /**
   * Relabels Stop through its cancel progression: Stop → Stopping… (disabled
   * while the daemon drains the cancel) → Force Stop once FORCE_STOP_DELAY_MS
   * passes, which abandons the turn client-side like the TUI's second Esc.
   */
  private renderCancelButton(cur: SessionViewState | undefined): void {
    const disp = resolveCancelButtonDisplay({
      cancelRequestedAtMs: cur?.cancelRequestedAtMs ?? 0,
      nowMs: Date.now(),
      forceStopDelayMs: FORCE_STOP_DELAY_MS,
      mode: cur?.handle.status.mode ?? "",
      hasActiveTurn: Boolean(cur?.activeTurnId),
      ...(cur?.handle.status.team?.pauseState
        ? { pauseState: cur.handle.status.team.pauseState }
        : {}),
    });
    const nextLabel = disp.label;
    setTextIfChanged(this.cancelBtn, nextLabel);
    this.cancelBtn.classList.toggle("btn-outline-warning", disp.useWarningStyle);
    this.cancelBtn.classList.toggle("btn-outline-danger", !disp.useWarningStyle);
    if (this.cancelBtn.disabled !== disp.disabled) {
      this.cancelBtn.disabled = disp.disabled;
    }
    if (this.cancelBtn.title !== disp.title) {
      this.cancelBtn.title = disp.title;
    }
  }

  /** Shows prompts queued behind the active turn, with Edit and Cancel. */
  private renderQueuedPill(cur: SessionViewState | undefined): void {
    const queuedSig = computeQueuedSignature(cur?.handle.sessionId ?? "", cur?.queued ?? []);
    if (queuedSig === this.lastQueuedSig) {
      return;
    }
    this.lastQueuedSig = queuedSig;
    clearNode(this.queuedEl);
    if (!cur || cur.queued.length === 0) {
      this.queuedEl.hidden = true;
      return;
    }
    this.queuedEl.hidden = false;
    this.queuedEl.append(
      el("span", {
        className: "badge text-bg-secondary",
        text: `Queued (${cur.queued.length})`,
      }),
      el("span", {
        className: "small text-secondary text-truncate flex-grow-1",
        text: queuedPreview(cur.queued),
      }),
      btn(
        "Edit",
        "btn btn-sm btn-link text-decoration-none p-0",
        () => {
          const active = this.getActiveSession();
          if (active) this.editQueued(active);
        },
        { title: "Move queued prompts back into the composer (Up)" },
      ),
      btn(
        "Cancel",
        "btn btn-sm btn-link text-danger text-decoration-none p-0",
        () => {
          const active = this.getActiveSession();
          if (!active) return;
          active.queued = [];
          this.scheduleComposerDraftSync(active.handle.sessionId);
          this.renderComposerControls();
        },
        { title: "Discard queued prompts" },
      ),
    );
  }

  /** /undo is destructive, so the chip names the exact file and turn first. */
  private async confirmUndo(target?: { path: string; turn?: number }): Promise<void> {
    const filePath = target?.path?.trim() ?? "";
    const baseName = filePath ? (filePath.split("/").pop() || filePath) : "";
    const turnNote = target?.turn && target.turn > 0 ? ` from Turn #${target.turn}` : "";
    const ok = await confirmAction({
      title: baseName ? `Undo last edit to ${baseName}?` : "Undo last file change?",
      body: filePath
        ? `Reverts the most recent edit to ${filePath}${turnNote}. Chat messages are not changed.`
        : "Reverts the most recent file edit made in this session. Chat messages are not changed.",
      confirmLabel: "Undo File Edit",
      danger: true,
    });
    if (ok) await this.invokeSlashOp("undo");
  }

  private renderComposerControls(): void {
    const cur = this.getActiveSession();
    const isPausing = cur?.handle.status.team?.pauseState === "pausing";
    const busy = Boolean(cur?.activeTurnId || isPausing);
    const isBtw = this.hasBtwComposerIntent();
    const isLeased = Boolean(cur?.handle.status.leasedBy);
    const isLeasedBusy = Boolean(cur?.handle.status.leasedBy?.leadBusy);
    const isTeamTurnActive = Boolean(cur?.handle.status.leasedBy?.teamTurnActive);
    const isProjectLocked = Boolean(cur?.handle.status.projectLockedBy);
    const { lockInput, canStop } = resolveLeasedComposerState({
      leadBusy: isLeasedBusy,
      teamTurnActive: isTeamTurnActive,
      hasRunningWork: Boolean(cur && (cur.activeTurnId || cur.pendingOpLabel || isPausing)),
      isBtw,
    });
    this.composerInput.placeholder = this.composerPlaceholderFor(cur);
    if (this.composerInput.readOnly !== lockInput) {
      this.composerInput.readOnly = lockInput;
    }
    this.cancelBtn.hidden = !canStop;
    const nextSendDisabled = !cur || lockInput;
    if (this.sendBtn.disabled !== nextSendDisabled) {
      this.sendBtn.disabled = nextSendDisabled;
    }
    const nextSendLabel = !isBtw && (busy || cur?.pendingOpLabel) ? "Queue" : "Send";
    setTextIfChanged(this.sendBtn, nextSendLabel);
    const nextSendTitle = lockInput
      ? "Team Lead is actively working (wait for pause/finish, use Ask /btw, or Detach from Team)"
      : isBtw
        ? "Ask a side question without interrupting the conversation (Enter)"
        : busy
          ? "Queue this prompt; it runs when the current turn finishes"
          : "Send (Enter)";
    if (this.sendBtn.title !== nextSendTitle) {
      this.sendBtn.title = nextSendTitle;
    }
    this.renderCancelButton(cur);
    this.renderQueuedPill(cur);

    const effectivePending = cur
      ? mergeEffectivePendingInteractions(
          cur.handle.sessionId,
          cur.pendingInteractions,
          cur.handle.status.team?.pendingConfirms,
        )
      : [];

    const pendingChanges = cur
      ? Boolean(cur.handle.status.hasPendingChanges ?? hasFileEdits(cur.items))
      : false;
    const latestUndo = cur?.handle.status.latestUndo;
    const latestTurnNum =
      this.cachedNavTurns.length > 0
        ? this.cachedNavTurns[this.cachedNavTurns.length - 1]!.turn
        : 0;
    const showQuickUndo = Boolean(
      pendingChanges &&
        !isLeasedBusy &&
        !isProjectLocked &&
        latestUndo?.path &&
        latestUndo.turn &&
        latestUndo.turn > 0 &&
        latestTurnNum > 0 &&
        latestUndo.turn === latestTurnNum,
    );
    const postureHostId = cur ? (cur.handle.hostId ?? cur.handle.status.hostId ?? "") : "";
    const memFiles = cur
      ? (cur.handle.status.loadedMemoryFiles ?? cur.handle.loadedMemoryFiles ?? [])
      : [];
    const skillCount = cur?.handle.status.skillCount ?? 0;
    const skillsDisabled = Boolean(cur?.handle.status.skillsDisabled);
    const postureSig = cur
      ? JSON.stringify([
          cur.handle.sessionId,
          busy ? 1 : 0,
          pendingChanges ? 1 : 0,
          showQuickUndo ? 1 : 0,
          latestUndo?.path ?? "",
          latestUndo?.turn ?? 0,
          latestTurnNum,
          postureHostId,
          cur.handle.status.hostState ?? "",
          cur.handle.status.brainRemote ? 1 : 0,
          cur.handle.status.readOnly ? 1 : 0,
          cur.handle.status.warmingUp ? 1 : 0,
          cur.handle.status.goalStatus ?? "",
          cur.handle.status.goalReason ?? "",
          cur.handle.status.grillStatus ?? "",
          cur.handle.status.runningBgProcs ?? 0,
          memFiles,
          skillCount,
          skillsDisabled ? 1 : 0,
          cur.handle.root,
          this.userHome,
          effectivePending.length,
          isLeasedBusy ? 1 : 0,
          isProjectLocked ? 1 : 0,
        ])
      : "none";
    if (postureSig !== this.lastPostureSig) {
      this.lastPostureSig = postureSig;
      clearNode(this.postureStripEl);
      if (!cur) {
        this.postureStripEl.hidden = true;
      } else {
        const postureBadges: HTMLElement[] = [];
        // Prefer the daemon's snapshot-store answer so /undo hides the badges;
        // fall back to scanning the transcript for older daemons.
        if (!busy && pendingChanges) {
          postureBadges.push(
            btn(
              "Review changes",
              "btn btn-sm sag-posture-badge sag-chip-btn",
              () => {
                this.openChangesReview();
              },
              { title: "Review agent file changes in the Changes panel (Cmd/Ctrl+Shift+G)" },
            ),
          );
          if (showQuickUndo && latestUndo) {
            const baseName = latestUndo.path.split("/").pop() || latestUndo.path;
            const chipLabel =
              baseName.length > 0 && baseName.length <= 20 ? `Undo ${baseName}` : "Undo file";
            postureBadges.push(
              btn(
                chipLabel,
                "btn btn-sm sag-posture-badge sag-chip-btn text-warning",
                () => {
                  void this.confirmUndo(latestUndo);
                },
                {
                  title: `Revert last file edit to ${latestUndo.path} (Turn #${latestUndo.turn}) via /undo`,
                },
              ),
            );
          }
        }
        const hostBadge = formatHostStateBadge(
          postureHostId,
          cur.handle.status.hostState,
          Boolean(cur.handle.status.brainRemote),
        );
        if (hostBadge) {
          postureBadges.push(
            el(
              "span",
              {
                className: `sag-posture-badge d-inline-flex align-items-center gap-1 font-monospace ${hostBadge.toneClass}`,
                title: `Remote SSH connection (${hostBadge.stateWord})`,
              },
              [
                el("span", { className: hostBadge.dotClass, attrs: { "aria-hidden": "true" } }),
                el("span", { text: hostBadge.label }),
              ],
            ),
          );
        }
        if (cur.handle.status.readOnly) {
          postureBadges.push(
            el("span", {
              className: "sag-posture-badge text-warning",
              text: "Read-only",
              title: "Session is in read-only mode",
            }),
          );
        }
        if (cur.handle.status.warmingUp) {
          postureBadges.push(
            el("span", {
              className: "sag-posture-badge text-info",
              text: "Starting MCP…",
              title: "Connecting MCP servers and running SessionStart hooks in the background",
            }),
          );
        }
        if (cur.handle.status.goalStatus) {
          const goalText = cur.handle.status.goalStatus;
          const goalReason = cur.handle.status.goalReason;
          postureBadges.push(
            btn(
              goalText,
              "btn btn-sm sag-posture-badge sag-chip-btn text-info",
              () => {
                const active = this.getActiveSession();
                if (active) void this.openGoalBadgeActions(active, goalText);
              },
              { title: goalBadgeTooltip(goalReason) },
            ),
          );
        }
        if (cur.handle.status.grillStatus) {
          const grillText = cur.handle.status.grillStatus;
          postureBadges.push(
            btn(
              grillText,
              "btn btn-sm sag-posture-badge sag-chip-btn text-info",
              () => {
                const active = this.getActiveSession();
                if (active) void this.openGrillBadgeActions(active, grillText);
              },
              { title: "Manage active grill session (/grill)" },
            ),
          );
        }
        const bgCount = cur.handle.status.runningBgProcs ?? 0;
        if (bgCount > 0) {
          postureBadges.push(
            btn(
              `BG (${bgCount})`,
              "sag-posture-badge sag-bg-pill text-info",
              () => this.callbacks.openDialog("bgproc"),
              {
                title: "Background processes running. Click to view logs or stop them (Ctrl+B)",
                "aria-label": `${bgCount} background processes running`,
              },
            ),
          );
        }
        // The status snapshot carries the live list (refreshed after /memory
        // reload); the handle's copy is only the value at open time.
        const ctxSummary = formatLoadedContextSummary(
          memFiles,
          skillCount,
          skillsDisabled,
          cur.handle.root,
          this.userHome,
          postureHostId,
          this.globalDirDisplay,
        );
        if (ctxSummary.text) {
          const badgeEl = el("span", {
            className: "sag-posture-badge",
            text: ctxSummary.text,
          });
          if (ctxSummary.files.length > 0) {
            const tipChildren: HTMLElement[] = [
              el("div", {
                className: "sag-context-tooltip-heading",
                text: "Loaded context files",
              }),
              ...ctxSummary.files.map((f) =>
                el("div", { className: "sag-context-tooltip-row" }, [
                  el("span", {
                    className:
                      f.kind === "MEMORY"
                        ? "sag-context-kind sag-context-kind-memory"
                        : "sag-context-kind",
                    text: f.kind,
                  }),
                  el("span", {
                    className: "font-monospace text-truncate text-light",
                    text: f.shortPath,
                  }),
                ]),
              ),
            ];
            postureBadges.push(
              el("span", { className: "sag-context-badge-wrap" }, [
                badgeEl,
                el("div", { className: "sag-context-tooltip" }, tipChildren),
              ]),
            );
          } else {
            postureBadges.push(badgeEl);
          }
        }
        if (effectivePending.length > 0) {
          const count = effectivePending.length;
          postureBadges.unshift(
            btn(
              count > 1 ? `Approval waiting (${count}): Show` : "Approval waiting: Show",
              "sag-posture-badge sag-chip-btn sag-posture-btn-approval",
              () => {
                this.scrollTranscriptToBottom();
              },
              { title: "Scroll to the pending approval prompt" },
            ),
          );
        }
        if (postureBadges.length === 0) {
          this.postureStripEl.hidden = true;
        } else {
          this.postureStripEl.hidden = false;
          this.postureStripEl.append(...postureBadges);
        }
      }
    }

    const attachmentsSig = computeAttachmentsSignature(this.attachedImages);
    if (attachmentsSig !== this.lastAttachmentsSig) {
      this.lastAttachmentsSig = attachmentsSig;
      clearNode(this.attachmentsEl);
      if (this.attachedImages.length === 0) {
        this.attachmentsEl.hidden = true;
      } else {
        this.attachmentsEl.hidden = false;
        this.attachedImages.forEach((img, idx) => {
          const info = attachmentChipInfo(img, idx);
          const previewNodes: HTMLElement[] = info.isImage
            ? [
                el("img", {
                  className: "sag-attach-thumb",
                  attrs: {
                    src: `data:${img.mimeType ?? "image/png"};base64,${img.data ?? ""}`,
                    alt: info.label,
                    width: "40",
                    height: "40",
                  },
                }),
              ]
            : [
                el("span", {
                  className: "sag-attach-type-badge",
                  text: info.badge,
                }),
              ];
          const chip = el(
            "div",
            {
              className: "sag-attach-chip",
              title: info.label,
            },
            [
              ...previewNodes,
              el("span", {
                className: "sag-attach-chip-name small text-truncate",
                text: info.label,
              }),
              btn(
                "×",
                "btn btn-sm btn-link text-danger text-decoration-none p-0",
                () => {
                  this.attachedImages.splice(idx, 1);
                  this.syncActiveAttachedImages();
                  this.renderComposerControls();
                },
                { "aria-label": `Remove attachment ${info.label}` },
              ),
            ],
          );
          this.attachmentsEl.appendChild(chip);
        });
      }
    }

    if (!cur) {
      if (this.composerBoxEl.dataset["mode"] !== "agent") {
        this.composerBoxEl.dataset["mode"] = "agent";
      }
      if (this.sendBtn.dataset["mode"] !== "agent") {
        this.sendBtn.dataset["mode"] = "agent";
      }
      this.teamBarEl.hidden = true;
      this.lastTeamBarSig = null;
      this.closePopover();
      this.statusFooterEl.hidden = true;
      return;
    }

    const footer = resolveDisplayedFooterState(cur.handle);
    this.renderTeamAndLockBanner(cur, footer);
    if (this.composerBoxEl.dataset["mode"] !== footer.composerMode) {
      this.composerBoxEl.dataset["mode"] = footer.composerMode;
    }
    if (this.sendBtn.dataset["mode"] !== footer.composerMode) {
      this.sendBtn.dataset["mode"] = footer.composerMode;
    }
    this.statusFooterEl.hidden = false;

    for (const m of ["agent", "plan", "ask", "debug", "team-lead"] as const) {
      const refs = this.modePillRefs.get(m);
      if (!refs) continue;
      const isLive = footer.liveMode === m;
      const isPending = footer.pendingMode === m;
      const disableModePill = isLeasedBusy || (isLeased && m === "team-lead");
      refs.btn.disabled = disableModePill;
      refs.btn.setAttribute("aria-pressed", isLive ? "true" : "false");
      refs.btn.classList.toggle("is-pending", isPending);
      refs.pendingSpan.hidden = !isPending;
      if (isLeased && m === "team-lead") {
        refs.btn.title = "Detach from Team before switching this chat to Team Lead mode";
      } else if (isLeasedBusy) {
        refs.btn.title = "Team Lead is actively working (wait for pause/finish or Detach from Team)";
      } else if (isPending) {
        refs.btn.title = `Switches to ${m} on next turn`;
      } else if (m === "team-lead") {
        refs.btn.title = "Team Lead mode: coordinate specialist chats across granted projects";
      } else {
        refs.btn.removeAttribute("title");
      }
    }

    this.modelTriggerBtn.setAttribute(
      "aria-expanded",
      this.openPopover === "model" ? "true" : "false",
    );
    this.modelTriggerBtn.classList.toggle("is-pending", footer.modelPending);
    if (this.modelTriggerBtn.title !== footer.modelTitle) {
      this.modelTriggerBtn.title = footer.modelTitle;
    }
    this.modelOrchSpan.hidden = !footer.orchestratorActive;
    setTextIfChanged(this.modelNameSpan, footer.modelName);
    setTextIfChanged(this.modelEffortSpan, footer.modelEffort);
    this.modelEffortSpan.hidden = footer.modelEffort === "";
    this.modelPendingSpan.hidden = !footer.modelPending;

    const isTeamLeadMode = footer.composerMode === "team-lead";
    this.promptTriggerBtn.setAttribute(
      "aria-expanded",
      this.openPopover === "prompt" ? "true" : "false",
    );
    this.promptTriggerBtn.classList.toggle("is-pending", footer.promptPending);
    const nextPromptTitle = isTeamLeadMode
      ? "Team Lead mode uses the built-in Team Lead system prompt"
      : footer.promptTitle;
    if (this.promptTriggerBtn.title !== nextPromptTitle) {
      this.promptTriggerBtn.title = nextPromptTitle;
    }
    setTextIfChanged(this.promptLabelSpan, isTeamLeadMode ? "Team Lead" : footer.promptLabel);
    setTextIfChanged(this.promptVariantSpan, isTeamLeadMode ? "" : footer.promptVariantBadge);
    this.promptVariantSpan.hidden = isTeamLeadMode || footer.promptVariantBadge === "";
    this.promptPendingSpan.hidden = isTeamLeadMode || !footer.promptPending;

    const yoloOn = Boolean(cur.handle.yolo);
    setTextIfChanged(this.yoloBtn, yoloOn ? "Yolo: ON" : "Yolo");
    this.yoloBtn.setAttribute("aria-pressed", yoloOn ? "true" : "false");
    this.yoloBtn.disabled = false;
    this.modelTriggerBtn.disabled = false;
    this.promptTriggerBtn.disabled = isTeamLeadMode;
    this.attachBtn.disabled = isLeasedBusy && !this.hasBtwComposerIntent();
    if (isTeamLeadMode && this.openPopover === "prompt") {
      this.closePopover();
    }

    const showThinking = effectiveShowThinking(cur);
    setTextIfChanged(this.thinkingBtn, showThinking ? "Thinking: ON" : "Thinking");
    this.thinkingBtn.setAttribute("aria-pressed", showThinking ? "true" : "false");

    const met = formatMetricsSummary(cur.handle.status.metrics);
    setTextIfChanged(this.metricsEl, met.text);
    if (met.title) {
      this.metricsEl.title = met.title;
    } else {
      this.metricsEl.removeAttribute("title");
    }
  }

  private async navigateToSessionById(targetSessionId: string, fallbackRoot = "", fallbackHostId = ""): Promise<void> {
    if (!targetSessionId) return;
    const local = this.sessions.get(targetSessionId);
    if (local) {
      await this.resumeAndActivate(
        local.handle.root,
        targetSessionId,
        local.handle.hostId ?? local.handle.status.hostId ?? "",
      );
      return;
    }
    let summary = this.sessionSummaries.find((s) => s.sessionId === targetSessionId);
    if (!summary) {
      await this.refreshLists();
      summary = this.sessionSummaries.find((s) => s.sessionId === targetSessionId);
    }
    if (summary) {
      await this.resumeAndActivate(summary.root ?? fallbackRoot, targetSessionId, summary.hostId ?? fallbackHostId);
      return;
    }
    if (fallbackRoot) {
      await this.resumeAndActivate(fallbackRoot, targetSessionId, fallbackHostId);
      return;
    }
    this.showToast("Session is no longer open.", true);
  }

  private renderTeamAndLockBanner(cur: SessionViewState, footer: DisplayedFooterState): void {
    const status = cur.handle.status;
    const leased = status.leasedBy;
    const projLock = !leased ? status.projectLockedBy : undefined;
    const showLeadBar = !leased && !projLock && (footer.composerMode === "team-lead" || Boolean(status.team));
    const sig = JSON.stringify([
      cur.handle.sessionId,
      footer.composerMode,
      leased ?? null,
      projLock ?? null,
      showLeadBar ? (status.team ?? { empty: true }) : null,
      Boolean(cur.activeTurnId),
    ]);
    if (sig === this.lastTeamBarSig) {
      return;
    }
    this.lastTeamBarSig = sig;
    clearNode(this.teamBarEl);

    if (leased) {
      this.teamBarEl.hidden = false;
      const leadLabel = leased.leadTitle || leased.leadSessionId.slice(0, 8);
      const rolePart = leased.memberName ? ` · Role: ${leased.memberName}` : "";
      const planPart = leased.requirePlanBeforeEdits
        ? leased.planApproved
          ? " · Plan approved"
          : " · Plan gate active"
        : "";
      const statusText = leased.leadBusy
        ? `Team Lead "${leadLabel}" is working${rolePart} (${footer.liveMode}${planPart}). Model, Orchestrator, and /btw stay available.`
        : `Attached to Team Lead "${leadLabel}"${rolePart} (${footer.liveMode}). Team Lead is idle — you can message or tune this chat directly.`;
      const textNode = el("div", { className: "d-flex align-items-center flex-wrap gap-2" }, [
        el("span", { className: "badge sag-badge-team-lead", text: "Team Member" }),
        el("span", { text: statusText }),
      ]);
      const actions = el("div", { className: "d-flex align-items-center flex-wrap gap-2" }, [
        btn(
          "Ask /btw",
          "btn btn-sm btn-outline-info py-0 px-2",
          () => {
            this.composerChips = addComposerChip(this.composerChips, {
              id: "cmd:btw",
              kind: "command",
              op: "btw",
              label: "/btw",
              icon: "btw",
            });
            this.sessionComposerChips.set(cur.handle.sessionId, [...this.composerChips]);
            this.renderComposerChips();
            this.renderComposerControls();
            this.composerInput.focus();
          },
          { title: "Ask a read-only side question without interrupting this chat" },
        ),
        btn(
          "Jump to Team Lead",
          "btn btn-sm btn-outline-light py-0 px-2",
          () => {
            void this.navigateToSessionById(leased.leadSessionId);
          },
          { title: "Switch to the Team Lead conversation" },
        ),
        btn(
          "Detach from Team",
          "btn btn-sm btn-warning py-0 px-2",
          () => {
            void this.confirmAndTakeOverSession(cur);
          },
          { title: "Remove this chat from Team Lead's roster" },
        ),
      ]);
      this.teamBarEl.appendChild(el("div", { className: "sag-lease-banner" }, [textNode, actions]));
      return;
    }

    if (projLock) {
      this.teamBarEl.hidden = false;
      const leadLabel = projLock.leadTitle || projLock.leadSessionId.slice(0, 8);
      const textNode = el("div", { className: "d-flex align-items-center flex-wrap gap-2" }, [
        el("span", { className: "badge text-bg-warning", text: "Project Locked" }),
        el("span", {
          text: `Team Lead "${leadLabel}" is actively working in this project. Ask mode and /btw remain available until Team Lead pauses or finishes.`,
        }),
      ]);
      const actionButtons: HTMLElement[] = [];
      if (footer.composerMode !== "ask") {
        actionButtons.push(
          btn("Switch to Ask", "btn btn-sm btn-outline-success py-0 px-2", () => {
            void this.invokeSlashOp("mode", "ask");
          }),
        );
      }
      actionButtons.push(
        btn("Jump to Team Lead", "btn btn-sm btn-outline-light py-0 px-2", () => {
          void this.navigateToSessionById(projLock.leadSessionId);
        }),
        btn(
          "Unlock Project",
          "btn btn-sm btn-outline-warning py-0 px-2",
          () => {
            void this.confirmAndUnlockProject(cur, leadLabel);
          },
          { title: "Release all Team Lead leases locking this project" },
        ),
      );
      this.teamBarEl.appendChild(
        el("div", { className: "sag-lease-banner is-project-lock" }, [
          textNode,
          el("div", { className: "d-flex align-items-center flex-wrap gap-2" }, actionButtons),
        ]),
      );
      return;
    }

    if (!showLeadBar) {
      this.teamBarEl.hidden = true;
      return;
    }

    this.teamBarEl.hidden = false;
    const team = status.team;
    const grants = team?.grants ?? [];
    const members = team?.members ?? [];
    const planGateOn = team ? team.requirePlanBeforeEdits : true;
    const allowCreateOn = team ? team.allowCreateMembers : true;

    const grantNodes: HTMLElement[] = [
      el("span", { className: "sag-team-strip-label", text: "Projects" }),
    ];
    if (grants.length === 0) {
      grantNodes.push(
        el("span", {
          className: "small text-secondary",
          text: "No projects granted yet",
        }),
      );
    } else {
      for (const g of grants) {
        const gHost = g.hostId ?? "";
        const label = formatProjectLabel(g.root, gHost ? "" : this.userHome);
        const fullLabel = gHost ? `${gHost}:${label}` : label;
        const removeBtn = el("button", {
          className: "sag-team-grant-remove",
          text: "×",
          attrs: {
            type: "button",
            title: `Revoke grant for ${fullLabel}`,
            "aria-label": `Revoke grant for ${fullLabel}`,
          },
        });
        removeBtn.addEventListener("click", () => {
          void rpc
            .teamConfigure({
              sessionId: cur.handle.sessionId,
              ...(gHost ? { revokeHostId: gHost } : {}),
              revokeRoot: g.root,
            })
            .then((res) => {
              applyDaemonEvent(cur, { type: "status", status: res.status });
              void this.refreshLists();
              this.scheduleRender();
            })
            .catch((e) => this.showToast(formatError(e), true));
        });
        grantNodes.push(
          el("span", { className: "sag-team-grant-chip", title: g.root }, [
            el("span", { className: "font-monospace", text: fullLabel }),
            removeBtn,
          ]),
        );
      }
    }
    const grantBtn = el("button", {
      className: "sag-team-action-btn",
      text: "+ Grant Project",
      attrs: { type: "button", title: "Grant a local or SSH project workspace to this Team Lead" },
    });
    grantBtn.addEventListener("click", () => {
      this.openTeamGrantMenu(grantBtn, cur);
    });
    grantNodes.push(grantBtn);

    const rightControls: HTMLElement[] = [];
    if (team && team.memberTurnsUsed > 0) {
      rightControls.push(
        el("span", {
          className: "small text-secondary font-monospace",
          text: `Turns ${team.memberTurnsUsed}/${team.maxMemberTurns}`,
          title: "Member turns used in this Team Lead session",
        }),
      );
    }
    const planGateBtn = el("button", {
      className: "sag-team-action-btn",
      text: planGateOn ? "Plan gate: ON" : "Plan gate: OFF",
      attrs: {
        type: "button",
        "aria-pressed": planGateOn ? "true" : "false",
        title: "Require members to write and get Team Lead approval on a plan before entering Agent mode",
      },
    });
    planGateBtn.addEventListener("click", () => {
      void rpc
        .teamConfigure({
          sessionId: cur.handle.sessionId,
          requirePlanBeforeEdits: !planGateOn,
        })
        .then((res) => {
          cur.handle.status = res.status;
          this.scheduleRender();
        })
        .catch((e) => this.showToast(formatError(e), true));
    });
    const createMembersBtn = el("button", {
      className: "sag-team-action-btn",
      text: allowCreateOn ? "Create members: ON" : "Create members: OFF",
      attrs: {
        type: "button",
        "aria-pressed": allowCreateOn ? "true" : "false",
        title: "Allow Team Lead to create new Team Member chats itself (when OFF, only user-attached chats may be used)",
      },
    });
    createMembersBtn.addEventListener("click", () => {
      void rpc
        .teamConfigure({
          sessionId: cur.handle.sessionId,
          allowCreateMembers: !allowCreateOn,
        })
        .then((res) => {
          applyDaemonEvent(cur, { type: "status", status: res.status });
          this.scheduleRender();
        })
        .catch((e) => this.showToast(formatError(e), true));
    });
    rightControls.push(createMembersBtn);
    rightControls.push(planGateBtn);

    const row1 = el("div", { className: "sag-team-strip-row justify-content-between" }, [
      el("div", { className: "sag-team-strip-row" }, grantNodes),
      el("div", { className: "sag-team-strip-row" }, rightControls),
    ]);

    const memberNodes: HTMLElement[] = [
      el("span", { className: "sag-team-strip-label", text: "Team" }),
    ];
    if (members.length === 0) {
      memberNodes.push(
        el("span", {
          className: "small text-secondary",
          text: "No specialist chats attached (Team Lead can create them automatically, or attach an existing chat)",
        }),
      );
    } else {
      for (const m of members) {
        memberNodes.push(this.buildTeamMemberPill(cur, m));
      }
    }
    const attachChatBtn = el("button", {
      className: "sag-team-action-btn",
      text: "+ Attach Chat",
      attrs: {
        type: "button",
        title: "Hand over an existing idle chat in a granted project to this Team Lead",
      },
    });
    attachChatBtn.disabled = grants.length === 0;
    attachChatBtn.addEventListener("click", () => {
      this.openTeamAttachChatMenu(attachChatBtn, cur);
    });
    memberNodes.push(attachChatBtn);

    const row2 = el("div", { className: "sag-team-strip-row" }, memberNodes);
    const stripRows: HTMLElement[] = [row1, row2];
    if (team?.pauseState === "paused" && !cur.activeTurnId) {
      const detail = team.pauseNote
        ? `Paused safely (${team.pauseNote}) — ready to quit, reboot, or resume.`
        : "Paused safely — ready to quit, reboot, or resume right where it left off.";
      const resumeBtn = el("button", {
        className: "btn btn-sm btn-warning fw-semibold",
        text: "Resume",
        attrs: { type: "button", title: "Resume Team Lead from where it paused" },
      });
      resumeBtn.addEventListener("click", () => {
        resumeBtn.disabled = true;
        void rpc
          .resumePausedSession(cur.handle.sessionId)
          .then((turnId) => {
            if (turnId) {
              activateTurn(cur, turnId);
            }
            void this.refreshLists();
            return this.refreshActiveSessionSnapshot();
          })
          .catch((e) => {
            resumeBtn.disabled = false;
            this.showToast(`Resume failed: ${formatError(e)}`, true);
          });
      });
      stripRows.push(
        el("div", { className: "sag-team-paused-banner" }, [
          el("div", { className: "d-flex align-items-center gap-2 small" }, [
            el("span", { className: "badge text-bg-warning", text: "Paused" }),
            el("span", { className: "text-light", text: detail }),
          ]),
          resumeBtn,
        ]),
      );
    }
    this.teamBarEl.appendChild(el("div", { className: "sag-team-strip" }, stripRows));
  }

  private buildTeamMemberPill(cur: SessionViewState, m: TeamMemberSummary): HTMLElement {
    const dotClass =
      m.state === "working"
        ? "sag-live-dot sag-dot-working"
        : m.state === "waiting_approval" || m.state === "waiting_question"
          ? "sag-live-dot sag-dot-waiting"
          : m.state === "error"
            ? "sag-live-dot sag-dot-error"
            : "sag-live-dot sag-dot-done";
    const stateSuffix =
      m.state === "working"
        ? " · working"
        : m.state === "waiting_approval"
          ? " · approval"
          : m.state === "waiting_question"
            ? " · question"
            : "";
    const descSuffix = m.description ? `\nRole: ${m.description}` : "";
    const pill = el(
      "button",
      {
        className: "sag-team-member-pill",
        title: `${m.name} (${m.mode}${m.orchestrator ? " · Orchestrator" : m.model ? ` · ${m.model}` : ""}). Click to view chat, right-click for options${descSuffix}`,
        attrs: { type: "button" },
      },
      [
        el("span", { className: dotClass, attrs: { "aria-hidden": "true" } }),
        el("span", { className: "fw-medium", text: m.name }),
        el("span", { className: "text-secondary", text: `· ${m.mode}${stateSuffix}` }),
      ],
    );
    pill.addEventListener("click", () => {
      void this.navigateToSessionById(m.sessionId, m.root, m.hostId ?? "");
    });
    pill.addEventListener("contextmenu", (ev) => {
      ev.preventDefault();
      openRowMenu(
        pill,
        [
          {
            label: "Open Member Chat",
            onSelect: () => {
              void this.navigateToSessionById(m.sessionId, m.root, m.hostId ?? "");
            },
          },
          {
            label: "Edit Role & Description...",
            onSelect: () => {
              this.openTeamMemberMetaModal({
                heading: `Edit Team Member: ${m.name}`,
                confirmLabel: "Save",
                initialRoleName: m.name,
                initialDescription: m.description ?? "",
                onConfirm: async (roleName, description) => {
                  const res = await rpc.teamConfigure({
                    sessionId: cur.handle.sessionId,
                    updateMemberId: m.sessionId,
                    updateMemberName: roleName,
                    updateMemberDescription: description,
                  });
                  applyDaemonEvent(cur, { type: "status", status: res.status });
                  await this.refreshLists();
                  this.scheduleRender();
                },
              });
            },
          },
          {
            label: "Release from Team",
            danger: true,
            separatorBefore: true,
            onSelect: () => {
              void rpc
                .teamConfigure({
                  sessionId: cur.handle.sessionId,
                  releaseMember: m.sessionId,
                })
                .then((res) => {
                  cur.handle.status = res.status;
                  void this.refreshLists();
                  this.scheduleRender();
                })
                .catch((e) => this.showToast(formatError(e), true));
            },
          },
        ],
        { x: ev.clientX, y: ev.clientY },
      );
    });
    return pill;
  }

  private openTeamGrantMenu(anchor: HTMLElement, cur: SessionViewState): void {
    const grantedKeys = new Set(
      (cur.handle.status.team?.grants ?? []).map((g) => `${g.hostId ?? ""}::${g.root}`),
    );
    const items: RowMenuItem[] = [];
    for (const p of this.projects) {
      if (p.general || !p.root) continue;
      const pHost = p.hostId ?? "";
      const key = `${pHost}::${p.root}`;
      if (grantedKeys.has(key)) continue;
      const label = formatProjectLabel(p.root, pHost ? "" : this.userHome);
      items.push({
        label: pHost ? `SSH ${pHost}: ${label}` : label,
        onSelect: () => {
          void rpc
            .teamConfigure({
              sessionId: cur.handle.sessionId,
              ...(pHost ? { grantHostId: pHost } : {}),
              grantRoot: p.root,
            })
            .then((res) => {
              applyDaemonEvent(cur, { type: "status", status: res.status });
              void this.refreshLists();
              this.scheduleRender();
            })
            .catch((e) => this.showToast(formatError(e), true));
        },
      });
    }
    items.push({
      label: "Choose Local Folder…",
      ...(items.length > 0 ? { separatorBefore: true } : {}),
      onSelect: () => {
        void rpc
          .pickProjectFolder()
          .then(async (picked) => {
            if (!picked) return;
            await rpc.projectOpen(picked);
            const res = await rpc.teamConfigure({
              sessionId: cur.handle.sessionId,
              grantRoot: picked,
            });
            cur.handle.status = res.status;
            await this.refreshLists();
            this.scheduleRender();
          })
          .catch((e) => this.showToast(formatError(e), true));
      },
    });
    openRowMenu(anchor, items);
  }

  private openTeamAttachChatMenu(anchor: HTMLElement, cur: SessionViewState): void {
    const grantedKeys = new Set(
      (cur.handle.status.team?.grants ?? []).map((g) => `${g.hostId ?? ""}::${g.root}`),
    );
    const attachedIds = new Set(
      (cur.handle.status.team?.members ?? []).map((m) => m.sessionId),
    );
    const candidates = sortSessionsNewestFirst(
      this.sessionSummaries.filter((s) => {
        if (s.sessionId === cur.handle.sessionId) return false;
        if (s.archived || (s.temporary && !s.live) || s.sideQuestion || s.isTeamLead || s.leasedBySessionId) {
          return false;
        }
        if (attachedIds.has(s.sessionId)) return false;
        const liveState = this.sessions.get(s.sessionId);
        if (liveState?.activeTurnId || liveState?.handle.status.mode === "team-lead") {
          return false;
        }
        const key = `${s.hostId ?? ""}::${s.root ?? ""}`;
        return grantedKeys.has(key);
      }),
    );
    if (candidates.length === 0) {
      this.showToast("No unattached chats found in granted projects.");
      return;
    }
    const items: RowMenuItem[] = candidates.slice(0, 20).map((s) => {
      const projLabel = formatProjectLabel(s.root ?? "", s.hostId ? "" : this.userHome);
      const chatTitle = s.title || "Untitled chat";
      return {
        label: `${chatTitle} (${projLabel})`,
        onSelect: () => {
          this.openTeamMemberMetaModal({
            heading: `Attach Chat: ${chatTitle}`,
            confirmLabel: "Attach to Team",
            initialRoleName: chatTitle,
            initialDescription: "",
            onConfirm: async (roleName, description) => {
              let attachId = s.sessionId;
              let resumedFromDisk = false;
              const sRoot = s.root;
              if (!s.live && sRoot) {
                const resumed = await this.withRemoteBinaryCheck(() =>
                  rpc.sessionResume({
                    root: sRoot,
                    ref: s.sessionId,
                    ...(s.hostId ? { hostId: s.hostId } : {}),
                  }),
                );
                attachId = resumed.sessionId;
                resumedFromDisk = true;
              }
              let res;
              try {
                res = await rpc.teamConfigure({
                  sessionId: cur.handle.sessionId,
                  attachSessionId: attachId,
                  attachRoleName: roleName || chatTitle,
                  ...(description ? { attachRoleDescription: description } : {}),
                });
              } catch (err) {
                if (resumedFromDisk) {
                  void rpc.sessionClose(attachId).catch(() => {});
                }
                throw err;
              }
              applyDaemonEvent(cur, { type: "status", status: res.status });
              await this.refreshLists();
              this.scheduleRender();
              this.showToast(`Attached "${roleName || chatTitle}" to Team Lead.`);
            },
          });
        },
      };
    });
    openRowMenu(anchor, items);
  }

  private openTeamMemberMetaModal(opts: {
    heading: string;
    confirmLabel: string;
    initialRoleName: string;
    initialDescription: string;
    onConfirm: (roleName: string, description: string) => Promise<void>;
  }): void {
    const dlg = el("dialog", {
      className: "sag-dialog-prov shadow-lg",
      attrs: { "aria-label": opts.heading },
    });
    const roleInput = el("input", {
      className: "form-control form-control-sm mb-3",
      attrs: {
        type: "text",
        maxlength: "32",
        placeholder: "e.g. lead-developer, creative-director, qa",
      },
    });
    roleInput.value = opts.initialRoleName;

    const descInput = el("textarea", {
      className: "form-control form-control-sm mb-2",
      attrs: {
        rows: "2",
        maxlength: "240",
        placeholder: "1-2 sentences describing what this specialist owns (included in Team Lead's system prompt)",
      },
    });
    descInput.value = opts.initialDescription;

    const errEl = el("div", { className: "alert alert-danger py-1 px-2 small mb-2" });
    errEl.hidden = true;

    let saving = false;
    const closeModal = (): void => {
      if (dlg.open) dlg.close();
      dlg.remove();
    };
    dlg.addEventListener("cancel", (ev) => {
      if (saving) ev.preventDefault();
    });
    dlg.addEventListener("close", () => {
      dlg.remove();
    });

    const headerCloseBtn = btn("Close", "btn btn-sm btn-outline-secondary py-0", () => {
      if (!saving) closeModal();
    });
    const cancelBtnEl = btn("Cancel", "btn btn-sm btn-outline-secondary", () => {
      if (!saving) closeModal();
    });
    const saveBtnEl = btn(opts.confirmLabel, "btn btn-sm btn-primary", () => {
      void submit();
    });

    const setControlsDisabled = (disabled: boolean): void => {
      saveBtnEl.disabled = disabled;
      cancelBtnEl.disabled = disabled;
      headerCloseBtn.disabled = disabled;
      roleInput.disabled = disabled;
      descInput.disabled = disabled;
    };

    const submit = async (): Promise<void> => {
      if (saving) return;
      const role = roleInput.value.trim();
      const desc = descInput.value.trim();
      if (!role) {
        errEl.textContent = "Role name is required.";
        errEl.hidden = false;
        roleInput.focus();
        return;
      }
      saving = true;
      setControlsDisabled(true);
      try {
        await opts.onConfirm(role, desc);
        saving = false;
        closeModal();
      } catch (err) {
        saving = false;
        const msg = formatError(err);
        if (!dlg.isConnected) {
          this.showToast(msg, true);
          return;
        }
        setControlsDisabled(false);
        errEl.textContent = msg;
        errEl.hidden = false;
      }
    };

    roleInput.addEventListener("keydown", (ev) => {
      if (ev.key === "Enter" && !isIMEComposing(ev)) {
        ev.preventDefault();
        void submit();
      }
    });

    dlg.append(
      el("div", { className: "sag-prov-modal-head" }, [
        el("h3", { className: "h6 mb-0 fw-semibold", text: opts.heading }),
        headerCloseBtn,
      ]),
      el("div", { className: "sag-prov-modal-body" }, [
        errEl,
        el("label", { className: "form-label small fw-medium mb-1", text: "Role Name" }),
        roleInput,
        el("label", { className: "form-label small fw-medium mb-1", text: "Role Description (optional, 1-2 sentences)" }),
        descInput,
      ]),
      el("div", { className: "sag-prov-modal-footer justify-content-end gap-2" }, [
        cancelBtnEl,
        saveBtnEl,
      ]),
    );
    document.body.appendChild(dlg);
    dlg.showModal();
    roleInput.select();
  }

  private async confirmAndTakeOverSession(cur: SessionViewState): Promise<void> {
    const teamTurnActive = Boolean(cur.handle.status.leasedBy?.teamTurnActive);
    const ok = await confirmAction({
      title: "Detach this chat from Team Lead?",
      body: teamTurnActive
        ? "This stops the active Team Lead turn on this chat and removes it from the team roster. You can re-attach it later from Team Lead."
        : "This removes this chat from the team roster. (You can already tune models/Orchestrator anytime, or message this chat while Team Lead is idle or paused, without detaching.)",
      confirmLabel: "Detach from Team",
      danger: teamTurnActive,
    });
    if (!ok) return;
    try {
      const res = await rpc.teamTakeOver({
        sessionId: cur.handle.sessionId,
        cancelTurn: teamTurnActive,
      });
      if (res.status) {
        applyDaemonEvent(cur, { type: "status", status: res.status });
      }
      await this.refreshActiveSessionSnapshot();
      await this.refreshLists();
      this.scheduleRender();
      this.composerInput.focus();
    } catch (err) {
      this.showToast(`Detach failed: ${formatError(err)}`, true);
    }
  }

  private async confirmAndUnlockProject(cur: SessionViewState, leadLabel: string): Promise<void> {
    const ok = await confirmAction({
      title: "Unlock project?",
      body: `This releases Team Lead "${leadLabel}" from all chats in this project and cancels any active team turn here.`,
      confirmLabel: "Unlock Project",
      danger: true,
    });
    if (!ok) return;
    try {
      const hostId = cur.handle.hostId ?? cur.handle.status.hostId ?? "";
      await rpc.teamTakeOver({
        ...(hostId ? { hostId } : {}),
        unlockRoot: cur.handle.root,
        cancelTurn: true,
      });
      await this.refreshActiveSessionSnapshot();
      await this.refreshLists();
      this.scheduleRender();
    } catch (err) {
      this.showToast(`Unlock project failed: ${formatError(err)}`, true);
    }
  }

  private async openGoalBadgeActions(cur: SessionViewState, goalText: string): Promise<void> {
    const busy = Boolean(cur.activeTurnId);
    const specPath = cur.handle.status.goalSpecPath;
    const goalReason = cur.handle.status.goalReason;
    const teamPauseState = cur.handle.status.team?.pauseState;
    const chosen = await chooseAction({
      title: "Autonomous Goal",
      body: goalBadgeModalBody(goalText, busy, goalReason),
      choices: goalBadgeChoices(goalText, busy, specPath, teamPauseState),
    });
    if (!chosen) return;
    if (chosen === "open_spec" && specPath) {
      this.openPlanInPane(cur, specPath, "Goal Spec");
      return;
    }
    if (chosen === "resume" && teamPauseState === "paused") {
      try {
        const turnId = await rpc.resumePausedSession(cur.handle.sessionId);
        if (turnId) {
          activateTurn(cur, turnId);
        }
        void this.refreshLists();
        await this.refreshActiveSessionSnapshot();
      } catch (err) {
        this.showToast(`Resume failed: ${formatError(err)}`, true);
      }
      return;
    }
    try {
      const res = await rpc.opsInvoke({
        sessionId: cur.handle.sessionId,
        path: ["goal", chosen],
      });
      if (res.turnId) {
        activateTurn(cur, res.turnId);
      }
      const msg = (res.messages ?? "").trim();
      if (msg) this.showToast(msg);
      await this.refreshActiveSessionSnapshot();
    } catch (err) {
      this.showToast(`Goal action failed: ${formatError(err)}`, true);
    }
  }

  private async openGrillBadgeActions(cur: SessionViewState, grillText: string): Promise<void> {
    const busy = Boolean(cur.activeTurnId);
    const chosen = await chooseAction({
      title: "Grill Session",
      body: busy
        ? `${grillText}\n\nActive turn running — Pause or Stop first before finishing or clearing.`
        : grillText,
      choices: grillBadgeChoices(grillText, busy),
    });
    if (!chosen) return;
    try {
      const res = await rpc.opsInvoke({
        sessionId: cur.handle.sessionId,
        path: ["grill", chosen],
      });
      if (res.turnId) {
        activateTurn(cur, res.turnId);
      }
      const msg = (res.messages ?? "").trim();
      if (msg) this.showToast(msg);
      await this.refreshActiveSessionSnapshot();
    } catch (err) {
      this.showToast(`Grill action failed: ${formatError(err)}`, true);
    }
  }

  private closePopover(opts?: { restoreFocus?: boolean }): void {
    const prevKind = this.openPopover;
    if (!prevKind && !this.activePopoverMenuEl && !this.activePopoverCleanup) {
      return;
    }
    this.openPopover = null;
    this.modelPopoverFilter = "";
    this.repositionPopoverSubmenu = null;
    if (this.activePopoverCleanup) {
      const cleanup = this.activePopoverCleanup;
      this.activePopoverCleanup = null;
      cleanup();
    }
    if (this.activePopoverMenuEl) {
      this.activePopoverMenuEl.remove();
      this.activePopoverMenuEl = null;
    }
    this.modelTriggerBtn?.setAttribute("aria-expanded", "false");
    this.promptTriggerBtn?.setAttribute("aria-expanded", "false");
    if (opts?.restoreFocus) {
      if (prevKind === "model") {
        this.modelTriggerBtn?.focus();
      } else if (prevKind === "prompt") {
        this.promptTriggerBtn?.focus();
      }
    }
  }

  private replaceActivePopoverMenu(
    kind: "model" | "prompt",
    nextMenu: HTMLElement,
    repositionSubmenu: (() => void) | null,
    opts?: { focusSearch?: boolean; focusFirstItem?: boolean; preserveScrollTop?: number },
  ): void {
    if (this.activePopoverCleanup) {
      const cleanup = this.activePopoverCleanup;
      this.activePopoverCleanup = null;
      cleanup();
    }
    if (this.activePopoverMenuEl) {
      this.activePopoverMenuEl.remove();
      this.activePopoverMenuEl = null;
    }
    const anchor = kind === "model" ? this.modelAnchorEl : this.promptAnchorEl;
    anchor.appendChild(nextMenu);
    this.activePopoverMenuEl = nextMenu;
    this.repositionPopoverSubmenu = repositionSubmenu;

    const onWindowResize = (): void => {
      this.repositionPopoverSubmenu?.();
    };
    window.addEventListener("resize", onWindowResize);
    this.activePopoverCleanup = () => {
      window.removeEventListener("resize", onWindowResize);
    };

    if (opts?.preserveScrollTop !== undefined && opts.preserveScrollTop > 0) {
      const scrollEl = nextMenu.querySelector<HTMLElement>(".sag-popover-scroll");
      if (scrollEl) {
        scrollEl.scrollTop = opts.preserveScrollTop;
      }
    }
    if (opts?.focusSearch && kind === "model" && !document.querySelector("dialog[open]")) {
      const searchInput = nextMenu.querySelector<HTMLInputElement>(".sag-popover-search");
      searchInput?.focus({ preventScroll: true });
    } else if (opts?.focusFirstItem && !document.querySelector("dialog[open]")) {
      const firstItem = nextMenu.querySelector<HTMLButtonElement>(
        '.sag-popover-scroll button.sag-popover-row, button.sag-popover-row[role="menuitem"]',
      );
      firstItem?.focus({ preventScroll: true });
    }
  }

  private togglePopover(kind: "model" | "prompt"): void {
    const cur = this.getActiveSession();
    if (!cur) return;
    if (this.openPopover === kind) {
      this.closePopover();
      return;
    }
    if (kind === "prompt") {
      const effMode = (cur.handle.status.pending?.mode || cur.handle.mode).toLowerCase();
      if (effMode === "team-lead") {
        this.showToast("Team Lead mode uses the built-in Team Lead system prompt.");
        return;
      }
      if (this.promptPopoverScopeSessionId !== cur.handle.sessionId) {
        this.promptPopoverScope = "chat";
        this.promptPopoverScopeSessionId = cur.handle.sessionId;
      }
    }
    this.closePlanExecModelMenu();
    closeBranchPopover();
    this.closePopover();
    this.popoverScope = defaultPopoverScopeForWorkspace(
      this.currentWorkspaceKey(),
      this.popoverScopePinnedForWs,
      this.popoverScope,
    );
    this.openPopover = kind;
    this.modelPopoverFilter = "";
    const sid = cur.handle.sessionId;
    if (kind === "model") {
      if (this.modelPopoverScopeSessionId !== sid) {
        this.modelPopoverScope = "chat";
        this.modelPopoverScopeSessionId = sid;
      }
      this.popoverModelsData = null;
      this.modelTriggerBtn.setAttribute("aria-expanded", "true");
      const loading = this.buildModelPopoverMenu(sid);
      this.replaceActivePopoverMenu("model", loading.menu, loading.repositionSubmenu);
      void rpc
        .modelsList(sid)
        .then((data) => {
          this.sessionModelsList.set(sid, data);
          if (this.openPopover !== "model" || this.activeSessionId !== sid) return;
          this.popoverModelsData = data;
          const loaded = this.buildModelPopoverMenu(sid);
          this.replaceActivePopoverMenu("model", loaded.menu, loaded.repositionSubmenu, {
            focusSearch: true,
          });
        })
        .catch((err) => {
          if (this.openPopover === "model") {
            this.closePopover();
          }
          this.showToast(`Load models failed: ${formatError(err)}`, true);
        });
    } else {
      this.popoverPromptsData = null;
      this.promptTriggerBtn.setAttribute("aria-expanded", "true");
      const loading = this.buildPromptPopoverMenu(sid);
      this.replaceActivePopoverMenu("prompt", loading.menu, loading.repositionSubmenu);
      void rpc
        .promptsList(sid)
        .then((data) => {
          if (this.openPopover !== "prompt" || this.activeSessionId !== sid) return;
          this.popoverPromptsData = data;
          const loaded = this.buildPromptPopoverMenu(sid);
          this.replaceActivePopoverMenu("prompt", loaded.menu, loaded.repositionSubmenu, {
            focusFirstItem: true,
          });
        })
        .catch((err) => {
          if (this.openPopover === "prompt") {
            this.closePopover();
          }
          this.showToast(`Load system prompts failed: ${formatError(err)}`, true);
        });
    }
  }

  private effectivePromptPopoverScope(projectAvailable: boolean): "chat" | "project" | "global" {
    if (!projectAvailable && this.promptPopoverScope === "project") {
      return "chat";
    }
    return this.promptPopoverScope;
  }

  private buildPromptPopoverScopeToggle(
    projectAvailable: boolean,
    onChange?: (next: "chat" | "project" | "global") => void,
  ): HTMLElement {
    const wrap = el("div", {
      className: "sag-popover-scope-pills",
      attrs: { role: "group", "aria-label": "Prompt setting scope" },
    });
    const current = this.effectivePromptPopoverScope(projectAvailable);
    const makeBtn = (scope: "chat" | "project" | "global", label: string): HTMLButtonElement => {
      const active = current === scope;
      const title =
        scope === "chat"
          ? "Save system prompt for this chat only"
          : scope === "project"
            ? `Save system prompt to project settings (${this.projectDirName}/settings.json)`
            : `Save system prompt to global settings (${this.globalDirDisplay}/settings.json)`;
      return btn(
        label,
        "sag-popover-scope-pill",
        (ev) => {
          ev.stopPropagation();
          if (this.promptPopoverScope === scope) return;
          this.promptPopoverScope = scope;
          for (const child of wrap.querySelectorAll<HTMLButtonElement>(".sag-popover-scope-pill")) {
            child.setAttribute(
              "aria-pressed",
              child.dataset["scope"] === scope ? "true" : "false",
            );
          }
          onChange?.(scope);
        },
        {
          "aria-pressed": active ? "true" : "false",
          "data-scope": scope,
          title,
        },
      );
    };
    wrap.appendChild(makeBtn("chat", "Chat"));
    if (projectAvailable) {
      wrap.appendChild(makeBtn("project", "Project"));
    }
    wrap.appendChild(makeBtn("global", "Global"));
    return wrap;
  }

  private effectiveModelPopoverScope(projectAvailable: boolean): "chat" | "project" | "global" {
    if (!projectAvailable && this.modelPopoverScope === "project") {
      return "chat";
    }
    return this.modelPopoverScope;
  }

  private buildModelPopoverScopeToggle(
    projectAvailable: boolean,
    onChange?: (next: "chat" | "project" | "global") => void,
  ): HTMLElement {
    const wrap = el("div", {
      className: "sag-popover-scope-pills",
      attrs: { role: "group", "aria-label": "Model setting scope" },
    });
    const current = this.effectiveModelPopoverScope(projectAvailable);
    const makeBtn = (scope: "chat" | "project" | "global", label: string): HTMLButtonElement => {
      const active = current === scope;
      const title =
        scope === "chat"
          ? "Save selection for this chat only"
          : scope === "project"
            ? `Save selection to project settings (${this.projectDirName}/settings.json)`
            : `Save selection to global settings (${this.globalDirDisplay}/settings.json)`;
      return btn(
        label,
        "sag-popover-scope-pill",
        (ev) => {
          ev.stopPropagation();
          if (this.modelPopoverScope === scope) return;
          this.modelPopoverScope = scope;
          for (const child of wrap.querySelectorAll<HTMLButtonElement>(".sag-popover-scope-pill")) {
            child.setAttribute(
              "aria-pressed",
              child.dataset["scope"] === scope ? "true" : "false",
            );
          }
          onChange?.(scope);
        },
        {
          "aria-pressed": active ? "true" : "false",
          "data-scope": scope,
          title,
        },
      );
    };
    const buttons: HTMLButtonElement[] = [makeBtn("chat", "Chat")];
    if (projectAvailable) {
      buttons.push(makeBtn("project", "Project"));
    }
    buttons.push(makeBtn("global", "Global"));
    wrap.append(...buttons);
    return wrap;
  }

  /**
   * Aligns submenuHost vertically with row inside menu while clamping it so it
   * never overflows below the bottom bar or off the top of the viewport.
   */
  private positionPopoverSubmenu(
    menu: HTMLElement,
    submenuHost: HTMLElement,
    row: HTMLElement,
  ): void {
    const menuRect = menu.getBoundingClientRect();
    const rowRect = row.getBoundingClientRect();
    const subHeight = submenuHost.offsetHeight;
    if (menuRect.height <= 0 || subHeight <= 0) return;
    const topPx = clampPopoverSubmenuTop(
      menuRect.top,
      menuRect.height,
      rowRect.top,
      subHeight,
    );
    submenuHost.style.bottom = "auto";
    submenuHost.style.top = `${topPx}px`;
  }

  private buildModelPopoverMenu(sessionId: string): {
    menu: HTMLElement;
    repositionSubmenu: (() => void) | null;
  } {
    const menu = el("div", {
      className: "sag-popover-menu",
      attrs: { role: "menu", "aria-label": "Select model and reasoning effort" },
    });
    const data = this.popoverModelsData;
    if (!data) {
      menu.appendChild(
        el("div", { className: "sag-popover-heading", text: "Loading models..." }),
      );
      return { menu, repositionSubmenu: null };
    }

    const submenuHost = el("div", { className: "sag-popover-submenu" });
    submenuHost.hidden = true;
    const scrollEl = el("div", { className: "sag-popover-scroll" });
    let rowEls: Array<{ key: string; item: ActiveModelItem; row: HTMLButtonElement }> = [];
    let openSubmenuTarget: { item: ActiveModelItem; key: string; row: HTMLButtonElement } | null =
      null;
    let suppressSubmenuOnFocus = false;

    const hideSubmenu = (): void => {
      openSubmenuTarget = null;
      submenuHost.hidden = true;
      for (const r of rowEls) {
        r.row.classList.remove("sag-popover-row-open");
      }
    };

    const syncOpenSubmenuPosition = (): void => {
      if (!openSubmenuTarget || submenuHost.hidden) return;
      const scrollRect = scrollEl.getBoundingClientRect();
      const rowRect = openSubmenuTarget.row.getBoundingClientRect();
      if (rowRect.bottom <= scrollRect.top || rowRect.top >= scrollRect.bottom) {
        hideSubmenu();
      } else {
        this.positionPopoverSubmenu(menu, submenuHost, openSubmenuTarget.row);
      }
    };

    const showEffortSubmenu = (
      item: ActiveModelItem,
      rowKey: string,
      rowEl: HTMLButtonElement,
    ): void => {
      const liveSession = this.sessions.get(sessionId);
      if (!liveSession) return;
      const options = modelEffortOptions(item);
      for (const r of rowEls) {
        r.row.classList.toggle("sag-popover-row-open", r.key === rowKey && options.length > 0);
      }
      if (options.length === 0) {
        openSubmenuTarget = null;
        submenuHost.hidden = true;
        return;
      }
      openSubmenuTarget = { item, key: rowKey, row: rowEl };
      clearNode(submenuHost);
      submenuHost.hidden = false;
      submenuHost.appendChild(
        el("div", { className: "sag-popover-heading", text: "Thinking effort" }),
      );

      const sel = resolveEffectiveModelPopoverSelection(data, liveSession.handle.status);
      const isSelectedModel =
        item.providerId === sel.providerId && item.model === sel.model;
      const scope = this.effectiveModelPopoverScope(data.projectAvailable);
      const pinned =
        scope === "chat"
          ? (item.chatSettings?.["reasoningEffort"] ?? "").trim() || configuredModelEffort(item)
          : scope === "project"
            ? configuredModelEffort(item)
            : (item.globalSettings?.["reasoningEffort"] ?? "").trim();
      const activeEffort =
        isSelectedModel && sel.hasPendingEffort
          ? sel.effort
          : pinned || (isSelectedModel ? sel.effort : "");

      for (const opt of options) {
        const optLabel = formatEffortMenuOption(opt, item);
        const selected =
          opt === ""
            ? activeEffort === ""
            : activeEffort.toLowerCase() === opt.toLowerCase();
        const optBtn = el(
          "button",
          {
            className: "sag-popover-row",
            attrs: {
              type: "button",
              role: "menuitemradio",
              "aria-checked": selected ? "true" : "false",
            },
          },
          [
            el("span", { text: optLabel }),
            ...(selected
              ? [el("span", { className: "sag-popover-check", text: "✓" })]
              : []),
          ],
        );
        optBtn.addEventListener("click", (ev) => {
          ev.stopPropagation();
          void this.selectEffortFromPopover(sessionId, data, item, opt);
        });
        submenuHost.appendChild(optBtn);
      }
      this.positionPopoverSubmenu(menu, submenuHost, rowEl);
    };

    const sortedModels = sortActiveModels(data.models);
    const orchSection = el("div", { className: "sag-orch-section" });
    let orchRowEl: HTMLButtonElement | null = null;

    const resolveEffectiveOrchestrator = (status: StatusSnapshot): boolean => {
      if (status.pending?.orchestrator !== undefined) {
        return Boolean(status.pending.orchestrator);
      }
      return Boolean(data.orchestratorEnabled || status.orchestratorEnabled);
    };

    const renderOrchestratorRow = (status: StatusSnapshot): void => {
      clearNode(orchSection);
      orchRowEl = null;
      if (!matchesOrchestratorFilter(this.modelPopoverFilter)) {
        orchSection.hidden = true;
        return;
      }
      orchSection.hidden = false;
      const configured = Boolean(data.orchestratorConfigured || status.orchestratorConfigured);
      const active = configured && resolveEffectiveOrchestrator(status);
      const summary =
        (data.orchestratorSummary ?? status.orchestratorSummary ?? "").trim() ||
        "Auto-route modes & subagents (configure routes)";

      const titleParts: Node[] = [
        createOrchestratorIconSvg("sag-orch-icon"),
        el("span", { text: "Orchestrator" }),
        el("span", {
          className: "sag-trigger-sub",
          text: active ? "Auto" : configured ? "Paused" : "Setup",
        }),
      ];
      const metaParts: HTMLElement[] = [];
      if (active) {
        metaParts.push(el("span", { className: "sag-popover-check", text: "✓" }));
      }
      const orchBtn = el(
        "button",
        {
          className: "sag-popover-row sag-orch-row",
          attrs: {
            type: "button",
            role: "menuitemradio",
            "aria-checked": active ? "true" : "false",
          },
        },
        [
          el("span", { className: "sag-orch-row-body" }, [
            el("span", { className: "sag-orch-row-title" }, titleParts),
            el("span", { className: "sag-orch-row-sub", text: summary }),
          ]),
          el("span", { className: "sag-popover-row-meta" }, metaParts),
        ],
      );
      orchBtn.addEventListener("mouseenter", () => {
        hideSubmenu();
      });
      orchBtn.addEventListener("focus", () => {
        hideSubmenu();
      });
      orchBtn.addEventListener("click", (ev) => {
        ev.stopPropagation();
        if (!configured) {
          this.closePopover();
          this.callbacks.openDialog("modes");
          return;
        }
        void this.selectOrchestratorFromPopover(sessionId, data, true);
      });

      const cfgBtn = el(
        "button",
        {
          className: "sag-orch-config-btn",
          title: "Configure Modes & Subagents",
          attrs: {
            type: "button",
            "aria-label": "Configure Orchestrator routing",
          },
        },
        [createGearIconSvg()],
      );
      cfgBtn.addEventListener("mouseenter", () => {
        hideSubmenu();
      });
      cfgBtn.addEventListener("click", (ev) => {
        ev.stopPropagation();
        this.closePopover();
        this.callbacks.openDialog("modes");
      });

      orchRowEl = orchBtn;
      orchSection.appendChild(
        el("div", { className: "sag-orch-row-wrap" }, [orchBtn, cfgBtn]),
      );
      orchSection.appendChild(el("div", { className: "sag-popover-divider" }));
    };

    const renderModelRows = (): void => {
      hideSubmenu();
      clearNode(scrollEl);
      rowEls = [];
      const liveSession = this.sessions.get(sessionId);
      if (!liveSession) return;
      renderOrchestratorRow(liveSession.handle.status);
      const orchActive =
        Boolean(data.orchestratorConfigured || liveSession.handle.status.orchestratorConfigured) &&
        resolveEffectiveOrchestrator(liveSession.handle.status);
      if (sortedModels.length === 0) {
        scrollEl.appendChild(
          el("div", {
            className: "sag-popover-heading",
            text: "No active models configured.",
          }),
        );
        return;
      }
      const filtered = filterActiveModels(sortedModels, this.modelPopoverFilter);

      if (filtered.length === 0) {
        if (orchSection.hidden) {
          scrollEl.appendChild(
            el("div", {
              className: "sag-popover-heading",
              text: "No models match filter.",
            }),
          );
        }
        return;
      }

      const sel = resolveEffectiveModelPopoverSelection(data, liveSession.handle.status);
      for (const item of filtered) {
        const rowKey = `${item.providerId}::${item.model}`;
        const isSelected =
          item.providerId === sel.providerId && item.model === sel.model;
        const effortOpts = modelEffortOptions(item);
        const itemEffort =
          isSelected && sel.hasPendingEffort
            ? sel.effort
              ? formatEffortLabel(sel.effort)
              : defaultModelEffortLabel(item)
            : effectiveModelEffortLabel(item, sel.effort, isSelected);
        const rowLabel = formatProviderModelLabel(
          item.displayId || item.providerId,
          item.model,
        );

        const mainParts: HTMLElement[] = [
          el("span", { className: "sag-popover-row-label", text: rowLabel }),
        ];
        if (itemEffort) {
          mainParts.push(el("span", { className: "sag-trigger-sub", text: itemEffort }));
        }

        const metaParts: HTMLElement[] = [];
        if (isSelected && !orchActive) {
          metaParts.push(el("span", { className: "sag-popover-check", text: "✓" }));
        }
        if (effortOpts.length > 0) {
          metaParts.push(el("span", { text: "›", attrs: { "aria-hidden": "true" } }));
        }

        const row = el(
          "button",
          {
            className: "sag-popover-row",
            attrs: { type: "button", role: "menuitem" },
          },
          [
            el("span", { className: "sag-popover-row-main" }, mainParts),
            el("span", { className: "sag-popover-row-meta" }, metaParts),
          ],
        );
        row.addEventListener("mouseenter", () => {
          showEffortSubmenu(item, rowKey, row);
        });
        row.addEventListener("focus", () => {
          if (!suppressSubmenuOnFocus) {
            showEffortSubmenu(item, rowKey, row);
          }
        });
        row.addEventListener("click", (ev) => {
          ev.stopPropagation();
          void this.selectModelFromPopover(sessionId, data, item);
        });
        rowEls.push({ key: rowKey, item, row });
        scrollEl.appendChild(row);
      }
    };

    const searchInput = el("input", {
      className: "sag-popover-search",
      attrs: {
        type: "search",
        placeholder: "Filter models...",
        "aria-label": "Filter models",
        autocomplete: "off",
        spellcheck: "false",
      },
    });
    searchInput.value = this.modelPopoverFilter;
    searchInput.addEventListener("click", (ev) => {
      ev.stopPropagation();
    });
    searchInput.addEventListener("focus", () => {
      hideSubmenu();
    });
    searchInput.addEventListener("input", () => {
      this.modelPopoverFilter = searchInput.value;
      renderModelRows();
    });
    searchInput.addEventListener("keydown", (ev) => {
      if (isIMEComposing(ev)) return;
      if (ev.key === "Escape") {
        ev.preventDefault();
        ev.stopPropagation();
        if (searchInput.value) {
          searchInput.value = "";
          this.modelPopoverFilter = "";
          renderModelRows();
        } else {
          this.closePopover({ restoreFocus: true });
        }
        return;
      }
      if (ev.key === "ArrowDown" && (orchRowEl || rowEls.length > 0)) {
        ev.preventDefault();
        ev.stopPropagation();
        if (orchRowEl) orchRowEl.focus();
        else rowEls[0]?.row.focus();
        return;
      }
      if (ev.key === "ArrowUp" && (rowEls.length > 0 || orchRowEl)) {
        ev.preventDefault();
        ev.stopPropagation();
        if (rowEls.length > 0) rowEls[rowEls.length - 1]?.row.focus();
        else orchRowEl?.focus();
        return;
      }
      if (ev.key === "Enter" && (rowEls.length > 0 || orchRowEl)) {
        ev.preventDefault();
        ev.stopPropagation();
        if (this.modelPopoverFilter.trim() && rowEls.length > 0) {
          const first = rowEls[0];
          if (first) {
            void this.selectModelFromPopover(sessionId, data, first.item);
          }
        } else if (orchRowEl && this.modelPopoverFilter.trim() && rowEls.length === 0) {
          orchRowEl.click();
        } else if (rowEls.length > 0) {
          const first = rowEls[0];
          if (first) {
            void this.selectModelFromPopover(sessionId, data, first.item);
          }
        } else if (orchRowEl) {
          orchRowEl.click();
        }
      }
    });

    const headerChildren: HTMLElement[] = [
      searchInput,
      this.buildModelPopoverScopeToggle(data.projectAvailable, () => {
        if (openSubmenuTarget) {
          showEffortSubmenu(openSubmenuTarget.item, openSubmenuTarget.key, openSubmenuTarget.row);
        }
      }),
    ];
    const headerRow = el("div", { className: "sag-popover-header" }, headerChildren);
    headerRow.addEventListener("mouseenter", () => {
      hideSubmenu();
    });

    scrollEl.addEventListener(
      "scroll",
      () => {
        syncOpenSubmenuPosition();
      },
      { passive: true },
    );

    renderModelRows();

    menu.appendChild(headerRow);
    menu.appendChild(orchSection);
    menu.appendChild(scrollEl);
    menu.appendChild(el("div", { className: "sag-popover-divider" }));
    const manageRow = el(
      "button",
      {
        className: "sag-popover-row",
        attrs: { type: "button", role: "menuitem" },
      },
      [el("span", { className: "sag-trigger-sub", text: "Manage Models & Providers..." })],
    );
    manageRow.addEventListener("mouseenter", () => {
      hideSubmenu();
    });
    manageRow.addEventListener("focus", () => {
      hideSubmenu();
    });
    manageRow.addEventListener("click", (ev) => {
      ev.stopPropagation();
      this.closePopover();
      this.callbacks.openDialog("providers");
    });
    menu.appendChild(manageRow);
    menu.appendChild(submenuHost);

    menu.addEventListener("keydown", (ev) => {
      if (isIMEComposing(ev)) return;
      const target = ev.target;
      if (target === searchInput) return;

      if (target instanceof HTMLButtonElement && submenuHost.contains(target)) {
        const subBtns = Array.from(
          submenuHost.querySelectorAll<HTMLButtonElement>("button.sag-popover-row"),
        );
        const subIdx = subBtns.indexOf(target);
        if (ev.key === "ArrowDown" && subBtns.length > 0) {
          ev.preventDefault();
          ev.stopPropagation();
          subBtns[(subIdx + 1) % subBtns.length]?.focus();
          return;
        }
        if (ev.key === "ArrowUp" && subBtns.length > 0) {
          ev.preventDefault();
          ev.stopPropagation();
          subBtns[(subIdx - 1 + subBtns.length) % subBtns.length]?.focus();
          return;
        }
        if (ev.key === "ArrowLeft" || ev.key === "Escape") {
          ev.preventDefault();
          ev.stopPropagation();
          const parentRow = openSubmenuTarget?.row ?? null;
          hideSubmenu();
          if (parentRow) {
            suppressSubmenuOnFocus = true;
            parentRow.focus();
            suppressSubmenuOnFocus = false;
          }
          return;
        }
        return;
      }

      const rowIdx =
        target instanceof HTMLButtonElement
          ? rowEls.findIndex((entry) => entry.row === target)
          : -1;
      if (target === orchRowEl) {
        if (ev.key === "ArrowDown") {
          ev.preventDefault();
          ev.stopPropagation();
          if (rowEls.length > 0) rowEls[0]?.row.focus();
          else manageRow.focus();
          return;
        }
        if (ev.key === "ArrowUp") {
          ev.preventDefault();
          ev.stopPropagation();
          searchInput.focus();
          return;
        }
      } else if (rowIdx >= 0) {
        const entry = rowEls[rowIdx];
        if (ev.key === "ArrowDown") {
          ev.preventDefault();
          ev.stopPropagation();
          if (rowIdx < rowEls.length - 1) {
            rowEls[rowIdx + 1]?.row.focus();
          } else {
            searchInput.focus();
          }
          return;
        }
        if (ev.key === "ArrowUp") {
          ev.preventDefault();
          ev.stopPropagation();
          if (rowIdx > 0) {
            rowEls[rowIdx - 1]?.row.focus();
          } else if (orchRowEl) {
            orchRowEl.focus();
          } else {
            searchInput.focus();
          }
          return;
        }
        if (ev.key === "ArrowRight" && entry) {
          if (submenuHost.hidden || openSubmenuTarget?.row !== entry.row) {
            showEffortSubmenu(entry.item, entry.key, entry.row);
          }
          if (!submenuHost.hidden) {
            const firstOpt = submenuHost.querySelector<HTMLButtonElement>("button.sag-popover-row");
            if (firstOpt) {
              ev.preventDefault();
              ev.stopPropagation();
              firstOpt.focus();
            }
          }
          return;
        }
        if (ev.key === "ArrowLeft" && !submenuHost.hidden) {
          ev.preventDefault();
          ev.stopPropagation();
          hideSubmenu();
          return;
        }
      } else if (target === manageRow) {
        if (ev.key === "ArrowUp") {
          ev.preventDefault();
          ev.stopPropagation();
          const last = rowEls[rowEls.length - 1];
          if (last) last.row.focus();
          else searchInput.focus();
          return;
        }
        if (ev.key === "ArrowDown") {
          ev.preventDefault();
          ev.stopPropagation();
          searchInput.focus();
          return;
        }
      }

      if (ev.key === "Escape") {
        ev.preventDefault();
        ev.stopPropagation();
        this.closePopover({ restoreFocus: true });
      }
    });

    return { menu, repositionSubmenu: syncOpenSubmenuPosition };
  }

  private async selectOrchestratorFromPopover(
    sessionId: string,
    data: ModelsListResult,
    enabled: boolean,
  ): Promise<void> {
    const scope = this.effectiveModelPopoverScope(data.projectAvailable);
    this.closePopover();
    if (!this.sessions.has(sessionId)) return;
    this.popoverScopePinnedForWs = this.currentWorkspaceKey() || "__pinned__";
    try {
      const res = await rpc.modelsSelect({
        sessionId,
        orchestrator: enabled,
        scope,
      });
      this.selectedPlanExecModel.delete(sessionId);
      const defaultMsg = res.deferred
        ? enabled
          ? "Orchestrator queued for next turn"
          : "Single-model mode queued for next turn"
        : enabled
          ? "Orchestrator auto-routing enabled"
          : "Switched to single-model mode";
      this.applySessionHandleUpdate(res.session, res.notice || defaultMsg);
      void this.refreshSessionModelsList(sessionId);
    } catch (err) {
      const live = this.sessions.get(sessionId);
      const root = live?.handle.root || this.getActiveRoot();
      const hostId = live?.handle.hostId ?? live?.handle.status.hostId ?? this.getActiveHostId();
      this.showPermissionAwareToast(`Toggle Orchestrator failed: ${formatError(err)}`, true, err, {
        root,
        hostId,
      });
    }
  }

  private async selectModelFromPopover(
    sessionId: string,
    data: ModelsListResult,
    item: ActiveModelItem,
  ): Promise<void> {
    const scope = this.effectiveModelPopoverScope(data.projectAvailable);
    this.closePopover();
    if (item.switchWarning) {
      const ok = await confirmAction({
        title: "Switch Model?",
        body: item.switchWarning,
        confirmLabel: "Switch Anyway",
      });
      if (!ok) return;
    }
    if (!this.sessions.has(sessionId)) return;
    this.popoverScopePinnedForWs = this.currentWorkspaceKey() || "__pinned__";
    try {
      const res = await rpc.modelsSelect({
        sessionId,
        providerId: item.providerId,
        model: item.model,
        scope,
      });
      this.selectedPlanExecModel.delete(sessionId);
      const label = formatProviderModelLabel(item.displayId || item.providerId, item.model);
      const toastMsg =
        res.notice || (res.deferred ? `Model ${label} queued for next turn` : undefined);
      this.applySessionHandleUpdate(res.session, toastMsg);
      void this.refreshSessionModelsList(sessionId);
    } catch (err) {
      const live = this.sessions.get(sessionId);
      const root = live?.handle.root || this.getActiveRoot();
      const hostId = live?.handle.hostId ?? live?.handle.status.hostId ?? this.getActiveHostId();
      this.showPermissionAwareToast(`Switch model failed: ${formatError(err)}`, true, err, {
        root,
        hostId,
      });
    }
  }

  private async selectEffortFromPopover(
    sessionId: string,
    data: ModelsListResult,
    item: ActiveModelItem,
    effort: string,
  ): Promise<void> {
    const curSession = this.sessions.get(sessionId);
    if (!curSession) {
      this.closePopover();
      return;
    }
    const isCurrent = isEffectivePopoverModel(data, curSession.handle.status, item);
    const scope = this.effectiveModelPopoverScope(data.projectAvailable);
    this.closePopover();
    if (!isCurrent && item.switchWarning) {
      const ok = await confirmAction({
        title: "Switch Model?",
        body: item.switchWarning,
        confirmLabel: "Switch Anyway",
      });
      if (!ok) return;
    }
    if (!this.sessions.has(sessionId)) return;
    this.popoverScopePinnedForWs = this.currentWorkspaceKey() || "__pinned__";
    try {
      let deferred = false;
      if (!isCurrent) {
        const sel = await rpc.modelsSelect({
          sessionId,
          providerId: item.providerId,
          model: item.model,
          scope,
        });
        deferred = deferred || Boolean(sel.deferred);
        this.selectedPlanExecModel.delete(sessionId);
        const cur = this.sessions.get(sessionId);
        if (cur) {
          cur.handle = { ...sel.session, status: { ...sel.session.status } };
        }
      }
      await rpc.modelsSetting({
        sessionId,
        providerId: item.providerId,
        model: item.model,
        scope,
        key: "reasoningEffort",
        value: effort,
        clear: effort === "",
      });
      const snap = await rpc.sessionSnapshotOpts(sessionId, 0, true);
      deferred =
        deferred ||
        snap.session.status.pending?.reasoningEffort !== undefined ||
        Boolean(snap.session.status.pending?.model);
      const live = this.sessions.get(sessionId);
      if (live) {
        applyStatusSnapshot(live, snap);
        this.scheduleRender();
      }
      if (deferred) {
        const effLabel = effort ? formatEffortLabel(effort) : "Default";
        this.showToast(`Reasoning effort (${effLabel}) queued for next turn`);
      }
      void this.refreshSessionModelsList(sessionId);
    } catch (err) {
      const live = this.sessions.get(sessionId);
      const root = live?.handle.root || this.getActiveRoot();
      const hostId = live?.handle.hostId ?? live?.handle.status.hostId ?? this.getActiveHostId();
      this.showPermissionAwareToast(`Set reasoning effort failed: ${formatError(err)}`, true, err, {
        root,
        hostId,
      });
    }
  }

  private buildPromptPopoverMenu(sessionId: string): {
    menu: HTMLElement;
    repositionSubmenu: (() => void) | null;
  } {
    const menu = el("div", {
      className: "sag-popover-menu",
      attrs: { role: "menu", "aria-label": "Select system prompt" },
    });
    const data = this.popoverPromptsData;
    if (!data) {
      menu.appendChild(
        el("div", { className: "sag-popover-heading", text: "Loading prompts..." }),
      );
      return { menu, repositionSubmenu: null };
    }

    const submenuHost = el("div", { className: "sag-popover-submenu" });
    submenuHost.hidden = true;
    const scrollEl = el("div", { className: "sag-popover-scroll" });
    const initialSession = this.sessions.get(sessionId);
    const currentId = initialSession
      ? resolveEffectivePromptPopoverId(data, initialSession.handle.status)
      : (data.currentId ?? "").trim();
    const groups = groupPromptPresets(data.presets);
    const rowEls: Array<{
      personality: string;
      group: (typeof groups)[number];
      row: HTMLButtonElement;
    }> = [];
    const mainRows: HTMLButtonElement[] = [];
    let openRowEl: HTMLButtonElement | null = null;
    let suppressSubmenuOnFocus = false;

    const hideSubmenu = (): void => {
      openRowEl = null;
      submenuHost.hidden = true;
      for (const r of rowEls) {
        r.row.classList.remove("sag-popover-row-open");
      }
    };

    const syncOpenSubmenuPosition = (): void => {
      if (!openRowEl || submenuHost.hidden) return;
      const scrollRect = scrollEl.getBoundingClientRect();
      const rowRect = openRowEl.getBoundingClientRect();
      if (rowRect.bottom <= scrollRect.top || rowRect.top >= scrollRect.bottom) {
        hideSubmenu();
      } else {
        this.positionPopoverSubmenu(menu, submenuHost, openRowEl);
      }
    };

    const showVariantSubmenu = (
      group: (typeof groups)[number],
      rowEl: HTMLButtonElement,
    ): void => {
      const liveSession = this.sessions.get(sessionId);
      const activeId = liveSession
        ? resolveEffectivePromptPopoverId(data, liveSession.handle.status)
        : currentId;
      for (const r of rowEls) {
        r.row.classList.toggle("sag-popover-row-open", r.personality === group.personality);
      }
      openRowEl = rowEl;
      clearNode(submenuHost);
      submenuHost.hidden = false;
      submenuHost.appendChild(
        el("div", { className: "sag-popover-heading", text: "Prompt size" }),
      );

      const variants: Array<{ label: string; id: string }> = [
        { label: "Normal", id: group.normalId },
        { label: "Lite", id: group.liteId },
      ].filter((v) => v.id !== "");

      for (const v of variants) {
        const selected = activeId.toLowerCase() === v.id.toLowerCase();
        const optBtn = el(
          "button",
          {
            className: "sag-popover-row",
            attrs: {
              type: "button",
              role: "menuitemradio",
              "aria-checked": selected ? "true" : "false",
            },
          },
          [
            el("span", { text: v.label }),
            ...(selected
              ? [el("span", { className: "sag-popover-check", text: "✓" })]
              : []),
          ],
        );
        optBtn.addEventListener("click", (ev) => {
          ev.stopPropagation();
          void this.selectPromptFromPopover(sessionId, data, v.id);
        });
        submenuHost.appendChild(optBtn);
      }
      this.positionPopoverSubmenu(menu, submenuHost, rowEl);
    };

    const ownerBadgeText = data.chatId
      ? "Chat"
      : data.projectId
        ? "Project"
        : data.globalId
          ? "Global"
          : "Default";
    const hasOverrideForScope = (sc: "chat" | "project" | "global"): boolean =>
      sc === "chat"
        ? Boolean(data.chatId)
        : sc === "project"
          ? Boolean(data.projectId)
          : Boolean(data.globalId);

    const resetLabelSpan = el("span", {
      className: "sag-trigger-sub",
      text: promptResetLabelForScope(this.effectivePromptPopoverScope(data.projectAvailable)),
    });
    const resetRow = el(
      "button",
      {
        className: "sag-popover-row",
        attrs: { type: "button", role: "menuitem" },
      },
      [resetLabelSpan],
    );
    const syncResetRow = (): void => {
      const sc = this.effectivePromptPopoverScope(data.projectAvailable);
      resetLabelSpan.textContent = promptResetLabelForScope(sc);
      const hasOverride = hasOverrideForScope(sc);
      resetRow.disabled = !hasOverride;
      resetRow.title = hasOverride
        ? `Clear the ${sc} system prompt override`
        : `No system prompt override is set in ${sc} scope`;
    };
    syncResetRow();

    const headerRow = el("div", { className: "sag-popover-header" }, [
      el("span", { className: "sag-popover-heading p-0", text: "Scope" }),
      this.buildPromptPopoverScopeToggle(data.projectAvailable, () => {
        syncResetRow();
      }),
    ]);
    headerRow.addEventListener("mouseenter", () => {
      hideSubmenu();
    });
    menu.appendChild(headerRow);

    for (const g of groups) {
      const isNormal = currentId.toLowerCase() === g.normalId.toLowerCase();
      const isLite = currentId.toLowerCase() === g.liteId.toLowerCase();
      const isActive = isNormal || isLite;

      const mainParts: HTMLElement[] = [
        el("span", { className: "sag-popover-row-label", text: g.label }),
      ];
      if (isLite) {
        mainParts.push(el("span", { className: "sag-trigger-sub", text: "Lite" }));
      } else if (isNormal) {
        mainParts.push(el("span", { className: "sag-trigger-sub", text: "Normal" }));
      }

      const metaParts: HTMLElement[] = [];
      if (isActive) {
        metaParts.push(el("span", { className: "sag-trigger-sub", text: ownerBadgeText }));
        metaParts.push(el("span", { className: "sag-popover-check", text: "✓" }));
      }
      metaParts.push(el("span", { text: "›", attrs: { "aria-hidden": "true" } }));

      const row = el(
        "button",
        {
          className: "sag-popover-row",
          attrs: { type: "button", role: "menuitem" },
        },
        [
          el("span", { className: "sag-popover-row-main" }, mainParts),
          el("span", { className: "sag-popover-row-meta" }, metaParts),
        ],
      );
      row.addEventListener("mouseenter", () => {
        showVariantSubmenu(g, row);
      });
      row.addEventListener("focus", () => {
        if (!suppressSubmenuOnFocus) {
          showVariantSubmenu(g, row);
        }
      });
      row.addEventListener("click", (ev) => {
        ev.stopPropagation();
        const liveSession = this.sessions.get(sessionId);
        const activeId = liveSession
          ? resolveEffectivePromptPopoverId(data, liveSession.handle.status)
          : currentId;
        const preferLite = activeId.toLowerCase() === g.liteId.toLowerCase();
        const targetId = preferLite ? g.liteId : g.normalId || g.liteId;
        if (targetId) {
          void this.selectPromptFromPopover(sessionId, data, targetId);
        }
      });
      rowEls.push({ personality: g.personality, group: g, row });
      mainRows.push(row);
      scrollEl.appendChild(row);
    }

    if (data.customNames.length > 0) {
      scrollEl.appendChild(el("div", { className: "sag-popover-divider" }));
      scrollEl.appendChild(
        el("div", { className: "sag-popover-heading", text: "Custom prompts" }),
      );
      for (const cname of data.customNames) {
        const isActive = currentId === cname;
        const row = el(
          "button",
          {
            className: "sag-popover-row",
            attrs: { type: "button", role: "menuitem" },
          },
          [
            el("span", { className: "sag-popover-row-label", text: cname }),
            ...(isActive
              ? [
                  el("span", { className: "sag-popover-row-meta" }, [
                    el("span", { className: "sag-trigger-sub", text: ownerBadgeText }),
                    el("span", { className: "sag-popover-check", text: "✓" }),
                  ]),
                ]
              : []),
          ],
        );
        row.addEventListener("mouseenter", () => {
          hideSubmenu();
        });
        row.addEventListener("focus", () => {
          hideSubmenu();
        });
        row.addEventListener("click", (ev) => {
          ev.stopPropagation();
          void this.selectPromptFromPopover(sessionId, data, cname);
        });
        mainRows.push(row);
        scrollEl.appendChild(row);
      }
    }

    scrollEl.addEventListener(
      "scroll",
      () => {
        syncOpenSubmenuPosition();
      },
      { passive: true },
    );

    menu.appendChild(scrollEl);
    menu.appendChild(el("div", { className: "sag-popover-divider" }));

    resetRow.addEventListener("mouseenter", () => {
      hideSubmenu();
    });
    resetRow.addEventListener("focus", () => {
      hideSubmenu();
    });
    resetRow.addEventListener("click", (ev) => {
      ev.stopPropagation();
      void this.selectPromptFromPopover(sessionId, data, "");
    });
    mainRows.push(resetRow);
    menu.appendChild(resetRow);

    const manageRow = el(
      "button",
      {
        className: "sag-popover-row",
        attrs: { type: "button", role: "menuitem" },
      },
      [el("span", { className: "sag-trigger-sub", text: "Manage Custom Prompts..." })],
    );
    manageRow.addEventListener("mouseenter", () => {
      hideSubmenu();
    });
    manageRow.addEventListener("focus", () => {
      hideSubmenu();
    });
    manageRow.addEventListener("click", (ev) => {
      ev.stopPropagation();
      this.closePopover();
      this.callbacks.openDialog("prompts");
    });
    mainRows.push(manageRow);
    menu.appendChild(manageRow);
    menu.appendChild(submenuHost);

    menu.addEventListener("keydown", (ev) => {
      if (isIMEComposing(ev)) return;
      const target = ev.target;

      if (target instanceof HTMLButtonElement && submenuHost.contains(target)) {
        const subBtns = Array.from(
          submenuHost.querySelectorAll<HTMLButtonElement>("button.sag-popover-row"),
        );
        const subIdx = subBtns.indexOf(target);
        if (ev.key === "ArrowDown" && subBtns.length > 0) {
          ev.preventDefault();
          ev.stopPropagation();
          subBtns[(subIdx + 1) % subBtns.length]?.focus();
          return;
        }
        if (ev.key === "ArrowUp" && subBtns.length > 0) {
          ev.preventDefault();
          ev.stopPropagation();
          subBtns[(subIdx - 1 + subBtns.length) % subBtns.length]?.focus();
          return;
        }
        if (ev.key === "ArrowLeft" || ev.key === "Escape") {
          ev.preventDefault();
          ev.stopPropagation();
          const parentRow = openRowEl;
          hideSubmenu();
          if (parentRow) {
            suppressSubmenuOnFocus = true;
            parentRow.focus();
            suppressSubmenuOnFocus = false;
          }
          return;
        }
        return;
      }

      const mainIdx = target instanceof HTMLButtonElement ? mainRows.indexOf(target) : -1;
      if (mainIdx >= 0) {
        if (ev.key === "ArrowDown" && mainRows.length > 0) {
          ev.preventDefault();
          ev.stopPropagation();
          mainRows[(mainIdx + 1) % mainRows.length]?.focus();
          return;
        }
        if (ev.key === "ArrowUp" && mainRows.length > 0) {
          ev.preventDefault();
          ev.stopPropagation();
          mainRows[(mainIdx - 1 + mainRows.length) % mainRows.length]?.focus();
          return;
        }
        if (ev.key === "ArrowRight") {
          const preset = rowEls.find((entry) => entry.row === target);
          if (preset) {
            if (submenuHost.hidden || openRowEl !== preset.row) {
              showVariantSubmenu(preset.group, preset.row);
            }
            if (!submenuHost.hidden) {
              const firstOpt = submenuHost.querySelector<HTMLButtonElement>(
                "button.sag-popover-row",
              );
              if (firstOpt) {
                ev.preventDefault();
                ev.stopPropagation();
                firstOpt.focus();
              }
            }
          }
          return;
        }
        if (ev.key === "ArrowLeft" && !submenuHost.hidden) {
          ev.preventDefault();
          ev.stopPropagation();
          hideSubmenu();
          return;
        }
      } else if (ev.key === "ArrowDown" && mainRows.length > 0) {
        ev.preventDefault();
        ev.stopPropagation();
        mainRows[0]?.focus();
        return;
      }

      if (ev.key === "Escape") {
        ev.preventDefault();
        ev.stopPropagation();
        this.closePopover({ restoreFocus: true });
      }
    });

    return { menu, repositionSubmenu: syncOpenSubmenuPosition };
  }

  private async selectPromptFromPopover(
    sessionId: string,
    data: PromptsListResult,
    presetId: string,
  ): Promise<void> {
    const scope = this.effectivePromptPopoverScope(data.projectAvailable);
    this.closePopover();
    if (!this.sessions.has(sessionId)) return;
    this.popoverScopePinnedForWs = this.currentWorkspaceKey() || "__pinned__";
    try {
      const res = await rpc.promptsSelect({
        sessionId,
        presetId,
        scope,
      });
      const live = this.sessions.get(sessionId);
      if (live) {
        live.handle.status = res.status;
      }
      if (res.deferred) {
        this.showToast(res.info || "System prompt queued for next turn");
      } else if (presetId === "" && res.info) {
        this.showToast(res.info);
      }
      this.scheduleRender();
    } catch (err) {
      const live = this.sessions.get(sessionId);
      const root = live?.handle.root || this.getActiveRoot();
      const hostId = live?.handle.hostId ?? live?.handle.status.hostId ?? this.getActiveHostId();
      this.showPermissionAwareToast(`Select system prompt failed: ${formatError(err)}`, true, err, {
        root,
        hostId,
      });
    }
  }

  private composerPlaceholderFor(cur: SessionViewState | null | undefined): string {
    if (this.composerChips.length > 0) {
      const { mode, workflow } = splitChipSlots(this.composerChips);
      if (workflow?.isBang) return "Enter shell command to run...";
      if (workflow?.op === "btw") return "Ask a side question without interrupting the conversation...";
      if (workflow?.op === "proceed") return "Press Enter to execute the pending plan, or enter a plan file path...";
      if (workflow?.op.startsWith("grill")) return "Enter a topic to grill on...";
      if (workflow?.op.startsWith("goal")) return "Describe the autonomous goal objective...";
      if (workflow) return `Enter arguments for /${workflow.op}...`;
      if (mode?.modeTarget === "plan") return "Describe what to plan (or press Enter to switch to Plan mode)...";
      if (mode?.modeTarget === "ask") return "Ask a read-only question (or press Enter to switch to Ask mode)...";
      if (mode?.modeTarget === "debug") return "Describe what to debug (or press Enter to switch to Debug mode)...";
      if (mode?.modeTarget === "agent") return "Describe what to build (or press Enter to switch to Agent mode)...";
      if (mode?.modeTarget === "team-lead") return "Describe the multi-chat objective (or press Enter to switch to Team Lead mode)...";
      return "Ask or instruct using selected skills...";
    }
    if (cur?.handle.status.leasedBy?.leadBusy) {
      return "Team Lead is working — wait for pause/finish, use Ask /btw, or Detach from Team";
    }
    return cur?.handle.status.temporary
      ? "Temporary chat. Deleted when you close it."
      : "Ask Sagittarius, reference @file / @skill:, or run a /command (Enter to send, Shift+Enter for newline)";
  }

  private renderComposerChips(): void {
    clearNode(this.composerChipsEl);
    this.composerChipsEl.hidden = this.composerChips.length === 0;
    this.composerBoxEl.classList.toggle("has-chips", this.composerChips.length > 0);
    for (const chip of this.composerChips) {
      const removeBtn = el("button", {
        className: "sag-slash-chip-remove",
        text: "×",
        attrs: {
          type: "button",
          "aria-label": `Remove ${chip.label}`,
          title: `Remove ${chip.label}`,
        },
      });
      removeBtn.addEventListener("click", (ev) => {
        ev.stopPropagation();
        this.composerChips = removeComposerChip(this.composerChips, chip.id);
        if (this.activeSessionId) {
          this.sessionComposerChips.set(this.activeSessionId, [...this.composerChips]);
        }
        this.renderComposerChips();
        this.noteActiveComposerChanged();
        this.composerInput.focus();
      });

      const pill = el(
        "span",
        {
          className: `sag-slash-chip is-${chip.kind}${chip.modeTarget ? ` is-mode-${chip.modeTarget}` : ""}`,
          attrs: { role: "listitem" },
        },
        [
          createSlashIconSvg(chip.icon, "sag-slash-chip-icon"),
          el("span", { className: "sag-slash-chip-label", text: chip.label }),
          removeBtn,
        ],
      );
      this.composerChipsEl.appendChild(pill);
    }
    this.composerInput.placeholder = this.composerPlaceholderFor(this.getActiveSession());
    this.renderComposerControls();
  }

  private clearComposerChips(sessionId?: string): void {
    this.composerChips = [];
    const sid = sessionId ?? this.activeSessionId;
    if (sid) {
      this.sessionComposerChips.set(sid, []);
    }
    this.renderComposerChips();
  }

  private onComposerInput(opts?: { preserveSlashSelection?: boolean }): void {
    const cur = this.getActiveSession();
    if (!cur) {
      this.hideCompletions();
      return;
    }
    const val = this.composerInput.value;
    const cursor = this.composerInput.selectionStart ?? val.length;
    const selEnd = this.composerInput.selectionEnd ?? cursor;
    const trimmed = val.trimStart();
    const startsWithBtw = trimmed.startsWith("/btw");
    if (startsWithBtw !== this.lastComposerStartsWithBtw) {
      this.lastComposerStartsWithBtw = startsWithBtw;
      this.renderComposerControls();
    }
    const beforeCursor = val.slice(0, cursor);
    const hasAtMention = cursor === selEnd && /(?:^|\s)@[^\s]*$/.test(beforeCursor);

    if (!hasAtMention) {
      const trigger = extractSlashTrigger(val, cursor, selEnd, this.composerChips);
      if (!trigger) {
        this.hideCompletions();
        return;
      }

      if (
        trigger.scope === "leading" &&
        shouldFallThroughToArgCompletion(trigger.raw, this.operations)
      ) {
        this.slashTrigger = null;
      } else {
        const items = rankSlashPopupItems(
          trigger.raw,
          this.operations,
          this.sessionSkills,
          this.sessionSkillsEnabled,
          this.composerChips,
          14,
          trigger.scope,
        );
        if (items.length > 0) {
          const prevSelectedId =
            opts?.preserveSlashSelection &&
            this.completionMode === "slash" &&
            !this.completionsEl.hidden
              ? (this.slashPopupItems[this.completionIndex]?.id ?? null)
              : null;
          const nextIndex =
            opts?.preserveSlashSelection &&
            this.completionMode === "slash" &&
            !this.completionsEl.hidden
              ? reconcileSlashPopupSelection(prevSelectedId, this.completionIndex, items, 14)
              : 0;
          this.completeSeq++; // cancel any in-flight RPC completion
          this.slashTrigger = trigger;
          this.completionMode = "slash";
          this.slashPopupItems = items;
          this.completions = [];
          this.completionIndex = nextIndex;
          this.renderCompletions();
          return;
        }
        // Only fall back to daemon arg completion for leading multi-token commands
        // (e.g. "/theme ", "/chat resume ").
        if (trigger.scope !== "leading" || !trigger.raw.includes(" ")) {
          this.hideCompletions();
          return;
        }
        this.slashTrigger = null;
      }
    } else {
      this.slashTrigger = null;
    }

    const reqSeq = ++this.completeSeq;
    void rpc
      .complete(cur.handle.sessionId, val, cursor)
      .then((res) => {
        if (reqSeq !== this.completeSeq || cur.handle.sessionId !== this.activeSessionId) return;
        this.completionMode = "at";
        this.slashPopupItems = [];
        this.completions = res.items ?? [];
        this.completionReplaceFrom = res.replaceFrom ?? 0;
        this.completionIndex = 0;
        this.renderCompletions();
      })
      .catch(() => {
        if (reqSeq === this.completeSeq) {
          this.hideCompletions();
        }
      });
  }

  private renderCompletions(): void {
    clearNode(this.completionsEl);
    if (this.completionMode === "slash") {
      if (this.slashPopupItems.length === 0) {
        this.completionsEl.hidden = true;
        return;
      }
      this.completionsEl.hidden = false;
      const visible = this.slashPopupItems.slice(0, 14);
      let selectedBtn: HTMLButtonElement | null = null;
      for (let idx = 0; idx < visible.length; idx++) {
        const item = visible[idx];
        if (!item) continue;
        const selected = idx === this.completionIndex;
        const nameEl = el("span", { className: "sag-comp-name" });
        appendHighlightedText(nameEl, item.label, item.nameMatch);

        const descEl = el("span", { className: "sag-comp-desc" });
        appendDescSnippet(descEl, item.descSnippet);

        const b = el(
          "button",
          {
            className: "sag-completion-item sag-comp-row",
            attrs: {
              type: "button",
              role: "option",
              "aria-selected": selected ? "true" : "false",
            },
          },
          [
            createSlashIconSvg(item.icon, "sag-comp-icon"),
            nameEl,
            descEl,
          ],
        );
        b.addEventListener("mousedown", (ev) => {
          ev.preventDefault();
        });
        b.addEventListener("click", () => {
          this.acceptCompletion(idx);
        });
        this.completionsEl.appendChild(b);
        if (selected) {
          selectedBtn = b;
        }
      }
      selectedBtn?.scrollIntoView({ block: "nearest" });
      return;
    }

    if (this.completions.length === 0) {
      this.completionsEl.hidden = true;
      return;
    }
    this.completionsEl.hidden = false;
    const visible = this.completions.slice(0, 14);
    let selectedBtn: HTMLButtonElement | null = null;
    for (let idx = 0; idx < visible.length; idx++) {
      const item = visible[idx];
      if (!item) continue;
      const selected = idx === this.completionIndex;
      const b = el(
        "button",
        {
          className:
            "sag-completion-item d-flex justify-content-between align-items-center gap-3",
          attrs: {
            type: "button",
            role: "option",
            "aria-selected": selected ? "true" : "false",
          },
        },
        [
          el("code", { className: "text-info", text: item.label }),
          el("span", {
            className: "small text-secondary text-truncate",
            text: item.description ?? "",
          }),
        ],
      );
      b.addEventListener("mousedown", (ev) => {
        ev.preventDefault();
      });
      b.addEventListener("click", () => {
        this.acceptCompletion(idx);
      });
      this.completionsEl.appendChild(b);
      if (selected) {
        selectedBtn = b;
      }
    }
    selectedBtn?.scrollIntoView({ block: "nearest" });
  }

  private updateCompletionSelection(): void {
    const children = this.completionsEl.children;
    let selectedEl: HTMLElement | null = null;
    for (let i = 0; i < children.length; i++) {
      const child = children[i];
      if (!(child instanceof HTMLElement)) continue;
      const selected = i === this.completionIndex;
      child.setAttribute("aria-selected", selected ? "true" : "false");
      if (selected) {
        selectedEl = child;
      }
    }
    selectedEl?.scrollIntoView({ block: "nearest" });
  }

  private hideCompletions(): void {
    this.completions = [];
    this.slashPopupItems = [];
    this.slashTrigger = null;
    this.completionsEl.hidden = true;
  }

  private checkCompletionCaretBounds(): void {
    if (this.completionsEl.hidden) return;
    const start = this.composerInput.selectionStart ?? this.composerInput.value.length;
    const end = this.composerInput.selectionEnd ?? start;
    if (start !== end) {
      this.completeSeq++;
      this.hideCompletions();
      return;
    }
    if (this.completionMode === "slash") {
      if (!this.slashTrigger || start < this.slashTrigger.start || start > this.slashTrigger.end) {
        this.completeSeq++;
        this.hideCompletions();
      }
      return;
    }
    if (start < this.completionReplaceFrom) {
      this.completeSeq++;
      this.hideCompletions();
    }
  }

  private activeInputHistory(): InputHistory {
    const sid = this.activeSessionId;
    if (!sid) return this.fallbackInputHistory;
    let hist = this.sessionInputHistory.get(sid);
    if (!hist) {
      hist = new InputHistory();
      this.sessionInputHistory.set(sid, hist);
    }
    return hist;
  }

  private acceptCompletion(idx: number, mode: "execute" | "complete" = "execute"): void {
    if (this.completionMode === "slash") {
      const item = this.slashPopupItems[idx];
      const trigger = this.slashTrigger;
      if (!item) return;
      this.hideCompletions();
      if (item.behavior === "immediate") {
        if (mode === "complete") {
          const filled = `/${item.op}`;
          this.composerInput.value = filled;
          this.composerInput.setSelectionRange(filled.length, filled.length);
          this.syncComposerHeight();
          this.noteActiveComposerChanged();
          this.composerInput.focus();
          return;
        }
        const cur = this.getActiveSession();
        if (cur?.activeTurnId && !opAllowedMidTurn(item.op, this.operations)) {
          this.showToast(`Wait for the current turn to finish before running /${item.op}.`, true);
          return;
        }
        this.composerInput.value = "";
        this.syncComposerHeight();
        this.noteActiveComposerChanged();
        this.composerInput.focus();
        void this.invokeSlashOp(item.op, "");
        return;
      }

      const chip = popupItemToChip(item);
      this.composerChips = addComposerChip(this.composerChips, chip);
      if (this.activeSessionId) {
        this.sessionComposerChips.set(this.activeSessionId, [...this.composerChips]);
      }
      const spliced = trigger
        ? spliceSlashTrigger(this.composerInput.value, trigger)
        : { value: "", cursor: 0 };
      this.composerInput.value = spliced.value;
      this.composerInput.setSelectionRange(spliced.cursor, spliced.cursor);
      this.renderComposerChips();
      this.syncComposerHeight();
      this.noteActiveComposerChanged();
      this.composerInput.focus();
      return;
    }

    const item = this.completions[idx];
    if (!item) return;
    const val = this.composerInput.value;
    const cursor = this.composerInput.selectionStart ?? val.length;
    if (cursor < this.completionReplaceFrom) {
      this.hideCompletions();
      return;
    }
    const prefix = val.slice(0, this.completionReplaceFrom);
    const suffix = val.slice(cursor);
    const insert = item.insert + (item.appendSpace ? " " : "");
    this.composerInput.value = prefix + insert + suffix;
    const newPos = (prefix + insert).length;
    this.composerInput.setSelectionRange(newPos, newPos);
    this.composerInput.focus();
    this.syncComposerHeight();
    this.noteActiveComposerChanged();
    this.hideCompletions();
  }

  private onComposerKeyDown(ev: KeyboardEvent): void {
    if (isIMEComposing(ev)) return;
    const activeCount =
      this.completionMode === "slash" ? this.slashPopupItems.length : this.completions.length;
    if (!this.completionsEl.hidden && activeCount > 0) {
      const visibleCount = Math.min(14, activeCount);
      if (ev.key === "ArrowDown") {
        ev.preventDefault();
        this.completionIndex = (this.completionIndex + 1) % visibleCount;
        this.updateCompletionSelection();
        return;
      }
      if (ev.key === "ArrowUp") {
        ev.preventDefault();
        this.completionIndex =
          (this.completionIndex - 1 + visibleCount) % visibleCount;
        this.updateCompletionSelection();
        return;
      }
      if (ev.key === "Tab") {
        ev.preventDefault();
        this.acceptCompletion(this.completionIndex, "complete");
        return;
      }
      if (ev.key === "Enter" && !ev.shiftKey) {
        ev.preventDefault();
        this.acceptCompletion(this.completionIndex, "execute");
        return;
      }
      if (ev.key === "Escape") {
        ev.preventDefault();
        this.hideCompletions();
        return;
      }
    }

    if (!ev.metaKey && !ev.ctrlKey && !ev.altKey && !ev.shiftKey) {
      const val = this.composerInput.value;
      const start = this.composerInput.selectionStart ?? 0;
      const end = this.composerInput.selectionEnd ?? 0;
      if (
        ev.key === "Backspace" &&
        start === 0 &&
        end === 0 &&
        this.composerChips.length > 0
      ) {
        ev.preventDefault();
        this.composerChips = this.composerChips.slice(0, -1);
        if (this.activeSessionId) {
          this.sessionComposerChips.set(this.activeSessionId, [...this.composerChips]);
        }
        this.renderComposerChips();
        this.noteActiveComposerChanged();
        return;
      }
      if (ev.key === "ArrowUp") {
        if (shouldNavigateHistoryUp(start, end)) {
          const cur = this.getActiveSession();
          if (val === "" && this.composerChips.length === 0 && cur && cur.queued.length > 0) {
            ev.preventDefault();
            this.editQueued(cur);
            return;
          }
          if (this.composerChips.length === 0) {
            const prev = this.activeInputHistory().up(val);
            if (prev !== null) {
              ev.preventDefault();
              this.composerInput.value = prev;
              const pos = historyCursorOffset("up", prev);
              this.composerInput.setSelectionRange(pos, pos);
              this.syncComposerHeight();
              this.noteActiveComposerChanged();
              return;
            }
          }
        } else if (start === end) {
          // Cross-platform fallback for Windows WebView2 / Linux where ArrowUp on
          // visual row 0 leaves the caret unchanged instead of jumping to offset 0.
          window.setTimeout(() => {
            if (
              document.activeElement === this.composerInput &&
              this.composerInput.value === val &&
              this.composerInput.selectionStart === start &&
              this.composerInput.selectionEnd === end
            ) {
              this.composerInput.setSelectionRange(0, 0);
            }
          }, 0);
        }
      }
      if (ev.key === "ArrowDown") {
        if (shouldNavigateHistoryDown(val.length, start, end)) {
          if (this.composerChips.length === 0) {
            const next = this.activeInputHistory().down(val);
            if (next !== null) {
              ev.preventDefault();
              this.composerInput.value = next;
              const pos = historyCursorOffset("down", next);
              this.composerInput.setSelectionRange(pos, pos);
              this.syncComposerHeight();
              this.noteActiveComposerChanged();
              return;
            }
          }
        } else if (start === end) {
          // Cross-platform fallback for Windows WebView2 / Linux where ArrowDown on
          // the last visual row leaves the caret unchanged instead of jumping to end.
          window.setTimeout(() => {
            if (
              document.activeElement === this.composerInput &&
              this.composerInput.value === val &&
              this.composerInput.selectionStart === start &&
              this.composerInput.selectionEnd === end
            ) {
              this.composerInput.setSelectionRange(val.length, val.length);
            }
          }, 0);
        }
      }
    }

    const cur = this.getActiveSession();
    const pending = cur ? pendingPlanItem(cur.items) : null;
    if (
      cur &&
      pending?.kind === "plan" &&
      this.composerChips.length === 0 &&
      shouldShortcutProceed(
        ev,
        this.isMac,
        this.composerInput.value,
        true,
        this.effectivePlanBusyId(cur),
      )
    ) {
      ev.preventDefault();
      void this.respondToPlan(cur.handle.sessionId, pending.plan.path, "proceed");
      return;
    }

    if (ev.key === "Enter" && !ev.shiftKey) {
      ev.preventDefault();
      void this.submitComposer();
    }
  }

  private onOpenAttachModal(): void {
    if (this.activeAttachModal?.isOpen()) {
      return;
    }
    this.activeAttachModal = openAttachModal({
      onBrowse: () => this.pickNativeAttachments(),
      onBrowserFiles: (files) => this.attachBrowserFiles(files),
    });
  }

  private syncActiveAttachedImages(): void {
    if (!this.activeSessionId) return;
    if (this.attachedImages.length > 0) {
      this.sessionAttachedImages.set(this.activeSessionId, [...this.attachedImages]);
    } else {
      this.sessionAttachedImages.delete(this.activeSessionId);
    }
  }

  private async pickNativeAttachments(): Promise<AttachModalOutcome> {
    try {
      const picked = await rpc.pickPromptAttachments();
      if (picked && picked.length > 0) {
        this.attachedImages.push(...picked);
        this.syncActiveAttachedImages();
        this.renderComposerControls();
        return { attached: true };
      }
      return { attached: false };
    } catch (err) {
      const msg = formatError(err);
      if (!this.activeAttachModal?.isOpen()) {
        this.showToast(msg, true);
      }
      return { attached: false, error: msg };
    }
  }

  private onComposerPaste(ev: ClipboardEvent): void {
    const pastedFiles = extractClipboardFiles(ev.clipboardData);
    if (pastedFiles.length > 0) {
      ev.preventDefault();
      void this.attachBrowserFiles(pastedFiles);
      return;
    }
    // ui.escapeAtOnPaste: pasted logs and emails often contain "@" that would
    // otherwise expand as @file mentions (TUI pastebuffer.go parity).
    const text = ev.clipboardData?.getData("text/plain") ?? "";
    if (this.escapeAtOnPaste && text.includes("@")) {
      ev.preventDefault();
      const ta = this.composerInput;
      ta.setRangeText(
        escapeAtSymbols(text),
        ta.selectionStart ?? ta.value.length,
        ta.selectionEnd ?? ta.value.length,
        "end",
      );
      ta.dispatchEvent(new Event("input"));
    }
  }

  private async attachBrowserFiles(files: FileList | File[]): Promise<AttachModalOutcome> {
    let added = 0;
    const errors: string[] = [];
    for (const f of Array.from(files)) {
      const res = await browserFileToContentBlock(f);
      if (!res.ok) {
        errors.push(res.error);
        if (!this.activeAttachModal?.isOpen()) {
          this.showToast(res.error, true);
        }
        continue;
      }
      this.attachedImages.push(res.block);
      added++;
    }
    if (added > 0) {
      this.syncActiveAttachedImages();
      this.renderComposerControls();
    }
    return {
      attached: added > 0,
      ...(errors.length > 0 ? { error: errors.join(" ") } : {}),
    };
  }

  private async submitComposer(): Promise<void> {
    if (this.submittingComposer) return;
    const cur = this.getActiveSession();
    if (!cur) return;

    const raw = this.composerInput.value;
    const trimmed = raw.trim();
    const activeChips = [...this.composerChips];
    if (!trimmed && this.attachedImages.length === 0 && activeChips.length === 0) return;

    let effectiveChips = activeChips;
    let effectiveRaw = raw;
    if (effectiveChips.length === 0 && trimmed.startsWith("/")) {
      const leadingChain = extractLeadingSlashChain(
        raw,
        this.operations,
        this.sessionSkills,
        this.sessionSkillsEnabled,
      );
      if (leadingChain) {
        effectiveChips = leadingChain.chips;
        effectiveRaw = leadingChain.restText;
      }
    }

    if (cur.handle.status.leasedBy?.leadBusy) {
      let busyMemberAllowed = false;
      if (effectiveChips.length > 0) {
        const slots = splitChipSlots(effectiveChips);
        busyMemberAllowed = slots.mode === null && slots.workflow?.op === "btw";
      } else {
        const isBtw = this.hasBtwComposerIntent();
        const firstToken = trimmed.startsWith("/") ? trimmed.slice(1).split(/\s+/)[0]?.toLowerCase() ?? "" : "";
        busyMemberAllowed =
          isBtw ||
          firstToken === "takeover" ||
          firstToken === "team" ||
          firstToken === "model" ||
          firstToken === "models" ||
          firstToken === "orchestrator" ||
          firstToken === "modes" ||
          firstToken === "subagents" ||
          firstToken === "reasoning" ||
          firstToken === "thinking" ||
          firstToken === "system-prompt" ||
          firstToken === "yolo" ||
          firstToken === "tools" ||
          firstToken === "providers" ||
          firstToken === "settings" ||
          firstToken === "stats" ||
          firstToken === "diff" ||
          firstToken === "copy" ||
          firstToken === "help";
      }
      if (!busyMemberAllowed) {
        this.showToast("Team Lead is actively working. Wait for pause/finish, use /btw, or click Detach from Team.");
        return;
      }
    }

    this.submittingComposer = true;
    try {
      this.hideCompletions();
      if (trimmed) {
        this.activeInputHistory().record(trimmed);
      }

      // Inline command and skill chips (or peeled leading chains) route here.
      if (effectiveChips.length > 0) {
        const sub = buildChipSubmission(effectiveChips, effectiveRaw, this.attachedImages.length > 0);
        if (sub.kind === "empty") return;
        if (sub.kind === "error") {
          this.showToast(sub.message);
          return;
        }
        if (sub.kind === "mode_only") {
          this.clearComposerChips(cur.handle.sessionId);
          this.composerInput.value = "";
          this.syncComposerHeight();
          this.noteActiveComposerChanged();
          await this.invokeSlashOp("mode", sub.modeTarget);
          return;
        }
        if (sub.kind === "mode_and_prompt") {
          const effectiveMode = (cur.handle.status.pending?.mode || cur.handle.mode).toLowerCase();
          if (effectiveMode !== sub.modeTarget) {
            const switched = await this.invokeSlashOp("mode", sub.modeTarget);
            if (!switched) {
              return;
            }
          }
          const imgs = [...this.attachedImages];
          this.clearComposerChips(cur.handle.sessionId);
          this.composerInput.value = "";
          this.attachedImages = [];
          this.syncActiveAttachedImages();
          this.syncComposerHeight();
          this.sessionComposerText.set(cur.handle.sessionId, "");
          if (cur.activeTurnId || cur.pendingOpLabel) {
            cur.queued.push({ text: sub.text, images: imgs });
            this.scheduleComposerDraftSync(cur.handle.sessionId);
            this.renderComposerControls();
            return;
          }
          this.scheduleComposerDraftSync(cur.handle.sessionId);
          await this.sendPrompt(cur, { text: sub.text, images: imgs }, sub.text);
          return;
        }
        if (sub.kind === "mode_and_slash_op") {
          const pending = sub.op === "proceed" && sub.args === "" ? pendingPlanItem(cur.items) : null;
          if (pending?.kind === "plan") {
            if (cur.activeTurnId || this.planRespondInFlight.has(cur.handle.sessionId)) {
              if (cur.activeTurnId) {
                this.showToast("Wait for the current turn to finish before responding to the plan.", true);
              }
              return;
            }
          } else if (
            cur.activeTurnId &&
            !isMidTurnModeInvoke(sub.op, sub.args) &&
            !opAllowedMidTurn(sub.op, this.operations)
          ) {
            this.showToast(`Wait for the current turn to finish before running /${sub.op}.`, true);
            return;
          }

          const effectiveMode = (cur.handle.status.pending?.mode || cur.handle.mode).toLowerCase();
          if (effectiveMode !== sub.modeTarget) {
            const switched = await this.invokeSlashOp("mode", sub.modeTarget);
            if (!switched) {
              return;
            }
          }
          if (pending?.kind === "plan") {
            this.clearComposerChips(cur.handle.sessionId);
            this.composerInput.value = "";
            this.syncComposerHeight();
            this.noteActiveComposerChanged();
            await this.respondToPlan(cur.handle.sessionId, pending.plan.path, "proceed");
            return;
          }
          const savedImgs = [...this.attachedImages];
          this.clearComposerChips(cur.handle.sessionId);
          this.composerInput.value = "";
          this.syncComposerHeight();
          this.noteActiveComposerChanged();
          const ok = await this.invokeSlashOp(sub.op, sub.args);
          if (!ok && !cur.activeTurnId && cur.handle.sessionId === this.activeSessionId) {
            if (activeChips.length > 0 && this.composerChips.length === 0) {
              this.composerChips = [...activeChips];
              this.sessionComposerChips.set(cur.handle.sessionId, [...activeChips]);
              this.renderComposerChips();
            }
            if (this.composerInput.value.trim() === "") {
              this.restoreToComposer(raw, savedImgs.length > 0 && this.attachedImages.length === 0 ? savedImgs : []);
            }
          }
          return;
        }
        if (sub.kind === "slash_op") {
          if (sub.op === "btw") {
            const imgs = [...this.attachedImages];
            this.clearComposerChips(cur.handle.sessionId);
            this.composerInput.value = "";
            this.attachedImages = [];
            this.syncActiveAttachedImages();
            this.syncComposerHeight();
            this.sessionComposerText.set(cur.handle.sessionId, "");
            this.scheduleComposerDraftSync(cur.handle.sessionId);
            this.renderComposerControls();
            const ok = await this.handleBtwSubmission(cur, sub.args, imgs);
            if (!ok && cur.handle.sessionId === this.activeSessionId) {
              if (activeChips.length > 0) {
                this.composerChips = [...activeChips];
                this.sessionComposerChips.set(cur.handle.sessionId, [...activeChips]);
                this.renderComposerChips();
              }
              this.restoreToComposer(raw, imgs);
            }
            return;
          }
          if (sub.op === "proceed" && sub.args === "") {
            const pending = pendingPlanItem(cur.items);
            if (pending?.kind === "plan") {
              if (cur.activeTurnId || this.planRespondInFlight.has(cur.handle.sessionId)) {
                if (cur.activeTurnId) {
                  this.showToast("Wait for the current turn to finish before responding to the plan.", true);
                }
                return;
              }
              this.clearComposerChips(cur.handle.sessionId);
              this.composerInput.value = "";
              this.syncComposerHeight();
              this.noteActiveComposerChanged();
              await this.respondToPlan(cur.handle.sessionId, pending.plan.path, "proceed");
              return;
            }
          }
          if (
            cur.activeTurnId &&
            !isMidTurnModeInvoke(sub.op, sub.args) &&
            !opAllowedMidTurn(sub.op, this.operations)
          ) {
            this.showToast(`Wait for the current turn to finish before running /${sub.op}.`, true);
            return;
          }
          const savedImgs = [...this.attachedImages];
          this.clearComposerChips(cur.handle.sessionId);
          this.composerInput.value = "";
          this.syncComposerHeight();
          this.noteActiveComposerChanged();
          const ok = await this.invokeSlashOp(sub.op, sub.args);
          if (!ok && !cur.activeTurnId && cur.handle.sessionId === this.activeSessionId) {
            if (activeChips.length > 0 && this.composerChips.length === 0) {
              this.composerChips = [...activeChips];
              this.sessionComposerChips.set(cur.handle.sessionId, [...activeChips]);
              this.renderComposerChips();
            }
            if (this.composerInput.value.trim() === "") {
              this.restoreToComposer(raw, savedImgs.length > 0 && this.attachedImages.length === 0 ? savedImgs : []);
            }
          }
          return;
        }
        if (sub.kind === "bang") {
          this.clearComposerChips(cur.handle.sessionId);
          this.composerInput.value = "";
          this.syncComposerHeight();
          this.sessionComposerText.set(cur.handle.sessionId, "");
          if (cur.activeTurnId || cur.pendingOpLabel) {
            cur.queued.push({ text: sub.text, images: [] });
            this.scheduleComposerDraftSync(cur.handle.sessionId);
            this.renderComposerControls();
            return;
          }
          this.scheduleComposerDraftSync(cur.handle.sessionId);
          await this.sendPrompt(cur, { text: sub.text, images: [] }, sub.text);
          return;
        }
        // Skill chips only -> normal prompt with @skill:<name> prefixes.
        const imgs = [...this.attachedImages];
        this.clearComposerChips(cur.handle.sessionId);
        this.composerInput.value = "";
        this.attachedImages = [];
        this.syncActiveAttachedImages();
        this.syncComposerHeight();
        this.sessionComposerText.set(cur.handle.sessionId, "");
        if (cur.activeTurnId || cur.pendingOpLabel) {
          cur.queued.push({ text: sub.text, images: imgs });
          this.scheduleComposerDraftSync(cur.handle.sessionId);
          this.renderComposerControls();
          return;
        }
        this.scheduleComposerDraftSync(cur.handle.sessionId);
        await this.sendPrompt(cur, { text: sub.text, images: imgs }, sub.text);
        return;
      }

      // /btw runs in an isolated Side Question tab without touching pendingOpLabel or queued prompts.
      const rawBtwMatch = /^\/btw(?:\s+([\s\S]*))?$/i.exec(trimmed);
      if (rawBtwMatch) {
        const btwArgs = (rawBtwMatch[1] ?? "").trim();
        const imgs = [...this.attachedImages];
        this.composerInput.value = "";
        this.attachedImages = [];
        this.syncActiveAttachedImages();
        this.lastComposerStartsWithBtw = false;
        this.syncComposerHeight();
        this.sessionComposerText.set(cur.handle.sessionId, "");
        this.scheduleComposerDraftSync(cur.handle.sessionId);
        this.renderComposerControls();
        const ok = await this.handleBtwSubmission(cur, btwArgs, imgs);
        if (!ok && cur.handle.sessionId === this.activeSessionId) {
          this.restoreToComposer(raw, imgs);
        }
        return;
      }

      // /run <cmd> is a bang alias (slash.IsBangInput), not a slash.Registry op.
      const runKind = classifyRunSlashInput(trimmed);
      if (runKind === "usage") {
        this.showToast("Usage: /run <command>");
        return;
      }

      // Slash commands without attached images route through ops/invoke!
      if (runKind !== "bang" && trimmed.startsWith("/") && this.attachedImages.length === 0) {
        this.composerInput.value = "";
        this.syncComposerHeight();
        const withoutSlash = trimmed.slice(1).trim();
        if (!withoutSlash) {
          this.noteActiveComposerChanged();
          return;
        }

        const match = matchSlashOp(withoutSlash, this.operations);
        if (!match) {
          this.noteActiveComposerChanged();
          return;
        }
        if (match.op === "proceed" && match.args === "") {
          const pending = pendingPlanItem(cur.items);
          if (pending?.kind === "plan") {
            if (cur.activeTurnId || this.planRespondInFlight.has(cur.handle.sessionId)) {
              this.composerInput.value = raw;
              this.syncComposerHeight();
              if (cur.activeTurnId) {
                this.showToast("Wait for the current turn to finish before responding to the plan.", true);
              }
              return;
            }
            this.noteActiveComposerChanged();
            await this.respondToPlan(cur.handle.sessionId, pending.plan.path, "proceed");
            return;
          }
        }
        if (isCanonicalMode(match.op) && (cur.activeTurnId || cur.pendingOpLabel)) {
          const targetMode = match.op.trim().toLowerCase() as CanonicalMode;
          if (match.args === "") {
            this.noteActiveComposerChanged();
            await this.invokeSlashOp("mode", targetMode);
            return;
          }
          const effectiveMode = (cur.handle.status.pending?.mode || cur.handle.mode).toLowerCase();
          if (effectiveMode !== targetMode) {
            const switched = await this.invokeSlashOp("mode", targetMode);
            if (!switched) {
              this.composerInput.value = raw;
              this.syncComposerHeight();
              return;
            }
          }
          this.sessionComposerText.set(cur.handle.sessionId, "");
          if (cur.activeTurnId || cur.pendingOpLabel) {
            cur.queued.push({ text: match.args, images: [] });
            this.scheduleComposerDraftSync(cur.handle.sessionId);
            this.renderComposerControls();
            return;
          }
          this.scheduleComposerDraftSync(cur.handle.sessionId);
          await this.sendPrompt(cur, { text: match.args, images: [] }, match.args);
          return;
        }
        if (
          cur.activeTurnId &&
          !isMidTurnModeInvoke(match.op, match.args) &&
          !opAllowedMidTurn(match.op, this.operations)
        ) {
          // The daemon refuses these mid-turn too; keep the text so the user
          // can send it once the turn ends.
          this.composerInput.value = raw;
          this.syncComposerHeight();
          this.showToast(`Wait for the current turn to finish before running /${match.op}.`, true);
          return;
        }
        this.noteActiveComposerChanged();
        await this.invokeSlashOp(match.op, match.args);
        return;
      }

      const imgs = [...this.attachedImages];
      this.composerInput.value = "";
      this.attachedImages = [];
      this.syncActiveAttachedImages();
      this.syncComposerHeight();
      this.sessionComposerText.set(cur.handle.sessionId, "");

      // Busy session: queue like the TUI does. Queued prompts are joined into
      // one follow-up turn when the current turn finishes (drainQueue).
      if (
        cur.activeTurnId ||
        cur.pendingOpLabel ||
        cur.handle.status.team?.pauseState === "pausing"
      ) {
        cur.queued.push({ text: trimmed, images: imgs });
        this.scheduleComposerDraftSync(cur.handle.sessionId);
        this.renderComposerControls();
        return;
      }

      this.scheduleComposerDraftSync(cur.handle.sessionId);
      await this.sendPrompt(cur, { text: trimmed, images: imgs }, raw);
    } finally {
      this.submittingComposer = false;
    }
  }

  /**
   * Starts a turn with an optimistic user bubble. rawComposer is the
   * untrimmed composer text to restore on failure; queued sends pass null so
   * a failed drain goes back to the front of the queue instead of clobbering
   * whatever the user is typing now.
   */
  private async sendPrompt(
    cur: SessionViewState,
    prompt: QueuedPrompt,
    rawComposer: string | null,
  ): Promise<void> {
    const blocks: ContentBlock[] = [];
    if (prompt.text) {
      blocks.push({ type: "text", text: prompt.text });
    }
    blocks.push(...prompt.images);

    const startedAtMs = Date.now();
    const userItemId = appendOptimisticUserItem(
      cur,
      prompt.text || "(attachment)",
      prompt.images.length,
    );
    cur.hostUnreachableNotice = false;
    const hostId = (cur.handle.hostId ?? cur.handle.status.hostId ?? "").trim();
    const hostSt = (cur.handle.status.hostState ?? "").trim().toLowerCase();
    const optimisticReconnect = Boolean(hostId && hostSt === "down");
    if (optimisticReconnect) {
      cur.handle.status = { ...cur.handle.status, hostState: "reconnecting" };
      cur.hostReconnectStartedAtMs = startedAtMs;
    }
    const sid = cur.handle.sessionId;
    const opLabel =
      hostId && (hostSt === "down" || isHostReconnectingState(hostSt))
        ? `Reconnecting to ${this.resolveRemoteEndpointName(cur)}…`
        : cur.handle.status.warmingUp
          ? "Connecting MCP servers…"
          : "Sending…";
    const opToken = this.beginPendingOp(cur, opLabel, startedAtMs);
    this.scheduleRender();

    const abortGen = this.currentPendingSendAbort(sid);
    let resolveAbort!: () => void;
    const abortSignal = new Promise<"aborted">((resolve) => {
      resolveAbort = () => resolve("aborted");
    });
    const inFlightEntry = {
      abortGen,
      userItemId,
      prompt,
      rawComposer,
      optimisticReconnect,
      resolveAbort,
    };
    this.inFlightPreTurnPrompt.set(sid, inFlightEntry);

    const promptPromise = rpc.prompt(sid, blocks, this.selfClientId);
    const raceResult = await Promise.race([
      promptPromise.then(
        (turnId) => ({ kind: "ok" as const, turnId }),
        (err: unknown) => ({ kind: "err" as const, err }),
      ),
      abortSignal.then(() => ({ kind: "aborted" as const })),
    ]);

    if (raceResult.kind === "aborted") {
      // cancelActiveTurn already rolled back UI and restored/requeued the prompt.
      // Attach a late handler so if the daemon RPC still yields a turnId we cancel it.
      void promptPromise.then(
        (lateTurnId) => {
          if (lateTurnId) {
            void rpc.cancel(sid, lateTurnId).catch(() => undefined);
          }
        },
        () => undefined,
      );
      return;
    }

    if (this.inFlightPreTurnPrompt.get(sid) === inFlightEntry) {
      this.inFlightPreTurnPrompt.delete(sid);
    }

    if (raceResult.kind === "ok") {
      const turnId = raceResult.turnId;
      if (this.currentPendingSendAbort(sid) !== abortGen) {
        if (turnId) {
          void rpc.cancel(sid, turnId).catch(() => undefined);
        }
        removeTranscriptItem(cur, userItemId);
        this.restoreAbortedOrFailedPrompt(cur, prompt, rawComposer);
        this.scheduleRender();
        return;
      }
      this.clearPendingOpIfCurrent(cur, opToken);
      activateTurn(cur, turnId, startedAtMs);
      this.scheduleRender();
      return;
    }

    const err = raceResult.err;
    if (this.currentPendingSendAbort(sid) !== abortGen) {
      removeTranscriptItem(cur, userItemId);
      this.restoreAbortedOrFailedPrompt(cur, prompt, rawComposer);
      this.scheduleRender();
      return;
    }
    this.clearPendingOpIfCurrent(cur, opToken);
    if (optimisticReconnect && (cur.handle.status.hostState ?? "").toLowerCase() === "reconnecting") {
      cur.handle.status = { ...cur.handle.status, hostState: "down" };
      cur.hostReconnectStartedAtMs = 0;
    }
    cur.lastTurnErrored = true;
    removeTranscriptItem(cur, userItemId);
    this.restoreAbortedOrFailedPrompt(cur, prompt, rawComposer);
    this.scheduleRender();
    const errMsg = formatError(err);
    this.showToast(
      /^cannot reach /i.test(errMsg) ? errMsg : `Prompt failed: ${errMsg}`,
      true,
    );
  }

  /**
   * Sends everything queued on a session as one turn once it is idle. Called
   * after turn_done and after local slash ops finish, mirroring the TUI's
   * flushQueue on StreamDone.
   */
  private async drainQueue(cur: SessionViewState): Promise<void> {
    const decision = resolveQueueDrain({
      queuedCount: cur.queued.length,
      busy: Boolean(cur.activeTurnId || cur.pendingOpLabel),
      leadBusy: Boolean(cur.handle.status.leasedBy?.leadBusy),
      projectLocked: Boolean(cur.handle.status.projectLockedBy),
      effectiveMode: cur.handle.status.pending?.mode || cur.handle.mode,
    });
    if (decision === "empty" || decision === "wait") return;
    if (decision === "restore") {
      this.restoreQueuedForSession(cur);
      this.showToast("Team Lead started working, so your queued message is back in the composer.");
      this.renderComposerControls();
      return;
    }
    const combined = combineQueued(cur.queued);
    cur.queued = [];
    this.scheduleComposerDraftSync(cur.handle.sessionId);
    if (!combined) return;
    await this.sendPrompt(cur, combined, null);
  }

  /**
   * Puts text and images back into the composer without losing what the
   * user already typed: existing text is kept and the restored text is
   * appended after a blank line.
   */
  private restoreToComposer(text: string, images: ContentBlock[]): void {
    const existing = this.composerInput.value;
    this.composerInput.value =
      existing.trim() && text ? `${existing}\n\n${text}` : existing.trim() ? existing : text;
    this.attachedImages.push(...images);
    this.syncActiveAttachedImages();
    const end = this.composerInput.value.length;
    this.composerInput.focus();
    this.composerInput.setSelectionRange(end, end);
    this.syncComposerHeight();
    this.noteActiveComposerChanged();
    this.renderComposerControls();
  }

  /** Moves the queue into the composer for editing (Edit button, Up key). */
  private editQueued(cur: SessionViewState): void {
    const combined = combineQueued(cur.queued);
    cur.queued = [];
    if (combined) {
      this.restoreToComposer(combined.text, combined.images);
    } else {
      this.scheduleComposerDraftSync(cur.handle.sessionId);
    }
    this.renderComposerControls();
  }

  private stashSessionComposerText(sessionId: string): void {
    if (!sessionId) return;
    const prev = this.sessionComposerText.get(sessionId) ?? "";
    const curVal = this.composerInput.value;
    this.sessionComposerText.set(sessionId, curVal);
    this.sessionComposerChips.set(sessionId, [...this.composerChips]);
    if (this.attachedImages.length > 0) {
      this.sessionAttachedImages.set(sessionId, [...this.attachedImages]);
    } else {
      this.sessionAttachedImages.delete(sessionId);
    }
    if (curVal !== prev) {
      this.scheduleComposerDraftSync(sessionId);
    }
  }

  private restoreInMemoryComposerText(prevSessionId: string, nextSessionId: string): void {
    if (prevSessionId === nextSessionId) return;
    this.closePopover();
    this.closePlanExecModelMenu();
    this.completeSeq++;
    this.hideCompletions();
    if (prevSessionId === "") {
      // Initial attach: keep anything the user already started typing or
      // attaching while the session spun up, and bind it to nextSessionId.
      if (
        this.composerInput.value !== "" ||
        this.composerChips.length > 0 ||
        this.attachedImages.length > 0
      ) {
        this.sessionComposerText.set(nextSessionId, this.composerInput.value);
        this.sessionComposerChips.set(nextSessionId, [...this.composerChips]);
        if (this.attachedImages.length > 0) {
          this.sessionAttachedImages.set(nextSessionId, [...this.attachedImages]);
        }
        this.scheduleComposerDraftSync(nextSessionId);
        return;
      }
    }
    const saved = this.sessionComposerText.get(nextSessionId) ?? "";
    this.composerInput.value = saved;
    this.composerChips = [...(this.sessionComposerChips.get(nextSessionId) ?? [])];
    this.attachedImages = [...(this.sessionAttachedImages.get(nextSessionId) ?? [])];
    this.renderComposerChips();
    this.syncComposerHeight();
  }

  private noteActiveComposerChanged(): void {
    const sid = this.activeSessionId;
    if (!sid) return;
    this.sessionComposerText.set(sid, this.composerInput.value);
    this.sessionComposerChips.set(sid, [...this.composerChips]);
    this.scheduleComposerDraftSync(sid);
  }

  private collectSessionComposerSnapshot(sessionId: string): {
    text: string;
    queue: string[];
    chips: ComposerSlashChip[];
  } {
    const text =
      sessionId === this.activeSessionId
        ? this.composerInput.value
        : (this.sessionComposerText.get(sessionId) ?? "");
    const chips =
      sessionId === this.activeSessionId
        ? [...this.composerChips]
        : [...(this.sessionComposerChips.get(sessionId) ?? [])];
    const state = this.sessions.get(sessionId);
    const queue = state
      ? state.queued
          .map((q) => q.text)
          .filter((t) => t.length > 0)
          .slice(0, MAX_COMPOSER_DRAFT_QUEUE_ITEMS)
      : [];
    return { text, queue, chips };
  }

  private isTemporarySession(sessionId: string): boolean {
    if (!sessionId) return false;
    const state = this.sessions.get(sessionId);
    if (state) {
      return Boolean(state.handle.status.temporary);
    }
    return Boolean(this.sessionSummaries.find((s) => s.sessionId === sessionId)?.temporary);
  }

  private reconcileTemporaryComposerDraft(sessionId: string, wasTemp: boolean): void {
    if (!sessionId) return;
    if (this.isTemporarySession(sessionId)) {
      if (
        !wasTemp ||
        this.composerDraftOnDisk.has(sessionId) ||
        this.composerDraftTimers.has(sessionId)
      ) {
        this.discardComposerDraft(sessionId);
      }
    } else if (wasTemp) {
      this.scheduleComposerDraftSync(sessionId);
    }
  }

  private cancelPendingComposerDraftTimers(): void {
    for (const timer of this.composerDraftTimers.values()) {
      clearTimeout(timer);
    }
    this.composerDraftTimers.clear();
  }

  private scheduleComposerDraftSync(sessionId: string): void {
    if (!sessionId) return;
    const prevTimer = this.composerDraftTimers.get(sessionId);
    if (prevTimer !== undefined) {
      clearTimeout(prevTimer);
      this.composerDraftTimers.delete(sessionId);
    }
    if (!canPersistSessionComposerDraft(this.hotExitMode, this.isTemporarySession(sessionId))) {
      if (
        this.isTemporarySession(sessionId) &&
        (this.composerDraftOnDisk.has(sessionId) || prevTimer !== undefined)
      ) {
        this.discardComposerDraft(sessionId);
      }
      this.syncUnsavedEditorCount();
      return;
    }

    const { text, queue, chips } = this.collectSessionComposerSnapshot(sessionId);
    if (text === "" && queue.length === 0 && chips.length === 0) {
      this.syncUnsavedEditorCount();
      if (this.composerDraftOnDisk.has(sessionId) || prevTimer !== undefined) {
        this.composerDraftOnDisk.delete(sessionId);
        const inFlight = this.composerDraftInFlight.get(sessionId);
        const del = async (): Promise<void> => {
          if (inFlight) {
            await inFlight.catch(() => undefined);
          }
          if (!this.isTemporarySession(sessionId)) {
            const latest = this.collectSessionComposerSnapshot(sessionId);
            if (latest.text !== "" || latest.queue.length > 0 || latest.chips.length > 0) return;
          }
          await rpc.composerDraftDelete(composerDraftKey(sessionId)).catch(() => undefined);
        };
        void del();
      }
      return;
    }

    const timer = setTimeout(() => {
      this.composerDraftTimers.delete(sessionId);
      this.syncUnsavedEditorCount();
      void this.persistComposerDraftNow(sessionId);
    }, COMPOSER_DRAFT_DEBOUNCE_MS);
    this.composerDraftTimers.set(sessionId, timer);
    this.syncUnsavedEditorCount();
  }

  private async persistComposerDraftNow(sessionId: string): Promise<void> {
    if (
      !sessionId ||
      !canPersistSessionComposerDraft(this.hotExitMode, this.isTemporarySession(sessionId))
    ) {
      if (this.isTemporarySession(sessionId) && this.composerDraftOnDisk.has(sessionId)) {
        this.discardComposerDraft(sessionId);
      }
      return;
    }
    const prevInFlight = this.composerDraftInFlight.get(sessionId);
    if (prevInFlight) {
      await prevInFlight.catch(() => undefined);
    }
    if (!canPersistSessionComposerDraft(this.hotExitMode, this.isTemporarySession(sessionId))) {
      if (this.isTemporarySession(sessionId)) {
        this.discardComposerDraft(sessionId);
      }
      return;
    }
    const { text, queue, chips } = this.collectSessionComposerSnapshot(sessionId);
    const built = buildComposerDraftRecord(
      sessionId,
      text,
      queue,
      new Date().toISOString(),
      chips,
    );
    if (built.kind === "empty") {
      if (this.composerDraftOnDisk.has(sessionId)) {
        this.composerDraftOnDisk.delete(sessionId);
        await rpc.composerDraftDelete(composerDraftKey(sessionId)).catch(() => undefined);
      }
      return;
    }
    if (built.kind === "oversize") {
      return;
    }
    const savePromise = rpc.composerDraftSave(built.record);
    this.composerDraftInFlight.set(sessionId, savePromise);
    this.composerDraftOnDisk.add(sessionId);
    try {
      await savePromise;
    } catch {
      // Non-fatal background draft persistence failure.
    } finally {
      if (this.composerDraftInFlight.get(sessionId) === savePromise) {
        this.composerDraftInFlight.delete(sessionId);
      }
    }
    if (this.isTemporarySession(sessionId)) {
      this.discardComposerDraft(sessionId);
    }
  }

  private async flushAllComposerDrafts(): Promise<void> {
    if (this.hotExitMode !== "onExit") return;
    if (this.activeSessionId) {
      this.sessionComposerText.set(this.activeSessionId, this.composerInput.value);
      this.sessionComposerChips.set(this.activeSessionId, [...this.composerChips]);
    }
    const pendingIds = new Set<string>();
    for (const sid of this.composerDraftTimers.keys()) {
      if (this.isTemporarySession(sid)) {
        this.discardComposerDraft(sid);
      } else {
        pendingIds.add(sid);
      }
    }
    if (this.activeSessionId && !this.isTemporarySession(this.activeSessionId)) {
      const snap = this.collectSessionComposerSnapshot(this.activeSessionId);
      if (snap.text !== "" || snap.queue.length > 0 || snap.chips.length > 0) {
        pendingIds.add(this.activeSessionId);
      }
    }
    this.cancelPendingComposerDraftTimers();
    this.syncUnsavedEditorCount();
    const tasks: Promise<void>[] = [];
    for (const sid of pendingIds) {
      tasks.push(this.persistComposerDraftNow(sid));
    }
    for (const inflight of this.composerDraftInFlight.values()) {
      tasks.push(inflight.catch(() => undefined));
    }
    if (tasks.length > 0) {
      await Promise.all(tasks);
    }
  }

  private discardComposerDraft(sessionId: string): void {
    if (!sessionId) return;
    const timer = this.composerDraftTimers.get(sessionId);
    if (timer !== undefined) {
      clearTimeout(timer);
      this.composerDraftTimers.delete(sessionId);
      this.syncUnsavedEditorCount();
    }
    this.composerDraftOnDisk.delete(sessionId);
    this.composerDraftRestoredSessions.delete(sessionId);
    const inFlight = this.composerDraftInFlight.get(sessionId);
    const runDelete = async (): Promise<void> => {
      if (inFlight) {
        await inFlight.catch(() => undefined);
      }
      await rpc.composerDraftDelete(composerDraftKey(sessionId)).catch(() => undefined);
    };
    void runDelete();
  }

  private async maybeRestoreComposerDraft(sessionId: string): Promise<void> {
    if (
      !sessionId ||
      !canPersistSessionComposerDraft(this.hotExitMode, this.isTemporarySession(sessionId))
    ) {
      return;
    }
    if (this.composerDraftRestoredSessions.has(sessionId)) return;
    this.composerDraftRestoredSessions.add(sessionId);

    const existingText =
      sessionId === this.activeSessionId
        ? this.composerInput.value
        : (this.sessionComposerText.get(sessionId) ?? "");
    const existingChips =
      sessionId === this.activeSessionId
        ? this.composerChips
        : (this.sessionComposerChips.get(sessionId) ?? []);
    if (existingText !== "" || existingChips.length > 0) return;

    let rec: ComposerDraftRecord | null = null;
    try {
      rec = await rpc.composerDraftLoad(composerDraftKey(sessionId));
    } catch {
      return;
    }
    if (!rec) return;
    const decoded = decodeComposerDraftText(rec.text);
    if (
      decoded.text === "" &&
      decoded.chips.length === 0 &&
      (!rec.queue || rec.queue.length === 0)
    ) {
      return;
    }
    if (!canPersistSessionComposerDraft(this.hotExitMode, this.isTemporarySession(sessionId))) {
      if (this.isTemporarySession(sessionId)) {
        this.discardComposerDraft(sessionId);
      }
      return;
    }
    const state = this.sessions.get(sessionId);
    if (!state) return;

    const liveText =
      sessionId === this.activeSessionId
        ? this.composerInput.value
        : (this.sessionComposerText.get(sessionId) ?? "");
    const liveChips =
      sessionId === this.activeSessionId
        ? this.composerChips
        : (this.sessionComposerChips.get(sessionId) ?? []);
    if (liveText !== "" || liveChips.length > 0) return;

    this.composerDraftOnDisk.add(sessionId);
    let restoredAny = false;
    if (decoded.chips.length > 0) {
      this.sessionComposerChips.set(sessionId, [...decoded.chips]);
      if (sessionId === this.activeSessionId) {
        this.composerChips = [...decoded.chips];
        this.renderComposerChips();
      }
      restoredAny = true;
    }
    if (decoded.text !== "") {
      this.sessionComposerText.set(sessionId, decoded.text);
      if (sessionId === this.activeSessionId) {
        this.composerInput.value = decoded.text;
        this.syncComposerHeight();
      }
      restoredAny = true;
    }
    if (rec.queue && rec.queue.length > 0 && state.queued.length === 0) {
      for (const item of rec.queue) {
        if (item) {
          state.queued.push({ text: item, images: [] });
          restoredAny = true;
        }
      }
    }
    if (restoredAny && sessionId === this.activeSessionId) {
      this.renderComposerControls();
      if (this.toastBannerEl.hidden || !this.toastBannerEl.classList.contains("alert-danger")) {
        this.showToast("Restored unsaved chat draft");
      }
    }
  }

  /**
   * Grows the composer with its content between COMPOSER_MIN_ROWS and
   * COMPOSER_MAX_ROWS so long prompts stay readable without a manual resize.
   */
  private syncComposerHeight(): void {
    const ta = this.composerInput;
    if (!ta) return;
    const wrap =
      this.composerBoxEl?.closest<HTMLElement>(".sag-composer-wrap") ?? this.composerBoxEl;
    const prevWrapH = wrap ? wrap.offsetHeight : 0;
    const pinnedBottom = Boolean(this.transcriptEl) && this.autoFollowBottom;
    if (wrap && prevWrapH > 0) {
      // Lock wrapper min-height across the `height: auto` measurement so the
      // transcript above does not expand and clamp scrollTop upward on 3+ lines.
      wrap.style.minHeight = `${prevWrapH}px`;
    }
    try {
      ta.style.height = "auto";
      const cs = getComputedStyle(ta);
      const lineHeight = Number.parseFloat(cs.lineHeight) || 20;
      const padding =
        (Number.parseFloat(cs.paddingTop) || 0) +
        (Number.parseFloat(cs.paddingBottom) || 0) +
        (Number.parseFloat(cs.borderTopWidth) || 0) +
        (Number.parseFloat(cs.borderBottomWidth) || 0);
      ta.style.height = `${composerHeightPx(ta.scrollHeight, lineHeight, padding)}px`;
    } finally {
      if (wrap && prevWrapH > 0) {
        wrap.style.minHeight = "";
      }
    }
    if (pinnedBottom && this.transcriptEl) {
      this.scrollTranscriptToBottom();
    }
  }

  private planDraftKey(sessionId: string, path: string): string {
    return `${sessionId}::${path}`;
  }

  private planDraftStorageKey(sessionId: string, path: string): string {
    return `sag.planDrafts.${sessionId}.${path}`;
  }

  private getPlanDrafts(sessionId: string, path: string): DraftComment[] {
    const key = this.planDraftKey(sessionId, path);
    const cached = this.planDrafts.get(key);
    if (cached) return cached;
    try {
      const raw = window.localStorage.getItem(this.planDraftStorageKey(sessionId, path));
      if (raw) {
        const parsed = JSON.parse(raw);
        if (Array.isArray(parsed)) {
          this.planDrafts.set(key, parsed as DraftComment[]);
          return parsed as DraftComment[];
        }
      }
    } catch {
      // Ignore corrupt or unavailable localStorage.
    }
    return [];
  }

  private setPlanDrafts(sessionId: string, path: string, next: DraftComment[]): void {
    const key = this.planDraftKey(sessionId, path);
    if (next.length === 0) {
      this.planDrafts.delete(key);
      try {
        window.localStorage.removeItem(this.planDraftStorageKey(sessionId, path));
      } catch {
        // Ignore storage errors.
      }
    } else {
      this.planDrafts.set(key, next);
      try {
        window.localStorage.setItem(this.planDraftStorageKey(sessionId, path), JSON.stringify(next));
      } catch {
        // Ignore storage errors.
      }
    }
    if (sessionId === this.activeSessionId) {
      this.scheduleRender();
    }
  }

  private clearSessionDocPaneState(sessionId: string): void {
    this.planRespondInFlight.delete(sessionId);
    const entry = this.sessionDocTabs.get(sessionId);
    if (entry) {
      for (const tab of entry.tabs) {
        tab.dispose();
      }
      this.sessionDocTabs.delete(sessionId);
    }
    this.clearPlanDraftsForSession(sessionId);
  }

  /** Drops every saved inline plan comment for a session (memory and storage). */
  private clearPlanDraftsForSession(sessionId: string): void {
    const prefix = `${sessionId}::`;
    for (const k of Array.from(this.planDrafts.keys())) {
      if (k.startsWith(prefix)) {
        const planPath = k.slice(prefix.length);
        this.planDrafts.delete(k);
        try {
          window.localStorage.removeItem(this.planDraftStorageKey(sessionId, planPath));
        } catch {
          // Ignore storage errors.
        }
      }
    }
  }

  private restoreSessionDocPane(sessionId: string): void {
    const saved = this.sessionDocTabs.get(sessionId);
    if (!saved || saved.tabs.length === 0) {
      this.rightPanel.replacePlanTabs([], null, false);
    } else {
      this.rightPanel.replacePlanTabs(saved.tabs, saved.activeId, true);
      this.syncActivePlanViewerStatus();
    }
    this.restoreSessionBtwTabs(sessionId);
  }

  private getActivePlanViewer(): PlanViewerTab | null {
    const found = this.rightPanel?.getActiveController();
    return found instanceof PlanViewerTab ? found : null;
  }

  private reloadOpenPlanTab(sessionId: string, path: string): void {
    const entry = this.sessionDocTabs.get(sessionId);
    const tab = entry?.tabs.find((t) => t.path === path);
    if (!tab) return;
    if (sessionId === this.activeSessionId && tab.isMounted()) {
      void tab.reload(true);
    } else {
      tab.markStale();
    }
  }

  private reloadOpenPlanTabsForPath(wsKey: string, relPath: string): void {
    const clean = relPath.replace(/^\/+|\/+$/g, "");
    if (!clean) return;
    for (const [sid, state] of this.sessions) {
      const sessKey = `${state.handle.hostId ?? ""}\0${state.handle.root}`;
      if (sessKey !== wsKey) continue;
      this.reloadOpenPlanTab(sid, clean);
    }
  }

  private invalidateSessionPlanTabs(sessionId: string): void {
    const entry = this.sessionDocTabs.get(sessionId);
    if (!entry) return;
    for (const tab of entry.tabs) {
      if (sessionId === this.activeSessionId && tab.isMounted()) {
        void tab.reload(true);
      } else {
        tab.markStale();
      }
    }
  }

  private isSessionPlanBusy(cur: SessionViewState): boolean {
    return cur.activeTurnId !== "" || this.planRespondInFlight.has(cur.handle.sessionId);
  }

  private effectivePlanBusyId(cur: SessionViewState): string {
    if (cur.activeTurnId !== "") return cur.activeTurnId;
    return this.planRespondInFlight.has(cur.handle.sessionId) ? "plan-respond-pending" : "";
  }

  private planReadOnlyLabelForPath(cur: SessionViewState, path: string): string | null {
    if (cur.handle.status.leasedBy?.leadBusy) {
      return `Team Lead "${cur.handle.status.leasedBy.leadTitle || "Team Lead"}" is working`;
    }
    if (cur.handle.status.projectLockedBy) {
      return `Project write-locked while Team Lead "${cur.handle.status.projectLockedBy.leadTitle || "Team Lead"}" is working`;
    }
    // A proceed or feedback marker with no plan card left in the transcript
    // (e.g. /proceed after a resume dropped the card) still closes review.
    let orphanStatus: PlanCardStatus | null = null;
    for (let i = cur.items.length - 1; i >= 0; i--) {
      const it = cur.items[i];
      if (it?.kind === "plan" && it.plan.path === path) {
        const st = planCardState(it.id, cur.items);
        if (st === "pending") return null;
        return planStatusLabel(st);
      }
      if (orphanStatus === null && it?.kind === "plan_proceed" && it.plan.path === path) {
        orphanStatus = "proceeded";
      } else if (orphanStatus === null && it?.kind === "plan_feedback" && it.plan.path === path) {
        orphanStatus = "feedback";
      }
    }
    return orphanStatus ? planStatusLabel(orphanStatus) : null;
  }

  private syncActivePlanViewerStatus(): void {
    const cur = this.getActiveSession();
    if (!cur) return;
    const entry = this.sessionDocTabs.get(cur.handle.sessionId);
    if (!entry) return;
    const busy = this.isSessionPlanBusy(cur);
    for (const viewer of entry.tabs) {
      if (!viewer.isMounted()) continue;
      const ro = this.planReadOnlyLabelForPath(cur, viewer.path);
      viewer.setSessionStatus(ro, busy);
      viewer.refreshFooter();
    }
  }

  private resolvePlanExecForSession(cur: SessionViewState): ResolvedPlanExecModel {
    const sid = cur.handle.sessionId;
    return resolvePlanExecSelection(
      this.sessionModelsList.get(sid) ?? null,
      this.selectedPlanExecModel.get(sid) ?? null,
      cur.handle.status.provider ?? "",
      cur.handle.status.model ?? "",
      cur.handle.mode,
    );
  }

  private closePlanExecModelMenu(opts?: { restoreFocus?: boolean }): void {
    if (this.planExecMenuCleanup) {
      const anchor = this.planExecMenuAnchor;
      const cleanup = this.planExecMenuCleanup;
      this.planExecMenuCleanup = null;
      this.planExecMenuAnchor = null;
      cleanup();
      if (opts?.restoreFocus && anchor?.isConnected) {
        anchor.focus();
      }
    }
  }

  private openPlanExecModelMenu(sessionId: string, anchor: HTMLElement): void {
    if (this.planExecMenuAnchor === anchor && this.planExecMenuCleanup) {
      this.closePlanExecModelMenu();
      return;
    }
    this.closePopover();
    this.closePlanExecModelMenu();

    const state = this.sessions.get(sessionId);
    if (!state) return;

    const menu = el("div", {
      className: "sag-plan-model-menu",
      attrs: { role: "menu", "aria-label": "Select plan execution model" },
    });
    const searchInput = el("input", {
      className: "form-control form-control-sm sag-popover-search",
      attrs: {
        type: "search",
        placeholder: "Filter execution models...",
        "aria-label": "Filter execution models",
        autocomplete: "off",
      },
    }) as HTMLInputElement;
    const listEl = el("div", { className: "sag-plan-model-list" });
    menu.append(
      el("div", { className: "sag-plan-model-menu-header" }, [searchInput]),
      listEl,
    );

    let disposed = false;
    let currentData: ModelsListResult | null = this.sessionModelsList.get(sessionId) ?? null;

    const positionMenu = (): void => {
      if (disposed || !anchor.isConnected) return;
      const rect = anchor.getBoundingClientRect();
      const menuWidth = Math.min(340, Math.max(260, window.innerWidth - 16));
      menu.style.width = `${menuWidth}px`;
      const left = Math.max(8, Math.min(rect.left, window.innerWidth - menuWidth - 8));
      menu.style.left = `${Math.round(left)}px`;

      const menuH = menu.offsetHeight || 280;
      const spaceAbove = rect.top - 12;
      const spaceBelow = window.innerHeight - rect.bottom - 12;
      if (spaceAbove >= menuH || spaceAbove > spaceBelow) {
        const top = Math.max(8, rect.top - menuH - 6);
        menu.style.top = `${Math.round(top)}px`;
      } else {
        const top = Math.min(window.innerHeight - menuH - 8, rect.bottom + 6);
        menu.style.top = `${Math.round(Math.max(8, top))}px`;
      }
    };

    const renderRows = (): void => {
      clearNode(listEl);
      const liveState = this.sessions.get(sessionId);
      if (!liveState) return;
      if (!currentData) {
        listEl.appendChild(
          el("div", { className: "small text-body-secondary px-2 py-2", text: "Loading models..." }),
        );
        positionMenu();
        return;
      }

      const resolved = this.resolvePlanExecForSession(liveState);
      const items = filterPlanExecModels(currentData.models, searchInput.value);
      if (items.length === 0) {
        listEl.appendChild(
          el("div", {
            className: "small text-body-secondary px-2 py-2",
            text: currentData.models.length === 0
              ? "No active models. Activate models in Settings -> Providers."
              : "No matching models.",
          }),
        );
        positionMenu();
        return;
      }

      const defaultProv = (
        currentData.agentTargetProviderId || currentData.currentProviderId || ""
      ).toLowerCase();
      const defaultModel = currentData.agentTargetModel || currentData.currentModel || "";

      for (const item of items) {
        const toolsOn = item.toolsEnabled !== false;
        const isSelected =
          item.providerId.toLowerCase() === resolved.providerId.toLowerCase() &&
          item.model === resolved.model;
        const isDefaultTarget =
          item.providerId.toLowerCase() === defaultProv && item.model === defaultModel;

        const badges: HTMLElement[] = [];
        if (isDefaultTarget) {
          badges.push(
            el("span", {
              className: "sag-plan-model-row-badge",
              text: currentData.agentTargetFromMode ? "agent mode" : "default",
            }),
          );
        }
        if (!toolsOn) {
          badges.push(
            el("span", {
              className: "sag-plan-model-row-badge is-warn",
              text: "Tools off",
            }),
          );
        } else if (item.switchWarning) {
          badges.push(
            el("span", {
              className: "sag-plan-model-row-badge is-warn",
              text: "Cache reset",
              attrs: { title: item.switchWarning },
            }),
          );
        }

        const labelText = item.displayId ? `${item.displayId}/${item.model}` : item.model;
        const rowChildren: HTMLElement[] = [
          el("span", { className: "sag-plan-model-row-check", text: isSelected ? "✓" : "" }),
          el("span", { className: "sag-plan-model-row-name text-truncate", text: labelText }),
        ];
        if (badges.length > 0) {
          rowChildren.push(el("span", { className: "sag-plan-model-row-badges" }, badges));
        }

        const row = el(
          "button",
          {
            className: `sag-plan-model-row${isSelected ? " is-selected" : ""}${toolsOn ? "" : " is-disabled"}`,
            attrs: {
              type: "button",
              role: "menuitemradio",
              "aria-checked": isSelected ? "true" : "false",
              title: toolsOn
                ? (item.switchWarning || labelText)
                : `${labelText} has client-side tools disabled; enable tools in Providers to execute plans with this model`,
            },
          },
          rowChildren,
        ) as HTMLButtonElement;
        row.disabled = !toolsOn;
        row.addEventListener("click", (ev) => {
          ev.stopPropagation();
          if (!toolsOn) return;
          if (isDefaultTarget) {
            this.selectedPlanExecModel.set(sessionId, null);
          } else {
            this.selectedPlanExecModel.set(sessionId, {
              providerId: item.providerId,
              model: item.model,
            });
          }
          this.closePlanExecModelMenu();
          this.syncActivePlanViewerStatus();
          this.scheduleRender();
        });
        listEl.appendChild(row);
      }
      positionMenu();
    };

    searchInput.addEventListener("input", () => {
      renderRows();
    });
    searchInput.addEventListener("keydown", (ev) => {
      if (isIMEComposing(ev)) return;
      if (ev.key === "Escape") {
        ev.preventDefault();
        ev.stopPropagation();
        this.closePlanExecModelMenu({ restoreFocus: true });
        return;
      }
      if (ev.key === "ArrowDown" || ev.key === "ArrowUp") {
        const enabled = Array.from(
          listEl.querySelectorAll<HTMLButtonElement>(".sag-plan-model-row:not(:disabled)"),
        );
        if (enabled.length > 0) {
          ev.preventDefault();
          ev.stopPropagation();
          const targetRow = ev.key === "ArrowDown" ? enabled[0] : enabled[enabled.length - 1];
          targetRow?.focus();
          return;
        }
      }
      if (ev.key === "Enter") {
        const firstEnabled = listEl.querySelector<HTMLButtonElement>(
          ".sag-plan-model-row:not(:disabled)",
        );
        if (firstEnabled) {
          ev.preventDefault();
          ev.stopPropagation();
          firstEnabled.click();
        }
      }
    });
    menu.addEventListener("keydown", (ev) => {
      if (isIMEComposing(ev)) return;
      if (ev.target === searchInput) return;
      const enabled = Array.from(
        listEl.querySelectorAll<HTMLButtonElement>(".sag-plan-model-row:not(:disabled)"),
      );
      const idx = ev.target instanceof HTMLButtonElement ? enabled.indexOf(ev.target) : -1;
      if (ev.key === "ArrowDown") {
        ev.preventDefault();
        ev.stopPropagation();
        if (idx >= 0 && idx < enabled.length - 1) {
          enabled[idx + 1]?.focus();
        } else {
          searchInput.focus();
        }
        return;
      }
      if (ev.key === "ArrowUp") {
        ev.preventDefault();
        ev.stopPropagation();
        if (idx > 0) {
          enabled[idx - 1]?.focus();
        } else {
          searchInput.focus();
        }
        return;
      }
      if (ev.key === "Escape") {
        ev.preventDefault();
        ev.stopPropagation();
        this.closePlanExecModelMenu({ restoreFocus: true });
      }
    });

    const onDocPointerDown = (ev: MouseEvent): void => {
      const target = ev.target as Node | null;
      if (target && (menu.contains(target) || anchor.contains(target))) return;
      this.closePlanExecModelMenu();
    };
    const onResize = (): void => {
      positionMenu();
    };

    document.body.appendChild(menu);
    document.addEventListener("mousedown", onDocPointerDown, true);
    window.addEventListener("resize", onResize);

    this.planExecMenuAnchor = anchor;
    this.planExecMenuCleanup = () => {
      disposed = true;
      document.removeEventListener("mousedown", onDocPointerDown, true);
      window.removeEventListener("resize", onResize);
      menu.remove();
    };

    renderRows();
    searchInput.focus({ preventScroll: true });

    // Refresh models/list in background so live switchWarning and recent edits are reflected.
    void rpc
      .modelsList(sessionId)
      .then((fresh) => {
        this.sessionModelsList.set(sessionId, fresh);
        if (disposed) return;
        currentData = fresh;
        renderRows();
      })
      .catch(() => {
        // Keep cached list if refresh fails transiently.
      });
  }

  private openPlanInPane(cur: SessionViewState, path: string, title: string): void {
    const sessionId = cur.handle.sessionId;
    const tabId = `plan:${path}`;
    const existing = this.rightPanel.getController(tabId);
    if (existing instanceof PlanViewerTab) {
      this.rightPanel.openBodyTab(
        { id: tabId, kind: "plan", title: existing.title, path, closable: true },
        existing,
      );
      this.recordSessionPlanTab(sessionId, existing, tabId);
      this.syncActivePlanViewerStatus();
      return;
    }

    const viewer = new PlanViewerTab({
      sessionId,
      path,
      initialTitle: title,
      isMac: this.isMac,
      readOnlyLabel: this.planReadOnlyLabelForPath(cur, path),
      busy: this.isSessionPlanBusy(cur),
      getDrafts: () => this.getPlanDrafts(sessionId, path),
      setDrafts: (next) => this.setPlanDrafts(sessionId, path, next),
      getExecModel: () => this.resolvePlanExecForSession(this.sessions.get(sessionId) ?? cur),
      onOpenExecModelMenu: (anchor) => this.openPlanExecModelMenu(sessionId, anchor),
      onRespond: (action) => this.respondToPlan(sessionId, path, action),
      onSaved: () => {
        this.showToast("Plan saved.");
      },
      onCopyCode: (code) => {
        void rpc
          .copyText(code)
          .then(() => this.showToast("Copied to clipboard."))
          .catch((e) => this.showToast(formatError(e), true));
      },
    });
    this.recordSessionPlanTab(sessionId, viewer, tabId);
    this.rightPanel.openBodyTab(
      { id: tabId, kind: "plan", title: viewer.title, path, closable: true },
      viewer,
    );
  }

  private recordSessionPlanTab(sessionId: string, viewer: PlanViewerTab, activeId: string): void {
    const cur = this.sessionDocTabs.get(sessionId) ?? { tabs: [], activeId };
    const idx = cur.tabs.findIndex((t) => t.id === viewer.id);
    if (idx >= 0) {
      cur.tabs[idx] = viewer;
    } else {
      cur.tabs.push(viewer);
    }
    cur.activeId = activeId;
    this.sessionDocTabs.set(sessionId, cur);
  }

  private async respondToPlan(
    sessionId: string,
    path: string,
    action: "proceed" | "feedback",
  ): Promise<void> {
    const state = this.sessions.get(sessionId);
    if (!state) return;
    if (state.activeTurnId || this.planRespondInFlight.has(sessionId)) {
      if (state.activeTurnId) {
        this.showToast("Wait for the current turn to finish before responding to the plan.", true);
      }
      return;
    }
    const drafts = this.getPlanDrafts(sessionId, path);
    const comments = toPayload(drafts);
    if (action === "feedback" && comments.length === 0) {
      this.showToast("Add at least one comment before sending feedback.", true);
      return;
    }

    this.planRespondInFlight.add(sessionId);
    this.syncActivePlanViewerStatus();
    this.scheduleRender();
    try {
      let execSelection: ResolvedPlanExecModel | null = null;
      if (action === "proceed") {
        this.closePlanExecModelMenu();
        if (state.handle.status.readOnly) {
          this.showToast(
            "Read-only mode (/readonly) is active. Turn off read-only mode before executing this plan.",
            true,
          );
          return;
        }
        if (!this.sessionModelsList.has(sessionId)) {
          await this.refreshSessionModelsList(sessionId);
        }
        execSelection = this.resolvePlanExecForSession(state);
        if (!execSelection.toolsEnabled) {
          this.showToast(
            `${execSelection.label} has client-side tools disabled. Choose a tool-enabled model or enable tools in Providers.`,
            true,
          );
          return;
        }
        if (execSelection.switchWarning) {
          const ok = await confirmAction({
            title: "Switch execution model?",
            body: execSelection.switchWarning,
            confirmLabel: "Proceed",
          });
          if (!ok) return;
        }
      }

      const payload: PlanRespondParams = {
        sessionId,
        path,
        action,
        ...(comments.length > 0 ? { comments } : {}),
        ...(action === "proceed" &&
        execSelection &&
        execSelection.isExplicit &&
        execSelection.providerId &&
        execSelection.model
          ? { providerId: execSelection.providerId, model: execSelection.model }
          : {}),
      };
      const res = await rpc.planRespond(payload);
      this.setPlanDrafts(sessionId, path, []);
      if (action === "proceed") {
        this.selectedPlanExecModel.delete(sessionId);
        void this.refreshSessionModelsList(sessionId);
      }
      if (res.mode) {
        state.handle.mode = res.mode;
        state.handle.status.mode = res.mode;
      }
      if (res.turnId) {
        activateTurn(state, res.turnId);
      }
    } catch (err) {
      this.showToast(`Plan ${action} failed: ${formatError(err)}`, true);
    } finally {
      this.planRespondInFlight.delete(sessionId);
      this.syncActivePlanViewerStatus();
      this.scheduleRender();
    }
  }

  private buildPlanCardNode(
    cur: SessionViewState,
    item: Extract<TranscriptItem, { kind: "plan" }>,
  ): HTMLElement {
    const status = planCardState(item.id, cur.items);
    const drafts = this.getPlanDrafts(cur.handle.sessionId, item.plan.path);
    const summaryText = (item.plan.summary ?? "").trim();

    const headerChildren: Node[] = [
      createDocIconSvg("sag-plan-doc-icon"),
      el("span", { className: "sag-plan-card-title", text: item.plan.title }),
    ];

    const bodyChildren: HTMLElement[] = [
      el("div", { className: "sag-plan-card-header" }, headerChildren),
    ];
    if (summaryText) {
      bodyChildren.push(
        el("p", { className: "sag-plan-card-summary mb-0", text: summaryText }),
      );
    }

    const openBtn = el(
      "button",
      {
        className: "sag-plan-card-open",
        attrs: {
          type: "button",
          title: `Open ${item.plan.path} in document pane`,
        },
      },
      bodyChildren,
    );
    openBtn.addEventListener("click", () => {
      this.openPlanInPane(cur, item.plan.path, item.plan.title);
    });

    const actionChildren: HTMLElement[] = [];
    if (status === "pending") {
      const busy = this.isSessionPlanBusy(cur);
      const lockedForPlan = Boolean(cur.handle.status.leasedBy?.leadBusy || cur.handle.status.projectLockedBy);
      const execModel = this.resolvePlanExecForSession(cur);
      const shortcutHint = this.isMac ? "⌘↵" : "Ctrl+↵";
      const isTeamLead = cur.handle.mode === "team-lead";
      const proceedTitle = lockedForPlan
        ? "Managed or write-locked by Team Lead"
        : isTeamLead
          ? drafts.length > 0
            ? `Approve plan (${execModel.label}) and coordinate Team Members with your review comments`
            : `Approve plan (${execModel.label}) and coordinate Team Members`
          : drafts.length > 0
            ? `Switch to agent mode (${execModel.label}) and implement with your review comments`
            : `Switch to agent mode (${execModel.label}) and implement this plan`;
      const proceedBtn = el(
        "button",
        {
          className: "btn btn-primary btn-sm sag-plan-proceed-btn",
          attrs: {
            type: "button",
            title: proceedTitle,
          },
        },
        [
          el("span", { text: "Proceed" }),
          el("span", { className: "sag-plan-kbd", text: shortcutHint }),
        ],
      ) as HTMLButtonElement;
      proceedBtn.disabled = busy || lockedForPlan;
      proceedBtn.addEventListener("click", () => {
        if (lockedForPlan) return;
        void this.respondToPlan(cur.handle.sessionId, item.plan.path, "proceed");
      });

      const modelBtnChildren: HTMLElement[] = [
        el("span", { className: "sag-plan-model-prefix", text: "with" }),
        el("span", { className: "sag-plan-model-label text-truncate", text: execModel.label }),
      ];
      if (execModel.isAgentModeOverride) {
        modelBtnChildren.push(
          el("span", { className: "sag-plan-model-tag", text: "agent mode" }),
        );
      } else if (!execModel.toolsEnabled) {
        modelBtnChildren.push(
          el("span", { className: "sag-plan-model-tag is-warn", text: "Tools off" }),
        );
      }
      modelBtnChildren.push(
        el("span", { className: "sag-plan-model-caret", text: "▾" }),
      );
      const modelBtn = el(
        "button",
        {
          className: `btn btn-sm btn-outline-secondary sag-plan-model-btn${execModel.toolsEnabled ? "" : " is-warn"}`,
          attrs: {
            type: "button",
            "aria-haspopup": "menu",
            title: execModel.toolsEnabled
              ? `Execute plan with ${execModel.label} (click to choose another model)`
              : `${execModel.label} has tools disabled; choose another model to execute`,
          },
        },
        modelBtnChildren,
      ) as HTMLButtonElement;
      modelBtn.disabled = busy || lockedForPlan;
      modelBtn.addEventListener("click", (ev) => {
        ev.stopPropagation();
        this.openPlanExecModelMenu(cur.handle.sessionId, modelBtn);
      });

      actionChildren.push(proceedBtn, modelBtn);

      if (drafts.length > 0) {
        const commentBadge = btn(
          `${drafts.length} ${drafts.length === 1 ? "comment" : "comments"}`,
          "btn btn-sm btn-outline-secondary sag-plan-draft-badge",
          () => this.openPlanInPane(cur, item.plan.path, item.plan.title),
          { title: "Review draft comments in document pane" },
        );
        actionChildren.push(commentBadge);
      }
    } else {
      actionChildren.push(
        el("span", {
          className: "sag-plan-status-pill",
          text: planStatusLabel(status),
        }),
      );
    }

    return el(
      "article",
      {
        className: `sag-plan-card is-${status}`,
        attrs: { "aria-label": `Plan: ${item.plan.title}` },
      },
      [
        openBtn,
        el("div", { className: "sag-plan-card-actions" }, actionChildren),
      ],
    );
  }

  private buildPlanChipNode(
    cur: SessionViewState,
    item: Extract<TranscriptItem, { kind: "plan_proceed" | "plan_feedback" }>,
  ): HTMLElement {
    const isProceed = item.kind === "plan_proceed";
    const count = item.plan.comments ?? 0;

    const leadingGlyph = el("span", {
      className: `sag-plan-chip-glyph ${isProceed ? "is-proceed" : "is-feedback"}`,
      text: isProceed ? "✓" : "💬",
      attrs: { "aria-hidden": "true" },
    });

    const leadText = isProceed
      ? "Proceeded with"
      : `Sent ${count} ${count === 1 ? "comment" : "comments"} on`;

    const titleBtn = el(
      "button",
      {
        className: "sag-plan-chip-link",
        attrs: {
          type: "button",
          title: `Open ${item.plan.path}`,
        },
      },
      [
        createDocIconSvg("sag-plan-chip-doc-icon"),
        el("span", { text: item.plan.title }),
      ],
    );
    titleBtn.addEventListener("click", () => {
      this.openPlanInPane(cur, item.plan.path, item.plan.title);
    });

    const chipChildren: HTMLElement[] = [
      leadingGlyph,
      el("span", { className: "sag-plan-chip-label", text: leadText }),
      titleBtn,
    ];
    if (isProceed && count > 0) {
      chipChildren.push(
        el("span", {
          className: "sag-plan-chip-meta",
          text: `(${count} ${count === 1 ? "comment" : "comments"})`,
        }),
      );
    }

    return el("div", { className: "sag-plan-chip-row" }, [
      el("div", { className: "sag-plan-chip" }, chipChildren),
    ]);
  }

  // ---------------------------------------------------------------------------
  // Side Questions (/btw) & Floating Text-Selection Pill
  // ---------------------------------------------------------------------------

  private hasBtwComposerIntent(): boolean {
    if (splitChipSlots(this.composerChips).workflow?.op === "btw") {
      return true;
    }
    return this.composerInput?.value.trimStart().startsWith("/btw") ?? false;
  }

  private findSideQuestionByTabId(tabId: string): SideQuestionRecord | undefined {
    const parsed = parseBtwTabId(tabId);
    if (parsed) {
      const direct = this.sideQuestions.get(parsed);
      if (direct) return direct;
    }
    for (const rec of this.sideQuestions.values()) {
      if (rec.tab?.id === tabId || btwTabId(rec.key) === tabId) {
        return rec;
      }
    }
    return undefined;
  }

  private getSessionSideQuestionRecords(parentSessionId: string): SideQuestionRecord[] {
    if (!parentSessionId) return [];
    const list: SideQuestionRecord[] = [];
    for (const rec of this.sideQuestions.values()) {
      if (rec.parentSessionId === parentSessionId) {
        list.push(rec);
      }
    }
    list.sort((a, b) => b.updatedAtMs - a.updatedAtMs);
    return list;
  }

  private getSessionSideQuestionSummaries(parentSessionId: string): SessionSummary[] {
    return this.getSessionSideQuestionRecords(parentSessionId)
      .filter((rec) => rec.sessionId.length > 0)
      .map((rec) => ({
        sessionId: rec.sessionId,
        title: rec.title,
        live: rec.sessionView !== null,
        sideQuestion: true,
        parentSessionId: rec.parentSessionId,
        branchedFromPreview: rec.branchedFromPreview,
        branchedDuringTurn: rec.branchedDuringTurn,
      }));
  }

  private recordParentBtwTabState(
    parentSessionId: string,
    openBtwIds: readonly string[],
    activeBtwId: string | null,
  ): void {
    const openKeys: string[] = [];
    for (const tabId of openBtwIds) {
      const rec = this.findSideQuestionByTabId(tabId);
      if (rec && rec.parentSessionId === parentSessionId && !openKeys.includes(rec.key)) {
        openKeys.push(rec.key);
      }
    }
    let activeKey: string | null = null;
    if (activeBtwId) {
      const activeRec = this.findSideQuestionByTabId(activeBtwId);
      if (activeRec && activeRec.parentSessionId === parentSessionId) {
        activeKey = activeRec.key;
      }
    }
    if (openKeys.length === 0) {
      this.parentBtwTabState.delete(parentSessionId);
    } else {
      this.parentBtwTabState.set(parentSessionId, { openKeys, activeKey });
    }
    // Reap unsent draft tabs that the user closed via × so `draft:N` records do not leak.
    for (const [key, rec] of [...this.sideQuestions.entries()]) {
      if (rec.parentSessionId === parentSessionId && !rec.sessionId && !openKeys.includes(key)) {
        this.sideQuestions.delete(key);
      }
    }
  }

  private restoreSessionBtwTabs(parentSessionId: string): void {
    const saved = this.parentBtwTabState.get(parentSessionId);
    if (!saved || saved.openKeys.length === 0) {
      this.rightPanel.replaceBtwTabs([], null, false);
      return;
    }
    const tabs: SideQuestionTab[] = [];
    let preferredActiveId: string | null = null;
    for (const key of saved.openKeys) {
      const rec = this.sideQuestions.get(key);
      if (!rec || rec.parentSessionId !== parentSessionId) continue;
      const tab = this.ensureSideQuestionTab(rec);
      tabs.push(tab);
      if (saved.activeKey === key) {
        preferredActiveId = tab.id;
      }
    }
    this.rightPanel.replaceBtwTabs(tabs, preferredActiveId, false);
  }

  private clearSessionSideQuestions(parentSessionId: string): void {
    this.parentBtwTabState.delete(parentSessionId);
    for (const [key, rec] of [...this.sideQuestions.entries()]) {
      if (rec.parentSessionId === parentSessionId) {
        this.sideQuestions.delete(key);
      }
    }
  }

  private ensureSideQuestionTab(rec: SideQuestionRecord): SideQuestionTab {
    if (rec.tab) return rec.tab;
    const tab = new SideQuestionTab({
      key: rec.key,
      getState: () => ({
        sessionId: rec.sessionId,
        title: rec.title,
        branchedDuringTurn: rec.branchedDuringTurn,
        branchedFromPreview: rec.branchedFromPreview,
        originItemId: rec.originItemId || undefined,
        quotedSnippet: rec.quotedSnippet || undefined,
        sessionView: rec.sessionView,
        running: rec.running,
        stopping: rec.stopping,
        startedAtMs: rec.startedAtMs,
        cancelRequestedAtMs: rec.cancelRequestedAtMs || undefined,
        escapeAtOnPaste: this.escapeAtOnPaste,
        greyscaleSpinner:
          document.documentElement.getAttribute("data-sag-theme") === "greyscale",
      }),
      onSend: (text) => this.sendSideQuestionPrompt(rec, text, []),
      onStop: async (force) => {
        await this.stopSideQuestion(rec, force);
      },
      onRename: async (newTitle) => {
        await this.renameSideQuestion(rec, newTitle);
      },
      onPromote: async () => {
        await this.promoteSideQuestion(rec);
      },
      onDelete: async () => {
        await this.deleteSideQuestion(rec);
      },
      onRespondInteraction: async (interactionId, decision, answer) => {
        await this.respondSideQuestionInteraction(rec, interactionId, decision, answer);
      },
      onScrollToOrigin: (itemId) => {
        this.scrollTranscriptToItem(itemId);
      },
      onCopyText: async (text) => {
        await rpc.copyText(text);
        this.showToast("Copied to clipboard.");
      },
      onClearQuote: () => {
        rec.quotedSnippet = "";
        rec.tab?.refresh();
      },
    });
    rec.tab = tab;
    return tab;
  }

  private openSideQuestionTabInPanel(rec: SideQuestionRecord, focusComposer: boolean): void {
    const tab = this.ensureSideQuestionTab(rec);
    this.rightPanel.openBodyTab(
      {
        id: tab.id,
        kind: "btw",
        title: rec.title,
        closable: true,
      },
      tab,
      false,
    );
    this.rightPanel.setCollapsed(false);
    tab.refresh();
    if (focusComposer) {
      window.requestAnimationFrame(() => tab.focusComposer());
    }
  }

  private openNewDraftSideQuestion(
    parentSessionId: string,
    seed?: {
      quotedSnippet?: string;
      originItemId?: string;
      branchedFromPreview?: string;
    },
  ): SideQuestionRecord {
    const parent = this.sessions.get(parentSessionId);
    const key = `draft:${++this.nextSideQuestionDraftSeq}`;
    const rec: SideQuestionRecord = {
      key,
      parentSessionId,
      sessionId: "",
      title: DEFAULT_SIDE_QUESTION_TITLE,
      branchedDuringTurn: Boolean(parent?.activeTurnId),
      branchedFromPreview: seed?.branchedFromPreview ?? "",
      originItemId: seed?.originItemId ?? "",
      quotedSnippet: seed?.quotedSnippet ?? "",
      sessionView: null,
      running: false,
      stopping: false,
      startedAtMs: 0,
      cancelRequestedAtMs: 0,
      sendAbortSeq: 0,
      updatedAtMs: Date.now(),
      tab: null,
    };
    this.sideQuestions.set(key, rec);
    this.openSideQuestionTabInPanel(rec, true);
    return rec;
  }

  private async hydrateSessionSideQuestions(
    parentSessionId: string,
    root: string,
    hostId: string,
  ): Promise<void> {
    if (!parentSessionId) return;
    try {
      const res = await rpc.sessionList(root, "", parentSessionId, hostId);
      const list = res.sessions ?? [];
      for (const s of list) {
        if (!s.sessionId) continue;
        if (s.hostId && hostId && s.hostId !== hostId) continue;
        const existing = this.sideQuestions.get(s.sessionId);
        if (existing) {
          if (s.title?.trim()) {
            existing.title = s.title.trim();
          }
          if (s.branchedFromPreview && !existing.branchedFromPreview) {
            existing.branchedFromPreview = s.branchedFromPreview;
          }
          if (s.branchedDuringTurn) {
            existing.branchedDuringTurn = true;
          }
          continue;
        }
        const parsedUpdated = s.updated ? Date.parse(s.updated) : 0;
        const rec: SideQuestionRecord = {
          key: s.sessionId,
          parentSessionId,
          sessionId: s.sessionId,
          title: s.title?.trim() || DEFAULT_SIDE_QUESTION_TITLE,
          branchedDuringTurn: Boolean(s.branchedDuringTurn),
          branchedFromPreview: s.branchedFromPreview ?? "",
          originItemId: "",
          quotedSnippet: "",
          sessionView: null,
          running: false,
          stopping: false,
          startedAtMs: 0,
          cancelRequestedAtMs: 0,
          sendAbortSeq: 0,
          updatedAtMs: Number.isFinite(parsedUpdated) ? parsedUpdated : 0,
          tab: null,
        };
        this.sideQuestions.set(s.sessionId, rec);
      }
    } catch {
      // Non-fatal; saved Side Questions can still be opened on demand.
    }
  }

  private async hydrateLiveSideQuestion(
    rec: SideQuestionRecord,
    opts?: { silent?: boolean },
  ): Promise<void> {
    if (!rec.sessionId || rec.sessionView) return;
    const parent = this.sessions.get(rec.parentSessionId);
    const root = parent?.handle.root || this.activeRoot;
    const hostId = parent?.handle.hostId ?? this.activeHostId;
    try {
      const resumed = await rpc.sessionResume({
        root,
        ...(hostId ? { hostId } : {}),
        ref: rec.sessionId,
      });
      const snap = await rpc.sessionSnapshotOpts(resumed.sessionId, 200, false);
      const view = applySnapshotToSession(undefined, snap, this.selfClientId);
      const attachRes = await rpc.sessionAttach(resumed.sessionId, snap.latestSeq);
      view.handle = attachRes.session;
      if (attachRes.pending) {
        view.pendingInteractions = [...attachRes.pending];
      }
      rec.sessionView = view;
      rec.running = Boolean(view.activeTurnId);
      rec.tab?.refresh();
    } catch (err) {
      if (!opts?.silent) {
        this.showToast(`Failed to open side question: ${formatError(err)}`, true);
      }
    }
  }

  private async openSideQuestionById(sessionId: string): Promise<void> {
    const rec = this.sideQuestions.get(sessionId);
    if (!rec) return;
    this.openSideQuestionTabInPanel(rec, true);
    if (!rec.sessionView && rec.sessionId) {
      await this.hydrateLiveSideQuestion(rec);
    }
  }

  private async handleBtwSubmission(
    cur: SessionViewState,
    args: string,
    extraBlocks: ContentBlock[],
  ): Promise<boolean> {
    const parentSessionId = cur.handle.sessionId;
    const trimmed = args.trim();
    if (!trimmed && extraBlocks.length === 0) {
      const existing = this.getSessionSideQuestionRecords(parentSessionId);
      const latest = existing[0];
      if (latest) {
        this.openSideQuestionTabInPanel(latest, true);
        if (!latest.sessionView && latest.sessionId) {
          await this.hydrateLiveSideQuestion(latest);
        }
        return true;
      }
      this.openNewDraftSideQuestion(parentSessionId);
      return true;
    }

    const title = deriveSideQuestionTitle(trimmed);
    try {
      const forked = await rpc.sessionFork({
        parentSessionId,
        sideQuestion: true,
        title,
      });
      const attachRes = await rpc.sessionAttach(
        forked.session.sessionId,
        forked.session.latestSeq,
      );
      const view = createSessionState(attachRes.session, this.selfClientId);
      if (attachRes.pending) {
        view.pendingInteractions = [...attachRes.pending];
      }
      const sid = attachRes.session.sessionId;
      const rec: SideQuestionRecord = {
        key: sid,
        parentSessionId,
        sessionId: sid,
        title,
        branchedDuringTurn: Boolean(attachRes.session.branchedDuringTurn ?? cur.activeTurnId),
        branchedFromPreview: attachRes.session.branchedFromPreview ?? "",
        originItemId: "",
        quotedSnippet: "",
        sessionView: view,
        running: false,
        stopping: false,
        startedAtMs: 0,
        cancelRequestedAtMs: 0,
        sendAbortSeq: 0,
        updatedAtMs: Date.now(),
        tab: null,
      };
      this.sideQuestions.set(sid, rec);
      if (this.activeSessionId === parentSessionId) {
        this.openSideQuestionTabInPanel(rec, false);
      } else {
        recordDeferredParentBtwTab(this.parentBtwTabState, parentSessionId, rec.key);
      }
      return await this.sendSideQuestionPrompt(rec, trimmed, extraBlocks);
    } catch (err) {
      this.showToast(`Side question failed: ${formatError(err)}`, true);
      return false;
    }
  }

  private async sendSideQuestionPrompt(
    rec: SideQuestionRecord,
    text: string,
    extraBlocks: ContentBlock[],
  ): Promise<boolean> {
    const trimmed = text.trim();
    if (!trimmed && extraBlocks.length === 0) return false;

    const quote = formatQuotedSelectionForBtw(rec.quotedSnippet);
    const promptText = quote
      ? `> ${quote.replace(/\n/g, "\n> ")}\n\n${trimmed}`
      : trimmed;
    rec.quotedSnippet = "";

    if (!rec.sessionId) {
      const derivedTitle =
        rec.title && rec.title !== DEFAULT_SIDE_QUESTION_TITLE
          ? rec.title
          : deriveSideQuestionTitle(trimmed);
      try {
        const forked = await rpc.sessionFork({
          parentSessionId: rec.parentSessionId,
          sideQuestion: true,
          title: derivedTitle,
          ...(rec.branchedFromPreview
            ? { branchedFromPreview: rec.branchedFromPreview }
            : {}),
        });
        const attachRes = await rpc.sessionAttach(
          forked.session.sessionId,
          forked.session.latestSeq,
        );
        const view = createSessionState(attachRes.session, this.selfClientId);
        if (attachRes.pending) {
          view.pendingInteractions = [...attachRes.pending];
        }
        const oldKey = rec.key;
        const newSid = attachRes.session.sessionId;
        rec.sessionId = newSid;
        rec.sessionView = view;
        rec.title = derivedTitle;
        rec.branchedDuringTurn = Boolean(
          attachRes.session.branchedDuringTurn ?? rec.branchedDuringTurn,
        );
        rec.branchedFromPreview =
          attachRes.session.branchedFromPreview || rec.branchedFromPreview;
        rec.updatedAtMs = Date.now();

        this.sideQuestions.delete(oldKey);
        rec.key = newSid;
        this.sideQuestions.set(newSid, rec);
        const tabState = this.parentBtwTabState.get(rec.parentSessionId);
        if (tabState) {
          tabState.openKeys = tabState.openKeys.map((k) => (k === oldKey ? newSid : k));
          if (tabState.activeKey === oldKey) {
            tabState.activeKey = newSid;
          }
        }
        if (rec.tab) {
          this.rightPanel.setTabTitle(rec.tab.id, rec.title);
        }
      } catch (err) {
        rec.quotedSnippet = quote;
        this.showToast(`Side question failed: ${formatError(err)}`, true);
        rec.tab?.refresh();
        return false;
      }
    }

    if (!rec.sessionView) {
      await this.hydrateLiveSideQuestion(rec);
    }
    if (!rec.sessionView) return false;

    const blocks: ContentBlock[] = [];
    if (promptText) {
      blocks.push({ type: "text", text: promptText });
    }
    blocks.push(...extraBlocks);

    const optimisticId = appendOptimisticUserItem(
      rec.sessionView,
      promptText,
      extraBlocks.length,
    );
    const sendSeq = rec.sendAbortSeq;
    rec.running = true;
    rec.stopping = false;
    rec.startedAtMs = Date.now();
    rec.cancelRequestedAtMs = 0;
    rec.updatedAtMs = Date.now();
    rec.tab?.refresh();

    try {
      const turnId = await rpc.prompt(rec.sessionId, blocks, this.selfClientId);
      if (rec.sendAbortSeq !== sendSeq) {
        if (turnId) {
          void rpc.cancel(rec.sessionId, turnId).catch(() => undefined);
        }
        if (rec.sessionView) {
          removeTranscriptItem(rec.sessionView, optimisticId);
        }
        if (quote && !rec.quotedSnippet) {
          rec.quotedSnippet = quote;
        }
        rec.running = false;
        rec.stopping = false;
        rec.cancelRequestedAtMs = 0;
        rec.tab?.refresh();
        return false;
      }
      if (turnId && rec.sessionView) {
        activateTurn(rec.sessionView, turnId);
      }
      rec.tab?.refresh();
      return true;
    } catch (err) {
      if (rec.sessionView) {
        removeTranscriptItem(rec.sessionView, optimisticId);
      }
      if (quote && !rec.quotedSnippet) {
        rec.quotedSnippet = quote;
      }
      rec.running = false;
      rec.stopping = false;
      rec.cancelRequestedAtMs = 0;
      if (rec.sendAbortSeq === sendSeq) {
        this.showToast(`Side question failed: ${formatError(err)}`, true);
      }
      rec.tab?.refresh();
      return false;
    }
  }

  private handleSideQuestionDaemonEvent(rec: SideQuestionRecord, ev: DaemonEvent): void {
    if (!rec.sessionView) {
      if (ev.type === "session_closed") {
        rec.running = false;
        rec.stopping = false;
        rec.tab?.refresh();
      }
      return;
    }

    const wasRunning = rec.running;
    const effects = applyDaemonEvent(rec.sessionView, ev);
    rec.running = Boolean(rec.sessionView.activeTurnId);

    if (ev.type === "turn_start" || (!wasRunning && rec.running)) {
      rec.startedAtMs = Date.now();
      rec.stopping = false;
      rec.cancelRequestedAtMs = 0;
    }
    if (ev.type === "turn_done" || effects.sessionClosed) {
      rec.running = false;
      rec.stopping = false;
      rec.cancelRequestedAtMs = 0;
      rec.updatedAtMs = Date.now();
    }
    if (effects.resyncSessionId) {
      void this.resyncSideQuestion(rec);
      return;
    }
    rec.tab?.refresh();
  }

  private async resyncSideQuestion(rec: SideQuestionRecord): Promise<void> {
    if (!rec.sessionId) return;
    try {
      const snap = await rpc.sessionSnapshotOpts(rec.sessionId, 200, false);
      const updated = applySnapshotToSession(rec.sessionView ?? undefined, snap, this.selfClientId);
      rec.sessionView = updated;
      rec.running = Boolean(updated.activeTurnId);
      await rpc.sessionAttach(rec.sessionId, snap.latestSeq);
      rec.tab?.refresh();
    } catch {
      // Non-fatal; user can reopen or continue.
    }
  }

  private async stopSideQuestion(rec: SideQuestionRecord, force: boolean): Promise<void> {
    if (!rec.sessionId || !rec.sessionView?.activeTurnId) {
      rec.sendAbortSeq++;
      rec.running = false;
      rec.stopping = false;
      rec.cancelRequestedAtMs = 0;
      rec.tab?.refresh();
      if (rec.sessionId) {
        void rpc.cancel(rec.sessionId).catch(() => undefined);
      }
      return;
    }
    if (force && rec.sessionView) {
      abandonTurn(rec.sessionView);
      rec.running = false;
      rec.stopping = false;
      rec.cancelRequestedAtMs = 0;
      rec.tab?.refresh();
      void rpc.cancel(rec.sessionId).catch(() => undefined);
      return;
    }
    rec.stopping = true;
    rec.cancelRequestedAtMs = Date.now();
    rec.tab?.refresh();
    try {
      await rpc.cancel(rec.sessionId, rec.sessionView.activeTurnId);
    } catch (err) {
      const msg = formatError(err);
      const isGone = !rec.sessionView?.activeTurnId || /unknown session|no active turn/i.test(msg);
      if (isGone) {
        rec.stopping = false;
        rec.cancelRequestedAtMs = 0;
        rec.running = false;
      }
      rec.tab?.refresh();
      this.showToast(
        isGone ? msg : `Cancel failed: ${msg}. Click Stop again to Force Stop.`,
        true,
      );
    }
  }

  private async renameSideQuestion(rec: SideQuestionRecord, newTitle: string): Promise<void> {
    if (!rec.sessionId) return;
    try {
      await rpc.opsInvoke({
        sessionId: rec.sessionId,
        path: ["chat", "rename"],
        args: newTitle,
      });
      rec.title = newTitle;
      if (rec.tab) {
        this.rightPanel.setTabTitle(rec.tab.id, newTitle);
      }
      rec.tab?.refresh();
    } catch (err) {
      this.showToast(`Rename failed: ${formatError(err)}`, true);
      rec.tab?.refresh();
    }
  }

  private async promoteSideQuestion(rec: SideQuestionRecord): Promise<void> {
    if (!rec.sessionId) return;
    try {
      const res = await rpc.sessionPromote(rec.sessionId);
      const tabId = rec.tab?.id ?? btwTabId(rec.key);
      this.sideQuestions.delete(rec.key);
      this.removeKeyFromParentBtwState(rec.parentSessionId, rec.key);
      this.rightPanel.forceCloseTab(tabId);
      await this.refreshLists();
      if (this.windowSpec.kind === "chat") {
        const promotedHost = res.session.hostId ?? res.session.status.hostId ?? "";
        await rpc
          .openWindow({
            kind: "all",
            ...(promotedHost ? { hostId: promotedHost } : {}),
            root: res.session.root,
            sessionId: res.session.sessionId,
          })
          .catch((e) => this.showToast(`Open window failed: ${formatError(e)}`, true));
      } else {
        await this.attachAndActivate(res.session);
      }
    } catch (err) {
      this.showToast(`Promote failed: ${formatError(err)}`, true);
    }
  }

  private async deleteSideQuestion(rec: SideQuestionRecord): Promise<void> {
    const tabId = rec.tab?.id ?? btwTabId(rec.key);
    if (!rec.sessionId) {
      this.sideQuestions.delete(rec.key);
      this.removeKeyFromParentBtwState(rec.parentSessionId, rec.key);
      this.rightPanel.forceCloseTab(tabId);
      return;
    }
    const parent = this.sessions.get(rec.parentSessionId);
    const root = rec.sessionView?.handle.root || parent?.handle.root || this.activeRoot;
    const hostId = rec.sessionView?.handle.hostId ?? parent?.handle.hostId ?? this.activeHostId;
    try {
      await rpc.sessionClose(rec.sessionId).catch(() => undefined);
      try {
        await rpc.sessionDelete(root, rec.sessionId, hostId);
      } catch (delErr) {
        if (!isUnknownSessionError(delErr)) {
          throw delErr;
        }
      }
      this.sideQuestions.delete(rec.key);
      this.removeKeyFromParentBtwState(rec.parentSessionId, rec.key);
      this.rightPanel.forceCloseTab(tabId);
    } catch (err) {
      this.showToast(`Delete failed: ${formatError(err)}`, true);
    }
  }

  private removeKeyFromParentBtwState(parentSessionId: string, key: string): void {
    const state = this.parentBtwTabState.get(parentSessionId);
    if (!state) return;
    state.openKeys = state.openKeys.filter((k) => k !== key);
    if (state.activeKey === key) {
      state.activeKey = state.openKeys[state.openKeys.length - 1] ?? null;
    }
    if (state.openKeys.length === 0) {
      this.parentBtwTabState.delete(parentSessionId);
    }
  }

  private async respondSideQuestionInteraction(
    rec: SideQuestionRecord,
    interactionId: string,
    decision: string,
    answer?: string,
  ): Promise<void> {
    if (!rec.sessionId) return;
    try {
      if (answer !== undefined) {
        const parsed = decision === "custom" ? -1 : Number.parseInt(decision, 10);
        await rpc.respondInteraction({
          sessionId: rec.sessionId,
          interactionId,
          answer: { index: Number.isNaN(parsed) ? -1 : parsed, text: answer },
        });
      } else {
        await rpc.respondInteraction({
          sessionId: rec.sessionId,
          interactionId,
          decision,
        });
      }
      rec.tab?.refresh();
    } catch (err) {
      this.showToast(formatError(err), true);
    }
  }

  private async copyLatestSideQuestionAnswer(parentSessionId: string): Promise<boolean> {
    const parent = this.sessions.get(parentSessionId);
    if (this.getSessionSideQuestionRecords(parentSessionId).length === 0 && parent) {
      await this.hydrateSessionSideQuestions(
        parentSessionId,
        parent.handle.root,
        parent.handle.hostId ?? "",
      );
    }
    const activeCtrl = this.rightPanel?.getActiveController();
    let targetRec: SideQuestionRecord | undefined;
    if (activeCtrl instanceof SideQuestionTab) {
      const candidate = this.findSideQuestionByTabId(activeCtrl.id);
      if (candidate && candidate.parentSessionId === parentSessionId) {
        targetRec = candidate;
      }
    }
    const candidates = targetRec
      ? [targetRec, ...this.getSessionSideQuestionRecords(parentSessionId).filter((r) => r !== targetRec)]
      : this.getSessionSideQuestionRecords(parentSessionId);

    for (const rec of candidates) {
      if (rec.sessionView === null && rec.sessionId !== "") {
        await this.hydrateLiveSideQuestion(rec, { silent: true });
      }
      const answer = extractLatestSideQuestionAnswer(rec.sessionView?.items ?? []);
      if (answer) {
        await rpc.copyText(answer);
        this.showToast("Copied side question reply to clipboard.");
        return true;
      }
    }
    this.showToast("No side question response to copy yet.");
    return false;
  }

  private scrollTranscriptToItem(itemId: string): void {
    if (!itemId) return;
    const target = this.transcriptItemsEl.querySelector<HTMLElement>(
      `[data-item-id="${CSS.escape(itemId)}"]`,
    );
    target?.scrollIntoView({ behavior: "smooth", block: "center" });
  }

  private initBtwSelectionPill(): void {
    const pill = el(
      "button",
      {
        className: "sag-btw-selection-pill",
        attrs: {
          type: "button",
          hidden: "",
          "aria-label": "Ask side question about selected text",
        },
      },
      [
        createSlashIconSvg("btw", "sag-btw-sel-icon"),
        el("span", { text: "Ask /btw" }),
      ],
    );
    pill.addEventListener("mousedown", (ev) => {
      // Preserve WebKit text selection until click captures it.
      ev.preventDefault();
    });
    pill.addEventListener("click", (ev) => {
      ev.preventDefault();
      ev.stopPropagation();
      this.onBtwSelectionPillClick();
    });
    document.body.appendChild(pill);
    this.btwSelectionPillEl = pill;

    document.addEventListener("selectionchange", () => this.scheduleBtwSelectionCheck());
    this.transcriptEl.addEventListener("mouseup", () => this.scheduleBtwSelectionCheck());
    this.transcriptEl.addEventListener("keyup", () => this.scheduleBtwSelectionCheck());
    window.addEventListener("resize", () => this.hideBtwSelectionPill());
  }

  private scheduleBtwSelectionCheck(): void {
    if (this.btwSelectionRafId !== null) return;
    this.btwSelectionRafId = window.requestAnimationFrame(() => {
      this.btwSelectionRafId = null;
      this.updateBtwSelectionPill();
    });
  }

  private hideBtwSelectionPill(): void {
    this.btwSelectionPending = null;
    if (this.btwSelectionPillEl) {
      this.btwSelectionPillEl.hidden = true;
    }
  }

  private updateBtwSelectionPill(): void {
    const pill = this.btwSelectionPillEl;
    if (!pill || !this.activeSessionId) {
      this.hideBtwSelectionPill();
      return;
    }
    const sel = window.getSelection();
    if (!sel || sel.isCollapsed || sel.rangeCount === 0) {
      this.hideBtwSelectionPill();
      return;
    }
    const selectedText = sel.toString().trim();
    if (!selectedText) {
      this.hideBtwSelectionPill();
      return;
    }
    const range = sel.getRangeAt(0);
    if (
      !this.transcriptItemsEl.contains(range.startContainer) ||
      !this.transcriptItemsEl.contains(range.endContainer)
    ) {
      this.hideBtwSelectionPill();
      return;
    }
    const excludedSelector = "input, textarea, button, .sag-interaction-card";
    const startEl =
      range.startContainer instanceof Element
        ? range.startContainer
        : range.startContainer.parentElement;
    const endEl =
      range.endContainer instanceof Element
        ? range.endContainer
        : range.endContainer.parentElement;
    if (startEl?.closest(excludedSelector) || endEl?.closest(excludedSelector)) {
      this.hideBtwSelectionPill();
      return;
    }

    const rect = range.getBoundingClientRect();
    if (rect.width === 0 && rect.height === 0) {
      this.hideBtwSelectionPill();
      return;
    }

    const originNode = startEl?.closest<HTMLElement>("[data-item-id]");
    const originItemId = originNode?.getAttribute("data-item-id") ?? "";
    const originSnippet = formatQuotedSelectionForBtw(selectedText, 120);
    this.btwSelectionPending = { selectedText, originItemId, originSnippet };

    pill.hidden = false;
    const pillRect = pill.getBoundingClientRect();
    const pillW = pillRect.width || 104;
    const pillH = pillRect.height || 28;
    const margin = 8;
    const rawLeft = rect.left + rect.width / 2 - pillW / 2;
    const left = Math.max(margin, Math.min(window.innerWidth - pillW - margin, rawLeft));
    const aboveTop = rect.top - pillH - margin;
    const top =
      aboveTop >= margin
        ? aboveTop
        : Math.min(window.innerHeight - pillH - margin, rect.bottom + margin);

    pill.style.left = `${Math.round(left)}px`;
    pill.style.top = `${Math.round(top)}px`;
  }

  private onBtwSelectionPillClick(): void {
    const pending = this.btwSelectionPending;
    window.getSelection()?.removeAllRanges();
    this.hideBtwSelectionPill();
    if (!pending || !this.activeSessionId) return;
    this.openNewDraftSideQuestion(this.activeSessionId, {
      quotedSnippet: formatQuotedSelectionForBtw(pending.selectedText),
      originItemId: pending.originItemId,
      branchedFromPreview: pending.originSnippet,
    });
  }
}


