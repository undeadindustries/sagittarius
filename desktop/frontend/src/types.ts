// Wire types mirroring pkg/protocol and desktop/internal/bridge.

import type { EditorLayoutNode } from "./split_tree.ts";
export type { EditorLayoutLeaf, EditorLayoutNode, EditorLayoutSplit, SplitDirection } from "./split_tree.ts";

export interface DaemonDescriptor {
  version: string;
  commit?: string;
  pid: number;
  startedAt: string;
  home: string;
  socketPath?: string;
  activeSessions: number;
  activeTurns: number;
  restartPending?: boolean;
}

export interface Capabilities {
  images?: boolean;
  operations?: boolean;
  settings?: boolean;
  toolHost?: boolean;
  overlays?: boolean;
  fs?: boolean;
  fsCopyAcross?: boolean;
  fsWatch?: boolean;
  changes?: boolean;
  terminal?: boolean;
  editorLsp?: boolean;
}

export interface InitializeResult {
  protocolVersion: number;
  daemon: DaemonDescriptor;
  capabilities: Capabilities;
  credentialBackend?: string;
  hostOS: string;
  hostArch: string;
}

export interface ProjectRef {
  root: string;
  hostId?: string;
  slug?: string;
  sessions: number;
  runAsUser?: string;
  general?: boolean;
  isTeamLead?: boolean;
  isPaused?: boolean;
  leasedBySessionId?: string;
  teamMemberName?: string;
}

export interface ProjectSetRunAsParams {
  root: string;
  hostId?: string;
  user: string;
}

export interface ProjectSetRunAsResult {
  root: string;
  hostId?: string;
  user?: string;
  reconnected?: number;
}

export interface PermissionErrorData {
  kind: string;
  path?: string | undefined;
  suggestedUser?: string | undefined;
  root?: string | undefined;
  hostId?: string | undefined;
}

export interface ProjectListResult {
  projects: ProjectRef[];
}

export interface SessionSummary {
  sessionId: string;
  slug?: string;
  root?: string;
  hostId?: string;
  title?: string;
  branch?: string;
  model?: string;
  live: boolean;
  updated?: string;
  /** Saved chat a live session writes when it differs from sessionId. */
  recordId?: string;
  archived?: boolean;
  temporary?: boolean;
  messageCount?: number;
  sideQuestion?: boolean;
  parentSessionId?: string;
  branchedFromPreview?: string;
  branchedDuringTurn?: boolean;
  runAsUser?: string;
  general?: boolean;
  isTeamLead?: boolean;
  isPaused?: boolean;
  leasedBySessionId?: string;
  teamMemberName?: string;
  googleChatBridged?: boolean;
}

export interface SessionListParams {
  root?: string | undefined;
  hostId?: string | undefined;
  scope?: string | undefined;
  includeArchived?: boolean | undefined;
  parentSessionId?: string | undefined;
}

export interface CheckpointSummary {
  tag: string;
  updatedAt?: string;
  messageCount?: number;
  model?: string;
}

export interface SessionListResult {
  sessions: SessionSummary[];
  checkpoints?: CheckpointSummary[];
}

export interface SessionMetricsSnapshot {
  lastInputTokens?: number;
  lastOutputTokens?: number;
  lastCachedTokens?: number;
  lastCacheHitPct?: number;
  lastCacheReported?: boolean;
  lastCostUsd?: number;
  lastCostKnown?: boolean;
  inputTokens?: number;
  outputTokens?: number;
  cachedTokens?: number;
  sessionCostUsd?: number;
  sessionCostKnown?: boolean;
  contextTokens?: number;
  contextLimit?: number;
  contextPct?: number;
  tokensPerSec?: number;
}

export interface StatusSnapshot {
  mode: string;
  left?: string;
  right?: string;
  detail?: string;
  provider?: string;
  model?: string;
  orchestratorEnabled?: boolean;
  orchestratorConfigured?: boolean;
  orchestratorSummary?: string;
  reasoningEffort?: string;
  defaultReasoningEffort?: string;
  systemPromptId?: string;
  showThinking?: boolean;
  skillCount?: number;
  skillsDisabled?: boolean;
  readOnly?: boolean;
  temporary?: boolean;
  warmingUp?: boolean;
  goalStatus?: string;
  goalSpecPath?: string;
  goalReason?: string;
  grillStatus?: string;
  titleNotice?: string;
  hostId?: string;
  hostState?: string;
  brainRemote?: boolean;
  runAsUser?: string;
  metrics?: SessionMetricsSnapshot;
  branch?: string;
  runningBgProcs?: number;
  loadedMemoryFiles?: string[];
  /** Snapshot-store truth for net file changes; absent when snapshots are off. */
  hasPendingChanges?: boolean;
  /** Number of unreviewed pending files in the snapshot store (drives Changes badge). */
  pendingChangesCount?: number;
  /** Topmost pending file edit that /undo would revert (path, turn, prompt label). */
  latestUndo?: UndoTarget;
  /** Staged next-turn configuration waiting for the active turn to finish. */
  pending?: PendingConfig;
  /** Active Team Lead state when this session is operating in team-lead mode. */
  team?: TeamLeadStatus;
  /** Owning Team Lead metadata when this session is leased as a Team Member. */
  leasedBy?: TeamLeaseInfo;
  /** Active Team Lead holding the workspace write lock on unleased sibling chats. */
  projectLockedBy?: ProjectLockInfo;
  /** True when this session currently owns the daemon's 1:1 Google Chat DM bridge. */
  googleChatBridged?: boolean;
  /** True when global Google Chat bridge settings are configured. */
  googleChatConfigured?: boolean;
  /** Live bridge connection state ("off" | "connecting" | "connected" | "reconnecting" | "error"). */
  googleChatState?: string;
  /** Latest non-empty Google Chat bridge error when degraded. */
  googleChatError?: string;
}

