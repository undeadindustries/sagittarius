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

test("WorkspaceFileOpsHistory rolls back partial batch-rename undo on conflict and supports undoSpecific", async () => {
  const { files, driver } = createFakeDriver();
  const hist = new WorkspaceFileOpsHistory();
  const ws = "/repo";

  await driver.rename("src/a.ts", "dst/a.ts");
  await driver.rename("src/b.ts", "dst/b.ts");
  const op1 = {
    kind: "rename",
    moves: [
      { from: "src/a.ts", to: "dst/a.ts" },
      { from: "src/b.ts", to: "dst/b.ts" },
    ],
  };
  hist.record(ws, op1);

  // Create external conflict at src/a.ts so item 2 works (dst/b.ts -> src/b.ts) then item 1 fails!
  files.add("src/a.ts");
  await assert.rejects(() => hist.undo(ws, driver), /conflict/);
  // dst/b.ts must have been rolled back so retry works cleanly once blocker is cleared!
  assert.equal(files.has("dst/b.ts"), true);
  assert.equal(files.has("src/b.ts"), false);

  files.delete("src/a.ts");
  await hist.undo(ws, driver);
  assert.equal(files.has("src/a.ts"), true);
  assert.equal(files.has("src/b.ts"), true);

  // undoSpecific refuses to undo a superseded op when a newer op is on top.
  await driver.create("src/first.ts");
  const firstOp = { kind: "create", createdPath: "src/first.ts", entryKind: "file" };
  hist.record(ws, firstOp);
  await driver.create("src/second.ts");
  const secondOp = { kind: "create", createdPath: "src/second.ts", entryKind: "file" };
  hist.record(ws, secondOp);

  const skipped = await hist.undoSpecific(ws, firstOp, driver);
  assert.equal(skipped, null);
  assert.equal(files.has("src/second.ts"), true);
  const applied = await hist.undoSpecific(ws, secondOp, driver);
  assert.ok(applied);
  assert.equal(files.has("src/second.ts"), false);
});

test("WorkspaceFileOpsHistory serializes concurrent undo calls and rewrites partial trash restores", async () => {
  const order = [];
  const hist = new WorkspaceFileOpsHistory();
  const ws = "/repo";

  hist.record(ws, { kind: "create", createdPath: "first.txt", entryKind: "file" });
  hist.record(ws, { kind: "create", createdPath: "second.txt", entryKind: "file" });

  let releaseFirst;
  const gate = new Promise((r) => {
    releaseFirst = r;
  });
  const slowDriver = {
    async create() {},
    async rename() {},
    async copy() {},
    async trash(paths) {
      order.push(`start:${paths[0]}`);
      if (paths[0] === "second.txt") {
        await gate;
      }
      order.push(`end:${paths[0]}`);
      return paths.map((p, i) => ({ path: p, trashId: `t-${i}` }));
    },
    async restore() {
      return { restoredPaths: [], conflicts: [] };
    },
  };

  const p1 = hist.undo(ws, slowDriver);
  const p2 = hist.undo(ws, slowDriver);
  releaseFirst();
  await Promise.all([p1, p2]);
  assert.deepEqual(order, [
    "start:second.txt",
    "end:second.txt",
    "start:first.txt",
    "end:first.txt",
  ]);

  // Partial restore: a.txt restores, b.txt conflicts -> retry only asks for b's trashId.
  const restoreCalls = [];
  const partialDriver = {
    async create() {},
    async rename() {},
    async copy() {},
    async trash() {
      return [];
    },
    async restore(ids) {
      restoreCalls.push([...ids]);
      if (ids.length === 2) {
        return { restoredPaths: ["a.txt"], conflicts: ["b.txt"] };
      }
      return { restoredPaths: ["b.txt"], conflicts: [] };
    },
  };

  hist.record(ws, {
    kind: "trash",
    trashed: [
      { path: "a.txt", trashId: "t-a" },
      { path: "b.txt", trashId: "t-b" },
    ],
  });

  await assert.rejects(() => hist.undo(ws, partialDriver), /b\.txt already exists/);
  await hist.undo(ws, partialDriver);
  assert.deepEqual(restoreCalls, [["t-a", "t-b"], ["t-b"]]);
});

test("WorkspaceFileOpsHistory records cross-workspace copy on destination only and cut on both stacks", async () => {
  const src = createFakeDriver();
  const dst = createFakeDriver();
  const hist = new WorkspaceFileOpsHistory();

  // Cross-workspace copy: only destination stack receives an op.
  dst.files.add("dst/a.ts");
  const copyPair = hist.recordCrossWorkspacePaste({
    srcWsKey: "/src-repo",
    dstWsKey: "/dst-repo",
    mode: "copy",
    createdPaths: ["dst/a.ts"],
  });
  assert.ok(copyPair.dstOp);
  assert.equal(copyPair.srcOp, null);
  assert.equal(hist.canUndo("/dst-repo"), true);
  assert.equal(hist.canUndo("/src-repo"), false);

  await hist.undo("/dst-repo", dst.driver);
  assert.equal(dst.files.has("dst/a.ts"), false);

  // Cross-workspace cut: destination gets created paths op and source gets trashed source op.
  const trashedSrc = await src.driver.trash(["src/b.ts"]);
  dst.files.add("dst/b.ts");
  const cutPair = hist.recordCrossWorkspacePaste({
    srcWsKey: "/src-repo",
    dstWsKey: "/dst-repo",
    mode: "cut",
    createdPaths: ["dst/b.ts"],
    trashedSources: trashedSrc,
  });
  assert.ok(cutPair.dstOp);
  assert.ok(cutPair.srcOp);
  assert.equal(hist.canUndo("/dst-repo"), true);
  assert.equal(hist.canUndo("/src-repo"), true);

  // Undoing destination removes pasted file; undoing source restores cut file.
  await hist.undo("/dst-repo", dst.driver);
  assert.equal(dst.files.has("dst/b.ts"), false);
  await hist.undo("/src-repo", src.driver);
  assert.equal(src.files.has("src/b.ts"), true);
});
