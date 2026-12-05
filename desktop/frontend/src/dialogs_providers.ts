import { confirmAction } from "./confirm.ts";
import { btn, clearNode, el, formatError } from "./dom.ts";
import { rpc } from "./rpc.ts";
import type { ProviderItem, ProvidersListResult } from "./types.ts";
import type { WorkspaceController } from "./workspace.ts";

export function renderScopeBar(
  scope: "global" | "project",
  projectAvailable: boolean,
  onChange: (next: "global" | "project") => void,
): HTMLElement {
  if (!projectAvailable) {
    return el("div", {
      className: "small text-secondary mb-3",
      text: "Scope: Global (~/.sagittarius/settings.json — project scope unavailable here)",
    });
  }
  return el(
    "div",
    {
      className:
        "d-flex align-items-center justify-content-between bg-dark border border-secondary rounded px-3 py-2 mb-3",
    },
    [
      el("span", { className: "small text-secondary", text: "Target settings scope:" }),
      el(
        "div",
        { className: "btn-group btn-group-sm", attrs: { role: "group", "aria-label": "Settings scope" } },
        [
          btn(
            "Global",
            scope === "global" ? "btn btn-primary" : "btn btn-outline-secondary",
            () => onChange("global"),
          ),
          btn(
            "Project",
            scope === "project" ? "btn btn-primary" : "btn btn-outline-secondary",
            () => onChange("project"),
          ),
        ],
      ),
    ],
  );
}

