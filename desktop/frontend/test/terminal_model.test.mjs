import assert from "node:assert/strict";
import { describe, it } from "node:test";
import {
  AckBatcher,
  TERMINAL_ACK_THRESHOLD_BYTES,
  base64ToBytes,
  bytesToBase64,
  chunkUtf8Bytes,
  clampTerminalSize,
  formatTerminalExitBadge,
  formatTerminalLabel,
  isTerminalEscapeShortcut,
  isTerminalFindShortcut,
  reconcileActiveTerminalId,
  terminalWorkspaceKey,
  utf8ToBase64,
} from "../src/terminal_model.ts";

describe("terminal_model codecs and clamping", () => {
  it("round-trips binary and multi-byte UTF-8 via base64 without corruption", () => {
    const raw = new Uint8Array([0x00, 0x1b, 0x5b, 0x33, 0x31, 0x6d, 0xe2, 0x94, 0x80, 0xff]);
    const b64 = bytesToBase64(raw);
    const decoded = base64ToBytes(b64);
    assert.deepEqual(decoded, raw);

    const text = "hello ─ 🚀 \x1b[32mgreen\x1b[0m\r\n";
    const decodedText = new TextDecoder().decode(base64ToBytes(utf8ToBase64(text)));
    assert.equal(decodedText, text);
  });

  it("chunks large paste payloads within byte cap", () => {
    const big = "a".repeat(70_000);
    const chunks = chunkUtf8Bytes(big, 32_768);
    assert.equal(chunks.length, 3);
    assert.equal(chunks.reduce((acc, c) => acc + c.byteLength, 0), 70_000);
    assert.ok(chunks.every((c) => c.byteLength <= 32_768));
  });

  it("clamps terminal rows and cols", () => {
    assert.deepEqual(clampTerminalSize(0, 0), { rows: 2, cols: 8 });
    assert.deepEqual(clampTerminalSize(999, 5000), { rows: 500, cols: 1000 });
    assert.deepEqual(clampTerminalSize(30.4, 119.6), { rows: 30, cols: 120 });
  });
});

describe("terminal_model workspace key and reconciliation", () => {
  it("builds canonical workspace keys", () => {
    assert.equal(terminalWorkspaceKey(null), "");
    assert.equal(terminalWorkspaceKey({ root: "/srv/app" }), "/srv/app");
    assert.equal(terminalWorkspaceKey({ hostId: "devbox", root: "/srv/app" }), "devbox::/srv/app");
  });

  it("reconciles active terminal preferring current then newest running", () => {
    const mk = (id, running, exitCode) => ({
      id,
      root: "/r",
      title: "zsh",
      rows: 24,
      cols: 80,
      running,
      exitCode,
      createdAt: "2026-12-08T00:00:00Z",
    });
    const list = [mk("t1", false, 0), mk("t2", true), mk("t3", false, 1)];
    assert.equal(reconcileActiveTerminalId(list, "t1"), "t1");
    assert.equal(reconcileActiveTerminalId(list, "missing"), "t2");
    assert.equal(reconcileActiveTerminalId([mk("t1", false, 0)], "missing"), "t1");
    assert.equal(reconcileActiveTerminalId([], "t1"), null);
  });

  it("formats labels and exit badges", () => {
    const running = {
      id: "t1",
      root: "/r",
      cwd: "packages/api",
      title: "zsh",
      rows: 24,
      cols: 80,
      running: true,
      createdAt: "2026-12-08T00:00:00Z",
    };
    assert.equal(formatTerminalLabel(running, 0), "zsh · api");
    assert.equal(formatTerminalExitBadge(running), "");
    assert.equal(formatTerminalExitBadge({ ...running, running: false, exitCode: 127 }), "exit 127");
    assert.equal(
      formatTerminalExitBadge({ ...running, running: false, exitReason: "disconnected" }),
      "disconnected",
    );
  });
});

