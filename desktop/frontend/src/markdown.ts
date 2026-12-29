import { btn, clearNode, el } from "./dom.ts";

export type MarkdownBlock =
  | { kind: "code"; lang: string; code: string }
  | { kind: "heading"; level: 1 | 2 | 3 | 4 | 5 | 6; text: string }
  | { kind: "hr" }
  | { kind: "blockquote"; lines: string[] }
  | {
      kind: "list";
      ordered: boolean;
      start?: number;
      items: string[];
      itemBlocks?: MarkdownBlock[][];
    }
  | { kind: "table"; headers: string[]; rows: string[][] }
  | { kind: "paragraph"; text: string };

export type ClassifiedMarkdownHref =
  | { kind: "external"; href: string }
  | { kind: "workspace_rel"; relPath: string; line?: number }
  | { kind: "workspace_abs"; absPath: string; line?: number };

export type InlineToken =
  | { kind: "text"; text: string }
  | { kind: "code"; text: string }
  | { kind: "strong"; text: string; children?: InlineToken[] }
  | { kind: "em"; text: string; children?: InlineToken[] }
  | {
      kind: "link";
      label: string;
      href: string;
      fileLink?: { kind: "rel" | "abs"; path: string; line?: number };
      children?: InlineToken[];
    };

// sanitizeHref allows only http: and https: URLs. Any javascript:, data:,
// vbscript:, file:, or malformed URL returns null so it renders as plain text.
export function sanitizeHref(raw: string): string | null {
  const trimmed = raw.trim();
  if (!trimmed) return null;
  try {
    const parsed = new URL(trimmed);
    if (parsed.protocol === "http:" || parsed.protocol === "https:") {
      return parsed.toString();
    }
    return null;
  } catch {
    return null;
  }
}

const CONTROL_CHAR_RE = /[\x00-\x1f\x7f]/;
const HASH_LINE_RE = /^L(\d+)(?:-L?\d+)?$/i;
const COLON_LINE_RE = /:(\d+)(?::\d+)?$/;
const BARE_FILE_COLON_LINE_RE = /^[^/:\\]+\.[^/:\\]+:(\d+)(?::\d+)?$/;

function parseLineNumber(raw: string): number | undefined {
  const n = Number.parseInt(raw, 10);
  if (!Number.isSafeInteger(n) || n <= 0) return undefined;
  return n;
}

function splitPathAndLine(input: string): { path: string; line?: number } {
  let base = input;
  let line: number | undefined;
  const hashIdx = base.indexOf("#");
  if (hashIdx >= 0) {
    const frag = base.slice(hashIdx + 1).trim();
    base = base.slice(0, hashIdx);
    const m = HASH_LINE_RE.exec(frag);
    if (m?.[1]) {
      line = parseLineNumber(m[1]);
    }
  }
  const queryIdx = base.indexOf("?");
  if (queryIdx >= 0) {
    base = base.slice(0, queryIdx);
  }
  if (line === undefined) {
    const colonMatch = COLON_LINE_RE.exec(base);
    if (colonMatch?.[1]) {
      const candidate = base.slice(0, colonMatch.index);
      if (candidate.length > 0) {
        base = candidate;
        line = parseLineNumber(colonMatch[1]);
      }
    }
  }
  return line !== undefined ? { path: base, line } : { path: base };
}

function hasUnsafePathSegments(normalized: string): boolean {
  const segments = normalized.split("/");
  return segments.some((seg) => seg === ".." || seg === ".");
}

function safeDecodeURIComponent(raw: string): string | null {
  try {
    return decodeURIComponent(raw);
  } catch {
    return null;
  }
}

/**
 * Classifies a Markdown link destination into either an external http(s) URL,
 * a workspace-relative file path (e.g. `docs/plans/foo.md`, `./a.go#L42`),
 * or an absolute path / `file://` URL (which callers only open if it resolves
 * inside the active workspace root). Rejects dangerous schemes (`javascript:`,
 * `data:`, `vbscript:`, `mailto:`, etc.) and `..` path traversal.
 */
export function classifyMarkdownHref(raw: string): ClassifiedMarkdownHref | null {
  const trimmed = raw.trim();
  if (!trimmed || CONTROL_CHAR_RE.test(trimmed)) return null;
  if (trimmed.startsWith("//") || trimmed.startsWith("#")) return null;

  const lower = trimmed.toLowerCase();
  if (lower.startsWith("http://") || lower.startsWith("https://")) {
    const safe = sanitizeHref(trimmed);
    return safe !== null ? { kind: "external", href: safe } : null;
  }

  if (lower.startsWith("file://")) {
    try {
      const parsed = new URL(trimmed);
      if (parsed.protocol !== "file:") return null;
      // Reject non-local file:// hosts (e.g. file://evil.example/share).
      if (parsed.hostname && parsed.hostname.toLowerCase() !== "localhost") {
        return null;
      }
      const decoded = safeDecodeURIComponent(parsed.pathname);
      if (!decoded || CONTROL_CHAR_RE.test(decoded)) return null;
      let absPath = decoded;
      if (/^\/[a-zA-Z]:\//.test(absPath)) {
        absPath = absPath.slice(1);
      }
      let line: number | undefined;
      if (parsed.hash.startsWith("#")) {
        const m = HASH_LINE_RE.exec(parsed.hash.slice(1).trim());
        if (m?.[1]) line = parseLineNumber(m[1]);
      }
      if (hasUnsafePathSegments(absPath.replace(/^\/+/, ""))) return null;
      return line !== undefined
        ? { kind: "workspace_abs", absPath, line }
        : { kind: "workspace_abs", absPath };
    } catch {
      return null;
    }
  }

  // Absolute POSIX path (/Users/..., /home/...): treat like file:// so callers
  // still enforce active workspace containment before opening.
  if (trimmed.startsWith("/")) {
    const { path: rawPath, line } = splitPathAndLine(trimmed);
    const decoded = safeDecodeURIComponent(rawPath) ?? rawPath;
    if (!decoded || decoded === "/" || CONTROL_CHAR_RE.test(decoded)) return null;
    const normalized = decoded.replace(/\/+/g, "/");
    if (hasUnsafePathSegments(normalized.replace(/^\/+/, ""))) return null;
    return line !== undefined
      ? { kind: "workspace_abs", absPath: normalized, line }
      : { kind: "workspace_abs", absPath: normalized };
  }

  // Block URI schemes (javascript:, data:, mailto:, custom.scheme:, etc.)
  // while permitting bare `file.ext:42` or `file.ext:42:10` references.
  const firstSlash = trimmed.search(/[/\\]/);
  const firstColon = trimmed.indexOf(":");
  if (firstColon >= 0 && (firstSlash < 0 || firstColon < firstSlash)) {
    if (!BARE_FILE_COLON_LINE_RE.test(trimmed)) {
      return null;
    }
  }

  const { path: rawRel, line } = splitPathAndLine(trimmed);
  const decodedRel = safeDecodeURIComponent(rawRel) ?? rawRel;
  if (!decodedRel || CONTROL_CHAR_RE.test(decodedRel)) return null;
  let relPath = decodedRel.replace(/\\/g, "/");
  while (relPath.startsWith("./")) {
    relPath = relPath.slice(2);
  }
  relPath = relPath.replace(/\/+$/, "");
  if (!relPath || relPath.startsWith("/") || hasUnsafePathSegments(relPath)) {
    return null;
  }
  // Require at least a path separator or a file extension so stray `[foo](bar)`
  // prose isn't turned into broken file links.
  if (!relPath.includes("/") && !relPath.includes(".")) {
    return null;
  }
  return line !== undefined
    ? { kind: "workspace_rel", relPath, line }
    : { kind: "workspace_rel", relPath };
}

