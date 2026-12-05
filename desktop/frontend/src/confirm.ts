// Promise-based confirmation modal. WKWebView ignores window.confirm unless
// the host installs a UI delegate, so destructive actions (undo, delete)
// confirm through this <dialog> instead.

import { btn, el } from "./dom.ts";

/** Options for a confirmation prompt. */
export interface ConfirmOptions {
  title: string;
  body: string;
  confirmLabel: string;
  /** Styles the confirm button as destructive. */
  danger?: boolean;
}

/**
 * Shows a modal and resolves true only when the user presses the confirm
 * button. Esc, the Cancel button, and closing the dialog all resolve false,
 * so callers fail safe.
 */
export function confirmAction(opts: ConfirmOptions): Promise<boolean> {
  return new Promise((resolve) => {
    let confirmed = false;
    const confirmBtn = btn(
      opts.confirmLabel,
      opts.danger ? "btn btn-sm btn-danger" : "btn btn-sm btn-primary",
      () => {
        confirmed = true;
        dialog.close();
      },
    );
    const cancelBtn = btn("Cancel", "btn btn-sm btn-outline-secondary", () => {
      dialog.close();
    });
    const dialog = el(
      "dialog",
      {
        className: "sag-dialog sag-confirm-dialog shadow-lg",
        attrs: { "aria-labelledby": "sag-confirm-title", role: "alertdialog" },
      },
      [
        el("div", { className: "px-3 py-3" }, [
          el("h2", { id: "sag-confirm-title", className: "h6 fw-semibold mb-2", text: opts.title }),
          el("p", { className: "small mb-3 pre-wrap", text: opts.body }),
          el("div", { className: "d-flex justify-content-end gap-2" }, [cancelBtn, confirmBtn]),
        ]),
      ],
    );
    dialog.addEventListener("close", () => {
      dialog.remove();
      resolve(confirmed);
    });
    document.body.appendChild(dialog);
    dialog.showModal();
    // Focus Cancel so a reflexive Enter does not run a destructive action.
    cancelBtn.focus();
  });
}
