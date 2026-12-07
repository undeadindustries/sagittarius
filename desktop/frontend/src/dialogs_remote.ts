import { btn, clearNode, el, formatError } from "./dom.ts";
import { formatHostStateBadge } from "./format.ts";
import { attachPathAutocomplete, REMOTE_DEBOUNCE_MS, type PathSource } from "./path_autocomplete.ts";
import { describeTestResult, findExistingHostForAlias, type StatusTone } from "./remote_status.ts";
import { rpc } from "./rpc.ts";
import type { RemoteBrowseResult, RemoteHostItem, RemoteTestResult } from "./types.ts";
import type { WorkspaceController } from "./workspace.ts";

/**
 * Per-host Test / Install progress. It lives outside the list render so a
 * reload (after Save, Remove, or Install) keeps each host's last result.
 */
type HostStatus =
  | { kind: "testing" }
  | { kind: "installing" }
  | { kind: "result"; res: RemoteTestResult; note?: string | undefined }
  | { kind: "error"; message: string };

const TONE_ALERT_CLASS: Record<StatusTone, string> = {
  success: "alert-success",
  warning: "alert-warning",
  danger: "alert-danger",
};

/** True while a Test or Install for the host is still running. */
function isBusy(st: HostStatus | undefined): boolean {
  return st?.kind === "testing" || st?.kind === "installing";
}

/**
 * Renders a host's status card under its row. Results sit next to the button
 * that produced them; a banner at the top of a scrolled modal goes unseen.
 */
function renderHostStatus(
  slot: HTMLElement,
  hostName: string,
  st: HostStatus | undefined,
  onInstall: () => void,
  onCancel: () => void,
): void {
  clearNode(slot);
  if (!st) return;
  if (st.kind === "testing" || st.kind === "installing") {
    slot.appendChild(
      el("div", {
        className: "alert alert-secondary py-2 small mb-0 mt-2",
        attrs: { role: "status" },
        text:
          st.kind === "testing"
            ? `Checking ${hostName} over SSH...`
            : `Installing Sagittarius on ${hostName}...`,
      }),
    );
    return;
  }
  if (st.kind === "error") {
    slot.appendChild(
      el("div", {
        className: "alert alert-danger py-2 small mb-0 mt-2 pre-wrap",
        attrs: { role: "alert" },
        text: st.message,
      }),
    );
    return;
  }
  const sum = describeTestResult(st.res, hostName);
  const actionButtons: HTMLElement[] = [];
  if (sum.canInstall) {
    actionButtons.push(
      btn(sum.installLabel, "btn btn-sm btn-warning py-0", onInstall),
      btn("Cancel", "btn btn-sm btn-outline-secondary py-0", onCancel),
    );
  } else if (sum.tone === "warning") {
    actionButtons.push(btn("Cancel", "btn btn-sm btn-outline-secondary py-0", onCancel));
  }
  slot.appendChild(
    el(
      "div",
      {
        className: `alert ${TONE_ALERT_CLASS[sum.tone]} py-2 small mb-0 mt-2`,
        attrs: { role: sum.tone === "success" ? "status" : "alert" },
      },
      [
        ...(st.note ? [el("div", { className: "mb-1", text: st.note })] : []),
        el("div", { className: "fw-semibold", text: sum.headline }),
        ...sum.details.map((d) => el("div", { className: "font-monospace small", text: d })),
        ...(sum.guidance ? [el("div", { className: "mt-1", text: sum.guidance })] : []),
        ...(actionButtons.length > 0
          ? [el("div", { className: "d-flex gap-2 mt-2" }, actionButtons)]
          : []),
      ],
    ),
  );
}

