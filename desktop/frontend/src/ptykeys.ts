/**
 * Keyboard-to-PTY byte translation for the desktop shell card's raw-keys
 * mode. Line mode sends "text\n" on Enter, which cannot drive full-screen
 * programs (vim, less, top, REPL history), so raw mode forwards each key the
 * way a VT100-compatible terminal would. Kept DOM-free for node --test.
 */

/** The subset of KeyboardEvent fields the translator reads. */
export interface PtyKey {
  key: string;
  ctrlKey: boolean;
  altKey: boolean;
  metaKey: boolean;
}

const ESC = "\x1b";

/** Named keys and the bytes xterm sends for them in normal cursor mode. */
const NAMED_KEYS: Readonly<Record<string, string>> = {
  Enter: "\r",
  Backspace: "\x7f",
  Tab: "\t",
  Escape: ESC,
  ArrowUp: `${ESC}[A`,
  ArrowDown: `${ESC}[B`,
  ArrowRight: `${ESC}[C`,
  ArrowLeft: `${ESC}[D`,
  Home: `${ESC}[H`,
  End: `${ESC}[F`,
  Delete: `${ESC}[3~`,
  PageUp: `${ESC}[5~`,
  PageDown: `${ESC}[6~`,
};

/** ASCII code of "@"; Ctrl+@..Ctrl+_ map to 0x00..0x1f by subtracting it. */
const CTRL_BASE = 0x40;
const CTRL_MAX = 0x5f;
const ASCII_LIMIT = 0x80;

/**
 * Returns the bytes to write for one key press, or null when the key should
 * be left to the browser (Cmd shortcuts, bare modifiers, unknown keys).
 */
export function ptyBytesForKey(ev: PtyKey): string | null {
  if (ev.metaKey) return null;
  const named = NAMED_KEYS[ev.key];
  if (named !== undefined) {
    if (ev.key === "Tab" && ev.ctrlKey) return null;
    return ev.altKey ? ESC + named : named;
  }
  if (ev.key.length !== 1) return null;
  if (ev.ctrlKey) {
    const code = ev.key.toUpperCase().charCodeAt(0);
    if (code === 0x20) return "\x00";
    if (code < CTRL_BASE || code > CTRL_MAX) return null;
    const ctrl = String.fromCharCode(code - CTRL_BASE);
    return ev.altKey ? ESC + ctrl : ctrl;
  }
  // macOS Option composes characters ("†" for Option+T); send those as typed
  // and only Meta-prefix plain ASCII.
  const asciiAlt = ev.altKey && ev.key.charCodeAt(0) < ASCII_LIMIT;
  return asciiAlt ? ESC + ev.key : ev.key;
}
