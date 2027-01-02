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
export type SlashTriggerScope = "leading" | "inline";
export type ChipSlot = "mode" | "workflow" | "skill";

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

/** Decomposed 3-slot view of active composer chips. */
export interface ChipSlots {
  mode: ComposerSlashChip | null;
  workflow: ComposerSlashChip | null;
  skills: ComposerSlashChip[];
}

/** Active `/` token under the composer caret. */
export interface SlashTrigger {
  /** Index of the leading `/` character in `value`. */
  start: number;
  /** Exclusive end index of the token (equals `cursor`). */
  end: number;
  /** Raw slice `value.slice(start, end)` including the leading `/`. */
  raw: string;
  /** Query text after `/`. */
  query: string;
  /**
   * "leading" when `/` starts an otherwise empty single-line input with no
   * active chips (enables immediate ops, multi-word subcommands, and daemon arg
   * completion). "inline" everywhere else (composable chip items only).
   */
  scope: SlashTriggerScope;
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
  | { kind: "mode_and_slash_op"; modeTarget: ModeTarget; op: string; args: string }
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

/**
 * Single-token composable commands eligible on mid-sentence / multi-chip
 * `inline` `/` triggers (excludes immediate commands, `/run`, and multi-word
 * non-workflow subcommands).
 */
const INLINE_COMPOSABLE_OPS = new Set<string>([
  "plan",
  "ask",
  "debug",
  "agent",
  "team-lead",
  "proceed",
  "goal",
  "grill",
  "btw",
]);

const GOAL_LEADING_FLAGS = new Set<string>(["--interview", "--clarify", "-i"]);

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

/** Reports whether `op` is `/goal` or one of its start aliases. */
export function isGoalWorkflowOp(op: string): boolean {
  const norm = normalizeOpPath(op).toLowerCase();
  return norm === "goal" || norm === "goal start" || norm === "goal set" || norm === "goal create";
}

/** Reports whether `op` is `/grill` or `/grill start`. */
export function isGrillWorkflowOp(op: string): boolean {
  const norm = normalizeOpPath(op).toLowerCase();
  return norm === "grill" || norm === "grill start";
}

/** Classifies a chip into its 3-slot composition bucket. */
export function chipSlot(chip: ComposerSlashChip): ChipSlot {
  if (chip.kind === "skill") return "skill";
  if (chip.modeTarget !== undefined) return "mode";
  return "workflow";
}

/** Splits active composer chips into `[mode, workflow, skills]`. */
export function splitChipSlots(chips: readonly ComposerSlashChip[]): ChipSlots {
  let mode: ComposerSlashChip | null = null;
  let workflow: ComposerSlashChip | null = null;
  const skills: ComposerSlashChip[] = [];
  for (const c of chips) {
    const slot = chipSlot(c);
    if (slot === "mode" && !mode) mode = c;
    else if (slot === "workflow" && !workflow) workflow = c;
    else if (slot === "skill") skills.push(c);
  }
  return { mode, workflow, skills };
}

/**
 * Reports whether a mode chip and a workflow chip can run together cleanly on
 * the daemon without tripping backend mode gates (`goal.go`, `grill.go`).
 */
export function areModeAndWorkflowCompatible(
  modeTarget: ModeTarget,
  workflow: ComposerSlashChip,
): boolean {
  const op = normalizeOpPath(workflow.op).toLowerCase();
  if (workflow.isBang || op === "run" || op === "btw") return false;
  if (isGoalWorkflowOp(op)) {
    return modeTarget === "agent" || modeTarget === "debug" || modeTarget === "team-lead";
  }
  if (isGrillWorkflowOp(op)) {
    return modeTarget === "agent" || modeTarget === "debug";
  }
  if (op === "proceed") {
    return modeTarget === "agent" || modeTarget === "team-lead";
  }
  return false;
}

function workflowSupportsSkills(workflow: ComposerSlashChip): boolean {
  if (workflow.isBang) return false;
  const op = normalizeOpPath(workflow.op).toLowerCase();
  return (
    isGoalWorkflowOp(op) ||
    isGrillWorkflowOp(op) ||
    op === "btw" ||
    op === "proceed"
  );
}

/**
 * Adds a chip in canonical slot order `[Mode?, Workflow?, ...Skills]`.
 * - Skills stack without duplicates (dropping standalone `/run` or non-prompt ops).
 * - Mode chips replace any existing mode chip and drop an incompatible workflow chip.
 * - Workflow chips replace any existing workflow chip and drop an incompatible mode
 *   chip (and `/run` drops skills too since shell bang is not an LLM prompt).
 */
export function addComposerChip(
  chips: readonly ComposerSlashChip[],
  next: ComposerSlashChip,
): ComposerSlashChip[] {
  const slots = splitChipSlots(chips);
  const nextSlot = chipSlot(next);
  const nextOpLower = normalizeOpPath(next.op).toLowerCase();

  const assemble = (
    mode: ComposerSlashChip | null,
    workflow: ComposerSlashChip | null,
    skills: ComposerSlashChip[],
  ): ComposerSlashChip[] => {
    const out: ComposerSlashChip[] = [];
    if (mode) out.push(mode);
    if (workflow) out.push(workflow);
    out.push(...skills);
    return out;
  };

  if (nextSlot === "skill") {
    if (slots.skills.some((s) => s.op.toLowerCase() === next.op.toLowerCase())) {
      return assemble(slots.mode, slots.workflow, slots.skills);
    }
    const keptWorkflow =
      slots.workflow && workflowSupportsSkills(slots.workflow) ? slots.workflow : null;
    return assemble(slots.mode, keptWorkflow, [...slots.skills, next]);
  }

  if (nextSlot === "mode") {
    const target = next.modeTarget;
    if (!target) return assemble(slots.mode, slots.workflow, slots.skills);
    const keptWorkflow =
      slots.workflow && areModeAndWorkflowCompatible(target, slots.workflow)
        ? slots.workflow
        : null;
    return assemble(next, keptWorkflow, slots.skills);
  }

  // nextSlot === "workflow"
  if (next.isBang || nextOpLower === "run") {
    return [next];
  }
  const keptMode =
    slots.mode?.modeTarget && areModeAndWorkflowCompatible(slots.mode.modeTarget, next)
      ? slots.mode
      : null;
  const keptSkills = workflowSupportsSkills(next) ? slots.skills : [];
  return assemble(keptMode, next, keptSkills);
}

/** Removes a single chip by id, preserving order of remaining chips. */
export function removeComposerChip(
  chips: readonly ComposerSlashChip[],
  id: string,
): ComposerSlashChip[] {
  return chips.filter((c) => c.id !== id);
}

/**
 * Finds an active `/` trigger at the caret. Returns null when:
 * - there is an active text selection (`selectionStart !== selectionEnd`),
 * - the character immediately after the caret is non-whitespace (mid-word),
 * - the active token does not start with `/` at offset 0 or after whitespace,
 * - or the token contains a second `/` (Unix filesystem path like `/etc/hosts`).
 */
export function extractSlashTrigger(
  value: string,
  selectionStart: number,
  selectionEnd: number,
  activeChips: readonly ComposerSlashChip[],
): SlashTrigger | null {
  if (selectionStart !== selectionEnd) return null;
  const cursor = Math.max(0, Math.min(selectionStart, value.length));
  if (cursor < value.length && !/\s/.test(value[cursor] ?? "")) {
    return null;
  }

  // Case 1: Leading single-line command mode (no active chips, nothing before `/`).
  if (activeChips.length === 0 && !value.includes("\n")) {
    const leadMatch = /^([ \t]*)(\/.*)$/.exec(value.slice(0, cursor));
    if (leadMatch) {
      const start = (leadMatch[1] ?? "").length;
      const raw = leadMatch[2] ?? "";
      const firstTok = raw.split(/\s/, 1)[0] ?? "";
      if (firstTok.indexOf("/", 1) !== -1) return null;

      // If the user typed a second `/token` on the same line (e.g. `/plan /gol`),
      // fall through to Case 2 so `/gol` triggers an inline popup without losing `/plan `.
      if (!/\s\/[^\s]*$/.test(raw)) {
        const restOfLine = value.slice(cursor);
        if (restOfLine.trim() === "") {
          return {
            start,
            end: cursor,
            raw,
            query: raw.slice(1),
            scope: "leading",
          };
        }
        // Prose follows the caret (e.g. `/pl| fix auth`): single-token inline mode.
        if (/\s/.test(raw)) return null;
        return {
          start,
          end: cursor,
          raw,
          query: raw.slice(1),
          scope: "inline",
        };
      }
    }
  }

  // Case 2: Inline single-token `/` trigger anywhere in the text.
  let tokenStart = cursor;
  while (tokenStart > 0 && !/\s/.test(value[tokenStart - 1] ?? "")) {
    tokenStart--;
  }
  if (tokenStart === cursor) return null;
  const raw = value.slice(tokenStart, cursor);
  if (!raw.startsWith("/")) return null;
  if (raw.indexOf("/", 1) !== -1) return null;

  return {
    start: tokenStart,
    end: cursor,
    raw,
    query: raw.slice(1),
    scope: "inline",
  };
}

/**
 * Removes `[trigger.start, trigger.end)` from `value` while collapsing any
 * duplicate adjacent horizontal spaces (`[ \t]`) without ever eating newlines.
 */
export function spliceSlashTrigger(
  value: string,
  trigger: Pick<SlashTrigger, "start" | "end">,
): { value: string; cursor: number } {
  const prefix = value.slice(0, trigger.start);
  const suffix = value.slice(trigger.end);

  if (prefix === "") {
    const trimmedSuffix = suffix.replace(/^[ \t]+/, "");
    return { value: trimmedSuffix, cursor: 0 };
  }
  if (suffix === "") {
    return { value: prefix, cursor: prefix.length };
  }

  const prefixEndsHorizontal = /[ \t]$/.test(prefix);
  const prefixEndsNewline = /\n$/.test(prefix);
  const suffixStartsHorizontal = /^[ \t]/.test(suffix);

  if ((prefixEndsHorizontal || prefixEndsNewline) && suffixStartsHorizontal) {
    const cleanSuffix = suffix.replace(/^[ \t]+/, "");
    return { value: prefix + cleanSuffix, cursor: prefix.length };
  }
  return { value: prefix + suffix, cursor: prefix.length };
}

function findWordBoundarySubstring(haystackLower: string, needleLower: string): number {
  if (!needleLower) return -1;
  let from = 0;
  while (from <= haystackLower.length - needleLower.length) {
    const idx = haystackLower.indexOf(needleLower, from);
    if (idx < 0) return -1;
    if (idx === 0 || /[\s(/\-_:.,;'"[\]{}]/.test(haystackLower[idx - 1] ?? "")) {
      return idx;
    }
    from = idx + 1;
  }
  return -1;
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
  scope: SlashTriggerScope,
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
  const nameIdx =
    scope === "inline"
      ? findWordBoundarySubstring(labelLower, query)
      : labelLower.indexOf(query);
  if (nameIdx >= 0) {
    return {
      matched: true,
      tier: 2,
      subScore: nameIdx * 10 + (kind === "command" ? 0 : 25),
      nameMatch: { start: nameIdx, end: nameIdx + query.length },
    };
  }

  const descIdx =
    scope === "inline"
      ? query.length >= 3
        ? findWordBoundarySubstring(descLower, query)
        : -1
      : descLower.indexOf(query);
  if (descIdx >= 0) {
    return {
      matched: true,
      tier: 3,
      subScore: descIdx + (kind === "command" ? 0 : 100),
      nameMatch: null,
    };
  }
  if (scope === "leading" && query.length >= 2) {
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
 * Ranks built-in slash commands (plus `/run` on leading scope) and enabled
 * installed skills for the unified `/` autocomplete popup.
 */
export function rankSlashPopupItems(
  rawQuery: string,
  operations: readonly OperationDescriptor[],
  skills: readonly SkillInfoItem[],
  skillsEnabled: boolean,
  activeChips: readonly ComposerSlashChip[],
  limit = 14,
  scope: SlashTriggerScope = "leading",
): SlashPopupItem[] {
  const query = rawQuery.replace(/^\/+/, "").trim().toLowerCase();
  const activeSkillNames = new Set(
    activeChips.filter((c) => c.kind === "skill").map((c) => c.op.toLowerCase()),
  );
  const activeCommandOps = new Set(
    activeChips
      .filter((c) => c.kind === "command")
      .map((c) => normalizeOpPath(c.op).toLowerCase()),
  );
  const scored: ScoredItem[] = [];
  const seenOps = new Set<string>();

  const allOps: OperationDescriptor[] = [...operations];
  if (
    scope === "leading" &&
    !allOps.some((o) => normalizeOpPath(o.op).toLowerCase() === "run")
  ) {
    allOps.push(RUN_SYNTHETIC_OP);
  }

  for (const op of allOps) {
    const norm = normalizeOpPath(op.op);
    const normLower = norm.toLowerCase();
    if (!norm || seenOps.has(normLower)) continue;
    seenOps.add(normLower);

    if (activeCommandOps.has(normLower)) continue;
    if (scope === "inline" && !INLINE_COMPOSABLE_OPS.has(normLower)) {
      continue;
    }

    // Hide TUI-only screen/mouse entries from default unfiltered `/` menu,
    // while still keeping them discoverable if explicitly typed in leading scope.
    if (
      !query &&
      (normLower === "screen" ||
        normLower.startsWith("screen ") ||
        normLower === "mouse" ||
        normLower.startsWith("mouse "))
    ) {
      continue;
    }

    const desc = (op.description ?? "").trim();
    const res = scoreCandidate(norm, desc, query, "command", normLower, scope);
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
      const desc = (sk.description ?? "").trim();
      const res = scoreCandidate(name, desc, query, "skill", name.toLowerCase(), scope);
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
 * Peels consecutive leading `/token` items at offset 0 when the user pastes or
 * types a chain like `/plan /golang /bug-review audit auth` (or `/plan audit`
 * or `/bug-review audit`) and presses Enter directly without clicking the popup.
 * Returns null for ordinary single slash commands (`/goal status`, `/chat rename`,
 * `/plan` bare, `/run ls`, `/btw ...`) so existing dispatch stays untouched.
 */
export function extractLeadingSlashChain(
  rawText: string,
  operations: readonly OperationDescriptor[],
  skills: readonly SkillInfoItem[],
  skillsEnabled: boolean,
): { chips: ComposerSlashChip[]; restText: string } | null {
  const knownOps = new Set<string>(Object.keys(MODE_SHORTCUTS));
  for (const op of operations) {
    const norm = normalizeOpPath(op.op).toLowerCase();
    if (INLINE_COMPOSABLE_OPS.has(norm)) {
      knownOps.add(norm);
    }
  }

  const skillByLower = new Map<string, string>();
  if (skillsEnabled) {
    for (const sk of skills) {
      const name = (sk.name ?? "").trim();
      if (name && !sk.disabled) {
        skillByLower.set(name.toLowerCase(), name);
      }
    }
  }

  let pos = 0;
  let chips: ComposerSlashChip[] = [];
  let consumedCount = 0;

  while (pos < rawText.length) {
    while (pos < rawText.length && (rawText[pos] === " " || rawText[pos] === "\t")) {
      pos++;
    }
    if (pos >= rawText.length || rawText[pos] !== "/") break;

    let end = pos;
    while (end < rawText.length && !/\s/.test(rawText[end] ?? "")) {
      end++;
    }
    const tok = rawText.slice(pos, end);
    if (tok.length <= 1 || tok.indexOf("/", 1) !== -1) break;

    const nameLower = tok.slice(1).toLowerCase();
    let matchedChip: ComposerSlashChip | null = null;
    if (knownOps.has(nameLower)) {
      const modeTarget = MODE_SHORTCUTS[nameLower];
      matchedChip = {
        id: `cmd:${nameLower}`,
        kind: "command",
        op: nameLower,
        label: nameLower,
        icon: iconKindForCommand(nameLower),
        ...(modeTarget !== undefined ? { modeTarget } : {}),
      };
    } else {
      const canonicalSkill = skillByLower.get(nameLower);
      if (canonicalSkill !== undefined) {
        matchedChip = {
          id: `skill:${nameLower}`,
          kind: "skill",
          op: canonicalSkill,
          label: canonicalSkill,
          icon: "skill",
        };
      }
    }

    if (!matchedChip) break;
    chips = addComposerChip(chips, matchedChip);
    consumedCount++;
    pos = end;
  }

  if (consumedCount === 0 || chips.length === 0) return null;

  const restText = rawText.slice(pos).replace(/^[ \t]+/, "");
  if (consumedCount >= 2) {
    return { chips, restText };
  }

  const only = chips[0];
  if (!only) return null;
  if (only.kind === "skill") {
    return { chips, restText };
  }
  if (only.modeTarget !== undefined && restText.trim() !== "") {
    return { chips, restText };
  }
  return null;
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

/** Validates an untrusted JSON object as a `ComposerSlashChip`, or returns null. */
export function parseDraftChip(raw: unknown): ComposerSlashChip | null {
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

function buildGoalArgs(skillChips: readonly ComposerSlashChip[], trimmed: string): string {
  const tokens = trimmed ? trimmed.split(/\s+/) : [];
  const flags: string[] = [];
  let idx = 0;
  while (idx < tokens.length) {
    const tok = tokens[idx];
    if (tok === undefined || !GOAL_LEADING_FLAGS.has(tok.toLowerCase())) break;
    flags.push(tok);
    idx++;
  }
  const rest = tokens.slice(idx).join(" ");
  const skillPrefix = skillChips.map((s) => `@skill:${escapeAtMentionToken(s.op)}`).join(" ");
  return [...flags, skillPrefix, rest].filter((p) => p !== "").join(" ");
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
  const { mode, workflow, skills } = splitChipSlots(chips);

  const skillPrefix = skills.map((s) => `@skill:${escapeAtMentionToken(s.op)}`).join(" ");
  const body = [skillPrefix, trimmed].filter((p) => p !== "").join(" ");

  if (!mode && !workflow && skills.length === 0) {
    if (!trimmed && !hasAttachments) return { kind: "empty" };
    return { kind: "prompt", text: trimmed };
  }

  if (workflow?.isBang) {
    if (!trimmed) {
      return { kind: "error", message: "Usage: /run <command>" };
    }
    return { kind: "bang", text: `/run ${trimmed}` };
  }

  if (workflow) {
    const args = isGoalWorkflowOp(workflow.op) ? buildGoalArgs(skills, trimmed) : body;
    if (mode?.modeTarget) {
      return {
        kind: "mode_and_slash_op",
        modeTarget: mode.modeTarget,
        op: workflow.op,
        args,
      };
    }
    return { kind: "slash_op", op: workflow.op, args };
  }

  if (mode?.modeTarget) {
    if (!body && !hasAttachments) {
      return { kind: "mode_only", modeTarget: mode.modeTarget };
    }
    return { kind: "mode_and_prompt", modeTarget: mode.modeTarget, text: body };
  }

  // Only skill chips (no command chip).
  return { kind: "prompt", text: body };
}

/**
 * Returns true when two session skill catalogs are functionally identical,
 * avoiding redundant slash popup re-ranking and DOM churn on no-op refreshes.
 */
export function slashSkillCatalogEqual(
  prevEnabled: boolean,
  prevSkills: readonly SkillInfoItem[],
  nextEnabled: boolean,
  nextSkills: readonly SkillInfoItem[],
): boolean {
  if (prevEnabled !== nextEnabled || prevSkills.length !== nextSkills.length) {
    return false;
  }
  for (let i = 0; i < prevSkills.length; i++) {
    const a = prevSkills[i];
    const b = nextSkills[i];
    if (!a || !b) return false;
    if (
      a.name !== b.name ||
      a.description !== b.description ||
      Boolean(a.disabled) !== Boolean(b.disabled)
    ) {
      return false;
    }
  }
  return true;
}

/**
 * Preserves the user's highlighted slash popup row across background catalog
 * refreshes by matching the previously selected item id first, then clamping
 * the previous index into the visible window instead of snapping back to 0.
 */
export function reconcileSlashPopupSelection(
  prevSelectedId: string | null,
  prevIndex: number,
  nextItems: readonly SlashPopupItem[],
  maxVisible = 14,
): number {
  const visibleCount = Math.min(maxVisible, nextItems.length);
  if (visibleCount <= 0) return 0;
  if (prevSelectedId !== null) {
    for (let i = 0; i < visibleCount; i++) {
      if (nextItems[i]?.id === prevSelectedId) {
        return i;
      }
    }
  }
  if (prevIndex < 0) return 0;
  return Math.min(prevIndex, visibleCount - 1);
}