const LATEX_GLYPHS: Readonly<Record<string, string>> = {
  // Arrows
  rightarrow: "→", to: "→", longrightarrow: "→",
  leftarrow: "←", gets: "←", longleftarrow: "←",
  Rightarrow: "⇒", implies: "⇒", Longrightarrow: "⇒",
  Leftarrow: "⇐", Longleftarrow: "⇐",
  leftrightarrow: "↔",
  Leftrightarrow: "⇔", iff: "⇔",
  uparrow: "↑", downarrow: "↓",
  updownarrow: "↕",
  mapsto: "↦",
  hookrightarrow: "↪", hookleftarrow: "↩",

  // Arithmetic and comparison
  times: "×", cdot: "·", div: "÷",
  pm: "±", mp: "∓",
  leq: "≤", le: "≤",
  geq: "≥", ge: "≥",
  neq: "≠", ne: "≠",
  approx: "≈", equiv: "≡",
  sim: "~", simeq: "≃", cong: "≅",
  ll: "≪", gg: "≫",
  propto: "∝",

  // Sets, logic, calculus
  in: "∈", notin: "∉",
  subset: "⊂", subseteq: "⊆",
  supset: "⊃", supseteq: "⊇",
  cap: "∩", cup: "∪",
  forall: "∀", exists: "∃",
  neg: "¬", land: "∧", lor: "∨",
  infty: "∞", sqrt: "√",
  partial: "∂", nabla: "∇",
  emptyset: "∅",
  degree: "°", circ: "°",
  dots: "…", ldots: "…", cdots: "⋯",
  mid: "|",

  // Greek lowercase
  alpha: "α", beta: "β", gamma: "γ", delta: "δ",
  epsilon: "ε", varepsilon: "ε", zeta: "ζ", eta: "η",
  theta: "θ", vartheta: "ϑ", iota: "ι", kappa: "κ",
  lambda: "λ", mu: "μ", nu: "ν", xi: "ξ",
  omicron: "ο", pi: "π", rho: "ρ", varrho: "ϱ",
  sigma: "σ", varsigma: "ς", tau: "τ", upsilon: "υ",
  phi: "φ", varphi: "φ", chi: "χ", psi: "ψ", omega: "ω",

  // Greek capitals
  Gamma: "Γ", Delta: "Δ", Theta: "Θ", Lambda: "Λ",
  Xi: "Ξ", Pi: "Π", Sigma: "Σ", Upsilon: "Υ",
  Phi: "Φ", Psi: "Ψ", Omega: "Ω",

  // Big operators / Calculus
  sum: "∑", prod: "∏", coprod: "∐",
  int: "∫", iint: "∬", iiint: "∭", oint: "∮",

  // Logic, relations, sets
  wedge: "∧", vee: "∨",
  ni: "∋", owns: "∋",
  nexists: "∄",
  setminus: "∖", backslash: "∖",
  therefore: "∴", because: "∵",
  sqsubset: "⊏", sqsubseteq: "⊑",
  sqsupset: "⊐", sqsupseteq: "⊒",

  // Arithmetic, operators, geometry
  ast: "∗", star: "⋆", bullet: "•",
  oplus: "⊕", ominus: "⊖", otimes: "⊗", oslash: "⊘", odot: "⊙",
  perp: "⊥", parallel: "∥", angle: "∠",
  top: "⊤", bot: "⊥",
  vdash: "⊢", dashv: "⊣", models: "⊨",
  prec: "≺", succ: "≻", preceq: "⪯", succeq: "⪰",
  asymp: "≍",

  // Delimiters
  langle: "⟨", rangle: "⟩",
  lceil: "⌈", rceil: "⌉",
  lfloor: "⌊", rfloor: "⌋",
  Vert: "‖", vert: "|",

  // Misc symbols
  hbar: "ℏ", ell: "ℓ", aleph: "ℵ",
  Re: "ℜ", Im: "ℑ",
  prime: "′",
  dag: "†", ddag: "‡",

  // Directional arrows
  nearrow: "↗", searrow: "↘", swarrow: "↙", nwarrow: "↖",
};

const LATEX_TEXT_CMDS = new Set([
  "text", "mathrm", "mathbf", "mathit",
  "textrm", "textbf", "textit", "textnormal",
  "mathsf", "mathtt", "boldsymbol", "bm",
  "mathcal", "mathscr", "mathfrak",
  "overline", "underline", "widehat", "widetilde",
]);

const LATEX_SPACE_CMDS: Readonly<Record<string, string>> = {
  quad: "  ", qquad: "    ",
  " ": " ", ",": " ", ";": " ", ":": " ", "!": "",
};

const SUPERSCRIPT_MAP: Readonly<Record<string, string>> = {
  "0": "⁰", "1": "¹", "2": "²", "3": "³", "4": "⁴",
  "5": "⁵", "6": "⁶", "7": "⁷", "8": "⁸", "9": "⁹",
  "+": "⁺", "-": "⁻", "=": "⁼", "(": "⁽", ")": "⁾",
  n: "ⁿ", i: "ⁱ",
};

const SUBSCRIPT_MAP: Readonly<Record<string, string>> = {
  "0": "₀", "1": "₁", "2": "₂", "3": "₃", "4": "₄",
  "5": "₅", "6": "₆", "7": "₇", "8": "₈", "9": "₉",
  "+": "₊", "-": "₋", "=": "₌", "(": "₍", ")": "₎",
  a: "ₐ", e: "ₑ", h: "ₕ", i: "ᵢ", j: "ⱼ",
  k: "ₖ", l: "ₗ", m: "ₘ", n: "ₙ", o: "ₒ",
  p: "ₚ", r: "ᵣ", s: "ₛ", t: "ₜ", u: "ᵤ",
  v: "ᵥ", x: "ₓ",
};

const VULGAR_FRACTIONS: Readonly<Record<string, string>> = {
  "1/2": "½", "1/3": "⅓", "2/3": "⅔",
  "1/4": "¼", "3/4": "¾",
  "1/5": "⅕", "2/5": "⅖", "3/5": "⅗", "4/5": "⅘",
  "1/6": "⅙", "5/6": "⅚",
  "1/7": "⅐",
  "1/8": "⅛", "3/8": "⅜", "5/8": "⅝", "7/8": "⅞",
  "1/9": "⅑", "1/10": "⅒",
};

const BLACKBOARD_BOLD: Readonly<Record<string, string>> = {
  C: "ℂ", H: "ℍ", N: "ℕ", P: "ℙ",
  Q: "ℚ", R: "ℝ", Z: "ℤ",
};

function isSpaceChar(ch: string): boolean {
  return ch === " " || ch === "\t" || ch === "\n" || ch === "\r";
}

function isLetterChar(ch: string): boolean {
  return /^\p{L}$/u.test(ch);
}

function isDigitChar(ch: string): boolean {
  return ch >= "0" && ch <= "9";
}

function scanBacktickCodeSpan(
  chars: readonly string[],
  i: number,
): { end: number; ok: boolean } {
  if (chars[i] !== "`") return { end: i, ok: false };
  let open = 0;
  while (i + open < chars.length && chars[i + open] === "`") open++;
  let j = i + open;
  while (j < chars.length) {
    if (chars[j] !== "`") {
      j++;
      continue;
    }
    let closing = 0;
    while (j + closing < chars.length && chars[j + closing] === "`") closing++;
    if (closing === open) {
      return { end: j + open, ok: true };
    }
    j += closing;
  }
  return { end: i, ok: false };
}

function matchCharsAt(chars: readonly string[], idx: number, needle: readonly string[]): boolean {
  if (idx + needle.length > chars.length) return false;
  for (let k = 0; k < needle.length; k++) {
    if (chars[idx + k] !== needle[k]) return false;
  }
  return true;
}

function scanDelimitedMath(
  chars: readonly string[],
  start: number,
  close: readonly string[],
): { inner: string; end: number; ok: boolean } {
  for (let j = start; j + close.length <= chars.length; j++) {
    if (chars[j] === "\\" && chars[j + 1] === "$" && close[0] === "$") {
      j++;
      continue;
    }
    if (matchCharsAt(chars, j, close)) {
      return { inner: chars.slice(start, j).join(""), end: j + close.length, ok: true };
    }
  }
  return { inner: "", end: start, ok: false };
}

function looksLikeMathInner(s: string): boolean {
  // Reject currency spans like "$98,100 in revenue" where leading digits/commas
  // are followed by whitespace and a multi-letter prose word rather than math.
  if (/^\d[\d,.]*\s+[A-Za-z]{2,}/.test(s)) {
    return false;
  }
  if (s.includes("\\")) return true;
  for (const ch of s) {
    if (isLetterChar(ch)) return true;
  }
  return false;
}

const NON_MATH_DOLLAR_NEXT = new Set([")", "]", "}", ",", ";", ":", "/", "%"]);

function canOpenDollarAt(chars: readonly string[], i: number): boolean {
  const nextCh = chars[i + 1] ?? "";
  if (!nextCh || isSpaceChar(nextCh)) return false;
  if (NON_MATH_DOLLAR_NEXT.has(nextCh)) return false;
  return true;
}

function scanDollarMath(
  chars: readonly string[],
  i: number,
): { inner: string; end: number; ok: boolean } {
  for (let j = i + 1; j < chars.length; j++) {
    if (chars[j] === "\\" && chars[j + 1] === "$") {
      j++;
      continue;
    }
    if (chars[j] === "`") {
      const sp = scanBacktickCodeSpan(chars, j);
      if (sp.ok) {
        j = sp.end - 1;
        continue;
      }
    }
    if (chars[j] !== "$") {
      continue;
    }
    if (j === i + 1) return { inner: "", end: i, ok: false };
    const prev = chars[j - 1] ?? "";
    const after = chars[j + 1] ?? "";
    // An unescaped $ inside single-dollar math either closes this span or
    // starts a separate currency/variable/math token (which proves chars[i]
    // was an unclosed prose $ such as "$98,100 ... ($8\text{h}$)").
    if (
      isSpaceChar(prev) ||
      (j > i + 2 && (prev === "(" || prev === "[")) ||
      (after !== "" && (isLetterChar(after) || isDigitChar(after) || after === "_"))
    ) {
      return { inner: "", end: i, ok: false };
    }
    const inner = chars.slice(i + 1, j).join("");
    const first = chars[i + 1] ?? "";
    if (isDigitChar(first) && !looksLikeMathInner(inner)) {
      return { inner: "", end: i, ok: false };
    }
    return { inner, end: j + 1, ok: true };
  }
  return { inner: "", end: i, ok: false };
}

