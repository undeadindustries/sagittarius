import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import {
  GLOBAL_ONLY_PROVIDER_KEYS,
  describeProviderSetting,
  resolveEnterpriseAuthStatus,
  seedCuratedModels,
} from "../src/dialogs_providers.ts";
import { SETTINGS_TABS, dialogNameToSettingsTab } from "../src/dialogs_settings_tabs.ts";
import { buildEnterpriseHowToContent, buildVertexHowToContent } from "../src/vertex_howto.ts";

test("buildVertexHowToContent separates Vertex pay-as-you-go from Gemini Enterprise and covers ADC + Service Account", () => {
  const withProject = buildVertexHowToContent("team-vertex-billing");
  assert.equal(withProject.project, "team-vertex-billing");
  assert.ok(withProject.licensingNote.includes("aiplatform.googleapis.com"));
  assert.ok(withProject.licensingNote.includes("pay-as-you-go"));
  assert.ok(withProject.licensingNote.includes("Gemini Enterprise Standard or Plus"));
  assert.ok(withProject.licensingNote.includes("per-seat Gemini Enterprise"));
  assert.ok(withProject.adcSteps.some((s) => (s.command ?? "").includes("gcloud auth application-default login")));
  assert.ok(withProject.adcSteps.some((s) => (s.command ?? "").includes("team-vertex-billing")));
  assert.ok(
    withProject.serviceAccountSteps.some((s) =>
      (s.command ?? "").includes("sagittarius-vertex@team-vertex-billing.iam.gserviceaccount.com"),
    ),
  );
  assert.ok(
    withProject.serviceAccountSteps.some((s) => (s.command ?? "").includes("roles/aiplatform.user")),
  );

  // Humanizer check: no em dashes or curly quotes in user-facing guide text.
  const allText = [
    withProject.licensingNote,
    ...withProject.adcSteps.flatMap((s) => [s.title, s.note ?? "", s.command ?? ""]),
    ...withProject.serviceAccountSteps.flatMap((s) => [s.title, s.note ?? "", s.command ?? ""]),
  ].join("\n");
  assert.ok(!allText.includes("\u2014"), "Vertex guide text must not contain em dashes");
  assert.ok(!/[\u201c\u201d\u2018\u2019]/.test(allText), "Vertex guide text must not contain curly quotes");

  const fallback = buildVertexHowToContent("   ");
  assert.equal(fallback.project, "YOUR_PROJECT_ID");
});

test("buildEnterpriseHowToContent covers human ADC streamAssist setup, quota project, IAM roles, and App/Engine ID", () => {
  const guide = buildEnterpriseHowToContent("corp-agentspace", "search-app_123");
  assert.equal(guide.project, "corp-agentspace");
  assert.equal(guide.engine, "search-app_123");
  assert.equal(guide.steps.length, 4);

  assert.ok(guide.licensingNote.includes("discoveryengine.googleapis.com"));
  assert.ok(guide.licensingNote.includes("streamAssist"));
  assert.ok(guide.licensingNote.toLowerCase().includes("service account"));

  assert.equal(guide.steps[0]?.command, "gcloud auth application-default login");
  assert.ok((guide.steps[0]?.note ?? "").toLowerCase().includes("service account"));

  assert.equal(
    guide.steps[1]?.command,
    "gcloud auth application-default set-quota-project corp-agentspace",
  );
  assert.ok((guide.steps[1]?.note ?? "").includes("X-Goog-User-Project"));

  assert.equal(
    guide.steps[2]?.command,
    "gcloud services enable discoveryengine.googleapis.com --project=corp-agentspace",
  );
  assert.ok((guide.steps[2]?.note ?? "").includes("roles/discoveryengine.agentspaceUser"));
  assert.ok((guide.steps[2]?.note ?? "").includes("roles/serviceusage.serviceUsageConsumer"));

  const step4Note = guide.steps[3]?.note ?? "";
  assert.ok(step4Note.includes("Gemini Enterprise (Agentspace)"));
  assert.ok(step4Note.includes("corp-agentspace"));
  assert.ok(step4Note.includes("search-app_123"));
  assert.ok(step4Note.includes("global, us, or eu"));
  assert.ok(step4Note.includes("Test Connection"));

  const allCommands = guide.steps.map((s) => s.command ?? "").join("\n");
  assert.ok(
    !allCommands.includes("iam service-accounts"),
    "Gemini Enterprise guide must never instruct creating a service account",
  );

  const allText = [
    guide.licensingNote,
    ...guide.steps.flatMap((s) => [s.title, s.note ?? "", s.command ?? ""]),
  ].join("\n");
  assert.ok(!allText.includes("\u2014"), "Enterprise guide text must not contain em dashes");
  assert.ok(
    !/[\u201c\u201d\u2018\u2019]/.test(allText),
    "Enterprise guide text must not contain curly quotes",
  );

  const defaults = buildEnterpriseHowToContent("  ", "  ");
  assert.equal(defaults.project, "YOUR_PROJECT_ID");
  assert.equal(defaults.engine, "YOUR_ENGINE_ID");
});

