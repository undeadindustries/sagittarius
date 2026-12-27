// Pure, DOM-free state and ranking model for Antigravity-style inline slash
// command and skill chips inside the Desktop composer.

import { normalizeOpPath, operationNeedsArgs } from "./slashops.ts";
import type { OperationDescriptor, SkillInfoItem } from "./types.ts";

/** Visual icon category rendered as an inline SVG in popups and chips. */
export type SlashIconKind =
  | "plan"
  | "ask"
  | "debug"
  | "agent"
  | "team"
  | "grill"
  | "goal"
  | "btw"
  | "skill"
  | "shell"
  | "chat"
  | "settings"
  | "tools"
  | "info"
  | "memory"
  | "command";

export type SlashItemKind = "command" | "skill";
export type SlashSelectBehavior = "chip" | "immediate";
export type ModeTarget = "plan" | "ask" | "debug" | "agent" | "team-lead";

/** One inline pill currently mounted inside the composer input box. */
export interface ComposerSlashChip {
  id: string;
  kind: SlashItemKind;
  op: string;
  label: string;
  icon: SlashIconKind;
  modeTarget?: ModeTarget | undefined;
  isBang?: boolean | undefined;
}

/** Inclusive-start, exclusive-end highlight range inside a displayed string. */
export interface TextRange {
  start: number;
  end: number;
}

/** Centered description snippet with optional leading/trailing ellipses. */
export interface DescSnippet {
  prefixEllipsis: boolean;
  suffixEllipsis: boolean;
  text: string;
  matchRange: TextRange | null;
}

/** One ranked row displayed inside the unified `/` autocomplete popup. */
export interface SlashPopupItem {
  id: string;
  kind: SlashItemKind;
  op: string;
  label: string;
  description: string;
  icon: SlashIconKind;
  behavior: SlashSelectBehavior;
  modeTarget?: ModeTarget | undefined;
  isBang?: boolean | undefined;
  nameMatch: TextRange | null;
  descSnippet: DescSnippet;
}

/** Concrete action produced when submitting the composer with active chips. */
export type ChipSubmission =
  | { kind: "empty" }
  | { kind: "error"; message: string }
  | { kind: "mode_only"; modeTarget: ModeTarget }
  | { kind: "mode_and_prompt"; modeTarget: ModeTarget; text: string }
  | { kind: "slash_op"; op: string; args: string }
  | { kind: "bang"; text: string }
  | { kind: "prompt"; text: string };

const MODE_SHORTCUTS: Readonly<Record<string, ModeTarget>> = {
  plan: "plan",
  ask: "ask",
  debug: "debug",
  agent: "agent",
  "team-lead": "team-lead",
};

/**
 * Workflow commands that naturally accept trailing prompt or objective text,
 * so selecting them turns into an inline chip rather than firing empty.
 */
const CHIP_WORKFLOW_OPS = new Set<string>([
  "plan",
  "ask",
  "debug",
  "agent",
  "team-lead",
  "proceed",
  "goal",
  "goal start",
  "goal set",
  "goal create",
  "grill",
  "grill start",
  "btw",
  "run",
]);

/** Preferred order when the user types `/` with an empty query. */
const DEFAULT_PRIORITY_OPS: readonly string[] = [
  "plan",
  "grill",
  "goal",
  "team-lead",
  "btw",
  "ask",
  "debug",
  "agent",
  "run",
  "clear",
  "diff",
  "undo",
  "providers",
  "models",
  "modes",
  "settings",
  "mcp",
  "tools",
  "stats",
  "help",
];

const DEFAULT_PRIORITY_RANK: ReadonlyMap<string, number> = new Map(
  DEFAULT_PRIORITY_OPS.map((op, idx) => [op, idx]),
);

/** Synthetic descriptor for `/run` so shell commands appear in the `/` popup. */
const RUN_SYNTHETIC_OP: OperationDescriptor = {
  op: "run",
  path: ["run"],
  description: "Run a local shell command (! alias)",
  args: "<command>",
};

const DESC_SNIPPET_MAX_CHARS = 92;
const DESC_SNIPPET_LEFT_CONTEXT = 24;

