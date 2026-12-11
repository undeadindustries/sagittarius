// Unified 8-tab Settings modal shell and tab routing.

import { confirmAction } from "./confirm.ts";
import { btn, clearNode, el, formatError } from "./dom.ts";
import type { DialogName } from "./workspace.ts";

export type SettingsTabId =
  | "general"
  | "providers"
  | "models"
  | "modes"
  | "prompts"
  | "mcp"
  | "hooks"
  | "ssh";

export interface SettingsTabMeta {
  id: SettingsTabId;
  label: string;
  requiresSession: boolean;
}

export const SETTINGS_TABS: readonly SettingsTabMeta[] = [
  { id: "general", label: "General", requiresSession: false },
  { id: "providers", label: "Providers", requiresSession: true },
  { id: "models", label: "Models", requiresSession: true },
  { id: "modes", label: "Modes & Subagents", requiresSession: true },
  { id: "prompts", label: "Prompts & Memory", requiresSession: true },
  { id: "mcp", label: "MCP & Tools", requiresSession: true },
  { id: "hooks", label: "Hooks", requiresSession: true },
  { id: "ssh", label: "SSH Hosts", requiresSession: false },
];

export interface SettingsTabTarget {
  tab: SettingsTabId;
  subTab?: "modes" | "subagents" | "prompts" | "memory" | "mcp" | "tools" | "skills";
}

export interface SettingsTabShellHandle {
  selectTab: (next: SettingsTabId) => Promise<boolean>;
  registerUnsavedGuard: (fn: (() => boolean) | null) => void;
  canClose: () => Promise<boolean>;
}

const SETTINGS_TABPANEL_ID = "sag-settings-tabpanel";

function tabButtonId(id: SettingsTabId): string {
  return `sag-settings-tab-${id}`;
}

/**
 * Maps a DialogName to its unified Settings modal tab (and optional sub-tab),
 * or returns null for non-settings dialogs (e.g. command-palette, model-picker).
 */
export function dialogNameToSettingsTab(name: DialogName): SettingsTabTarget | null {
  switch (name) {
    case "settings":
      return { tab: "general" };
    case "providers":
      return { tab: "providers" };
    case "models":
      return { tab: "models" };
    case "modes":
      return { tab: "modes", subTab: "modes" };
    case "subagents":
      return { tab: "modes", subTab: "subagents" };
    case "prompts":
      return { tab: "prompts", subTab: "prompts" };
    case "memory":
      return { tab: "prompts", subTab: "memory" };
    case "mcp":
      return { tab: "mcp", subTab: "mcp" };
    case "tools":
      return { tab: "mcp", subTab: "tools" };
    case "hooks":
      return { tab: "hooks" };
    case "remote-hosts":
      return { tab: "ssh" };
    default:
      return null;
  }
}

/**
 * Renders the left-rail Settings tab shell with WAI-ARIA tablist keyboard
 * navigation, session-gated visual muting, and an unsaved-edits guard for
 * tab switches and modal close.
 */
