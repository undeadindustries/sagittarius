import { CompareFSEntriesClient } from "./file_naming_sort.ts";
import type { FSEntry, FSGitStatusEntry } from "./types.ts";

export const TREE_ROW_HEIGHT_PX = 22;
export const TREE_OVERSCAN_ROWS = 10;

export type GitBadge = "C" | "D" | "M" | "A" | "R" | "U";

const GIT_PRIORITY: Record<GitBadge, number> = {
  U: 1,
  R: 2,
  A: 3,
  M: 4,
  D: 5,
  C: 6,
};

export interface TreeDirSlot {
  entries: FSEntry[];
  total: number;
  truncated: boolean;
  loading: boolean;
  error?: string | undefined;
}

export interface VisibleTreeRow {
  /** Unique row key (`row:<path>` or `status:<parent>:<kind>`). */
  key: string;
  rowKind: "entry" | "loading" | "error" | "truncated";
  path: string;
  parentPath: string;
  name: string;
  entryKind: "file" | "dir" | "symlink";
  symlinkTarget?: "file" | "dir" | "outside" | "broken" | undefined;
  isExpandable: boolean;
  outsideWorkspace: boolean;
  depth: number;
  expanded: boolean;
  gitBadge: GitBadge | null;
  ignored: boolean;
  message?: string | undefined;
  /** Non-empty when single-child directory chains (`a/b/c`) are compacted onto one row. */
  compactChain?: string[] | undefined;
  /** 1-based WAI-ARIA position within sibling set. */
  posInSet: number;
  /** Sibling count for virtualized WAI-ARIA trees. */
  setSize: number;
}

export interface VirtualSlice {
  startIndex: number;
  endIndex: number;
  topSpacerPx: number;
  bottomSpacerPx: number;
}

/** Classifies a 2-char git porcelain v2 XY code into a semantic tree badge. */
export function classifyGitXY(xy: string | undefined): GitBadge | null {
  if (!xy || xy.length < 2) return null;
  if (xy === "??") return "U";
  const x = xy[0] ?? ".";
  const y = xy[1] ?? ".";
  if (x === "U" || y === "U" || (x === "A" && y === "A") || (x === "D" && y === "D")) {
    return "C";
  }
  if (x === "D" || y === "D") return "D";
  if (x === "M" || y === "M" || x === "T" || y === "T") return "M";
  if (x === "A") return "A";
  if (x === "R" || x === "C") return "R";
  return null;
}

function strongerBadge(a: GitBadge | null, b: GitBadge | null): GitBadge | null {
  if (!a) return b;
  if (!b) return a;
  return GIT_PRIORITY[b] > GIT_PRIORITY[a] ? b : a;
}

/** Simple glob matcher for `files.exclude` patterns (`.git`, `*.pyc`, `dist/**`). */
export function matchesExcludePattern(relPath: string, name: string, pattern: string): boolean {
  const p = pattern.trim();
  if (!p) return false;
  const cleanP = p.replace(/^\/+|\/+$/g, "");
  if (!cleanP.includes("/") && !cleanP.includes("*")) {
    return name === cleanP;
  }
  if (!cleanP.includes("/") && cleanP.startsWith("*.")) {
    const suffix = cleanP.slice(1);
    return name.endsWith(suffix) && name.length > suffix.length;
  }
  if (cleanP.endsWith("/**")) {
    const prefix = cleanP.slice(0, -3);
    return relPath === prefix || relPath.startsWith(`${prefix}/`);
  }
  return relPath === cleanP;
}

export function isExcludedByPatterns(
  relPath: string,
  name: string,
  patterns: readonly string[],
): boolean {
  for (const p of patterns) {
    if (matchesExcludePattern(relPath, name, p)) return true;
  }
  return false;
}

/** Computes O(1) virtualized row bounds and pixel spacers for fixed-height rows. */
export function computeVirtualSlice(
  totalRows: number,
  scrollTopPx: number,
  viewportHeightPx: number,
  rowHeightPx = TREE_ROW_HEIGHT_PX,
  overscan = TREE_OVERSCAN_ROWS,
): VirtualSlice {
  if (totalRows <= 0) {
    return { startIndex: 0, endIndex: 0, topSpacerPx: 0, bottomSpacerPx: 0 };
  }
  const safeScroll = Math.max(0, Number.isFinite(scrollTopPx) ? scrollTopPx : 0);
  const safeView = Math.max(rowHeightPx, Number.isFinite(viewportHeightPx) && viewportHeightPx > 0 ? viewportHeightPx : 600);
  const firstVisible = Math.floor(safeScroll / rowHeightPx);
  const visibleCount = Math.ceil(safeView / rowHeightPx);

  const startIndex = Math.max(0, Math.min(totalRows - 1, firstVisible - overscan));
  const endIndex = Math.max(startIndex, Math.min(totalRows, firstVisible + visibleCount + overscan));

  const topSpacerPx = startIndex * rowHeightPx;
  const bottomSpacerPx = Math.max(0, (totalRows - endIndex) * rowHeightPx);
  return { startIndex, endIndex, topSpacerPx, bottomSpacerPx };
}