export async function renderRemoteHostsBody(
  bodyEl: HTMLElement,
  ws: WorkspaceController,
  openBrowseForHost: (hostId: string) => void,
): Promise<void> {
  let editing: RemoteHostItem | null = null;
  const hostStatus = new Map<string, HostStatus>();
  const statusSlots = new Map<string, HTMLElement>();
  const testButtons = new Map<string, HTMLButtonElement>();

  const dismissStatus = (h: RemoteHostItem): void => {
    hostStatus.delete(h.id);
    const slot = statusSlots.get(h.id);
    if (slot) clearNode(slot);
  };

  const showStatus = (h: RemoteHostItem, st: HostStatus, scroll = true): void => {
    hostStatus.set(h.id, st);
    const slot = statusSlots.get(h.id);
    const testBtn = testButtons.get(h.id);
    if (testBtn) {
      testBtn.disabled = isBusy(st);
      testBtn.textContent = st.kind === "testing" ? "Testing..." : "Test";
    }
    if (!slot) return;
    renderHostStatus(
      slot,
      h.label || h.id,
      st,
      () => {
        void installOn(h);
      },
      () => {
        dismissStatus(h);
      },
    );
    if (scroll) slot.scrollIntoView({ block: "nearest", behavior: "smooth" });
  };

  const testHost = async (h: RemoteHostItem, note?: string): Promise<void> => {
    showStatus(h, { kind: "testing" });
    try {
      const res = await rpc.remoteTest(h.id);
      showStatus(h, { kind: "result", res, note });
    } catch (e) {
      showStatus(h, { kind: "error", message: formatError(e) });
    }
  };

  const installOn = async (h: RemoteHostItem): Promise<void> => {
    if (isBusy(hostStatus.get(h.id))) return;
    const prev = hostStatus.get(h.id);
    const wasUpdate =
      prev?.kind === "result" && prev.res.binaryStatus === "outdated";
    showStatus(h, { kind: "installing" });
    let note: string;
    try {
      await rpc.remoteProvision(h.id, true);
      note = wasUpdate
        ? `Updated Sagittarius on ${h.label || h.id}.`
        : `Installed Sagittarius on ${h.label || h.id}.`;
    } catch (e) {
      showStatus(h, { kind: "error", message: `${wasUpdate ? "Update" : "Install"} failed: ${formatError(e)}` });
      return;
    }
    // Re-test so the card shows what is actually on the host now.
    await testHost(h, note);
    await ws.refreshLists();
    await load();
    statusSlots.get(h.id)?.scrollIntoView({ block: "nearest" });
  };

  const load = async (flash = "", isErr = false): Promise<void> => {
    clearNode(bodyEl);
    statusSlots.clear();
    testButtons.clear();
    let hosts: RemoteHostItem[] = [];
    let aliases: string[] = [];
    try {
      const res = await rpc.remoteList();
      hosts = res.hosts ?? [];
      aliases = res.sshAliases ?? [];
      ws.setRemoteHosts(hosts, aliases);
    } catch (e) {
      bodyEl.appendChild(
        el("div", { className: "alert alert-danger small mb-0", text: formatError(e) }),
      );
      return;
    }

    if (flash) {
      bodyEl.appendChild(
        el("div", {
          className: isErr ? "alert alert-danger py-2 small" : "alert alert-info py-2 small",
          text: flash,
        }),
      );
    }
    bodyEl.appendChild(
      el("p", {
        className: "small text-secondary mb-2",
        text: "Run tools on a remote Linux or macOS machine over system OpenSSH while keeping your LLM API keys and turn loop on this Mac.",
      }),
    );

    if (hosts.length > 0) {
      const list = el("div", { className: "list-group mb-3" });
      for (const h of hosts) {
        const badge = formatHostStateBadge(h.id, h.state, h.brainRemoteEnabled);
        const titleRow = el("div", { className: "d-flex align-items-center gap-2 flex-wrap" }, [
          el("span", {
            className: badge ? badge.dotClass : "sag-status-dot",
            attrs: { "aria-hidden": "true" },
          }),
          el("span", { className: "fw-semibold", text: h.label || h.id }),
          el("code", { className: "small text-info", text: h.ssh }),
          ...(h.port ? [el("span", { className: "small text-secondary", text: `:${h.port}` })] : []),
          ...(badge
            ? [
                el("span", {
                  className: `small font-monospace ${badge.toneClass}`,
                  text: `(${badge.stateWord})`,
                }),
              ]
            : []),
          ...(h.brainRemoteEnabled
            ? [
                el("span", {
                  className: h.brainRemoteConsented
                    ? "badge text-bg-warning"
                    : "badge text-bg-danger",
                  text: h.brainRemoteConsented ? "Brain-Remote" : "Consent Required",
                }),
              ]
            : []),
        ]);

        const subParts: string[] = [`id: ${h.id}`];
        if (h.defaultRoot) subParts.push(`default: ${h.defaultRoot}`);
        if (h.remoteOS && h.remoteArch) subParts.push(`${h.remoteOS}/${h.remoteArch}`);
        if (h.remoteVersion) subParts.push(h.remoteVersion);

        const testBtn = btn("Test", "btn btn-sm btn-outline-light py-0", () => {
          if (!isBusy(hostStatus.get(h.id))) void testHost(h);
        });
        testButtons.set(h.id, testBtn);
        const statusSlot = el("div", { className: "w-100" });
        statusSlots.set(h.id, statusSlot);

        const actions = el("div", { className: "d-flex flex-wrap gap-1 flex-shrink-0" }, [
          btn("Open Folder…", "btn btn-sm btn-outline-info py-0", () => {
            openBrowseForHost(h.id);
          }),
          testBtn,
          btn("Edit", "btn btn-sm btn-outline-secondary py-0", () => {
            editing = h;
            void load();
          }),
          btn("Remove", "btn btn-sm btn-outline-danger py-0", () => {
            void rpc
              .remoteRemove(h.id)
              .then(async () => {
                await ws.refreshLists();
                await load(`Removed remote host "${h.id}".`);
              })
              .catch((e) => load(formatError(e), true));
          }),
        ]);

        list.appendChild(
          el(
            "div",
            {
              className:
                "list-group-item bg-dark text-light border-secondary d-flex justify-content-between align-items-center gap-2 flex-wrap",
            },
            [
              el("div", { className: "min-w-0" }, [
                titleRow,
                el("div", {
                  className: "small text-secondary font-monospace text-truncate",
                  text: subParts.join(" · "),
                }),
                ...(h.lastError
                  ? [el("div", { className: "small text-danger mt-1", text: h.lastError })]
                  : []),
              ]),
              actions,
              statusSlot,
            ],
          ),
        );
        const prior = hostStatus.get(h.id);
        if (prior) showStatus(h, prior, false);
      }
      bodyEl.appendChild(list);
    }

    // Add / Edit form
    const formTitle = editing ? `Edit Remote Host "${editing.id}"` : "Add Remote SSH Host";
    const idInp = el("input", {
      id: "rem-host-id",
      className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
      attrs: {
        type: "text",
        value: editing?.id ?? "",
        placeholder: "dev-server (optional; derived from SSH host if blank)",
        ...(editing ? { readonly: "readonly" } : {}),
      },
    });
    const sshInp = el("input", {
      id: "rem-host-ssh",
      className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
      attrs: {
        type: "text",
        value: editing?.ssh ?? "",
        placeholder: "user@hostname or ~/.ssh/config alias",
        list: "rem-ssh-aliases-list",
      },
    });
    const aliasDatalist = el("datalist", { id: "rem-ssh-aliases-list" });
    for (const a of aliases) {
      aliasDatalist.appendChild(el("option", { attrs: { value: a } }));
    }

    const labelInp = el("input", {
      id: "rem-host-label",
      className: "form-control form-control-sm bg-black text-light border-secondary",
      attrs: {
        type: "text",
        value: editing?.label ?? "",
        placeholder: "Dev Server (optional display label)",
      },
    });
    const portInp = el("input", {
      id: "rem-host-port",
      className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
      attrs: {
        type: "number",
        value: editing?.port ? String(editing.port) : "",
        placeholder: "22",
      },
    });
    const proxyPathInp = el("input", {
      id: "rem-host-proxy",
      className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
      attrs: {
        type: "text",
        value: editing?.proxyPath ?? "",
        placeholder: "optional: remote binary path, or local:/path/to/binary to upload",
      },
    });
    const defaultRootInp = el("input", {
      id: "rem-host-root",
      className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
      attrs: {
        type: "text",
        value: editing?.defaultRoot ?? "",
        placeholder: "/home/user/projects (optional default path)",
      },
    });
    const currentProvisioning = normalizeProvisioning(editing?.provisioning);
    const provSel = el(
      "select",
      {
        id: "rem-host-prov",
        className: "form-select form-select-sm bg-black text-light border-secondary",
      },
      PROVISIONING_CHOICES.map(([value, text]) =>
        el("option", {
          text,
          attrs: {
            value,
            ...(value === currentProvisioning ? { selected: "selected" } : {}),
          },
        }),
      ),
    );

    const brainRemoteCb = el("input", {
      id: "rem-brain-enable",
      className: "form-check-input me-2",
      attrs: { type: "checkbox" },
    });
    brainRemoteCb.checked = Boolean(editing?.brainRemoteEnabled);

    const consentCb = el("input", {
      id: "rem-brain-consent",
      className: "form-check-input me-2",
      attrs: { type: "checkbox" },
    });
    consentCb.checked = Boolean(editing?.brainRemoteConsented);

    const consentCard = el(
      "div",
      { className: "alert alert-warning py-2 px-3 small mt-2 mb-2" },
      [
        el("div", {
          className: "fw-semibold mb-1",
          text: "Brain-Remote Security Boundary",
        }),
        el("p", {
          className: "mb-2",
          text: "In brain-remote mode, the agent daemon runs directly on the remote host using that machine's own API keys and continues running after your Mac disconnects. Your local credentials are never sent.",
        }),
        el("div", { className: "form-check" }, [
          consentCb,
          el("label", {
            className: "form-check-label",
            text: "I understand and consent to running the remote daemon on this host.",
            attrs: { for: "rem-brain-consent" },
          }),
        ]),
      ],
    );
    consentCard.hidden = !brainRemoteCb.checked;
    brainRemoteCb.addEventListener("change", () => {
      consentCard.hidden = !brainRemoteCb.checked;
    });

    const aliasChips = el("div", { className: "d-flex flex-wrap gap-1 mb-2" });
    if (aliases.length > 0 && !editing) {
      aliasChips.appendChild(
        el("span", { className: "small text-secondary me-1 align-self-center", text: "~/.ssh/config:" }),
      );
      for (const alias of aliases.slice(0, 10)) {
        aliasChips.appendChild(
          btn(alias, "btn btn-sm btn-outline-secondary py-0 font-monospace", () => {
            sshInp.value = alias;
            if (!idInp.value.trim()) {
              idInp.value = alias;
            }
          }),
        );
      }
    }

    const saveBtn = btn(editing ? "Update Host" : "Add Host", "btn btn-sm btn-primary", () => {
      const ssh = sshInp.value.trim();
      if (!ssh) {
        void load("SSH destination or host alias is required.", true);
        return;
      }
      if (brainRemoteCb.checked && !consentCb.checked) {
        void load("Explicit consent is required to enable brain-remote mode.", true);
        return;
      }
      const parsedPort = Number.parseInt(portInp.value.trim(), 10);
      const port = Number.isFinite(parsedPort) && parsedPort > 0 ? parsedPort : undefined;
      void rpc
        .remoteSave({
          id: idInp.value.trim(),
          ssh,
          ...(port !== undefined ? { port } : {}),
          label: labelInp.value.trim(),
          defaultRoot: defaultRootInp.value.trim(),
          proxyPath: proxyPathInp.value.trim(),
          provisioning: provSel.value,
          brainRemoteEnabled: brainRemoteCb.checked,
          grantBrainConsent: brainRemoteCb.checked && consentCb.checked,
          createOnly: !editing,
        })
        .then(async (saved) => {
          editing = null;
          await ws.refreshLists();
          await load(`Saved remote host "${saved.id}".`);
        })
        .catch((e) => load(formatError(e), true));
    });

    const formSection = el("fieldset", { className: "border border-secondary rounded p-3" }, [
      el("legend", { className: "float-none w-auto px-2 h6 small mb-2 text-info", text: formTitle }),
      aliasChips,
      aliasDatalist,
      el("div", { className: "row g-2 mb-2" }, [
        el("div", { className: "col-12 col-md-5" }, [
          el("label", { className: "form-label small mb-1", text: "SSH Host / Alias", attrs: { for: "rem-host-ssh" } }),
          sshInp,
        ]),
        el("div", { className: "col-8 col-md-4" }, [
          el("label", { className: "form-label small mb-1", text: "Profile ID", attrs: { for: "rem-host-id" } }),
          idInp,
        ]),
        el("div", { className: "col-4 col-md-3" }, [
          el("label", { className: "form-label small mb-1", text: "Port", attrs: { for: "rem-host-port" } }),
          portInp,
        ]),
      ]),
      el("div", { className: "row g-2 mb-2" }, [
        el("div", { className: "col-12 col-md-5" }, [
          el("label", { className: "form-label small mb-1", text: "Display Label", attrs: { for: "rem-host-label" } }),
          labelInp,
        ]),
        el("div", { className: "col-12 col-md-7" }, [
          el("label", { className: "form-label small mb-1", text: "Default Remote Path", attrs: { for: "rem-host-root" } }),
          defaultRootInp,
        ]),
      ]),
      el("div", { className: "mb-2" }, [
        el("label", { className: "form-label small mb-1", text: "Sagittarius Binary Path", attrs: { for: "rem-host-proxy" } }),
        proxyPathInp,
      ]),
      el("div", { className: "mb-2" }, [
        el("label", { className: "form-label small mb-1", text: "Binary Provisioning", attrs: { for: "rem-host-prov" } }),
        provSel,
      ]),
      el("div", { className: "form-check mt-2" }, [
        brainRemoteCb,
        el("label", {
          className: "form-check-label small",
          text: "Enable brain-remote mode (attach to remote daemon with remote API keys)",
          attrs: { for: "rem-brain-enable" },
        }),
      ]),
      consentCard,
      el("div", { className: "d-flex gap-2 mt-3" }, [
        saveBtn,
        ...(editing
          ? [
              btn("Cancel Edit", "btn btn-sm btn-outline-secondary", () => {
                editing = null;
                void load();
              }),
            ]
          : []),
      ]),
    ]);

    bodyEl.appendChild(formSection);
  };

  await load();
}

