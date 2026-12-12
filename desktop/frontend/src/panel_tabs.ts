/**
 * Pure tab-strip, preview-vs-pinned, navigation history, and path-remap model
 * for the Desktop right panel. DOM-free for deterministic Node unit tests.
 */

export type PanelTabKind = "files" | "file" | "untitled" | "plan" | "changes" | "terminal" | "btw";

export const FILES_TAB_ID = "files";
export const CHANGES_TAB_ID = "changes";
export const TERMINAL_TAB_ID = "terminal";
export const UNTITLED_TAB_PREFIX = "untitled:";
export const BTW_TAB_PREFIX = "btw:";
export const MAX_NAV_HISTORY = 50;

export interface PanelTabDescriptor {
  id: string;
  kind: PanelTabKind;
  title: string;
  /** Root-relative forward-slash path for `file` and `plan` tabs. */
  path?: string | undefined;
  /** Preview tabs render in italics and are replaced by the next single-click open. */
  preview?: boolean | undefined;
  /** Unsaved buffer indicator dot. */
  dirty?: boolean | undefined;
  /** True when the dirty buffer was restored by Hot Exit and not yet confirmed by edit/save. */
  restored?: boolean | undefined;
  /** File was deleted on disk while open. */
  deleted?: boolean | undefined;
  /** Closable via × or Cmd/Ctrl+W (false for the pinned Files home tab). */
  closable: boolean;
}

export interface BreadcrumbSegment {
  label: string;
  /** Root-relative folder path for directory segments; undefined on the leaf or non-file tab. */
  dirPath?: string | undefined;
  isCurrent: boolean;
}

export function fileTabId(relPath: string): string {
  return `file:${relPath}`;
}

export function planTabId(relPath: string): string {
  return `plan:${relPath}`;
}

export function parseFileTabPath(tabId: string): string | null {
  return tabId.startsWith("file:") ? tabId.slice("file:".length) : null;
}

export function untitledTabId(id: string): string {
  return id.startsWith(UNTITLED_TAB_PREFIX) ? id : `${UNTITLED_TAB_PREFIX}${id}`;
}

export function isUntitledTabId(tabId: string): boolean {
  return tabId.startsWith(UNTITLED_TAB_PREFIX) && tabId.length > UNTITLED_TAB_PREFIX.length;
}

export function parseUntitledTabId(tabId: string): string | null {
  return isUntitledTabId(tabId) ? tabId.slice(UNTITLED_TAB_PREFIX.length) : null;
}

export function btwTabId(id: string): string {
  return id.startsWith(BTW_TAB_PREFIX) ? id : `${BTW_TAB_PREFIX}${id}`;
}

export function isBtwTabId(tabId: string): boolean {
  return tabId.startsWith(BTW_TAB_PREFIX) && tabId.length > BTW_TAB_PREFIX.length;
}

export function parseBtwTabId(tabId: string): string | null {
  return isBtwTabId(tabId) ? tabId.slice(BTW_TAB_PREFIX.length) : null;
}

export function baseNameOfRel(relPath: string): string {
  const clean = relPath.replace(/\/+$/, "");
  const idx = clean.lastIndexOf("/");
  return idx >= 0 ? clean.slice(idx + 1) : clean;
}

/** Creates the always-present pinned Files home tab descriptor. */
export function createFilesHomeTab(): PanelTabDescriptor {
  return {
    id: FILES_TAB_ID,
    kind: "files",
    title: "Files",
    closable: false,
  };
}

/** Returns true when a tab kind is singleton across editor groups (only one instance at a time). */
export function isSingletonTabKind(kind: PanelTabKind): boolean {
  return kind !== "file" && kind !== "untitled";
}

export interface PanelTabStoreOptions {
  /** Whether to seed and preserve the pinned Files home tab (true for group 0, false for group 1). */
  includeFilesHome?: boolean | undefined;
}

/**
 * Pure state container for right-panel tabs and back/forward navigation history.
 */
export class PanelTabStore {
  private includeFilesHome: boolean;
  private tabs: PanelTabDescriptor[];
  private activeId: string;
  private backStack: string[] = [];
  private forwardStack: string[] = [];

  constructor(options?: PanelTabStoreOptions) {
    this.includeFilesHome = options?.includeFilesHome ?? true;
    if (this.includeFilesHome) {
      this.tabs = [createFilesHomeTab()];
      this.activeId = FILES_TAB_ID;
    } else {
      this.tabs = [];
      this.activeId = "";
    }
  }

  public isEmpty(): boolean {
    return this.tabs.length === 0;
  }

