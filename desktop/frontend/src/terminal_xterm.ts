/**
 * Lazy-loaded xterm.js 6.0 wrapper chunk. Imported dynamically by TerminalTab
 * only when the user opens the Terminal surface so cold startup `app.js` pays
 * zero terminal bundle cost.
 */
import { FitAddon } from "@xterm/addon-fit";
import { SearchAddon } from "@xterm/addon-search";
import { WebglAddon } from "@xterm/addon-webgl";
import { Terminal, type ITheme } from "@xterm/xterm";
import { isTerminalEscapeShortcut, isTerminalFindShortcut } from "./terminal_model.ts";

let cspShimInstalled = false;

const SAFE_XTERM_SPAN_STYLE_RE =
  /^\s*(?:(?:(?:color|background-color|text-decoration-color)\s*:\s*(?:#[0-9a-fA-F]{3,8}|rgba?\([0-9.,\s%]+\))|text-decoration\s*:\s*(?:underline|none|line-through|overline))\s*;?\s*)+$/;

/**
 * Keeps `@xterm/xterm@6.0.0` 100% compatible with our strict nonced CSP
 * (`style-src 'self' 'nonce-<hex>'`, zero `'unsafe-inline'`):
 *  1. Stamps the per-process CSP nonce onto `<style>` elements created by
 *     xterm's Viewport and DomRenderer.
 *  2. Translates DomRendererRowFactory's RGB `span.setAttribute("style", ...)`
 *     calls (used only when WebGL2 is unavailable) into CSSOM property writes.
 */
function installXtermCSPShim(): void {
  if (cspShimInstalled || typeof document === "undefined") return;
  cspShimInstalled = true;

  const meta = document.querySelector('meta[name="sag-csp-nonce"]');
  const nonce = meta?.getAttribute("content") ?? "";

  if (nonce) {
    const origCreate = Document.prototype.createElement;
    Document.prototype.createElement = function patchedCreateElement(
      this: Document,
      tagName: string,
      options?: ElementCreationOptions,
    ): HTMLElement {
      const node = origCreate.call(this, tagName, options);
      if (tagName.toLowerCase() === "style" && !node.getAttribute("nonce")) {
        node.setAttribute("nonce", nonce);
      }
      return node;
    } as typeof Document.prototype.createElement;
  }

  const origSetAttr = HTMLElement.prototype.setAttribute;
  HTMLElement.prototype.setAttribute = function patchedSetAttribute(
    this: HTMLElement,
    qualifiedName: string,
    value: string,
  ): void {
    if (
      qualifiedName.toLowerCase() === "style" &&
      this.tagName === "SPAN" &&
      SAFE_XTERM_SPAN_STYLE_RE.test(value)
    ) {
      const parts = value.split(";");
      for (const decl of parts) {
        const trimmed = decl.trim();
        if (!trimmed) continue;
        const colon = trimmed.indexOf(":");
        if (colon <= 0) continue;
        const prop = trimmed.slice(0, colon).trim().toLowerCase();
        const val = trimmed.slice(colon + 1).trim();
        if (prop === "color") {
          this.style.color = val;
        } else if (prop === "background-color") {
          this.style.backgroundColor = val;
        } else if (prop === "text-decoration") {
          this.style.textDecoration = val;
        } else if (prop === "text-decoration-color") {
          this.style.textDecorationColor = val;
        }
      }
      return;
    }
    origSetAttr.call(this, qualifiedName, value);
  };
}

function resolveTerminalTheme(): ITheme {
  const isLight = document.documentElement.getAttribute("data-bs-theme") === "light";
  if (isLight) {
    return {
      background: "#f8fafc",
      foreground: "#1e293b",
      cursor: "#0f172a",
      cursorAccent: "#f8fafc",
      selectionBackground: "rgba(37, 99, 235, 0.22)",
      black: "#1e293b",
      red: "#dc2626",
      green: "#16a34a",
      yellow: "#ca8a04",
      blue: "#2563eb",
      magenta: "#9333ea",
      cyan: "#0891b2",
      white: "#e2e8f0",
      brightBlack: "#64748b",
      brightRed: "#ef4444",
      brightGreen: "#22c55e",
      brightYellow: "#eab308",
      brightBlue: "#3b82f6",
      brightMagenta: "#a855f7",
      brightCyan: "#06b6d4",
      brightWhite: "#ffffff",
    };
  }
  return {
    background: "#0d1117",
    foreground: "#e6edf3",
    cursor: "#58a6ff",
    cursorAccent: "#0d1117",
    selectionBackground: "rgba(88, 166, 255, 0.28)",
    black: "#484f58",
    red: "#ff7b72",
    green: "#3fb950",
    yellow: "#d29922",
    blue: "#58a6ff",
    magenta: "#bc8cff",
    cyan: "#39c5cf",
    white: "#b1bac4",
    brightBlack: "#6e7681",
    brightRed: "#ffa198",
    brightGreen: "#56d364",
    brightYellow: "#e3b341",
    brightBlue: "#79c0ff",
    brightMagenta: "#d2a8ff",
    brightCyan: "#56d4dd",
    brightWhite: "#f0f6fc",
  };
}

function resolveTerminalFontSize(): number {
  const raw = getComputedStyle(document.documentElement).getPropertyValue("--sag-code-font-size").trim();
  const parsed = Number.parseFloat(raw);
  if (Number.isFinite(parsed) && parsed >= 9 && parsed <= 24) {
    return parsed;
  }
  return 12;
}

export interface XtermMountCallbacks {
  isMac: boolean;
  onData(data: string): void;
  onResize(rows: number, cols: number): void;
  onToggleFind(): void;
}

export interface XtermInstanceHandle {
  write(bytes: Uint8Array, onWritten?: () => void): void;
  clear(): void;
  reset(): void;
  focus(): void;
  fit(): { rows: number; cols: number } | null;
  findNext(query: string, opts?: { caseSensitive?: boolean; regex?: boolean }): boolean;
  findPrevious(query: string, opts?: { caseSensitive?: boolean; regex?: boolean }): boolean;
  clearSearch(): void;
  syncThemeAndFont(): void;
  dimensions(): { rows: number; cols: number };
  dispose(): void;
}

/** Mounts an interactive xterm.js instance into `container`. */
export function mountXtermInstance(
  container: HTMLElement,
  cb: XtermMountCallbacks,
): XtermInstanceHandle {
  installXtermCSPShim();

  const reduceMotion =
    typeof window !== "undefined" &&
    Boolean(window.matchMedia?.("(prefers-reduced-motion: reduce)")?.matches);

  const term = new Terminal({
    allowProposedApi: false,
    cursorBlink: !reduceMotion,
    fontFamily:
      'ui-monospace, "SF Mono", Menlo, Monaco, Consolas, "Liberation Mono", "Courier New", monospace',
    fontSize: resolveTerminalFontSize(),
    lineHeight: 1.2,
    macOptionIsMeta: true,
    scrollback: 10_000,
    theme: resolveTerminalTheme(),
  });

  const fitAddon = new FitAddon();
  const searchAddon = new SearchAddon();
  term.loadAddon(fitAddon);
  term.loadAddon(searchAddon);
  term.open(container);

  // Enable WebGL2 hardware rendering when available; fall back cleanly to DOM
  // rendering on software-rendered WebKitGTK (`SAGITTARIUS_LINUX_GPU=off`) or
  // GPU context loss.
  let webglAddon: WebglAddon | null = null;
  try {
    const addon = new WebglAddon();
    addon.onContextLoss(() => {
      try {
        addon.dispose();
      } catch {
        // Ignore duplicate disposal errors on context loss.
      }
      if (webglAddon === addon) {
        webglAddon = null;
      }
    });
    term.loadAddon(addon);
    webglAddon = addon;
  } catch {
    webglAddon = null;
  }

  term.attachCustomKeyEventHandler((ev: KeyboardEvent): boolean => {
    if (ev.type !== "keydown") return true;

    const sk = {
      key: ev.key,
      code: ev.code,
      metaKey: ev.metaKey,
      ctrlKey: ev.ctrlKey,
      altKey: ev.altKey,
      shiftKey: ev.shiftKey,
      altGraph: ev.getModifierState("AltGraph"),
    };
    if (isTerminalFindShortcut(sk, cb.isMac)) {
      ev.preventDefault();
      cb.onToggleFind();
      return false;
    }
    if (isTerminalEscapeShortcut(sk, cb.isMac)) {
      return false;
    }

    // macOS Cmd+C copies selection when non-empty; Cmd+V lets native paste run.
    if (cb.isMac && ev.metaKey && !ev.ctrlKey && !ev.altKey && !ev.shiftKey) {
      const k = ev.key.toLowerCase();
      if (k === "c" && term.hasSelection()) {
        const sel = term.getSelection();
        if (sel) {
          void navigator.clipboard?.writeText(sel).catch(() => {});
          term.clearSelection();
        }
        ev.preventDefault();
        return false;
      }
      if (k === "v") {
        return false;
      }
    }

    // Linux/Windows: Ctrl+Shift+C or Ctrl+C-with-selection copies; Ctrl+Shift+V pastes.
    if (!cb.isMac && ev.ctrlKey && !ev.metaKey && !ev.altKey) {
      const k = ev.key.toLowerCase();
      if (k === "c" && (ev.shiftKey || term.hasSelection())) {
        const sel = term.getSelection();
        if (sel) {
          void navigator.clipboard?.writeText(sel).catch(() => {});
          term.clearSelection();
        }
        ev.preventDefault();
        return false;
      }
      if (k === "v" && ev.shiftKey) {
        ev.preventDefault();
        void navigator.clipboard
          ?.readText()
          .then((txt) => {
            if (txt) term.paste(txt);
          })
          .catch(() => {});
        return false;
      }
    }
    return true;
  });

  const dataDisp = term.onData((data) => {
    cb.onData(data);
  });

  let lastRows = term.rows;
  let lastCols = term.cols;
  let fitRaf: number | null = null;
  let disposed = false;

  const runFit = (): { rows: number; cols: number } | null => {
    if (disposed || container.clientWidth < 40 || container.clientHeight < 30) {
      return null;
    }
    try {
      fitAddon.fit();
    } catch {
      return null;
    }
    if (term.rows !== lastRows || term.cols !== lastCols) {
      lastRows = term.rows;
      lastCols = term.cols;
      cb.onResize(term.rows, term.cols);
    }
    return { rows: term.rows, cols: term.cols };
  };

  const scheduleFit = (): void => {
    if (disposed || fitRaf !== null) return;
    fitRaf = requestAnimationFrame(() => {
      fitRaf = null;
      runFit();
    });
  };

  const ro = new ResizeObserver(() => {
    scheduleFit();
  });
  ro.observe(container);
  scheduleFit();

  return {
    write(bytes: Uint8Array, onWritten?: () => void): void {
      if (disposed) {
        return;
      }
      if (bytes.byteLength === 0) {
        onWritten?.();
        return;
      }
      term.write(bytes, onWritten);
    },
    clear(): void {
      if (!disposed) term.clear();
    },
    reset(): void {
      if (!disposed) term.reset();
    },
    focus(): void {
      if (!disposed) term.focus();
    },
    fit(): { rows: number; cols: number } | null {
      return runFit();
    },
    findNext(query: string, opts?: { caseSensitive?: boolean; regex?: boolean }): boolean {
      if (disposed || !query) return false;
      return searchAddon.findNext(query, opts);
    },
    findPrevious(query: string, opts?: { caseSensitive?: boolean; regex?: boolean }): boolean {
      if (disposed || !query) return false;
      return searchAddon.findPrevious(query, opts);
    },
    clearSearch(): void {
      if (!disposed) searchAddon.clearDecorations();
    },
    syncThemeAndFont(): void {
      if (disposed) return;
      term.options.theme = resolveTerminalTheme();
      const nextSize = resolveTerminalFontSize();
      if (term.options.fontSize !== nextSize) {
        term.options.fontSize = nextSize;
      }
      scheduleFit();
    },
    dimensions(): { rows: number; cols: number } {
      return { rows: term.rows, cols: term.cols };
    },
    dispose(): void {
      if (disposed) return;
      disposed = true;
      if (fitRaf !== null) {
        cancelAnimationFrame(fitRaf);
        fitRaf = null;
      }
      ro.disconnect();
      dataDisp.dispose();
      try {
        webglAddon?.dispose();
      } catch {
        // Ignore disposal error if context already lost.
      }
      webglAddon = null;
      term.dispose();
    },
  };
}
