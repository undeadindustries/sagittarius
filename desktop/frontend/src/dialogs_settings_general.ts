// General Settings tab: Providers-aligned header, live search + Modified filter,
// collapsible category cards, in-place row patching, and per-kind validation.

import { confirmAction } from "./confirm.ts";
import { btn, clearNode, el, formatError, isIMEComposing } from "./dom.ts";
import { rpc } from "./rpc.ts";
import type { SettingValueRow, SettingsGetResult } from "./types.ts";

export type GeneralSettingsScope = "global" | "project";

export type GeneralProvenanceTone =
  | "scope"
  | "inherited"
  | "shadowed"
  | "default"
  | "global-only";

export interface GeneralProvenance {
  badge: string;
  tone: GeneralProvenanceTone;
  detail?: string;
}

export interface SettingCategoryGroup {
  category: string;
  rows: SettingValueRow[];
}

export type SettingValidationResult =
  | { ok: true; value: string }
  | { ok: false; error: string };

export interface GeneralSettingsTabCallbacks {
  root?: string;
  hostId?: string;
  credentialBackend?: string;
  initialQuery?: string;
  onRegisterUnsavedGuard?: (fn: () => boolean) => void;
  onNotify?: (msg: string, isError?: boolean) => void;
}

const DEFAULT_CATEGORY_NAME = "General";
const SECRETS_CATEGORY_NAME = "Secrets";
const DEFAULT_GLOBAL_DIR = "~/.sagittarius";
const DEFAULT_PROJECT_DIR = ".sagittarius";
const PATHS_GLOBAL_DIR_KEY = "paths.globalDir";
const PATHS_PROJECT_DIR_KEY = "paths.projectDir";
const DEFAULT_RESTART_NOTICE =
  "Restart Sagittarius (and the daemon) to switch the daemon socket and log file to the new global directory.";
const INLINE_STATUS_CLEAR_MS = 2_500;
const STRICT_INT_RE = /^-?\d+$/;

export interface DirectoryOverrideConfirmSpec {
  title: string;
  body: string;
  confirmLabel: string;
}

/**
 * Returns confirmation dialog copy before saving or resetting `paths.globalDir`
 * or `paths.projectDir` so accidental typos cannot trigger unexpected file moves.
 * Returns null for all other settings keys.
 */
export function confirmDirectoryOverrideChange(
  key: string,
  scope: GeneralSettingsScope,
  nextValue: string,
  currentGlobalDir: string,
  currentProjectDir: string,
  isReset: boolean,
): DirectoryOverrideConfirmSpec | null {
  const fromGlobal = currentGlobalDir.trim() || DEFAULT_GLOBAL_DIR;
  const fromProject = currentProjectDir.trim() || DEFAULT_PROJECT_DIR;
  const target = nextValue.trim();

  if (key === PATHS_GLOBAL_DIR_KEY) {
    if (isReset || !target) {
      return {
        title: "Reset global directory?",
        body: `Move global Sagittarius files from ${fromGlobal} back to ${DEFAULT_GLOBAL_DIR}? Only Sagittarius-managed files will move, and you will need to restart Sagittarius afterward.`,
        confirmLabel: "Move Back",
      };
    }
    return {
      title: "Move global directory?",
      body: `Move global Sagittarius files from ${fromGlobal} to ${target}? Existing files will move to the new folder and move back if you change or reset this setting later. You will need to restart Sagittarius afterward.`,
      confirmLabel: "Move Files",
    };
  }

  if (key === PATHS_PROJECT_DIR_KEY) {
    if (scope === "project") {
      if (isReset || !target) {
        const dest = target || DEFAULT_PROJECT_DIR;
        return {
          title: "Reset project directory?",
          body: `Move project files from ${fromProject} back to ${dest}? Only Sagittarius project files will move.`,
          confirmLabel: "Move Back",
        };
      }
      return {
        title: "Move project directory?",
        body: `Move project files from ${fromProject} to ${target}? Existing project files will move to ${target}/ without leaving a ${DEFAULT_PROJECT_DIR}/ folder in this repository.`,
        confirmLabel: "Move Files",
      };
    }

    if (isReset || !target) {
      return {
        title: "Reset default project directory?",
        body: `Move project files from ${fromProject} back to ${DEFAULT_PROJECT_DIR} for the active workspace and reachable local projects without a per-project override?`,
        confirmLabel: "Move Back",
      };
    }
    return {
      title: "Move default project directory?",
      body: `Move project files from ${fromProject} to ${target} for the active workspace and reachable local projects without a per-project override?`,
      confirmLabel: "Move Files",
    };
  }

  return null;
}

function isHeaderRow(row: SettingValueRow): boolean {
  return !row.key || row.kind === "header";
}

/**
 * Reports whether a write-only secret row currently has a stored credential
 * that can be cleared (excluding unset and env-only states).
 */
export function secretHasStoredValue(row: SettingValueRow): boolean {
  if (row.kind !== "secret") return false;
  const st = (row.statusText ?? "").trim().toLowerCase();
  return st.includes("stored securely") || st.includes("a stored key");
}

function isRowModified(row: SettingValueRow): boolean {
  if (isHeaderRow(row)) return false;
  if (row.kind === "secret") {
    const st = (row.statusText ?? "").trim().toLowerCase();
    return st.length > 0 && st !== "not set";
  }
  return Boolean(row.definedHere);
}

/**
 * Filters setting rows to those visible on the given UI surface. Header rows
 * are kept so `groupSettingsByCategory` can group children and drop empty sections.
 */
