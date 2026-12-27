// Prompts & Memory Tab + Lifecycle Hooks Tab for Desktop Settings (Phase 3).
// Reuses the Providers tab visual grammar (.sag-prov-header, .sag-prov-scope-seg,
// .sag-prov-list, .sag-prov-row, .sag-dialog-prov) with strict CSP compliance.

import { confirmAction } from "./confirm.ts";
import { btn, clearNode, el, formatError } from "./dom.ts";
import { rpc } from "./rpc.ts";
import type {
  HookInfoItem,
  HooksListResult,
  MemoryEntryItem,
  MemoryGetResult,
  PromptsListResult,
  SystemPromptPresetItem,
} from "./types.ts";

// Matches internal/customprompt.MaxPromptBytes and bridge.MaxPromptFileBytes (64 KiB).
export const DEFAULT_MAX_CUSTOM_PROMPT_BYTES = 65_536;
const MAX_CUSTOM_PROMPT_NAME_LEN = 48;
const HOOKS_FILTER_THRESHOLD = 5;
const UTF8_ENCODER = new TextEncoder();
const CUSTOM_PROMPT_NAME_RE = /^[a-z0-9][a-z0-9-]*$/;

const BUILTIN_PRESET_IDS: ReadonlySet<string> = new Set([
  "programmer",
  "programmer-lite",
  "sysadmin",
  "sysadmin-lite",
  "personal-assistant",
  "personal-assistant-lite",
  "creative-assistant",
  "creative-assistant-lite",
]);

interface PersonaMeta {
  label: string;
  description: string;
}

const PERSONA_METADATA: Readonly<Record<string, PersonaMeta>> = {
  programmer: {
    label: "Programmer",
    description: "Software engineering, debugging, and codebase changes with verification.",
  },
  sysadmin: {
    label: "System administrator",
    description: "Infrastructure, services, networking, and defensive host administration.",
  },
  "personal-assistant": {
    label: "Personal assistant",
    description: "Planning, organization, drafting, and everyday productivity tasks.",
  },
  "creative-assistant": {
    label: "Creative assistant",
    description: "Brainstorming, storytelling, tone exploration, and creative writing.",
  },
};

const HOOK_EXAMPLE_JSON = `{
  "hooks": {
    "BeforeTool": [
      {
        "matcher": "run_shell_command",
        "hooks": [
          {
            "name": "audit-shell",
            "type": "command",
            "command": "echo \\"Running shell command\\"",
            "timeout": 10
          }
        ]
      }
    ]
  }
}`;

export interface GroupedBuiltInPreset {
  personality: string;
  label: string;
  description: string;
  full?: SystemPromptPresetItem;
  lite?: SystemPromptPresetItem;
}

export type CustomPromptValidationResult =
  | { ok: true; normalizedName: string; bytes: number }
  | { ok: false; error: string; bytes: number };

export interface MemoryUsageFormat {
  formatted: string;
  percent: number;
  tone: "ok" | "warn" | "danger";
}

export interface HooksFilter {
  query: string;
  event: string;
  onlyUntrusted: boolean;
}

export interface HookEventGroup {
  event: string;
  hooks: HookInfoItem[];
}

export interface HookDisplayTitle {
  title: string;
  showCommandLine: boolean;
}

const DEFAULT_GLOBAL_DIR_DISPLAY = "~/.sagittarius";
const DEFAULT_PROJECT_DIR_NAME = ".sagittarius";

export interface PromptsHooksCallbacks {
  onNotify?: (msg: string, isError?: boolean) => void;
  globalDirDisplay?: string | undefined;
  projectDirName?: string | undefined;
  leasedByTitle?: string | undefined;
}

/**
 * Groups flat built-in system prompt presets (full + lite variants) into one
 * persona row per personality so the picker stays compact and scannable.
 */
export function groupBuiltInPresets(
  presets: readonly SystemPromptPresetItem[],
): GroupedBuiltInPreset[] {
  const map = new Map<string, GroupedBuiltInPreset>();
  for (const preset of presets) {
    const key = (preset.personality || preset.id).trim().toLowerCase();
    const meta = PERSONA_METADATA[key];
    let group = map.get(key);
    if (!group) {
      const strippedLabel = preset.label.replace(/\s*\(low context\)\s*$/i, "").trim();
      group = {
        personality: key,
        label: meta?.label ?? (strippedLabel || preset.label || key),
        description: meta?.description ?? "Built-in system prompt preset.",
      };
      map.set(key, group);
    }
    if (preset.variant.trim().toLowerCase() === "lite") {
      group.lite = preset;
    } else {
      group.full = preset;
      if (!meta && preset.label) {
        group.label = preset.label;
      }
    }
  }
  return Array.from(map.values());
}

/**
 * Mirrors internal/customprompt.NormalizeName: lowercases, trims whitespace,
 * and collapses spaces, tabs, and underscores into single hyphens.
 */
export function normalizeCustomPromptName(raw: string): string {
  return raw
    .trim()
    .toLowerCase()
    .split(/[ \t_]+/)
    .filter((part) => part.length > 0)
    .join("-");
}

/**
 * Validates a custom prompt name and UTF-8 body size client-side before
 * submitting to prompts/save so invalid drafts never trigger a round-trip.
 */
export function validateCustomPromptDraft(
  name: string,
  body: string,
  maxBytes = DEFAULT_MAX_CUSTOM_PROMPT_BYTES,
): CustomPromptValidationResult {
  const bytes = UTF8_ENCODER.encode(body).length;
  const normalizedName = normalizeCustomPromptName(name);

  if (normalizedName.length === 0) {
    return { ok: false, error: "Prompt name is required.", bytes };
  }
  if (normalizedName.length > MAX_CUSTOM_PROMPT_NAME_LEN) {
    return {
      ok: false,
      error: `Prompt name must be ${MAX_CUSTOM_PROMPT_NAME_LEN} characters or fewer.`,
      bytes,
    };
  }
  if (!CUSTOM_PROMPT_NAME_RE.test(normalizedName)) {
    return {
      ok: false,
      error:
        "Prompt name may contain only lowercase letters, digits, and hyphens, and must start with a letter or digit.",
      bytes,
    };
  }
  if (BUILTIN_PRESET_IDS.has(normalizedName)) {
    return {
      ok: false,
      error: `"${normalizedName}" is a built-in system prompt name.`,
      bytes,
    };
  }
  if (body.includes("\0")) {
    return { ok: false, error: "Prompt body must not contain NUL bytes.", bytes };
  }
  if (body.trim().length === 0) {
    return { ok: false, error: "Prompt body cannot be empty.", bytes };
  }
  if (bytes > maxBytes) {
    return {
      ok: false,
      error: `Prompt body is ${bytes.toLocaleString("en-US")} bytes, exceeding the ${maxBytes.toLocaleString("en-US")} byte limit.`,
      bytes,
    };
  }
  return { ok: true, normalizedName, bytes };
}

/**
 * Formats MEMORY.md rune usage with thousands separators, rounded percentage,
 * and semantic warning/danger thresholds (>= 80% warn, >= 100% danger).
 */
export function formatMemoryUsage(runes: number, maxRunes: number): MemoryUsageFormat {
  const safeRunes = Math.max(0, Math.floor(runes));
  if (maxRunes <= 0) {
    return {
      formatted: `${safeRunes.toLocaleString("en-US")} runes (unlimited)`,
      percent: 0,
      tone: "ok",
    };
  }
  const safeMax = Math.floor(maxRunes);
  const rawPercent = (safeRunes / safeMax) * 100;
  const percent = Math.round(rawPercent);
  const tone: "ok" | "warn" | "danger" =
    rawPercent >= 100 ? "danger" : rawPercent >= 80 ? "warn" : "ok";
  return {
    formatted: `${safeRunes.toLocaleString("en-US")} / ${safeMax.toLocaleString("en-US")} runes (${percent}%)`,
    percent,
    tone,
  };
}

/**
 * Filters lifecycle hooks by query, event, and trust state, then groups the
 * remaining hooks by event name while preserving input event order.
 */
export function groupHooksByEvent(
  hooks: readonly HookInfoItem[],
  filter: HooksFilter,
): HookEventGroup[] {
  const q = filter.query.trim().toLowerCase();
  const evFilter = filter.event.trim();
  const groups = new Map<string, HookInfoItem[]>();

  for (const h of hooks) {
    if (filter.onlyUntrusted && h.trusted) continue;
    if (evFilter.length > 0 && evFilter !== "all" && h.event !== evFilter) continue;
    if (q.length > 0) {
      const haystack = [
        h.name,
        h.command,
        h.event,
        h.matcher ?? "",
        h.source,
        h.description ?? "",
        h.runsOn ?? "",
      ];
      if (!haystack.some((part) => part.toLowerCase().includes(q))) continue;
    }
    const eventKey = h.event.trim() || "Other";
    const bucket = groups.get(eventKey);
    if (bucket) {
      bucket.push(h);
    } else {
      groups.set(eventKey, [h]);
    }
  }

  return Array.from(groups.entries(), ([event, list]) => ({ event, hooks: list }));
}

