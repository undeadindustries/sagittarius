import { confirmAction, promptInput } from "./confirm.ts";
import {
  renderOnboardingBody,
  renderProvidersBody,
  renderScopeBar,
} from "./dialogs_providers.ts";
import {
  dialogNameToSettingsTab,
  renderHooksTabBody,
  renderMemoryAndConstraintsSection,
  renderReadOnlyPostureCard,
  renderSettingsTabShell,
  renderSkillsAndAgentsBody,
  type SettingsTabTarget,
} from "./dialogs_settings_tabs.ts";
import {
  ADD_SSH_HOST_VALUE,
  addSshHostOption,
  remotePathSource,
  renderInlineAddHostForm,
  renderInlineRemoteFolderPicker,
  renderRemoteBrowseBody,
  renderRemoteHostsBody,
} from "./dialogs_remote.ts";
import { btn, clearNode, el, formatError, shortPath } from "./dom.ts";
import {
  formatProviderModelLabel,
  projectWorkspaceKey,
  sortActiveModels,
} from "./format.ts";
import {
  attachPathAutocomplete,
  expandLeadingTilde,
  LOCAL_DEBOUNCE_MS,
  splitPathForCompletion,
  type PathSource,
} from "./path_autocomplete.ts";
import { rpc } from "./rpc.ts";
import {
  matchSlashOp,
  operationNeedsArgs,
  shouldBypassPaletteSelection,
} from "./slashops.ts";
import { clientIsMac, primaryShortcutLabel } from "./shortcuts.ts";
import type {
  ActiveModelItem,
  BgProcItem,
  CheckpointSummary,
  MCPServerForm,
  ModeModelChoice,
  SessionSummary,
} from "./types.ts";
import type { DialogName, WorkspaceController } from "./workspace.ts";

const PER_MODEL_KEYS = [
  "temperature",
  "contextLimit",
  "reasoningEffort",
  "reasoningHistory",
  "showThinking",
  "thinkingBudgetTokens",
  "hardThinkingBudget",
] as const;

const QUICK_PICK_REASONING_EFFORTS = ["minimal", "low", "medium", "high"] as const;
const ROUTE_MODEL_FILTER_THRESHOLD = 20;
const MAX_CUSTOM_PROMPT_BYTES = 32_768;
const BG_PROC_POLL_INTERVAL_MS = 2_000;
const CHECKPOINT_TAG_MAX_CHARS = 80;
const UTF8_ENCODER = new TextEncoder();

/**
 * Updates active highlight classes and ARIA state on a keyboard-navigable
 * Bootstrap dark list-group without relying on solid-blue `.active` alone.
 */
function syncActiveListItem(
  items: readonly { el: HTMLElement }[],
  activeIndex: number,
  scrollIntoView = false,
): void {
  for (let i = 0; i < items.length; i++) {
    const entry = items[i];
    if (!entry) continue;
    const isActive = i === activeIndex;
    entry.el.classList.toggle("active", isActive);
    entry.el.classList.toggle("bg-primary", isActive);
    entry.el.classList.toggle("bg-opacity-25", isActive);
    entry.el.classList.toggle("border-info", isActive);
    entry.el.classList.toggle("bg-dark", !isActive);
    entry.el.classList.toggle("border-secondary", !isActive);
    entry.el.setAttribute("aria-selected", isActive ? "true" : "false");
    if (isActive && scrollIntoView) {
      entry.el.scrollIntoView({ block: "nearest" });
    }
  }
}

/**
 * Formats an RFC3339 background process start timestamp into local HH:MM:SS,
 * appending live elapsed duration while the process is still running.
 */
function formatBgStartedAt(iso: string, status: string, nowMs = Date.now()): string {
  const parsed = Date.parse(iso);
  if (Number.isNaN(parsed)) return iso;
  const d = new Date(parsed);
  const hh = String(d.getHours()).padStart(2, "0");
  const mm = String(d.getMinutes()).padStart(2, "0");
  const ss = String(d.getSeconds()).padStart(2, "0");
  const clock = `${hh}:${mm}:${ss}`;
  if (status !== "running") {
    return `started ${clock}`;
  }
  const elapsedSec = Math.max(0, Math.floor((nowMs - parsed) / 1000));
  let elapsed: string;
  if (elapsedSec < 60) {
    elapsed = `${elapsedSec}s`;
  } else if (elapsedSec < 3600) {
    elapsed = `${Math.floor(elapsedSec / 60)}m ${elapsedSec % 60}s`;
  } else {
    elapsed = `${Math.floor(elapsedSec / 3600)}h ${Math.floor((elapsedSec % 3600) / 60)}m`;
  }
  return `started ${clock} (${elapsed} elapsed)`;
}

export class DialogController {
  private readonly dialogEl: HTMLDialogElement;
  private readonly titleEl: HTMLElement;
  private readonly bodyEl: HTMLElement;
  private workspace: WorkspaceController | null = null;

  constructor() {
    this.titleEl = el("h2", { id: "sag-modal-title", className: "h6 mb-0 fw-semibold" });
    this.bodyEl = el("div", { className: "sag-dialog-body" });

    const header = el(
      "div",
      {
        className:
          "d-flex align-items-center justify-content-between px-3 py-2 border-bottom border-secondary",
      },
      [
        this.titleEl,
        btn(
          "Close (Esc)",
          "btn btn-sm btn-outline-secondary py-0",
          () => this.close(),
          { "aria-label": "Close dialog" },
        ),
      ],
    );

    this.dialogEl = el(
      "dialog",
      {
        className: "sag-dialog shadow-lg",
        attrs: { "aria-labelledby": "sag-modal-title" },
      },
      [header, this.bodyEl],
    );
    document.body.appendChild(this.dialogEl);
  }

  public bindWorkspace(ws: WorkspaceController): void {
    this.workspace = ws;
  }

  public close(): void {
    if (this.dialogEl.open) {
      this.dialogEl.close();
    }
  }

  public open(name: DialogName): void {
    const ws = this.workspace;
    if (!ws) return;

    clearNode(this.bodyEl);
    this.bodyEl.appendChild(
      el("div", { className: "text-secondary small py-2", text: "Loading..." }),
    );
    if (!this.dialogEl.open) {
      this.dialogEl.showModal();
    }

    const cur = ws.getActiveSession();
    const sid = cur?.handle.sessionId ?? "";

    const requireSession = (): boolean => {
      if (!sid) {
        clearNode(this.bodyEl);
        this.bodyEl.appendChild(
          el("div", {
            className: "alert alert-warning small mb-0",
            text: "Open a project session first.",
          }),
        );
        return false;
      }
      return true;
    };

    const settingsTarget = dialogNameToSettingsTab(name);
    this.dialogEl.classList.toggle("sag-dialog-wide", settingsTarget !== null);

    if (settingsTarget) {
      this.titleEl.textContent = "Settings";
      this.renderUnifiedSettings(ws, sid, settingsTarget);
      return;
    }

    switch (name) {
      case "command-palette":
        this.titleEl.textContent = "Command Palette";
        this.renderCommandPalette(ws);
        break;
      case "onboarding":
        this.titleEl.textContent = "First-Run Provider Setup";
        if (requireSession()) {
          void renderOnboardingBody(this.bodyEl, sid, ws, () => this.close());
        }
        break;
      case "model-picker":
        this.titleEl.textContent = "Switch Active Model";
        if (requireSession()) {
          void this.renderModelPicker(sid, ws);
        }
        break;
      case "bgproc":
        this.titleEl.textContent = "Background Processes";
        if (requireSession()) {
          void this.renderBgProc(sid);
        }
        break;
      case "sessions":
        this.titleEl.textContent = "Resume or Switch Session";
        void this.renderSessions(ws);
        break;
      case "new-project":
        this.titleEl.textContent = "Create New Workspace";
        this.renderNewProject(ws);
        break;
      case "remote-browse":
        this.titleEl.textContent = "Open Remote Project (SSH)";
        void renderRemoteBrowseBody(
          this.bodyEl,
          ws,
          ws.getPendingBrowseHostId(),
          () => this.close(),
          ws.consumePendingBrowseTemporary(),
        );
        break;
    }
  }

  private renderUnifiedSettings(
    ws: WorkspaceController,
    sid: string,
    target: SettingsTabTarget,
  ): void {
    let modesSubTab: "modes" | "subagents" =
      target.subTab === "subagents" ? "subagents" : "modes";
    let mcpSubTab: "mcp" | "tools" | "catalog" =
      target.subTab === "tools"
        ? "tools"
        : target.subTab === "catalog"
          ? "catalog"
          : "mcp";

    renderSettingsTabShell(this.bodyEl, target.tab, Boolean(sid), (tab, content) => {
      switch (tab) {
        case "general":
          return this.renderSettings(content, ws);
        case "providers":
          return renderProvidersBody(content, sid, ws);
        case "models":
          return this.renderModelsSettings(content, sid);
        case "modes":
          return this.renderModesAndSubagents(content, sid, ws, modesSubTab);
        case "prompts":
          return this.renderPrompts(content, sid, ws);
        case "mcp":
          return this.renderMCPAndToolsTab(content, sid, ws, mcpSubTab, (next) => {
            mcpSubTab = next;
          });
        case "hooks":
          return renderHooksTabBody(content, sid);
        case "ssh":
          return renderRemoteHostsBody(content, ws, (hostId) => {
            ws.openRemoteBrowseDialog(hostId);
          });
      }
    });
  }

  private async renderMCPAndToolsTab(
    container: HTMLElement,
    sessionId: string,
    ws: WorkspaceController,
    initialSub: "mcp" | "tools" | "catalog",
    onSubChange: (next: "mcp" | "tools" | "catalog") => void,
  ): Promise<void> {
    let sub = initialSub;
    const render = async (): Promise<void> => {
      clearNode(container);
      const subBar = el("div", { className: "btn-group btn-group-sm mb-3" }, [
        btn("MCP Servers", sub === "mcp" ? "btn btn-info" : "btn btn-outline-secondary", () => {
          sub = "mcp";
          onSubChange(sub);
          void render();
        }),
        btn("Tools Inventory", sub === "tools" ? "btn btn-info" : "btn btn-outline-secondary", () => {
          sub = "tools";
          onSubChange(sub);
          void render();
        }),
        btn("Skills & Agents", sub === "catalog" ? "btn btn-info" : "btn btn-outline-secondary", () => {
          sub = "catalog";
          onSubChange(sub);
          void render();
        }),
      ]);
      const inner = el("div");
      container.append(subBar, inner);
      if (sub === "mcp") {
        await this.renderMCP(inner, sessionId);
      } else if (sub === "tools") {
        await this.renderTools(inner, sessionId, () => {
          sub = "mcp";
          onSubChange(sub);
          void render();
        });
      } else {
        await renderSkillsAndAgentsBody(inner, sessionId, ws);
      }
    };
    await render();
  }

