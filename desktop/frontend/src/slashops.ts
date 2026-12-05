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
