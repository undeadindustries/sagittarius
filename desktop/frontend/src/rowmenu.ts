// Small anchored action menu for sidebar rows ("⋯" buttons). It is fixed-
// positioned from the anchor's bounding box so the sidebar's overflow clipping
// cannot cut it off, and it dismisses on Escape, outside click, scroll, or
// resize so it never floats detached from the row it belongs to.

import { clearNode, el } from "./dom.ts";

/** One menu entry. */
export interface RowMenuItem {
  label: string;
  /** Optional keyboard shortcut hint rendered at the trailing edge. */
  shortcut?: string | undefined;
  /** Inserts a visual group divider immediately above this item. */
  separatorBefore?: boolean | undefined;
  /** Disables clicking/activating this item. */
  disabled?: boolean | undefined;
  /** Styles the entry as destructive. */
  danger?: boolean | undefined;
  onSelect: () => void;
}

/** Gap in pixels between the anchor and the menu. */
const MENU_ANCHOR_GAP_PX = 4;

/** Minimum distance in pixels kept between the menu and the viewport edge. */
const MENU_VIEWPORT_MARGIN_PX = 8;

let closeActive: (() => void) | null = null;

/** Viewport point (clientX/clientY) where a context menu was requested. */
export interface RowMenuPosition {
  x: number;
  y: number;
}

/** Viewport size used to clamp a menu so it never spills off screen. */
export interface ViewportSize {
  width: number;
  height: number;
}

/**
 * Places a menu of the given size at a cursor point, flipping left or up when
 * it would overflow, and clamping to the viewport margin. Pure so the
 * right-click placement can be unit tested without a DOM.
 */
export function menuPositionAtPoint(
  pos: RowMenuPosition,
  menu: ViewportSize,
  viewport: ViewportSize,
): RowMenuPosition {
  const maxLeft = viewport.width - menu.width - MENU_VIEWPORT_MARGIN_PX;
  const maxTop = viewport.height - menu.height - MENU_VIEWPORT_MARGIN_PX;
  const left = pos.x > maxLeft ? pos.x - menu.width : pos.x;
  const top = pos.y > maxTop ? pos.y - menu.height : pos.y;
  return {
    x: Math.max(MENU_VIEWPORT_MARGIN_PX, Math.min(left, maxLeft)),
    y: Math.max(MENU_VIEWPORT_MARGIN_PX, Math.min(top, maxTop)),
  };
}

/** Closes the open row menu, if any. */
export function closeRowMenu(): void {
  closeActive?.();
}

/**
 * Opens a menu under anchor, or at pos when given (right-click). Only one row
 * menu exists at a time; opening a second closes the first. Focus moves to the
 * first item and returns to the anchor on close so keyboard users keep their
 * place.
 */
export function openRowMenu(
  anchor: HTMLElement,
  items: readonly RowMenuItem[],
  pos?: RowMenuPosition,
): void {
  closeRowMenu();
  if (items.length === 0) return;

  const menu = el("div", { className: "sag-row-menu", attrs: { role: "menu" } });
  const buttons: HTMLButtonElement[] = [];
  for (const item of items) {
    if (item.separatorBefore && menu.childNodes.length > 0) {
      menu.appendChild(el("div", { className: "sag-row-menu-sep", attrs: { role: "separator" } }));
    }
    const labelSpan = el("span", { className: "sag-row-menu-label", text: item.label });
    const children: HTMLElement[] = [labelSpan];
    if (item.shortcut) {
      children.push(el("span", { className: "sag-row-menu-shortcut", text: item.shortcut }));
    }
    const b = el(
      "button",
      {
        className: [
          "sag-row-menu-item",
          item.danger ? "sag-row-menu-danger" : "",
          item.disabled ? "is-disabled" : "",
        ]
          .filter(Boolean)
          .join(" "),
        attrs: {
          type: "button",
          role: "menuitem",
          tabindex: "-1",
          ...(item.disabled ? { "aria-disabled": "true" } : {}),
        },
      },
      children,
    );
    b.disabled = Boolean(item.disabled);
    b.addEventListener("click", (ev) => {
      ev.stopPropagation();
      if (item.disabled) return;
      close();
      item.onSelect();
    });
    if (!item.disabled) {
      buttons.push(b);
    }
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
  const width = menu.offsetWidth;
  const height = menu.offsetHeight;
  let left: number;
  let top: number;
  if (pos) {
    const at = menuPositionAtPoint(
      pos,
      { width, height },
      { width: window.innerWidth, height: window.innerHeight },
    );
    left = at.x;
    top = at.y;
  } else {
    const r = anchor.getBoundingClientRect();
    left = Math.max(
      MENU_VIEWPORT_MARGIN_PX,
      Math.min(r.right - width, window.innerWidth - width - MENU_VIEWPORT_MARGIN_PX),
    );
    const below = r.bottom + MENU_ANCHOR_GAP_PX;
    top =
      below + height > window.innerHeight - MENU_VIEWPORT_MARGIN_PX
        ? Math.max(MENU_VIEWPORT_MARGIN_PX, r.top - height - MENU_ANCHOR_GAP_PX)
        : below;
  }
  menu.style.left = `${left}px`;
  menu.style.top = `${top}px`;
  anchor.setAttribute("aria-expanded", "true");

  document.addEventListener("keydown", onKey, true);
  document.addEventListener("mousedown", onPointer, true);
  window.addEventListener("scroll", onViewportChange, true);
  window.addEventListener("resize", onViewportChange);
  buttons[0]?.focus();
}
