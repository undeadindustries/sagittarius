/**
 * Keyboard shortcut routing for the desktop workspace. Native menu
 * accelerators and the window keydown listener can both fire for the same
 * key press (WebKit delivers the keydown before or after the menu claims the
 * key equivalent, depending on platform), so every shortcut resolves to a
 * named action and ShortcutDeduper drops the duplicate. DOM-free for tests.
 */

/** Actions shared by the native menu ("menu:action" events) and keydown. */
export type ShortcutAction =
  | "command-palette"
  | "open-settings"
  | "new-session"
  | "new-temp-session"
  | "open-project"
  | "new-workspace"
  | "open-remote-project"
  | "open-remote-hosts"
  | "open-sessions"
  | "open-model-picker"
  | "cycle-reasoning"
  | "toggle-yolo"
  | "toggle-thinking"
  | "mode-agent"
  | "mode-plan"
  | "mode-ask"
  | "mode-debug"
  | "cycle-mode"
  | "next-model"
  | "prev-model"
  | "toggle-theme"
  | "open-bgproc"
  | "request-debug"
  | "zoom-in"
  | "zoom-out"
  | "zoom-reset"
  | "toggle-right-panel"
  | "focus-files"
  | "focus-changes"
  | "focus-terminal"
  | "new-terminal"
  | "quick-open"
  | "file-save"
  | "file:new-untitled"
  | "edit-undo"
  | "edit-redo"
  | "panel-back"
  | "panel-forward"
  | "view:split-editor"
  | "view:split-editor-down"
  | "view:close-editor-group"
  | "view:join-editor-groups"
  | "focus-group-0"
  | "focus-group-1"
  | "focus-group-2"
  | "focus-group-3"
  | "focus-group-4"
  | "focus-group-5"
  | "focus-group-6"
  | "focus-group-7"
  | "focus-group-8";

/** Interaction modes in TUI cycle order (internal/modes.CycleMode). */
export const MODE_CYCLE = ["agent", "plan", "ask", "debug"] as const;

/** Primary+digit physical keys mapped to editor group focus (Cmd/Ctrl+1..9). */
const PRIMARY_DIGIT_GROUPS: Record<string, ShortcutAction> = {
  Digit1: "focus-group-0",
  Digit2: "focus-group-1",
  Digit3: "focus-group-2",
  Digit4: "focus-group-3",
  Digit5: "focus-group-4",
  Digit6: "focus-group-5",
  Digit7: "focus-group-6",
  Digit8: "focus-group-7",
  Digit9: "focus-group-8",
};

/** Alt+digit physical keys mapped to modes, matching TUI Alt+1..4. */
const ALT_DIGIT_MODES: Record<string, ShortcutAction> = {
  Digit1: "mode-agent",
  Digit2: "mode-plan",
  Digit3: "mode-ask",
  Digit4: "mode-debug",
};

/** The KeyboardEvent fields the resolver reads. */
export interface ShortcutKey {
  key: string;
  code: string;
  metaKey: boolean;
  ctrlKey: boolean;
  altKey: boolean;
  shiftKey: boolean;
  /** True when AltGr (international third-level shift) is active. */
  altGraph?: boolean;
}

/**
 * Maps a key press to an action, or null to let it through. "Primary" is Cmd
 * on macOS and Ctrl elsewhere, matching the CmdOrCtrl menu accelerators.
 * TUI-derived bindings (Ctrl+T, Ctrl+/, Ctrl+B, ...) stay on the literal Ctrl
 * key on every platform so terminal muscle memory carries over.
 *
 * Deliberate gaps versus the TUI:
 *  - Shift+Tab is not bound: in a webview it moves keyboard focus, and
 *    hijacking it breaks keyboard accessibility. Ctrl+Shift+M cycles modes.
 *  - Ctrl+Shift+P (previous model) is macOS-only because Linux and Windows use
 *    it for the Providers menu accelerator; Ctrl+Shift+/ works everywhere.
 *  - On macOS, Ctrl+B inside a text field stays Cocoa's "back one character".
 *
 * Physical `code` is used for letter/digit bindings with Alt because macOS
 * Option rewrites `key` (Option+1 types "¡").
 */
