// CSP-safe ANSI SGR parser and DOM renderer for PTY/shell tool output.
// Converts ANSI SGR color and text-style sequences into CSS classes while
// stripping cursor/OSC/non-SGR escape sequences and control characters so
// raw ESC (`\x1b`) glyphs never leak into WebView <pre> blocks.

import { clearNode, el } from "./dom.ts";

export interface AnsiSegment {
  text: string;
  className: string;
}

interface AnsiStyleState {
  bold: boolean;
  dim: boolean;
  italic: boolean;
  underline: boolean;
  strike: boolean;
  fg: number; // -1 default, 0..15 ANSI color index
  bg: number; // -1 default, 0..15 ANSI color index
}

const ANSI_16_RGB: ReadonlyArray<readonly [number, number, number]> = [
  [30, 34, 42],    // 0 black
  [224, 108, 117], // 1 red
  [152, 195, 121], // 2 green
  [229, 192, 123], // 3 yellow
  [97, 175, 239],  // 4 blue
  [198, 120, 221], // 5 magenta
  [86, 182, 194],  // 6 cyan
  [171, 178, 191], // 7 white
  [92, 99, 112],   // 8 bright black (gray)
  [255, 123, 134], // 9 bright red
  [173, 219, 140], // 10 bright green
  [242, 208, 141], // 11 bright yellow
  [124, 196, 255], // 12 bright blue
  [217, 146, 237], // 13 bright magenta
  [109, 212, 224], // 14 bright cyan
  [230, 237, 243], // 15 bright white
];

function emptyState(): AnsiStyleState {
  return {
    bold: false,
    dim: false,
    italic: false,
    underline: false,
    strike: false,
    fg: -1,
    bg: -1,
  };
}

function stateToClassName(s: AnsiStyleState): string {
  const cls: string[] = [];
  if (s.bold) cls.push("sag-ansi-bold");
  if (s.dim) cls.push("sag-ansi-dim");
  if (s.italic) cls.push("sag-ansi-italic");
  if (s.underline) cls.push("sag-ansi-ul");
  if (s.strike) cls.push("sag-ansi-strike");
  if (s.fg >= 0 && s.fg <= 15) cls.push(`sag-ansi-fg-${s.fg}`);
  if (s.bg >= 0 && s.bg <= 15) cls.push(`sag-ansi-bg-${s.bg}`);
  return cls.join(" ");
}

function nearestAnsi16(r: number, g: number, b: number): number {
  let bestIdx = 7;
  let bestDist = Infinity;
  for (let i = 0; i < ANSI_16_RGB.length; i++) {
    const [cr, cg, cb] = ANSI_16_RGB[i]!;
    const dr = r - cr;
    const dg = g - cg;
    const db = b - cb;
    const dist = dr * dr + dg * dg + db * db;
    if (dist < bestDist) {
      bestDist = dist;
      bestIdx = i;
    }
  }
  return bestIdx;
}

function ansi256To16(n: number): number {
  if (n < 0 || n > 255 || !Number.isFinite(n)) return -1;
  if (n < 16) return n;
  if (n >= 232) {
    // 24-step grayscale ramp (8..238)
    const lum = 8 + (n - 232) * 10;
    return nearestAnsi16(lum, lum, lum);
  }
  const idx = n - 16;
  const r6 = Math.floor(idx / 36);
  const g6 = Math.floor((idx % 36) / 6);
  const b6 = idx % 6;
  const step = (v: number): number => (v === 0 ? 0 : 55 + v * 40);
  return nearestAnsi16(step(r6), step(g6), step(b6));
}

function applySgrParams(state: AnsiStyleState, rawParams: string): void {
  if (rawParams === "") {
    Object.assign(state, emptyState());
    return;
  }
  // Support standard `;`-delimited and ITU T.416 `:`-delimited subparameters.
  const groups = rawParams.split(";");
  for (let i = 0; i < groups.length; i++) {
    const group = groups[i] ?? "";
    if (group.includes(":")) {
      const sub = group.split(":").map((part) => (part === "" ? 0 : Number(part)));
      const code = sub[0] ?? 0;
      if ((code === 38 || code === 48) && sub[1] === 5 && sub.length >= 3) {
        const mapped = ansi256To16(sub[2] ?? -1);
        if (mapped >= 0) {
          if (code === 38) state.fg = mapped;
          else state.bg = mapped;
        }
      } else if ((code === 38 || code === 48) && sub[1] === 2) {
        // Both `38:2::R:G:B` (colorspace omitted) and `38:2:R:G:B`.
        const offset = sub.length >= 6 ? 3 : 2;
        if (sub.length >= offset + 3) {
          const mapped = nearestAnsi16(
            sub[offset] ?? 0,
            sub[offset + 1] ?? 0,
            sub[offset + 2] ?? 0,
          );
          if (code === 38) state.fg = mapped;
          else state.bg = mapped;
        }
      }
      continue;
    }

    const code = group === "" ? 0 : Number(group);
    if (!Number.isInteger(code)) continue;

    switch (code) {
      case 0:
        Object.assign(state, emptyState());
        break;
      case 1:
        state.bold = true;
        break;
      case 2:
        state.dim = true;
        break;
      case 3:
        state.italic = true;
        break;
      case 4:
        state.underline = true;
        break;
      case 9:
        state.strike = true;
        break;
      case 22:
        state.bold = false;
        state.dim = false;
        break;
      case 23:
        state.italic = false;
        break;
      case 24:
        state.underline = false;
        break;
      case 29:
        state.strike = false;
        break;
      case 39:
        state.fg = -1;
        break;
      case 49:
        state.bg = -1;
        break;
      case 38:
      case 48: {
        const mode = Number(groups[i + 1] ?? NaN);
        if (mode === 5 && i + 2 < groups.length) {
          const idx = Number(groups[i + 2]);
          const mapped = ansi256To16(idx);
          if (mapped >= 0) {
            if (code === 38) state.fg = mapped;
            else state.bg = mapped;
          }
          i += 2;
        } else if (mode === 2 && i + 4 < groups.length) {
          const r = Number(groups[i + 2]);
          const g = Number(groups[i + 3]);
          const b = Number(groups[i + 4]);
          if (Number.isFinite(r) && Number.isFinite(g) && Number.isFinite(b)) {
            const mapped = nearestAnsi16(r, g, b);
            if (code === 38) state.fg = mapped;
            else state.bg = mapped;
          }
          i += 4;
        }
        break;
      }
      default:
        if (code >= 30 && code <= 37) {
          state.fg = code - 30;
        } else if (code >= 90 && code <= 97) {
          state.fg = code - 90 + 8;
        } else if (code >= 40 && code <= 47) {
          state.bg = code - 40;
        } else if (code >= 100 && code <= 107) {
          state.bg = code - 100 + 8;
        }
        break;
    }
  }
}

