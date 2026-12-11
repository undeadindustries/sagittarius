/**
 * Pure, DOM-free High-Scale Model Curator and Provider URL Normalizer.
 * Keeps 500+ aggregator model catalogs (such as OpenRouter) fast, deterministic,
 * and behaviorally aligned with the TUI providers dialog (`internal/ui/providersdialog`).
 */

export type CuratorFilterTab = "all" | "checked" | "unchecked";

export type CuratorScope = "global" | "project";

export interface CuratorState {
  catalog: readonly string[];
  checked: ReadonlySet<string>;
  query: string;
  tab: CuratorFilterTab;
}

export interface CuratorView {
  visibleModels: string[];
  totalCount: number;
  checkedCount: number;
  uncheckedCount: number;
  selectActionLabel: string;
  clearActionLabel: string;
  vendorPrefixes: string[];
}

export interface AddCustomModelResult {
  catalog: string[];
  checked: Set<string>;
  added: string | null;
}

export type CuratorSaveValidation =
  | { ok: true; models: string[] }
  | { ok: false; error: string };

const DEFAULT_LOCAL_PROVIDER_PORT = "8000";
const MIN_VENDOR_PREFIX_COUNT = 2;
const GLOBAL_EMPTY_SAVE_ERROR = "Select at least one model before saving.";

function assertNever(value: never): never {
  throw new Error(`Unhandled discriminator: ${String(value)}`);
}

/**
 * Builds a deduplicated catalog preserving `discovered` order first, then
 * appending any missing `active` or `currentModel` IDs so previously curated
 * or offline custom models are never lost when endpoint discovery omits them.
 */
export function mergeCatalogAndActive(
  discovered: readonly string[],
  active: readonly string[] = [],
  currentModel?: string,
): string[] {
  const seen = new Set<string>();
  const merged: string[] = [];

  const appendUnique = (raw: string | undefined): void => {
    if (raw === undefined) return;
    const id = raw.trim();
    if (id === "" || seen.has(id)) return;
    seen.add(id);
    merged.push(id);
  };

  for (const model of discovered) {
    appendUnique(model);
  }
  for (const model of active) {
    appendUnique(model);
  }
  appendUnique(currentModel);

  return merged;
}

function tokenizeQuery(query: string): string[] {
  const trimmed = query.trim().toLowerCase();
  if (trimmed === "") return [];
  return trimmed.split(/\s+/);
}

function matchesQueryTokens(modelId: string, tokens: readonly string[]): boolean {
  if (tokens.length === 0) return true;
  const lower = modelId.toLowerCase();
  for (const token of tokens) {
    if (!lower.includes(token)) return false;
  }
  return true;
}

function matchesFilterTab(tab: CuratorFilterTab, isChecked: boolean): boolean {
  switch (tab) {
    case "all":
      return true;
    case "checked":
      return isChecked;
    case "unchecked":
      return !isChecked;
    default:
      return assertNever(tab);
  }
}

function extractVendorPrefixes(catalog: readonly string[]): string[] {
  const counts = new Map<string, number>();
  for (const modelId of catalog) {
    const slashIdx = modelId.indexOf("/");
    if (slashIdx <= 0 || slashIdx >= modelId.length - 1) continue;
    const prefix = modelId.slice(0, slashIdx).trim();
    if (prefix === "") continue;
    counts.set(prefix, (counts.get(prefix) ?? 0) + 1);
  }

  const prefixes: string[] = [];
  for (const [prefix, count] of counts) {
    if (count >= MIN_VENDOR_PREFIX_COUNT) {
      prefixes.push(prefix);
    }
  }

  prefixes.sort((a, b) => {
    const al = a.toLowerCase();
    const bl = b.toLowerCase();
    if (al < bl) return -1;
    if (al > bl) return 1;
    return a < b ? -1 : a > b ? 1 : 0;
  });

  return prefixes;
}

/**
 * Projects a pure view snapshot from curator state: global tab badge counts
 * across the entire catalog, query + tab filtered visible rows, context-aware
 * bulk action labels, and multi-model vendor chip prefixes.
 */