export interface UndoTarget {
  path: string;
  turn?: number;
  turnLabel?: string;
}

export interface GoogleChatSetParams {
  sessionId: string;
  enabled: boolean;
}

export interface GoogleChatStatusResult {
  configured: boolean;
  missingFields?: string[];
  state: string;
  spaceId?: string;
  bridgedSessionId?: string;
  bridgedTitle?: string;
  lastError?: string;
}

export interface TeamWorkspaceGrant {
  hostId?: string;
  root: string;
  lockedById?: string;
  activeTurnSessionId?: string;
}

export interface TeamMemberSummary {
  sessionId: string;
  name: string;
  description?: string;
  title?: string;
  hostId?: string;
  root: string;
  mode: string;
  provider?: string;
  model?: string;
  orchestrator?: boolean;
  systemPrompt?: string;
  state: string;
  planApproved?: boolean;
  approvedPlanPath?: string;
  pendingApprovals?: number;
  adopted?: boolean;
  userConfigured?: boolean;
}

export interface TeamPendingConfirm {
  memberSessionId: string;
  memberName: string;
  hostId?: string;
  root: string;
  interaction: InteractionPayload;
}

export interface TeamLeadStatus {
  teamId: string;
  requirePlanBeforeEdits: boolean;
  allowCreateMembers: boolean;
  memberTurnsUsed: number;
  maxMemberTurns: number;
  grants?: TeamWorkspaceGrant[];
  members?: TeamMemberSummary[];
  pendingConfirms?: TeamPendingConfirm[];
  pauseState?: "" | "pausing" | "paused";
  pauseWaitingOn?: string;
  pausedAt?: string;
  pauseNote?: string;
}

export interface TeamLeaseInfo {
  teamId: string;
  leadSessionId: string;
  leadTitle?: string;
  memberName?: string;
  requirePlanBeforeEdits?: boolean;
  planApproved?: boolean;
  leadBusy?: boolean;
  teamTurnActive?: boolean;
  adopted?: boolean;
}

export interface ProjectLockInfo {
  leadSessionId: string;
  leadTitle?: string;
  teamId: string;
}

export interface TeamConfigureParams {
  sessionId: string;
  grantHostId?: string;
  grantRoot?: string;
  revokeHostId?: string;
  revokeRoot?: string;
  attachSessionId?: string;
  attachRoleName?: string;
  attachRoleDescription?: string;
  updateMemberId?: string;
  updateMemberName?: string;
  updateMemberDescription?: string;
  releaseMember?: string;
  requirePlanBeforeEdits?: boolean;
  allowCreateMembers?: boolean;
}

export interface TeamConfigureResult {
  status: StatusSnapshot;
}

export interface TeamTakeOverParams {
  sessionId?: string;
  hostId?: string;
  unlockRoot?: string;
  cancelTurn?: boolean;
}

export interface TeamTakeOverResult {
  ok: boolean;
  status?: StatusSnapshot;
}

export interface PendingConfig {
  mode?: string;
  provider?: string;
  model?: string;
  orchestrator?: boolean;
  reasoningEffort?: string;
  systemPromptId?: string;
  systemPromptDetail?: string;
}

export interface SessionHandle {
  sessionId: string;
  root: string;
  hostId?: string;
  mode: string;
  model?: string;
  provider?: string;
  yolo?: boolean;
  needsOnboarding?: boolean;
  notice?: string;
  loadedMemoryFiles?: string[];
  status: StatusSnapshot;
  latestSeq: number;
  created?: boolean;
  sideQuestion?: boolean;
  parentSessionId?: string;
  branchedFromPreview?: string;
  branchedDuringTurn?: boolean;
  runAsUser?: string;
  general?: boolean;
  isTeamLead?: boolean;
  isPaused?: boolean;
  leasedBySessionId?: string;
  teamMemberName?: string;
  googleChatBridged?: boolean;
}

export interface SessionForkParams {
  parentSessionId: string;
  sideQuestion?: boolean | undefined;
  title?: string | undefined;
  branchedFromPreview?: string | undefined;
  upToTurn?: number | undefined;
  upToMessageId?: string | undefined;
}

export interface SessionForkResult {
  session: SessionHandle;
}

export interface SessionRewindParams {
  sessionId: string;
  targetTurn: number;
  targetMessageId?: string | undefined;
  undoFiles?: boolean | undefined;
}

export interface SessionRewindResult {
  session: SessionHandle;
  promptText: string;
  turnsRemoved: number;
  revertedFiles?: string[] | undefined;
  undoWarnings?: string[] | undefined;
}

export interface SessionPromoteParams {
  sessionId: string;
}

export interface SessionPromoteResult {
  session: SessionHandle;
}

export interface AskOption {
  label: string;
  description?: string;
}

export interface InteractionPayload {
  interactionId: string;
  sessionId?: string;
  memberName?: string;
  kind: "confirm" | "ask" | string;
  toolName?: string;
  toolCallId?: string;
  text?: string;
  diff?: string;
  question?: string;
  options?: AskOption[];
  recommended?: number;
  deadline?: string | undefined;
  oneShotOnly?: boolean;
}

export interface SessionAttachResult {
  session: SessionHandle;
  replayedEvents: number;
  resyncRequired?: boolean;
  pending?: InteractionPayload[];
}

export interface PlanCard {
  path: string;
  title: string;
  summary?: string | undefined;
  comments?: number | undefined;
}

export interface PlanGetResult {
  path: string;
  title: string;
  content: string;
  truncated?: boolean | undefined;
}