/** Provisioning policies offered in the host form, in display order. */
const PROVISIONING_CHOICES: ReadonlyArray<readonly [string, string]> = [
  ["ask", "Ask before installing or updating (default)"],
  ["auto", "Install or update automatically"],
  ["never", "Never install; I manage the binary myself"],
];

/** Maps a stored policy to a select value; empty or unknown means "ask". */
function normalizeProvisioning(p: string | undefined): string {
  return PROVISIONING_CHOICES.some(([v]) => v === p) ? (p as string) : "ask";
}

/** Select value that opens the inline add-host form instead of picking a host. */
export const ADD_SSH_HOST_VALUE = "__add_ssh_host__";

/** The "+ Add New SSH Host…" entry appended to every target-host select. */
export function addSshHostOption(): HTMLOptionElement {
  return el("option", { text: "+ Add New SSH Host…", attrs: { value: ADD_SSH_HOST_VALUE } });
}

/** Autocomplete source that lists folders on an SSH host through remote/browse. */
export function remotePathSource(hostId: string): PathSource {
  return {
    key: `ssh:${hostId}`,
    listDirs: (dir) => rpc.remoteBrowse(hostId, dir),
    separator: "/",
    windows: false,
    debounceMs: REMOTE_DEBOUNCE_MS,
  };
}

