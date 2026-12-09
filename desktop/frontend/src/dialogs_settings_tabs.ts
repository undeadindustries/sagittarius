// Unified 8-tab Settings modal shell, tab routing, and parity tab renderers
// (Memory & Constraints, Read-Only Posture, Skills & Agents, Lifecycle Hooks).

import { confirmAction } from "./confirm.ts";
import { btn, clearNode, el, formatError } from "./dom.ts";
import { rpc } from "./rpc.ts";
import type { CatalogGetResult, HooksListResult, MemoryGetResult } from "./types.ts";
import type { DialogName, WorkspaceController } from "./workspace.ts";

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
  subTab?: "modes" | "subagents" | "mcp" | "tools" | "catalog";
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
    case "memory":
      return { tab: "prompts" };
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

export function renderSettingsTabShell(
  body: HTMLElement,
  initialTab: SettingsTabId,
  hasSession: boolean,
  renderTab: (tab: SettingsTabId, content: HTMLElement) => Promise<void> | void,
): void {
  clearNode(body);
  let activeTab: SettingsTabId = initialTab;

  const nav = el("nav", {
    className: "sag-settings-nav",
    attrs: { role: "tablist", "aria-label": "Settings sections" },
  });
  const content = el("div", {
    className: "sag-settings-content",
    attrs: { role: "tabpanel" },
  });

  const navButtons = new Map<SettingsTabId, HTMLButtonElement>();
  // Each selection renders into its own pane. A slow tab that resolves after
  // the user moved on writes into a detached pane instead of the visible one,
  // and tabSeq keeps its late error from replacing the current tab.
  let tabSeq = 0;

  const selectTab = (next: SettingsTabId): void => {
    activeTab = next;
    const seq = ++tabSeq;
    for (const [id, b] of navButtons) {
      const isCur = id === activeTab;
      b.className = isCur ? "sag-settings-tab active" : "sag-settings-tab";
      b.setAttribute("aria-selected", isCur ? "true" : "false");
    }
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
      pending = renderTab(next, pane);
    } catch (err) {
      showError(err);
      return;
    }
    void Promise.resolve(pending).catch(showError);
  };

  for (const t of SETTINGS_TABS) {
    const b = btn(
      t.label,
      t.id === activeTab ? "sag-settings-tab active" : "sag-settings-tab",
      () => selectTab(t.id),
      { role: "tab", "aria-selected": t.id === activeTab ? "true" : "false" },
    );
    navButtons.set(t.id, b);
    nav.appendChild(b);
  }

  body.appendChild(el("div", { className: "sag-settings-layout" }, [nav, content]));
  selectTab(initialTab);
}

/**
 * Renders the live session Read-Only Posture card (/readonly) inside Modes & Subagents.
 */
export async function renderReadOnlyPostureCard(
  container: HTMLElement,
  sessionId: string,
  ws: WorkspaceController,
): Promise<void> {
  const wrap = el("div", { className: "border border-secondary rounded p-2 mb-3 bg-dark" });
  container.appendChild(wrap);

  const load = async (): Promise<void> => {
    clearNode(wrap);
    let data: MemoryGetResult;
    try {
      data = await rpc.memoryGet(sessionId);
    } catch {
      return;
    }
    wrap.appendChild(
      el("div", { className: "d-flex flex-wrap align-items-center justify-content-between gap-2" }, [
        el("div", undefined, [
          el("div", { className: "small fw-semibold", text: "Session Read-Only Posture (/readonly)" }),
          el("div", {
            className: "small text-secondary",
            text: data.readOnly
              ? "Active: file writes and mutating shell commands are blocked for this session."
              : "Off: writes and shell commands follow the active interaction mode.",
          }),
        ]),
        btn(
          data.readOnly ? "Read-Only: ON" : "Read-Only: OFF",
          data.readOnly ? "btn btn-sm btn-warning" : "btn btn-sm btn-outline-secondary",
          () => {
            void rpc
              .memoryMutate({ sessionId, action: "setReadOnly", readOnly: !data.readOnly })
              .then(() => ws.refreshActiveSessionSnapshot())
              .then(() => load());
          },
        ),
      ]),
    );
  };

  await load();
}

