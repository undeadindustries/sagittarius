import assert from "node:assert/strict";
import { performance } from "node:perf_hooks";
import test from "node:test";
import {
  addCustomModelId,
  computeCuratorView,
  formatProviderRowSummary,
  isProviderConfigured,
  isProviderReadyForDiscovery,
  mergeCatalogAndActive,
  normalizeProviderBaseUrl,
  selectModels,
  toggleChecked,
  unselectModels,
  validateCuratorSave,
} from "../src/model_curator_model.ts";

/**
 * Generates a realistic 500-model OpenRouter-scale catalog spanning major vendors,
 * single-model vendors, and bare local model names.
 */
function buildOpenRouterScaleCatalog() {
  const vendors = [
    { prefix: "anthropic", count: 80, tag: "claude" },
    { prefix: "openai", count: 95, tag: "gpt" },
    { prefix: "google", count: 75, tag: "gemini" },
    { prefix: "meta-llama", count: 90, tag: "llama-3.3" },
    { prefix: "qwen", count: 80, tag: "qwen-2.5-coder" },
    { prefix: "deepseek", count: 40, tag: "deepseek-r1" },
    { prefix: "mistralai", count: 35, tag: "mistral-large" },
  ];
  const models = [];
  for (const v of vendors) {
    for (let i = 0; i < v.count; i += 1) {
      const suffix = i % 10 === 0 ? ":free" : "";
      models.push(`${v.prefix}/${v.tag}-${String(i).padStart(3, "0")}-instruct${suffix}`);
    }
  }
  // 495 vendor-grouped models + 3 singleton vendor models + 2 bare models = 500 total.
  models.push(
    "solo-vendor-a/experimental-v1",
    "solo-vendor-b/preview-7b",
    "solo-vendor-c/alpha",
    "local-finetune-v1",
    "bare-reasoning-model",
  );
  assert.equal(models.length, 500);
  return models;
}

test("mergeCatalogAndActive preserves discovery order and retains missing active/current models", () => {
  const discovered = [
    "  openai/gpt-4o  ",
    "anthropic/claude-sonnet-4-6",
    "openai/gpt-4o",
    "",
    "   ",
    "google/gemini-2.5-pro",
  ];
  const active = [
    "anthropic/claude-sonnet-4-6",
    "  custom/offline-finetune  ",
    "local/retired-from-discovery",
    "",
  ];

  const merged = mergeCatalogAndActive(discovered, active, "  live/pinned-model  ");
  assert.deepEqual(merged, [
    "openai/gpt-4o",
    "anthropic/claude-sonnet-4-6",
    "google/gemini-2.5-pro",
    "custom/offline-finetune",
    "local/retired-from-discovery",
    "live/pinned-model",
  ]);

  // When discovery fails (empty list), active and currentModel still populate the catalog.
  const offlineCatalog = mergeCatalogAndActive([], ["qwen3-coder-30b"], "qwen3-coder-30b");
  assert.deepEqual(offlineCatalog, ["qwen3-coder-30b"]);
});

