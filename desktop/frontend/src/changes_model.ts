/**
 * Pure, DOM-free state helpers for the right-panel Changes review surface.
 * Grouping, filtering, error classification, and hunk navigation live here so
 * they can be unit-tested directly under Node without a browser DOM.
 */
import type { ChangeFile, ChangeTurn, FSGitDiffFile } from "./types.ts";

export type ChangesSource = "session" | "worktree";
export type ChangesGroupBy = "file" | "turn";
export type DiffViewMode = "unified" | "split";

export interface TurnGroup {
  turn: ChangeTurn;
  files: ChangeFile[];
}

export interface ChangesNavSelection {
  path: string | null;
  turn: number | null;
  hunkId?: string | undefined;
}

/** Filters session change files by case-insensitive path substring. */
export function filterChangeFiles(
  files: readonly ChangeFile[],
  filter: string,
): ChangeFile[] {
  const q = filter.trim().toLowerCase();
  if (!q) return [...files];
  return files.filter((f) => f.path.toLowerCase().includes(q));
}

/** Filters read-only worktree git diff files by case-insensitive path substring. */
export function filterWorktreeFiles(
  files: readonly FSGitDiffFile[],
  filter: string,
): FSGitDiffFile[] {
  const q = filter.trim().toLowerCase();
  if (!q) return [...files];
  return files.filter(
    (f) =>
      f.path.toLowerCase().includes(q) ||
      (f.oldPath ? f.oldPath.toLowerCase().includes(q) : false),
  );
}

/**
 * Groups turns newest-first, pairing each turn with its filtered file list.
 * Files already accepted in session view still appear under their historical
 * turn so turn inspection stays complete, marked with `pending: false`.
 */
export function groupFilesByTurn(
  turns: readonly ChangeTurn[],
  sessionFiles: readonly ChangeFile[],
  filter: string,
): TurnGroup[] {
  const q = filter.trim().toLowerCase();
  const byPath = new Map<string, ChangeFile>();
  for (const f of sessionFiles) {
    byPath.set(f.path, f);
  }
  const ordered = [...turns].sort((a, b) => b.turn - a.turn);
  const groups: TurnGroup[] = [];
  for (const t of ordered) {
    const matchedFiles: ChangeFile[] = [];
    for (const rel of t.files) {
      if (q && !rel.toLowerCase().includes(q)) continue;
      const existing = byPath.get(rel);
      if (existing) {
        matchedFiles.push(existing);
      } else {
        matchedFiles.push({
          path: rel,
          status: "modified",
          additions: 0,
          deletions: 0,
          turns: [t.turn],
          pending: false,
        });
      }
    }
    if (matchedFiles.length > 0) {
      groups.push({ turn: t, files: matchedFiles });
    }
  }
  return groups;
}

/**
 * Picks the file to keep selected after a list reload: preserves the current
 * selection if it still exists, otherwise falls back to the first visible file.
 */
export function reconcileSelectedPath(
  current: string | null,
  availablePaths: readonly string[],
): string | null {
  if (availablePaths.length === 0) return null;
  if (current !== null && availablePaths.includes(current)) {
    return current;
  }
  return availablePaths[0] ?? null;
}

/** Finds the session ChangeFile touched by a specific tool call ID. */
export function resolveFileForCallId(
  files: readonly ChangeFile[],
  callId: string,
): ChangeFile | null {
  if (!callId) return null;
  for (const f of files) {
    if (f.callIds?.includes(callId)) return f;
  }
  return null;
}

/** Moves the active hunk cursor by `delta` (+1 / -1), clamped cleanly. */
export function stepHunkIndex(
  current: number,
  delta: number,
  hunkCount: number,
): number {
  if (hunkCount <= 0) return -1;
  if (current < 0 || current >= hunkCount) {
    return delta >= 0 ? 0 : hunkCount - 1;
  }
  return Math.max(0, Math.min(hunkCount - 1, current + delta));
}

function errorMessage(err: unknown): string {
  if (err instanceof Error) return err.message;
  if (typeof err === "string") return err;
  return String(err);
}

/** Returns true when an RPC error reports JSON-RPC Method Not Found (-32601). */
export function isMethodNotFoundError(err: unknown): boolean {
  const msg = errorMessage(err);
  return msg.includes("-32601") || msg.toLowerCase().includes("method not found");
}

/** Returns true when an RPC error is ErrCodeFSConflict (-32016). */
export function isChangesConflictError(err: unknown): boolean {
  const msg = errorMessage(err);
  return msg.includes("-32016") || msg.toLowerCase().includes("modified since agent wrote");
}

/** Returns true when an RPC error is ErrCodeChangesStale (-32020). */
export function isChangesStaleError(err: unknown): boolean {
  const msg = errorMessage(err);
  return msg.includes("-32020") || msg.toLowerCase().includes("stale");
}

/** Returns true when an RPC error is ErrCodeTurnActive (-32021). */
export function isTurnActiveError(err: unknown): boolean {
  const msg = errorMessage(err);
  return msg.includes("-32021") || msg.toLowerCase().includes("active turn");
}

/** Formats a friendly upgrade message for older brain-remote peers lacking changes/*. */
export function formatUpgradeHostMessage(hostLabel?: string): string {
  const host = hostLabel && hostLabel.trim() ? hostLabel.trim() : "this host";
  return `Update Sagittarius on ${host} to review changes.`;
}