/**
 * Collapses redundant child paths when an ancestor folder is also selected so
 * batch delete/move/copy operations never act twice on a folder and its children.
 */
export function normalizeSelectionRoots(paths: Iterable<string>): string[] {
  const unique = Array.from(new Set(Array.from(paths).filter((p) => p.length > 0))).sort();
  const roots: string[] = [];
  for (const p of unique) {
    const covered = roots.some((r) => p === r || p.startsWith(`${r}/`));
    if (!covered) {
      roots.push(p);
    }
  }
  return roots;
}

/**
 * Pure hierarchical state + flattened visible-row projection for the file tree.
 */
export class TreeModel {
  private readonly dirs = new Map<string, TreeDirSlot>();
  private readonly expanded = new Set<string>();
  private excludePatterns: string[] = [".git", ".DS_Store", "Thumbs.db"];
  private compactFolders = true;
  private readonly uncompactPaths = new Set<string>();

  private readonly fileGitBadge = new Map<string, GitBadge>();
  private readonly dirGitBadge = new Map<string, GitBadge>();
  private readonly ignoredPaths = new Set<string>();

  private selected = new Set<string>();
  private anchorPath: string | null = null;
  private focusedPath: string | null = null;

  private cachedRows: VisibleTreeRow[] | null = null;

  public reset(): void {
    this.dirs.clear();
    this.fileGitBadge.clear();
    this.dirGitBadge.clear();
    this.ignoredPaths.clear();
    this.selected.clear();
    this.anchorPath = null;
    this.focusedPath = null;
    this.cachedRows = null;
  }

  public setExcludePatterns(patterns: readonly string[]): void {
    this.excludePatterns = [...patterns];
    this.cachedRows = null;
  }

  public setCompactFolders(enabled: boolean): void {
    this.compactFolders = enabled;
    this.cachedRows = null;
  }

  public setUncompactTemporarily(dirRel: string, uncompact: boolean): void {
    const clean = dirRel.replace(/^\/+|\/+$/g, "");
    if (!clean) return;
    if (uncompact) {
      let cur = clean;
      while (cur) {
        this.uncompactPaths.add(cur);
        const slash = cur.lastIndexOf("/");
        cur = slash > 0 ? cur.slice(0, slash) : "";
      }
    } else {
      this.uncompactPaths.clear();
    }
    this.cachedRows = null;
  }

  /**
   * Returns the single visible child directory of `dirRel` when `dirRel` is
   * loaded, non-truncated, and contains solely that one subdirectory.
   */
  public getSingleChildSubdir(dirRel: string): string | null {
    const slot = this.dirs.get(dirRel);
    if (!slot || slot.loading || slot.error || slot.truncated) return null;
    const visible = slot.entries.filter(
      (e) => !isExcludedByPatterns(e.path, e.name, this.excludePatterns),
    );
    if (visible.length !== 1) return null;
    const only = visible[0];
    if (!only || only.kind !== "dir") return null;
    return only.path;
  }

  public getExpandedPaths(): string[] {
    return Array.from(this.expanded).sort();
  }

  public setExpandedPaths(paths: readonly string[]): void {
    this.expanded.clear();
    for (const p of paths) {
      if (p) this.expanded.add(p);
    }
    this.cachedRows = null;
  }

  public isExpanded(dirRel: string): boolean {
    return this.expanded.has(dirRel);
  }

  public setExpanded(dirRel: string, open: boolean): void {
    if (open) {
      this.expanded.add(dirRel);
    } else {
      this.expanded.delete(dirRel);
    }
    this.cachedRows = null;
  }

  public collapseAll(): void {
    this.expanded.clear();
    this.cachedRows = null;
  }

  public hasLoadedDir(dirRel: string): boolean {
    const slot = this.dirs.get(dirRel);
    return Boolean(slot && !slot.loading && !slot.error);
  }

  public getSiblingNames(dirRel: string): Set<string> {
    const slot = this.dirs.get(dirRel);
    if (!slot) return new Set();
    return new Set(slot.entries.map((e) => e.name));
  }

  public getEntryKind(relPath: string): "file" | "dir" | "symlink" | null {
    const idx = relPath.lastIndexOf("/");
    const parent = idx > 0 ? relPath.slice(0, idx) : "";
    const slot = this.dirs.get(parent);
    if (!slot) return null;
    const found = slot.entries.find((e) => e.path === relPath);
    return found?.kind ?? null;
  }