/** Maps a slash command path to its inline SVG icon kind. */
export function iconKindForCommand(opPath: string): SlashIconKind {
  const norm = normalizeOpPath(opPath).toLowerCase();
  const root = norm.split(" ")[0] ?? "";
  if (root === "plan" || norm === "mode plan" || root === "proceed") return "plan";
  if (root === "ask" || norm === "mode ask") return "ask";
  if (root === "debug" || norm === "mode debug") return "debug";
  if (root === "agent" || norm === "mode agent") return "agent";
  if (
    root === "team-lead" ||
    root === "team" ||
    root === "takeover" ||
    norm === "mode team-lead" ||
    norm === "mode lead"
  ) {
    return "team";
  }
  if (root === "grill") return "grill";
  if (root === "goal") return "goal";
  if (root === "btw") return "btw";
  if (root === "run") return "shell";
  if (root === "skills" || root === "agents") return "skill";
  if (
    root === "chat" ||
    root === "resume" ||
    root === "clear" ||
    root === "compress" ||
    root === "google-chat" ||
    root === "gchat"
  ) {
    return "chat";
  }
  if (
    root === "settings" ||
    root === "providers" ||
    root === "models" ||
    root === "model" ||
    root === "modes" ||
    root === "subagents" ||
    root === "reasoning" ||
    root === "theme" ||
    root === "system-prompt" ||
    root === "readonly"
  ) {
    return "settings";
  }
  if (root === "mcp" || root === "tools" || root === "hooks" || root === "diff" || root === "undo") {
    return "tools";
  }
  if (root === "memory" || root === "constraints" || root === "scratchpad") return "memory";
  if (root === "help" || root === "about" || root === "stats" || root === "toolkit" || root === "copy") {
    return "info";
  }
  return "command";
}

/**
 * Decides whether selecting `op` from the `/` popup inserts an inline composer
 * chip ("chip") or executes/opens immediately on a single Enter ("immediate").
 */
export function classifySlashBehavior(op: OperationDescriptor): SlashSelectBehavior {
  const norm = normalizeOpPath(op.op).toLowerCase();
  if (CHIP_WORKFLOW_OPS.has(norm)) {
    return "chip";
  }
  if (operationNeedsArgs(op)) {
    return "chip";
  }
  return "immediate";
}

/** Converts a popup row into the composer chip inserted when selected. */
export function popupItemToChip(item: SlashPopupItem): ComposerSlashChip {
  return {
    id: item.id,
    kind: item.kind,
    op: item.op,
    label: item.label,
    icon: item.icon,
    ...(item.modeTarget !== undefined ? { modeTarget: item.modeTarget } : {}),
    ...(item.isBang ? { isBang: true } : {}),
  };
}

/**
 * Adds a chip to the composer pill strip. Multiple skill chips stack in order
 * without duplicates, while a command chip replaces any existing primary
 * command chip and stays pinned at index 0.
 */
export function addComposerChip(
  chips: readonly ComposerSlashChip[],
  next: ComposerSlashChip,
): ComposerSlashChip[] {
  if (next.kind === "skill") {
    if (chips.some((c) => c.kind === "skill" && c.op === next.op)) {
      return [...chips];
    }
    return [...chips, next];
  }
  // Primary command chip: replace any prior command chip and keep it first.
  const skillsOnly = chips.filter((c) => c.kind === "skill");
  return [next, ...skillsOnly];
}

/** Removes a single chip by id, preserving order of remaining chips. */
export function removeComposerChip(
  chips: readonly ComposerSlashChip[],
  id: string,
): ComposerSlashChip[] {
  return chips.filter((c) => c.id !== id);
}

/**
 * Builds a centered description snippet around the first case-insensitive
 * occurrence of `query`, matching Antigravity's `...context match...` display.
 */
export function buildDescSnippet(
  description: string,
  query: string,
  maxChars = DESC_SNIPPET_MAX_CHARS,
): DescSnippet {
  const clean = description.replace(/\s+/g, " ").trim();
  if (!clean) {
    return { prefixEllipsis: false, suffixEllipsis: false, text: "", matchRange: null };
  }
  const q = query.trim().toLowerCase();
  const matchIdx = q ? clean.toLowerCase().indexOf(q) : -1;

  if (clean.length <= maxChars) {
    return {
      prefixEllipsis: false,
      suffixEllipsis: false,
      text: clean,
      matchRange: matchIdx >= 0 ? { start: matchIdx, end: matchIdx + q.length } : null,
    };
  }

  if (matchIdx < 0) {
    return {
      prefixEllipsis: false,
      suffixEllipsis: true,
      text: clean.slice(0, maxChars).trimEnd(),
      matchRange: null,
    };
  }

  let start = Math.max(0, matchIdx - DESC_SNIPPET_LEFT_CONTEXT);
  let end = start + maxChars;
  if (end > clean.length) {
    end = clean.length;
    start = Math.max(0, end - maxChars);
  }
  const slice = clean.slice(start, end);
  return {
    prefixEllipsis: start > 0,
    suffixEllipsis: end < clean.length,
    text: slice,
    matchRange: {
      start: matchIdx - start,
      end: Math.min(slice.length, matchIdx - start + q.length),
    },
  };
}