test("computeCuratorView handles 500-model catalog tabs, global counts, multi-token queries, and vendor prefixes", () => {
  const discovered = buildOpenRouterScaleCatalog();
  const catalog = mergeCatalogAndActive(
    discovered,
    ["anthropic/claude-000-instruct:free", "custom-org/missing-from-discovery"],
    "offline-local-model",
  );
  assert.equal(catalog.length, 502);

  const initialChecked = new Set([
    "anthropic/claude-000-instruct:free",
    "openai/gpt-001-instruct",
    "qwen/qwen-2.5-coder-010-instruct:free",
    "custom-org/missing-from-discovery",
  ]);

  // Unfiltered All tab: global counts and unfiltered bulk labels.
  const allView = computeCuratorView({
    catalog,
    checked: initialChecked,
    query: "",
    tab: "all",
  });
  assert.equal(allView.totalCount, 502);
  assert.equal(allView.checkedCount, 4);
  assert.equal(allView.uncheckedCount, 498);
  assert.equal(allView.visibleModels.length, 502);
  assert.equal(allView.selectActionLabel, "Select All (502)");
  assert.equal(allView.clearActionLabel, "Clear All");

  // Only prefixes with >= 2 models appear, sorted alphabetically.
  assert.deepEqual(allView.vendorPrefixes, [
    "anthropic",
    "deepseek",
    "google",
    "meta-llama",
    "mistralai",
    "openai",
    "qwen",
  ]);

  // Checked tab keeps global counts intact while slicing visible rows and updating action labels.
  const checkedView = computeCuratorView({
    catalog,
    checked: initialChecked,
    query: "",
    tab: "checked",
  });
  assert.equal(checkedView.totalCount, 502);
  assert.equal(checkedView.checkedCount, 4);
  assert.equal(checkedView.uncheckedCount, 498);
  assert.equal(checkedView.visibleModels.length, 4);
  assert.equal(checkedView.selectActionLabel, "Select Filtered (4)");
  assert.equal(checkedView.clearActionLabel, "Clear Filtered (4)");

  // Unchecked tab also keeps global Checked (4) count visible.
  const uncheckedView = computeCuratorView({
    catalog,
    checked: initialChecked,
    query: "",
    tab: "unchecked",
  });
  assert.equal(uncheckedView.totalCount, 502);
  assert.equal(uncheckedView.checkedCount, 4);
  assert.equal(uncheckedView.uncheckedCount, 498);
  assert.equal(uncheckedView.visibleModels.length, 498);
  assert.equal(uncheckedView.selectActionLabel, "Select Filtered (498)");
  assert.equal(uncheckedView.clearActionLabel, "Clear Filtered (498)");

  // Multi-token case-insensitive query across vendor prefix + model name + suffix.
  const filteredQueryView = computeCuratorView({
    catalog,
    checked: initialChecked,
    query: "  QWEN  :FREE  coder ",
    tab: "all",
  });
  // qwen has 80 models (0..79), every 10th has :free -> 8 models.
  assert.equal(filteredQueryView.visibleModels.length, 8);
  assert.ok(filteredQueryView.visibleModels.every((m) => m.startsWith("qwen/") && m.endsWith(":free")));
  assert.equal(filteredQueryView.totalCount, 502);
  assert.equal(filteredQueryView.checkedCount, 4);
  assert.equal(filteredQueryView.uncheckedCount, 498);
  assert.equal(filteredQueryView.selectActionLabel, "Select Filtered (8)");
  assert.equal(filteredQueryView.clearActionLabel, "Clear Filtered (8)");

  // Combined tab + query intersection.
  const checkedQwenFreeView = computeCuratorView({
    catalog,
    checked: initialChecked,
    query: "qwen :free",
    tab: "checked",
  });
  assert.deepEqual(checkedQwenFreeView.visibleModels, ["qwen/qwen-2.5-coder-010-instruct:free"]);
});