test("gemini-enterprise provider wiring, modal titles, settings metadata, and auth status stay accurate and em-dash free", () => {
  for (const key of ["project", "location", "engine", "assistant", "collection", "credentialsFile"]) {
    assert.ok(GLOBAL_ONLY_PROVIDER_KEYS.has(key), `expected ${key} in GLOBAL_ONLY_PROVIDER_KEYS`);
  }

  assert.equal(describeProviderSetting("gemini-enterprise", "location").placeholder, "global, us, or eu");
  assert.equal(
    describeProviderSetting("gemini-enterprise", "engine").placeholder,
    "Gemini Enterprise App / Engine ID",
  );
  assert.equal(describeProviderSetting("gemini-enterprise", "assistant").placeholder, "default_assistant");
  assert.equal(describeProviderSetting("gemini-enterprise", "collection").placeholder, "default_collection");
  const toolsMeta = describeProviderSetting("gemini-enterprise", "enableTools");
  assert.equal(toolsMeta.defaultOptionLabel, "(default: false)");
  assert.ok((toolsMeta.hint ?? "").includes("false"));
  assert.ok((toolsMeta.hint ?? "").includes("grounded enterprise chat"));
  assert.ok((toolsMeta.hint ?? "").includes("prompt-driven local tools shim"));

  const timeoutMeta = describeProviderSetting("gemini-enterprise", "timeout");
  assert.equal(timeoutMeta.placeholder, "Seconds, e.g. 300 (0 = disabled)");
  assert.ok((timeoutMeta.hint ?? "").toLowerCase().includes("seconds"));

  const firstTokenMeta = describeProviderSetting("gemini-enterprise", "firstTokenTimeout");
  assert.equal(firstTokenMeta.placeholder, "Seconds, e.g. 300 (default: 300, 0 = disabled)");
  assert.ok((firstTokenMeta.hint ?? "").toLowerCase().includes("seconds"));

  const baseProvider = {
    id: "gemini-enterprise",
    displayId: "enterprise",
    displayName: "Gemini Enterprise",
    wireFormat: "gemini-enterprise",
    isCustom: false,
    isActive: false,
  };
  assert.equal(
    resolveEnterpriseAuthStatus(baseProvider).label,
    "Run gcloud auth application-default login",
  );

  // Exact Go ProviderItem.credentialStatus wire enum values: "adc", "file", "missing".
  const adcStatus = resolveEnterpriseAuthStatus({
    ...baseProvider,
    credentialStatus: "adc",
  });
  assert.equal(adcStatus.label, "ADC detected");
  assert.equal(adcStatus.badgeClass, "badge text-bg-success");
  assert.notEqual(adcStatus.detail, "adc");
  assert.ok(adcStatus.detail.includes("Application Default Credentials"));

  const fileStatus = resolveEnterpriseAuthStatus({
    ...baseProvider,
    credentialStatus: "file",
  });
  assert.equal(fileStatus.label, "Credentials file");
  assert.equal(fileStatus.badgeClass, "badge text-bg-success");
  assert.notEqual(fileStatus.detail, "file");
  assert.ok(fileStatus.detail.includes("credentials file"));

  const missingStatus = resolveEnterpriseAuthStatus({
    ...baseProvider,
    credentialStatus: "missing",
  });
  assert.equal(missingStatus.label, "Run gcloud auth application-default login");
  assert.equal(missingStatus.badgeClass, "badge text-bg-warning");
  assert.notEqual(missingStatus.detail, "missing");
  assert.ok(missingStatus.detail.includes("gcloud auth application-default login"));

  assert.equal(
    resolveEnterpriseAuthStatus({
      ...baseProvider,
      globalSettings: { credentialsFile: "~/.config/gcloud/application_default_credentials.json" },
    }).label,
    "Credentials file",
  );
  assert.equal(
    resolveEnterpriseAuthStatus(baseProvider, {
      ok: true,
      message: "Connected via Application Default Credentials to Gemini Enterprise engine app-1 in project p1 (global, model default).",
    }).label,
    "ADC detected",
  );
  assert.equal(
    resolveEnterpriseAuthStatus(baseProvider, {
      ok: true,
      message: "Connected via user credentials file to Gemini Enterprise engine app-1 in project p1 (global, model default).",
    }).label,
    "Credentials file",
  );
  assert.equal(
    resolveEnterpriseAuthStatus(
      { ...baseProvider, credentialStatus: "adc" },
      {
        ok: false,
        message: "no Google user credentials for Gemini Enterprise: run `gcloud auth application-default login`",
      },
    ).label,
    "Run gcloud auth application-default login",
  );
  assert.equal(
    resolveEnterpriseAuthStatus(
      { ...baseProvider, credentialStatus: "adc" },
      {
        ok: false,
        message: "HTTP 401 UNAUTHENTICATED: Request had invalid authentication credentials.",
      },
    ).label,
    "Run gcloud auth application-default login",
  );

  // Non-auth providersTest failures keep offline "ADC detected" / "Credentials file" badges intact.
  const adcProvider = { ...baseProvider, credentialStatus: "adc" };
  const notFoundTest = resolveEnterpriseAuthStatus(adcProvider, {
    ok: false,
    message: "gemini-enterprise streamAssist HTTP 404 NOT_FOUND: Engine apps/bad-engine not found",
  });
  assert.equal(notFoundTest.label, "ADC detected");
  assert.equal(notFoundTest.badgeClass, "badge text-bg-success");

  const missingEngineTest = resolveEnterpriseAuthStatus(adcProvider, {
    ok: false,
    message: "gemini-enterprise: engine is required",
  });
  assert.equal(missingEngineTest.label, "ADC detected");
  assert.equal(missingEngineTest.badgeClass, "badge text-bg-success");

  const filePermissionTest = resolveEnterpriseAuthStatus(
    { ...baseProvider, credentialStatus: "file" },
    {
      ok: false,
      message: "gemini-enterprise streamAssist HTTP 403 PERMISSION_DENIED: missing roles/discoveryengine.agentspaceUser",
    },
  );
  assert.equal(filePermissionTest.label, "Credentials file");
  assert.equal(filePermissionTest.badgeClass, "badge text-bg-success");

  const howtoSrc = readFileSync(new URL("../src/vertex_howto.ts", import.meta.url), "utf8");
  const providersSrc = readFileSync(new URL("../src/dialogs_providers.ts", import.meta.url), "utf8");
  assert.ok(howtoSrc.includes("Google Cloud Vertex AI Setup Guide"));
  assert.ok(!howtoSrc.includes("Vertex AI & Gemini Enterprise Setup Guide"));
  assert.ok(howtoSrc.includes("Google Gemini Enterprise Setup Guide"));
  assert.ok(!howtoSrc.includes("\u2014"), "vertex_howto.ts must contain zero em dashes");

  assert.ok(providersSrc.includes("Google Cloud Vertex AI (pay-as-you-go)"));
  assert.ok(providersSrc.includes("Google Gemini Enterprise (Standard / Plus license)"));
  assert.ok(!providersSrc.includes("Google Cloud Vertex AI / Gemini Enterprise"));
  assert.ok(!providersSrc.includes("\u2014"), "dialogs_providers.ts must contain zero em dashes");
});