describe("AckBatcher", () => {
  it("flushes immediately at threshold and on timer for small writes", async () => {
    const flushed = [];
    const batcher = new AckBatcher((n) => flushed.push(n), 100, 15);
    batcher.add(40);
    batcher.add(70);
    assert.deepEqual(flushed, [110]);

    batcher.add(25);
    assert.deepEqual(flushed, [110]);
    await new Promise((r) => setTimeout(r, 30));
    assert.deepEqual(flushed, [110, 25]);
    batcher.dispose();

    // Late write callbacks after dispose must not resurrect timers or acks.
    batcher.add(200);
    batcher.flush();
    await new Promise((r) => setTimeout(r, 30));
    assert.deepEqual(flushed, [110, 25]);
  });

  it("batches purely by threshold when delayMs <= 0 without scheduling a timer", async () => {
    assert.equal(TERMINAL_ACK_THRESHOLD_BYTES, 32 * 1024);
    const flushed = [];
    const batcher = new AckBatcher((n) => flushed.push(n), TERMINAL_ACK_THRESHOLD_BYTES, 0);

    batcher.add(1024);
    batcher.add(4096);
    await new Promise((r) => setTimeout(r, 40));
    assert.deepEqual(flushed, [], "small writes below threshold must not trigger timed acks");

    batcher.add(TERMINAL_ACK_THRESHOLD_BYTES - 5120);
    assert.deepEqual(flushed, [TERMINAL_ACK_THRESHOLD_BYTES]);

    // Subsequent sub-threshold bytes stay buffered without any timer flush.
    batcher.add(128);
    await new Promise((r) => setTimeout(r, 40));
    assert.deepEqual(flushed, [TERMINAL_ACK_THRESHOLD_BYTES]);

    batcher.flush();
    assert.deepEqual(flushed, [TERMINAL_ACK_THRESHOLD_BYTES, 128]);
    batcher.dispose();
  });
});

describe("terminal keyboard escape predicates", () => {
  const mkKey = (over = {}) => ({
    key: "",
    code: "",
    metaKey: false,
    ctrlKey: false,
    altKey: false,
    shiftKey: false,
    ...over,
  });

  it("keeps shell keys inside terminal and allows explicit chord escapes", () => {
    // Ctrl+C, Ctrl+B (tmux), Ctrl+T (fzf), Alt+1, Escape stay in PTY.
    assert.equal(isTerminalEscapeShortcut(mkKey({ key: "c", code: "KeyC", ctrlKey: true }), true), false);
    assert.equal(isTerminalEscapeShortcut(mkKey({ key: "b", code: "KeyB", ctrlKey: true }), true), false);
    assert.equal(isTerminalEscapeShortcut(mkKey({ key: "t", code: "KeyT", ctrlKey: true }), false), false);
    assert.equal(isTerminalEscapeShortcut(mkKey({ key: "1", code: "Digit1", altKey: true }), true), false);
    assert.equal(isTerminalEscapeShortcut(mkKey({ key: "Escape", code: "Escape" }), true), false);
    assert.equal(isTerminalEscapeShortcut(mkKey({ key: "k", code: "KeyK", ctrlKey: true }), false), false);

    // Ctrl+` toggles terminal everywhere.
    assert.equal(isTerminalEscapeShortcut(mkKey({ key: "`", code: "Backquote", ctrlKey: true }), true), true);
    assert.equal(isTerminalEscapeShortcut(mkKey({ key: "`", code: "Backquote", ctrlKey: true }), false), true);

    // Panel chords escape everywhere.
    assert.equal(
      isTerminalEscapeShortcut(mkKey({ key: "E", code: "KeyE", metaKey: true, shiftKey: true }), true),
      true,
    );
    assert.equal(
      isTerminalEscapeShortcut(mkKey({ key: "G", code: "KeyG", ctrlKey: true, shiftKey: true }), false),
      true,
    );
    // Cmd+K escapes on macOS.
    assert.equal(isTerminalEscapeShortcut(mkKey({ key: "k", code: "KeyK", metaKey: true }), true), true);
  });

  it("matches Cmd+F on macOS and Ctrl+Shift+F on Windows/Linux for terminal find", () => {
    assert.equal(isTerminalFindShortcut(mkKey({ key: "f", code: "KeyF", metaKey: true }), true), true);
    assert.equal(isTerminalFindShortcut(mkKey({ key: "f", code: "KeyF", ctrlKey: true }), false), false);
    assert.equal(
      isTerminalFindShortcut(mkKey({ key: "F", code: "KeyF", ctrlKey: true, shiftKey: true }), false),
      true,
    );
  });
});