test("toggleChecked, selectModels, and unselectModels operate immutably on filtered subsets", () => {
  const catalog = buildOpenRouterScaleCatalog();
  const original = new Set(["anthropic/claude-000-instruct:free", "openai/gpt-001-instruct"]);

  // Toggle on and off without mutating original.
  const afterAdd = toggleChecked(original, "google/gemini-002-instruct");
  assert.equal(original.size, 2);
  assert.equal(afterAdd.size, 3);
  assert.ok(afterAdd.has("google/gemini-002-instruct"));

  const afterRemove = toggleChecked(afterAdd, "openai/gpt-001-instruct");
  assert.equal(afterAdd.size, 3);
  assert.deepEqual(
    Array.from(afterRemove).sort(),
    ["anthropic/claude-000-instruct:free", "google/gemini-002-instruct"],
  );

  // Select Filtered: select only deepseek models (40) without disturbing existing checked models.
  const deepseekView = computeCuratorView({
    catalog,
    checked: afterRemove,
    query: "deepseek/",
    tab: "all",
  });
  assert.equal(deepseekView.visibleModels.length, 40);
  const withDeepseek = selectModels(afterRemove, deepseekView.visibleModels);
  assert.equal(afterRemove.size, 2);
  assert.equal(withDeepseek.size, 42);

  // Clear Filtered: clear only deepseek :free models (4), keeping the remaining 36 deepseek + 2 other models.
  const deepseekFreeView = computeCuratorView({
    catalog,
    checked: withDeepseek,
    query: "deepseek/ :free",
    tab: "all",
  });
  assert.equal(deepseekFreeView.visibleModels.length, 4);
  const afterClearFiltered = unselectModels(withDeepseek, deepseekFreeView.visibleModels);
  assert.equal(withDeepseek.size, 42);
  assert.equal(afterClearFiltered.size, 38);
  assert.ok(afterClearFiltered.has("anthropic/claude-000-instruct:free"));
  assert.ok(afterClearFiltered.has("google/gemini-002-instruct"));
  assert.ok(afterClearFiltered.has("deepseek/deepseek-r1-001-instruct"));
  assert.ok(!afterClearFiltered.has("deepseek/deepseek-r1-000-instruct:free"));
});

test("addCustomModelId trims, rejects empty, avoids duplicates, and marks model checked", () => {
  const baseCatalog = ["openai/gpt-4o", "anthropic/claude-sonnet-4-6"];
  const baseChecked = new Set(["openai/gpt-4o"]);

  // Empty / whitespace rejected cleanly.
  const emptyRes = addCustomModelId(baseCatalog, baseChecked, "   ");
  assert.equal(emptyRes.added, null);
  assert.deepEqual(emptyRes.catalog, baseCatalog);
  assert.deepEqual(Array.from(emptyRes.checked), ["openai/gpt-4o"]);
  assert.notEqual(emptyRes.catalog, baseCatalog);

  // New custom model appended and checked.
  const addedRes = addCustomModelId(baseCatalog, baseChecked, "  my-vllm/qwen3-32b  ");
  assert.equal(addedRes.added, "my-vllm/qwen3-32b");
  assert.deepEqual(addedRes.catalog, [
    "openai/gpt-4o",
    "anthropic/claude-sonnet-4-6",
    "my-vllm/qwen3-32b",
  ]);
  assert.ok(addedRes.checked.has("my-vllm/qwen3-32b"));
  assert.equal(baseChecked.size, 1);

  // Existing unchecked model is not duplicated in catalog, but gets checked.
  const existingRes = addCustomModelId(
    addedRes.catalog,
    addedRes.checked,
    " anthropic/claude-sonnet-4-6 ",
  );
  assert.equal(existingRes.added, "anthropic/claude-sonnet-4-6");
  assert.equal(existingRes.catalog.length, 3);
  assert.ok(existingRes.checked.has("anthropic/claude-sonnet-4-6"));
});

test("validateCuratorSave blocks empty global save and permits empty project save", () => {
  const globalEmpty = validateCuratorSave(new Set(), "global");
  assert.deepEqual(globalEmpty, {
    ok: false,
    error: "Select at least one model before saving.",
  });

  const globalWhitespaceOnly = validateCuratorSave(new Set(["   "]), "global");
  assert.equal(globalWhitespaceOnly.ok, false);

  const globalValid = validateCuratorSave(
    new Set(["anthropic/claude-sonnet-4-6", "openai/gpt-4o"]),
    "global",
    ["openai/gpt-4o", "google/gemini-2.5-pro", "anthropic/claude-sonnet-4-6"],
  );
  assert.deepEqual(globalValid, {
    ok: true,
    models: ["openai/gpt-4o", "anthropic/claude-sonnet-4-6"],
  });

  // Project scope allows 0 models (clears project override) as well as non-empty overrides.
  const projectEmpty = validateCuratorSave(new Set(), "project");
  assert.deepEqual(projectEmpty, { ok: true, models: [] });

  const projectNonEmpty = validateCuratorSave(new Set(["openai/gpt-4o-mini"]), "project");
  assert.deepEqual(projectNonEmpty, { ok: true, models: ["openai/gpt-4o-mini"] });
});

