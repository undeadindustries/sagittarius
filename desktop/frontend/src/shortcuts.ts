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
  | "open-project"
  | "cycle-reasoning"
  | "toggle-yolo"
  | "toggle-thinking";

/** The KeyboardEvent fields the resolver reads. */
export interface ShortcutKey {
  key: string;
  code: string;
  metaKey: boolean;
  ctrlKey: boolean;
  altKey: boolean;
  shiftKey: boolean;
}

/**
 * Maps a key press to an action, or null to let it through. "Primary" is Cmd
 * on macOS and Ctrl elsewhere, matching the CmdOrCtrl menu accelerators;
 * Ctrl+T stays Ctrl on every platform to match the TUI binding.
 */
export function shortcutAction(ev: ShortcutKey, isMac: boolean): ShortcutAction | null {
  const primary = isMac ? ev.metaKey && !ev.ctrlKey : ev.ctrlKey && !ev.metaKey;
  const key = ev.key.toLowerCase();
  if (primary && !ev.altKey && !ev.shiftKey) {
    if (key === "k") return "command-palette";
    if (key === ",") return "open-settings";
    if (key === "n") return "new-session";
    if (key === "o") return "open-project";
  }
  const plainAlt = ev.altKey && !ev.metaKey && !ev.ctrlKey && !ev.shiftKey;
  if (plainAlt && ev.code === "KeyR") return "cycle-reasoning";
  if (plainAlt && ev.code === "KeyY") return "toggle-yolo";
  if (ev.ctrlKey && !ev.metaKey && !ev.altKey && !ev.shiftKey && ev.code === "KeyT") {
    return "toggle-thinking";
  }
  return null;
}

/** Window inside which a repeat of the same action counts as a duplicate. */
export const SHORTCUT_DEDUPE_MS = 150;

/**
 * Drops an action that repeats within SHORTCUT_DEDUPE_MS, so a menu
 * accelerator and the keydown listener firing for one press run it once.
 * Toggles (yolo, thinking) would otherwise flip twice and look broken.
 */
export class ShortcutDeduper {
  private readonly lastRun = new Map<string, number>();

  /** Returns true when the action should run now and records the time. */
  shouldRun(action: string, nowMs: number): boolean {
    const prev = this.lastRun.get(action);
    if (prev !== undefined && nowMs - prev < SHORTCUT_DEDUPE_MS) return false;
    this.lastRun.set(action, nowMs);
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
