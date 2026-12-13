/**
 * Pure DOM/SVG icon factory (zero innerHTML, strict CSP clean) for the right
 * panel chrome, folders, and ~30 common developer file types.
 */

const SVG_NS = "http://www.w3.org/2000/svg";

interface SvgShape {
  tag: "path" | "rect" | "circle" | "line" | "polyline";
  attrs: Record<string, string>;
}

function makeSvg(
  shapes: readonly SvgShape[],
  size = 15,
  className = "sag-svg-icon",
  color?: string | undefined,
): SVGSVGElement {
  const svg = document.createElementNS(SVG_NS, "svg");
  svg.setAttribute("viewBox", "0 0 16 16");
  svg.setAttribute("width", String(size));
  svg.setAttribute("height", String(size));
  svg.setAttribute("fill", "none");
  svg.setAttribute("aria-hidden", "true");
  svg.setAttribute("class", className);
  if (color) {
    svg.style.color = color;
  }
  for (const s of shapes) {
    const node = document.createElementNS(SVG_NS, s.tag);
    for (const [k, v] of Object.entries(s.attrs)) {
      node.setAttribute(k, v);
    }
    svg.appendChild(node);
  }
  return svg;
}

export type PanelIconName =
  | "expand-left"
  | "collapse-right"
  | "files"
  | "changes"
  | "terminal"
  | "plan"
  | "btw"
  | "plus"
  | "maximize"
  | "restore"
  | "arrow-left"
  | "arrow-right"
  | "more"
  | "search"
  | "toggle-tree"
  | "refresh"
  | "new-file"
  | "new-folder"
  | "collapse-all"
  | "chevron-right"
  | "chevron-down"
  | "folder"
  | "folder-open";