export interface PlanSaveParams {
  sessionId: string;
  path: string;
  content: string;
}

export interface PlanSaveResult {
  path: string;
  title: string;
  bytes: number;
}

export interface PlanComment {
  headingTrail?: string | undefined;
  quote?: string | undefined;
  body: string;
  outdated?: boolean | undefined;
}

export interface PlanRespondParams {
  sessionId: string;
  path: string;
  action: "proceed" | "feedback";
  comments?: PlanComment[] | undefined;
  providerId?: string | undefined;
  model?: string | undefined;
}

export interface PlanRespondResult {
  turnId: string;
  mode: string;
}

/** A settled tool call rebuilt from the session file (preview is capped). */
export interface TranscriptTool {
  id: string;
  name: string;
  summary?: string;
  status: string;
  exitCode?: number;
  resultPreview?: string;
  truncated?: boolean;
}

export interface TurnAnchor {
  turn: number;
  messageId?: string | undefined;
  preview: string;
  promptText?: string | undefined;
  imageCount?: number | undefined;
  transcriptIndex: number;
  trackedFiles?: number | undefined;
}

export interface TranscriptEntry {
  role: string;
  text: string;
  origin?: string;
  plan?: PlanCard | undefined;
  reasoning?: string;
  imageCount?: number;
  tool?: TranscriptTool;
  turn?: number | undefined;
  messageId?: string | undefined;
}

export interface SessionSnapshotResult {
  session: SessionHandle;
  latestSeq: number;
  activeTurn?: string;
  activeTurnStartedAt?: string;
  transcript: TranscriptEntry[];
  /** Absolute index of transcript[0]; omitted when the whole chat is included. */
  transcriptStart?: number;
  /** Full transcript length; omitted by daemons that predate paging. */
  totalTranscript?: number;
  turns?: TurnAnchor[] | undefined;
  pending?: InteractionPayload[];
}

export interface SessionHistoryResult {
  entries: TranscriptEntry[];
  start: number;
  end: number;
  total: number;
}

export interface ContentBlock {
  type: "text" | "image" | "resource";
  text?: string;
  mimeType?: string;
  data?: string;
  uri?: string;
}

export interface OperationDescriptor {
  op: string;
  path: string[];
  description: string;
  args?: string;
  interactive?: boolean;
  midTurn?: boolean;
  hidden?: boolean;
}

export interface OpsListResult {
  operations: OperationDescriptor[];
}

export interface OpsInvokeParams {
  sessionId: string;
  op?: string;
  path?: string[];
  args?: string;
}

export interface UpdateSudoInfo {
  dir: string;
  targetPath: string;
  version?: string;
  remote?: boolean;
}

export interface OpsInvokeResult {
  handled: boolean;
  messages?: string;
  openDialog?: string;
  quit?: boolean;
  turnId?: string;
  themeName?: string;
  clipboard?: string;
  deferred?: boolean;
  updateNeedsSudo?: UpdateSudoInfo;
}

export interface CompleteItem {
  label: string;
  description?: string;
  insert: string;
  appendSpace?: boolean;
}

export interface CompleteResult {
  items: CompleteItem[];
  replaceFrom: number;
}

export interface SettingValueRow {
  key?: string;
  label: string;
  description?: string;
  kind: string;
  value?: string;
  defaultValue?: string;
  mergedValue?: string;
  inherited?: boolean;
  definedHere?: boolean;
  choices?: string[];
  readOnly?: boolean;
  globalOnly?: boolean;
  surface?: "tui" | "gui" | "";
  statusText?: string;
}

export interface SettingsGetResult {
  scope: string;
  root?: string;
  hostId?: string;
  version: number;
  projectAvailable: boolean;
  globalDirDisplay?: string | undefined;
  projectDirName?: string | undefined;
  rows: SettingValueRow[];
}

export interface SettingsWriteResult {
  version: number;
  notice?: string | undefined;
  restartRequired?: boolean | undefined;
}

export interface OKResult {
  ok: boolean;
  info?: string;
  deferred?: boolean;
}

export interface SessionYoloResult {
  mode: string;
  yolo: boolean;
  status: StatusSnapshot;
}

export interface ProviderPresetItem {
  id: string;
  displayName: string;
  baseUrl: string;
  apiKeyEnvVar?: string;
  wireFormat: string;
  defaultModel?: string;
  defaultContextLimit?: number;
  note?: string;
}

export interface CustomProviderFields {
  displayName?: string;
  baseUrl?: string;
  apiKeyEnvVar?: string;
  wireFormat?: string;
  workspaceId?: string;
}

export interface ProviderItem {
  id: string;
  displayId: string;
  displayName: string;
  wireFormat: string;
  isCustom: boolean;
  isActive: boolean;
  configured?: boolean;
  model?: string;
  currentModel?: string;
  validSettingKeys?: string[];
  effectiveSettings?: Record<string, string>;
  globalSettings?: Record<string, string>;
  projectSettings?: Record<string, string>;
  chatSettings?: Record<string, string>;
  activeModels?: string[];
  globalActiveModels?: string[];
  projectActiveModels?: string[];
  systemPromptPresetId?: string;
  customDef?: CustomProviderFields;
  credentialStatus?: string;
}

export interface ProvidersCurateResult {
  ok: boolean;
  coercedModel?: string;
  status?: StatusSnapshot;
}

export interface ProvidersSaveCustomResult {
  providerId: string;
  status?: StatusSnapshot;
}

export interface ProvidersListResult {
  activeProviderId?: string;
  projectAvailable: boolean;
  providers: ProviderItem[];
  presets: ProviderPresetItem[];
}

export interface ProvidersDiscoverResult {
  models: string[];
  activeModels?: string[];
  currentModel?: string;
}

