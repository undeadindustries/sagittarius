// Models tuning tab and Modes & Subagents routing tab for the unified Settings modal.
// Follows the Providers tab design language (.sag-prov-header, .sag-prov-scope-seg,
// .sag-prov-list, .sag-prov-row, .sag-dialog-prov) with CSP-safe DOM construction.

import { confirmAction } from "./confirm.ts";
import { btn, clearNode, el, formatError, isIMEComposing } from "./dom.ts";
import { formatProviderModelLabel, sortActiveModels } from "./format.ts";
import { rpc } from "./rpc.ts";
import type {
  ActiveModelItem,
  MemoryGetResult,
  ModeModelChoice,
  ModeRouteItem,
  ModelsListResult,
  ModesGetResult,
} from "./types.ts";

export type SettingsScope = "chat" | "project" | "global";

export interface ModelsModesCallbacks {
  root?: string;
  hostId?: string;
  leasedByTitle?: string;
  onOpenTab?: (tab: "providers" | "general") => void;
  onRegisterUnsavedGuard?: (fn: (() => boolean) | null) => void;
  onNotify?: (msg: string, isError?: boolean) => void;
  onModelsChanged?: () => void;
}

export interface SlotMetadata {
  label: string;
  description: string;
}

export interface SubagentEnablementChip {
  name: string;
  enabled: boolean;
}

export function resolveSubagentSwitchWriteScope(
  selectedScope: SettingsScope,
  projectOwned: boolean,
  projectAvailable: boolean,
): { writeScope: SettingsScope; redirected: boolean } {
  if (selectedScope === "global" && projectOwned && projectAvailable) {
    return { writeScope: "project", redirected: true };
  }
  return { writeScope: selectedScope, redirected: false };
}

const PER_MODEL_KEYS = [
  "temperature",
  "contextLimit",
  "reasoningEffort",
  "reasoningHistory",
  "showThinking",
  "thinkingBudgetTokens",
  "hardThinkingBudget",
] as const;

type PerModelKey = (typeof PER_MODEL_KEYS)[number];

const QUICK_PICK_REASONING_EFFORTS = ["minimal", "low", "medium", "high"] as const;

const REASONING_HISTORY_OPTIONS: ReadonlyArray<{ value: string; label: string }> = [
  { value: "auto", label: "auto (model-family default + prune)" },
  { value: "keep", label: "keep (replay reasoning_content + prune older)" },
  { value: "keep-all", label: "keep-all (replay all turns, never prune)" },
  { value: "none", label: "none (strip reasoning_content)" },
];

interface TuningFieldSpec {
  key: PerModelKey;
  label: string;
  helper: string;
  kind: "number-float" | "number-int" | "reasoning-effort" | "reasoning-history" | "bool-select";
  min?: number;
  max?: number;
  step?: string;
}

const SAMPLING_AND_CONTEXT_FIELDS: readonly TuningFieldSpec[] = [
  {
    key: "temperature",
    label: "Temperature",
    helper: "Sampling randomness (typically 0.0 to 2.0). Lower values are more deterministic.",
    kind: "number-float",
    min: 0,
    max: 2,
    step: "0.1",
  },
  {
    key: "contextLimit",
    label: "Context Limit (tokens)",
    helper: "Override the model context window size in tokens. Leave empty for default.",
    kind: "number-int",
    min: 1,
    step: "1024",
  },
];

const REASONING_AND_THINKING_FIELDS: readonly TuningFieldSpec[] = [
  {
    key: "reasoningEffort",
    label: "Reasoning Effort",
    helper: "Controls how much reasoning compute the model spends per turn.",
    kind: "reasoning-effort",
  },
  {
    key: "reasoningHistory",
    label: "Reasoning History",
    helper: "Controls how prior reasoning blocks are replayed across multi-turn history.",
    kind: "reasoning-history",
  },
  {
    key: "showThinking",
    label: "Show Thinking",
    helper: "Display model thinking blocks in the conversation transcript.",
    kind: "bool-select",
  },
  {
    key: "thinkingBudgetTokens",
    label: "Thinking Budget (tokens, 0 = off)",
    helper: "Soft token budget for thinking blocks. Set to 0 to turn off.",
    kind: "number-int",
    min: 0,
    step: "1024",
  },
  {
    key: "hardThinkingBudget",
    label: "Hard Thinking Budget",
    helper: "Enforce the thinking token budget as a hard stop instead of a soft target.",
    kind: "bool-select",
  },
];

const MODE_SLOT_METADATA: Readonly<Record<string, SlotMetadata>> = {
  agent: {
    label: "Agent",
    description: "Autonomous coding mode with file edits, shell commands, and tools.",
  },
  plan: {
    label: "Plan",
    description: "Read-only research and planning mode (writes only under docs/plans/).",
  },
  ask: {
    label: "Ask",
    description: "Read-only Q&A mode for codebase questions without modifying files.",
  },
  debug: {
    label: "Debug",
    description: "Diagnostic mode focused on root-cause investigation and verification.",
  },
  "team-lead": {
    label: "Team Lead",
    description: "Multi-chat technical lead that coordinates specialist sessions across granted projects.",
  },
};

const SUBAGENT_SLOT_METADATA: Readonly<Record<string, SlotMetadata>> = {
  default: {
    label: "Default",
    description: "Fallback model for subagent slots that do not have a specific override.",
  },
  research: {
    label: "Research",
    description: "Read-only codebase and documentation explorer subagent.",
  },
  coding: {
    label: "Coding",
    description: "Implementation subagent for isolated edits and refactors.",
  },
  reviewer: {
    label: "Reviewer",
    description: "Code review subagent that audits diffs for bugs and regressions.",
  },
  utility: {
    label: "Utility",
    description: "Background evaluator used by /goal loops.",
  },
};

// ---------------------------------------------------------------------------
// Pure testable helpers
// ---------------------------------------------------------------------------

/**
 * Resolves the empty-option label for the reasoningEffort select so that in
 * Project scope an explicit Global override takes precedence over the model's
 * built-in default effort.
 */
export function resolveReasoningEffortDefaultLabel(
  scope: SettingsScope,
  globalVal: string,
  defaultEffort: string,
  projectVal = "",
): string {
  const p = projectVal.trim();
  const g = globalVal.trim();
  const d = defaultEffort.trim();
  if (scope === "chat") {
    if (p !== "") {
      return `(inherit project: ${p})`;
    }
    if (g !== "") {
      return `(inherit global: ${g})`;
    }
  } else if (scope === "project" && g !== "") {
    return `(inherit global: ${g})`;
  }
  if (d !== "") {
    return `(model default: ${d})`;
  }
  return "(inherit)";
}

/**
 * Counts how many of the 7 per-model tuning keys are explicitly set in the
 * requested scope ("chat", "project", or "global").
 */
export function countModelOverrides(
  item: ActiveModelItem,
  scope: SettingsScope,
): number {
  const settings =
    scope === "chat"
      ? item.chatSettings
      : scope === "project"
        ? item.projectSettings
        : item.globalSettings;
  if (!settings) return 0;
  let count = 0;
  for (const key of PER_MODEL_KEYS) {
    const val = settings[key];
    if (typeof val === "string" && val.trim() !== "") {
      count += 1;
    }
  }
  return count;
}

/**
 * Returns a human-readable label and 1-line description for an interaction
 * mode or subagent routing slot, falling back cleanly for custom/unknown slots.
 */
export function describeSlotMetadata(
  target: "modes" | "subagents",
  slot: string,
): SlotMetadata {
  const key = slot.trim().toLowerCase();
  const table = target === "modes" ? MODE_SLOT_METADATA : SUBAGENT_SLOT_METADATA;
  const known = table[key];
  if (known) {
    return known;
  }
  const formatted = key
    ? key
        .split(/[-_\s]+/)
        .filter((part) => part.length > 0)
        .map((part) => part.charAt(0).toUpperCase() + part.slice(1))
        .join(" ")
    : "Custom";
  return {
    label: formatted,
    description:
      target === "modes"
        ? "Custom model route override for this interaction mode."
        : "Custom model route override for this subagent slot.",
  };
}

/**
 * Parses the backend subagent enablement summary header (for example
 * "research on · coding on · reviewer off - switches in /settings") into
 * structured chips while stripping raw TUI command hints.
 */
export function parseSubagentEnablementSummary(header: string): SubagentEnablementChip[] {
  const trimmed = header.trim();
  if (!trimmed) return [];

  // Strip any trailing TUI hint separated by em dash, en dash, or double/spaced hyphen.
  const withoutHint = trimmed.split(/\s*(?:\u2014|\u2013|--|\s-\s)\s*/)[0] ?? "";
  const segments = withoutHint.split(/[·|,;]/);
  const chips: SubagentEnablementChip[] = [];

  for (const seg of segments) {
    const clean = seg.trim();
    if (!clean) continue;
    const match = /^([a-zA-Z0-9_-]+)\s+(on|off|enabled|disabled|true|false)$/i.exec(clean);
    if (!match || !match[1] || !match[2]) continue;
    const rawName = match[1].trim();
    const state = match[2].toLowerCase();
    chips.push({
      name: rawName,
      enabled: state === "on" || state === "enabled" || state === "true",
    });
  }

  return chips;
}

/**
 * Filters active models by case-insensitive multi-token query across provider
 * display ID, provider display name, provider ID, and model ID.
 */