function scanInlineMath(
  chars: readonly string[],
  i: number,
): { inner: string; end: number; ok: boolean } {
  const ch = chars[i] ?? "";
  if (ch === "\\" && i + 1 < chars.length) {
    const nxt = chars[i + 1];
    if (nxt === "(") return scanDelimitedMath(chars, i + 2, ["\\", ")"]);
    if (nxt === "[") return scanDelimitedMath(chars, i + 2, ["\\", "]"]);
  }
  if (ch !== "$") return { inner: "", end: i, ok: false };
  if (chars[i + 1] === "$") return scanDelimitedMath(chars, i + 2, ["$", "$"]);
  if (!canOpenDollarAt(chars, i)) return { inner: "", end: i, ok: false };
  return scanDollarMath(chars, i);
}

function consumeBraceGroup(
  chars: readonly string[],
  i: number,
): { inner: string; end: number; ok: boolean } {
  if (chars[i] !== "{") return { inner: "", end: i, ok: false };
  let depth = 1;
  for (let j = i + 1; j < chars.length; j++) {
    if (chars[j] === "{") depth++;
    else if (chars[j] === "}") {
      depth--;
      if (depth === 0) {
        return { inner: chars.slice(i + 1, j).join(""), end: j + 1, ok: true };
      }
    }
  }
  return { inner: "", end: i, ok: false };
}

function isEnclosedInParens(s: string): boolean {
  const t = s.trim();
  if (t.length < 2) return false;
  const open = t[0] ?? "";
  const closeChar = open === "(" ? ")" : open === "[" ? "]" : "";
  if (!closeChar || t[t.length - 1] !== closeChar) return false;
  let depth = 0;
  for (let i = 0; i < t.length; i++) {
    if (t[i] === open) depth++;
    else if (t[i] === closeChar) {
      depth--;
      if (depth === 0 && i < t.length - 1) return false;
    }
  }
  return depth === 0;
}

function hasBinaryOp(s: string): boolean {
  let trimmed = s.trim();
  if (trimmed.startsWith("-") || trimmed.startsWith("+") || trimmed.startsWith("−")) {
    trimmed = trimmed.slice(1).trim();
  }
  const ops = new Set([
    "+", "-", "−", "±", "∓", "*", "/", "÷", "×", "·",
    "=", "≠", "≈", "≡", "≤", "≥", "<", ">",
  ]);
  for (const ch of trimmed) {
    if (ops.has(ch)) return true;
  }
  return false;
}

function formatFraction(num: string, den: string): string {
  const cleanNum = num.trim();
  const cleanDen = den.trim();
  const direct = VULGAR_FRACTIONS[`${cleanNum}/${cleanDen}`];
  if (direct) return direct;
  if (cleanNum.startsWith("-")) {
    const neg = VULGAR_FRACTIONS[`${cleanNum.slice(1).trim()}/${cleanDen}`];
    if (neg) return `-${neg}`;
  }
  if (cleanDen.startsWith("-")) {
    const neg = VULGAR_FRACTIONS[`${cleanNum}/${cleanDen.slice(1).trim()}`];
    if (neg) return `-${neg}`;
  }
  const wrapNum =
    cleanNum !== "" && !isEnclosedInParens(cleanNum) && (hasBinaryOp(cleanNum) || cleanNum.includes(" "))
      ? `(${cleanNum})`
      : cleanNum;
  const wrapDen =
    cleanDen !== "" &&
    !isEnclosedInParens(cleanDen) &&
    (cleanDen.startsWith("-") || cleanDen.startsWith("−") || hasBinaryOp(cleanDen) || cleanDen.includes(" "))
      ? `(${cleanDen})`
      : cleanDen;
  return `${wrapNum}/${wrapDen}`;
}

function consumeMathArg(
  chars: readonly string[],
  start: number,
): { arg: string; end: number; ok: boolean } {
  let i = start;
  while (i < chars.length && isSpaceChar(chars[i] ?? "")) i++;
  if (i >= chars.length) return { arg: "", end: i, ok: false };
  const ch = chars[i] ?? "";
  if (ch === "{") {
    const g = consumeBraceGroup(chars, i);
    return { arg: g.inner, end: g.end, ok: g.ok };
  }
  if (ch === "\\") {
    const cmd = consumeLatexCommand(chars, i);
    if (cmd.ok) return { arg: cmd.glyph, end: cmd.end, ok: true };
  }
  return { arg: ch, end: i + 1, ok: true };
}

function consumeScript(
  chars: readonly string[],
  i: number,
): { glyph: string; end: number; ok: boolean } {
  const op = chars[i] ?? "";
  if (op !== "^" && op !== "_") return { glyph: "", end: i, ok: false };
  if (op === "^") {
    if (chars[i + 1] === "{") {
      const g = consumeBraceGroup(chars, i + 1);
      if (g.ok && expandLatexCommands(g.inner) === "°") {
        return { glyph: "°", end: g.end, ok: true };
      }
    }
    if (chars[i + 1] === "\\") {
      let end = i + 2;
      while (end < chars.length && isLetterChar(chars[end] ?? "")) end++;
      const cmd = chars.slice(i + 2, end).join("");
      if (cmd === "circ" || cmd === "degree") {
        return { glyph: "°", end, ok: true };
      }
    }
  }
  const charMap = op === "^" ? SUPERSCRIPT_MAP : SUBSCRIPT_MAP;
  const argRes = consumeMathArg(chars, i + 1);
  if (!argRes.ok || argRes.arg === "") return { glyph: "", end: i, ok: false };
  const expanded = expandLatexCommands(argRes.arg);
  const expChars = Array.from(expanded);
  let mappedOut = "";
  let allMapped = expChars.length > 0;
  for (const r of expChars) {
    const m = charMap[r];
    if (m) mappedOut += m;
    else {
      allMapped = false;
      break;
    }
  }
  if (allMapped) return { glyph: mappedOut, end: argRes.end, ok: true };
  if (expChars.length === 1) return { glyph: op + expanded, end: argRes.end, ok: true };
  return { glyph: `${op}(${expanded})`, end: argRes.end, ok: true };
}

function tokenLooksLikePathBefore(chars: readonly string[], slashIdx: number): boolean {
  let start = slashIdx;
  while (start > 0 && !isSpaceChar(chars[start - 1] ?? "")) {
    start--;
  }
  const prefix = chars.slice(start, slashIdx).join("");
  return prefix.includes("\\") || prefix.includes("/") || prefix.includes(":");
}