/** Options for renderInlineAddHostForm. */
export interface InlineAddHostOptions {
  /** ~/.ssh/config aliases offered as one-click chips and datalist entries. */
  aliases: readonly string[];
  /** Already-configured hosts so alias chips select them instead of overwriting. */
  existingHosts?: readonly RemoteHostItem[];
  /** Called when the user clicks a chip for an already-configured host. */
  onSelectExisting?: (hostId: string) => void | Promise<void>;
  /** Runs after the daemon saved the profile; receives the stored host. */
  onSaved: (host: RemoteHostItem) => void | Promise<void>;
  /** Shows a Cancel button when set. */
  onCancel?: () => void;
}

/**
 * Compact add-host form embedded in the workspace dialogs, so choosing a
 * target host never forces the user out of the flow they started. It covers
 * what a first connection needs; brain-remote and binary overrides stay in
 * the full Remote SSH Hosts dialog, where their warnings have room.
 */
export function renderInlineAddHostForm(opts: InlineAddHostOptions): HTMLElement {
  const inputCls = "form-control form-control-sm bg-black text-light border-secondary";
  const field = (id: string, placeholder: string, type = "text", mono = true): HTMLInputElement =>
    el("input", {
      id,
      className: mono ? `${inputCls} font-monospace` : inputCls,
      attrs: { type, placeholder },
    });
  const sshInp = field("inline-host-ssh", "user@hostname or ~/.ssh/config alias");
  sshInp.setAttribute("list", "inline-host-aliases");
  const aliasList = el(
    "datalist",
    { id: "inline-host-aliases" },
    opts.aliases.map((a) => el("option", { attrs: { value: a } })),
  );
  const idInp = field("inline-host-id", "optional, taken from the SSH host");
  const portInp = field("inline-host-port", "22", "number");
  const labelInp = field("inline-host-label", "optional display name", "text", false);
  const rootInp = field("inline-host-root", "/home/you/projects (optional)");
  const provSel = el(
    "select",
    {
      id: "inline-host-prov",
      className: "form-select form-select-sm bg-black text-light border-secondary",
    },
    [
      el("option", { text: "Ask before installing or updating", attrs: { value: "ask", selected: "selected" } }),
      el("option", { text: "Install and update automatically", attrs: { value: "auto" } }),
      el("option", { text: "Never touch remote binary", attrs: { value: "never" } }),
    ],
  );
  const errBox = el("div");

  const existingHosts = opts.existingHosts ?? [];
  const chips = el("div", { className: "d-flex flex-wrap gap-1 mb-2" });
  if (opts.aliases.length > 0) {
    chips.appendChild(
      el("span", { className: "small text-secondary me-1 align-self-center", text: "~/.ssh/config:" }),
    );
    for (const alias of opts.aliases.slice(0, 8)) {
      const existing = findExistingHostForAlias(alias, existingHosts);
      if (existing && opts.onSelectExisting) {
        const chip = btn(
          `${alias} ✓`,
          "btn btn-sm btn-outline-info py-0 font-monospace",
          () => void opts.onSelectExisting?.(existing.id),
        );
        chip.title = `Already added as "${existing.id}" — click to select`;
        chips.appendChild(chip);
      } else {
        chips.appendChild(
          btn(alias, "btn btn-sm btn-outline-secondary py-0 font-monospace", () => {
            sshInp.value = alias;
          }),
        );
      }
    }
  }

  const showError = (msg: string): void => {
    clearNode(errBox);
    errBox.appendChild(el("div", { className: "alert alert-danger py-2 small mb-2", text: msg }));
  };

  let saving = false;
  const saveBtn = btn("Add Host", "btn btn-sm btn-primary", () => {
    void save();
  });
  const save = async (): Promise<void> => {
    if (saving) return;
    const ssh = sshInp.value.trim();
    if (!ssh) {
      showError("Enter an SSH destination or a host alias.");
      sshInp.focus();
      return;
    }
    const parsedPort = Number.parseInt(portInp.value.trim(), 10);
    const port = Number.isFinite(parsedPort) && parsedPort > 0 ? parsedPort : undefined;
    saving = true;
    saveBtn.disabled = true;
    try {
      const saved = await rpc.remoteSave({
        id: idInp.value.trim(),
        ssh,
        ...(port !== undefined ? { port } : {}),
        label: labelInp.value.trim(),
        defaultRoot: rootInp.value.trim(),
        provisioning: provSel.value,
        createOnly: true,
      });
      await opts.onSaved(saved);
    } catch (e) {
      showError(formatError(e));
    } finally {
      saving = false;
      saveBtn.disabled = false;
    }
  };

  const col = (cls: string, label: string, forId: string, input: HTMLElement): HTMLElement =>
    el("div", { className: cls }, [
      el("label", { className: "form-label small mb-1", text: label, attrs: { for: forId } }),
      input,
    ]);

  const panel = el("div", { className: "sag-inline-panel mb-2" }, [
    el("div", { className: "small fw-semibold text-info mb-2", text: "Add SSH Host" }),
    errBox,
    chips,
    aliasList,
    el("div", { className: "row g-2 mb-2" }, [
      col("col-12 col-md-6", "SSH Host / Alias", "inline-host-ssh", sshInp),
      col("col-8 col-md-4", "Profile ID", "inline-host-id", idInp),
      col("col-4 col-md-2", "Port", "inline-host-port", portInp),
    ]),
    el("div", { className: "row g-2 mb-2" }, [
      col("col-12 col-md-5", "Display Label", "inline-host-label", labelInp),
      col("col-12 col-md-7", "Default Remote Path", "inline-host-root", rootInp),
    ]),
    el("div", { className: "mb-2" }, [
      el("label", {
        className: "form-label small mb-1",
        text: "Binary Provisioning",
        attrs: { for: "inline-host-prov" },
      }),
      provSel,
      el("div", {
        className: "form-text text-secondary small",
        text: "Controls whether Sagittarius can install or update its helper binary on this host.",
      }),
    ]),
    el("div", { className: "d-flex gap-2" }, [
      saveBtn,
      ...(opts.onCancel
        ? [btn("Cancel", "btn btn-sm btn-outline-secondary", () => opts.onCancel?.())]
        : []),
    ]),
  ]);
  // Enter in any field saves; the panel sits inside other dialogs, so keep
  // the key from also triggering their own Enter handling.
  panel.addEventListener("keydown", (ev) => {
    if (ev.key === "Enter" && ev.target instanceof HTMLInputElement && !ev.defaultPrevented) {
      ev.preventDefault();
      ev.stopPropagation();
      void save();
    }
  });
  requestAnimationFrame(() => sshInp.focus());
  return panel;
}