test("normalizeProviderBaseUrl matches TUI composeAddURL across local, LAN, IPv6, and full URLs", () => {
  // Empty / whitespace
  assert.equal(normalizeProviderBaseUrl(""), "");
  assert.equal(normalizeProviderBaseUrl("   "), "");

  // Exact parity with internal/ui/providersdialog/url_test.go TestComposeAddURL
  assert.equal(normalizeProviderBaseUrl("127.0.0.1:8000"), "http://127.0.0.1:8000");
  assert.equal(normalizeProviderBaseUrl("127.0.0.1:8000", ""), "http://127.0.0.1:8000");
  assert.equal(normalizeProviderBaseUrl("127.0.0.1"), "http://127.0.0.1:8000");
  assert.equal(normalizeProviderBaseUrl("127.0.0.1", "1234"), "http://127.0.0.1:1234");
  assert.equal(normalizeProviderBaseUrl("http://127.0.0.1:8000"), "http://127.0.0.1:8000");
  assert.equal(normalizeProviderBaseUrl("https://api.example.com"), "https://api.example.com");
  assert.equal(normalizeProviderBaseUrl("http://127.0.0.1", "9000"), "http://127.0.0.1:9000");

  // Case-insensitive http/https schemes, paths, localhost, .local, LAN IPs, IPv6
  assert.equal(
    normalizeProviderBaseUrl("  HTTPS://openrouter.ai/api/v1  "),
    "https://openrouter.ai/api/v1",
  );
  assert.equal(
    normalizeProviderBaseUrl("HTTP://localhost:8000/v1"),
    "http://localhost:8000/v1",
  );
  assert.equal(normalizeProviderBaseUrl("localhost"), "http://localhost:8000");
  assert.equal(normalizeProviderBaseUrl("localhost/v1"), "http://localhost:8000/v1");
  assert.equal(normalizeProviderBaseUrl("localhost:11434/v1"), "http://localhost:11434/v1");
  assert.equal(normalizeProviderBaseUrl("localhost:80/v1"), "http://localhost:80/v1");
  assert.equal(normalizeProviderBaseUrl("[::1]"), "http://[::1]:8000");
  assert.equal(normalizeProviderBaseUrl("[::1]:8000/v1"), "http://[::1]:8000/v1");
  assert.equal(normalizeProviderBaseUrl("::1"), "http://[::1]:8000");
  assert.equal(normalizeProviderBaseUrl("gpu-box.local"), "http://gpu-box.local:8000");
  assert.equal(normalizeProviderBaseUrl("gpu-box.local:8000/v1"), "http://gpu-box.local:8000/v1");
  assert.equal(normalizeProviderBaseUrl("192.168.1.50:8080/v1"), "http://192.168.1.50:8080/v1");
  assert.equal(normalizeProviderBaseUrl("10.0.0.12/v1"), "http://10.0.0.12:8000/v1");

  // Non-http(s) schemes are returned trimmed without double-prefixing so backend rejects cleanly.
  assert.equal(normalizeProviderBaseUrl("  ftp://host  "), "ftp://host");
});

test("500-model curator projection runs well under 10ms", () => {
  const catalog = buildOpenRouterScaleCatalog();
  const checked = new Set(catalog.filter((_, idx) => idx % 7 === 0));

  // Warmup once so JIT compilation noise does not skew measurement.
  computeCuratorView({ catalog, checked, query: "openai instruct", tab: "all" });

  const start = performance.now();
  const view = computeCuratorView({
    catalog,
    checked,
    query: "meta-llama instruct",
    tab: "unchecked",
  });
  const elapsedMs = performance.now() - start;

  assert.ok(view.visibleModels.length > 0);
  assert.ok(
    elapsedMs < 10,
    `Expected 500-model computeCuratorView < 10ms, took ${elapsedMs.toFixed(3)}ms`,
  );
});

