import { confirmAction } from "./confirm.ts";
import { btn, clearNode, el, formatError } from "./dom.ts";
import {
  addCustomModelId,
  computeCuratorView,
  mergeCatalogAndActive,
  normalizeProviderBaseUrl,
  selectModels,
  toggleChecked,
  unselectModels,
  validateCuratorSave,
  type CuratorFilterTab,
  type CuratorScope,
} from "./model_curator_model.ts";
import { rpc } from "./rpc.ts";
import type { ProviderItem, ProvidersListResult, SystemPromptPresetItem } from "./types.ts";
import { openEnterpriseHowToModal, openVertexHowToModal } from "./vertex_howto.ts";
import type { WorkspaceController } from "./workspace.ts";

export const GLOBAL_ONLY_PROVIDER_KEYS: ReadonlySet<string> = new Set([
  "baseUrl",
  "wireFormat",
  "workspaceId",
  "project",
  "location",
  "engine",
  "assistant",
  "collection",
  "credentialsFile",
]);

const GEMINI_BUILTIN_DEFAULT_MODEL = "gemini-2.5-pro";
const VERTEX_BUILTIN_DEFAULT_MODEL = "gemini-3.5-flash";
const ENTERPRISE_BUILTIN_DEFAULT_MODEL = "default";
const OPENROUTER_GOOGLE_ROUTE_NOTE =
  "Note: google/* routes here are OpenRouter endpoints, not native Gemini.";
const MAX_VENDOR_QUICK_CHIPS = 10;

export interface ProviderSettingMeta {
  label?: string;
  placeholder?: string;
  defaultOptionLabel?: string;
  hint?: string;
}

const ENTERPRISE_SETTING_META: Readonly<Record<string, ProviderSettingMeta>> = {
  project: {
    label: "GCP Project ID",
    placeholder: "my-gcp-project",
    hint: "Google Cloud project ID for Discovery Engine and quota.",
  },
  location: {
    label: "Location",
    placeholder: "global, us, or eu",
    hint: "Discovery Engine multi-region: global (default), us, or eu.",
  },
  engine: {
    label: "App / Engine ID",
    placeholder: "Gemini Enterprise App / Engine ID",
    hint: "Required. Find in Cloud Console -> Gemini Enterprise (Agentspace) -> Apps.",
  },
  assistant: {
    label: "Assistant ID",
    placeholder: "default_assistant",
    hint: "Defaults to default_assistant when unset.",
  },
  collection: {
    label: "Collection ID",
    placeholder: "default_collection",
    hint: "Defaults to default_collection when unset.",
  },
  credentialsFile: {
    label: "User Credentials File",
    placeholder: "Optional authorized_user / external_account JSON path",
    hint: "Leave blank to use gcloud auth application-default login. Service accounts are rejected.",
  },
  enableTools: {
    label: "Enable Local Tools",
    defaultOptionLabel: "(default: false)",
    hint: "Default false = grounded enterprise chat; true = prompt-driven local tools shim.",
  },
  timeout: {
    label: "Turn Timeout",
    placeholder: "Seconds, e.g. 300 (0 = disabled)",
    hint: "Whole seconds for a full turn request (0 disables the limit).",
  },
  firstTokenTimeout: {
    label: "First Token Timeout",
    placeholder: "Seconds, e.g. 300 (default: 300, 0 = disabled)",
    hint: "Whole seconds to wait for the first streamed token (default 300, 0 disables the limit).",
  },
};

/**
 * Returns human-friendly label, placeholder, and helper text metadata for a
 * provider setting row so enterprise fields are self-explanatory.
 */
export function describeProviderSetting(providerId: string, key: string): ProviderSettingMeta {
  if (providerId === "gemini-enterprise") {
    return ENTERPRISE_SETTING_META[key] ?? {};
  }
  return {};
}

export type EnterpriseAuthStatusLabel =
  | "ADC detected"
  | "Credentials file"
  | "Run gcloud auth application-default login";

export interface EnterpriseAuthStatusView {
  label: EnterpriseAuthStatusLabel;
  badgeClass: string;
  detail: string;
}

type EnterpriseCredentialStatus = "adc" | "file" | "missing";

const ENTERPRISE_AUTH_FAILURE_RE =
  /application-default login|credentials|unauthenticated|oauth|invalid_grant|service account|401/i;

function assertNever(value: never): never {
  throw new Error(`Unhandled enterprise credential status: ${String(value)}`);
}

function normalizeEnterpriseCredentialStatus(
  backendHint: string,
  credFile: string,
): EnterpriseCredentialStatus {
  switch (backendHint.trim().toLowerCase()) {
    case "adc":
      return "adc";
    case "file":
      return "file";
    case "missing":
      return "missing";
    default:
      return credFile !== "" ? "file" : "missing";
  }
}

function buildOfflineEnterpriseAuthView(status: EnterpriseCredentialStatus): EnterpriseAuthStatusView {
  switch (status) {
    case "adc":
      return {
        label: "ADC detected",
        badgeClass: "badge text-bg-success",
        detail:
          "Application Default Credentials detected locally (gcloud auth application-default login). Click Test Gemini Enterprise Connection to verify your seat license and Engine ID.",
      };
    case "file":
      return {
        label: "Credentials file",
        badgeClass: "badge text-bg-success",
        detail:
          "Using configured human OAuth or Workforce Identity user credentials file. Click Test Gemini Enterprise Connection to verify.",
      };
    case "missing":
      return {
        label: "Run gcloud auth application-default login",
        badgeClass: "badge text-bg-warning",
        detail:
          "No local Application Default Credentials found. Sign in with gcloud auth application-default login as your licensed user.",
      };
    default:
      return assertNever(status);
  }
}

/**
 * Resolves the Human OAuth / ADC credential status pill and explanation for
 * the Gemini Enterprise provider card from saved settings, daemon hints, or
 * the latest live connection test result.
 */
export function resolveEnterpriseAuthStatus(
  p: ProviderItem,
  testResult?: { ok: boolean; message: string },
): EnterpriseAuthStatusView {
  const credFile = (
    p.globalSettings?.["credentialsFile"] ??
    p.effectiveSettings?.["credentialsFile"] ??
    ""
  ).trim();
  const backendHint =
    p.credentialStatus ??
    p.effectiveSettings?.["credentialStatus"] ??
    p.effectiveSettings?.["authStatus"] ??
    "";

  const offlineStatus = normalizeEnterpriseCredentialStatus(backendHint, credFile);
  const offlineView = buildOfflineEnterpriseAuthView(offlineStatus);

  if (testResult) {
    if (testResult.ok) {
      const lower = testResult.message.toLowerCase();
      if (lower.includes("credentials file") || offlineStatus === "file" || credFile !== "") {
        return {
          label: "Credentials file",
          badgeClass: "badge text-bg-success",
          detail: testResult.message,
        };
      }
      return {
        label: "ADC detected",
        badgeClass: "badge text-bg-success",
        detail: testResult.message,
      };
    }

    if (offlineStatus === "missing" || ENTERPRISE_AUTH_FAILURE_RE.test(testResult.message)) {
      return {
        label: "Run gcloud auth application-default login",
        badgeClass: "badge text-bg-warning",
        detail: testResult.message,
      };
    }

    return offlineView;
  }

  return offlineView;
}

/**
 * Pure helper computing the initial checked set for model curation:
 * - If the provider already has a curated activeModels list, check those.
 * - Otherwise check only currentModel (if present), matching TUI initChecked
 *   so large aggregators (e.g. OpenRouter with 300+ models) are never mass-checked.
 */
export function seedCuratedModels(
  discovered: readonly string[],
  activeModels?: readonly string[],
  currentModel?: string,
): Set<string> {
  if (activeModels && activeModels.length > 0) {
    return new Set(activeModels);
  }
  const cur = (currentModel ?? "").trim();
  if (cur && discovered.includes(cur)) {
    return new Set([cur]);
  }
  return new Set<string>();
}

/**
 * Resolves the global-scope curated model list for a provider without letting
 * project-only overrides leak into `global` scope via merged `activeModels`.
 */
export function resolveGlobalActiveModels(p: ProviderItem): string[] {
  if (p.globalActiveModels && p.globalActiveModels.length > 0) {
    return [...p.globalActiveModels];
  }
  if ((p.projectActiveModels?.length ?? 0) > 0) {
    return [];
  }
  return p.activeModels ? [...p.activeModels] : [];
}

