// Tests for clearing language-server diagnostics when an editor loses its
// binding (src/lsp/diagnostics.ts). lsp-client publishes through
// @codemirror/lint, whose state is not removed with the client extension.
import assert from "node:assert/strict";
import { describe, it } from "node:test";

import { diagnosticCount, setDiagnostics } from "@codemirror/lint";
import { Compartment, EditorState } from "@codemirror/state";

import { clearDiagnosticsEffects } from "../src/lsp/diagnostics.ts";

const ERROR = { from: 0, to: 5, severity: "error", message: "undefined: hello" };

describe("lsp diagnostics cleanup", () => {
  it("returns no effects when there is nothing to clear", () => {
    const state = EditorState.create({ doc: "hello world" });
    assert.deepEqual(clearDiagnosticsEffects(state), []);
  });

  it("clears published diagnostics in the same transaction as the unbind", () => {
    const lsp = new Compartment();
    let state = EditorState.create({ doc: "hello world", extensions: [lsp.of([])] });
    state = state.update(setDiagnostics(state, [ERROR, { ...ERROR, from: 6, to: 11 }])).state;
    assert.equal(diagnosticCount(state), 2);

    // Reconfiguring the compartment alone leaves the squiggles behind.
    const stale = state.update({ effects: lsp.reconfigure([]) }).state;
    assert.equal(diagnosticCount(stale), 2);

    const cleared = state.update({
      effects: [lsp.reconfigure([]), ...clearDiagnosticsEffects(state)],
    }).state;
    assert.equal(diagnosticCount(cleared), 0);
    assert.deepEqual(clearDiagnosticsEffects(cleared), [], "idempotent once clear");
  });
});