export interface ProvidersTestResult {
  summary: string;
}

export interface ActiveModelItem {
  providerId: string;
  displayId: string;
  displayName: string;
  model: string;
  toolsEnabled?: boolean;
  switchWarning?: string;
  globalSettings?: Record<string, string>;
  projectSettings?: Record<string, string>;
  chatSettings?: Record<string, string>;
  capabilityHint?: string;
  reasoningEfforts?: string[];
  defaultEffort?: string;
  reasoningKnown?: boolean;
  pending?: boolean;
}

export interface ModelsListResult {
  currentProviderId?: string;
  currentModel?: string;
  orchestratorEnabled?: boolean;
  orchestratorConfigured?: boolean;
  orchestratorSummary?: string;
  orchestratorPending?: boolean;
  agentTargetProviderId?: string;
  agentTargetModel?: string;
  agentTargetFromMode?: boolean;
  projectAvailable: boolean;
  models: ActiveModelItem[];
}

export interface ModelsSelectResult {
  notice?: string;
  session: SessionHandle;
  deferred?: boolean;
}

export interface ReasoningCycleResult {
  level: string;
  description: string;
  status: StatusSnapshot;
  deferred?: boolean;
}

export interface ModeRouteItem {
  slot: string;
  provider?: string;
  model?: string;
  globalProvider?: string;
  globalModel?: string;
  projectProvider?: string;
  projectModel?: string;
  chatProvider?: string;
  chatModel?: string;
  pending?: boolean;
}

export interface ModeModelChoice {
  providerId?: string;
  displayId?: string;
  model?: string;
  isClear?: boolean;
}

export interface ModesGetResult {
  projectAvailable: boolean;
  orchestratorEnabled?: boolean;
  orchestratorConfigured?: boolean;
  orchestratorSummary?: string;
  orchestratorPending?: boolean;
  chatOrchestrator?: boolean;
  projectOrchestrator?: boolean;
  globalOrchestrator?: boolean;
  researchEnabled?: boolean;
  codingEnabled?: boolean;
  reviewerEnabled?: boolean;
  researchProjectEnabled?: boolean;
  codingProjectEnabled?: boolean;
  reviewerProjectEnabled?: boolean;
  researchGlobalEnabled?: boolean;
  codingGlobalEnabled?: boolean;
  reviewerGlobalEnabled?: boolean;
  researchProjectOwned?: boolean;
  codingProjectOwned?: boolean;
  reviewerProjectOwned?: boolean;
  researchChatOwned?: boolean;
  codingChatOwned?: boolean;
  reviewerChatOwned?: boolean;
  researchPending?: boolean;
  codingPending?: boolean;
  reviewerPending?: boolean;
  subagentsHeader?: string;
  modes: ModeRouteItem[];
  subagents: ModeRouteItem[];
  activeModels: ModeModelChoice[];
}

export interface MCPServerForm {
  name: string;
  transport: string;
  command?: string;
  args?: string;
  url?: string;
  env?: string;
  headers?: string;
  bearer?: string;
  clearBearerToken?: boolean;
  timeout?: string;
  description?: string;
  runsOn?: string;
  trust?: boolean;
  disabled?: boolean;
  readOnlyTools?: string;
  oauthClientId?: string;
  oauthClientSecret?: string;
  clearOAuthClientSecret?: boolean;
  oauthScopes?: string;
  oauthRedirectPort?: string;
  oauthClientMetadataUrl?: string;
}

export interface MCPServerItem {
  name: string;
  transport: string;
  detail?: string;
  status?: string;
  lastError?: string;
  toolCount: number;
  disabled: boolean;
  editable: boolean;
  hasBearerToken?: boolean;
  hasOAuthToken?: boolean;
  hasOAuthClientSecret?: boolean;
  source?: string;
  scope?: string;
  form?: MCPServerForm;
}

export interface MCPOAuthStartResult {
  flowId: string;
  serverName: string;
  authUrl: string;
  redirectUrl: string;
  expiresAt?: string;
}

export interface MCPListResult {
  projectAvailable: boolean;
  servers: MCPServerItem[];
}

export interface BuiltinToolItem {
  name: string;
  description?: string;
  source?: string;
}

export interface MCPToolItem {
  name: string;
  wireName: string;
  description?: string;
  enabled: boolean;
  readOnly: boolean;
  readOnlyFromHint?: boolean;
  readOnlyFromPattern?: boolean;
}

export interface MCPToolGroup {
  server: string;
  status?: string;
  err?: string;
  scope?: string;
  trust?: boolean;
  tools: MCPToolItem[];
}

export interface ToolsListResult {
  builtins: BuiltinToolItem[];
  servers: MCPToolGroup[];
}

export interface SystemPromptPresetItem {
  id: string;
  label: string;
  personality: string;
  variant: string;
}

export interface PromptsListResult {
  currentId?: string;
  chatId?: string;
  globalId?: string;
  projectId?: string;
  projectAvailable: boolean;
  presets: SystemPromptPresetItem[];
  customNames: string[];
}

export interface PromptsGetResult {
  name: string;
  body: string;
}

export interface PromptsSelectResult {
  info?: string;
  status: StatusSnapshot;
  deferred?: boolean;
}

export interface MemoryEntryItem {
  index: number;
  scope: string;
  path: string;
  text: string;
  date?: string;
}

export interface MemoryUsageItem {
  scope: string;
  path: string;
  runes: number;
  maxRunes: number;
}

export interface MemoryGetResult {
  projectAvailable: boolean;
  readOnly: boolean;
  entries: MemoryEntryItem[];
  usage: MemoryUsageItem[];
  constraints: string[];
}

