import { shortPath } from "./dom.ts";
import type {
  ActiveModelItem,
  SessionMetricsSnapshot,
  SessionSummary,
  SystemPromptPresetItem,
} from "./types.ts";

const FALLBACK_REASONING_EFFORTS = ["none", "low", "medium", "high"] as const;

const BUILTIN_PROMPT_LABELS: Readonly<Record<string, string>> = {
  programmer: "Programmer",
  sysadmin: "System administrator",
  "personal-assistant": "Personal assistant",
  "creative-assistant": "Creative assistant",
  "team-lead": "Team Lead",
};

export interface PromptTypeGroup {
  personality: string;
  label: string;
  normalId: string;
  liteId: string;
}

export interface FormattedMetrics {
  text: string;
  title: string;
}

/**
 * Formats a workspace root for sidebar display, collapsing the user's home
 * directory to "~" instead of showing the username.
 */
export function formatProjectLabel(root: string, userHome: string): string {
  const normRoot = root.replace(/\/+$/, "");
  const normHome = userHome.replace(/\/+$/, "");
  if (normHome && normRoot === normHome) {
    return "~";
  }
  return shortPath(root);
}

export interface SessionSubtitleParts {
  branch: string;
  model: string;
  meta: string;
  date: string;
}

export function formatSessionSubtitleParts(
  s: SessionSummary,
  nowMs = Date.now(),
): SessionSubtitleParts {
  const branch = s.branch ?? "";
  const model = s.model ?? "";
  const metaParts: string[] = [];
  if (branch) metaParts.push(branch);
  if (model) metaParts.push(model);
  const date = s.updated ? formatShortTimestamp(s.updated, nowMs) : "";
  return {
    branch,
    model,
    meta: metaParts.join(" · "),
    date,
  };
}

/**
 * Formats a session row subtitle without truncating default CLI session IDs
 * ("sagittarius-<pid>") into "sagittar".
 */
export function formatSessionSubtitle(
  s: SessionSummary,
  nowMs = Date.now(),
): string {
  const { meta, date } = formatSessionSubtitleParts(s, nowMs);
  if (meta && date) return `${meta} · ${date}`;
  return meta || date;
}

function formatShortTimestamp(raw: string, nowMs: number): string {
  const parsed = Date.parse(raw);
  if (Number.isNaN(parsed)) return "";
  const d = new Date(parsed);
  const now = new Date(nowMs);
  const sameDay =
    d.getFullYear() === now.getFullYear() &&
    d.getMonth() === now.getMonth() &&
    d.getDate() === now.getDate();
  const hh = String(d.getHours()).padStart(2, "0");
  const mm = String(d.getMinutes()).padStart(2, "0");
  if (sameDay) {
    return `${hh}:${mm}`;
  }
  const months = [
    "Jan", "Feb", "Mar", "Apr", "May", "Jun",
    "Jul", "Aug", "Sep", "Oct", "Nov", "Dec",
  ];
  const mon = months[d.getMonth()] ?? "";
  return `${mon} ${d.getDate()}`;
}