export function renderSettingsTabShell(
  body: HTMLElement,
  initialTab: SettingsTabId,
  hasSession: boolean,
  renderTab: (
    tab: SettingsTabId,
    content: HTMLElement,
    shell: SettingsTabShellHandle,
  ) => Promise<void> | void,
): SettingsTabShellHandle {
  clearNode(body);
  let activeTab: SettingsTabId = initialTab;
  let hasRenderedInitial = false;
  let unsavedGuard: (() => boolean) | null = null;
  let confirming = false;

  const nav = el("nav", {
    className: "sag-settings-nav",
    attrs: {
      role: "tablist",
      "aria-label": "Settings sections",
      "aria-orientation": "vertical",
    },
  });
  const content = el("div", {
    id: SETTINGS_TABPANEL_ID,
    className: "sag-settings-content",
    attrs: {
      role: "tabpanel",
      "aria-labelledby": tabButtonId(initialTab),
    },
  });

  const navButtons = new Map<SettingsTabId, HTMLButtonElement>();
  const gatedTabs = new Set<SettingsTabId>(
    SETTINGS_TABS.filter((t) => t.requiresSession && !hasSession).map((t) => t.id),
  );
  // Each selection renders into its own pane. A slow tab that resolves after
  // the user moved on writes into a detached pane instead of the visible one,
  // and tabSeq keeps its late error from replacing the current tab.
  let tabSeq = 0;

  const buttonClass = (id: SettingsTabId, isCur: boolean): string => {
    const parts = ["sag-settings-tab"];
    if (isCur) parts.push("active");
    if (gatedTabs.has(id)) parts.push("is-session-gated");
    return parts.join(" ");
  };

  const confirmDiscardIfNeeded = async (): Promise<boolean> => {
    if (!unsavedGuard || !unsavedGuard()) return true;
    if (confirming) return false;
    confirming = true;
    try {
      const ok = await confirmAction({
        title: "Discard unsaved changes?",
        body: "You have unsaved edits in this section. Leave without saving?",
        confirmLabel: "Discard",
        danger: true,
      });
      if (ok) {
        unsavedGuard = null;
      }
      return ok;
    } finally {
      confirming = false;
    }
  };

  const renderActiveTab = (next: SettingsTabId): void => {
    activeTab = next;
    hasRenderedInitial = true;
    unsavedGuard = null;
    const seq = ++tabSeq;

    for (const [id, b] of navButtons) {
      const isCur = id === activeTab;
      b.className = buttonClass(id, isCur);
      b.setAttribute("aria-selected", isCur ? "true" : "false");
      b.setAttribute("tabindex", isCur ? "0" : "-1");
    }
    content.setAttribute("aria-labelledby", tabButtonId(activeTab));

    clearNode(content);
    const pane = el("div");
    content.appendChild(pane);
    const meta = SETTINGS_TABS.find((t) => t.id === next);
    if (meta?.requiresSession && !hasSession) {
      pane.appendChild(
        el("div", {
          className: "alert alert-warning small mb-0",
          text: "Open a project session first to configure this section.",
        }),
      );
      return;
    }
    pane.appendChild(el("div", { className: "text-secondary small py-2", text: "Loading..." }));
    const showError = (err: unknown): void => {
      console.error(`settings: rendering tab "${next}" failed`, err);
      if (seq !== tabSeq) return;
      clearNode(pane);
      pane.appendChild(
        el("div", {
          className: "alert alert-danger small mb-0",
          attrs: { role: "alert" },
          text: `Could not load this section: ${formatError(err)}`,
        }),
      );
    };
    let pending: Promise<void> | void;
    try {
      pending = renderTab(next, pane, handle);
    } catch (err) {
      showError(err);
      return;
    }
    void Promise.resolve(pending).catch(showError);
  };

  const selectTab = async (next: SettingsTabId): Promise<boolean> => {
    if (hasRenderedInitial && next === activeTab) return true;
    if (hasRenderedInitial) {
      const ok = await confirmDiscardIfNeeded();
      if (!ok) return false;
    }
    renderActiveTab(next);
    return true;
  };

  const handle: SettingsTabShellHandle = {
    selectTab,
    registerUnsavedGuard: (fn) => {
      unsavedGuard = fn;
    },
    canClose: confirmDiscardIfNeeded,
  };

  for (let i = 0; i < SETTINGS_TABS.length; i++) {
    const t = SETTINGS_TABS[i];
    if (!t) continue;
    const isCur = t.id === activeTab;
    const isGated = gatedTabs.has(t.id);
    const attrs: Record<string, string> = {
      id: tabButtonId(t.id),
      role: "tab",
      "aria-selected": isCur ? "true" : "false",
      "aria-controls": SETTINGS_TABPANEL_ID,
      tabindex: isCur ? "0" : "-1",
    };
    if (isGated) {
      attrs.title = "Open a project session first";
    }
    const b = btn(
      t.label,
      buttonClass(t.id, isCur),
      () => {
        void selectTab(t.id);
      },
      attrs,
    );
    b.addEventListener("keydown", (ev) => {
      let targetIdx = -1;
      if (ev.key === "ArrowDown") {
        targetIdx = (i + 1) % SETTINGS_TABS.length;
      } else if (ev.key === "ArrowUp") {
        targetIdx = (i - 1 + SETTINGS_TABS.length) % SETTINGS_TABS.length;
      } else if (ev.key === "Home") {
        targetIdx = 0;
      } else if (ev.key === "End") {
        targetIdx = SETTINGS_TABS.length - 1;
      } else {
        return;
      }
      ev.preventDefault();
      const targetMeta = SETTINGS_TABS[targetIdx];
      if (!targetMeta) return;
      void selectTab(targetMeta.id).then((switched) => {
        const focusId = switched ? targetMeta.id : activeTab;
        navButtons.get(focusId)?.focus();
      });
    });
    navButtons.set(t.id, b);
    nav.appendChild(b);
  }

  body.appendChild(el("div", { className: "sag-settings-layout" }, [nav, content]));
  renderActiveTab(initialTab);
  return handle;
}