export interface HookInfoItem {
  event: string;
  matcher?: string;
  sequential?: boolean;
  name: string;
  command: string;
  source: string;
  enabled: boolean;
  trusted: boolean;
  timeout?: number;
  description?: string;
  runsOn?: string;
}

export interface HooksListResult {
  globalEnabled: boolean;
  hooks: HookInfoItem[];
}

export interface SkillInfoItem {
  name: string;
  description?: string;
  location?: string;
  disabled?: boolean;
  isBuiltin?: boolean;
  extensionName?: string;
  projectScoped?: boolean;
  overriddenLocations?: string[];
}

export interface AgentInfoItem {
  name: string;
  displayName?: string;
  description?: string;
  kind?: string;
  location?: string;
}

export interface CatalogGetResult {
  skillsEnabled: boolean;
  skills: SkillInfoItem[];
  agents: AgentInfoItem[];
}

export interface BgProcItem {
  pid: number;
  pgid?: number;
  command: string;
  startedAt: string;
  status: string;
  exitCode: number;
  logPath?: string;
}

export interface BgProcListResult {
  processes: BgProcItem[];
}

export interface BgProcOutputResult {
  pid: number;
  output: string;
}

export interface AppCheckUpdateResult {
  currentVersion: string;
  latestVersion: string;
  updateAvailable: boolean;
  releaseUrl: string;
}

export interface ComposerDraftRecord {
  v: number;
  key: string;
  text: string;
  queue?: string[] | undefined;
  savedAt: string;
}

export interface ToolImagePreview {
  mimeType: string;
  width?: number;
  height?: number;
  bytes: number;
  path?: string;
  data?: string;
}

export interface DaemonEvent {
  sessionId?: string;
  seq?: number;
  turnId?: string;
  type: string;
  text?: string;
  toolName?: string;
  toolCallId?: string;
  badge?: string;
  exitCode?: number;
  isError?: boolean;
  paused?: boolean;
  diff?: string;
  scrollbackRole?: string;
  origin?: string;
  clientId?: string;
  imageCount?: number;
  dialog?: string;
  status?: StatusSnapshot;
  interaction?: InteractionPayload;
  interactionId?: string;
  decision?: string;
  by?: string;
  scope?: string;
  root?: string;
  settingsVersion?: number;
  procId?: string;
  hostId?: string;
  hostState?: string;
  plan?: PlanCard | undefined;
  paths?: string[] | undefined;
  images?: ToolImagePreview[] | undefined;
  gitChanged?: boolean | undefined;
  overflow?: boolean | undefined;
  changesRev?: number | undefined;
  pendingFiles?: number | undefined;
  termId?: string | undefined;
  termData?: string | undefined;
  lspSessionId?: string | undefined;
  /** Raw LSP JSON-RPC message relayed from the editor language server. */
  lspMessage?: string | undefined;
  lspReason?: LSPExitReason | undefined;
}

export interface GCPIAPConfig {
  project: string;
  zone?: string;
  instance: string;
  account?: string;
  sshUser?: string;
  nic?: string;
  credentialsFile?: string;
}

export interface RemoteHostItem {
  id: string;
  transport?: "ssh" | "gcp-iap" | string;
  ssh: string;
  iap?: GCPIAPConfig;
  port?: number;
  label?: string;
  defaultRoot?: string;
  proxyPath?: string;
  provisioning?: string;
  brainRemoteEnabled?: boolean;
  brainRemoteConsented?: boolean;
  state?: string;
  lastError?: string;
  remoteOS?: string;
  remoteArch?: string;
  remoteVersion?: string;
}

export interface RemoteListResult {
  hosts: RemoteHostItem[];
  sshAliases?: string[];
}

export interface RemoteSaveParams {
  id: string;
  transport?: "ssh" | "gcp-iap" | string;
  ssh: string;
  iap?: GCPIAPConfig;
  port?: number;
  label?: string;
  defaultRoot?: string;
  proxyPath?: string;
  provisioning?: string;
  brainRemoteEnabled?: boolean;
  grantBrainConsent?: boolean;
  createOnly?: boolean;
}

export interface RemoteDiscoverGCPParams {
  project?: string;
  account?: string;
  credentialsFile?: string;
}

export interface RemoteGCPInstance {
  name: string;
  zone: string;
  project: string;
  status?: string;
  machineType?: string;
  internalIp?: string;
  externalIp?: string;
  alreadyConfigured?: boolean;
}

export interface RemoteDiscoverGCPResult {
  project?: string;
  defaultProject?: string;
  instances: RemoteGCPInstance[];
}

export interface RemoteImportComputeINIParams {
  content: string;
  overwrite?: boolean;
}

export interface RemoteImportComputeINIResult {
  imported: RemoteHostItem[];
  skipped?: string[];
  warnings?: string[];
}

export interface RemoteTestResult {
  ok: boolean;
  os?: string;
  arch?: string;
  home?: string;
  remoteBinaryPath?: string;
  remoteVersion?: string;
  clientVersion?: string;
  needsProvision?: boolean;
  provisionSource?: string;
  remoteSha256?: string | undefined;
  /** "missing" | "outdated" | "current"; absent when the probe failed. */
  binaryStatus?: string | undefined;
  /** True when Install can put a matching binary on the host. */
  installable?: boolean | undefined;
  error?: string;
}

/** Data payload of the daemon's -32011 host version skew error. */
export interface RemoteSkewData {
  hostId: string;
  reason: string;
  remoteVersion?: string | undefined;
  clientVersion?: string | undefined;
  os?: string | undefined;
  arch?: string | undefined;
  provisionSource?: string | undefined;
  installable: boolean;
}