export function formatCompactCount(n: number): string {
  if (n < 1000) return String(Math.round(n));
  if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(1)}M`;
  return `${(n / 1000).toFixed(1)}k`;
}

export function formatCostUsd(usd: number): string {
  return `$${usd.toFixed(4)}`;
}

export function formatTokensPerSec(tps: number): string {
  if (tps <= 0) return "";
  if (tps < 10) return `${tps.toFixed(1)} tok/s`;
  return `${Math.round(tps)} tok/s`;
}

/**
 * Renders compact token, context, speed, and cost telemetry for the composer
 * footer bar, plus a detailed hover tooltip.
 */
export function formatMetricsSummary(
  m: SessionMetricsSnapshot | undefined,
): FormattedMetrics {
  if (!m) return { text: "", title: "" };

  const parts: string[] = [];
  const tipParts: string[] = [];

  const lastIn = m.lastInputTokens ?? 0;
  const lastOut = m.lastOutputTokens ?? 0;
  if (lastIn > 0 || lastOut > 0) {
    parts.push(`↑${formatCompactCount(lastIn)} ↓${formatCompactCount(lastOut)}`);
    const cacheNote = m.lastCacheReported
      ? ` (${m.lastCacheHitPct ?? 0}% cached)`
      : "";
    tipParts.push(
      `Last turn: ${lastIn.toLocaleString()} in${cacheNote}, ${lastOut.toLocaleString()} out`,
    );
  }

  const totIn = m.inputTokens ?? 0;
  const totOut = m.outputTokens ?? 0;
  if (totIn > 0 || totOut > 0) {
    parts.push(`Σ ${formatCompactCount(totIn + totOut)}`);
    tipParts.push(
      `Session total: ${totIn.toLocaleString()} in / ${totOut.toLocaleString()} out`,
    );
  }

  if ((m.contextLimit ?? 0) > 0) {
    const pct = m.contextPct ?? 0;
    parts.push(`${pct}% ctx`);
    tipParts.push(
      `Context: ${(m.contextTokens ?? 0).toLocaleString()} / ${(m.contextLimit ?? 0).toLocaleString()} (${pct}%)`,
    );
  }

  const speed = formatTokensPerSec(m.tokensPerSec ?? 0);
  if (speed) {
    parts.push(speed);
  }

  if (m.sessionCostKnown) {
    const costStr = formatCostUsd(m.sessionCostUsd ?? 0);
    parts.push(costStr);
    tipParts.push(`Session cost: ${costStr}`);
  } else if (m.lastCostKnown) {
    const costStr = formatCostUsd(m.lastCostUsd ?? 0);
    parts.push(costStr);
    tipParts.push(`Last turn cost: ${costStr}`);
  }

  return { text: parts.join(" · "), title: tipParts.join(" · ") };
}

export function formatEffortLabel(effort: string | undefined): string {
  const norm = (effort ?? "").trim().toLowerCase();
  if (!norm) return "";
  if (norm === "xhigh") return "XHigh";
  return norm.charAt(0).toUpperCase() + norm.slice(1);
}

/**
 * Returns the selectable effort values for a model ("" = model default).
 * Returns an empty list when discovery confirmed the model has no reasoning
 * effort controls.
 */
export function modelEffortOptions(item: ActiveModelItem): string[] {
  if (item.reasoningKnown) {
    const efforts = item.reasoningEfforts ?? [];
    if (efforts.length === 0) return [];
    return ["", ...efforts];
  }
  return ["", ...FALLBACK_REASONING_EFFORTS];
}

/**
 * Resolves the active effort pin configured on an ActiveModelItem (chat
 * override wins over project, which wins over global, falling back to "").
 */
export function configuredModelEffort(item: ActiveModelItem): string {
  const chat = (item.chatSettings?.["reasoningEffort"] ?? "").trim();
  if (chat) return chat;
  const proj = (item.projectSettings?.["reasoningEffort"] ?? "").trim();
  if (proj) return proj;
  return (item.globalSettings?.["reasoningEffort"] ?? "").trim();
}

/**
 * Returns the formatted label for a model's built-in unpinned default
 * reasoning effort (e.g. "Medium", "High", or "Auto" for adaptive/dynamic
 * models such as Gemini), or "" when unknown/not applicable.
 */
export function defaultModelEffortLabel(item: ActiveModelItem): string {
  const def = (item.defaultEffort ?? "").trim();
  if (def) {
    return formatEffortLabel(def);
  }
  const hint = (item.capabilityHint ?? "").toLowerCase();
  if (hint.includes("adaptive") || hint.includes("dynamic")) {
    return "Auto";
  }
  return "";
}

/**
 * Returns the effective reasoning effort label to display alongside a model
 * row: explicit pin wins, falling back to the model's default/adaptive label.
 */
export function effectiveModelEffortLabel(
  item: ActiveModelItem,
  statusEffort?: string,
  isCurrent = false,
): string {
  const pinned =
    configuredModelEffort(item) ||
    (isCurrent ? (statusEffort ?? "").trim() : "");
  if (pinned) {
    return formatEffortLabel(pinned);
  }
  return defaultModelEffortLabel(item);
}

/**
 * Formats an option row inside the Thinking effort submenu, annotating
 * "Default" with the model's built-in default (e.g. "Default (Medium)" or
 * "Default (Auto)").
 */
export function formatEffortMenuOption(
  opt: string,
  item: ActiveModelItem,
): string {
  if (opt !== "") {
    return formatEffortLabel(opt);
  }
  const def = defaultModelEffortLabel(item);
  return def ? `Default (${def})` : "Default";
}

/**
 * Formats a (provider, model) pair as "<provider>/<model>" so duplicate model
 * IDs across providers (for example Gemini via API key, Vertex AI, or OpenRouter)
 * are always unambiguous.
 */
export function formatProviderModelLabel(
  provider: string | undefined,
  model: string | undefined,
): string {
  const p = (provider ?? "").trim();
  const m = (model ?? "").trim();
  if (p && m && p.toLowerCase() !== "setup required") {
    return `${p}/${m}`;
  }
  return m || p;
}

/**
 * Returns a copy of active models sorted alphabetically (case-insensitive) by
 * "<displayId>/<model>", matching Go's provider.AllActiveModels ordering.
 */
export function sortActiveModels(
  models: readonly ActiveModelItem[],
): ActiveModelItem[] {
  return [...models].sort((a, b) => {
    const ak = formatProviderModelLabel(a.displayId || a.providerId, a.model).toLowerCase();
    const bk = formatProviderModelLabel(b.displayId || b.providerId, b.model).toLowerCase();
    if (ak !== bk) {
      return ak < bk ? -1 : 1;
    }
    const ad = a.displayId || a.providerId;
    const bd = b.displayId || b.providerId;
    if (ad !== bd) {
      return ad < bd ? -1 : 1;
    }
    if (a.model !== b.model) {
      return a.model < b.model ? -1 : 1;
    }
    return a.providerId.localeCompare(b.providerId);
  });
}

export function describeSystemPrompt(
  promptId: string | undefined,
  detail: string | undefined,
): { label: string; variant: "normal" | "lite" | "custom" } {
  const id = (promptId ?? "").trim();
  if (id) {
    const lower = id.toLowerCase();
    const isLite = lower.endsWith("-lite");
    const base = isLite ? lower.slice(0, -"-lite".length) : lower;
    const builtin = BUILTIN_PROMPT_LABELS[base];
    if (builtin) {
      return { label: builtin, variant: isLite ? "lite" : "normal" };
    }
    return { label: id, variant: "custom" };
  }
  const d = (detail ?? "").trim();
  const match = /^System Prompt:\s*(.+)$/i.exec(d);
  if (match && match[1]) {
    const raw = match[1].trim();
    const liteMatch = /^(.+?)\s*\(low context\)$/i.exec(raw);
    if (liteMatch && liteMatch[1]) {
      return { label: liteMatch[1].trim(), variant: "lite" };
    }
    return { label: raw, variant: "normal" };
  }
  return { label: "Programmer", variant: "normal" };
}

/**
 * Groups flat built-in prompt presets into (personality -> normalId / liteId)
 * rows for the cascading System Prompt option box.
 */
export function groupPromptPresets(
  presets: readonly SystemPromptPresetItem[],
): PromptTypeGroup[] {
  const byPersonality = new Map<string, PromptTypeGroup>();
  for (const p of presets) {
    const existing = byPersonality.get(p.personality);
    const cleanLabel = p.label.replace(/\s*\(low context\)\s*$/i, "").trim();
    if (!existing) {
      byPersonality.set(p.personality, {
        personality: p.personality,
        label: cleanLabel || p.personality,
        normalId: p.variant === "lite" ? "" : p.id,
        liteId: p.variant === "lite" ? p.id : "",
      });
    } else {
      if (p.variant === "lite") {
        existing.liteId = p.id;
      } else {
        existing.normalId = p.id;
        if (cleanLabel) existing.label = cleanLabel;
      }
    }
  }
  return [...byPersonality.values()];
}

export interface ReconnectRecoveryPlan {
  action: "none" | "resume" | "new";
  root: string;
  hostId: string;
  sessionId: string;
  toast: { message: string; isError: boolean } | null;
}

/**
 * Decides how the desktop UI recovers after reconnecting to the daemon.
 * Transient socket hiccups where no sessions were lost stay silent; daemon
 * restarts automatically reload the active chat (or open a fresh one if it had
 * no persisted turns yet) and emit one plain-English notice.
 */
export function planReconnectRecovery(params: {
  prevActiveId: string;
  prevActiveRoot: string;
  prevActiveHostId?: string;
  wasBusy: boolean;
  lostSessionIds: readonly string[];
  summaries: readonly SessionSummary[];
}): ReconnectRecoveryPlan {
  const { prevActiveId, prevActiveRoot, prevActiveHostId = "", wasBusy, lostSessionIds, summaries } = params;
  if (lostSessionIds.length === 0 || !prevActiveId || !lostSessionIds.includes(prevActiveId)) {
    return { action: "none", root: "", hostId: "", sessionId: "", toast: null };
  }

  const persisted = summaries.find((s) => s.sessionId === prevActiveId && !s.temporary);
  const targetRoot = (persisted?.root || prevActiveRoot).trim();
  const targetHostId = (persisted?.hostId || prevActiveHostId || "").trim();
  const toast = wasBusy
    ? {
        message: "Connection to the background daemon was lost mid-reply; reloaded your current chat.",
        isError: true,
      }
    : {
        message: "Background daemon restarted; reloaded your current chat.",
        isError: false,
      };

  if (persisted && targetRoot) {
    return {
      action: "resume",
      root: targetRoot,
      hostId: targetHostId,
      sessionId: prevActiveId,
      toast,
    };
  }
  if (targetRoot) {
    return {
      action: "new",
      root: targetRoot,
      hostId: targetHostId,
      sessionId: "",
      toast,
    };
  }
  return { action: "none", root: "", hostId: "", sessionId: "", toast };
}

/**
 * Returns a copy of sessions sorted newest-first for sidebar display.
 * Unsaved live sessions sort first, then descending by updated timestamp,
 * with deterministic live and sessionId tie-breakers.
 */
export function sortSessionsNewestFirst(
  sessions: readonly SessionSummary[],
): SessionSummary[] {
  const rank = (s: SessionSummary): number => {
    if (s.live && !s.updated) {
      return Number.POSITIVE_INFINITY;
    }
    const parsed = Date.parse(s.updated ?? "");
    return Number.isNaN(parsed) ? 0 : parsed;
  };
  return [...sessions].sort((a, b) => {
    const ra = rank(a);
    const rb = rank(b);
    if (ra !== rb) {
      return rb - ra;
    }
    if (a.live !== b.live) {
      return a.live ? -1 : 1;
    }
    return a.sessionId.localeCompare(b.sessionId);
  });
}

/**
 * Filters a project's sessions for the sidebar: hides non-live archived rows
 * unless showArchived is enabled (or the row is currently open/active), and
 * reports how many archived chats exist in this project for the toggle label.
 */
export function filterProjectSessions(
  sessions: readonly SessionSummary[],
  showArchived: boolean,
  activeSessionId = "",
): { visible: SessionSummary[]; archivedCount: number; activeCount: number } {
  let archivedCount = 0;
  let activeCount = 0;
  const visible: SessionSummary[] = [];
  for (const s of sessions) {
    if (s.archived) {
      archivedCount++;
      if (showArchived || s.live || (activeSessionId !== "" && s.sessionId === activeSessionId)) {
        visible.push(s);
      }
    } else {
      activeCount++;
      visible.push(s);
    }
  }
  return { visible, archivedCount, activeCount };
}

/**
 * Picks the live session to auto-open on app startup, skipping temporary
 * sessions (which belong to a previous run and are about to be reaped) and
 * archived sessions.
 */
export function pickStartupLiveSession(
  summaries: readonly SessionSummary[],
): SessionSummary | undefined {
  return summaries.find((s) => s.live && Boolean(s.root) && !s.temporary && !s.archived);
}

export interface ToolDisplayInfo {
  displayName: string;
  mcpServer: string;
  isSubagent: boolean;
  isShell: boolean;
}

const TOOL_DISPLAY_NAMES: Readonly<Record<string, string>> = {
  run_shell_command: "Shell",
  shell: "Shell",
  run_shell: "Shell",
  write_file: "Write file",
  edit: "Edit file",
  read_file: "Read file",
  list_directory: "List directory",
  grep_search: "Search",
  grep: "Search",
  search_file_content: "Search",
  run_project_checks: "Project checks",
  google_web_search: "Web search",
  web_fetch: "Web fetch",
  ask_user: "Question",
  continue_agent: "Continue",
  task: "Research subagent",
  code_task: "Coding subagent",
  batch_review: "Review",
  batch_fix: "Fix",
  scratchpad: "Scratchpad",
  session_search: "Search conversation",
  wait_until: "Wait",
  find_symbol: "Find symbol",
  activate_skill: "Activate skill",
  save_memory: "Save memory",
  team_status: "Check team status",
  team_create_member: "Add team member",
  team_configure_member: "Configure team member",
  team_send: "Direct team member",
  team_wait: "Wait on team",
  team_release_member: "Release team member",
};

/**
 * Maps a wire tool name and call ID to its human-friendly TUI display label,
 * MCP server badge (if prefixed with mcp_<server>_), and role flags.
 */
export function formatToolDisplay(
  wireName: string,
  callId = "",
): ToolDisplayInfo {
  if (wireName.startsWith("mcp_")) {
    const rest = wireName.slice("mcp_".length);
    const sep = rest.indexOf("_");
    if (sep > 0 && sep + 1 < rest.length) {
      return {
        displayName: rest.slice(sep + 1),
        mcpServer: rest.slice(0, sep),
        isSubagent: false,
        isShell: false,
      };
    }
  }
  const displayName = TOOL_DISPLAY_NAMES[wireName] ?? (wireName || "tool");
  const isShell =
    wireName === "run_shell_command" ||
    wireName === "shell" ||
    wireName === "run_shell" ||
    callId.startsWith("bang-");
  const isSubagent =
    wireName === "task" ||
    wireName === "code_task" ||
    wireName === "batch_review" ||
    wireName === "batch_fix";
  return { displayName, mcpServer: "", isSubagent, isShell };
}

/**
 * Reports whether text looks like a git-style unified diff (has ---, +++, and @@ lines).
 */
export function looksLikeUnifiedDiff(text: string): boolean {
  if (!text) return false;
  const lines = text.replace(/\r\n/g, "\n").split("\n");
  let hasMinus = false;
  let hasPlus = false;
  let hasHunk = false;
  for (const line of lines) {
    if (line.startsWith("--- ")) hasMinus = true;
    else if (line.startsWith("+++ ")) hasPlus = true;
    else if (line.startsWith("@@")) hasHunk = true;
    if (hasMinus && hasPlus && hasHunk) return true;
  }
  return false;
}

const BRAILLE_FRAMES = ["⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"] as const;

const SPINNER_STOPS: ReadonlyArray<readonly [number, number, number]> = [
  [0x9b, 0x7e, 0xde],
  [0x87, 0xaf, 0xff],
  [0x5f, 0xd7, 0xaf],
  [0x5f, 0xd7, 0x87],
  [0xff, 0xd7, 0x5f],
  [0xff, 0x5f, 0x87],
];

/**
 * Returns the current MiniDot Braille spinner glyph cycling every 80ms.
 */
export function brailleSpinnerFrame(nowMs: number): string {
  const idx = Math.floor(Math.max(0, nowMs) / 80) % BRAILLE_FRAMES.length;
  return BRAILLE_FRAMES[idx] ?? "⠋";
}

/**
 * Interpolates the 6-stop TUI spinner gradient over a 4s cycle (or returns
 * neutral grey under the greyscale theme).
 */
export function spinnerColorHex(nowMs: number, greyscale = false): string {
  if (greyscale) return "#d4d4d4";
  const periodMs = 4000;
  const phase = ((Math.max(0, nowMs) % periodMs) / periodMs) * SPINNER_STOPS.length;
  const i0 = Math.floor(phase) % SPINNER_STOPS.length;
  const i1 = (i0 + 1) % SPINNER_STOPS.length;
  const t = phase - Math.floor(phase);
  const c0 = SPINNER_STOPS[i0] ?? [0x9b, 0x7e, 0xde];
  const c1 = SPINNER_STOPS[i1] ?? [0x87, 0xaf, 0xff];
  const r = Math.round(c0[0] + (c1[0] - c0[0]) * t);
  const g = Math.round(c0[1] + (c1[1] - c0[1]) * t);
  const b = Math.round(c0[2] + (c1[2] - c0[2]) * t);
  const toHex = (n: number): string => n.toString(16).padStart(2, "0");
  return `#${toHex(r)}${toHex(g)}${toHex(b)}`;
}