test("seedCuratedModels checks activeModels when curated, or only currentModel when uncurated", () => {
  const discovered = ["m1", "m2", "m3", "m4"];

  // Curated set wins.
  const curated = seedCuratedModels(discovered, ["m2", "m4"], "m1");
  assert.deepEqual(Array.from(curated).sort(), ["m2", "m4"]);

  // Uncurated set checks ONLY currentModel (never all N discovered models).
  const uncurated = seedCuratedModels(discovered, [], "m3");
  assert.deepEqual(Array.from(uncurated), ["m3"]);

  // Uncurated with no matching currentModel starts empty.
  const empty = seedCuratedModels(discovered, undefined, "other");
  assert.equal(empty.size, 0);
});

test("dialogNameToSettingsTab maps every settings dialog into the 8-tab shell", () => {
  assert.equal(SETTINGS_TABS.length, 8);
  assert.deepEqual(dialogNameToSettingsTab("settings"), { tab: "general" });
  assert.deepEqual(dialogNameToSettingsTab("providers"), { tab: "providers" });
  assert.deepEqual(dialogNameToSettingsTab("models"), { tab: "models" });
  assert.deepEqual(dialogNameToSettingsTab("modes"), { tab: "modes", subTab: "modes" });
  assert.deepEqual(dialogNameToSettingsTab("subagents"), { tab: "modes", subTab: "subagents" });
  assert.deepEqual(dialogNameToSettingsTab("prompts"), { tab: "prompts", subTab: "prompts" });
  assert.deepEqual(dialogNameToSettingsTab("memory"), { tab: "prompts", subTab: "memory" });
  assert.deepEqual(dialogNameToSettingsTab("mcp"), { tab: "mcp", subTab: "mcp" });
  assert.deepEqual(dialogNameToSettingsTab("tools"), { tab: "mcp", subTab: "tools" });
  assert.deepEqual(dialogNameToSettingsTab("hooks"), { tab: "hooks" });
  assert.deepEqual(dialogNameToSettingsTab("remote-hosts"), { tab: "ssh" });

  // Quick runtime modals stay separate from Settings.
  assert.equal(dialogNameToSettingsTab("command-palette"), null);
  assert.equal(dialogNameToSettingsTab("model-picker"), null);
  assert.equal(dialogNameToSettingsTab("sessions"), null);
  assert.equal(dialogNameToSettingsTab("bgproc"), null);
});