/**
 * Checks whether all characters of `needle` appear in order in `haystack`,
 * returning the span length for scoring or -1 if not a subsequence.
 */
function subsequenceSpan(haystack: string, needle: string): number {
  let first = -1;
  let pos = 0;
  for (let i = 0; i < needle.length; i++) {
    const ch = needle[i] ?? "";
    const idx = haystack.indexOf(ch, pos);
    if (idx < 0) return -1;
    if (first < 0) first = idx;
    pos = idx + 1;
  }
  return first < 0 ? 0 : pos - first;
}

interface ScoredItem {
  item: SlashPopupItem;
  tier: number;
  subScore: number;
}

function scoreCandidate(
  label: string,
  description: string,
  query: string,
  kind: SlashItemKind,
  opNorm: string,
): { matched: boolean; tier: number; subScore: number; nameMatch: TextRange | null } {
  if (!query) {
    if (kind === "command") {
      const prio = DEFAULT_PRIORITY_RANK.get(opNorm);
      if (prio !== undefined) {
        return { matched: true, tier: 0, subScore: prio, nameMatch: null };
      }
      // Keep top-level commands ahead of multi-word subcommands and skills.
      const isSub = opNorm.includes(" ");
      return { matched: true, tier: isSub ? 2 : 1, subScore: 0, nameMatch: null };
    }
    return { matched: true, tier: 3, subScore: 0, nameMatch: null };
  }

  const labelLower = label.toLowerCase();
  const descLower = description.toLowerCase();

  if (labelLower === query) {
    return {
      matched: true,
      tier: 0,
      subScore: kind === "command" ? 0 : 1,
      nameMatch: { start: 0, end: query.length },
    };
  }
  if (labelLower.startsWith(query)) {
    return {
      matched: true,
      tier: 1,
      subScore: labelLower.length + (kind === "command" ? 0 : 50),
      nameMatch: { start: 0, end: query.length },
    };
  }
  const nameIdx = labelLower.indexOf(query);
  if (nameIdx >= 0) {
    return {
      matched: true,
      tier: 2,
      subScore: nameIdx * 10 + (kind === "command" ? 0 : 25),
      nameMatch: { start: nameIdx, end: nameIdx + query.length },
    };
  }
  const descIdx = descLower.indexOf(query);
  if (descIdx >= 0) {
    return {
      matched: true,
      tier: 3,
      subScore: descIdx + (kind === "command" ? 0 : 100),
      nameMatch: null,
    };
  }
  if (query.length >= 2) {
    const span = subsequenceSpan(labelLower, query);
    if (span >= 0) {
      return {
        matched: true,
        tier: 4,
        subScore: span + (kind === "command" ? 0 : 50),
        nameMatch: null,
      };
    }
  }
  return { matched: false, tier: 99, subScore: 0, nameMatch: null };
}

/**
 * Ranks built-in slash commands (plus `/run`) and enabled installed skills
 * for the unified `/` autocomplete popup.
 */
