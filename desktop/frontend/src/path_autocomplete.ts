/**
 * Folder-path autocomplete for the workspace dialogs. Typing in a path input
 * lists the parent directory (locally through ListLocalDirs, or over SSH
 * through remote/browse) and offers matching sub-folders in a dropdown.
 *
 * The pure helpers at the top are DOM-free so node tests can cover the
 * parsing and ranking rules; attachPathAutocomplete wires them to an input.
 */
import type { RemoteBrowseResult, RemoteDirEntry } from "./types.ts";

/** Most suggestions shown at once; the menu scrolls, but more is noise. */
export const MAX_DIR_SUGGESTIONS = 50;
/** Local listings are a cheap syscall, so react almost per keystroke. */
export const LOCAL_DEBOUNCE_MS = 40;
/** SSH listings cost a round trip; wait for a short typing pause. */
export const REMOTE_DEBOUNCE_MS = 140;
/** How long a directory listing is reused before it is fetched again. */
const LISTING_CACHE_TTL_MS = 30_000;
/** Delay before closing on blur so a click on a suggestion still lands. */
const BLUR_CLOSE_DELAY_MS = 120;

/** The directory part to list and the partial name typed after it. */
export interface PathCompletionParts {
  dir: string;
  prefix: string;
}

/**
 * Splits a typed path into the directory to list and the partial child name.
 * Returns null when the value cannot be completed: relative paths would
 * resolve against an unknown working directory, so only absolute, "~", and
 * Windows drive paths are completable. "\\" counts as a separator only when
 * `windows` is set, because it is a legal filename character on POSIX.
 */
export function splitPathForCompletion(
  value: string,
  windows = false,
): PathCompletionParts | null {
  if (value === "~") return { dir: "~/", prefix: "" };
  const idx = windows
    ? Math.max(value.lastIndexOf("/"), value.lastIndexOf("\\"))
    : value.lastIndexOf("/");
  if (idx < 0) return null;
  const dir = value.slice(0, idx + 1);
  if (!isCompletableDir(dir, windows)) return null;
  return { dir, prefix: value.slice(idx + 1) };
}

/** Reports whether dir is rooted (absolute, home-relative, or a drive). */
function isCompletableDir(dir: string, windows: boolean): boolean {
  if (dir.startsWith("/") || dir.startsWith("~/")) return true;
  if (!windows) return false;
  return dir.startsWith("~\\") || dir.startsWith("\\\\") || /^[A-Za-z]:[\\/]/.test(dir);
}

/**
 * Picks the folders worth suggesting for `prefix`. Dot-folders stay hidden
 * unless the user starts typing a dot (the same rule shells use), names that
 * start with the prefix rank ahead of names that merely contain it, and the
 * listing's own order (folders already sorted by name) is kept inside each
 * group. Matching is case-insensitive because macOS and Windows filesystems
 * usually are.
 */
export function filterDirSuggestions(
  entries: readonly RemoteDirEntry[],
  prefix: string,
  limit = MAX_DIR_SUGGESTIONS,
): RemoteDirEntry[] {
  const needle = prefix.toLowerCase();
  const showHidden = prefix.startsWith(".");
  const starts: RemoteDirEntry[] = [];
  const contains: RemoteDirEntry[] = [];
  for (const e of entries) {
    if (!e.isDir) continue;
    if (!showHidden && e.name.startsWith(".")) continue;
    const name = e.name.toLowerCase();
    if (name.startsWith(needle)) starts.push(e);
    else if (needle !== "" && name.includes(needle)) contains.push(e);
  }
  return starts.concat(contains).slice(0, limit);
}

/**
 * Builds the input value after choosing a suggestion. The trailing separator
 * lets the next keystroke (or the automatic refresh) list that folder's own
 * children, so drilling down never needs a manual "/".
 */
export function applyDirSuggestion(dir: string, name: string, separator = "/"): string {
  return `${dir}${name}${separator}`;
}

/**
 * Replaces a leading "~" with `home` so the value handed to project/create
 * is absolute; the daemon does not expand "~". Other values pass through.
 */