const PANEL_ICONS: Record<PanelIconName, readonly SvgShape[]> = {
  "expand-left": [
    { tag: "polyline", attrs: { points: "8.5 3.5 4 8 8.5 12.5", stroke: "currentColor", "stroke-width": "1.4", "stroke-linecap": "round", "stroke-linejoin": "round" } },
    { tag: "polyline", attrs: { points: "12.5 3.5 8 8 12.5 12.5", stroke: "currentColor", "stroke-width": "1.4", "stroke-linecap": "round", "stroke-linejoin": "round" } },
  ],
  "collapse-right": [
    { tag: "polyline", attrs: { points: "3.5 3.5 8 8 3.5 12.5", stroke: "currentColor", "stroke-width": "1.4", "stroke-linecap": "round", "stroke-linejoin": "round" } },
    { tag: "polyline", attrs: { points: "7.5 3.5 12 8 7.5 12.5", stroke: "currentColor", "stroke-width": "1.4", "stroke-linecap": "round", "stroke-linejoin": "round" } },
  ],
  files: [
    { tag: "path", attrs: { d: "M4 2.2h5.2L12.5 5.5v8.3a1 1 0 0 1-1 1H4a1 1 0 0 1-1-1V3.2a1 1 0 0 1 1-1Z", stroke: "currentColor", "stroke-width": "1.3", "stroke-linejoin": "round" } },
    { tag: "polyline", attrs: { points: "9 2.3 9 5.7 12.4 5.7", stroke: "currentColor", "stroke-width": "1.3", "stroke-linejoin": "round" } },
  ],
  changes: [
    { tag: "line", attrs: { x1: "8", y1: "3", x2: "8", y2: "9", stroke: "currentColor", "stroke-width": "1.4", "stroke-linecap": "round" } },
    { tag: "line", attrs: { x1: "5", y1: "6", x2: "11", y2: "6", stroke: "currentColor", "stroke-width": "1.4", "stroke-linecap": "round" } },
    { tag: "line", attrs: { x1: "5", y1: "12.5", x2: "11", y2: "12.5", stroke: "currentColor", "stroke-width": "1.4", "stroke-linecap": "round" } },
  ],
  terminal: [
    { tag: "rect", attrs: { x: "2", y: "2.8", width: "12", height: "10.4", rx: "1.6", stroke: "currentColor", "stroke-width": "1.3" } },
    { tag: "polyline", attrs: { points: "4.6 6.1 6.9 8 4.6 9.9", stroke: "currentColor", "stroke-width": "1.3", "stroke-linecap": "round", "stroke-linejoin": "round" } },
    { tag: "line", attrs: { x1: "8", y1: "10.1", x2: "11", y2: "10.1", stroke: "currentColor", "stroke-width": "1.3", "stroke-linecap": "round" } },
  ],
  plan: [
    { tag: "rect", attrs: { x: "3", y: "2.2", width: "10", height: "11.6", rx: "1.3", stroke: "currentColor", "stroke-width": "1.3" } },
    { tag: "line", attrs: { x1: "5.3", y1: "5.5", x2: "10.7", y2: "5.5", stroke: "currentColor", "stroke-width": "1.3", "stroke-linecap": "round" } },
    { tag: "line", attrs: { x1: "5.3", y1: "8.2", x2: "10.7", y2: "8.2", stroke: "currentColor", "stroke-width": "1.3", "stroke-linecap": "round" } },
    { tag: "line", attrs: { x1: "5.3", y1: "10.9", x2: "8.6", y2: "10.9", stroke: "currentColor", "stroke-width": "1.3", "stroke-linecap": "round" } },
  ],
  btw: [
    { tag: "path", attrs: { d: "M3.2 2.8h9.6a1.4 1.4 0 0 1 1.4 1.4v6.2a1.4 1.4 0 0 1-1.4 1.4H6.8l-3 2.4v-2.4h-.6a1.4 1.4 0 0 1-1.4-1.4V4.2a1.4 1.4 0 0 1 1.4-1.4Z", stroke: "currentColor", "stroke-width": "1.3", "stroke-linejoin": "round" } },
    { tag: "path", attrs: { d: "M6.7 5.7a1.4 1.4 0 0 1 2.6.6c0 .9-1.3 1.1-1.3 1.9", stroke: "currentColor", "stroke-width": "1.3", "stroke-linecap": "round" } },
    { tag: "circle", attrs: { cx: "8", cy: "9.8", r: "0.65", fill: "currentColor" } },
  ],
  plus: [
    { tag: "line", attrs: { x1: "8", y1: "3.3", x2: "8", y2: "12.7", stroke: "currentColor", "stroke-width": "1.4", "stroke-linecap": "round" } },
    { tag: "line", attrs: { x1: "3.3", y1: "8", x2: "12.7", y2: "8", stroke: "currentColor", "stroke-width": "1.4", "stroke-linecap": "round" } },
  ],
  maximize: [
    { tag: "polyline", attrs: { points: "9.8 2.8 13.2 2.8 13.2 6.2", stroke: "currentColor", "stroke-width": "1.3", "stroke-linecap": "round", "stroke-linejoin": "round" } },
    { tag: "polyline", attrs: { points: "6.2 13.2 2.8 13.2 2.8 9.8", stroke: "currentColor", "stroke-width": "1.3", "stroke-linecap": "round", "stroke-linejoin": "round" } },
    { tag: "line", attrs: { x1: "13.1", y1: "2.9", x2: "9.3", y2: "6.7", stroke: "currentColor", "stroke-width": "1.3", "stroke-linecap": "round" } },
    { tag: "line", attrs: { x1: "2.9", y1: "13.1", x2: "6.7", y2: "9.3", stroke: "currentColor", "stroke-width": "1.3", "stroke-linecap": "round" } },
  ],
  restore: [
    { tag: "polyline", attrs: { points: "13.2 6.2 9.8 6.2 9.8 2.8", stroke: "currentColor", "stroke-width": "1.3", "stroke-linecap": "round", "stroke-linejoin": "round" } },
    { tag: "polyline", attrs: { points: "2.8 9.8 6.2 9.8 6.2 13.2", stroke: "currentColor", "stroke-width": "1.3", "stroke-linecap": "round", "stroke-linejoin": "round" } },
  ],
  "arrow-left": [
    { tag: "line", attrs: { x1: "12.8", y1: "8", x2: "3.5", y2: "8", stroke: "currentColor", "stroke-width": "1.4", "stroke-linecap": "round" } },
    { tag: "polyline", attrs: { points: "7.2 4.3 3.4 8 7.2 11.7", stroke: "currentColor", "stroke-width": "1.4", "stroke-linecap": "round", "stroke-linejoin": "round" } },
  ],
  "arrow-right": [
    { tag: "line", attrs: { x1: "3.2", y1: "8", x2: "12.5", y2: "8", stroke: "currentColor", "stroke-width": "1.4", "stroke-linecap": "round" } },
    { tag: "polyline", attrs: { points: "8.8 4.3 12.6 8 8.8 11.7", stroke: "currentColor", "stroke-width": "1.4", "stroke-linecap": "round", "stroke-linejoin": "round" } },
  ],
  more: [
    { tag: "circle", attrs: { cx: "3.5", cy: "8", r: "1.1", fill: "currentColor" } },
    { tag: "circle", attrs: { cx: "8", cy: "8", r: "1.1", fill: "currentColor" } },
    { tag: "circle", attrs: { cx: "12.5", cy: "8", r: "1.1", fill: "currentColor" } },
  ],
  search: [
    { tag: "circle", attrs: { cx: "7.1", cy: "7.1", r: "4.2", stroke: "currentColor", "stroke-width": "1.4" } },
    { tag: "line", attrs: { x1: "10.3", y1: "10.3", x2: "13.4", y2: "13.4", stroke: "currentColor", "stroke-width": "1.4", "stroke-linecap": "round" } },
  ],
  "toggle-tree": [
    { tag: "rect", attrs: { x: "2.2", y: "2.6", width: "11.6", height: "10.8", rx: "1.5", stroke: "currentColor", "stroke-width": "1.3" } },
    { tag: "line", attrs: { x1: "10", y1: "2.8", x2: "10", y2: "13.2", stroke: "currentColor", "stroke-width": "1.3" } },
  ],
  refresh: [
    { tag: "path", attrs: { d: "M12.6 6.2A4.8 4.8 0 1 0 13 9.5", stroke: "currentColor", "stroke-width": "1.35", "stroke-linecap": "round" } },
    { tag: "polyline", attrs: { points: "13 3.2 13 6.5 9.7 6.5", stroke: "currentColor", "stroke-width": "1.35", "stroke-linecap": "round", "stroke-linejoin": "round" } },
  ],
  "new-file": [
    { tag: "path", attrs: { d: "M3.8 2.2h4.8l3.2 3.2v4.2M3.8 2.2a1 1 0 0 0-1 1v9.6a1 1 0 0 0 1 1h5", stroke: "currentColor", "stroke-width": "1.3", "stroke-linecap": "round", "stroke-linejoin": "round" } },
    { tag: "line", attrs: { x1: "11.8", y1: "9.8", x2: "11.8", y2: "14.2", stroke: "currentColor", "stroke-width": "1.3", "stroke-linecap": "round" } },
    { tag: "line", attrs: { x1: "9.6", y1: "12", x2: "14", y2: "12", stroke: "currentColor", "stroke-width": "1.3", "stroke-linecap": "round" } },
  ],
  "new-folder": [
    { tag: "path", attrs: { d: "M2.2 4.2a1 1 0 0 1 1-1h3l1.4 1.5h5.2a1 1 0 0 1 1 1v2.6M2.2 4.2v7.6a1 1 0 0 0 1 1h5.2", stroke: "currentColor", "stroke-width": "1.3", "stroke-linecap": "round", "stroke-linejoin": "round" } },
    { tag: "line", attrs: { x1: "11.8", y1: "9.8", x2: "11.8", y2: "14.2", stroke: "currentColor", "stroke-width": "1.3", "stroke-linecap": "round" } },
    { tag: "line", attrs: { x1: "9.6", y1: "12", x2: "14", y2: "12", stroke: "currentColor", "stroke-width": "1.3", "stroke-linecap": "round" } },
  ],
  "collapse-all": [
    { tag: "rect", attrs: { x: "3.5", y: "3.5", width: "9", height: "9", rx: "1.3", stroke: "currentColor", "stroke-width": "1.3" } },
    { tag: "line", attrs: { x1: "5.8", y1: "8", x2: "10.2", y2: "8", stroke: "currentColor", "stroke-width": "1.3", "stroke-linecap": "round" } },
  ],
  "chevron-right": [
    { tag: "polyline", attrs: { points: "6 4.2 10 8 6 11.8", stroke: "currentColor", "stroke-width": "1.4", "stroke-linecap": "round", "stroke-linejoin": "round" } },
  ],
  "chevron-down": [
    { tag: "polyline", attrs: { points: "4.2 6 8 10 11.8 6", stroke: "currentColor", "stroke-width": "1.4", "stroke-linecap": "round", "stroke-linejoin": "round" } },
  ],
  folder: [
    { tag: "path", attrs: { d: "M2 4.2a1 1 0 0 1 1-1h3.2l1.4 1.5H13a1 1 0 0 1 1 1v6.4a1 1 0 0 1-1 1H3a1 1 0 0 1-1-1V4.2Z", stroke: "currentColor", "stroke-width": "1.25", "stroke-linejoin": "round" } },
  ],
  "folder-open": [
    { tag: "path", attrs: { d: "M2 4.2a1 1 0 0 1 1-1h3.2l1.4 1.5H13a1 1 0 0 1 1 1v1.3H3.6L2 12.1V4.2Z", stroke: "currentColor", "stroke-width": "1.25", "stroke-linejoin": "round" } },
    { tag: "path", attrs: { d: "M2 12.2 3.7 7h10.8l-1.6 5.2H2Z", stroke: "currentColor", "stroke-width": "1.25", "stroke-linejoin": "round" } },
  ],
};