  private renderCommandPalette(ws: WorkspaceController): void {
    clearNode(this.bodyEl);
    const ops = ws.getOperations().filter((o) => !o.hidden);

    const filterId = "cmd-palette-filter";
    const filterInput = el("input", {
      id: filterId,
      className: "form-control form-control-sm bg-dark text-light border-secondary mb-2",
      attrs: {
        type: "search",
        placeholder: "Filter slash commands or type `/op args`...",
      },
    });
    const listWrap = el("div", { className: "list-group" });
    const isMac = clientIsMac(navigator.userAgent);

    const guiActions: Array<{ label: string; desc: string; run: () => void }> = [
      {
        label: "Open Project Directory...",
        desc: `Choose a local folder and open a session (${primaryShortcutLabel("O", isMac)})`,
        run: () => {
          this.close();
          void ws.pickAndOpenProject();
        },
      },
      {
        label: "Create New Workspace...",
        desc: `Create a new project folder locally or over SSH (${isMac ? "⌥⌘N" : "Ctrl+Alt+N"})`,
        run: () => this.open("new-project"),
      },
      {
        label: "Open Remote Project (SSH)...",
        desc: `Browse a folder on a configured SSH host (${isMac ? "⇧⌘O" : "Ctrl+Shift+O"})`,
        run: () => {
          ws.openRemoteBrowseDialog(ws.getSelectedRemoteHostId());
        },
      },
      {
        label: "Remote SSH Hosts...",
        desc: "Add, test, or set up remote Linux or macOS SSH hosts",
        run: () => this.open("remote-hosts"),
      },
      {
        label: "New Session",
        desc: `Open a fresh session in the current project (${primaryShortcutLabel("N", isMac)})`,
        run: () => {
          this.close();
          void ws.createNewSession();
        },
      },
      {
        label: "New Temporary Chat",
        desc: `Open a temporary chat deleted on close (${isMac ? "⇧⌘N" : "Ctrl+Shift+N"})`,
        run: () => {
          this.close();
          void ws.createNewSession(undefined, undefined, true);
        },
      },
      {
        label: "Providers & Credentials...",
        desc: "Manage Gemini, Vertex AI, Anthropic, OpenAI, and custom providers",
        run: () => this.open("providers"),
      },
      {
        label: "Per-Model Settings...",
        desc: "Configure temperature, contextLimit, and reasoningEffort per model",
        run: () => this.open("models"),
      },
      {
        label: "Mode & Subagent Routing...",
        desc: "Assign models per mode (agent, plan, ask, debug) or subagent slot",
        run: () => this.open("modes"),
      },
      {
        label: "System Prompts & Memory...",
        desc: "Switch built-in presets, edit custom prompts, manage MEMORY.md and standing constraints",
        run: () => this.open("prompts"),
      },
      {
        label: "Memory & Standing Constraints...",
        desc: "Add, remove, or compact MEMORY.md entries and session constraints (/memory, /constraints)",
        run: () => this.open("memory"),
      },
      {
        label: "MCP Servers & Skills...",
        desc: "Add, edit, toggle, or reload MCP servers, tools, skills, and local agents",
        run: () => this.open("mcp"),
      },
      {
        label: "Tools Inventory...",
        desc: "Inspect built-in tools and toggle MCP tools",
        run: () => this.open("tools"),
      },
      {
        label: "Lifecycle Hooks...",
        desc: "Enable, disable, trust, test, or reload global and project hooks (/hooks)",
        run: () => this.open("hooks"),
      },
      {
        label: "Background Processes...",
        desc: "Inspect logs or kill background shell processes",
        run: () => this.open("bgproc"),
      },
      {
        label: "Toggle Terminal",
        desc: "Focus or open the integrated workspace terminal (Ctrl+`)",
        run: () => {
          this.close();
          ws.focusOrToggleTerminal();
        },
      },
      {
        label: "New Terminal",
        desc: "Spawn a new interactive shell in the active workspace (Ctrl+Shift+`)",
        run: () => {
          this.close();
          ws.openNewTerminal();
        },
      },
    ];

    let activeIndex = 0;
    let userNavigated = false;
    let visibleItems: Array<{ el: HTMLButtonElement; run: () => void; slashOp?: string }> = [];

    const renderRows = (): void => {
      clearNode(listWrap);
      visibleItems = [];
      const q = filterInput.value.trim().toLowerCase();

      for (const act of guiActions) {
        if (
          q &&
          !act.label.toLowerCase().includes(q) &&
          !act.desc.toLowerCase().includes(q)
        ) {
          continue;
        }
        const item = el(
          "button",
          {
            className:
              "list-group-item list-group-item-action bg-dark text-light border-secondary d-flex justify-content-between align-items-center",
            attrs: { type: "button" },
          },
          [
            el("span", { className: "fw-medium", text: act.label }),
            el("span", { className: "small text-secondary", text: act.desc }),
          ],
        );
        item.addEventListener("click", act.run);
        listWrap.appendChild(item);
        visibleItems.push({ el: item, run: act.run });
      }

      for (const op of ops) {
        const slashLabel = `/${op.op}`;
        if (
          q &&
          !slashLabel.toLowerCase().includes(q) &&
          !op.description.toLowerCase().includes(q)
        ) {
          continue;
        }
        const runOp = (): void => {
          this.close();
          if (operationNeedsArgs(op)) {
            ws.prefillComposer(`/${op.op} `);
            return;
          }
          void ws.invokeSlashOp(op.op, "");
        };
        const row = el(
          "button",
          {
            className:
              "list-group-item list-group-item-action bg-dark text-light border-secondary d-flex justify-content-between align-items-center gap-2",
            attrs: { type: "button" },
          },
          [
            el("div", undefined, [
              el("code", { className: "text-info me-2", text: slashLabel }),
              ...(op.args
                ? [el("span", { className: "small text-secondary font-monospace", text: op.args })]
                : []),
            ]),
            el("span", { className: "small text-secondary text-truncate", text: op.description }),
          ],
        );
        row.addEventListener("click", runOp);
        listWrap.appendChild(row);
        visibleItems.push({ el: row, run: runOp, slashOp: op.op });
      }

      if (visibleItems.length === 0) {
        activeIndex = 0;
        listWrap.appendChild(
          el("div", {
            className: "list-group-item bg-dark text-secondary border-secondary small",
            text: "No matching commands.",
          }),
        );
        return;
      }

      if (activeIndex >= visibleItems.length) {
        activeIndex = 0;
      }
      syncActiveListItem(visibleItems, activeIndex, false);
    };

    filterInput.addEventListener("input", () => {
      activeIndex = 0;
      userNavigated = false;
      renderRows();
    });
    filterInput.addEventListener("keydown", (ev) => {
      if (ev.key === "ArrowDown") {
        if (visibleItems.length === 0) return;
        ev.preventDefault();
        userNavigated = true;
        activeIndex = (activeIndex + 1) % visibleItems.length;
        syncActiveListItem(visibleItems, activeIndex, true);
        return;
      }
      if (ev.key === "ArrowUp") {
        if (visibleItems.length === 0) return;
        ev.preventDefault();
        userNavigated = true;
        activeIndex = (activeIndex - 1 + visibleItems.length) % visibleItems.length;
        syncActiveListItem(visibleItems, activeIndex, true);
        return;
      }
      if (ev.key === "Enter") {
        const raw = filterInput.value.trim();
        if (raw.startsWith("/")) {
          const match = matchSlashOp(raw, ws.getOperations());
          const hasCustomArgs = Boolean(match && match.args !== "");
          if (shouldBypassPaletteSelection(raw, userNavigated, visibleItems, hasCustomArgs)) {
            ev.preventDefault();
            this.close();
            if (match) void ws.invokeSlashOp(match.op, match.args);
            return;
          }
        }
        const chosen = visibleItems[activeIndex];
        if (chosen) {
          ev.preventDefault();
          chosen.run();
        }
      }
    });

    this.bodyEl.append(
      el("label", { className: "visually-hidden", text: "Filter commands", attrs: { for: filterId } }),
      filterInput,
      listWrap,
    );
    renderRows();
    filterInput.focus();
  }

  private async renderSettings(container: HTMLElement, ws: WorkspaceController): Promise<void> {
    let scope: "global" | "project" = "global";
    const root = ws.getActiveRoot();
    const hostId = ws.getActiveHostId();
    const hostField = hostId ? { hostId } : {};

    const load = async (flash = "", isErr = false): Promise<void> => {
      clearNode(container);
      let res;
      try {
        res = await rpc.settingsGet(scope, root, scope === "project" ? hostId : "");
      } catch (e) {
        if (scope === "project") {
          scope = "global";
          res = await rpc.settingsGet("global", root);
        } else {
          container.appendChild(
            el("div", { className: "alert alert-danger small", text: formatError(e) }),
          );
          return;
        }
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
        renderScopeBar(scope, res.projectAvailable, (next) => {
          scope = next;
          void load();
        }),
      );

      const credBackend = ws.getCredentialBackend();
      if (credBackend) {
        container.appendChild(
          el(
            "div",
            {
              className:
                "d-flex justify-content-between align-items-center small text-secondary bg-dark border border-secondary-subtle rounded px-2 py-1 mb-2",
            },
            [
              el("span", { text: "Credential storage" }),
              el("code", { className: "text-light", text: credBackend }),
            ],
          ),
        );
      }

      const filterId = "settings-search";
      const search = el("input", {
        id: filterId,
        className: "form-control form-control-sm bg-dark text-light border-secondary mb-3",
        attrs: { type: "search", placeholder: "Search settings..." },
      });
      const rowsContainer = el("div");
      const version = res.version;

      const renderFiltered = (): void => {
        clearNode(rowsContainer);
        const q = search.value.trim().toLowerCase();
        for (const r of res.rows) {
          if (!r.key) {
            if (!q) {
              rowsContainer.appendChild(
                el("h3", {
                  className: "h6 text-info mt-3 mb-2 border-bottom border-secondary pb-1",
                  text: r.label,
                }),
              );
            }
            continue;
          }
          if (
            q &&
            !r.key.toLowerCase().includes(q) &&
            !r.label.toLowerCase().includes(q) &&
            !(r.description ?? "").toLowerCase().includes(q)
          ) {
            continue;
          }

          const key = r.key;
          const ctrlId = `set-${key.replace(/[^a-zA-Z0-9_-]/g, "-")}`;
          const isSecret = r.kind === "secret";
          const provenanceBadges: HTMLElement[] = [];
          if (!isSecret && !r.readOnly) {
            if (r.definedHere) {
              provenanceBadges.push(
                el("span", { className: "badge text-bg-info", text: "Set in this scope" }),
              );
            } else if (scope === "project" && r.inherited) {
              provenanceBadges.push(
                el("span", {
                  className: "badge text-bg-dark border border-secondary text-secondary",
                  text: "(from global)",
                }),
              );
            }
            const globalBase = r.value || r.defaultValue || "";
            if (scope === "global" && r.mergedValue && r.mergedValue !== globalBase) {
              provenanceBadges.push(
                el("span", {
                  className: "badge text-bg-warning",
                  text: `[shadowed by project: ${r.mergedValue}]`,
                }),
              );
            }
          } else if (isSecret && r.statusText) {
            provenanceBadges.push(
              el("span", {
                className: "badge text-bg-dark border border-secondary text-secondary",
                text: r.statusText,
              }),
            );
          }

          let controlWrap: HTMLElement;

          if (r.readOnly) {
            controlWrap = el("span", {
              className: "small text-secondary font-monospace",
              text: r.mergedValue || r.value || r.defaultValue || "",
            });
          } else if (r.kind === "bool" || r.kind === "boolean") {
            const effectiveBool =
              scope === "global"
                ? r.value || r.defaultValue
                : r.value || r.mergedValue || r.defaultValue;
            const curBool = effectiveBool === "true";
            controlWrap = el("div", { className: "d-flex gap-1 align-items-center flex-wrap" }, [
              btn(
                curBool ? "Enabled" : "Disabled",
                curBool ? "btn btn-sm btn-success" : "btn btn-sm btn-outline-secondary",
                () => {
                  void rpc
                    .settingsSet({
                      scope,
                      root,
                      ...(scope === "project" ? hostField : {}),
                      key,
                      value: curBool ? "false" : "true",
                      ifVersion: version,
                    })
                    .then(() => load(`Updated ${key}.`))
                    .catch((e) => load(formatError(e), true));
                },
              ),
              ...(r.definedHere
                ? [
                    btn("Reset", "btn btn-sm btn-link text-secondary py-0", () => {
                      void rpc
                        .settingsClear({
                          scope,
                          root,
                          ...(scope === "project" ? hostField : {}),
                          key,
                          ifVersion: version,
                        })
                        .then(() => load(`Reset ${key}.`))
                        .catch((e) => load(formatError(e), true));
                    }),
                  ]
                : []),
            ]);
          } else if (r.choices && r.choices.length > 0) {
            const effectiveChoice =
              (scope === "global"
                ? r.value || r.defaultValue
                : r.value || r.mergedValue || r.defaultValue) ?? "";
            const sel = el(
              "select",
              {
                id: ctrlId,
                className: "form-select form-select-sm bg-black text-light border-secondary",
              },
              r.choices.map((ch) =>
                el("option", {
                  text: ch,
                  attrs: {
                    value: ch,
                    ...(ch === effectiveChoice ? { selected: "selected" } : {}),
                  },
                }),
              ),
            );
            sel.addEventListener("change", () => {
              void rpc
                .settingsSet({
                  scope,
                  root,
                  ...(scope === "project" ? hostField : {}),
                  key,
                  value: sel.value,
                  ifVersion: version,
                })
                .then(() => load(`Updated ${key}.`))
                .catch((e) => load(formatError(e), true));
            });
            controlWrap = el("div", { className: "d-flex gap-1 align-items-center" }, [
              sel,
              ...(r.definedHere
                ? [
                    btn("Reset", "btn btn-sm btn-outline-secondary", () => {
                      void rpc
                        .settingsClear({
                          scope,
                          root,
                          ...(scope === "project" ? hostField : {}),
                          key,
                          ifVersion: version,
                        })
                        .then(() => load(`Reset ${key}.`))
                        .catch((e) => load(formatError(e), true));
                    }),
                  ]
                : []),
            ]);
          } else {
            const inp = el("input", {
              id: ctrlId,
              className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
              attrs: {
                type: isSecret ? "password" : "text",
                value: isSecret ? "" : r.value ?? "",
                placeholder: isSecret
                  ? r.statusText || "write-only credential"
                  : r.mergedValue || r.defaultValue || "",
              },
            });
            const secretFeedback = el("div", { className: "small text-warning mt-1" });
            secretFeedback.hidden = true;
            if (isSecret) {
              inp.addEventListener("input", () => {
                secretFeedback.hidden = true;
              });
            }
            const inputRow = el("div", { className: "d-flex gap-1" }, [
              inp,
              btn("Save", "btn btn-sm btn-outline-light", () => {
                if (isSecret && inp.value.trim() === "") {
                  secretFeedback.textContent =
                    "Enter a key to save, or click Clear to remove the stored key.";
                  secretFeedback.hidden = false;
                  inp.focus();
                  return;
                }
                void rpc
                  .settingsSet({
                    scope,
                    root,
                    ...(scope === "project" ? hostField : {}),
                    key,
                    value: inp.value,
                    ifVersion: version,
                  })
                  .then(() => load(`Saved ${key}.`))
                  .catch((e) => load(formatError(e), true));
              }),
              ...(r.definedHere || isSecret
                ? [
                    btn("Clear", "btn btn-sm btn-outline-secondary", () => {
                      void rpc
                        .settingsClear({
                          scope,
                          root,
                          ...(scope === "project" ? hostField : {}),
                          key,
                          ifVersion: version,
                        })
                        .then(() => load(`Cleared ${key}.`))
                        .catch((e) => load(formatError(e), true));
                    }),
                  ]
                : []),
            ]);
            controlWrap = isSecret ? el("div", undefined, [inputRow, secretFeedback]) : inputRow;
          }

          rowsContainer.appendChild(
            el("div", { className: "border-bottom border-secondary-subtle py-2" }, [
              el("div", { className: "d-flex justify-content-between align-items-start gap-3" }, [
                el("div", { className: "flex-grow-1" }, [
                  el("label", {
                    className: "fw-medium small d-block",
                    text: r.label,
                    attrs: { for: ctrlId },
                  }),
                  el("div", { className: "d-flex flex-wrap align-items-center gap-1" }, [
                    el("code", { className: "small text-secondary", text: key }),
                    ...provenanceBadges,
                  ]),
                  ...(r.description
                    ? [el("div", { className: "small text-secondary", text: r.description })]
                    : []),
                ]),
                el("div", { className: "w-50" }, [controlWrap]),
              ]),
            ]),
          );
        }
      };

      search.addEventListener("input", renderFiltered);
      container.append(
        el("label", { className: "visually-hidden", text: "Search settings", attrs: { for: filterId } }),
        search,
        rowsContainer,
      );
      renderFiltered();
    };

    await load();
  }