export function resolveScopedActiveModels(
  p: ProviderItem,
  scope: CuratorScope,
): { activeList: readonly string[]; hasProjectOverride: boolean } {
  const globalList = resolveGlobalActiveModels(p);
  if (scope === "project") {
    const hasProjectOverride = Boolean(p.projectActiveModels && p.projectActiveModels.length > 0);
    return {
      activeList: hasProjectOverride && p.projectActiveModels ? p.projectActiveModels : globalList,
      hasProjectOverride,
    };
  }
  return {
    activeList: globalList,
    hasProjectOverride: false,
  };
}

function shouldAutoDiscoverProvider(p: ProviderItem, forceDiscover: boolean): boolean {
  if (forceDiscover) return true;
  if (p.isCustom) {
    const baseUrl = (p.customDef?.baseUrl ?? p.effectiveSettings?.["baseUrl"] ?? "").trim();
    return baseUrl !== "";
  }
  return true;
}

interface SettingPlaceholderContext {
  scope: CuratorScope;
  globalVals: Record<string, string>;
  effVals: Record<string, string>;
  meta: ProviderSettingMeta;
}

function settingPlaceholderHint(key: string, ctx: SettingPlaceholderContext): string {
  const globalVal = ctx.globalVals[key];
  if (ctx.scope === "project" && globalVal !== undefined && globalVal !== "") {
    return `(global: ${globalVal})`;
  }
  if (ctx.meta.defaultOptionLabel) {
    return ctx.meta.defaultOptionLabel;
  }
  if (ctx.meta.placeholder) {
    return ctx.meta.placeholder;
  }
  const effVal = ctx.effVals[key];
  if (effVal !== undefined && effVal !== "") {
    return `(default: ${effVal})`;
  }
  return "(default)";
}

function selectTopVendorPrefixes(
  catalog: readonly string[],
  vendorPrefixes: readonly string[],
): string[] {
  if (vendorPrefixes.length <= MAX_VENDOR_QUICK_CHIPS) {
    return [...vendorPrefixes];
  }
  const counts = new Map<string, number>();
  for (const modelId of catalog) {
    const slashIdx = modelId.indexOf("/");
    if (slashIdx > 0) {
      const prefix = modelId.slice(0, slashIdx).trim();
      counts.set(prefix, (counts.get(prefix) ?? 0) + 1);
    }
  }
  return [...vendorPrefixes]
    .sort((a, b) => {
      const diff = (counts.get(b) ?? 0) - (counts.get(a) ?? 0);
      if (diff !== 0) return diff;
      return a.localeCompare(b);
    })
    .slice(0, MAX_VENDOR_QUICK_CHIPS);
}

function activeVendorFromQuery(query: string, vendorPrefixes: readonly string[]): string {
  const tokens = query
    .trim()
    .toLowerCase()
    .split(/\s+/)
    .filter((t) => t.length > 0);
  for (const vendor of vendorPrefixes) {
    if (tokens.includes(`${vendor.toLowerCase()}/`)) {
      return vendor;
    }
  }
  return "";
}

function applyVendorChipToQuery(
  query: string,
  vendor: string,
  vendorPrefixes: readonly string[],
): string {
  const knownTokens = new Set(vendorPrefixes.map((v) => `${v.toLowerCase()}/`));
  const rawTokens = query
    .trim()
    .split(/\s+/)
    .filter((t) => t.length > 0);
  const currentActive = activeVendorFromQuery(query, vendorPrefixes);
  const remaining = rawTokens.filter((t) => !knownTokens.has(t.toLowerCase()));

  if (vendor === "" || currentActive.toLowerCase() === vendor.toLowerCase()) {
    return remaining.join(" ");
  }
  return [`${vendor}/`, ...remaining].join(" ");
}