const DEFAULT_GLOBAL_DIR_DISPLAY = "~/.sagittarius";

function customGlobalDirSegment(globalDirDisplay: string): string {
  const clean = globalDirDisplay.trim().replace(/\\/g, "/").replace(/\/+$/, "");
  if (clean.startsWith("~/") && clean.length > 2) {
    const seg = clean.slice(1);
    return seg === "/.sagittarius" ? "" : seg;
  }
  return "";
}

/**
 * Shortens an absolute context/memory file path for compact tooltip display:
 * remote SSH global files become "<host>:~/.sagittarius/…" (or the configured
 * custom global dir), paths inside a non-home workspace become "./…", and
 * paths under the user's home directory become "~/…".
 */
export function shortenContextPath(
  filePath: string,
  root: string,
  userHome: string,
  hostId = "",
  globalDirDisplay = DEFAULT_GLOBAL_DIR_DISPLAY,
): string {
  const normFile = filePath.replace(/\\/g, "/");
  const normRoot = root.replace(/\\/g, "/").replace(/\/+$/, "");
  const normHome = userHome.replace(/\\/g, "/").replace(/\/+$/, "");
  const cleanHost = hostId.trim();
  const customSeg = customGlobalDirSegment(globalDirDisplay);

  if (normFile.startsWith("ssh://")) {
    const rest = normFile.slice("ssh://".length);
    const slash = rest.indexOf("/");
    if (slash > 0) {
      const remoteHost = rest.slice(0, slash);
      const remotePath = rest.slice(slash);
      const sagIdx = remotePath.indexOf("/.sagittarius/");
      if (sagIdx >= 0) {
        return `${remoteHost}:~/.sagittarius/${remotePath.slice(sagIdx + "/.sagittarius/".length)}`;
      }
      if (customSeg) {
        const customIdx = remotePath.indexOf(`${customSeg}/`);
        if (customIdx >= 0) {
          return `${remoteHost}:~${customSeg}/${remotePath.slice(customIdx + customSeg.length + 1)}`;
        }
      }
      return `${remoteHost}:${remotePath}`;
    }
  }

  if (
    normRoot &&
    normRoot !== normHome &&
    normFile.startsWith(`${normRoot}/`)
  ) {
    return `./${normFile.slice(normRoot.length + 1)}`;
  }
  if (normHome && normFile.startsWith(`${normHome}/`)) {
    return `~/${normFile.slice(normHome.length + 1)}`;
  }
  if (cleanHost) {
    const sagIdx = normFile.indexOf("/.sagittarius/");
    if (sagIdx > 0) {
      return `${cleanHost}:~/.sagittarius/${normFile.slice(sagIdx + "/.sagittarius/".length)}`;
    }
    if (customSeg) {
      const customIdx = normFile.indexOf(`${customSeg}/`);
      if (customIdx > 0) {
        return `${cleanHost}:~${customSeg}/${normFile.slice(customIdx + customSeg.length + 1)}`;
      }
    }
  }
  return filePath;
}

