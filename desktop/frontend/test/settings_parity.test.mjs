import assert from "node:assert/strict";
import test from "node:test";
import { seedCuratedModels } from "../src/dialogs_providers.ts";
import { SETTINGS_TABS, dialogNameToSettingsTab } from "../src/dialogs_settings_tabs.ts";
import { buildVertexHowToContent } from "../src/vertex_howto.ts";

test("buildVertexHowToContent substitutes project ID and covers ADC + Service Account", () => {
  const withProject = buildVertexHowToContent("team-gemini-enterprise");
  assert.equal(withProject.project, "team-gemini-enterprise");
  assert.ok(withProject.licensingNote.includes("per-seat Gemini Enterprise"));
  assert.ok(withProject.adcSteps.some((s) => (s.command ?? "").includes("gcloud auth application-default login")));
  assert.ok(withProject.adcSteps.some((s) => (s.command ?? "").includes("team-gemini-enterprise")));
  assert.ok(
    withProject.serviceAccountSteps.some((s) =>
      (s.command ?? "").includes("sagittarius-vertex@team-gemini-enterprise.iam.gserviceaccount.com"),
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
  assert.ok(!allText.includes("\u2014"), "guide text should not contain em dashes");
  assert.ok(!/[\u201c\u201d\u2018\u2019]/.test(allText), "guide text should not contain curly quotes");

  const fallback = buildVertexHowToContent("   ");
  assert.equal(fallback.project, "YOUR_PROJECT_ID");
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
  assert.deepEqual(dialogNameToSettingsTab("prompts"), { tab: "prompts" });
  assert.deepEqual(dialogNameToSettingsTab("memory"), { tab: "prompts" });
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