  /** Transfers ownership of the pinned Files home tab onto or off this group store. */
  public setIncludeFilesHome(include: boolean): void {
    if (this.includeFilesHome === include) return;
    this.includeFilesHome = include;
    if (include) {
      if (!this.tabs.some((t) => t.id === FILES_TAB_ID)) {
        this.tabs.unshift(createFilesHomeTab());
      }
      if (!this.activeId) {
        this.activeId = FILES_TAB_ID;
      }
    } else {
      this.tabs = this.tabs.filter((t) => t.id !== FILES_TAB_ID);
      this.backStack = this.backStack.filter((id) => id !== FILES_TAB_ID);
      this.forwardStack = this.forwardStack.filter((id) => id !== FILES_TAB_ID);
      if (this.activeId === FILES_TAB_ID) {
        this.activeId = this.tabs[0]?.id ?? "";
      }
    }
  }

  public tabCount(): number {
    return this.tabs.length;
  }

  public getTabs(): readonly PanelTabDescriptor[] {
    return this.tabs;
  }

  public getActiveId(): string {
    return this.activeId;
  }

  public getActiveTab(): PanelTabDescriptor {
    return this.tabs.find((t) => t.id === this.activeId) ?? this.tabs[0] ?? createFilesHomeTab();
  }

  public getActiveTabOrNull(): PanelTabDescriptor | null {
    return this.tabs.find((t) => t.id === this.activeId) ?? this.tabs[0] ?? null;
  }

  public findTab(id: string): PanelTabDescriptor | undefined {
    return this.tabs.find((t) => t.id === id);
  }

  /** Returns true when any content tab other than the Files home tab is active. */
  public isEditorTierActive(): boolean {
    const active = this.getActiveTabOrNull();
    return active !== null && active.kind !== "files";
  }

  /**
   * Opens or activates a tab. Single-click file opens pass `preview: true`,
   * replacing any existing unmodified preview file tab in place (VS Code model).
   * Opening an already-open preview tab with `preview: false` pins it.
   */
  public openTab(next: PanelTabDescriptor): { evictedTabId: string | null } {
    let evictedTabId: string | null = null;
    const existingIdx = this.tabs.findIndex((t) => t.id === next.id);

    if (existingIdx >= 0) {
      const cur = this.tabs[existingIdx];
      if (cur) {
        this.tabs[existingIdx] = {
          ...cur,
          title: next.title,
          path: next.path ?? cur.path,
          // Opening with preview=false pins an existing preview tab; once pinned, stay pinned.
          preview: Boolean(cur.preview && next.preview),
        };
      }
      this.activateInternal(next.id, true);
      return { evictedTabId: null };
    }

    if (next.kind === "file" && next.preview) {
      const previewIdx = this.tabs.findIndex(
        (t) => t.kind === "file" && t.preview && !t.dirty,
      );
      if (previewIdx >= 0) {
        const old = this.tabs[previewIdx];
        if (old) {
          evictedTabId = old.id;
        }
        this.tabs[previewIdx] = { ...next };
        this.activateInternal(next.id, true);
        return { evictedTabId };
      }
    }

    this.tabs.push({ ...next });
    this.activateInternal(next.id, true);
    return { evictedTabId: null };
  }

  /** Pins a preview tab so subsequent single-click opens will not replace it. */
  public pinTab(id: string): boolean {
    const tab = this.tabs.find((t) => t.id === id);
    if (!tab || !tab.preview) return false;
    tab.preview = false;
    return true;
  }

  /** Marks a file tab dirty (also pinning it automatically, matching VS Code/Zed). */
  public setTabDirty(id: string, dirty: boolean): boolean {
    const tab = this.tabs.find((t) => t.id === id);
    if (!tab) return false;
    const changed = Boolean(tab.dirty) !== dirty || (dirty && Boolean(tab.preview));
    tab.dirty = dirty;
    if (dirty) {
      tab.preview = false;
    }
    return changed;
  }

  /** Marks or clears the restored-unsaved tooltip flag on an open file tab. */
  public setTabRestored(id: string, restored: boolean): boolean {
    const tab = this.tabs.find((t) => t.id === id);
    if (!tab || Boolean(tab.restored) === restored) return false;
    tab.restored = restored;
    return true;
  }

  /** Marks or clears the deleted-on-disk badge on an open file tab. */
  public setTabDeleted(id: string, deleted: boolean): boolean {
    const tab = this.tabs.find((t) => t.id === id);
    if (!tab || Boolean(tab.deleted) === deleted) return false;
    tab.deleted = deleted;
    return true;
  }

