/**
 * Pure, DOM-free state, codec, flow-control, and keyboard-escape helpers for
 * the integrated Terminal tab. Tested directly under `node --test`.
 */
import type { ShortcutKey } from "./shortcuts.ts";
import type { FSRef, TerminalInfo } from "./types.ts";

export const ACK_FLUSH_BYTES = 64 * 1024;
export const TERMINAL_ACK_THRESHOLD_BYTES = 32 * 1024;
export const ACK_FLUSH_DELAY_MS = 25;
export const MAX_WRITE_CHUNK_BYTES = 32 * 1024;

export const MIN_TERM_ROWS = 2;
export const MAX_TERM_ROWS = 500;
export const MIN_TERM_COLS = 8;
export const MAX_TERM_COLS = 1000;

/** Canonical workspace identity string matching FSRef{hostId, root}. */
export function terminalWorkspaceKey(ref: FSRef | null | undefined): string {
  if (!ref || !ref.root) return "";
  const host = (ref.hostId ?? "").trim();
  return host ? `${host}::${ref.root}` : ref.root;
}

/** Clamps terminal grid dimensions to valid daemon bounds. */
export function clampTerminalSize(rows: number, cols: number): { rows: number; cols: number } {
  const r = Number.isFinite(rows) ? Math.round(rows) : 24;
  const c = Number.isFinite(cols) ? Math.round(cols) : 80;
  return {
    rows: Math.max(MIN_TERM_ROWS, Math.min(MAX_TERM_ROWS, r)),
    cols: Math.max(MIN_TERM_COLS, Math.min(MAX_TERM_COLS, c)),
  };
}

/** Encodes raw bytes to standard base64 without overflowing Function.apply stacks. */
export function bytesToBase64(bytes: Uint8Array): string {
  if (bytes.byteLength === 0) return "";
  const CHUNK = 0x8000;
  let binary = "";
  for (let i = 0; i < bytes.byteLength; i += CHUNK) {
    const slice = bytes.subarray(i, Math.min(i + CHUNK, bytes.byteLength));
    binary += String.fromCharCode(...slice);
  }
  return btoa(binary);
}

/** Encodes a UTF-8 string (such as xterm onData input) into base64 bytes. */
export function utf8ToBase64(text: string): string {
  if (text.length === 0) return "";
  return bytesToBase64(new TextEncoder().encode(text));
}

/** Decodes standard base64 PTY output into raw bytes for xterm.write(Uint8Array). */
export function base64ToBytes(b64: string): Uint8Array {
  if (!b64) return new Uint8Array(0);
  const binary = atob(b64);
  const out = new Uint8Array(binary.length);
  for (let i = 0; i < binary.length; i++) {
    out[i] = binary.charCodeAt(i);
  }
  return out;
}

/** Splits a large paste payload into bounded UTF-8 byte chunks <= MAX_WRITE_CHUNK_BYTES. */
export function chunkUtf8Bytes(text: string, maxBytes = MAX_WRITE_CHUNK_BYTES): Uint8Array[] {
  const encoded = new TextEncoder().encode(text);
  if (encoded.byteLength === 0) return [];
  if (encoded.byteLength <= maxBytes) return [encoded];
  const chunks: Uint8Array[] = [];
  for (let i = 0; i < encoded.byteLength; i += maxBytes) {
    chunks.push(encoded.subarray(i, Math.min(i + maxBytes, encoded.byteLength)));
  }
  return chunks;
}

/**
 * Picks which terminal should be active after `list` refreshes or the active
 * terminal is killed: keep `currentId` if still present, otherwise prefer the
 * newest running terminal, otherwise the last item in the list, else null.
 */
export function reconcileActiveTerminalId(
  list: readonly TerminalInfo[],
  currentId: string | null,
): string | null {
  if (list.length === 0) return null;
  if (currentId && list.some((t) => t.id === currentId)) {
    return currentId;
  }
  for (let i = list.length - 1; i >= 0; i--) {
    const item = list[i];
    if (item && item.running) return item.id;
  }
  return list[list.length - 1]?.id ?? null;
}

/** Formats a concise tab/pill label such as "zsh" or "zsh (sub/dir)". */
export function formatTerminalLabel(info: TerminalInfo, index: number): string {
  const base = info.title.trim() || info.shell?.trim() || `shell ${index + 1}`;
  if (info.cwd && info.cwd.trim() !== "") {
    const segs = info.cwd.split("/").filter(Boolean);
    const leaf = segs[segs.length - 1];
    if (leaf && !base.includes(leaf)) {
      return `${base} · ${leaf}`;
    }
  }
  return base;
}

/** Formats an exited terminal's status badge text. */
export function formatTerminalExitBadge(info: TerminalInfo): string {
  if (info.running) return "";
  if (info.exitReason === "disconnected") return "disconnected";
  if (info.exitReason === "killed") return "killed";
  if (typeof info.exitCode === "number") return `exit ${info.exitCode}`;
  return "exited";
}

