import assert from "node:assert/strict";
import test from "node:test";
import { InputHistory } from "../src/history.ts";
import {
  parseInlineTokens,
  parseMarkdownBlocks,
  parseUnifiedDiff,
  renderMathInProse,
  sanitizeHref,
} from "../src/markdown.ts";
import {
  activateTurn,
  applyDaemonEvent,
  applySnapshotToSession,
  applyStatusSnapshot,
  createSessionState,
  effectiveShowThinking,
  formatInteractionResolved,
  formatTurnElapsedSec,
  resolveSnapshotTurnStartedAtMs,
  resolveWorkingIndicator,
} from "../src/state.ts";

test("sanitizeHref blocks javascript, data, and file URLs", () => {
  assert.equal(sanitizeHref("javascript:alert(1)"), null);
  assert.equal(sanitizeHref("  JAVASCRIPT:evil() "), null);
  assert.equal(sanitizeHref("data:text/html,<script>alert(1)</script>"), null);
  assert.equal(sanitizeHref("file:///etc/passwd"), null);
  assert.equal(
    sanitizeHref("https://example.com/docs?q=1"),
    "https://example.com/docs?q=1",
  );
});

test("parseInlineTokens neutralizes unsafe links and preserves inline code", () => {
  const tokens = parseInlineTokens(
    "Run `go test ./...` or click [xss](javascript:alert(1)) and [docs](https://go.dev/).",
  );
  assert.ok(tokens.some((t) => t.kind === "code" && t.text === "go test ./..."));
  assert.ok(!tokens.some((t) => t.kind === "link" && t.label === "xss"));
  assert.ok(
    tokens.some(
      (t) =>
        t.kind === "link" &&
        t.label === "docs" &&
        t.href === "https://go.dev/",
    ),
  );
});

test("parseMarkdownBlocks parses fenced code, tables, lists, and keeps raw HTML as text", () => {
  const md = [
    "# Heading",
    "",
    "<iframe src=\"https://evil.example\"></iframe>",
    "",
    "```go",
    "fmt.Println(\"hi\")",
    "```",
    "",
    "| Col A | Col B |",
    "| --- | --- |",
    "| 1 | 2 |",
  ].join("\n");

  const blocks = parseMarkdownBlocks(md);
  assert.equal(blocks[0]?.kind, "heading");
  assert.equal(blocks[1]?.kind, "paragraph");
  if (blocks[1]?.kind === "paragraph") {
    assert.match(blocks[1].text, /<iframe/);
  }
  assert.equal(blocks[2]?.kind, "code");
  if (blocks[2]?.kind === "code") {
    assert.equal(blocks[2].lang, "go");
  }
  assert.equal(blocks[3]?.kind, "table");
});

test("parseUnifiedDiff classifies meta, hunk, add, del, and context lines", () => {
  const lines = parseUnifiedDiff(
    ["--- a/main.go", "+++ b/main.go", "@@ -1,2 +1,2 @@", "-old", "+new", " same"].join("\n"),
  );
  assert.deepEqual(
    lines.map((l) => l.kind),
    ["meta", "meta", "hunk", "del", "add", "ctx"],
  );
});

