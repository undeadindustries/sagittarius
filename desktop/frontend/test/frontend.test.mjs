import assert from "node:assert/strict";
import test from "node:test";
import {
  parseInlineTokens,
  parseMarkdownBlocks,
  parseUnifiedDiff,
  sanitizeHref,
} from "../src/markdown.ts";
import {
  applyDaemonEvent,
  applySnapshotToSession,
  createSessionState,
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
