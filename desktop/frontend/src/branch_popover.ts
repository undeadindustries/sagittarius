// Anchored searchable Git branch switcher popover shared by sidebar chat rows
// and the workspace topbar branch pill. Fixed-positioned and viewport-clamped
// so sidebar overflow clipping never cuts it off, while ignoring unrelated
// transcript scroll events via shouldCloseMenuOnScroll.

import {
  filterGitBranches,
  formatAheadBehindBadge,
  formatRelativeCommitTime,
  validateBranchNameInput,
} from "./branch_picker_model.ts";
import { clearNode, el, isIMEComposing } from "./dom.ts";
import { renderGitBranchIcon } from "./file_icons.ts";
import { closeRowMenu, shouldCloseMenuOnScroll } from "./rowmenu.ts";
import type {
  FSGitBranch,
  FSGitBranchesResult,
  FSGitCheckoutParams,
  FSGitCheckoutResult,
  FSRef,
} from "./types.ts";

const POPOVER_ANCHOR_GAP_PX = 6;
const POPOVER_VIEWPORT_MARGIN_PX = 10;

export interface BranchPopoverOptions {
  anchor: HTMLElement;
  ref: FSRef;
  projectLabel: string;
  /** Recorded branch on a historical chat row; floated near top if it differs from HEAD. */
  preferredBranch?: string | undefined;
  /** Returns true when any live session in this workspace has an active agent turn. */
  isWorkspaceBusy: () => boolean;
  /** Returns root-relative paths of dirty unsaved editor documents in this workspace. */
  getUnsavedFiles: () => string[];
  loadBranches: () => Promise<FSGitBranchesResult>;
  checkout: (params: FSGitCheckoutParams) => Promise<FSGitCheckoutResult>;
  onSwitched: (result: FSGitCheckoutResult) => void;
  onBeforeOpen?: (() => void) | undefined;
}

let closeActiveBranchPopover: (() => void) | null = null;
let activeBranchPopoverAnchor: HTMLElement | null = null;
let activeBranchPopoverAnchorKey = "";

function findAnchorByKey(key: string): HTMLElement | null {
  if (!key) return null;
  const nodes = document.querySelectorAll<HTMLElement>("[data-branch-anchor]");
  for (const node of nodes) {
    if (node.dataset.branchAnchor === key) {
      return node;
    }
  }
  return null;
}

/** Closes the open Git branch switcher popover, if any. */
export function closeBranchPopover(): void {
  closeActiveBranchPopover?.();
}

/** Returns true if a Git branch switcher popover is currently open. */
export function isBranchPopoverOpen(): boolean {
  return closeActiveBranchPopover !== null;
}

/**
 * Opens the searchable Git branch switcher anchored to `opts.anchor`.
 * Clicking the same anchor again toggles it closed; opening on another anchor
 * replaces the previous popover cleanly.
 */