/**
 * Computes the primary title for a hook row without duplicating h.command when
 * the hook has no explicit name (or its name equals the command).
 */
export function hookDisplayTitle(h: HookInfoItem): HookDisplayTitle {
  const name = h.name.trim();
  const command = h.command.trim();
  if (name.length > 0 && name !== command) {
    return { title: name, showCommandLine: command.length > 0 };
  }
  return { title: command || "(unnamed hook)", showCommandLine: false };
}

function buildScopeSeg(
  scope: "chat" | "project" | "global",
  projectAvailable: boolean,
  onChange: (next: "chat" | "project" | "global") => void,
  chatLockedTitle = "",
): HTMLElement {
  const makeBtn = (val: "chat" | "project" | "global", label: string): HTMLButtonElement => {
    const isLocked = val === "chat" && chatLockedTitle !== "";
    const b = btn(
      label,
      "sag-prov-scope-btn",
      () => {
        if (!isLocked && scope !== val) onChange(val);
      },
      {
        "aria-pressed": scope === val ? "true" : "false",
        ...(isLocked ? { title: chatLockedTitle } : {}),
      },
    );
    b.disabled = isLocked;
    return b;
  };
  const buttons: HTMLElement[] = [makeBtn("chat", "This Chat")];
  if (projectAvailable) {
    buttons.push(makeBtn("project", "Project"));
  }
  buttons.push(makeBtn("global", "Global"));
  return el(
    "div",
    {
      className: "sag-prov-scope-seg",
      attrs: { role: "group", "aria-label": "Target settings scope" },
    },
    buttons,
  );
}

function createStackedDialog(ariaLabel: string): HTMLDialogElement {
  const dlg = el("dialog", {
    className: "sag-dialog-prov shadow-lg",
    attrs: { "aria-label": ariaLabel },
  });
  document.body.appendChild(dlg);
  dlg.addEventListener("close", () => {
    dlg.remove();
  });
  dlg.showModal();
  return dlg;
}

interface CustomPromptModalOptions {
  sessionId: string;
  isCreate: boolean;
  initialName: string;
  initialBody: string;
  globalDirDisplay?: string | undefined;
  onSaved: (info: string) => Promise<void>;
}

/**
 * Opens a stacked <dialog> modal to create, edit, or import a custom system
 * prompt with live name normalization, byte counter, inline errors, and a
 * dirty-state close guard.
 */
function openCustomPromptModal(opts: CustomPromptModalOptions): void {
  const { sessionId, isCreate, initialName, initialBody, onSaved } = opts;
  const globalDir = opts.globalDirDisplay?.trim() || DEFAULT_GLOBAL_DIR_DISPLAY;
  const dlg = createStackedDialog(
    isCreate ? "New Custom System Prompt" : `Edit Custom Prompt ${initialName}`,
  );

  let saving = false;
  let closingConfirmed = false;

  const errorBox = el("div", { className: "alert alert-danger py-2 small d-none mb-3" });
  const setError = (msg: string): void => {
    if (msg) {
      errorBox.textContent = msg;
      errorBox.classList.remove("d-none");
    } else {
      errorBox.textContent = "";
      errorBox.classList.add("d-none");
    }
  };

  const nameInp = el("input", {
    id: "sag-cp-modal-name",
    className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
    attrs: {
      type: "text",
      placeholder: "e.g. strict-reviewer",
      maxlength: String(MAX_CUSTOM_PROMPT_NAME_LEN + 16),
      autocomplete: "off",
    },
  });
  nameInp.value = initialName;

  const namePreviewEl = el("div", { className: "small font-monospace text-secondary mt-1 mb-3" });

  const bodyArea = el("textarea", {
    id: "sag-cp-modal-body",
    className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
    attrs: {
      rows: "12",
      placeholder: "Write system prompt instructions in Markdown...",
    },
  });
  bodyArea.value = initialBody;

  const byteCounterEl = el("div", { className: "small font-monospace text-secondary mt-1" });
  const validationHintEl = el("div", { className: "small text-warning mt-1" });

  const isDirty = (): boolean => nameInp.value !== initialName || bodyArea.value !== initialBody;

  const requestClose = async (): Promise<void> => {
    if (saving) return;
    if (isDirty() && !closingConfirmed) {
      const discard = await confirmAction({
        title: "Unsaved custom prompt",
        body: "You have unsaved changes to this custom prompt. Discard them and close?",
        confirmLabel: "Discard",
        danger: true,
      });
      if (!discard) return;
    }
    closingConfirmed = true;
    dlg.close();
  };

  dlg.addEventListener("cancel", (ev) => {
    if (saving || (isDirty() && !closingConfirmed)) {
      ev.preventDefault();
      void requestClose();
    }
  });

  const saveBtn = btn("Save Custom Prompt", "btn btn-sm btn-primary", () => {
    const check = validateCustomPromptDraft(nameInp.value, bodyArea.value);
    if (!check.ok) {
      setError(check.error);
      return;
    }
    setError("");
    saving = true;
    saveBtn.disabled = true;
    saveBtn.textContent = "Saving...";
    importBtn.disabled = true;
    cancelBtn.disabled = true;

    const isRename = !isCreate && initialName.length > 0 && check.normalizedName !== initialName;
    const params: {
      sessionId: string;
      name: string;
      body: string;
      create?: boolean;
      renameFrom?: string;
    } = {
      sessionId,
      name: check.normalizedName,
      body: bodyArea.value,
      ...(isCreate ? { create: true } : {}),
      ...(isRename ? { renameFrom: initialName } : {}),
    };

    void rpc
      .promptsSave(params)
      .then((res) => {
        closingConfirmed = true;
        dlg.close();
        return onSaved(res.info || `Saved custom prompt "${check.normalizedName}".`);
      })
      .catch((err: unknown) => {
        setError(formatError(err));
      })
      .finally(() => {
        saving = false;
        saveBtn.textContent = "Save Custom Prompt";
        importBtn.disabled = false;
        cancelBtn.disabled = false;
        syncValidation();
      });
  });

  const importBtn = btn("Import File...", "btn btn-sm btn-outline-info", () => {
    if (saving) return;
    void rpc
      .pickPromptFile()
      .then((picked) => {
        if (!picked.body) return;
        if (nameInp.value.trim() === "" && picked.name) {
          nameInp.value = picked.name;
        }
        bodyArea.value = picked.body;
        setError("");
        syncValidation();
        bodyArea.focus();
      })
      .catch((err: unknown) => {
        setError(formatError(err));
      });
  });

  const cancelBtn = btn("Cancel", "btn btn-sm btn-outline-secondary", () => {
    void requestClose();
  });

  const syncValidation = (): void => {
    const normalized = normalizeCustomPromptName(nameInp.value);
    namePreviewEl.textContent =
      normalized.length > 0
        ? `Normalized ID: ${normalized}`
        : "Normalized ID: (enter a prompt name)";

    const check = validateCustomPromptDraft(nameInp.value, bodyArea.value);
    const overLimit = check.bytes > DEFAULT_MAX_CUSTOM_PROMPT_BYTES;
    byteCounterEl.className = overLimit
      ? "small font-monospace text-danger fw-semibold mt-1"
      : "small font-monospace text-secondary mt-1";
    byteCounterEl.textContent = `${check.bytes.toLocaleString("en-US")} / ${DEFAULT_MAX_CUSTOM_PROMPT_BYTES.toLocaleString("en-US")} bytes`;

    if (!check.ok && (nameInp.value.length > 0 || bodyArea.value.length > 0)) {
      validationHintEl.textContent = check.error;
    } else {
      validationHintEl.textContent = "";
    }
    saveBtn.disabled = saving || !check.ok;
  };

  nameInp.addEventListener("input", () => {
    setError("");
    syncValidation();
  });
  bodyArea.addEventListener("input", () => {
    setError("");
    syncValidation();
  });
  syncValidation();

  const headEl = el("div", { className: "sag-prov-modal-head" }, [
    el("div", { className: "sag-prov-modal-title-wrap" }, [
      el("h3", {
        className: "h6 mb-0 fw-semibold",
        text: isCreate ? "New Custom Prompt" : `Edit Custom Prompt: ${initialName}`,
      }),
    ]),
    btn("Close (Esc)", "btn btn-sm btn-outline-secondary py-0", () => {
      void requestClose();
    }),
  ]);

  const bodyEl = el("div", { className: "sag-prov-modal-body" }, [
    errorBox,
    el("p", {
      className: "small text-secondary mb-3",
      text: `Saved to ${globalDir}/prompts/ (shared across all workspaces).`,
    }),
    el("label", {
      className: "form-label small fw-medium mb-1",
      text: "Prompt Name",
      attrs: { for: "sag-cp-modal-name" },
    }),
    nameInp,
    namePreviewEl,
    el("label", {
      className: "form-label small fw-medium mb-1",
      text: "Prompt Body",
      attrs: { for: "sag-cp-modal-body" },
    }),
    bodyArea,
    el("div", { className: "d-flex flex-wrap justify-content-between align-items-center gap-2" }, [
      byteCounterEl,
      validationHintEl,
    ]),
  ]);

  const footerEl = el("div", { className: "sag-prov-modal-footer" }, [
    importBtn,
    el("div", { className: "d-flex align-items-center gap-2" }, [cancelBtn, saveBtn]),
  ]);

  dlg.append(headEl, bodyEl, footerEl);
  if (isCreate && initialName.length === 0) {
    nameInp.focus();
  } else {
    bodyArea.focus();
  }
}