function consumeLatexCommand(
  chars: readonly string[],
  i: number,
  inMath = true,
): { glyph: string; end: number; ok: boolean } {
  if (chars[i] !== "\\" || i + 1 >= chars.length) {
    return { glyph: "", end: i, ok: false };
  }
  const c1 = chars[i + 1] ?? "";
  if (inMath) {
    if (c1 === "\\") return { glyph: " ", end: i + 2, ok: true };
    if (c1 === "{" || c1 === "}" || c1 === "$" || c1 === "%" || c1 === "&" || c1 === "#" || c1 === "_") {
      return { glyph: c1, end: i + 2, ok: true };
    }
    if (c1 === "|") return { glyph: "‖", end: i + 2, ok: true };
    const sp = LATEX_SPACE_CMDS[c1];
    if (sp !== undefined && !isLetterChar(c1)) {
      return { glyph: sp, end: i + 2, ok: true };
    }
  } else {
    if (c1 === "{" || c1 === "}") return { glyph: c1, end: i + 2, ok: true };
    if (i > 0) {
      // Outside math delimiters, preserve Windows/UNC path segments like
      // C:\Users\in\top or \\server\share\in, while allowing digit-prefixed
      // units/expressions like 8\text{h} or 2\pi when not inside a path token.
      const prev = chars[i - 1] ?? "";
      if (prev === "\\" || prev === ":" || prev === "/" || isLetterChar(prev)) {
        return { glyph: "", end: i, ok: false };
      }
      if (isDigitChar(prev) && tokenLooksLikePathBefore(chars, i)) {
        return { glyph: "", end: i, ok: false };
      }
    }
  }
  let end = i + 1;
  while (end < chars.length && isLetterChar(chars[end] ?? "")) end++;
  if (end === i + 1) return { glyph: "", end: i, ok: false };

  const name = chars.slice(i + 1, end).join("");
  const wordSpace = LATEX_SPACE_CMDS[name];
  if (wordSpace !== undefined) return { glyph: wordSpace, end, ok: true };

  if (
    name === "frac" ||
    name === "dfrac" ||
    name === "tfrac" ||
    name === "cfrac" ||
    name === "nicefrac" ||
    name === "sfrac"
  ) {
    const num = consumeMathArg(chars, end);
    if (!num.ok) return { glyph: "", end: i, ok: false };
    const den = consumeMathArg(chars, num.end);
    if (!den.ok) return { glyph: "", end: i, ok: false };
    return {
      glyph: formatFraction(expandLatexCommands(num.arg), expandLatexCommands(den.arg)),
      end: den.end,
      ok: true,
    };
  }
  if (name === "binom" || name === "dbinom" || name === "tbinom") {
    const n = consumeMathArg(chars, end);
    if (!n.ok) return { glyph: "", end: i, ok: false };
    const k = consumeMathArg(chars, n.end);
    if (!k.ok) return { glyph: "", end: i, ok: false };
    return {
      glyph: `C(${expandLatexCommands(n.arg).trim()}, ${expandLatexCommands(k.arg).trim()})`,
      end: k.end,
      ok: true,
    };
  }
  if (name === "sqrt") {
    let cur = end;
    while (cur < chars.length && isSpaceChar(chars[cur] ?? "")) cur++;
    let rootIndex = "";
    if (chars[cur] === "[") {
      let closeIdx = -1;
      for (let j = cur + 1; j < chars.length; j++) {
        if (chars[j] === "]") {
          closeIdx = j;
          break;
        }
      }
      if (closeIdx > cur) {
        rootIndex = chars.slice(cur + 1, closeIdx).join("");
        cur = closeIdx + 1;
        while (cur < chars.length && isSpaceChar(chars[cur] ?? "")) cur++;
      }
    }
    const inner = consumeMathArg(chars, cur);
    if (!inner.ok) return { glyph: "√", end, ok: true };
    let exp = expandLatexCommands(inner.arg).trim();
    if (hasBinaryOp(exp) && !isEnclosedInParens(exp)) exp = `(${exp})`;
    let prefix = "√";
    if (rootIndex === "3") prefix = "∛";
    else if (rootIndex === "4") prefix = "∜";
    else if (rootIndex !== "") prefix = `${expandLatexCommands(rootIndex).trim()}√`;
    return { glyph: `${prefix}${exp}`, end: inner.end, ok: true };
  }
  if (name === "mathbb") {
    let cur = end;
    while (cur < chars.length && isSpaceChar(chars[cur] ?? "")) cur++;
    const g = consumeBraceGroup(chars, cur);
    if (!g.ok) return { glyph: "", end: cur, ok: true };
    const t = g.inner.trim();
    const bb = BLACKBOARD_BOLD[t];
    return { glyph: bb ?? expandLatexCommands(g.inner), end: g.end, ok: true };
  }
  if (LATEX_TEXT_CMDS.has(name)) {
    let cur = end;
    while (cur < chars.length && isSpaceChar(chars[cur] ?? "")) cur++;
    const g = consumeBraceGroup(chars, cur);
    if (g.ok) return { glyph: expandLatexCommands(g.inner), end: g.end, ok: true };
    return { glyph: "", end: cur, ok: true };
  }
  if (name === "left" || name === "right") {
    let cur = end;
    while (cur < chars.length && isSpaceChar(chars[cur] ?? "")) cur++;
    if (cur >= chars.length) return { glyph: "", end: cur, ok: true };
    const delim = chars[cur] ?? "";
    if (delim === ".") return { glyph: "", end: cur + 1, ok: true };
    if ("()[]|".includes(delim)) return { glyph: delim, end: cur + 1, ok: true };
    if (delim === "\\" && cur + 1 < chars.length) {
      const nextD = chars[cur + 1] ?? "";
      if (nextD === "{" || nextD === "}") return { glyph: nextD, end: cur + 2, ok: true };
      if (nextD === "|") return { glyph: "‖", end: cur + 2, ok: true };
      let dEnd = cur + 1;
      while (dEnd < chars.length && isLetterChar(chars[dEnd] ?? "")) dEnd++;
      if (dEnd > cur + 1) {
        const g = LATEX_GLYPHS[chars.slice(cur + 1, dEnd).join("")];
        if (g) return { glyph: g, end: dEnd, ok: true };
      }
    }
    return { glyph: "", end: cur, ok: true };
  }
  const glyph = LATEX_GLYPHS[name];
  if (glyph !== undefined) return { glyph, end, ok: true };
  return { glyph: "", end, ok: false };
}

function expandLatexCommands(s: string): string {
  const chars = Array.from(s);
  let out = "";
  for (let i = 0; i < chars.length; ) {
    const sc = consumeScript(chars, i);
    if (sc.ok) {
      out += sc.glyph;
      i = sc.end;
      continue;
    }
    const cmd = consumeLatexCommand(chars, i);
    if (cmd.ok) {
      out += cmd.glyph;
      i = cmd.end;
      continue;
    }
    out += chars[i] ?? "";
    i++;
  }
  return out;
}

/**
 * Rewrites LaTeX inline math ($...$, $$...$$, \(...\), \[...\]) and known
 * glyph commands in Markdown prose to Unicode, leaving backtick code spans,
 * link URL destinations, currency ($100), and shell variables ($PATH) untouched.
 */
export function renderMathInProse(s: string): string {
  if (!s.includes("$") && !s.includes("\\")) {
    return s;
  }
  const chars = Array.from(s);
  let out = "";
  let expandedBareLatex = false;
  for (let i = 0; i < chars.length; ) {
    if (chars[i] === "`") {
      const sp = scanBacktickCodeSpan(chars, i);
      if (sp.ok) {
        out += chars.slice(i, sp.end).join("");
        i = sp.end;
        expandedBareLatex = false;
        continue;
      }
    }
    // Escaped literal dollar (\$100) renders as $ and never opens math mode.
    if (chars[i] === "\\" && chars[i + 1] === "$" && (i === 0 || chars[i - 1] !== "\\")) {
      out += "$";
      i += 2;
      expandedBareLatex = false;
      continue;
    }
    // Preserve markdown link destination URLs verbatim (including balanced parens
    // such as Wikipedia URLs) so query params like $a aren't rewritten.
    if (chars[i] === "]" && chars[i + 1] === "(") {
      let closeIdx = -1;
      let parenDepth = 0;
      for (let j = i + 2; j < chars.length; j++) {
        const ch = chars[j] ?? "";
        if (isSpaceChar(ch)) break;
        if (ch === "(") {
          parenDepth++;
        } else if (ch === ")") {
          if (parenDepth === 0) {
            closeIdx = j;
            break;
          }
          parenDepth--;
        }
      }
      if (closeIdx > i + 2) {
        out += chars.slice(i, closeIdx + 1).join("");
        i = closeIdx + 1;
        expandedBareLatex = false;
        continue;
      }
    }
    const math = scanInlineMath(chars, i);
    if (math.ok) {
      out += expandLatexCommands(math.inner);
      i = math.end;
      expandedBareLatex = false;
      continue;
    }
    // Strip an orphan closing $ immediately terminating a half-delimited bare
    // LaTeX expression (e.g. model typo "times 8\text{h}$."), without touching
    // currency ($50) or shell variables ($PATH).
    if (expandedBareLatex && chars[i] === "$" && i > 0 && !isSpaceChar(chars[i - 1] ?? "")) {
      const after = chars[i + 1] ?? "";
      if (after === "" || (!isLetterChar(after) && !isDigitChar(after) && after !== "_")) {
        i++;
        expandedBareLatex = false;
        continue;
      }
    }
    const cmd = consumeLatexCommand(chars, i, false);
    if (cmd.ok) {
      out += cmd.glyph;
      i = cmd.end;
      expandedBareLatex = true;
      continue;
    }
    const cur = chars[i] ?? "";
    if (cur === "." || cur === "," || cur === ";" || cur === ":" || cur === "!" || cur === "?" || cur === "\n") {
      expandedBareLatex = false;
    }
    out += cur;
    i++;
  }
  return out;
}

const ESCAPABLE_INLINE_PUNCT = new Set(["*", "_", "`", "[", "]", "(", ")", "~", "|"]);

function pushTextToken(tokens: InlineToken[], text: string): void {
  if (!text) return;
  const last = tokens[tokens.length - 1];
  if (last && last.kind === "text") {
    last.text += text;
    return;
  }
  tokens.push({ kind: "text", text });
}

function hasNestedInlineFormatting(children: readonly InlineToken[]): boolean {
  return children.length > 1 || (children.length === 1 && children[0]?.kind !== "text");
}