/**
 * Fills listEl with a ".." row (unless at "/") and one row per sub-folder of
 * a remote/browse result. Shared by the Open Remote Project dialog and the
 * inline folder picker so both navigate identically.
 */
function renderDirListing(
  listEl: HTMLElement,
  res: RemoteBrowseResult,
  onNavigate: (path: string) => void,
): void {
  clearNode(listEl);
  if (res.path !== "/") {
    const idx = res.path.lastIndexOf("/");
    const parentPath = idx <= 0 ? "/" : res.path.slice(0, idx);
    const upBtn = el("button", {
      className:
        "list-group-item list-group-item-action bg-dark text-info border-secondary small font-monospace",
      attrs: { type: "button" },
      text: `.. (up to ${parentPath})`,
    });
    upBtn.addEventListener("click", () => onNavigate(parentPath));
    listEl.appendChild(upBtn);
  }
  const dirs = (res.entries ?? []).filter((e) => e.isDir);
  if (dirs.length === 0) {
    listEl.appendChild(
      el("div", {
        className: "list-group-item bg-dark text-secondary border-secondary small",
        text: "(no subfolders)",
      }),
    );
  }
  for (const entry of dirs) {
    const row = el(
      "button",
      {
        className:
          "list-group-item list-group-item-action bg-dark text-light border-secondary d-flex justify-content-between align-items-center py-1",
        attrs: { type: "button" },
      },
      [
        el("span", { className: "font-monospace small text-truncate", text: `▸ ${entry.name}/` }),
        el("span", { className: "small text-secondary", text: "Folder" }),
      ],
    );
    row.addEventListener("click", () => onNavigate(entry.path));
    listEl.appendChild(row);
  }
}