export function filterPickerModels(
  models: readonly ActiveModelItem[],
  query: string,
): ActiveModelItem[] {
  const tokens = query
    .trim()
    .toLowerCase()
    .split(/\s+/)
    .filter((t) => t.length > 0);
  if (tokens.length === 0) {
    return [...models];
  }
  return models.filter((m) => {
    const label = formatProviderModelLabel(m.displayId || m.providerId, m.model);
    const haystack = `${label} ${m.displayName} ${m.providerId} ${m.displayId} ${m.model}`.toLowerCase();
    return tokens.every((tok) => haystack.includes(tok));
  });
}

// ---------------------------------------------------------------------------
// Shared UI building blocks
// ---------------------------------------------------------------------------

function modelKeyOf(m: Pick<ActiveModelItem, "providerId" | "model">): string {
  return `${m.providerId}:::${m.model}`;
}

function buildScopeSegment(
  scope: SettingsScope,
  projectAvailable: boolean,
  disabled: boolean,
  onChange: (next: SettingsScope) => void,
  chatLockedTitle = "",
): HTMLElement {
  const makeScopeBtn = (val: SettingsScope, label: string): HTMLButtonElement => {
    const isChatLocked = val === "chat" && chatLockedTitle !== "";
    const b = btn(
      label,
      "sag-prov-scope-btn",
      () => {
        if (isChatLocked || scope === val) return;
        onChange(val);
      },
      {
        "aria-pressed": scope === val ? "true" : "false",
        ...(isChatLocked ? { title: chatLockedTitle } : {}),
      },
    );
    b.disabled = disabled || isChatLocked;
    return b;
  };
  const buttons: HTMLButtonElement[] = [makeScopeBtn("chat", "Chat")];
  if (projectAvailable) {
    buttons.push(makeScopeBtn("project", "Project"));
  }
  buttons.push(makeScopeBtn("global", "Global"));
  return el(
    "div",
    {
      className: "sag-prov-scope-seg",
      attrs: { role: "group", "aria-label": "Target settings scope" },
    },
    buttons,
  );
}

function createSpinnerSpan(): HTMLElement {
  return el("span", {
    className: "spinner-border spinner-border-sm me-1",
    attrs: { role: "status", "aria-hidden": "true" },
  });
}

function setButtonBusy(button: HTMLButtonElement, busy: boolean, busyLabel: string, idleLabel: string): void {
  clearNode(button);
  if (busy) {
    button.disabled = true;
    button.append(createSpinnerSpan(), document.createTextNode(busyLabel));
  } else {
    button.disabled = false;
    button.textContent = idleLabel;
  }
}

function renderScopeProvenanceBadges(
  scope: SettingsScope,
  globalVal: string,
  projectVal: string,
  unsetLabel?: string,
  chatVal = "",
): HTMLElement[] {
  const badges: HTMLElement[] = [];
  const c = chatVal.trim();
  const g = globalVal.trim();
  const p = projectVal.trim();

  if (scope === "chat") {
    if (c !== "") {
      badges.push(el("span", { className: "badge text-bg-info", text: "Set in this chat" }));
      if (p !== "") {
        badges.push(
          el("span", {
            className: "small text-secondary font-monospace",
            text: `project: ${p}`,
          }),
        );
      } else if (g !== "") {
        badges.push(
          el("span", {
            className: "small text-secondary font-monospace",
            text: `global: ${g}`,
          }),
        );
      }
    } else if (p !== "") {
      badges.push(
        el("span", {
          className: "badge text-bg-dark border border-secondary text-secondary",
          text: "Inherited from project",
        }),
      );
    } else if (g !== "") {
      badges.push(
        el("span", {
          className: "badge text-bg-dark border border-secondary text-secondary",
          text: "Inherited from global",
        }),
      );
    } else if (unsetLabel) {
      badges.push(
        el("span", {
          className: "badge text-bg-dark border border-secondary text-secondary",
          text: unsetLabel,
        }),
      );
    }
  } else if (scope === "project") {
    if (p !== "") {
      badges.push(el("span", { className: "badge text-bg-info", text: "Set in this scope" }));
      if (g !== "") {
        badges.push(
          el("span", {
            className: "small text-secondary font-monospace",
            text: `global: ${g}`,
          }),
        );
      }
    } else if (g !== "") {
      badges.push(
        el("span", {
          className: "badge text-bg-dark border border-secondary text-secondary",
          text: "Inherited from global",
        }),
      );
    } else if (unsetLabel) {
      badges.push(
        el("span", {
          className: "badge text-bg-dark border border-secondary text-secondary",
          text: unsetLabel,
        }),
      );
    }
    if (c !== "" && c !== p) {
      badges.push(
        el("span", {
          className: "badge text-bg-warning",
          text: "Shadowed by this chat",
          title: `Chat override: ${c}`,
        }),
      );
    }
  } else {
    if (g !== "") {
      badges.push(el("span", { className: "badge text-bg-info", text: "Set in this scope" }));
    }
    if (c !== "" && c !== g) {
      badges.push(
        el("span", {
          className: "badge text-bg-warning",
          text: "Shadowed by this chat",
          title: `Chat override: ${c}`,
        }),
      );
    } else if (p !== "" && p !== g) {
      badges.push(
        el("span", {
          className: "badge text-bg-warning",
          text: "Shadowed by project",
          title: `Project override: ${p}`,
        }),
      );
    } else if (p !== "") {
      badges.push(
        el("span", {
          className: "badge text-bg-dark border border-secondary text-secondary",
          text: `Project: ${p}`,
        }),
      );
    } else if (g === "" && unsetLabel) {
      badges.push(
        el("span", {
          className: "badge text-bg-dark border border-secondary text-secondary",
          text: unsetLabel,
        }),
      );
    }
  }

  return badges;
}

function validateNumericSetting(
  spec: TuningFieldSpec,
  raw: string,
): { ok: true; value: string } | { ok: false; error: string } {
  const trimmed = raw.trim();
  if (trimmed === "") {
    return { ok: false, error: "Enter a value or use Reset to clear." };
  }
  const parsed = Number(trimmed);
  if (!Number.isFinite(parsed)) {
    return { ok: false, error: `${spec.label} must be a valid number.` };
  }
  if (spec.kind === "number-int" && !Number.isInteger(parsed)) {
    return { ok: false, error: `${spec.label} must be a whole integer.` };
  }
  if (spec.min !== undefined && parsed < spec.min) {
    return { ok: false, error: `${spec.label} must be at least ${spec.min}.` };
  }
  if (spec.max !== undefined && parsed > spec.max) {
    return { ok: false, error: `${spec.label} must be at most ${spec.max}.` };
  }
  return { ok: true, value: trimmed };
}

function groupModelsByProvider(
  models: readonly ActiveModelItem[],
): Array<{ providerId: string; label: string; items: ActiveModelItem[] }> {
  const groups = new Map<string, { providerId: string; label: string; items: ActiveModelItem[] }>();
  for (const m of models) {
    const key = m.providerId;
    const label = m.displayName || m.displayId || m.providerId;
    let grp = groups.get(key);
    if (!grp) {
      grp = { providerId: key, label, items: [] };
      groups.set(key, grp);
    }
    grp.items.push(m);
  }
  return [...groups.values()];
}

// ---------------------------------------------------------------------------
// Models Tab
// ---------------------------------------------------------------------------

/**
 * Renders the Models settings tab with a compact searchable master list of
 * curated models grouped by provider and a two-card per-model tuning form.
 */