export function shortcutAction(
  ev: ShortcutKey,
  isMac: boolean,
  inTextField = false,
): ShortcutAction | null {
  const primary = isMac ? ev.metaKey && !ev.ctrlKey : ev.ctrlKey && !ev.metaKey;
  const key = ev.key.toLowerCase();
  if (primary && !ev.altKey && !ev.shiftKey) {
    if (key === "k") return "command-palette";
    if (key === ",") return "open-settings";
    if (key === "m") return "open-model-picker";
    if (key === "n") return "new-session";
    if (key === "o") return "open-project";
    if (key === "p") return "quick-open";
    if (key === "s") return "file-save";
    if (!inTextField && key === "z") return "edit-undo";
    if (!inTextField && !isMac && key === "y") return "edit-redo";
    if (key === "-" || ev.code === "Minus" || ev.code === "NumpadSubtract") return "zoom-out";
    if (key === "0" || ev.code === "Digit0" || ev.code === "Numpad0") return "zoom-reset";
    if (key === "\\" || ev.code === "Backslash") return "view:split-editor";
    const groupAction =
      PRIMARY_DIGIT_GROUPS[ev.code] ??
      (key >= "1" && key <= "9" ? PRIMARY_DIGIT_GROUPS[`Digit${key}`] : undefined);
    if (groupAction) return groupAction;
  }
  if (primary && !ev.altKey) {
    if (key === "=" || key === "+" || ev.code === "Equal" || ev.code === "NumpadAdd") {
      return "zoom-in";
    }
  }
  if (primary && !ev.altKey && ev.shiftKey) {
    if (!inTextField && (key === "z" || ev.code === "KeyZ")) return "edit-redo";
    if (key === "n" || ev.code === "KeyN") return "new-temp-session";
    if (key === "o" || ev.code === "KeyO") return "open-remote-project";
    if (key === "r" || ev.code === "KeyR") return "open-sessions";
    if (key === "e" || ev.code === "KeyE") return "focus-files";
    if (key === "g" || ev.code === "KeyG") return "focus-changes";
    if (key === "\\" || key === "|" || ev.code === "Backslash") return "view:split-editor-down";
  }
  // Option rewrites `key` on macOS (Option+N types "˜"), so match the code
  // there. On Windows and Linux, AltGr arrives as Ctrl+Alt and types a
  // printable character (for example "ñ" or "ń"); ignore it via AltGraph and
  // by requiring the key to be "n" or a non-printable Dead/Unidentified value.
  if (primary && ev.altKey && !ev.shiftKey && !ev.altGraph && ev.code === "KeyN") {
    if (isMac || key === "n" || ev.key.length > 1) {
      return "file:new-untitled";
    }
  }
  if (primary && ev.altKey && !ev.shiftKey && !ev.altGraph && ev.code === "KeyB") {
    if (isMac || key === "b" || ev.key.length > 1) {
      return "toggle-right-panel";
    }
  }
  const plainAlt = ev.altKey && !ev.metaKey && !ev.ctrlKey && !ev.shiftKey;
  if (plainAlt) {
    if (ev.code === "KeyR") return "cycle-reasoning";
    if (ev.code === "KeyY") return "toggle-yolo";
    if (ev.code === "KeyT") return "toggle-theme";
    const mode = ALT_DIGIT_MODES[ev.code];
    if (mode) return mode;
  }
  const ctrlOnly = ev.ctrlKey && !ev.metaKey && !ev.altKey;
  if (ctrlOnly && !ev.shiftKey) {
    if (!ev.altGraph && ev.code === "Backquote") return "focus-terminal";
    if (ev.code === "KeyT") return "toggle-thinking";
    if (ev.code === "Slash") return "next-model";
    if (ev.code === "KeyB" && !(isMac && inTextField)) return "open-bgproc";
    if (isMac && ev.code === "Minus") return "panel-back";
  }
  if (ctrlOnly && ev.shiftKey) {
    if (!ev.altGraph && ev.code === "Backquote") return "new-terminal";
    if (ev.code === "KeyM") return "cycle-mode";
    if (ev.code === "KeyD") return "request-debug";
    if (ev.code === "Slash") return "prev-model";
    if (ev.code === "KeyP" && isMac) return "prev-model";
    if (isMac && ev.code === "Minus") return "panel-forward";
  }
  if (!isMac && plainAlt) {
    if (ev.code === "ArrowLeft") return "panel-back";
    if (ev.code === "ArrowForward" || ev.code === "ArrowRight") return "panel-forward";
  }
  return null;
}