  private async renderModelPicker(
    sessionId: string,
    ws: WorkspaceController,
  ): Promise<void> {
    clearNode(this.bodyEl);
    const data = await rpc.modelsList(sessionId);
    let scope: "global" | "project" = data.projectAvailable ? "project" : "global";

    const scopeContainer = el("div");
    const refreshScope = (): void => {
      clearNode(scopeContainer);
      scopeContainer.appendChild(
        renderScopeBar(scope, data.projectAvailable, (next) => {
          scope = next;
          refreshScope();
        }),
      );
    };
    refreshScope();

    const filterId = "model-pick-filter";
    const filterInput = el("input", {
      id: filterId,
      className: "form-control form-control-sm bg-dark text-light border-secondary mb-2",
      attrs: { type: "search", placeholder: "Filter provider or model..." },
    });
    const warnBox = el("div");
    const list = el("div", { className: "list-group" });

    const selectModel = (providerId: string, model: string): void => {
      void rpc
        .modelsSelect({ sessionId, providerId, model, scope })
        .then((res) => {
          ws.applySessionHandleUpdate(
            res.session,
            res.notice || `Model → ${providerId} / ${model}`,
          );
          this.close();
        })
        .catch((e) => {
          clearNode(warnBox);
          warnBox.appendChild(
            el("div", { className: "alert alert-danger small py-2", text: formatError(e) }),
          );
        });
    };

    const sortedModels = sortActiveModels(data.models);
    const initialCurrentIdx = sortedModels.findIndex(
      (m) => m.providerId === data.currentProviderId && m.model === data.currentModel,
    );
    let activeIndex = initialCurrentIdx >= 0 ? initialCurrentIdx : 0;
    let visibleItems: Array<{ el: HTMLButtonElement; activate: () => void }> = [];

    const renderList = (scrollActive = false): void => {
      clearNode(list);
      visibleItems = [];
      if (data.models.length === 0) {
        list.appendChild(
          el("div", { className: "p-3 border border-secondary rounded bg-dark" }, [
            el("p", {
              className: "text-secondary small mb-2",
              text: "No active models configured. Open Providers & Credentials to discover and curate models.",
            }),
            btn("Open Providers & Credentials", "btn btn-sm btn-primary", () => {
              this.open("providers");
            }),
          ]),
        );
        return;
      }

      const q = filterInput.value.trim().toLowerCase();
      for (const m of sortedModels) {
        const label = formatProviderModelLabel(m.displayId || m.providerId, m.model);
        if (q && !label.toLowerCase().includes(q) && !m.displayName.toLowerCase().includes(q)) {
          continue;
        }
        const isCurrent =
          m.providerId === data.currentProviderId && m.model === data.currentModel;
        const activate = (): void => {
          if (m.switchWarning) {
            clearNode(warnBox);
            const confirmBtn = btn("Confirm Switch", "btn btn-sm btn-warning", () =>
              selectModel(m.providerId, m.model),
            );
            warnBox.appendChild(
              el(
                "div",
                { className: "alert alert-warning small d-flex justify-content-between align-items-center gap-2" },
                [el("span", { text: m.switchWarning }), confirmBtn],
              ),
            );
            confirmBtn.focus();
            return;
          }
          selectModel(m.providerId, m.model);
        };
        const item = el(
          "button",
          {
            className:
              "list-group-item list-group-item-action bg-dark text-light border-secondary d-flex justify-content-between align-items-center",
            attrs: { type: "button" },
          },
          [
            el("span", { className: "font-monospace small", text: label }),
            ...(isCurrent
              ? [el("span", { className: "badge text-bg-success", text: "Current" })]
              : []),
          ],
        );
        item.addEventListener("click", activate);
        list.appendChild(item);
        visibleItems.push({ el: item, activate });
      }

      if (visibleItems.length === 0) {
        activeIndex = 0;
        list.appendChild(
          el("div", {
            className: "list-group-item bg-dark text-secondary border-secondary small",
            text: "No models match the current filter.",
          }),
        );
        return;
      }

      if (activeIndex >= visibleItems.length) {
        activeIndex = 0;
      }
      syncActiveListItem(visibleItems, activeIndex, scrollActive);
    };

    filterInput.addEventListener("input", () => {
      activeIndex = 0;
      renderList(false);
    });
    filterInput.addEventListener("keydown", (ev) => {
      if (ev.key === "ArrowDown") {
        if (visibleItems.length === 0) return;
        ev.preventDefault();
        activeIndex = (activeIndex + 1) % visibleItems.length;
        syncActiveListItem(visibleItems, activeIndex, true);
        return;
      }
      if (ev.key === "ArrowUp") {
        if (visibleItems.length === 0) return;
        ev.preventDefault();
        activeIndex = (activeIndex - 1 + visibleItems.length) % visibleItems.length;
        syncActiveListItem(visibleItems, activeIndex, true);
        return;
      }
      if (ev.key === "Enter") {
        const chosen = visibleItems[activeIndex];
        if (!chosen) return;
        ev.preventDefault();
        chosen.activate();
      }
    });
    this.bodyEl.append(
      scopeContainer,
      warnBox,
      el("label", { className: "visually-hidden", text: "Filter models", attrs: { for: filterId } }),
      filterInput,
      list,
    );
    renderList(true);
    filterInput.focus();
  }

  private async renderModelsSettings(container: HTMLElement, sessionId: string): Promise<void> {
    let scope: "global" | "project" = "global";
    let selectedKey = "";
    let modelFilter = "";

    const modelKeyOf = (m: ActiveModelItem): string => `${m.providerId}:::${m.model}`;

    const load = async (flash = "", isErr = false): Promise<void> => {
      clearNode(container);
      const data = await rpc.modelsList(sessionId);
      const sortedModels = sortActiveModels(data.models);
      if (!data.projectAvailable) scope = "global";

      if (!selectedKey && sortedModels.length > 0) {
        const cur = sortedModels.find(
          (m) => m.providerId === data.currentProviderId && m.model === data.currentModel,
        );
        const first = cur ?? sortedModels[0];
        if (first) selectedKey = modelKeyOf(first);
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
        renderScopeBar(scope, data.projectAvailable, (next) => {
          scope = next;
          void load();
        }),
      );

      if (sortedModels.length === 0) {
        container.append(
          el("p", {
            className: "text-secondary small mb-2",
            text: "No active models configured. Open Providers & Credentials to discover and curate models.",
          }),
          btn("Open Providers & Credentials", "btn btn-sm btn-primary", () => {
            this.open("providers");
          }),
        );
        return;
      }

      const filterId = "per-model-filter";
      const filterInput = el("input", {
        id: filterId,
        className: "form-control form-control-sm bg-dark text-light border-secondary mb-2",
        attrs: {
          type: "search",
          placeholder: "Filter curated models...",
          value: modelFilter,
        },
      });
      filterInput.value = modelFilter;

      const selId = "per-model-select";
      const modelSel = el("select", {
        id: selId,
        className: "form-select form-select-sm bg-dark text-light border-secondary font-monospace mb-3",
      });
      const detailsBox = el("div");

      const renderDetails = (target: ActiveModelItem | undefined): void => {
        clearNode(detailsBox);
        if (!target) {
          detailsBox.appendChild(
            el("p", {
              className: "text-secondary small mb-0",
              text: "No curated models match the filter.",
            }),
          );
          return;
        }

        if (target.capabilityHint) {
          detailsBox.appendChild(
            el("div", {
              className: "alert alert-secondary py-2 small",
              text: `Reasoning capability: ${target.capabilityHint}`,
            }),
          );
        }

        const vals =
          scope === "project" ? target.projectSettings ?? {} : target.globalSettings ?? {};
        const inherited = scope === "project" ? target.globalSettings ?? {} : {};

        for (const key of PER_MODEL_KEYS) {
          const inputId = `pm-${key}`;
          const curVal = vals[key] ?? "";
          const inheritHint = inherited[key] ? `global: ${inherited[key]}` : "(inherit)";

          let control: HTMLInputElement | HTMLSelectElement;
          let controlContainer: HTMLElement;
          if (key === "reasoningEffort" && target.reasoningKnown && (target.reasoningEfforts?.length ?? 0) > 0) {
            const defLabel = target.defaultEffort ? `(model default: ${target.defaultEffort})` : inheritHint;
            const opts = Array.from(new Set(target.reasoningEfforts ?? []));
            if (curVal && !opts.includes(curVal)) opts.push(curVal);
            const sel = el(
              "select",
              { id: inputId, className: "form-select form-select-sm bg-black text-light border-secondary" },
              [
                el("option", { text: defLabel, attrs: { value: "" } }),
                ...opts.map((o) => el("option", { text: o, attrs: { value: o } })),
              ],
            );
            sel.value = curVal;
            control = sel;
            controlContainer = sel;
          } else if (key === "reasoningHistory") {
            const sel = el(
              "select",
              { id: inputId, className: "form-select form-select-sm bg-black text-light border-secondary" },
              [
                el("option", { text: inheritHint, attrs: { value: "" } }),
                ...["auto", "keep", "keep-all", "none"].map((o) =>
                  el("option", { text: o, attrs: { value: o } }),
                ),
              ],
            );
            sel.value = curVal;
            control = sel;
            controlContainer = sel;
          } else if (key === "showThinking" || key === "hardThinkingBudget") {
            const sel = el(
              "select",
              { id: inputId, className: "form-select form-select-sm bg-black text-light border-secondary" },
              [
                el("option", { text: inheritHint, attrs: { value: "" } }),
                el("option", { text: "true", attrs: { value: "true" } }),
                el("option", { text: "false", attrs: { value: "false" } }),
              ],
            );
            sel.value = curVal;
            control = sel;
            controlContainer = sel;
          } else {
            const inp = el("input", {
              id: inputId,
              className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
              attrs: {
                type: "text",
                value: curVal,
                placeholder: inherited[key]
                  ? `global: ${inherited[key]}`
                  : key === "reasoningEffort" && (target.reasoningEfforts?.length ?? 0) > 0
                    ? `options: ${(target.reasoningEfforts ?? []).join(", ")}`
                    : "(inherit)",
              },
            });
            control = inp;
            if (key === "reasoningEffort" && !target.reasoningKnown) {
              const quickRow = el(
                "div",
                { className: "btn-group btn-group-sm mt-1", attrs: { role: "group", "aria-label": "Reasoning effort presets" } },
                QUICK_PICK_REASONING_EFFORTS.map((preset) =>
                  btn(
                    preset,
                    curVal === preset ? "btn btn-info py-0" : "btn btn-outline-secondary py-0",
                    () => {
                      inp.value = preset;
                      void rpc
                        .modelsSetting({
                          sessionId,
                          providerId: target.providerId,
                          model: target.model,
                          scope,
                          key,
                          value: preset,
                        })
                        .then(() => load(`Saved ${key} (${preset}).`))
                        .catch((e) => load(formatError(e), true));
                    },
                  ),
                ),
              );
              controlContainer = el("div", undefined, [inp, quickRow]);
            } else {
              controlContainer = inp;
            }
          }

          detailsBox.appendChild(
            el("div", { className: "row g-2 align-items-start mb-2" }, [
              el("div", { className: "col-4" }, [
                el("label", {
                  className: "col-form-label col-form-label-sm font-monospace",
                  text: key,
                  attrs: { for: inputId },
                }),
              ]),
              el("div", { className: "col-5" }, [controlContainer]),
              el("div", { className: "col-3 d-flex gap-1" }, [
                btn("Set", "btn btn-sm btn-outline-light", () => {
                  if (control instanceof HTMLSelectElement && control.value === "") {
                    void rpc
                      .modelsSetting({
                        sessionId,
                        providerId: target.providerId,
                        model: target.model,
                        scope,
                        key,
                        clear: true,
                      })
                      .then(() => load(`Cleared ${key}.`))
                      .catch((e) => load(formatError(e), true));
                    return;
                  }
                  void rpc
                    .modelsSetting({
                      sessionId,
                      providerId: target.providerId,
                      model: target.model,
                      scope,
                      key,
                      value: control.value,
                    })
                    .then(() => load(`Saved ${key}.`))
                    .catch((e) => load(formatError(e), true));
                }),
                btn("Reset", "btn btn-sm btn-outline-secondary", () => {
                  void rpc
                    .modelsSetting({
                      sessionId,
                      providerId: target.providerId,
                      model: target.model,
                      scope,
                      key,
                      clear: true,
                    })
                    .then(() => load(`Cleared ${key}.`))
                    .catch((e) => load(formatError(e), true));
                }),
              ]),
            ]),
          );
        }
      };

      const rebuildModelSelect = (): void => {
        clearNode(modelSel);
        const q = filterInput.value.trim().toLowerCase();
        modelFilter = filterInput.value;
        const filtered = sortedModels.filter((m) => {
          if (!q) return true;
          const label = formatProviderModelLabel(m.displayId || m.providerId, m.model).toLowerCase();
          return label.includes(q) || m.displayName.toLowerCase().includes(q);
        });

        if (filtered.length === 0) {
          modelSel.disabled = true;
          modelSel.appendChild(
            el("option", { text: "No models match filter", attrs: { value: "" } }),
          );
          renderDetails(undefined);
          return;
        }

        modelSel.disabled = false;
        let activeTarget = filtered.find((m) => modelKeyOf(m) === selectedKey);
        if (!activeTarget) {
          activeTarget = filtered[0];
          if (activeTarget) selectedKey = modelKeyOf(activeTarget);
        }

        const groups = new Map<string, { label: string; items: ActiveModelItem[] }>();
        for (const m of filtered) {
          const groupKey = m.providerId;
          const providerDisplayName = m.displayName || m.displayId || m.providerId;
          let grp = groups.get(groupKey);
          if (!grp) {
            grp = { label: providerDisplayName, items: [] };
            groups.set(groupKey, grp);
          }
          grp.items.push(m);
        }

        for (const grp of groups.values()) {
          const optgroup = el(
            "optgroup",
            { attrs: { label: grp.label } },
            grp.items.map((m) => {
              const k = modelKeyOf(m);
              return el("option", {
                text: formatProviderModelLabel(m.displayId || m.providerId, m.model),
                attrs: {
                  value: k,
                  ...(k === selectedKey ? { selected: "selected" } : {}),
                },
              });
            }),
          );
          modelSel.appendChild(optgroup);
        }
        modelSel.value = selectedKey;
        renderDetails(activeTarget);
      };

      filterInput.addEventListener("input", rebuildModelSelect);
      modelSel.addEventListener("change", () => {
        selectedKey = modelSel.value;
        const target = sortedModels.find((m) => modelKeyOf(m) === selectedKey);
        renderDetails(target);
      });

      container.append(
        el("label", { className: "form-label small", text: "Target Model", attrs: { for: selId } }),
        el("label", { className: "visually-hidden", text: "Filter curated models", attrs: { for: filterId } }),
        filterInput,
        modelSel,
        detailsBox,
      );
      rebuildModelSelect();
    };

    await load();
  }