export function renderPanelIcon(name: PanelIconName, size = 15): SVGSVGElement {
  return makeSvg(PANEL_ICONS[name], size);
}

export interface FileTypeVisual {
  glyph: string;
  color: string;
}

const EXACT_NAME_VISUALS: Record<string, FileTypeVisual> = {
  ".gitignore": { glyph: "git", color: "#f97316" },
  ".gitattributes": { glyph: "git", color: "#f97316" },
  ".gitmodules": { glyph: "git", color: "#f97316" },
  dockerfile: { glyph: "D", color: "#38bdf8" },
  ".dockerignore": { glyph: "D", color: "#38bdf8" },
  makefile: { glyph: "M", color: "#a78bfa" },
  "go.mod": { glyph: "GO", color: "#38bdf8" },
  "go.sum": { glyph: "GO", color: "#0284c7" },
  "cargo.toml": { glyph: "RS", color: "#fb923c" },
  "cargo.lock": { glyph: "RS", color: "#ea580c" },
  "package.json": { glyph: "{}", color: "#ef4444" },
  "package-lock.json": { glyph: "{}", color: "#dc2626" },
  "tsconfig.json": { glyph: "TS", color: "#60a5fa" },
  ".env": { glyph: "⚙", color: "#94a3b8" },
  ".env.example": { glyph: "⚙", color: "#94a3b8" },
  "agents.md": { glyph: "M↓", color: "#c084fc" },
  "readme.md": { glyph: "M↓", color: "#93c5fd" },
};

