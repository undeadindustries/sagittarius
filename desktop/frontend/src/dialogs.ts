import { confirmAction } from "./confirm.ts";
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
import { formatProviderModelLabel, sortActiveModels } from "./format.ts";
import {
  attachPathAutocomplete,
  expandLeadingTilde,
  LOCAL_DEBOUNCE_MS,
  splitPathForCompletion,
  type PathSource,
} from "./path_autocomplete.ts";
import { rpc } from "./rpc.ts";
import { matchSlashOp, operationNeedsArgs } from "./slashops.ts";
import { clientIsMac, primaryShortcutLabel } from "./shortcuts.ts";
import type { MCPServerForm } from "./types.ts";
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

    const renderRows = (): void => {
      clearNode(listWrap);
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
        row.addEventListener("click", () => {
          this.close();
          if (operationNeedsArgs(op)) {
            ws.prefillComposer(`/${op.op} `);
            return;
          }
          void ws.invokeSlashOp(op.op, "");
        });
        listWrap.appendChild(row);
      }
    };

    filterInput.addEventListener("input", renderRows);
    filterInput.addEventListener("keydown", (ev) => {
      if (ev.key === "Enter") {
        const raw = filterInput.value.trim();
        if (raw.startsWith("/")) {
          ev.preventDefault();
          this.close();
          const match = matchSlashOp(raw, ws.getOperations());
          if (match) void ws.invokeSlashOp(match.op, match.args);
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
          let controlWrap: HTMLElement;

          if (r.readOnly) {
            controlWrap = el("span", {
              className: "small text-secondary font-monospace",
              text: r.mergedValue || r.value || r.defaultValue || "",
            });
          } else if (r.kind === "bool" || r.kind === "boolean") {
            const curBool = (r.mergedValue || r.value || r.defaultValue) === "true";
            controlWrap = el("div", { className: "d-flex gap-1" }, [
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
                    ...(ch === (r.value || r.mergedValue || r.defaultValue)
                      ? { selected: "selected" }
                      : {}),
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
            const isSecret = r.kind === "secret";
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
            controlWrap = el("div", { className: "d-flex gap-1" }, [
              inp,
              btn("Save", "btn btn-sm btn-outline-light", () => {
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
                  el("code", { className: "small text-secondary", text: key }),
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
    const renderList = (): void => {
      clearNode(list);
      const q = filterInput.value.trim().toLowerCase();
      for (const m of sortedModels) {
        const label = formatProviderModelLabel(m.displayId || m.providerId, m.model);
        if (q && !label.toLowerCase().includes(q) && !m.displayName.toLowerCase().includes(q)) {
          continue;
        }
        const isCurrent =
          m.providerId === data.currentProviderId && m.model === data.currentModel;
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
        item.addEventListener("click", () => {
          if (m.switchWarning) {
            clearNode(warnBox);
            warnBox.appendChild(
              el(
                "div",
                { className: "alert alert-warning small d-flex justify-content-between align-items-center gap-2" },
                [
                  el("span", { text: m.switchWarning }),
                  btn("Confirm Switch", "btn btn-sm btn-warning", () =>
                    selectModel(m.providerId, m.model),
                  ),
                ],
              ),
            );
            return;
          }
          selectModel(m.providerId, m.model);
        });
        list.appendChild(item);
      }
      if (data.models.length === 0) {
        list.appendChild(
          el("div", {
            className: "text-secondary small p-2",
            text: "No active models configured. Open Providers to discover and curate models.",
          }),
        );
      }
    };

    filterInput.addEventListener("input", renderList);
    this.bodyEl.append(
      scopeContainer,
      warnBox,
      el("label", { className: "visually-hidden", text: "Filter models", attrs: { for: filterId } }),
      filterInput,
      list,
    );
    renderList();
    filterInput.focus();
  }

  private async renderModelsSettings(container: HTMLElement, sessionId: string): Promise<void> {
    let scope: "global" | "project" = "global";
    let selectedIndex = -1;

    const load = async (flash = "", isErr = false): Promise<void> => {
      clearNode(container);
      const data = await rpc.modelsList(sessionId);
      const sortedModels = sortActiveModels(data.models);
      if (!data.projectAvailable) scope = "global";
      if (selectedIndex < 0) {
        const curIdx = sortedModels.findIndex(
          (m) => m.providerId === data.currentProviderId && m.model === data.currentModel,
        );
        selectedIndex = curIdx >= 0 ? curIdx : 0;
      }
      if (selectedIndex >= sortedModels.length) selectedIndex = 0;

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
        container.appendChild(
          el("p", { className: "text-secondary small", text: "No active models configured." }),
        );
        return;
      }

      const selId = "per-model-select";
      const modelSel = el(
        "select",
        {
          id: selId,
          className: "form-select form-select-sm bg-dark text-light border-secondary font-monospace mb-3",
        },
        sortedModels.map((m, idx) =>
          el("option", {
            text: formatProviderModelLabel(m.displayId || m.providerId, m.model),
            attrs: {
              value: String(idx),
              ...(idx === selectedIndex ? { selected: "selected" } : {}),
            },
          }),
        ),
      );
      modelSel.addEventListener("change", () => {
        selectedIndex = Number(modelSel.value) || 0;
        void load();
      });

      container.append(
        el("label", { className: "form-label small", text: "Target Model", attrs: { for: selId } }),
        modelSel,
      );

      const target = sortedModels[selectedIndex];
      if (!target) return;

      if (target.capabilityHint) {
        container.appendChild(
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
        } else {
          control = el("input", {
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
        }

        container.appendChild(
          el("div", { className: "row g-2 align-items-center mb-2" }, [
            el("div", { className: "col-4" }, [
              el("label", {
                className: "col-form-label col-form-label-sm font-monospace",
                text: key,
                attrs: { for: inputId },
              }),
            ]),
            el("div", { className: "col-5" }, [control]),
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

      for (const row of rows) {
        const selId = `route-${tab}-${row.slot}`;
        const scopeProv = scope === "project" ? row.projectProvider : row.globalProvider;
        const scopeMod = scope === "project" ? row.projectModel : row.globalModel;
        const curVal = scopeProv && scopeMod ? `${scopeProv}:::${scopeMod}` : "";
        const inheritLabel =
          scope === "project" && row.globalProvider && row.globalModel
            ? `(inherit global: ${row.globalProvider} / ${row.globalModel})`
            : "(use default)";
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
            ...choices.map((c) => {
              const val = `${c.providerId ?? ""}:::${c.model ?? ""}`;
              return el("option", {
                text: `${c.displayId ?? c.providerId} / ${c.model}`,
                attrs: { value: val, ...(val === curVal ? { selected: "selected" } : {}) },
              });
            }),
          ],
        );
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

        container.appendChild(
          el("div", { className: "row g-2 align-items-center mb-2" }, [
            el("div", { className: "col-4" }, [
              el("label", {
                className: "col-form-label col-form-label-sm fw-semibold font-monospace",
                text: row.slot,
                attrs: { for: selId },
              }),
            ]),
            el("div", { className: "col-8" }, [sel]),
          ]),
        );
      }

      if (tab === "subagents") {
        container.appendChild(
          el("div", { className: "mt-3" }, [
            btn("Reset All Subagent Overrides in Scope", "btn btn-sm btn-outline-warning", () => {
              void rpc
                .modesSet({ sessionId, target: "subagents", scope, resetAll: true })
                .then((r) => load(r.info || "Reset subagent overrides."))
                .catch((e) => load(formatError(e), true));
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
        list.appendChild(
          el(
            "div",
            {
              className:
                "list-group-item bg-dark text-light border-secondary d-flex flex-wrap justify-content-between align-items-center gap-2",
            },
            [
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
              el("div", { className: "d-flex gap-1" }, [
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
                  : [el("span", { className: "small text-secondary", text: "Extension (read-only)" })]),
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
        const bearerField = mkField("mcp-bearer", "Bearer Token (write-only credential)", "", "optional secret token", "password");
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
              void rpc
                .mcpSave({
                  sessionId,
                  originalName: editingOriginal,
                  scope,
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
                          bearer: bearerField.input.value,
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

      container.appendChild(el("h3", { className: "h6 text-info mb-2", text: "Built-in & Skill Tools (Read-Only)" }));
      const builtList = el("div", { className: "list-group mb-3" });
      for (const b of data.builtins) {
        builtList.appendChild(
          el("div", { className: "list-group-item bg-dark text-light border-secondary py-1" }, [
            el("code", { className: "me-2 text-light", text: b.name }),
            el("span", { className: "small text-secondary", text: b.description ?? "" }),
          ]),
        );
      }
      container.appendChild(builtList);

      container.appendChild(el("h3", { className: "h6 text-info mb-2", text: "MCP Tools" }));
      if (data.servers.length === 0) {
        container.appendChild(
          el("p", { className: "text-secondary small", text: "No MCP servers configured." }),
        );
        return;
      }

      for (const g of data.servers) {
        const sec = el("section", { className: "border border-secondary rounded p-2 mb-2 bg-dark" });
        sec.appendChild(
          el("div", { className: "fw-semibold small mb-2" }, [
            el("span", { text: `${g.server} (${g.status || "idle"})` }),
            ...(g.err ? [el("span", { className: "text-danger ms-2", text: g.err })] : []),
          ]),
        );
        for (const t of g.tools) {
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
        container.appendChild(sec);
      }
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
          className: "form-control form-control-sm bg-black text-light border-secondary mb-2 font-monospace",
          attrs: { rows: "6", placeholder: "Custom system prompt instructions..." },
        });
        bodyArea.value = editingBody;

        container.appendChild(
          el("section", { className: "border border-secondary rounded p-3 bg-dark" }, [
            el("label", { className: "form-label small", text: "Prompt Name", attrs: { for: "cp-name" } }),
            nameInp,
            el("label", { className: "form-label small", text: "Prompt Body", attrs: { for: "cp-body" } }),
            bodyArea,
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
    let selectedPid = 0;

    const load = async (flash = "", isErr = false): Promise<void> => {
      clearNode(this.bodyEl);
      const data = await rpc.bgProcList(sessionId);
      this.workspace?.noteBgProcs(sessionId, data.processes);

      if (flash) {
        this.bodyEl.appendChild(
          el("div", {
            className: isErr ? "alert alert-danger py-2 small" : "alert alert-info py-2 small",
            text: flash,
          }),
        );
      }

      this.bodyEl.appendChild(
        el("div", { className: "d-flex justify-content-end mb-2" }, [
          btn("Refresh", "btn btn-sm btn-outline-info", () => {
            void load();
          }),
        ]),
      );

      if (data.processes.length === 0) {
        this.bodyEl.appendChild(
          el("p", { className: "text-secondary small", text: "No background processes in this session." }),
        );
        return;
      }

      const list = el("div", { className: "list-group mb-3" });
      for (const p of data.processes) {
        list.appendChild(
          el(
            "div",
            {
              className:
                "list-group-item bg-dark text-light border-secondary d-flex justify-content-between align-items-center gap-2",
            },
            [
              el("div", { className: "min-w-0" }, [
                el("code", { className: "text-info me-2", text: `PID ${p.pid}` }),
                el("span", {
                  className:
                    p.status === "running"
                      ? "badge text-bg-success me-2"
                      : "badge text-bg-secondary me-2",
                  text: p.status === "running" ? "running" : `exited (${p.exitCode})`,
                }),
                el("span", { className: "small font-monospace text-truncate", text: p.command }),
              ]),
              el("div", { className: "d-flex gap-1" }, [
                btn("Logs", "btn btn-sm btn-outline-light", () => {
                  selectedPid = p.pid;
                  void load();
                }),
                ...(p.status === "running"
                  ? [
                      btn("Kill", "btn btn-sm btn-outline-danger", () => {
                        void rpc
                          .bgProcKill(sessionId, p.pid)
                          .then(() => load(`Terminated PID ${p.pid}.`))
                          .catch((e) => load(formatError(e), true));
                      }),
                    ]
                  : []),
              ]),
            ],
          ),
        );
      }
      this.bodyEl.appendChild(list);

      if (selectedPid > 0) {
        const out = await rpc.bgProcOutput(sessionId, selectedPid);
        this.bodyEl.appendChild(
          el("section", undefined, [
            el("h3", { className: "h6 small text-secondary", text: `Tail Log — PID ${selectedPid}` }),
            el("pre", {
              className: "sag-pty-screen font-monospace",
              text: out.output || "(empty output)",
            }),
          ]),
        );
      }
    };

    await load();
  }

  private async renderSessions(ws: WorkspaceController): Promise<void> {
    clearNode(this.bodyEl);
    await ws.refreshLists();
    const sessions = ws.getSessionSummaries();

    const filterId = "sess-pick-filter";
    const filter = el("input", {
      id: filterId,
      className: "form-control form-control-sm bg-dark text-light border-secondary mb-2",
      attrs: { type: "search", placeholder: "Filter sessions by title, branch, or project..." },
    });
    const archivedCount = sessions.filter((s) => s.archived).length;
    const showArchivedCb = el("input", {
      id: "sess-pick-archived",
      className: "form-check-input",
      attrs: { type: "checkbox" },
    });
    const list = el("div", { className: "list-group" });

    const render = (): void => {
      clearNode(list);
      const q = filter.value.trim().toLowerCase();
      const includeArchived = showArchivedCb.checked;
      for (const s of sessions) {
        if (s.archived && !s.live && !includeArchived) continue;
        const hay = `${s.title ?? ""} ${s.root ?? ""} ${s.branch ?? ""} ${s.sessionId}`.toLowerCase();
        if (q && !hay.includes(q)) continue;
        const badges: HTMLElement[] = [];
        if (s.temporary) {
          badges.push(el("span", { className: "badge text-bg-warning", text: "Temp" }));
        }
        if (s.archived) {
          badges.push(el("span", { className: "badge text-bg-secondary", text: "Archived" }));
        }
        if (s.live) {
          badges.push(el("span", { className: "badge text-bg-success", text: "Live" }));
        }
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
        item.addEventListener("click", () => {
          if (!s.root) return;
          this.close();
          void ws.resumeAndActivate(s.root, s.sessionId, s.hostId ?? "");
        });
        list.appendChild(item);
      }
    };

    filter.addEventListener("input", render);
    showArchivedCb.addEventListener("change", render);
    this.bodyEl.append(
      el("label", { className: "visually-hidden", text: "Filter sessions", attrs: { for: filterId } }),
      filter,
    );
    if (archivedCount > 0) {
      this.bodyEl.append(
        el("div", { className: "form-check mb-2" }, [
          showArchivedCb,
          el("label", {
            className: "form-check-label small text-secondary",
            text: `Show archived (${archivedCount})`,
            attrs: { for: "sess-pick-archived" },
          }),
        ]),
      );
    }
    this.bodyEl.append(list);
    render();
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