  private async renderModesAndSubagents(
    container: HTMLElement,
    sessionId: string,
    ws: WorkspaceController,
    initialTab: "modes" | "subagents",
  ): Promise<void> {
    let tab = initialTab;
    let scope: "global" | "project" = "project";
    let modelFilter = "";

    const load = async (flash = "", isErr = false): Promise<void> => {
      clearNode(container);
      const data = await rpc.modesGet(sessionId);
      if (!data.projectAvailable) scope = "global";

      await renderReadOnlyPostureCard(container, sessionId, ws);

      const tabBar = el("div", { className: "btn-group btn-group-sm mb-3" }, [
        btn(
          "Interaction Modes",
          tab === "modes" ? "btn btn-info" : "btn btn-outline-secondary",
          () => {
            tab = "modes";
            void load();
          },
        ),
        btn(
          "Subagent Slots",
          tab === "subagents" ? "btn btn-info" : "btn btn-outline-secondary",
          () => {
            tab = "subagents";
            void load();
          },
        ),
      ]);
      container.appendChild(tabBar);

      if (flash) {
        container.appendChild(
          el("div", {
            className: isErr ? "alert alert-danger py-2 small" : "alert alert-info py-2 small",
            text: flash,
          }),
        );
      }

      container.appendChild(
        renderScopeBar(scope, data.projectAvailable, (next) => {
          scope = next;
          void load();
        }),
      );

      if (tab === "subagents" && data.subagentsHeader) {
        container.appendChild(
          el("div", { className: "alert alert-secondary py-2 small", text: data.subagentsHeader }),
        );
      }

      const rows = tab === "modes" ? data.modes : data.subagents;
      const choices = data.activeModels.filter((c) => !c.isClear);

      if (data.activeModels.length > ROUTE_MODEL_FILTER_THRESHOLD || choices.length > ROUTE_MODEL_FILTER_THRESHOLD) {
        const filterId = `modes-model-filter-${tab}`;
        const filterInp = el("input", {
          id: filterId,
          className: "form-control form-control-sm bg-dark text-light border-secondary mb-3",
          attrs: {
            type: "search",
            placeholder: "Filter active models...",
            value: modelFilter,
          },
        });
        filterInp.value = modelFilter;
        container.append(
          el("label", { className: "visually-hidden", text: "Filter active models", attrs: { for: filterId } }),
          filterInp,
        );
        filterInp.addEventListener("input", () => {
          modelFilter = filterInp.value;
          renderRows();
        });
      }

      const rowsBox = el("div");
      container.appendChild(rowsBox);

      const renderRows = (): void => {
        clearNode(rowsBox);
        const q = modelFilter.trim().toLowerCase();
        const filteredChoices = q
          ? choices.filter((c) => {
              const label = `${c.displayId ?? c.providerId ?? ""} / ${c.model ?? ""}`.toLowerCase();
              return label.includes(q);
            })
          : choices;

        for (const row of rows) {
          const selId = `route-${tab}-${row.slot}`;
          const globalRoute =
            row.globalProvider && row.globalModel
              ? `${row.globalProvider} / ${row.globalModel}`
              : "";
          const projectRoute =
            row.projectProvider && row.projectModel
              ? `${row.projectProvider} / ${row.projectModel}`
              : "";
          const effectiveRoute =
            row.provider && row.model ? `${row.provider} / ${row.model}` : "";

          const scopeProv = scope === "project" ? row.projectProvider : row.globalProvider;
          const scopeMod = scope === "project" ? row.projectModel : row.globalModel;
          const curVal = scopeProv && scopeMod ? `${scopeProv}:::${scopeMod}` : "";
          const inheritLabel =
            scope === "project" && globalRoute
              ? `(inherit global: ${globalRoute})`
              : "(use default)";

          // Keep the slot's active selection present even if filtered out so the
          // <select> never misrepresents an existing override as "(use default)".
          const slotChoices: ModeModelChoice[] = [...filteredChoices];
          if (
            curVal &&
            scopeProv &&
            scopeMod &&
            !slotChoices.some((c) => `${c.providerId ?? ""}:::${c.model ?? ""}` === curVal)
          ) {
            const fullMatch = choices.find(
              (c) => `${c.providerId ?? ""}:::${c.model ?? ""}` === curVal,
            );
            slotChoices.unshift(
              fullMatch ?? { providerId: scopeProv, displayId: scopeProv, model: scopeMod },
            );
          }

          const groups = new Map<string, { label: string; items: ModeModelChoice[] }>();
          for (const c of slotChoices) {
            const provKey = c.providerId ?? c.displayId ?? "other";
            const providerDisplayName = c.displayId || c.providerId || "Other";
            let grp = groups.get(provKey);
            if (!grp) {
              grp = { label: providerDisplayName, items: [] };
              groups.set(provKey, grp);
            }
            grp.items.push(c);
          }

          const optgroups: HTMLElement[] = [];
          for (const grp of groups.values()) {
            optgroups.push(
              el(
                "optgroup",
                { attrs: { label: grp.label } },
                grp.items.map((c) => {
                  const val = `${c.providerId ?? ""}:::${c.model ?? ""}`;
                  return el("option", {
                    text: `${c.displayId ?? c.providerId} / ${c.model}`,
                    attrs: { value: val, ...(val === curVal ? { selected: "selected" } : {}) },
                  });
                }),
              ),
            );
          }

          const sel = el(
            "select",
            {
              id: selId,
              className: "form-select form-select-sm bg-black text-light border-secondary font-monospace",
            },
            [
              el("option", {
                text: inheritLabel,
                attrs: { value: "", ...(curVal === "" ? { selected: "selected" } : {}) },
              }),
              ...optgroups,
            ],
          );
          sel.value = curVal;
          sel.addEventListener("change", () => {
            if (!sel.value) {
              void rpc
                .modesSet({ sessionId, target: tab, slot: row.slot, scope, clear: true })
                .then(() => ws.refreshActiveSessionSnapshot())
                .then(() => load(`Cleared ${row.slot} override in ${scope}.`))
                .catch((e) => load(formatError(e), true));
              return;
            }
            const [providerId = "", model = ""] = sel.value.split(":::");
            void rpc
              .modesSet({ sessionId, target: tab, slot: row.slot, providerId, model, scope })
              .then(() => ws.refreshActiveSessionSnapshot())
              .then(() => load(`Updated ${row.slot} (${scope}) -> ${providerId}/${model}.`))
              .catch((e) => load(formatError(e), true));
          });

          const provenanceNodes: HTMLElement[] = [];
          if (scope === "project") {
            if (projectRoute) {
              provenanceNodes.push(
                el("span", { className: "badge text-bg-info", text: "Set in this scope" }),
              );
              if (globalRoute) {
                provenanceNodes.push(
                  el("span", {
                    className: "small text-secondary font-monospace",
                    text: `global: ${globalRoute}`,
                  }),
                );
              }
            } else if (globalRoute) {
              provenanceNodes.push(
                el("span", {
                  className: "badge text-bg-dark border border-secondary text-secondary",
                  text: "(from global)",
                }),
                el("span", {
                  className: "small text-secondary font-monospace",
                  text: globalRoute,
                }),
              );
            } else if (effectiveRoute) {
              provenanceNodes.push(
                el("span", {
                  className: "small text-secondary font-monospace",
                  text: `default: ${effectiveRoute}`,
                }),
              );
            }
          } else {
            if (globalRoute) {
              provenanceNodes.push(
                el("span", { className: "badge text-bg-info", text: "Set in this scope" }),
              );
            }
            if (projectRoute && projectRoute !== globalRoute) {
              provenanceNodes.push(
                el("span", {
                  className: "badge text-bg-warning",
                  text: `[shadowed by project: ${projectRoute}]`,
                }),
              );
            } else if (projectRoute) {
              provenanceNodes.push(
                el("span", {
                  className: "badge text-bg-dark border border-secondary text-secondary",
                  text: `[project: ${projectRoute}]`,
                }),
              );
            } else if (!globalRoute && effectiveRoute) {
              provenanceNodes.push(
                el("span", {
                  className: "small text-secondary font-monospace",
                  text: `default: ${effectiveRoute}`,
                }),
              );
            }
          }

          rowsBox.appendChild(
            el("div", { className: "row g-2 align-items-start mb-2 pb-2 border-bottom border-secondary-subtle" }, [
              el("div", { className: "col-4" }, [
                el("label", {
                  className: "col-form-label col-form-label-sm fw-semibold font-monospace py-0",
                  text: row.slot,
                  attrs: { for: selId },
                }),
                ...(provenanceNodes.length > 0
                  ? [
                      el(
                        "div",
                        { className: "d-flex flex-wrap align-items-center gap-1 mt-1" },
                        provenanceNodes,
                      ),
                    ]
                  : []),
              ]),
              el("div", { className: "col-8" }, [sel]),
            ]),
          );
        }
      };

      renderRows();

      if (tab === "subagents") {
        container.appendChild(
          el("div", { className: "mt-3" }, [
            btn("Reset All Subagent Overrides in Scope", "btn btn-sm btn-outline-warning", () => {
              void confirmAction({
                title: "Reset Subagent Overrides",
                body: "Clear all subagent model overrides in this scope?",
                confirmLabel: "Reset All",
                danger: true,
              }).then((ok) => {
                if (!ok) return;
                return rpc
                  .modesSet({ sessionId, target: "subagents", scope, resetAll: true })
                  .then((r) => {
                    void ws.refreshActiveSessionSnapshot();
                    return load(r.info || "Reset subagent overrides.");
                  })
                  .catch((e) => load(formatError(e), true));
              });
            }),
          ]),
        );
      }
    };

    await load();
  }