export async function renderOnboardingBody(
  body: HTMLElement,
  sessionId: string,
  workspace: WorkspaceController,
  close: () => void,
): Promise<void> {
  clearNode(body);
  const provList = await rpc.providersList(sessionId);
  let selectedKind: "gemini" | "vertex" | "preset" | "custom" = "gemini";
  let selectedPresetId = provList.presets[0]?.id ?? "openrouter";

  const statusBox = el("div", { className: "mb-2" });
  const setErr = (m: string): void => {
    clearNode(statusBox);
    if (m) {
      statusBox.appendChild(el("div", { className: "alert alert-danger py-2 small", text: m }));
    }
  };

  const kindSelectId = "onb-kind-select";
  const kindSelect = el(
    "select",
    {
      id: kindSelectId,
      className: "form-select form-select-sm bg-dark text-light border-secondary mb-3",
    },
    [
      el("option", { text: "Google Gemini (API Key)", attrs: { value: "gemini" } }),
      el("option", {
        text: "Google Cloud Vertex AI / Gemini Enterprise",
        attrs: { value: "vertex" },
      }),
      ...provList.presets.map((p) =>
        el("option", {
          text: `${p.displayName} (${p.wireFormat})`,
          attrs: { value: `preset:${p.id}` },
        }),
      ),
      el("option", {
        text: "Custom / Local Endpoint (vLLM, llama-server, OpenAI-compatible)",
        attrs: { value: "custom" },
      }),
    ],
  );

  const dynamicFields = el("div", { className: "mb-3" });
  const modelStepWrap = el("div");

  const apiKeyInput = el("input", {
    id: "onb-apikey",
    className: "form-control form-control-sm bg-dark text-light border-secondary",
    attrs: { type: "password", placeholder: "Paste API key" },
  });
  const baseUrlInput = el("input", {
    id: "onb-baseurl",
    className: "form-control form-control-sm bg-dark text-light border-secondary",
    attrs: { type: "url", placeholder: "http://localhost:8000/v1" },
  });
  const projectInput = el("input", {
    id: "onb-gcp-project",
    className: "form-control form-control-sm bg-dark text-light border-secondary",
    attrs: { type: "text", placeholder: "my-gcp-project (optional if in SA key / env)" },
  });
  const saArea = el("textarea", {
    id: "onb-sa-json",
    className: "form-control form-control-sm bg-dark text-light border-secondary font-monospace",
    attrs: {
      rows: "4",
      placeholder:
        "Paste service-account JSON key, or leave blank to use Application Default Credentials (gcloud auth application-default login)",
    },
  });

  const refreshFields = (): void => {
    clearNode(dynamicFields);
    clearNode(modelStepWrap);
    const val = kindSelect.value;
    if (val === "gemini") {
      selectedKind = "gemini";
      dynamicFields.append(
        el("label", { className: "form-label small", text: "Gemini API Key", attrs: { for: "onb-apikey" } }),
        apiKeyInput,
      );
    } else if (val === "vertex") {
      selectedKind = "vertex";
      dynamicFields.append(
        el("label", { className: "form-label small", text: "Google Cloud Project ID", attrs: { for: "onb-gcp-project" } }),
        projectInput,
        el("label", { className: "form-label small mt-2", text: "Service Account Key JSON (optional with ADC)", attrs: { for: "onb-sa-json" } }),
        saArea,
      );
    } else if (val.startsWith("preset:")) {
      selectedKind = "preset";
      selectedPresetId = val.slice("preset:".length);
      const preset = provList.presets.find((p) => p.id === selectedPresetId);
      if (preset?.note) {
        dynamicFields.appendChild(
          el("div", { className: "text-info small mb-2", text: preset.note }),
        );
      }
      dynamicFields.append(
        el("label", { className: "form-label small", text: `${preset?.displayName ?? "Provider"} API Key`, attrs: { for: "onb-apikey" } }),
        apiKeyInput,
      );
    } else {
      selectedKind = "custom";
      dynamicFields.append(
        el("label", { className: "form-label small", text: "Endpoint Base URL", attrs: { for: "onb-baseurl" } }),
        baseUrlInput,
        el("label", { className: "form-label small mt-2", text: "API Key (use any token for local servers)", attrs: { for: "onb-apikey" } }),
        apiKeyInput,
      );
    }
  };
  kindSelect.addEventListener("change", refreshFields);
  refreshFields();

  const connectBtn = btn("Connect & Discover Models", "btn btn-sm btn-primary", () => {
    setErr("");
    connectBtn.disabled = true;
    void (async () => {
      try {
        const prep = await rpc.onboardingPrepare({
          sessionId,
          kind: selectedKind,
          presetId: selectedPresetId,
          apiKey: apiKeyInput.value,
          baseUrl: baseUrlInput.value,
          serviceAccountJson: saArea.value,
          project: projectInput.value,
        });

        let models: string[] = [];
        try {
          const disc = await rpc.providersDiscover(sessionId, prep.providerId);
          models = disc.models ?? [];
        } catch {
          // Allow manual model entry if endpoint lacks /models listing.
        }

        clearNode(modelStepWrap);
        const modelInputId = "onb-model-pick";
        const control =
          models.length > 0
            ? el(
                "select",
                {
                  id: modelInputId,
                  className: "form-select form-select-sm bg-dark text-light border-secondary mb-2",
                },
                models.map((m) => el("option", { text: m, attrs: { value: m } })),
              )
            : el("input", {
                id: modelInputId,
                className: "form-control form-control-sm bg-dark text-light border-secondary mb-2",
                attrs: { type: "text", placeholder: "Enter model ID (e.g. gemini-3.5-flash)" },
              });

        const finishBtn = btn("Finish Setup", "btn btn-sm btn-success", () => {
          const chosen = (control as HTMLInputElement | HTMLSelectElement).value.trim();
          if (!chosen) {
            setErr("Select or enter a model ID.");
            return;
          }
          void rpc
            .onboardingComplete({ sessionId, providerId: prep.providerId, model: chosen })
            .then((handle) => {
              workspace.applySessionHandleUpdate(handle, `Configured ${prep.providerId} / ${chosen}.`);
              close();
            })
            .catch((e) => setErr(formatError(e)));
        });

        modelStepWrap.append(
          el("hr", { className: "border-secondary" }),
          el("label", { className: "form-label small", text: "Choose Default Model", attrs: { for: modelInputId } }),
          control,
          finishBtn,
        );
      } catch (e) {
        setErr(formatError(e));
      } finally {
        connectBtn.disabled = false;
      }
    })();
  });

  body.append(
    statusBox,
    el("label", { className: "form-label small", text: "Provider Type", attrs: { for: kindSelectId } }),
    kindSelect,
    dynamicFields,
    connectBtn,
    modelStepWrap,
  );
}

