import { Application, Call, Events, clientId as wailsRuntimeClientId } from "@wailsio/runtime";
import {
  isWindowTargetedEventForSelf,
  parseWindowNameFromSearch,
} from "./window_mode_model.ts";
import type {
  ActiveModelItem,
  AppCheckUpdateResult,
  BgProcListResult,
  BgProcOutputResult,
  BootstrapResult,
  CatalogGetResult,
  ChangesAcceptParams,
  ChangesAcceptResult,
  ChangesDiffParams,
  ChangesDiffResult,
  ChangesListParams,
  ChangesListResult,
  ChangesRejectParams,
  ChangesRejectResult,
  ChangesRejectTurnParams,
  ChangesRejectTurnResult,
  ChangesUndoParams,
  ChangesUndoResult,
  CompleteResult,
  ComposerDraftRecord,
  ContentBlock,
  DaemonDescriptor,
  DaemonEvent,
  DesktopUIState,
  FSCopyParams,
  FSCopyResult,
  FSCreateParams,
  FSCreateResult,
  FSWriteParams,
  FSWriteResult,
  FSGitBranchesParams,
  FSGitBranchesResult,
  FSGitCheckoutParams,
  FSGitCheckoutResult,
  FSGitDiffParams,
  FSGitDiffResult,
  FSGitStatusParams,
  FSGitStatusResult,
  FSIndexParams,
  FSIndexResult,
  FSListParams,
  FSListResult,
  FSReadParams,
  FSReadResult,
  FSRenameParams,
  FSRenameResult,
  FSRestoreParams,
  FSRestoreResult,
  FSStatBatchParams,
  FSStatBatchResult,
  FSStatParams,
  FSStatResult,
  FSTrashListParams,
  FSTrashListResult,
  FSTrashParams,
  FSTrashPurgeParams,
  FSTrashPurgeResult,
  FSTrashResult,
  FSUnwatchParams,
  FSWatchParams,
  FSWatchResult,
  FilesDroppedEvent,
  FsCopyAcrossParams,
  FsCopyAcrossResult,
  FsDownloadParams,
  FsDownloadResult,
  FsLocalOpenParams,
  HooksListResult,
  HotExitRecord,
  MemoryGetResult,
  FsPrepareDropParams,
  FsPrepareDropResult,
  FsUploadDroppedParams,
  FsUploadDroppedResult,
  InitializeResult,
  LaunchFlags,
  LSPSendParams,
  LSPStartParams,
  LSPStartResult,
  LSPStopParams,
  MCPListResult,
  MCPOAuthStartResult,
  MCPServerForm,
  ModelsListResult,
  ModelsSelectResult,
  ModesGetResult,
  OKResult,
  OpenWindowParams,
  OpsInvokeParams,
  OpsInvokeResult,
  OpsListResult,
  PlanGetResult,
  PlanRespondParams,
  PlanRespondResult,
  PlanSaveParams,
  PlanSaveResult,
  ProvidersCurateResult,
  ProvidersSaveCustomResult,
  TerminalAckParams,
  TerminalAttachParams,
  TerminalAttachResult,
  TerminalCreateParams,
  TerminalCreateResult,
  TerminalIDParams,
  TerminalInfo,
  TerminalListParams,
  TerminalListResult,
  TerminalRenameParams,
  TerminalResizeParams,
  TerminalWriteParams,
  ProjectListResult,
  ProjectRef,
  ProjectSetRunAsParams,
  ProjectSetRunAsResult,
  PromptAttachmentsDroppedEvent,
  PromptsGetResult,
  PromptsListResult,
  PromptsSelectResult,
  ProvidersDiscoverResult,
  ProvidersListResult,
  ProvidersTestResult,
  ReasoningCycleResult,
  RemoteBrowseResult,
  RemoteDiscoverGCPParams,
  RemoteDiscoverGCPResult,
  RemoteHostItem,
  RemoteImportComputeINIParams,
  RemoteImportComputeINIResult,
  RemoteListResult,
  RemoteProvisionResult,
  RemoteSaveParams,
  RemoteTestResult,
  SessionAttachResult,
  SessionForkParams,
  SessionForkResult,
  SessionHandle,
  SessionListParams,
  SessionListResult,
  SessionHistoryResult,
  SessionPromoteResult,
  SessionRewindParams,
  SessionRewindResult,
  SessionSnapshotResult,
  SessionYoloResult,
  SettingsGetResult,
  SettingsWriteResult,
  StatusSnapshot,
  GoogleChatSetParams,
  GoogleChatStatusResult,
  TeamConfigureParams,
  TeamConfigureResult,
  TeamTakeOverParams,
  TeamTakeOverResult,
  ToolsListResult,
  UploadProgressEvent,
  WindowSpec,
} from "./types.ts";

const SERVICE_PREFIX =
  "github.com/undeadindustries/sagittarius/desktop/internal/bridge.Service";

const WINDOW_NAME_HINT =
  typeof window !== "undefined" && window.location
    ? parseWindowNameFromSearch(window.location.search)
    : "";