/**
 * Renders MEMORY.md CRUD, usage meters, compaction preview/apply, and Standing
 * Session Constraints (/constraints) inside the Prompts & Memory tab.
 */
export async function renderMemoryAndConstraintsSection(
  container: HTMLElement,
  sessionId: string,
  ws: WorkspaceController,
): Promise<void> {
  const sec = el("section", { className: "mt-4 pt-3 border-top border-secondary" });
  container.appendChild(sec);

  let addScope: "global" | "project" = "global";
  let pendingCompactPreview = "";

  const load = async (flash = "", isErr = false): Promise<void> => {
    clearNode(sec);
    let data: MemoryGetResult;
    try {
      data = await rpc.memoryGet(sessionId);
    } catch (e) {
      sec.appendChild(el("div", { className: "alert alert-danger small", text: formatError(e) }));
      return;
    }
    if (!data.projectAvailable) addScope = "global";

    sec.appendChild(
      el("div", { className: "d-flex flex-wrap justify-content-between align-items-center gap-2 mb-2" }, [
        el("h3", { className: "h6 text-info mb-0", text: "Memory (MEMORY.md)" }),
        el("div", { className: "d-flex gap-1" }, [
          btn("Preview Compact", "btn btn-sm btn-outline-warning", () => {
            void rpc
              .memoryMutate({ sessionId, action: "compactPreview", scope: addScope })
              .then((r) => {
                pendingCompactPreview = r.info ?? "";
                return load("Compaction preview ready below. Review and Apply or Discard.");
              })
              .catch((e) => load(formatError(e), true));
          }),
          btn("Reload", "btn btn-sm btn-outline-info", () => {
            void rpc
              .memoryMutate({ sessionId, action: "reload" })
              .then((r) => {
                void ws.refreshActiveSessionSnapshot();
                return load(r.info || "Reloaded memory.");
              })
              .catch((e) => load(formatError(e), true));
          }),
        ]),
      ]),
    );

    if (flash) {
      sec.appendChild(
        el("div", {
          className: isErr ? "alert alert-danger py-2 small" : "alert alert-info py-2 small",
          text: flash,
        }),
      );
    }

    // Usage bars.
    if (data.usage && data.usage.length > 0) {
      const usageRow = el("div", { className: "d-flex flex-wrap gap-2 mb-2" });
      for (const u of data.usage) {
        const capText = u.maxRunes > 0 ? `${u.runes} / ${u.maxRunes} runes` : `${u.runes} runes (unlimited)`;
        const over = u.maxRunes > 0 && u.runes >= u.maxRunes;
        usageRow.appendChild(
          el("span", {
            className: over
              ? "badge text-bg-danger font-monospace"
              : "badge text-bg-dark border border-secondary font-monospace",
            text: `${u.scope}: ${capText}`,
            attrs: { title: u.path },
          }),
        );
      }
      sec.appendChild(usageRow);
    }

    // Pending compaction preview box.
    if (pendingCompactPreview) {
      sec.appendChild(
        el("div", { className: "border border-warning rounded p-2 mb-3 bg-dark" }, [
          el("div", { className: "small fw-semibold text-warning mb-1", text: "Proposed Compaction" }),
          el("pre", {
            className: "small font-monospace bg-black p-2 rounded overflow-auto mb-2 sag-scroll-12rem",
            text: pendingCompactPreview,
          }),
          el("div", { className: "d-flex gap-2" }, [
            btn("Apply Compaction", "btn btn-sm btn-success", () => {
              void rpc
                .memoryMutate({ sessionId, action: "compactApply" })
                .then((r) => {
                  pendingCompactPreview = "";
                  void ws.refreshActiveSessionSnapshot();
                  return load(r.info || "Applied memory compaction.");
                })
                .catch((e) => load(formatError(e), true));
            }),
            btn("Discard", "btn btn-sm btn-outline-secondary", () => {
              void rpc
                .memoryMutate({ sessionId, action: "compactAbort" })
                .then(() => {
                  pendingCompactPreview = "";
                  return load("Discarded compaction proposal.");
                })
                .catch((e) => load(formatError(e), true));
            }),
          ]),
        ]),
      );
    }

    // Add memory form.
    const memInput = el("input", {
      className: "form-control form-control-sm bg-black text-light border-secondary",
      attrs: { type: "text", placeholder: "Add a persistent memory fact..." },
    });
    const scopeSel = el(
      "select",
      { className: "form-select form-select-sm bg-black text-light border-secondary sag-maxw-7_5rem" },
      [
        el("option", { text: "Global", attrs: { value: "global", ...(addScope === "global" ? { selected: "selected" } : {}) } }),
        ...(data.projectAvailable
          ? [el("option", { text: "Project", attrs: { value: "project", ...(addScope === "project" ? { selected: "selected" } : {}) } })]
          : []),
      ],
    );
    scopeSel.addEventListener("change", () => {
      addScope = scopeSel.value === "project" ? "project" : "global";
    });
    const submitMem = (): void => {
      const text = memInput.value.trim();
      if (!text) return;
      void rpc
        .memoryMutate({ sessionId, action: "add", scope: addScope, text })
        .then((r) => {
          void ws.refreshActiveSessionSnapshot();
          return load(r.info || "Saved memory.");
        })
        .catch((e) => load(formatError(e), true));
    };
    memInput.addEventListener("keydown", (ev) => {
      if (ev.key === "Enter") {
        ev.preventDefault();
        submitMem();
      }
    });
    sec.appendChild(
      el("div", { className: "d-flex gap-2 mb-2" }, [
        scopeSel,
        memInput,
        btn("Add", "btn btn-sm btn-primary text-nowrap", submitMem),
      ]),
    );

    // Entries list.
    const list = el("div", { className: "list-group mb-4" });
    if (data.entries.length === 0) {
      list.appendChild(
        el("div", { className: "small text-secondary p-2", text: "No saved memories yet." }),
      );
    } else {
      for (const entry of data.entries) {
        list.appendChild(
          el("div", { className: "list-group-item bg-dark text-light border-secondary d-flex justify-content-between align-items-start gap-2 py-1" }, [
            el("div", { className: "min-w-0" }, [
              el("span", { className: "badge text-bg-secondary me-1", text: `#${entry.index}` }),
              el("span", { className: "badge text-bg-dark border border-secondary me-2", text: entry.scope }),
              ...(entry.date
                ? [el("span", { className: "small text-secondary me-2 font-monospace", text: entry.date })]
                : []),
              el("span", { className: "small", text: entry.text }),
            ]),
            btn("Remove", "btn btn-sm btn-outline-danger py-0 text-nowrap", () => {
              void rpc
                .memoryMutate({ sessionId, action: "remove", index: entry.index })
                .then((r) => {
                  void ws.refreshActiveSessionSnapshot();
                  return load(r.info || "Removed memory.");
                })
                .catch((e) => load(formatError(e), true));
            }),
          ]),
        );
      }
    }
    sec.appendChild(list);

    // Standing Session Constraints (/constraints).
    sec.appendChild(
      el("div", { className: "d-flex justify-content-between align-items-center mb-2" }, [
        el("h3", { className: "h6 text-info mb-0", text: "Standing Session Constraints (/constraints)" }),
        ...(data.constraints && data.constraints.length > 0
          ? [
              btn("Clear All", "btn btn-sm btn-outline-danger py-0", () => {
                void confirmAction({
                  title: "Clear standing constraints",
                  body: "Remove all standing session constraints?",
                  confirmLabel: "Clear All",
                  danger: true,
                }).then((ok) => {
                  if (!ok) return;
                  return rpc
                    .memoryMutate({ sessionId, action: "constraintsClear" })
                    .then((r) => load(r.info || "Cleared constraints."))
                    .catch((e) => load(formatError(e), true));
                });
              }),
            ]
          : []),
      ]),
    );

    const cInp = el("input", {
      className: "form-control form-control-sm bg-black text-light border-secondary",
      attrs: { type: "text", placeholder: "Add a standing constraint for this session (survives compression)..." },
    });
    const addConstraint = (): void => {
      const text = cInp.value.trim();
      if (!text) return;
      void rpc
        .memoryMutate({ sessionId, action: "constraintAdd", text })
        .then((r) => load(r.info || "Added constraint."))
        .catch((e) => load(formatError(e), true));
    };
    cInp.addEventListener("keydown", (ev) => {
      if (ev.key === "Enter") {
        ev.preventDefault();
        addConstraint();
      }
    });
    sec.appendChild(
      el("div", { className: "d-flex gap-2 mb-2" }, [
        cInp,
        btn("Add Constraint", "btn btn-sm btn-outline-primary text-nowrap", addConstraint),
      ]),
    );

    const cList = el("div", { className: "list-group" });
    if (!data.constraints || data.constraints.length === 0) {
      cList.appendChild(
        el("div", { className: "small text-secondary p-2", text: "No standing constraints set for this session." }),
      );
    } else {
      for (const c of data.constraints) {
        cList.appendChild(
          el("div", { className: "list-group-item bg-dark text-light border-secondary py-1 small", text: c }),
        );
      }
    }
    sec.appendChild(cList);
  };

  await load();
}

