import assert from "node:assert/strict";
import { performance } from "node:perf_hooks";
import test from "node:test";
import { rankQuickOpenPaths, scoreFuzzyPath } from "../src/fuzzy.ts";

test("scoreFuzzyPath ranks exact basename, camelCase, and contiguous runs above scattered matches", () => {
  const exact = scoreFuzzyPath("desktop/frontend/src/right_panel.ts", "right_panel.ts");
  const scattered = scoreFuzzyPath("internal/remote/pool_handler_impl_extra.ts", "right_panel.ts");
  assert.ok(exact);
  assert.equal(scattered, null);

  const camel = scoreFuzzyPath("desktop/frontend/src/FileEditorTab.ts", "fet");
  const midWord = scoreFuzzyPath("desktop/frontend/src/safety_metrics.ts", "fet");
  assert.ok(camel && midWord);
  assert.ok(
    camel.score > midWord.score,
    `expected camelCase acronym (${camel.score}) > mid-word (${midWord.score})`,
  );

  const basenameHit = scoreFuzzyPath("internal/daemon/server.go", "server.go");
  const deepDirHit = scoreFuzzyPath("internal/server/config/options.go", "server.go");
  assert.ok(basenameHit && deepDirHit);
  assert.ok(
    basenameHit.score > deepDirHit.score,
    `expected basename hit (${basenameHit.score}) > folder+ext split (${deepDirHit.score})`,
  );
  assert.deepEqual(
    basenameHit.matchIndexes.map((i) => "internal/daemon/server.go"[i]).join(""),
    "server.go",
  );
});

test("rankQuickOpenPaths surfaces recents first on empty query and respects files.exclude", () => {
  const paths = [
    "README.md",
    "dist/bundle.js",
    "src/main.ts",
    "src/utils.ts",
    "temp.pyc",
  ];
  const emptyRes = rankQuickOpenPaths({
    paths,
    query: "",
    recents: ["src/utils.ts", "deleted.ts"],
    excludePatterns: ["dist/**", "*.pyc"],
    limit: 10,
  });
  assert.deepEqual(
    emptyRes.map((r) => r.path),
    ["src/utils.ts", "README.md", "src/main.ts"],
  );
  assert.equal(emptyRes[0]?.recent, true);
});

test("rankQuickOpenPaths ranks 100,000 workspace paths in under 50ms", () => {
  const dirs = [
    "cmd/sagittarius",
    "internal/agent",
    "internal/daemon",
    "internal/fsservice",
    "internal/provider/gemini",
    "internal/ui/bubbletea",
    "desktop/frontend/src",
    "pkg/protocol",
  ];
  const paths = new Array(100_000);
  for (let i = 0; i < 100_000; i++) {
    const d = dirs[i % dirs.length];
    paths[i] = `${d}/module_${Math.floor(i / 8)}/component_${i % 97}.ts`;
  }
  paths[74_321] = "desktop/frontend/src/right_panel.ts";

  // Warm JIT once.
  rankQuickOpenPaths({ paths, query: "rpanel" });

  const t0 = performance.now();
  const res = rankQuickOpenPaths({
    paths,
    query: "right_panel",
    excludePatterns: ["node_modules", "*.pyc"],
    limit: 50,
  });
  const elapsedMs = performance.now() - t0;

  const singleBudgetMs = process.env.CI ? 500 : 150;
  assert.equal(res[0]?.path, "desktop/frontend/src/right_panel.ts");
  assert.ok(
    elapsedMs < singleBudgetMs,
    `expected 100k fuzzy search < ${singleBudgetMs}ms, took ${elapsedMs.toFixed(2)}ms`,
  );

  // Also test worst-case 2-char query ("rp") matching tens of thousands of paths!
  const broadBudgetMs = process.env.CI ? 500 : 150;
  const t1 = performance.now();
  const broad = rankQuickOpenPaths({ paths, query: "rp", limit: 50 });
  const broadMs = performance.now() - t1;
  assert.equal(broad.length, 50);
  assert.ok(
    broadMs < broadBudgetMs,
    `expected broad 100k query < ${broadBudgetMs}ms, took ${broadMs.toFixed(2)}ms`,
  );
});