export function rankSlashPopupItems(
  rawQuery: string,
  operations: readonly OperationDescriptor[],
  skills: readonly SkillInfoItem[],
  skillsEnabled: boolean,
  activeChips: readonly ComposerSlashChip[],
  limit = 14,
): SlashPopupItem[] {
  const query = rawQuery.replace(/^\/+/, "").trim().toLowerCase();
  const activeSkillNames = new Set(
    activeChips.filter((c) => c.kind === "skill").map((c) => c.op.toLowerCase()),
  );
  const scored: ScoredItem[] = [];
  const seenOps = new Set<string>();

  const allOps: OperationDescriptor[] = [...operations];
  if (!allOps.some((o) => normalizeOpPath(o.op).toLowerCase() === "run")) {
    allOps.push(RUN_SYNTHETIC_OP);
  }

  for (const op of allOps) {
    const norm = normalizeOpPath(op.op);
    const normLower = norm.toLowerCase();
    if (!norm || seenOps.has(normLower)) continue;
    seenOps.add(normLower);

    // Hide TUI-only screen/mouse entries from default unfiltered `/` menu,
    // while still keeping them discoverable if explicitly typed.
    if (!query && (normLower === "screen" || normLower.startsWith("screen ") || normLower === "mouse" || normLower.startsWith("mouse "))) {
      continue;
    }

    const desc = (op.description ?? "").trim();
    const res = scoreCandidate(norm, desc, query, "command", normLower);
    if (!res.matched) continue;

    const modeTarget = MODE_SHORTCUTS[normLower];
    const isBang = normLower === "run";
    scored.push({
      tier: res.tier,
      subScore: res.subScore,
      item: {
        id: `cmd:${normLower}`,
        kind: "command",
        op: norm,
        label: norm,
        description: desc,
        icon: iconKindForCommand(norm),
        behavior: classifySlashBehavior(op),
        ...(modeTarget !== undefined ? { modeTarget } : {}),
        ...(isBang ? { isBang: true } : {}),
        nameMatch: res.nameMatch,
        descSnippet: buildDescSnippet(desc, query),
      },
    });
  }

  if (skillsEnabled) {
    for (const sk of skills) {
      const name = (sk.name ?? "").trim();
      if (!name || sk.disabled) continue;
      if (activeSkillNames.has(name.toLowerCase())) continue;
      // Avoid shadowing an exact built-in command id; skill still gets unique id.
      const desc = (sk.description ?? "").trim();
      const res = scoreCandidate(name, desc, query, "skill", name.toLowerCase());
      if (!res.matched) continue;

      scored.push({
        tier: res.tier,
        subScore: res.subScore,
        item: {
          id: `skill:${name.toLowerCase()}`,
          kind: "skill",
          op: name,
          label: name,
          description: desc,
          icon: "skill",
          behavior: "chip",
          nameMatch: res.nameMatch,
          descSnippet: buildDescSnippet(desc, query),
        },
      });
    }
  }

  scored.sort((a, b) => {
    if (a.tier !== b.tier) return a.tier - b.tier;
    if (a.subScore !== b.subScore) return a.subScore - b.subScore;
    return a.item.label.localeCompare(b.item.label);
  });

  return scored.slice(0, Math.max(1, limit)).map((s) => s.item);
}

/**
 * Reports whether a `/` composer query should skip local command/skill ranking
 * and fall through to daemon `rpc.complete` for argument completion (e.g.
 * `/theme `, `/theme dr`, or `/chat resume `).
 */
export function shouldFallThroughToArgCompletion(
  rawQuery: string,
  operations: readonly OperationDescriptor[],
): boolean {
  const afterSlash = rawQuery.replace(/^\/+/, "");
  if (!/\s/.test(afterSlash)) {
    return false;
  }
  const opPaths = new Set<string>();
  for (const op of operations) {
    const norm = normalizeOpPath(op.op).toLowerCase();
    if (norm) opPaths.add(norm);
  }
  const trimmed = afterSlash.replace(/\s+/g, " ").trim().toLowerCase();
  if (!trimmed) return false;

  const hasSubcommand = (prefix: string): boolean => {
    const withSpace = `${prefix} `;
    for (const p of opPaths) {
      if (p.startsWith(withSpace)) return true;
    }
    return false;
  };

  if (/\s$/.test(afterSlash) && opPaths.has(trimmed) && !hasSubcommand(trimmed)) {
    return true;
  }

  const tokens = trimmed.split(" ");
  for (let i = 1; i < tokens.length; i++) {
    const candidate = tokens.slice(0, i).join(" ");
    if (opPaths.has(candidate) && !hasSubcommand(candidate)) {
      return true;
    }
  }
  return false;
}

/**
 * Escapes a skill name for `@skill:<name>` serialization so `internal/atmention`
 * `scanPath` parses spaces, backslashes, delimiter punctuation, and trailing
 * dots as a single token.
 */
export function escapeAtMentionToken(name: string): string {
  const escaped = name.replace(/[\\\s,;!?()[\]{}]/g, "\\$&");
  return escaped.endsWith(".") ? `${escaped.slice(0, -1)}\\.` : escaped;
}

const DRAFT_CHIPS_ENVELOPE_PREFIX = "\x1esag-chips-v1:";

const VALID_SLASH_ICON_KINDS = new Set<SlashIconKind>([
  "plan",
  "ask",
  "debug",
  "agent",
  "grill",
  "goal",
  "btw",
  "skill",
  "shell",
  "chat",
  "settings",
  "tools",
  "info",
  "memory",
  "team",
  "command",
]);

