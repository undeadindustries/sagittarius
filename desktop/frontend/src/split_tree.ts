/**
 * Pure, DOM-free binary split-tree layout model for N-group editor grids.
 * Supports up to MAX_EDITOR_GROUPS (9) leaf panes nested up to
 * MAX_LAYOUT_TREE_DEPTH (8) levels, with deterministic in-order DFS leaf
 * ordering, min-size geometry checks, and backward-compatible migration
 * from v0 (openTabs) and v1 (2-group groups[] + splitRatio) states.
 */

import type { PanelDisplayMode, PanelTier } from "./panel_layout.ts";

export const MAX_EDITOR_GROUPS = 9;
export const MAX_LAYOUT_TREE_DEPTH = 8;
export const MIN_SPLIT_GROUP_WIDTH_PX = 260;
export const MIN_SPLIT_GROUP_HEIGHT_PX = 160;
export const SPLIT_DIVIDER_SIZE_PX = 4;
export const MIN_SPLIT_RATIO = 0.2;
export const MAX_SPLIT_RATIO = 0.8;
export const DEFAULT_SPLIT_RATIO = 0.5;

export type EditorGroupId = string;

/** "row" splits left | right (columns); "col" splits top / bottom (rows). */
export type SplitDirection = "row" | "col";

export interface EditorLayoutLeaf {
  kind: "leaf";
  groupId: EditorGroupId;
}

export interface EditorLayoutSplit {
  kind: "split";
  id: string;
  dir: SplitDirection;
  ratio: number;
  a: EditorLayoutNode;
  b: EditorLayoutNode;
}

export type EditorLayoutNode = EditorLayoutLeaf | EditorLayoutSplit;

export interface NodeMinSize {
  minWidth: number;
  minHeight: number;
}

export interface CanDisplayLayoutTreeInput {
  tier: PanelTier;
  displayMode?: PanelDisplayMode | undefined;
  contentWidthPx: number;
  contentHeightPx: number;
  tree: EditorLayoutNode;
}

export interface PersistedGroupEntryLike {
  id?: string | undefined;
  openTabs?: readonly string[] | undefined;
  activeTab?: string | undefined;
}

export interface PersistedWorkspaceLayoutLike {
  openTabs?: readonly string[] | undefined;
  activeTab?: string | undefined;
  groups?: readonly PersistedGroupEntryLike[] | undefined;
  layout?: unknown;
  splitRatio?: number | undefined;
  focusedGroup?: number | undefined;
}

export interface NormalizedGroupEntry {
  id: EditorGroupId;
  openTabs: string[];
  activeTab: string;
}

export interface NormalizedWorkspaceLayout {
  tree: EditorLayoutNode;
  groups: NormalizedGroupEntry[];
  focusedGroupId: EditorGroupId;
  focusedGroupIndex: number;
}

function assertNever(value: never): never {
  throw new Error(`Unexpected layout node variant: ${String(value)}`);
}

/** Clamps a split ratio into [MIN_SPLIT_RATIO, MAX_SPLIT_RATIO], defaulting invalid/non-positive to 0.5. */
export function clampTreeSplitRatio(ratio: number): number {
  if (!Number.isFinite(ratio) || ratio <= 0) {
    return DEFAULT_SPLIT_RATIO;
  }
  return Math.max(MIN_SPLIT_RATIO, Math.min(MAX_SPLIT_RATIO, ratio));
}

/** Formats a CSS Grid track template (`minmax(0, a) 4px minmax(0, b)`) for a split node ratio. */
export function splitTrackTemplate(ratio: number): string {
  const a = Number(clampTreeSplitRatio(ratio).toFixed(4));
  const b = Number((1 - a).toFixed(4));
  return `minmax(0, ${a}fr) ${SPLIT_DIVIDER_SIZE_PX}px minmax(0, ${b}fr)`;
}

/** Returns leaf group IDs in deterministic in-order DFS (a before b) visual reading order. */
export function listLeaves(node: EditorLayoutNode): EditorGroupId[] {
  const out: EditorGroupId[] = [];
  const visit = (cur: EditorLayoutNode): void => {
    switch (cur.kind) {
      case "leaf":
        out.push(cur.groupId);
        return;
      case "split":
        visit(cur.a);
        visit(cur.b);
        return;
      default:
        assertNever(cur);
    }
  };
  visit(node);
  return out;
}

/** Computes the height (number of levels, with a single leaf = 1) of a layout tree. */
export function layoutTreeDepth(node: EditorLayoutNode): number {
  switch (node.kind) {
    case "leaf":
      return 1;
    case "split":
      return 1 + Math.max(layoutTreeDepth(node.a), layoutTreeDepth(node.b));
    default:
      return assertNever(node);
  }
}