export async function renderProvidersBody(
  body: HTMLElement,
  sessionId: string,
  workspace: WorkspaceController,
): Promise<void> {
  let scope: "global" | "project" = "global";
  let selectedProviderId = "";

  const reload = async (flash = "", isErr = false): Promise<void> => {
    clearNode(body);
    let data: ProvidersListResult;
    try {
      data = await rpc.providersList(sessionId);
    } catch (e) {
      body.appendChild(el("div", { className: "alert alert-danger small", text: formatError(e) }));
      return;
    }
    if (!data.projectAvailable) scope = "global";
    if (!selectedProviderId) {
      selectedProviderId = data.activeProviderId || data.providers[0]?.id || "";
    }

    if (flash) {
      body.appendChild(
        el("div", {
          className: isErr ? "alert alert-danger py-2 small" : "alert alert-info py-2 small",
          text: flash,
        }),
      );
    }

    body.appendChild(
      renderScopeBar(scope, data.projectAvailable, (next) => {
        scope = next;
        void reload();
      }),
    );

    const listGroup = el("div", { className: "list-group mb-3" });
    for (const p of data.providers) {
      const row = el(
        "div",
        {
          className:
            "list-group-item bg-dark text-light border-secondary d-flex flex-wrap align-items-center justify-content-between gap-2",
        },
        [
          el("div", undefined, [
            el("span", { className: "fw-semibold me-2", text: p.displayName }),
            el("code", { className: "small text-info me-2", text: p.displayId }),
            el("span", { className: "badge text-bg-secondary me-1", text: p.wireFormat }),
            ...(p.isActive
              ? [el("span", { className: "badge text-bg-success", text: "Active" })]
              : []),
            ...(p.currentModel
              ? [el("span", { className: "small text-secondary ms-2 font-monospace", text: p.currentModel })]
              : []),
          ]),
          el("div", { className: "d-flex gap-1" }, [
            ...(!p.isActive
              ? [
                  btn("Use", "btn btn-sm btn-outline-success", () => {
                    void rpc
                      .providersSwitch({ sessionId, providerId: p.id, scope })
                      .then(() => workspace.refreshActiveSessionSnapshot())
                      .then(() => reload(`Switched active provider to ${p.displayName}.`))
                      .catch((e) => reload(formatError(e), true));
                  }),
                ]
              : []),
            btn(
              selectedProviderId === p.id ? "Editing" : "Configure",
              selectedProviderId === p.id ? "btn btn-sm btn-primary" : "btn btn-sm btn-outline-light",
              () => {
                selectedProviderId = p.id;
                void reload();
              },
            ),
            ...(p.isCustom
              ? [
                  btn("Delete", "btn btn-sm btn-outline-danger", () => {
                    void rpc
                      .providersRemoveCustom(sessionId, p.id)
                      .then(() => {
                        if (selectedProviderId === p.id) selectedProviderId = "";
                        return reload(`Removed ${p.id}.`);
                      })
                      .catch((e) => reload(formatError(e), true));
                  }),
                ]
              : []),
          ]),
        ],
      );
      listGroup.appendChild(row);
    }
    body.appendChild(listGroup);

    const target = data.providers.find((p) => p.id === selectedProviderId);
    if (target) {
      body.appendChild(buildProviderDetailSection(sessionId, target, scope, reload));
    }

    body.appendChild(buildAddProviderSection(sessionId, data, reload));
  };

  await reload();
}