function scanBalancedLink(
  chars: readonly string[],
  start: number,
): { label: string; href: string; end: number } | null {
  if (chars[start] !== "[") return null;
  let bracketDepth = 1;
  let labelEnd = -1;
  for (let j = start + 1; j < chars.length; j++) {
    const ch = chars[j] ?? "";
    if (ch === "\n") return null;
    if (ch === "\\" && j + 1 < chars.length) {
      j++;
      continue;
    }
    if (ch === "`") {
      const sp = scanBacktickCodeSpan(chars, j);
      if (sp.ok) {
        j = sp.end - 1;
        continue;
      }
    }
    if (ch === "[") {
      bracketDepth++;
    } else if (ch === "]") {
      bracketDepth--;
      if (bracketDepth === 0) {
        labelEnd = j;
        break;
      }
    }
  }
  if (labelEnd <= start + 1 || chars[labelEnd + 1] !== "(") return null;

  let parenDepth = 0;
  let hrefEnd = -1;
  for (let j = labelEnd + 2; j < chars.length; j++) {
    const ch = chars[j] ?? "";
    if (isSpaceChar(ch)) return null;
    if (ch === "(") {
      parenDepth++;
    } else if (ch === ")") {
      if (parenDepth === 0) {
        hrefEnd = j;
        break;
      }
      parenDepth--;
    }
  }
  if (hrefEnd <= labelEnd + 2) return null;
  return {
    label: chars.slice(start + 1, labelEnd).join(""),
    href: chars.slice(labelEnd + 2, hrefEnd).join(""),
    end: hrefEnd + 1,
  };
}

function findClosingDoubleAsterisk(chars: readonly string[], start: number): number {
  for (let j = start; j + 1 < chars.length; j++) {
    const ch = chars[j] ?? "";
    if (ch === "\n") return -1;
    if (ch === "\\" && j + 1 < chars.length) {
      j++;
      continue;
    }
    if (ch === "`") {
      const sp = scanBacktickCodeSpan(chars, j);
      if (sp.ok) {
        j = sp.end - 1;
        continue;
      }
    }
    if (ch === "*" && chars[j + 1] === "*") {
      // For runs like ***bold italic***, prefer the trailing two asterisks so
      // the inner *...* can still close its emphasis span.
      while (j + 2 < chars.length && chars[j + 2] === "*") {
        j++;
      }
      const prev = chars[j - 1] ?? "";
      if (j > start && !isSpaceChar(prev)) {
        return j;
      }
    }
  }
  return -1;
}

function findClosingSingleAsterisk(chars: readonly string[], start: number): number {
  for (let j = start; j < chars.length; j++) {
    const ch = chars[j] ?? "";
    if (ch === "\n") return -1;
    if (ch === "\\" && j + 1 < chars.length) {
      j++;
      continue;
    }
    if (ch === "`") {
      const sp = scanBacktickCodeSpan(chars, j);
      if (sp.ok) {
        j = sp.end - 1;
        continue;
      }
    }
    if (ch === "*" && chars[j + 1] === "*") {
      const closeStrong = findClosingDoubleAsterisk(chars, j + 2);
      if (closeStrong >= 0) {
        j = closeStrong + 1;
        continue;
      }
    }
    if (ch === "*" && chars[j + 1] !== "*") {
      const prev = chars[j - 1] ?? "";
      if (j > start && !isSpaceChar(prev)) {
        return j;
      }
    }
  }
  return -1;
}

function tokenizeInline(input: string, allowLinks: boolean): InlineToken[] {
  const chars = Array.from(input);
  const tokens: InlineToken[] = [];
  let i = 0;

  while (i < chars.length) {
    const ch = chars[i] ?? "";

    // Backslash escape for inline markdown punctuation (\*, \`, \[, etc.).
    if (ch === "\\" && i + 1 < chars.length) {
      const next = chars[i + 1] ?? "";
      if (ESCAPABLE_INLINE_PUNCT.has(next)) {
        pushTextToken(tokens, next);
        i += 2;
        continue;
      }
    }

    // Inline code span supporting single and multi-backtick fences (`` `foo` ``).
    if (ch === "`") {
      const sp = scanBacktickCodeSpan(chars, i);
      if (sp.ok) {
        let tickLen = 0;
        while (i + tickLen < chars.length && chars[i + tickLen] === "`") tickLen++;
        let code = chars.slice(i + tickLen, sp.end - tickLen).join("");
        if (!code.includes("\n")) {
          // CommonMark §6.1: strip one balanced leading & trailing space when not all spaces.
          if (
            code.length >= 2 &&
            code.startsWith(" ") &&
            code.endsWith(" ") &&
            code.trim() !== ""
          ) {
            code = code.slice(1, -1);
          }
          tokens.push({ kind: "code", text: code });
          i = sp.end;
          continue;
        }
      }
    }

    // Markdown link [label](url) with balanced parentheses in URLs and nested label formatting.
    if (allowLinks && ch === "[") {
      const link = scanBalancedLink(chars, i);
      if (link) {
        const classified = classifyMarkdownHref(link.href);
        if (classified !== null) {
          const children = tokenizeInline(link.label, false);
          let tok: InlineToken;
          if (classified.kind === "external") {
            tok = { kind: "link", label: link.label, href: classified.href };
          } else if (classified.kind === "workspace_rel") {
            tok = {
              kind: "link",
              label: link.label,
              href: "#",
              fileLink: {
                kind: "rel",
                path: classified.relPath,
                ...(classified.line !== undefined ? { line: classified.line } : {}),
              },
            };
          } else {
            tok = {
              kind: "link",
              label: link.label,
              href: "#",
              fileLink: {
                kind: "abs",
                path: classified.absPath,
                ...(classified.line !== undefined ? { line: classified.line } : {}),
              },
            };
          }
          if (hasNestedInlineFormatting(children)) {
            tok.children = children;
          }
          tokens.push(tok);
        } else {
          pushTextToken(tokens, chars.slice(i, link.end).join(""));
        }
        i = link.end;
        continue;
      }
    }

    // Strong emphasis (**...**) with CommonMark flanking rules and recursive inner tokens.
    if (ch === "*" && chars[i + 1] === "*") {
      const nextAfterOpen = chars[i + 2] ?? "";
      if (nextAfterOpen && !isSpaceChar(nextAfterOpen)) {
        const closeIdx = findClosingDoubleAsterisk(chars, i + 2);
        if (closeIdx > i + 2) {
          const inner = chars.slice(i + 2, closeIdx).join("");
          const children = tokenizeInline(inner, allowLinks);
          const tok: InlineToken = { kind: "strong", text: inner };
          if (hasNestedInlineFormatting(children)) {
            tok.children = children;
          }
          tokens.push(tok);
          i = closeIdx + 2;
          continue;
        }
      }
    }

    // Emphasis (*...*) with CommonMark flanking rules (prevents 2 * 3 * 4 false positives).
    if (ch === "*" && chars[i + 1] !== "*") {
      const nextAfterOpen = chars[i + 1] ?? "";
      if (nextAfterOpen && !isSpaceChar(nextAfterOpen)) {
        const closeIdx = findClosingSingleAsterisk(chars, i + 1);
        if (closeIdx > i + 1) {
          const inner = chars.slice(i + 1, closeIdx).join("");
          const children = tokenizeInline(inner, allowLinks);
          const tok: InlineToken = { kind: "em", text: inner };
          if (hasNestedInlineFormatting(children)) {
            tok.children = children;
          }
          tokens.push(tok);
          i = closeIdx + 1;
          continue;
        }
      }
    }

    pushTextToken(tokens, ch);
    i++;
  }

  return tokens;
}

export function parseInlineTokens(text: string): InlineToken[] {
  return tokenizeInline(renderMathInProse(text), true);
}

function leadingIndentWidth(line: string): number {
  let width = 0;
  for (let i = 0; i < line.length; i++) {
    const ch = line[i];
    if (ch === " ") width += 1;
    else if (ch === "\t") width += 2;
    else break;
  }
  return width;
}

function stripLeadingIndent(line: string, maxCols: number): string {
  if (maxCols <= 0) return line;
  let removed = 0;
  let idx = 0;
  while (idx < line.length && removed < maxCols) {
    const ch = line[idx];
    if (ch === " ") {
      removed += 1;
      idx += 1;
    } else if (ch === "\t") {
      removed += 2;
      idx += 1;
    } else {
      break;
    }
  }
  return line.slice(idx);
}

interface ParsedFenceOpen {
  indent: number;
  char: string;
  len: number;
  lang: string;
}