test("applyDaemonEvent handles streaming, seq dedupe, approvals, resync, and turn_done", () => {
  let state = createSessionState({
    sessionId: "s-1",
    root: "/repo",
    mode: "agent",
    status: { mode: "agent" },
    latestSeq: 0,
  });

  applyDaemonEvent(state, {
    sessionId: "s-1",
    seq: 1,
    turnId: "t-1",
    type: "reasoning",
    text: "step 1 ",
  });
  applyDaemonEvent(state, {
    sessionId: "s-1",
    seq: 2,
    turnId: "t-1",
    type: "text",
    text: "Hello ",
  });
  // Duplicate seq=2 must be ignored.
  applyDaemonEvent(state, {
    sessionId: "s-1",
    seq: 2,
    turnId: "t-1",
    type: "text",
    text: "DUPLICATE",
  });
  applyDaemonEvent(state, {
    sessionId: "s-1",
    seq: 3,
    turnId: "t-1",
    type: "text",
    text: "world",
  });

  assert.equal(state.items.length, 1);
  assert.equal(state.items[0]?.kind, "assistant");
  if (state.items[0]?.kind === "assistant") {
    assert.equal(state.items[0].text, "Hello world");
    assert.equal(state.items[0].reasoning, "step 1 ");
  }

  // Interaction request + remote resolution.
  applyDaemonEvent(state, {
    sessionId: "s-1",
    seq: 4,
    turnId: "t-1",
    type: "interaction_request",
    interaction: {
      interactionId: "i-9",
      kind: "confirm",
      toolName: "write_file",
      deadline: "2026-12-03T10:00:00Z",
    },
  });
  assert.equal(state.pendingInteractions.length, 1);

  applyDaemonEvent(state, {
    sessionId: "s-1",
    seq: 5,
    turnId: "t-1",
    type: "interaction_resolved",
    interactionId: "i-9",
    decision: "once",
    by: "tui-peer",
  });
  assert.equal(state.pendingInteractions.length, 0);
  const resolvedInfo = state.items.find((it) => it.kind === "info");
  assert.equal(resolvedInfo?.text, "Approved once (via tui-peer).");
  assert.equal(
    formatInteractionResolved("session", "desktop-35394"),
    "Approved for this session.",
  );
  assert.equal(formatInteractionResolved("deny", "desktop-35394"), "Denied.");
  assert.equal(
    formatInteractionResolved("Use option B", "desktop-35394"),
    "Answered: Use option B.",
  );

  applyDaemonEvent(state, {
    sessionId: "s-1",
    seq: 6,
    turnId: "t-1",
    type: "turn_done",
  });
  assert.equal(state.activeTurnId, "");

  // Resync triggers snapshot replacement.
  const eff = applyDaemonEvent(state, {
    sessionId: "s-1",
    type: "resync_required",
  });
  assert.equal(eff.resyncSessionId, "s-1");

  state = applySnapshotToSession(state, {
    session: {
      sessionId: "s-1",
      root: "/repo",
      mode: "plan",
      status: { mode: "plan" },
      latestSeq: 20,
    },
    latestSeq: 20,
    transcript: [{ role: "user", text: "hi" }, { role: "assistant", text: "resynced" }],
  });
  assert.equal(state.latestSeq, 20);
  assert.equal(state.items.length, 2);
});

test("renderMathInProse converts math in prose and protects code, links, currency, and shell vars", () => {
  assert.equal(renderMathInProse("$\\alpha + \\beta = \\frac{1}{2}$"), "α + β = ½");
  assert.equal(renderMathInProse("$\\sqrt[3]{8}$ and $\\sum_{i=1}^n x_i$"), "∛8 and ∑ᵢ₌₁ⁿ xᵢ");
  assert.equal(renderMathInProse("use `echo $HOME` and costs $50 today or $100"), "use `echo $HOME` and costs $50 today or $100");
  assert.equal(renderMathInProse("price $100$"), "price $100$");
  assert.equal(renderMathInProse("export $PATH and $HOME"), "export $PATH and $HOME");
  assert.equal(
    renderMathInProse("if ($new && !empty($last_customer_thread)) {"),
    "if ($new && !empty($last_customer_thread)) {",
  );
  assert.equal(renderMathInProse("C:\\Users\\dev"), "C:\\Users\\dev");

  const tokens = parseInlineTokens("Go [docs $A \\rightarrow B$](https://example.com/$a/$b)");
  assert.deepEqual(tokens, [
    { kind: "text", text: "Go " },
    { kind: "link", label: "docs A → B", href: "https://example.com/$a/$b" },
  ]);
});

test("applyDaemonEvent preserves tool summary, tracks stepThinking, and handles thinking_budget", () => {
  const state = createSessionState({
    sessionId: "s-2",
    root: "/Users/dev/repo",
    mode: "agent",
    status: { mode: "agent", showThinking: true },
    latestSeq: 0,
  });

  // Reasoning tracked in stepThinking and cleared on thinking_budget + text.
  applyDaemonEvent(state, { sessionId: "s-2", seq: 1, turnId: "t-1", type: "reasoning", text: "draft " }, 1000);
  assert.equal(state.stepThinking, "draft ");
  assert.equal(state.turnStartedAtMs, 1000);

  applyDaemonEvent(state, {
    sessionId: "s-2",
    seq: 2,
    turnId: "t-1",
    type: "thinking_budget",
    text: "Thinking budget reached; retrying.",
  }, 1100);
  assert.equal(state.stepThinking, "");
  assert.equal(state.items.length, 1);
  assert.equal(state.items[0]?.kind, "info");

  // Shell tool_start saves command in summary and leaves output empty so tool_output replaces screen cleanly.
  applyDaemonEvent(state, {
    sessionId: "s-2",
    seq: 3,
    turnId: "t-1",
    type: "tool_start",
    toolCallId: "call-sh",
    toolName: "run_shell_command",
    text: "go test ./...",
  }, 1200);
  applyDaemonEvent(state, {
    sessionId: "s-2",
    seq: 4,
    turnId: "t-1",
    type: "tool_output",
    toolCallId: "call-sh",
    text: "PASS\n",
  }, 1300);

  const shellItem = state.items.find((it) => it.kind === "tool" && it.tool.id === "call-sh");
  assert.equal(shellItem?.kind, "tool");
  if (shellItem?.kind === "tool") {
    assert.equal(shellItem.tool.displayName, "Shell");
    assert.equal(shellItem.tool.summary, "go test ./...");
    assert.equal(shellItem.tool.output, "PASS\n");
    assert.equal(shellItem.tool.isShell, true);
  }

  // Subagent tool_output updates liveStatus without touching summary.
  applyDaemonEvent(state, {
    sessionId: "s-2",
    seq: 5,
    turnId: "t-1",
    type: "tool_start",
    toolCallId: "call-rev",
    toolName: "batch_review",
    text: "Review changed files",
  }, 1400);
  applyDaemonEvent(state, {
    sessionId: "s-2",
    seq: 6,
    turnId: "t-1",
    type: "tool_output",
    toolCallId: "call-rev",
    text: "Checking internal/daemon/overlays.go",
  }, 1500);
  const revItem = state.items.find((it) => it.kind === "tool" && it.tool.id === "call-rev");
  assert.equal(revItem?.kind, "tool");
  if (revItem?.kind === "tool") {
    assert.equal(revItem.tool.displayName, "Review");
    assert.equal(revItem.tool.isSubagent, true);
    assert.equal(revItem.tool.summary, "Review changed files");
    assert.equal(revItem.tool.liveStatus, "Checking internal/daemon/overlays.go");
    assert.equal(revItem.tool.output, "");
  }
});