function buildProviderDetailSection(
  sessionId: string,
  p: ProviderItem,
  scope: "global" | "project",
  reload: (flash?: string, isErr?: boolean) => Promise<void>,
): HTMLElement {
  const sec = el("section", {
    className: "border border-secondary rounded p-3 mb-3 bg-dark",
  });
  sec.appendChild(
    el("h3", { className: "h6 fw-semibold mb-3", text: `Configure ${p.displayName} (${p.id})` }),
  );

  // Credentials row (always global).
  if (p.id === "gemini-vertex") {
    const saId = `sa-${p.id}`;
    const saInput = el("textarea", {
      id: saId,
      className: "form-control form-control-sm bg-black text-light border-secondary font-monospace mb-2",
      attrs: { rows: "3", placeholder: "Paste Vertex service-account JSON (stored in keychain/encrypted file)" },
    });
    sec.append(
      el("label", { className: "form-label small", text: "Service Account Key JSON (Global credential)", attrs: { for: saId } }),
      saInput,
      el("div", { className: "d-flex flex-wrap gap-2 mb-3" }, [
        btn("Save SA Key", "btn btn-sm btn-outline-info", () => {
          void rpc
            .providersSecret({ sessionId, providerId: p.id, kind: "serviceAccount", value: saInput.value })
            .then((r) => reload(r.info || "Saved service-account key."))
            .catch((e) => reload(formatError(e), true));
        }),
        btn("Clear SA Key (use ADC/file)", "btn btn-sm btn-outline-secondary", () => {
          void rpc
            .providersSecret({ sessionId, providerId: p.id, kind: "serviceAccount", clear: true })
            .then(() => reload("Cleared stored service-account key."))
            .catch((e) => reload(formatError(e), true));
        }),
        btn("Test Vertex Connection", "btn btn-sm btn-outline-success", () => {
          void rpc
            .providersTest(sessionId, p.id)
            .then((r) => reload(r.summary))
            .catch((e) => reload(formatError(e), true));
        }),
      ]),
    );
  } else {
    const keyId = `key-${p.id}`;
    const keyInput = el("input", {
      id: keyId,
      className: "form-control form-control-sm bg-black text-light border-secondary",
      attrs: { type: "password", placeholder: "Enter new API key (write-only, global keychain)" },
    });
    sec.append(
      el("label", { className: "form-label small", text: "API Key (Global credential)", attrs: { for: keyId } }),
      el("div", { className: "d-flex gap-2 mb-3" }, [
        keyInput,
        btn("Save Key", "btn btn-sm btn-outline-info", () => {
          // The daemon rejects blank keys; check here too so an empty click
          // gives an immediate hint instead of a round-trip error.
          const value = keyInput.value.trim();
          if (value === "") {
            void reload("Enter an API key first. Use Clear Key to remove the stored one.", true);
            return;
          }
          void rpc
            .providersSecret({ sessionId, providerId: p.id, kind: "apiKey", value })
            .then(() => reload(`Saved API key for ${p.displayName}.`))
            .catch((e) => reload(formatError(e), true));
        }),
        btn("Clear Key", "btn btn-sm btn-outline-danger", () => {
          void confirmAction({
            title: "Clear API key",
            body: `Remove the stored API key for ${p.displayName}? An environment variable, if set, still applies.`,
            confirmLabel: "Clear Key",
            danger: true,
          }).then((ok) => {
            if (!ok) return;
            return rpc
              .providersSecret({ sessionId, providerId: p.id, kind: "apiKey", clear: true })
              .then(() => reload(`Cleared stored API key for ${p.displayName}.`))
              .catch((e) => reload(formatError(e), true));
          });
        }),
      ]),
    );
  }

  // Instance settings rows.
  const scopedVals = scope === "project" ? p.projectSettings ?? {} : p.globalSettings ?? {};
  const effVals = p.effectiveSettings ?? {};
  const keys = p.validSettingKeys ?? [];
  for (const k of keys) {
    const inputId = `ps-${p.id}-${k}`;
    const inp = el("input", {
      id: inputId,
      className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
      attrs: {
        type: "text",
        value: scopedVals[k] ?? "",
        placeholder: effVals[k] ? `effective: ${effVals[k]}` : "(default)",
      },
    });
    sec.appendChild(
      el("div", { className: "row g-2 align-items-center mb-2" }, [
        el("div", { className: "col-4" }, [
          el("label", { className: "col-form-label col-form-label-sm font-monospace", text: k, attrs: { for: inputId } }),
        ]),
        el("div", { className: "col-5" }, [inp]),
        el("div", { className: "col-3 d-flex gap-1" }, [
          btn("Set", "btn btn-sm btn-outline-light", () => {
            void rpc
              .providersSetting({ sessionId, providerId: p.id, scope, key: k, value: inp.value })
              .then(() => reload(`Updated ${k}.`))
              .catch((e) => reload(formatError(e), true));
          }),
          btn("Clear", "btn btn-sm btn-outline-secondary", () => {
            void rpc
              .providersSetting({ sessionId, providerId: p.id, scope, key: k, clear: true })
              .then(() => reload(`Cleared ${k}.`))
              .catch((e) => reload(formatError(e), true));
          }),
        ]),
      ]),
    );
  }

  if (keys.length > 0) {
    sec.appendChild(
      el("div", { className: "mb-2" }, [
        btn("Reset Settings to Defaults", "btn btn-sm btn-outline-warning", () => {
          void confirmAction({
            title: "Reset provider settings",
            body: `Clear every ${scope} setting override for ${p.displayName}? The model and API key are kept.`,
            confirmLabel: "Reset",
            danger: true,
          }).then((ok) => {
            if (!ok) return;
            return rpc
              .providersSetting({ sessionId, providerId: p.id, scope, resetAll: true })
              .then(() => reload("Provider settings reset to defaults (model and API key kept)."))
              .catch((e) => reload(formatError(e), true));
          });
        }),
      ]),
    );
  }

  // Model discovery & curation box.
  const curateWrap = el("div", { className: "mt-3 pt-2 border-top border-secondary" });
  const discBtn = btn("Discover & Curate Models", "btn btn-sm btn-outline-info", () => {
    discBtn.disabled = true;
    void rpc
      .providersDiscover(sessionId, p.id)
      .then((disc) => {
        clearNode(curateWrap);
        const curSet = new Set(
          disc.activeModels && disc.activeModels.length > 0 ? disc.activeModels : disc.models,
        );
        const checks = new Map<string, HTMLInputElement>();
        const listEl = el("div", {
          className: "border border-secondary rounded p-2 my-2",
        });
        for (const m of disc.models) {
          const cid = `cur-${p.id}-${m}`;
          const cb = el("input", {
            id: cid,
            className: "form-check-input me-2",
            attrs: { type: "checkbox" },
          });
          cb.checked = curSet.has(m);
          checks.set(m, cb);
          listEl.appendChild(
            el("div", { className: "form-check" }, [
              cb,
              el("label", { className: "form-check-label small font-monospace", text: m, attrs: { for: cid } }),
            ]),
          );
        }
        curateWrap.append(
          el("div", { className: "d-flex gap-2" }, [
            btn("Select All", "btn btn-sm btn-outline-secondary", () => {
              checks.forEach((c) => {
                c.checked = true;
              });
            }),
            btn("Save Active Models", "btn btn-sm btn-success", () => {
              const chosen = Array.from(checks.entries())
                .filter(([, c]) => c.checked)
                .map(([m]) => m);
              void rpc
                .providersCurate({ sessionId, providerId: p.id, scope, models: chosen })
                .then(() => reload(`Saved ${chosen.length} active model(s) for ${p.displayName}.`))
                .catch((e) => reload(formatError(e), true));
            }),
          ]),
          listEl,
        );
      })
      .catch((e) => reload(formatError(e), true))
      .finally(() => {
        discBtn.disabled = false;
      });
  });
  curateWrap.appendChild(discBtn);
  sec.appendChild(curateWrap);
  return sec;
}