  /** Updates the displayed title on an open tab (e.g. after renaming a Side Question). */
  public setTabTitle(id: string, title: string): boolean {
    const tab = this.tabs.find((t) => t.id === id);
    if (!tab || tab.title === title) return false;
    tab.title = title;
    return true;
  }

  public activate(id: string): boolean {
    if (!this.tabs.some((t) => t.id === id)) return false;
    this.activateInternal(id, true);
    return true;
  }

  /** Closes a closable tab and activates the nearest neighbor (or prior history tab). */
  public closeTab(id: string): boolean {
    const idx = this.tabs.findIndex((t) => t.id === id);
    if (idx < 0) return false;
    const target = this.tabs[idx];
    if (!target || !target.closable) return false;

    this.tabs.splice(idx, 1);
    this.backStack = this.backStack.filter((h) => h !== id);
    this.forwardStack = this.forwardStack.filter((h) => h !== id);

    if (this.tabs.length === 0) {
      if (this.includeFilesHome) {
        this.tabs.push(createFilesHomeTab());
      } else {
        this.activeId = "";
        return true;
      }
    }
    if (this.activeId === id) {
      const neighbor = this.tabs[Math.min(idx, this.tabs.length - 1)] ?? this.tabs[0];
      this.activeId = neighbor ? neighbor.id : this.includeFilesHome ? FILES_TAB_ID : "";
    }
    return true;
  }

  /**
   * Replaces only session-scoped `plan:*` tabs while keeping workspace-scoped
   * `Files` and `file:*` tabs intact across session switches in the same project.
   */
  public replacePlanTabs(planTabs: readonly PanelTabDescriptor[], preferredActiveId: string | null): string[] {
    const removedIds: string[] = [];
    const nextPlanIds = new Set(planTabs.map((t) => t.id));
    for (const t of this.tabs) {
      if (t.kind === "plan" && !nextPlanIds.has(t.id)) {
        removedIds.push(t.id);
      }
    }
    this.tabs = this.tabs.filter((t) => t.kind !== "plan");
    for (const pt of planTabs) {
      this.tabs.push({ ...pt, kind: "plan", closable: true });
    }
    if (removedIds.length > 0) {
      const removedSet = new Set(removedIds);
      this.backStack = this.backStack.filter((id) => !removedSet.has(id));
      this.forwardStack = this.forwardStack.filter((id) => !removedSet.has(id));
    }
    if (preferredActiveId && this.tabs.some((t) => t.id === preferredActiveId)) {
      this.activeId = preferredActiveId;
    } else if (!this.tabs.some((t) => t.id === this.activeId)) {
      this.activeId = this.tabs[this.tabs.length - 1]?.id ?? (this.includeFilesHome ? FILES_TAB_ID : "");
    }
    return removedIds;
  }

  /**
   * Replaces only session-scoped `btw:*` tabs while keeping workspace-scoped
   * `Files`, `file:*`, and other tabs intact across conversation switches.
   */
  public replaceBtwTabs(btwTabs: readonly PanelTabDescriptor[], preferredActiveId: string | null): string[] {
    const removedIds: string[] = [];
    const nextBtwIds = new Set(btwTabs.map((t) => t.id));
    for (const t of this.tabs) {
      if (t.kind === "btw" && !nextBtwIds.has(t.id)) {
        removedIds.push(t.id);
      }
    }
    this.tabs = this.tabs.filter((t) => t.kind !== "btw");
    for (const bt of btwTabs) {
      this.tabs.push({ ...bt, kind: "btw", closable: true });
    }
    if (removedIds.length > 0) {
      const removedSet = new Set(removedIds);
      this.backStack = this.backStack.filter((id) => !removedSet.has(id));
      this.forwardStack = this.forwardStack.filter((id) => !removedSet.has(id));
    }
    if (preferredActiveId && this.tabs.some((t) => t.id === preferredActiveId)) {
      this.activeId = preferredActiveId;
    } else if (!this.tabs.some((t) => t.id === this.activeId)) {
      this.activeId = this.tabs[this.tabs.length - 1]?.id ?? (this.includeFilesHome ? FILES_TAB_ID : "");
    }
    return removedIds;
  }

