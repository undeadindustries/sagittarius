export const WATCH_DEBOUNCE_MS = 200;
export const WATCH_FALLBACK_LOCAL_POLL_MS = 4000;
export const WATCH_FALLBACK_REMOTE_POLL_MS = 10000;
export const WATCH_SAFETY_POLL_MS = 60000;
export const MAX_WATCH_DIRS = 128;
export const MAX_WATCH_FILES = 64;

export interface FSWatchTargetsInput {
  dirs: readonly string[];
  files: readonly string[];
  watchGit: boolean;
}

export interface NormalizedFSWatchTargets {
  dirs: string[];
  files: string[];
  watchGit: boolean;
  capped: boolean;
  signature: string;
}

function cleanRelDir(raw: string): string {
  const trimmed = raw.trim().replaceAll("\\", "/").replace(/^\/+|\/+$/g, "");
  return trimmed === "." ? "" : trimmed;
}

function cleanRelFile(raw: string): string {
  const trimmed = raw.trim().replaceAll("\\", "/").replace(/^\/+|\/+$/g, "");
  return trimmed === "." ? "" : trimmed;
}

/**
 * Normalizes, deduplicates, sorts, and caps watched directories and open file
 * paths into a deterministic payload and comparison signature so unchanged UI
 * renders never send redundant `fs/watch` RPCs.
 */
export function normalizeWatchTargets(input: FSWatchTargetsInput): NormalizedFSWatchTargets {
  const dirSet = new Set<string>();
  for (const d of input.dirs) {
    dirSet.add(cleanRelDir(d));
  }
  const dirs = Array.from(dirSet).sort().slice(0, MAX_WATCH_DIRS);

  const fileSet = new Set<string>();
  for (const f of input.files) {
    const clean = cleanRelFile(f);
    if (clean) {
      fileSet.add(clean);
    }
  }
  const files = Array.from(fileSet).sort().slice(0, MAX_WATCH_FILES);

  const watchGit = Boolean(input.watchGit);
  const capped = dirSet.size > MAX_WATCH_DIRS || fileSet.size > MAX_WATCH_FILES;
  const signature = JSON.stringify([dirs, files, watchGit, capped]);
  return { dirs, files, watchGit, capped, signature };
}

/**
 * Chooses the `fs/statBatch` fallback polling cadence: relaxes to a 60s safety
 * net while an OS-backed watch is healthy and non-partial, and immediately
 * reverts to 4s local / 10s remote polling whenever watching is inactive,
 * unsupported, or partial (cap/FD-degraded).
 */
export function pollIntervalForWatchState(params: {
  isRemote: boolean;
  watchActive: boolean;
  watchPartial: boolean;
}): number {
  if (params.watchActive && !params.watchPartial) {
    return WATCH_SAFETY_POLL_MS;
  }
  return params.isRemote ? WATCH_FALLBACK_REMOTE_POLL_MS : WATCH_FALLBACK_LOCAL_POLL_MS;
}

export interface ExternalChangePlan {
  refreshAllExpanded: boolean;
  refreshDirsForPaths: string[];
  notifyEditors: string[];
  notifyAllEditors: boolean;
  refreshGit: boolean;
  refreshBranch: boolean;
  refreshWorktreeChanges: boolean;
  refreshGutter: boolean;
}

/**
 * Classifies one workspace-scoped `files_changed` daemon notification into
 * targeted tree, editor, git, and changes refresh actions.
 */
export function classifyExternalChange(params: {
  paths?: readonly string[] | undefined;
  gitChanged?: boolean | undefined;
  overflow?: boolean | undefined;
}): ExternalChangePlan {
  const seen = new Set<string>();
  for (const raw of params.paths ?? []) {
    const clean = cleanRelFile(raw);
    if (clean) {
      seen.add(clean);
    }
  }
  const cleanPaths = Array.from(seen);
  const gitChanged = Boolean(params.gitChanged);
  const overflow = Boolean(params.overflow);

  if (overflow || (cleanPaths.length === 0 && !gitChanged)) {
    return {
      refreshAllExpanded: true,
      refreshDirsForPaths: [],
      notifyEditors: [],
      notifyAllEditors: true,
      refreshGit: true,
      refreshBranch: gitChanged || overflow,
      refreshWorktreeChanges: true,
      refreshGutter: true,
    };
  }

  return {
    refreshAllExpanded: false,
    refreshDirsForPaths: cleanPaths,
    notifyEditors: cleanPaths,
    notifyAllEditors: false,
    refreshGit: gitChanged || cleanPaths.length > 0,
    refreshBranch: gitChanged,
    refreshWorktreeChanges: gitChanged || cleanPaths.length > 0,
    refreshGutter: cleanPaths.length > 0 || gitChanged,
  };
}
