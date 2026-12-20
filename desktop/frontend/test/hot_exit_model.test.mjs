import assert from "node:assert/strict";
import test from "node:test";
import {
  HOT_EXIT_DEBOUNCE_MS,
  HOT_EXIT_MAX_WAIT_MS,
  HOT_EXIT_OVERSIZE_NOTE,
  HotExitScheduler,
} from "../src/hot_exit_model.ts";

function createFakeClock() {
  let now = 1_700_000_000_000;
  let nextId = 1;
  const timers = new Map();

  return {
    now: () => now,
    setTimer(fn, ms) {
      const id = nextId++;
      timers.set(id, { fn, fireAt: now + ms });
      return id;
    },
    clearTimer(id) {
      timers.delete(id);
    },
    async advance(ms) {
      const target = now + ms;
      while (true) {
        let earliestId = null;
        let earliestAt = Infinity;
        for (const [id, t] of timers) {
          if (t.fireAt <= target && t.fireAt < earliestAt) {
            earliestAt = t.fireAt;
            earliestId = id;
          }
        }
        if (earliestId === null) break;
        const t = timers.get(earliestId);
        timers.delete(earliestId);
        now = t.fireAt;
        t.fn();
        await Promise.resolve();
      }
      now = target;
    },
  };
}

function makeSnap(relPath, text = "hello", wsKey = "/repo") {
  return {
    wsKey,
    root: wsKey,
    relPath,
    text,
    eol: "lf",
    bom: false,
    baseHash: "abc123",
    baseMtimeNano: 100,
  };
}

test("HotExitScheduler debounces edits at 1000ms and enforces 5000ms max-wait", async () => {
  const clock = createFakeClock();
  const saved = [];
  const sched = new HotExitScheduler({
    saveRecord: async (rec) => {
      saved.push(rec);
    },
    deleteRecord: async () => {},
    now: clock.now,
    setTimer: clock.setTimer,
    clearTimer: clock.clearTimer,
  });

  // Single edit fires after 1000ms debounce.
  sched.markDirty(makeSnap("a.ts", "v1"));
  await clock.advance(999);
  assert.equal(saved.length, 0);
  await clock.advance(1);
  assert.equal(saved.length, 1);
  assert.equal(saved[0].text, "v1");

  // Continuous edits every 600ms reset debounce, but max-wait fires at 5000ms.
  saved.length = 0;
  sched.markDirty(makeSnap("b.ts", "e0"));
  for (let i = 1; i <= 7; i++) {
    await clock.advance(600);
    sched.markDirty(makeSnap("b.ts", `e${i}`));
  }
  // Elapsed so far: 4200ms -> no save yet.
  assert.equal(saved.length, 0);
  await clock.advance(800);
  // Elapsed: 5000ms -> max-wait triggers save with latest snapshot!
  assert.equal(saved.length, 1);
  assert.equal(saved[0].relPath, "b.ts");
  assert.equal(saved[0].text, "e7");

  // Verify constants match spec.
  assert.equal(HOT_EXIT_DEBOUNCE_MS, 1000);
  assert.equal(HOT_EXIT_MAX_WAIT_MS, 5000);
});

test("HotExitScheduler cancels pending timers and deletes record on markClean", async () => {
  const clock = createFakeClock();
  const saved = [];
  const deleted = [];
  const sched = new HotExitScheduler({
    saveRecord: async (rec) => {
      saved.push(rec);
    },
    deleteRecord: async (wsKey, relPath) => {
      deleted.push(`${wsKey}:${relPath}`);
    },
    now: clock.now,
    setTimer: clock.setTimer,
    clearTimer: clock.clearTimer,
  });

  sched.markDirty(makeSnap("a.ts", "unsaved"));
  await clock.advance(500);
  await sched.markClean("/repo", "a.ts");
  await clock.advance(6000);

  assert.equal(saved.length, 0);
  assert.deepEqual(deleted, ["/repo:a.ts"]);
});