export async function renderModelsSettingsTab(
  container: HTMLElement,
  sessionId: string,
  callbacks?: ModelsModesCallbacks,
): Promise<void> {
  const leasedByTitle = (callbacks?.leasedByTitle ?? "").trim();
  const chatLockTooltip = leasedByTitle
    ? `Managed by Team Lead (${leasedByTitle}): click Take Over to edit This Chat`
    : "";
  let scope: SettingsScope = leasedByTitle ? "global" : "chat";
  let selectedKey = "";
  let modelFilter = "";
  let busy = false;
  let reloadSeq = 0;
  let latestData: ModelsListResult | null = null;
  let sortedModels: ActiveModelItem[] = [];
  const dirtyDrafts = new Map<string, string>();

  callbacks?.onRegisterUnsavedGuard?.(() => dirtyDrafts.size > 0);

  clearNode(container);

  const headerSlot = el("div");
  const flashSlot = el("div");
  const contentSlot = el("div");
  container.append(headerSlot, flashSlot, contentSlot);

  // Persistent filter input and master list container so saves never lose
  // search query or scroll position.
  const filterId = "sag-models-search";
  const filterInput = el("input", {
    id: filterId,
    className: "form-control form-control-sm bg-dark text-light border-secondary mb-2",
    attrs: {
      type: "search",
      placeholder: "Search curated models by provider or name...",
      autocomplete: "off",
    },
  });
  const masterListWrap = el("div", {
    className: "sag-prov-list sag-scroll-14rem overflow-auto mb-3",
    attrs: { role: "listbox", "aria-label": "Curated models" },
  });
  const tuningBox = el("div");

  let masterMounted = false;

  const setFlash = (msg: string, isError = false): void => {
    clearNode(flashSlot);
    if (!msg) return;
    flashSlot.appendChild(
      el("div", {
        className: isError ? "alert alert-danger py-2 small mb-3" : "alert alert-info py-2 small mb-3",
        text: msg,
        attrs: { role: isError ? "alert" : "status" },
      }),
    );
    callbacks?.onNotify?.(msg, isError);
  };

  const renderHeader = (projectAvailable: boolean): void => {
    clearNode(headerSlot);
    if (leasedByTitle) {
      headerSlot.appendChild(
        el("div", {
          className: "alert alert-info py-2 small mb-2",
          text: `This chat is currently managed by Team Lead (${leasedByTitle}). Per-chat model settings are locked until released or taken over; Project and Global defaults remain editable.`,
        }),
      );
    }
    const actions: HTMLElement[] = [];
    const scopeSeg = buildScopeSegment(
      scope,
      projectAvailable,
      busy,
      (next) => {
        scope = next;
        renderAllViews();
      },
      chatLockTooltip,
    );
    if (scopeSeg) actions.push(scopeSeg);
    const manageBtn = btn("Manage in Providers", "btn btn-sm btn-outline-light", () => {
      callbacks?.onOpenTab?.("providers");
    });
    manageBtn.disabled = busy;
    actions.push(manageBtn);

    headerSlot.appendChild(
      el("div", { className: "sag-prov-header" }, [
        el("div", undefined, [
          el("h3", { className: "sag-prov-title", text: "Models" }),
          el("p", {
            className: "sag-prov-subtitle",
            text: "Tune per-model sampling, context, and reasoning defaults. Discover or enable models under Providers.",
          }),
        ]),
        el("div", { className: "sag-prov-header-actions" }, actions),
      ]),
    );
  };

  const refreshData = async (flashMsg = "", isErr = false): Promise<void> => {
    const seq = ++reloadSeq;
    const prevContainerScroll = container.scrollTop;
    const prevListScroll = masterListWrap.scrollTop;

    let data: ModelsListResult;
    try {
      data = await rpc.modelsList(sessionId);
    } catch (err) {
      if (seq !== reloadSeq) return;
      renderHeader(false);
      setFlash(formatError(err), true);
      return;
    }
    if (seq !== reloadSeq) return;

    latestData = data;
    sortedModels = sortActiveModels(data.models);
    if (!data.projectAvailable && scope === "project") {
      scope = "chat";
    }

    if (!selectedKey && sortedModels.length > 0) {
      const cur = sortedModels.find(
        (m) => m.providerId === data.currentProviderId && m.model === data.currentModel,
      );
      const first = cur ?? sortedModels[0];
      if (first) selectedKey = modelKeyOf(first);
    }

    if (flashMsg) {
      setFlash(flashMsg, isErr);
    }
    renderAllViews();
    masterListWrap.scrollTop = prevListScroll;
    container.scrollTop = prevContainerScroll;
  };

  const runModelMutation = async (
    task: () => Promise<string | void>,
    successMsg: string,
    notifyModelsChanged = false,
  ): Promise<void> => {
    if (busy) return;
    busy = true;
    renderAllViews();
    try {
      const customMsg = await task();
      const finalMsg = typeof customMsg === "string" && customMsg !== "" ? customMsg : successMsg;
      if (notifyModelsChanged) {
        callbacks?.onModelsChanged?.();
      }
      busy = false;
      await refreshData(finalMsg, false);
    } catch (err) {
      busy = false;
      setFlash(formatError(err), true);
      renderAllViews();
    }
  };

  const selectActiveModel = (target: ActiveModelItem): void => {
    if (busy) return;
    const label = formatProviderModelLabel(target.displayId || target.providerId, target.model);
    void (async () => {
      if (target.switchWarning) {
        const ok = await confirmAction({
          title: `Switch active model to ${label}?`,
          body: target.switchWarning,
          confirmLabel: "Switch Model",
        });
        if (!ok) return;
      }
      await runModelMutation(
        async () => {
          const res = await rpc.modelsSelect({
            sessionId,
            providerId: target.providerId,
            model: target.model,
            scope,
          });
          const parts: string[] = [
            res.deferred
              ? "Model switch queued for next turn."
              : `Active model switched to ${label}.`,
          ];
          if (res.notice) {
            parts.push(res.notice);
          }
          return parts.join(" ");
        },
        `Active model switched to ${label}.`,
        true,
      );
    })();
  };

  const renderFieldRow = (target: ActiveModelItem, spec: TuningFieldSpec): HTMLElement => {
    const globalVal = (target.globalSettings?.[spec.key] ?? "").trim();
    const projectVal = (target.projectSettings?.[spec.key] ?? "").trim();
    const chatVal = (target.chatSettings?.[spec.key] ?? "").trim();
    const curVal = scope === "chat" ? chatVal : scope === "project" ? projectVal : globalVal;
    const draftKey = `${scope}:${modelKeyOf(target)}:${spec.key}`;
    const inputId = `sag-pm-${spec.key}`;
    const inheritHint =
      scope === "chat" && projectVal !== ""
        ? `(inherit project: ${projectVal})`
        : (scope === "chat" || scope === "project") && globalVal !== ""
          ? `(inherit global: ${globalVal})`
          : "(inherit)";

    const inlineErrorEl = el("div", {
      className: "small text-danger mt-1 d-none",
      attrs: { role: "alert" },
    });

    const showInlineError = (msg: string): void => {
      inlineErrorEl.textContent = msg;
      inlineErrorEl.classList.toggle("d-none", msg === "");
    };

    const actionButtons: HTMLElement[] = [];
    let controlNode: HTMLElement;

    const saveValue = (val: string): void => {
      void runModelMutation(
        async () => {
          await rpc.modelsSetting({
            sessionId,
            providerId: target.providerId,
            model: target.model,
            scope,
            key: spec.key,
            value: val,
          });
          dirtyDrafts.delete(draftKey);
        },
        `Saved ${spec.label} (${val}).`,
      );
    };

    const clearValue = (): void => {
      void runModelMutation(
        async () => {
          await rpc.modelsSetting({
            sessionId,
            providerId: target.providerId,
            model: target.model,
            scope,
            key: spec.key,
            clear: true,
          });
          dirtyDrafts.delete(draftKey);
        },
        `Cleared ${spec.label} in ${scope} scope.`,
      );
    };

    if (spec.kind === "reasoning-effort" && target.reasoningKnown && (target.reasoningEfforts?.length ?? 0) > 0) {
      const defLabel = resolveReasoningEffortDefaultLabel(
        scope,
        globalVal,
        target.defaultEffort ?? "",
        projectVal,
      );
      const opts = Array.from(new Set(target.reasoningEfforts ?? []));
      if (curVal && !opts.includes(curVal)) opts.push(curVal);
      const sel = el(
        "select",
        {
          id: inputId,
          className: "form-select form-select-sm bg-black text-light border-secondary",
        },
        [
          el("option", { text: defLabel, attrs: { value: "" } }),
          ...opts.map((opt) => el("option", { text: opt, attrs: { value: opt } })),
        ],
      );
      sel.value = curVal;
      sel.disabled = busy;
      sel.addEventListener("change", () => {
        if (sel.value === "") {
          clearValue();
        } else {
          saveValue(sel.value);
        }
      });
      controlNode = sel;
    } else if (spec.kind === "reasoning-history") {
      const sel = el(
        "select",
        {
          id: inputId,
          className: "form-select form-select-sm bg-black text-light border-secondary",
        },
        [
          el("option", { text: inheritHint, attrs: { value: "" } }),
          ...REASONING_HISTORY_OPTIONS.map((opt) =>
            el("option", { text: opt.label, attrs: { value: opt.value } }),
          ),
        ],
      );
      sel.value = curVal;
      sel.disabled = busy;
      sel.addEventListener("change", () => {
        if (sel.value === "") {
          clearValue();
        } else {
          saveValue(sel.value);
        }
      });
      controlNode = sel;
    } else if (spec.kind === "bool-select") {
      const sel = el(
        "select",
        {
          id: inputId,
          className: "form-select form-select-sm bg-black text-light border-secondary",
        },
        [
          el("option", { text: inheritHint, attrs: { value: "" } }),
          el("option", { text: "Enabled (true)", attrs: { value: "true" } }),
          el("option", { text: "Disabled (false)", attrs: { value: "false" } }),
        ],
      );
      sel.value = curVal;
      sel.disabled = busy;
      sel.addEventListener("change", () => {
        if (sel.value === "") {
          clearValue();
        } else {
          saveValue(sel.value);
        }
      });
      controlNode = sel;
    } else if (spec.kind === "reasoning-effort") {
      const placeholder = resolveReasoningEffortDefaultLabel(
        scope,
        globalVal,
        target.defaultEffort ?? "",
        projectVal,
      );
      const savedDraft = dirtyDrafts.get(draftKey);
      const initialVal = savedDraft !== undefined ? savedDraft : curVal;
      const inp = el("input", {
        id: inputId,
        className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
        attrs: {
          type: "text",
          value: initialVal,
          placeholder,
          autocomplete: "off",
        },
      });
      inp.value = initialVal;
      inp.disabled = busy;

      const saveBtn = btn("Save", "btn btn-sm btn-primary", () => {
        const trimmed = inp.value.trim();
        if (trimmed === "") {
          if (curVal !== "") {
            clearValue();
          } else {
            showInlineError("Enter a reasoning effort value or pick a preset.");
          }
          return;
        }
        showInlineError("");
        saveValue(trimmed);
      });

      const syncDirty = (): void => {
        const dirty = inp.value.trim() !== curVal;
        if (dirty) {
          dirtyDrafts.set(draftKey, inp.value);
        } else {
          dirtyDrafts.delete(draftKey);
        }
        saveBtn.disabled = busy || !dirty;
        if (dirty) showInlineError("");
      };
      syncDirty();
      inp.addEventListener("input", syncDirty);
      inp.addEventListener("keydown", (ev) => {
        if (isIMEComposing(ev)) return;
        if (ev.key === "Enter") {
          ev.preventDefault();
          if (!saveBtn.disabled) saveBtn.click();
        } else if (ev.key === "Escape") {
          if (inp.value === curVal && !dirtyDrafts.has(draftKey)) return;
          ev.preventDefault();
          ev.stopPropagation();
          inp.value = curVal;
          dirtyDrafts.delete(draftKey);
          showInlineError("");
          syncDirty();
        }
      });

      const presetRow = el(
        "div",
        {
          className: "btn-group btn-group-sm mt-1",
          attrs: { role: "group", "aria-label": "Reasoning effort presets" },
        },
        QUICK_PICK_REASONING_EFFORTS.map((preset) => {
          const pBtn = btn(
            preset,
            curVal === preset ? "btn btn-info py-0" : "btn btn-outline-secondary py-0",
            () => {
              inp.value = preset;
              saveValue(preset);
            },
          );
          pBtn.disabled = busy;
          return pBtn;
        }),
      );

      controlNode = el("div", undefined, [inp, presetRow]);
      actionButtons.push(saveBtn);
    } else {
      // Numeric input (number-float or number-int)
      const savedDraft = dirtyDrafts.get(draftKey);
      const initialVal = savedDraft !== undefined ? savedDraft : curVal;
      const attrs: Record<string, string> = {
        type: "number",
        value: initialVal,
        placeholder: inheritHint,
        autocomplete: "off",
      };
      if (spec.min !== undefined) attrs["min"] = String(spec.min);
      if (spec.max !== undefined) attrs["max"] = String(spec.max);
      if (spec.step !== undefined) attrs["step"] = spec.step;

      const inp = el("input", {
        id: inputId,
        className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
        attrs,
      });
      inp.value = initialVal;
      inp.disabled = busy;

      const saveBtn = btn("Save", "btn btn-sm btn-primary", () => {
        const trimmed = inp.value.trim();
        if (trimmed === "" && curVal !== "") {
          showInlineError("");
          clearValue();
          return;
        }
        const checked = validateNumericSetting(spec, trimmed);
        if (!checked.ok) {
          showInlineError(checked.error);
          return;
        }
        showInlineError("");
        saveValue(checked.value);
      });

      const syncDirty = (): void => {
        const dirty = inp.value.trim() !== curVal;
        if (dirty) {
          dirtyDrafts.set(draftKey, inp.value);
        } else {
          dirtyDrafts.delete(draftKey);
        }
        saveBtn.disabled = busy || !dirty;
        if (dirty) showInlineError("");
      };
      syncDirty();
      inp.addEventListener("input", syncDirty);
      inp.addEventListener("keydown", (ev) => {
        if (isIMEComposing(ev)) return;
        if (ev.key === "Enter") {
          ev.preventDefault();
          if (!saveBtn.disabled) saveBtn.click();
        } else if (ev.key === "Escape") {
          if (inp.value === curVal && !dirtyDrafts.has(draftKey)) return;
          ev.preventDefault();
          ev.stopPropagation();
          inp.value = curVal;
          dirtyDrafts.delete(draftKey);
          showInlineError("");
          syncDirty();
        }
      });

      controlNode = inp;
      actionButtons.push(saveBtn);
    }

    if (curVal !== "") {
      const resetBtn = btn("Reset", "btn btn-sm btn-outline-secondary", () => {
        clearValue();
      });
      resetBtn.disabled = busy;
      actionButtons.push(resetBtn);
    }

    const provenanceBadges = renderScopeProvenanceBadges(
      scope,
      globalVal,
      projectVal,
      undefined,
      chatVal,
    );

    return el("div", { className: "px-3 py-2 border-bottom border-secondary-subtle" }, [
      el("div", { className: "row g-2 align-items-start" }, [
        el("div", { className: "col-12 col-md-5" }, [
          el("div", { className: "d-flex flex-wrap align-items-center gap-1" }, [
            el("label", {
              className: "form-label small fw-semibold mb-0",
              text: spec.label,
              attrs: { for: inputId },
            }),
            ...provenanceBadges,
          ]),
          el("div", { className: "small text-secondary mt-1", text: spec.helper }),
        ]),
        el("div", { className: "col-12 col-md-4" }, [controlNode, inlineErrorEl]),
        el("div", { className: "col-12 col-md-3 d-flex justify-content-md-end gap-1" }, actionButtons),
      ]),
    ]);
  };

  const renderTuningCard = (
    title: string,
    target: ActiveModelItem,
    fields: readonly TuningFieldSpec[],
  ): HTMLElement => {
    const header = el("div", {
      className: "px-3 py-2 border-bottom border-secondary-subtle small fw-semibold text-uppercase text-secondary",
      text: title,
    });
    const rows = fields.map((spec) => renderFieldRow(target, spec));
    return el("div", { className: "sag-prov-list mb-3" }, [header, ...rows]);
  };

  const renderTuningDetails = (target: ActiveModelItem | undefined): void => {
    clearNode(tuningBox);
    if (!target || !latestData) {
      tuningBox.appendChild(
        el("p", {
          className: "text-secondary small mb-0",
          text: "No curated models match the current search filter.",
        }),
      );
      return;
    }

    const isCurrent =
      target.providerId === latestData.currentProviderId &&
      target.model === latestData.currentModel;
    const titleChildren: HTMLElement[] = [
      el("span", {
        className: "font-monospace fw-semibold small",
        text: formatProviderModelLabel(target.displayId || target.providerId, target.model),
      }),
    ];
    if (isCurrent) {
      titleChildren.push(el("span", { className: "badge text-bg-success", text: "Active" }));
    }
    const overrideCount = countModelOverrides(target, scope);
    if (overrideCount > 0) {
      titleChildren.push(
        el("span", {
          className: "badge text-bg-info",
          text: `${overrideCount} ${overrideCount === 1 ? "override" : "overrides"} in ${scope}`,
        }),
      );
    }

    const headerActions: HTMLElement[] = [];
    if (!isCurrent) {
      const setActiveBtn = btn("Set Active", "btn btn-sm btn-outline-light", () => {
        selectActiveModel(target);
      });
      setActiveBtn.disabled = busy;
      headerActions.push(setActiveBtn);
    }

    tuningBox.appendChild(
      el("div", { className: "d-flex flex-wrap align-items-center justify-content-between gap-2 mb-2" }, [
        el("div", { className: "d-flex flex-wrap align-items-center gap-2" }, titleChildren),
        el("div", { className: "d-flex align-items-center gap-2" }, headerActions),
      ]),
    );

    if (target.capabilityHint) {
      tuningBox.appendChild(
        el("div", {
          className: "alert alert-secondary py-2 small mb-3",
          text: `Reasoning capability: ${target.capabilityHint}`,
        }),
      );
    }

    tuningBox.append(
      renderTuningCard("Sampling & Context", target, SAMPLING_AND_CONTEXT_FIELDS),
      renderTuningCard("Reasoning & Thinking", target, REASONING_AND_THINKING_FIELDS),
    );
  };

  const renderMasterList = (): void => {
    if (!latestData) return;
    const prevListScroll = masterListWrap.scrollTop;
    clearNode(masterListWrap);

    const filtered = filterPickerModels(sortedModels, modelFilter);
    if (filtered.length === 0) {
      masterListWrap.appendChild(
        el("div", {
          className: "px-3 py-3 text-center small text-secondary",
          text: `No curated models match "${modelFilter.trim()}".`,
        }),
      );
      renderTuningDetails(undefined);
      return;
    }

    let selectedTarget = filtered.find((m) => modelKeyOf(m) === selectedKey);
    if (!selectedTarget) {
      selectedTarget = filtered[0];
      if (selectedTarget) selectedKey = modelKeyOf(selectedTarget);
    }

    const groups = groupModelsByProvider(filtered);
    for (const grp of groups) {
      masterListWrap.appendChild(
        el("div", {
          className: "px-3 py-1 small fw-semibold text-secondary border-bottom border-secondary-subtle bg-dark",
          text: grp.label,
        }),
      );

      for (const m of grp.items) {
        const key = modelKeyOf(m);
        const isSelected = key === selectedKey;
        const isCurrent =
          m.providerId === latestData.currentProviderId && m.model === latestData.currentModel;
        const overrides = countModelOverrides(m, scope);

        const badges: HTMLElement[] = [];
        if (isCurrent) {
          badges.push(el("span", { className: "badge text-bg-success", text: "Active" }));
        }
        if (m.pending) {
          badges.push(
            el("span", {
              className: "badge text-bg-warning",
              text: "Next turn",
              title: "Queued setting change; applies automatically once the active turn finishes",
            }),
          );
        }
        if (overrides > 0) {
          badges.push(
            el("span", {
              className: "badge text-bg-info",
              text: `${overrides} ${overrides === 1 ? "override" : "overrides"}`,
            }),
          );
        }

        const selectBtn = btn(
          m.model,
          "btn btn-link btn-sm p-0 text-start text-decoration-none font-monospace text-light",
          () => {
            if (selectedKey === key) return;
            selectedKey = key;
            renderMasterList();
          },
          { "aria-pressed": isSelected ? "true" : "false" },
        );

        const rowActions: HTMLElement[] = [];
        if (!isCurrent) {
          const activeBtn = btn("Set Active", "btn btn-sm btn-outline-light", (ev) => {
            ev.stopPropagation();
            selectedKey = key;
            selectActiveModel(m);
          });
          activeBtn.disabled = busy;
          rowActions.push(activeBtn);
        }

        const rowClass = isSelected
          ? "sag-prov-row bg-body-tertiary border-start border-2 border-info"
          : "sag-prov-row";
        const row = el(
          "div",
          {
            className: rowClass,
            attrs: {
              role: "option",
              "aria-selected": isSelected ? "true" : "false",
            },
          },
          [
            el("div", { className: "sag-prov-row-info" }, [
              el("div", { className: "d-flex flex-wrap align-items-center gap-2" }, [
                selectBtn,
                ...badges,
              ]),
              el("div", {
                className: "sag-prov-row-meta font-monospace",
                text: m.displayId || m.providerId,
              }),
            ]),
            el("div", { className: "d-flex align-items-center gap-2 flex-shrink-0" }, rowActions),
          ],
        );
        row.addEventListener("click", () => {
          if (selectedKey === key) return;
          selectedKey = key;
          renderMasterList();
        });
        masterListWrap.appendChild(row);
      }
    }

    masterListWrap.scrollTop = prevListScroll;
    renderTuningDetails(selectedTarget);
  };

  const renderAllViews = (): void => {
    if (!latestData) return;
    renderHeader(latestData.projectAvailable);

    if (sortedModels.length === 0) {
      masterMounted = false;
      clearNode(contentSlot);
      contentSlot.appendChild(
        el("div", { className: "sag-prov-empty" }, [
          el("div", { className: "fw-semibold mb-1", text: "No active models configured" }),
          el("p", {
            className: "small text-secondary mb-3",
            text: "Open Providers to discover and enable models for this workspace.",
          }),
          btn("Open Providers", "btn btn-sm btn-primary", () => {
            callbacks?.onOpenTab?.("providers");
          }),
        ]),
      );
      return;
    }

    if (!masterMounted) {
      clearNode(contentSlot);
      contentSlot.append(
        el("label", {
          className: "visually-hidden",
          text: "Search curated models",
          attrs: { for: filterId },
        }),
        filterInput,
        masterListWrap,
        tuningBox,
      );
      masterMounted = true;
    }

    filterInput.value = modelFilter;
    filterInput.disabled = busy;
    renderMasterList();
  };

  filterInput.addEventListener("input", () => {
    modelFilter = filterInput.value;
    renderMasterList();
  });

  await refreshData();
}

