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

/** One button in a chooseAction prompt. */
export interface ChoiceButton {
  id: string;
  label: string;
  /** Bootstrap button classes; defaults to an outline style. */
  className?: string;
}

/** Options for a multi-choice prompt. */
export interface ChooseOptions {
  title: string;
  body: string;
  /** Buttons shown right of Cancel, in order. */
  choices: ChoiceButton[];
}

const DEFAULT_CHOICE_CLASS = "btn btn-sm btn-outline-light";

/**
 * Shows a modal with Cancel plus the given buttons and resolves the id of the
 * button pressed, or null on Esc, Cancel, or close, so callers fail safe.
 * Cancel takes focus so a reflexive Enter never picks an action.
 */
export function chooseAction(opts: ChooseOptions): Promise<string | null> {
  return new Promise((resolve) => {
    let chosen: string | null = null;
    const choiceBtns = opts.choices.map((c) =>
      btn(c.label, c.className ?? DEFAULT_CHOICE_CLASS, () => {
        chosen = c.id;
        dialog.close();
      }),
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
          el("div", { className: "d-flex justify-content-end gap-2 flex-wrap" }, [
            cancelBtn,
            ...choiceBtns,
          ]),
        ]),
      ],
    );
    dialog.addEventListener("close", () => {
      dialog.remove();
      resolve(chosen);
    });
    document.body.appendChild(dialog);
    dialog.showModal();
    cancelBtn.focus();
  });
}

const CONFIRM_CHOICE_ID = "confirm";

/**
 * Shows a modal and resolves true only when the user presses the confirm
 * button. Esc, the Cancel button, and closing the dialog all resolve false,
 * so callers fail safe.
 */
export async function confirmAction(opts: ConfirmOptions): Promise<boolean> {
  const choice = await chooseAction({
    title: opts.title,
    body: opts.body,
    choices: [
      {
        id: CONFIRM_CHOICE_ID,
        label: opts.confirmLabel,
        className: opts.danger ? "btn btn-sm btn-danger" : "btn btn-sm btn-primary",
      },
    ],
  });
  return choice === CONFIRM_CHOICE_ID;
}

/** Options for a single-line text prompt. */
export interface PromptInputOptions {
  title: string;
  label: string;
  initial: string;
  confirmLabel: string;
  /** Maximum accepted length; the input enforces it. */
  maxLength: number;
}

/**
 * Shows a modal with one text input and resolves the trimmed value when the
 * user submits a non-empty string, or null on cancel. Replaces
 * window.prompt, which WKWebView ignores for the same reason as confirm.
 */
export function promptInput(opts: PromptInputOptions): Promise<string | null> {
  return new Promise((resolve) => {
    let result: string | null = null;
    const input = el("input", {
      id: "sag-prompt-input",
      className: "form-control form-control-sm",
      attrs: { type: "text", maxlength: String(opts.maxLength), autocomplete: "off" },
    });
    input.value = opts.initial;
    const okBtn = el("button", {
      className: "btn btn-sm btn-primary",
      text: opts.confirmLabel,
      attrs: { type: "submit" },
    });
    const sync = (): void => {
      okBtn.disabled = input.value.trim() === "";
    };
    input.addEventListener("input", sync);
    sync();
    const cancelBtn = btn("Cancel", "btn btn-sm btn-outline-secondary", () => {
      dialog.close();
    });
    const form = el("form", { className: "px-3 py-3" }, [
      el("h2", { id: "sag-prompt-title", className: "h6 fw-semibold mb-2", text: opts.title }),
      el("label", {
        className: "form-label small text-secondary",
        text: opts.label,
        attrs: { for: "sag-prompt-input" },
      }),
      input,
      el("div", { className: "d-flex justify-content-end gap-2 mt-3" }, [cancelBtn, okBtn]),
    ]);
    form.addEventListener("submit", (ev) => {
      ev.preventDefault();
      const value = input.value.trim();
      if (!value) return;
      result = value;
      dialog.close();
    });
    const dialog = el(
      "dialog",
      {
        className: "sag-dialog sag-confirm-dialog shadow-lg",
        attrs: { "aria-labelledby": "sag-prompt-title" },
      },
      [form],
    );
    dialog.addEventListener("close", () => {
      dialog.remove();
      resolve(result);
    });
    document.body.appendChild(dialog);
    dialog.showModal();
    input.focus();
    input.select();
  });
}