function stripNonPrintables(s: string): string {
  // Normalize CRLF -> LF and strip stray ESC/C0 control bytes (except \n, \t).
  let out = "";
  for (let i = 0; i < s.length; i++) {
    const ch = s.charCodeAt(i);
    if (ch === 0x0d) {
      if (s.charCodeAt(i + 1) === 0x0a) continue;
      out += "\n";
      continue;
    }
    if (ch === 0x09 || ch === 0x0a || (ch >= 0x20 && ch !== 0x7f)) {
      out += s[i];
    }
  }
  return out;
}

// Matches full ECMA-48 CSI (`\x1b[ params intermediates final`), OSC, DCS/PM/APC,
// and 2-byte ESC sequences. Capture groups 1..3 hold CSI params, intermediates, and final byte.
const ANSI_TOKEN_RE =
  // eslint-disable-next-line no-control-regex
  /\x1b\[([\x30-\x3f]*)([\x20-\x2f]*)([\x40-\x7e])|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)?|\x1b[P_^][^\x1b]*(?:\x1b\\)?|\x1b[@-Z\\-_]|\x1b./g;

// Normalizes CRLF broken by intervening CSI sequences (e.g. `\r\x1b[0m\n`)
// without emitting a spurious double newline or losing SGR state changes.
const CRLF_WITH_CSI_RE =
  // eslint-disable-next-line no-control-regex
  /\r((?:\x1b\[[\x30-\x3f]*[\x20-\x2f]*[\x40-\x7e])+)\n/g;

/** Tracks the last raw ANSI string rendered per element so unchanged polls preserve selection. */
const lastRenderedAnsi = new WeakMap<HTMLElement, string>();

/**
 * Parses ANSI-escaped terminal output into normalized text segments tagged with
 * CSP-safe `.sag-ansi-*` CSS classes. Non-SGR escape sequences and raw control
 * bytes are stripped cleanly.
 */
export function parseAnsiSegments(raw: string): AnsiSegment[] {
  if (!raw) return [];
  if (!raw.includes("\x1b")) {
    const clean = stripNonPrintables(raw);
    return clean ? [{ text: clean, className: "" }] : [];
  }

  const normalized = raw.includes("\r") ? raw.replace(CRLF_WITH_CSI_RE, "$1\n") : raw;
  const state = emptyState();
  const segments: AnsiSegment[] = [];
  const pushText = (chunk: string, cls: string): void => {
    const clean = stripNonPrintables(chunk);
    if (!clean) return;
    const prev = segments[segments.length - 1];
    if (prev && prev.className === cls) {
      prev.text += clean;
    } else {
      segments.push({ text: clean, className: cls });
    }
  };

  ANSI_TOKEN_RE.lastIndex = 0;
  let lastIndex = 0;
  let m: RegExpExecArray | null;
  while ((m = ANSI_TOKEN_RE.exec(normalized)) !== null) {
    if (m.index > lastIndex) {
      pushText(normalized.slice(lastIndex, m.index), stateToClassName(state));
    }
    const csiParams = m[1];
    const csiIntermediates = m[2];
    const csiFinal = m[3];
    if (
      csiParams !== undefined &&
      csiIntermediates === "" &&
      csiFinal === "m" &&
      !/[<=>?]/.test(csiParams)
    ) {
      applySgrParams(state, csiParams);
    }
    lastIndex = ANSI_TOKEN_RE.lastIndex;
  }
  if (lastIndex < normalized.length) {
    pushText(normalized.slice(lastIndex), stateToClassName(state));
  }
  return segments;
}

/**
 * Renders terminal or tool output into `target`, converting ANSI SGR codes into
 * styled `<span>` nodes using safe `textContent` and `.sag-ansi-*` CSS classes.
 * Skips DOM replacement when `raw` matches the last string rendered into
 * `target` so polling refreshes preserve user text selection.
 */
export function renderAnsiInto(target: HTMLElement, raw: string): void {
  if (lastRenderedAnsi.get(target) === raw) {
    return;
  }
  lastRenderedAnsi.set(target, raw);
  if (!raw.includes("\x1b")) {
    const clean = stripNonPrintables(raw);
    if (target.childNodes.length === 0 && target.textContent === clean) {
      return;
    }
    target.textContent = clean;
    return;
  }
  const segments = parseAnsiSegments(raw);
  clearNode(target);
  const frag = document.createDocumentFragment();
  for (const seg of segments) {
    if (!seg.className) {
      frag.appendChild(document.createTextNode(seg.text));
    } else {
      frag.appendChild(el("span", { className: seg.className, text: seg.text }));
    }
  }
  target.appendChild(frag);
}