/** Options for renderInlineRemoteFolderPicker. */
export interface InlineFolderPickerOptions {
  hostId: string;
  /** Folder to list first; "" lists the remote home directory. */
  initialPath: string;
  /** Receives the chosen folder's absolute path. */
  onPick: (path: string) => void;
  onClose: () => void;
}

/**
 * Inline folder browser for an SSH host: the remote counterpart of the
 * native folder chooser that the Browse button opens for local paths.
 */
export function renderInlineRemoteFolderPicker(opts: InlineFolderPickerOptions): HTMLElement {
  const header = el("div", {
    className: "small text-secondary font-monospace text-truncate mb-1",
    text: "Listing remote folder…",
  });
  const list = el("div", { className: "list-group sag-inline-folder-list mb-2" });
  let seq = 0;
  let current = "";
  const useBtn = btn("Choose This Folder", "btn btn-sm btn-primary", () => {
    if (current) opts.onPick(current);
  });
  useBtn.disabled = true;

  const load = async (target: string): Promise<void> => {
    const mine = ++seq;
    useBtn.disabled = true;
    clearNode(list);
    list.appendChild(
      el("div", { className: "list-group-item bg-dark text-secondary border-secondary small", text: "Listing…" }),
    );
    try {
      const res = await rpc.remoteBrowse(opts.hostId, target);
      if (mine !== seq) return; // a newer navigation superseded this one
      current = res.path;
      header.textContent = res.path;
      header.title = res.path;
      useBtn.disabled = false;
      renderDirListing(list, res, (next) => void load(next));
    } catch (e) {
      if (mine !== seq) return;
      clearNode(list);
      list.appendChild(
        el("div", { className: "alert alert-danger small py-2 mb-0", text: formatError(e) }),
      );
    }
  };

  const panel = el("div", { className: "sag-inline-panel mb-2" }, [
    header,
    list,
    el("div", { className: "d-flex gap-2" }, [
      useBtn,
      btn("Close", "btn btn-sm btn-outline-secondary", () => opts.onClose()),
    ]),
  ]);
  void load(opts.initialPath);
  return panel;
}

