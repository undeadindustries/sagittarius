import { describe, it } from "node:test";
import assert from "node:assert/strict";

import { applyDaemonEvent, createSessionState } from "../src/state.ts";
import {
  decodeComposerDraftText,
  encodeComposerDraftText,
} from "../src/slash_chips_model.ts";

describe("Team Lead frontend bug-review regressions", () => {
  it("mirrored member interaction_request does not latch Lead activeTurnId", () => {
    const state = createSessionState({
      sessionId: "lead-1",
      root: "/tmp/repo",
      mode: "team-lead",
      model: "mock",
      provider: "Mock",
      yolo: false,
      needsOnboarding: false,
      latestSeq: 0,
      status: {
        mode: "team-lead",
        left: "",
        right: "",
        detail: "",
      },
    });

    applyDaemonEvent(state, {
      seq: 1,
      turnId: "member-turn-99",
      type: "interaction_request",
      interaction: {
        interactionId: "int-1",
        sessionId: "member-2",
        memberName: "coder",
        kind: "confirm",
        toolName: "run_shell_command",
        text: "go test ./...",
      },
    });

    assert.equal(state.activeTurnId, "");
    assert.equal(state.pendingInteractions.length, 1);
    assert.equal(state.pendingInteractions[0]?.sessionId, "member-2");
  });

  it("slash_chips_model preserves team icon and team-lead mode target across draft round-trip", () => {
    const encoded = encodeComposerDraftText(
      "build feature",
      [
        {
          id: "cmd:team-lead",
          kind: "command",
          op: "team-lead",
          label: "/team-lead",
          icon: "team",
          modeTarget: "team-lead",
        },
      ],
    );
    const decoded = decodeComposerDraftText(encoded);
    assert.equal(decoded.text, "build feature");
    assert.equal(decoded.chips.length, 1);
    assert.equal(decoded.chips[0]?.icon, "team");
    assert.equal(decoded.chips[0]?.modeTarget, "team-lead");
  });
});
