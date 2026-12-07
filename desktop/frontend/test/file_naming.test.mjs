import assert from "node:assert/strict";
import test from "node:test";
import {
  formatConfirmPathList,
  joinRelPath,
  nextDuplicateName,
  nextPasteCopyName,
  parentDirRel,
  splitBaseAndExt,
  validateEntryName,
} from "../src/file_naming.ts";

test("joinRelPath, parentDirRel, and splitBaseAndExt handle roots and dotfiles", () => {
  assert.equal(joinRelPath("", "foo.ts"), "foo.ts");
  assert.equal(joinRelPath("src/ui", "panel.ts"), "src/ui/panel.ts");
  assert.equal(parentDirRel("foo.ts"), "");
  assert.equal(parentDirRel("src/ui/panel.ts"), "src/ui");

  assert.deepEqual(splitBaseAndExt(".gitignore"), { stem: ".gitignore", ext: "" });
  assert.deepEqual(splitBaseAndExt("README"), { stem: "README", ext: "" });
  assert.deepEqual(splitBaseAndExt("editor.test.ts"), { stem: "editor.test", ext: ".ts" });
});

test("nextDuplicateName and nextPasteCopyName follow Finder copy numbering", () => {
  const siblings = new Set(["main.go"]);
  assert.equal(nextDuplicateName("main.go", siblings), "main copy.go");
  siblings.add("main copy.go");
  assert.equal(nextDuplicateName("main.go", siblings), "main copy 2.go");
  assert.equal(nextDuplicateName("main copy.go", siblings), "main copy 2.go");

  assert.equal(nextPasteCopyName("fresh.go", siblings), "fresh.go");
  assert.equal(nextPasteCopyName("main.go", siblings), "main copy 2.go");
});

test("validateEntryName enforces slashes, duplicates, git, and Windows device rules", () => {
  const existing = new Set(["alpha.ts", "beta.ts"]);
  assert.equal(
    validateEntryName("gamma.ts", { allowSlashes: false, isWindowsHost: false, existingSiblings: existing }),
    null,
  );
  assert.match(
    validateEntryName("alpha.ts", { allowSlashes: false, isWindowsHost: false, existingSiblings: existing }) ?? "",
    /already exists/,
  );
  assert.equal(
    validateEntryName("alpha.ts", {
      allowSlashes: false,
      isWindowsHost: false,
      existingSiblings: existing,
      currentName: "alpha.ts",
    }),
    null,
  );
  assert.match(
    validateEntryName("sub/file.ts", { allowSlashes: false, isWindowsHost: false }) ?? "",
    /separators/,
  );
  assert.equal(
    validateEntryName("sub/file.ts", { allowSlashes: true, isWindowsHost: false }),
    null,
  );
  assert.match(
    validateEntryName("../escape", { allowSlashes: true, isWindowsHost: false }) ?? "",
    /Invalid path segment/,
  );
  assert.match(
    validateEntryName("CON.txt", { allowSlashes: false, isWindowsHost: true }) ?? "",
    /reserved Windows device/,
  );
  assert.equal(formatConfirmPathList(["a", "b", "c"], 2), "• a\n• b\n…and 1 more");
});