export function computeCuratorView(state: CuratorState): CuratorView {
  const tokens = tokenizeQuery(state.query);
  const visibleModels: string[] = [];
  let checkedCount = 0;

  for (const modelId of state.catalog) {
    const isChecked = state.checked.has(modelId);
    if (isChecked) {
      checkedCount += 1;
    }
    if (!matchesFilterTab(state.tab, isChecked)) {
      continue;
    }
    if (matchesQueryTokens(modelId, tokens)) {
      visibleModels.push(modelId);
    }
  }

  const totalCount = state.catalog.length;
  const uncheckedCount = totalCount - checkedCount;
  const isFiltered = tokens.length > 0 || state.tab !== "all";

  const selectActionLabel = isFiltered
    ? `Select Filtered (${visibleModels.length})`
    : `Select All (${totalCount})`;
  const clearActionLabel = isFiltered
    ? `Clear Filtered (${visibleModels.length})`
    : "Clear All";

  return {
    visibleModels,
    totalCount,
    checkedCount,
    uncheckedCount,
    selectActionLabel,
    clearActionLabel,
    vendorPrefixes: extractVendorPrefixes(state.catalog),
  };
}

/**
 * Returns a new Set with `modelId` flipped while leaving the caller's Set untouched.
 */
export function toggleChecked(checked: ReadonlySet<string>, modelId: string): Set<string> {
  const next = new Set(checked);
  const id = modelId.trim();
  if (id === "") return next;
  if (next.has(id)) {
    next.delete(id);
  } else {
    next.add(id);
  }
  return next;
}

/**
 * Returns a new Set adding every non-empty target model ID without mutating `checked`.
 */
export function selectModels(
  checked: ReadonlySet<string>,
  targets: readonly string[],
): Set<string> {
  const next = new Set(checked);
  for (const raw of targets) {
    const id = raw.trim();
    if (id !== "") {
      next.add(id);
    }
  }
  return next;
}

/**
 * Returns a new Set removing every target model ID while preserving all other checked IDs.
 */
export function unselectModels(
  checked: ReadonlySet<string>,
  targets: readonly string[],
): Set<string> {
  const next = new Set(checked);
  for (const raw of targets) {
    const id = raw.trim();
    if (id !== "") {
      next.delete(id);
    }
  }
  return next;
}

/**
 * Normalizes a manually entered model ID, appending it to the catalog when missing
 * and marking it checked so custom or unindexed models can be activated immediately.
 */
export function addCustomModelId(
  catalog: readonly string[],
  checked: ReadonlySet<string>,
  rawId: string,
): AddCustomModelResult {
  const id = rawId.trim();
  if (id === "") {
    return {
      catalog: [...catalog],
      checked: new Set(checked),
      added: null,
    };
  }

  const nextCatalog = catalog.includes(id) ? [...catalog] : [...catalog, id];
  const nextChecked = new Set(checked);
  nextChecked.add(id);

  return {
    catalog: nextCatalog,
    checked: nextChecked,
    added: id,
  };
}

/**
 * Enforces TUI curation save rules: global scope requires at least one active model,
 * whereas project scope permits saving an empty list to clear a project override.
 */
export function validateCuratorSave(
  checked: ReadonlySet<string>,
  scope: CuratorScope,
  catalog?: readonly string[],
): CuratorSaveValidation {
  const models: string[] = [];
  const seen = new Set<string>();

  if (catalog !== undefined) {
    for (const raw of catalog) {
      const id = raw.trim();
      if (id !== "" && checked.has(id) && !seen.has(id)) {
        seen.add(id);
        models.push(id);
      }
    }
  }

  for (const raw of checked) {
    const id = raw.trim();
    if (id !== "" && !seen.has(id)) {
      seen.add(id);
      models.push(id);
    }
  }

  switch (scope) {
    case "global":
      if (models.length === 0) {
        return { ok: false, error: GLOBAL_EMPTY_SAVE_ERROR };
      }
      return { ok: true, models };
    case "project":
      return { ok: true, models };
    default:
      return assertNever(scope);
  }
}