const EXT_VISUALS: Record<string, FileTypeVisual> = {
  go: { glyph: "GO", color: "#38bdf8" },
  ts: { glyph: "TS", color: "#60a5fa" },
  tsx: { glyph: "TS", color: "#38bdf8" },
  mts: { glyph: "TS", color: "#60a5fa" },
  js: { glyph: "JS", color: "#facc15" },
  jsx: { glyph: "JS", color: "#facc15" },
  mjs: { glyph: "JS", color: "#facc15" },
  cjs: { glyph: "JS", color: "#eab308" },
  py: { glyph: "PY", color: "#fbbf24" },
  rs: { glyph: "RS", color: "#fb923c" },
  c: { glyph: "C", color: "#60a5fa" },
  h: { glyph: "H", color: "#93c5fd" },
  cpp: { glyph: "C+", color: "#60a5fa" },
  hpp: { glyph: "H+", color: "#93c5fd" },
  md: { glyph: "M↓", color: "#94a3b8" },
  mdx: { glyph: "M↓", color: "#94a3b8" },
  json: { glyph: "{}", color: "#facc15" },
  jsonc: { glyph: "{}", color: "#facc15" },
  jsonl: { glyph: "{}", color: "#eab308" },
  yaml: { glyph: "⚙", color: "#f472b6" },
  yml: { glyph: "⚙", color: "#f472b6" },
  toml: { glyph: "⚙", color: "#94a3b8" },
  css: { glyph: "#", color: "#60a5fa" },
  scss: { glyph: "#", color: "#f472b6" },
  html: { glyph: "<>", color: "#fb923c" },
  svg: { glyph: "◇", color: "#fbbf24" },
  png: { glyph: "▣", color: "#34d399" },
  jpg: { glyph: "▣", color: "#34d399" },
  jpeg: { glyph: "▣", color: "#34d399" },
  gif: { glyph: "▣", color: "#34d399" },
  webp: { glyph: "▣", color: "#34d399" },
  sh: { glyph: "$_", color: "#4ade80" },
  bash: { glyph: "$_", color: "#4ade80" },
  zsh: { glyph: "$_", color: "#4ade80" },
  sql: { glyph: "DB", color: "#c084fc" },
  lock: { glyph: "🔒", color: "#94a3b8" },
  zip: { glyph: "▤", color: "#a1a1aa" },
  gz: { glyph: "▤", color: "#a1a1aa" },
};

