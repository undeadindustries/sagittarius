import assert from "node:assert/strict";
import { describe, it } from "node:test";

import {
  MAX_WATCH_DIRS,
  MAX_WATCH_FILES,
  WATCH_FALLBACK_LOCAL_POLL_MS,
  WATCH_FALLBACK_REMOTE_POLL_MS,
  WATCH_SAFETY_POLL_MS,
  classifyExternalChange,
  normalizeWatchTargets,
  pollIntervalForWatchState,
} from "../src/fs_watch_model.ts";

describe("fs_watch_model", () => {
  it("produces order-independent normalized signatures and caps counts", () => {
    const a = normalizeWatchTargets({
      dirs: ["src/ui", "", ".", "src/ui", "/cmd/"],
      files: ["src/main.go", "README.md", "src/main.go"],
      watchGit: true,
    });
    const b = normalizeWatchTargets({
      dirs: ["cmd", "", "src/ui"],
      files: ["README.md", "/src/main.go"],
      watchGit: true,
    });
    assert.equal(a.signature, b.signature);
    assert.equal(a.capped, false);
    assert.deepEqual(a.dirs, ["", "cmd", "src/ui"]);
    assert.deepEqual(a.files, ["README.md", "src/main.go"]);

    const manyDirs = Array.from({ length: MAX_WATCH_DIRS + 20 }, (_, i) => `d${i}`);
    const manyFiles = Array.from({ length: MAX_WATCH_FILES + 10 }, (_, i) => `f${i}.ts`);
    const capped = normalizeWatchTargets({ dirs: manyDirs, files: manyFiles, watchGit: false });
    assert.equal(capped.dirs.length, MAX_WATCH_DIRS);
    assert.equal(capped.files.length, MAX_WATCH_FILES);
    assert.equal(capped.capped, true);
  });

  it("relaxes poll interval to 60s only when watch is active and non-partial", () => {
    assert.equal(
      pollIntervalForWatchState({ isRemote: false, watchActive: true, watchPartial: false }),
      WATCH_SAFETY_POLL_MS,
    );
    assert.equal(
      pollIntervalForWatchState({ isRemote: true, watchActive: true, watchPartial: false }),
      WATCH_SAFETY_POLL_MS,
    );
    assert.equal(
      pollIntervalForWatchState({ isRemote: false, watchActive: true, watchPartial: true }),
      WATCH_FALLBACK_LOCAL_POLL_MS,
    );
    assert.equal(
      pollIntervalForWatchState({ isRemote: true, watchActive: true, watchPartial: true }),
      WATCH_FALLBACK_REMOTE_POLL_MS,
    );
    assert.equal(
      pollIntervalForWatchState({ isRemote: false, watchActive: false, watchPartial: false }),
      WATCH_FALLBACK_LOCAL_POLL_MS,
    );
    assert.equal(
      pollIntervalForWatchState({ isRemote: true, watchActive: false, watchPartial: false }),
      WATCH_FALLBACK_REMOTE_POLL_MS,
    );
  });

  it("classifies targeted paths, git-only changes, and overflow bursts", () => {
    const targeted = classifyExternalChange({ paths: ["src/a.ts", "/src/a.ts", "README.md"] });
    assert.equal(targeted.refreshAllExpanded, false);
    assert.deepEqual(targeted.refreshDirsForPaths, ["src/a.ts", "README.md"]);
    assert.deepEqual(targeted.notifyEditors, ["src/a.ts", "README.md"]);
    assert.equal(targeted.notifyAllEditors, false);
    assert.equal(targeted.refreshGit, true);
    assert.equal(targeted.refreshBranch, false);

    const gitOnly = classifyExternalChange({ gitChanged: true });
    assert.equal(gitOnly.refreshAllExpanded, false);
    assert.deepEqual(gitOnly.refreshDirsForPaths, []);
    assert.equal(gitOnly.refreshGit, true);
    assert.equal(gitOnly.refreshBranch, true);
    assert.equal(gitOnly.refreshWorktreeChanges, true);

    const overflow = classifyExternalChange({ overflow: true, gitChanged: false });
    assert.equal(overflow.refreshAllExpanded, true);
    assert.equal(overflow.notifyAllEditors, true);
    assert.equal(overflow.refreshBranch, true);
  });
});