  /**
   * Replaces workspace-scoped `file:*` and `untitled:*` tabs when switching to a
   * different workspace root, returning evicted tab IDs so DOM bodies can be disposed.
   */
  public replaceWorkspaceFileTabs(
    filePaths: readonly string[],
    preferredActiveTab: string | undefined,
  ): string[] {
    const wantedIds = new Set(filePaths.map((p) => fileTabId(p)));
    const removedIds: string[] = [];
    for (const t of this.tabs) {
      if ((t.kind === "file" && !wantedIds.has(t.id)) || t.kind === "untitled") {
        removedIds.push(t.id);
      }
    }
    const keptNonFile = this.tabs.filter((t) => t.kind !== "file" && t.kind !== "untitled");
    const restoredFiles: PanelTabDescriptor[] = filePaths.map((rel) => ({
      id: fileTabId(rel),
      kind: "file",
      title: baseNameOfRel(rel),
      path: rel,
      preview: false,
      closable: true,
    }));
    if (this.includeFilesHome) {
      // Keep Files home first, then restored file tabs, then any plan/stub tabs.
      const home = keptNonFile.find((t) => t.id === FILES_TAB_ID) ?? createFilesHomeTab();
      const others = keptNonFile.filter((t) => t.id !== FILES_TAB_ID);
      this.tabs = [home, ...restoredFiles, ...others];
    } else {
      const others = keptNonFile.filter((t) => t.id !== FILES_TAB_ID);
      this.tabs = [...restoredFiles, ...others];
    }
    this.backStack = [];
    this.forwardStack = [];

    if (preferredActiveTab && this.tabs.some((t) => t.id === preferredActiveTab)) {
      this.activeId = preferredActiveTab;
    } else if (this.includeFilesHome) {
      this.activeId = FILES_TAB_ID;
    } else {
      this.activeId = this.tabs[0]?.id ?? "";
    }
    return removedIds;
  }

  /**
   * Remaps open `file:*` tabs and navigation history when a file or folder is
   * renamed or moved from `fromRel` to `toRel`.
   */
  public remapPaths(fromRel: string, toRel: string): Array<{ oldId: string; newId: string; newPath: string }> {
    const remapped: Array<{ oldId: string; newId: string; newPath: string }> = [];
    const prefix = `${fromRel}/`;
    const targetIds = new Set<string>();
    const remappingSet = new Set<PanelTabDescriptor>();

    for (const tab of this.tabs) {
      if (tab.kind !== "file" || !tab.path) continue;
      if (tab.path === fromRel) {
        targetIds.add(fileTabId(toRel));
        remappingSet.add(tab);
      } else if (tab.path.startsWith(prefix)) {
        targetIds.add(fileTabId(`${toRel}/${tab.path.slice(prefix.length)}`));
        remappingSet.add(tab);
      }
    }

    if (targetIds.size > 0) {
      // Preserve colliding dirty tabs under a detached ID so unsaved edits are
      // never silently discarded; evict only clean stale tabs at destination IDs.
      const nextTabs: PanelTabDescriptor[] = [];
      for (const t of this.tabs) {
        if (remappingSet.has(t) || !targetIds.has(t.id)) {
          nextTabs.push(t);
          continue;
        }
        if (t.dirty) {
          const oldId = t.id;
          let seq = 1;
          let preservedId = `${oldId}#unsaved-${seq}`;
          while (this.tabs.some((other) => other.id === preservedId) || targetIds.has(preservedId)) {
            seq++;
            preservedId = `${oldId}#unsaved-${seq}`;
          }
          t.id = preservedId;
          t.deleted = true;
          t.preview = false;
          t.title = `${baseNameOfRel(t.path ?? t.title)} (unsaved)`;
          if (this.activeId === oldId) {
            this.activeId = preservedId;
          }
          this.backStack = this.backStack.map((id) => (id === oldId ? preservedId : id));
          this.forwardStack = this.forwardStack.map((id) => (id === oldId ? preservedId : id));
          remapped.push({ oldId, newId: preservedId, newPath: t.path ?? "" });
          nextTabs.push(t);
        }
      }
      this.tabs = nextTabs;
    }

    for (const tab of this.tabs) {
      if (tab.kind !== "file" || !tab.path) continue;
      let nextPath: string | null = null;
      if (tab.path === fromRel) {
        nextPath = toRel;
      } else if (tab.path.startsWith(prefix)) {
        nextPath = `${toRel}/${tab.path.slice(prefix.length)}`;
      }
      if (nextPath !== null) {
        const oldId = tab.id;
        const newId = fileTabId(nextPath);
        tab.id = newId;
        tab.path = nextPath;
        tab.title = baseNameOfRel(nextPath);
        if (this.activeId === oldId) {
          this.activeId = newId;
        }
        this.backStack = this.backStack.map((id) => (id === oldId ? newId : id));
        this.forwardStack = this.forwardStack.map((id) => (id === oldId ? newId : id));
        remapped.push({ oldId, newId, newPath: nextPath });
      }
    }
    return remapped;
  }