// ---------------------------------------------------------------------------
// Stacked Model Picker Modal for Modes & Subagents
// ---------------------------------------------------------------------------

interface RoutePickerSelection {
  clear: boolean;
  providerId: string;
  model: string;
}

interface RoutePickerOption {
  clear: boolean;
  providerId: string;
  displayId: string;
  model: string;
  title: string;
  subtitle: string;
  isCurrent: boolean;
}

function choicesToActiveModelItems(choices: readonly ModeModelChoice[]): ActiveModelItem[] {
  const items: ActiveModelItem[] = [];
  for (const c of choices) {
    if (c.isClear) continue;
    const providerId = (c.providerId ?? "").trim();
    const model = (c.model ?? "").trim();
    if (!providerId || !model) continue;
    const displayId = (c.displayId ?? "").trim() || providerId;
    items.push({
      providerId,
      displayId,
      displayName: displayId,
      model,
    });
  }
  return sortActiveModels(items);
}

function openRouteModelPickerModal(opts: {
  slotLabel: string;
  scope: SettingsScope;
  currentProvider: string;
  currentModel: string;
  globalRoute: string;
  projectRoute?: string;
  models: readonly ActiveModelItem[];
}): Promise<RoutePickerSelection | null> {
  return new Promise((resolve) => {
    let resolved: RoutePickerSelection | null = null;
    let query = "";
    let focusIndex = 0;

    const dlg = el("dialog", {
      className: "sag-dialog-prov shadow-lg",
      attrs: { "aria-label": `Select model for ${opts.slotLabel}` },
    });

    const closeBtn = btn("Close", "btn btn-sm btn-outline-secondary", () => {
      dlg.close();
    });

    const searchInput = el("input", {
      className: "form-control form-control-sm bg-dark text-light border-secondary",
      attrs: {
        type: "search",
        placeholder: "Search models by provider or name...",
        autocomplete: "off",
        "aria-label": "Search models",
      },
    });

    const listBox = el("div", {
      className: "sag-prov-list",
      attrs: { role: "listbox", "aria-label": "Available models" },
    });

    const bodyEl = el("div", { className: "sag-prov-modal-body" }, [
      el("div", { className: "mb-3" }, [searchInput]),
      listBox,
    ]);

    const headEl = el("div", { className: "sag-prov-modal-head" }, [
      el("div", { className: "sag-prov-modal-title-wrap" }, [
        el("h4", { className: "h6 fw-semibold mb-0", text: `Select Model for ${opts.slotLabel}` }),
        el("span", {
          className: "badge text-bg-secondary",
          text:
            opts.scope === "chat"
              ? "Chat scope"
              : opts.scope === "project"
                ? "Project scope"
                : "Global scope",
        }),
      ]),
      closeBtn,
    ]);

    const footerEl = el("div", { className: "sag-prov-modal-footer" }, [
      el("span", {
        className: "small text-secondary",
        text: "Arrow keys to navigate, Enter to select, Esc to cancel.",
      }),
      btn("Cancel", "btn btn-sm btn-outline-secondary", () => {
        dlg.close();
      }),
    ]);

    dlg.append(headEl, bodyEl, footerEl);

    let flatOptions: RoutePickerOption[] = [];
    let optionButtons: HTMLButtonElement[] = [];

    const chooseOption = (opt: RoutePickerOption): void => {
      resolved = {
        clear: opt.clear,
        providerId: opt.providerId,
        model: opt.model,
      };
      dlg.close();
    };

    const syncHighlight = (): void => {
      for (let i = 0; i < optionButtons.length; i += 1) {
        const b = optionButtons[i];
        if (!b) continue;
        const active = i === focusIndex;
        b.classList.toggle("bg-body-tertiary", active);
        b.classList.toggle("border-start", active);
        b.classList.toggle("border-2", active);
        b.classList.toggle("border-info", active);
        b.setAttribute("aria-selected", active ? "true" : "false");
        if (active) {
          b.scrollIntoView({ block: "nearest" });
        }
      }
    };

    const renderOptions = (): void => {
      clearNode(listBox);
      flatOptions = [];
      optionButtons = [];

      const isDefaultCurrent = opts.currentProvider === "" && opts.currentModel === "";
      let defaultSubtitle = "Use the active session model";
      if (opts.scope === "chat") {
        if (opts.projectRoute) {
          defaultSubtitle = `Inherit project override (${opts.projectRoute})`;
        } else if (opts.globalRoute !== "") {
          defaultSubtitle = `Inherit global override (${opts.globalRoute})`;
        }
      } else if (opts.scope === "project" && opts.globalRoute !== "") {
        defaultSubtitle = `Inherit global override (${opts.globalRoute})`;
      }
      const defaultOpt: RoutePickerOption = {
        clear: true,
        providerId: "",
        displayId: "",
        model: "",
        title: "(Use default)",
        subtitle: defaultSubtitle,
        isCurrent: isDefaultCurrent,
      };

      const filtered = filterPickerModels(opts.models, query);
      const qLower = query.trim().toLowerCase();
      const showDefault =
        qLower === "" ||
        "default".includes(qLower) ||
        "inherit".includes(qLower) ||
        "clear".includes(qLower);

      const appendOptionRow = (opt: RoutePickerOption): void => {
        const idx = flatOptions.length;
        flatOptions.push(opt);
        const badges: HTMLElement[] = [];
        if (opt.isCurrent) {
          badges.push(el("span", { className: "badge text-bg-info", text: "Current" }));
        }
        const rowBtn = el(
          "button",
          {
            className: "sag-prov-row w-100 text-start border-0 bg-transparent text-light",
            attrs: {
              type: "button",
              role: "option",
              "aria-selected": "false",
            },
          },
          [
            el("div", { className: "sag-prov-row-info" }, [
              el("div", {
                className: opt.clear
                  ? "sag-prov-row-name"
                  : "sag-prov-row-name font-monospace",
                text: opt.title,
              }),
              el("div", { className: "sag-prov-row-meta", text: opt.subtitle }),
            ]),
            el("div", { className: "d-flex align-items-center gap-2 flex-shrink-0" }, badges),
          ],
        );
        rowBtn.addEventListener("mouseenter", () => {
          focusIndex = idx;
          syncHighlight();
        });
        rowBtn.addEventListener("focus", () => {
          focusIndex = idx;
          syncHighlight();
        });
        rowBtn.addEventListener("click", () => {
          chooseOption(opt);
        });
        optionButtons.push(rowBtn);
        listBox.appendChild(rowBtn);
      };

      if (showDefault) {
        appendOptionRow(defaultOpt);
      }

      const groups = groupModelsByProvider(filtered);
      for (const grp of groups) {
        listBox.appendChild(
          el("div", {
            className: "px-3 py-1 small fw-semibold text-secondary border-bottom border-secondary-subtle bg-dark",
            text: grp.label,
          }),
        );
        for (const m of grp.items) {
          appendOptionRow({
            clear: false,
            providerId: m.providerId,
            displayId: m.displayId || m.providerId,
            model: m.model,
            title: m.model,
            subtitle: m.displayId || m.providerId,
            isCurrent: m.providerId === opts.currentProvider && m.model === opts.currentModel,
          });
        }
      }

      if (flatOptions.length === 0) {
        listBox.appendChild(
          el("div", {
            className: "px-3 py-3 text-center small text-secondary",
            text: `No models match "${query.trim()}".`,
          }),
        );
        focusIndex = 0;
        return;
      }

      const currentIdx = flatOptions.findIndex((o) => o.isCurrent);
      focusIndex = currentIdx >= 0 ? currentIdx : 0;
      syncHighlight();
    };

    searchInput.addEventListener("input", () => {
      query = searchInput.value;
      renderOptions();
    });

    dlg.addEventListener("keydown", (ev) => {
      if (isIMEComposing(ev)) return;
      if (flatOptions.length === 0) return;
      if (ev.key === "ArrowDown") {
        ev.preventDefault();
        focusIndex = (focusIndex + 1) % flatOptions.length;
        syncHighlight();
        if (optionButtons.some((b) => b === ev.target)) {
          optionButtons[focusIndex]?.focus();
        }
      } else if (ev.key === "ArrowUp") {
        ev.preventDefault();
        focusIndex = (focusIndex - 1 + flatOptions.length) % flatOptions.length;
        syncHighlight();
        if (optionButtons.some((b) => b === ev.target)) {
          optionButtons[focusIndex]?.focus();
        }
      } else if (ev.key === "Enter" && ev.target === searchInput) {
        ev.preventDefault();
        const chosen = flatOptions[focusIndex];
        if (chosen) chooseOption(chosen);
      }
    });

    dlg.addEventListener("close", () => {
      dlg.remove();
      resolve(resolved);
    });

    document.body.appendChild(dlg);
    dlg.showModal();
    renderOptions();
    searchInput.focus();
  });
}