export function renderScopeBar(
  scope: "global" | "project",
  projectAvailable: boolean,
  onChange: (next: "global" | "project") => void,
): HTMLElement {
  if (!projectAvailable) {
    return el("div", {
      className: "small text-secondary mb-3",
      text: "Scope: Global (~/.sagittarius/settings.json; project scope unavailable here)",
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
  let selectedKind: "gemini" | "vertex" | "enterprise" | "preset" | "custom" = "gemini";
  let selectedPresetId = provList.presets[0]?.id ?? "openrouter";

  const statusBox = el("div", { className: "mb-2" });
  const setErr = (m: string): void => {
    clearNode(statusBox);
    if (m) {
      statusBox.appendChild(el("div", { className: "alert alert-danger py-2 small", text: m }));
    }
  };

  const resolveOnboardingDefaultModel = (): string => {
    switch (selectedKind) {
      case "gemini": {
        const builtin = provList.providers.find((x) => x.id === "gemini-apikey");
        return (builtin?.currentModel ?? builtin?.model ?? GEMINI_BUILTIN_DEFAULT_MODEL).trim();
      }
      case "vertex": {
        const builtin = provList.providers.find((x) => x.id === "gemini-vertex");
        return (builtin?.currentModel ?? builtin?.model ?? VERTEX_BUILTIN_DEFAULT_MODEL).trim();
      }
      case "enterprise": {
        const builtin = provList.providers.find((x) => x.id === "gemini-enterprise");
        return (builtin?.currentModel ?? builtin?.model ?? ENTERPRISE_BUILTIN_DEFAULT_MODEL).trim();
      }
      case "preset": {
        const preset = provList.presets.find((p) => p.id === selectedPresetId);
        return (preset?.defaultModel ?? "").trim();
      }
      case "custom":
        return "";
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
        text: "Google Cloud Vertex AI (pay-as-you-go)",
        attrs: { value: "vertex" },
      }),
      el("option", {
        text: "Google Gemini Enterprise (Standard / Plus license)",
        attrs: { value: "enterprise" },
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
    className: "form-control form-control-sm bg-dark text-light border-secondary font-monospace",
    attrs: { type: "text", placeholder: "localhost:8000/v1 or http://127.0.0.1:11434/v1" },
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

  const existingEnterprise = provList.providers.find((x) => x.id === "gemini-enterprise");
  const enterpriseProjectInput = el("input", {
    id: "onb-ent-project",
    className: "form-control form-control-sm bg-dark text-light border-secondary font-monospace",
    attrs: {
      type: "text",
      value:
        existingEnterprise?.globalSettings?.["project"] ??
        existingEnterprise?.effectiveSettings?.["project"] ??
        "",
      placeholder: "my-gcp-project",
    },
  });
  const enterpriseLocationListId = "onb-ent-location-list";
  const enterpriseLocationDatalist = el(
    "datalist",
    { id: enterpriseLocationListId },
    ["global", "us", "eu"].map((loc) => el("option", { attrs: { value: loc } })),
  );
  const enterpriseLocationInput = el("input", {
    id: "onb-ent-location",
    className: "form-control form-control-sm bg-dark text-light border-secondary font-monospace",
    attrs: {
      type: "text",
      value:
        existingEnterprise?.globalSettings?.["location"] ??
        existingEnterprise?.effectiveSettings?.["location"] ??
        "global",
      placeholder: "global, us, or eu",
      list: enterpriseLocationListId,
    },
  });
  const enterpriseEngineInput = el("input", {
    id: "onb-ent-engine",
    className: "form-control form-control-sm bg-dark text-light border-secondary font-monospace",
    attrs: {
      type: "text",
      value:
        existingEnterprise?.globalSettings?.["engine"] ??
        existingEnterprise?.effectiveSettings?.["engine"] ??
        "",
      placeholder: "Gemini Enterprise App / Engine ID (required)",
    },
  });

  const refreshFields = (): void => {
    setErr("");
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
        el("div", { className: "d-flex align-items-center justify-content-between mb-1" }, [
          el("label", { className: "form-label small mb-0", text: "Google Cloud Project ID", attrs: { for: "onb-gcp-project" } }),
          btn("How To", "btn btn-sm btn-outline-info py-0 px-2", () => {
            openVertexHowToModal(projectInput.value);
          }),
        ]),
        projectInput,
        el("label", { className: "form-label small mt-2", text: "Service Account Key JSON (optional with ADC)", attrs: { for: "onb-sa-json" } }),
        saArea,
      );
    } else if (val === "enterprise") {
      selectedKind = "enterprise";
      dynamicFields.append(
        el("div", {
          className: "text-info small mb-2",
          text: "Authenticates with your human Google account via gcloud auth application-default login (no API key or service account).",
        }),
        el("div", { className: "d-flex align-items-center justify-content-between mb-1" }, [
          el("label", {
            className: "form-label small mb-0",
            text: "GCP Project ID",
            attrs: { for: "onb-ent-project" },
          }),
          btn("How To", "btn btn-sm btn-outline-info py-0 px-2", () => {
            openEnterpriseHowToModal(enterpriseProjectInput.value, enterpriseEngineInput.value);
          }),
        ]),
        enterpriseProjectInput,
        el("label", {
          className: "form-label small mt-2",
          text: "Location (global, us, or eu)",
          attrs: { for: "onb-ent-location" },
        }),
        enterpriseLocationInput,
        enterpriseLocationDatalist,
        el("label", {
          className: "form-label small mt-2",
          text: "App / Engine ID (required)",
          attrs: { for: "onb-ent-engine" },
        }),
        enterpriseEngineInput,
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
        el("label", { className: "form-label small mt-2", text: "API Key (optional for local servers)", attrs: { for: "onb-apikey" } }),
        apiKeyInput,
      );
    }
  };
  kindSelect.addEventListener("change", refreshFields);
  refreshFields();

  const connectBtn = btn("Connect & Discover Models", "btn btn-sm btn-primary", () => {
    setErr("");
    if (selectedKind === "enterprise" && enterpriseEngineInput.value.trim() === "") {
      setErr("Enter your Gemini Enterprise App / Engine ID.");
      return;
    }
    connectBtn.disabled = true;
    void (async () => {
      try {
        let normalizedBaseUrl = baseUrlInput.value;
        if (selectedKind === "custom") {
          normalizedBaseUrl = normalizeProviderBaseUrl(baseUrlInput.value);
          baseUrlInput.value = normalizedBaseUrl;
        }

        const prep =
          selectedKind === "enterprise"
            ? await rpc.onboardingPrepare({
                sessionId,
                kind: "enterprise",
                project: enterpriseProjectInput.value.trim(),
                location: enterpriseLocationInput.value.trim() || "global",
                engine: enterpriseEngineInput.value.trim(),
              })
            : await rpc.onboardingPrepare({
                sessionId,
                kind: selectedKind,
                presetId: selectedPresetId,
                apiKey: apiKeyInput.value,
                baseUrl: normalizedBaseUrl,
                serviceAccountJson: saArea.value,
                project: projectInput.value,
              });

        let models: string[] = [];
        let discoverErr = "";
        try {
          const disc = await rpc.providersDiscover(sessionId, prep.providerId);
          models = disc.models ?? [];
        } catch (err) {
          discoverErr = formatError(err);
        }

        clearNode(modelStepWrap);
        modelStepWrap.appendChild(el("hr", { className: "border-secondary" }));

        if (discoverErr) {
          modelStepWrap.appendChild(
            el("div", {
              className: "alert alert-warning py-2 small mb-2",
              text: `Model discovery failed: ${discoverErr}. Check your credentials or endpoint above, or enter a model ID manually below.`,
            }),
          );
        }

        const fallbackDefault = resolveOnboardingDefaultModel();
        const modelSelectId = "onb-model-pick";
        const customModelId = "onb-model-custom";

        if (models.length > 0) {
          let useCustomInput = false;
          const modelLabel = el("label", {
            className: "form-label small mb-0",
            text: "Choose Default Model",
            attrs: { for: modelSelectId },
          });
          const modelSelect = el(
            "select",
            {
              id: modelSelectId,
              className: "form-select form-select-sm bg-dark text-light border-secondary mb-2",
            },
            models.map((m) => el("option", { text: m, attrs: { value: m } })),
          );
          if (fallbackDefault && models.includes(fallbackDefault)) {
            modelSelect.value = fallbackDefault;
          }

          const customModelInput = el("input", {
            id: customModelId,
            className: "form-control form-control-sm bg-dark text-light border-secondary font-monospace mb-2",
            attrs: {
              type: "text",
              value: fallbackDefault,
              placeholder: fallbackDefault || "Enter custom or preview model ID",
            },
          });
          customModelInput.value = fallbackDefault;
          customModelInput.hidden = true;

          const toggleCustomBtn = btn(
            "Enter custom model ID instead",
            "btn btn-sm btn-outline-secondary py-0 px-2",
            () => {
              useCustomInput = !useCustomInput;
              modelSelect.hidden = useCustomInput;
              customModelInput.hidden = !useCustomInput;
              modelLabel.setAttribute("for", useCustomInput ? customModelId : modelSelectId);
              toggleCustomBtn.textContent = useCustomInput
                ? `Choose from discovered models (${models.length})`
                : "Enter custom model ID instead";
              if (useCustomInput) {
                customModelInput.focus();
              }
            },
          );

          const submitOnboarding = (): void => {
            const chosen = (useCustomInput ? customModelInput.value : modelSelect.value).trim();
            if (!chosen) {
              setErr("Select or enter a model ID.");
              return;
            }
            setErr("");
            finishBtn.disabled = true;
            void rpc
              .onboardingComplete({ sessionId, providerId: prep.providerId, model: chosen })
              .then((handle) => {
                workspace.applySessionHandleUpdate(handle, `Configured ${prep.providerId} / ${chosen}.`);
                close();
              })
              .catch((e) => setErr(formatError(e)))
              .finally(() => {
                finishBtn.disabled = false;
              });
          };

          customModelInput.addEventListener("keydown", (ev) => {
            if (ev.key === "Enter") {
              ev.preventDefault();
              submitOnboarding();
            }
          });

          const finishBtn = btn("Finish Setup", "btn btn-sm btn-success", submitOnboarding);

          modelStepWrap.append(
            el("div", { className: "d-flex flex-wrap align-items-center justify-content-between gap-2 mb-1" }, [
              modelLabel,
              toggleCustomBtn,
            ]),
            modelSelect,
            customModelInput,
            finishBtn,
          );
        } else {
          const manualInput = el("input", {
            id: modelSelectId,
            className: "form-control form-control-sm bg-dark text-light border-secondary font-monospace mb-2",
            attrs: {
              type: "text",
              value: fallbackDefault,
              placeholder: fallbackDefault || "Enter model ID (e.g. gemini-2.5-pro)",
            },
          });
          manualInput.value = fallbackDefault;

          const submitManual = (): void => {
            const chosen = manualInput.value.trim();
            if (!chosen) {
              setErr("Select or enter a model ID.");
              return;
            }
            setErr("");
            finishBtn.disabled = true;
            void rpc
              .onboardingComplete({ sessionId, providerId: prep.providerId, model: chosen })
              .then((handle) => {
                workspace.applySessionHandleUpdate(handle, `Configured ${prep.providerId} / ${chosen}.`);
                close();
              })
              .catch((e) => setErr(formatError(e)))
              .finally(() => {
                finishBtn.disabled = false;
              });
          };

          manualInput.addEventListener("keydown", (ev) => {
            if (ev.key === "Enter") {
              ev.preventDefault();
              submitManual();
            }
          });

          const finishBtn = btn("Finish Setup", "btn btn-sm btn-success", submitManual);

          modelStepWrap.append(
            el("label", {
              className: "form-label small",
              text: "Default Model ID",
              attrs: { for: modelSelectId },
            }),
            manualInput,
            finishBtn,
          );
        }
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

type ReloadProvidersFn = (
  flash?: string,
  isErr?: boolean,
  nextAutoDiscoverId?: string,
) => Promise<void>;

export async function renderProvidersBody(
  body: HTMLElement,
  sessionId: string,
  workspace: WorkspaceController,
): Promise<void> {
  let scope: CuratorScope = "global";
  let selectedProviderId = "";
  let autoDiscoverId = "";
  let promptPresets: SystemPromptPresetItem[] = [];
  let reloadSeq = 0;

  try {
    const pl = await rpc.promptsList(sessionId);
    promptPresets = pl.presets ?? [];
  } catch {
    // Non-fatal; System Prompt Preset select falls back to basic built-ins.
  }

  const reload: ReloadProvidersFn = async (
    flash = "",
    isErr = false,
    nextAutoDiscoverId = "",
  ): Promise<void> => {
    const seq = ++reloadSeq;
    if (nextAutoDiscoverId) {
      autoDiscoverId = nextAutoDiscoverId;
    }
    let data: ProvidersListResult;
    try {
      data = await rpc.providersList(sessionId);
    } catch (e) {
      if (seq !== reloadSeq) return;
      clearNode(body);
      body.appendChild(el("div", { className: "alert alert-danger small", text: formatError(e) }));
      return;
    }
    if (seq !== reloadSeq) return;
    clearNode(body);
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

    body.appendChild(
      el("div", {
        className: "small text-secondary mb-2",
        text: "Switch your active provider or model anytime here or from the model selector in the chat bar.",
      }),
    );

    const rowModelBadgeMap = new Map<string, HTMLElement>();
    const listGroup = el("div", { className: "list-group mb-3" });
    for (const p of data.providers) {
      const modelSpan = el("span", {
        className: "small text-secondary ms-2 font-monospace",
        text: p.currentModel ?? "",
      });
      modelSpan.hidden = !p.currentModel;
      rowModelBadgeMap.set(p.id, modelSpan);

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
            modelSpan,
          ]),
          el("div", { className: "d-flex flex-wrap gap-1" }, [
            ...(!p.isActive
              ? [
                  btn("Set Active", "btn btn-sm btn-outline-success", (ev) => {
                    const trigger = ev.currentTarget;
                    if (trigger instanceof HTMLButtonElement) {
                      trigger.disabled = true;
                    }
                    void rpc
                      .providersSwitch({ sessionId, providerId: p.id, scope })
                      .then(async () => {
                        await workspace.refreshActiveSessionSnapshot();
                        selectedProviderId = p.id;
                        await reload(`Switched active provider to ${p.displayName} (${scope} scope).`);
                      })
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
                    void confirmAction({
                      title: "Delete custom provider",
                      body: `Remove custom provider "${p.displayName}" (${p.id}) along with its stored API key and settings?`,
                      confirmLabel: "Delete",
                      danger: true,
                    }).then((ok) => {
                      if (!ok) return;
                      return rpc
                        .providersRemoveCustom(sessionId, p.id)
                        .then(async () => {
                          if (selectedProviderId === p.id) selectedProviderId = "";
                          await workspace.refreshActiveSessionSnapshot();
                          return reload(`Removed ${p.id}.`);
                        })
                        .catch((e) => reload(formatError(e), true));
                    });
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
      const shouldDiscover = autoDiscoverId === target.id;
      if (shouldDiscover) autoDiscoverId = "";
      body.appendChild(
        buildProviderDetailSection(
          sessionId,
          target,
          scope,
          promptPresets,
          shouldDiscover,
          workspace,
          reload,
          (coercedModel) => {
            const badge = rowModelBadgeMap.get(target.id);
            if (badge && coercedModel) {
              badge.textContent = coercedModel;
              badge.hidden = false;
            }
          },
        ),
      );
    }

    body.appendChild(
      buildAddProviderSection(
        sessionId,
        data,
        scope,
        workspace,
        (newId, msg) => {
          selectedProviderId = newId;
          return reload(msg, false, newId);
        },
        (errMsg) => reload(errMsg, true),
      ),
    );
  };

  await reload();
}

function buildModelsCuratorSection(
  sessionId: string,
  p: ProviderItem,
  scope: CuratorScope,
  autoDiscover: boolean,
  workspace: WorkspaceController,
  reload: ReloadProvidersFn,
  onCoercedModel: (coercedModel: string) => void,
): HTMLElement {
  const initialScoped = resolveScopedActiveModels(p, scope);
  let scopedBaselineList: readonly string[] = initialScoped.activeList;
  let hasProjectOverride = initialScoped.hasProjectOverride;
  let effectiveCurrentModel = (p.currentModel ?? "").trim();

  let catalog = mergeCatalogAndActive([], scopedBaselineList, effectiveCurrentModel);
  let checked = seedCuratedModels(catalog, scopedBaselineList, effectiveCurrentModel);
  let userModifiedChecked = false;
  let query = "";
  let tab: CuratorFilterTab = "all";
  let discovering = false;
  let discoverSeq = 0;

  const wrap = el("div", {
    className: "border border-secondary rounded p-3 mb-3",
  });

  // Header: title + project scope inheritance badge/reset + spinner + Refresh Models button.
  const scopeBadgeEl = el("span", { className: "badge ms-2" });
  const resetProjectBtn = btn(
    "Reset to Global Models",
    "btn btn-sm btn-outline-warning py-0 px-2 ms-2",
    () => {
      resetProjectBtn.disabled = true;
      void rpc
        .providersCurate({
          sessionId,
          providerId: p.id,
          scope: "project",
          models: [],
        })
        .then(async (res) => {
          await workspace.refreshActiveSessionSnapshot();
          const coercedNote = res.coercedModel
            ? ` Active model switched to ${res.coercedModel}.`
            : "";
          await reload(
            `Reset ${p.displayName} project models to inherit global models.${coercedNote}`,
          );
        })
        .catch((e) => {
          resetProjectBtn.disabled = false;
          showSaveFeedback(formatError(e), true);
        });
    },
  );

  const discoveringStatusEl = el(
    "span",
    { className: "d-inline-flex align-items-center gap-1 small text-secondary" },
    [
      el("span", {
        className: "spinner-border spinner-border-sm text-info",
        attrs: { role: "status", "aria-hidden": "true" },
      }),
      el("span", { text: "Discovering models..." }),
    ],
  );
  discoveringStatusEl.hidden = true;

  const refreshBtn = btn("Refresh Models", "btn btn-sm btn-outline-info", () => {
    runDiscover(true);
  });

  const syncProjectScopeHeader = (): void => {
    if (scope !== "project") {
      scopeBadgeEl.hidden = true;
      resetProjectBtn.hidden = true;
      return;
    }
    scopeBadgeEl.hidden = false;
    if (hasProjectOverride) {
      scopeBadgeEl.className = "badge text-bg-info ms-2";
      scopeBadgeEl.textContent = "Project override active";
      resetProjectBtn.hidden = false;
    } else {
      scopeBadgeEl.className = "badge text-bg-secondary ms-2";
      scopeBadgeEl.textContent = "Inheriting global models";
      resetProjectBtn.hidden = true;
    }
  };
  syncProjectScopeHeader();

  wrap.appendChild(
    el("div", { className: "d-flex flex-wrap align-items-center justify-content-between gap-2 mb-2" }, [
      el("div", { className: "d-flex flex-wrap align-items-center" }, [
        el("span", { className: "fw-semibold small", text: "Models" }),
        scopeBadgeEl,
        resetProjectBtn,
      ]),
      el("div", { className: "d-flex align-items-center gap-2" }, [
        discoveringStatusEl,
        refreshBtn,
      ]),
    ]),
  );

  if (p.id === "openrouter") {
    wrap.appendChild(
      el("div", {
        className: "small text-info mb-2",
        text: OPENROUTER_GOOGLE_ROUTE_NOTE,
      }),
    );
  }

  const discoverWarningEl = el("div", {
    className: "alert alert-warning py-1 px-2 small mb-2",
  });
  discoverWarningEl.hidden = true;
  wrap.appendChild(discoverWarningEl);

  const setDiscoverStatus = (msg: string, kind: "warning" | "info" = "warning"): void => {
    if (!msg) {
      discoverWarningEl.hidden = true;
      discoverWarningEl.textContent = "";
      return;
    }
    discoverWarningEl.className =
      kind === "info"
        ? "alert alert-info py-1 px-2 small mb-2"
        : "alert alert-warning py-1 px-2 small mb-2";
    discoverWarningEl.textContent = msg;
    discoverWarningEl.hidden = false;
  };

  // Filter tabs + bulk actions toolbar.
  const tabAllBtn = btn("All (0)", "btn btn-primary", () => {
    tab = "all";
    syncView();
  });
  const tabCheckedBtn = btn("Checked (0)", "btn btn-outline-secondary", () => {
    tab = "checked";
    syncView();
  });
  const tabUncheckedBtn = btn("Unchecked (0)", "btn btn-outline-secondary", () => {
    tab = "unchecked";
    syncView();
  });

  const selectBulkBtn = btn("Select All (0)", "btn btn-sm btn-outline-secondary", () => {
    const view = computeCuratorView({ catalog, checked, query, tab });
    if (view.visibleModels.length === 0) return;
    userModifiedChecked = true;
    checked = selectModels(checked, view.visibleModels);
    clearInlineErrorOnly();
    syncView();
  });

  const clearBulkBtn = btn("Clear All", "btn btn-sm btn-outline-secondary", () => {
    const view = computeCuratorView({ catalog, checked, query, tab });
    if (view.visibleModels.length === 0) return;
    userModifiedChecked = true;
    checked = unselectModels(checked, view.visibleModels);
    clearInlineErrorOnly();
    syncView();
  });

  wrap.appendChild(
    el("div", { className: "d-flex flex-wrap align-items-center justify-content-between gap-2 mb-2" }, [
      el(
        "div",
        { className: "btn-group btn-group-sm", attrs: { role: "group", "aria-label": "Model filter tabs" } },
        [tabAllBtn, tabCheckedBtn, tabUncheckedBtn],
      ),
      el("div", { className: "d-flex flex-wrap gap-1" }, [selectBulkBtn, clearBulkBtn]),
    ]),
  );

  // Search input + optional vendor quick-filter row.
  const filterInp = el("input", {
    className: "form-control form-control-sm bg-black text-light border-secondary mb-2",
    attrs: {
      type: "search",
      placeholder: "Filter models (e.g. claude, gemini, :free)...",
      "aria-label": "Filter models",
    },
  });
  wrap.appendChild(filterInp);

  const vendorChipsRow = el("div", {
    className: "d-flex flex-wrap align-items-center gap-1 mb-2",
  });
  vendorChipsRow.hidden = true;
  wrap.appendChild(vendorChipsRow);

  // Scrollable checklist container.
  const listEl = el("div", {
    className: "border border-secondary rounded p-2 mb-2 overflow-auto bg-black sag-scroll-14rem",
  });
  wrap.appendChild(listEl);

  // Manual + Add Model ID row.
  const manualInp = el("input", {
    className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
    attrs: {
      type: "text",
      placeholder: "+ Add Model ID (e.g. my-local-model)",
      "aria-label": "Add custom model ID",
    },
  });

  const handleAddManualModel = (): void => {
    const res = addCustomModelId(catalog, checked, manualInp.value);
    if (res.added === null) return;
    catalog = res.catalog;
    checked = res.checked;
    userModifiedChecked = true;
    manualInp.value = "";
    if (tab === "unchecked") {
      tab = "all";
    }
    const checkVisible = computeCuratorView({ catalog, checked, query, tab });
    if (!checkVisible.visibleModels.includes(res.added)) {
      query = "";
      filterInp.value = "";
    }
    showSaveFeedback(`Added "${res.added}" to selection. Click Save Activated Models to persist.`, false);
    syncView();
  };

  manualInp.addEventListener("keydown", (ev) => {
    if (ev.key === "Enter") {
      ev.preventDefault();
      handleAddManualModel();
    }
  });

  const addManualBtn = btn("Add", "btn btn-sm btn-outline-info text-nowrap", handleAddManualModel);
  wrap.appendChild(
    el("div", { className: "d-flex gap-2 mb-2" }, [manualInp, addManualBtn]),
  );

  // Save Activated Models button + inline feedback.
  const saveFeedbackEl = el("div", { className: "small mb-0" });
  saveFeedbackEl.hidden = true;
  let saveFeedbackIsError = false;

  const showSaveFeedback = (msg: string, isError: boolean): void => {
    saveFeedbackIsError = isError;
    if (!msg) {
      saveFeedbackEl.hidden = true;
      saveFeedbackEl.textContent = "";
      return;
    }
    saveFeedbackEl.className = isError
      ? "alert alert-danger py-1 px-2 small mt-2 mb-0"
      : "alert alert-success py-1 px-2 small mt-2 mb-0";
    saveFeedbackEl.textContent = msg;
    saveFeedbackEl.hidden = false;
  };

  const clearInlineErrorOnly = (): void => {
    if (saveFeedbackIsError) {
      showSaveFeedback("", false);
    }
  };

  const saveModelsBtn = btn("Save Activated Models", "btn btn-sm btn-success", () => {
    const val = validateCuratorSave(checked, scope, catalog);
    if (!val.ok) {
      showSaveFeedback(val.error, true);
      return;
    }
    showSaveFeedback("", false);
    saveModelsBtn.disabled = true;
    void rpc
      .providersCurate({
        sessionId,
        providerId: p.id,
        scope,
        models: val.models,
      })
      .then(async (res) => {
        await workspace.refreshActiveSessionSnapshot();
        if (scope === "project") {
          hasProjectOverride = val.models.length > 0;
          syncProjectScopeHeader();
        }
        if (res.coercedModel) {
          effectiveCurrentModel = res.coercedModel;
          onCoercedModel(res.coercedModel);
        }
        if (scope === "project" && val.models.length === 0) {
          const inheritedGlobal = resolveGlobalActiveModels(p);
          scopedBaselineList = inheritedGlobal;
          catalog = mergeCatalogAndActive(catalog, inheritedGlobal, effectiveCurrentModel);
          checked = seedCuratedModels(catalog, inheritedGlobal, effectiveCurrentModel);
        } else {
          scopedBaselineList = val.models;
        }
        userModifiedChecked = false;
        syncView();

        const coercedSuffix = res.coercedModel
          ? ` Active model switched to ${res.coercedModel}.`
          : "";
        if (scope === "project" && val.models.length === 0) {
          showSaveFeedback(
            `Cleared project model override; inheriting global models.${coercedSuffix}`,
            false,
          );
        } else {
          const noun = val.models.length === 1 ? "model" : "models";
          showSaveFeedback(
            `Saved ${val.models.length} activated ${noun} (${scope} scope).${coercedSuffix}`,
            false,
          );
        }
      })
      .catch((e) => {
        showSaveFeedback(formatError(e), true);
      })
      .finally(() => {
        saveModelsBtn.disabled = false;
      });
  });

  wrap.append(
    el("div", { className: "d-flex flex-wrap align-items-center gap-2" }, [saveModelsBtn]),
    saveFeedbackEl,
  );

  const syncControlsFromView = (view: ReturnType<typeof computeCuratorView>): void => {
    tabAllBtn.textContent = `All (${view.totalCount})`;
    tabAllBtn.className = tab === "all" ? "btn btn-primary" : "btn btn-outline-secondary";
    tabAllBtn.setAttribute("aria-pressed", String(tab === "all"));

    tabCheckedBtn.textContent = `Checked (${view.checkedCount})`;
    tabCheckedBtn.className = tab === "checked" ? "btn btn-primary" : "btn btn-outline-secondary";
    tabCheckedBtn.setAttribute("aria-pressed", String(tab === "checked"));

    tabUncheckedBtn.textContent = `Unchecked (${view.uncheckedCount})`;
    tabUncheckedBtn.className = tab === "unchecked" ? "btn btn-primary" : "btn btn-outline-secondary";
    tabUncheckedBtn.setAttribute("aria-pressed", String(tab === "unchecked"));

    selectBulkBtn.textContent = view.selectActionLabel;
    selectBulkBtn.disabled = view.visibleModels.length === 0;

    clearBulkBtn.textContent = view.clearActionLabel;
    clearBulkBtn.disabled = view.visibleModels.length === 0;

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
    syncControlsFromView(view);

    clearNode(listEl);
    if (view.visibleModels.length === 0) {
      let emptyText = "No models match the filter.";
      if (view.totalCount === 0) {
        emptyText = discovering
          ? "Discovering models from endpoint..."
          : "No models in catalog yet. Add a model ID below or click Refresh Models.";
      } else if (tab === "checked" && view.checkedCount === 0) {
        emptyText = "No models checked. Switch to All to select models, or add a model ID below.";
      }
      listEl.appendChild(el("div", { className: "small text-secondary py-1", text: emptyText }));
      return;
    }

    const frag = document.createDocumentFragment();
    for (const modelId of view.visibleModels) {
      const cb = el("input", {
        className: "form-check-input me-2",
        attrs: { type: "checkbox" },
      });
      cb.checked = checked.has(modelId);
      cb.addEventListener("change", () => {
        userModifiedChecked = true;
        checked = toggleChecked(checked, modelId);
        clearInlineErrorOnly();
        if (tab !== "all") {
          syncView();
        } else {
          const updatedView = computeCuratorView({ catalog, checked, query, tab });
          syncControlsFromView(updatedView);
        }
      });

      const labelChildren: (Node | string)[] = [
        cb,
        el("span", { className: "form-check-label small font-monospace text-break", text: modelId }),
      ];
      if (effectiveCurrentModel !== "" && modelId === effectiveCurrentModel) {
        labelChildren.push(
          el("span", { className: "badge text-bg-success ms-2", text: "Active" }),
        );
      }
      frag.appendChild(
        el("label", { className: "form-check py-1 mb-0" }, labelChildren),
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
    if (catalog.length === 0) {
      syncView();
    }

    void rpc
      .providersDiscover(sessionId, p.id)
      .then((disc) => {
        if (seq !== discoverSeq) return;
        const discovered = disc.models ?? [];
        if (disc.currentModel && disc.currentModel.trim() !== "") {
          effectiveCurrentModel = disc.currentModel.trim();
        }
        if (userModifiedChecked) {
          catalog = mergeCatalogAndActive(
            discovered,
            Array.from(checked),
            effectiveCurrentModel,
          );
        } else {
          catalog = mergeCatalogAndActive(
            discovered,
            scopedBaselineList,
            effectiveCurrentModel,
          );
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
          `Could not discover models: ${formatError(e)}. Existing models remain available below, and you can add model IDs manually.`,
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
  if (shouldAutoDiscoverProvider(p, autoDiscover)) {
    runDiscover();
  }

  return wrap;
}

function buildProviderDetailSection(
  sessionId: string,
  p: ProviderItem,
  scope: CuratorScope,
  promptPresets: SystemPromptPresetItem[],
  autoDiscover: boolean,
  workspace: WorkspaceController,
  reload: ReloadProvidersFn,
  onCoercedModel: (coercedModel: string) => void,
): HTMLElement {
  const sec = el("section", {
    className: "border border-secondary rounded p-3 mb-3 bg-dark",
  });
  sec.appendChild(
    el("h3", { className: "h6 fw-semibold mb-3", text: `Configure ${p.displayName} (${p.id})` }),
  );

  const controlByKey = new Map<string, HTMLInputElement | HTMLSelectElement>();

  // 1. Credentials block (always global).
  if (p.id === "gemini-vertex") {
    const saId = `sa-${p.id}`;
    const saInput = el("textarea", {
      id: saId,
      className: "form-control form-control-sm bg-black text-light border-secondary font-monospace mb-2",
      attrs: { rows: "3", placeholder: "Paste Vertex service-account JSON (stored in keychain/encrypted file)" },
    });
    const projectHint = p.effectiveSettings?.["project"] ?? p.globalSettings?.["project"] ?? "";
    sec.append(
      el("div", { className: "d-flex align-items-center justify-content-between mb-1" }, [
        el("label", { className: "form-label small mb-0", text: "Service Account Key JSON (Global credential)", attrs: { for: saId } }),
        btn("How To", "btn btn-sm btn-outline-info py-0 px-2", () => {
          openVertexHowToModal(projectHint);
        }),
      ]),
      saInput,
      el("div", { className: "d-flex flex-wrap gap-2 mb-3" }, [
        btn("Save SA Key", "btn btn-sm btn-outline-info", () => {
          const value = saInput.value.trim();
          if (value === "") {
            void reload(
              "Paste a service-account JSON key first, or click Clear SA Key to use ADC.",
              true,
            );
            return;
          }
          void rpc
            .providersSecret({ sessionId, providerId: p.id, kind: "serviceAccount", value })
            .then(async (r) => {
              await workspace.refreshActiveSessionSnapshot();
              return reload(r.info || "Saved service-account key.", false, p.id);
            })
            .catch((e) => reload(formatError(e), true));
        }),
        btn("Clear SA Key (use ADC/file)", "btn btn-sm btn-outline-secondary", () => {
          void rpc
            .providersSecret({ sessionId, providerId: p.id, kind: "serviceAccount", clear: true })
            .then(async () => {
              await workspace.refreshActiveSessionSnapshot();
              return reload("Cleared stored service-account key.");
            })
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
  } else if (p.id === "gemini-enterprise") {
    const initialAuth = resolveEnterpriseAuthStatus(p);
    const authBadge = el("span", {
      className: initialAuth.badgeClass,
      text: initialAuth.label,
    });
    const authDetail = el("div", {
      className: "small text-secondary mb-2",
      text: initialAuth.detail,
    });
    const testFeedbackEl = el("div", { className: "small mb-0" });
    testFeedbackEl.hidden = true;

    const testBtn = btn(
      "Test Gemini Enterprise Connection",
      "btn btn-sm btn-outline-success",
      () => {
        testBtn.disabled = true;
        testFeedbackEl.className = "small text-secondary mt-2 mb-0";
        testFeedbackEl.textContent = "Testing Gemini Enterprise connection...";
        testFeedbackEl.hidden = false;
        void rpc
          .providersTest(sessionId, p.id)
          .then((res) => {
            const nextAuth = resolveEnterpriseAuthStatus(p, { ok: true, message: res.summary });
            authBadge.className = nextAuth.badgeClass;
            authBadge.textContent = nextAuth.label;
            testFeedbackEl.className = "alert alert-success py-1 px-2 small mt-2 mb-0";
            testFeedbackEl.textContent = res.summary;
            testFeedbackEl.hidden = false;
          })
          .catch((e) => {
            const errMsg = formatError(e);
            const nextAuth = resolveEnterpriseAuthStatus(p, { ok: false, message: errMsg });
            authBadge.className = nextAuth.badgeClass;
            authBadge.textContent = nextAuth.label;
            testFeedbackEl.className = "alert alert-danger py-1 px-2 small mt-2 mb-0";
            testFeedbackEl.textContent = errMsg;
            testFeedbackEl.hidden = false;
          })
          .finally(() => {
            testBtn.disabled = false;
          });
      },
    );

    sec.appendChild(
      el("div", { className: "border border-secondary rounded p-2 mb-3 bg-black" }, [
        el("div", { className: "d-flex flex-wrap align-items-center justify-content-between gap-2 mb-1" }, [
          el("div", { className: "d-flex flex-wrap align-items-center gap-2" }, [
            el("span", { className: "small fw-semibold", text: "Human OAuth / ADC Authentication" }),
            authBadge,
          ]),
          btn("How To", "btn btn-sm btn-outline-info py-0 px-2", () => {
            const currentProject = (
              controlByKey.get("project")?.value ??
              p.globalSettings?.["project"] ??
              p.effectiveSettings?.["project"] ??
              ""
            ).trim();
            const currentEngine = (
              controlByKey.get("engine")?.value ??
              p.globalSettings?.["engine"] ??
              p.effectiveSettings?.["engine"] ??
              ""
            ).trim();
            openEnterpriseHowToModal(currentProject, currentEngine);
          }),
        ]),
        authDetail,
        el("div", { className: "d-flex flex-wrap align-items-center gap-2" }, [testBtn]),
        testFeedbackEl,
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
        btn("Save Key", "btn btn-sm btn-outline-info text-nowrap", () => {
          const value = keyInput.value.trim();
          if (value === "") {
            void reload("Enter an API key first. Use Clear Key to remove the stored one.", true);
            return;
          }
          void rpc
            .providersSecret({ sessionId, providerId: p.id, kind: "apiKey", value })
            .then(async () => {
              await workspace.refreshActiveSessionSnapshot();
              return reload(`Saved API key for ${p.displayName}.`, false, p.id);
            })
            .catch((e) => reload(formatError(e), true));
        }),
        btn("Clear Key", "btn btn-sm btn-outline-danger text-nowrap", () => {
          void confirmAction({
            title: "Clear API key",
            body: `Remove the stored API key for ${p.displayName}? An environment variable, if set, still applies.`,
            confirmLabel: "Clear Key",
            danger: true,
          }).then((ok) => {
            if (!ok) return;
            return rpc
              .providersSecret({ sessionId, providerId: p.id, kind: "apiKey", clear: true })
              .then(async () => {
                await workspace.refreshActiveSessionSnapshot();
                return reload(`Cleared stored API key for ${p.displayName}.`);
              })
              .catch((e) => reload(formatError(e), true));
          });
        }),
      ]),
    );
  }

  // 2. Dedicated first-class Models section immediately below Credentials.
  sec.appendChild(
    buildModelsCuratorSection(
      sessionId,
      p,
      scope,
      autoDiscover,
      workspace,
      reload,
      onCoercedModel,
    ),
  );

  // 3. Custom provider definition fields (always global).
  if (p.isCustom) {
    const def = p.customDef;
    const nameInp = el("input", {
      className: "form-control form-control-sm bg-black text-light border-secondary",
      attrs: { type: "text", value: def?.displayName ?? p.displayName },
    });
    const urlInp = el("input", {
      className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
      attrs: {
        type: "text",
        value: def?.baseUrl ?? p.effectiveSettings?.["baseUrl"] ?? "",
        placeholder: "localhost:8000/v1 or https://api.example.com/v1",
      },
    });
    const wfSel = el(
      "select",
      { className: "form-select form-select-sm bg-black text-light border-secondary" },
      ["openai-chat", "openai-responses", "anthropic"].map((wf) => {
        const opt = el("option", { text: wf, attrs: { value: wf } });
        if ((def?.wireFormat ?? p.wireFormat) === wf) opt.selected = true;
        return opt;
      }),
    );
    const envInp = el("input", {
      className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
      attrs: { type: "text", value: def?.apiKeyEnvVar ?? "", placeholder: "e.g. ANTHROPIC_API_KEY" },
    });
    const wsInp = el("input", {
      className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
      attrs: { type: "text", value: def?.workspaceId ?? "", placeholder: "wrkspc_... (optional)" },
    });
    const wsRow = el("div", { className: "col-md-6" }, [
      el("label", { className: "form-label small mb-1", text: "Anthropic Workspace ID" }),
      wsInp,
    ]);
    const syncWsVisibility = (): void => {
      wsRow.hidden = wfSel.value !== "anthropic";
    };
    wfSel.addEventListener("change", syncWsVisibility);
    syncWsVisibility();

    sec.appendChild(
      el("div", { className: "border border-secondary rounded p-2 mb-3" }, [
        el("div", { className: "d-flex align-items-center justify-content-between mb-2" }, [
          el("span", { className: "small fw-semibold", text: "Custom Provider Definition" }),
          el("span", { className: "badge text-bg-secondary", text: "Global only" }),
        ]),
        el("div", { className: "row g-2 mb-2" }, [
          el("div", { className: "col-md-4" }, [
            el("label", { className: "form-label small mb-1", text: "Display Name" }),
            nameInp,
          ]),
          el("div", { className: "col-md-5" }, [
            el("label", { className: "form-label small mb-1", text: "Base URL" }),
            urlInp,
          ]),
          el("div", { className: "col-md-3" }, [
            el("label", { className: "form-label small mb-1", text: "Wire Format" }),
            wfSel,
          ]),
          el("div", { className: "col-md-6" }, [
            el("label", { className: "form-label small mb-1", text: "API Key Env Var" }),
            envInp,
          ]),
          wsRow,
        ]),
        btn("Save Definition", "btn btn-sm btn-outline-primary", () => {
          const normalizedUrl = normalizeProviderBaseUrl(urlInp.value);
          urlInp.value = normalizedUrl;
          void rpc
            .providersSaveCustom({
              sessionId,
              providerId: p.id,
              displayName: nameInp.value.trim(),
              baseUrl: normalizedUrl,
              wireFormat: wfSel.value,
              apiKeyEnvVar: envInp.value.trim(),
              ...(wfSel.value === "anthropic" ? { workspaceId: wsInp.value.trim() } : {}),
              isNew: false,
            })
            .then(async () => {
              await workspace.refreshActiveSessionSnapshot();
              return reload(`Updated custom definition for ${p.id}.`, false, p.id);
            })
            .catch((e) => reload(formatError(e), true));
        }),
      ]),
    );
  }

  // 4. Advanced / instance settings rows (excluding raw "model", which is curated above).
  const globalVals = p.globalSettings ?? {};
  const scopedVals = scope === "project" ? p.projectSettings ?? {} : globalVals;
  const effVals = p.effectiveSettings ?? {};
  const keys = p.validSettingKeys ?? [];
  const settingRows: HTMLElement[] = [];

  // Collapse personality + promptMode into one System Prompt Preset picker (matches TUI).
  if (keys.includes("personality")) {
    const presetSelId = `ps-${p.id}-systemPromptPreset`;
    const curPreset = p.systemPromptPresetId ?? "";
    const presetSel = el(
      "select",
      { id: presetSelId, className: "form-select form-select-sm bg-black text-light border-secondary" },
      [
        el("option", { text: "(inherit / default)", attrs: { value: "" } }),
        ...promptPresets.map((pr) => {
          const opt = el("option", { text: `${pr.label} (${pr.id})`, attrs: { value: pr.id } });
          if (curPreset === pr.id) opt.selected = true;
          return opt;
        }),
      ],
    );
    settingRows.push(
      el("div", { className: "row g-2 align-items-center mb-2" }, [
        el("div", { className: "col-4" }, [
          el("label", { className: "col-form-label col-form-label-sm", text: "System prompt preset", attrs: { for: presetSelId } }),
        ]),
        el("div", { className: "col-5" }, [presetSel]),
        el("div", { className: "col-3 d-flex gap-1" }, [
          btn("Apply", "btn btn-sm btn-outline-light", () => {
            if (!presetSel.value) {
              void rpc
                .providersSetting({ sessionId, providerId: p.id, scope, key: "personality", clear: true })
                .then(() => rpc.providersSetting({ sessionId, providerId: p.id, scope, key: "promptMode", clear: true }))
                .then(async () => {
                  await workspace.refreshActiveSessionSnapshot();
                  return reload("Cleared provider system prompt preset.");
                })
                .catch((e) => reload(formatError(e), true));
              return;
            }
            void rpc
              .providersSetting({ sessionId, providerId: p.id, scope, systemPromptPreset: presetSel.value })
              .then(async () => {
                await workspace.refreshActiveSessionSnapshot();
                return reload(`System prompt preset set to ${presetSel.value}.`);
              })
              .catch((e) => reload(formatError(e), true));
          }),
        ]),
      ]),
    );
  }

  for (const k of keys) {
    if (k === "model" || k === "personality" || k === "promptMode") continue;
    if (p.isCustom && (k === "baseUrl" || k === "workspaceId")) continue;

    const inputId = `ps-${p.id}-${k}`;
    const isGlobalOnly = GLOBAL_ONLY_PROVIDER_KEYS.has(k);
    const meta = describeProviderSetting(p.id, k);
    const labelEl = meta.label
      ? el("label", { className: "col-form-label col-form-label-sm mb-0", attrs: { for: inputId } }, [
          el("span", { text: meta.label }),
          " ",
          el("code", { className: "small text-secondary", text: k }),
        ])
      : el("label", {
          className: "col-form-label col-form-label-sm font-monospace",
          text: k,
          attrs: { for: inputId },
        });
    const labelWrap = el("div", { className: "col-4 d-flex flex-wrap align-items-center gap-1" }, [
      labelEl,
      ...(scope === "project" && isGlobalOnly
        ? [el("span", { className: "badge text-bg-secondary", text: "Global only" })]
        : []),
    ]);

    const hintText = settingPlaceholderHint(k, { scope, globalVals, effVals, meta });
    let control: HTMLInputElement | HTMLSelectElement;
    if (k === "enableTools" || k === "showThinking") {
      const sel = el(
        "select",
        { id: inputId, className: "form-select form-select-sm bg-black text-light border-secondary" },
        [
          el("option", {
            text: hintText,
            attrs: { value: "" },
          }),
          el("option", { text: "true", attrs: { value: "true" } }),
          el("option", { text: "false", attrs: { value: "false" } }),
        ],
      );
      sel.value = scopedVals[k] ?? "";
      control = sel;
    } else if (k === "toolCallParsing") {
      const sel = el(
        "select",
        { id: inputId, className: "form-select form-select-sm bg-black text-light border-secondary" },
        [
          el("option", {
            text: hintText,
            attrs: { value: "" },
          }),
          el("option", { text: "strict", attrs: { value: "strict" } }),
          el("option", { text: "lenient", attrs: { value: "lenient" } }),
          el("option", { text: "loose", attrs: { value: "loose" } }),
        ],
      );
      sel.value = scopedVals[k] ?? "";
      control = sel;
    } else {
      control = el("input", {
        id: inputId,
        className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
        attrs: {
          type: "text",
          value: scopedVals[k] ?? "",
          placeholder: hintText,
        },
      });
    }
    controlByKey.set(k, control);

    const controlChildren: HTMLElement[] = [control];
    if (meta.hint) {
      controlChildren.push(
        el("div", { className: "form-text text-secondary small mt-1 mb-0", text: meta.hint }),
      );
    }

    settingRows.push(
      el(
        "div",
        {
          className: meta.hint
            ? "row g-2 align-items-start mb-2"
            : "row g-2 align-items-center mb-2",
        },
        [
          labelWrap,
          el("div", { className: "col-5" }, controlChildren),
          el("div", { className: "col-3 d-flex gap-1" }, [
            btn("Set", "btn btn-sm btn-outline-light", () => {
              if (control instanceof HTMLSelectElement && control.value === "") {
                void rpc
                  .providersSetting({ sessionId, providerId: p.id, scope, key: k, clear: true })
                  .then(async () => {
                    await workspace.refreshActiveSessionSnapshot();
                    return reload(`Cleared ${k}.`);
                  })
                  .catch((e) => reload(formatError(e), true));
                return;
              }
              const nextVal = k === "baseUrl" ? normalizeProviderBaseUrl(control.value) : control.value;
              void rpc
                .providersSetting({ sessionId, providerId: p.id, scope, key: k, value: nextVal })
                .then(async () => {
                  await workspace.refreshActiveSessionSnapshot();
                  return reload(`Updated ${k}.`);
                })
                .catch((e) => reload(formatError(e), true));
            }),
            btn("Clear", "btn btn-sm btn-outline-secondary", () => {
              void rpc
                .providersSetting({ sessionId, providerId: p.id, scope, key: k, clear: true })
                .then(async () => {
                  await workspace.refreshActiveSessionSnapshot();
                  return reload(`Cleared ${k}.`);
                })
                .catch((e) => reload(formatError(e), true));
            }),
          ]),
        ],
      ),
    );
  }

  if (settingRows.length > 0) {
    const keptNote =
      p.id === "gemini-enterprise"
        ? "The model and connection settings are kept."
        : "The model and API key are kept.";
    sec.appendChild(
      el("div", { className: "pt-2 border-top border-secondary" }, [
        el("div", { className: "small fw-semibold mb-2", text: "Provider Settings" }),
        ...settingRows,
        el("div", { className: "mt-2" }, [
          btn("Reset Settings to Defaults", "btn btn-sm btn-outline-warning", () => {
            void confirmAction({
              title: "Reset provider settings",
              body: `Clear every ${scope} setting override for ${p.displayName}? ${keptNote}`,
              confirmLabel: "Reset",
              danger: true,
            }).then((ok) => {
              if (!ok) return;
              return rpc
                .providersSetting({ sessionId, providerId: p.id, scope, resetAll: true })
                .then(async () => {
                  await workspace.refreshActiveSessionSnapshot();
                  return reload(`Provider settings reset to defaults (${keptNote.toLowerCase().replace(/\.$/, "")}).`);
                })
                .catch((e) => reload(formatError(e), true));
            });
          }),
        ]),
      ]),
    );
  }

  return sec;
}

function buildAddProviderSection(
  sessionId: string,
  data: ProvidersListResult,
  scope: CuratorScope,
  workspace: WorkspaceController,
  onAdded: (providerId: string, flash: string) => Promise<void>,
  onError: (msg: string) => Promise<void>,
): HTMLElement {
  const details = el("details", { className: "border border-secondary rounded p-3 bg-dark" });
  details.appendChild(
    el("summary", { className: "fw-semibold", text: "Add Custom or Preset Provider" }),
  );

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
  const presetNoteBox = el("div", { className: "text-info small mb-2" });
  const idInp = el("input", {
    id: "add-prov-id",
    className: "form-control form-control-sm bg-black text-light border-secondary mb-2 font-monospace",
    attrs: { type: "text", placeholder: "Provider ID (optional; auto-generated from URL)" },
  });
  const nameInp = el("input", {
    id: "add-prov-name",
    className: "form-control form-control-sm bg-black text-light border-secondary mb-2",
    attrs: { type: "text", placeholder: "Display Name (e.g. Local vLLM)" },
  });
  const urlInp = el("input", {
    id: "add-prov-url",
    className: "form-control form-control-sm bg-black text-light border-secondary mb-2 font-monospace",
    attrs: {
      type: "text",
      placeholder: "Base URL or host:port (e.g. localhost:8000/v1 or 127.0.0.1:11434/v1)",
    },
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
  const wsInp = el("input", {
    id: "add-prov-ws",
    className: "form-control form-control-sm bg-black text-light border-secondary mb-2 font-monospace",
    attrs: { type: "text", placeholder: "wrkspc_... (optional Anthropic workspace ID)" },
  });
  const wsWrap = el("div", undefined, [
    el("label", { className: "form-label small", text: "Anthropic Workspace ID", attrs: { for: "add-prov-ws" } }),
    wsInp,
  ]);
  const keyInp = el("input", {
    id: "add-prov-key",
    className: "form-control form-control-sm bg-black text-light border-secondary mb-2",
    attrs: { type: "password", placeholder: "API Key (optional)" },
  });

  const syncWs = (): void => {
    wsWrap.hidden = wfSelect.value !== "anthropic";
  };
  wfSelect.addEventListener("change", syncWs);
  syncWs();

  tmplSelect.addEventListener("change", () => {
    const pr = data.presets.find((x) => x.id === tmplSelect.value);
    presetNoteBox.textContent = pr?.note ?? "";
    if (pr) {
      idInp.value = pr.id;
      nameInp.value = pr.displayName;
      urlInp.value = pr.baseUrl;
      wfSelect.value = pr.wireFormat;
      modelInp.value = pr.defaultModel ?? "";
      envInp.value = pr.apiKeyEnvVar ?? "";
      ctxInp.value = pr.defaultContextLimit ? String(pr.defaultContextLimit) : "";
      syncWs();
    }
  });

  const addBtn = btn("Add Provider", "btn btn-sm btn-primary", () => {
    const ctxRaw = ctxInp.value.trim();
    const ctxLimit = ctxRaw === "" ? 0 : Number(ctxRaw);
    if (!Number.isInteger(ctxLimit) || ctxLimit < 0) {
      void onError("Default context limit must be a whole number of tokens.");
      return;
    }
    const normalizedUrl = normalizeProviderBaseUrl(urlInp.value);
    urlInp.value = normalizedUrl;
    addBtn.disabled = true;
    void rpc
      .providersSaveCustom({
        sessionId,
        providerId: idInp.value.trim(),
        displayName: nameInp.value.trim() || "Custom",
        baseUrl: normalizedUrl,
        apiKeyEnvVar: envInp.value.trim(),
        wireFormat: wfSelect.value,
        defaultModel: modelInp.value.trim(),
        ...(ctxLimit > 0 ? { defaultContextLimit: ctxLimit } : {}),
        ...(wfSelect.value === "anthropic" && wsInp.value.trim()
          ? { workspaceId: wsInp.value.trim() }
          : {}),
        apiKey: keyInp.value,
        isNew: true,
        scope,
        activate: true,
      })
      .then(async (res) => {
        await workspace.refreshActiveSessionSnapshot();
        await onAdded(
          res.providerId,
          `Added and activated provider ${res.providerId}. Select models below to make them available in the model picker.`,
        );
      })
      .catch((e) => onError(formatError(e)))
      .finally(() => {
        addBtn.disabled = false;
      });
  });

  details.append(
    el("div", { className: "mt-3" }, [
      el("label", { className: "form-label small", text: "Preset Template", attrs: { for: tmplId } }),
      tmplSelect,
      presetNoteBox,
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
      wsWrap,
      el("label", { className: "form-label small", text: "API Key", attrs: { for: "add-prov-key" } }),
      keyInp,
      addBtn,
    ]),
  );
  return details;
}
