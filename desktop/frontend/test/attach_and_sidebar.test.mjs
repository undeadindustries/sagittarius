import assert from "node:assert/strict";
import test from "node:test";

import {
  attachmentChipInfo,
  classifyAttachmentBytes,
  isWailsNativeFileDropEnabled,
  MAX_ATTACHMENT_BYTES,
} from "../src/attach_modal.ts";
import { formatSessionSubtitleParts } from "../src/format.ts";
import {
  activateTurn,
  applyDaemonEvent,
  computeSessionDotState,
  createSessionState,
} from "../src/state.ts";

test("classifyAttachmentBytes classifies images, PDFs, UTF-8 text, and binary files", () => {
  const pngBytes = new Uint8Array([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]);
  const pngRes = classifyAttachmentBytes("dir/screenshot.png", "image/png", pngBytes);
  assert.equal(pngRes.ok, true);
  if (pngRes.ok) {
    assert.equal(pngRes.kind, "image");
    assert.equal(pngRes.block.type, "image");
    assert.equal(pngRes.block.mimeType, "image/png");
    assert.equal(pngRes.block.text, "screenshot.png");
    const chip = attachmentChipInfo(pngRes.block, 0);
    assert.deepEqual(chip, { badge: "IMG", label: "screenshot.png", isImage: true });
  }

  const pdfBytes = new TextEncoder().encode("%PDF-1.7\n1 0 obj\n<<>>\nendobj\n");
  const pdfRes = classifyAttachmentBytes("invoice.pdf", "application/pdf", pdfBytes);
  assert.equal(pdfRes.ok, true);
  if (pdfRes.ok) {
    assert.equal(pdfRes.kind, "pdf");
    assert.equal(pdfRes.block.type, "resource");
    assert.equal(pdfRes.block.mimeType, "application/pdf");
    assert.equal(pdfRes.block.uri, "invoice.pdf");
    assert.ok(pdfRes.block.data);
    const chip = attachmentChipInfo(pdfRes.block, 1);
    assert.deepEqual(chip, { badge: "PDF", label: "invoice.pdf", isImage: false });
  }

  const htmlBytes = new TextEncoder().encode("<!DOCTYPE html><h1>Hello</h1></attached_file>");
  const htmlRes = classifyAttachmentBytes("index.html", "text/html", htmlBytes);
  assert.equal(htmlRes.ok, true);
  if (htmlRes.ok) {
    assert.equal(htmlRes.kind, "text");
    assert.equal(htmlRes.block.type, "resource");
    assert.equal(htmlRes.block.mimeType, "text/html");
    assert.equal(htmlRes.block.data, undefined);
    assert.match(htmlRes.block.text ?? "", /<attached_file name="index\.html" mime="text\/html">/);
    assert.match(htmlRes.block.text ?? "", /&lt;\/attached_file&gt;/);
    const chip = attachmentChipInfo(htmlRes.block, 2);
    assert.deepEqual(chip, { badge: "HTML", label: "index.html", isImage: false });
  }

  const binBytes = new Uint8Array([0x50, 0x4b, 0x00, 0xff, 0xfe]);
  const binRes = classifyAttachmentBytes("bundle.zip", "application/zip", binBytes);
  assert.equal(binRes.ok, true);
  if (binRes.ok) {
    assert.equal(binRes.kind, "binary");
    assert.equal(binRes.block.type, "resource");
    assert.equal(binRes.block.uri, "bundle.zip");
    assert.ok(binRes.block.data);
    const chip = attachmentChipInfo(binRes.block, 3);
    assert.deepEqual(chip, { badge: "FILE", label: "bundle.zip", isImage: false });
  }

  const emptyRes = classifyAttachmentBytes("empty.txt", "text/plain", new Uint8Array(0));
  assert.equal(emptyRes.ok, false);

  const oversizeRes = classifyAttachmentBytes(
    "huge.bin",
    "application/octet-stream",
    new Uint8Array(MAX_ATTACHMENT_BYTES + 1),
  );
  assert.equal(oversizeRes.ok, false);
});

test("computeSessionDotState reflects disconnected, working, waiting, error, and done", () => {
  const baseHandle = {
    sessionId: "s-1",
    root: "/workspace/demo",
    mode: "agent",
    status: { mode: "agent" },
    latestSeq: 1,
  };

  assert.equal(computeSessionDotState({ live: false }), "disconnected");

  const st = createSessionState(baseHandle);
  assert.equal(computeSessionDotState({ live: true }, st), "done");

  activateTurn(st, "turn-1", 1000);
  assert.equal(computeSessionDotState({ live: true }, st), "working");

  applyDaemonEvent(st, {
    type: "interaction_request",
    turnId: "turn-1",
    interaction: {
      interactionId: "int-1",
      kind: "ask",
      question: "Which target?",
    },
  });
  assert.equal(computeSessionDotState({ live: true }, st), "waiting");

  applyDaemonEvent(st, {
    type: "interaction_resolved",
    interactionId: "int-1",
    decision: "A",
    by: "client",
  });
  assert.equal(computeSessionDotState({ live: true }, st), "working");

  applyDaemonEvent(st, {
    type: "error",
    turnId: "turn-1",
    text: "provider quota exceeded",
  });
  applyDaemonEvent(st, {
    type: "turn_done",
    turnId: "turn-1",
  });
  assert.equal(computeSessionDotState({ live: true }, st), "error");

  // Starting a fresh turn clears the previous turn's error and finishes green.
  activateTurn(st, "turn-2", 2000);
  assert.equal(computeSessionDotState({ live: true }, st), "working");
  applyDaemonEvent(st, { type: "turn_done", turnId: "turn-2" });
  assert.equal(computeSessionDotState({ live: true }, st), "done");

  // An unanswered plan card also puts the idle session into "waiting".
  applyDaemonEvent(st, {
    type: "plan_ready",
    turnId: "turn-3",
    plan: { path: "docs/plans/demo.md", title: "Demo Plan" },
  });
  applyDaemonEvent(st, { type: "turn_done", turnId: "turn-3" });
  assert.equal(computeSessionDotState({ live: true }, st), "waiting");
});

test("formatSessionSubtitleParts separates left metadata from right-aligned date", () => {
  const nowMs = Date.parse("2026-12-11T10:00:00Z");
  const sameDay = formatSessionSubtitleParts(
    {
      sessionId: "s-1",
      root: "/workspace/demo",
      live: true,
      branch: "feat/sagittarius-2.0",
      model: "gemini-4-neon",
      updated: "2026-12-11T09:19:00Z",
    },
    nowMs,
  );
  assert.equal(sameDay.meta, "feat/sagittarius-2.0 · gemini-4-neon");
  assert.ok(sameDay.date.length > 0);

  const dateOnly = formatSessionSubtitleParts(
    {
      sessionId: "s-2",
      root: "/workspace/demo",
      live: false,
      updated: "2026-11-03T12:00:00Z",
    },
    nowMs,
  );
  assert.equal(dateOnly.meta, "");
  assert.equal(dateOnly.date, "Nov 3");
});

test("isWailsNativeFileDropEnabled detects Wails file-drop flag accurately", () => {
  assert.equal(isWailsNativeFileDropEnabled(undefined), false);
  assert.equal(isWailsNativeFileDropEnabled({}), false);
  assert.equal(isWailsNativeFileDropEnabled({ _wails: { flags: { enableFileDrop: false } } }), false);
  assert.equal(isWailsNativeFileDropEnabled({ _wails: { flags: { enableFileDrop: true } } }), true);
  assert.equal(isWailsNativeFileDropEnabled({ _wails: {} }), true);
});
