import { btn, clearNode, el, formatError, isIMEComposing } from "./dom.ts";
import {
  openAddProviderModal,
  openProviderConfigModal,
} from "./dialogs_provider_modals.ts";
import {
  formatProviderRowSummary,
  isProviderConfigured,
  normalizeProviderBaseUrl,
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
  "dataStores",
  "credentialsFile",
]);

const GEMINI_BUILTIN_DEFAULT_MODEL = "gemini-2.5-pro";
const VERTEX_BUILTIN_DEFAULT_MODEL = "gemini-3.5-flash";
const ENTERPRISE_BUILTIN_DEFAULT_MODEL = "default";
export const OPENROUTER_GOOGLE_ROUTE_NOTE =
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
  dataStores: {
    label: "Data Stores (Optional)",
    placeholder: "Comma-separated IDs or full dataStore paths",
    hint: "Leave blank to use all data stores linked to the app, or pin specific Data Store IDs for vertexAiSearchSpec.",
  },
  credentialsFile: {
    label: "User Credentials File",
    placeholder: "Optional authorized_user / external_account JSON path",
    hint: "Leave blank to use gcloud auth application-default login. Service accounts are rejected.",
  },
  webGrounding: {
    label: "Google Web Grounding",
    defaultOptionLabel: "(default: true)",
    hint: "Grounds answers with live Google Search via Discovery Engine webGroundingSpec.",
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

export interface SettingPlaceholderContext {
  scope: CuratorScope;
  globalVals: Record<string, string>;
  effVals: Record<string, string>;
  meta: ProviderSettingMeta;
}

export function settingPlaceholderHint(key: string, ctx: SettingPlaceholderContext): string {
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

export function selectTopVendorPrefixes(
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

export function activeVendorFromQuery(query: string, vendorPrefixes: readonly string[]): string {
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

export function applyVendorChipToQuery(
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

const DEFAULT_GLOBAL_DIR_DISPLAY = "~/.sagittarius";

export function renderScopeBar(
  scope: "global" | "project",
  projectAvailable: boolean,
  onChange: (next: "global" | "project") => void,
  globalDirDisplay = DEFAULT_GLOBAL_DIR_DISPLAY,
): HTMLElement {
  const dirLabel = globalDirDisplay.trim() || DEFAULT_GLOBAL_DIR_DISPLAY;
  if (!projectAvailable) {
    return el("div", {
      className: "small text-secondary mb-3",
      text: `Scope: Global (${dirLabel}/settings.json; project scope unavailable here)`,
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

export function renderChatScopeBar(
  scope: "chat" | "project" | "global",
  projectAvailable: boolean,
  onChange: (next: "chat" | "project" | "global") => void,
): HTMLElement {
  const buttons: HTMLButtonElement[] = [
    btn(
      "This chat",
      scope === "chat" ? "btn btn-primary" : "btn btn-outline-secondary",
      () => onChange("chat"),
    ),
  ];
  if (projectAvailable) {
    buttons.push(
      btn(
        "Project",
        scope === "project" ? "btn btn-primary" : "btn btn-outline-secondary",
        () => onChange("project"),
      ),
    );
  }
  buttons.push(
    btn(
      "Global",
      scope === "global" ? "btn btn-primary" : "btn btn-outline-secondary",
      () => onChange("global"),
    ),
  );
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
        buttons,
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
  let connectSeq = 0;
  kindSelect.addEventListener("change", () => {
    connectSeq++;
    refreshFields();
  });
  refreshFields();

  const connectBtn = btn("Connect & Discover Models", "btn btn-sm btn-primary", () => {
    setErr("");
    clearNode(modelStepWrap);
    if (selectedKind === "enterprise" && enterpriseEngineInput.value.trim() === "") {
      setErr("Enter your Gemini Enterprise App / Engine ID.");
      return;
    }
    const seq = ++connectSeq;
    const reqKind = selectedKind;
    const reqPresetId = selectedPresetId;
    connectBtn.disabled = true;
    kindSelect.disabled = true;
    void (async () => {
      try {
        let normalizedBaseUrl = baseUrlInput.value;
        if (reqKind === "custom") {
          normalizedBaseUrl = normalizeProviderBaseUrl(baseUrlInput.value);
          baseUrlInput.value = normalizedBaseUrl;
        }

        const prep =
          reqKind === "enterprise"
            ? await rpc.onboardingPrepare({
                sessionId,
                kind: "enterprise",
                project: enterpriseProjectInput.value.trim(),
                location: enterpriseLocationInput.value.trim() || "global",
                engine: enterpriseEngineInput.value.trim(),
              })
            : await rpc.onboardingPrepare({
                sessionId,
                kind: reqKind,
                presetId: reqPresetId,
                apiKey: apiKeyInput.value,
                baseUrl: normalizedBaseUrl,
                serviceAccountJson: saArea.value,
                project: projectInput.value,
              });
        if (seq !== connectSeq || !body.isConnected) return;

        let models: string[] = [];
        let discoverErr = "";
        try {
          const disc = await rpc.providersDiscover(sessionId, prep.providerId);
          models = disc.models ?? [];
        } catch (err) {
          discoverErr = formatError(err);
        }
        if (seq !== connectSeq || !body.isConnected) return;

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
            if (isIMEComposing(ev)) return;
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
            if (isIMEComposing(ev)) return;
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
        if (seq === connectSeq && body.isConnected) {
          setErr(formatError(e));
        }
      } finally {
        if (seq === connectSeq) {
          connectBtn.disabled = false;
          kindSelect.disabled = false;
        }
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
  let scope: CuratorScope = "global";
  let promptPresets: SystemPromptPresetItem[] = [];
  let reloadSeq = 0;

  try {
    const pl = await rpc.promptsList(sessionId);
    promptPresets = pl.presets ?? [];
  } catch {
    // Non-fatal; System Prompt Preset select falls back to basic built-ins.
  }

  const reload = async (): Promise<void> => {
    const seq = ++reloadSeq;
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

    const headerActions: HTMLElement[] = [];
    if (data.projectAvailable) {
      const makeScopeBtn = (val: CuratorScope, label: string): HTMLButtonElement =>
        btn(
          label,
          "sag-prov-scope-btn",
          () => {
            if (scope === val) return;
            scope = val;
            void reload();
          },
          { "aria-pressed": scope === val ? "true" : "false" },
        );
      headerActions.push(
        el(
          "div",
          {
            className: "sag-prov-scope-seg",
            attrs: { role: "group", "aria-label": "Target settings scope" },
          },
          [makeScopeBtn("global", "Global"), makeScopeBtn("project", "Project")],
        ),
      );
    }

    headerActions.push(
      btn("+ Add Provider", "btn btn-sm btn-primary", () => {
        openAddProviderModal({
          sessionId,
          data,
          scope,
          promptPresets,
          workspace,
          onChanged: reload,
        });
      }),
    );

    body.appendChild(
      el("div", { className: "sag-prov-header" }, [
        el("div", undefined, [
          el("h3", { className: "sag-prov-title", text: "Providers" }),
          el("p", {
            className: "sag-prov-subtitle",
            text: "Configure providers and enable models for the main-screen model selector.",
          }),
        ]),
        el("div", { className: "sag-prov-header-actions" }, headerActions),
      ]),
    );

    const configured = data.providers.filter(isProviderConfigured);
    if (configured.length === 0) {
      body.appendChild(
        el("div", { className: "sag-prov-empty" }, [
          el("div", { className: "fw-semibold mb-1", text: "No providers configured yet" }),
          el("p", {
            className: "small text-secondary mb-3",
            text: "Add a provider to connect credentials and choose which models are available.",
          }),
          btn("+ Add Provider", "btn btn-sm btn-primary", () => {
            openAddProviderModal({
              sessionId,
              data,
              scope,
              promptPresets,
              workspace,
              onChanged: reload,
            });
          }),
        ]),
      );
      return;
    }

    const listEl = el("div", { className: "sag-prov-list" });
    for (const p of configured) {
      const summary = formatProviderRowSummary(p, scope);
      const row = el("div", { className: "sag-prov-row" }, [
        el("div", { className: "sag-prov-row-info" }, [
          el("div", { className: "sag-prov-row-name", text: p.displayName }),
          el("div", { className: "sag-prov-row-meta" }, [
            el("span", {
              className: summary.ready ? "sag-prov-dot" : "sag-prov-dot sag-prov-dot-warn",
              attrs: { "aria-hidden": "true" },
            }),
            el("span", { text: summary.statusText }),
          ]),
        ]),
        btn("Configure", "btn btn-sm btn-outline-light", () => {
          void openProviderConfigModal({
            sessionId,
            providerId: p.id,
            initialScope: scope,
            projectAvailable: data.projectAvailable,
            promptPresets,
            workspace,
            onChanged: reload,
          });
        }),
      ]);
      listEl.appendChild(row);
    }
    body.appendChild(listEl);
  };

  await reload();
}