/**
 * Coalesces consumed byte counts from xterm write callbacks into bounded
 * `terminal/ack` calls (flushing at `thresholdBytes` or after `delayMs`).
 */
export class AckBatcher {
  private pending = 0;
  private disposed = false;
  private timer: ReturnType<typeof setTimeout> | null = null;
  private readonly thresholdBytes: number;
  private readonly delayMs: number;
  private readonly flushFn: (bytes: number) => void;

  constructor(
    flushFn: (bytes: number) => void,
    thresholdBytes = ACK_FLUSH_BYTES,
    delayMs = ACK_FLUSH_DELAY_MS,
  ) {
    this.flushFn = flushFn;
    this.thresholdBytes = thresholdBytes;
    this.delayMs = delayMs;
  }

  public add(bytes: number): void {
    if (this.disposed || bytes <= 0) return;
    this.pending += bytes;
    if (this.pending >= this.thresholdBytes) {
      this.flush();
      return;
    }
    if (this.delayMs > 0 && this.timer === null) {
      this.timer = setTimeout(() => {
        this.timer = null;
        this.flush();
      }, this.delayMs);
    }
  }

  public flush(): void {
    if (this.timer !== null) {
      clearTimeout(this.timer);
      this.timer = null;
    }
    if (this.disposed || this.pending <= 0) return;
    const n = this.pending;
    this.pending = 0;
    this.flushFn(n);
  }

  public dispose(): void {
    this.disposed = true;
    if (this.timer !== null) {
      clearTimeout(this.timer);
      this.timer = null;
    }
    this.pending = 0;
  }
}

/**
 * Returns true when a key event inside the focused xterm terminal should be
 * intercepted by Sagittarius's app-level shortcut router instead of being sent
 * to the PTY shell.
 *
 * Interactive terminal shells rely heavily on Ctrl+C/D/Z/R/L/B/T/W/A/E/K/P/N,
 * Alt+keys (readline), and Escape (vim). Only explicit chord escapes leave the
 * terminal.
 */
export function isTerminalEscapeShortcut(ev: ShortcutKey, isMac: boolean): boolean {
  const key = ev.key.toLowerCase();

  // Ctrl+` and Ctrl+Shift+` always toggle/spawn the terminal across every OS.
  if (ev.ctrlKey && !ev.metaKey && !ev.altKey && !ev.altGraph && ev.code === "Backquote") {
    return true;
  }

  // Primary+Alt+B toggles the right panel everywhere (skip AltGr on Win/Linux).
  const primary = isMac ? ev.metaKey && !ev.ctrlKey : ev.ctrlKey && !ev.metaKey;
  if (primary && ev.altKey && !ev.shiftKey && !ev.altGraph && ev.code === "KeyB") {
    if (isMac || key === "b" || ev.key.length > 1) return true;
  }

  // Panel surface focus chords: Cmd/Ctrl+Shift+E (Files), Cmd/Ctrl+Shift+G (Changes).
  if (primary && !ev.altKey && ev.shiftKey && (ev.code === "KeyE" || ev.code === "KeyG")) {
    return true;
  }

  // macOS Cmd shortcuts do not collide with POSIX Ctrl-based terminal chords.
  if (isMac && primary && !ev.altKey && !ev.shiftKey) {
    if (
      key === "k" ||
      key === "p" ||
      key === "n" ||
      key === "o" ||
      key === "," ||
      key === "w" ||
      key === "-" ||
      key === "0" ||
      key === "=" ||
      key === "+" ||
      ev.code === "Minus" ||
      ev.code === "Digit0" ||
      ev.code === "Equal" ||
      ev.code === "NumpadAdd" ||
      ev.code === "NumpadSubtract" ||
      ev.code === "Numpad0"
    ) {
      return true;
    }
  }
  if (isMac && primary && !ev.altKey && ev.shiftKey) {
    if (ev.code === "KeyN" || ev.code === "KeyO" || ev.code === "KeyR") {
      return true;
    }
  }

  // Non-macOS Ctrl+Shift+K (command palette fallback isn't needed; Ctrl+Shift+N/O/R
  // and F11 remain safe app escapes while bare Ctrl+C/K/P/N/B/T/W stay in the shell).
  if (!isMac && ev.key === "F11") {
    return true;
  }
  return false;
}

/** Returns true when a key event inside the terminal should open the inline Find bar. */
export function isTerminalFindShortcut(ev: ShortcutKey, isMac: boolean): boolean {
  if (isMac) {
    return ev.metaKey && !ev.ctrlKey && !ev.altKey && !ev.shiftKey && ev.code === "KeyF";
  }
  return ev.ctrlKey && !ev.metaKey && !ev.altKey && ev.shiftKey && ev.code === "KeyF";
}

export function formatTerminalUpgradeMessage(hostLabel: string): string {
  return `Update Sagittarius on ${hostLabel} to open integrated terminals.`;
}
