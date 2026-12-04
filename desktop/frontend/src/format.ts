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

/**
 * Formats a session row subtitle without truncating default CLI session IDs
 * ("sagittarius-<pid>") into "sagittar".
 */
export function formatSessionSubtitle(
  s: SessionSummary,
  nowMs = Date.now(),
): string {
  const parts: string[] = [];
  if (s.branch) parts.push(s.branch);
  if (s.model) parts.push(s.model);
  if (s.updated) {
    const dt = formatShortTimestamp(s.updated, nowMs);
    if (dt) parts.push(dt);
  }
  return parts.join(" · ");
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
 * Resolves the active effort pin configured on an ActiveModelItem (project
 * override wins over global, falling back to "").
 */
export function configuredModelEffort(item: ActiveModelItem): string {
  const proj = (item.projectSettings?.["reasoningEffort"] ?? "").trim();
  if (proj) return proj;
  return (item.globalSettings?.["reasoningEffort"] ?? "").trim();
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
  wasBusy: boolean;
  lostSessionIds: readonly string[];
  summaries: readonly SessionSummary[];
}): ReconnectRecoveryPlan {
  const { prevActiveId, prevActiveRoot, wasBusy, lostSessionIds, summaries } = params;
  if (lostSessionIds.length === 0 || !prevActiveId || !lostSessionIds.includes(prevActiveId)) {
    return { action: "none", root: "", sessionId: "", toast: null };
  }

  const persisted = summaries.find((s) => s.sessionId === prevActiveId);
  const targetRoot = (persisted?.root || prevActiveRoot).trim();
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
      sessionId: prevActiveId,
      toast,
    };
  }
  if (targetRoot) {
    return {
      action: "new",
      root: targetRoot,
      sessionId: "",
      toast,
    };
  }
  return { action: "none", root: "", sessionId: "", toast };
}