/** Returns the mode after `current` in TUI cycle order; unknown modes go to agent. */
export function nextMode(current: string): string {
  const idx = MODE_CYCLE.indexOf(current.trim().toLowerCase() as (typeof MODE_CYCLE)[number]);
  return MODE_CYCLE[(idx + 1) % MODE_CYCLE.length] ?? "agent";
}

/** The fields cycleModelTarget reads from a curated model entry. */
export interface CyclableModel {
  providerId: string;
  model: string;
}

/**
 * Picks the curated model `step` places from the active one, wrapping like the
 * TUI's Ctrl+/ (forward) and Ctrl+Shift+P (back). When the active model is not
 * in the list, forward starts at the first entry and back at the last. Returns
 * null for an empty list or when the only entry is already active.
 */
export function cycleModelTarget<T extends CyclableModel>(
  models: readonly T[],
  currentProviderId: string | undefined,
  currentModel: string | undefined,
  step: 1 | -1,
): T | null {
  const n = models.length;
  if (n === 0) return null;
  const idx = models.findIndex(
    (m) => m.providerId === currentProviderId && m.model === currentModel,
  );
  if (idx === -1) return (step > 0 ? models[0] : models[n - 1]) ?? null;
  if (n === 1) return null;
  return models[(((idx + step) % n) + n) % n] ?? null;
}

/** Window inside which a repeat of the same action counts as a duplicate. */
export const SHORTCUT_DEDUPE_MS = 150;

/** Origin of a shortcut trigger, used to collapse menu+keydown echo pairs without dropping rapid repeats. */
export type ShortcutSource = "menu" | "keydown";

/**
 * Drops a cross-source echo (native menu accelerator + webview keydown for one
 * keypress) within SHORTCUT_DEDUPE_MS, while allowing genuine rapid repeats
 * from the same source (e.g. holding or double-tapping Cmd-Z in an editor).
 */
export class ShortcutDeduper {
  private readonly lastRun = new Map<string, { at: number; source: ShortcutSource }>();

  /** Records an action run from `source` without suppressing it. */
  record(action: string, nowMs: number, source: ShortcutSource): void {
    this.lastRun.set(action, { at: nowMs, source });
  }

  /**
   * Returns true and consumes the entry when `action` was recently triggered by
   * `source` within SHORTCUT_DEDUPE_MS. One-shot consumption ensures one menu
   * event suppresses at most one trailing keydown echo.
   */
  consumeRecentFrom(action: string, source: ShortcutSource, nowMs: number): boolean {
    const prev = this.lastRun.get(action);
    if (!prev || prev.source !== source || nowMs - prev.at >= SHORTCUT_DEDUPE_MS) {
      return false;
    }
    this.lastRun.delete(action);
    return true;
  }

  /** Returns true when the action has not run within SHORTCUT_DEDUPE_MS without mutating state. */
  canRunWithoutRecording(action: string, nowMs: number): boolean {
    const prev = this.lastRun.get(action);
    return prev === undefined || nowMs - prev.at >= SHORTCUT_DEDUPE_MS;
  }

  /** Returns true when the action should run now and records the time and source. */
  shouldRun(action: string, nowMs: number, source: ShortcutSource = "menu"): boolean {
    const prev = this.lastRun.get(action);
    if (prev !== undefined && nowMs - prev.at < SHORTCUT_DEDUPE_MS) {
      const isEditUndoRedo = action === "edit-undo" || action === "edit-redo";
      if (prev.source !== source || !isEditUndoRedo) {
        return false;
      }
    }
    this.lastRun.set(action, { at: nowMs, source });
    return true;
  }
}

/**
 * Formats a primary-modifier shortcut for labels: "⌘K" on macOS, "Ctrl+K"
 * on Linux and Windows.
 */
export function primaryShortcutLabel(key: string, isMac: boolean): string {
  return isMac ? `⌘${key}` : `Ctrl+${key}`;
}

/** Reports whether the GUI itself runs on macOS (not the daemon host). */
export function clientIsMac(userAgent: string): boolean {
  return /Mac|iPhone|iPad/.test(userAgent);
}