/** Collects all split node IDs currently present in the tree. */
export function listSplitIds(node: EditorLayoutNode): string[] {
  const out: string[] = [];
  const visit = (cur: EditorLayoutNode): void => {
    switch (cur.kind) {
      case "leaf":
        return;
      case "split":
        out.push(cur.id);
        visit(cur.a);
        visit(cur.b);
        return;
      default:
        assertNever(cur);
    }
  };
  visit(node);
  return out;
}

/** Allocates the lowest unused stable group ID ("g0", "g1", ...). */
export function allocateNextGroupId(existingIds: Iterable<string>): EditorGroupId {
  const used = new Set(existingIds);
  let idx = 0;
  while (used.has(`g${idx}`)) {
    idx++;
  }
  return `g${idx}`;
}

/** Allocates the lowest unused stable split ID ("s0", "s1", ...). */
export function allocateNextSplitId(tree: EditorLayoutNode): string {
  const used = new Set(listSplitIds(tree));
  let idx = 0;
  while (used.has(`s${idx}`)) {
    idx++;
  }
  return `s${idx}`;
}

/**
 * Splits `targetGroupId` into a new split node placing the existing leaf in `a`
 * and `newGroupId` in `b`. Returns the original tree reference unchanged if the
 * group cap (MAX_EDITOR_GROUPS) or depth cap (MAX_LAYOUT_TREE_DEPTH) would be
 * exceeded, if `newGroupId` already exists, or if `targetGroupId` is not found.
 */
export function splitLeaf(
  tree: EditorLayoutNode,
  targetGroupId: EditorGroupId,
  newGroupId: EditorGroupId,
  newSplitId: string,
  dir: SplitDirection,
  ratio: number = DEFAULT_SPLIT_RATIO,
): EditorLayoutNode {
  if (!targetGroupId || !newGroupId || !newSplitId) {
    return tree;
  }
  const leaves = listLeaves(tree);
  if (leaves.length >= MAX_EDITOR_GROUPS || leaves.includes(newGroupId)) {
    return tree;
  }
  const clampedRatio = clampTreeSplitRatio(ratio);

  const visit = (node: EditorLayoutNode, depth: number): EditorLayoutNode => {
    switch (node.kind) {
      case "leaf":
        if (node.groupId !== targetGroupId) {
          return node;
        }
        // Replacing a leaf at `depth` with a split adds 1 level below it.
        if (depth + 1 > MAX_LAYOUT_TREE_DEPTH) {
          return node;
        }
        return {
          kind: "split",
          id: newSplitId,
          dir,
          ratio: clampedRatio,
          a: node,
          b: { kind: "leaf", groupId: newGroupId },
        };
      case "split": {
        const nextA = visit(node.a, depth + 1);
        const nextB = nextA === node.a ? visit(node.b, depth + 1) : node.b;
        if (nextA === node.a && nextB === node.b) {
          return node;
        }
        return { ...node, a: nextA, b: nextB };
      }
      default:
        return assertNever(node);
    }
  };

  return visit(tree, 1);
}

/**
 * Removes `groupId` from the tree, promoting its sibling into the parent split's
 * slot. Returns `null` only when removing the sole root leaf. Returns the
 * original tree reference when `groupId` is not present.
 */
export function removeLeaf(
  tree: EditorLayoutNode,
  groupId: EditorGroupId,
): EditorLayoutNode | null {
  switch (tree.kind) {
    case "leaf":
      return tree.groupId === groupId ? null : tree;
    case "split": {
      const nextA = removeLeaf(tree.a, groupId);
      if (nextA === null) {
        return tree.b;
      }
      const nextB = removeLeaf(tree.b, groupId);
      if (nextB === null) {
        return tree.a;
      }
      if (nextA === tree.a && nextB === tree.b) {
        return tree;
      }
      return { ...tree, a: nextA, b: nextB };
    }
    default:
      return assertNever(tree);
  }
}

/** Updates a split node's ratio (clamped to [0.2, 0.8]) immutably. */
export function updateSplitRatio(
  tree: EditorLayoutNode,
  splitId: string,
  ratio: number,
): EditorLayoutNode {
  const clamped = clampTreeSplitRatio(ratio);
  const visit = (node: EditorLayoutNode): EditorLayoutNode => {
    switch (node.kind) {
      case "leaf":
        return node;
      case "split": {
        if (node.id === splitId) {
          return node.ratio === clamped ? node : { ...node, ratio: clamped };
        }
        const nextA = visit(node.a);
        const nextB = nextA === node.a ? visit(node.b) : node.b;
        if (nextA === node.a && nextB === node.b) {
          return node;
        }
        return { ...node, a: nextA, b: nextB };
      }
      default:
        return assertNever(node);
    }
  };
  return visit(tree);
}

