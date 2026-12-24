// Safe DOM construction helpers. Every text insertion uses textContent or Text
// nodes — never innerHTML — so untrusted model/tool output cannot inject HTML
// or scripts into the WebView.

export interface ElementProps {
  className?: string;
  id?: string;
  text?: string;
  title?: string;
  attrs?: Record<string, string>;
}

const NON_TEXT_INPUT_TYPES = new Set([
  "checkbox",
  "radio",
  "file",
  "hidden",
  "range",
  "color",
  "button",
  "submit",
  "reset",
  "image",
]);

function applyLiteralTextDefaults(
  tag: string,
  node: HTMLElement,
  attrs?: Record<string, string>,
): void {
  if (tag === "input") {
    const inputType = (attrs?.type ?? "text").trim().toLowerCase();
    if (!NON_TEXT_INPUT_TYPES.has(inputType)) {
      node.setAttribute("autocapitalize", "none");
      node.setAttribute("autocorrect", "off");
      node.setAttribute("spellcheck", "false");
    }
    return;
  }
  if (tag === "textarea") {
    node.setAttribute("autocapitalize", "none");
    node.setAttribute("autocorrect", "off");
  }
}

export function el<K extends keyof HTMLElementTagNameMap>(
  tag: K,
  props?: ElementProps,
  children?: readonly (Node | string)[],
): HTMLElementTagNameMap[K] {
  const node = document.createElement(tag);
  applyLiteralTextDefaults(tag, node, props?.attrs);
  if (props) {
    if (props.className) node.className = props.className;
    if (props.id) node.id = props.id;
    if (props.text !== undefined) node.textContent = props.text;
    if (props.title) node.title = props.title;
    if (props.attrs) {
      for (const [k, v] of Object.entries(props.attrs)) {
        node.setAttribute(k, v);
      }
    }
  }
  if (children) {
    for (const child of children) {
      if (typeof child === "string") {
        node.appendChild(document.createTextNode(child));
      } else {
        node.appendChild(child);
      }
    }
  }
  return node;
}

export function btn(
  label: string,
  className: string,
  onClick: (ev: MouseEvent) => void,
  attrs?: Record<string, string>,
): HTMLButtonElement {
  const b = el("button", {
    className,
    text: label,
    attrs: { type: "button", ...(attrs ?? {}) },
  });
  b.addEventListener("click", onClick);
  return b;
}

/**
 * Binds an urgent action button (such as Stop / Cancel) so primary mouse-down
 * fires immediately in WebKit (`WKWebView`) without waiting for `mouseup`.
 * In `WKWebView`, synthesized `click` events are silently dropped whenever
 * streaming output, footer metrics, or input blur shifts layout by even a few
 * pixels between `mousedown` and `mouseup`. Keyboard activation (`Space` /
 * `Enter`) and programmatic `.click()` calls continue to work via `click`
 * while the trailing `click` from an already-handled `mousedown` is suppressed.
 */
export function bindImmediatePress(
  button: HTMLButtonElement,
  onPress: (ev: MouseEvent) => void,
): void {
  let suppressNextPointerClick = false;
  const clearSuppression = (): void => {
    suppressNextPointerClick = false;
  };
  button.addEventListener("mousedown", (ev) => {
    if ((ev.button ?? 0) !== 0 || button.disabled) {
      return;
    }
    ev.preventDefault?.();
    ev.stopPropagation?.();
    suppressNextPointerClick = true;
    if (typeof window !== "undefined") {
      window.addEventListener("blur", clearSuppression, { once: true });
      window.addEventListener(
        "mouseup",
        (upEv) => {
          if (upEv.target !== button && !button.contains(upEv.target as Node | null)) {
            suppressNextPointerClick = false;
          }
        },
        { once: true, capture: true },
      );
    }
    onPress(ev);
  });
  button.addEventListener("click", (ev) => {
    if (button.disabled) {
      return;
    }
    // Keyboard activation reports detail === 0; only suppress pointer clicks
    // whose preceding mousedown already invoked onPress.
    if ((ev.detail ?? 0) > 0 && suppressNextPointerClick) {
      suppressNextPointerClick = false;
      ev.preventDefault?.();
      ev.stopPropagation?.();
      return;
    }
    suppressNextPointerClick = false;
    onPress(ev);
  });
}

export function clearNode(node: Element): void {
  while (node.firstChild) {
    node.removeChild(node.firstChild);
  }
}

/**
 * Sets `node.textContent` only when it differs from `text`. Assigning the same
 * string unconditionally detaches the existing child `Text` node and inserts a
 * new one per the DOM spec, which causes WebKit (`WKWebView`) to drop `click`
 * events if the `Text` node hit by `mousedown` is replaced before `mouseup`
 * (for example, by an 80 ms spinner interval or streaming render).
 */
export function setTextIfChanged(node: Node, text: string): void {
  if (node.textContent !== text) {
    node.textContent = text;
  }
}

export function formatError(err: unknown): string {
  if (err instanceof Error) {
    return err.message;
  }
  if (typeof err === "string") {
    return err;
  }
  try {
    return JSON.stringify(err);
  } catch {
    return String(err);
  }
}

export function shortPath(fullPath: string): string {
  const parts = fullPath.replace(/\/+$/, "").split("/");
  const last = parts[parts.length - 1];
  return last && last.length > 0 ? last : fullPath;
}

/**
 * Reports whether a keyboard event is part of an active IME composition
 * session. Checks both the standard `isComposing` flag and legacy `keyCode 229`
 * because macOS WKWebView can report `keyCode === 229` on Enter/Escape when
 * confirming or cancelling CJK candidates.
 */
export function isIMEComposing(ev: Pick<KeyboardEvent, "isComposing" | "keyCode">): boolean {
  return Boolean(ev.isComposing) || ev.keyCode === 229;
}