test("InputHistory navigates prompts while preserving active drafts and deduping repeats", () => {
  const h = new InputHistory();
  assert.equal(h.up("draft"), null);

  h.record("first prompt");
  h.record("second prompt");
  h.record("second prompt"); // consecutive duplicate ignored

  assert.equal(h.up("working draft"), "second prompt");
  assert.equal(h.up("second prompt edited"), "first prompt");
  assert.equal(h.up("first prompt"), null);
  assert.equal(h.down("first prompt"), "second prompt edited");
  assert.equal(h.down("second prompt edited"), "working draft");
  assert.equal(h.down("working draft"), null);
});

test("post-turn status event and late RPC completion never re-activate a finished turn", () => {
  const state = createSessionState({
    sessionId: "s-done",
    root: "/tmp/proj",
    mode: "agent",
    status: { mode: "agent" },
    latestSeq: 0,
  });

  applyDaemonEvent(state, {
    sessionId: "s-done",
    seq: 1,
    turnId: "turn-1",
    type: "text",
    text: "Done.",
  }, 1000);
  assert.equal(state.activeTurnId, "turn-1");

  applyDaemonEvent(state, {
    sessionId: "s-done",
    seq: 2,
    turnId: "turn-1",
    type: "turn_done",
  }, 1100);
  assert.equal(state.activeTurnId, "");

  // Post-turn status event carrying the finished turnId must not resurrect activeTurnId.
  applyDaemonEvent(state, {
    sessionId: "s-done",
    seq: 3,
    turnId: "turn-1",
    type: "status",
    status: { mode: "agent" },
  }, 1110);
  assert.equal(state.activeTurnId, "");

  // A late prompt/opsInvoke Promise resolving after turn_done must not resurrect it either.
  activateTurn(state, "turn-1", 1120);
  assert.equal(state.activeTurnId, "");
});

test("effectiveShowThinking preserves session override across snapshots with model overrides", () => {
  let state = createSessionState({
    sessionId: "s-think",
    root: "/tmp/proj",
    mode: "agent",
    status: { mode: "agent", showThinking: false },
    latestSeq: 0,
  });
  assert.equal(effectiveShowThinking(state), false);

  state.showThinkingOverride = true;
  assert.equal(effectiveShowThinking(state), true);

  // Snapshot returns showThinking: false from a per-model override; session latch still wins.
  state = applySnapshotToSession(state, {
    session: {
      sessionId: "s-think",
      root: "/tmp/proj",
      mode: "agent",
      status: { mode: "agent", showThinking: false },
      latestSeq: 2,
    },
    latestSeq: 2,
    transcript: [],
  });
  assert.equal(effectiveShowThinking(state), true);
});