  private async renderMCP(container: HTMLElement, sessionId: string): Promise<void> {
    let scope: "global" | "project" = "project";
    let editingOriginal = "";
    let editingForm: MCPServerForm | null = null;

    const load = async (flash = "", isErr = false): Promise<void> => {
      clearNode(container);
      const data = await rpc.mcpList(sessionId);
      if (!data.projectAvailable) scope = "global";

      if (flash) {
        container.appendChild(
          el("div", {
            className: isErr ? "alert alert-danger py-2 small" : "alert alert-info py-2 small",
            text: flash,
          }),
        );
      }

      container.appendChild(
        el("div", { className: "d-flex justify-content-between align-items-center mb-3" }, [
          btn("+ Add MCP Server", "btn btn-sm btn-primary", () => {
            editingOriginal = "";
            editingForm = { name: "", transport: "stdio" };
            void load();
          }),
          btn("Reload All Servers", "btn btn-sm btn-outline-info", () => {
            void rpc
              .mcpReload(sessionId)
              .then((r) => load(r.info || "Reloaded MCP servers."))
              .catch((e) => load(formatError(e), true));
          }),
        ]),
      );

      const list = el("div", { className: "list-group mb-3" });
      for (const srv of data.servers) {
        const readOnlyLabel = srv.source
          ? srv.source.toLowerCase().includes("read-only")
            ? srv.source
            : `${srv.source} (read-only)`
          : "Read-only";
        list.appendChild(
          el(
            "div",
            {
              className:
                "list-group-item bg-dark text-light border-secondary d-flex flex-wrap justify-content-between align-items-center gap-2",
            },
            [
              el("div", { className: "min-w-0" }, [
                el("div", undefined, [
                  el("span", { className: "fw-semibold me-2", text: srv.name }),
                  el("span", { className: "badge text-bg-secondary me-1", text: srv.transport }),
                  ...(srv.scope
                    ? [el("span", { className: "badge text-bg-dark border border-secondary me-1", text: srv.scope })]
                    : []),
                  el("span", {
                    className: "small text-secondary font-monospace",
                    text: `${srv.status || "idle"} · ${srv.toolCount} tools`,
                  }),
                ]),
                ...(srv.detail
                  ? [
                      el("div", {
                        className: "small text-secondary font-monospace text-truncate mt-1",
                        text: srv.detail,
                        title: srv.detail,
                      }),
                    ]
                  : []),
              ]),
              el("div", { className: "d-flex gap-1 flex-shrink-0" }, [
                ...(srv.editable
                  ? [
                      btn(
                        srv.disabled ? "Enable" : "Disable",
                        srv.disabled ? "btn btn-sm btn-outline-success" : "btn btn-sm btn-outline-warning",
                        () => {
                          void rpc
                            .mcpToggle(sessionId, srv.name, !srv.disabled)
                            .then(() => load(`Updated ${srv.name}.`))
                            .catch((e) => load(formatError(e), true));
                        },
                      ),
                      btn("Edit", "btn btn-sm btn-outline-light", () => {
                        editingOriginal = srv.name;
                        editingForm = srv.form ? { ...srv.form } : { name: srv.name, transport: srv.transport };
                        if (srv.scope === "global" || srv.scope === "project") {
                          scope = srv.scope;
                        }
                        void load();
                      }),
                      btn("Remove", "btn btn-sm btn-outline-danger", () => {
                        void confirmAction({
                          title: "Remove MCP server",
                          body: `Remove MCP server "${srv.name}" from settings?`,
                          confirmLabel: "Remove",
                          danger: true,
                        }).then((ok) => {
                          if (!ok) return;
                          return rpc
                            .mcpRemove(sessionId, srv.name)
                            .then(() => load(`Removed ${srv.name}.`))
                            .catch((e) => load(formatError(e), true));
                        });
                      }),
                    ]
                  : [el("span", { className: "small text-secondary", text: readOnlyLabel })]),
              ]),
            ],
          ),
        );
      }
      if (data.servers.length === 0) {
        list.appendChild(
          el("div", { className: "text-secondary small p-2", text: "No MCP servers configured." }),
        );
      }
      container.appendChild(list);

      if (editingForm) {
        const f = editingForm;
        const editingSrv = editingOriginal
          ? data.servers.find((s) => s.name === editingOriginal)
          : undefined;
        const hasBearerToken = Boolean(editingSrv?.hasBearerToken);
        const formBox = el("section", { className: "border border-secondary rounded p-3 bg-dark" });
        formBox.appendChild(
          renderScopeBar(scope, data.projectAvailable, (next) => {
            scope = next;
            void load();
          }),
        );

        const mkField = (
          id: string,
          label: string,
          val: string,
          placeholder = "",
          type = "text",
        ): { wrap: HTMLElement; input: HTMLInputElement } => {
          const inp = el("input", {
            id,
            className: "form-control form-control-sm bg-black text-light border-secondary mb-2 font-monospace",
            attrs: { type, value: val, placeholder },
          });
          const wrap = el("div", undefined, [
            el("label", { className: "form-label small mb-1", text: label, attrs: { for: id } }),
            inp,
          ]);
          formBox.appendChild(wrap);
          return { wrap, input: inp };
        };

        const nameField = mkField("mcp-name", "Server Name", f.name, "filesystem");
        const transSel = el(
          "select",
          { id: "mcp-trans", className: "form-select form-select-sm bg-black text-light border-secondary mb-2" },
          ["stdio", "http", "sse"].map((t) =>
            el("option", { text: t, attrs: { value: t, ...(f.transport === t ? { selected: "selected" } : {}) } }),
          ),
        );
        formBox.append(
          el("label", { className: "form-label small mb-1", text: "Transport", attrs: { for: "mcp-trans" } }),
          transSel,
        );
        const cmdField = mkField("mcp-cmd", "Command (stdio)", f.command ?? "", "npx");
        const argsField = mkField("mcp-args", "Args (space-separated)", f.args ?? "", "-y @modelcontextprotocol/server-filesystem .");
        const envField = mkField("mcp-env", "Env (K=V, comma-separated)", f.env ?? "");
        const runsOnSel = el(
          "select",
          { id: "mcp-runson", className: "form-select form-select-sm bg-black text-light border-secondary mb-2" },
          [
            el("option", { text: "client (local machine, default)", attrs: { value: "client", ...((f.runsOn || "client") !== "host" ? { selected: "selected" } : {}) } }),
            el("option", { text: "host (remote SSH host)", attrs: { value: "host", ...(f.runsOn === "host" ? { selected: "selected" } : {}) } }),
          ],
        );
        const runsOnWrap = el("div", undefined, [
          el("label", { className: "form-label small mb-1", text: "Runs On (SSH stdio, global only)", attrs: { for: "mcp-runson" } }),
          runsOnSel,
        ]);
        formBox.appendChild(runsOnWrap);

        const urlField = mkField("mcp-url", "URL (http/sse)", f.url ?? "", "https://example.com/mcp");
        const hdrField = mkField("mcp-hdr", "Headers (K=V, comma-separated)", f.headers ?? "");
        const bearerStatusText = hasBearerToken
          ? "Stored in keychain (leave blank to keep)"
          : "No bearer token stored";
        const bearerField = mkField(
          "mcp-bearer",
          "Bearer Token (write-only credential)",
          "",
          bearerStatusText,
          "password",
        );
        bearerField.input.classList.replace("mb-2", "mb-1");
        bearerField.wrap.appendChild(
          el("div", {
            className: hasBearerToken
              ? "small text-info mb-2"
              : "small text-secondary mb-2",
            text: bearerStatusText,
          }),
        );
        let clearBearerCb: HTMLInputElement | null = null;
        if (hasBearerToken) {
          clearBearerCb = el("input", {
            id: "mcp-clear-bearer",
            className: "form-check-input me-2",
            attrs: { type: "checkbox" },
          });
          clearBearerCb.addEventListener("change", () => {
            const clearing = Boolean(clearBearerCb?.checked);
            bearerField.input.disabled = clearing;
            if (clearing) {
              bearerField.input.value = "";
            }
          });
          bearerField.wrap.appendChild(
            el("div", { className: "form-check mb-2" }, [
              clearBearerCb,
              el("label", {
                className: "form-check-label small text-warning",
                text: "Clear stored bearer token",
                attrs: { for: "mcp-clear-bearer" },
              }),
            ]),
          );
        }

        const timeoutField = mkField("mcp-timeout", "Timeout (ms)", f.timeout ?? "");
        const descField = mkField("mcp-desc", "Description", f.description ?? "");

        const syncTransportFields = (): void => {
          const isStdio = transSel.value === "stdio";
          cmdField.wrap.style.display = isStdio ? "" : "none";
          argsField.wrap.style.display = isStdio ? "" : "none";
          envField.wrap.style.display = isStdio ? "" : "none";
          runsOnWrap.style.display = isStdio && scope === "global" ? "" : "none";
          urlField.wrap.style.display = isStdio ? "none" : "";
          hdrField.wrap.style.display = isStdio ? "none" : "";
          bearerField.wrap.style.display = isStdio ? "none" : "";
        };
        transSel.addEventListener("change", syncTransportFields);
        syncTransportFields();

        const trustCb = el("input", { id: "mcp-trust", className: "form-check-input me-2", attrs: { type: "checkbox" } });
        trustCb.checked = Boolean(f.trust);
        const disabledCb = el("input", { id: "mcp-disabled", className: "form-check-input me-2", attrs: { type: "checkbox" } });
        disabledCb.checked = Boolean(f.disabled);
        formBox.append(
          el("div", { className: "form-check mb-1" }, [
            trustCb,
            el("label", { className: "form-check-label small", text: "Trust server (skip tool confirmation)", attrs: { for: "mcp-trust" } }),
          ]),
          el("div", { className: "form-check mb-3" }, [
            disabledCb,
            el("label", { className: "form-check-label small", text: "Disabled", attrs: { for: "mcp-disabled" } }),
          ]),
        );

        formBox.appendChild(
          el("div", { className: "d-flex gap-2" }, [
            btn("Save Server", "btn btn-sm btn-success", () => {
              const isStdio = transSel.value === "stdio";
              const shouldClearBearer = !isStdio && Boolean(clearBearerCb?.checked);
              void rpc
                .mcpSave({
                  sessionId,
                  originalName: editingOriginal,
                  scope,
                  ...(shouldClearBearer ? { clearBearerToken: true } : {}),
                  form: {
                    name: nameField.input.value.trim(),
                    transport: transSel.value,
                    ...(isStdio
                      ? {
                          command: cmdField.input.value.trim(),
                          args: argsField.input.value.trim(),
                          env: envField.input.value.trim(),
                          ...(scope === "global" ? { runsOn: runsOnSel.value } : {}),
                        }
                      : {
                          url: urlField.input.value.trim(),
                          headers: hdrField.input.value.trim(),
                          bearer: shouldClearBearer ? "" : bearerField.input.value,
                          ...(shouldClearBearer ? { clearBearerToken: true } : {}),
                        }),
                    timeout: timeoutField.input.value.trim(),
                    description: descField.input.value.trim(),
                    trust: trustCb.checked,
                    disabled: disabledCb.checked,
                  },
                })
                .then(() => {
                  editingForm = null;
                  return load("Saved MCP server.");
                })
                .catch((e) => load(formatError(e), true));
            }),
            btn("Cancel", "btn btn-sm btn-outline-secondary", () => {
              editingForm = null;
              void load();
            }),
          ]),
        );
        container.appendChild(formBox);
      }
    };

    await load();
  }