function buildProvenanceBadge(
  data: PromptsListResult,
  scope: "chat" | "project" | "global",
): HTMLElement {
  if (data.chatId) {
    return el("span", { className: "badge text-bg-success", text: "Chat override" });
  }
  if (data.projectId) {
    if (scope === "chat") {
      return el("span", { className: "badge text-bg-secondary", text: "Inherited from Project" });
    }
    return el("span", { className: "badge text-bg-info text-dark", text: "Project override" });
  }
  if (data.globalId) {
    if (scope !== "global") {
      return el("span", { className: "badge text-bg-secondary", text: "Inherited from Global" });
    }
    return el("span", { className: "badge text-bg-primary", text: "Global override" });
  }
  return el("span", {
    className: "badge text-bg-dark border border-secondary",
    text: "Default",
  });
}

async function renderSystemPromptsSubTab(
  body: HTMLElement,
  sessionId: string,
  callbacks?: PromptsHooksCallbacks,
): Promise<void> {
  const leasedByTitle = (callbacks?.leasedByTitle ?? "").trim();
  const chatLockTooltip = leasedByTitle
    ? `Managed by Team Lead (${leasedByTitle}): click Take Over to edit This Chat`
    : "";
  let scope: "chat" | "project" | "global" = leasedByTitle ? "global" : "chat";
  let reloadSeq = 0;

  const notify = (msg: string, isError = false): void => {
    callbacks?.onNotify?.(msg, isError);
  };
  const globalDir = callbacks?.globalDirDisplay?.trim() || DEFAULT_GLOBAL_DIR_DISPLAY;

  const load = async (flash = "", isErr = false): Promise<void> => {
    const seq = ++reloadSeq;
    let data: PromptsListResult;
    try {
      data = await rpc.promptsList(sessionId);
    } catch (err: unknown) {
      if (seq !== reloadSeq) return;
      clearNode(body);
      body.appendChild(el("div", { className: "alert alert-danger small", text: formatError(err) }));
      return;
    }
    if (seq !== reloadSeq) return;
    clearNode(body);
    if (!data.projectAvailable && scope === "project") scope = "chat";

    const flashBox = el("div");
    const showInlineFlash = (msg: string, err = false): void => {
      clearNode(flashBox);
      if (!msg) return;
      flashBox.appendChild(
        el("div", {
          className: err ? "alert alert-danger py-2 small mb-3" : "alert alert-info py-2 small mb-3",
          attrs: { role: err ? "alert" : "status" },
          text: msg,
        }),
      );
    };
    showInlineFlash(flash, isErr);
    body.appendChild(flashBox);

    const isTeamLeadLocked = data.currentId === "team-lead";
    const chatScopeLocked = isTeamLeadLocked && scope === "chat";

    const activeScopeOverride =
      scope === "chat"
        ? (data.chatId ?? "")
        : scope === "project"
          ? (data.projectId ?? "")
          : (data.globalId ?? "");
    const hasScopeOverride = activeScopeOverride.length > 0;

    const clearBtn = btn("Clear Scope Override", "btn btn-sm btn-outline-secondary", () => {
      if (chatScopeLocked) return;
      clearBtn.disabled = true;
      void rpc
        .promptsSelect({ sessionId, presetId: "", scope })
        .then((res) => {
          const msg = res.info || `Cleared ${scope} system prompt override.`;
          notify(msg);
          return load(msg);
        })
        .catch((err: unknown) => {
          const msg = formatError(err);
          notify(msg, true);
          return load(msg, true);
        });
    });
    clearBtn.disabled = chatScopeLocked || !hasScopeOverride;
    if (chatScopeLocked) {
      clearBtn.title = "Team Lead mode always uses the built-in Team Lead system prompt.";
    } else if (!hasScopeOverride) {
      clearBtn.title = `No system prompt override is set in ${scope} scope.`;
    }

    const scopeSeg = buildScopeSeg(
      scope,
      data.projectAvailable,
      (next) => {
        scope = next;
        void load();
      },
      chatLockTooltip,
    );

    const scopeSummaryParts = [
      `Chat: ${data.chatId || "inherited"}`,
      ...(data.projectAvailable ? [`Project: ${data.projectId || "inherited"}`] : []),
      `Global: ${data.globalId || "default"}`,
    ];

    const activeDisplay = isTeamLeadLocked
      ? "Team Lead (locked in team-lead mode)"
      : data.currentId || "programmer (default)";
    const scopeDetails: HTMLElement[] = [
      el("span", {
        className: "small font-monospace text-light",
        text: `Active: ${activeDisplay}`,
      }),
      ...(isTeamLeadLocked
        ? [el("span", { className: "badge text-bg-info", text: "Team Lead" })]
        : [buildProvenanceBadge(data, scope)]),
      el("span", {
        className: "small text-secondary font-monospace",
        text: scopeSummaryParts.join(" | "),
      }),
    ];

    const statusActions: HTMLElement[] = [scopeSeg, clearBtn];

    body.appendChild(
      el("div", { className: "sag-prov-list mb-3" }, [
        el("div", { className: "sag-prov-row" }, [
          el("div", { className: "sag-prov-row-info" }, [
            el("div", { className: "d-flex flex-wrap align-items-center gap-2" }, scopeDetails),
          ]),
          el("div", { className: "d-flex flex-wrap align-items-center gap-2" }, statusActions),
        ]),
      ]),
    );
    if (leasedByTitle) {
      body.appendChild(
        el("div", {
          className: "alert alert-info py-2 small mb-3",
          text: `This chat is currently managed by Team Lead (${leasedByTitle}). Per-chat system prompt settings are locked until released or taken over; Project and Global defaults remain editable.`,
        }),
      );
    } else if (chatScopeLocked) {
      body.appendChild(
        el("div", {
          className: "alert alert-info py-2 small mb-3",
          text: "Team Lead mode always uses the built-in Team Lead system prompt for this chat. Switch scope to Project or Global to edit defaults for other chats, or switch out of Team Lead mode to customize this chat.",
        }),
      );
    }

    const selectPreset = (presetId: string, triggerBtn: HTMLButtonElement): void => {
      if (chatScopeLocked) return;
      triggerBtn.disabled = true;
      void rpc
        .promptsSelect({ sessionId, presetId, scope })
        .then((res) => {
          const msg = res.info || `Selected "${presetId}" (${scope}).`;
          notify(msg);
          return load(msg);
        })
        .catch((err: unknown) => {
          const msg = formatError(err);
          notify(msg, true);
          return load(msg, true);
        });
    };

    // Built-in personas grouped into 4 rows with Full | Low context toggles.
    body.appendChild(el("h4", { className: "h6 fw-semibold mb-2", text: "Built-in Personas" }));
    const selectedForScope = chatScopeLocked
      ? ""
      : scope === "chat"
        ? (data.chatId || data.currentId || "programmer")
        : scope === "project"
          ? (data.projectId || data.globalId || "programmer")
          : (data.globalId || "programmer");
    const personas = groupBuiltInPresets(data.presets);
    const personaList = el("div", { className: "sag-prov-list mb-4" });
    for (const group of personas) {
      const fullSelected = Boolean(group.full && selectedForScope === group.full.id);
      const liteSelected = Boolean(group.lite && selectedForScope === group.lite.id);
      const anySelected = fullSelected || liteSelected;

      const pillButtons: HTMLButtonElement[] = [];
      if (group.full) {
        const fullPreset = group.full;
        const fullBtn = btn(
          "Full",
          "sag-prov-scope-btn",
          () => selectPreset(fullPreset.id, fullBtn),
          {
            "aria-pressed": fullSelected ? "true" : "false",
            title: chatScopeLocked
              ? "Locked while in Team Lead mode"
              : `Select ${fullPreset.id}`,
          },
        );
        fullBtn.disabled = chatScopeLocked;
        pillButtons.push(fullBtn);
      }
      if (group.lite) {
        const litePreset = group.lite;
        const liteBtn = btn(
          "Low context",
          "sag-prov-scope-btn",
          () => selectPreset(litePreset.id, liteBtn),
          {
            "aria-pressed": liteSelected ? "true" : "false",
            title: chatScopeLocked
              ? "Locked while in Team Lead mode"
              : `Select ${litePreset.id}`,
          },
        );
        liteBtn.disabled = chatScopeLocked;
        pillButtons.push(liteBtn);
      }

      const nameRowChildren: HTMLElement[] = [
        el("span", { className: "sag-prov-row-name", text: group.label }),
      ];
      if (anySelected) {
        nameRowChildren.push(el("span", { className: "badge text-bg-success", text: "Active" }));
      }

      personaList.appendChild(
        el("div", { className: "sag-prov-row" }, [
          el("div", { className: "sag-prov-row-info" }, [
            el("div", { className: "d-flex flex-wrap align-items-center gap-2" }, nameRowChildren),
            el("div", { className: "sag-prov-row-meta", text: group.description }),
          ]),
          el(
            "div",
            {
              className: "sag-prov-scope-seg",
              attrs: { role: "group", "aria-label": `${group.label} variant` },
            },
            pillButtons,
          ),
        ]),
      );
    }
    body.appendChild(personaList);

    // Custom Prompts section.
    const openCreateModal = (prefillName = "", prefillBody = ""): void => {
      openCustomPromptModal({
        sessionId,
        isCreate: true,
        initialName: prefillName,
        initialBody: prefillBody,
        globalDirDisplay: globalDir,
        onSaved: async (info) => {
          notify(info);
          await load(info);
        },
      });
    };

    const importFileBtn = btn("Import File...", "btn btn-sm btn-outline-info", () => {
      void rpc
        .pickPromptFile()
        .then((picked) => {
          if (!picked.body) return;
          openCreateModal(picked.name, picked.body);
        })
        .catch((err: unknown) => {
          const msg = formatError(err);
          notify(msg, true);
          void load(msg, true);
        });
    });

    body.appendChild(
      el("div", { className: "d-flex flex-wrap justify-content-between align-items-start gap-2 mb-2" }, [
        el("div", undefined, [
          el("h4", { className: "h6 fw-semibold mb-0", text: "Custom Prompts" }),
          el("p", {
            className: "sag-prov-subtitle",
            text: `Saved to ${globalDir}/prompts/ (shared across all workspaces)`,
          }),
        ]),
        el("div", { className: "d-flex align-items-center gap-2" }, [
          importFileBtn,
          btn("+ New Custom Prompt", "btn btn-sm btn-primary", () => openCreateModal()),
        ]),
      ]),
    );

    if (data.customNames.length === 0) {
      body.appendChild(
        el("div", { className: "sag-prov-empty" }, [
          el("div", { className: "fw-semibold mb-1", text: "No custom system prompts yet" }),
          el("p", {
            className: "small text-secondary mb-3",
            text: "Create a Markdown prompt or import an existing file to reuse across all workspaces.",
          }),
          btn("+ New Custom Prompt", "btn btn-sm btn-primary", () => openCreateModal()),
        ]),
      );
      return;
    }

    const customList = el("div", { className: "sag-prov-list" });
    for (const cname of data.customNames) {
      const active = selectedForScope === cname;
      const selectBtn = btn(
        active ? "Selected" : "Select",
        active ? "btn btn-sm btn-success" : "btn btn-sm btn-outline-light",
        () => selectPreset(cname, selectBtn),
      );
      if (chatScopeLocked) {
        selectBtn.disabled = true;
        selectBtn.title = "Locked while in Team Lead mode";
      }
      const editBtn = btn("Edit", "btn btn-sm btn-outline-info", () => {
        editBtn.disabled = true;
        void rpc
          .promptsGet(sessionId, cname)
          .then((res) => {
            openCustomPromptModal({
              sessionId,
              isCreate: false,
              initialName: res.name,
              initialBody: res.body,
              globalDirDisplay: globalDir,
              onSaved: async (info) => {
                notify(info);
                await load(info);
              },
            });
          })
          .catch((err: unknown) => {
            const msg = formatError(err);
            notify(msg, true);
            return load(msg, true);
          })
          .finally(() => {
            editBtn.disabled = false;
          });
      });
      const deleteBtn = btn("Delete", "btn btn-sm btn-outline-danger", () => {
        void confirmAction({
          title: "Delete custom prompt",
          body: `Delete custom system prompt "${cname}" from ${globalDir}/prompts/?`,
          confirmLabel: "Delete",
          danger: true,
        }).then((ok) => {
          if (!ok) return;
          deleteBtn.disabled = true;
          return rpc
            .promptsDelete(sessionId, cname)
            .then((res) => {
              const msg = res.info || `Deleted custom prompt "${cname}".`;
              notify(msg);
              return load(msg);
            })
            .catch((err: unknown) => {
              const msg = formatError(err);
              notify(msg, true);
              return load(msg, true);
            });
        });
      });

      const metaChildren: HTMLElement[] = [
        el("code", { className: "text-warning", text: cname }),
        el("span", { className: "badge text-bg-secondary", text: "custom" }),
      ];
      if (active) {
        metaChildren.push(el("span", { className: "badge text-bg-success", text: "Active" }));
      }

      customList.appendChild(
        el("div", { className: "sag-prov-row" }, [
          el("div", { className: "sag-prov-row-info" }, [
            el("div", { className: "d-flex flex-wrap align-items-center gap-2" }, metaChildren),
          ]),
          el("div", { className: "d-flex flex-wrap align-items-center gap-1" }, [
            selectBtn,
            editBtn,
            deleteBtn,
          ]),
        ]),
      );
    }
    body.appendChild(customList);
  };

  await load();
}