export interface ContextFileItem {
  kind: "AGENTS" | "MEMORY";
  shortPath: string;
}

export interface FormattedContextSummary {
  text: string;
  title: string;
  files: ContextFileItem[];
}

/**
 * Formats the posture strip summary for loaded AGENTS.md instruction files,
 * MEMORY.md fact files, and discovered skills, separating instruction files
 * from memory files instead of calling all of them "AGENTS.md".
 */
export function formatLoadedContextSummary(
  loadedFiles: readonly string[],
  skillCount: number,
  skillsDisabled: boolean,
  root: string,
  userHome: string,
  hostId = "",
  globalDirDisplay = DEFAULT_GLOBAL_DIR_DISPLAY,
): FormattedContextSummary {
  let agentsCount = 0;
  let memoryCount = 0;
  const files: ContextFileItem[] = [];
  for (const p of loadedFiles) {
    const norm = p.replace(/\\/g, "/");
    const base = norm.slice(norm.lastIndexOf("/") + 1);
    const short = shortenContextPath(p, root, userHome, hostId, globalDirDisplay);
    if (base.toUpperCase() === "MEMORY.MD") {
      memoryCount++;
      files.push({ kind: "MEMORY", shortPath: short });
    } else if (base) {
      agentsCount++;
      files.push({ kind: "AGENTS", shortPath: short });
    }
  }

  const parts: string[] = [];
  if (agentsCount > 0) {
    parts.push(`${agentsCount} AGENTS.md`);
  }
  if (memoryCount > 0) {
    parts.push(`${memoryCount} memory`);
  }
  if (skillsDisabled) {
    parts.push("skills: off");
  } else if (skillCount > 0) {
    parts.push(`${skillCount} skill${skillCount === 1 ? "" : "s"}`);
  }

  return {
    text: parts.join(" · "),
    title: files.map((f) => f.shortPath).join("\n"),
    files,
  };
}