  private async renderTools(
    container: HTMLElement,
    sessionId: string,
    onManageMCP: () => void,
  ): Promise<void> {
    let filterQuery = "";

    const load = async (flash = "", isErr = false): Promise<void> => {
      clearNode(container);
      const data = await rpc.toolsList(sessionId);

      if (flash) {
        container.appendChild(
          el("div", {
            className: isErr ? "alert alert-danger py-2 small" : "alert alert-info py-2 small",
            text: flash,
          }),
        );
      }

      container.appendChild(
        el("div", { className: "d-flex justify-content-between align-items-center mb-3" }, [
          btn("Manage MCP Servers", "btn btn-sm btn-outline-light", onManageMCP),
          btn("Refresh Discovery", "btn btn-sm btn-outline-info", () => {
            void rpc
              .toolsReload(sessionId)
              .then(() => load("Refreshed MCP tools."))
              .catch((e) => load(formatError(e), true));
          }),
        ]),
      );

      const filterId = "tools-inventory-filter";
      const searchInput = el("input", {
        id: filterId,
        className: "form-control form-control-sm bg-dark text-light border-secondary mb-3",
        attrs: {
          type: "search",
          placeholder: "Filter built-in and MCP tools...",
          value: filterQuery,
        },
      });
      searchInput.value = filterQuery;
      const resultsBox = el("div");

      const renderFiltered = (): void => {
        clearNode(resultsBox);
        filterQuery = searchInput.value;
        const q = filterQuery.trim().toLowerCase();

        resultsBox.appendChild(
          el("h3", { className: "h6 text-info mb-2", text: "Built-in & Skill Tools (Read-Only)" }),
        );
        const filteredBuiltins = data.builtins.filter((b) => {
          if (!q) return true;
          return (
            b.name.toLowerCase().includes(q) ||
            (b.description ?? "").toLowerCase().includes(q) ||
            (b.source ?? "").toLowerCase().includes(q)
          );
        });
        const builtList = el("div", { className: "list-group mb-3" });
        if (filteredBuiltins.length === 0) {
          builtList.appendChild(
            el("div", {
              className: "list-group-item bg-dark text-secondary border-secondary small py-1",
              text: q ? "No built-in tools match filter." : "No built-in tools.",
            }),
          );
        } else {
          for (const b of filteredBuiltins) {
            builtList.appendChild(
              el("div", { className: "list-group-item bg-dark text-light border-secondary py-1" }, [
                el("code", { className: "me-2 text-light", text: b.name }),
                ...(b.source
                  ? [el("span", { className: "badge text-bg-secondary me-2", text: b.source })]
                  : []),
                el("span", { className: "small text-secondary", text: b.description ?? "" }),
              ]),
            );
          }
        }
        resultsBox.appendChild(builtList);

        resultsBox.appendChild(el("h3", { className: "h6 text-info mb-2", text: "MCP Tools" }));
        if (data.servers.length === 0) {
          resultsBox.appendChild(
            el("p", { className: "text-secondary small", text: "No MCP servers configured." }),
          );
          return;
        }

        let visibleServerCount = 0;
        for (const g of data.servers) {
          const serverMatches =
            !q ||
            g.server.toLowerCase().includes(q) ||
            (g.scope ?? "").toLowerCase().includes(q);
          const matchingTools = serverMatches
            ? g.tools
            : g.tools.filter(
                (t) =>
                  t.name.toLowerCase().includes(q) ||
                  t.wireName.toLowerCase().includes(q) ||
                  (t.description ?? "").toLowerCase().includes(q),
              );
          if (q && !serverMatches && matchingTools.length === 0) {
            continue;
          }
          visibleServerCount++;

          const sec = el("section", { className: "border border-secondary rounded p-2 mb-2 bg-dark" });
          sec.appendChild(
            el("div", { className: "fw-semibold small mb-2 d-flex flex-wrap align-items-center" }, [
              el("span", { text: `${g.server} (${g.status || "idle"})` }),
              ...(g.scope === "project"
                ? [el("span", { className: "badge text-bg-info ms-2", text: "[project]" })]
                : []),
              ...(g.err ? [el("span", { className: "text-danger ms-2", text: g.err })] : []),
            ]),
          );
          for (const t of matchingTools) {
            sec.appendChild(
              el("div", { className: "d-flex justify-content-between align-items-center border-top border-secondary-subtle py-1 gap-2" }, [
                el("div", { className: "min-w-0" }, [
                  el("code", { className: "small", text: t.name }),
                  ...(t.description
                    ? [el("div", { className: "small text-secondary text-truncate", text: t.description })]
                    : []),
                ]),
                el("div", { className: "d-flex gap-1" }, [
                  btn(
                    t.enabled ? "Enabled" : "Disabled",
                    t.enabled ? "btn btn-sm btn-success py-0" : "btn btn-sm btn-outline-secondary py-0",
                    () => {
                      void rpc
                        .toolsToggle({ sessionId, server: g.server, tool: t.name, enabled: !t.enabled })
                        .then(() => load())
                        .catch((e) => load(formatError(e), true));
                    },
                  ),
                  btn(
                    t.readOnlyFromHint ? "RO (hint)" : t.readOnly ? "Read-Only" : "Read/Write",
                    t.readOnly ? "btn btn-sm btn-outline-info py-0" : "btn btn-sm btn-outline-secondary py-0",
                    () => {
                      if (t.readOnlyFromHint) return;
                      void rpc
                        .toolsToggle({ sessionId, server: g.server, tool: t.name, readOnly: !t.readOnly })
                        .then(() => load())
                        .catch((e) => load(formatError(e), true));
                    },
                  ),
                ]),
              ]),
            );
          }
          resultsBox.appendChild(sec);
        }

        if (visibleServerCount === 0) {
          resultsBox.appendChild(
            el("p", { className: "text-secondary small", text: "No MCP tools match filter." }),
          );
        }
      };

      searchInput.addEventListener("input", renderFiltered);
      container.append(
        el("label", { className: "visually-hidden", text: "Filter tools", attrs: { for: filterId } }),
        searchInput,
        resultsBox,
      );
      renderFiltered();
    };

    await load();
  }

  private async renderPrompts(
    container: HTMLElement,
    sessionId: string,
    ws: WorkspaceController,
  ): Promise<void> {
    let scope: "global" | "project" = "project";
    let editingName = "";
    let editingBody = "";
    let isCreating = false;

    const load = async (flash = "", isErr = false): Promise<void> => {
      clearNode(container);
      const data = await rpc.promptsList(sessionId);
      if (!data.projectAvailable) scope = "global";

      if (flash) {
        container.appendChild(
          el("div", {
            className: isErr ? "alert alert-danger py-2 small" : "alert alert-info py-2 small",
            text: flash,
          }),
        );
      }

      container.appendChild(
        renderScopeBar(scope, data.projectAvailable, (next) => {
          scope = next;
          void load();
        }),
      );

      container.appendChild(
        el("div", { className: "d-flex justify-content-between align-items-center mb-2" }, [
          el("span", {
            className: "small text-secondary font-monospace",
            text: `Active: ${data.currentId || "(default)"}`,
          }),
          el("div", { className: "d-flex gap-1" }, [
            btn("Clear Scope Override", "btn btn-sm btn-outline-secondary", () => {
              void rpc
                .promptsSelect({ sessionId, presetId: "", scope })
                .then((r) => {
                  void ws.refreshActiveSessionSnapshot();
                  return load(r.info || "Cleared system prompt override.");
                })
                .catch((e) => load(formatError(e), true));
            }),
            btn("+ New Custom Prompt", "btn btn-sm btn-primary", () => {
              isCreating = true;
              editingName = "";
              editingBody = "";
              void load();
            }),
          ]),
        ]),
      );

      const list = el("div", { className: "list-group mb-3" });
      for (const pr of data.presets) {
        const active = data.currentId === pr.id;
        list.appendChild(
          el(
            "div",
            {
              className:
                "list-group-item bg-dark text-light border-secondary d-flex justify-content-between align-items-center",
            },
            [
              el("div", undefined, [
                el("span", { className: "fw-medium me-2", text: pr.label }),
                el("code", { className: "small text-info", text: pr.id }),
              ]),
              btn(
                active ? "Selected" : "Select",
                active ? "btn btn-sm btn-success" : "btn btn-sm btn-outline-light",
                () => {
                  void rpc
                    .promptsSelect({ sessionId, presetId: pr.id, scope })
                    .then((r) => {
                      void ws.refreshActiveSessionSnapshot();
                      return load(r.info || `Selected ${pr.id}.`);
                    })
                    .catch((e) => load(formatError(e), true));
                },
              ),
            ],
          ),
        );
      }

      for (const cname of data.customNames) {
        const active = data.currentId === cname;
        list.appendChild(
          el(
            "div",
            {
              className:
                "list-group-item bg-dark text-light border-secondary d-flex justify-content-between align-items-center",
            },
            [
              el("div", undefined, [
                el("code", { className: "text-warning me-2", text: cname }),
                el("span", { className: "badge text-bg-secondary", text: "custom" }),
              ]),
              el("div", { className: "d-flex gap-1" }, [
                btn(
                  active ? "Selected" : "Select",
                  active ? "btn btn-sm btn-success" : "btn btn-sm btn-outline-light",
                  () => {
                    void rpc
                      .promptsSelect({ sessionId, presetId: cname, scope })
                      .then((r) => {
                        void ws.refreshActiveSessionSnapshot();
                        return load(r.info || `Selected ${cname}.`);
                      })
                      .catch((e) => load(formatError(e), true));
                  },
                ),
                btn("Edit", "btn btn-sm btn-outline-info", () => {
                  void rpc
                    .promptsGet(sessionId, cname)
                    .then((res) => {
                      isCreating = false;
                      editingName = res.name;
                      editingBody = res.body;
                      return load();
                    })
                    .catch((e) => load(formatError(e), true));
                }),
                btn("Delete", "btn btn-sm btn-outline-danger", () => {
                  void confirmAction({
                    title: "Delete custom prompt",
                    body: `Delete custom system prompt "${cname}"?`,
                    confirmLabel: "Delete",
                    danger: true,
                  }).then((ok) => {
                    if (!ok) return;
                    return rpc
                      .promptsDelete(sessionId, cname)
                      .then((r) => load(r.info || `Deleted ${cname}.`))
                      .catch((e) => load(formatError(e), true));
                  });
                }),
              ]),
            ],
          ),
        );
      }
      container.appendChild(list);

      if (isCreating || editingName) {
        const nameInp = el("input", {
          id: "cp-name",
          className: "form-control form-control-sm bg-black text-light border-secondary mb-2 font-monospace",
          attrs: { type: "text", value: editingName, placeholder: "prompt-name" },
        });
        const bodyArea = el("textarea", {
          id: "cp-body",
          className: "form-control form-control-sm bg-black text-light border-secondary mb-1 font-monospace",
          attrs: { rows: "6", placeholder: "Custom system prompt instructions..." },
        });
        bodyArea.value = editingBody;

        const byteCounterEl = el("div", { className: "small font-monospace text-secondary mb-2" });
        const syncByteCounter = (): void => {
          const byteLen = UTF8_ENCODER.encode(bodyArea.value).length;
          const overLimit = byteLen > MAX_CUSTOM_PROMPT_BYTES;
          byteCounterEl.className = overLimit
            ? "small font-monospace text-warning fw-semibold mb-2"
            : "small font-monospace text-secondary mb-2";
          byteCounterEl.textContent = overLimit
            ? `${byteLen.toLocaleString()} / ${MAX_CUSTOM_PROMPT_BYTES.toLocaleString()} bytes (exceeds limit)`
            : `${byteLen.toLocaleString()} / ${MAX_CUSTOM_PROMPT_BYTES.toLocaleString()} bytes`;
        };
        bodyArea.addEventListener("input", syncByteCounter);
        syncByteCounter();

        container.appendChild(
          el("section", { className: "border border-secondary rounded p-3 bg-dark" }, [
            el("label", { className: "form-label small", text: "Prompt Name", attrs: { for: "cp-name" } }),
            nameInp,
            el("label", { className: "form-label small", text: "Prompt Body", attrs: { for: "cp-body" } }),
            bodyArea,
            byteCounterEl,
            el("div", { className: "d-flex gap-2" }, [
              btn("Save Custom Prompt", "btn btn-sm btn-success", () => {
                const newName = nameInp.value.trim();
                const savePromise =
                  !isCreating && editingName && newName !== editingName
                    ? rpc
                        .promptsSave({ sessionId, name: newName, renameFrom: editingName })
                        .then(() => rpc.promptsSave({ sessionId, name: newName, body: bodyArea.value }))
                    : rpc.promptsSave({
                        sessionId,
                        name: newName,
                        body: bodyArea.value,
                        create: isCreating,
                      });
                void savePromise
                  .then((r) => {
                    isCreating = false;
                    editingName = "";
                    return load(r.info || `Saved ${newName}.`);
                  })
                  .catch((e) => load(formatError(e), true));
              }),
              btn("Import File...", "btn btn-sm btn-outline-info", () => {
                void rpc
                  .pickPromptFile()
                  .then((picked) => {
                    if (!picked.body) return;
                    if (nameInp.value.trim() === "") nameInp.value = picked.name;
                    bodyArea.value = picked.body;
                    syncByteCounter();
                    bodyArea.focus();
                  })
                  .catch((e) => load(formatError(e), true));
              }),
              btn("Cancel", "btn btn-sm btn-outline-secondary", () => {
                isCreating = false;
                editingName = "";
                void load();
              }),
            ]),
          ]),
        );
      }

      await renderMemoryAndConstraintsSection(container, sessionId, ws);
    };

    await load();
  }