  public markDirLoading(dirRel: string): void {
    const prev = this.dirs.get(dirRel);
    this.dirs.set(dirRel, {
      entries: prev?.entries ?? [],
      total: prev?.total ?? 0,
      truncated: prev?.truncated ?? false,
      loading: true,
    });
    this.cachedRows = null;
  }

  public setDirEntries(
    dirRel: string,
    entries: readonly FSEntry[],
    total: number,
    truncated: boolean,
  ): void {
    const sorted = [...entries].sort(CompareFSEntriesClient);
    this.dirs.set(dirRel, {
      entries: sorted,
      total,
      truncated,
      loading: false,
    });
    this.cachedRows = null;
  }

  public setDirError(dirRel: string, message: string): void {
    this.dirs.set(dirRel, {
      entries: [],
      total: 0,
      truncated: false,
      loading: false,
      error: message,
    });
    this.cachedRows = null;
  }

  /** Applies `fs/gitStatus` entries and propagates folder badges and ignored ancestors. */
  public setGitStatus(entries: readonly FSGitStatusEntry[]): void {
    this.fileGitBadge.clear();
    this.dirGitBadge.clear();
    this.ignoredPaths.clear();

    for (const item of entries) {
      const p = item.path.replace(/^\/+|\/+$/g, "");
      if (!p) continue;
      if (item.ignored) {
        this.ignoredPaths.add(p);
        continue;
      }
      const badge = classifyGitXY(item.xy);
      if (!badge) continue;
      this.fileGitBadge.set(p, strongerBadge(this.fileGitBadge.get(p) ?? null, badge) ?? badge);

      // Propagate strongest badge up every ancestor folder.
      let slash = p.lastIndexOf("/");
      while (slash > 0) {
        const parent = p.slice(0, slash);
        const cur = this.dirGitBadge.get(parent) ?? null;
        const next = strongerBadge(cur, badge);
        if (next) this.dirGitBadge.set(parent, next);
        slash = parent.lastIndexOf("/");
      }
    }
    this.cachedRows = null;
  }

  public isPathIgnored(relPath: string): boolean {
    if (this.ignoredPaths.has(relPath)) return true;
    let slash = relPath.lastIndexOf("/");
    while (slash > 0) {
      const anc = relPath.slice(0, slash);
      if (this.ignoredPaths.has(anc)) return true;
      slash = anc.lastIndexOf("/");
    }
    return false;
  }

  /** Flattens expanded directories into the ordered list of visible rows. */
  public visibleRows(): readonly VisibleTreeRow[] {
    if (this.cachedRows) return this.cachedRows;
    const rows: VisibleTreeRow[] = [];
    this.appendDirRows("", 1, rows);
    this.cachedRows = rows;
    return rows;
  }