export function expandLeadingTilde(value: string, home: string, separator = "/"): string {
  if (!home) return value;
  const base = home.endsWith("/") || home.endsWith("\\") ? home.slice(0, -1) : home;
  if (value === "~") return base;
  if (value.startsWith("~/") || (separator === "\\" && value.startsWith("~\\"))) {
    return `${base}${separator}${value.slice(2)}`;
  }
  return value;
}

/** Where suggestions come from; swapped when the target host changes. */
export interface PathSource {
  /** Cache namespace, e.g. "local" or the SSH host id. */
  key: string;
  listDirs: (dir: string) => Promise<RemoteBrowseResult>;
  separator: string;
  windows: boolean;
  debounceMs: number;
}

/** Handle returned by attachPathAutocomplete. */
export interface PathAutocomplete {
  /**
   * The positioned container now holding the input. Callers place this in
   * their layout instead of the bare input, which lives inside it.
   */
  wrapper: HTMLElement;
  /** Switches the listing backend (for example after the host select changes). */
  setSource(source: PathSource): void;
  /** Home directory from the most recent listing of the current source, if any. */
  home(): string;
  /** Home directory only when it belongs to `sourceKey`, avoiding cross-host races. */
  homeFor(sourceKey: string): string;
  close(): void;
}

interface CachedListing {
  at: number;
  result: Promise<RemoteBrowseResult>;
}

let menuIdSeq = 0;

/**
 * Wraps `input` in a positioned container and attaches a listbox dropdown.
 * Arrow keys move the highlight, Tab or Enter accepts it (Tab with no
 * highlight takes the first match), and Escape closes only the dropdown:
 * the handler stops propagation so the surrounding <dialog> stays open.
 */