export async function renderRemoteBrowseBody(
  bodyEl: HTMLElement,
  ws: WorkspaceController,
  initialHostId: string,
  onOpened: () => void,
  temporary = false,
): Promise<void> {
  clearNode(bodyEl);
  let hosts: RemoteHostItem[] = [];
  let aliases: string[] = [];
  try {
    const res = await rpc.remoteList();
    hosts = res.hosts ?? [];
    aliases = res.sshAliases ?? [];
    ws.setRemoteHosts(hosts, aliases);
  } catch (e) {
    bodyEl.appendChild(
      el("div", { className: "alert alert-danger small mb-0", text: formatError(e) }),
    );
    return;
  }

  // After an inline add, rebuild the dialog with the new host selected.
  const reopenWith = async (saved: RemoteHostItem): Promise<void> => {
    await ws.refreshLists();
    await renderRemoteBrowseBody(bodyEl, ws, saved.id, onOpened, temporary);
  };

  if (hosts.length === 0) {
    bodyEl.append(
      el("p", {
        className: "small text-secondary mb-2",
        text: "No SSH hosts yet. Add one to browse its folders.",
      }),
      renderInlineAddHostForm({ aliases, existingHosts: hosts, onSaved: reopenWith }),
    );
    return;
  }

  const initialHost = hosts.find((h) => h.id === initialHostId) ?? hosts[0];
  let activeHostId = initialHost ? initialHost.id : "";
  let currentPath = initialHost?.defaultRoot ?? "";

  const hostSel = el(
    "select",
    {
      id: "rem-browse-host",
      className: "form-select form-select-sm bg-black text-light border-secondary",
    },
    [
      ...hosts.map((h) =>
        el("option", {
          text: `${h.label || h.id} (${h.ssh})`,
          attrs: {
            value: h.id,
            ...(h.id === activeHostId ? { selected: "selected" } : {}),
          },
        }),
      ),
      addSshHostOption(),
    ],
  );
  const addHostSlot = el("div");

  const pathInp = el("input", {
    id: "rem-browse-path",
    className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
    attrs: {
      type: "text",
      value: currentPath,
      placeholder: "/remote/path (leave blank for $HOME)",
    },
  });
  const pathAc = attachPathAutocomplete(pathInp, remotePathSource(activeHostId));

  const entriesList = el("div", { className: "list-group mt-2 mb-3" });
  let browseSeq = 0;

  const loadDir = async (targetPath: string): Promise<void> => {
    const seq = ++browseSeq;
    const reqHostId = activeHostId;
    clearNode(entriesList);
    entriesList.appendChild(
      el("div", { className: "text-secondary small py-2", text: "Listing remote folder…" }),
    );
    try {
      const res = await rpc.remoteBrowse(reqHostId, targetPath);
      if (seq !== browseSeq || reqHostId !== activeHostId) {
        return;
      }
      currentPath = res.path;
      pathInp.value = res.path;
      renderDirListing(entriesList, res, (next) => void loadDir(next));
    } catch (e) {
      if (seq !== browseSeq || reqHostId !== activeHostId) {
        return;
      }
      clearNode(entriesList);
      entriesList.appendChild(
        el("div", { className: "alert alert-danger small py-2 mb-0", text: formatError(e) }),
      );
    }
  };

  const selectBrowseHost = (hostId: string): void => {
    clearNode(addHostSlot);
    activeHostId = hostId;
    hostSel.value = hostId;
    pathAc.setSource(remotePathSource(activeHostId));
    const picked = hosts.find((h) => h.id === activeHostId);
    currentPath = picked?.defaultRoot ?? "";
    void loadDir(currentPath);
  };

  hostSel.addEventListener("change", () => {
    if (hostSel.value === ADD_SSH_HOST_VALUE) {
      clearNode(addHostSlot);
      addHostSlot.appendChild(
        renderInlineAddHostForm({
          aliases,
          existingHosts: hosts,
          onSelectExisting: selectBrowseHost,
          onSaved: reopenWith,
          onCancel: () => {
            clearNode(addHostSlot);
            hostSel.value = activeHostId;
          },
        }),
      );
      return;
    }
    selectBrowseHost(hostSel.value);
  });

  // Registered after the autocomplete, so an Enter that accepted a
  // suggestion arrives here already defaultPrevented.
  pathInp.addEventListener("keydown", (ev) => {
    if (ev.key === "Enter" && !ev.defaultPrevented) {
      ev.preventDefault();
      void loadDir(pathInp.value.trim());
    }
  });

  // Install / update prompts come from the daemon's binary check, which
  // WorkspaceController.openAndSelectProject turns into a dialog.
  const openSelected = async (): Promise<void> => {
    const target = pathInp.value.trim() || currentPath;
    if (!target) {
      return;
    }
    onOpened();
    await ws.openAndSelectProject(target, activeHostId, temporary ? { temporary: true } : undefined);
  };

  bodyEl.append(
    el("div", { className: "mb-2" }, [
      el("label", { className: "form-label small mb-1", text: "Remote SSH Host", attrs: { for: "rem-browse-host" } }),
      hostSel,
    ]),
    addHostSlot,
    el("label", { className: "form-label small mb-1", text: "Remote Workspace Path", attrs: { for: "rem-browse-path" } }),
    el("div", { className: "d-flex gap-1 mb-2" }, [
      pathAc.wrapper,
      btn("Go", "btn btn-sm btn-outline-light", () => {
        void loadDir(pathInp.value.trim());
      }),
    ]),
    entriesList,
    el("div", { className: "d-flex justify-content-between gap-2" }, [
      btn("Manage Hosts…", "btn btn-sm btn-outline-secondary", () => {
        ws.openRemoteHostsDialog();
      }),
      btn("Open Remote Workspace", "btn btn-sm btn-primary", () => {
        void openSelected();
      }),
    ]),
  );

  await loadDir(currentPath);
}