test("HotExitScheduler remaps tracked paths and calls renameRecord on rename", async () => {
  const clock = createFakeClock();
  const saved = [];
  const renames = [];
  const sched = new HotExitScheduler({
    saveRecord: async (rec) => {
      saved.push(rec);
    },
    deleteRecord: async () => {},
    renameRecord: async (wsKey, fromRel, toRel) => {
      renames.push({ wsKey, fromRel, toRel });
    },
    now: clock.now,
    setTimer: clock.setTimer,
    clearTimer: clock.clearTimer,
  });

  sched.markDirty(makeSnap("dir/file.ts", "content"));
  await sched.remapPaths("/repo", "dir", "renamed");
  await clock.advance(1000);

  assert.deepEqual(renames, [{ wsKey: "/repo", fromRel: "dir", toRel: "renamed" }]);
  assert.equal(saved.length, 1);
  assert.equal(saved[0].relPath, "renamed/file.ts");
  assert.equal(saved[0].text, "content");
});

test("HotExitScheduler skips oversize buffers and reports status note", async () => {
  const clock = createFakeClock();
  const saved = [];
  const notes = [];
  const sched = new HotExitScheduler({
    saveRecord: async (rec) => {
      saved.push(rec);
    },
    deleteRecord: async () => {},
    onStatusNote: (_ws, rel, note) => {
      notes.push({ rel, note });
    },
    maxBytes: 16,
    now: clock.now,
    setTimer: clock.setTimer,
    clearTimer: clock.clearTimer,
  });

  sched.markDirty(makeSnap("big.txt", "12345678901234567"));
  await clock.advance(5000);
  assert.equal(saved.length, 0);
  assert.deepEqual(notes, [{ rel: "big.txt", note: HOT_EXIT_OVERSIZE_NOTE }]);

  // Shrinking back within limit clears the note and resumes backup.
  sched.markDirty(makeSnap("big.txt", "small"));
  await clock.advance(1000);
  assert.equal(saved.length, 1);
  assert.deepEqual(notes[1], { rel: "big.txt", note: null });
});

test("HotExitScheduler flushAll handles full success and partial failure", async () => {
  const clock = createFakeClock();
  const saved = [];
  const sched = new HotExitScheduler({
    saveRecord: async (rec) => {
      if (rec.relPath === "fail.ts") {
        throw new Error("disk full");
      }
      saved.push(rec.relPath);
    },
    deleteRecord: async () => {},
    maxBytes: 32,
    now: clock.now,
    setTimer: clock.setTimer,
    clearTimer: clock.clearTimer,
  });

  sched.markDirty(makeSnap("ok.ts", "good"));
  const okRes = await sched.flushAll();
  assert.equal(okRes.ok, true);
  assert.deepEqual(okRes.failures, []);
  assert.deepEqual(saved, ["ok.ts"]);

  // Partial failure: one succeeds, one throws, one is oversize.
  saved.length = 0;
  const partialRes = await sched.flushAll([
    makeSnap("good2.ts", "fine"),
    makeSnap("fail.ts", "boom"),
    makeSnap("huge.ts", "x".repeat(40)),
  ]);
  assert.equal(partialRes.ok, false);
  assert.equal(partialRes.failures.length, 2);
  const byPath = new Map(partialRes.failures.map((f) => [f.relPath, f]));
  assert.equal(byPath.get("fail.ts")?.oversize, false);
  assert.match(byPath.get("fail.ts")?.reason ?? "", /disk full/);
  assert.equal(byPath.get("huge.ts")?.oversize, true);
  assert.ok(saved.includes("good2.ts"));
});

test("HotExitScheduler persists untitled metadata and skips untitled entries during remapPaths", async () => {
  const clock = createFakeClock();
  const saved = [];
  const sched = new HotExitScheduler({
    saveRecord: async (rec) => {
      saved.push(rec);
    },
    deleteRecord: async () => {},
    now: clock.now,
    setTimer: clock.setTimer,
    clearTimer: clock.clearTimer,
  });

  sched.markDirty({
    wsKey: "/repo",
    root: "/repo",
    relPath: "untitled:buf-42",
    untitled: true,
    title: "Untitled-2",
    text: "draft notes",
    eol: "lf",
    bom: false,
    baseHash: "",
    baseMtimeNano: 0,
  });
  sched.markDirty(makeSnap("src/a.ts", "file text"));

  await sched.remapPaths("/repo", "src", "lib");
  await clock.advance(1000);

  const byRel = new Map(saved.map((r) => [r.relPath, r]));
  const untitled = byRel.get("untitled:buf-42");
  assert.ok(untitled);
  assert.equal(untitled.untitled, true);
  assert.equal(untitled.title, "Untitled-2");
  assert.equal(untitled.text, "draft notes");

  const renamed = byRel.get("lib/a.ts");
  assert.ok(renamed);
  assert.equal(renamed.untitled, undefined);
});

