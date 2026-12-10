import type { OperationDescriptor } from "./types.ts";

/**
 * Dialogs the desktop shell can open in response to a daemon `openDialog`
 * request, plus `screen` for TUI-only requests that only get a toast.
 */
export type ServerDialogTarget =
  | "providers"
  | "models"
  | "model-picker"
  | "modes"
  | "subagents"
  | "mcp"
  | "tools"
  | "settings"
  | "prompts"
  | "sessions"
  | "bgproc"
  | "onboarding"
  | "screen";

/**
 * Maps daemon dialog names to desktop dialogs. The daemon emits the
 * hyphenated `slash.DialogKind` / `ui.DialogKind` values (`model-pick`,
 * `system-prompt`, `session-pick`); underscore spellings stay accepted so an
 * older daemon or a hand-typed name still lands on the right dialog.
 */
const SERVER_DIALOGS: Readonly<Record<string, ServerDialogTarget>> = {
  providers: "providers",
  models: "models",
  "model-pick": "model-picker",
  model_pick: "model-picker",
  model: "model-picker",
  modes: "modes",
  subagents: "subagents",
  mcp: "mcp",
  tools: "tools",
  settings: "settings",
  "system-prompt": "prompts",
  system_prompt: "prompts",
  "session-pick": "sessions",
  session_pick: "sessions",
  background: "bgproc",
  onboarding: "onboarding",
  screen: "screen",
};

/**
 * Resolves a daemon dialog name to a desktop dialog, or null when the GUI has
 * no equivalent. Exists so dialog routing is testable without a DOM.
 */
export function serverDialogTarget(name: string): ServerDialogTarget | null {
  return SERVER_DIALOGS[name.trim().toLowerCase()] ?? null;
}

/** A slash line split into the canonical operation path and its arguments. */
export interface SlashMatch {
  op: string;
  args: string;
}

/**
 * Splits "/chat rename foo" into op "chat rename" and args "foo" using the
 * longest operation path from ops/list. Multi-word ops would otherwise be
 * truncated to their first word and the subcommand passed as an argument.
 * Falls back to the first token when no known op matches so the daemon can
 * report the unknown command itself.
 */
export function matchSlashOp(
  line: string,
  operations: readonly OperationDescriptor[],
): SlashMatch | null {
  const body = line.trim().replace(/^\//, "").trim();
  if (!body) return null;
  let best: OperationDescriptor | null = null;
  for (const op of operations) {
    if (body !== op.op && !body.startsWith(`${op.op} `)) continue;
    if (!best || op.op.length > best.op.length) best = op;
  }
  if (best) {
    return { op: best.op, args: body.slice(best.op.length).trim() };
  }
  const sp = body.indexOf(" ");
  if (sp < 0) return { op: body, args: "" };
  return { op: body.slice(0, sp), args: body.slice(sp + 1).trim() };
}

/**
 * Reports whether an op's argument hint has a required placeholder. Optional
 * groups are bracketed ("[<path>]"); anything left with "<" outside brackets
 * ("<tag> [force]", "[--project] <text>") needs user input, so the palette
 * pre-fills the composer instead of invoking with empty args.
 */
export function operationNeedsArgs(op: OperationDescriptor): boolean {
  const hint = op.args?.trim() ?? "";
  if (!hint) return false;
  let depth = 0;
  for (const ch of hint) {
    if (ch === "[") depth++;
    else if (ch === "]") depth = Math.max(0, depth - 1);
    else if (ch === "<" && depth === 0) return true;
  }
  return false;
}

/** Canonical op path: no leading slash, single spaces, trimmed. */
export function normalizeOpPath(op: string): string {
  return op.trim().replace(/^\//, "").trim().replace(/\s+/g, " ");
}

/** True when path is root itself or one of its subcommands ("mouse on"). */
function opIsOrUnder(path: string, root: string): boolean {
  return path === root || path.startsWith(`${root} `);
}

/**
 * Returns the toast for terminal-only commands (/screen, /mouse and their
 * subcommands), or null when the op should go to the daemon. The desktop app
 * has no alternate screen or mouse capture to toggle.
 */
export function tuiOnlyOpNotice(op: string): string | null {
  const path = normalizeOpPath(op);
  if (opIsOrUnder(path, "screen")) {
    return "Screen mode (/screen) applies to the terminal UI only.";
  }
  if (opIsOrUnder(path, "mouse")) {
    return "Mouse capture (/mouse) applies to the terminal UI only. The desktop app always supports selection and scrolling.";
  }
  return null;
}

/**
 * Reports whether an op may run while a turn is in flight. Mirrors the
 * daemon's ops/invoke gate (Command.MidTurn), which matches the TUI's
 * concurrent-safe list. Unknown ops and terminal-only ops pass so the daemon
 * or the TUI-only toast can answer them.
 */
export function opAllowedMidTurn(op: string, operations: readonly OperationDescriptor[]): boolean {
  const path = normalizeOpPath(op);
  if (tuiOnlyOpNotice(path)) return true;
  const desc = operations.find((o) => o.op === path);
  return desc ? Boolean(desc.midTurn) : true;
}

/** Ops that swap or wipe the transcript, after which the GUI reloads it. */
const TRANSCRIPT_REPLACING_OPS = ["chat resume", "chat switch", "chat load", "resume", "clear"];

/**
 * Reports whether an op replaces the session transcript. The daemon's
 * scrollback replay is text-only, so the GUI re-fetches a full snapshot to
 * get plan and tool cards back.
 */
export function opReplacesTranscript(op: string): boolean {
  const path = normalizeOpPath(op);
  return TRANSCRIPT_REPLACING_OPS.some((root) => opIsOrUnder(path, root));
}

/**
 * Decides whether pressing `Enter` in the Command Palette on a `/` query should
 * invoke the raw slash input directly rather than executing `visibleItems[activeIndex]`.
 *
 * Bypasses the highlighted row ONLY when the user has not navigated with
 * `ArrowUp`/`ArrowDown` AND either nothing matched the filter OR the query
 * supplies custom arguments not matching any visible slash op prefix (so
 * typing `/chat r` still runs the highlighted `/chat rename` row).
 */
export function shouldBypassPaletteSelection(
  raw: string,
  userNavigated: boolean,
  visibleItems: readonly { slashOp?: string }[],
  hasCustomArgs: boolean,
): boolean {
  if (!raw.startsWith("/") || userNavigated) return false;
  if (visibleItems.length === 0) return true;
  return (
    hasCustomArgs &&
    !visibleItems.some(
      (it) => Boolean(it.slashOp) && `/${it.slashOp}`.toLowerCase().startsWith(raw.toLowerCase()),
    )
  );
}