/**
 * Renders the Skills & Local Agents catalog (/skills, /agents) inside MCP & Tools.
 */
export async function renderSkillsAndAgentsBody(
  container: HTMLElement,
  sessionId: string,
  ws: WorkspaceController,
): Promise<void> {
  const load = async (flash = "", isErr = false): Promise<void> => {
    clearNode(container);
    let data: CatalogGetResult;
    try {
      data = await rpc.catalogGet(sessionId);
    } catch (e) {
      container.appendChild(el("div", { className: "alert alert-danger small", text: formatError(e) }));
      return;
    }

    if (flash) {
      container.appendChild(
        el("div", {
          className: isErr ? "alert alert-danger py-2 small" : "alert alert-info py-2 small",
          text: flash,
        }),
      );
    }

    container.appendChild(
      el("div", { className: "d-flex flex-wrap gap-2 mb-3" }, [
        btn("Reload Skills", "btn btn-sm btn-outline-info", () => {
          void rpc
            .catalogReload(sessionId, "skills")
            .then((r) => {
              void ws.refreshActiveSessionSnapshot();
              return load(r.info || "Reloaded skills.");
            })
            .catch((e) => load(formatError(e), true));
        }),
        btn("Reload Agents", "btn btn-sm btn-outline-info", () => {
          void rpc
            .catalogReload(sessionId, "agents")
            .then((r) => load(r.info || "Reloaded local agents."))
            .catch((e) => load(formatError(e), true));
        }),
      ]),
    );

    container.appendChild(
      el("h3", {
        className: "h6 text-info mb-2",
        text: `Skills (${data.skills.length})${data.skillsEnabled ? "" : " - disabled in settings"}`,
      }),
    );
    const skList = el("div", { className: "list-group mb-3" });
    if (data.skills.length === 0) {
      skList.appendChild(el("div", { className: "small text-secondary p-2", text: "No skills discovered." }));
    } else {
      for (const sk of data.skills) {
        skList.appendChild(
          el("div", { className: "list-group-item bg-dark text-light border-secondary py-1" }, [
            el("div", { className: "d-flex flex-wrap align-items-center gap-1" }, [
              el("code", { className: "small text-light", text: sk.name }),
              ...(sk.projectScoped ? [el("span", { className: "badge text-bg-info", text: "project" })] : []),
              ...(sk.isBuiltin ? [el("span", { className: "badge text-bg-secondary", text: "built-in" })] : []),
              ...(sk.disabled ? [el("span", { className: "badge text-bg-warning", text: "disabled" })] : []),
            ]),
            ...(sk.description
              ? [el("div", { className: "small text-secondary", text: sk.description })]
              : []),
            ...(sk.location
              ? [el("div", { className: "small text-secondary font-monospace text-truncate", text: sk.location })]
              : []),
          ]),
        );
      }
    }
    container.appendChild(skList);

    container.appendChild(el("h3", { className: "h6 text-info mb-2", text: `Local Agents (${data.agents.length})` }));
    const agList = el("div", { className: "list-group" });
    if (data.agents.length === 0) {
      agList.appendChild(el("div", { className: "small text-secondary p-2", text: "No local agent definitions discovered." }));
    } else {
      for (const ag of data.agents) {
        agList.appendChild(
          el("div", { className: "list-group-item bg-dark text-light border-secondary py-1" }, [
            el("div", { className: "d-flex flex-wrap align-items-center gap-1" }, [
              el("code", { className: "small text-light", text: ag.name }),
              ...(ag.displayName && ag.displayName !== ag.name
                ? [el("span", { className: "small fw-semibold", text: ag.displayName })]
                : []),
              ...(ag.kind ? [el("span", { className: "badge text-bg-secondary", text: ag.kind })] : []),
            ]),
            ...(ag.description
              ? [el("div", { className: "small text-secondary", text: ag.description })]
              : []),
          ]),
        );
      }
    }
    container.appendChild(agList);
  };

  await load();
}