export interface RemoteProvisionResult {
  ok: boolean;
  installedPath?: string;
  version?: string;
  method?: string;
}

export interface RemoteDirEntry {
  name: string;
  path: string;
  isDir: boolean;
}

export interface RemoteBrowseResult {
  path: string;
  home?: string;
  entries: RemoteDirEntry[];
}

export interface FSRef {
  hostId?: string | undefined;
  root: string;
}

export type FSEntryKind = "file" | "dir" | "symlink";
export type FSSymlinkTarget = "file" | "dir" | "outside" | "broken";

export interface FSEntry {
  name: string;
  path: string;
  kind: FSEntryKind;
  target?: FSSymlinkTarget | undefined;
  size: number;
  mode?: number | undefined;
  mtimeNano: number;
}

export interface FSListParams {
  ref: FSRef;
  path?: string | undefined;
  offset?: number | undefined;
  limit?: number | undefined;
}

export interface FSListResult {
  path: string;
  entries: FSEntry[];
  total: number;
  truncated?: boolean | undefined;
}

export interface FSStatParams {
  ref: FSRef;
  path?: string | undefined;
  includeHash?: boolean | undefined;
}

export interface FSStatResult {
  entry: FSEntry;
  absPath: string;
  hash?: string | undefined;
}

export interface FSStatBatchParams {
  ref: FSRef;
  paths: string[];
}

export interface FSStatBatchResult {
  entries: Record<string, FSEntry>;
  missing?: string[] | undefined;
}

export interface FSReadParams {
  ref: FSRef;
  path: string;
  offset?: number | undefined;
  length?: number | undefined;
}

export interface FSReadResult {
  path: string;
  text?: string | undefined;
  /** Base64-encoded bytes when binary is true or encoding is "non-utf8". */
  data?: string | undefined;
  encoding: "utf-8" | "binary" | "non-utf8" | string;
  eol?: "lf" | "crlf" | "mixed" | "" | string | undefined;
  bom?: boolean | undefined;
  binary?: boolean | undefined;
  size: number;
  mtimeNano: number;
  hash?: string | undefined;
  truncated?: boolean | undefined;
}

export interface FSIndexParams {
  ref: FSRef;
}

export interface FSIndexResult {
  paths: string[];
  truncated?: boolean | undefined;
  source: "git" | "walk" | string;
}

export interface FSGitStatusParams {
  ref: FSRef;
}

export interface FSGitStatusEntry {
  path: string;
  xy?: string | undefined;
  ignored?: boolean | undefined;
}

export interface FSGitStatusResult {
  isRepo: boolean;
  branch?: string | undefined;
  entries?: FSGitStatusEntry[] | undefined;
  truncated?: boolean | undefined;
}

export interface FSGitBranchesParams {
  ref: FSRef;
}

export interface FSGitBranch {
  name: string;
  remote?: string | undefined;
  current?: boolean | undefined;
  upstream?: string | undefined;
  ahead?: number | undefined;
  behind?: number | undefined;
  commitSha?: string | undefined;
  commitSubject?: string | undefined;
  lastCommitUnix?: number | undefined;
}

export interface FSGitBranchesResult {
  isRepo: boolean;
  current?: string | undefined;
  detached?: boolean | undefined;
  headSha?: string | undefined;
  dirty?: boolean | undefined;
  inProgressOp?: string | undefined;
  branches?: FSGitBranch[] | undefined;
}

export interface FSGitCheckoutParams {
  ref: FSRef;
  branch?: string | undefined;
  create?: boolean | undefined;
  trackRemote?: string | undefined;
}

export interface FSGitCheckoutResult {
  branch?: string | undefined;
  previousBranch?: string | undefined;
  headSha?: string | undefined;
  detached?: boolean | undefined;
}

export interface FSCreateParams {
  ref: FSRef;
  path: string;
  kind: "file" | "dir";
}

export interface FSCreateResult {
  entry: FSEntry;
}

export interface FSWriteParams {
  ref: FSRef;
  path: string;
  text: string;
  eol?: string | undefined;
  bom?: boolean | undefined;
  ifHash?: string | undefined;
  createOnly?: boolean | undefined;
}

export interface FSWriteResult {
  entry: FSEntry;
  hash: string;
  absPath?: string | undefined;
}

export interface FSRenameParams {
  ref: FSRef;
  from: string;
  to: string;
  overwrite?: boolean | undefined;
}

export interface FSRenameResult {
  entry: FSEntry;
}

export interface FSCopyParams {
  ref: FSRef;
  from: string;
  to: string;
}

export interface FSCopyResult {
  entry: FSEntry;
  copied: number;
  bytes: number;
}

export interface FSTrashParams {
  ref: FSRef;
  paths: string[];
  permanent?: boolean | undefined;
}

export interface FSTrashedItem {
  trashId?: string | undefined;
  path: string;
  kind: string;
  bytes: number;
}

export interface FSTrashResult {
  items: FSTrashedItem[];
}

export interface FSRestoreParams {
  ref: FSRef;
  trashIds: string[];
  overwrite?: boolean | undefined;
}

export interface FSRestoredItem {
  trashId: string;
  path: string;
}

export interface FSRestoreResult {
  restored: FSRestoredItem[];
  conflicts?: string[] | undefined;
}

export interface FSTrashListParams {
  ref: FSRef;
}

export interface FSTrashEntry {
  trashId: string;
  path: string;
  kind: string;
  deletedAt: string;
  bytes: number;
}

export interface FSTrashListResult {
  items: FSTrashEntry[];
}

export interface FSTrashPurgeParams {
  ref: FSRef;
  trashIds: string[];
}

export interface FSTrashPurgeResult {
  purged: number;
}

