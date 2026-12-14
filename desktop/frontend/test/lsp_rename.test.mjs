import assert from "node:assert/strict";
import test from "node:test";
import { EditorState } from "@codemirror/state";
import { LSPPlugin } from "@codemirror/lsp-client";
import { lspRenameSymbol } from "../src/lsp/rename.ts";

function makeFakeView(initialText, cursor = 0) {
  let state = EditorState.create({ doc: initialText, selection: { anchor: cursor } });
  const dispatched = [];
  return {
    dom: { isConnected: true },
    get state() {
      return state;
    },
    dispatched,
    dispatch(spec) {
      dispatched.push(spec);
      state = state.update(spec).state;
    },
  };
}

test("lspRenameSymbol routes unmounted open tabs to host.openFile instead of skipping them as failed", async () => {
  const triggerView = makeFakeView("const foo = 1;\n", 6);
  const unmountedTargetView = makeFakeView("export const ref = foo;\n", 0);

  const origGet = LSPPlugin.get;
  LSPPlugin.get = () => ({
    uri: "file:///repo/a.ts",
    toPosition: () => ({ line: 0, character: 6 }),
    client: {
      serverCapabilities: { renameProvider: { prepareProvider: false } },
      workspace: { files: [] },
      sync: () => {},
      request: async (method) => {
        if (method === "textDocument/rename") {
          return {
            changes: {
              "file:///repo/a.ts": [
                {
                  range: { start: { line: 0, character: 6 }, end: { line: 0, character: 9 } },
                  newText: "bar",
                },
              ],
              "file:///repo/b.ts": [
                {
                  range: { start: { line: 0, character: 19 }, end: { line: 0, character: 22 } },
                  newText: "bar",
                },
              ],
              "file:///repo/ro.ts": [
                {
                  range: { start: { line: 0, character: 0 }, end: { line: 0, character: 3 } },
                  newText: "bar",
                },
              ],
            },
          };
        }
        return null;
      },
    },
  });

  try {
    const openedPaths = [];
    const notices = [];
    const started = lspRenameSymbol(triggerView, {
      rootUri: "file:///repo",
      getOpenFile: (relPath) => {
        if (relPath === "a.ts") {
          return { view: triggerView, readOnly: false, lspTooLarge: false };
        }
        if (relPath === "b.ts") {
          // Restored / unvisited open tab: known open file with null view.
          return { view: null, readOnly: false, lspTooLarge: false };
        }
        if (relPath === "ro.ts") {
          return { view: null, readOnly: true, lspTooLarge: false };
        }
        return null;
      },
      openFile: async (relPath) => {
        openedPaths.push(relPath);
        return relPath === "b.ts" ? unmountedTargetView : null;
      },
      promptNewName: async () => "bar",
      showNotice: (msg, isError) => notices.push({ msg, isError }),
    });

    assert.equal(started, true);
    await new Promise((r) => setTimeout(r, 0));

    assert.deepEqual(openedPaths, ["b.ts"], "unmounted editable open tab must be mounted via openFile");
    assert.equal(triggerView.state.doc.toString(), "const bar = 1;\n");
    assert.equal(unmountedTargetView.state.doc.toString(), "export const ref = bar;\n");
    assert.equal(notices.length, 1);
    assert.match(notices[0].msg, /Renamed 2 occurrences in 2 files/);
    assert.match(notices[0].msg, /1 read-only/);
    assert.doesNotMatch(notices[0].msg, /failed/);
  } finally {
    LSPPlugin.get = origGet;
  }
});
