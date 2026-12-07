import assert from "node:assert/strict";
import test from "node:test";
import {
  FILES_TAB_ID,
  PanelTabStore,
  buildBreadcrumbs,
  fileTabId,
  planTabId,
} from "../src/panel_tabs.ts";
import { resolveFileVisual } from "../src/file_icons.ts";

test("PanelTabStore preview replacement, pinning, dirty auto-pin, and close fallback", () => {
  const store = new PanelTabStore();
  assert.equal(store.getActiveId(), FILES_TAB_ID);
  assert.equal(store.isEditorTierActive(), false);

  // First single-click opens a preview tab.
  const r1 = store.openTab({
    id: fileTabId("src/a.ts"),
    kind: "file",
    title: "a.ts",
    path: "src/a.ts",
    preview: true,
    closable: true,
  });
  assert.equal(r1.evictedTabId, null);
  assert.equal(store.isEditorTierActive(), true);

  // Second single-click replaces the clean preview tab in place.
  const r2 = store.openTab({
    id: fileTabId("src/b.ts"),
    kind: "file",
    title: "b.ts",
    path: "src/b.ts",
    preview: true,
    closable: true,
  });
  assert.equal(r2.evictedTabId, fileTabId("src/a.ts"));
  assert.deepEqual(
    store.getTabs().map((t) => t.id),
    [FILES_TAB_ID, fileTabId("src/b.ts")],
  );

  // Marking dirty pins the tab so the next preview open will NOT evict it.
  store.setTabDirty(fileTabId("src/b.ts"), true);
  assert.equal(store.findTab(fileTabId("src/b.ts"))?.preview, false);

  const r3 = store.openTab({
    id: fileTabId("src/c.ts"),
    kind: "file",
    title: "c.ts",
    path: "src/c.ts",
    preview: true,
    closable: true,
  });
  assert.equal(r3.evictedTabId, null);
  assert.deepEqual(store.persistedOpenFilePaths(), ["src/b.ts"]);
});

test("PanelTabStore back/forward navigation, session plan swap, and folder rename remap", () => {
  const store = new PanelTabStore();
  store.openTab({
    id: fileTabId("pkg/old/main.go"),
    kind: "file",
    title: "main.go",
    path: "pkg/old/main.go",
    preview: false,
    closable: true,
  });
  store.openTab({
    id: planTabId("docs/plans/p1.md"),
    kind: "plan",
    title: "Plan 1",
    path: "docs/plans/p1.md",
    closable: true,
  });

  assert.equal(store.canGoBack(), true);
  assert.equal(store.goBack(), fileTabId("pkg/old/main.go"));
  assert.equal(store.canGoForward(), true);
  assert.equal(store.goForward(), planTabId("docs/plans/p1.md"));

  // Renaming parent folder updates file tab ID, title, path, and history stack.
  const remapped = store.remapPaths("pkg/old", "pkg/new");
  assert.equal(remapped.length, 1);
  assert.equal(remapped[0]?.newId, fileTabId("pkg/new/main.go"));
  assert.equal(store.goBack(), fileTabId("pkg/new/main.go"));

  // Swapping session plan tabs preserves workspace file tabs.
  const removed = store.replacePlanTabs([], null);
  assert.deepEqual(removed, [planTabId("docs/plans/p1.md")]);
  assert.ok(store.findTab(fileTabId("pkg/new/main.go")));
});

test("buildBreadcrumbs and resolveFileVisual cover nested paths and common file types", () => {
  const crumbs = buildBreadcrumbs(
    {
      id: fileTabId("website/public/.gitignore"),
      kind: "file",
      title: ".gitignore",
      path: "website/public/.gitignore",
      closable: true,
    },
    "sagittarius",
  );
  assert.deepEqual(crumbs, [
    { label: "website", dirPath: "website", isCurrent: false },
    { label: "public", dirPath: "website/public", isCurrent: false },
    { label: ".gitignore", isCurrent: true },
  ]);
  assert.equal(resolveFileVisual(".gitignore")?.glyph, "git");
  assert.equal(resolveFileVisual("server.go")?.glyph, "GO");
  assert.equal(resolveFileVisual("workspace.ts")?.glyph, "TS");
});

test("PanelTabStore.remapPaths preserves leaf title on folder rename and evicts stale collided tab", () => {
  const store = new PanelTabStore();
  // Stale (deleted) tab at lib/app.ts + active tab at src/app.ts:
  store.openTab({
    id: fileTabId("lib/app.ts"),
    kind: "file",
    title: "app.ts",
    path: "lib/app.ts",
    deleted: true,
    preview: false,
    closable: true,
  });
  store.openTab({
    id: fileTabId("src/app.ts"),
    kind: "file",
    title: "app.ts",
    path: "src/app.ts",
    preview: false,
    closable: true,
  });

  const remapped = store.remapPaths("src", "lib");
  assert.deepEqual(remapped, [
    {
      oldId: fileTabId("src/app.ts"),
      newId: fileTabId("lib/app.ts"),
      newPath: "lib/app.ts",
    },
  ]);
  const fileTabs = store.getTabs().filter((t) => t.kind === "file");
  assert.equal(fileTabs.length, 1);
  assert.equal(fileTabs[0]?.title, "app.ts");
  assert.equal(fileTabs[0]?.deleted, undefined);
});

test("PanelTabStore.remapPaths preserves a colliding dirty tab under a detached ID", () => {
  const store = new PanelTabStore();
  store.openTab({
    id: fileTabId("b.txt"),
    kind: "file",
    title: "b.txt",
    path: "b.txt",
    dirty: true,
    deleted: true,
    preview: false,
    closable: true,
  });
  store.openTab({
    id: fileTabId("a.txt"),
    kind: "file",
    title: "a.txt",
    path: "a.txt",
    preview: false,
    closable: true,
  });

  const remapped = store.remapPaths("a.txt", "b.txt");
  assert.equal(remapped.length, 2);
  assert.equal(remapped[0]?.oldId, fileTabId("b.txt"));
  assert.match(remapped[0]?.newId ?? "", /^file:b\.txt#unsaved-\d+$/);
  assert.equal(remapped[1]?.oldId, fileTabId("a.txt"));
  assert.equal(remapped[1]?.newId, fileTabId("b.txt"));

  const fileTabs = store.getTabs().filter((t) => t.kind === "file");
  assert.equal(fileTabs.length, 2);
  const preserved = fileTabs.find((t) => t.dirty);
  assert.ok(preserved);
  assert.equal(preserved?.deleted, true);
  assert.equal(preserved?.title, "b.txt (unsaved)");
});