export interface FSWatchParams {
  ref: FSRef;
  dirs?: string[] | undefined;
  files?: string[] | undefined;
  watchGit?: boolean | undefined;
}

export interface FSWatchResult {
  active: boolean;
  mode: string;
  watchedDirs: number;
  partial?: boolean | undefined;
}

export interface FSUnwatchParams {
  ref: FSRef;
}

export interface FilesDroppedEvent {
  token: string;
  targetRel: string;
  names: string[];
  entryCount: number;
  totalBytes: number;
  skippedSymlinks?: number | undefined;
  tooManyEntries?: boolean | undefined;
}

export interface PromptAttachmentsDroppedEvent {
  blocks?: ContentBlock[] | undefined;
  error?: string | undefined;
}

export interface UploadProgressEvent {
  jobId: string;
  currentPath: string;
  filesDone: number;
  totalFiles: number;
  bytesSent: number;
  totalBytes: number;
}

export interface FsPrepareDropParams {
  token: string;
  ref: FSRef;
  targetRel: string;
}

export interface FsPrepareDropResult {
  conflicts?: string[] | undefined;
  entryCount: number;
  totalBytes: number;
  skippedSymlinks?: number | undefined;
  tooManyEntries?: boolean | undefined;
}

export interface FsUploadDroppedParams {
  token: string;
  jobId?: string | undefined;
  ref: FSRef;
  targetRel: string;
  defaultPolicy?: "replace" | "keepBoth" | "skip" | "ask" | undefined;
  resolutions?: Record<string, "replace" | "keepBoth" | "skip"> | undefined;
}

export interface FsUploadReplacedItem {
  path: string;
  trashId: string;
}

export interface FsUploadDroppedResult {
  uploadedTopPaths: string[];
  replaced?: FsUploadReplacedItem[] | undefined;
  uploadedFiles: number;
  uploadedBytes: number;
  skipped?: number | undefined;
}

export interface FsDownloadParams {
  ref: FSRef;
  paths: string[];
}

export interface FsDownloadResult {
  cancelled?: boolean | undefined;
  savedName?: string | undefined;
  bytes?: number | undefined;
}

export interface FsLocalOpenParams {
  ref: FSRef;
  path: string;
}

export type HotExitMode = "off" | "onExit";
export type AutoSaveMode = "off" | "afterDelay" | "onFocusChange" | "onWindowChange";

export interface HotExitRecord {
  v: number;
  wsKey: string;
  hostId?: string | undefined;
  root: string;
  relPath: string;
  untitled?: boolean | undefined;
  title?: string | undefined;
  text: string;
  eol: string;
  bom: boolean;
  baseHash: string;
  baseMtimeNano: number;
  savedAt: string;
}

export interface FsCopyAcrossParams {
  jobId?: string | undefined;
  srcRef: FSRef;
  srcPaths: string[];
  dstRef: FSRef;
  dstDir: string;
  mode: "copy" | "cut";
  conflictPolicy?: "" | "ask" | "skip" | "keep_both" | "replace" | undefined;
  confirmedLarge?: boolean | undefined;
}

export interface FsCopyAcrossTrashedItem {
  path: string;
  trashId: string;
}

export interface FsCopyAcrossResult {
  needsConfirm?: boolean | undefined;
  totalBytes: number;
  totalFiles: number;
  conflicts?: string[] | undefined;
  createdPaths?: string[] | undefined;
  replacedItems?: FsCopyAcrossTrashedItem[] | undefined;
  trashedSources?: FsCopyAcrossTrashedItem[] | undefined;
  skippedSymlinks?: string[] | undefined;
  skippedConflicts?: string[] | undefined;
  copiedFiles: number;
  copiedBytes: number;
  cancelled?: boolean | undefined;
  errors?: string[] | undefined;
}

export type WindowKind = "all" | "project" | "chat";

export interface WindowSpec {
  name: string;
  kind: WindowKind;
  hostId?: string | undefined;
  root?: string | undefined;
  sessionId?: string | undefined;
}

export interface OpenWindowParams {
  kind: WindowKind;
  hostId?: string | undefined;
  root?: string | undefined;
  sessionId?: string | undefined;
  title?: string | undefined;
  action?: string | undefined;
}

export interface LaunchFlags {
  socketPath?: string;
  sessionId?: string;
  workDir?: string;
  hostId?: string;
  newWindow?: boolean;
  windowKind?: WindowKind;
}

export interface WorkspaceGroupState {
  id?: string | undefined;
  openTabs?: string[] | undefined;
  activeTab?: string | undefined;
}

export interface WorkspacePanelState {
  openTabs?: string[] | undefined;
  activeTab?: string | undefined;
  expanded?: string[] | undefined;
  recents?: string[] | undefined;
  lastUsed?: number | undefined;
  groups?: WorkspaceGroupState[] | undefined;
  layout?: EditorLayoutNode | undefined;
  splitRatio?: number | undefined;
  focusedGroup?: number | undefined;
}

export interface PanelUIState {
  collapsed: boolean;
  compactWidth?: number | undefined;
  editorWidth?: number | undefined;
  treeWidth?: number | undefined;
  treeHidden?: boolean | undefined;
  workspaces?: Record<string, WorkspacePanelState> | undefined;
}

export interface DesktopUIState {
  collapsedProjects: string[];
  /** Folded sidebar server groups: "local" or an SSH host profile ID. */
  collapsedHosts?: string[];
  /** Project workspace keys with "Show archived" toggled on. */
  showArchivedProjects?: string[];
  /** Right-panel geometry and per-workspace explorer state. */
  panel?: PanelUIState | undefined;
  /** Whether the user minimized the sticky active prompt bar at the top of the transcript. */
  stickyPromptHidden?: boolean | undefined;
}