async function invoke<T>(method: string, ...args: unknown[]): Promise<T> {
  const result: unknown = await Call.ByName(`${SERVICE_PREFIX}.${method}`, ...args);
  return result as T;
}

/** Builds a `SessionListParams` payload omitting unset optional fields. */
export function buildSessionListFilteredParams(
  root: string,
  scope: string,
  parentSessionId: string,
  hostId: string,
): SessionListParams {
  return {
    root,
    scope,
    ...(parentSessionId ? { parentSessionId } : {}),
    ...(hostId ? { hostId } : {}),
  };
}

export const rpc = {
  bootstrap(): Promise<BootstrapResult> {
    if (WINDOW_NAME_HINT) {
      return invoke<BootstrapResult>(
        "BootstrapWindow",
        WINDOW_NAME_HINT,
        wailsRuntimeClientId ?? "",
      );
    }
    return invoke<BootstrapResult>("Bootstrap");
  },
  saveUIState(state: DesktopUIState): Promise<void> {
    return invoke<void>("SaveUIState", state);
  },
  daemonInfo(): Promise<DaemonDescriptor> {
    return invoke<DaemonDescriptor>("DaemonInfo");
  },
  pickProjectFolder(): Promise<string> {
    return invoke<string>("PickProjectFolder");
  },
  /** Lists a local directory ("" / "~" = home) for folder autocomplete. */
  listLocalDirs(path = ""): Promise<RemoteBrowseResult> {
    return invoke<RemoteBrowseResult>("ListLocalDirs", path);
  },
  pickPromptImages(): Promise<ContentBlock[] | null> {
    return invoke<ContentBlock[] | null>("PickPromptImages");
  },
  pickPromptAttachments(): Promise<ContentBlock[] | null> {
    return invoke<ContentBlock[] | null>("PickPromptAttachments");
  },
  /** Reads a chosen Markdown/text file on this machine; empty body = cancelled. */
  pickPromptFile(): Promise<{ name: string; body: string }> {
    return invoke<{ name: string; body: string }>("PickPromptFile");
  },
  copyText(text: string): Promise<void> {
    return invoke<void>("CopyText", text);
  },
  openExternalURL(url: string): Promise<void> {
    return invoke<void>("OpenExternalURL", url);
  },
  /** Quits the desktop app (same path as the Quit menu item). */
  quitApp(): Promise<void> {
    return Application.Quit();
  },
  setUnsavedEditors(count: number): Promise<void> {
    return invoke<void>("SetUnsavedEditors", count);
  },
  async confirmForceQuit(): Promise<void> {
    await invoke<void>("AllowForceQuit");
    return Application.Quit();
  },
  async confirmCloseWindow(): Promise<void> {
    await invoke<void>("AllowCloseWindow");
    return invoke<void>("CloseCurrentWindow");
  },
  openWindow(params: OpenWindowParams): Promise<WindowSpec> {
    return invoke<WindowSpec>("OpenWindow", params);
  },
  setWindowTitle(title: string): Promise<void> {
    return invoke<void>("SetWindowTitle", title);
  },
  claimHotExitWorkspace(wsKey: string): Promise<boolean> {
    return invoke<boolean>("ClaimHotExitWorkspace", wsKey);
  },
  requestNotificationPermission(): Promise<boolean> {
    return invoke<boolean>("RequestNotificationPermission");
  },

  projectList(): Promise<ProjectListResult> {
    return invoke<ProjectListResult>("ProjectList");
  },
  projectOpen(root: string, hostId = ""): Promise<ProjectRef> {
    if (hostId) {
      return invoke<ProjectRef>("ProjectOpenWithHost", hostId, root);
    }
    return invoke<ProjectRef>("ProjectOpen", root);
  },
  projectCreate(path: string, gitInit: boolean, hostId = ""): Promise<ProjectRef> {
    if (hostId) {
      return invoke<ProjectRef>("ProjectCreateWithHost", hostId, path, gitInit);
    }
    return invoke<ProjectRef>("ProjectCreate", path, gitInit);
  },

  sessionList(
    root = "",
    scope = "",
    parentSessionId = "",
    hostId = "",
  ): Promise<SessionListResult> {
    if (parentSessionId || hostId) {
      return invoke<SessionListResult>(
        "SessionListFiltered",
        buildSessionListFilteredParams(root, scope, parentSessionId, hostId),
      );
    }
    return invoke<SessionListResult>("SessionList", root, scope);
  },
  sessionFork(params: SessionForkParams): Promise<SessionForkResult> {
    return invoke<SessionForkResult>("SessionFork", params);
  },
  sessionPromote(sessionId: string): Promise<SessionPromoteResult> {
    return invoke<SessionPromoteResult>("SessionPromote", sessionId);
  },
  sessionRewind(params: SessionRewindParams): Promise<SessionRewindResult> {
    return invoke<SessionRewindResult>("SessionRewind", params);
  },
  teamConfigure(params: TeamConfigureParams): Promise<TeamConfigureResult> {
    return invoke<TeamConfigureResult>("TeamConfigure", params);
  },
  teamTakeOver(params: TeamTakeOverParams): Promise<TeamTakeOverResult> {
    return invoke<TeamTakeOverResult>("TeamTakeOver", params);
  },
  googleChatStatus(): Promise<GoogleChatStatusResult> {
    return invoke<GoogleChatStatusResult>("GoogleChatStatus");
  },
  googleChatSet(params: GoogleChatSetParams): Promise<GoogleChatStatusResult> {
    return invoke<GoogleChatStatusResult>("GoogleChatSet", params);
  },
  sessionNew(params: {
    root: string;
    hostId?: string;
    mode?: string;
    model?: string;
    approval?: string;
    yolo?: boolean;
    readOnly?: boolean;
    temporary?: boolean;
    general?: boolean;
  }): Promise<SessionHandle> {
    return invoke<SessionHandle>("SessionNew", params);
  },
  sessionResume(params: {
    root: string;
    hostId?: string;
    ref: string;
    mode?: string;
    model?: string;
    approval?: string;
    yolo?: boolean;
    readOnly?: boolean;
  }): Promise<SessionHandle> {
    return invoke<SessionHandle>("SessionResume", params);
  },
  sessionAttach(sessionId: string, afterSeq: number): Promise<SessionAttachResult> {
    return invoke<SessionAttachResult>("SessionAttach", sessionId, afterSeq);
  },
  sessionDetach(sessionId: string): Promise<void> {
    return invoke<void>("SessionDetach", sessionId);
  },
  sessionClose(sessionId: string): Promise<void> {
    return invoke<void>("SessionClose", sessionId);
  },
  /** Deletes a saved (not live) chat by exact ID. Requires admin capability. */
  sessionDelete(root: string, sessionId: string, hostId = ""): Promise<OKResult> {
    return invoke<OKResult>("SessionDelete", hostId, root, sessionId);
  },
  /** Archives or unarchives a chat by exact ID. Archiving a live idle chat closes it. */
  sessionArchive(
    root: string,
    sessionId: string,
    archived: boolean,
    hostId = "",
  ): Promise<OKResult> {
    return invoke<OKResult>("SessionArchive", hostId, root, sessionId, archived);
  },
  /** Drops a project from the sidebar list; its chats stay on disk. */
  projectForget(root: string, hostId = ""): Promise<OKResult> {
    return invoke<OKResult>("ProjectForget", hostId, root);
  },
  /** Configures or clears per-workspace sudo -u elevation. */
  projectSetRunAs(params: ProjectSetRunAsParams): Promise<ProjectSetRunAsResult> {
    return invoke<ProjectSetRunAsResult>("ProjectSetRunAs", params);
  },
  sessionSnapshot(sessionId: string): Promise<SessionSnapshotResult> {
    return invoke<SessionSnapshotResult>("SessionSnapshot", sessionId);
  },
  /** Snapshot with a transcript tail of `limit` rows, or none at all. */
  sessionSnapshotOpts(
    sessionId: string,
    limit: number,
    omitTranscript: boolean,
  ): Promise<SessionSnapshotResult> {
    return invoke<SessionSnapshotResult>("SessionSnapshotOpts", sessionId, limit, omitTranscript);
  },
  /** Older transcript rows ending just before absolute index `before`. */
  sessionHistory(sessionId: string, before: number, limit: number): Promise<SessionHistoryResult> {
    return invoke<SessionHistoryResult>("SessionHistory", sessionId, before, limit);
  },
  sessionYolo(sessionId: string): Promise<SessionYoloResult> {
    return invoke<SessionYoloResult>("SessionYolo", sessionId);
  },

  prompt(sessionId: string, content: ContentBlock[], clientId = ""): Promise<string> {
    if (clientId) {
      return invoke<string>("PromptWithClient", sessionId, content, clientId);
    }
    return invoke<string>("Prompt", sessionId, content);
  },
  cancel(sessionId: string, turnId = ""): Promise<void> {
    return invoke<void>("Cancel", sessionId, turnId);
  },
  pauseSession(sessionId: string, turnId = "", note = ""): Promise<string> {
    return invoke<string>("Pause", sessionId, turnId, note);
  },
  resumePausedSession(sessionId: string, note = ""): Promise<string> {
    return invoke<string>("ResumePaused", sessionId, note);
  },
  respondInteraction(params: {
    sessionId: string;
    interactionId: string;
    decision?: string;
    answer?: { index: number; text: string };
  }): Promise<void> {
    return invoke<void>("RespondInteraction", params);
  },
  shellInput(params: {
    sessionId: string;
    toolCallId: string;
    data?: string;
    focus?: boolean;
  }): Promise<void> {
    return invoke<void>("ShellInput", params);
  },
  subagentCancel(sessionId: string, toolCallId: string): Promise<OKResult> {
    return invoke<OKResult>("SubagentCancel", sessionId, toolCallId);
  },

  opsList(sessionId: string): Promise<OpsListResult> {
    return invoke<OpsListResult>("OpsList", sessionId);
  },
  opsInvoke(params: OpsInvokeParams): Promise<OpsInvokeResult> {
    return invoke<OpsInvokeResult>("OpsInvoke", params);
  },
  complete(sessionId: string, input: string, cursor: number): Promise<CompleteResult> {
    return invoke<CompleteResult>("Complete", { sessionId, input, cursor });
  },

  settingsGet(scope: string, root: string, hostId = ""): Promise<SettingsGetResult> {
    if (hostId) {
      return invoke<SettingsGetResult>("SettingsGetWithHost", scope, hostId, root);
    }
    return invoke<SettingsGetResult>("SettingsGet", scope, root);
  },
  settingsSet(params: {
    scope: string;
    root?: string;
    hostId?: string;
    key: string;
    value: string;
    ifVersion?: number;
  }): Promise<SettingsWriteResult> {
    return invoke<SettingsWriteResult>("SettingsSet", params);
  },
  settingsClear(params: {
    scope: string;
    root?: string;
    hostId?: string;
    key: string;
    ifVersion?: number;
  }): Promise<SettingsWriteResult> {
    return invoke<SettingsWriteResult>("SettingsClear", params);
  },

  remoteList(): Promise<RemoteListResult> {
    return invoke<RemoteListResult>("RemoteList");
  },
  remoteSave(params: RemoteSaveParams): Promise<RemoteHostItem> {
    return invoke<RemoteHostItem>("RemoteSave", params);
  },
  remoteRemove(id: string): Promise<void> {
    return invoke<void>("RemoteRemove", id);
  },
  remoteTest(id: string): Promise<RemoteTestResult> {
    return invoke<RemoteTestResult>("RemoteTest", id);
  },
  remoteProvision(id: string, confirm: boolean): Promise<RemoteProvisionResult> {
    return invoke<RemoteProvisionResult>("RemoteProvision", id, confirm);
  },
  remoteAcceptSkew(id: string): Promise<void> {
    return invoke<void>("RemoteAcceptSkew", id);
  },
  remoteBrowse(id: string, path = ""): Promise<RemoteBrowseResult> {
    return invoke<RemoteBrowseResult>("RemoteBrowse", id, path);
  },
  remoteDiscoverGCP(params: RemoteDiscoverGCPParams): Promise<RemoteDiscoverGCPResult> {
    return invoke<RemoteDiscoverGCPResult>("RemoteDiscoverGCP", params);
  },
  remoteImportComputeIni(params: RemoteImportComputeINIParams): Promise<RemoteImportComputeINIResult> {
    return invoke<RemoteImportComputeINIResult>("RemoteImportComputeINI", params);
  },

  providersList(sessionId: string): Promise<ProvidersListResult> {
    return invoke<ProvidersListResult>("ProvidersList", sessionId);
  },
  providersSwitch(params: {
    sessionId: string;
    providerId: string;
    scope?: string;
  }): Promise<StatusSnapshot> {
    return invoke<StatusSnapshot>("ProvidersSwitch", params);
  },
  providersSaveCustom(params: {
    sessionId: string;
    providerId?: string;
    displayName?: string;
    baseUrl?: string;
    apiKeyEnvVar?: string;
    wireFormat?: string;
    defaultModel?: string;
    defaultContextLimit?: number;
    workspaceId?: string;
    apiKey?: string;
    isNew?: boolean;
    scope?: string;
    activate?: boolean;
  }): Promise<ProvidersSaveCustomResult> {
    return invoke<ProvidersSaveCustomResult>("ProvidersSaveCustom", params);
  },
  providersRemoveCustom(sessionId: string, providerId: string): Promise<void> {
    return invoke<void>("ProvidersRemoveCustom", sessionId, providerId);
  },
  providersSecret(params: {
    sessionId: string;
    providerId: string;
    kind: "apiKey" | "serviceAccount";
    value?: string;
    clear?: boolean;
  }): Promise<OKResult> {
    return invoke<OKResult>("ProvidersSecret", params);
  },
  providersSetting(params: {
    sessionId: string;
    providerId: string;
    scope?: string;
    key?: string;
    value?: string;
    clear?: boolean;
    resetAll?: boolean;
    systemPromptPreset?: string;
  }): Promise<OKResult> {
    return invoke<OKResult>("ProvidersSetting", params);
  },
  providersDiscover(
    sessionId: string,
    providerId: string,
  ): Promise<ProvidersDiscoverResult> {
    return invoke<ProvidersDiscoverResult>("ProvidersDiscover", sessionId, providerId);
  },
  providersCurate(params: {
    sessionId: string;
    providerId: string;
    scope?: string;
    models: string[];
  }): Promise<ProvidersCurateResult> {
    return invoke<ProvidersCurateResult>("ProvidersCurate", params);
  },
  providersTest(sessionId: string, providerId: string): Promise<ProvidersTestResult> {
    return invoke<ProvidersTestResult>("ProvidersTest", sessionId, providerId);
  },

  onboardingPrepare(params: {
    sessionId: string;
    kind: "gemini" | "vertex" | "enterprise" | "preset" | "custom";
    presetId?: string;
    apiKey?: string;
    baseUrl?: string;
    serviceAccountJson?: string;
    project?: string;
    location?: string;
    engine?: string;
  }): Promise<{ providerId: string }> {
    return invoke<{ providerId: string }>("OnboardingPrepare", params);
  },
  onboardingComplete(params: {
    sessionId: string;
    providerId: string;
    model: string;
  }): Promise<SessionHandle> {
    return invoke<SessionHandle>("OnboardingComplete", params);
  },

  modelsList(sessionId: string): Promise<ModelsListResult> {
    return invoke<ModelsListResult>("ModelsList", sessionId);
  },
  modelsSelect(params: {
    sessionId: string;
    providerId?: string;
    model?: string;
    orchestrator?: boolean;
    scope?: string;
  }): Promise<ModelsSelectResult> {
    return invoke<ModelsSelectResult>("ModelsSelect", params);
  },
  modelsSetting(params: {
    sessionId: string;
    providerId: string;
    model: string;
    scope?: string;
    key: string;
    value?: string;
    clear?: boolean;
  }): Promise<void> {
    return invoke<void>("ModelsSetting", params);
  },
  reasoningCycle(sessionId: string): Promise<ReasoningCycleResult> {
    return invoke<ReasoningCycleResult>("ReasoningCycle", sessionId);
  },

  modesGet(sessionId: string): Promise<ModesGetResult> {
    return invoke<ModesGetResult>("ModesGet", sessionId);
  },
  modesSet(params: {
    sessionId: string;
    target: "modes" | "subagents" | "subagents_enabled" | "orchestrator";
    slot?: string;
    providerId?: string;
    model?: string;
    scope?: string;
    clear?: boolean;
    resetAll?: boolean;
    enabled?: boolean;
  }): Promise<OKResult> {
    return invoke<OKResult>("ModesSet", params);
  },

  planGet(sessionId: string, path: string): Promise<PlanGetResult> {
    return invoke<PlanGetResult>("PlanGet", sessionId, path);
  },
  planSave(params: PlanSaveParams): Promise<PlanSaveResult> {
    return invoke<PlanSaveResult>("PlanSave", params);
  },
  planRespond(params: PlanRespondParams): Promise<PlanRespondResult> {
    return invoke<PlanRespondResult>("PlanRespond", params);
  },

  mcpList(sessionId: string): Promise<MCPListResult> {
    return invoke<MCPListResult>("MCPList", sessionId);
  },
  mcpSave(params: {
    sessionId: string;
    originalName?: string;
    originalScope?: string;
    scope?: string;
    clearBearerToken?: boolean;
    form: MCPServerForm;
  }): Promise<void> {
    return invoke<void>("MCPSave", params);
  },
  mcpRemove(sessionId: string, name: string): Promise<void> {
    return invoke<void>("MCPRemove", sessionId, name);
  },
  mcpToggle(sessionId: string, name: string, disabled: boolean): Promise<void> {
    return invoke<void>("MCPToggle", { sessionId, name, disabled });
  },
  mcpReload(sessionId: string): Promise<OKResult> {
    return invoke<OKResult>("MCPReload", sessionId);
  },
  mcpOAuthStart(sessionId: string, name: string): Promise<MCPOAuthStartResult> {
    return invoke<MCPOAuthStartResult>("MCPOAuthStart", sessionId, name);
  },
  mcpOAuthWait(sessionId: string, flowId: string): Promise<OKResult> {
    return invoke<OKResult>("MCPOAuthWait", sessionId, flowId);
  },
  mcpOAuthComplete(sessionId: string, flowId: string, callbackUrl: string): Promise<OKResult> {
    return invoke<OKResult>("MCPOAuthComplete", sessionId, flowId, callbackUrl);
  },
  mcpOAuthCancel(sessionId: string, flowId: string): Promise<void> {
    return invoke<void>("MCPOAuthCancel", sessionId, flowId);
  },
  mcpOAuthLogout(sessionId: string, name: string): Promise<OKResult> {
    return invoke<OKResult>("MCPOAuthLogout", sessionId, name);
  },

  toolsList(sessionId: string): Promise<ToolsListResult> {
    return invoke<ToolsListResult>("ToolsList", sessionId);
  },
  toolsToggle(params: {
    sessionId: string;
    server: string;
    tool: string;
    enabled?: boolean;
    readOnly?: boolean;
  }): Promise<void> {
    return invoke<void>("ToolsToggle", params);
  },
  toolsReload(sessionId: string): Promise<void> {
    return invoke<void>("ToolsReload", sessionId);
  },

  promptsList(sessionId: string): Promise<PromptsListResult> {
    return invoke<PromptsListResult>("PromptsList", sessionId);
  },
  promptsGet(sessionId: string, name: string): Promise<PromptsGetResult> {
    return invoke<PromptsGetResult>("PromptsGet", sessionId, name);
  },
  promptsSelect(params: {
    sessionId: string;
    presetId?: string;
    scope?: string;
  }): Promise<PromptsSelectResult> {
    return invoke<PromptsSelectResult>("PromptsSelect", params);
  },
  promptsSave(params: {
    sessionId: string;
    name: string;
    body?: string;
    importPath?: string;
    create?: boolean;
    renameFrom?: string;
  }): Promise<OKResult> {
    return invoke<OKResult>("PromptsSave", params);
  },
  promptsDelete(sessionId: string, name: string): Promise<OKResult> {
    return invoke<OKResult>("PromptsDelete", sessionId, name);
  },

  memoryGet(sessionId: string): Promise<MemoryGetResult> {
    return invoke<MemoryGetResult>("MemoryGet", sessionId);
  },
  memoryMutate(params: {
    sessionId: string;
    action:
      | "add"
      | "remove"
      | "compactPreview"
      | "compactApply"
      | "compactAbort"
      | "reload"
      | "constraintAdd"
      | "constraintsClear"
      | "setReadOnly";
    scope?: string;
    text?: string;
    index?: number;
    readOnly?: boolean;
  }): Promise<OKResult> {
    return invoke<OKResult>("MemoryMutate", params);
  },

  hooksList(sessionId: string): Promise<HooksListResult> {
    return invoke<HooksListResult>("HooksList", sessionId);
  },
  hooksMutate(params: {
    sessionId: string;
    action:
      | "enable"
      | "disable"
      | "enableAll"
      | "disableAll"
      | "trust"
      | "trustAll"
      | "reload"
      | "test";
    name?: string;
    event?: string;
    source?: string;
    command?: string;
  }): Promise<OKResult> {
    return invoke<OKResult>("HooksMutate", params);
  },

  catalogGet(sessionId: string): Promise<CatalogGetResult> {
    return invoke<CatalogGetResult>("CatalogGet", sessionId);
  },
  catalogReload(
    sessionId: string,
    target: "skills" | "agents" | "all",
  ): Promise<OKResult> {
    return invoke<OKResult>("CatalogReload", sessionId, target);
  },

  bgProcList(sessionId: string): Promise<BgProcListResult> {
    return invoke<BgProcListResult>("BgProcList", sessionId);
  },
  bgProcOutput(sessionId: string, pid: number): Promise<BgProcOutputResult> {
    return invoke<BgProcOutputResult>("BgProcOutput", sessionId, pid);
  },
  bgProcKill(sessionId: string, pid: number): Promise<void> {
    return invoke<void>("BgProcKill", sessionId, pid);
  },

  fsList(params: FSListParams): Promise<FSListResult> {
    return invoke<FSListResult>("FsList", params);
  },
  fsStat(params: FSStatParams): Promise<FSStatResult> {
    return invoke<FSStatResult>("FsStat", params);
  },
  fsStatBatch(params: FSStatBatchParams): Promise<FSStatBatchResult> {
    return invoke<FSStatBatchResult>("FsStatBatch", params);
  },
  fsRead(params: FSReadParams): Promise<FSReadResult> {
    return invoke<FSReadResult>("FsRead", params);
  },
  fsIndex(params: FSIndexParams): Promise<FSIndexResult> {
    return invoke<FSIndexResult>("FsIndex", params);
  },
  fsGitStatus(params: FSGitStatusParams): Promise<FSGitStatusResult> {
    return invoke<FSGitStatusResult>("FsGitStatus", params);
  },
  fsGitDiff(params: FSGitDiffParams): Promise<FSGitDiffResult> {
    return invoke<FSGitDiffResult>("FsGitDiff", params);
  },
  fsGitBranches(params: FSGitBranchesParams): Promise<FSGitBranchesResult> {
    return invoke<FSGitBranchesResult>("FsGitBranches", params);
  },
  fsGitCheckout(params: FSGitCheckoutParams): Promise<FSGitCheckoutResult> {
    return invoke<FSGitCheckoutResult>("FsGitCheckout", params);
  },
  changesList(params: ChangesListParams): Promise<ChangesListResult> {
    return invoke<ChangesListResult>("ChangesList", params);
  },
  changesDiff(params: ChangesDiffParams): Promise<ChangesDiffResult> {
    return invoke<ChangesDiffResult>("ChangesDiff", params);
  },
  changesReject(params: ChangesRejectParams): Promise<ChangesRejectResult> {
    return invoke<ChangesRejectResult>("ChangesReject", params);
  },
  changesRejectTurn(params: ChangesRejectTurnParams): Promise<ChangesRejectTurnResult> {
    return invoke<ChangesRejectTurnResult>("ChangesRejectTurn", params);
  },
  changesAccept(params: ChangesAcceptParams): Promise<ChangesAcceptResult> {
    return invoke<ChangesAcceptResult>("ChangesAccept", params);
  },
  changesUndo(params: ChangesUndoParams): Promise<ChangesUndoResult> {
    return invoke<ChangesUndoResult>("ChangesUndo", params);
  },
  fsCreate(params: FSCreateParams): Promise<FSCreateResult> {
    return invoke<FSCreateResult>("FsCreate", params);
  },
  fsWrite(params: FSWriteParams): Promise<FSWriteResult> {
    return invoke<FSWriteResult>("FsWrite", params);
  },
  fsRename(params: FSRenameParams): Promise<FSRenameResult> {
    return invoke<FSRenameResult>("FsRename", params);
  },
  fsCopy(params: FSCopyParams): Promise<FSCopyResult> {
    return invoke<FSCopyResult>("FsCopy", params);
  },
  fsTrash(params: FSTrashParams): Promise<FSTrashResult> {
    return invoke<FSTrashResult>("FsTrash", params);
  },
  fsRestore(params: FSRestoreParams): Promise<FSRestoreResult> {
    return invoke<FSRestoreResult>("FsRestore", params);
  },
  fsTrashList(params: FSTrashListParams): Promise<FSTrashListResult> {
    return invoke<FSTrashListResult>("FsTrashList", params);
  },
  fsTrashPurge(params: FSTrashPurgeParams): Promise<FSTrashPurgeResult> {
    return invoke<FSTrashPurgeResult>("FsTrashPurge", params);
  },
  fsWatch(params: FSWatchParams): Promise<FSWatchResult> {
    return invoke<FSWatchResult>("FsWatch", params);
  },
  fsUnwatch(params: FSUnwatchParams): Promise<void> {
    return invoke<void>("FsUnwatch", params);
  },
  fsPrepareDrop(params: FsPrepareDropParams): Promise<FsPrepareDropResult> {
    return invoke<FsPrepareDropResult>("FsPrepareDrop", params);
  },
  fsUploadDropped(params: FsUploadDroppedParams): Promise<FsUploadDroppedResult> {
    return invoke<FsUploadDroppedResult>("FsUploadDropped", params);
  },
  fsCancelUpload(jobId: string): Promise<void> {
    return invoke<void>("FsCancelUpload", jobId);
  },
  fsDiscardDrop(token: string): Promise<void> {
    return invoke<void>("FsDiscardDrop", token);
  },
  fsDownload(params: FsDownloadParams): Promise<FsDownloadResult> {
    return invoke<FsDownloadResult>("FsDownload", params);
  },
  fsReveal(params: FsLocalOpenParams): Promise<void> {
    return invoke<void>("FsReveal", params);
  },
  fsOpenDefault(params: FsLocalOpenParams): Promise<void> {
    return invoke<void>("FsOpenDefault", params);
  },
  fsCopyAcross(params: FsCopyAcrossParams): Promise<FsCopyAcrossResult> {
    return invoke<FsCopyAcrossResult>("FsCopyAcross", params);
  },

  hotExitSave(rec: HotExitRecord): Promise<void> {
    return invoke<void>("HotExitSave", rec);
  },
  hotExitDelete(wsKey: string, relPath: string): Promise<void> {
    return invoke<void>("HotExitDelete", wsKey, relPath);
  },
  hotExitList(wsKey: string): Promise<HotExitRecord[]> {
    return invoke<HotExitRecord[]>("HotExitList", wsKey);
  },
  hotExitRename(wsKey: string, fromRel: string, toRel: string): Promise<void> {
    return invoke<void>("HotExitRename", wsKey, fromRel, toRel);
  },
  hotExitDiscardAll(wsKey: string): Promise<void> {
    return invoke<void>("HotExitDiscardAll", wsKey);
  },

  terminalCreate(params: TerminalCreateParams): Promise<TerminalCreateResult> {
    return invoke<TerminalCreateResult>("TerminalCreate", params);
  },
  terminalList(params: TerminalListParams): Promise<TerminalListResult> {
    return invoke<TerminalListResult>("TerminalList", params);
  },
  terminalAttach(params: TerminalAttachParams): Promise<TerminalAttachResult> {
    return invoke<TerminalAttachResult>("TerminalAttach", params);
  },
  terminalDetach(params: TerminalIDParams): Promise<OKResult> {
    return invoke<OKResult>("TerminalDetach", params);
  },
  terminalWrite(params: TerminalWriteParams): Promise<OKResult> {
    return invoke<OKResult>("TerminalWrite", params);
  },
  terminalResize(params: TerminalResizeParams): Promise<OKResult> {
    return invoke<OKResult>("TerminalResize", params);
  },
  terminalRename(params: TerminalRenameParams): Promise<TerminalInfo> {
    return invoke<TerminalInfo>("TerminalRename", params);
  },
  terminalAck(params: TerminalAckParams): Promise<OKResult> {
    return invoke<OKResult>("TerminalAck", params);
  },
  terminalKill(params: TerminalIDParams): Promise<OKResult> {
    return invoke<OKResult>("TerminalKill", params);
  },

  /** Starts (or reuses) the editor language server for a workspace + language. */
  lspStart(params: LSPStartParams): Promise<LSPStartResult> {
    return invoke<LSPStartResult>("LSPStart", params);
  },
  /** Forwards one raw LSP message; responses arrive as lsp_message events. */
  lspSend(params: LSPSendParams): Promise<OKResult> {
    return invoke<OKResult>("LSPSend", params);
  },
  lspStop(params: LSPStopParams): Promise<OKResult> {
    return invoke<OKResult>("LSPStop", params);
  },

  appCheckUpdate(): Promise<AppCheckUpdateResult> {
    return invoke<AppCheckUpdateResult>("AppCheckUpdate");
  },
  composerDraftSave(rec: ComposerDraftRecord): Promise<void> {
    return invoke<void>("ComposerDraftSave", rec);
  },
  composerDraftLoad(key: string): Promise<ComposerDraftRecord | null> {
    return invoke<ComposerDraftRecord | null>("ComposerDraftLoad", key);
  },
  composerDraftDelete(key: string): Promise<void> {
    return invoke<void>("ComposerDraftDelete", key);
  },

  onDaemonEvent(cb: (ev: DaemonEvent) => void): () => void {
    return Events.On("sagittarius:event", (wailsEv) => {
      if (!isWindowTargetedEventForSelf(WINDOW_NAME_HINT, wailsEv.sender)) return;
      const data: unknown = wailsEv.data;
      if (data && typeof data === "object") {
        cb(data as DaemonEvent);
      }
    });
  },
  onLaunchHandOff(cb: (flags: LaunchFlags) => void): () => void {
    return Events.On("sagittarius:handoff", (wailsEv) => {
      if (!isWindowTargetedEventForSelf(WINDOW_NAME_HINT, wailsEv.sender)) return;
      const data: unknown = wailsEv.data;
      if (data && typeof data === "object") {
        cb(data as LaunchFlags);
      }
    });
  },
  onMenuAction(cb: (action: string) => void): () => void {
    return Events.On("sagittarius:menu", (wailsEv) => {
      if (!isWindowTargetedEventForSelf(WINDOW_NAME_HINT, wailsEv.sender)) return;
      if (typeof wailsEv.data === "string") {
        cb(wailsEv.data);
      }
    });
  },
  /** Fires after the Go bridge re-establishes a lost daemon connection. */
  onReconnected(cb: (initInfo?: InitializeResult) => void): () => void {
    return Events.On("sagittarius:reconnected", (wailsEv) => {
      if (!isWindowTargetedEventForSelf(WINDOW_NAME_HINT, wailsEv.sender)) return;
      const data: unknown = wailsEv.data;
      if (data && typeof data === "object") {
        cb(data as InitializeResult);
      } else {
        cb(undefined);
      }
    });
  },
  onConfirmQuit(cb: () => void): () => void {
    return Events.On("sagittarius:confirm-quit", (wailsEv) => {
      if (!isWindowTargetedEventForSelf(WINDOW_NAME_HINT, wailsEv.sender)) return;
      cb();
    });
  },
  onConfirmCloseWindow(cb: () => void): () => void {
    return Events.On("sagittarius:confirm-close-window", (wailsEv) => {
      if (!isWindowTargetedEventForSelf(WINDOW_NAME_HINT, wailsEv.sender)) return;
      cb();
    });
  },
  onListsChanged(cb: () => void): () => void {
    return Events.On("sagittarius:lists-changed", () => {
      cb();
    });
  },
  onFilesDropped(cb: (ev: FilesDroppedEvent) => void): () => void {
    return Events.On("sagittarius:files-dropped", (wailsEv) => {
      if (!isWindowTargetedEventForSelf(WINDOW_NAME_HINT, wailsEv.sender)) return;
      const data: unknown = wailsEv.data;
      if (data && typeof data === "object") {
        cb(data as FilesDroppedEvent);
      }
    });
  },
  onPromptAttachmentsDropped(cb: (ev: PromptAttachmentsDroppedEvent) => void): () => void {
    return Events.On("sagittarius:prompt-attachments-dropped", (wailsEv) => {
      if (!isWindowTargetedEventForSelf(WINDOW_NAME_HINT, wailsEv.sender)) return;
      const data: unknown = wailsEv.data;
      if (data && typeof data === "object") {
        cb(data as PromptAttachmentsDroppedEvent);
      }
    });
  },
  onUploadProgress(cb: (ev: UploadProgressEvent) => void): () => void {
    return Events.On("sagittarius:upload-progress", (wailsEv) => {
      if (!isWindowTargetedEventForSelf(WINDOW_NAME_HINT, wailsEv.sender)) return;
      const data: unknown = wailsEv.data;
      if (data && typeof data === "object") {
        cb(data as UploadProgressEvent);
      }
    });
  },
  onNotificationWarning(cb: (reason: string) => void): () => void {
    return Events.On("sagittarius:notification-warning", (wailsEv) => {
      cb(typeof wailsEv.data === "string" ? wailsEv.data : "unavailable");
    });
  },
};

export type { ActiveModelItem };