/**
 * Computes a collision-free sidebar/UI state key for a local or SSH workspace.
 * Local workspaces return their plain path so existing persisted UI state keys
 * stay byte-for-byte compatible.
 */
export function projectWorkspaceKey(hostId: string | undefined, root: string): string {
  const h = (hostId ?? "").trim();
  if (!h) {
    return root;
  }
  const cleanRoot = root.startsWith("/") ? root : `/${root}`;
  return `ssh://${h}${cleanRoot}`;
}

export interface HostStateBadge {
  label: string;
  dotClass: string;
  toneClass: string;
  stateWord: string;
}

export const DEFAULT_FONT_SIZE_PX = 13;
export const DEFAULT_CODE_FONT_SIZE_PX = 12;
export const MIN_FONT_SIZE_PX = 10;
export const MAX_FONT_SIZE_PX = 22;

/**
 * Parses and clamps a desktop font size (px) to [MIN_FONT_SIZE_PX, MAX_FONT_SIZE_PX],
 * falling back to `fallback` when unset or invalid.
 */
export function clampFontSizePx(raw: unknown, fallback: number): number {
  const n = typeof raw === "number" ? raw : Number.parseInt(String(raw ?? "").trim(), 10);
  if (!Number.isFinite(n) || Number.isNaN(n) || n <= 0) {
    return fallback;
  }
  return Math.max(MIN_FONT_SIZE_PX, Math.min(MAX_FONT_SIZE_PX, Math.round(n)));
}