/**
 * Normalizes user-entered provider base URLs to match TUI `composeAddURL`
 * (`internal/ui/providersdialog/model.go`):
 * - Empty/whitespace input returns `""`.
 * - Full `http://` or `https://` URLs keep their path and port as-is (unless an
 *   explicit fallback `port` is supplied for a portless URL).
 * - Bare hostnames/IPs assume `http://`, preserve any embedded `:port`, and
 *   default to `:8000` (local vLLM) when no port is present.
 * - Unrecognized schemes (e.g. `ftp://`) or unparseable inputs return trimmed
 *   unchanged so backend validation surfaces a clear error.
 */
export function normalizeProviderBaseUrl(raw: string, port = ""): string {
  const trimmed = raw.trim();
  const trimmedPort = port.trim();
  if (trimmed === "") return "";

  const hadScheme = trimmed.includes("://");
  let scheme = "http";
  let remainder = trimmed;

  if (hadScheme) {
    const schemeMatch = /^(https?):\/\/(.*)$/i.exec(trimmed);
    if (schemeMatch === null) {
      return trimmed;
    }
    scheme = (schemeMatch[1] ?? "http").toLowerCase();
    remainder = schemeMatch[2] ?? "";
  } else if (trimmed.startsWith("//") || trimmed.startsWith("/")) {
    return trimmed;
  }

  const boundaryIdx = remainder.search(/[/?#]/);
  const authority = boundaryIdx === -1 ? remainder : remainder.slice(0, boundaryIdx);
  const suffix = boundaryIdx === -1 ? "" : remainder.slice(boundaryIdx);

  if (authority === "") {
    return hadScheme ? `${scheme}://${remainder}` : trimmed;
  }

  const atIdx = authority.lastIndexOf("@");
  const userinfo = atIdx === -1 ? "" : authority.slice(0, atIdx + 1);
  let hostPort = atIdx === -1 ? authority : authority.slice(atIdx + 1);

  if (hostPort === "") {
    return hadScheme ? `${scheme}://${remainder}` : trimmed;
  }

  const firstColon = hostPort.indexOf(":");
  const lastColon = hostPort.lastIndexOf(":");
  if (!hostPort.startsWith("[") && firstColon !== -1 && firstColon !== lastColon) {
    hostPort = `[${hostPort}]`;
  }

  let hasExplicitPort = false;
  if (hostPort.startsWith("[")) {
    const closeBracket = hostPort.indexOf("]");
    if (closeBracket === -1) {
      return trimmed;
    }
    const afterBracket = hostPort.slice(closeBracket + 1);
    if (afterBracket !== "") {
      if (!/^:\d+$/.test(afterBracket)) {
        return trimmed;
      }
      hasExplicitPort = true;
    }
  } else {
    const colonIdx = hostPort.indexOf(":");
    if (colonIdx !== -1) {
      const portPart = hostPort.slice(colonIdx + 1);
      if (!/^\d+$/.test(portPart)) {
        return trimmed;
      }
      hasExplicitPort = true;
    }
  }

  let finalHostPort = hostPort;
  if (!hasExplicitPort) {
    const fallbackPort =
      trimmedPort !== "" ? trimmedPort : !hadScheme ? DEFAULT_LOCAL_PROVIDER_PORT : "";
    if (fallbackPort !== "") {
      finalHostPort = `${hostPort}:${fallbackPort}`;
    }
  }

  const candidate = `${scheme}://${userinfo}${finalHostPort}${suffix}`;
  try {
    new URL(candidate);
  } catch {
    return trimmed;
  }
  return candidate;
}

export interface ProviderSummaryInput {
  id: string;
  isCustom: boolean;
  configured?: boolean;
  credentialStatus?: string;
  effectiveSettings?: Record<string, string>;
  globalSettings?: Record<string, string>;
  activeModels?: string[];
  globalActiveModels?: string[];
  projectActiveModels?: string[];
  customDef?: { baseUrl?: string; apiKeyEnvVar?: string };
}

export interface ProviderRowSummary {
  statusText: string;
  modelCount: number;
  ready: boolean;
}

function effectiveField(p: ProviderSummaryInput, key: string): string {
  return (p.effectiveSettings?.[key] ?? p.globalSettings?.[key] ?? "").trim();
}

/**
 * Reports whether a provider has been set up and should appear in the
 * configured Providers list rather than the "+ Add Provider" catalog.
 */
export function isProviderConfigured(p: ProviderSummaryInput): boolean {
  if (typeof p.configured === "boolean") {
    return p.configured;
  }
  if (p.isCustom) return true;
  const hasModels =
    (p.globalActiveModels?.length ?? 0) > 0 || (p.activeModels?.length ?? 0) > 0;
  if (p.id === "gemini-enterprise") {
    return hasModels || effectiveField(p, "engine") !== "" || effectiveField(p, "project") !== "";
  }
  if (p.id === "gemini-vertex") {
    return (
      hasModels ||
      effectiveField(p, "project") !== "" ||
      effectiveField(p, "credentialsFile") !== "" ||
      p.credentialStatus === "stored"
    );
  }
  return hasModels || (p.credentialStatus !== undefined && p.credentialStatus !== "missing");
}

/**
 * Reports whether a provider has the required connection fields and
 * credentials to query models from its endpoint. Unready providers skip
 * auto-discovery and prompt the user to finish Connection setup first.
 */
export function isProviderReadyForDiscovery(p: ProviderSummaryInput): boolean {
  const status = (p.credentialStatus ?? "").trim();
  if (p.id === "gemini-enterprise") {
    const hasEngine = effectiveField(p, "engine") !== "";
    const hasProject = effectiveField(p, "project") !== "";
    const hasCred = status === "adc" || status === "file";
    return hasEngine && hasProject && hasCred;
  }
  if (p.id === "gemini-vertex") {
    const hasProject = effectiveField(p, "project") !== "";
    const hasCred = status === "stored" || status === "file" || status === "adc";
    return hasProject && hasCred;
  }
  if (p.id === "gemini-apikey") {
    if (status === "") return isProviderConfigured(p);
    return status === "stored" || status === "env";
  }
  const baseUrl = (p.customDef?.baseUrl ?? effectiveField(p, "baseUrl")).trim();
  if (baseUrl === "") return false;
  if (status === "" || status === "stored" || status === "env" || status === "none") return true;
  if (status === "missing") {
    return (p.customDef?.apiKeyEnvVar ?? "").trim() === "";
  }
  return false;
}

function humanCredentialLabel(providerId: string, status: string, keylessCustom = false): string {
  switch (status) {
    case "stored":
      return providerId === "gemini-vertex" ? "Service account saved" : "API key saved";
    case "env":
      return "Env key";
    case "adc":
      return "ADC detected";
    case "file":
      return "Credentials file";
    case "none":
      return "Local endpoint";
    default:
      return keylessCustom ? "No API key" : "Credentials needed";
  }
}

/**
 * Produces the calm, single-line status summary displayed under a provider's
 * name in the Providers list (never showing a single random model ID).
 */
export function formatProviderRowSummary(
  p: ProviderSummaryInput,
  scope: CuratorScope,
): ProviderRowSummary {
  const scopedModels =
    scope === "project" && p.projectActiveModels && p.projectActiveModels.length > 0
      ? p.projectActiveModels
      : p.globalActiveModels && p.globalActiveModels.length > 0
        ? p.globalActiveModels
        : p.activeModels ?? [];
  const modelCount = scopedModels.length;
  const ready = isProviderReadyForDiscovery(p);
  const status = (p.credentialStatus ?? "").trim();
  const keylessCustom =
    ready && p.isCustom && (status === "" || status === "missing") && (p.customDef?.apiKeyEnvVar ?? "").trim() === "";
  const credLabel = humanCredentialLabel(p.id, status, keylessCustom);

  if (!ready) {
    if (p.id === "gemini-enterprise") {
      if (effectiveField(p, "project") === "" || effectiveField(p, "engine") === "") {
        return { statusText: "Needs project & engine ID", modelCount, ready: false };
      }
      return { statusText: "Needs gcloud ADC login", modelCount, ready: false };
    }
    if (p.id === "gemini-vertex" && effectiveField(p, "project") === "") {
      return { statusText: "Needs Google Cloud project", modelCount, ready: false };
    }
    return { statusText: credLabel, modelCount, ready: false };
  }

  const modelsPart =
    modelCount === 0
      ? "No models enabled"
      : modelCount === 1
        ? "1 model enabled"
        : `${modelCount} models enabled`;
  return {
    statusText: `${modelsPart} · ${credLabel}`,
    modelCount,
    ready: true,
  };
}