export function openBranchPopover(opts: BranchPopoverOptions): void {
  const anchorKey = opts.anchor.dataset.branchAnchor ?? "";
  if (
    (activeBranchPopoverAnchor === opts.anchor ||
      (anchorKey !== "" && activeBranchPopoverAnchorKey === anchorKey)) &&
    closeActiveBranchPopover
  ) {
    closeBranchPopover();
    return;
  }
  closeRowMenu();
  opts.onBeforeOpen?.();
  closeBranchPopover();

  const resolveAnchor = (): HTMLElement | null => {
    if (opts.anchor.isConnected) return opts.anchor;
    return findAnchorByKey(anchorKey);
  };
  let cachedAnchorRect = opts.anchor.getBoundingClientRect();

  const popover = el("div", {
    className: "sag-popover-menu sag-branch-popover",
    attrs: {
      role: "dialog",
      "aria-label": `Switch Git branch in ${opts.projectLabel}`,
    },
  });

  let closed = false;
  let data: FSGitBranchesResult | null = null;
  let loadError = "";
  let actionError = "";
  let switchingTarget = "";
  let query = "";
  let showRemote = false;
  let creating = false;
  let createInputVal = "";
  let pendingConfirm: { label: string; params: FSGitCheckoutParams; unsavedCount: number } | null = null;
  let activeRowIndex = -1;

  const headerTitle = el("div", { className: "sag-branch-popover-title text-truncate" }, [
    renderGitBranchIcon(12),
    el("span", { className: "text-truncate", text: `Switch branch · ${opts.projectLabel}` }),
  ]);
  const headerMeta = el("div", { className: "sag-branch-popover-badges" });
  const headerBar = el("div", { className: "sag-branch-popover-head" }, [headerTitle, headerMeta]);

  const searchInput = el("input", {
    className: "sag-popover-search",
    attrs: {
      type: "search",
      placeholder: "Filter branches…",
      "aria-label": "Filter Git branches",
      autocomplete: "off",
      spellcheck: "false",
    },
  });
  const searchWrap = el("div", { className: "sag-popover-header" }, [searchInput]);

  const bannerSlot = el("div", { className: "sag-branch-popover-banners" });
  const bodySlot = el("div", { className: "sag-popover-scroll sag-branch-popover-list" });
  const footerSlot = el("div", { className: "sag-branch-popover-footer" });

  popover.append(headerBar, searchWrap, bannerSlot, bodySlot, footerSlot);
  document.body.appendChild(popover);

  const reposition = (): void => {
    if (closed) return;
    const liveAnchor = resolveAnchor();
    if (liveAnchor) {
      cachedAnchorRect = liveAnchor.getBoundingClientRect();
    }
    const rect = cachedAnchorRect;
    const popRect = popover.getBoundingClientRect();
    const vw = window.innerWidth;
    const vh = window.innerHeight;

    let left = rect.left;
    const maxLeft = Math.max(POPOVER_VIEWPORT_MARGIN_PX, vw - popRect.width - POPOVER_VIEWPORT_MARGIN_PX);
    if (left > maxLeft) left = maxLeft;
    if (left < POPOVER_VIEWPORT_MARGIN_PX) left = POPOVER_VIEWPORT_MARGIN_PX;

    let top = rect.bottom + POPOVER_ANCHOR_GAP_PX;
    if (top + popRect.height > vh - POPOVER_VIEWPORT_MARGIN_PX) {
      const aboveTop = rect.top - popRect.height - POPOVER_ANCHOR_GAP_PX;
      if (aboveTop >= POPOVER_VIEWPORT_MARGIN_PX) {
        top = aboveTop;
      } else {
        top = Math.max(POPOVER_VIEWPORT_MARGIN_PX, vh - popRect.height - POPOVER_VIEWPORT_MARGIN_PX);
      }
    }
    popover.style.left = `${Math.round(left)}px`;
    popover.style.top = `${Math.round(top)}px`;
  };

  const cleanup = (): void => {
    if (closed) return;
    closed = true;
    closeActiveBranchPopover = null;
    activeBranchPopoverAnchor = null;
    activeBranchPopoverAnchorKey = "";
    document.removeEventListener("mousedown", onOutsideMouseDown, true);
    document.removeEventListener("keydown", onKeyDown, true);
    window.removeEventListener("scroll", onScroll, true);
    window.removeEventListener("resize", onResize);
    const liveAnchor = resolveAnchor();
    (liveAnchor ?? opts.anchor).setAttribute("aria-expanded", "false");
    popover.remove();
    if (liveAnchor?.isConnected) {
      liveAnchor.focus({ preventScroll: true });
    }
  };
  closeActiveBranchPopover = cleanup;
  activeBranchPopoverAnchor = opts.anchor;
  activeBranchPopoverAnchorKey = anchorKey;
  opts.anchor.setAttribute("aria-expanded", "true");

  const getInteractiveRows = (): HTMLButtonElement[] =>
    Array.from(bodySlot.querySelectorAll<HTMLButtonElement>("button.sag-branch-row:not(:disabled)"));

  const applyActiveRowHighlight = (): void => {
    const rows = getInteractiveRows();
    for (let i = 0; i < rows.length; i++) {
      rows[i]?.classList.toggle("sag-popover-row-open", i === activeRowIndex);
    }
    if (activeRowIndex >= 0 && activeRowIndex < rows.length) {
      rows[activeRowIndex]?.scrollIntoView({ block: "nearest" });
    }
  };

  const onOutsideMouseDown = (ev: MouseEvent): void => {
    const target = ev.target as Node | null;
    const liveAnchor = resolveAnchor();
    if (!target || popover.contains(target) || liveAnchor?.contains(target)) {
      return;
    }
    cleanup();
  };

  const onScroll = (ev: Event): void => {
    const target = ev.target;
    if (target instanceof Node && popover.contains(target)) {
      return;
    }
    if (!shouldCloseMenuOnScroll(target, resolveAnchor() ?? opts.anchor)) {
      return;
    }
    cleanup();
  };

  const onResize = (): void => {
    reposition();
  };

  const onKeyDown = (ev: KeyboardEvent): void => {
    if (isIMEComposing(ev)) return;
    if (ev.key === "Escape") {
      ev.preventDefault();
      ev.stopPropagation();
      if (pendingConfirm) {
        pendingConfirm = null;
        renderContent();
        searchInput.focus({ preventScroll: true });
        return;
      }
      if (creating) {
        creating = false;
        createInputVal = "";
        actionError = "";
        renderContent();
        searchInput.focus({ preventScroll: true });
        return;
      }
      cleanup();
      return;
    }
    if (creating || pendingConfirm || switchingTarget) {
      return;
    }
    const rows = getInteractiveRows();
    if (ev.key === "ArrowDown" && rows.length > 0) {
      ev.preventDefault();
      activeRowIndex = (activeRowIndex + 1) % rows.length;
      applyActiveRowHighlight();
    } else if (ev.key === "ArrowUp" && rows.length > 0) {
      ev.preventDefault();
      activeRowIndex = activeRowIndex <= 0 ? rows.length - 1 : activeRowIndex - 1;
      applyActiveRowHighlight();
    } else if (ev.key === "Enter" && document.activeElement === searchInput && rows.length > 0) {
      ev.preventDefault();
      const targetRow = rows[activeRowIndex >= 0 ? activeRowIndex : 0];
      targetRow?.click();
    }
  };

  document.addEventListener("mousedown", onOutsideMouseDown, true);
  document.addEventListener("keydown", onKeyDown, true);
  window.addEventListener("scroll", onScroll, true);
  window.addEventListener("resize", onResize);

  const executeCheckout = async (label: string, params: FSGitCheckoutParams, confirmedUnsaved = false): Promise<void> => {
    if (closed || switchingTarget) return;
    if (opts.isWorkspaceBusy()) {
      actionError = "Cannot switch branches while an agent turn is running in this project.";
      renderContent();
      return;
    }
    if (!confirmedUnsaved) {
      const unsaved = opts.getUnsavedFiles();
      if (unsaved.length > 0) {
        pendingConfirm = { label, params, unsavedCount: unsaved.length };
        actionError = "";
        renderContent();
        return;
      }
    }

    pendingConfirm = null;
    actionError = "";
    switchingTarget = label;
    renderContent();

    try {
      const res = await opts.checkout(params);
      if (closed) return;
      opts.onSwitched(res);
      cleanup();
    } catch (err) {
      if (closed) return;
      switchingTarget = "";
      actionError = formatRPCError(err);
      renderContent();
    }
  };

  const renderBranchRow = (
    b: FSGitBranch,
    disabled: boolean,
    isPinnedHistorical: boolean,
  ): HTMLButtonElement => {
    const labelWrap = el("span", { className: "sag-popover-row-main" }, [
      el("span", {
        className: "sag-popover-check",
        text: b.current ? "✓" : "",
        attrs: { "aria-hidden": "true" },
      }),
      el("span", {
        className: "sag-popover-row-label font-monospace",
        text: b.name,
      }),
    ]);

    const metaParts: HTMLElement[] = [];
    if (isPinnedHistorical) {
      metaParts.push(
        el("span", {
          className: "sag-branch-chip-tag",
          text: "chat",
          title: "Branch recorded when this chat ran",
        }),
      );
    }
    const ab = formatAheadBehindBadge(b.ahead, b.behind);
    if (ab) {
      metaParts.push(
        el("span", {
          className: "sag-branch-ab font-monospace",
          text: ab,
          title: b.upstream ? `Relative to ${b.upstream}` : "Relative to upstream",
        }),
      );
    }
    const age = formatRelativeCommitTime(b.lastCommitUnix);
    if (age) {
      metaParts.push(el("span", { className: "sag-branch-age font-monospace", text: age }));
    }

    const tooltipParts: string[] = [b.name];
    if (b.remote) tooltipParts.push("(remote, creates local tracking branch)");
    if (b.commitSha) tooltipParts.push(b.commitSha);
    if (b.commitSubject) tooltipParts.push(b.commitSubject);

    const row = el(
      "button",
      {
        className: b.current
          ? "sag-popover-row sag-branch-row sag-branch-row-current"
          : "sag-popover-row sag-branch-row",
        title: tooltipParts.join(" · "),
        attrs: {
          type: "button",
          ...(disabled ? { disabled: "true" } : {}),
        },
      },
      [labelWrap, ...(metaParts.length > 0 ? [el("span", { className: "sag-popover-row-meta" }, metaParts)] : [])],
    );

    row.addEventListener("click", () => {
      if (b.current) {
        cleanup();
        return;
      }
      if (b.remote) {
        void executeCheckout(b.name, { ref: opts.ref, trackRemote: b.name });
      } else {
        void executeCheckout(b.name, { ref: opts.ref, branch: b.name });
      }
    });
    return row;
  };

  const renderContent = (): void => {
    clearNode(headerMeta);
    clearNode(bannerSlot);
    clearNode(bodySlot);
    clearNode(footerSlot);

    const busyWorkspace = opts.isWorkspaceBusy();
    const inProgressOp = data?.inProgressOp ?? "";
    const blocked = busyWorkspace || Boolean(inProgressOp) || Boolean(switchingTarget);

    if (data?.isRepo) {
      if (data.detached) {
        headerMeta.appendChild(
          el("span", {
            className: "sag-branch-status-pill sag-branch-pill-warn font-monospace",
            text: data.headSha ? `HEAD @ ${data.headSha}` : "Detached HEAD",
            title: "Repository is in detached HEAD state",
          }),
        );
      }
      if (data.dirty) {
        headerMeta.appendChild(
          el("span", {
            className: "sag-branch-status-pill sag-branch-pill-dirty",
            text: "Modified",
            title: "Working tree has uncommitted changes (Git will refuse conflicting switches)",
          }),
        );
      }
    }

    searchWrap.hidden = !data?.isRepo || creating;

    if (switchingTarget) {
      bannerSlot.appendChild(
        el("div", {
          className: "sag-branch-banner sag-branch-banner-info",
          text: `Switching to ${switchingTarget}…`,
        }),
      );
    } else if (busyWorkspace) {
      bannerSlot.appendChild(
        el("div", {
          className: "sag-branch-banner sag-branch-banner-warn",
          text: "An agent turn is running in this project. Wait for it to finish before switching branches.",
        }),
      );
    } else if (inProgressOp) {
      bannerSlot.appendChild(
        el("div", {
          className: "sag-branch-banner sag-branch-banner-warn",
          text: `A git ${inProgressOp} is in progress. Finish or abort it before switching branches.`,
        }),
      );
    }

    if (actionError) {
      bannerSlot.appendChild(
        el("div", {
          className: "sag-branch-banner sag-branch-banner-error",
          text: actionError,
        }),
      );
    }

    if (pendingConfirm) {
      const confirm = pendingConfirm;
      const cancelBtn = el("button", {
        className: "btn btn-sm btn-outline-secondary py-0 px-2",
        text: "Cancel",
        attrs: { type: "button" },
      });
      cancelBtn.addEventListener("click", () => {
        pendingConfirm = null;
        renderContent();
      });
      const proceedBtn = el("button", {
        className: "btn btn-sm btn-warning py-0 px-2",
        text: "Switch anyway",
        attrs: { type: "button" },
      });
      proceedBtn.addEventListener("click", () => {
        void executeCheckout(confirm.label, confirm.params, true);
      });
      bannerSlot.appendChild(
        el("div", { className: "sag-branch-banner sag-branch-banner-warn" }, [
          el("div", {
            text: `${confirm.unsavedCount} unsaved editor file${confirm.unsavedCount === 1 ? "" : "s"} in ${opts.projectLabel}. Switch to '${confirm.label}' anyway?`,
          }),
          el("div", { className: "d-flex justify-content-end gap-2 mt-2" }, [cancelBtn, proceedBtn]),
        ]),
      );
    }

    if (loadError) {
      bodySlot.appendChild(
        el("div", {
          className: "sag-branch-empty text-danger",
          text: loadError,
        }),
      );
      reposition();
      return;
    }

    if (!data) {
      bodySlot.appendChild(
        el("div", {
          className: "sag-branch-empty text-secondary",
          text: "Loading branches…",
        }),
      );
      reposition();
      return;
    }

    if (!data.isRepo) {
      bodySlot.appendChild(
        el("div", {
          className: "sag-branch-empty text-secondary",
          text: "This folder is not a Git repository.",
        }),
      );
      reposition();
      return;
    }

    const allBranches = data.branches ?? [];
    const localNames = allBranches.filter((b) => !b.remote).map((b) => b.name);

    if (creating) {
      const validation = validateBranchNameInput(createInputVal, localNames);
      const createInput = el("input", {
        className: "sag-popover-search w-100 font-monospace",
        attrs: {
          type: "text",
          placeholder: "feat/my-branch",
          "aria-label": "New branch name",
          autocomplete: "off",
          spellcheck: "false",
        },
      });
      createInput.value = createInputVal;

      const feedbackEl = el("div", {
        className:
          createInputVal.trim() && !validation.valid
            ? "sag-branch-create-feedback text-danger"
            : "sag-branch-create-feedback text-secondary",
        text:
          createInputVal.trim() && !validation.valid
            ? (validation.error ?? "Invalid branch name")
            : data.current
              ? `Creates from current HEAD (${data.current})`
              : "Creates from current HEAD",
      });

      const submitBtn = el("button", {
        className: "btn btn-sm btn-primary py-0 px-2",
        text: "Create & switch",
        attrs: {
          type: "button",
          ...(!validation.valid || blocked ? { disabled: "true" } : {}),
        },
      });

      const backBtn = el("button", {
        className: "btn btn-sm btn-outline-secondary py-0 px-2",
        text: "Back",
        attrs: { type: "button" },
      });

      const triggerCreate = (): void => {
        const v = validateBranchNameInput(createInput.value, localNames);
        if (!v.valid || blocked) return;
        void executeCheckout(v.normalized, {
          ref: opts.ref,
          branch: v.normalized,
          create: true,
        });
      };

      createInput.addEventListener("input", () => {
        createInputVal = createInput.value;
        const v = validateBranchNameInput(createInputVal, localNames);
        if (createInputVal.trim() && !v.valid) {
          feedbackEl.className = "sag-branch-create-feedback text-danger";
          feedbackEl.textContent = v.error ?? "Invalid branch name";
        } else {
          feedbackEl.className = "sag-branch-create-feedback text-secondary";
          feedbackEl.textContent = data?.current
            ? `Creates from current HEAD (${data.current})`
            : "Creates from current HEAD";
        }
        submitBtn.disabled = !v.valid || blocked;
      });
      createInput.addEventListener("keydown", (ev) => {
        if (isIMEComposing(ev)) return;
        if (ev.key === "Enter") {
          ev.preventDefault();
          triggerCreate();
        }
      });
      submitBtn.addEventListener("click", triggerCreate);
      backBtn.addEventListener("click", () => {
        creating = false;
        createInputVal = "";
        pendingConfirm = null;
        actionError = "";
        renderContent();
        searchInput.focus({ preventScroll: true });
      });

      bodySlot.appendChild(
        el("div", { className: "sag-branch-create-form" }, [
          el("div", { className: "sag-popover-heading px-0 pt-0", text: "New local branch" }),
          createInput,
          feedbackEl,
          el("div", { className: "d-flex justify-content-end gap-2 mt-2" }, [backBtn, submitBtn]),
        ]),
      );
      reposition();
      createInput.focus({ preventScroll: true });
      createInput.setSelectionRange(createInput.value.length, createInput.value.length);
      return;
    }

    const filtered = filterGitBranches(allBranches, query, opts.preferredBranch);
    const hasQuery = query.trim().length > 0;

    if (filtered.local.length > 0) {
      bodySlot.appendChild(
        el("div", {
          className: "sag-popover-heading",
          text: `Local (${filtered.local.length})`,
        }),
      );
      for (const b of filtered.local) {
        bodySlot.appendChild(
          renderBranchRow(
            b,
            blocked && !b.current,
            filtered.pinnedHistoricalBranch !== "" && b.name === filtered.pinnedHistoricalBranch,
          ),
        );
      }
    }

    if (filtered.remote.length > 0) {
      if (hasQuery || showRemote) {
        if (filtered.local.length > 0) {
          bodySlot.appendChild(el("div", { className: "sag-popover-divider" }));
        }
        const remoteHead = el("div", { className: "sag-branch-section-bar" }, [
          el("span", {
            className: "sag-popover-heading p-0",
            text: `Remote (${filtered.remote.length})`,
          }),
          ...(!hasQuery
            ? [
                (() => {
                  const hideBtn = el("button", {
                    className: "sag-branch-section-toggle",
                    text: "Hide",
                    attrs: { type: "button" },
                  });
                  hideBtn.addEventListener("click", () => {
                    showRemote = false;
                    pendingConfirm = null;
                    renderContent();
                  });
                  return hideBtn;
                })(),
              ]
            : []),
        ]);
        bodySlot.appendChild(remoteHead);
        for (const b of filtered.remote) {
          bodySlot.appendChild(renderBranchRow(b, blocked, false));
        }
      } else {
        if (filtered.local.length > 0) {
          bodySlot.appendChild(el("div", { className: "sag-popover-divider" }));
        }
        const showBtn = el("button", {
          className: "sag-popover-row sag-branch-remote-toggle",
          attrs: { type: "button" },
        }, [
          el("span", {
            className: "sag-popover-row-label text-secondary",
            text: `Remote branches (${filtered.remote.length})`,
          }),
          el("span", {
            className: "sag-popover-row-meta",
            text: "▸",
            attrs: { "aria-hidden": "true" },
          }),
        ]);
        showBtn.addEventListener("click", () => {
          showRemote = true;
          pendingConfirm = null;
          renderContent();
        });
        bodySlot.appendChild(showBtn);
      }
    }

    if (filtered.local.length === 0 && filtered.remote.length === 0) {
      bodySlot.appendChild(
        el("div", {
          className: "sag-branch-empty text-secondary",
          text: hasQuery ? `No branches matching "${query.trim()}"` : "No branches found.",
        }),
      );
    }

    // Footer: "+ Create new branch…" (opens the inline create form, pre-filled
    // when the search box already holds a valid new branch name).
    footerSlot.appendChild(el("div", { className: "sag-popover-divider" }));
    const queryValidation = hasQuery ? validateBranchNameInput(query, localNames) : null;
    const createLabel =
      queryValidation && queryValidation.valid && filtered.local.length === 0 && filtered.remote.length === 0
        ? `+ Create branch "${queryValidation.normalized}"…`
        : "+ Create new branch…";
    const createBtn = el(
      "button",
      {
        className: "sag-popover-row sag-branch-create-btn",
        attrs: {
          type: "button",
          ...(blocked ? { disabled: "true" } : {}),
        },
      },
      [el("span", { className: "sag-popover-row-label", text: createLabel })],
    );
    createBtn.addEventListener("click", () => {
      creating = true;
      createInputVal = queryValidation && queryValidation.valid ? queryValidation.normalized : query.trim();
      pendingConfirm = null;
      actionError = "";
      renderContent();
    });
    footerSlot.appendChild(createBtn);

    activeRowIndex = -1;
    reposition();
  };

  searchInput.addEventListener("input", () => {
    query = searchInput.value;
    pendingConfirm = null;
    actionError = "";
    renderContent();
  });

  renderContent();
  searchInput.focus({ preventScroll: true });

  void opts
    .loadBranches()
    .then((res) => {
      if (closed) return;
      data = res;
      renderContent();
      if (res.isRepo) {
        searchInput.focus({ preventScroll: true });
      }
    })
    .catch((err) => {
      if (closed) return;
      loadError = formatRPCError(err);
      renderContent();
    });
}

function formatRPCError(err: unknown): string {
  const raw = err instanceof Error ? err.message : String(err);
  return raw.replace(/^jsonrpc\s+-?\d+:\s*/i, "").trim() || "Git operation failed";
}