  private appendDirRows(dirRel: string, depth: number, out: VisibleTreeRow[]): void {
    const slot = this.dirs.get(dirRel);
    if (!slot) return;

    if (slot.error) {
      out.push({
        key: `status:${dirRel}:error`,
        rowKind: "error",
        path: dirRel,
        parentPath: dirRel,
        name: slot.error,
        entryKind: "file",
        isExpandable: false,
        outsideWorkspace: false,
        depth,
        expanded: false,
        gitBadge: null,
        ignored: false,
        message: slot.error,
        posInSet: 1,
        setSize: 1,
      });
      return;
    }

    const filtered = slot.entries.filter(
      (e) => !isExcludedByPatterns(e.path, e.name, this.excludePatterns),
    );

    if (slot.loading && filtered.length === 0) {
      out.push({
        key: `status:${dirRel}:loading`,
        rowKind: "loading",
        path: dirRel,
        parentPath: dirRel,
        name: "Loading…",
        entryKind: "file",
        isExpandable: false,
        outsideWorkspace: false,
        depth,
        expanded: false,
        gitBadge: null,
        ignored: false,
        posInSet: 1,
        setSize: 1,
      });
      return;
    }

    const setSize = filtered.length;
    filtered.forEach((entry, idx) => {
      const outside = entry.kind === "symlink" && entry.target === "outside";
      const effectiveDir =
        entry.kind === "dir" || (entry.kind === "symlink" && entry.target === "dir");
      const isExpandable = effectiveDir && !outside;
      let curEntry = entry;
      let curOpen = isExpandable && this.expanded.has(entry.path);
      let displayName = entry.name;
      const chain: string[] = [entry.path];

      while (
        this.compactFolders &&
        curEntry.kind === "dir" &&
        curOpen &&
        !this.uncompactPaths.has(curEntry.path)
      ) {
        const childSlot = this.dirs.get(curEntry.path);
        if (!childSlot || childSlot.loading || childSlot.error || childSlot.truncated) {
          break;
        }
        const childVisible = childSlot.entries.filter(
          (ce) => !isExcludedByPatterns(ce.path, ce.name, this.excludePatterns),
        );
        if (childVisible.length !== 1) break;
        const onlyChild = childVisible[0];
        if (!onlyChild || onlyChild.kind !== "dir" || this.uncompactPaths.has(onlyChild.path)) {
          break;
        }
        displayName = `${displayName}/${onlyChild.name}`;
        chain.push(onlyChild.path);
        curEntry = onlyChild;
        curOpen = this.expanded.has(onlyChild.path);
      }

      const leafPath = curEntry.path;
      const badge = effectiveDir
        ? this.dirGitBadge.get(leafPath) ?? this.fileGitBadge.get(leafPath) ?? null
        : this.fileGitBadge.get(leafPath) ?? null;

      out.push({
        key: `row:${leafPath}`,
        rowKind: "entry",
        path: leafPath,
        parentPath: dirRel,
        name: displayName,
        entryKind: curEntry.kind,
        symlinkTarget: curEntry.target,
        isExpandable,
        outsideWorkspace: outside,
        depth,
        expanded: curOpen,
        gitBadge: badge,
        ignored: this.isPathIgnored(leafPath),
        ...(chain.length > 1 ? { compactChain: chain } : {}),
        posInSet: idx + 1,
        setSize,
      });

      if (curOpen) {
        this.appendDirRows(leafPath, depth + 1, out);
      }
    });

    if (slot.truncated) {
      out.push({
        key: `status:${dirRel}:truncated`,
        rowKind: "truncated",
        path: dirRel,
        parentPath: dirRel,
        name: `Showing ${filtered.length.toLocaleString()} of ${slot.total.toLocaleString()} — use Quick Open to find more`,
        entryKind: "file",
        isExpandable: false,
        outsideWorkspace: false,
        depth,
        expanded: false,
        gitBadge: null,
        ignored: true,
        posInSet: setSize + 1,
        setSize: setSize + 1,
      });
    }
  }

  // ── Selection & Focus ───────────────────────────────────────────────────────

  public getFocusedPath(): string | null {
    return this.focusedPath;
  }

  public setFocusedPath(path: string | null): void {
    this.focusedPath = path;
  }

  public isSelected(path: string): boolean {
    return this.selected.has(path);
  }

  public getSelectedPaths(): string[] {
    return Array.from(this.selected);
  }

  public getNormalizedSelectedRoots(): string[] {
    return normalizeSelectionRoots(this.selected);
  }

  public selectSingle(path: string): void {
    this.selected.clear();
    this.selected.add(path);
    this.anchorPath = path;
    this.focusedPath = path;
  }

  public toggleSelect(path: string): void {
    if (this.selected.has(path)) {
      this.selected.delete(path);
    } else {
      this.selected.add(path);
    }
    this.anchorPath = path;
    this.focusedPath = path;
  }

  public selectRangeTo(targetPath: string): void {
    const rows = this.visibleRows().filter((r) => r.rowKind === "entry");
    const targetIdx = rows.findIndex((r) => r.path === targetPath);
    if (targetIdx < 0) return;
    const anchor = this.anchorPath ?? targetPath;
    const anchorIdx = rows.findIndex((r) => r.path === anchor);
    if (anchorIdx < 0) {
      this.selectSingle(targetPath);
      return;
    }
    const lo = Math.min(anchorIdx, targetIdx);
    const hi = Math.max(anchorIdx, targetIdx);
    this.selected.clear();
    for (let i = lo; i <= hi; i++) {
      const r = rows[i];
      if (r) this.selected.add(r.path);
    }
    this.focusedPath = targetPath;
  }

  /** Type-ahead prefix/substring matcher starting after `startIdx` and wrapping around. */
  public findTypeaheadMatch(query: string, startIdx: number): VisibleTreeRow | null {
    const needle = query.trim().toLowerCase();
    if (!needle) return null;
    const rows = this.visibleRows();
    if (rows.length === 0) return null;

    // Prefer prefix match first, then substring match.
    for (const prefixOnly of [true, false]) {
      for (let step = 0; step < rows.length; step++) {
        const idx = (Math.max(0, startIdx) + step) % rows.length;
        const r = rows[idx];
        if (!r || r.rowKind !== "entry") continue;
        const lower = r.name.toLowerCase();
        if (prefixOnly ? lower.startsWith(needle) : lower.includes(needle)) {
          return r;
        }
      }
    }
    return null;
  }
}