test("remapPaths awaits in-flight save before calling renameRecord", async () => {
  const clock = createFakeClock();
  const events = [];
  let releaseSave = () => {};
  const sched = new HotExitScheduler({
    debounceMs: 100,
    maxWaitMs: 500,
    setTimer: clock.setTimer,
    clearTimer: clock.clearTimer,
    saveRecord: async (rec) => {
      events.push(`save-start:${rec.relPath}`);
      await new Promise((resolve) => {
        releaseSave = resolve;
      });
      events.push(`save-end:${rec.relPath}`);
    },
    deleteRecord: async () => {},
    renameRecord: async (_ws, fromRel, toRel) => {
      events.push(`rename:${fromRel}->${toRel}`);
    },
  });

  sched.markDirty({
    wsKey: "/repo",
    root: "/repo",
    relPath: "a.ts",
    text: "v1",
    eol: "lf",
    bom: false,
    baseHash: "h1",
    baseMtimeNano: 1,
  });
  await clock.advance(100);
  assert.deepEqual(events, ["save-start:a.ts"]);

  const remapPromise = sched.remapPaths("/repo", "a.ts", "b.ts");
  await Promise.resolve();
  // renameRecord must not have fired while saveRecord("a.ts") is still in flight.
  assert.deepEqual(events, ["save-start:a.ts"]);

  releaseSave();
  await remapPromise;
  assert.deepEqual(events, ["save-start:a.ts", "save-end:a.ts", "rename:a.ts->b.ts"]);
});

test("remapPaths orders renameRecord before queued v2 save so stale v1 cannot overwrite v2", async () => {
  const clock = createFakeClock();
  const events = [];
  let releaseFirstSave = () => {};
  let saveCalls = 0;
  const sched = new HotExitScheduler({
    debounceMs: 100,
    maxWaitMs: 500,
    setTimer: clock.setTimer,
    clearTimer: clock.clearTimer,
    saveRecord: async (rec) => {
      saveCalls++;
      events.push(`save-start:${rec.relPath}:${rec.text}`);
      if (saveCalls === 1) {
        await new Promise((resolve) => {
          releaseFirstSave = resolve;
        });
      }
      events.push(`save-end:${rec.relPath}:${rec.text}`);
    },
    deleteRecord: async () => {},
    renameRecord: async (_ws, fromRel, toRel) => {
      events.push(`rename:${fromRel}->${toRel}`);
    },
  });

  sched.markDirty({
    wsKey: "/repo",
    root: "/repo",
    relPath: "a.ts",
    text: "v1",
    eol: "lf",
    bom: false,
    baseHash: "h1",
    baseMtimeNano: 1,
  });
  await clock.advance(100);
  assert.deepEqual(events, ["save-start:a.ts:v1"]);

  // Queue a second save ("v2") while save 1 is still in flight.
  sched.markDirty({
    wsKey: "/repo",
    root: "/repo",
    relPath: "a.ts",
    text: "v2",
    eol: "lf",
    bom: false,
    baseHash: "h1",
    baseMtimeNano: 1,
  });
  const flushPromise = sched.flushAll();
  const remapPromise = sched.remapPaths("/repo", "a.ts", "b.ts");

  releaseFirstSave();
  await Promise.all([flushPromise, remapPromise]);
  assert.deepEqual(events, [
    "save-start:a.ts:v1",
    "save-end:a.ts:v1",
    "rename:a.ts->b.ts",
    "save-start:b.ts:v2",
    "save-end:b.ts:v2",
  ]);
});