function buildAddProviderSection(
  sessionId: string,
  data: ProvidersListResult,
  reload: (flash?: string, isErr?: boolean) => Promise<void>,
): HTMLElement {
  const details = el("details", { className: "border border-secondary rounded p-3 bg-dark" });
  details.appendChild(el("summary", { className: "fw-semibold", text: "Add Custom or Preset Provider (Global)" }));

  const tmplId = "add-prov-tmpl";
  const tmplSelect = el(
    "select",
    { id: tmplId, className: "form-select form-select-sm bg-black text-light border-secondary mb-2" },
    [
      el("option", { text: "Custom Endpoint", attrs: { value: "" } }),
      ...data.presets.map((pr) =>
        el("option", { text: `${pr.displayName} (${pr.wireFormat})`, attrs: { value: pr.id } }),
      ),
    ],
  );
  const idInp = el("input", {
    id: "add-prov-id",
    className: "form-control form-control-sm bg-black text-light border-secondary mb-2 font-monospace",
    attrs: { type: "text", placeholder: "Provider ID (optional — auto-generated from URL)" },
  });
  const nameInp = el("input", {
    id: "add-prov-name",
    className: "form-control form-control-sm bg-black text-light border-secondary mb-2",
    attrs: { type: "text", placeholder: "Display Name (e.g. Local vLLM)" },
  });
  const urlInp = el("input", {
    id: "add-prov-url",
    className: "form-control form-control-sm bg-black text-light border-secondary mb-2 font-monospace",
    attrs: { type: "url", placeholder: "Base URL (e.g. http://localhost:8000/v1)" },
  });
  const wfSelect = el(
    "select",
    { id: "add-prov-wf", className: "form-select form-select-sm bg-black text-light border-secondary mb-2" },
    [
      el("option", { text: "openai-chat", attrs: { value: "openai-chat" } }),
      el("option", { text: "openai-responses", attrs: { value: "openai-responses" } }),
      el("option", { text: "anthropic", attrs: { value: "anthropic" } }),
    ],
  );
  const modelInp = el("input", {
    id: "add-prov-model",
    className: "form-control form-control-sm bg-black text-light border-secondary mb-2 font-monospace",
    attrs: { type: "text", placeholder: "Default Model (optional)" },
  });
  const envInp = el("input", {
    id: "add-prov-env",
    className: "form-control form-control-sm bg-black text-light border-secondary mb-2 font-monospace",
    attrs: { type: "text", placeholder: "API key env var (optional, e.g. OPENROUTER_API_KEY)" },
  });
  const ctxInp = el("input", {
    id: "add-prov-ctx",
    className: "form-control form-control-sm bg-black text-light border-secondary mb-2 font-monospace",
    attrs: { type: "number", min: "0", step: "1024", placeholder: "Default context limit in tokens (optional)" },
  });
  const keyInp = el("input", {
    id: "add-prov-key",
    className: "form-control form-control-sm bg-black text-light border-secondary mb-2",
    attrs: { type: "password", placeholder: "API Key (optional)" },
  });

  tmplSelect.addEventListener("change", () => {
    const pr = data.presets.find((x) => x.id === tmplSelect.value);
    if (pr) {
      idInp.value = pr.id;
      nameInp.value = pr.displayName;
      urlInp.value = pr.baseUrl;
      wfSelect.value = pr.wireFormat;
      modelInp.value = pr.defaultModel ?? "";
      envInp.value = pr.apiKeyEnvVar ?? "";
      ctxInp.value = pr.defaultContextLimit ? String(pr.defaultContextLimit) : "";
    }
  });

  details.append(
    el("div", { className: "mt-3" }, [
      el("label", { className: "form-label small", text: "Preset Template", attrs: { for: tmplId } }),
      tmplSelect,
      el("label", { className: "form-label small", text: "Provider ID", attrs: { for: "add-prov-id" } }),
      idInp,
      el("label", { className: "form-label small", text: "Display Name", attrs: { for: "add-prov-name" } }),
      nameInp,
      el("label", { className: "form-label small", text: "Endpoint Base URL", attrs: { for: "add-prov-url" } }),
      urlInp,
      el("label", { className: "form-label small", text: "Wire Format", attrs: { for: "add-prov-wf" } }),
      wfSelect,
      el("label", { className: "form-label small", text: "Default Model", attrs: { for: "add-prov-model" } }),
      modelInp,
      el("label", { className: "form-label small", text: "API Key Env Var", attrs: { for: "add-prov-env" } }),
      envInp,
      el("label", { className: "form-label small", text: "Default Context Limit", attrs: { for: "add-prov-ctx" } }),
      ctxInp,
      el("label", { className: "form-label small", text: "API Key", attrs: { for: "add-prov-key" } }),
      keyInp,
      btn("Add Provider", "btn btn-sm btn-primary", () => {
        const ctxRaw = ctxInp.value.trim();
        const ctxLimit = ctxRaw === "" ? 0 : Number(ctxRaw);
        if (!Number.isInteger(ctxLimit) || ctxLimit < 0) {
          void reload("Default context limit must be a whole number of tokens.", true);
          return;
        }
        void rpc
          .providersSaveCustom({
            sessionId,
            providerId: idInp.value,
            displayName: nameInp.value || "Custom",
            baseUrl: urlInp.value,
            apiKeyEnvVar: envInp.value.trim(),
            wireFormat: wfSelect.value,
            defaultModel: modelInp.value,
            ...(ctxLimit > 0 ? { defaultContextLimit: ctxLimit } : {}),
            apiKey: keyInp.value,
            isNew: true,
          })
          .then((res) => reload(`Added provider ${res.providerId}.`))
          .catch((e) => reload(formatError(e), true));
      }),
    ]),
  );
  return details;
}
