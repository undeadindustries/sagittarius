import { renderAnsiInto } from "./ansi.ts";
import { closeBranchPopover } from "./branch_popover.ts";
import { confirmAction, promptInput } from "./confirm.ts";
import {
  renderMCPAndToolsTab,
  type MCPToolsSubTab,
} from "./dialogs_mcp_tools.ts";
import {
  renderModelsSettingsTab,
  renderModesAndSubagentsTab,
} from "./dialogs_models_modes.ts";
import {
  renderHooksSettingsTab,
  renderPromptsAndMemoryTab,
} from "./dialogs_prompts_hooks.ts";
import {
  renderChatScopeBar,
  renderOnboardingBody,
  renderProvidersBody,
} from "./dialogs_providers.ts";
import { renderGeneralSettingsTab } from "./dialogs_settings_general.ts";
import {
  dialogNameToSettingsTab,
  renderSettingsTabShell,
  type SettingsTabShellHandle,
  type SettingsTabTarget,
} from "./dialogs_settings_tabs.ts";
import {
  ADD_SSH_HOST_VALUE,
  addSshHostOption,
  extractPermissionDeniedInfo,
  formatRemoteHostTarget,
  RemoteSkewCancelled,
  remotePathSource,
  renderInlineAddHostForm,
  renderInlineRemoteFolderPicker,
  renderRemoteBrowseBody,
  renderRemoteHostsBody,
  runWithRemoteBinaryCheck,
} from "./dialogs_remote.ts";
import {
  btn,
  clearNode,
  el,
  formatError,
  isIMEComposing,
  setTextIfChanged,
  shortPath,
} from "./dom.ts";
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
import { closeRowMenu } from "./rowmenu.ts";
import { rpc } from "./rpc.ts";
import {
  matchSlashOp,
  operationNeedsArgs,
  shouldBypassPaletteSelection,
} from "./slashops.ts";
import { clientIsMac, primaryShortcutLabel } from "./shortcuts.ts";
import type {
  BgProcItem,
  CheckpointSummary,
  SessionSummary,
} from "./types.ts";
import type { DialogName, WorkspaceController } from "./workspace.ts";

const BG_PROC_POLL_INTERVAL_MS = 2_000;
const CHECKPOINT_TAG_MAX_CHARS = 80;

/**
 * Extracts the trailing directory basename from a local or remote root path
 * for compact display in the Settings modal header pill.
 */