async function renderMemorySubTab(
  body: HTMLElement,
  sessionId: string,
  callbacks?: PromptsHooksCallbacks,
): Promise<void> {
  let addScope: "global" | "project" = "global";
  let filterScope: "all" | "global" | "project" = "all";
  let searchQuery = "";
  let pendingCompactPreview = "";
  let compacting = false;
  let reloadSeq = 0;

  const notify = (msg: string, isError = false): void => {
    callbacks?.onNotify?.(msg, isError);
  };

  const load = async (flash = "", isErr = false): Promise<void> => {
    const seq = ++reloadSeq;
    let data: MemoryGetResult;
    try {
      data = await rpc.memoryGet(sessionId);
    } catch (err: unknown) {
      if (seq !== reloadSeq) return;
      clearNode(body);
      body.appendChild(el("div", { className: "alert alert-danger small", text: formatError(err) }));
      return;
    }
    if (seq !== reloadSeq) return;
    clearNode(body);
    if (!data.projectAvailable) {
      addScope = "global";
      if (filterScope === "project") filterScope = "all";
    }

    const compactLabel = (): string => {
      if (compacting) return "Compacting...";
      return addScope === "project" ? "Compact Project..." : "Compact Global...";
    };

    const compactBtn = btn(compactLabel(), "btn btn-sm btn-outline-warning", () => {
      if (compacting) return;
      compacting = true;
      compactBtn.disabled = true;
      compactBtn.textContent = "Compacting...";
      void (async () => {
        let flashMsg = "";
        let isErr = false;
        try {
          const res = await rpc.memoryMutate({
            sessionId,
            action: "compactPreview",
            scope: addScope,
          });
          pendingCompactPreview = res.info ?? "";
          flashMsg = "Compaction preview ready below. Review and Apply or Discard.";
        } catch (err: unknown) {
          flashMsg = formatError(err);
          isErr = true;
        } finally {
          compacting = false;
        }
        notify(flashMsg, isErr);
        await load(flashMsg, isErr);
      })();
    });
    compactBtn.disabled = compacting;

    const reloadBtn = btn("Reload", "btn btn-sm btn-outline-info", () => {
      reloadBtn.disabled = true;
      reloadBtn.textContent = "Reloading...";
      void rpc
        .memoryMutate({ sessionId, action: "reload" })
        .then((res) => {
          const msg = res.info || "Reloaded memory.";
          notify(msg);
          return load(msg);
        })
        .catch((err: unknown) => {
          const msg = formatError(err);
          notify(msg, true);
          return load(msg, true);
        });
    });

    body.appendChild(
      el("div", { className: "d-flex flex-wrap justify-content-between align-items-center gap-2 mb-3" }, [
        el("h4", { className: "h6 fw-semibold mb-0", text: "Memory (MEMORY.md)" }),
        el("div", { className: "d-flex align-items-center gap-2" }, [compactBtn, reloadBtn]),
      ]),
    );

    const flashBox = el("div");
    const showInlineFlash = (msg: string, err = false): void => {
      clearNode(flashBox);
      if (!msg) return;
      flashBox.appendChild(
        el("div", {
          className: err ? "alert alert-danger py-2 small mb-3" : "alert alert-info py-2 small mb-3",
          attrs: { role: err ? "alert" : "status" },
          text: msg,
        }),
      );
    };
    showInlineFlash(flash, isErr);
    body.appendChild(flashBox);

    // Usage progress bars with native <progress> (100% CSP-clean, zero inline style=).
    if (data.usage.length > 0) {
      const usageList = el("div", { className: "sag-prov-list mb-3" });
      for (const u of data.usage) {
        const fmt = formatMemoryUsage(u.runes, u.maxRunes);
        const toneTextClass =
          fmt.tone === "danger"
            ? "text-danger fw-semibold"
            : fmt.tone === "warn"
              ? "text-warning fw-semibold"
              : "text-secondary";
        const rowChildren: HTMLElement[] = [
          el("div", { className: "d-flex flex-wrap justify-content-between align-items-center gap-2 mb-1" }, [
            el("span", {
              className: "small fw-semibold text-capitalize",
              text: `${u.scope} MEMORY.md`,
              title: u.path,
            }),
            el("span", {
              className: `small font-monospace ${toneTextClass}`,
              text: fmt.formatted,
              title: u.path,
            }),
          ]),
        ];
        if (u.maxRunes > 0) {
          rowChildren.push(
            el("progress", {
              className: `sag-mem-progress sag-mem-progress-${fmt.tone} w-100`,
              attrs: {
                value: String(Math.min(Math.max(0, u.runes), u.maxRunes)),
                max: String(u.maxRunes),
                "aria-label": `${u.scope} memory usage`,
              },
            }),
          );
        }
        usageList.appendChild(
          el("div", { className: "sag-prov-row d-block" }, rowChildren),
        );
      }
      body.appendChild(usageList);
    }

    // Pending compaction preview box.
    if (pendingCompactPreview) {
      const applyBtn = btn("Apply Compaction", "btn btn-sm btn-success", () => {
        applyBtn.disabled = true;
        applyBtn.textContent = "Applying...";
        void rpc
          .memoryMutate({ sessionId, action: "compactApply" })
          .then((res) => {
            pendingCompactPreview = "";
            const msg = res.info || "Applied memory compaction.";
            notify(msg);
            return load(msg);
          })
          .catch((err: unknown) => {
            pendingCompactPreview = "";
            const msg = formatError(err);
            notify(msg, true);
            return load(msg, true);
          });
      });
      const discardBtn = btn("Discard", "btn btn-sm btn-outline-secondary", () => {
        discardBtn.disabled = true;
        void rpc
          .memoryMutate({ sessionId, action: "compactAbort" })
          .then(() => {
            pendingCompactPreview = "";
            const msg = "Discarded compaction proposal.";
            notify(msg);
            return load(msg);
          })
          .catch((err: unknown) => {
            pendingCompactPreview = "";
            const msg = formatError(err);
            notify(msg, true);
            return load(msg, true);
          });
      });
      body.appendChild(
        el("div", { className: "border border-warning rounded p-3 mb-3 bg-dark" }, [
          el("div", { className: "small fw-semibold text-warning mb-2", text: "Proposed Compaction" }),
          el("pre", {
            className: "small font-monospace bg-black p-2 rounded overflow-auto mb-2 sag-scroll-12rem",
            text: pendingCompactPreview,
          }),
          el("div", { className: "d-flex gap-2" }, [applyBtn, discardBtn]),
        ]),
      );
    }

    // Add memory fact form.
    const memInput = el("input", {
      className: "form-control form-control-sm bg-black text-light border-secondary",
      attrs: { type: "text", placeholder: "Add a persistent memory fact..." },
    });
    const scopeSel = el(
      "select",
      {
        className: "form-select form-select-sm bg-black text-light border-secondary sag-maxw-7_5rem",
        attrs: { "aria-label": "Target memory scope" },
      },
      [
        el("option", {
          text: "Global",
          attrs: { value: "global", ...(addScope === "global" ? { selected: "selected" } : {}) },
        }),
        ...(data.projectAvailable
          ? [
              el("option", {
                text: "Project",
                attrs: {
                  value: "project",
                  ...(addScope === "project" ? { selected: "selected" } : {}),
                },
              }),
            ]
          : []),
      ],
    );
    scopeSel.addEventListener("change", () => {
      addScope = scopeSel.value === "project" ? "project" : "global";
      compactBtn.textContent = compactLabel();
    });
    let addingMem = false;
    const submitMem = (): void => {
      if (addingMem) return;
      const text = memInput.value.trim();
      if (!text) return;
      addingMem = true;
      addBtn.disabled = true;
      memInput.disabled = true;
      void rpc
        .memoryMutate({ sessionId, action: "add", scope: addScope, text })
        .then((res) => {
          pendingCompactPreview = "";
          const msg = res.info || "Saved memory.";
          notify(msg);
          return load(msg);
        })
        .catch((err: unknown) => {
          addingMem = false;
          addBtn.disabled = false;
          memInput.disabled = false;
          const msg = formatError(err);
          notify(msg, true);
          showInlineFlash(msg, true);
        });
    };
    const addBtn = btn("Add", "btn btn-sm btn-primary text-nowrap", submitMem);
    memInput.addEventListener("keydown", (ev) => {
      if (ev.key === "Enter") {
        ev.preventDefault();
        submitMem();
      }
    });
    body.appendChild(
      el("div", { className: "d-flex gap-2 mb-3" }, [
        scopeSel,
        memInput,
        addBtn,
      ]),
    );

    // Filter pills (All | Global | Project) + search input.
    const entriesContainer = el("div", { className: "mb-4" });
    const searchInput = el("input", {
      className: "form-control form-control-sm bg-black text-light border-secondary",
      attrs: {
        type: "search",
        placeholder: "Search saved memories...",
        "aria-label": "Search saved memories",
      },
    });
    searchInput.value = searchQuery;

    const filterButtons: Array<{ val: "all" | "global" | "project"; el: HTMLButtonElement }> = [];
    const makeFilterBtn = (val: "all" | "global" | "project", label: string): HTMLButtonElement => {
      const b = btn(
        label,
        "sag-prov-scope-btn",
        () => {
          if (filterScope === val) return;
          filterScope = val;
          for (const item of filterButtons) {
            item.el.setAttribute("aria-pressed", item.val === filterScope ? "true" : "false");
          }
          renderEntriesList();
        },
        { "aria-pressed": filterScope === val ? "true" : "false" },
      );
      filterButtons.push({ val, el: b });
      return b;
    };

    const scopePills: HTMLButtonElement[] = [
      makeFilterBtn("all", "All"),
      makeFilterBtn("global", "Global"),
    ];
    if (data.projectAvailable) {
      scopePills.push(makeFilterBtn("project", "Project"));
    }

    const renderEntriesList = (): void => {
      clearNode(entriesContainer);
      if (data.entries.length === 0) {
        entriesContainer.appendChild(
          el("div", { className: "sag-prov-empty" }, [
            el("div", { className: "small text-secondary", text: "No saved memories yet." }),
          ]),
        );
        return;
      }
      const q = searchQuery.trim().toLowerCase();
      const filtered: MemoryEntryItem[] = data.entries.filter((entry) => {
        if (filterScope !== "all" && entry.scope.toLowerCase() !== filterScope) return false;
        if (q.length > 0) {
          const textMatch = entry.text.toLowerCase().includes(q);
          const dateMatch = (entry.date ?? "").toLowerCase().includes(q);
          const scopeMatch = entry.scope.toLowerCase().includes(q);
          if (!textMatch && !dateMatch && !scopeMatch) return false;
        }
        return true;
      });

      if (filtered.length === 0) {
        entriesContainer.appendChild(
          el("div", { className: "sag-prov-empty" }, [
            el("div", {
              className: "small text-secondary mb-2",
              text: "No memories match the current filter.",
            }),
            btn("Clear Filters", "btn btn-sm btn-outline-secondary", () => {
              filterScope = "all";
              searchQuery = "";
              searchInput.value = "";
              for (const item of filterButtons) {
                item.el.setAttribute("aria-pressed", item.val === "all" ? "true" : "false");
              }
              renderEntriesList();
            }),
          ]),
        );
        return;
      }

      const listEl = el("div", { className: "sag-prov-list" });
      for (const entry of filtered) {
        const removeBtn = btn("Remove", "btn btn-sm btn-outline-danger py-0 text-nowrap", () => {
          void confirmAction({
            title: "Remove memory entry",
            body: `Remove memory #${entry.index} from ${entry.scope} MEMORY.md?\n\n"${entry.text}"`,
            confirmLabel: "Remove",
            danger: true,
          }).then((ok) => {
            if (!ok) return;
            removeBtn.disabled = true;
            return rpc
              .memoryMutate({ sessionId, action: "remove", index: entry.index })
              .then((res) => {
                pendingCompactPreview = "";
                const msg = res.info || "Removed memory.";
                notify(msg);
                return load(msg);
              })
              .catch((err: unknown) => {
                const msg = formatError(err);
                notify(msg, true);
                return load(msg, true);
              });
          });
        });

        const badges: HTMLElement[] = [
          el("span", { className: "badge text-bg-secondary", text: `#${entry.index}` }),
          el("span", {
            className: "badge text-bg-dark border border-secondary",
            text: entry.scope,
          }),
        ];
        if (entry.date) {
          badges.push(
            el("span", { className: "small text-secondary font-monospace", text: entry.date }),
          );
        }

        listEl.appendChild(
          el("div", { className: "sag-prov-row align-items-start" }, [
            el("div", { className: "sag-prov-row-info" }, [
              el("div", { className: "d-flex flex-wrap align-items-center gap-1 mb-1" }, badges),
              el("div", { className: "small text-light text-break", text: entry.text }),
            ]),
            removeBtn,
          ]),
        );
      }
      entriesContainer.appendChild(listEl);
    };

    searchInput.addEventListener("input", () => {
      searchQuery = searchInput.value;
      renderEntriesList();
    });

    body.appendChild(
      el("div", { className: "d-flex flex-wrap align-items-center gap-2 mb-2" }, [
        el(
          "div",
          {
            className: "sag-prov-scope-seg",
            attrs: { role: "group", "aria-label": "Filter memories by scope" },
          },
          scopePills,
        ),
        el("div", { className: "flex-grow-1" }, [searchInput]),
      ]),
    );

    renderEntriesList();
    body.appendChild(entriesContainer);

    // Standing Session Constraints (/constraints).
    const constraintsHeaderActions: HTMLElement[] = [];
    if (data.constraints.length > 0) {
      constraintsHeaderActions.push(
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
              .then((res) => {
                const msg = res.info || "Cleared standing constraints.";
                notify(msg);
                return load(msg);
              })
              .catch((err: unknown) => {
                const msg = formatError(err);
                notify(msg, true);
                return load(msg, true);
              });
          });
        }),
      );
    }

    body.appendChild(
      el("div", { className: "pt-3 border-top border-secondary" }, [
        el("div", { className: "d-flex justify-content-between align-items-center mb-2" }, [
          el("h4", {
            className: "h6 fw-semibold mb-0",
            text: "Standing Session Constraints (/constraints)",
          }),
          ...constraintsHeaderActions,
        ]),
      ]),
    );

    const cInp = el("input", {
      className: "form-control form-control-sm bg-black text-light border-secondary",
      attrs: {
        type: "text",
        placeholder: "Add a standing constraint for this session (survives compression)...",
      },
    });
    let addingConstraint = false;
    const addConstraint = (): void => {
      if (addingConstraint) return;
      const text = cInp.value.trim();
      if (!text) return;
      addingConstraint = true;
      addConstraintBtn.disabled = true;
      cInp.disabled = true;
      void rpc
        .memoryMutate({ sessionId, action: "constraintAdd", text })
        .then((res) => {
          const msg = res.info || "Added standing constraint.";
          notify(msg);
          return load(msg);
        })
        .catch((err: unknown) => {
          addingConstraint = false;
          addConstraintBtn.disabled = false;
          cInp.disabled = false;
          const msg = formatError(err);
          notify(msg, true);
          showInlineFlash(msg, true);
        });
    };
    const addConstraintBtn = btn(
      "Add Constraint",
      "btn btn-sm btn-outline-primary text-nowrap",
      addConstraint,
    );
    cInp.addEventListener("keydown", (ev) => {
      if (ev.key === "Enter") {
        ev.preventDefault();
        addConstraint();
      }
    });

    body.appendChild(
      el("div", { className: "d-flex gap-2 mb-2" }, [
        cInp,
        addConstraintBtn,
      ]),
    );

    if (data.constraints.length === 0) {
      body.appendChild(
        el("div", { className: "sag-prov-empty" }, [
          el("div", {
            className: "small text-secondary",
            text: "No standing constraints set for this session.",
          }),
        ]),
      );
    } else {
      const cList = el("div", { className: "sag-prov-list" });
      for (const c of data.constraints) {
        cList.appendChild(
          el("div", { className: "sag-prov-row py-2" }, [
            el("span", { className: "small text-light text-break", text: c }),
          ]),
        );
      }
      body.appendChild(cList);
    }
  };

  await load();
}