/**
 * Steps UI and code font sizes together by `delta` (+1 / -1), clamped to valid
 * bounds so keyboard zoom keeps the user's relative UI-vs-code ratio intact.
 */
export function stepFontSizes(
  uiPx: number,
  codePx: number,
  delta: -1 | 1,
): { fontSize: number; codeFontSize: number } {
  return {
    fontSize: clampFontSizePx(uiPx + delta, DEFAULT_FONT_SIZE_PX),
    codeFontSize: clampFontSizePx(codePx + delta, DEFAULT_CODE_FONT_SIZE_PX),
  };
}

/**
 * Formats an accessible SSH host badge (pairing status text with colour tokens
 * so connection health is never communicated by colour alone).
 */
export function formatHostStateBadge(
  hostId: string | undefined,
  hostState: string | undefined,
  brainRemote = false,
): HostStateBadge | null {
  const id = (hostId ?? "").trim();
  if (!id) {
    return null;
  }
  const st = (hostState ?? "").trim().toLowerCase();
  const modeSuffix = brainRemote ? " · brain-remote" : "";
  switch (st) {
    case "reconnecting":
    case "connecting":
      return {
        label: `ssh:${id} · ${st}${modeSuffix}`,
        dotClass: "sag-status-dot sag-status-dot-warn",
        toneClass: "text-warning",
        stateWord: st,
      };
    case "down":
      return {
        label: `ssh:${id} · disconnected${modeSuffix}`,
        dotClass: "sag-status-dot sag-status-dot-err",
        toneClass: "text-danger",
        stateWord: "disconnected",
      };
    case "ready":
      return {
        label: `ssh:${id}${modeSuffix}`,
        dotClass: "sag-status-dot sag-status-dot-ok",
        toneClass: "text-info",
        stateWord: "connected",
      };
    default:
      return {
        label: `ssh:${id}${modeSuffix}`,
        dotClass: "sag-status-dot",
        toneClass: "text-secondary",
        stateWord: st || "idle",
      };
  }
}
