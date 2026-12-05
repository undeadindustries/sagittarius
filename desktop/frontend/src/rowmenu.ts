// Small anchored action menu for sidebar rows ("⋯" buttons). It is fixed-
// positioned from the anchor's bounding box so the sidebar's overflow clipping
// cannot cut it off, and it dismisses on Escape, outside click, scroll, or
// resize so it never floats detached from the row it belongs to.

import { clearNode, el } from "./dom.ts";

/** One menu entry. */
export interface RowMenuItem {
  label: string;
  /** Styles the entry as destructive. */
  danger?: boolean;
  onSelect: () => void;
}

/** Gap in pixels between the anchor and the menu. */
const MENU_ANCHOR_GAP_PX = 4;

/** Minimum distance in pixels kept between the menu and the viewport edge. */
const MENU_VIEWPORT_MARGIN_PX = 8;

let closeActive: (() => void) | null = null;

/** Closes the open row menu, if any. */
export function closeRowMenu(): void {
  closeActive?.();
}

/**
 * Opens a menu under anchor. Only one row menu exists at a time; opening a
 * second closes the first. Focus moves to the first item and returns to the
 * anchor on close so keyboard users keep their place.
 */
export function openRowMenu(anchor: HTMLElement, items: readonly RowMenuItem[]): void {
  closeRowMenu();
  if (items.length === 0) return;

  const menu = el("div", { className: "sag-row-menu", attrs: { role: "menu" } });
  const buttons: HTMLButtonElement[] = [];
  for (const item of items) {
    const b = el("button", {
      className: item.danger ? "sag-row-menu-item sag-row-menu-danger" : "sag-row-menu-item",
      text: item.label,
      attrs: { type: "button", role: "menuitem", tabindex: "-1" },
    });
    b.addEventListener("click", (ev) => {
      ev.stopPropagation();
      close();
      item.onSelect();
    });
    buttons.push(b);
    menu.appendChild(b);
  }

  const onKey = (ev: KeyboardEvent): void => {
    const idx = buttons.indexOf(document.activeElement as HTMLButtonElement);
    if (ev.key === "Escape") {
      ev.preventDefault();
      close();
      anchor.focus();
    } else if (ev.key === "ArrowDown") {
      ev.preventDefault();
      buttons[(idx + 1) % buttons.length]?.focus();
    } else if (ev.key === "ArrowUp") {
      ev.preventDefault();
      buttons[(idx - 1 + buttons.length) % buttons.length]?.focus();
    } else if (ev.key === "Tab") {
      close();
    }
  };
  const onPointer = (ev: MouseEvent): void => {
    if (!menu.contains(ev.target as Node) && ev.target !== anchor) close();
  };
  const onViewportChange = (): void => close();

  function close(): void {
    if (closeActive !== close) return;
    closeActive = null;
    document.removeEventListener("keydown", onKey, true);
    document.removeEventListener("mousedown", onPointer, true);
    window.removeEventListener("scroll", onViewportChange, true);
    window.removeEventListener("resize", onViewportChange);
    anchor.setAttribute("aria-expanded", "false");
    clearNode(menu);
    menu.remove();
  }
  closeActive = close;

  document.body.appendChild(menu);
  const r = anchor.getBoundingClientRect();
  const width = menu.offsetWidth;
  const height = menu.offsetHeight;
  const left = Math.max(
    MENU_VIEWPORT_MARGIN_PX,
    Math.min(r.right - width, window.innerWidth - width - MENU_VIEWPORT_MARGIN_PX),
  );
  const below = r.bottom + MENU_ANCHOR_GAP_PX;
  const top =
    below + height > window.innerHeight - MENU_VIEWPORT_MARGIN_PX
      ? Math.max(MENU_VIEWPORT_MARGIN_PX, r.top - height - MENU_ANCHOR_GAP_PX)
      : below;
  menu.style.left = `${left}px`;
  menu.style.top = `${top}px`;
  anchor.setAttribute("aria-expanded", "true");

  document.addEventListener("keydown", onKey, true);
  document.addEventListener("mousedown", onPointer, true);
  window.addEventListener("scroll", onViewportChange, true);
  window.addEventListener("resize", onViewportChange);
  buttons[0]?.focus();
}