/** Looks up the current ratio of a split node by ID, or null if not found. */
export function findSplitRatio(tree: EditorLayoutNode, splitId: string): number | null {
  switch (tree.kind) {
    case "leaf":
      return null;
    case "split":
      if (tree.id === splitId) {
        return tree.ratio;
      }
      return findSplitRatio(tree.a, splitId) ?? findSplitRatio(tree.b, splitId);
    default:
      return assertNever(tree);
  }
}

/**
 * Recursively computes the minimum pixel width and height required to display
 * every leaf pane at or above MIN_SPLIT_GROUP_WIDTH_PX × MIN_SPLIT_GROUP_HEIGHT_PX
 * plus SPLIT_DIVIDER_SIZE_PX per divider along the split axis.
 */
export function minSizeOfNode(node: EditorLayoutNode): NodeMinSize {
  switch (node.kind) {
    case "leaf":
      return {
        minWidth: MIN_SPLIT_GROUP_WIDTH_PX,
        minHeight: MIN_SPLIT_GROUP_HEIGHT_PX,
      };
    case "split": {
      const a = minSizeOfNode(node.a);
      const b = minSizeOfNode(node.b);
      if (node.dir === "row") {
        return {
          minWidth: a.minWidth + b.minWidth + SPLIT_DIVIDER_SIZE_PX,
          minHeight: Math.max(a.minHeight, b.minHeight),
        };
      }
      return {
        minWidth: Math.max(a.minWidth, b.minWidth),
        minHeight: a.minHeight + b.minHeight + SPLIT_DIVIDER_SIZE_PX,
      };
    }
    default:
      return assertNever(node);
  }
}

/**
 * Returns true when the full multi-group split tree fits within the current
 * content host dimensions and panel tier/mode. Returns false for single-leaf
 * trees, compact tier, drawer mode, or when the host is narrower/shorter than
 * `minSizeOfNode(tree)`.
 */