test("isProviderConfigured and isProviderReadyForDiscovery gate discovery cleanly", () => {
  const unconfiguredVertex = {
    id: "gemini-vertex",
    isCustom: false,
    configured: false,
    credentialStatus: "adc",
    effectiveSettings: {},
  };
  assert.equal(isProviderConfigured(unconfiguredVertex), false);
  assert.equal(isProviderReadyForDiscovery(unconfiguredVertex), false);

  const enterpriseMissingEngine = {
    id: "gemini-enterprise",
    isCustom: false,
    configured: true,
    credentialStatus: "adc",
    effectiveSettings: { project: "my-enterprise-project" },
  };
  assert.equal(isProviderConfigured(enterpriseMissingEngine), true);
  assert.equal(isProviderReadyForDiscovery(enterpriseMissingEngine), false);
  assert.equal(
    formatProviderRowSummary(enterpriseMissingEngine, "global").statusText,
    "Needs project & engine ID",
  );

  const enterpriseReady = {
    id: "gemini-enterprise",
    isCustom: false,
    configured: true,
    credentialStatus: "adc",
    effectiveSettings: { project: "my-enterprise-project", engine: "my-enterprise-app" },
    globalActiveModels: ["default", "gemini-4-hydrogen"],
  };
  assert.equal(isProviderReadyForDiscovery(enterpriseReady), true);
  assert.deepEqual(formatProviderRowSummary(enterpriseReady, "global"), {
    statusText: "2 models enabled · ADC detected",
    modelCount: 2,
    ready: true,
  });

  const localVllm = {
    id: "local-gpu",
    isCustom: true,
    configured: true,
    credentialStatus: "none",
    customDef: { baseUrl: "http://localhost:8000/v1" },
    globalActiveModels: ["qwen-3"],
  };
  assert.equal(isProviderReadyForDiscovery(localVllm), true);
  assert.equal(
    formatProviderRowSummary(localVllm, "global").statusText,
    "1 model enabled · Local endpoint",
  );

  const lanIpKeyless = {
    id: "lan-vllm",
    isCustom: true,
    configured: true,
    credentialStatus: "missing",
    customDef: { baseUrl: "http://192.168.1.20:8000/v1", apiKeyEnvVar: "" },
    globalActiveModels: ["qwen3-32b"],
  };
  assert.equal(isProviderReadyForDiscovery(lanIpKeyless), true);
  assert.deepEqual(formatProviderRowSummary(lanIpKeyless, "global"), {
    statusText: "1 model enabled · No API key",
    modelCount: 1,
    ready: true,
  });

  const lanHostKeyless = {
    id: "gpu-box",
    isCustom: true,
    configured: true,
    credentialStatus: "missing",
    customDef: { baseUrl: "http://gpu-box:8000/v1" },
  };
  assert.equal(isProviderReadyForDiscovery(lanHostKeyless), true);
  assert.deepEqual(formatProviderRowSummary(lanHostKeyless, "global"), {
    statusText: "No models enabled · No API key",
    modelCount: 0,
    ready: true,
  });

  const customRequiringKey = {
    id: "openrouter",
    isCustom: true,
    configured: true,
    credentialStatus: "missing",
    customDef: { baseUrl: "https://openrouter.ai/api/v1", apiKeyEnvVar: "OPENROUTER_API_KEY" },
  };
  assert.equal(isProviderReadyForDiscovery(customRequiringKey), false);
  assert.deepEqual(formatProviderRowSummary(customRequiringKey, "global"), {
    statusText: "Credentials needed",
    modelCount: 0,
    ready: false,
  });

  const customMissingUrl = {
    id: "empty-custom",
    isCustom: true,
    configured: true,
    credentialStatus: "missing",
    customDef: { baseUrl: "" },
  };
  assert.equal(isProviderReadyForDiscovery(customMissingUrl), false);
});