// ---------------------------------------------------------------------------
// Modes & Subagents Tab
// ---------------------------------------------------------------------------

/**
 * Renders the Modes & Subagents settings tab with Interaction Modes and
 * Subagent Slots sub-tabs, session-only /readonly posture card, structured
 * subagent status chips, and stacked searchable route pickers.
 */
export async function renderModesAndSubagentsTab(
  container: HTMLElement,
  sessionId: string,
  initialSubTab: "modes" | "subagents",
  onSubTabChange?: (next: "modes" | "subagents") => void,
  callbacks?: ModelsModesCallbacks,
): Promise<void> {
  let subTab: "modes" | "subagents" = initialSubTab;
  const leasedByTitle = (callbacks?.leasedByTitle ?? "").trim();
  const chatLockTooltip = leasedByTitle
    ? `Managed by Team Lead (${leasedByTitle}): click Take Over to edit This Chat`
    : "";
  let scope: SettingsScope = leasedByTitle ? "global" : "chat";
  let busy = false;
  let busySlot = "";
  let reloadSeq = 0;
  let latestData: ModesGetResult | null = null;
  let readOnlyState: { loaded: boolean; readOnly: boolean; error: string } = {
    loaded: false,
    readOnly: false,
    error: "",
  };
  let readOnlyBusy = false;

  clearNode(container);

  const headerSlot = el("div");
  const subTabSlot = el("div");
  const orchestratorSlot = el("div");
  const flashSlot = el("div");
  const readOnlySlot = el("div");
  const subagentStatusSlot = el("div");
  const emptyModelsSlot = el("div");
  const listSlot = el("div");
  const footerSlot = el("div");

  container.append(
    headerSlot,
    subTabSlot,
    orchestratorSlot,
    flashSlot,
    readOnlySlot,
    subagentStatusSlot,
    emptyModelsSlot,
    listSlot,
    footerSlot,
  );

  const setFlash = (msg: string, isError = false): void => {
    clearNode(flashSlot);
    if (!msg) return;
    flashSlot.appendChild(
      el("div", {
        className: isError ? "alert alert-danger py-2 small mb-3" : "alert alert-info py-2 small mb-3",
        text: msg,
        attrs: { role: isError ? "alert" : "status" },
      }),
    );
    callbacks?.onNotify?.(msg, isError);
  };

  const fetchReadOnly = async (): Promise<void> => {
    try {
      const mem: MemoryGetResult = await rpc.memoryGet(sessionId);
      readOnlyState = { loaded: true, readOnly: mem.readOnly, error: "" };
    } catch (err) {
      readOnlyState = { loaded: false, readOnly: false, error: formatError(err) };
    }
  };

  const renderReadOnlyCard = (): void => {
    clearNode(readOnlySlot);
    if (subTab !== "modes") return;

    if (!readOnlyState.loaded) {
      if (readOnlyState.error) {
        readOnlySlot.appendChild(
          el("div", {
            className: "alert alert-warning py-2 small mb-3",
            text: `Could not load session read-only status: ${readOnlyState.error}`,
          }),
        );
      }
      return;
    }

    const isRo = readOnlyState.readOnly;
    const toggleBtn = btn(
      isRo ? "Read-Only: ON" : "Read-Only: OFF",
      isRo ? "btn btn-sm btn-warning" : "btn btn-sm btn-outline-secondary",
      () => {
        if (readOnlyBusy) return;
        readOnlyBusy = true;
        setButtonBusy(toggleBtn, true, "Updating...", isRo ? "Read-Only: ON" : "Read-Only: OFF");
        const nextRo = !isRo;
        void rpc
          .memoryMutate({ sessionId, action: "setReadOnly", readOnly: nextRo })
          .then(async () => {
            await fetchReadOnly();
            readOnlyBusy = false;
            callbacks?.onModelsChanged?.();
            setFlash(
              nextRo
                ? "Read-only posture enabled for this session."
                : "Read-only posture disabled for this session.",
              false,
            );
            renderReadOnlyCard();
          })
          .catch((err) => {
            readOnlyBusy = false;
            setFlash(`Failed to update read-only posture: ${formatError(err)}`, true);
            renderReadOnlyCard();
          });
      },
    );
    toggleBtn.disabled = readOnlyBusy || busy || Boolean(leasedByTitle);
    if (leasedByTitle) {
      toggleBtn.title = chatLockTooltip;
    }

    readOnlySlot.appendChild(
      el("div", { className: "sag-prov-list mb-3" }, [
        el("div", { className: "sag-prov-row" }, [
          el("div", { className: "sag-prov-row-info" }, [
            el("div", { className: "d-flex flex-wrap align-items-center gap-2" }, [
              el("span", {
                className: "sag-prov-row-name",
                text: "Live Session Override (/readonly)",
              }),
              el("span", {
                className: "badge text-bg-secondary",
                text: "Session-only (not saved to settings)",
              }),
            ]),
            el("div", {
              className: "sag-prov-row-meta",
              text: isRo
                ? "Active: file writes and mutating shell commands are blocked for this session."
                : "Off: writes and shell commands follow the active interaction mode.",
            }),
          ]),
          toggleBtn,
        ]),
      ]),
    );
  };

  const renderOrchestratorCard = (): void => {
    clearNode(orchestratorSlot);
    if (!latestData) return;

    const configured = Boolean(latestData.orchestratorConfigured);
    const active = Boolean(latestData.orchestratorEnabled);
    const summary = (latestData.orchestratorSummary ?? "").trim();

    const badgeText = active
      ? "Active"
      : configured
        ? "Paused (Single Model)"
        : "Not Configured";
    const badgeClass = active
      ? "badge text-bg-info"
      : "badge text-bg-secondary";

    const descText = active
      ? summary
        ? `Automatically routes roles: ${summary}`
        : "Mode and subagent overrides are active."
      : configured
        ? `Saved overrides (${summary}) are preserved while running single-model mode.`
        : "Assign any interaction mode or subagent override below to activate multi-model routing.";

    const actions: HTMLElement[] = [];
    if (configured) {
      const nextEnabled = !active;
      const toggleLabel = active ? "Pause (Single Model)" : "Enable Orchestrator";
      const toggleBtn = btn(
        toggleLabel,
        active ? "btn btn-sm btn-outline-secondary" : "btn btn-sm btn-primary",
        () => {
          void runModesMutation("__orchestrator__", async () => {
            const res = await rpc.modelsSelect({
              sessionId,
              orchestrator: nextEnabled,
              scope,
            });
            if (res.deferred) {
              return nextEnabled
                ? "Orchestrator auto-routing queued for next turn."
                : "Single-model mode queued for next turn.";
            }
            return nextEnabled
              ? "Orchestrator auto-routing enabled."
              : "Orchestrator paused (single-model mode; saved overrides preserved).";
          });
        },
      );
      if (busy && busySlot === "__orchestrator__") {
        setButtonBusy(toggleBtn, true, "Updating...", toggleLabel);
      } else {
        toggleBtn.disabled = busy;
      }
      actions.push(toggleBtn);
      const hasOrchPinInScope =
        (scope === "chat" && latestData.chatOrchestrator !== undefined) ||
        (scope === "project" && latestData.projectOrchestrator !== undefined);
      if (hasOrchPinInScope) {
        const clearOrchBtn = btn("Reset", "btn btn-sm btn-outline-secondary", () => {
          void runModesMutation("__orchestrator_clear__", async () => {
            const res = await rpc.modesSet({
              sessionId,
              target: "orchestrator",
              scope,
              clear: true,
            });
            if (res.deferred) {
              return `Queued clearing Orchestrator override (${scope}) for next turn.`;
            }
            return `Cleared Orchestrator override in ${scope} scope.`;
          });
        });
        clearOrchBtn.disabled = busy;
        actions.push(clearOrchBtn);
      }
    }

    orchestratorSlot.appendChild(
      el("div", { className: "sag-prov-list mb-3" }, [
        el("div", { className: "sag-prov-row" }, [
          el("div", { className: "sag-prov-row-info" }, [
            el("div", { className: "d-flex flex-wrap align-items-center gap-2" }, [
              el("span", {
                className: "sag-prov-row-name",
                text: "Orchestrator Auto-Routing",
              }),
              el("span", { className: badgeClass, text: badgeText }),
              ...(latestData.orchestratorPending
                ? [
                    el("span", {
                      className: "badge text-bg-warning",
                      text: "Next turn",
                      title: "Queued Orchestrator change; applies automatically on the next turn",
                    }),
                  ]
                : []),
            ]),
            el("div", { className: "sag-prov-row-meta", text: descText }),
          ]),
          ...(actions.length > 0
            ? [el("div", { className: "d-flex align-items-center gap-2 flex-shrink-0" }, actions)]
            : []),
        ]),
      ]),
    );
  };

  const renderSubagentSwitches = (): void => {
    clearNode(subagentStatusSlot);
    if (subTab !== "subagents" || !latestData) return;

    const fallbackChips = parseSubagentEnablementSummary(latestData.subagentsHeader ?? "");
    const chipMap = new Map(fallbackChips.map((c) => [c.name, c.enabled]));

    const toggles: Array<{
      id: string;
      slot: "research" | "coding" | "reviewer";
      key: string;
      label: string;
      description: string;
      enabled: boolean;
      projectOwned: boolean;
      chatOwned: boolean;
      pending: boolean;
    }> = [
      {
        id: "sag-sub-research",
        slot: "research",
        key: "sagittarius.subagents.research.enabled",
        label: "Research subagents (task)",
        description: "Read-only parallel investigation children",
        enabled:
          scope === "chat"
            ? (latestData.researchEnabled ?? chipMap.get("research") ?? false)
            : scope === "project"
              ? (latestData.researchProjectEnabled ?? latestData.researchEnabled ?? chipMap.get("research") ?? false)
              : (latestData.researchGlobalEnabled ?? latestData.researchEnabled ?? chipMap.get("research") ?? false),
        projectOwned: Boolean(latestData.researchProjectOwned),
        chatOwned: Boolean(latestData.researchChatOwned),
        pending: Boolean(latestData.researchPending),
      },
      {
        id: "sag-sub-coding",
        slot: "coding",
        key: "sagittarius.subagents.coding.enabled",
        label: "Coding subagents (code_task)",
        description: "Parallel write-capable children with disjoint file leases",
        enabled:
          scope === "chat"
            ? (latestData.codingEnabled ?? chipMap.get("coding") ?? false)
            : scope === "project"
              ? (latestData.codingProjectEnabled ?? latestData.codingEnabled ?? chipMap.get("coding") ?? false)
              : (latestData.codingGlobalEnabled ?? latestData.codingEnabled ?? chipMap.get("coding") ?? false),
        projectOwned: Boolean(latestData.codingProjectOwned),
        chatOwned: Boolean(latestData.codingChatOwned),
        pending: Boolean(latestData.codingPending),
      },
      {
        id: "sag-sub-reviewer",
        slot: "reviewer",
        key: "sagittarius.subagents.reviewer.enabled",
        label: "Batch reviewer",
        description: "Cross-file contract review after a coding batch writes files",
        enabled:
          scope === "chat"
            ? (latestData.reviewerEnabled ?? chipMap.get("reviewer") ?? false)
            : scope === "project"
              ? (latestData.reviewerProjectEnabled ?? latestData.reviewerEnabled ?? chipMap.get("reviewer") ?? false)
              : (latestData.reviewerGlobalEnabled ?? latestData.reviewerEnabled ?? chipMap.get("reviewer") ?? false),
        projectOwned: Boolean(latestData.reviewerProjectOwned),
        chatOwned: Boolean(latestData.reviewerChatOwned),
        pending: Boolean(latestData.reviewerPending),
      },
    ];

    const switchRows = toggles.map((item) => {
      const input = el("input", {
        className: "form-check-input",
        attrs: {
          type: "checkbox",
          role: "switch",
          id: item.id,
        },
      });
      input.checked = item.enabled;
      input.disabled = busy;
      input.addEventListener("change", () => {
        const next = input.checked;
        const writeScope: SettingsScope =
          scope === "chat"
            ? "chat"
            : resolveSubagentSwitchWriteScope(
                scope,
                item.projectOwned,
                Boolean(latestData?.projectAvailable),
              ).writeScope;
        const redirected = scope === "global" && writeScope === "project";
        void runModesMutation(item.key, async () => {
          const res = await rpc.modesSet({
            sessionId,
            target: "subagents_enabled",
            slot: item.slot,
            enabled: next,
            scope: writeScope,
          });
          const verb = next ? "enabled" : "disabled";
          if (res.deferred) {
            return `Queued ${item.label} ${verb} (${writeScope}) for next turn.`;
          }
          if (redirected) {
            return `${item.label} ${verb} (project settings own this toggle; updated project).`;
          }
          return `${item.label} ${verb} (${writeScope}).`;
        });
      });

      const labelEl = el("label", {
        className: "form-check-label small fw-semibold text-light",
        text: item.label,
        attrs: { for: item.id },
      });

      const rowBadges: HTMLElement[] = [];
      if (item.pending) {
        rowBadges.push(el("span", { className: "badge text-bg-warning", text: "Next turn" }));
      }
      if (item.chatOwned && scope !== "chat") {
        rowBadges.push(el("span", { className: "badge text-bg-warning", text: "Chat override" }));
      } else if (item.chatOwned && scope === "chat") {
        rowBadges.push(el("span", { className: "badge text-bg-info", text: "Set in this chat" }));
      } else if (item.projectOwned && scope === "global") {
        rowBadges.push(el("span", { className: "badge text-bg-secondary", text: "Project override" }));
      }

      const labelRow =
        rowBadges.length > 0
          ? el("div", { className: "d-flex flex-wrap align-items-center gap-2" }, [
              labelEl,
              ...rowBadges,
            ])
          : labelEl;

      const controlItems: HTMLElement[] = [];
      const canResetInScope =
        (scope === "chat" && item.chatOwned) || (scope === "project" && item.projectOwned);
      if (canResetInScope) {
        const resetSwitchBtn = btn("Reset", "btn btn-sm btn-outline-secondary py-0 px-2", () => {
          void runModesMutation(`${item.key}:clear`, async () => {
            const res = await rpc.modesSet({
              sessionId,
              target: "subagents_enabled",
              slot: item.slot,
              scope,
              clear: true,
            });
            if (res.deferred) {
              return `Queued clearing ${item.label} override (${scope}) for next turn.`;
            }
            return `Cleared ${item.label} override in ${scope} scope.`;
          });
        });
        resetSwitchBtn.disabled = busy;
        controlItems.push(resetSwitchBtn);
      }
      controlItems.push(el("div", { className: "form-check form-switch m-0 flex-shrink-0" }, [input]));

      return el("div", { className: "d-flex align-items-center justify-content-between gap-3 py-1" }, [
        el("div", undefined, [
          labelRow,
          el("div", { className: "small text-secondary", text: item.description }),
        ]),
        el("div", { className: "d-flex align-items-center gap-2 flex-shrink-0" }, controlItems),
      ]);
    });

    const limitsBtn = btn("Advanced limits...", "btn btn-sm btn-outline-secondary", () => {
      callbacks?.onOpenTab?.("general");
    });
    limitsBtn.disabled = busy;

    subagentStatusSlot.appendChild(
      el("div", { className: "sag-prov-list mb-3" }, [
        el("div", { className: "sag-prov-row align-items-start" }, [
          el("div", { className: "sag-prov-row-info" }, [
            el("div", { className: "d-flex flex-wrap align-items-center justify-content-between gap-2 mb-2" }, [
              el("div", { className: "sag-prov-row-name", text: "Subagent Enablement" }),
              limitsBtn,
            ]),
            ...switchRows,
          ]),
        ]),
      ]),
    );
  };

  const runModesMutation = async (
    slotKey: string,
    task: () => Promise<string>,
  ): Promise<void> => {
    if (busy) return;
    busy = true;
    busySlot = slotKey;
    renderAllViews();
    try {
      const msg = await task();
      callbacks?.onModelsChanged?.();
      busy = false;
      busySlot = "";
      await refreshData(msg, false);
    } catch (err) {
      busy = false;
      busySlot = "";
      setFlash(formatError(err), true);
      renderAllViews();
    }
  };

  const renderSlotRow = (
    row: ModeRouteItem,
    pickerModels: readonly ActiveModelItem[],
  ): HTMLElement => {
    const meta = describeSlotMetadata(subTab, row.slot);
    const globalRoute =
      row.globalProvider && row.globalModel
        ? formatProviderModelLabel(row.globalProvider, row.globalModel)
        : "";
    const projectRoute =
      row.projectProvider && row.projectModel
        ? formatProviderModelLabel(row.projectProvider, row.projectModel)
        : "";
    const chatRoute =
      row.chatProvider && row.chatModel
        ? formatProviderModelLabel(row.chatProvider, row.chatModel)
        : "";
    const effectiveRoute =
      row.provider && row.model
        ? formatProviderModelLabel(row.provider, row.model)
        : "";

    const scopeProv =
      scope === "chat"
        ? (row.chatProvider ?? "")
        : scope === "project"
          ? (row.projectProvider ?? "")
          : (row.globalProvider ?? "");
    const scopeMod =
      scope === "chat"
        ? (row.chatModel ?? "")
        : scope === "project"
          ? (row.projectModel ?? "")
          : (row.globalModel ?? "");
    const hasScopeOverride = scopeProv !== "" && scopeMod !== "";

    const provenanceBadges = renderScopeProvenanceBadges(
      scope,
      globalRoute,
      projectRoute,
      "Uses active model",
      chatRoute,
    );

    const changeBtn = btn("Change", "btn btn-sm btn-outline-light", () => {
      void openRouteModelPickerModal({
        slotLabel: meta.label,
        scope,
        currentProvider: scopeProv,
        currentModel: scopeMod,
        globalRoute,
        projectRoute,
        models: pickerModels,
      }).then((selection) => {
        if (!selection) return;
        if (selection.clear) {
          void runModesMutation(row.slot, async () => {
            const res = await rpc.modesSet({
              sessionId,
              target: subTab,
              slot: row.slot,
              scope,
              clear: true,
            });
            if (res.deferred) {
              return `Queued clearing ${meta.label} override (${scope}) for next turn.`;
            }
            return `Cleared ${meta.label} override in ${scope} scope.`;
          });
          return;
        }
        void runModesMutation(row.slot, async () => {
          const res = await rpc.modesSet({
            sessionId,
            target: subTab,
            slot: row.slot,
            providerId: selection.providerId,
            model: selection.model,
            scope,
          });
          const label = formatProviderModelLabel(selection.providerId, selection.model);
          if (res.deferred) {
            return `Queued ${meta.label} (${scope}) → ${label} for next turn.`;
          }
          const pausedNote =
            latestData?.orchestratorConfigured && !latestData?.orchestratorEnabled
              ? " (Orchestrator is paused; click Enable Orchestrator above to activate.)"
              : "";
          return `Updated ${meta.label} (${scope}) to ${label}.${pausedNote}`;
        });
      });
    });

    if (busy && busySlot === row.slot) {
      setButtonBusy(changeBtn, true, "Saving...", "Change");
    } else {
      changeBtn.disabled = busy;
    }

    const actions: HTMLElement[] = [changeBtn];
    if (hasScopeOverride) {
      const clearBtn = btn("Clear", "btn btn-sm btn-outline-secondary", () => {
        void runModesMutation(row.slot, async () => {
          const res = await rpc.modesSet({
            sessionId,
            target: subTab,
            slot: row.slot,
            scope,
            clear: true,
          });
          if (res.deferred) {
            return `Queued clearing ${meta.label} override (${scope}) for next turn.`;
          }
          return `Cleared ${meta.label} override in ${scope} scope.`;
        });
      });
      clearBtn.disabled = busy;
      actions.push(clearBtn);
    }

    return el("div", { className: "sag-prov-row" }, [
      el("div", { className: "sag-prov-row-info" }, [
        el("div", { className: "d-flex flex-wrap align-items-center gap-2" }, [
          el("span", { className: "sag-prov-row-name", text: meta.label }),
          el("span", {
            className: "small text-secondary font-monospace",
            text: row.slot,
          }),
          ...(row.pending
            ? [
                el("span", {
                  className: "badge text-bg-warning",
                  text: "Next turn",
                  title: "Queued route change; applies automatically on the next turn",
                }),
              ]
            : []),
        ]),
        el("div", { className: "small text-secondary", text: meta.description }),
        el("div", { className: "d-flex flex-wrap align-items-center gap-2 mt-1" }, [
          el("span", {
            className: "small font-monospace text-light",
            text: effectiveRoute || "Active session model",
          }),
          ...provenanceBadges,
        ]),
      ]),
      el("div", { className: "d-flex align-items-center gap-2 flex-shrink-0" }, actions),
    ]);
  };

  const renderAllViews = (): void => {
    if (!latestData) return;

    // Header
    clearNode(headerSlot);
    if (leasedByTitle) {
      headerSlot.appendChild(
        el("div", {
          className: "alert alert-info py-2 small mb-2",
          text: `This chat is currently managed by Team Lead (${leasedByTitle}). Per-chat routing and session posture are locked until released or taken over; Project and Global defaults remain editable.`,
        }),
      );
    }
    const headerActions: HTMLElement[] = [];
    const scopeSeg = buildScopeSegment(
      scope,
      latestData.projectAvailable,
      busy,
      (next) => {
        scope = next;
        renderAllViews();
      },
      chatLockTooltip,
    );
    if (scopeSeg) headerActions.push(scopeSeg);

    headerSlot.appendChild(
      el("div", { className: "sag-prov-header" }, [
        el("div", undefined, [
          el("h3", { className: "sag-prov-title", text: "Modes & Subagents" }),
          el("p", {
            className: "sag-prov-subtitle",
            text: "Assign default models for interaction modes and background subagents.",
          }),
        ]),
        el("div", { className: "sag-prov-header-actions" }, headerActions),
      ]),
    );

    // Sub-tab pills
    clearNode(subTabSlot);
    const makeSubTabBtn = (val: "modes" | "subagents", label: string): HTMLButtonElement => {
      const b = btn(
        label,
        subTab === val ? "btn btn-info" : "btn btn-outline-secondary",
        () => {
          if (subTab === val) return;
          subTab = val;
          onSubTabChange?.(subTab);
          renderAllViews();
        },
        { "aria-pressed": subTab === val ? "true" : "false" },
      );
      b.disabled = busy;
      return b;
    };
    subTabSlot.appendChild(
      el("div", { className: "btn-group btn-group-sm mb-3", attrs: { role: "group", "aria-label": "Routing category" } }, [
        makeSubTabBtn("modes", "Interaction Modes"),
        makeSubTabBtn("subagents", "Subagent Slots"),
      ]),
    );

    renderOrchestratorCard();
    renderReadOnlyCard();
    renderSubagentSwitches();

    // Empty models banner
    const pickerModels = choicesToActiveModelItems(latestData.activeModels);
    clearNode(emptyModelsSlot);
    if (pickerModels.length === 0) {
      const openProvBtn = btn("Open Providers", "btn btn-sm btn-primary", () => {
        callbacks?.onOpenTab?.("providers");
      });
      openProvBtn.disabled = busy;
      emptyModelsSlot.appendChild(
        el(
          "div",
          { className: "alert alert-warning py-2 small d-flex flex-wrap align-items-center justify-content-between gap-2 mb-3" },
          [
            el("span", {
              text: "No active models are enabled yet. Open Providers to enable models before assigning routes.",
            }),
            openProvBtn,
          ],
        ),
      );
    }

    // Slot rows
    clearNode(listSlot);
    const rows = subTab === "modes" ? latestData.modes : latestData.subagents;
    if (rows.length === 0) {
      listSlot.appendChild(
        el("div", { className: "sag-prov-empty" }, [
          el("div", { className: "small text-secondary", text: "No routing slots available." }),
        ]),
      );
    } else {
      const listEl = el(
        "div",
        { className: "sag-prov-list" },
        rows.map((row) => renderSlotRow(row, pickerModels)),
      );
      listSlot.appendChild(listEl);
    }

    // Footer Reset All button
    clearNode(footerSlot);
    const overridesInScope = rows.filter((r) =>
      scope === "chat"
        ? Boolean(r.chatProvider && r.chatModel)
        : scope === "project"
          ? Boolean(r.projectProvider && r.projectModel)
          : Boolean(r.globalProvider && r.globalModel),
    ).length;

    const resetLabel =
      subTab === "modes"
        ? "Reset All Mode Overrides in Scope"
        : "Reset All Subagent Overrides in Scope";
    const resetBtn = btn(resetLabel, "btn btn-sm btn-outline-warning", () => {
      const targetName = subTab === "modes" ? "interaction mode" : "subagent";
      void confirmAction({
        title: subTab === "modes" ? "Reset Mode Overrides" : "Reset Subagent Overrides",
        body: `Clear all ${targetName} model overrides in ${scope} scope?`,
        confirmLabel: "Reset All",
        danger: true,
      }).then((ok) => {
        if (!ok) return;
        void runModesMutation("__resetAll__", async () => {
          const res = await rpc.modesSet({
            sessionId,
            target: subTab,
            scope,
            resetAll: true,
          });
          if (res.deferred) {
            return `Queued resetting all ${targetName} overrides (${scope}) for next turn.`;
          }
          return res.info || `Reset all ${targetName} overrides in ${scope} scope.`;
        });
      });
    });

    if (busy && busySlot === "__resetAll__") {
      setButtonBusy(resetBtn, true, "Resetting...", resetLabel);
    } else {
      resetBtn.disabled = busy || overridesInScope === 0;
      if (overridesInScope === 0) {
        resetBtn.title = `No overrides set in ${scope} scope`;
      }
    }

    footerSlot.appendChild(el("div", { className: "mt-3" }, [resetBtn]));
  };

  const refreshData = async (flashMsg = "", isErr = false): Promise<void> => {
    const seq = ++reloadSeq;
    const prevScroll = container.scrollTop;

    let data: ModesGetResult;
    try {
      const [modesRes] = await Promise.all([rpc.modesGet(sessionId), fetchReadOnly()]);
      data = modesRes;
    } catch (err) {
      if (seq !== reloadSeq) return;
      setFlash(formatError(err), true);
      return;
    }
    if (seq !== reloadSeq) return;

    latestData = data;
    if (!data.projectAvailable && scope === "project") {
      scope = "chat";
    }
    if (flashMsg) {
      setFlash(flashMsg, isErr);
    }
    renderAllViews();
    container.scrollTop = prevScroll;
  };

  await refreshData();
}