const VALID_MODE_TARGETS = new Set<ModeTarget>(["plan", "ask", "debug", "agent", "team-lead"]);

function parseDraftChip(raw: unknown): ComposerSlashChip | null {
  if (!raw || typeof raw !== "object") return null;
  const obj = raw as Record<string, unknown>;
  const id = typeof obj.id === "string" ? obj.id : "";
  const kind = obj.kind === "command" || obj.kind === "skill" ? obj.kind : null;
  const op = typeof obj.op === "string" ? obj.op : "";
  const label = typeof obj.label === "string" ? obj.label : "";
  const icon =
    typeof obj.icon === "string" && VALID_SLASH_ICON_KINDS.has(obj.icon as SlashIconKind)
      ? (obj.icon as SlashIconKind)
      : null;
  if (!id || !kind || !op || !label || !icon) return null;

  const modeTarget =
    typeof obj.modeTarget === "string" && VALID_MODE_TARGETS.has(obj.modeTarget as ModeTarget)
      ? (obj.modeTarget as ModeTarget)
      : undefined;
  const isBang = obj.isBang === true ? true : undefined;
  return {
    id,
    kind,
    op,
    label,
    icon,
    ...(modeTarget !== undefined ? { modeTarget } : {}),
    ...(isBang ? { isBang: true } : {}),
  };
}

/**
 * Serializes composer text and active chips into the string persisted in
 * `ComposerDraftRecord.text`. Plain text without chips passes through unchanged
 * for backward compatibility with existing drafts.
 */
export function encodeComposerDraftText(
  text: string,
  chips: readonly ComposerSlashChip[],
): string {
  if (chips.length === 0 && !text.startsWith(DRAFT_CHIPS_ENVELOPE_PREFIX)) {
    return text;
  }
  return `${DRAFT_CHIPS_ENVELOPE_PREFIX}${JSON.stringify({ chips, text })}`;
}

/**
 * Restores composer text and chips from `ComposerDraftRecord.text`. Unwrapped
 * plain-text drafts decode with an empty chip list.
 */
export function decodeComposerDraftText(raw: string): {
  text: string;
  chips: ComposerSlashChip[];
} {
  if (!raw.startsWith(DRAFT_CHIPS_ENVELOPE_PREFIX)) {
    return { text: raw, chips: [] };
  }
  try {
    const parsed: unknown = JSON.parse(raw.slice(DRAFT_CHIPS_ENVELOPE_PREFIX.length));
    if (!parsed || typeof parsed !== "object") {
      return { text: raw, chips: [] };
    }
    const obj = parsed as Record<string, unknown>;
    if (typeof obj.text !== "string" || !Array.isArray(obj.chips)) {
      return { text: raw, chips: [] };
    }
    const chips: ComposerSlashChip[] = [];
    for (const item of obj.chips) {
      const chip = parseDraftChip(item);
      if (chip) chips.push(chip);
    }
    return { text: obj.text, chips };
  } catch {
    return { text: raw, chips: [] };
  }
}

/**
 * Computes the submission payload when the user presses Enter with one or more
 * composer chips active. Skill chips serialize to `@skill:<name>` prefixes so
 * `internal/atmention` expands them cleanly on the daemon.
 */
export function buildChipSubmission(
  chips: readonly ComposerSlashChip[],
  rawText: string,
  hasAttachments: boolean,
): ChipSubmission {
  const trimmed = rawText.trim();
  const primary = chips.find((c) => c.kind === "command") ?? null;
  const skillChips = chips.filter((c) => c.kind === "skill");

  const skillPrefix = skillChips.map((s) => `@skill:${escapeAtMentionToken(s.op)}`).join(" ");
  const body = [skillPrefix, trimmed].filter((p) => p !== "").join(" ");

  if (!primary && skillChips.length === 0) {
    if (!trimmed && !hasAttachments) return { kind: "empty" };
    return { kind: "prompt", text: trimmed };
  }

  if (primary?.isBang) {
    if (!trimmed) {
      return { kind: "error", message: "Usage: /run <command>" };
    }
    return { kind: "bang", text: `/run ${trimmed}` };
  }

  if (primary?.modeTarget) {
    if (!body && !hasAttachments) {
      return { kind: "mode_only", modeTarget: primary.modeTarget };
    }
    return { kind: "mode_and_prompt", modeTarget: primary.modeTarget, text: body };
  }

  if (primary) {
    return { kind: "slash_op", op: primary.op, args: body };
  }

  // Only skill chips (no command chip).
  return { kind: "prompt", text: body };
}