export function filterRowsForSurface(
  rows: SettingValueRow[],
  surface: "tui" | "gui",
): SettingValueRow[] {
  return rows.filter((row) => {
    if (isHeaderRow(row)) return true;
    return !row.surface || row.surface === surface;
  });
}

/**
 * Filters general setting rows by search query (matching key, label, or
 * description across whitespace-separated tokens) and optional modified-only mode.
 * Category header rows are excluded from the returned list.
 */
export function filterGeneralSettings(
  rows: SettingValueRow[],
  query: string,
  onlyModified: boolean,
): SettingValueRow[] {
  const tokens = query
    .trim()
    .toLowerCase()
    .split(/\s+/)
    .filter((tok) => tok.length > 0);

  return rows.filter((row) => {
    if (isHeaderRow(row)) return false;
    if (onlyModified && !isRowModified(row)) return false;
    if (tokens.length === 0) return true;
    const haystack = `${row.key ?? ""} ${row.label} ${row.description ?? ""}`.toLowerCase();
    return tokens.every((tok) => haystack.includes(tok));
  });
}

/**
 * Groups a flat SettingsGetResult row list into ordered category buckets using
 * header rows (`!row.key || row.kind === "header"`). Empty categories are omitted.
 */
export function groupSettingsByCategory(rows: SettingValueRow[]): SettingCategoryGroup[] {
  const groups: SettingCategoryGroup[] = [];
  const byName = new Map<string, SettingCategoryGroup>();
  let currentName = DEFAULT_CATEGORY_NAME;

  for (const row of rows) {
    if (isHeaderRow(row)) {
      const nextName = row.label.trim();
      currentName = nextName.length > 0 ? nextName : DEFAULT_CATEGORY_NAME;
      continue;
    }
    let group = byName.get(currentName);
    if (!group) {
      group = { category: currentName, rows: [] };
      byName.set(currentName, group);
      groups.push(group);
    }
    group.rows.push(row);
  }

  return groups;
}

/**
 * Validates raw user input before sending a `settings/set` RPC.
 * Enforces strict whole-number syntax for `int` and non-empty values for `secret`.
 */
export function validateSettingInput(kind: string, raw: string): SettingValidationResult {
  if (kind === "int") {
    const trimmed = raw.trim();
    if (!STRICT_INT_RE.test(trimmed)) {
      return { ok: false, error: "Enter a whole number (for example: 0, 10, -1)." };
    }
    if (!Number.isSafeInteger(Number(trimmed))) {
      return { ok: false, error: "Integer value is out of range." };
    }
    return { ok: true, value: trimmed };
  }
  if (kind === "secret") {
    const trimmed = raw.trim();
    if (trimmed.length === 0) {
      return {
        ok: false,
        error: "Enter a key to save, or click Clear to remove the stored key.",
      };
    }
    return { ok: true, value: trimmed };
  }
  if (kind === "bool" || kind === "boolean") {
    const trimmed = raw.trim().toLowerCase();
    if (trimmed !== "true" && trimmed !== "false") {
      return { ok: false, error: "Value must be true or false." };
    }
    return { ok: true, value: trimmed };
  }
  return { ok: true, value: raw };
}

/**
 * Computes the provenance badge label, semantic tone, and optional detail text
 * for a setting row in the active scope.
 */
export function resolveGeneralProvenance(
  row: SettingValueRow,
  scope: GeneralSettingsScope,
): GeneralProvenance {
  if (row.kind === "secret") {
    const st = (row.statusText ?? "").trim();
    if (st.length > 0 && st.toLowerCase() !== "not set") {
      return { badge: st, tone: "scope" };
    }
    return { badge: "Not set", tone: "default" };
  }

  if (scope === "project" && (row.globalOnly || row.readOnly)) {
    const effective = row.mergedValue || row.value || row.defaultValue || "";
    return {
      badge: "Global only",
      tone: "global-only",
      ...(effective ? { detail: `Effective: ${effective}` } : {}),
    };
  }

  if (row.readOnly) {
    return { badge: "Read-only", tone: "default" };
  }

  if (scope === "global") {
    const globalBase = row.value || row.defaultValue || "";
    if (row.mergedValue && row.mergedValue !== globalBase) {
      return {
        badge: "Shadowed by project",
        tone: "shadowed",
        detail: `Project value: ${row.mergedValue}`,
      };
    }
    if (row.definedHere) {
      return { badge: "Set in global", tone: "scope" };
    }
    return { badge: "Default", tone: "default" };
  }

  if (row.definedHere) {
    return { badge: "Set in project", tone: "scope" };
  }
  if (row.inherited) {
    const effective = row.mergedValue || row.defaultValue || "";
    return {
      badge: "Inherited from global",
      tone: "inherited",
      ...(effective ? { detail: effective } : {}),
    };
  }
  return { badge: "Default", tone: "default" };
}

function provenanceBadgeClass(tone: GeneralProvenanceTone): string {
  switch (tone) {
    case "scope":
      return "badge text-bg-info";
    case "shadowed":
      return "badge text-bg-warning";
    case "global-only":
      return "badge text-bg-secondary";
    case "inherited":
    case "default":
      return "badge text-bg-dark border border-secondary text-secondary";
  }
}

function effectiveRowValue(row: SettingValueRow, scope: GeneralSettingsScope): string {
  if (scope === "global") {
    return row.value || row.defaultValue || "";
  }
  return row.value || row.mergedValue || row.defaultValue || "";
}