  private async renderBgProc(sessionId: string): Promise<void> {
    clearNode(this.bodyEl);
    const container = el("div");
    this.bodyEl.appendChild(container);

    let selectedPid = 0;
    let latestProcs: BgProcItem[] = [];
    let renderedOutputPid = 0;
    let outputPreEl: HTMLPreElement | null = null;
    let pollInFlight = false;

    const flashBox = el("div");
    const filterId = "bgproc-filter";
    const filterInput = el("input", {
      id: filterId,
      className: "form-control form-control-sm bg-dark text-light border-secondary",
      attrs: { type: "search", placeholder: "Filter by command or PID..." },
    });
    const toolbar = el("div", { className: "d-flex align-items-center gap-2 mb-2" }, [
      el("label", {
        className: "visually-hidden",
        text: "Filter background processes",
        attrs: { for: filterId },
      }),
      filterInput,
      btn("Refresh", "btn btn-sm btn-outline-info flex-shrink-0", () => {
        void refresh();
      }),
    ]);
    const listBox = el("div");
    const outputBox = el("div");
    container.append(flashBox, toolbar, listBox, outputBox);

    const setFlash = (msg: string, isErr = false): void => {
      clearNode(flashBox);
      if (!msg) return;
      flashBox.appendChild(
        el("div", {
          className: isErr ? "alert alert-danger py-2 small" : "alert alert-info py-2 small",
          text: msg,
        }),
      );
    };

    const renderList = (): void => {
      clearNode(listBox);
      if (latestProcs.length === 0) {
        listBox.appendChild(
          el("p", {
            className: "text-secondary small",
            text: "No background processes in this session.",
          }),
        );
        return;
      }

      const q = filterInput.value.trim().toLowerCase();
      const filtered = latestProcs.filter((p) => {
        if (!q) return true;
        return (
          String(p.pid).includes(q) ||
          p.command.toLowerCase().includes(q) ||
          (p.logPath ?? "").toLowerCase().includes(q)
        );
      });

      if (filtered.length === 0) {
        listBox.appendChild(
          el("p", {
            className: "text-secondary small",
            text: "No background processes match filter.",
          }),
        );
        return;
      }

      const nowMs = Date.now();
      const list = el("div", { className: "list-group mb-3" });
      for (const p of filtered) {
        const isSelected = selectedPid === p.pid;
        list.appendChild(
          el(
            "div",
            {
              className:
                "list-group-item bg-dark text-light border-secondary d-flex justify-content-between align-items-start gap-2",
            },
            [
              el("div", { className: "min-w-0" }, [
                el("div", { className: "d-flex flex-wrap align-items-center gap-2" }, [
                  el("code", { className: "text-info", text: `PID ${p.pid}` }),
                  el("span", {
                    className:
                      p.status === "running"
                        ? "badge text-bg-success"
                        : "badge text-bg-secondary",
                    text: p.status === "running" ? "running" : `exited (${p.exitCode})`,
                  }),
                  ...(p.startedAt
                    ? [
                        el("span", {
                          className: "small text-secondary font-monospace",
                          text: formatBgStartedAt(p.startedAt, p.status, nowMs),
                          title: p.startedAt,
                        }),
                      ]
                    : []),
                ]),
                el("div", {
                  className: "small font-monospace text-truncate mt-1",
                  text: p.command,
                  title: p.command,
                }),
                ...(p.logPath
                  ? [
                      el("div", {
                        className: "small text-secondary font-monospace text-truncate",
                        text: p.logPath,
                        title: p.logPath,
                      }),
                    ]
                  : []),
              ]),
              el("div", { className: "d-flex gap-1 flex-shrink-0" }, [
                btn(
                  "Logs",
                  isSelected ? "btn btn-sm btn-info" : "btn btn-sm btn-outline-light",
                  () => {
                    selectedPid = p.pid;
                    void refresh();
                  },
                ),
                ...(p.status === "running"
                  ? [
                      btn("Kill", "btn btn-sm btn-outline-danger", () => {
                        void rpc
                          .bgProcKill(sessionId, p.pid)
                          .then(() => refresh(`Terminated PID ${p.pid}.`))
                          .catch((e) => setFlash(formatError(e), true));
                      }),
                    ]
                  : []),
              ]),
            ],
          ),
        );
      }
      listBox.appendChild(list);
    };

    const renderOutput = (pid: number, text: string): void => {
      if (pid <= 0) {
        clearNode(outputBox);
        renderedOutputPid = 0;
        outputPreEl = null;
        return;
      }
      const display = text || "(empty output)";
      if (renderedOutputPid === pid && outputPreEl && outputPreEl.isConnected) {
        if (outputPreEl.textContent !== display) {
          outputPreEl.textContent = display;
        }
        return;
      }
      clearNode(outputBox);
      outputPreEl = el("pre", {
        className: "sag-pty-screen font-monospace",
        text: display,
      });
      renderedOutputPid = pid;
      outputBox.appendChild(
        el("section", undefined, [
          el("h3", { className: "h6 small text-secondary", text: `Tail Log: PID ${pid}` }),
          outputPreEl,
        ]),
      );
    };

    const refresh = async (flash?: string, isErr = false): Promise<void> => {
      if (flash !== undefined) {
        setFlash(flash, isErr);
      }
      if (pollInFlight) return;
      pollInFlight = true;
      try {
        const data = await rpc.bgProcList(sessionId);
        if (!container.isConnected) return;
        latestProcs = data.processes;
        this.workspace?.noteBgProcs(sessionId, data.processes);
        renderList();
        if (selectedPid > 0) {
          const out = await rpc.bgProcOutput(sessionId, selectedPid);
          if (!container.isConnected) return;
          renderOutput(selectedPid, out.output);
        } else {
          renderOutput(0, "");
        }
      } catch (e) {
        if (container.isConnected) {
          setFlash(formatError(e), true);
        }
      } finally {
        pollInFlight = false;
      }
    };

    filterInput.addEventListener("input", renderList);

    let pollTimer = 0;
    const stopPolling = (): void => {
      if (pollTimer !== 0) {
        window.clearInterval(pollTimer);
        pollTimer = 0;
      }
    };
    pollTimer = window.setInterval(() => {
      if (!container.isConnected) {
        stopPolling();
        return;
      }
      if (!this.dialogEl.open) {
        clearNode(this.bodyEl);
        stopPolling();
        return;
      }
      void refresh();
    }, BG_PROC_POLL_INTERVAL_MS);
    this.dialogEl.addEventListener(
      "close",
      () => {
        if (container.isConnected) {
          container.remove();
        }
        stopPolling();
      },
      { once: true },
    );

    await refresh();
  }

  private async renderSessions(ws: WorkspaceController): Promise<void> {
    clearNode(this.bodyEl);

    const flashBox = el("div");
    const filterId = "sess-pick-filter";
    const filter = el("input", {
      id: filterId,
      className: "form-control form-control-sm bg-dark text-light border-secondary mb-2",
      attrs: {
        type: "search",
        placeholder: "Filter sessions by title, branch, project, or checkpoint...",
      },
    });
    const showArchivedCb = el("input", {
      id: "sess-pick-archived",
      className: "form-check-input",
      attrs: { type: "checkbox" },
    });
    const archivedWrap = el("div", { className: "form-check mb-2" });
    const list = el("div", { className: "list-group" });
    const checkpointsSection = el("section", {
      className: "mt-3 pt-3 border-top border-secondary",
    });

    this.bodyEl.append(
      flashBox,
      el("label", { className: "visually-hidden", text: "Filter sessions", attrs: { for: filterId } }),
      filter,
      archivedWrap,
      list,
      checkpointsSection,
    );

    let sessions: SessionSummary[] = [];
    let checkpoints: CheckpointSummary[] = [];
    let activeIndex = 0;
    let visibleItems: Array<{ el: HTMLButtonElement; activate: () => void }> = [];

    const showFlash = (msg: string, isErr = false): void => {
      clearNode(flashBox);
      if (!msg) return;
      flashBox.appendChild(
        el("div", {
          className: isErr ? "alert alert-danger py-2 small" : "alert alert-info py-2 small",
          text: msg,
        }),
      );
    };

    const render = (scrollActive = false): void => {
      const currentSessionId = ws.getActiveSession()?.handle.sessionId ?? "";
      const archivedCount = sessions.filter((s) => s.archived).length;
      clearNode(archivedWrap);
      if (archivedCount > 0) {
        archivedWrap.hidden = false;
        archivedWrap.append(
          showArchivedCb,
          el("label", {
            className: "form-check-label small text-secondary",
            text: `Show archived (${archivedCount})`,
            attrs: { for: "sess-pick-archived" },
          }),
        );
      } else {
        archivedWrap.hidden = true;
      }

      clearNode(list);
      visibleItems = [];
      const q = filter.value.trim().toLowerCase();
      const includeArchived = showArchivedCb.checked;

      for (const s of sessions) {
        if (s.archived && !s.live && !includeArchived) continue;
        const hay = `${s.title ?? ""} ${s.root ?? ""} ${s.branch ?? ""} ${s.model ?? ""} ${s.sessionId}`.toLowerCase();
        if (q && !hay.includes(q)) continue;

        const isCurrent = currentSessionId !== "" && s.sessionId === currentSessionId;
        const badges: HTMLElement[] = [];
        if (isCurrent) {
          badges.push(el("span", { className: "badge text-bg-info", text: "Current" }));
        }
        if (s.temporary) {
          badges.push(el("span", { className: "badge text-bg-warning", text: "Temp" }));
        }
        if (s.archived) {
          badges.push(el("span", { className: "badge text-bg-secondary", text: "Archived" }));
        }
        if (s.live) {
          badges.push(el("span", { className: "badge text-bg-success", text: "Live" }));
        }

        const msgCount = s.messageCount ?? 0;
        const activate = (): void => {
          if (!s.root) return;
          this.close();
          void ws.resumeAndActivate(s.root, s.sessionId, s.hostId ?? "");
        };
        const item = el(
          "button",
          {
            className:
              "list-group-item list-group-item-action bg-dark text-light border-secondary d-flex justify-content-between align-items-center gap-2",
            attrs: { type: "button" },
          },
          [
            el("div", { className: "min-w-0" }, [
              el("div", {
                className: s.temporary
                  ? "fw-medium text-truncate fst-italic"
                  : "fw-medium text-truncate",
                text: s.title || (s.temporary ? "Temporary chat" : s.sessionId),
              }),
              el("div", {
                className: "small text-secondary font-monospace text-truncate",
                text: [
                  s.hostId ? `ssh:${s.hostId}` : "",
                  s.root ? shortPath(s.root) : "",
                  s.branch,
                  s.model,
                  msgCount > 0 ? `${msgCount} msgs` : "",
                  s.updated,
                ]
                  .filter(Boolean)
                  .join(" · "),
              }),
            ]),
            ...(badges.length > 0
              ? [el("div", { className: "d-flex align-items-center gap-1 flex-shrink-0" }, badges)]
              : []),
          ],
        );
        item.addEventListener("click", activate);
        list.appendChild(item);
        visibleItems.push({ el: item, activate });
      }

      if (visibleItems.length === 0) {
        activeIndex = 0;
        list.appendChild(
          el("div", {
            className: "list-group-item bg-dark text-secondary border-secondary small",
            text: q ? "No matching sessions." : "No saved sessions yet.",
          }),
        );
      } else {
        if (activeIndex >= visibleItems.length) {
          activeIndex = 0;
        }
        syncActiveListItem(visibleItems, activeIndex, scrollActive);
      }

      // Saved Checkpoints section.
      clearNode(checkpointsSection);
      const saveCpBtn = btn("+ Save Checkpoint", "btn btn-sm btn-outline-primary", () => {
        if (!currentSessionId) return;
        void promptInput({
          title: "Save Checkpoint",
          label: "Checkpoint tag",
          initial: "",
          confirmLabel: "Save",
          maxLength: CHECKPOINT_TAG_MAX_CHARS,
        }).then((tag) => {
          if (!tag) return;
          return rpc
            .opsInvoke({
              sessionId: currentSessionId,
              path: ["chat", "save"],
              args: tag,
            })
            .then((r) => reloadData(r.messages || `Saved checkpoint "${tag}".`))
            .catch((e) => showFlash(formatError(e), true));
        });
      });
      saveCpBtn.disabled = !currentSessionId;
      if (!currentSessionId) {
        saveCpBtn.title = "Open a project session first";
      }

      checkpointsSection.appendChild(
        el("div", { className: "d-flex justify-content-between align-items-center mb-2" }, [
          el("h3", { className: "h6 text-info mb-0", text: "Saved Checkpoints" }),
          saveCpBtn,
        ]),
      );

      if (!currentSessionId && !ws.getActiveRoot()) {
        checkpointsSection.appendChild(
          el("div", {
            className: "small text-secondary",
            text: "Open a project session to view or save checkpoints.",
          }),
        );
        return;
      }

      const filteredCheckpoints = q
        ? checkpoints.filter((cp) =>
            `${cp.tag} ${cp.model ?? ""} ${cp.updatedAt ?? ""}`.toLowerCase().includes(q),
          )
        : checkpoints;

      const cpList = el("div", { className: "list-group" });
      if (filteredCheckpoints.length === 0) {
        cpList.appendChild(
          el("div", {
            className: "list-group-item bg-dark text-secondary border-secondary small",
            text: q ? "No matching checkpoints." : "No saved checkpoints in this workspace.",
          }),
        );
      } else {
        for (const cp of filteredCheckpoints) {
          const cpMsgs = cp.messageCount ?? 0;
          const cpMeta = [
            cp.model,
            cpMsgs > 0 ? `${cpMsgs} msgs` : "",
            cp.updatedAt,
          ]
            .filter(Boolean)
            .join(" · ");

          const resumeBtn = btn("Resume", "btn btn-sm btn-outline-success py-0", () => {
            if (!currentSessionId) return;
            resumeBtn.disabled = true;
            void ws
              .invokeSlashOp("chat resume", cp.tag, {
                onError: (msg) => showFlash(msg, true),
              })
              .then((ok) => {
                if (ok) {
                  this.close();
                } else {
                  resumeBtn.disabled = false;
                }
              });
          });
          resumeBtn.disabled = !currentSessionId;

          const deleteBtn = btn("Delete", "btn btn-sm btn-outline-danger py-0", () => {
            if (!currentSessionId) return;
            void confirmAction({
              title: "Delete Checkpoint",
              body: `Delete saved checkpoint "${cp.tag}"?`,
              confirmLabel: "Delete",
              danger: true,
            }).then((ok) => {
              if (!ok) return;
              return rpc
                .opsInvoke({
                  sessionId: currentSessionId,
                  path: ["chat", "delete"],
                  args: cp.tag,
                })
                .then((r) => reloadData(r.messages || `Deleted checkpoint "${cp.tag}".`))
                .catch((e) => showFlash(formatError(e), true));
            });
          });
          deleteBtn.disabled = !currentSessionId;

          cpList.appendChild(
            el(
              "div",
              {
                className:
                  "list-group-item bg-dark text-light border-secondary d-flex justify-content-between align-items-center gap-2 py-2",
              },
              [
                el("div", { className: "min-w-0" }, [
                  el("code", { className: "text-info fw-semibold", text: cp.tag }),
                  ...(cpMeta
                    ? [
                        el("div", {
                          className: "small text-secondary font-monospace text-truncate",
                          text: cpMeta,
                        }),
                      ]
                    : []),
                ]),
                el("div", { className: "d-flex gap-1 flex-shrink-0" }, [resumeBtn, deleteBtn]),
              ],
            ),
          );
        }
      }
      checkpointsSection.appendChild(cpList);
    };

    const reloadData = async (flash = "", isErr = false, isInitial = false): Promise<void> => {
      showFlash(flash, isErr);
      await ws.refreshLists();
      sessions = ws.getSessionSummaries();
      const activeRoot = ws.getActiveRoot();
      const activeHostId = ws.getActiveHostId();
      if (activeRoot) {
        try {
          const res = await rpc.sessionList(projectWorkspaceKey(activeHostId, activeRoot), "");
          checkpoints = res.checkpoints ?? [];
        } catch {
          checkpoints = [];
        }
      } else {
        checkpoints = [];
      }
      if (isInitial) {
        const curSid = ws.getActiveSession()?.handle.sessionId ?? "";
        const visibleForInit = sessions.filter(
          (s) => !(s.archived && !s.live && !showArchivedCb.checked),
        );
        const curIdx = curSid
          ? visibleForInit.findIndex((s) => s.sessionId === curSid)
          : -1;
        activeIndex = curIdx >= 0 ? curIdx : 0;
      }
      render(isInitial);
    };

    filter.addEventListener("input", () => {
      activeIndex = 0;
      render(false);
    });
    filter.addEventListener("keydown", (ev) => {
      if (ev.key === "ArrowDown") {
        if (visibleItems.length === 0) return;
        ev.preventDefault();
        activeIndex = (activeIndex + 1) % visibleItems.length;
        syncActiveListItem(visibleItems, activeIndex, true);
        return;
      }
      if (ev.key === "ArrowUp") {
        if (visibleItems.length === 0) return;
        ev.preventDefault();
        activeIndex = (activeIndex - 1 + visibleItems.length) % visibleItems.length;
        syncActiveListItem(visibleItems, activeIndex, true);
        return;
      }
      if (ev.key === "Enter") {
        const chosen = visibleItems[activeIndex];
        if (!chosen) return;
        ev.preventDefault();
        chosen.activate();
      }
    });
    showArchivedCb.addEventListener("change", () => {
      activeIndex = 0;
      render(false);
    });

    await reloadData("", false, true);
    filter.focus();
  }