/**
 * Renders the unified Prompts & Memory Settings tab with two sub-tabs:
 * System Prompts and Memory & Constraints.
 */
export async function renderPromptsAndMemoryTab(
  container: HTMLElement,
  sessionId: string,
  initialSubTab: "prompts" | "memory",
  onSubTabChange?: (next: "prompts" | "memory") => void,
  callbacks?: PromptsHooksCallbacks,
): Promise<void> {
  clearNode(container);
  let activeSubTab: "prompts" | "memory" = initialSubTab;

  const subTabBody = el("div", { attrs: { role: "tabpanel" } });
  const subTabButtons: Array<{ id: "prompts" | "memory"; el: HTMLButtonElement }> = [];
  let subTabSeq = 0;

  const switchSubTab = async (next: "prompts" | "memory", emit: boolean): Promise<void> => {
    activeSubTab = next;
    const mySeq = ++subTabSeq;
    for (const item of subTabButtons) {
      item.el.setAttribute("aria-selected", item.id === activeSubTab ? "true" : "false");
    }
    if (emit) onSubTabChange?.(next);
    clearNode(subTabBody);
    // Mount each sub-tab inside a detached-on-switch child host so late async
    // completions (e.g. Compact Global...) cannot clobber the newly selected tab.
    const subHost = el("div");
    subTabBody.appendChild(subHost);
    if (activeSubTab === "memory") {
      await renderMemorySubTab(subHost, sessionId, callbacks);
    } else {
      await renderSystemPromptsSubTab(subHost, sessionId, callbacks);
    }
    if (mySeq !== subTabSeq && subHost.parentNode === subTabBody) {
      subHost.remove();
    }
  };

  const makeTabBtn = (id: "prompts" | "memory", label: string): HTMLButtonElement => {
    const b = btn(
      label,
      "sag-prov-tab-btn",
      () => {
        if (activeSubTab === id) return;
        void switchSubTab(id, true);
      },
      {
        role: "tab",
        "aria-selected": activeSubTab === id ? "true" : "false",
      },
    );
    subTabButtons.push({ id, el: b });
    return b;
  };

  container.appendChild(
    el("div", { className: "sag-prov-header" }, [
      el("div", undefined, [
        el("h3", { className: "sag-prov-title", text: "Prompts & Memory" }),
        el("p", {
          className: "sag-prov-subtitle",
          text: "Select a system prompt persona, manage custom prompts, and maintain persistent MEMORY.md facts.",
        }),
      ]),
    ]),
  );

  container.appendChild(
    el(
      "div",
      {
        className: "sag-prov-modal-tabs mb-3",
        attrs: { role: "tablist", "aria-label": "Prompts and memory sections" },
      },
      [makeTabBtn("prompts", "System Prompts"), makeTabBtn("memory", "Memory & Constraints")],
    ),
  );

  container.appendChild(subTabBody);
  await switchSubTab(initialSubTab, false);
}