function controlIdForKey(key: string): string {
  return `set-${key.replace(/[^a-zA-Z0-9_-]/g, "-")}`;
}

interface RowHandle {
  patch: (nextRow: SettingValueRow) => void;
  showStatus: (message: string, isError: boolean) => void;
}

interface CategorySummaryRefs {
  category: string;
  countBadge: HTMLElement;
  modBadge: HTMLElement;
}

interface RefreshRowOptions {
  key: string;
  nextVersion: number;
  statusText: string;
  notifyText?: string;
  fallbackPatch: (prev: SettingValueRow) => SettingValueRow;
  reqSeq: number;
  reqScope: GeneralSettingsScope;
}

/**
 * Renders the redesigned General Settings tab with Providers-aligned header,
 * search + Modified filter toolbar, collapsible category cards, and in-place
 * row patching that preserves search query, scroll position, and sibling drafts.
 */
export async function renderGeneralSettingsTab(
  container: HTMLElement,
  sessionId: string,
  callbacks?: GeneralSettingsTabCallbacks,
): Promise<void> {
  void sessionId;
  let scope: GeneralSettingsScope = "global";
  let root = callbacks?.root ?? "";
  let hostId = callbacks?.hostId ?? "";
  const credBackend = callbacks?.credentialBackend ?? "";
  const effectiveHostId = (): string => (root && hostId ? hostId : "");

  let projectAvailable = false;
  let globalDirDisplay = DEFAULT_GLOBAL_DIR;
  let projectDirName = DEFAULT_PROJECT_DIR;
  let version = 0;
  let rows: SettingValueRow[] = [];
  let query = (callbacks?.initialQuery ?? "").trim();
  let onlyModified = false;
  let loadSeq = 0;
  let switchingScope = false;

  const categoryOpenState = new Map<string, boolean>();
  const dirtyDrafts = new Map<string, string>();
  const rowHandles = new Map<string, RowHandle>();
  const categorySummaryRefs: CategorySummaryRefs[] = [];

  callbacks?.onRegisterUnsavedGuard?.(() => dirtyDrafts.size > 0);

  clearNode(container);

  const switchScope = async (nextScope: GeneralSettingsScope): Promise<void> => {
    if (switchingScope) return;
    if (scope === nextScope) return;
    if (nextScope === "project" && !projectAvailable) return;
    if (dirtyDrafts.size > 0) {
      switchingScope = true;
      try {
        const discard = await confirmAction({
          title: "Discard unsaved changes?",
          body: "You have unsaved setting edits in this scope. Switch scopes and discard them?",
          confirmLabel: "Discard",
          danger: true,
        });
        if (!discard) return;
      } finally {
        switchingScope = false;
      }
    }
    if (scope === nextScope) return;
    if (nextScope === "project" && !projectAvailable) return;
    scope = nextScope;
    dirtyDrafts.clear();
    await loadScope();
  };

  // Persistent shell: header, toolbar, error slot, and category list host.
  const globalScopeBtn = btn(
    "Global",
    "sag-prov-scope-btn",
    () => {
      void switchScope("global");
    },
    { "aria-pressed": "true" },
  );
  const projectScopeBtn = btn(
    "Project",
    "sag-prov-scope-btn",
    () => {
      void switchScope("project");
    },
    { "aria-pressed": "false", disabled: "disabled" },
  );
  const scopeSeg = el(
    "div",
    {
      className: "sag-prov-scope-seg",
      attrs: { role: "group", "aria-label": "Target settings scope" },
    },
    [globalScopeBtn, projectScopeBtn],
  );

  const headerEl = el("div", { className: "sag-prov-header" }, [
    el("div", undefined, [
      el("h3", { className: "sag-prov-title", text: "General" }),
      el("p", {
        className: "sag-prov-subtitle",
        text: "Configure behavior, appearance, and defaults for Sagittarius.",
      }),
    ]),
    el("div", { className: "sag-prov-header-actions" }, [scopeSeg]),
  ]);

  const searchInput = el("input", {
    id: "settings-search",
    className: "form-control form-control-sm bg-dark text-light border-secondary",
    attrs: {
      type: "search",
      placeholder: "Filter settings by name, key, or description...",
    },
  });
  if (query) {
    searchInput.value = query;
  }

  const allFilterBtn = btn(
    "All",
    "sag-prov-scope-btn",
    () => {
      if (!onlyModified) return;
      onlyModified = false;
      syncFilterButtons();
      renderCategories();
    },
    { "aria-pressed": "true" },
  );
  const modifiedFilterBtn = btn(
    "Modified",
    "sag-prov-scope-btn",
    () => {
      if (onlyModified) return;
      onlyModified = true;
      syncFilterButtons();
      renderCategories();
    },
    { "aria-pressed": "false" },
  );
  const filterSeg = el(
    "div",
    {
      className: "sag-prov-scope-seg",
      attrs: { role: "group", "aria-label": "Filter settings by modification state" },
    },
    [allFilterBtn, modifiedFilterBtn],
  );

  const toolbarEl = el(
    "div",
    { className: "d-flex flex-wrap align-items-center justify-content-between gap-2 mb-3" },
    [
      el("div", { className: "flex-grow-1" }, [
        el("label", {
          className: "visually-hidden",
          text: "Filter settings",
          attrs: { for: "settings-search" },
        }),
        searchInput,
      ]),
      filterSeg,
    ],
  );

  const restartAlertEl = el("div", {
    className: "alert alert-warning py-2 small mb-3",
    attrs: { role: "status" },
  });
  restartAlertEl.hidden = true;

  const showRestartBanner = (notice?: string): void => {
    restartAlertEl.textContent = notice?.trim() || DEFAULT_RESTART_NOTICE;
    restartAlertEl.hidden = false;
  };

  const loadAlertEl = el("div", { className: "alert alert-danger small" });
  loadAlertEl.hidden = true;

  const categoriesHost = el("div", { className: "sag-settings-categories" });

  container.append(headerEl, restartAlertEl, toolbarEl, loadAlertEl, categoriesHost);

  const syncScopeButtons = (): void => {
    globalScopeBtn.setAttribute("aria-pressed", scope === "global" ? "true" : "false");
    projectScopeBtn.setAttribute("aria-pressed", scope === "project" ? "true" : "false");
    globalScopeBtn.title = `Edit global settings (${globalDirDisplay}/settings.json)`;
    projectScopeBtn.disabled = !projectAvailable;
    projectScopeBtn.title = projectAvailable
      ? `Edit settings for the active project (${projectDirName}/settings.json)`
      : "Open a project session to edit project settings";
  };

  const syncFilterButtons = (): void => {
    const modCount = filterGeneralSettings(rows, "", true).length;
    allFilterBtn.setAttribute("aria-pressed", onlyModified ? "false" : "true");
    modifiedFilterBtn.setAttribute("aria-pressed", onlyModified ? "true" : "false");
    modifiedFilterBtn.textContent = modCount > 0 ? `Modified (${modCount})` : "Modified";
  };

  const syncCategoryCounts = (): void => {
    const groups = groupSettingsByCategory(rows);
    const byCat = new Map<string, SettingValueRow[]>();
    for (const g of groups) {
      byCat.set(g.category, g.rows);
    }
    for (const ref of categorySummaryRefs) {
      const catRows = byCat.get(ref.category) ?? [];
      const visible = filterGeneralSettings(catRows, query, onlyModified);
      const modCount = filterGeneralSettings(catRows, "", true).length;
      ref.countBadge.textContent = String(visible.length);
      if (modCount > 0) {
        ref.modBadge.textContent = `${modCount} modified`;
        ref.modBadge.hidden = false;
      } else {
        ref.modBadge.hidden = true;
      }
    }
  };

  const refreshRowInPlace = async (opts: RefreshRowOptions): Promise<void> => {
    const { key, nextVersion, statusText, fallbackPatch, reqSeq, reqScope } = opts;
    if (reqSeq !== loadSeq || reqScope !== scope) return;
    version = nextVersion;
    let fresh: SettingsGetResult | null = null;

    try {
      fresh = await rpc.settingsGet(reqScope, root, effectiveHostId());
    } catch {
      // Fallback to local patch below if silent refresh fails after a successful write.
    }

    if (reqSeq !== loadSeq || reqScope !== scope) return;

    if (fresh) {
      version = fresh.version;
      projectAvailable = fresh.projectAvailable;
      globalDirDisplay = fresh.globalDirDisplay?.trim() || DEFAULT_GLOBAL_DIR;
      projectDirName = fresh.projectDirName?.trim() || DEFAULT_PROJECT_DIR;
      rows = filterRowsForSurface(fresh.rows, "gui");
    } else {
      rows = rows.map((r) => (r.key === key ? fallbackPatch(r) : r));
    }
    const updatedRow = rows.find((r) => r.key === key);

    syncScopeButtons();
    syncFilterButtons();
    syncCategoryCounts();

    const handle = rowHandles.get(key);
    if (updatedRow && handle) {
      handle.patch(updatedRow);
      handle.showStatus(statusText, false);
    }
    callbacks?.onNotify?.(opts.notifyText ?? `${statusText} ${key}.`, false);
  };

  const buildRowElement = (initialRow: SettingValueRow): HTMLElement => {
    let currentRow = initialRow;
    const key = currentRow.key ?? "";
    const ctrlId = controlIdForKey(key);
    const effHost = effectiveHostId();
    const hostField = effHost ? { hostId: effHost } : {};

    const provenanceWrap = el("div", { className: "d-flex flex-wrap align-items-center gap-1" });
    const controlSlot = el("div");
    const statusEl = el("div", { className: "small mt-1" });
    statusEl.hidden = true;
    let statusTimer: ReturnType<typeof setTimeout> | undefined;

    const showStatus = (message: string, isError: boolean): void => {
      if (statusTimer !== undefined) {
        clearTimeout(statusTimer);
        statusTimer = undefined;
      }
      if (!message) {
        statusEl.hidden = true;
        statusEl.textContent = "";
        return;
      }
      statusEl.className = isError ? "small text-danger mt-1" : "small text-success mt-1";
      statusEl.textContent = message;
      statusEl.hidden = false;
      if (!isError) {
        statusTimer = setTimeout(() => {
          statusEl.hidden = true;
          statusTimer = undefined;
        }, INLINE_STATUS_CLEAR_MS);
      }
    };

    const renderProvenance = (row: SettingValueRow): void => {
      clearNode(provenanceWrap);
      provenanceWrap.appendChild(el("code", { className: "small text-secondary", text: key }));
      const prov = resolveGeneralProvenance(row, scope);
      provenanceWrap.appendChild(
        el("span", {
          className: provenanceBadgeClass(prov.tone),
          text: prov.badge,
        }),
      );
      if (prov.detail) {
        provenanceWrap.appendChild(
          el("span", {
            className: "small text-secondary",
            text: prov.detail,
          }),
        );
      }
    };

    let restoreFocusOnPatch = false;

    const nodeContains = (root: HTMLElement, target: Element | null): boolean => {
      if (!target) return false;
      if (typeof root.contains === "function") {
        return root.contains(target);
      }
      let cur: Node | null = target;
      while (cur) {
        if (cur === root) return true;
        cur = cur.parentNode;
      }
      return false;
    };

    const captureControlFocus = (): void => {
      const active = typeof document !== "undefined" ? document.activeElement : null;
      restoreFocusOnPatch = nodeContains(controlSlot, active);
    };

    const renderControl = (row: SettingValueRow): void => {
      const activeEl = typeof document !== "undefined" ? document.activeElement : null;
      const focusInSlot = nodeContains(controlSlot, activeEl);
      const focusDroppedToBody =
        activeEl === null ||
        (typeof document !== "undefined" &&
          (activeEl === document.body || activeEl === document.documentElement));
      const shouldRestoreFocus = focusInSlot || (restoreFocusOnPatch && focusDroppedToBody);
      restoreFocusOnPatch = false;

      const mountControl = (content: HTMLElement, primaryControl: HTMLElement | null): void => {
        controlSlot.appendChild(content);
        if (!shouldRestoreFocus) return;
        const target =
          primaryControl ??
          (typeof document !== "undefined" && typeof document.getElementById === "function"
            ? document.getElementById(ctrlId)
            : null) ??
          (typeof controlSlot.querySelector === "function"
            ? controlSlot.querySelector<HTMLElement>("input, select, button")
            : null);
        target?.focus({ preventScroll: true });
      };

      clearNode(controlSlot);

      const isGlobalOnlyInProject = scope === "project" && (row.globalOnly || row.readOnly);
      if (row.readOnly || isGlobalOnlyInProject) {
        const effVal = effectiveRowValue(row, scope) || "(default)";
        const items: HTMLElement[] = [
          el("span", {
            className: "small text-secondary font-monospace",
            text: effVal,
          }),
        ];
        let switchGlobalBtn: HTMLButtonElement | null = null;
        if (isGlobalOnlyInProject) {
          switchGlobalBtn = btn(
            "Switch to Global",
            "btn btn-sm btn-link p-0 text-decoration-none",
            () => {
              void switchScope("global");
            },
          );
          items.push(switchGlobalBtn);
        }
        mountControl(
          el("div", { className: "d-flex flex-wrap align-items-center justify-content-end gap-2" }, items),
          switchGlobalBtn,
        );
        return;
      }

      if (row.kind === "bool" || row.kind === "boolean") {
        const curBool = effectiveRowValue(row, scope) === "true";
        const checkbox = el("input", {
          id: ctrlId,
          className: "form-check-input",
          attrs: { type: "checkbox", role: "switch" },
        });
        checkbox.checked = curBool;
        const switchWrap = el("div", { className: "form-check form-switch mb-0" }, [checkbox]);

        const controls: HTMLElement[] = [switchWrap];
        let resetBtn: HTMLButtonElement | undefined;
        if (row.definedHere) {
          resetBtn = btn("Reset", "btn btn-sm btn-outline-secondary", () => {
            const reqSeq = loadSeq;
            const reqScope = scope;
            captureControlFocus();
            checkbox.disabled = true;
            if (resetBtn) resetBtn.disabled = true;
            void rpc
              .settingsClear({
                scope: reqScope,
                root,
                ...hostField,
                key,
                ifVersion: version,
              })
              .then((res) =>
                refreshRowInPlace({
                  key,
                  nextVersion: res.version,
                  statusText: "Reset",
                  fallbackPatch: (prev) => ({
                    ...prev,
                    value: "",
                    definedHere: false,
                  }),
                  reqSeq,
                  reqScope,
                }),
              )
              .catch((e) => {
                restoreFocusOnPatch = false;
                checkbox.disabled = false;
                if (resetBtn) resetBtn.disabled = false;
                const msg = formatError(e);
                showStatus(msg, true);
                callbacks?.onNotify?.(msg, true);
              });
          });
          controls.push(resetBtn);
        }

        checkbox.addEventListener("change", () => {
          const reqSeq = loadSeq;
          const reqScope = scope;
          const nextVal = checkbox.checked ? "true" : "false";
          captureControlFocus();
          checkbox.disabled = true;
          if (resetBtn) resetBtn.disabled = true;
          void rpc
            .settingsSet({
              scope: reqScope,
              root,
              ...hostField,
              key,
              value: nextVal,
              ifVersion: version,
            })
            .then((res) =>
              refreshRowInPlace({
                key,
                nextVersion: res.version,
                statusText: "Saved",
                fallbackPatch: (prev) => ({
                  ...prev,
                  value: nextVal,
                  definedHere: true,
                }),
                reqSeq,
                reqScope,
              }),
            )
            .catch((e) => {
              restoreFocusOnPatch = false;
              checkbox.checked = curBool;
              checkbox.disabled = false;
              if (resetBtn) resetBtn.disabled = false;
              const msg = formatError(e);
              showStatus(msg, true);
              callbacks?.onNotify?.(msg, true);
            });
        });

        mountControl(
          el("div", { className: "d-flex align-items-center justify-content-end gap-2" }, controls),
          checkbox,
        );
        return;
      }

      if (row.kind === "enum" || (row.choices && row.choices.length > 0)) {
        const effectiveChoice = effectiveRowValue(row, scope);
        const choices = row.choices ?? [];
        const sel = el(
          "select",
          {
            id: ctrlId,
            className: "form-select form-select-sm bg-black text-light border-secondary",
          },
          choices.map((ch) =>
            el("option", {
              text: ch,
              attrs: {
                value: ch,
                ...(ch === effectiveChoice ? { selected: "selected" } : {}),
              },
            }),
          ),
        );

        const controls: HTMLElement[] = [sel];
        let resetBtn: HTMLButtonElement | undefined;
        if (row.definedHere) {
          resetBtn = btn("Reset", "btn btn-sm btn-outline-secondary", () => {
            const reqSeq = loadSeq;
            const reqScope = scope;
            captureControlFocus();
            sel.disabled = true;
            if (resetBtn) resetBtn.disabled = true;
            void rpc
              .settingsClear({
                scope: reqScope,
                root,
                ...hostField,
                key,
                ifVersion: version,
              })
              .then((res) =>
                refreshRowInPlace({
                  key,
                  nextVersion: res.version,
                  statusText: "Reset",
                  fallbackPatch: (prev) => ({
                    ...prev,
                    value: "",
                    definedHere: false,
                  }),
                  reqSeq,
                  reqScope,
                }),
              )
              .catch((e) => {
                restoreFocusOnPatch = false;
                sel.disabled = false;
                if (resetBtn) resetBtn.disabled = false;
                const msg = formatError(e);
                showStatus(msg, true);
                callbacks?.onNotify?.(msg, true);
              });
          });
          controls.push(resetBtn);
        }

        sel.addEventListener("change", () => {
          const reqSeq = loadSeq;
          const reqScope = scope;
          const nextVal = sel.value;
          captureControlFocus();
          sel.disabled = true;
          if (resetBtn) resetBtn.disabled = true;
          void rpc
            .settingsSet({
              scope: reqScope,
              root,
              ...hostField,
              key,
              value: nextVal,
              ifVersion: version,
            })
            .then((res) =>
              refreshRowInPlace({
                key,
                nextVersion: res.version,
                statusText: "Saved",
                fallbackPatch: (prev) => ({
                  ...prev,
                  value: nextVal,
                  definedHere: true,
                }),
                reqSeq,
                reqScope,
              }),
            )
            .catch((e) => {
              restoreFocusOnPatch = false;
              sel.value = effectiveChoice;
              sel.disabled = false;
              if (resetBtn) resetBtn.disabled = false;
              const msg = formatError(e);
              showStatus(msg, true);
              callbacks?.onNotify?.(msg, true);
            });
        });

        mountControl(
          el("div", { className: "d-flex gap-1 align-items-center" }, controls),
          sel,
        );
        return;
      }

      // string, int, and secret controls share dirty-tracking, Enter-to-save, and Esc-to-revert.
      const isSecret = row.kind === "secret";
      const isInt = row.kind === "int";
      const baseline = isSecret ? "" : (row.value ?? "");
      const existingDraft = dirtyDrafts.get(key);
      const initialVal = existingDraft !== undefined ? existingDraft : baseline;

      const inputAttrs: Record<string, string> = {
        type: isSecret ? "password" : isInt ? "number" : "text",
        value: initialVal,
        placeholder: isSecret
          ? row.statusText || "write-only credential"
          : row.mergedValue || row.defaultValue || "",
      };
      if (isInt) {
        inputAttrs["step"] = "1";
      }

      const inp = el("input", {
        id: ctrlId,
        className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
        attrs: inputAttrs,
      });

      const isDirty = (): boolean => (isSecret ? inp.value.length > 0 : inp.value !== baseline);

      const saveBtn = btn("Save", "btn btn-sm btn-outline-secondary", () => {
        void submitValue();
      });

      const syncDirtyUI = (): void => {
        const dirty = isDirty();
        if (dirty) {
          dirtyDrafts.set(key, inp.value);
          saveBtn.disabled = false;
          saveBtn.className = "btn btn-sm btn-primary";
        } else {
          dirtyDrafts.delete(key);
          saveBtn.disabled = true;
          saveBtn.className = "btn btn-sm btn-outline-secondary";
        }
      };

      const setBusy = (busy: boolean): void => {
        inp.disabled = busy;
        saveBtn.disabled = busy || !isDirty();
        if (clearOrResetBtn) clearOrResetBtn.disabled = busy;
      };

      const submitValue = async (): Promise<void> => {
        const validation = validateSettingInput(row.kind, inp.value);
        if (!validation.ok) {
          showStatus(validation.error, true);
          inp.focus();
          return;
        }
        const reqSeq = loadSeq;
        const reqScope = scope;
        const activeGlobalDir =
          key === PATHS_GLOBAL_DIR_KEY ? currentRow.value?.trim() || globalDirDisplay : globalDirDisplay;
        const activeProjectDir =
          key === PATHS_PROJECT_DIR_KEY
            ? currentRow.value?.trim() || currentRow.mergedValue?.trim() || projectDirName
            : projectDirName;
        const confirmSpec = confirmDirectoryOverrideChange(
          key,
          reqScope,
          validation.value,
          activeGlobalDir,
          activeProjectDir,
          false,
        );
        if (confirmSpec) {
          captureControlFocus();
          const confirmed = await confirmAction(confirmSpec);
          if (!confirmed || reqSeq !== loadSeq || reqScope !== scope) {
            restoreFocusOnPatch = false;
            return;
          }
        } else {
          captureControlFocus();
        }
        showStatus("", false);
        setBusy(true);
        try {
          const res = await rpc.settingsSet({
            scope: reqScope,
            root,
            ...hostField,
            key,
            value: validation.value,
            ifVersion: version,
          });
          if (reqSeq !== loadSeq || reqScope !== scope) return;
          dirtyDrafts.delete(key);
          const notice = res.notice?.trim() || "";
          if (res.restartRequired) {
            showRestartBanner(notice);
          }
          await refreshRowInPlace({
            key,
            nextVersion: res.version,
            statusText: notice || "Saved",
            ...(notice ? { notifyText: notice } : {}),
            fallbackPatch: (prev) => ({
              ...prev,
              value: isSecret ? "" : validation.value,
              ...(isSecret ? { statusText: "stored securely" } : { definedHere: true }),
            }),
            reqSeq,
            reqScope,
          });
        } catch (e) {
          restoreFocusOnPatch = false;
          setBusy(false);
          const msg = formatError(e);
          showStatus(msg, true);
          callbacks?.onNotify?.(msg, true);
        }
      };

      const clearValue = async (): Promise<void> => {
        const reqSeq = loadSeq;
        const reqScope = scope;
        const activeGlobalDir =
          key === PATHS_GLOBAL_DIR_KEY ? currentRow.value?.trim() || globalDirDisplay : globalDirDisplay;
        const activeProjectDir =
          key === PATHS_PROJECT_DIR_KEY
            ? currentRow.value?.trim() || currentRow.mergedValue?.trim() || projectDirName
            : projectDirName;
        const confirmSpec = confirmDirectoryOverrideChange(
          key,
          reqScope,
          "",
          activeGlobalDir,
          activeProjectDir,
          true,
        );
        if (confirmSpec) {
          captureControlFocus();
          const confirmed = await confirmAction(confirmSpec);
          if (!confirmed || reqSeq !== loadSeq || reqScope !== scope) {
            restoreFocusOnPatch = false;
            return;
          }
        } else {
          captureControlFocus();
        }
        showStatus("", false);
        setBusy(true);
        try {
          const res = await rpc.settingsClear({
            scope: reqScope,
            root,
            ...hostField,
            key,
            ifVersion: version,
          });
          if (reqSeq !== loadSeq || reqScope !== scope) return;
          dirtyDrafts.delete(key);
          const notice = res.notice?.trim() || "";
          if (res.restartRequired) {
            showRestartBanner(notice);
          }
          const defaultStatus = isSecret ? "Cleared" : "Reset";
          await refreshRowInPlace({
            key,
            nextVersion: res.version,
            statusText: notice || defaultStatus,
            ...(notice ? { notifyText: notice } : {}),
            fallbackPatch: (prev) => ({
              ...prev,
              value: "",
              definedHere: false,
              ...(isSecret ? { statusText: "not set" } : {}),
            }),
            reqSeq,
            reqScope,
          });
        } catch (e) {
          restoreFocusOnPatch = false;
          setBusy(false);
          const msg = formatError(e);
          showStatus(msg, true);
          callbacks?.onNotify?.(msg, true);
        }
      };

      let clearOrResetBtn: HTMLButtonElement | undefined;
      const showClearOrReset = isSecret ? secretHasStoredValue(row) : Boolean(row.definedHere);
      if (showClearOrReset) {
        clearOrResetBtn = btn(
          isSecret ? "Clear" : "Reset",
          "btn btn-sm btn-outline-secondary",
          () => {
            void clearValue();
          },
        );
      }

      inp.addEventListener("input", () => {
        showStatus("", false);
        syncDirtyUI();
      });

      inp.addEventListener("keydown", (ev: KeyboardEvent) => {
        if (isIMEComposing(ev)) return;
        if (ev.key === "Enter") {
          ev.preventDefault();
          if (isDirty()) {
            void submitValue();
          }
          return;
        }
        if (ev.key === "Escape") {
          if (!isDirty()) return;
          ev.preventDefault();
          ev.stopPropagation();
          inp.value = baseline;
          dirtyDrafts.delete(key);
          showStatus("", false);
          syncDirtyUI();
        }
      });

      syncDirtyUI();

      const inputRow = el("div", { className: "d-flex gap-1 align-items-center" }, [
        inp,
        saveBtn,
        ...(clearOrResetBtn ? [clearOrResetBtn] : []),
      ]);
      mountControl(inputRow, inp);
    };

    const patch = (nextRow: SettingValueRow): void => {
      currentRow = nextRow;
      renderProvenance(currentRow);
      renderControl(currentRow);
    };

    patch(currentRow);
    rowHandles.set(key, { patch, showStatus });

    const labelChildren: HTMLElement[] = [
      el("label", {
        className: "fw-medium small d-block",
        text: currentRow.label,
        attrs: { for: ctrlId },
      }),
      provenanceWrap,
    ];
    if (currentRow.description) {
      labelChildren.push(
        el("div", { className: "small text-secondary", text: currentRow.description }),
      );
    }

    return el("div", { className: "sag-prov-row align-items-start" }, [
      el("div", { className: "sag-prov-row-info" }, labelChildren),
      el("div", { className: "w-50" }, [controlSlot, statusEl]),
    ]);
  };

  const renderCategories = (): void => {
    clearNode(categoriesHost);
    rowHandles.clear();
    categorySummaryRefs.length = 0;

    const groups = groupSettingsByCategory(rows);
    const trimmedQuery = query.trim();
    const isSearching = trimmedQuery.length > 0;
    let totalMatched = 0;

    for (const group of groups) {
      const matched = filterGeneralSettings(group.rows, query, onlyModified);
      if (matched.length === 0) continue;
      totalMatched += matched.length;

      const modCount = filterGeneralSettings(group.rows, "", true).length;
      const countBadge = el("span", {
        className: "badge text-bg-dark border border-secondary text-secondary",
        text: String(matched.length),
      });
      const modBadge = el("span", {
        className: "badge text-bg-info",
        text: `${modCount} modified`,
      });
      modBadge.hidden = modCount === 0;

      categorySummaryRefs.push({
        category: group.category,
        countBadge,
        modBadge,
      });

      const summaryLeft = el("div", { className: "d-flex align-items-center gap-2" }, [
        el("span", { className: "fw-semibold small", text: group.category }),
        countBadge,
        modBadge,
      ]);

      const summaryChildren: HTMLElement[] = [summaryLeft];
      if (group.category === SECRETS_CATEGORY_NAME && credBackend) {
        summaryChildren.push(
          el("span", {
            className: "badge text-bg-dark border border-secondary text-secondary font-monospace",
            text: `Credential storage: ${credBackend}`,
          }),
        );
      }

      const summary = el("summary", { className: "sag-settings-cat-summary" }, summaryChildren);
      const listEl = el(
        "div",
        { className: "sag-prov-list" },
        matched.map((r) => buildRowElement(r)),
      );

      const details = el("details", { className: "sag-settings-cat-card" }, [summary, listEl]);
      details.open = isSearching ? true : (categoryOpenState.get(group.category) ?? true);
      details.addEventListener("toggle", () => {
        if (!query.trim()) {
          categoryOpenState.set(group.category, details.open);
        }
      });

      categoriesHost.appendChild(details);
    }

    if (totalMatched === 0) {
      if (isSearching) {
        categoriesHost.appendChild(
          el("div", { className: "sag-prov-empty" }, [
            el("div", {
              className: "fw-semibold mb-2",
              text: `No settings match '${trimmedQuery}'`,
            }),
            btn("Clear Search", "btn btn-sm btn-outline-light", () => {
              query = "";
              searchInput.value = "";
              renderCategories();
              searchInput.focus();
            }),
          ]),
        );
      } else if (onlyModified) {
        categoriesHost.appendChild(
          el("div", { className: "sag-prov-empty" }, [
            el("div", {
              className: "fw-semibold mb-2",
              text: `No modified settings in ${scope === "global" ? "Global" : "Project"} scope`,
            }),
            btn("Show All", "btn btn-sm btn-outline-light", () => {
              onlyModified = false;
              syncFilterButtons();
              renderCategories();
            }),
          ]),
        );
      } else {
        categoriesHost.appendChild(
          el("div", { className: "sag-prov-empty" }, [
            el("div", { className: "fw-semibold", text: "No settings available" }),
          ]),
        );
      }
    }
  };

  const loadScope = async (): Promise<void> => {
    const seq = ++loadSeq;
    loadAlertEl.hidden = true;
    loadAlertEl.textContent = "";

    const effHost = effectiveHostId();
    let res: SettingsGetResult;
    let fallbackWarning = "";
    try {
      res = await rpc.settingsGet(scope, root, effHost);
    } catch (e) {
      if (seq !== loadSeq) return;
      if (effHost) {
        scope = "global";
        try {
          res = await rpc.settingsGet("global", "");
          hostId = "";
          root = "";
          fallbackWarning = `Remote host "${effHost}" is offline (${formatError(e)}). Showing local global settings.`;
        } catch (fallbackErr) {
          if (seq !== loadSeq) return;
          loadAlertEl.className = "alert alert-danger py-2 small mb-3";
          loadAlertEl.textContent = formatError(fallbackErr);
          loadAlertEl.hidden = false;
          return;
        }
      } else if (scope === "project") {
        scope = "global";
        try {
          res = await rpc.settingsGet("global", root);
        } catch (fallbackErr) {
          if (seq !== loadSeq) return;
          loadAlertEl.className = "alert alert-danger py-2 small mb-3";
          loadAlertEl.textContent = formatError(fallbackErr);
          loadAlertEl.hidden = false;
          return;
        }
      } else {
        loadAlertEl.className = "alert alert-danger py-2 small mb-3";
        loadAlertEl.textContent = formatError(e);
        loadAlertEl.hidden = false;
        return;
      }
    }

    if (seq !== loadSeq) return;
    version = res.version;
    projectAvailable = res.projectAvailable;
    globalDirDisplay = res.globalDirDisplay?.trim() || DEFAULT_GLOBAL_DIR;
    projectDirName = res.projectDirName?.trim() || DEFAULT_PROJECT_DIR;
    if (res.root && !root && !fallbackWarning) root = res.root;
    if (res.hostId && !hostId && !fallbackWarning) hostId = res.hostId;
    if (!projectAvailable) scope = "global";
    rows = filterRowsForSurface(res.rows, "gui");

    if (fallbackWarning) {
      loadAlertEl.className = "alert alert-warning py-2 small mb-3";
      loadAlertEl.textContent = fallbackWarning;
      loadAlertEl.hidden = false;
    }

    syncScopeButtons();
    syncFilterButtons();
    renderCategories();
  };

  searchInput.addEventListener("input", () => {
    query = searchInput.value;
    renderCategories();
  });

  await loadScope();
}