  /**
   * Create New Workspace: target host (with inline "add SSH host"), a folder
   * path with autocomplete for whichever host is selected, and a Browse
   * button that opens the native chooser locally or an inline remote picker.
   */
  private renderNewProject(ws: WorkspaceController): void {
    clearNode(this.bodyEl);
    const isMac = clientIsMac(navigator.userAgent);
    const isWindows = /Windows/.test(navigator.userAgent);
    const localSep = isWindows ? "\\" : "/";
    const localSource: PathSource = {
      key: "local",
      listDirs: (dir) => rpc.listLocalDirs(dir),
      separator: localSep,
      windows: isWindows,
      debounceMs: LOCAL_DEBOUNCE_MS,
    };
    let hosts = ws.getRemoteHosts();
    const preferred = ws.getSelectedRemoteHostId();
    let activeHost = hosts.some((h) => h.id === preferred) ? preferred : "";
    const sourceFor = (hostId: string): PathSource =>
      hostId ? remotePathSource(hostId) : localSource;
    const sepFor = (hostId: string): string => (hostId ? "/" : localSep);

    const hostSel = el("select", {
      id: "new-proj-host",
      className: "form-select form-select-sm bg-black text-light border-secondary mb-2",
    });
    const fillHostOptions = (): void => {
      clearNode(hostSel);
      hostSel.append(
        el("option", { text: isMac ? "Local (this Mac)" : "Local (this computer)", attrs: { value: "" } }),
        ...hosts.map((h) =>
          el("option", { text: `SSH: ${h.label || h.id} (${h.ssh})`, attrs: { value: h.id } }),
        ),
        addSshHostOption(),
      );
      hostSel.value = activeHost;
    };
    fillHostOptions();
    const addHostSlot = el("div");
    const pickerSlot = el("div");

    const pathInp = el("input", {
      id: "new-proj-path",
      className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
      attrs: {
        type: "text",
        placeholder: isWindows ? "C:\\path\\to\\new-project" : "~/path/to/new-project",
      },
    });
    const pathAc = attachPathAutocomplete(pathInp, sourceFor(activeHost));

    // Seed the SSH host's default folder, but never clobber what the user typed.
    let seeded = "";
    const seedDefaultRoot = (): void => {
      if (pathInp.value !== "" && pathInp.value !== seeded) return;
      const root = hosts.find((h) => h.id === activeHost)?.defaultRoot ?? "";
      seeded = root ? (root.endsWith("/") ? root : `${root}/`) : "";
      pathInp.value = seeded;
    };
    seedDefaultRoot();

    const selectHost = (hostId: string): void => {
      activeHost = hostId;
      hostSel.value = hostId;
      clearNode(pickerSlot);
      pathAc.setSource(sourceFor(hostId));
      seedDefaultRoot();
    };

    hostSel.addEventListener("change", () => {
      if (hostSel.value !== ADD_SSH_HOST_VALUE) {
        clearNode(addHostSlot);
        selectHost(hostSel.value);
        return;
      }
      clearNode(addHostSlot);
      clearNode(pickerSlot);
      addHostSlot.appendChild(
        renderInlineAddHostForm({
          aliases: ws.getSSHAliases(),
          existingHosts: hosts,
          onSelectExisting: (id) => {
            clearNode(addHostSlot);
            selectHost(id);
            pathInp.focus();
          },
          onSaved: async (saved) => {
            await ws.refreshLists();
            hosts = ws.getRemoteHosts();
            if (!hosts.some((h) => h.id === saved.id)) hosts = [...hosts, saved];
            clearNode(addHostSlot);
            activeHost = saved.id;
            fillHostOptions();
            selectHost(saved.id);
            pathInp.focus();
          },
          onCancel: () => {
            clearNode(addHostSlot);
            hostSel.value = activeHost;
          },
        }),
      );
    });

    // Folder the remote picker should open on: the typed folder (or its
    // parent while a name is half-typed), else the host's home.
    const pickerStart = (): string => {
      const parts = splitPathForCompletion(pathInp.value.trim());
      return parts ? parts.dir : "";
    };
    const placeChosenFolder = (folder: string): void => {
      const sep = sepFor(activeHost);
      pathInp.value = folder.endsWith(sep) ? folder : `${folder}${sep}`;
      pathInp.focus();
      pathInp.setSelectionRange(pathInp.value.length, pathInp.value.length);
    };
    const browseBtn = btn("Browse…", "btn btn-sm btn-outline-light flex-shrink-0", () => {
      if (!activeHost) {
        void rpc
          .pickProjectFolder()
          .then((folder) => {
            if (folder) placeChosenFolder(folder);
          })
          .catch((e) => showError(formatError(e)));
        return;
      }
      if (pickerSlot.firstChild) {
        clearNode(pickerSlot);
        return;
      }
      pickerSlot.appendChild(
        renderInlineRemoteFolderPicker({
          hostId: activeHost,
          initialPath: pickerStart(),
          onPick: (folder) => {
            clearNode(pickerSlot);
            placeChosenFolder(folder);
          },
          onClose: () => clearNode(pickerSlot),
        }),
      );
    });
    browseBtn.title = "Choose the parent folder, then type the new folder name";

    const gitCb = el("input", {
      id: "new-proj-git",
      className: "form-check-input me-2",
      attrs: { type: "checkbox" },
    });
    gitCb.checked = true;
    const errBox = el("div");
    const showError = (msg: string): void => {
      clearNode(errBox);
      errBox.appendChild(el("div", { className: "alert alert-danger py-2 small", text: msg }));
    };

    // project/create needs an absolute path; the daemon does not expand "~".
    const resolvePath = async (raw: string, hostId: string): Promise<string> => {
      const sep = sepFor(hostId);
      const src = sourceFor(hostId);
      let home = pathAc.homeFor(src.key);
      if (raw.startsWith("~") && !home) {
        home = (await src.listDirs("~")).home ?? "";
      }
      let out = expandLeadingTilde(raw, home, sep);
      while (out.length > 1 && (out.endsWith("/") || (sep === "\\" && out.endsWith("\\")))) {
        out = out.slice(0, -1);
      }
      return out;
    };

    let creating = false;
    const createBtn = btn("Create & Open Workspace", "btn btn-sm btn-primary", () => {
      void create();
    });
    const create = async (): Promise<void> => {
      const raw = pathInp.value.trim();
      if (creating) return;
      if (!raw) {
        showError("Enter the folder to create.");
        pathInp.focus();
        return;
      }
      const chosenHost = activeHost;
      creating = true;
      createBtn.disabled = true;
      try {
        const target = await resolvePath(raw, chosenHost);
        const proj = await rpc.projectCreate(target, gitCb.checked, chosenHost);
        this.close();
        await ws.openAndSelectProject(proj.root, proj.hostId ?? chosenHost);
      } catch (e) {
        showError(formatError(e));
      } finally {
        creating = false;
        createBtn.disabled = false;
      }
    };
    // Registered after the autocomplete, so an Enter that accepted a
    // suggestion arrives here already defaultPrevented.
    pathInp.addEventListener("keydown", (ev) => {
      if (ev.key === "Enter" && !ev.defaultPrevented) {
        ev.preventDefault();
        void create();
      }
    });

    this.bodyEl.append(
      errBox,
      el("label", { className: "form-label small", text: "Target Host", attrs: { for: "new-proj-host" } }),
      hostSel,
      addHostSlot,
      el("label", { className: "form-label small", text: "Workspace Directory Path", attrs: { for: "new-proj-path" } }),
      el("div", { className: "d-flex gap-2 mb-2" }, [pathAc.wrapper, browseBtn]),
      pickerSlot,
      el("div", { className: "form-check mb-3" }, [
        gitCb,
        el("label", { className: "form-check-label small", text: "Initialize Git repository (git init)", attrs: { for: "new-proj-git" } }),
      ]),
      createBtn,
    );
    pathInp.focus();
  }
}