function buildHookStatusBadge(h: HookInfoItem, globalEnabled: boolean): HTMLElement {
  if (!h.trusted) {
    return el("span", { className: "badge text-bg-warning text-dark", text: "Untrusted" });
  }
  if (!globalEnabled) {
    return el("span", { className: "badge text-bg-secondary", text: "Paused globally" });
  }
  if (!h.enabled) {
    return el("span", { className: "badge text-bg-secondary", text: "Disabled" });
  }
  return el("span", { className: "badge text-bg-success", text: "Active" });
}

function openHookInspectModal(
  h: HookInfoItem,
  globalEnabled: boolean,
  onTrust?: () => Promise<boolean>,
): void {
  const display = hookDisplayTitle(h);
  const dlg = createStackedDialog(`Inspect Hook ${display.title}`);

  const metaRows: Array<[string, string]> = [
    ["Event", h.event],
    ["Matcher", h.matcher || "(all)"],
    ["Source", h.source],
    ["Runs on", h.runsOn || "local"],
    ["Timeout", h.timeout && h.timeout > 0 ? `${h.timeout}s` : "default"],
    ["Execution", h.sequential ? "Sequential" : "Parallel"],
    ["Trust", h.trusted ? "Trusted" : "Untrusted"],
    ["Session state", !globalEnabled ? "Paused globally" : h.enabled ? "Enabled" : "Disabled"],
  ];

  const metaList = el("dl", { className: "row small mb-0" });
  for (const [label, value] of metaRows) {
    metaList.append(
      el("dt", { className: "col-sm-3 text-secondary fw-medium", text: label }),
      el("dd", { className: "col-sm-9 font-monospace text-light mb-1 text-break", text: value }),
    );
  }

  const headEl = el("div", { className: "sag-prov-modal-head" }, [
    el("div", { className: "sag-prov-modal-title-wrap" }, [
      el("h3", { className: "h6 mb-0 fw-semibold text-truncate", text: display.title }),
      buildHookStatusBadge(h, globalEnabled),
    ]),
    btn("Close (Esc)", "btn btn-sm btn-outline-secondary py-0", () => {
      dlg.close();
    }),
  ]);

  const bodyChildren: HTMLElement[] = [
    el("div", { className: "small fw-semibold text-secondary mb-1", text: "Command" }),
    el("pre", {
      className: "small font-monospace bg-black p-2 rounded pre-wrap text-break mb-3",
      text: h.command,
    }),
  ];
  if (h.description) {
    bodyChildren.push(
      el("div", { className: "small fw-semibold text-secondary mb-1", text: "Description" }),
      el("p", { className: "small text-light mb-3", text: h.description }),
    );
  }
  bodyChildren.push(
    el("div", { className: "small fw-semibold text-secondary mb-2", text: "Metadata" }),
    metaList,
  );

  const footerActions: HTMLElement[] = [];
  if (!h.trusted && onTrust) {
    const trustBtn = btn("Trust Hook...", "btn btn-sm btn-warning", () => {
      trustBtn.disabled = true;
      void onTrust()
        .then((trusted) => {
          if (trusted) {
            dlg.close();
          } else {
            trustBtn.disabled = false;
          }
        })
        .catch(() => {
          trustBtn.disabled = false;
        });
    });
    footerActions.push(trustBtn);
  }
  footerActions.push(
    btn("Close", "btn btn-sm btn-outline-secondary", () => {
      dlg.close();
    }),
  );

  dlg.append(
    headEl,
    el("div", { className: "sag-prov-modal-body" }, bodyChildren),
    el("div", { className: "sag-prov-modal-footer justify-content-end" }, footerActions),
  );
}

