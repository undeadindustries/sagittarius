// Dedicated stacked modals for configuring an existing provider and adding a
// new provider, matching the TUI's clean master-detail workflow.

import { confirmAction } from "./confirm.ts";
import { btn, clearNode, el, formatError } from "./dom.ts";
import {
  addCustomModelId,
  computeCuratorView,
  isProviderConfigured,
  isProviderReadyForDiscovery,
  mergeCatalogAndActive,
  normalizeProviderBaseUrl,
  selectModels,
  toggleChecked,
  unselectModels,
  validateCuratorSave,
  type CuratorFilterTab,
  type CuratorScope,
} from "./model_curator_model.ts";
import {
  activeVendorFromQuery,
  applyVendorChipToQuery,
  describeProviderSetting,
  GLOBAL_ONLY_PROVIDER_KEYS,
  OPENROUTER_GOOGLE_ROUTE_NOTE,
  resolveEnterpriseAuthStatus,
  resolveScopedActiveModels,
  seedCuratedModels,
  selectTopVendorPrefixes,
  settingPlaceholderHint,
} from "./dialogs_providers.ts";
import { rpc } from "./rpc.ts";
import type {
  ProviderItem,
  ProviderPresetItem,
  ProvidersListResult,
  SystemPromptPresetItem,
} from "./types.ts";
import { openEnterpriseHowToModal, openVertexHowToModal } from "./vertex_howto.ts";
import type { WorkspaceController } from "./workspace.ts";

type ConfigTab = "models" | "connection" | "advanced";

const CONNECTION_TAB_KEYS: ReadonlySet<string> = new Set([
  "project",
  "location",
  "engine",
  "dataStores",
  "credentialsFile",
  "baseUrl",
  "wireFormat",
  "workspaceId",
]);

/**
 * Derives the system prompt preset ID explicitly stored in a single settings
 * scope (`globalSettings` or `projectSettings`) from its `personality` and
 * `promptMode` keys, returning `""` when that scope inherits defaults.
 */
export function resolveScopedSystemPromptPreset(
  scopedVals: Readonly<Record<string, string>>,
  promptPresets: readonly SystemPromptPresetItem[],
  fallbackPersonality = "",
): string {
  const rawPersonality = (scopedVals["personality"] ?? "").trim().toLowerCase();
  const rawMode = (scopedVals["promptMode"] ?? "").trim().toLowerCase();
  if (!rawPersonality && !rawMode) {
    return "";
  }
  const variant = rawMode === "lite" ? "lite" : "full";
  const personality = rawPersonality || fallbackPersonality.trim().toLowerCase() || "programmer";
  const exact = promptPresets.find(
    (pr) => pr.personality.toLowerCase() === personality && pr.variant.toLowerCase() === variant,
  );
  if (exact) return exact.id;
  if (rawPersonality) {
    const byId = promptPresets.find((pr) => pr.id.toLowerCase() === rawPersonality);
    if (byId) return byId.id;
  }
  return "";
}

function buildInlineScopeToggle(
  scope: CuratorScope,
  projectAvailable: boolean,
  onChange: (next: CuratorScope) => void,
): HTMLElement | null {
  if (!projectAvailable) return null;
  const makeScopeBtn = (val: CuratorScope, label: string): HTMLButtonElement =>
    btn(
      label,
      "sag-prov-scope-btn",
      () => {
        if (scope !== val) onChange(val);
      },
      { "aria-pressed": scope === val ? "true" : "false" },
    );
  return el(
    "div",
    { className: "sag-prov-scope-seg", attrs: { role: "group", "aria-label": "Settings scope" } },
    [makeScopeBtn("global", "Global"), makeScopeBtn("project", "Project")],
  );
}