export interface BootstrapResult {
  init: InitializeResult;
  projects: ProjectRef[];
  sessions: SessionSummary[];
  remoteHosts?: RemoteHostItem[];
  sshAliases?: string[];
  initialLaunch: LaunchFlags;
  pendingMenuActions?: string[];
  window?: WindowSpec;
  clientId: string;
  uiState?: DesktopUIState;
  userHome?: string;
}

export interface DiffLine {
  op: " " | "-" | "+";
  text: string;
  noNewline?: boolean;
}

export interface DiffHunk {
  id?: string;
  oldStart: number;
  oldLines: number;
  newStart: number;
  newLines: number;
  lines: DiffLine[];
}

export interface ChangeFile {
  path: string;
  status: "added" | "modified" | "deleted";
  additions: number;
  deletions: number;
  turns?: number[];
  callIds?: string[];
  pending: boolean;
  binary?: boolean;
  tooLarge?: boolean;
}

export interface ChangeTurn {
  turn: number;
  label: string;
  time?: string;
  files: string[];
  canReject: boolean;
  additions: number;
  deletions: number;
}

export interface ChangesListParams {
  sessionId: string;
}

export interface ChangesListResult {
  files: ChangeFile[];
  turns: ChangeTurn[];
  enabled: boolean;
  rev: number;
  truncated?: boolean;
}

export interface ChangesDiffParams {
  sessionId: string;
  path: string;
  mode?: "session" | "turn";
  turn?: number;
}

export interface ChangesDiffResult {
  path: string;
  status: "added" | "modified" | "deleted";
  oldHash: string;
  newHash: string;
  binary?: boolean;
  tooLarge?: boolean;
  pending: boolean;
  hunks?: DiffHunk[];
}

export interface ChangesRejectParams {
  sessionId: string;
  path: string;
  hunkIds?: string[];
  ifHash?: string;
}

export interface ChangesRejectResult {
  seq: number;
  count: number;
  paths: string[];
  rev: number;
}

export interface ChangesRejectTurnParams {
  sessionId: string;
  turn: number;
}

export interface ChangesRejectTurnResult {
  seq: number;
  count: number;
  paths: string[];
  rev: number;
}

export interface ChangesAcceptParams {
  sessionId: string;
  path?: string;
  hunkIds?: string[];
}

export interface ChangesAcceptResult {
  rev: number;
}

export interface ChangesUndoParams {
  sessionId: string;
  expectSeq: number;
  count?: number;
}

export interface ChangesUndoResult {
  paths: string[];
  rev: number;
}

export interface FSGitDiffParams {
  ref: FSRef;
  path?: string;
  staged?: boolean;
}

export interface FSGitDiffFile {
  path: string;
  oldPath?: string;
  status: "added" | "modified" | "deleted" | "renamed";
  additions: number;
  deletions: number;
  binary?: boolean;
  tooLarge?: boolean;
  hunks?: DiffHunk[];
}

export interface FSGitDiffResult {
  isRepo: boolean;
  files?: FSGitDiffFile[];
  truncated?: boolean;
}

export interface TerminalInfo {
  id: string;
  hostId?: string;
  root: string;
  cwd?: string;
  title: string;
  shell?: string;
  rows: number;
  cols: number;
  pid?: number;
  running: boolean;
  exitCode?: number;
  exitReason?: string;
  createdAt: string;
  exitedAt?: string;
}

export interface TerminalCreateParams {
  ref: FSRef;
  cwd?: string;
  title?: string;
  rows?: number;
  cols?: number;
}

export interface TerminalCreateResult {
  terminal: TerminalInfo;
}

export interface TerminalListParams {
  ref: FSRef;
}

export interface TerminalListResult {
  terminals: TerminalInfo[];
}

export interface TerminalAttachParams {
  ref: FSRef;
  termId: string;
  rows?: number;
  cols?: number;
}

export interface TerminalAttachResult {
  terminal: TerminalInfo;
  /** Standard base64-encoded raw PTY replay bytes. */
  replay?: string;
}

export interface TerminalIDParams {
  ref: FSRef;
  termId: string;
}

export interface TerminalWriteParams {
  ref: FSRef;
  termId: string;
  /** Standard base64-encoded raw input bytes. */
  data: string;
}

export interface TerminalResizeParams {
  ref: FSRef;
  termId: string;
  rows: number;
  cols: number;
}

export interface TerminalRenameParams {
  ref: FSRef;
  termId: string;
  title: string;
}

export interface TerminalAckParams {
  ref: FSRef;
  termId: string;
  bytes: number;
}

// Editor language-server relay (Right Panel L2). Mirrors pkg/protocol/lsp.go.

/** Why lsp/start returned available=false. */
export type LSPUnavailableReason = "not_installed" | "unsupported" | "disabled" | "no_server";

/** Why an editor language server stopped (carried by lsp_exit events). */
export type LSPExitReason =
  | "stopped"
  | "idle"
  | "evicted"
  | "overflow"
  | "crashed"
  | "violation"
  | "disconnected";

export interface LSPStartParams {
  ref: FSRef;
  /** LSP languageId, e.g. "go", "python", "typescriptreact". */
  languageId: string;
}

export interface LSPStartResult {
  available: boolean;
  sessionId?: string | undefined;
  /** file:// URI the daemon forces into initialize; document URIs live under it. */
  rootUri?: string | undefined;
  server?: string | undefined;
  reason?: LSPUnavailableReason | undefined;
  installHint?: string | undefined;
}

export interface LSPSendParams {
  sessionId: string;
  /** One raw LSP JSON-RPC message. */
  message: string;
}

export interface LSPStopParams {
  sessionId: string;
}
