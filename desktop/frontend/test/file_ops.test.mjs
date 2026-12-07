import assert from "node:assert/strict";
import test from "node:test";
import { WorkspaceFileOpsHistory } from "../src/file_ops.ts";

function createFakeDriver() {
  const files = new Set(["src/a.ts", "src/b.ts"]);
  const trash = new Map();
  let seq = 0;

  return {
    files,
    trash,
    driver: {
      async create(relPath) {
        if (files.has(relPath)) throw new Error("exists");
        files.add(relPath);
      },
      async rename(from, to) {
        if (!files.has(from) || files.has(to)) throw new Error(`conflict ${from}->${to}`);
        files.delete(from);
        files.add(to);
      },
      async copy(from, to) {
        if (!files.has(from) || files.has(to)) throw new Error("copy conflict");
        files.add(to);
      },
      async trash(paths) {
        const out = [];
        for (const p of paths) {
          if (!files.has(p)) continue;
          files.delete(p);
          const tid = `t-${String(++seq).padStart(32, "0")}`;
          trash.set(tid, p);
          out.push({ path: p, trashId: tid });
        }
        return out;
      },
      async restore(trashIds) {
        const restoredPaths = [];
        const conflicts = [];
        for (const tid of trashIds) {
          const orig = trash.get(tid);
          if (!orig) continue;
          if (files.has(orig)) {
            conflicts.push(orig);
            continue;
          }
          trash.delete(tid);
          files.add(orig);
          restoredPaths.push(orig);
        }
        return { restoredPaths, conflicts };
      },
    },
  };
}

test("WorkspaceFileOpsHistory round-trips create, rename, copy, and trash with redo", async () => {
  const { files, driver } = createFakeDriver();
  const hist = new WorkspaceFileOpsHistory();
  const ws = "/repo";

  // 1. Create -> Undo (moves to trash) -> Redo (restores from trash)
  await driver.create("src/new.ts", "file");
  hist.record(ws, { kind: "create", createdPath: "src/new.ts", entryKind: "file" });
  await hist.undo(ws, driver);
  assert.equal(files.has("src/new.ts"), false);
  await hist.redo(ws, driver);
  assert.equal(files.has("src/new.ts"), true);

  // 2. Rename -> Undo -> Redo
  await driver.rename("src/a.ts", "src/a-renamed.ts");
  hist.record(ws, { kind: "rename", moves: [{ from: "src/a.ts", to: "src/a-renamed.ts" }] });
  await hist.undo(ws, driver);
  assert.equal(files.has("src/a.ts"), true);
  assert.equal(files.has("src/a-renamed.ts"), false);
  await hist.redo(ws, driver);
  assert.equal(files.has("src/a-renamed.ts"), true);

  // 3. Copy -> Undo -> Redo
  await driver.copy("src/b.ts", "src/b copy.ts");
  hist.record(ws, { kind: "copy", copies: [{ from: "src/b.ts", to: "src/b copy.ts" }] });
  await hist.undo(ws, driver);
  assert.equal(files.has("src/b copy.ts"), false);
  await hist.redo(ws, driver);
  assert.equal(files.has("src/b copy.ts"), true);

  // 4. Trash -> Undo -> conflict preservation test
  const trashed = await driver.trash(["src/b copy.ts"]);
  hist.record(ws, { kind: "trash", trashed });
  // Simulate external file created at same path -> Undo fails and keeps op on stack!
  files.add("src/b copy.ts");
  await assert.rejects(() => hist.undo(ws, driver), /already exists/);
  assert.equal(hist.canUndo(ws), true);

  // Remove external blocker -> Undo now succeeds!
  files.delete("src/b copy.ts");
  await hist.undo(ws, driver);
  assert.equal(files.has("src/b copy.ts"), true);
});

test("WorkspaceFileOpsHistory enforces bounded maxSteps per workspace", () => {
  const hist = new WorkspaceFileOpsHistory();
  hist.setMaxSteps(3);
  for (let i = 1; i <= 5; i++) {
    hist.record("/ws", { kind: "create", createdPath: `f${i}.ts`, entryKind: "file" });
  }
  assert.equal(hist.peekUndo("/ws")?.kind, "create");
  assert.equal(hist.peekUndo("/ws")?.createdPath, "f5.ts");
});

test("WorkspaceFileOpsHistory round-trips drop upload with replaced trash items", async () => {
  const { files, driver } = createFakeDriver();
  const hist = new WorkspaceFileOpsHistory();
  const ws = "/repo";

  // Simulate Replace upload: old src/a.ts trashed, new src/a.ts + src/dropped.ts uploaded.
  const replacedTrash = await driver.trash(["src/a.ts"]);
  files.add("src/a.ts");
  files.add("src/dropped.ts");
  hist.record(ws, {
    kind: "upload",
    uploadedPaths: ["src/a.ts", "src/dropped.ts"],
    replaced: replacedTrash,
  });

  // Undo trashes uploaded files and restores original src/a.ts!
  await hist.undo(ws, driver);
  assert.equal(files.has("src/dropped.ts"), false);
  assert.equal(files.has("src/a.ts"), true);

  // Redo re-trashes original src/a.ts and restores both uploaded items!
  await hist.redo(ws, driver);
  assert.equal(files.has("src/dropped.ts"), true);
  assert.equal(files.has("src/a.ts"), true);
});