test("applySnapshotToSession preserves active turn elapsed timer across chat switches", () => {
  const handle = {
    sessionId: "s-timer",
    root: "/tmp/proj",
    mode: "agent",
    status: { mode: "agent", goalStatus: "active" },
    latestSeq: 1,
  };
  const startedIso = new Date(Date.now() - 125_000).toISOString();
  const startedMs = Date.parse(startedIso);

  // 1. Authoritative daemon timestamp works even when prev is undefined (freshly opened chat).
  const fresh = applySnapshotToSession(undefined, {
    session: handle,
    latestSeq: 1,
    activeTurn: "turn-1",
    activeTurnStartedAt: startedIso,
    transcript: [],
  });
  assert.equal(fresh.turnStartedAtMs, startedMs);
  const indicator = resolveWorkingIndicator(fresh, "", startedMs + 125_000);
  assert.equal(indicator.text, "Pursuing goal… (2m 5s · Esc to stop)");

  // 2. Older daemon without activeTurnStartedAt preserves prev.turnStartedAtMs for same turn.
  const switchedBack = applySnapshotToSession(fresh, {
    session: handle,
    latestSeq: 2,
    activeTurn: "turn-1",
    transcript: [],
  });
  assert.equal(switchedBack.turnStartedAtMs, startedMs);

  // 3. Different turn ID without daemon timestamp resets to current time, and idle clears to 0.
  const newTurn = applySnapshotToSession(fresh, {
    session: handle,
    latestSeq: 3,
    activeTurn: "turn-2",
    transcript: [],
  });
  assert.ok(newTurn.turnStartedAtMs > startedMs);

  const idle = applySnapshotToSession(newTurn, {
    session: handle,
    latestSeq: 4,
    activeTurn: "",
    transcript: [],
  });
  assert.equal(idle.turnStartedAtMs, 0);

  // 4. Clock skew clamping: future daemon timestamp clamps to nowMs.
  const nowMs = 1_800_000_000_000;
  const futureIso = new Date(nowMs + 30_000).toISOString();
  assert.equal(
    resolveSnapshotTurnStartedAtMs({ activeTurnStartedAt: futureIso }, undefined, "turn-1", nowMs),
    nowMs,
  );

  // 5. Status-only snapshot self-heals turnStartedAtMs from daemon timestamp.
  const guessed = createSessionState(handle);
  activateTurn(guessed, "turn-1", Date.now());
  applyStatusSnapshot(guessed, {
    session: handle,
    latestSeq: 5,
    activeTurn: "turn-1",
    activeTurnStartedAt: startedIso,
    transcript: [],
  });
  assert.equal(guessed.turnStartedAtMs, startedMs);

  // 6. Duration formatting for seconds, minutes, and hours.
  assert.equal(formatTurnElapsedSec(0), "0s");
  assert.equal(formatTurnElapsedSec(59), "59s");
  assert.equal(formatTurnElapsedSec(60), "1m 0s");
  assert.equal(formatTurnElapsedSec(125), "2m 5s");
  assert.equal(formatTurnElapsedSec(3900), "1h 05m");
});

test("applySnapshotToSession hydrates running tools as running and updates them in place on tool_output/tool_result", () => {
  const handle = {
    sessionId: "sess-running-tool",
    root: "/tmp/proj",
    workspaceKey: "/tmp/proj",
    title: "Running tool test",
    status: {},
  };
  const state = applySnapshotToSession(undefined, {
    session: handle,
    latestSeq: 10,
    activeTurn: "turn-1",
    transcript: [
      { role: "user", text: "Check files", turn: 1 },
      {
        role: "tool",
        text: "read_file",
        turn: 1,
        tool: { id: "c1", name: "read_file", summary: "a.go", status: "done", resultPreview: "ok" },
      },
      {
        role: "tool",
        text: "team_send",
        turn: 1,
        tool: { id: "c2", name: "team_send", summary: "lead-coder", status: "running", resultPreview: "working..." },
      },
    ],
  });

  const tools = state.items.filter((it) => it.kind === "tool");
  assert.equal(tools.length, 2);
  assert.equal(tools[0].tool.state, "done");
  assert.equal(tools[0].tool.resultText, "ok");
  assert.equal(tools[1].tool.state, "running");
  assert.equal(tools[1].tool.output, "working...");
  assert.equal(tools[1].tool.resultText, "");

  // Live tool_output and tool_result update the existing running card without duplicating it.
  applyDaemonEvent(state, {
    seq: 11,
    sessionId: handle.sessionId,
    turnId: "turn-1",
    type: "tool_output",
    toolCallId: "c2",
    toolName: "team_send",
    text: " almost done",
  });
  assert.equal(tools[1].tool.output, "working... almost done");

  applyDaemonEvent(state, {
    seq: 12,
    sessionId: handle.sessionId,
    turnId: "turn-1",
    type: "tool_result",
    toolCallId: "c2",
    toolName: "team_send",
    text: "member finished",
    isError: false,
  });
  assert.equal(state.items.filter((it) => it.kind === "tool").length, 2);
  assert.equal(tools[1].tool.state, "done");
  assert.equal(tools[1].tool.resultText, "member finished");
});
