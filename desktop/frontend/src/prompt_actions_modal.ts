// Accessible native <dialog> confirmation modals for Fork from Turn and
// Rewind to Turn (with optional best-effort snapshot file undo checkbox).

import { btn, el } from "./dom.ts";

export interface ForkConfirmOptions {
  turn: number;
  preview: string;
}

/**
 * Prompts the user to confirm forking the conversation up through `turn`.
 * Resolves true on confirm, false on cancel / Esc / backdrop click.
 */
export function confirmForkFromTurnModal(opts: ForkConfirmOptions): Promise<boolean> {
  return new Promise((resolve) => {
    const dlg = el("dialog", {
      className: "sag-dialog-confirm shadow-lg",
      attrs: { "aria-labelledby": "sag-fork-turn-title" },
    });

    let settled = false;
    const finish = (ok: boolean): void => {
      if (settled) return;
      settled = true;
      dlg.close();
      dlg.remove();
      resolve(ok);
    };

    const cancelBtn = btn("Cancel", "btn btn-sm btn-outline-secondary", () => finish(false));
    const confirmBtn = btn("Fork Conversation", "btn btn-sm btn-primary", () => finish(true));

    dlg.append(
      el("h3", {
        id: "sag-fork-turn-title",
        className: "h6 fw-semibold mb-2",
        text: `Fork conversation from Turn #${opts.turn}?`,
      }),
      el("p", {
        className: "small text-secondary mb-2",
        text: `Creates a new chat containing this conversation up through Turn #${opts.turn}'s response so you can explore a different direction without modifying your current chat.`,
      }),
      el("div", {
        className: "sag-prompt-confirm-preview small mb-3",
        text: opts.preview,
      }),
      el("div", { className: "d-flex justify-content-end gap-2" }, [cancelBtn, confirmBtn]),
    );

    dlg.addEventListener("cancel", (ev) => {
      ev.preventDefault();
      finish(false);
    });
    dlg.addEventListener("click", (ev) => {
      if (ev.target === dlg) finish(false);
    });

    document.body.appendChild(dlg);
    dlg.showModal();
    confirmBtn.focus();
  });
}

export interface RewindConfirmOptions {
  turn: number;
  turnsBack: number;
  preview: string;
  trackedFiles: number;
  snapshotsEnabled: boolean;
}

export interface RewindConfirmOutcome {
  confirmed: boolean;
  undoFiles: boolean;
}

/**
 * Prompts the user to confirm rewinding the current conversation to before
 * `turn` (dropping 1 or 2 turns and placing Turn #`turn`'s prompt back into
 * the composer), with an optional checkbox to attempt undoing agent file edits.
 */
export function confirmRewindToTurnModal(
  opts: RewindConfirmOptions,
): Promise<RewindConfirmOutcome> {
  return new Promise((resolve) => {
    const dlg = el("dialog", {
      className: "sag-dialog-confirm shadow-lg",
      attrs: { "aria-labelledby": "sag-rewind-turn-title" },
    });

    let settled = false;
    const undoCbId = "sag-rewind-undo-files";
    const hasTracked = opts.snapshotsEnabled && opts.trackedFiles > 0;
    const undoCb = el("input", {
      id: undoCbId,
      className: "form-check-input",
      attrs: { type: "checkbox" },
    });
    undoCb.checked = hasTracked;
    undoCb.disabled = !hasTracked;

    const finish = (confirmed: boolean): void => {
      if (settled) return;
      settled = true;
      const undoFiles = confirmed && hasTracked && undoCb.checked;
      dlg.close();
      dlg.remove();
      resolve({ confirmed, undoFiles });
    };

    const turnPhrase =
      opts.turnsBack === 1
        ? `Turn #${opts.turn}`
        : `Turn #${opts.turn} and Turn #${opts.turn + 1} (${opts.turnsBack} turns)`;
    const fileLabel =
      opts.trackedFiles === 1 ? "1 file" : `${opts.trackedFiles} files`;

    const undoWrap = el("div", { className: "form-check mb-3" }, [
      undoCb,
      el("label", {
        className: hasTracked ? "form-check-label small" : "form-check-label small text-secondary",
        text: hasTracked
          ? `Also attempt to undo agent file edits (${fileLabel})`
          : "No tracked agent file edits in the rewound turn(s)",
        attrs: { for: undoCbId },
      }),
      ...(hasTracked
        ? [
            el("div", {
              className: "form-text small text-secondary mt-1",
              text: "Best-effort: files you edited manually after the agent wrote them will be kept untouched.",
            }),
          ]
        : []),
    ]);

    const cancelBtn = btn("Cancel", "btn btn-sm btn-outline-secondary", () => finish(false));
    const confirmBtn = btn("Rewind Conversation", "btn btn-sm btn-danger", () => finish(true));

    dlg.append(
      el("h3", {
        id: "sag-rewind-turn-title",
        className: "h6 fw-semibold mb-2",
        text: `Rewind conversation to Turn #${opts.turn}?`,
      }),
      el("p", {
        className: "small text-secondary mb-2",
        text: `Removes ${turnPhrase} from this chat and places Turn #${opts.turn}'s prompt back into the input box so you can edit and resend it.`,
      }),
      el("div", {
        className: "sag-prompt-confirm-preview small mb-3",
        text: opts.preview,
      }),
      undoWrap,
      el("div", { className: "d-flex justify-content-end gap-2" }, [cancelBtn, confirmBtn]),
    );

    dlg.addEventListener("cancel", (ev) => {
      ev.preventDefault();
      finish(false);
    });
    dlg.addEventListener("click", (ev) => {
      if (ev.target === dlg) finish(false);
    });

    document.body.appendChild(dlg);
    dlg.showModal();
    cancelBtn.focus();
  });
}