/**
 * Renders the Lifecycle Hooks tab (/hooks) with global toggle, trust controls,
 * per-hook enable/disable, reload, and inline test output.
 */
export async function renderHooksTabBody(
  container: HTMLElement,
  sessionId: string,
): Promise<void> {
  let lastTestOutput = "";

  const load = async (flash = "", isErr = false): Promise<void> => {
    clearNode(container);
    let data: HooksListResult;
    try {
      data = await rpc.hooksList(sessionId);
    } catch (e) {
      container.appendChild(el("div", { className: "alert alert-danger small", text: formatError(e) }));
      return;
    }

    if (flash) {
      container.appendChild(
        el("div", {
          className: isErr ? "alert alert-danger py-2 small" : "alert alert-info py-2 small",
          text: flash,
        }),
      );
    }

    const hasUntrusted = data.hooks.some((h) => !h.trusted);
    container.appendChild(
      el("div", { className: "d-flex flex-wrap justify-content-between align-items-center gap-2 mb-3" }, [
        el("div", { className: "d-flex align-items-center gap-2" }, [
          el("span", { className: "small fw-semibold", text: "Lifecycle Hooks:" }),
          btn(
            data.globalEnabled ? "Global: Enabled" : "Global: Disabled",
            data.globalEnabled ? "btn btn-sm btn-success" : "btn btn-sm btn-outline-secondary",
            () => {
              void rpc
                .hooksMutate({ sessionId, action: data.globalEnabled ? "disableAll" : "enableAll" })
                .then((r) => load(r.info || "Updated global hooks state."))
                .catch((e) => load(formatError(e), true));
            },
          ),
        ]),
        el("div", { className: "d-flex gap-1" }, [
          ...(hasUntrusted
            ? [
                btn("Trust All Project Hooks", "btn btn-sm btn-outline-warning", () => {
                  void confirmAction({
                    title: "Trust all project hooks",
                    body: "Trust every project-defined hook in this workspace so it can execute shell commands?",
                    confirmLabel: "Trust All",
                  }).then((ok) => {
                    if (!ok) return;
                    return rpc
                      .hooksMutate({ sessionId, action: "trustAll" })
                      .then((r) => load(r.info || "Trusted all project hooks."))
                      .catch((e) => load(formatError(e), true));
                  });
                }),
              ]
            : []),
          btn("Reload Hooks", "btn btn-sm btn-outline-info", () => {
            void rpc
              .hooksMutate({ sessionId, action: "reload" })
              .then((r) => load(r.info || "Reloaded hooks."))
              .catch((e) => load(formatError(e), true));
          }),
        ]),
      ]),
    );

    if (lastTestOutput) {
      container.appendChild(
        el("div", { className: "border border-secondary rounded p-2 mb-3 bg-dark" }, [
          el("div", { className: "d-flex justify-content-between align-items-center mb-1" }, [
            el("span", { className: "small fw-semibold text-info", text: "Last Hook Test Output" }),
            btn("Dismiss", "btn btn-sm btn-link text-secondary py-0", () => {
              lastTestOutput = "";
              void load();
            }),
          ]),
          el("pre", {
            className: "small font-monospace bg-black p-2 rounded mb-0 overflow-auto sag-scroll-10rem",
            text: lastTestOutput,
          }),
        ]),
      );
    }

    const list = el("div", { className: "list-group" });
    if (data.hooks.length === 0) {
      list.appendChild(
        el("div", {
          className: "small text-secondary p-2",
          text: "No lifecycle hooks configured in global or project settings.json.",
        }),
      );
    } else {
      for (const h of data.hooks) {
        const hookName = h.name || h.command;
        list.appendChild(
          el(
            "div",
            {
              className:
                "list-group-item bg-dark text-light border-secondary d-flex flex-wrap justify-content-between align-items-start gap-2",
            },
            [
              el("div", { className: "min-w-0" }, [
                el("div", { className: "d-flex flex-wrap align-items-center gap-1 mb-1" }, [
                  el("span", { className: "fw-semibold small", text: hookName }),
                  el("span", { className: "badge text-bg-secondary", text: h.event }),
                  ...(h.matcher ? [el("code", { className: "small text-info", text: h.matcher })] : []),
                  el("span", { className: "badge text-bg-dark border border-secondary", text: h.source }),
                  ...(h.runsOn ? [el("span", { className: "badge text-bg-dark border border-secondary", text: `runsOn:${h.runsOn}` })] : []),
                  ...(!h.trusted ? [el("span", { className: "badge text-bg-warning", text: "Untrusted" })] : []),
                ]),
                el("div", { className: "small text-secondary font-monospace text-truncate", text: h.command }),
                ...(h.description ? [el("div", { className: "small text-secondary", text: h.description })] : []),
              ]),
              el("div", { className: "d-flex flex-wrap gap-1" }, [
                ...(!h.trusted
                  ? [
                      btn("Trust", "btn btn-sm btn-outline-warning py-0", () => {
                        void rpc
                          .hooksMutate({ sessionId, action: "trust", name: hookName })
                          .then((r) => load(r.info || `Trusted ${hookName}.`))
                          .catch((e) => load(formatError(e), true));
                      }),
                    ]
                  : []),
                btn(
                  h.enabled ? "Disable" : "Enable",
                  h.enabled ? "btn btn-sm btn-outline-secondary py-0" : "btn btn-sm btn-outline-success py-0",
                  () => {
                    void rpc
                      .hooksMutate({ sessionId, action: h.enabled ? "disable" : "enable", name: hookName })
                      .then((r) => load(r.info || `Updated ${hookName}.`))
                      .catch((e) => load(formatError(e), true));
                  },
                ),
                btn("Test", "btn btn-sm btn-outline-info py-0", () => {
                  void rpc
                    .hooksMutate({ sessionId, action: "test", name: hookName })
                    .then((r) => {
                      lastTestOutput = r.info || "(no output)";
                      return load(`Tested hook ${hookName}.`);
                    })
                    .catch((e) => load(formatError(e), true));
                }),
              ]),
            ],
          ),
        );
      }
    }
    container.appendChild(list);
  };

  await load();
}
