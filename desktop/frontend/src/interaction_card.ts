import { formatDeadline } from "./composer.ts";
import { btn, el } from "./dom.ts";
import { formatToolDisplay } from "./format.ts";
import { renderUnifiedDiff } from "./markdown.ts";
import type { InteractionPayload } from "./types.ts";

export interface InteractionCardHandlers {
  onConfirm: (decision: "once" | "session" | "deny") => void;
  onAsk: (answer: { index: number; text: string }) => void;
}

/**
 * Builds a live "Expires in Xm Ys" countdown span when deadline is valid, or
 * returns null when no timeout is configured on the daemon.
 */
export function deadlineSpan(
  deadline: string | undefined,
  nowMs = Date.now(),
): HTMLElement | null {
  const text = formatDeadline(deadline, nowMs);
  if (!text || !deadline) {
    return null;
  }
  return el("span", {
    className: "sag-deadline text-secondary small font-monospace",
    text,
    attrs: { "data-deadline": deadline },
  });
}

/**
 * Builds the DOM card for a pending tool confirmation or ask_user prompt.
 * Kept free of Wails RPC globals so unit tests can verify card markup directly.
 */
export function buildInteractionCardDom(
  p: InteractionPayload,
  handlers: InteractionCardHandlers,
  nowMs = Date.now(),
): HTMLElement {
  const dlNode = deadlineSpan(p.deadline, nowMs);

  if (p.kind === "ask") {
    let submitted = false;
    const controls: Array<HTMLButtonElement | HTMLInputElement> = [];
    const submitAsk = (ans: { index: number; text: string }): void => {
      if (submitted) return;
      submitted = true;
      for (const c of controls) c.disabled = true;
      handlers.onAsk(ans);
    };

    const optionsWrap = el("div", { className: "d-flex flex-column gap-2 my-2" });
    const recIdx = p.recommended ?? 0;
    (p.options ?? []).forEach((opt, idx) => {
      const isRec = recIdx === idx;
      const optBtn = btn(
        `${isRec ? "* " : ""}${opt.label}${opt.description ? ` (${opt.description})` : ""}`,
        isRec ? "btn btn-sm btn-primary text-start" : "btn btn-sm btn-outline-light text-start",
        () => {
          submitAsk({ index: idx, text: opt.label });
        },
      );
      controls.push(optBtn);
      optionsWrap.appendChild(optBtn);
    });

    const customId = `ask-custom-${p.interactionId}`;
    const customLabel = el("label", {
      className: "visually-hidden",
      text: "Custom answer",
      attrs: { for: customId },
    });
    const customInput = el("input", {
      id: customId,
      className: "form-control form-control-sm bg-dark text-light border-secondary",
      attrs: { type: "text", placeholder: "Or type a custom answer..." },
    });
    controls.push(customInput);
    const sendCustom = (): void => {
      const txt = customInput.value.trim();
      if (!txt) return;
      submitAsk({ index: -1, text: txt });
    };
    customInput.addEventListener("keydown", (ev) => {
      if (ev.key === "Enter") {
        ev.preventDefault();
        sendCustom();
      }
    });

    const headerChildren: HTMLElement[] = [
      el("h3", {
        className: "h6 fw-semibold text-warning mb-0",
        text: "Question from Sagittarius",
      }),
    ];
    if (dlNode) {
      headerChildren.push(dlNode);
    }

    const replyBtn = btn("Reply", "btn btn-sm btn-outline-info", sendCustom);
    const skipBtn = btn(
      "Skip",
      "btn btn-sm btn-outline-secondary",
      () => {
        // index -1 with empty text is the daemon's skip/timeout answer.
        submitAsk({ index: -1, text: "" });
      },
      { title: "Skip this question and let the agent continue" },
    );
    controls.push(replyBtn, skipBtn);

    return el(
      "section",
      { className: "sag-interaction-card", attrs: { "data-interaction-id": p.interactionId } },
      [
      el("div", { className: "d-flex justify-content-between align-items-center mb-1" }, headerChildren),
      el("p", { className: "mb-2", text: p.question || p.text || "" }),
      optionsWrap,
      el("div", { className: "d-flex gap-2 mt-2" }, [
        customLabel,
        customInput,
        replyBtn,
        skipBtn,
      ]),
    ]);
  }

  const confirmLabel = p.toolName
    ? formatToolDisplay(p.toolName).displayName
    : "tool";
  const headerChildren: HTMLElement[] = [
    el("h3", {
      className: "h6 fw-semibold text-warning mb-0",
      text: `Approval Required: ${confirmLabel}`,
    }),
  ];
  if (dlNode) {
    headerChildren.push(dlNode);
  }
  const children: HTMLElement[] = [
    el("div", { className: "d-flex justify-content-between align-items-center mb-1" }, headerChildren),
  ];
  if (p.text) {
    children.push(
      el("pre", {
        className: "small font-monospace bg-dark p-2 rounded border border-secondary mb-2",
        text: p.text,
      }),
    );
  }
  if (p.diff) {
    children.push(renderUnifiedDiff(p.diff));
  }
  if (p.oneShotOnly) {
    children.push(
      el("p", {
        className: "small text-secondary mb-2",
        text: "Read-only mode: unverified command requires one-time approval.",
      }),
    );
  }
  let confirmSubmitted = false;
  const buttons: HTMLButtonElement[] = [];
  const submitConfirm = (decision: "once" | "session" | "deny"): void => {
    if (confirmSubmitted) return;
    confirmSubmitted = true;
    for (const b of buttons) b.disabled = true;
    handlers.onConfirm(decision);
  };
  buttons.push(btn("Allow Once", "btn btn-sm btn-success", () => submitConfirm("once")));
  if (!p.oneShotOnly) {
    buttons.push(
      btn("Allow for Session", "btn btn-sm btn-outline-success", () =>
        submitConfirm("session"),
      ),
    );
  }
  buttons.push(btn("Deny", "btn btn-sm btn-outline-danger", () => submitConfirm("deny")));
  children.push(el("div", { className: "d-flex flex-wrap gap-2 mt-2" }, buttons));
  return el(
    "section",
    { className: "sag-interaction-card", attrs: { "data-interaction-id": p.interactionId } },
    children,
  );
}