/** Classifies a filename into a compact badge glyph + accent color (pure, testable). */
export function resolveFileVisual(name: string): FileTypeVisual | null {
  const lower = name.toLowerCase();
  const exact = EXACT_NAME_VISUALS[lower];
  if (exact) return exact;
  if (lower.startsWith(".env.")) {
    return { glyph: "⚙", color: "#94a3b8" };
  }
  const dot = lower.lastIndexOf(".");
  if (dot > 0 && dot < lower.length - 1) {
    const ext = lower.slice(dot + 1);
    const hit = EXT_VISUALS[ext];
    if (hit) return hit;
  }
  return null;
}

/** Creates a crisp monochrome Git branch fork SVG icon (stroke="currentColor"). */
export function renderGitBranchIcon(size = 12): SVGSVGElement {
  return makeSvg(
    [
      { tag: "circle", attrs: { cx: "5", cy: "4.2", r: "1.6", stroke: "currentColor", "stroke-width": "1.35" } },
      { tag: "circle", attrs: { cx: "11", cy: "6.8", r: "1.6", stroke: "currentColor", "stroke-width": "1.35" } },
      { tag: "circle", attrs: { cx: "5", cy: "11.8", r: "1.6", stroke: "currentColor", "stroke-width": "1.35" } },
      { tag: "line", attrs: { x1: "5", y1: "5.8", x2: "5", y2: "10.2", stroke: "currentColor", "stroke-width": "1.35" } },
      { tag: "path", attrs: { d: "M9.4 6.8H7.2a2.2 2.2 0 0 0-2.2 2.2", stroke: "currentColor", "stroke-width": "1.35" } },
    ],
    size,
    "sag-svg-icon sag-git-branch-icon",
  );
}

/** Creates a compact 16×16 file or folder icon element for tabs and tree rows. */
export function renderEntryIcon(
  name: string,
  kind: "file" | "dir" | "symlink",
  expanded = false,
  symlinkTarget?: string | undefined,
): HTMLElement {
  const wrap = document.createElement("span");
  wrap.className = "sag-entry-icon";
  wrap.setAttribute("aria-hidden", "true");

  const isDir = kind === "dir" || (kind === "symlink" && symlinkTarget === "dir");
  if (isDir) {
    wrap.appendChild(renderPanelIcon(expanded ? "folder-open" : "folder", 14));
    wrap.classList.add("is-folder");
  } else {
    const vis = resolveFileVisual(name);
    if (vis && vis.glyph === "git") {
      // Git branch icon in orange, matching Cursor's .gitignore icon.
      wrap.appendChild(
        makeSvg(
          [
            { tag: "circle", attrs: { cx: "5", cy: "4.2", r: "1.6", stroke: "currentColor", "stroke-width": "1.3" } },
            { tag: "circle", attrs: { cx: "11", cy: "6.8", r: "1.6", stroke: "currentColor", "stroke-width": "1.3" } },
            { tag: "circle", attrs: { cx: "5", cy: "11.8", r: "1.6", stroke: "currentColor", "stroke-width": "1.3" } },
            { tag: "line", attrs: { x1: "5", y1: "5.8", x2: "5", y2: "10.2", stroke: "currentColor", "stroke-width": "1.3" } },
            { tag: "path", attrs: { d: "M9.4 6.8H7.2a2.2 2.2 0 0 0-2.2 2.2", stroke: "currentColor", "stroke-width": "1.3" } },
          ],
          14,
          "sag-svg-icon",
          vis.color,
        ),
      );
    } else if (vis) {
      const badge = document.createElement("span");
      badge.className = "sag-file-glyph";
      badge.textContent = vis.glyph;
      badge.style.color = vis.color;
      wrap.appendChild(badge);
    } else {
      wrap.appendChild(renderPanelIcon("files", 14));
    }
  }

  if (kind === "symlink") {
    const arrow = document.createElement("span");
    arrow.className = "sag-symlink-badge";
    arrow.textContent = "↗";
    wrap.appendChild(arrow);
  }
  return wrap;
}