function matchCodeFenceOpen(line: string): ParsedFenceOpen | null {
  const m = /^([ \t]*)(`{3,}|~{3,})(.*)$/.exec(line);
  if (!m) return null;
  const fenceChars = m[2] ?? "```";
  const fenceChar = fenceChars[0] ?? "`";
  const info = m[3] ?? "";
  // CommonMark §4.5: backtick code fence info strings cannot contain backticks
  // (prevents inline ```foo``` spans at line start from opening an unclosed fence).
  if (fenceChar === "`" && info.includes("`")) {
    return null;
  }
  return {
    indent: leadingIndentWidth(m[1] ?? ""),
    char: fenceChar,
    len: fenceChars.length,
    lang: info.trim().split(/\s+/)[0] ?? "",
  };
}

function isCodeFenceClose(line: string, fenceChar: string, fenceLen: number): boolean {
  const trimmed = line.trim();
  if (trimmed.length < fenceLen) return false;
  for (let i = 0; i < trimmed.length; i++) {
    if (trimmed[i] !== fenceChar) return false;
  }
  return true;
}

function isHorizontalRule(line: string): boolean {
  return /^\s*(?:(?:-\s*){3,}|(?:\*\s*){3,}|(?:_\s*){3,})$/.test(line);
}

function isTableSeparatorLine(line: string): boolean {
  if (!line.includes("|") || !line.includes("-")) return false;
  return /^\s*\|?(?:\s*:?-+:?\s*\|)*\s*:?-+:?\s*\|?\s*$/.test(line);
}

function splitTableRow(raw: string): string[] {
  let trimmed = raw.trim();
  if (trimmed.startsWith("|")) {
    trimmed = trimmed.slice(1);
  }
  // Strip trailing unescaped pipe.
  if (trimmed.endsWith("|")) {
    let backslashes = 0;
    for (let j = trimmed.length - 2; j >= 0 && trimmed[j] === "\\"; j--) backslashes++;
    if (backslashes % 2 === 0) {
      trimmed = trimmed.slice(0, -1);
    }
  }
  const chars = Array.from(trimmed);
  const cells: string[] = [];
  let cur = "";
  for (let i = 0; i < chars.length; ) {
    const ch = chars[i] ?? "";
    if (ch === "`") {
      const sp = scanBacktickCodeSpan(chars, i);
      if (sp.ok) {
        cur += chars.slice(i, sp.end).join("");
        i = sp.end;
        continue;
      }
    }
    if (ch === "\\" && chars[i + 1] === "|") {
      cur += "|";
      i += 2;
      continue;
    }
    if (ch === "|") {
      cells.push(cur.trim());
      cur = "";
      i++;
      continue;
    }
    cur += ch;
    i++;
  }
  cells.push(cur.trim());
  return cells;
}

interface ParsedListItemStart {
  ordered: boolean;
  number: number;
  indent: number;
  contentIndent: number;
  text: string;
}

function matchListItemStart(line: string): ParsedListItemStart | null {
  const ul = /^([ \t]*)([-*+])([ \t]+)(.+)$/.exec(line);
  if (ul) {
    const indent = leadingIndentWidth(ul[1] ?? "");
    const gap = leadingIndentWidth(ul[3] ?? " ");
    return {
      ordered: false,
      number: 1,
      indent,
      contentIndent: indent + 1 + gap,
      text: ul[4] ?? "",
    };
  }
  const ol = /^([ \t]*)(\d+)\.([ \t]+)(.+)$/.exec(line);
  if (ol) {
    const indent = leadingIndentWidth(ol[1] ?? "");
    const digits = ol[2] ?? "1";
    const gap = leadingIndentWidth(ol[3] ?? " ");
    return {
      ordered: true,
      number: Number.parseInt(digits, 10),
      indent,
      contentIndent: indent + digits.length + 1 + gap,
      text: ol[4] ?? "",
    };
  }
  return null;
}

function startsBlockInterruptingList(line: string): boolean {
  return (
    matchCodeFenceOpen(line) !== null ||
    isHorizontalRule(line) ||
    /^(#{1,6})\s+/.test(line) ||
    /^\s*>\s?/.test(line)
  );
}

export function parseMarkdownBlocks(markdown: string): MarkdownBlock[] {
  const lines = markdown.replace(/\r\n/g, "\n").split("\n");
  const blocks: MarkdownBlock[] = [];
  let i = 0;

  while (i < lines.length) {
    const line = lines[i] ?? "";

    // CommonMark fenced code block (``` or ~~~, 3+ fence chars).
    const fence = matchCodeFenceOpen(line);
    if (fence) {
      const codeLines: string[] = [];
      i++;
      while (i < lines.length) {
        const cur = lines[i] ?? "";
        if (isCodeFenceClose(cur, fence.char, fence.len)) {
          i++;
          break;
        }
        codeLines.push(stripLeadingIndent(cur, fence.indent));
        i++;
      }
      blocks.push({ kind: "code", lang: fence.lang, code: codeLines.join("\n") });
      continue;
    }

    if (line.trim() === "") {
      i++;
      continue;
    }

    if (isHorizontalRule(line)) {
      blocks.push({ kind: "hr" });
      i++;
      continue;
    }

    const headingMatch = /^(#{1,6})\s+(.+?)\s*$/.exec(line);
    if (headingMatch) {
      const hashes = headingMatch[1] ?? "#";
      const headingText = headingMatch[2] ?? "";
      const level = Math.min(6, Math.max(1, hashes.length)) as 1 | 2 | 3 | 4 | 5 | 6;
      blocks.push({ kind: "heading", level, text: headingText });
      i++;
      continue;
    }

    if (/^\s*>\s?/.test(line)) {
      const quoteLines: string[] = [];
      while (i < lines.length && /^\s*>\s?/.test(lines[i] ?? "")) {
        quoteLines.push((lines[i] ?? "").replace(/^\s*>\s?/, ""));
        i++;
      }
      blocks.push({ kind: "blockquote", lines: quoteLines });
      continue;
    }

    // Pipe table: header row + separator row.
    const nextLine = lines[i + 1] ?? "";
    if (line.includes("|") && isTableSeparatorLine(nextLine)) {
      const headers = splitTableRow(line);
      const rows: string[][] = [];
      i += 2;
      while (i < lines.length) {
        const rowLine = lines[i] ?? "";
        if (!rowLine.trim() || !rowLine.includes("|")) break;
        const cells = splitTableRow(rowLine);
        while (cells.length < headers.length) cells.push("");
        rows.push(cells.slice(0, headers.length));
        i++;
      }
      blocks.push({ kind: "table", headers, rows });
      continue;
    }

    // Ordered or unordered list with loose-list support and nested child blocks.
    const firstItem = matchListItemStart(line);
    if (firstItem) {
      const ordered = firstItem.ordered;
      const startNum = firstItem.number;
      const baseIndent = firstItem.indent;
      const items: string[] = [];
      const itemBlocks: MarkdownBlock[][] = [];
      let hasAnyChildBlocks = false;

      while (i < lines.length) {
        const curItem = matchListItemStart(lines[i] ?? "");
        if (!curItem || curItem.ordered !== ordered || curItem.indent > baseIndent + 1) {
          break;
        }
        let itemText = curItem.text;
        const contentIndent = curItem.contentIndent;
        const childLines: string[] = [];
        let childFence: ParsedFenceOpen | null = null;
        let endedList = false;
        i++;

        while (i < lines.length) {
          const cur = lines[i] ?? "";
          if (childFence) {
            const stripped = stripLeadingIndent(cur, Math.min(leadingIndentWidth(cur), contentIndent));
            childLines.push(stripped);
            if (isCodeFenceClose(stripped, childFence.char, childFence.len)) {
              childFence = null;
            }
            i++;
            continue;
          }

          if (cur.trim() === "") {
            let j = i + 1;
            while (j < lines.length && (lines[j] ?? "").trim() === "") j++;
            if (j >= lines.length) {
              i = j;
              endedList = true;
              break;
            }
            const peek = lines[j] ?? "";
            const peekIndent = leadingIndentWidth(peek);
            if (peekIndent >= baseIndent + 2) {
              childLines.push("");
              i++;
              continue;
            }
            const peekItem = matchListItemStart(peek);
            if (peekItem && peekItem.ordered === ordered && peekItem.indent <= baseIndent + 1) {
              i = j;
              break;
            }
            i = j;
            endedList = true;
            break;
          }

          const curIndent = leadingIndentWidth(cur);
          const maybeSibling = matchListItemStart(cur);
          if (maybeSibling && maybeSibling.indent <= baseIndent + 1) {
            if (maybeSibling.ordered !== ordered) {
              endedList = true;
            }
            break;
          }

          if (curIndent >= baseIndent + 2) {
            const stripped = stripLeadingIndent(cur, Math.min(curIndent, contentIndent));
            childFence = matchCodeFenceOpen(stripped);
            childLines.push(stripped);
            i++;
            continue;
          }

          if (
            startsBlockInterruptingList(cur) ||
            (cur.includes("|") && isTableSeparatorLine(lines[i + 1] ?? ""))
          ) {
            endedList = true;
            break;
          }

          // Lazy continuation line directly following item text.
          if (childLines.length === 0) {
            itemText += "\n" + cur.trim();
          } else {
            childLines.push(cur);
          }
          i++;
        }

        while (childLines.length > 0 && (childLines[childLines.length - 1] ?? "").trim() === "") {
          childLines.pop();
        }
        items.push(itemText);
        if (childLines.length > 0) {
          itemBlocks.push(parseMarkdownBlocks(childLines.join("\n")));
          hasAnyChildBlocks = true;
        } else {
          itemBlocks.push([]);
        }

        if (endedList) {
          break;
        }
      }

      const listBlock: Extract<MarkdownBlock, { kind: "list" }> = {
        kind: "list",
        ordered,
        items,
      };
      if (ordered && startNum !== 1) {
        listBlock.start = startNum;
      }
      if (hasAnyChildBlocks) {
        listBlock.itemBlocks = itemBlocks;
      }
      blocks.push(listBlock);
      continue;
    }

    const paraLines: string[] = [line];
    i++;
    while (i < lines.length) {
      const cur = lines[i] ?? "";
      if (
        cur.trim() === "" ||
        matchCodeFenceOpen(cur) !== null ||
        isHorizontalRule(cur) ||
        /^(#{1,6})\s+/.test(cur) ||
        /^\s*>\s?/.test(cur) ||
        matchListItemStart(cur) !== null ||
        (cur.includes("|") && isTableSeparatorLine(lines[i + 1] ?? ""))
      ) {
        break;
      }
      paraLines.push(cur);
      i++;
    }
    blocks.push({ kind: "paragraph", text: paraLines.join("\n") });
  }

  return blocks;
}

function renderTokensInto(parent: HTMLElement, tokens: readonly InlineToken[]): void {
  for (const tok of tokens) {
    switch (tok.kind) {
      case "text":
        parent.appendChild(document.createTextNode(tok.text));
        break;
      case "code":
        parent.appendChild(el("code", { className: "sag-inline-code", text: tok.text }));
        break;
      case "strong": {
        const strong = el("strong");
        if (tok.children) {
          renderTokensInto(strong, tok.children);
        } else {
          strong.textContent = tok.text;
        }
        parent.appendChild(strong);
        break;
      }
      case "em": {
        const em = el("em");
        if (tok.children) {
          renderTokensInto(em, tok.children);
        } else {
          em.textContent = tok.text;
        }
        parent.appendChild(em);
        break;
      }
      case "link": {
        let a: HTMLAnchorElement;
        if (tok.fileLink) {
          const attrs: Record<string, string> = {
            href: "#",
            "data-sag-link-kind": tok.fileLink.kind,
            "data-sag-file-path": tok.fileLink.path,
            title:
              tok.fileLink.line !== undefined
                ? `Open ${tok.fileLink.path} at line ${tok.fileLink.line} in editor`
                : `Open ${tok.fileLink.path} in editor`,
          };
          if (tok.fileLink.line !== undefined) {
            attrs["data-sag-file-line"] = String(tok.fileLink.line);
          }
          a = el("a", {
            className: "link-info sag-workspace-file-link",
            attrs,
          });
          a.addEventListener("click", (ev) => {
            ev.preventDefault();
          });
        } else {
          a = el("a", {
            className: "link-info",
            attrs: {
              href: tok.href,
              target: "_blank",
              rel: "noopener noreferrer",
            },
          });
        }
        if (tok.children) {
          renderTokensInto(a, tok.children);
        } else {
          a.textContent = tok.label;
        }
        parent.appendChild(a);
        break;
      }
    }
  }
}

function renderInlineInto(parent: HTMLElement, text: string): void {
  const lines = renderMathInProse(text).split("\n");
  lines.forEach((line, idx) => {
    if (idx > 0) {
      parent.appendChild(document.createElement("br"));
    }
    renderTokensInto(parent, tokenizeInline(line, true));
  });
}

const SVG_NS = "http://www.w3.org/2000/svg";

function buildClipboardIcon(copied: boolean): Node | null {
  if (typeof document.createElementNS !== "function") {
    return null;
  }
  const svg = document.createElementNS(SVG_NS, "svg");
  svg.setAttribute("viewBox", "0 0 16 16");
  svg.setAttribute("width", "14");
  svg.setAttribute("height", "14");
  svg.setAttribute("fill", "none");
  svg.setAttribute("stroke", "currentColor");
  svg.setAttribute("stroke-width", "1.5");
  svg.setAttribute("stroke-linecap", "round");
  svg.setAttribute("stroke-linejoin", "round");
  svg.setAttribute("aria-hidden", "true");
  svg.setAttribute("class", "sag-copy-svg");
  if (copied) {
    const check = document.createElementNS(SVG_NS, "path");
    check.setAttribute("d", "M3.2 8.5 6.4 11.7 12.8 4.6");
    svg.appendChild(check);
    return svg;
  }
  const rect = document.createElementNS(SVG_NS, "rect");
  rect.setAttribute("x", "5.5");
  rect.setAttribute("y", "5.5");
  rect.setAttribute("width", "8");
  rect.setAttribute("height", "8.5");
  rect.setAttribute("rx", "1.5");
  const back = document.createElementNS(SVG_NS, "path");
  back.setAttribute("d", "M3.5 10.5H3a1.5 1.5 0 0 1-1.5-1.5V3A1.5 1.5 0 0 1 3 1.5h6A1.5 1.5 0 0 1 10.5 3v.5");
  svg.appendChild(rect);
  svg.appendChild(back);
  return svg;
}

/**
 * Builds a copy button with a crisp SVG clipboard icon (flashing to a checkmark
 * on success) and optional text label. Marked user-select: none in CSS so it
 * never pollutes manual drag-selects or clipboard payloads.
 */
export function createCopyButton(opts: {
  className: string;
  ariaLabel: string;
  title?: string;
  label?: string;
  copiedLabel?: string;
  onCopy: () => Promise<boolean> | boolean | void;
}): HTMLButtonElement {
  let resetTimer: number | null = null;
  const labelText = opts.label ?? "";
  const copiedText = opts.copiedLabel ?? (labelText ? "Copied" : "");

  const renderFace = (copied: boolean): void => {
    clearNode(button);
    const icon = buildClipboardIcon(copied);
    const text = copied ? copiedText : labelText;
    if (icon) {
      button.appendChild(icon);
      if (text) {
        button.appendChild(el("span", { text }));
      }
    } else {
      button.textContent = text;
    }
    button.classList?.toggle("is-copied", copied);
  };

  const flashCopied = (): void => {
    renderFace(true);
    if (resetTimer !== null && typeof window !== "undefined") {
      window.clearTimeout(resetTimer);
    }
    if (typeof window !== "undefined") {
      resetTimer = window.setTimeout(() => {
        resetTimer = null;
        renderFace(false);
      }, 1400);
    }
  };

  const button = btn(
    "",
    opts.className,
    (ev) => {
      ev?.stopPropagation?.();
      const result = opts.onCopy();
      if (result && typeof (result as PromiseLike<boolean>).then === "function") {
        void Promise.resolve(result).then(
          (ok) => {
            if (ok !== false) {
              flashCopied();
            }
          },
          () => {
            // Caller reports clipboard errors; do not flash copied state.
          },
        );
      } else if (result !== false) {
        flashCopied();
      }
    },
    {
      "aria-label": opts.ariaLabel,
      title: opts.title ?? opts.ariaLabel,
    },
  );
  renderFace(false);
  return button;
}

function formatTableAsMarkdown(headers: readonly string[], rows: readonly (readonly string[])[]): string {
  const esc = (cell: string): string => cell.replace(/\|/g, "\\|").trim();
  const headerLine = `| ${headers.map(esc).join(" | ")} |`;
  const sepLine = `| ${headers.map(() => "---").join(" | ")} |`;
  const bodyLines = rows.map((row) => `| ${row.map(esc).join(" | ")} |`);
  return [headerLine, sepLine, ...bodyLines].join("\n");
}

export interface RenderMarkdownBlockOptions {
  /** Invoked for each rendered list item so document viewers can anchor per-item controls. */
  decorateListItem?: (li: HTMLLIElement, itemIndex: number, itemText: string) => void;
  /** Level offset applied to Markdown headings (defaults to 2 so transcript headings stay h3..h6). */
  headingLevelOffset?: number;
  /** Internal flag to avoid stacking duplicate copy icons on nested blockquotes. */
  inBlockquote?: boolean;
}

/**
 * Renders a single parsed MarkdownBlock into a detached DOM element using only
 * safe DOM node construction (no innerHTML). Shared by the transcript renderer
 * and the right-side plan document viewer.
 */
export function renderMarkdownBlock(
  block: MarkdownBlock,
  onCopy: (code: string) => Promise<boolean> | void,
  opts?: RenderMarkdownBlockOptions,
): HTMLElement {
  switch (block.kind) {
    case "code": {
      const copyButton = createCopyButton({
        className: "btn btn-sm btn-outline-secondary py-0 px-2 sag-copy-btn sag-code-copy-btn",
        ariaLabel: "Copy code block",
        title: "Copy code block",
        label: "Copy",
        copiedLabel: "Copied",
        onCopy: () => onCopy(block.code),
      });
      const header = el(
        "div",
        {
          className:
            "sag-code-header d-flex align-items-center justify-content-between px-3 py-1",
        },
        [
          el("span", {
            className: "text-secondary small font-monospace",
            text: block.lang || "code",
          }),
          copyButton,
        ],
      );
      const pre = el("pre", { className: "sag-code-pre mb-0 p-3" }, [
        el("code", { text: block.code }),
      ]);
      return el("div", { className: "sag-code-block my-2" }, [header, pre]);
    }
    case "heading": {
      const offset = opts?.headingLevelOffset ?? 2;
      const tagLevel = Math.max(1, Math.min(6, block.level + offset));
      const tag = `h${tagLevel}` as "h1" | "h2" | "h3" | "h4" | "h5" | "h6";
      const h = el(tag, { className: "mt-3 mb-2 fw-semibold" });
      renderInlineInto(h, block.text);
      return h;
    }
    case "hr":
      return el("hr", { className: "my-3 border-secondary" });
    case "blockquote": {
      const bq = el("blockquote", {
        className: "sag-blockquote ps-3 my-2 text-body-secondary",
      });
      const rawQuote = block.lines.join("\n");
      const nestedOpts: RenderMarkdownBlockOptions = {
        ...(opts?.headingLevelOffset !== undefined
          ? { headingLevelOffset: opts.headingLevelOffset }
          : {}),
        inBlockquote: true,
      };
      const innerBlocks = parseMarkdownBlocks(rawQuote);
      if (innerBlocks.length === 0) {
        renderInlineInto(bq, rawQuote);
      } else {
        for (const child of innerBlocks) {
          bq.appendChild(renderMarkdownBlock(child, onCopy, nestedOpts));
        }
      }
      if (!opts?.inBlockquote && rawQuote.trim() !== "") {
        bq.appendChild(
          createCopyButton({
            className: "btn btn-sm btn-link sag-copy-btn sag-sub-copy-btn",
            ariaLabel: "Copy quote",
            title: "Copy quoted text",
            onCopy: () => onCopy(rawQuote),
          }),
        );
      }
      return bq;
    }
    case "list": {
      const listAttrs =
        block.ordered && block.start !== undefined && block.start !== 1
          ? { start: String(block.start) }
          : undefined;
      const listEl = el(block.ordered ? "ol" : "ul", {
        className: "my-2 ps-4",
        ...(listAttrs ? { attrs: listAttrs } : {}),
      });
      const nestedOpts =
        opts?.headingLevelOffset !== undefined
          ? { headingLevelOffset: opts.headingLevelOffset }
          : undefined;
      for (let i = 0; i < block.items.length; i++) {
        const itemText = block.items[i] ?? "";
        const li = el("li", { className: "mb-1" });
        renderInlineInto(li, itemText);
        const children = block.itemBlocks?.[i];
        if (children && children.length > 0) {
          for (const child of children) {
            li.appendChild(renderMarkdownBlock(child, onCopy, nestedOpts));
          }
        }
        opts?.decorateListItem?.(li, i, itemText);
        listEl.appendChild(li);
      }
      return listEl;
    }
    case "table": {
      const theadRow = el("tr");
      for (const hText of block.headers) {
        const th = el("th", { attrs: { scope: "col" } });
        renderInlineInto(th, hText);
        theadRow.appendChild(th);
      }
      const tbody = el("tbody");
      for (const row of block.rows) {
        const tr = el("tr");
        for (const cell of row) {
          const td = el("td");
          renderInlineInto(td, cell);
          tr.appendChild(td);
        }
        tbody.appendChild(tr);
      }
      const table = el(
        "table",
        { className: "table table-sm table-bordered my-2 align-middle" },
        [el("thead", undefined, [theadRow]), tbody],
      );
      const mdTable = formatTableAsMarkdown(block.headers, block.rows);
      const copyTableBtn = createCopyButton({
        className: "btn btn-sm btn-link sag-copy-btn sag-sub-copy-btn",
        ariaLabel: "Copy table",
        title: "Copy table as Markdown",
        onCopy: () => onCopy(mdTable),
      });
      return el("div", { className: "table-responsive sag-table-wrap" }, [table, copyTableBtn]);
    }
    case "paragraph": {
      const p = el("p", { className: "mb-2" });
      renderInlineInto(p, block.text);
      return p;
    }
  }
}

const renderedBlockKeys = new WeakMap<HTMLElement, string[]>();

function markdownBlockKey(block: MarkdownBlock): string {
  switch (block.kind) {
    case "code":
      return `code:${block.lang}\0${block.code}`;
    case "heading":
      return `h${block.level}:${block.text}`;
    case "hr":
      return "hr";
    case "blockquote":
      return `bq:${block.lines.join("\n")}`;
    case "list": {
      const startKey = block.ordered && block.start !== undefined ? `@${block.start}` : "";
      const childKey = block.itemBlocks
        ? `\x1c${block.itemBlocks.map((arr) => arr.map(markdownBlockKey).join("\x1d")).join("\x1e")}`
        : "";
      return `list:${block.ordered ? 1 : 0}${startKey}:${block.items.join("\0")}${childKey}`;
    }
    case "table":
      return `tbl:${block.headers.join("\0")}\x1f${block.rows.map((r) => r.join("\0")).join("\x1e")}`;
    case "paragraph":
      return `p:${block.text}`;
  }
}

const renderedMarkdownText = new WeakMap<HTMLElement, string>();

export function renderMarkdownInto(
  container: HTMLElement,
  markdown: string,
  onCopy: (code: string) => Promise<boolean> | void,
): void {
  clearNode(container);
  const blocks = parseMarkdownBlocks(markdown);
  for (const block of blocks) {
    container.appendChild(renderMarkdownBlock(block, onCopy));
  }
  renderedBlockKeys.set(container, blocks.map(markdownBlockKey));
  renderedMarkdownText.set(container, markdown);
}

/**
 * Incrementally patches parsed markdown blocks inside `container`, preserving
 * unchanged prefix blocks (such as already-completed code blocks and their
 * Copy buttons) across streaming token updates.
 */
export function patchMarkdownInto(
  container: HTMLElement,
  markdown: string,
  onCopy: (code: string) => Promise<boolean> | void,
): void {
  const prevKeys = renderedBlockKeys.get(container);
  if (
    prevKeys &&
    container.childNodes.length === prevKeys.length &&
    renderedMarkdownText.get(container) === markdown
  ) {
    return;
  }
  const blocks = parseMarkdownBlocks(markdown);
  const nextKeys = blocks.map(markdownBlockKey);
  if (!prevKeys || container.childNodes.length !== prevKeys.length) {
    clearNode(container);
    for (const block of blocks) {
      container.appendChild(renderMarkdownBlock(block, onCopy));
    }
    renderedBlockKeys.set(container, nextKeys);
    renderedMarkdownText.set(container, markdown);
    return;
  }
  let firstDiff = 0;
  while (
    firstDiff < prevKeys.length &&
    firstDiff < nextKeys.length &&
    prevKeys[firstDiff] === nextKeys[firstDiff]
  ) {
    firstDiff++;
  }
  if (firstDiff === prevKeys.length && firstDiff === nextKeys.length) {
    renderedMarkdownText.set(container, markdown);
    return;
  }
  while (container.childNodes.length > firstDiff) {
    const last = container.lastChild;
    if (!last) break;
    container.removeChild(last);
  }
  for (let i = firstDiff; i < blocks.length; i++) {
    const block = blocks[i];
    if (block) {
      container.appendChild(renderMarkdownBlock(block, onCopy));
    }
  }
  renderedBlockKeys.set(container, nextKeys);
  renderedMarkdownText.set(container, markdown);
}

export interface DiffLine {
  kind: "meta" | "hunk" | "add" | "del" | "ctx";
  text: string;
}

export function parseUnifiedDiff(diffText: string): DiffLine[] {
  return diffText
    .replace(/\r\n/g, "\n")
    .split("\n")
    .map((line): DiffLine => {
      if (line.startsWith("+++") || line.startsWith("---") || line.startsWith("diff ")) {
        return { kind: "meta", text: line };
      }
      if (line.startsWith("@@")) {
        return { kind: "hunk", text: line };
      }
      if (line.startsWith("+")) {
        return { kind: "add", text: line };
      }
      if (line.startsWith("-")) {
        return { kind: "del", text: line };
      }
      return { kind: "ctx", text: line };
    });
}

export function renderUnifiedDiff(diffText: string): HTMLElement {
  const wrapper = el("div", {
    className: "sag-diff-view font-monospace small my-2",
    attrs: { role: "region", "aria-label": "Unified file diff" },
  });
  for (const line of parseUnifiedDiff(diffText)) {
    wrapper.appendChild(
      el("div", {
        className: `sag-diff-line sag-diff-${line.kind}`,
        text: line.text || " ",
      }),
    );
  }
  return wrapper;
}