  /**
   * Promotes an `untitled:*` tab to a disk-backed `file:*` tab after Save As,
   * updating activeId and navigation history cleanly.
   */
  public promoteUntitledTab(oldId: string, nextRel: string): boolean {
    const tab = this.tabs.find((t) => t.id === oldId && t.kind === "untitled");
    if (!tab) return false;
    const newId = fileTabId(nextRel);
    // Remove any clean duplicate already open at the destination path.
    const existingIdx = this.tabs.findIndex((t) => t.id === newId && t !== tab);
    if (existingIdx >= 0) {
      this.tabs.splice(existingIdx, 1);
    }
    tab.id = newId;
    tab.kind = "file";
    tab.path = nextRel;
    tab.title = baseNameOfRel(nextRel);
    tab.preview = false;
    tab.dirty = false;
    tab.restored = false;
    tab.deleted = false;
    if (this.activeId === oldId) {
      this.activeId = newId;
    }
    this.backStack = this.backStack.map((id) => (id === oldId ? newId : id));
    this.forwardStack = this.forwardStack.map((id) => (id === oldId ? newId : id));
    return true;
  }

  public canGoBack(): boolean {
    return this.backStack.some((id) => id !== this.activeId && this.tabs.some((t) => t.id === id));
  }

  public canGoForward(): boolean {
    return this.forwardStack.some((id) => id !== this.activeId && this.tabs.some((t) => t.id === id));
  }

  public goBack(): string | null {
    while (this.backStack.length > 0) {
      const prev = this.backStack.pop();
      if (prev && prev !== this.activeId && this.tabs.some((t) => t.id === prev)) {
        this.pushBounded(this.forwardStack, this.activeId);
        this.activeId = prev;
        return prev;
      }
    }
    return null;
  }

  public goForward(): string | null {
    while (this.forwardStack.length > 0) {
      const next = this.forwardStack.pop();
      if (next && next !== this.activeId && this.tabs.some((t) => t.id === next)) {
        this.pushBounded(this.backStack, this.activeId);
        this.activeId = next;
        return next;
      }
    }
    return null;
  }

  /** Persisted file paths for non-preview `file:*` tabs in strip order. */
  public persistedOpenFilePaths(): string[] {
    const out: string[] = [];
    for (const t of this.tabs) {
      if (t.kind === "file" && t.path && !t.preview) {
        out.push(t.path);
      }
    }
    return out;
  }

  private activateInternal(nextId: string, recordHistory: boolean): void {
    if (this.activeId === nextId) return;
    if (recordHistory && this.activeId) {
      this.pushBounded(this.backStack, this.activeId);
      this.forwardStack = [];
    }
    this.activeId = nextId;
  }

  private pushBounded(stack: string[], id: string): void {
    if (stack[stack.length - 1] === id) return;
    stack.push(id);
    if (stack.length > MAX_NAV_HISTORY) {
      stack.splice(0, stack.length - MAX_NAV_HISTORY);
    }
  }
}

/** Builds clickable breadcrumb segments for the active tab. */
export function buildBreadcrumbs(
  tab: PanelTabDescriptor,
  workspaceLabel: string,
): BreadcrumbSegment[] {
  if (tab.kind === "file" || tab.kind === "plan") {
    const rel = (tab.path ?? tab.title).replace(/^\/+|\/+$/g, "");
    const parts = rel.split("/").filter((p) => p.length > 0);
    if (parts.length === 0) {
      return [{ label: tab.title, isCurrent: true }];
    }
    return parts.map((seg, idx) => {
      const isLast = idx === parts.length - 1;
      if (isLast) {
        return { label: seg, isCurrent: true };
      }
      return {
        label: seg,
        dirPath: parts.slice(0, idx + 1).join("/"),
        isCurrent: false,
      };
    });
  }
  if (tab.kind === "untitled") {
    return [{ label: tab.title, isCurrent: true }];
  }
  if (tab.kind === "changes") {
    return [{ label: "Changes", isCurrent: true }];
  }
  if (tab.kind === "terminal") {
    return [{ label: "Terminal", isCurrent: true }];
  }
  if (tab.kind === "btw") {
    const label = tab.title.trim() || "Side Question";
    if (label === "Side Question") {
      return [{ label: "Side Question", isCurrent: true }];
    }
    return [
      { label: "Side Question", isCurrent: false },
      { label, isCurrent: true },
    ];
  }
  return [{ label: workspaceLabel || "Files", dirPath: "", isCurrent: true }];
}
