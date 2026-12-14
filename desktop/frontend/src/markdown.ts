import { btn, clearNode, el } from "./dom.ts";

export type MarkdownBlock =
  | { kind: "code"; lang: string; code: string }
  | { kind: "heading"; level: 1 | 2 | 3 | 4 | 5 | 6; text: string }
  | { kind: "hr" }
  | { kind: "blockquote"; lines: string[] }
  | { kind: "list"; ordered: boolean; items: string[] }
  | { kind: "table"; headers: string[]; rows: string[][] }
  | { kind: "paragraph"; text: string };

export type InlineToken =
  | { kind: "text"; text: string }
  | { kind: "code"; text: string }
  | { kind: "strong"; text: string }
  | { kind: "em"; text: string }
  | { kind: "link"; label: string; href: string };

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
    if (matchCharsAt(chars, j, close)) {
      return { inner: chars.slice(start, j).join(""), end: j + close.length, ok: true };
    }
  }
  return { inner: "", end: start, ok: false };
}

function looksLikeMathInner(s: string): boolean {
  if (s.includes("\\")) return true;
  for (const ch of s) {
    if (isLetterChar(ch)) return true;
  }
  return false;
}

function scanDollarMath(
  chars: readonly string[],
  i: number,
): { inner: string; end: number; ok: boolean } {
  for (let j = i + 1; j < chars.length; j++) {
    if (chars[j] === "`") {
      const sp = scanBacktickCodeSpan(chars, j);
      if (sp.ok) {
        j = sp.end - 1;
        continue;
      }
    }
    const prev = chars[j - 1] ?? "";
    if (chars[j] !== "$" || isSpaceChar(prev)) {
      continue;
    }
    if (j === i + 1) continue;
    const after = chars[j + 1] ?? "";
    if (after && (isLetterChar(after) || isDigitChar(after) || after === "_")) {
      continue;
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
  const nextCh = chars[i + 1] ?? "";
  if (!nextCh || isSpaceChar(nextCh)) return { inner: "", end: i, ok: false };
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

function consumeLatexCommand(
  chars: readonly string[],
  i: number,
): { glyph: string; end: number; ok: boolean } {
  if (chars[i] !== "\\" || i + 1 >= chars.length) {
    return { glyph: "", end: i, ok: false };
  }
  const c1 = chars[i + 1] ?? "";
  if (c1 === "\\") return { glyph: " ", end: i + 2, ok: true };
  if (c1 === "{" || c1 === "}") return { glyph: c1, end: i + 2, ok: true };
  if (c1 === "|") return { glyph: "‖", end: i + 2, ok: true };
  const sp = LATEX_SPACE_CMDS[c1];
  if (sp !== undefined && !isLetterChar(c1)) {
    return { glyph: sp, end: i + 2, ok: true };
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
  for (let i = 0; i < chars.length; ) {
    if (chars[i] === "`") {
      const sp = scanBacktickCodeSpan(chars, i);
      if (sp.ok) {
        out += chars.slice(i, sp.end).join("");
        i = sp.end;
        continue;
      }
    }
    // Preserve markdown link destination URLs verbatim so query params like $a aren't rewritten.
    if (chars[i] === "]" && chars[i + 1] === "(") {
      let closeIdx = -1;
      for (let j = i + 2; j < chars.length; j++) {
        const ch = chars[j] ?? "";
        if (isSpaceChar(ch)) break;
        if (ch === ")") {
          closeIdx = j;
          break;
        }
      }
      if (closeIdx > i + 2) {
        out += chars.slice(i, closeIdx + 1).join("");
        i = closeIdx + 1;
        continue;
      }
    }
    const math = scanInlineMath(chars, i);
    if (math.ok) {
      out += expandLatexCommands(math.inner);
      i = math.end;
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

export function parseInlineTokens(text: string): InlineToken[] {
  const processed = renderMathInProse(text);
  const tokens: InlineToken[] = [];
  const pattern =
    /`([^`\n]+)`|\*\*([^*\n]+)\*\*|\*([^*\n]+)\*|\[([^\]\n]+)\]\(([^)\s]+)\)/g;
  let lastIndex = 0;
  let match: RegExpExecArray | null = pattern.exec(processed);

  while (match !== null) {
    if (match.index > lastIndex) {
      tokens.push({ kind: "text", text: processed.slice(lastIndex, match.index) });
    }
    const [full, inlineCode, boldText, emText, linkLabel, linkHref] = match;
    if (inlineCode !== undefined) {
      tokens.push({ kind: "code", text: inlineCode });
    } else if (boldText !== undefined) {
      tokens.push({ kind: "strong", text: boldText });
    } else if (emText !== undefined) {
      tokens.push({ kind: "em", text: emText });
    } else if (linkLabel !== undefined && linkHref !== undefined) {
      const safe = sanitizeHref(linkHref);
      if (safe !== null) {
        tokens.push({ kind: "link", label: linkLabel, href: safe });
      } else {
        tokens.push({ kind: "text", text: full });
      }
    }
    lastIndex = match.index + full.length;
    match = pattern.exec(processed);
  }

  if (lastIndex < processed.length) {
    tokens.push({ kind: "text", text: processed.slice(lastIndex) });
  }
  return tokens;
}

export function parseMarkdownBlocks(markdown: string): MarkdownBlock[] {
  const lines = markdown.replace(/\r\n/g, "\n").split("\n");
  const blocks: MarkdownBlock[] = [];
  let i = 0;

  while (i < lines.length) {
    const line = lines[i] ?? "";

    // CommonMark fenced code block (``` or ~~~, 3+ fence chars).
    const fenceMatch = /^(\s*)(`{3,}|~{3,})(.*)$/.exec(line);
    if (fenceMatch) {
      const fenceChars = fenceMatch[2] ?? "```";
      const fenceChar = fenceChars[0] ?? "`";
      const fenceLen = fenceChars.length;
      const lang = (fenceMatch[3] ?? "").trim().split(/\s+/)[0] ?? "";
      const codeLines: string[] = [];
      i++;
      while (i < lines.length) {
        const cur = lines[i] ?? "";
        const closeRe = new RegExp(`^\\s*${fenceChar}{${fenceLen},}\\s*$`);
        if (closeRe.test(cur)) {
          i++;
          break;
        }
        codeLines.push(cur);
        i++;
      }
      blocks.push({ kind: "code", lang, code: codeLines.join("\n") });
      continue;
    }

    if (line.trim() === "") {
      i++;
      continue;
    }

    if (/^\s*(?:---|\*\*\*|___)\s*$/.test(line)) {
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
    if (
      line.includes("|") &&
      /^\s*\|?(?:\s*:?-{3,}:?\s*\|)+\s*:?-{3,}:?\s*\|?\s*$/.test(nextLine)
    ) {
      const splitRow = (raw: string): string[] => {
        const trimmed = raw.trim().replace(/^\|/, "").replace(/\|$/, "");
        return trimmed.split("|").map((c) => c.trim());
      };
      const headers = splitRow(line);
      const rows: string[][] = [];
      i += 2;
      while (i < lines.length) {
        const rowLine = lines[i] ?? "";
        if (!rowLine.trim() || !rowLine.includes("|")) break;
        rows.push(splitRow(rowLine));
        i++;
      }
      blocks.push({ kind: "table", headers, rows });
      continue;
    }

    const ulMatch = /^\s*[-*+]\s+(.+)$/.exec(line);
    if (ulMatch) {
      const items: string[] = [];
      while (i < lines.length) {
        const m = /^\s*[-*+]\s+(.+)$/.exec(lines[i] ?? "");
        if (!m) break;
        items.push(m[1] ?? "");
        i++;
      }
      blocks.push({ kind: "list", ordered: false, items });
      continue;
    }

    const olMatch = /^\s*\d+\.\s+(.+)$/.exec(line);
    if (olMatch) {
      const items: string[] = [];
      while (i < lines.length) {
        const m = /^\s*\d+\.\s+(.+)$/.exec(lines[i] ?? "");
        if (!m) break;
        items.push(m[1] ?? "");
        i++;
      }
      blocks.push({ kind: "list", ordered: true, items });
      continue;
    }

    const paraLines: string[] = [line];
    i++;
    while (i < lines.length) {
      const cur = lines[i] ?? "";
      if (
        cur.trim() === "" ||
        /^(\s*)(`{3,}|~{3,})/.test(cur) ||
        /^(#{1,6})\s+/.test(cur) ||
        /^\s*>\s?/.test(cur) ||
        /^\s*[-*+]\s+/.test(cur) ||
        /^\s*\d+\.\s+/.test(cur)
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

function renderInlineInto(parent: HTMLElement, text: string): void {
  const lines = text.split("\n");
  lines.forEach((line, idx) => {
    if (idx > 0) {
      parent.appendChild(document.createElement("br"));
    }
    for (const tok of parseInlineTokens(line)) {
      switch (tok.kind) {
        case "text":
          parent.appendChild(document.createTextNode(tok.text));
          break;
        case "code":
          parent.appendChild(el("code", { className: "sag-inline-code", text: tok.text }));
          break;
        case "strong":
          parent.appendChild(el("strong", { text: tok.text }));
          break;
        case "em":
          parent.appendChild(el("em", { text: tok.text }));
          break;
        case "link": {
          const a = el("a", {
            className: "link-info",
            text: tok.label,
            attrs: {
              href: tok.href,
              target: "_blank",
              rel: "noopener noreferrer",
            },
          });
          parent.appendChild(a);
          break;
        }
      }
    }
  });
}

export interface RenderMarkdownBlockOptions {
  /** Invoked for each rendered list item so document viewers can anchor per-item controls. */
  decorateListItem?: (li: HTMLLIElement, itemIndex: number, itemText: string) => void;
  /** Level offset applied to Markdown headings (defaults to 2 so transcript headings stay h3..h6). */
  headingLevelOffset?: number;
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
      let resetTimer: number | null = null;
      const flashCopied = (): void => {
        copyButton.textContent = "Copied";
        if (resetTimer !== null) {
          window.clearTimeout(resetTimer);
        }
        resetTimer = window.setTimeout(() => {
          resetTimer = null;
          copyButton.textContent = "Copy";
        }, 1400);
      };
      const copyButton = btn(
        "Copy",
        "btn btn-sm btn-outline-secondary py-0 px-2",
        () => {
          const result = onCopy(block.code);
          if (result && typeof (result as PromiseLike<boolean>).then === "function") {
            void Promise.resolve(result).then(
              (ok) => {
                if (ok !== false) {
                  flashCopied();
                }
              },
              () => {
                // Caller reports clipboard errors; do not flash "Copied".
              },
            );
          } else {
            flashCopied();
          }
        },
        { "aria-label": "Copy code block" },
      );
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
      renderInlineInto(bq, block.lines.join("\n"));
      return bq;
    }
    case "list": {
      const listEl = el(block.ordered ? "ol" : "ul", { className: "my-2 ps-4" });
      for (let i = 0; i < block.items.length; i++) {
        const itemText = block.items[i] ?? "";
        const li = el("li", { className: "mb-1" });
        renderInlineInto(li, itemText);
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
      return el("div", { className: "table-responsive" }, [table]);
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
    case "list":
      return `list:${block.ordered ? 1 : 0}:${block.items.join("\0")}`;
    case "table":
      return `tbl:${block.headers.join("\0")}\x1f${block.rows.map((r) => r.join("\0")).join("\x1e")}`;
    case "paragraph":
      return `p:${block.text}`;
  }
}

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
  const blocks = parseMarkdownBlocks(markdown);
  const nextKeys = blocks.map(markdownBlockKey);
  const prevKeys = renderedBlockKeys.get(container);
  if (!prevKeys || container.childNodes.length !== prevKeys.length) {
    clearNode(container);
    for (const block of blocks) {
      container.appendChild(renderMarkdownBlock(block, onCopy));
    }
    renderedBlockKeys.set(container, nextKeys);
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