function rootBasename(root: string): string {
  const trimmed = root.replace(/[\\/]+$/, "");
  if (!trimmed) return root;
  const idx = Math.max(trimmed.lastIndexOf("/"), trimmed.lastIndexOf("\\"));
  return idx >= 0 ? trimmed.slice(idx + 1) : trimmed;
}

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
  private readonly titleBadgeEl: HTMLElement;
  private readonly bodyEl: HTMLElement;
  private workspace: WorkspaceController | null = null;
  private settingsShell: SettingsTabShellHandle | null = null;
  private openSeq = 0;

  constructor() {
    this.titleEl = el("h2", { id: "sag-modal-title", className: "h6 mb-0 fw-semibold" });
    this.titleBadgeEl = el("span", { className: "sag-settings-ws-pill d-none" });
    this.bodyEl = el("div", { className: "sag-dialog-body" });

    const titleGroup = el("div", { className: "d-flex align-items-center gap-2 min-w-0" }, [
      this.titleEl,
      this.titleBadgeEl,
    ]);

    const header = el(
      "div",
      {
        className:
          "d-flex align-items-center justify-content-between gap-2 px-3 py-2 border-bottom border-secondary",
      },
      [
        titleGroup,
        btn(
          "Close (Esc)",
          "btn btn-sm btn-outline-secondary py-0 flex-shrink-0",
          () => {
            void this.requestClose();
          },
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
    this.dialogEl.addEventListener("cancel", (ev) => {
      if (!this.settingsShell) return;
      ev.preventDefault();
      void this.requestClose();
    });
    this.dialogEl.addEventListener("close", () => {
      this.resetHeaderContext();
    });
    document.body.appendChild(this.dialogEl);
  }

  private resetHeaderContext(): void {
    this.settingsShell = null;
    this.titleBadgeEl.textContent = "";
    this.titleBadgeEl.removeAttribute("title");
    this.titleBadgeEl.classList.add("d-none");
  }

  private async requestClose(): Promise<void> {
    if (this.settingsShell) {
      const ok = await this.settingsShell.canClose();
      if (!ok) return;
    }
    this.close();
  }

  public bindWorkspace(ws: WorkspaceController): void {
    this.workspace = ws;
  }

  public close(): void {
    this.openSeq++;
    this.resetHeaderContext();
    if (this.dialogEl.open) {
      this.dialogEl.close();
    }
  }

  public open(name: DialogName): void {
    const ws = this.workspace;
    if (!ws) return;

    closeRowMenu();
    closeBranchPopover();

    const seq = ++this.openSeq;
    this.resetHeaderContext();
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

    const runAsync = (render: (pane: HTMLElement) => Promise<void>): void => {
      const pane = el("div");
      pane.appendChild(
        el("div", { className: "text-secondary small py-2", text: "Loading..." }),
      );
      clearNode(this.bodyEl);
      this.bodyEl.appendChild(pane);
      void render(pane).catch((err: unknown) => {
        if (seq !== this.openSeq || !pane.isConnected) return;
        clearNode(pane);
        pane.appendChild(
          el("div", {
            className: "alert alert-danger small mb-0",
            attrs: { role: "alert" },
            text: formatError(err),
          }),
        );
      });
    };

    const settingsTarget = dialogNameToSettingsTab(name);
    this.dialogEl.classList.toggle("sag-dialog-wide", settingsTarget !== null);

    if (settingsTarget) {
      this.titleEl.textContent = "Settings";
      const root = cur && !cur.handle.general ? cur.handle.root : "";
      if (root) {
        this.titleBadgeEl.textContent = rootBasename(root);
        this.titleBadgeEl.setAttribute("title", root);
        this.titleBadgeEl.classList.remove("d-none");
      }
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
          runAsync((pane) => renderOnboardingBody(pane, sid, ws, () => this.close()));
        }
        break;
      case "model-picker":
        this.titleEl.textContent = "Switch Active Model";
        if (requireSession()) {
          runAsync((pane) => this.renderModelPicker(pane, sid, ws, seq));
        }
        break;
      case "bgproc":
        this.titleEl.textContent = "Background Processes";
        if (requireSession()) {
          runAsync((pane) => this.renderBgProc(pane, sid, seq));
        }
        break;
      case "sessions":
        this.titleEl.textContent = "Resume or Switch Session";
        runAsync((pane) => this.renderSessions(pane, ws, seq));
        break;
      case "open-project":
        this.titleEl.textContent = "Open Project";
        this.renderOpenProject(ws, ws.consumePendingOpenTemporary());
        break;
      case "new-project":
        this.titleEl.textContent = "Create New Workspace";
        this.renderNewProject(ws);
        break;
      case "remote-browse":
        this.titleEl.textContent = "Open Remote Project (SSH)";
        runAsync((pane) =>
          renderRemoteBrowseBody(
            pane,
            ws,
            ws.getPendingBrowseHostId(),
            () => this.close(),
            ws.consumePendingBrowseTemporary(),
          ),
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
    let promptsSubTab: "prompts" | "memory" =
      target.subTab === "memory" ? "memory" : "prompts";
    let mcpSubTab: MCPToolsSubTab =
      target.subTab === "tools"
        ? "tools"
        : target.subTab === "skills"
          ? "skills"
          : "mcp";

    const settingsWs = ws.getSettingsTargetWorkspace();
    const onNotify = (msg: string, isError = false, err?: unknown): void => {
      ws.showPermissionAwareToast(msg, isError, err, {
        root: settingsWs.root,
        hostId: settingsWs.hostId,
      });
    };

    this.settingsShell = renderSettingsTabShell(
      this.bodyEl,
      target.tab,
      Boolean(sid),
      (tab, content, shell) => {
        const activeLeasedBy = ws.getActiveSession()?.handle.status.leasedBy;
        const leasedByTitle = activeLeasedBy
          ? activeLeasedBy.leadTitle || activeLeasedBy.memberName || "Team Lead"
          : "";
        switch (tab) {
          case "general": {
            const initialQuery = ws.consumePendingSettingsSearch();
            return renderGeneralSettingsTab(content, sid, {
              root: settingsWs.root,
              hostId: settingsWs.hostId,
              credentialBackend: ws.getCredentialBackend(),
              ...(initialQuery ? { initialQuery } : {}),
              onRegisterUnsavedGuard: (fn) => shell.registerUnsavedGuard(fn),
              onNotify,
            });
          }
          case "providers":
            return renderProvidersBody(content, sid, ws);
          case "models":
            return renderModelsSettingsTab(content, sid, {
              ...(leasedByTitle ? { leasedByTitle } : {}),
              onOpenTab: (t) => {
                void shell.selectTab(t);
              },
              onRegisterUnsavedGuard: (fn) => shell.registerUnsavedGuard(fn),
              onNotify,
              onModelsChanged: () => {
                void ws.notifyProvidersChanged();
              },
            });
          case "modes":
            return renderModesAndSubagentsTab(
              content,
              sid,
              modesSubTab,
              (next) => {
                modesSubTab = next;
              },
              {
                root: ws.getActiveRoot(),
                hostId: ws.getActiveHostId(),
                ...(leasedByTitle ? { leasedByTitle } : {}),
                onOpenTab: (t) => {
                  void shell.selectTab(t);
                },
                onNotify,
                onModelsChanged: () => {
                  void ws.notifyProvidersChanged();
                },
              },
            );
          case "prompts":
            return renderPromptsAndMemoryTab(
              content,
              sid,
              promptsSubTab,
              (next) => {
                promptsSubTab = next;
              },
              {
                onNotify,
                ...(leasedByTitle ? { leasedByTitle } : {}),
              },
            );
          case "mcp":
            return renderMCPAndToolsTab(
              content,
              sid,
              mcpSubTab,
              (next) => {
                mcpSubTab = next;
              },
              { onNotify },
            );
          case "hooks":
            return renderHooksSettingsTab(content, sid, { onNotify });
          case "ssh":
            return renderRemoteHostsBody(content, ws, (hostId) => {
              ws.openRemoteBrowseDialog(hostId);
            });
        }
      },
    );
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
        label: "New General Chat (No Project)",
        desc: "Start a chat without opening a project folder",
        run: () => {
          this.close();
          void ws.createGeneralSession(false);
        },
      },
      {
        label: "New Temporary General Chat",
        desc: "Start a temporary no-project chat deleted when closed",
        run: () => {
          this.close();
          void ws.createGeneralSession(true);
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
        label: "Toggle Google Chat Bridge",
        desc: "Connect or disconnect the active chat with your Google Chat 1:1 DM (/google-chat)",
        run: () => {
          this.close();
          void ws.toggleGoogleChatBridge();
        },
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
      if (isIMEComposing(ev)) return;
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

  private async renderModelPicker(
    pane: HTMLElement,
    sessionId: string,
    ws: WorkspaceController,
    seq: number,
  ): Promise<void> {
    const data = await rpc.modelsList(sessionId);
    if (seq !== this.openSeq || !pane.isConnected) return;
    clearNode(pane);
    let scope: "chat" | "project" | "global" = "chat";

    const scopeContainer = el("div");
    const refreshScope = (): void => {
      clearNode(scopeContainer);
      scopeContainer.appendChild(
        renderChatScopeBar(scope, data.projectAvailable, (next) => {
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
      if (isIMEComposing(ev)) return;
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
    pane.append(
      scopeContainer,
      warnBox,
      el("label", { className: "visually-hidden", text: "Filter models", attrs: { for: filterId } }),
      filterInput,
      list,
    );
    renderList(true);
    filterInput.focus();
  }

  private async renderBgProc(
    pane: HTMLElement,
    sessionId: string,
    seq: number,
  ): Promise<void> {
    clearNode(pane);
    const container = el("div");
    pane.appendChild(container);

    interface BgProcRowRefs {
      rowEl: HTMLElement;
      statusBadge: HTMLElement;
      startedEl: HTMLElement;
      commandEl: HTMLElement;
      logPathEl: HTMLElement;
      logsBtn: HTMLButtonElement;
      killBtn: HTMLButtonElement;
      killing: boolean;
    }

    let selectedPid = 0;
    let latestProcs: BgProcItem[] = [];
    let lastRenderedPid = 0;
    let lastRenderedOutput = "";
    let outputPreEl: HTMLPreElement | null = null;
    let pollInFlight = false;
    let pendingRefresh = false;
    const rowMap = new Map<number, BgProcRowRefs>();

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
    const emptyMsgEl = el("p", {
      className: "text-secondary small",
    });
    emptyMsgEl.hidden = true;
    const listEl = el("div", { className: "list-group mb-3" });
    listEl.hidden = true;
    const listBox = el("div", undefined, [emptyMsgEl, listEl]);
    const outputBox = el("div");
    container.append(flashBox, toolbar, listBox, outputBox);

    const isAlive = (): boolean => seq === this.openSeq && container.isConnected;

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

    const clearRows = (): void => {
      for (const refs of rowMap.values()) {
        refs.rowEl.remove();
      }
      rowMap.clear();
    };

    const createRowRefs = (p: BgProcItem): BgProcRowRefs => {
      const statusBadge = el("span", {
        className: p.status === "running" ? "badge text-bg-success" : "badge text-bg-secondary",
        text: p.status === "running" ? "running" : `exited (${p.exitCode})`,
      });
      const startedEl = el("span", {
        className: "small text-secondary font-monospace",
      });
      const commandEl = el("div", {
        className: "small font-monospace text-truncate mt-1",
        text: p.command,
        title: p.command,
      });
      const logPathEl = el("div", {
        className: "small text-secondary font-monospace text-truncate",
      });
      const logsBtn = btn(
        "Logs",
        selectedPid === p.pid ? "btn btn-sm btn-info" : "btn btn-sm btn-outline-light",
        () => {
          selectedPid = p.pid;
          renderList();
          void refresh();
        },
      );
      const refs: BgProcRowRefs = {
        rowEl: el("div"),
        statusBadge,
        startedEl,
        commandEl,
        logPathEl,
        logsBtn,
        killBtn: el("button"),
        killing: false,
      };
      const killBtn = btn("Kill", "btn btn-sm btn-outline-danger", () => {
        if (refs.killing) return;
        refs.killing = true;
        killBtn.disabled = true;
        void rpc
          .bgProcKill(sessionId, p.pid)
          .then(() => refresh(`Terminated PID ${p.pid}.`))
          .catch((e) => {
            refs.killing = false;
            killBtn.disabled = false;
            setFlash(formatError(e), true);
          });
      });
      refs.killBtn = killBtn;
      refs.rowEl = el(
        "div",
        {
          className:
            "list-group-item bg-dark text-light border-secondary d-flex justify-content-between align-items-start gap-2",
        },
        [
          el("div", { className: "min-w-0" }, [
            el("div", { className: "d-flex flex-wrap align-items-center gap-2" }, [
              el("code", { className: "text-info", text: `PID ${p.pid}` }),
              statusBadge,
              startedEl,
            ]),
            commandEl,
            logPathEl,
          ]),
          el("div", { className: "d-flex gap-1 flex-shrink-0" }, [logsBtn, killBtn]),
        ],
      );
      return refs;
    };

    const renderList = (): void => {
      if (latestProcs.length === 0) {
        clearRows();
        listEl.hidden = true;
        setTextIfChanged(emptyMsgEl, "No background processes in this session.");
        emptyMsgEl.hidden = false;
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
        clearRows();
        listEl.hidden = true;
        setTextIfChanged(emptyMsgEl, "No background processes match filter.");
        emptyMsgEl.hidden = false;
        return;
      }

      emptyMsgEl.hidden = true;
      listEl.hidden = false;

      const visiblePids = new Set<number>(filtered.map((p) => p.pid));
      for (const [pid, refs] of rowMap.entries()) {
        if (!visiblePids.has(pid)) {
          refs.rowEl.remove();
          rowMap.delete(pid);
        }
      }

      const nowMs = Date.now();
      for (let i = 0; i < filtered.length; i++) {
        const p = filtered[i];
        if (!p) continue;
        let refs = rowMap.get(p.pid);
        if (!refs) {
          refs = createRowRefs(p);
          rowMap.set(p.pid, refs);
          listEl.appendChild(refs.rowEl);
        } else if (listEl.children[i] !== refs.rowEl) {
          listEl.insertBefore(refs.rowEl, listEl.children[i] ?? null);
        }

        const isRunning = p.status === "running";
        const badgeCls = isRunning ? "badge text-bg-success" : "badge text-bg-secondary";
        if (refs.statusBadge.className !== badgeCls) {
          refs.statusBadge.className = badgeCls;
        }
        setTextIfChanged(refs.statusBadge, isRunning ? "running" : `exited (${p.exitCode})`);

        if (p.startedAt) {
          refs.startedEl.hidden = false;
          setTextIfChanged(refs.startedEl, formatBgStartedAt(p.startedAt, p.status, nowMs));
          if (refs.startedEl.title !== p.startedAt) {
            refs.startedEl.title = p.startedAt;
          }
        } else {
          refs.startedEl.hidden = true;
        }

        setTextIfChanged(refs.commandEl, p.command);
        if (refs.commandEl.title !== p.command) {
          refs.commandEl.title = p.command;
        }

        if (p.logPath) {
          refs.logPathEl.hidden = false;
          setTextIfChanged(refs.logPathEl, p.logPath);
          if (refs.logPathEl.title !== p.logPath) {
            refs.logPathEl.title = p.logPath;
          }
        } else {
          refs.logPathEl.hidden = true;
        }

        const logsCls = selectedPid === p.pid ? "btn btn-sm btn-info" : "btn btn-sm btn-outline-light";
        if (refs.logsBtn.className !== logsCls) {
          refs.logsBtn.className = logsCls;
        }

        refs.killBtn.hidden = !isRunning;
        if (!isRunning) {
          refs.killing = false;
        }
        refs.killBtn.disabled = !isRunning || refs.killing;
      }
    };

    const renderOutput = (pid: number, text: string): void => {
      if (pid <= 0) {
        clearNode(outputBox);
        lastRenderedPid = 0;
        lastRenderedOutput = "";
        outputPreEl = null;
        return;
      }
      const display = text || "(empty output)";
      if (
        lastRenderedPid === pid &&
        lastRenderedOutput === display &&
        outputPreEl &&
        outputPreEl.isConnected
      ) {
        return;
      }
      if (lastRenderedPid === pid && outputPreEl && outputPreEl.isConnected) {
        renderAnsiInto(outputPreEl, display);
        lastRenderedOutput = display;
        return;
      }
      clearNode(outputBox);
      outputPreEl = el("pre", {
        className: "sag-pty-screen font-monospace",
      });
      renderAnsiInto(outputPreEl, display);
      lastRenderedPid = pid;
      lastRenderedOutput = display;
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
      if (pollInFlight) {
        pendingRefresh = true;
        return;
      }
      pollInFlight = true;
      try {
        const data = await rpc.bgProcList(sessionId);
        if (!isAlive()) return;
        latestProcs = data.processes;
        this.workspace?.noteBgProcs(sessionId, data.processes);
        renderList();
        const targetPid = selectedPid;
        if (targetPid > 0) {
          const out = await rpc.bgProcOutput(sessionId, targetPid);
          if (!isAlive()) return;
          if (targetPid !== selectedPid) return;
          renderOutput(targetPid, out.output);
        } else {
          renderOutput(0, "");
        }
      } catch (e) {
        if (isAlive()) {
          setFlash(formatError(e), true);
        }
      } finally {
        pollInFlight = false;
        if (pendingRefresh && isAlive()) {
          pendingRefresh = false;
          void refresh();
        }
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
      if (!isAlive()) {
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

  private async renderSessions(
    pane: HTMLElement,
    ws: WorkspaceController,
    seq: number,
  ): Promise<void> {
    clearNode(pane);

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

    pane.append(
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
            .catch(async (e) => {
              const msg = formatError(e);
              if (msg.toLowerCase().includes("already exists")) {
                const overwrite = await confirmAction({
                  title: `Overwrite checkpoint "${tag}"?`,
                  body: `${msg}\n\nReplace the existing checkpoint with the current conversation?`,
                  confirmLabel: "Overwrite",
                  danger: true,
                });
                if (!overwrite) return;
                try {
                  const forced = await rpc.opsInvoke({
                    sessionId: currentSessionId,
                    path: ["chat", "save"],
                    args: `${tag} force`,
                  });
                  await reloadData(forced.messages || `Saved checkpoint "${tag}".`);
                } catch (forceErr) {
                  showFlash(formatError(forceErr), true);
                }
                return;
              }
              showFlash(msg, true);
            });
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
      if (seq !== this.openSeq || !pane.isConnected) return;
      const activeRoot = ws.getActiveRoot();
      const activeHostId = ws.getActiveHostId();
      const windowMode =
        document.querySelector?.("[data-window-mode]")?.getAttribute("data-window-mode") ?? "all";
      const allSessions = ws.getSessionSummaries();
      sessions =
        windowMode === "project" && activeRoot
          ? allSessions.filter(
              (s) => s.root === activeRoot && (s.hostId ?? "") === activeHostId,
            )
          : allSessions;
      if (activeRoot) {
        try {
          const res = await rpc.sessionList(projectWorkspaceKey(activeHostId, activeRoot), "");
          if (seq !== this.openSeq || !pane.isConnected) return;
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
      if (isIMEComposing(ev)) return;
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
    if (seq !== this.openSeq || !pane.isConnected) return;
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
          el("option", {
            text: `${h.transport === "gcp-iap" ? "IAP" : "SSH"}: ${h.label || h.id} (${formatRemoteHostTarget(h)})`,
            attrs: { value: h.id },
          }),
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
          onNotice: (msg) => {
            showNotice(msg);
            ws.showToast?.(msg);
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

    const tempCb = el("input", {
      id: "new-proj-temp",
      className: "form-check-input me-2",
      attrs: { type: "checkbox" },
    });
    const errBox = el("div");
    const showNotice = (msg: string): void => {
      clearNode(errBox);
      if (!msg) return;
      errBox.appendChild(
        el("div", {
          className: "alert alert-info py-2 small",
          attrs: { role: "status" },
          text: msg,
        }),
      );
    };
    const showError = (msg: string, err?: unknown, targetPath = "", hostId = ""): void => {
      clearNode(errBox);
      const perm = err !== undefined ? extractPermissionDeniedInfo(err) : null;
      const sudoRoot = perm?.root || targetPath;
      const sudoHost = perm?.hostId ?? hostId;
      const canOfferSudo = Boolean(perm && !ws.isHostWindows(sudoHost) && sudoRoot);
      if (perm && canOfferSudo) {
        errBox.appendChild(
          el(
            "div",
            {
              className:
                "alert alert-danger py-2 small d-flex flex-wrap align-items-center justify-content-between gap-2",
              attrs: { role: "alert" },
            },
            [
              el("span", { text: msg }),
              btn("Run as user (sudo -u)…", "btn btn-sm btn-warning py-0 flex-shrink-0", () => {
                ws.openRunAsModal({
                  root: sudoRoot,
                  hostId: sudoHost,
                  ...(perm.suggestedUser ? { suggestedUser: perm.suggestedUser } : {}),
                  reopenOnSuccess: false,
                  onUpdated: () => {
                    clearNode(errBox);
                  },
                });
              }),
            ],
          ),
        );
        return;
      }
      errBox.appendChild(
        el("div", {
          className: "alert alert-danger py-2 small",
          attrs: { role: "alert" },
          text: msg,
        }),
      );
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
      let resolvedTarget = raw;
      try {
        resolvedTarget = await resolvePath(raw, chosenHost);
        const proj = chosenHost
          ? await runWithRemoteBinaryCheck(
              ws,
              () => rpc.projectCreate(resolvedTarget, gitCb.checked, chosenHost),
              {
                onStatus: (label) => {
                  createBtn.textContent = label;
                },
              },
            )
          : await rpc.projectCreate(resolvedTarget, gitCb.checked, chosenHost);
        this.close();
        await ws.openAndSelectProject(
          proj.root,
          proj.hostId ?? chosenHost,
          tempCb.checked ? { temporary: true } : undefined,
        );
      } catch (e) {
        if (e instanceof RemoteSkewCancelled) return;
        showError(formatError(e), e, resolvedTarget, chosenHost);
      } finally {
        creating = false;
        createBtn.disabled = false;
        createBtn.textContent = "Create & Open Workspace";
      }
    };
    // Registered after the autocomplete, so an Enter that accepted a
    // suggestion arrives here already defaultPrevented.
    pathInp.addEventListener("keydown", (ev) => {
      if (isIMEComposing(ev)) return;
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
      el("div", { className: "form-check mb-2" }, [
        gitCb,
        el("label", { className: "form-check-label small", text: "Initialize Git repository (git init)", attrs: { for: "new-proj-git" } }),
      ]),
      el("div", { className: "form-check mb-3" }, [
        tempCb,
        el("label", { className: "form-check-label small", text: "Temporary chat (deleted when closed)", attrs: { for: "new-proj-temp" } }),
      ]),
      createBtn,
    );
    pathInp.focus();
  }

  /**
   * Unified Open Project modal supporting both local folders and remote SSH
   * workspaces, with an optional Temporary chat checkbox and a quick General
   * (no-project) chat button.
   */
  private renderOpenProject(ws: WorkspaceController, initialTemporary = false): void {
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
      id: "open-proj-host",
      className: "form-select form-select-sm bg-black text-light border-secondary mb-2",
    });
    const fillHostOptions = (): void => {
      clearNode(hostSel);
      hostSel.append(
        el("option", { text: isMac ? "Local (this Mac)" : "Local (this computer)", attrs: { value: "" } }),
        ...hosts.map((h) =>
          el("option", {
            text: `${h.transport === "gcp-iap" ? "IAP" : "SSH"}: ${h.label || h.id} (${formatRemoteHostTarget(h)})`,
            attrs: { value: h.id },
          }),
        ),
        addSshHostOption(),
      );
      hostSel.value = activeHost;
    };
    fillHostOptions();
    const addHostSlot = el("div");
    const pickerSlot = el("div");

    const pathInp = el("input", {
      id: "open-proj-path",
      className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
      attrs: {
        type: "text",
        placeholder: isWindows ? "C:\\path\\to\\project" : "~/path/to/project",
      },
    });
    const pathAc = attachPathAutocomplete(pathInp, sourceFor(activeHost));

    let seeded = "";
    const seedDefaultRoot = (): void => {
      if (pathInp.value !== "" && pathInp.value !== seeded) return;
      const root = hosts.find((h) => h.id === activeHost)?.defaultRoot ?? "";
      seeded = root;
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

    const errBox = el("div");
    const showError = (msg: string): void => {
      clearNode(errBox);
      errBox.appendChild(
        el("div", {
          className: "alert alert-danger py-2 small",
          attrs: { role: "alert" },
          text: msg,
        }),
      );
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
          onNotice: (msg) => {
            ws.showToast?.(msg);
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

    const pickerStart = (): string => {
      const parts = splitPathForCompletion(pathInp.value.trim());
      return parts ? parts.dir : "";
    };
    const browseBtn = btn("Browse…", "btn btn-sm btn-outline-light flex-shrink-0", () => {
      if (!activeHost) {
        void rpc
          .pickProjectFolder()
          .then((folder) => {
            if (folder) {
              pathInp.value = folder;
              pathInp.focus();
            }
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
            pathInp.value = folder;
            pathInp.focus();
          },
          onClose: () => clearNode(pickerSlot),
        }),
      );
    });

    const tempCb = el("input", {
      id: "open-proj-temp",
      className: "form-check-input me-2",
      attrs: { type: "checkbox" },
    });
    tempCb.checked = initialTemporary;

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

    let opening = false;
    const openBtn = btn("Open Workspace", "btn btn-sm btn-primary", () => {
      void submit();
    });
    const submit = async (): Promise<void> => {
      const raw = pathInp.value.trim();
      if (opening) return;
      if (!raw) {
        showError("Enter or browse for a project directory.");
        pathInp.focus();
        return;
      }
      const chosenHost = activeHost;
      opening = true;
      openBtn.disabled = true;
      try {
        const resolved = await resolvePath(raw, chosenHost);
        const isTemp = tempCb.checked;
        await ws.openAndSelectProject(resolved, chosenHost, isTemp ? { temporary: true } : undefined);
        this.close();
      } catch (e) {
        if (e instanceof RemoteSkewCancelled) return;
        showError(formatError(e));
      } finally {
        opening = false;
        openBtn.disabled = false;
      }
    };

    pathInp.addEventListener("keydown", (ev) => {
      if (isIMEComposing(ev)) return;
      if (ev.key === "Enter" && !ev.defaultPrevented) {
        ev.preventDefault();
        void submit();
      }
    });

    const generalBtn = btn(
      "General Chat (No Project)",
      "btn btn-sm btn-outline-secondary",
      () => {
        const isTemp = tempCb.checked;
        this.close();
        void ws.createGeneralSession(isTemp);
      },
      { title: "Start a chat without opening a project folder" },
    );

    this.bodyEl.append(
      errBox,
      el("label", { className: "form-label small", text: "Target Host", attrs: { for: "open-proj-host" } }),
      hostSel,
      addHostSlot,
      el("label", { className: "form-label small", text: "Project Directory Path", attrs: { for: "open-proj-path" } }),
      el("div", { className: "d-flex gap-2 mb-2" }, [pathAc.wrapper, browseBtn]),
      pickerSlot,
      el("div", { className: "form-check mb-3" }, [
        tempCb,
        el("label", { className: "form-check-label small", text: "Temporary chat (deleted when closed)", attrs: { for: "open-proj-temp" } }),
      ]),
      el("div", { className: "d-flex justify-content-between align-items-center gap-2" }, [
        generalBtn,
        openBtn,
      ]),
    );
    pathInp.focus();
  }
}