export function attachPathAutocomplete(
  input: HTMLInputElement,
  initial: PathSource,
): PathAutocomplete {
  let source = initial;
  const cache = new Map<string, CachedListing>();
  let seq = 0;
  let timer: ReturnType<typeof setTimeout> | undefined;
  let items: RemoteDirEntry[] = [];
  let active = -1;
  let current: PathCompletionParts | null = null;
  let lastHome = "";
  let lastHomeKey = "";

  const menuId = `sag-path-suggest-${++menuIdSeq}`;
  const wrap = document.createElement("div");
  wrap.className = "sag-path-suggest-wrap";
  if (input.parentNode) input.replaceWith(wrap);
  wrap.appendChild(input);
  const menu = document.createElement("ul");
  menu.className = "sag-path-suggest-menu";
  menu.id = menuId;
  menu.setAttribute("role", "listbox");
  menu.hidden = true;
  wrap.appendChild(menu);

  input.setAttribute("role", "combobox");
  input.setAttribute("aria-autocomplete", "list");
  input.setAttribute("aria-controls", menuId);
  input.setAttribute("aria-expanded", "false");
  input.autocomplete = "off";
  input.spellcheck = false;

  const listing = (dir: string): Promise<RemoteBrowseResult> => {
    const k = `${source.key}\u0000${dir}`;
    const hit = cache.get(k);
    const now = Date.now();
    if (hit && now - hit.at < LISTING_CACHE_TTL_MS) return hit.result;
    const result = source.listDirs(dir);
    cache.set(k, { at: now, result });
    // A failed listing (typo, permission denied) must not stick in the cache.
    result.catch(() => cache.delete(k));
    return result;
  };

  const close = (): void => {
    menu.hidden = true;
    items = [];
    active = -1;
    input.setAttribute("aria-expanded", "false");
    input.removeAttribute("aria-activedescendant");
  };

  const render = (): void => {
    while (menu.firstChild) menu.removeChild(menu.firstChild);
    if (items.length === 0) {
      close();
      return;
    }
    items.forEach((entry, i) => {
      const li = document.createElement("li");
      li.className = "sag-path-suggest-item" + (i === active ? " active" : "");
      li.id = `${menuId}-${i}`;
      li.setAttribute("role", "option");
      li.setAttribute("aria-selected", i === active ? "true" : "false");
      li.textContent = `${entry.name}${source.separator}`;
      // mousedown (not click) so the input never loses focus mid-pick.
      li.addEventListener("mousedown", (ev) => {
        ev.preventDefault();
        accept(i);
      });
      menu.appendChild(li);
    });
    menu.hidden = false;
    input.setAttribute("aria-expanded", "true");
    if (active >= 0) {
      input.setAttribute("aria-activedescendant", `${menuId}-${active}`);
      menu.children[active]?.scrollIntoView({ block: "nearest" });
    } else {
      input.removeAttribute("aria-activedescendant");
    }
  };

  const refresh = async (): Promise<void> => {
    const mine = ++seq;
    const mineKey = source.key;
    const parts = splitPathForCompletion(input.value, source.windows);
    if (!parts) {
      close();
      return;
    }
    try {
      const res = await listing(parts.dir);
      if (mine !== seq) return; // a newer keystroke or host switch superseded this listing
      if (res.home) {
        lastHome = res.home;
        lastHomeKey = mineKey;
      }
      current = parts;
      items = filterDirSuggestions(res.entries ?? [], parts.prefix);
      // Hide the menu when the only match is exactly what is already typed.
      if (items.length === 1 && items[0]?.name === parts.prefix) items = [];
      active = -1;
      render();
    } catch {
      // Unlistable folder (missing, no permission, SSH down): no suggestions.
      if (mine === seq) close();
    }
  };

  const schedule = (): void => {
    if (timer !== undefined) clearTimeout(timer);
    timer = setTimeout(() => {
      timer = undefined;
      void refresh();
    }, source.debounceMs);
  };

  const accept = (i: number): void => {
    const entry = items[i];
    if (!entry || !current) return;
    input.value = applyDirSuggestion(current.dir, entry.name, source.separator);
    close();
    input.focus();
    // Fire input so dialog state syncs and the new folder's children load.
    input.dispatchEvent(new Event("input", { bubbles: true }));
  };

  input.addEventListener("input", schedule);
  input.addEventListener("blur", () => {
    setTimeout(() => {
      if (document.activeElement !== input) close();
    }, BLUR_CLOSE_DELAY_MS);
  });
  input.addEventListener("keydown", (ev) => {
    const open = !menu.hidden && items.length > 0;
    if (ev.key === "ArrowDown") {
      ev.preventDefault();
      if (!open) {
        void refresh();
        return;
      }
      active = (active + 1) % items.length;
      render();
      return;
    }
    if (!open) return;
    if (ev.key === "ArrowUp") {
      ev.preventDefault();
      active = active <= 0 ? items.length - 1 : active - 1;
      render();
    } else if (ev.key === "Tab" && !ev.shiftKey) {
      ev.preventDefault();
      accept(active >= 0 ? active : 0);
    } else if (ev.key === "Enter" && active >= 0) {
      // Without a highlight Enter falls through and submits the dialog.
      ev.preventDefault();
      ev.stopPropagation();
      accept(active);
    } else if (ev.key === "Escape") {
      ev.preventDefault();
      ev.stopPropagation();
      close();
    }
  });

  // Warm the listing for whatever is prefilled so the first keystroke is instant.
  const warm = (): void => {
    const mine = seq;
    const mineKey = source.key;
    const parts = splitPathForCompletion(input.value, source.windows);
    if (parts) {
      listing(parts.dir).then(
        (res) => {
          if (mine === seq && res.home) {
            lastHome = res.home;
            lastHomeKey = mineKey;
          }
        },
        () => undefined,
      );
    }
  };
  warm();

  return {
    wrapper: wrap,
    setSource(next: PathSource): void {
      source = next;
      seq++; // drop any listing still in flight for the old host
      lastHome = "";
      lastHomeKey = "";
      close();
      warm();
    },
    home: () => lastHome,
    homeFor: (sourceKey: string) => (lastHomeKey === sourceKey ? lastHome : ""),
    close,
  };
}