function createStackedProviderDialog(ariaLabel: string): HTMLDialogElement {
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

export interface OpenProviderConfigOptions {
  sessionId: string;
  providerId: string;
  initialScope: CuratorScope;
  projectAvailable: boolean;
  promptPresets: SystemPromptPresetItem[];
  workspace: WorkspaceController;
  initialTab?: ConfigTab;
  onChanged: () => Promise<void>;
}

/**
 * Opens a focused stacked modal for configuring one provider across three
 * clean tabs: Models, Connection, and Advanced.
 */
export async function openProviderConfigModal(opts: OpenProviderConfigOptions): Promise<void> {
  const { sessionId, providerId, promptPresets, workspace, onChanged } = opts;
  let scope: CuratorScope = opts.projectAvailable ? opts.initialScope : "global";
  let projectAvailable = opts.projectAvailable;

  let currentProvider: ProviderItem | null = null;
  const fetchProvider = async (): Promise<ProviderItem | null> => {
    const data = await rpc.providersList(sessionId);
    projectAvailable = data.projectAvailable;
    if (!projectAvailable) scope = "global";
    return data.providers.find((item) => item.id === providerId) ?? null;
  };

  try {
    currentProvider = await fetchProvider();
  } catch (err) {
    workspace.showToast(`Could not load provider: ${formatError(err)}`, true);
    return;
  }
  if (!currentProvider) {
    workspace.showToast(`Provider "${providerId}" not found.`, true);
    return;
  }

  let activeTab: ConfigTab =
    opts.initialTab ?? (isProviderReadyForDiscovery(currentProvider) ? "models" : "connection");

  const dlg = createStackedProviderDialog(`Configure ${currentProvider.displayName}`);
  let modelsDirty = false;
  let closingConfirmed = false;

  const confirmDiscardModels = async (body: string): Promise<boolean> => {
    if (!modelsDirty) return true;
    const discard = await confirmAction({
      title: "Unsaved model selection",
      body,
      confirmLabel: "Discard",
      danger: true,
    });
    if (discard) {
      modelsDirty = false;
    }
    return discard;
  };

  const requestClose = async (): Promise<void> => {
    if (modelsDirty && !closingConfirmed) {
      const discard = await confirmDiscardModels(
        "You have unsaved model changes. Discard them and close?",
      );
      if (!discard) return;
    }
    closingConfirmed = true;
    dlg.close();
  };

  dlg.addEventListener("cancel", (ev) => {
    if (modelsDirty && !closingConfirmed) {
      ev.preventDefault();
      void requestClose();
    }
  });

  const headEl = el("div", { className: "sag-prov-modal-head" });
  const tabsEl = el("div", {
    className: "sag-prov-modal-tabs",
    attrs: { role: "tablist", "aria-label": "Provider configuration sections" },
  });
  const bodyEl = el("div", { className: "sag-prov-modal-body" });
  const footerEl = el("div", { className: "sag-prov-modal-footer" });
  dlg.append(headEl, tabsEl, bodyEl, footerEl);

  let statusBanner = "";
  let statusIsErr = false;

  const renderModal = (): void => {
    const p = currentProvider;
    if (!p) return;

    const ready = isProviderReadyForDiscovery(p);

    // Header
    clearNode(headEl);
    const badge = el("span", {
      className: ready ? "badge text-bg-success" : "badge text-bg-warning text-dark",
      text: ready ? "Ready" : "Needs setup",
    });
    const titleWrap = el("div", { className: "sag-prov-modal-title-wrap" }, [
      el("h3", { className: "h6 mb-0 fw-semibold", text: p.displayName }),
      badge,
    ]);
    const rightControls: HTMLElement[] = [];
    const scopeCtrl = buildInlineScopeToggle(scope, projectAvailable, (next) => {
      void (async () => {
        if (modelsDirty) {
          const discard = await confirmDiscardModels(
            "You have unsaved model changes. Discard them and switch scope?",
          );
          if (!discard) return;
        }
        scope = next;
        modelsDirty = false;
        statusBanner = "";
        renderModal();
      })();
    });
    if (scopeCtrl) rightControls.push(scopeCtrl);
    rightControls.push(
      btn(
        "Close (Esc)",
        "btn btn-sm btn-outline-secondary py-0",
        () => {
          void requestClose();
        },
        { "aria-label": "Close provider configuration" },
      ),
    );
    headEl.append(titleWrap, el("div", { className: "d-flex align-items-center gap-2" }, rightControls));

    // Tabs
    clearNode(tabsEl);
    const tabSpecs: { id: ConfigTab; label: string }[] = [
      { id: "models", label: "Models" },
      { id: "connection", label: "Connection" },
      { id: "advanced", label: "Advanced" },
    ];
    for (const spec of tabSpecs) {
      tabsEl.appendChild(
        btn(
          spec.label,
          "sag-prov-tab-btn",
          () => {
            if (activeTab === spec.id) return;
            void (async () => {
              if (activeTab === "models" && modelsDirty) {
                const discard = await confirmDiscardModels(
                  `You have unsaved model changes. Discard them and switch to ${spec.label}?`,
                );
                if (!discard) return;
              }
              activeTab = spec.id;
              statusBanner = "";
              renderModal();
            })();
          },
          { role: "tab", "aria-selected": activeTab === spec.id ? "true" : "false" },
        ),
      );
    }

    clearNode(bodyEl);
    clearNode(footerEl);

    if (statusBanner) {
      bodyEl.appendChild(
        el("div", {
          className: statusIsErr
            ? "alert alert-danger py-2 px-3 small mb-3"
            : "alert alert-success py-2 px-3 small mb-3",
          text: statusBanner,
        }),
      );
    }

    if (activeTab === "models") {
      renderModelsTab(p);
    } else if (activeTab === "connection") {
      renderConnectionTab(p);
    } else {
      renderAdvancedTab(p);
    }
  };

  const refreshProviderAndParent = async (
    flash = "",
    isErr = false,
    switchToTab?: ConfigTab,
  ): Promise<void> => {
    await workspace.notifyProvidersChanged();
    const updated = await fetchProvider();
    if (updated) {
      currentProvider = updated;
    }
    await onChanged();
    if (switchToTab) {
      activeTab = switchToTab;
    }
    statusBanner = flash;
    statusIsErr = isErr;
    modelsDirty = false;
    renderModal();
  };

  const renderModelsTab = (p: ProviderItem): void => {
    if (!isProviderReadyForDiscovery(p)) {
      modelsDirty = false;
      bodyEl.appendChild(
        el("div", { className: "sag-prov-gate" }, [
          el("div", { className: "fw-semibold mb-1", text: "Connection setup required" }),
          el("p", {
            className: "small text-secondary mb-3",
            text: `Finish configuring ${p.displayName} on the Connection tab before loading available models.`,
          }),
          btn("Go to Connection", "btn btn-sm btn-primary", () => {
            activeTab = "connection";
            statusBanner = "";
            renderModal();
          }),
        ]),
      );
      footerEl.append(
        el("span", { className: "small text-secondary", text: "Models load once connection is ready." }),
        btn("Close", "btn btn-sm btn-outline-secondary", () => void requestClose()),
      );
      return;
    }

    const initialScoped = resolveScopedActiveModels(p, scope);
    const scopedBaselineList: readonly string[] = initialScoped.activeList;
    const hasProjectOverride = initialScoped.hasProjectOverride;
    let effectiveCurrentModel = (p.currentModel ?? "").trim();

    let catalog = mergeCatalogAndActive([], scopedBaselineList, effectiveCurrentModel);
    let checked = seedCuratedModels(catalog, scopedBaselineList, effectiveCurrentModel);
    modelsDirty = false;
    let userModified = false;
    let query = "";
    let tab: CuratorFilterTab = "all";
    let discovering = false;
    let discoverSeq = 0;

    const discoveringStatusEl = el(
      "span",
      { className: "d-inline-flex align-items-center gap-1 small text-secondary" },
      [
        el("span", {
          className: "spinner-border spinner-border-sm text-info",
          attrs: { role: "status", "aria-hidden": "true" },
        }),
        el("span", { text: "Loading models..." }),
      ],
    );
    discoveringStatusEl.hidden = true;

    const refreshBtn = btn("Refresh Models", "btn btn-sm btn-outline-info", () => {
      runDiscover(true);
    });

    const topRow = el("div", { className: "d-flex flex-wrap align-items-center justify-content-between gap-2 mb-2" }, [
      el("div", { className: "small text-secondary", text: "Checked models appear in the main-screen model selector." }),
      el("div", { className: "d-flex align-items-center gap-2" }, [discoveringStatusEl, refreshBtn]),
    ]);
    bodyEl.appendChild(topRow);

    if (p.id === "openrouter") {
      bodyEl.appendChild(el("div", { className: "small text-info mb-2", text: OPENROUTER_GOOGLE_ROUTE_NOTE }));
    }

    const discoverStatusEl = el("div", { className: "alert alert-warning py-1 px-2 small mb-2" });
    discoverStatusEl.hidden = true;
    bodyEl.appendChild(discoverStatusEl);

    const setDiscoverStatus = (msg: string, kind: "warning" | "info" = "warning"): void => {
      if (!msg) {
        discoverStatusEl.hidden = true;
        discoverStatusEl.textContent = "";
        return;
      }
      discoverStatusEl.className =
        kind === "info"
          ? "alert alert-info py-1 px-2 small mb-2"
          : "alert alert-warning py-1 px-2 small mb-2";
      discoverStatusEl.textContent = msg;
      discoverStatusEl.hidden = false;
    };

    const tabAllBtn = btn("All (0)", "btn btn-primary", () => {
      tab = "all";
      syncView();
    });
    const tabCheckedBtn = btn("Enabled (0)", "btn btn-outline-secondary", () => {
      tab = "checked";
      syncView();
    });
    const tabUncheckedBtn = btn("Available (0)", "btn btn-outline-secondary", () => {
      tab = "unchecked";
      syncView();
    });
    const selectBulkBtn = btn("Select All (0)", "btn btn-sm btn-outline-secondary", () => {
      const view = computeCuratorView({ catalog, checked, query, tab });
      if (view.visibleModels.length === 0) return;
      userModified = true;
      modelsDirty = true;
      checked = selectModels(checked, view.visibleModels);
      syncView();
    });
    const clearBulkBtn = btn("Clear All", "btn btn-sm btn-outline-secondary", () => {
      const view = computeCuratorView({ catalog, checked, query, tab });
      if (view.visibleModels.length === 0) return;
      userModified = true;
      modelsDirty = true;
      checked = unselectModels(checked, view.visibleModels);
      syncView();
    });

    bodyEl.appendChild(
      el("div", { className: "d-flex flex-wrap align-items-center justify-content-between gap-2 mb-2" }, [
        el("div", { className: "btn-group btn-group-sm", attrs: { role: "group", "aria-label": "Filter models" } }, [
          tabAllBtn,
          tabCheckedBtn,
          tabUncheckedBtn,
        ]),
        el("div", { className: "d-flex align-items-center gap-1" }, [selectBulkBtn, clearBulkBtn]),
      ]),
    );

    const filterInputId = `prov-model-filter-${p.id}`;
    const filterInp = el("input", {
      id: filterInputId,
      className: "form-control form-control-sm bg-black text-light border-secondary mb-2",
      attrs: {
        type: "search",
        placeholder: "Filter models (e.g. gemini, claude, :free)...",
        "aria-label": `Filter models for ${p.displayName}`,
      },
    });
    bodyEl.appendChild(filterInp);

    const vendorChipsRow = el("div", { className: "d-flex flex-wrap align-items-center gap-1 mb-2" });
    vendorChipsRow.hidden = true;
    bodyEl.appendChild(vendorChipsRow);

    const listEl = el("div", {
      className: "border border-secondary rounded p-2 mb-2 bg-black overflow-auto sag-scroll-14rem",
    });
    bodyEl.appendChild(listEl);

    if (p.id === "gemini-apikey") {
      bodyEl.appendChild(
        el("div", {
          className: "small text-secondary mb-2",
          text: "Google AI Studio serves Google Gemini and Gemma models only. For Google Cloud Model Garden models (Claude Opus 5.6, OpenAI gpt-oss, DeepSeek, Llama, Mistral, Grok), configure Vertex AI.",
        }),
      );
    }

    // Manual model ID add
    const manualId = `prov-model-add-${p.id}`;
    const manualPlaceholder =
      p.id === "gemini-vertex"
        ? "Add model ID manually (e.g. anthropic/claude-opus-5-6, openai/gpt-oss-120b-maas, gemini-4-hydrogen)"
        : "Add model ID manually (e.g. gemini-4-hydrogen)";
    const manualInp = el("input", {
      id: manualId,
      className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
      attrs: { type: "text", placeholder: manualPlaceholder },
    });
    const handleAddManual = (): void => {
      const added = addCustomModelId(catalog, checked, manualInp.value);
      if (added.added === null) {
        setDiscoverStatus("Enter a non-empty model ID first.", "warning");
        return;
      }
      catalog = added.catalog;
      checked = added.checked;
      userModified = true;
      modelsDirty = true;
      manualInp.value = "";
      setDiscoverStatus("");
      syncView();
    };
    manualInp.addEventListener("keydown", (ev) => {
      if (ev.key === "Enter") {
        ev.preventDefault();
        handleAddManual();
      }
    });
    bodyEl.appendChild(
      el("div", { className: "d-flex gap-2" }, [
        manualInp,
        btn("Add ID", "btn btn-sm btn-outline-light text-nowrap", handleAddManual),
      ]),
    );

    // Sticky footer controls
    const footerSummaryEl = el("span", { className: "small text-secondary" });
    const dirtyBadgeEl = el("span", { className: "badge text-bg-warning text-dark ms-2", text: "Unsaved" });
    dirtyBadgeEl.hidden = true;

    const saveModelsBtn = btn("Save Models", "btn btn-sm btn-primary", () => {
      const val = validateCuratorSave(checked, scope, catalog);
      if (!val.ok) {
        setDiscoverStatus(val.error, "warning");
        return;
      }
      saveModelsBtn.disabled = true;
      void rpc
        .providersCurate({ sessionId, providerId: p.id, scope, models: val.models })
        .then(async (res) => {
          const coercedNote = res.coercedModel ? ` Active model switched to ${res.coercedModel}.` : "";
          const msg =
            scope === "project" && val.models.length === 0
              ? `Cleared project override for ${p.displayName}.${coercedNote}`
              : `Saved ${val.models.length} enabled ${val.models.length === 1 ? "model" : "models"}.${coercedNote}`;
          await refreshProviderAndParent(msg, false, "models");
        })
        .catch((e) => {
          saveModelsBtn.disabled = false;
          setDiscoverStatus(formatError(e), "warning");
        });
    });

    const footerRight: HTMLElement[] = [];
    if (scope === "project" && hasProjectOverride) {
      const resetBtn = btn("Reset to Global", "btn btn-sm btn-outline-warning", () => {
        resetBtn.disabled = true;
        void rpc
          .providersCurate({ sessionId, providerId: p.id, scope: "project", models: [] })
          .then(async () => {
            await refreshProviderAndParent("Project models reset to inherit global.", false, "models");
          })
          .catch((e) => {
            resetBtn.disabled = false;
            setDiscoverStatus(formatError(e), "warning");
          });
      });
      footerRight.push(resetBtn);
    }
    footerRight.push(
      btn("Done", "btn btn-sm btn-outline-secondary", () => void requestClose()),
      saveModelsBtn,
    );

    footerEl.append(
      el("div", { className: "d-flex align-items-center" }, [footerSummaryEl, dirtyBadgeEl]),
      el("div", { className: "d-flex align-items-center gap-2" }, footerRight),
    );

    const syncControls = (view: ReturnType<typeof computeCuratorView>): void => {
      tabAllBtn.textContent = `All (${view.totalCount})`;
      tabAllBtn.className = tab === "all" ? "btn btn-primary" : "btn btn-outline-secondary";
      tabCheckedBtn.textContent = `Enabled (${view.checkedCount})`;
      tabCheckedBtn.className = tab === "checked" ? "btn btn-primary" : "btn btn-outline-secondary";
      tabUncheckedBtn.textContent = `Available (${view.uncheckedCount})`;
      tabUncheckedBtn.className = tab === "unchecked" ? "btn btn-primary" : "btn btn-outline-secondary";

      selectBulkBtn.textContent = view.selectActionLabel;
      selectBulkBtn.disabled = view.visibleModels.length === 0;
      clearBulkBtn.textContent = view.clearActionLabel;
      clearBulkBtn.disabled = view.visibleModels.length === 0;

      footerSummaryEl.textContent =
        view.checkedCount === 1
          ? "1 model enabled"
          : `${view.checkedCount} models enabled`;
      dirtyBadgeEl.hidden = !modelsDirty;

      clearNode(vendorChipsRow);
      if (view.vendorPrefixes.length >= 2) {
        vendorChipsRow.hidden = false;
        const topVendors = selectTopVendorPrefixes(catalog, view.vendorPrefixes);
        const activeVendor = activeVendorFromQuery(query, view.vendorPrefixes);
        if (activeVendor && !topVendors.includes(activeVendor)) {
          topVendors.unshift(activeVendor);
        }
        const chipFrag = document.createDocumentFragment();
        chipFrag.appendChild(
          btn(
            "All Vendors",
            activeVendor === ""
              ? "btn btn-sm btn-secondary py-0 px-2"
              : "btn btn-sm btn-outline-secondary py-0 px-2",
            () => {
              query = applyVendorChipToQuery(query, "", view.vendorPrefixes);
              filterInp.value = query;
              syncView();
            },
          ),
        );
        for (const vendor of topVendors) {
          const isCurrent = activeVendor.toLowerCase() === vendor.toLowerCase();
          chipFrag.appendChild(
            btn(
              vendor,
              isCurrent
                ? "btn btn-sm btn-info py-0 px-2 font-monospace"
                : "btn btn-sm btn-outline-secondary py-0 px-2 font-monospace",
              () => {
                query = applyVendorChipToQuery(query, vendor, view.vendorPrefixes);
                filterInp.value = query;
                syncView();
              },
            ),
          );
        }
        vendorChipsRow.appendChild(chipFrag);
      } else {
        vendorChipsRow.hidden = true;
      }
    };

    const syncView = (): void => {
      const view = computeCuratorView({ catalog, checked, query, tab });
      syncControls(view);
      clearNode(listEl);
      if (view.visibleModels.length === 0) {
        const emptyText =
          view.totalCount === 0
            ? discovering
              ? "Loading models from endpoint..."
              : "No models returned. Click Refresh Models or add a model ID below."
            : tab === "checked" && view.checkedCount === 0
              ? "No models enabled yet. Switch to All to select models."
              : "No models match the filter.";
        listEl.appendChild(el("div", { className: "small text-secondary py-1", text: emptyText }));
        return;
      }

      const frag = document.createDocumentFragment();
      for (const modelId of view.visibleModels) {
        const cb = el("input", { className: "form-check-input me-2", attrs: { type: "checkbox" } });
        cb.checked = checked.has(modelId);
        cb.addEventListener("change", () => {
          userModified = true;
          modelsDirty = true;
          checked = toggleChecked(checked, modelId);
          if (tab !== "all") {
            syncView();
          } else {
            syncControls(computeCuratorView({ catalog, checked, query, tab }));
          }
        });
        frag.appendChild(
          el("label", { className: "form-check py-1 mb-0" }, [
            cb,
            el("span", { className: "form-check-label small font-monospace text-break", text: modelId }),
          ]),
        );
      }
      listEl.appendChild(frag);
    };

    filterInp.addEventListener("input", () => {
      query = filterInp.value;
      syncView();
    });
    filterInp.addEventListener("search", () => {
      query = filterInp.value;
      syncView();
    });

    const runDiscover = (manual = false): void => {
      const seq = ++discoverSeq;
      discovering = true;
      discoveringStatusEl.hidden = false;
      refreshBtn.disabled = true;
      setDiscoverStatus("");
      if (catalog.length === 0) syncView();

      void rpc
        .providersDiscover(sessionId, p.id)
        .then((disc) => {
          if (seq !== discoverSeq) return;
          const discovered = disc.models ?? [];
          if (disc.currentModel && disc.currentModel.trim() !== "") {
            effectiveCurrentModel = disc.currentModel.trim();
          }
          if (userModified) {
            catalog = mergeCatalogAndActive(discovered, Array.from(checked), effectiveCurrentModel);
          } else {
            catalog = mergeCatalogAndActive(discovered, scopedBaselineList, effectiveCurrentModel);
            checked = seedCuratedModels(catalog, scopedBaselineList, effectiveCurrentModel);
          }
          if (manual) {
            const noun = discovered.length === 1 ? "model" : "models";
            setDiscoverStatus(`Refreshed ${discovered.length} ${noun} from ${p.displayName}.`, "info");
          }
        })
        .catch((e) => {
          if (seq !== discoverSeq) return;
          setDiscoverStatus(
            `Could not discover models: ${formatError(e)}. You can still add model IDs manually below.`,
            "warning",
          );
        })
        .finally(() => {
          if (seq !== discoverSeq) return;
          discovering = false;
          discoveringStatusEl.hidden = true;
          refreshBtn.disabled = false;
          syncView();
        });
    };

    syncView();
    runDiscover(false);
  };

  const renderConnectionTab = (p: ProviderItem): void => {
    const globalVals = p.globalSettings ?? {};
    const effVals = p.effectiveSettings ?? {};
    const formErrEl = el("div", { className: "alert alert-danger py-2 px-3 small mb-3" });
    formErrEl.hidden = true;
    bodyEl.appendChild(formErrEl);

    const setFormErr = (msg: string): void => {
      formErrEl.textContent = msg;
      formErrEl.hidden = !msg;
    };

    const testFeedbackEl = el("div", { className: "small mt-2 mb-0" });
    testFeedbackEl.hidden = true;

    const grid = el("div", { className: "sag-prov-field-grid" });

    if (p.id === "gemini-enterprise") {
      const auth = resolveEnterpriseAuthStatus(p);
      const authBadge = el("span", { className: auth.badgeClass, text: auth.label });
      const authDetail = el("div", { className: "small text-secondary mb-2", text: auth.detail });

      const projectInp = el("input", {
        id: "conn-ent-project",
        className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
        attrs: { type: "text", value: globalVals["project"] ?? "", placeholder: "e.g. my-enterprise-project" },
      });
      const locationInp = el("input", {
        id: "conn-ent-location",
        className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
        attrs: { type: "text", value: globalVals["location"] ?? "", placeholder: "global (or us / eu)" },
      });
      const engineInp = el("input", {
        id: "conn-ent-engine",
        className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
        attrs: { type: "text", value: globalVals["engine"] ?? "", placeholder: "App / Engine ID from Cloud Console" },
      });
      const credFileInp = el("input", {
        id: "conn-ent-credfile",
        className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
        attrs: {
          type: "text",
          value: globalVals["credentialsFile"] ?? "",
          placeholder: "~/.sagittarius/gemini-enterprise-adc.json (optional)",
        },
      });
      const dataStoresMeta = describeProviderSetting(p.id, "dataStores");
      const dataStoresInp = el("input", {
        id: "conn-ent-datastores",
        className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
        attrs: {
          type: "text",
          value: globalVals["dataStores"] ?? "",
          placeholder: dataStoresMeta.placeholder ?? "Comma-separated IDs or full dataStore paths",
        },
      });

      const savedEnterpriseVals: Record<string, string> = { ...globalVals };
      const persistEnterpriseInputs = async (): Promise<boolean> => {
        const pairs: [string, string][] = [
          ["project", projectInp.value.trim()],
          ["location", locationInp.value.trim()],
          ["engine", engineInp.value.trim()],
          ["credentialsFile", credFileInp.value.trim()],
          ["dataStores", dataStoresInp.value.trim()],
        ];
        let changed = false;
        for (const [k, v] of pairs) {
          const prev = (savedEnterpriseVals[k] ?? "").trim();
          if (v === prev) continue;
          if (v === "") {
            await rpc.providersSetting({ sessionId, providerId: p.id, scope: "global", key: k, clear: true });
          } else {
            await rpc.providersSetting({ sessionId, providerId: p.id, scope: "global", key: k, value: v });
          }
          savedEnterpriseVals[k] = v;
          if (p.globalSettings) {
            p.globalSettings[k] = v;
          }
          changed = true;
        }
        return changed;
      };

      const testBtn = btn("Test Connection", "btn btn-sm btn-outline-success", () => {
        testBtn.disabled = true;
        setFormErr("");
        testFeedbackEl.className = "small text-secondary mt-2 mb-0";
        testFeedbackEl.textContent = "Testing Gemini Enterprise connection...";
        testFeedbackEl.hidden = false;
        void (async () => {
          try {
            const changed = await persistEnterpriseInputs();
            if (changed) {
              await workspace.notifyProvidersChanged();
              const updated = await fetchProvider();
              if (updated) currentProvider = updated;
              await onChanged();
            }
            const res = await rpc.providersTest(sessionId, p.id);
            const nextAuth = resolveEnterpriseAuthStatus(currentProvider ?? p, { ok: true, message: res.summary });
            authBadge.className = nextAuth.badgeClass;
            authBadge.textContent = nextAuth.label;
            testFeedbackEl.className = "alert alert-success py-1 px-2 small mt-2 mb-0";
            testFeedbackEl.textContent = res.summary;
          } catch (e) {
            const errMsg = formatError(e);
            const nextAuth = resolveEnterpriseAuthStatus(currentProvider ?? p, { ok: false, message: errMsg });
            authBadge.className = nextAuth.badgeClass;
            authBadge.textContent = nextAuth.label;
            testFeedbackEl.className = "alert alert-danger py-1 px-2 small mt-2 mb-0";
            testFeedbackEl.textContent = errMsg;
          } finally {
            testBtn.disabled = false;
          }
        })();
      });

      bodyEl.appendChild(
        el("div", { className: "p-3 mb-3 rounded border border-secondary bg-black" }, [
          el("div", { className: "d-flex align-items-center justify-content-between gap-2 mb-1" }, [
            el("div", { className: "d-flex align-items-center gap-2" }, [
              el("span", { className: "small fw-semibold", text: "Human OAuth / ADC" }),
              authBadge,
            ]),
            btn("Setup Guide", "btn btn-sm btn-outline-info py-0 px-2", () => {
              openEnterpriseHowToModal(projectInp.value.trim(), engineInp.value.trim());
            }),
          ]),
          authDetail,
          testBtn,
          testFeedbackEl,
        ]),
      );

      grid.append(
        el("div", undefined, [
          el("label", { className: "form-label small mb-1", text: "GCP Project ID", attrs: { for: "conn-ent-project" } }),
          projectInp,
        ]),
        el("div", undefined, [
          el("label", { className: "form-label small mb-1", text: "Location", attrs: { for: "conn-ent-location" } }),
          locationInp,
        ]),
        el("div", undefined, [
          el("label", { className: "form-label small mb-1", text: "Engine / App ID", attrs: { for: "conn-ent-engine" } }),
          engineInp,
        ]),
        el("div", undefined, [
          el("label", { className: "form-label small mb-1", text: "Credentials File (optional)", attrs: { for: "conn-ent-credfile" } }),
          credFileInp,
        ]),
        el("div", { className: "sag-prov-field-full" }, [
          el("label", {
            className: "form-label small mb-1",
            text: dataStoresMeta.label ?? "Data Stores (Optional)",
            attrs: { for: "conn-ent-datastores" },
          }),
          dataStoresInp,
          ...(dataStoresMeta.hint
            ? [el("div", { className: "form-text text-secondary small mt-1 mb-0", text: dataStoresMeta.hint })]
            : []),
        ]),
      );
      bodyEl.appendChild(grid);

      const saveBtn = btn("Save Connection", "btn btn-sm btn-primary", () => {
        saveBtn.disabled = true;
        setFormErr("");
        void (async () => {
          try {
            await persistEnterpriseInputs();
            const nextTab: ConfigTab = projectInp.value.trim() && engineInp.value.trim() ? "models" : "connection";
            await refreshProviderAndParent("Saved Gemini Enterprise connection.", false, nextTab);
          } catch (e) {
            saveBtn.disabled = false;
            setFormErr(formatError(e));
          }
        })();
      });

      footerEl.append(
        el("span", { className: "small text-secondary", text: "Connection settings are always saved globally." }),
        el("div", { className: "d-flex align-items-center gap-2" }, [
          btn("Close", "btn btn-sm btn-outline-secondary", () => void requestClose()),
          saveBtn,
        ]),
      );
      return;
    }

    if (p.id === "gemini-vertex") {
      const saInp = el("textarea", {
        id: "conn-vtx-sa",
        className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
        attrs: { rows: "3", placeholder: "Paste service-account JSON (optional; leave blank for ADC)" },
      });
      const projectInp = el("input", {
        id: "conn-vtx-project",
        className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
        attrs: { type: "text", value: globalVals["project"] ?? "", placeholder: "e.g. my-gcp-project" },
      });
      const locationInp = el("input", {
        id: "conn-vtx-location",
        className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
        attrs: { type: "text", value: globalVals["location"] ?? "", placeholder: "global (or us-central1)" },
      });
      const credFileInp = el("input", {
        id: "conn-vtx-credfile",
        className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
        attrs: { type: "text", value: globalVals["credentialsFile"] ?? "", placeholder: "Optional path to JSON key file" },
      });

      const savedVertexVals: Record<string, string> = { ...globalVals };
      let hasStoredSaKey = p.credentialStatus === "stored";

      const clearSaBtn = btn("Clear Stored SA Key", "btn btn-sm btn-outline-secondary", () => {
        if (!hasStoredSaKey || clearSaBtn.disabled) return;
        void confirmAction({
          title: "Clear stored service-account key?",
          body: "Remove the stored Vertex AI service-account key from secure storage? ADC or a credentials file will be used instead.",
          confirmLabel: "Clear Key",
          danger: true,
        }).then((ok) => {
          if (!ok) return;
          clearSaBtn.disabled = true;
          setFormErr("");
          return rpc
            .providersSecret({ sessionId, providerId: p.id, kind: "serviceAccount", clear: true })
            .then(async () => {
              hasStoredSaKey = false;
              clearSaBtn.disabled = true;
              clearSaBtn.title = "No stored service-account key in secure storage";
              testFeedbackEl.className = "alert alert-info py-1 px-2 small mt-2 mb-0";
              testFeedbackEl.textContent = "Cleared stored service-account key.";
              testFeedbackEl.hidden = false;
              await workspace.notifyProvidersChanged();
              const updated = await fetchProvider();
              if (updated) currentProvider = updated;
              await onChanged();
            })
            .catch((e) => {
              clearSaBtn.disabled = !hasStoredSaKey;
              setFormErr(formatError(e));
            });
        });
      });
      clearSaBtn.disabled = !hasStoredSaKey;
      if (!hasStoredSaKey) {
        clearSaBtn.title = "No stored service-account key in secure storage";
      }

      const persistVertexInputs = async (): Promise<boolean> => {
        let changed = false;
        if (saInp.value.trim() !== "") {
          await rpc.providersSecret({
            sessionId,
            providerId: p.id,
            kind: "serviceAccount",
            value: saInp.value.trim(),
          });
          saInp.value = "";
          hasStoredSaKey = true;
          clearSaBtn.disabled = false;
          clearSaBtn.title = "";
          changed = true;
        }
        for (const [k, v] of [
          ["project", projectInp.value.trim()],
          ["location", locationInp.value.trim()],
          ["credentialsFile", credFileInp.value.trim()],
        ] as const) {
          const prev = (savedVertexVals[k] ?? "").trim();
          if (v === prev) continue;
          if (v === "") {
            await rpc.providersSetting({ sessionId, providerId: p.id, scope: "global", key: k, clear: true });
          } else {
            await rpc.providersSetting({ sessionId, providerId: p.id, scope: "global", key: k, value: v });
          }
          savedVertexVals[k] = v;
          if (p.globalSettings) {
            p.globalSettings[k] = v;
          }
          changed = true;
        }
        return changed;
      };

      const testBtn = btn("Test Connection", "btn btn-sm btn-outline-success", () => {
        testBtn.disabled = true;
        setFormErr("");
        testFeedbackEl.className = "small text-secondary mt-2 mb-0";
        testFeedbackEl.textContent = "Testing Vertex AI connection...";
        testFeedbackEl.hidden = false;
        void (async () => {
          try {
            const changed = await persistVertexInputs();
            if (changed) {
              await workspace.notifyProvidersChanged();
              const updated = await fetchProvider();
              if (updated) currentProvider = updated;
              await onChanged();
            }
            const res = await rpc.providersTest(sessionId, p.id);
            testFeedbackEl.className = "alert alert-success py-1 px-2 small mt-2 mb-0";
            testFeedbackEl.textContent = res.summary;
          } catch (e) {
            testFeedbackEl.className = "alert alert-danger py-1 px-2 small mt-2 mb-0";
            testFeedbackEl.textContent = formatError(e);
          } finally {
            testBtn.disabled = false;
          }
        })();
      });

      bodyEl.appendChild(
        el("div", { className: "d-flex flex-wrap align-items-center justify-content-between gap-2 mb-3" }, [
          el("div", { className: "d-flex align-items-center gap-2" }, [
            testBtn,
            clearSaBtn,
          ]),
          btn("Setup Guide", "btn btn-sm btn-outline-info py-0 px-2", () => {
            openVertexHowToModal(projectInp.value.trim() || effVals["project"] || "");
          }),
        ]),
      );
      bodyEl.appendChild(testFeedbackEl);

      grid.append(
        el("div", undefined, [
          el("label", { className: "form-label small mb-1", text: "GCP Project ID", attrs: { for: "conn-vtx-project" } }),
          projectInp,
        ]),
        el("div", undefined, [
          el("label", { className: "form-label small mb-1", text: "Location", attrs: { for: "conn-vtx-location" } }),
          locationInp,
        ]),
        el("div", { className: "sag-prov-field-full" }, [
          el("label", { className: "form-label small mb-1", text: "Credentials File (optional)", attrs: { for: "conn-vtx-credfile" } }),
          credFileInp,
        ]),
        el("div", { className: "sag-prov-field-full" }, [
          el("label", { className: "form-label small mb-1", text: "Service Account Key JSON (optional)", attrs: { for: "conn-vtx-sa" } }),
          saInp,
        ]),
      );
      bodyEl.appendChild(grid);

      const saveBtn = btn("Save Connection", "btn btn-sm btn-primary", () => {
        saveBtn.disabled = true;
        setFormErr("");
        void (async () => {
          try {
            await persistVertexInputs();
            const hasProject = Boolean(
              projectInp.value.trim() ||
                (!(globalVals["project"] ?? "").trim() && (effVals["project"] ?? "").trim()),
            );
            const nextTab: ConfigTab = hasProject ? "models" : "connection";
            await refreshProviderAndParent("Saved Vertex AI connection.", false, nextTab);
          } catch (e) {
            saveBtn.disabled = false;
            setFormErr(formatError(e));
          }
        })();
      });

      footerEl.append(
        el("span", { className: "small text-secondary", text: "Connection settings are always saved globally." }),
        el("div", { className: "d-flex align-items-center gap-2" }, [
          btn("Close", "btn btn-sm btn-outline-secondary", () => void requestClose()),
          saveBtn,
        ]),
      );
      return;
    }

    if (p.isCustom) {
      const def = p.customDef;
      const nameInp = el("input", {
        id: "conn-cust-name",
        className: "form-control form-control-sm bg-black text-light border-secondary",
        attrs: { type: "text", value: def?.displayName ?? p.displayName },
      });
      const wfSel = el(
        "select",
        { id: "conn-cust-wf", className: "form-select form-select-sm bg-black text-light border-secondary" },
        ["openai-chat", "openai-responses", "anthropic"].map((wf) => {
          const opt = el("option", { text: wf, attrs: { value: wf } });
          if ((def?.wireFormat ?? p.wireFormat) === wf) opt.selected = true;
          return opt;
        }),
      );
      const urlInp = el("input", {
        id: "conn-cust-url",
        className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
        attrs: {
          type: "text",
          value: def?.baseUrl ?? effVals["baseUrl"] ?? "",
          placeholder: "https://api.example.com/v1 or localhost:8000/v1",
        },
      });
      const envInp = el("input", {
        id: "conn-cust-env",
        className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
        attrs: { type: "text", value: def?.apiKeyEnvVar ?? "", placeholder: "e.g. ANTHROPIC_API_KEY" },
      });
      const keyInp = el("input", {
        id: "conn-cust-key",
        className: "form-control form-control-sm bg-black text-light border-secondary",
        attrs: { type: "password", placeholder: "Enter new API key (leave blank to keep existing)" },
      });
      const wsInp = el("input", {
        id: "conn-cust-ws",
        className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
        attrs: { type: "text", value: def?.workspaceId ?? "", placeholder: "wrkspc_... (optional)" },
      });
      const wsWrap = el("div", undefined, [
        el("label", { className: "form-label small mb-1", text: "Anthropic Workspace ID", attrs: { for: "conn-cust-ws" } }),
        wsInp,
      ]);
      const syncWs = (): void => {
        wsWrap.hidden = wfSel.value !== "anthropic";
      };
      wfSel.addEventListener("change", syncWs);
      syncWs();

      grid.append(
        el("div", undefined, [
          el("label", { className: "form-label small mb-1", text: "Display Name", attrs: { for: "conn-cust-name" } }),
          nameInp,
        ]),
        el("div", undefined, [
          el("label", { className: "form-label small mb-1", text: "Wire Format", attrs: { for: "conn-cust-wf" } }),
          wfSel,
        ]),
        el("div", { className: "sag-prov-field-full" }, [
          el("label", { className: "form-label small mb-1", text: "Endpoint Base URL", attrs: { for: "conn-cust-url" } }),
          urlInp,
        ]),
        el("div", undefined, [
          el("label", { className: "form-label small mb-1", text: "API Key (keychain)", attrs: { for: "conn-cust-key" } }),
          keyInp,
        ]),
        el("div", undefined, [
          el("label", { className: "form-label small mb-1", text: "API Key Env Var", attrs: { for: "conn-cust-env" } }),
          envInp,
        ]),
        wsWrap,
      );
      bodyEl.appendChild(grid);

      const saveBtn = btn("Save Connection", "btn btn-sm btn-primary", () => {
        const normalizedUrl = normalizeProviderBaseUrl(urlInp.value);
        urlInp.value = normalizedUrl;
        if (!normalizedUrl) {
          saveBtn.disabled = false;
          setFormErr("Endpoint Base URL is required.");
          urlInp.focus();
          return;
        }
        saveBtn.disabled = true;
        setFormErr("");
        void (async () => {
          try {
            await rpc.providersSaveCustom({
              sessionId,
              providerId: p.id,
              displayName: nameInp.value.trim() || p.displayName,
              baseUrl: normalizedUrl,
              wireFormat: wfSel.value,
              apiKeyEnvVar: envInp.value.trim(),
              ...(wfSel.value === "anthropic" ? { workspaceId: wsInp.value.trim() } : {}),
              isNew: false,
            });
            if (keyInp.value.trim() !== "") {
              await rpc.providersSecret({
                sessionId,
                providerId: p.id,
                kind: "apiKey",
                value: keyInp.value.trim(),
              });
            }
            await refreshProviderAndParent(`Saved ${nameInp.value.trim() || p.displayName} connection.`, false, "models");
          } catch (e) {
            saveBtn.disabled = false;
            setFormErr(formatError(e));
          }
        })();
      });

      const footerActions: HTMLElement[] = [];
      if (p.credentialStatus === "stored") {
        footerActions.push(
          btn("Clear Stored Key", "btn btn-sm btn-outline-danger", () => {
            void confirmAction({
              title: "Clear API key",
              body: `Remove the stored API key for ${p.displayName}?`,
              confirmLabel: "Clear Key",
              danger: true,
            }).then((ok) => {
              if (!ok) return;
              return rpc
                .providersSecret({ sessionId, providerId: p.id, kind: "apiKey", clear: true })
                .then(() => refreshProviderAndParent(`Cleared stored API key for ${p.displayName}.`, false, "connection"))
                .catch((e) => setFormErr(formatError(e)));
            });
          }),
        );
      }
      footerActions.push(
        btn("Close", "btn btn-sm btn-outline-secondary", () => void requestClose()),
        saveBtn,
      );

      footerEl.append(
        el("span", { className: "small text-secondary", text: "Endpoint and credentials are always saved globally." }),
        el("div", { className: "d-flex align-items-center gap-2" }, footerActions),
      );
      return;
    }

    // Built-in Gemini API Key
    const keyInp = el("input", {
      id: "conn-gem-key",
      className: "form-control form-control-sm bg-black text-light border-secondary",
      attrs: { type: "password", placeholder: "Paste Gemini API key (stored in OS keychain)" },
    });
    const statusText =
      p.credentialStatus === "stored"
        ? "An API key is saved in your OS keychain."
        : p.credentialStatus === "env"
          ? "Using GEMINI_API_KEY / GOOGLE_API_KEY from your environment."
          : "No API key configured yet.";
    bodyEl.append(
      el("div", { className: "small text-secondary mb-3", text: statusText }),
      el("label", { className: "form-label small mb-1", text: "Gemini API Key", attrs: { for: "conn-gem-key" } }),
      keyInp,
    );

    const saveBtn = btn("Save Key", "btn btn-sm btn-primary", () => {
      const val = keyInp.value.trim();
      if (val === "") {
        setFormErr("Enter an API key first.");
        return;
      }
      saveBtn.disabled = true;
      setFormErr("");
      void rpc
        .providersSecret({ sessionId, providerId: p.id, kind: "apiKey", value: val })
        .then(() => refreshProviderAndParent("Saved Gemini API key.", false, "models"))
        .catch((e) => {
          saveBtn.disabled = false;
          setFormErr(formatError(e));
        });
    });

    const footerRight: HTMLElement[] = [];
    if (p.credentialStatus === "stored") {
      footerRight.push(
        btn("Clear Key", "btn btn-sm btn-outline-danger", () => {
          void confirmAction({
            title: "Clear API key",
            body: "Remove the stored Gemini API key?",
            confirmLabel: "Clear Key",
            danger: true,
          }).then((ok) => {
            if (!ok) return;
            return rpc
              .providersSecret({ sessionId, providerId: p.id, kind: "apiKey", clear: true })
              .then(() => refreshProviderAndParent("Cleared stored Gemini API key.", false, "connection"))
              .catch((e) => setFormErr(formatError(e)));
          });
        }),
      );
    }
    footerRight.push(
      btn("Close", "btn btn-sm btn-outline-secondary", () => void requestClose()),
      saveBtn,
    );
    footerEl.append(
      el("span", { className: "small text-secondary", text: "Stored securely in your OS keychain." }),
      el("div", { className: "d-flex align-items-center gap-2" }, footerRight),
    );
  };

  const renderAdvancedTab = (p: ProviderItem): void => {
    const globalVals = p.globalSettings ?? {};
    const scopedVals = scope === "project" ? p.projectSettings ?? {} : globalVals;
    const effVals = p.effectiveSettings ?? {};
    const keys = p.validSettingKeys ?? [];

    const errEl = el("div", { className: "alert alert-danger py-2 px-3 small mb-3" });
    errEl.hidden = true;
    bodyEl.appendChild(errEl);

    const grid = el("div", { className: "sag-prov-field-grid" });
    const controls = new Map<string, HTMLInputElement | HTMLSelectElement>();
    const initialVals = new Map<string, string>();
    let presetSel: HTMLSelectElement | null = null;
    let initialPreset = resolveScopedSystemPromptPreset(
      scopedVals,
      promptPresets,
      scope === "project" ? globalVals["personality"] ?? "" : "",
    );
    const inheritedGlobalPreset =
      scope === "project" ? resolveScopedSystemPromptPreset(globalVals, promptPresets) : "";
    const inheritPresetLabel = inheritedGlobalPreset
      ? `(inherit global: ${inheritedGlobalPreset})`
      : "(inherit / default)";

    if (keys.includes("personality")) {
      const id = `adv-${p.id}-preset`;
      presetSel = el(
        "select",
        { id, className: "form-select form-select-sm bg-black text-light border-secondary" },
        [
          el("option", { text: inheritPresetLabel, attrs: { value: "" } }),
          ...promptPresets.map((pr) => {
            const opt = el("option", { text: `${pr.label} (${pr.id})`, attrs: { value: pr.id } });
            if (initialPreset === pr.id) opt.selected = true;
            return opt;
          }),
        ],
      );
      grid.appendChild(
        el("div", { className: "sag-prov-field-full" }, [
          el("label", { className: "form-label small mb-1", text: "System prompt preset", attrs: { for: id } }),
          presetSel,
        ]),
      );
    }

    for (const k of keys) {
      if (k === "model" || k === "personality" || k === "promptMode" || CONNECTION_TAB_KEYS.has(k)) {
        continue;
      }
      const inputId = `adv-${p.id}-${k}`;
      const meta = describeProviderSetting(p.id, k);
      const hintText = settingPlaceholderHint(k, { scope, globalVals, effVals, meta });
      const curVal = (GLOBAL_ONLY_PROVIDER_KEYS.has(k) ? globalVals[k] : scopedVals[k]) ?? "";
      initialVals.set(k, curVal);

      let control: HTMLInputElement | HTMLSelectElement;
      if (k === "enableTools" || k === "showThinking" || k === "webGrounding") {
        const sel = el(
          "select",
          { id: inputId, className: "form-select form-select-sm bg-black text-light border-secondary" },
          [
            el("option", { text: hintText, attrs: { value: "" } }),
            el("option", { text: "true", attrs: { value: "true" } }),
            el("option", { text: "false", attrs: { value: "false" } }),
          ],
        );
        sel.value = curVal;
        control = sel;
      } else if (k === "toolCallParsing") {
        const sel = el(
          "select",
          { id: inputId, className: "form-select form-select-sm bg-black text-light border-secondary" },
          [
            el("option", { text: hintText, attrs: { value: "" } }),
            el("option", { text: "strict", attrs: { value: "strict" } }),
            el("option", { text: "lenient", attrs: { value: "lenient" } }),
            el("option", { text: "loose", attrs: { value: "loose" } }),
          ],
        );
        sel.value = curVal;
        control = sel;
      } else {
        control = el("input", {
          id: inputId,
          className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
          attrs: { type: "text", value: curVal, placeholder: hintText },
        });
      }
      controls.set(k, control);

      const labelText = meta.label ? `${meta.label} (${k})` : k;
      const children: HTMLElement[] = [
        el("label", { className: "form-label small mb-1", text: labelText, attrs: { for: inputId } }),
        control,
      ];
      if (meta.hint) {
        children.push(el("div", { className: "form-text text-secondary small mt-1 mb-0", text: meta.hint }));
      }
      grid.appendChild(el("div", undefined, children));
    }

    if (grid.childElementCount > 0) {
      bodyEl.appendChild(grid);
    } else {
      bodyEl.appendChild(el("div", { className: "small text-secondary", text: "No additional advanced settings for this provider." }));
    }

    if (p.isCustom) {
      bodyEl.appendChild(
        el("div", { className: "sag-prov-danger-zone" }, [
          el("div", undefined, [
            el("div", { className: "small fw-semibold text-danger", text: "Remove provider" }),
            el("div", {
              className: "small text-secondary",
              text: `Delete "${p.displayName}" along with its stored API key and settings.`,
            }),
          ]),
          btn("Remove Provider", "btn btn-sm btn-outline-danger text-nowrap", () => {
            void confirmAction({
              title: "Remove custom provider",
              body: `Remove "${p.displayName}" (${p.id}) along with its stored API key and settings?`,
              confirmLabel: "Remove",
              danger: true,
            }).then((ok) => {
              if (!ok) return;
              return rpc
                .providersRemoveCustom(sessionId, p.id)
                .then(async () => {
                  await workspace.notifyProvidersChanged();
                  await onChanged();
                  closingConfirmed = true;
                  dlg.close();
                })
                .catch((e) => {
                  errEl.textContent = formatError(e);
                  errEl.hidden = false;
                });
            });
          }),
        ]),
      );
    }

    const saveAdvBtn = btn("Save Changes", "btn btn-sm btn-primary", () => {
      saveAdvBtn.disabled = true;
      errEl.hidden = true;
      void (async () => {
        try {
          if (presetSel && presetSel.value !== initialPreset) {
            if (!presetSel.value) {
              await rpc.providersSetting({ sessionId, providerId: p.id, scope, key: "personality", clear: true });
              await rpc.providersSetting({ sessionId, providerId: p.id, scope, key: "promptMode", clear: true });
            } else {
              await rpc.providersSetting({ sessionId, providerId: p.id, scope, systemPromptPreset: presetSel.value });
            }
            initialPreset = presetSel.value;
          }
          for (const [k, ctrl] of controls.entries()) {
            const nextVal = ctrl.value.trim();
            const prevVal = (initialVals.get(k) ?? "").trim();
            if (nextVal === prevVal) continue;
            const targetScope: CuratorScope = GLOBAL_ONLY_PROVIDER_KEYS.has(k) ? "global" : scope;
            if (nextVal === "") {
              await rpc.providersSetting({ sessionId, providerId: p.id, scope: targetScope, key: k, clear: true });
            } else {
              await rpc.providersSetting({ sessionId, providerId: p.id, scope: targetScope, key: k, value: nextVal });
            }
            initialVals.set(k, nextVal);
          }
          await refreshProviderAndParent(`Saved advanced settings (${scope} scope).`, false, "advanced");
        } catch (e) {
          saveAdvBtn.disabled = false;
          errEl.textContent = formatError(e);
          errEl.hidden = false;
        }
      })();
    });

    const resetBtn = btn("Reset to Defaults", "btn btn-sm btn-outline-warning", () => {
      void confirmAction({
        title: "Reset advanced settings",
        body: `Clear ${scope} setting overrides for ${p.displayName}? Credentials and enabled models are kept.`,
        confirmLabel: "Reset",
        danger: true,
      }).then((ok) => {
        if (!ok) return;
        return rpc
          .providersSetting({ sessionId, providerId: p.id, scope, resetAll: true })
          .then(() => refreshProviderAndParent(`Reset ${scope} settings to defaults.`, false, "advanced"))
          .catch((e) => {
            errEl.textContent = formatError(e);
            errEl.hidden = false;
          });
      });
    });

    footerEl.append(
      resetBtn,
      el("div", { className: "d-flex align-items-center gap-2" }, [
        btn("Close", "btn btn-sm btn-outline-secondary", () => void requestClose()),
        saveAdvBtn,
      ]),
    );
  };

  renderModal();
}

export interface OpenAddProviderOptions {
  sessionId: string;
  data: ProvidersListResult;
  scope: CuratorScope;
  promptPresets: SystemPromptPresetItem[];
  workspace: WorkspaceController;
  onChanged: () => Promise<void>;
}

type AddTemplateChoice =
  | { kind: "builtin"; provider: ProviderItem }
  | { kind: "preset"; preset: ProviderPresetItem }
  | { kind: "custom" };

/**
 * Opens a clean 2-step "+ Add Provider" modal (Template Picker -> Setup Form),
 * then hands off straight into openProviderConfigModal on the Models tab.
 */
export function openAddProviderModal(opts: OpenAddProviderOptions): void {
  const { sessionId, data, scope, promptPresets, workspace, onChanged } = opts;
  const dlg = createStackedProviderDialog("Add Provider");

  const headEl = el("div", { className: "sag-prov-modal-head" });
  const bodyEl = el("div", { className: "sag-prov-modal-body" });
  const footerEl = el("div", { className: "sag-prov-modal-footer" });
  dlg.append(headEl, bodyEl, footerEl);

  const openConfigFor = (providerId: string, initialTab: ConfigTab): void => {
    dlg.close();
    void openProviderConfigModal({
      sessionId,
      providerId,
      initialScope: scope,
      projectAvailable: data.projectAvailable,
      promptPresets,
      workspace,
      initialTab,
      onChanged,
    });
  };

  const renderStep1 = (): void => {
    clearNode(headEl);
    clearNode(bodyEl);
    clearNode(footerEl);

    headEl.append(
      el("h3", { className: "h6 mb-0 fw-semibold", text: "Add Provider" }),
      btn("Close (Esc)", "btn btn-sm btn-outline-secondary py-0", () => dlg.close(), {
        "aria-label": "Close add provider modal",
      }),
    );

    const existingIds = new Set(data.providers.filter(isProviderConfigured).map((p) => p.id));
    const builtins = data.providers.filter((p) => !p.isCustom);

    const grid = el("div", { className: "sag-prov-template-grid" });
    for (const bp of builtins) {
      const alreadyAdded = existingIds.has(bp.id);
      const defaultDesc =
        bp.id === "gemini-enterprise"
          ? "Per-seat license via Discovery Engine (:streamAssist)"
          : bp.id === "gemini-vertex"
            ? "GCP Vertex AI & Model Garden (Gemini, Claude, OpenAI, DeepSeek, Llama, Grok)"
            : "Google AI Studio API key (Gemini & Gemma only)";
      const card = el("button", { className: "sag-prov-template-card", attrs: { type: "button" } }, [
        el("span", { className: "sag-prov-template-name", text: bp.displayName }),
        el("span", {
          className: "sag-prov-template-desc",
          text: alreadyAdded ? "Already configured (click to edit)" : defaultDesc,
        }),
      ]);
      card.addEventListener("click", () => {
        if (alreadyAdded) {
          openConfigFor(bp.id, "models");
          return;
        }
        renderStep2({ kind: "builtin", provider: bp });
      });
      grid.appendChild(card);
    }

    for (const preset of data.presets) {
      const alreadyAdded = existingIds.has(preset.id);
      const desc = alreadyAdded
        ? "Already configured (click to edit)"
        : preset.note || preset.baseUrl;
      const card = el("button", { className: "sag-prov-template-card", attrs: { type: "button" } }, [
        el("span", { className: "sag-prov-template-name", text: preset.displayName }),
        el("span", { className: "sag-prov-template-desc", text: desc }),
      ]);
      card.addEventListener("click", () => {
        if (alreadyAdded) {
          openConfigFor(preset.id, "models");
          return;
        }
        renderStep2({ kind: "preset", preset });
      });
      grid.appendChild(card);
    }
    const customCard = el("button", { className: "sag-prov-template-card", attrs: { type: "button" } }, [
      el("span", { className: "sag-prov-template-name", text: "Custom Endpoint" }),
      el("span", { className: "sag-prov-template-desc", text: "OpenAI-compatible or Anthropic-compatible server" }),
    ]);
    customCard.addEventListener("click", () => renderStep2({ kind: "custom" }));
    grid.appendChild(customCard);
    bodyEl.appendChild(grid);

    footerEl.append(
      el("span", { className: "small text-secondary", text: "Pick a provider to configure credentials and models." }),
      btn("Cancel", "btn btn-sm btn-outline-secondary", () => dlg.close()),
    );
  };

  const renderStep2 = (choice: AddTemplateChoice): void => {
    clearNode(headEl);
    clearNode(bodyEl);
    clearNode(footerEl);

    const title =
      choice.kind === "builtin"
        ? `Set up ${choice.provider.displayName}`
        : choice.kind === "preset"
          ? `Add ${choice.preset.displayName}`
          : "Add Custom Provider";

    headEl.append(
      el("div", { className: "d-flex align-items-center gap-2" }, [
        btn("← Back", "btn btn-sm btn-outline-secondary py-0", renderStep1),
        el("h3", { className: "h6 mb-0 fw-semibold", text: title }),
      ]),
      btn("Close (Esc)", "btn btn-sm btn-outline-secondary py-0", () => dlg.close(), {
        "aria-label": "Close add provider modal",
      }),
    );

    const errEl = el("div", { className: "alert alert-danger py-2 px-3 small mb-3" });
    errEl.hidden = true;
    bodyEl.appendChild(errEl);
    const setErr = (msg: string): void => {
      errEl.textContent = msg;
      errEl.hidden = !msg;
    };

    if (choice.kind === "builtin") {
      const bp = choice.provider;
      if (bp.id === "gemini-enterprise") {
        const projInp = el("input", {
          id: "add-ent-proj",
          className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
          attrs: { type: "text", placeholder: "e.g. my-enterprise-project" },
        });
        const locInp = el("input", {
          id: "add-ent-loc",
          className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
          attrs: { type: "text", value: "global", placeholder: "global, us, or eu" },
        });
        const engInp = el("input", {
          id: "add-ent-eng",
          className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
          attrs: { type: "text", placeholder: "Engine / App ID from Cloud Console" },
        });
        const credInp = el("input", {
          id: "add-ent-cred",
          className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
          attrs: { type: "text", placeholder: "~/.sagittarius/gemini-enterprise-adc.json (optional)" },
        });

        bodyEl.append(
          el("div", { className: "d-flex align-items-center justify-content-between mb-3" }, [
            el("span", {
              className: "small text-secondary",
              text: "Uses human OAuth 2.0 / ADC (gcloud auth application-default login).",
            }),
            btn("Setup Guide", "btn btn-sm btn-outline-info py-0 px-2", () => {
              openEnterpriseHowToModal(projInp.value.trim(), engInp.value.trim());
            }),
          ]),
          el("div", { className: "sag-prov-field-grid" }, [
            el("div", undefined, [
              el("label", { className: "form-label small mb-1", text: "GCP Project ID", attrs: { for: "add-ent-proj" } }),
              projInp,
            ]),
            el("div", undefined, [
              el("label", { className: "form-label small mb-1", text: "Location", attrs: { for: "add-ent-loc" } }),
              locInp,
            ]),
            el("div", undefined, [
              el("label", { className: "form-label small mb-1", text: "Engine / App ID", attrs: { for: "add-ent-eng" } }),
              engInp,
            ]),
            el("div", undefined, [
              el("label", { className: "form-label small mb-1", text: "Credentials File (optional)", attrs: { for: "add-ent-cred" } }),
              credInp,
            ]),
          ]),
        );

        const saveBtn = btn("Save & Choose Models", "btn btn-sm btn-primary", () => {
          const project = projInp.value.trim();
          const engine = engInp.value.trim();
          if (!project || !engine) {
            setErr("GCP Project ID and Engine / App ID are required.");
            return;
          }
          saveBtn.disabled = true;
          setErr("");
          void (async () => {
            try {
              await rpc.providersSetting({ sessionId, providerId: bp.id, scope: "global", key: "project", value: project });
              await rpc.providersSetting({ sessionId, providerId: bp.id, scope: "global", key: "location", value: locInp.value.trim() || "global" });
              await rpc.providersSetting({ sessionId, providerId: bp.id, scope: "global", key: "engine", value: engine });
              if (credInp.value.trim()) {
                await rpc.providersSetting({ sessionId, providerId: bp.id, scope: "global", key: "credentialsFile", value: credInp.value.trim() });
              }
              await workspace.notifyProvidersChanged();
              await onChanged();
              openConfigFor(bp.id, "models");
            } catch (e) {
              saveBtn.disabled = false;
              setErr(formatError(e));
            }
          })();
        });
        footerEl.append(
          el("span", { className: "small text-secondary", text: "Models load on the next screen." }),
          el("div", { className: "d-flex gap-2" }, [
            btn("Cancel", "btn btn-sm btn-outline-secondary", () => dlg.close()),
            saveBtn,
          ]),
        );
        return;
      }

      if (bp.id === "gemini-vertex") {
        const projInp = el("input", {
          id: "add-vtx-proj",
          className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
          attrs: { type: "text", placeholder: "e.g. my-gcp-project" },
        });
        const locInp = el("input", {
          id: "add-vtx-loc",
          className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
          attrs: { type: "text", value: "global", placeholder: "global or us-central1" },
        });
        const saInp = el("textarea", {
          id: "add-vtx-sa",
          className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
          attrs: { rows: "3", placeholder: "Optional service-account JSON (leave blank for ADC)" },
        });

        bodyEl.append(
          el("div", { className: "d-flex align-items-center justify-content-between mb-3" }, [
            el("span", { className: "small text-secondary", text: "Pay-as-you-go Google Cloud Vertex AI." }),
            btn("Setup Guide", "btn btn-sm btn-outline-info py-0 px-2", () => {
              openVertexHowToModal(projInp.value.trim());
            }),
          ]),
          el("div", { className: "sag-prov-field-grid" }, [
            el("div", undefined, [
              el("label", { className: "form-label small mb-1", text: "GCP Project ID", attrs: { for: "add-vtx-proj" } }),
              projInp,
            ]),
            el("div", undefined, [
              el("label", { className: "form-label small mb-1", text: "Location", attrs: { for: "add-vtx-loc" } }),
              locInp,
            ]),
            el("div", { className: "sag-prov-field-full" }, [
              el("label", { className: "form-label small mb-1", text: "Service Account Key JSON (optional)", attrs: { for: "add-vtx-sa" } }),
              saInp,
            ]),
          ]),
        );

        const saveBtn = btn("Save & Choose Models", "btn btn-sm btn-primary", () => {
          const project = projInp.value.trim();
          if (!project) {
            setErr("GCP Project ID is required.");
            return;
          }
          saveBtn.disabled = true;
          setErr("");
          void (async () => {
            try {
              if (saInp.value.trim()) {
                await rpc.providersSecret({ sessionId, providerId: bp.id, kind: "serviceAccount", value: saInp.value.trim() });
              }
              await rpc.providersSetting({ sessionId, providerId: bp.id, scope: "global", key: "project", value: project });
              await rpc.providersSetting({ sessionId, providerId: bp.id, scope: "global", key: "location", value: locInp.value.trim() || "global" });
              await workspace.notifyProvidersChanged();
              await onChanged();
              openConfigFor(bp.id, "models");
            } catch (e) {
              saveBtn.disabled = false;
              setErr(formatError(e));
            }
          })();
        });
        footerEl.append(
          el("span", { className: "small text-secondary", text: "Models load on the next screen." }),
          el("div", { className: "d-flex gap-2" }, [
            btn("Cancel", "btn btn-sm btn-outline-secondary", () => dlg.close()),
            saveBtn,
          ]),
        );
        return;
      }

      // Built-in Gemini API Key
      const keyInp = el("input", {
        id: "add-gem-key",
        className: "form-control form-control-sm bg-black text-light border-secondary",
        attrs: { type: "password", placeholder: "Paste Gemini API key" },
      });
      bodyEl.append(
        el("label", { className: "form-label small mb-1", text: "Gemini API Key", attrs: { for: "add-gem-key" } }),
        keyInp,
      );
      const saveBtn = btn("Save & Choose Models", "btn btn-sm btn-primary", () => {
        const key = keyInp.value.trim();
        if (!key) {
          setErr("Gemini API key is required.");
          return;
        }
        saveBtn.disabled = true;
        setErr("");
        void rpc
          .providersSecret({ sessionId, providerId: bp.id, kind: "apiKey", value: key })
          .then(async () => {
            await workspace.notifyProvidersChanged();
            await onChanged();
            openConfigFor(bp.id, "models");
          })
          .catch((e) => {
            saveBtn.disabled = false;
            setErr(formatError(e));
          });
      });
      footerEl.append(
        el("span", { className: "small text-secondary", text: "Stored securely in your OS keychain." }),
        el("div", { className: "d-flex gap-2" }, [
          btn("Cancel", "btn btn-sm btn-outline-secondary", () => dlg.close()),
          saveBtn,
        ]),
      );
      return;
    }

    // Preset or Custom provider
    const pr = choice.kind === "preset" ? choice.preset : null;
    const idInp = el("input", {
      id: "add-cust-id",
      className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
      attrs: { type: "text", value: pr?.id ?? "", placeholder: "e.g. openrouter, local-vllm" },
    });
    const nameInp = el("input", {
      id: "add-cust-name",
      className: "form-control form-control-sm bg-black text-light border-secondary",
      attrs: { type: "text", value: pr?.displayName ?? "", placeholder: "Display name" },
    });
    const urlInp = el("input", {
      id: "add-cust-url",
      className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
      attrs: { type: "text", value: pr?.baseUrl ?? "", placeholder: "https://api.example.com/v1 or localhost:8000/v1" },
    });
    const wfSel = el(
      "select",
      { id: "add-cust-wf", className: "form-select form-select-sm bg-black text-light border-secondary" },
      ["openai-chat", "openai-responses", "anthropic"].map((wf) => {
        const opt = el("option", { text: wf, attrs: { value: wf } });
        if ((pr?.wireFormat ?? "openai-chat") === wf) opt.selected = true;
        return opt;
      }),
    );
    const keyInp = el("input", {
      id: "add-cust-key",
      className: "form-control form-control-sm bg-black text-light border-secondary",
      attrs: { type: "password", placeholder: "API key (optional for local servers)" },
    });
    const envInp = el("input", {
      id: "add-cust-env",
      className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
      attrs: { type: "text", value: pr?.apiKeyEnvVar ?? "", placeholder: "e.g. OPENROUTER_API_KEY" },
    });
    const wsInp = el("input", {
      id: "add-cust-ws",
      className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
      attrs: { type: "text", placeholder: "wrkspc_... (optional)" },
    });
    const wsWrap = el("div", undefined, [
      el("label", { className: "form-label small mb-1", text: "Anthropic Workspace ID", attrs: { for: "add-cust-ws" } }),
      wsInp,
    ]);
    const syncWs = (): void => {
      wsWrap.hidden = wfSel.value !== "anthropic";
    };
    wfSel.addEventListener("change", syncWs);
    syncWs();

    if (pr?.note) {
      bodyEl.appendChild(el("div", { className: "small text-info mb-3", text: pr.note }));
    }

    bodyEl.appendChild(
      el("div", { className: "sag-prov-field-grid" }, [
        el("div", undefined, [
          el("label", { className: "form-label small mb-1", text: "Display Name", attrs: { for: "add-cust-name" } }),
          nameInp,
        ]),
        el("div", undefined, [
          el("label", { className: "form-label small mb-1", text: "Provider ID", attrs: { for: "add-cust-id" } }),
          idInp,
        ]),
        el("div", { className: "sag-prov-field-full" }, [
          el("label", { className: "form-label small mb-1", text: "Endpoint Base URL", attrs: { for: "add-cust-url" } }),
          urlInp,
        ]),
        el("div", undefined, [
          el("label", { className: "form-label small mb-1", text: "Wire Format", attrs: { for: "add-cust-wf" } }),
          wfSel,
        ]),
        el("div", undefined, [
          el("label", { className: "form-label small mb-1", text: "API Key Env Var", attrs: { for: "add-cust-env" } }),
          envInp,
        ]),
        el("div", undefined, [
          el("label", { className: "form-label small mb-1", text: "API Key (keychain)", attrs: { for: "add-cust-key" } }),
          keyInp,
        ]),
        wsWrap,
      ]),
    );

    const saveBtn = btn("Save & Choose Models", "btn btn-sm btn-primary", () => {
      const normalizedUrl = normalizeProviderBaseUrl(urlInp.value);
      urlInp.value = normalizedUrl;
      if (!idInp.value.trim() || !normalizedUrl) {
        setErr("Provider ID and Endpoint Base URL are required.");
        return;
      }
      saveBtn.disabled = true;
      setErr("");
      void rpc
        .providersSaveCustom({
          sessionId,
          providerId: idInp.value.trim(),
          displayName: nameInp.value.trim() || idInp.value.trim(),
          baseUrl: normalizedUrl,
          apiKeyEnvVar: envInp.value.trim(),
          wireFormat: wfSel.value,
          defaultModel: pr?.defaultModel ?? "",
          ...(pr?.defaultContextLimit ? { defaultContextLimit: pr.defaultContextLimit } : {}),
          ...(wfSel.value === "anthropic" ? { workspaceId: wsInp.value.trim() } : {}),
          apiKey: keyInp.value.trim(),
          scope: "global",
          isNew: true,
        })
        .then(async (res) => {
          await workspace.notifyProvidersChanged();
          await onChanged();
          openConfigFor(res.providerId, "models");
        })
        .catch((e) => {
          saveBtn.disabled = false;
          setErr(formatError(e));
        });
    });

    footerEl.append(
      el("span", { className: "small text-secondary", text: "Models load on the next screen." }),
      el("div", { className: "d-flex gap-2" }, [
        btn("Cancel", "btn btn-sm btn-outline-secondary", () => dlg.close()),
        saveBtn,
      ]),
    );
  };

  renderStep1();
}
