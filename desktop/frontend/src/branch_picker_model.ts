// Pure Git branch filtering, deduplication, and branch-name validation helpers
// shared by the anchored branch switcher popover and Node unit tests.

import type { FSGitBranch } from "./types.ts";

const MAX_GIT_BRANCH_NAME_BYTES = 255;

export interface FilteredGitBranches {
  local: FSGitBranch[];
  remote: FSGitBranch[];
  /** Non-empty when a historical chat's recorded branch was pinned in `local`. */
  pinnedHistoricalBranch: string;
  totalLocal: number;
  totalRemote: number;
}

export interface BranchNameValidation {
  valid: boolean;
  normalized: string;
  error?: string | undefined;
}

/**
 * Splits branches into local and remote lists, removes remote-tracking refs
 * already tracked by a local branch's upstream, applies case-insensitive query
 * filtering, and optionally floats a historical chat's recorded branch directly
 * beneath the active branch for one-click checkout.
 */
export function filterGitBranches(
  branches: readonly FSGitBranch[],
  query: string,
  preferredBranch?: string | undefined,
): FilteredGitBranches {
  const allLocal: FSGitBranch[] = [];
  const rawRemote: FSGitBranch[] = [];
  const trackedUpstreams = new Set<string>();

  for (const b of branches) {
    if (b.remote) {
      rawRemote.push(b);
    } else {
      allLocal.push(b);
      if (b.upstream) {
        trackedUpstreams.add(b.upstream);
      }
    }
  }

  const allRemote = rawRemote.filter((b) => !trackedUpstreams.has(b.name));
  const needle = query.trim().toLowerCase();
  const matches = (b: FSGitBranch): boolean => {
    if (!needle) return true;
    if (b.name.toLowerCase().includes(needle)) return true;
    if (b.commitSubject && b.commitSubject.toLowerCase().includes(needle)) return true;
    return false;
  };

  const local = allLocal.filter(matches);
  const remote = allRemote.filter(matches);

  let pinnedHistoricalBranch = "";
  const pref = preferredBranch?.trim() ?? "";
  if (pref) {
    const idx = local.findIndex((b) => b.name === pref && !b.current);
    if (idx >= 0) {
      const target = local[idx];
      if (target) {
        local.splice(idx, 1);
        const insertAt = local.length > 0 && local[0]?.current ? 1 : 0;
        local.splice(insertAt, 0, target);
        pinnedHistoricalBranch = pref;
      }
    }
  }

  return {
    local,
    remote,
    pinnedHistoricalBranch,
    totalLocal: allLocal.length,
    totalRemote: allRemote.length,
  };
}

/**
 * Validates a new local Git branch name before sending fs/gitCheckout, matching
 * the Go daemon's ValidateGitBranchName rules and catching duplicate names early.
 */
export function validateBranchNameInput(
  raw: string,
  existingLocalNames: readonly string[],
): BranchNameValidation {
  const name = raw.trim();
  if (!name) {
    return { valid: false, normalized: "", error: "Enter a branch name" };
  }
  if (new TextEncoder().encode(name).length > MAX_GIT_BRANCH_NAME_BYTES) {
    return { valid: false, normalized: name, error: "Branch name is too long" };
  }
  if (name.startsWith("-")) {
    return { valid: false, normalized: name, error: "Branch name cannot start with '-'" };
  }
  if (name === "@" || name === "HEAD") {
    return { valid: false, normalized: name, error: `'${name}' is a reserved Git name` };
  }
  if (name.startsWith("/") || name.endsWith("/") || name.includes("//")) {
    return { valid: false, normalized: name, error: "Branch name cannot start/end with '/' or contain '//'" };
  }
  if (name.includes("..") || name.includes("@{")) {
    return { valid: false, normalized: name, error: "Branch name cannot contain '..' or '@{'" };
  }
  for (let i = 0; i < name.length; i++) {
    const code = name.charCodeAt(i);
    if (code <= 0x20 || code === 0x7f) {
      return { valid: false, normalized: name, error: "Branch name cannot contain spaces or control characters" };
    }
    const ch = name[i];
    if (
      ch === "~" ||
      ch === "^" ||
      ch === ":" ||
      ch === "?" ||
      ch === "*" ||
      ch === "[" ||
      ch === "\\"
    ) {
      return { valid: false, normalized: name, error: `Branch name cannot contain '${ch}'` };
    }
  }
  for (const seg of name.split("/")) {
    if (!seg || seg.startsWith(".") || seg.endsWith(".") || seg.endsWith(".lock")) {
      return { valid: false, normalized: name, error: `Invalid branch path segment '${seg}'` };
    }
  }
  for (const existing of existingLocalNames) {
    if (existing === name) {
      return { valid: false, normalized: name, error: `Branch '${name}' already exists` };
    }
  }
  return { valid: true, normalized: name };
}

/** Formats ahead/behind counts into a compact indicator such as "↑2 ↓1". */
export function formatAheadBehindBadge(ahead?: number, behind?: number): string {
  const parts: string[] = [];
  if (ahead && ahead > 0) parts.push(`↑${ahead}`);
  if (behind && behind > 0) parts.push(`↓${behind}`);
  return parts.join(" ");
}

/** Formats a Unix commit timestamp in seconds as a compact relative age label. */
export function formatRelativeCommitTime(unixSec?: number, nowMs = Date.now()): string {
  if (!unixSec || unixSec <= 0) return "";
  const deltaSec = Math.max(0, Math.floor(nowMs / 1000) - unixSec);
  if (deltaSec < 60) return "now";
  if (deltaSec < 3600) return `${Math.floor(deltaSec / 60)}m`;
  if (deltaSec < 86400) return `${Math.floor(deltaSec / 3600)}h`;
  if (deltaSec < 86400 * 30) return `${Math.floor(deltaSec / 86400)}d`;
  const d = new Date(unixSec * 1000);
  const months = [
    "Jan", "Feb", "Mar", "Apr", "May", "Jun",
    "Jul", "Aug", "Sep", "Oct", "Nov", "Dec",
  ];
  return `${months[d.getMonth()] ?? ""} ${d.getDate()}`;
}
