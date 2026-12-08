import assert from "node:assert/strict";
import test from "node:test";
import {
  filterChangeFiles,
  filterWorktreeFiles,
  formatUpgradeHostMessage,
  groupFilesByTurn,
  isChangesConflictError,
  isChangesStaleError,
  isMethodNotFoundError,
  isTurnActiveError,
  reconcileSelectedPath,
  resolveFileForCallId,
  stepHunkIndex,
} from "../src/changes_model.ts";
import { ChangesClient, ChangesHostUpgradeError } from "../src/changes_client.ts";

test("filterChangeFiles and groupFilesByTurn sort newest-first and preserve accepted turn history", () => {
  const files = [
    {
      path: "src/b.go",
      status: "modified",
      additions: 4,
      deletions: 1,
      turns: [2],
      callIds: ["call-2"],
      pending: true,
    },
  ];
  const turns = [
    { turn: 1, label: "first", files: ["src/a.go"], canReject: true, additions: 2, deletions: 0 },
    { turn: 2, label: "second", files: ["src/b.go"], canReject: true, additions: 4, deletions: 1 },
  ];

  assert.equal(filterChangeFiles(files, "B.GO").length, 1);
  assert.equal(filterChangeFiles(files, "missing").length, 0);

  const groups = groupFilesByTurn(turns, files, "");
  assert.equal(groups.length, 2);
  assert.equal(groups[0].turn.turn, 2);
  assert.equal(groups[0].files[0].pending, true);
  assert.equal(groups[1].turn.turn, 1);
  assert.equal(groups[1].files[0].path, "src/a.go");
  assert.equal(groups[1].files[0].pending, false);

  assert.equal(resolveFileForCallId(files, "call-2")?.path, "src/b.go");
  assert.equal(resolveFileForCallId(files, "nope"), null);
});

test("reconcileSelectedPath, stepHunkIndex, and error classifiers", () => {
  assert.equal(reconcileSelectedPath("b.go", ["a.go", "b.go"]), "b.go");
  assert.equal(reconcileSelectedPath("gone.go", ["a.go", "b.go"]), "a.go");
  assert.equal(reconcileSelectedPath("a.go", []), null);

  assert.equal(stepHunkIndex(-1, 1, 3), 0);
  assert.equal(stepHunkIndex(0, 1, 3), 1);
  assert.equal(stepHunkIndex(2, 1, 3), 2);
  assert.equal(stepHunkIndex(0, -1, 3), 0);
  assert.equal(stepHunkIndex(0, 1, 0), -1);

  assert.equal(isMethodNotFoundError(new Error("jsonrpc -32601: method not found")), true);
  assert.equal(isChangesConflictError(new Error("jsonrpc -32016: modified since agent wrote it")), true);
  assert.equal(isChangesStaleError(new Error("jsonrpc -32020: stale")), true);
  assert.equal(isTurnActiveError(new Error("jsonrpc -32021: active turn")), true);
  assert.equal(formatUpgradeHostMessage("remote-b"), "Update Sagittarius on remote-b to review changes.");

  const wt = filterWorktreeFiles(
    [{ path: "a.go", oldPath: "old.go", status: "renamed", additions: 0, deletions: 0 }],
    "old",
  );
  assert.equal(wt.length, 1);
});

test("ChangesClient drops stale responses across session switch and maps -32601 to upgrade error", async () => {
  let resolveFirst;
  let calls = 0;
  const transport = {
    changesList: () => {
      calls++;
      if (calls === 1) {
        return new Promise((resolve) => {
          resolveFirst = resolve;
        });
      }
      return Promise.reject(new Error("jsonrpc -32601: method not found"));
    },
    changesDiff: async () => ({ path: "", status: "modified", oldHash: "", newHash: "", pending: false }),
    changesReject: async () => ({ seq: 1, count: 1, paths: [], rev: 1 }),
    changesRejectTurn: async () => ({ seq: 1, count: 1, paths: [], rev: 1 }),
    changesAccept: async () => ({ rev: 1 }),
    changesUndo: async () => ({ paths: [], rev: 1 }),
    fsGitDiff: async () => ({ isRepo: false }),
  };

  const client = new ChangesClient(transport);
  client.setContext("sess-1", { root: "/workspace/repo1" }, "remote-a");
  const inflight = client.list();

  // Switch session mid-request -> stale response must resolve to null.
  client.setContext("sess-2", { root: "/workspace/repo2" }, "remote-b");
  resolveFirst({ files: [], turns: [], enabled: true, rev: 1 });
  assert.equal(await inflight, null);

  // -32601 on brain-remote peer maps to ChangesHostUpgradeError.
  await assert.rejects(
    () => client.list(),
    (err) => err instanceof ChangesHostUpgradeError && err.message.includes("remote-b"),
  );
});

test("ChangesClient does not prefetch on setContext and stays silent while collapsed", async () => {
  let rpcCount = 0;
  const countingTransport = {
    changesList: async () => { rpcCount++; return { files: [], turns: [], enabled: true, rev: 1 }; },
    changesDiff: async () => { rpcCount++; return { path: "", status: "modified", oldHash: "", newHash: "", pending: false }; },
    changesReject: async () => { rpcCount++; return { seq: 1, count: 1, paths: [], rev: 1 }; },
    changesRejectTurn: async () => { rpcCount++; return { seq: 1, count: 1, paths: [], rev: 1 }; },
    changesAccept: async () => { rpcCount++; return { rev: 1 }; },
    changesUndo: async () => { rpcCount++; return { paths: [], rev: 1 }; },
    fsGitDiff: async () => { rpcCount++; return { isRepo: false }; },
  };
  const cli = new ChangesClient(countingTransport);
  cli.setContext("sess-collapsed", { root: "/workspace/project" }, "local");
  assert.equal(rpcCount, 0);
});