export function canDisplayLayoutTree(input: CanDisplayLayoutTreeInput): boolean {
  if (input.displayMode === "drawer") {
    return false;
  }
  if (input.tier !== "editor") {
    return false;
  }
  if (listLeaves(input.tree).length <= 1) {
    return false;
  }
  if (!Number.isFinite(input.contentWidthPx) || !Number.isFinite(input.contentHeightPx)) {
    return false;
  }
  const { minWidth, minHeight } = minSizeOfNode(input.tree);
  return input.contentWidthPx >= minWidth && input.contentHeightPx >= minHeight;
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

/** Validates and normalizes an untrusted persisted layout tree; returns null if malformed. */
function parsePersistedLayoutNode(raw: unknown): EditorLayoutNode | null {
  const seenLeaves = new Set<string>();
  const seenSplits = new Set<string>();

  const walk = (node: unknown, depth: number): EditorLayoutNode | null => {
    if (depth > MAX_LAYOUT_TREE_DEPTH || !isRecord(node)) {
      return null;
    }
    const kind = node["kind"];
    if (kind === "leaf") {
      const groupId = node["groupId"];
      if (
        typeof groupId !== "string" ||
        groupId.length === 0 ||
        groupId.includes(":") ||
        seenLeaves.has(groupId) ||
        seenLeaves.size >= MAX_EDITOR_GROUPS
      ) {
        return null;
      }
      seenLeaves.add(groupId);
      return { kind: "leaf", groupId };
    }
    if (kind === "split") {
      const id = node["id"];
      const dir = node["dir"];
      const ratioRaw = node["ratio"];
      if (
        typeof id !== "string" ||
        id.length === 0 ||
        seenSplits.has(id) ||
        (dir !== "row" && dir !== "col")
      ) {
        return null;
      }
      seenSplits.add(id);
      const a = walk(node["a"], depth + 1);
      const b = walk(node["b"], depth + 1);
      if (!a || !b) {
        return null;
      }
      const ratio = clampTreeSplitRatio(typeof ratioRaw === "number" ? ratioRaw : 0);
      return { kind: "split", id, dir, ratio, a, b };
    }
    return null;
  };

  return walk(raw, 1);
}

/**
 * Normalizes persisted workspace panel state across all schema generations:
 * - v2: valid `layout` binary tree + `groups[]`
 * - v1: 2-group `groups[0..1]` + `splitRatio` -> horizontal `"row"` split
 * - v0: legacy `openTabs` / `activeTab` -> single leaf `"g0"`
 */
export function normalizePersistedLayout(
  wsState: PersistedWorkspaceLayoutLike | undefined,
): NormalizedWorkspaceLayout {
  const rawGroups = Array.isArray(wsState?.groups) ? wsState.groups : [];
  const parsedTree = parsePersistedLayoutNode(wsState?.layout);

  if (parsedTree) {
    const byId = new Map<string, PersistedGroupEntryLike>();
    for (const g of rawGroups) {
      if (typeof g?.id === "string" && g.id.length > 0 && !byId.has(g.id)) {
        byId.set(g.id, g);
      }
    }
    const initialLeaves = listLeaves(parsedTree);
    let tree: EditorLayoutNode = parsedTree;
    const entriesById = new Map<string, NormalizedGroupEntry>();

    initialLeaves.forEach((leafId, idx) => {
      const raw = byId.get(leafId) ?? rawGroups[idx];
      const openTabs = Array.isArray(raw?.openTabs) ? [...raw.openTabs] : [];
      const activeTab = typeof raw?.activeTab === "string" ? raw.activeTab : "";
      entriesById.set(leafId, { id: leafId, openTabs, activeTab });
    });

    // Prune empty secondary leaves (always keeping at least the primary leaf).
    if (initialLeaves.length > 1) {
      for (let i = 1; i < initialLeaves.length; i++) {
        const leafId = initialLeaves[i];
        if (!leafId) continue;
        const entry = entriesById.get(leafId);
        if (entry && entry.openTabs.length === 0 && entry.activeTab.length === 0) {
          const pruned = removeLeaf(tree, leafId);
          if (pruned) {
            tree = pruned;
            entriesById.delete(leafId);
          }
        }
      }
    }

    const finalLeaves = listLeaves(tree);
    const groups = finalLeaves.map(
      (id) => entriesById.get(id) ?? { id, openTabs: [], activeTab: "" },
    );
    const rawFocus = wsState?.focusedGroup;
    const focusedGroupIndex =
      typeof rawFocus === "number" &&
      Number.isInteger(rawFocus) &&
      rawFocus >= 0 &&
      rawFocus < groups.length
        ? rawFocus
        : 0;
    const focusedGroupId = groups[focusedGroupIndex]?.id ?? groups[0]?.id ?? "g0";
    return { tree, groups, focusedGroupId, focusedGroupIndex };
  }

  // v1: groups[] without a layout tree (e.g., 2-group horizontal split).
  if (rawGroups.length > 0) {
    const usedIds = new Set<string>();
    const normalized: NormalizedGroupEntry[] = [];
    for (let i = 0; i < rawGroups.length && normalized.length < MAX_EDITOR_GROUPS; i++) {
      const raw = rawGroups[i];
      const openTabs = Array.isArray(raw?.openTabs) ? [...raw.openTabs] : [];
      const activeTab = typeof raw?.activeTab === "string" ? raw.activeTab : "";
      if (i > 0 && openTabs.length === 0 && activeTab.length === 0) {
        continue;
      }
      const rawId = typeof raw?.id === "string" && raw.id.length > 0 && !raw.id.includes(":")
        ? raw.id
        : "";
      const id = rawId && !usedIds.has(rawId) ? rawId : allocateNextGroupId(usedIds);
      usedIds.add(id);
      normalized.push({ id, openTabs, activeTab });
    }
    const first = normalized[0] ?? { id: "g0", openTabs: [], activeTab: "" };
    if (normalized.length === 0) {
      normalized.push(first);
    }

    let tree: EditorLayoutNode = { kind: "leaf", groupId: first.id };
    const ratio = clampTreeSplitRatio(wsState?.splitRatio ?? 0);
    for (let i = 1; i < normalized.length; i++) {
      const prev = normalized[i - 1];
      const next = normalized[i];
      if (!prev || !next) continue;
      tree = splitLeaf(
        tree,
        prev.id,
        next.id,
        allocateNextSplitId(tree),
        "row",
        i === 1 ? ratio : DEFAULT_SPLIT_RATIO,
      );
    }

    const finalLeaves = listLeaves(tree);
    const byId = new Map(normalized.map((g) => [g.id, g]));
    const groups = finalLeaves.map((id) => byId.get(id) ?? { id, openTabs: [], activeTab: "" });
    const rawFocus = wsState?.focusedGroup;
    const focusedGroupIndex =
      typeof rawFocus === "number" &&
      Number.isInteger(rawFocus) &&
      rawFocus >= 0 &&
      rawFocus < groups.length
        ? rawFocus
        : 0;
    const focusedGroupId = groups[focusedGroupIndex]?.id ?? first.id;
    return { tree, groups, focusedGroupId, focusedGroupIndex };
  }

  // v0: legacy openTabs / activeTab only.
  const openTabs = Array.isArray(wsState?.openTabs) ? [...wsState.openTabs] : [];
  const activeTab = typeof wsState?.activeTab === "string" ? wsState.activeTab : "";
  return {
    tree: { kind: "leaf", groupId: "g0" },
    groups: [{ id: "g0", openTabs, activeTab }],
    focusedGroupId: "g0",
    focusedGroupIndex: 0,
  };
}