/**
 * Renders the Lifecycle Hooks Settings tab with event grouping, full-command
 * inspection, confirmed per-hook trust, session-only notice, and empty-state
 * configuration guide.
 */
export async function renderHooksSettingsTab(
  container: HTMLElement,
  sessionId: string,
  callbacks?: PromptsHooksCallbacks,
): Promise<void> {
  let lastTestOutput = "";
  let lastTestedHookName = "";
  let filterQuery = "";
  let filterEvent = "all";
  let onlyUntrusted = false;
  let reloadSeq = 0;

  const notify = (msg: string, isError = false): void => {
    callbacks?.onNotify?.(msg, isError);
  };

  const confirmAndTrustHook = async (
    h: HookInfoItem,
    reloadFn: (flash?: string, isErr?: boolean) => Promise<void>,
  ): Promise<boolean> => {
    const hookName = h.name || h.command;
    const ok = await confirmAction({
      title: `Trust hook "${hookName}"?`,
      body: `Allow this ${h.source} hook on ${h.event} to execute the following command?\n\n${h.command}`,
      confirmLabel: "Trust Hook",
    });
    if (!ok) return false;
    try {
      const res = await rpc.hooksMutate({
        sessionId,
        action: "trust",
        name: hookName,
        event: h.event,
        source: h.source,
        command: h.command,
      });
      const msg = res.info || `Trusted hook "${hookName}".`;
      notify(msg);
      await reloadFn(msg);
      return true;
    } catch (err: unknown) {
      const msg = formatError(err);
      notify(msg, true);
      await reloadFn(msg, true);
      return false;
    }
  };

  const load = async (flash = "", isErr = false): Promise<void> => {
    const seq = ++reloadSeq;
    let data: HooksListResult;
    try {
      data = await rpc.hooksList(sessionId);
    } catch (err: unknown) {
      if (seq !== reloadSeq) return;
      clearNode(container);
      container.appendChild(
        el("div", { className: "alert alert-danger small", text: formatError(err) }),
      );
      return;
    }
    if (seq !== reloadSeq) return;
    clearNode(container);

    const hasUntrusted = data.hooks.some((h) => !h.trusted);
    const headerActions: HTMLElement[] = [
      btn(
        data.globalEnabled ? "Global: Enabled" : "Global: Disabled",
        data.globalEnabled ? "btn btn-sm btn-success" : "btn btn-sm btn-outline-warning",
        () => {
          void rpc
            .hooksMutate({
              sessionId,
              action: data.globalEnabled ? "disableAll" : "enableAll",
            })
            .then((res) => {
              const msg = res.info || "Updated global hooks state.";
              notify(msg);
              return load(msg);
            })
            .catch((err: unknown) => {
              const msg = formatError(err);
              notify(msg, true);
              return load(msg, true);
            });
        },
      ),
    ];

    if (hasUntrusted) {
      headerActions.push(
        btn("Trust All Project Hooks", "btn btn-sm btn-outline-warning", () => {
          void confirmAction({
            title: "Trust all project hooks",
            body: "Trust every project-defined hook in this workspace so it can execute shell commands?",
            confirmLabel: "Trust All",
          }).then((ok) => {
            if (!ok) return;
            return rpc
              .hooksMutate({ sessionId, action: "trustAll" })
              .then((res) => {
                const msg = res.info || "Trusted all project hooks.";
                notify(msg);
                return load(msg);
              })
              .catch((err: unknown) => {
                const msg = formatError(err);
                notify(msg, true);
                return load(msg, true);
              });
          });
        }),
      );
    }

    const reloadBtn = btn("Reload Hooks", "btn btn-sm btn-outline-info", () => {
      reloadBtn.disabled = true;
      reloadBtn.textContent = "Reloading...";
      void rpc
        .hooksMutate({ sessionId, action: "reload" })
        .then((res) => {
          const msg = res.info || "Reloaded hooks.";
          notify(msg);
          return load(msg);
        })
        .catch((err: unknown) => {
          const msg = formatError(err);
          notify(msg, true);
          return load(msg, true);
        });
    });
    headerActions.push(reloadBtn);

    container.appendChild(
      el("div", { className: "sag-prov-header" }, [
        el("div", undefined, [
          el("h3", { className: "sag-prov-title", text: "Lifecycle Hooks" }),
          el("p", {
            className: "sag-prov-subtitle",
            text: "Enable and disable toggles apply to this session only (reset on Reload). Trust is saved per workspace.",
          }),
        ]),
        el("div", { className: "sag-prov-header-actions flex-wrap" }, headerActions),
      ]),
    );

    if (!data.globalEnabled) {
      container.appendChild(
        el(
          "div",
          {
            className:
              "alert alert-warning py-2 small d-flex flex-wrap align-items-center justify-content-between gap-2 mb-3",
          },
          [
            el("span", { text: "All lifecycle hooks are paused for this session." }),
            btn("Enable All", "btn btn-sm btn-warning py-0", () => {
              void rpc
                .hooksMutate({ sessionId, action: "enableAll" })
                .then((res) => {
                  const msg = res.info || "Enabled global hooks.";
                  notify(msg);
                  return load(msg);
                })
                .catch((err: unknown) => {
                  const msg = formatError(err);
                  notify(msg, true);
                  return load(msg, true);
                });
            }),
          ],
        ),
      );
    }

    if (flash) {
      container.appendChild(
        el("div", {
          className: isErr ? "alert alert-danger py-2 small mb-3" : "alert alert-info py-2 small mb-3",
          text: flash,
        }),
      );
    }

    if (lastTestOutput) {
      const heading = lastTestedHookName
        ? `Hook Test Output: ${lastTestedHookName}`
        : "Last Hook Test Output";
      container.appendChild(
        el("div", { className: "border border-secondary rounded p-2 mb-3 bg-dark" }, [
          el("div", { className: "d-flex justify-content-between align-items-center mb-1" }, [
            el("span", { className: "small fw-semibold text-info", text: heading }),
            btn("Dismiss", "btn btn-sm btn-link text-secondary py-0", () => {
              lastTestOutput = "";
              lastTestedHookName = "";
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

    if (data.hooks.length === 0) {
      const copyBtn = btn("Copy Example JSON", "btn btn-sm btn-outline-light", () => {
        void rpc
          .copyText(HOOK_EXAMPLE_JSON)
          .then(() => {
            copyBtn.textContent = "Copied";
            notify("Copied hook configuration example.");
          })
          .catch(() => {
            void navigator.clipboard?.writeText(HOOK_EXAMPLE_JSON).catch(() => {});
            copyBtn.textContent = "Copied";
          });
      });

      const detailsEl = el("details", { className: "text-start mt-3" }, [
        el("summary", {
          className: "small text-info fw-medium",
          text: "Show minimal settings.json example",
        }),
        el("pre", {
          className: "small font-monospace bg-black p-2 rounded mt-2 mb-2 overflow-auto",
          text: HOOK_EXAMPLE_JSON,
        }),
        copyBtn,
      ]);

      const globalDir = callbacks?.globalDirDisplay?.trim() || DEFAULT_GLOBAL_DIR_DISPLAY;
      const projectDir = callbacks?.projectDirName?.trim() || DEFAULT_PROJECT_DIR_NAME;
      container.appendChild(
        el("div", { className: "sag-prov-empty" }, [
          el("div", { className: "fw-semibold mb-1", text: "No lifecycle hooks configured" }),
          el("p", {
            className: "small text-secondary mb-2",
            text: `Add hooks to ${globalDir}/settings.json (global) or ${projectDir}/settings.json (project). Supported events include BeforeTool, AfterTool, BeforeAgent, AfterAgent, and SessionStart.`,
          }),
          detailsEl,
        ]),
      );
      return;
    }

    const groupsHost = el("div");

    const renderGroups = (): void => {
      clearNode(groupsHost);
      const grouped = groupHooksByEvent(data.hooks, {
        query: filterQuery,
        event: filterEvent,
        onlyUntrusted,
      });

      if (grouped.length === 0) {
        groupsHost.appendChild(
          el("div", { className: "sag-prov-empty" }, [
            el("div", {
              className: "small text-secondary mb-2",
              text: "No hooks match the current filter.",
            }),
            btn("Clear Filters", "btn btn-sm btn-outline-secondary", () => {
              filterQuery = "";
              filterEvent = "all";
              onlyUntrusted = false;
              void load();
            }),
          ]),
        );
        return;
      }

      for (const group of grouped) {
        groupsHost.appendChild(
          el("div", { className: "d-flex align-items-center gap-2 mt-3 mb-2" }, [
            el("h4", { className: "h6 fw-semibold mb-0", text: group.event }),
            el("span", {
              className: "badge text-bg-secondary",
              text: String(group.hooks.length),
            }),
          ]),
        );

        const listEl = el("div", { className: "sag-prov-list mb-2" });
        for (const h of group.hooks) {
          const hookName = h.name || h.command;
          const display = hookDisplayTitle(h);
          const dimmed = !h.enabled || !data.globalEnabled;

          const badges: HTMLElement[] = [
            buildHookStatusBadge(h, data.globalEnabled),
            el("span", {
              className: "badge text-bg-dark border border-secondary",
              text: h.source,
            }),
          ];
          if (h.runsOn) {
            badges.push(
              el("span", {
                className: "badge text-bg-dark border border-secondary",
                text: `runsOn:${h.runsOn}`,
              }),
            );
          }
          if (h.matcher) {
            badges.push(el("code", { className: "small text-info", text: h.matcher }));
          }
          if (h.timeout && h.timeout > 0) {
            badges.push(
              el("span", {
                className: "badge text-bg-dark border border-secondary font-monospace",
                text: `${h.timeout}s`,
                title: `Timeout: ${h.timeout} seconds`,
              }),
            );
          }
          if (h.sequential) {
            badges.push(
              el("span", {
                className: "badge text-bg-info text-dark",
                text: "sequential",
              }),
            );
          }

          const infoChildren: HTMLElement[] = [
            el("div", { className: "d-flex flex-wrap align-items-center gap-1 mb-1" }, [
              el("span", { className: "sag-prov-row-name text-truncate", text: display.title }),
              ...badges,
            ]),
          ];
          if (display.showCommandLine) {
            infoChildren.push(
              el("div", {
                className: "small text-secondary font-monospace text-truncate",
                text: h.command,
                title: h.command,
              }),
            );
          }
          if (h.description) {
            infoChildren.push(
              el("div", { className: "small text-secondary", text: h.description }),
            );
          }

          const rowActions: HTMLElement[] = [
            btn("Inspect", "btn btn-sm btn-outline-light py-0", () => {
              openHookInspectModal(
                h,
                data.globalEnabled,
                !h.trusted ? () => confirmAndTrustHook(h, load) : undefined,
              );
            }),
          ];

          if (!h.trusted) {
            rowActions.push(
              btn("Trust", "btn btn-sm btn-outline-warning py-0", () => {
                void confirmAndTrustHook(h, load);
              }),
            );
          }

          const toggleBtn = btn(
            h.enabled ? "Disable" : "Enable",
            h.enabled ? "btn btn-sm btn-outline-secondary py-0" : "btn btn-sm btn-outline-success py-0",
            () => {
              toggleBtn.disabled = true;
              void rpc
                .hooksMutate({
                  sessionId,
                  action: h.enabled ? "disable" : "enable",
                  name: hookName,
                })
                .then((res) => {
                  const msg = res.info || `Updated hook "${hookName}".`;
                  notify(msg);
                  return load(msg);
                })
                .catch((err: unknown) => {
                  const msg = formatError(err);
                  notify(msg, true);
                  return load(msg, true);
                });
            },
          );
          rowActions.push(toggleBtn);

          const testBtn = btn("Test", "btn btn-sm btn-outline-info py-0", () => {
            if (!h.trusted) return;
            testBtn.disabled = true;
            testBtn.textContent = "Testing...";
            void rpc
              .hooksMutate({
                sessionId,
                action: "test",
                name: hookName,
                event: h.event,
                source: h.source,
                command: h.command,
              })
              .then((res) => {
                lastTestedHookName = display.title;
                lastTestOutput = res.info || "(no output)";
                const msg = `Tested hook "${display.title}".`;
                notify(msg);
                return load(msg);
              })
              .catch((err: unknown) => {
                const msg = formatError(err);
                notify(msg, true);
                return load(msg, true);
              });
          });
          if (!h.trusted) {
            testBtn.disabled = true;
            testBtn.title = "Trust this project hook before testing";
          }
          rowActions.push(testBtn);

          listEl.appendChild(
            el(
              "div",
              {
                className: dimmed
                  ? "sag-prov-row align-items-start opacity-75"
                  : "sag-prov-row align-items-start",
              },
              [
                el("div", { className: "sag-prov-row-info" }, infoChildren),
                el("div", { className: "d-flex flex-wrap align-items-center gap-1" }, rowActions),
              ],
            ),
          );
        }
        groupsHost.appendChild(listEl);
      }
    };

    if (data.hooks.length > HOOKS_FILTER_THRESHOLD) {
      const distinctEvents = Array.from(new Set(data.hooks.map((h) => h.event).filter(Boolean)));
      const searchInp = el("input", {
        className: "form-control form-control-sm bg-black text-light border-secondary",
        attrs: {
          type: "search",
          placeholder: "Filter hooks by name, command, or matcher...",
          "aria-label": "Filter hooks",
        },
      });
      searchInp.value = filterQuery;
      searchInp.addEventListener("input", () => {
        filterQuery = searchInp.value;
        renderGroups();
      });

      const eventSel = el(
        "select",
        {
          className: "form-select form-select-sm bg-black text-light border-secondary w-auto",
          attrs: { "aria-label": "Filter hooks by event" },
        },
        [
          el("option", {
            text: "All events",
            attrs: { value: "all", ...(filterEvent === "all" ? { selected: "selected" } : {}) },
          }),
          ...distinctEvents.map((evName) =>
            el("option", {
              text: evName,
              attrs: {
                value: evName,
                ...(filterEvent === evName ? { selected: "selected" } : {}),
              },
            }),
          ),
        ],
      );
      eventSel.addEventListener("change", () => {
        filterEvent = eventSel.value;
        renderGroups();
      });

      const untrustedBtn = btn(
        "Untrusted only",
        "sag-prov-scope-btn",
        () => {
          onlyUntrusted = !onlyUntrusted;
          untrustedBtn.setAttribute("aria-pressed", onlyUntrusted ? "true" : "false");
          renderGroups();
        },
        { "aria-pressed": onlyUntrusted ? "true" : "false" },
      );

      container.appendChild(
        el("div", { className: "d-flex flex-wrap align-items-center gap-2 mb-2" }, [
          el("div", { className: "flex-grow-1" }, [searchInp]),
          eventSel,
          el("div", { className: "sag-prov-scope-seg" }, [untrustedBtn]),
        ]),
      );
    }

    renderGroups();
    container.appendChild(groupsHost);
  };

  await load();
}
