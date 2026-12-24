import { chooseAction, confirmAction, type ChoiceButton } from "./confirm.ts";
import { btn, clearNode, el, formatError, isIMEComposing } from "./dom.ts";
import { formatHostStateBadge } from "./format.ts";
import {
  attachPathAutocomplete,
  expandLeadingTilde,
  REMOTE_DEBOUNCE_MS,
  splitPathForCompletion,
  type PathSource,
} from "./path_autocomplete.ts";
import {
  binaryStatusOf,
  describeProvisionOutcome,
  describeTestResult,
  extractPermissionDeniedInfo,
  findExistingHostForAlias,
  isValidPosixUsername,
  parseSkewError,
  skewPrompt,
  type StatusTone,
} from "./remote_status.ts";
import { rpc } from "./rpc.ts";
import type {
  ProjectSetRunAsResult,
  RemoteBrowseResult,
  RemoteGCPInstance,
  RemoteHostItem,
  RemoteSkewData,
  RemoteTestResult,
} from "./types.ts";
import type { WorkspaceController } from "./workspace.ts";

export { extractPermissionDeniedInfo, isValidPosixUsername };

const SKEW_CHOICE_INSTALL = "install";
const SKEW_CHOICE_ACCEPT = "accept";

/**
 * Dismisses a modal `<dialog>` on backdrop click only when both pointerdown
 * and click occurred directly on the dialog backdrop, so dragging text inside
 * the modal and releasing outside does not accidentally close it.
 */
function attachBackdropDismiss(dlg: HTMLDialogElement, onDismiss: () => void): void {
  let pointerDownOnBackdrop = false;
  dlg.addEventListener("pointerdown", (ev) => {
    pointerDownOnBackdrop = ev.target === dlg;
  });
  dlg.addEventListener("click", (ev) => {
    const shouldDismiss = pointerDownOnBackdrop && ev.target === dlg;
    pointerDownOnBackdrop = false;
    if (shouldDismiss) {
      onDismiss();
    }
  });
}

/**
 * Raised when the user cancels a remote binary install or version-skew prompt
 * so dialog callers can leave the form open without rendering a failure alert.
 */
export class RemoteSkewCancelled extends Error {
  constructor() {
    super("Remote binary install was cancelled.");
    this.name = "RemoteSkewCancelled";
  }
}

/** Minimal workspace hooks needed by runWithRemoteBinaryCheck. */
export interface RemoteBinaryCheckHost {
  getRemoteHosts(): RemoteHostItem[];
  refreshLists?: () => Promise<void>;
  showToast?: (msg: string, isError?: boolean) => void;
}

/**
 * Runs a remote daemon RPC and, if the daemon reports a missing or mismatched
 * remote Sagittarius binary (-32011), prompts the user to install, update, or
 * accept skew and retries the call once.
 */
export async function runWithRemoteBinaryCheck<T>(
  ws: RemoteBinaryCheckHost,
  call: () => Promise<T>,
  opts?: { onStatus?: (label: string) => void },
): Promise<T> {
  try {
    return await call();
  } catch (err) {
    const skew = parseSkewError(err);
    if (!skew) throw err;
    await resolveRemoteSkewForDialog(ws, skew, opts?.onStatus);
    return await call();
  }
}

async function resolveRemoteSkewForDialog(
  ws: RemoteBinaryCheckHost,
  skew: RemoteSkewData,
  onStatus: ((label: string) => void) | undefined,
): Promise<void> {
  const host = ws.getRemoteHosts().find((h) => h.id === skew.hostId);
  const hostName = host?.label || skew.hostId;
  const prompt = skewPrompt(skew, hostName);
  const isUpdate = skew.reason !== "missing";
  const choices: ChoiceButton[] = [];
  if (prompt.installIsDestructive) {
    if (prompt.canAcceptSkew) {
      choices.push({
        id: SKEW_CHOICE_ACCEPT,
        label: "Connect Anyway",
        className: "btn btn-sm btn-primary",
      });
    }
    if (prompt.installLabel) {
      choices.push({
        id: SKEW_CHOICE_INSTALL,
        label: prompt.installLabel,
        className: "btn btn-sm btn-outline-warning",
      });
    }
  } else {
    if (prompt.installLabel) {
      choices.push({
        id: SKEW_CHOICE_INSTALL,
        label: prompt.installLabel,
        className: "btn btn-sm btn-primary",
      });
    }
    if (prompt.canAcceptSkew) {
      choices.push({
        id: SKEW_CHOICE_ACCEPT,
        label: "Connect Anyway",
        className: "btn btn-sm btn-outline-secondary",
      });
    }
  }
  const choice = await chooseAction({ title: prompt.title, body: prompt.body, choices });
  if (choice === SKEW_CHOICE_ACCEPT) {
    await rpc.remoteAcceptSkew(skew.hostId);
    return;
  }
  if (choice === SKEW_CHOICE_INSTALL) {
    onStatus?.(isUpdate ? "Updating Sagittarius..." : "Installing Sagittarius...");
    try {
      await rpc.remoteProvision(skew.hostId, true);
      ws.showToast?.(`${isUpdate ? "Updated" : "Installed"} Sagittarius on ${hostName}.`);
    } catch (err) {
      const msg = `${isUpdate ? "Update" : "Install"} on ${hostName} failed: ${formatError(err)}`;
      ws.showToast?.(msg, true);
      throw new Error(msg);
    }
    void ws.refreshLists?.();
    return;
  }
  throw new RemoteSkewCancelled();
}

/**
 * Normalizes a typed remote path before opening the inline folder picker:
 * returns the completable directory prefix (matching Create New Workspace),
 * or "" to fall back to the host's home directory for empty or relative values.
 */
export function normalizeRemoteBrowseStart(raw: string): string {
  const parts = splitPathForCompletion(raw.trim());
  return parts ? parts.dir : "";
}

/**
 * Per-host Test / Install progress. It lives outside the list render so a
 * reload (after Save, Remove, or Install) keeps each host's last result.
 */
type HostStatus =
  | { kind: "testing" }
  | { kind: "installing"; message: string }
  | { kind: "result"; res: RemoteTestResult; note?: string | undefined }
  | { kind: "error"; message: string };

interface HostRowControls {
  testBtn: HTMLButtonElement;
  editBtn: HTMLButtonElement;
  removeBtn: HTMLButtonElement;
}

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
        text: st.kind === "testing" ? `Checking ${hostName} over SSH...` : st.message,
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
  const detailCls =
    sum.tone === "success" ? "font-monospace small opacity-75" : "font-monospace small";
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
        ...sum.details.map((d) => el("div", { className: detailCls, text: d })),
        ...(sum.guidance ? [el("div", { className: "mt-1", text: sum.guidance })] : []),
        ...(actionButtons.length > 0
          ? [el("div", { className: "d-flex gap-2 mt-2" }, actionButtons)]
          : []),
      ],
    ),
  );
}

interface RemoteHostModalOptions {
  editing: RemoteHostItem | null;
  existingHosts: readonly RemoteHostItem[];
  aliases: readonly string[];
  initialAlias?: string;
  onSaved: (saved: RemoteHostItem) => Promise<void>;
}

/** Formats a concise target string for either an SSH or GCP IAP host profile. */
export function formatRemoteHostTarget(h: Pick<RemoteHostItem, "transport" | "ssh" | "iap">): string {
  if ((h.transport === "gcp-iap" || (!h.ssh && h.iap)) && h.iap) {
    const zone = h.iap.zone?.trim() || "auto";
    return `iap://${h.iap.project}/${zone}/${h.iap.instance}`;
  }
  return h.ssh;
}

/**
 * Opens a stacked <dialog> modal for adding or editing an SSH or GCP IAP host
 * profile with grouped Connection and Binary & Daemon sections, inline
 * validation, double-submit locking, and a dirty-state close guard.
 */
function openRemoteHostModal(opts: RemoteHostModalOptions): void {
  const { editing, existingHosts, aliases, onSaved } = opts;
  const initialAlias = editing ? "" : (opts.initialAlias?.trim() ?? "");
  let transportMode: "ssh" | "gcp-iap" =
    editing && (editing.transport === "gcp-iap" || (!editing.ssh && editing.iap))
      ? "gcp-iap"
      : "ssh";

  const dlg = el("dialog", {
    className: "sag-dialog-prov shadow-lg",
    attrs: { "aria-label": editing ? `Edit Remote Host ${editing.id}` : "Add Remote Host" },
  });
  document.body.appendChild(dlg);
  dlg.addEventListener("close", () => {
    dlg.remove();
  });

  const idInp = el("input", {
    id: "rem-host-id",
    className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
    attrs: {
      type: "text",
      value: editing?.id ?? initialAlias,
      placeholder: "dev-server (optional; derived from SSH host if blank)",
      ...(editing ? { readonly: "readonly" } : {}),
    },
  });
  const sshInp = el("input", {
    id: "rem-host-ssh",
    className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
    attrs: {
      type: "text",
      value: editing?.ssh ?? initialAlias,
      placeholder: "user@hostname or ~/.ssh/config alias",
      list: "rem-ssh-aliases-list",
    },
  });
  const aliasDatalist = el(
    "datalist",
    { id: "rem-ssh-aliases-list" },
    aliases.map((a) => el("option", { attrs: { value: a } })),
  );
  const transportSel = el(
    "select",
    {
      id: "rem-host-transport",
      className: "form-select form-select-sm bg-black text-light border-secondary",
    },
    [
      el("option", {
        text: "OpenSSH (ssh / ControlMaster)",
        attrs: { value: "ssh", ...(transportMode === "ssh" ? { selected: "selected" } : {}) },
      }),
      el("option", {
        text: "Google Cloud IAP (Native Tunnel)",
        attrs: { value: "gcp-iap", ...(transportMode === "gcp-iap" ? { selected: "selected" } : {}) },
      }),
    ],
  );
  const iapProjectInp = el("input", {
    id: "rem-iap-project",
    className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
    attrs: {
      type: "text",
      value: editing?.iap?.project ?? "",
      placeholder: "my-gcp-project-id",
    },
  });
  const iapInstanceInp = el("input", {
    id: "rem-iap-instance",
    className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
    attrs: {
      type: "text",
      value: editing?.iap?.instance ?? "",
      placeholder: "gce-vm-name",
    },
  });
  const iapZoneInp = el("input", {
    id: "rem-iap-zone",
    className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
    attrs: {
      type: "text",
      value: editing?.iap?.zone ?? "",
      placeholder: "us-central1-a (optional; auto-discovered if blank)",
    },
  });
  const iapAccountInp = el("input", {
    id: "rem-iap-account",
    className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
    attrs: {
      type: "text",
      value: editing?.iap?.account ?? "",
      placeholder: "you@company.com (Google account for IAP / OS Login)",
    },
  });
  const iapSshUserInp = el("input", {
    id: "rem-iap-ssh-user",
    className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
    attrs: {
      type: "text",
      value: editing?.iap?.sshUser ?? "",
      placeholder: "optional POSIX user override (when OS Login is off)",
    },
  });
  const iapNicInp = el("input", {
    id: "rem-iap-nic",
    className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
    attrs: {
      type: "text",
      value: editing?.iap?.nic ?? "",
      placeholder: "nic0",
    },
  });
  const iapCredFileInp = el("input", {
    id: "rem-iap-credfile",
    className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
    attrs: {
      type: "text",
      value: editing?.iap?.credentialsFile ?? "",
      placeholder: "optional path to credentials / ADC JSON file",
    },
  });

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
      min: "1",
      max: "65535",
      value: editing?.port ? String(editing.port) : "",
      placeholder: "22",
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
  const proxyPathInp = el("input", {
    id: "rem-host-proxy",
    className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
    attrs: {
      type: "text",
      value: editing?.proxyPath ?? "",
      placeholder: "optional: remote binary path, or local:/path/to/binary to upload",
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
    { className: "alert alert-warning py-2 px-3 small mt-2 mb-0" },
    [
      el("div", {
        className: "fw-semibold mb-1",
        text: "Brain-Remote Security Boundary",
      }),
      el("p", {
        className: "mb-2",
        text: "In brain-remote mode, the agent daemon runs directly on the remote host using that machine's own API keys and continues running after this machine disconnects. Your local credentials are never sent.",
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

  const snapshotValues = (): string =>
    JSON.stringify({
      transport: transportSel.value,
      id: idInp.value,
      ssh: sshInp.value,
      port: portInp.value,
      iapProject: iapProjectInp.value,
      iapInstance: iapInstanceInp.value,
      iapZone: iapZoneInp.value,
      iapAccount: iapAccountInp.value,
      iapSshUser: iapSshUserInp.value,
      iapNic: iapNicInp.value,
      iapCredFile: iapCredFileInp.value,
      label: labelInp.value,
      defaultRoot: defaultRootInp.value,
      proxyPath: proxyPathInp.value,
      provisioning: provSel.value,
      brainRemoteEnabled: brainRemoteCb.checked,
      brainRemoteConsented: consentCb.checked,
    });

  const initialSnapshot = snapshotValues();
  let saving = false;
  let closingConfirmed = false;

  const isDirty = (): boolean => snapshotValues() !== initialSnapshot;

  const dirtyBadgeEl = el("span", {
    className: "badge text-bg-warning text-dark",
    text: "Unsaved",
  });
  dirtyBadgeEl.hidden = true;

  const syncDirty = (): void => {
    dirtyBadgeEl.hidden = !isDirty();
  };

  brainRemoteCb.addEventListener("change", () => {
    consentCard.hidden = !brainRemoteCb.checked;
    syncDirty();
  });
  consentCb.addEventListener("change", syncDirty);
  provSel.addEventListener("change", syncDirty);
  for (const inp of [
    idInp,
    sshInp,
    portInp,
    iapProjectInp,
    iapInstanceInp,
    iapZoneInp,
    iapAccountInp,
    iapSshUserInp,
    iapNicInp,
    iapCredFileInp,
    labelInp,
    defaultRootInp,
    proxyPathInp,
  ]) {
    inp.addEventListener("input", syncDirty);
  }

  const formErrEl = el("div", {
    className: "alert alert-danger py-2 px-3 small mb-3 pre-wrap",
    attrs: { role: "alert" },
  });
  formErrEl.hidden = true;
  const setFormErr = (msg: string): void => {
    formErrEl.textContent = msg;
    formErrEl.hidden = !msg;
  };

  const requestClose = async (): Promise<void> => {
    if (saving) return;
    if (isDirty() && !closingConfirmed) {
      const discard = await confirmAction({
        title: "Unsaved SSH host changes",
        body: "You have unsaved changes. Discard them and close?",
        confirmLabel: "Discard",
        danger: true,
      });
      if (!discard) return;
    }
    closingConfirmed = true;
    dlg.close();
  };

  dlg.addEventListener("cancel", (ev) => {
    if (saving || (isDirty() && !closingConfirmed)) {
      ev.preventDefault();
      void requestClose();
    }
  });
  attachBackdropDismiss(dlg, () => {
    void requestClose();
  });

  const closeBtn = btn(
    "Close (Esc)",
    "btn btn-sm btn-outline-secondary py-0",
    () => {
      void requestClose();
    },
    { "aria-label": "Close SSH host form" },
  );

  const headEl = el("div", { className: "sag-prov-modal-head" }, [
    el("div", { className: "sag-prov-modal-title-wrap" }, [
      el("h3", {
        className: "h6 mb-0 fw-semibold",
        text: editing ? `Edit Remote Host "${editing.id}"` : "Add Remote Host",
      }),
    ]),
    closeBtn,
  ]);

  const aliasChips = el("div", { className: "d-flex flex-wrap gap-1 mb-2" });
  if (!editing && aliases.length > 0) {
    aliasChips.appendChild(
      el("span", { className: "small text-secondary me-1 align-self-center", text: "~/.ssh/config:" }),
    );
    for (const alias of aliases.slice(0, 10)) {
      const existing = findExistingHostForAlias(alias, existingHosts);
      if (existing) {
        const chip = btn(
          `${alias} ✓`,
          "btn btn-sm btn-outline-secondary py-0 font-monospace",
          () => {},
        );
        chip.disabled = true;
        chip.title = `Already configured as "${existing.id}"`;
        aliasChips.appendChild(chip);
      } else {
        aliasChips.appendChild(
          btn(alias, "btn btn-sm btn-outline-secondary py-0 font-monospace", () => {
            sshInp.value = alias;
            if (!idInp.value.trim()) {
              idInp.value = alias;
            }
            setFormErr("");
            syncDirty();
          }),
        );
      }
    }
  }

  const folderPickerSlot = el("div", { className: "mt-2" });
  let folderPickerOpen = false;
  const defaultRootRow = editing
    ? el("div", { className: "d-flex gap-1" }, [
        defaultRootInp,
        btn("Browse...", "btn btn-sm btn-outline-secondary text-nowrap", () => {
          if (folderPickerOpen) {
            clearNode(folderPickerSlot);
            folderPickerOpen = false;
            return;
          }
          folderPickerOpen = true;
          clearNode(folderPickerSlot);
          folderPickerSlot.appendChild(
            renderInlineRemoteFolderPicker({
              hostId: editing.id,
              initialPath: normalizeRemoteBrowseStart(defaultRootInp.value),
              onPick: (pickedPath) => {
                defaultRootInp.value = pickedPath;
                clearNode(folderPickerSlot);
                folderPickerOpen = false;
                syncDirty();
              },
              onClose: () => {
                clearNode(folderPickerSlot);
                folderPickerOpen = false;
              },
            }),
          );
        }),
      ])
    : defaultRootInp;

  const sshSection = el("div", undefined, [
    ...(aliasChips.childNodes.length > 0 ? [aliasChips] : []),
    aliasDatalist,
    el("div", { className: "mb-2" }, [
      el("label", { className: "form-label small mb-1", text: "SSH Host / Alias", attrs: { for: "rem-host-ssh" } }),
      sshInp,
    ]),
  ]);

  const iapSection = el("div", undefined, [
    el("div", { className: "row g-2 mb-2" }, [
      el("div", { className: "col-12 col-md-6" }, [
        el("label", { className: "form-label small mb-1", text: "GCP Project ID", attrs: { for: "rem-iap-project" } }),
        iapProjectInp,
      ]),
      el("div", { className: "col-12 col-md-6" }, [
        el("label", { className: "form-label small mb-1", text: "GCE VM Instance", attrs: { for: "rem-iap-instance" } }),
        iapInstanceInp,
      ]),
    ]),
    el("div", { className: "row g-2 mb-2" }, [
      el("div", { className: "col-12 col-md-4" }, [
        el("label", { className: "form-label small mb-1", text: "Zone (optional)", attrs: { for: "rem-iap-zone" } }),
        iapZoneInp,
      ]),
      el("div", { className: "col-12 col-md-4" }, [
        el("label", { className: "form-label small mb-1", text: "Google Account", attrs: { for: "rem-iap-account" } }),
        iapAccountInp,
      ]),
      el("div", { className: "col-12 col-md-4" }, [
        el("label", { className: "form-label small mb-1", text: "SSH User (optional)", attrs: { for: "rem-iap-ssh-user" } }),
        iapSshUserInp,
      ]),
    ]),
    el("div", { className: "row g-2 mb-2" }, [
      el("div", { className: "col-12 col-md-4" }, [
        el("label", { className: "form-label small mb-1", text: "Network Interface (NIC)", attrs: { for: "rem-iap-nic" } }),
        iapNicInp,
      ]),
      el("div", { className: "col-12 col-md-8" }, [
        el("label", { className: "form-label small mb-1", text: "Credentials / ADC File (optional)", attrs: { for: "rem-iap-credfile" } }),
        iapCredFileInp,
      ]),
    ]),
  ]);

  const syncTransportFields = (): void => {
    transportMode = transportSel.value === "gcp-iap" ? "gcp-iap" : "ssh";
    sshSection.hidden = transportMode === "gcp-iap";
    iapSection.hidden = transportMode !== "gcp-iap";
  };
  syncTransportFields();
  transportSel.addEventListener("change", () => {
    syncTransportFields();
    setFormErr("");
    syncDirty();
  });

  const bodyEl = el("div", { className: "sag-prov-modal-body" }, [
    formErrEl,
    el("div", { className: "small fw-semibold text-uppercase text-secondary mb-2", text: "Connection" }),
    el("div", { className: "row g-2 mb-2" }, [
      el("div", { className: "col-12 col-md-5" }, [
        el("label", { className: "form-label small mb-1", text: "Connection Type", attrs: { for: "rem-host-transport" } }),
        transportSel,
      ]),
      el("div", { className: "col-12 col-md-4" }, [
        el("label", { className: "form-label small mb-1", text: "Profile ID", attrs: { for: "rem-host-id" } }),
        idInp,
      ]),
      el("div", { className: "col-12 col-md-3" }, [
        el("label", { className: "form-label small mb-1", text: "Port", attrs: { for: "rem-host-port" } }),
        portInp,
      ]),
    ]),
    sshSection,
    iapSection,
    el("div", { className: "row g-2 mb-2" }, [
      el("div", { className: "col-12 col-md-5" }, [
        el("label", { className: "form-label small mb-1", text: "Display Label", attrs: { for: "rem-host-label" } }),
        labelInp,
      ]),
      el("div", { className: "col-12 col-md-7" }, [
        el("label", { className: "form-label small mb-1", text: "Default Remote Path", attrs: { for: "rem-host-root" } }),
        defaultRootRow,
        folderPickerSlot,
      ]),
    ]),
    el("div", { className: "border-top border-secondary pt-3 mt-3" }, [
      el("div", { className: "small fw-semibold text-uppercase text-secondary mb-2", text: "Binary & Daemon" }),
      el("div", { className: "mb-2" }, [
        el("label", { className: "form-label small mb-1", text: "Binary Provisioning", attrs: { for: "rem-host-prov" } }),
        provSel,
      ]),
      el("div", { className: "mb-2" }, [
        el("label", { className: "form-label small mb-1", text: "Sagittarius Binary Path", attrs: { for: "rem-host-proxy" } }),
        proxyPathInp,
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
    ]),
  ]);

  const saveLabel = editing ? "Save Changes" : "Add Host";
  const cancelBtn = btn("Cancel", "btn btn-sm btn-outline-secondary", () => {
    void requestClose();
  });
  const saveBtn = btn(saveLabel, "btn btn-sm btn-primary", () => {
    void handleSave();
  });

  const handleSave = async (): Promise<void> => {
    if (saving) return;
    const isIAP = transportSel.value === "gcp-iap";
    const ssh = sshInp.value.trim();
    const project = iapProjectInp.value.trim();
    const instance = iapInstanceInp.value.trim();
    const zone = iapZoneInp.value.trim();
    const account = iapAccountInp.value.trim();
    const sshUser = iapSshUserInp.value.trim();
    const nic = iapNicInp.value.trim();
    const credentialsFile = iapCredFileInp.value.trim();

    let port: number | undefined;
    if (isIAP) {
      if (!project) {
        setFormErr("GCP Project ID is required for IAP connections.");
        iapProjectInp.focus();
        return;
      }
      if (!instance) {
        setFormErr("GCE VM Instance name is required for IAP connections.");
        iapInstanceInp.focus();
        return;
      }
    } else if (!ssh) {
      setFormErr("SSH destination or host alias is required.");
      sshInp.focus();
      return;
    }
    const rawPort = portInp.value.trim();
    if (rawPort !== "") {
      const parsedPort = Number(rawPort);
      if (!Number.isInteger(parsedPort) || parsedPort < 1 || parsedPort > 65535) {
        setFormErr("Port must be a whole number between 1 and 65535.");
        portInp.focus();
        return;
      }
      port = parsedPort;
    }
    if (brainRemoteCb.checked && !consentCb.checked) {
      setFormErr("Explicit consent is required to enable brain-remote mode.");
      consentCb.focus();
      return;
    }

    setFormErr("");
    saving = true;
    saveBtn.disabled = true;
    saveBtn.textContent = "Saving...";
    cancelBtn.disabled = true;
    closeBtn.disabled = true;

    try {
      const saved = await rpc.remoteSave({
        id: idInp.value.trim(),
        transport: isIAP ? "gcp-iap" : "ssh",
        ssh: isIAP ? "" : ssh,
        ...(isIAP
          ? {
              iap: {
                project,
                instance,
                ...(zone ? { zone } : {}),
                ...(account ? { account } : {}),
                ...(sshUser ? { sshUser } : {}),
                ...(nic ? { nic } : {}),
                ...(credentialsFile ? { credentialsFile } : {}),
              },
            }
          : {}),
        ...(port !== undefined ? { port } : {}),
        label: labelInp.value.trim(),
        defaultRoot: defaultRootInp.value.trim(),
        proxyPath: proxyPathInp.value.trim(),
        provisioning: provSel.value,
        brainRemoteEnabled: brainRemoteCb.checked,
        grantBrainConsent: brainRemoteCb.checked && consentCb.checked,
        createOnly: !editing,
      });
      closingConfirmed = true;
      dlg.close();
      await onSaved(saved);
    } catch (e) {
      setFormErr(formatError(e));
    } finally {
      if (!closingConfirmed) {
        saving = false;
        saveBtn.disabled = false;
        saveBtn.textContent = saveLabel;
        cancelBtn.disabled = false;
        closeBtn.disabled = false;
      }
    }
  };

  bodyEl.addEventListener("keydown", (ev) => {
    if (isIMEComposing(ev)) return;
    if (ev.key === "Enter" && ev.target instanceof HTMLInputElement && ev.target.type !== "checkbox" && !ev.defaultPrevented) {
      ev.preventDefault();
      void handleSave();
    }
  });

  const footerEl = el("div", { className: "sag-prov-modal-footer" }, [
    el("div", { className: "d-flex align-items-center gap-2" }, [dirtyBadgeEl]),
    el("div", { className: "d-flex align-items-center gap-2" }, [cancelBtn, saveBtn]),
  ]);

  dlg.append(headEl, bodyEl, footerEl);
  dlg.showModal();
  requestAnimationFrame(() => {
    if (transportMode === "gcp-iap") {
      iapProjectInp.focus();
    } else {
      sshInp.focus();
    }
  });
}

export async function renderRemoteHostsBody(
  bodyEl: HTMLElement,
  ws: WorkspaceController,
  openBrowseForHost: (hostId: string) => void,
): Promise<void> {
  const hostStatus = new Map<string, HostStatus>();
  const statusSlots = new Map<string, HTMLElement>();
  const rowControls = new Map<string, HostRowControls>();

  const setRowBusy = (hostId: string, st: HostStatus | undefined): void => {
    const ctrls = rowControls.get(hostId);
    if (!ctrls) return;
    const busy = isBusy(st);
    ctrls.testBtn.disabled = busy;
    ctrls.testBtn.textContent = st?.kind === "testing" ? "Testing..." : "Test";
    ctrls.editBtn.disabled = busy;
    ctrls.removeBtn.disabled = busy;
  };

  const dismissStatus = (h: RemoteHostItem): void => {
    hostStatus.delete(h.id);
    setRowBusy(h.id, undefined);
    const slot = statusSlots.get(h.id);
    if (slot) clearNode(slot);
  };

  const showStatus = (h: RemoteHostItem, st: HostStatus, scroll = true): void => {
    hostStatus.set(h.id, st);
    setRowBusy(h.id, st);
    const slot = statusSlots.get(h.id);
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
    const prevStatus = prev?.kind === "result" ? binaryStatusOf(prev.res) : undefined;
    const outcome = describeProvisionOutcome(prevStatus, h.label || h.id);
    showStatus(h, { kind: "installing", message: outcome.inProgressText });
    try {
      await rpc.remoteProvision(h.id, true);
    } catch (e) {
      showStatus(h, {
        kind: "error",
        message: `${outcome.errorPrefix} failed: ${formatError(e)}`,
      });
      return;
    }
    // Re-test so the card shows what is actually on the host now.
    await testHost(h, outcome.successNote);
    await ws.refreshLists();
    await load();
    statusSlots.get(h.id)?.scrollIntoView({ block: "nearest" });
  };

  let loadSeq = 0;
  const load = async (flash = "", isErr = false): Promise<void> => {
    const seq = ++loadSeq;
    if (!bodyEl.firstChild) {
      bodyEl.appendChild(
        el("div", { className: "text-secondary small py-2", text: "Loading remote hosts..." }),
      );
    }
    let hosts: RemoteHostItem[] = [];
    let aliases: string[] = [];
    try {
      const res = await rpc.remoteList();
      if (seq !== loadSeq || !bodyEl.isConnected) return;
      hosts = res.hosts ?? [];
      aliases = res.sshAliases ?? [];
      ws.setRemoteHosts(hosts, aliases);
    } catch (e) {
      if (seq !== loadSeq || !bodyEl.isConnected) return;
      clearNode(bodyEl);
      statusSlots.clear();
      rowControls.clear();
      bodyEl.appendChild(
        el("div", { className: "alert alert-danger small mb-0", text: formatError(e) }),
      );
      return;
    }

    clearNode(bodyEl);
    statusSlots.clear();
    rowControls.clear();

    const openHostModal = (editing: RemoteHostItem | null, initialAlias?: string): void => {
      openRemoteHostModal({
        editing,
        existingHosts: hosts,
        aliases,
        ...(initialAlias ? { initialAlias } : {}),
        onSaved: async (saved) => {
          hostStatus.delete(saved.id);
          if (editing && editing.id !== saved.id) {
            hostStatus.delete(editing.id);
          }
          await ws.refreshLists();
          await load(`Saved remote host "${saved.id}".`);
        },
      });
    };

    const openDiscoverModal = (): void => {
      openDiscoverGCPModal({
        onAdded: async (added) => {
          await ws.refreshLists();
          const noun = added.length === 1 ? "host" : "hosts";
          await load(`Added ${added.length} Google Cloud IAP ${noun}.`);
        },
      });
    };

    bodyEl.appendChild(
      el("div", { className: "sag-prov-header" }, [
        el("div", undefined, [
          el("h3", { className: "sag-prov-title", text: "Remote Hosts" }),
          el("p", {
            className: "sag-prov-subtitle",
            text: "Manage remote workspaces over OpenSSH or native Google Cloud IAP.",
          }),
        ]),
        el("div", { className: "sag-prov-header-actions d-flex gap-2" }, [
          btn("Discover GCP VMs…", "btn btn-sm btn-outline-info", () => {
            openDiscoverModal();
          }),
          btn("+ Add Remote Host", "btn btn-sm btn-primary", () => {
            openHostModal(null);
          }),
        ]),
      ]),
    );

    if (flash) {
      bodyEl.appendChild(
        el("div", {
          className: isErr ? "alert alert-danger py-2 small" : "alert alert-info py-2 small",
          text: flash,
        }),
      );
    }

    if (hosts.length === 0) {
      const emptyChildren: HTMLElement[] = [
        el("div", { className: "fw-semibold mb-1", text: "No remote hosts configured yet" }),
        el("p", {
          className: "small text-secondary mb-3",
          text: "Run tools on a remote Linux or macOS machine over OpenSSH or native Google Cloud IAP while keeping your LLM API keys and turn loop on this machine.",
        }),
        el("div", { className: "d-flex flex-wrap justify-content-center gap-2" }, [
          btn("+ Add Remote Host", "btn btn-sm btn-primary", () => {
            openHostModal(null);
          }),
          btn("Discover GCP VMs…", "btn btn-sm btn-outline-info", () => {
            openDiscoverModal();
          }),
        ]),
      ];
      if (aliases.length > 0) {
        const quickChips = el("div", {
          className: "d-flex flex-wrap justify-content-center align-items-center gap-1 mt-3",
        });
        quickChips.appendChild(
          el("span", { className: "small text-secondary me-1", text: "Quick-add from ~/.ssh/config:" }),
        );
        for (const alias of aliases.slice(0, 10)) {
          quickChips.appendChild(
            btn(alias, "btn btn-sm btn-outline-secondary py-0 font-monospace", () => {
              openHostModal(null, alias);
            }),
          );
        }
        emptyChildren.push(quickChips);
      }
      bodyEl.appendChild(el("div", { className: "sag-prov-empty" }, emptyChildren));
      return;
    }

    const list = el("div", { className: "list-group mb-3" });
    for (const h of hosts) {
      const isIAP = h.transport === "gcp-iap" || (!h.ssh && Boolean(h.iap));
      const targetText = formatRemoteHostTarget(h);
      const badge = formatHostStateBadge(h.id, h.state, h.brainRemoteEnabled);
      const titleRow = el("div", { className: "d-flex align-items-center gap-2 flex-wrap" }, [
        el("span", {
          className: badge ? badge.dotClass : "sag-status-dot",
          attrs: { "aria-hidden": "true" },
        }),
        el("span", { className: "fw-semibold", text: h.label || h.id }),
        ...(isIAP
          ? [el("span", { className: "badge text-bg-info text-dark", text: "IAP" })]
          : []),
        el("code", { className: "small text-info", text: targetText }),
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
      if (isIAP && h.iap?.account) subParts.push(`account: ${h.iap.account}`);
      if (h.defaultRoot) subParts.push(`default: ${h.defaultRoot}`);
      if (h.remoteOS && h.remoteArch) subParts.push(`${h.remoteOS}/${h.remoteArch}`);
      if (h.remoteVersion) subParts.push(h.remoteVersion);

      const testBtn = btn("Test", "btn btn-sm btn-outline-light py-0", () => {
        if (!isBusy(hostStatus.get(h.id))) void testHost(h);
      });
      const editBtn = btn("Edit", "btn btn-sm btn-outline-secondary py-0", () => {
        if (!isBusy(hostStatus.get(h.id))) openHostModal(h);
      });
      const removeBtn = btn("Remove", "btn btn-sm btn-outline-danger py-0", () => {
        if (isBusy(hostStatus.get(h.id))) return;
        void (async () => {
          const confirmed = await confirmAction({
            title: `Remove SSH Host "${h.label || h.id}"`,
            body: `Remove "${h.id}" (${targetText})? Active remote sessions and terminals on this host will be disconnected.`,
            confirmLabel: "Remove Host",
            danger: true,
          });
          if (!confirmed) return;
          testBtn.disabled = true;
          editBtn.disabled = true;
          removeBtn.disabled = true;
          try {
            await rpc.remoteRemove(h.id);
            hostStatus.delete(h.id);
            await ws.refreshLists();
            await load(`Removed remote host "${h.id}".`);
          } catch (e) {
            await load(formatError(e), true);
          }
        })();
      });
      rowControls.set(h.id, { testBtn, editBtn, removeBtn });
      const statusSlot = el("div", { className: "w-100" });
      statusSlots.set(h.id, statusSlot);

      const actions = el("div", { className: "d-flex flex-wrap gap-1 flex-shrink-0" }, [
        btn("Open Folder...", "btn btn-sm btn-outline-info py-0", () => {
          openBrowseForHost(h.id);
        }),
        testBtn,
        editBtn,
        removeBtn,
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
  };

  await load();
}

/** Options for openDiscoverGCPModal. */
export interface DiscoverGCPModalOptions {
  /** Optional GCP project ID to prefill before listing VMs. */
  initialProject?: string;
  /** Optional Google account email to prefill before listing VMs. */
  initialAccount?: string;
  /** Optional credentials or ADC JSON file path to prefill before listing VMs. */
  initialCredentialsFile?: string;
  /** Runs after one or more selected VMs are saved as gcp-iap host profiles. */
  onAdded: (added: RemoteHostItem[]) => void | Promise<void>;
}

const DUPLICATE_HOST_RE = /already exists|duplicate|conflict/i;

const GCP_AUTH_GUIDANCE =
  "Sign in with Google Cloud credentials first: run `gcloud auth application-default login`, or save a credentials JSON file with `sagittarius remote gcp-auth <account> --file <json>`.";

function instanceSelectionKey(inst: Pick<RemoteGCPInstance, "project" | "zone" | "name">): string {
  return `${inst.project}/${inst.zone}/${inst.name}`;
}

/**
 * Opens a stacked modal that discovers Google Compute Engine VMs in a GCP
 * project using standard ADC / gcloud / stored OAuth credentials and adds
 * selected VMs as native `gcp-iap` remote host profiles.
 */
export function openDiscoverGCPModal(opts: DiscoverGCPModalOptions): void {
  const dlg = el("dialog", {
    className: "sag-dialog-prov shadow-lg",
    attrs: { "aria-label": "Discover Google Cloud VMs" },
  });
  document.body.appendChild(dlg);
  dlg.addEventListener("close", () => {
    dlg.remove();
  });

  const inputCls =
    "form-control form-control-sm bg-black text-light border-secondary font-monospace";
  const projectInp = el("input", {
    id: "gcp-discover-project",
    className: inputCls,
    attrs: {
      type: "text",
      value: opts.initialProject?.trim() ?? "",
      placeholder: "my-gcp-project-id",
    },
  });
  const accountInp = el("input", {
    id: "gcp-discover-account",
    className: inputCls,
    attrs: {
      type: "text",
      value: opts.initialAccount?.trim() ?? "",
      placeholder: "you@company.com (optional Google account)",
    },
  });
  const credFileInp = el("input", {
    id: "gcp-discover-credfile",
    className: inputCls,
    attrs: {
      type: "text",
      value: opts.initialCredentialsFile?.trim() ?? "",
      placeholder: "optional path to credentials / ADC JSON file",
    },
  });

  const errEl = el("div", {
    className: "alert alert-danger py-2 px-3 small mb-3 pre-wrap",
    attrs: { role: "alert" },
  });
  errEl.hidden = true;

  const setError = (msg: string, includeAuthHint = false): void => {
    clearNode(errEl);
    if (!msg) {
      errEl.hidden = true;
      return;
    }
    errEl.hidden = false;
    errEl.appendChild(el("div", { text: msg }));
    if (includeAuthHint) {
      errEl.appendChild(el("div", { className: "mt-1 text-light opacity-75", text: GCP_AUTH_GUIDANCE }));
    }
  };

  let instances: RemoteGCPInstance[] = [];
  const selectedKeys = new Set<string>();
  const rowCheckboxes = new Map<string, HTMLInputElement>();
  let loading = false;
  let saving = false;

  const toolbarEl = el("div", {
    className: "d-flex flex-wrap align-items-center justify-content-between gap-2 mb-2",
  });
  toolbarEl.hidden = true;
  const countLabel = el("span", { className: "small text-secondary" });
  const listEl = el("div", { className: "list-group sag-gcp-vm-list mb-2" });
  const footerStatusEl = el("span", { className: "small text-secondary" });

  const closeBtn = btn(
    "Close (Esc)",
    "btn btn-sm btn-outline-secondary py-0",
    () => {
      if (!saving) dlg.close();
    },
    { "aria-label": "Close Discover GCP VMs modal" },
  );
  const cancelBtn = btn("Cancel", "btn btn-sm btn-outline-secondary", () => {
    if (!saving) dlg.close();
  });
  const listBtn = btn("List VMs", "btn btn-sm btn-outline-light text-nowrap", () => {
    void discover(false);
  });
  const addBtn = btn("Add Selected (0)", "btn btn-sm btn-primary", () => {
    void addSelected();
  });
  addBtn.disabled = true;

  const syncSelectionUI = (): void => {
    const count = selectedKeys.size;
    addBtn.textContent = saving ? "Adding..." : `Add Selected (${count})`;
    addBtn.disabled = saving || loading || count === 0;
    footerStatusEl.textContent =
      count > 0 ? `${count} ${count === 1 ? "VM" : "VMs"} selected` : "";
  };

  const selectRunningBtn = btn("Select Running", "btn btn-sm btn-outline-secondary py-0", () => {
    for (const inst of instances) {
      if (inst.alreadyConfigured) continue;
      const key = instanceSelectionKey(inst);
      const isRunning = (inst.status ?? "").toUpperCase() === "RUNNING";
      if (isRunning) {
        selectedKeys.add(key);
        const cb = rowCheckboxes.get(key);
        if (cb) cb.checked = true;
      }
    }
    syncSelectionUI();
  });

  const clearSelBtn = btn("Clear", "btn btn-sm btn-outline-secondary py-0", () => {
    selectedKeys.clear();
    for (const cb of rowCheckboxes.values()) {
      cb.checked = false;
    }
    syncSelectionUI();
  });

  toolbarEl.append(
    countLabel,
    el("div", { className: "d-flex gap-1" }, [selectRunningBtn, clearSelBtn]),
  );

  const renderInstances = (resolvedProject: string): void => {
    clearNode(listEl);
    rowCheckboxes.clear();
    const validKeys = new Set<string>();
    for (const inst of instances) {
      if (!inst.alreadyConfigured) validKeys.add(instanceSelectionKey(inst));
    }
    for (const k of [...selectedKeys]) {
      if (!validKeys.has(k)) selectedKeys.delete(k);
    }

    if (instances.length === 0) {
      toolbarEl.hidden = true;
      const msg = resolvedProject
        ? `No Compute Engine VMs found in project "${resolvedProject}".`
        : "Enter a GCP Project ID above and click List VMs.";
      listEl.appendChild(
        el("div", {
          className: "list-group-item bg-dark text-secondary border-secondary small py-3 text-center",
          text: msg,
        }),
      );
      syncSelectionUI();
      return;
    }

    toolbarEl.hidden = false;
    const alreadyCount = instances.filter((i) => i.alreadyConfigured).length;
    const selectableCount = instances.length - alreadyCount;
    countLabel.textContent =
      alreadyCount > 0
        ? `${instances.length} VMs found (${selectableCount} selectable · ${alreadyCount} already added)`
        : `${instances.length} ${instances.length === 1 ? "VM" : "VMs"} found`;

    for (const inst of instances) {
      const key = instanceSelectionKey(inst);
      const isAlready = Boolean(inst.alreadyConfigured);
      const isRunning = (inst.status ?? "").toUpperCase() === "RUNNING";
      const cb = el("input", {
        className: "form-check-input mt-0 flex-shrink-0",
        attrs: {
          type: "checkbox",
          ...(isAlready ? { disabled: "disabled" } : {}),
          "aria-label": `Select VM ${inst.name} in ${inst.zone}`,
        },
      });
      cb.checked = !isAlready && selectedKeys.has(key);
      cb.addEventListener("change", () => {
        if (cb.checked) selectedKeys.add(key);
        else selectedKeys.delete(key);
        syncSelectionUI();
      });
      rowCheckboxes.set(key, cb);

      const metaParts: string[] = [inst.zone];
      if (inst.machineType) metaParts.push(inst.machineType);
      if (inst.internalIp) metaParts.push(inst.internalIp);

      const badges: HTMLElement[] = [];
      if (inst.status) {
        badges.push(
          el("span", {
            className: isRunning ? "badge text-bg-success" : "badge text-bg-secondary",
            text: inst.status,
          }),
        );
      }
      if (isAlready) {
        badges.push(el("span", { className: "badge text-bg-secondary", text: "Already added" }));
      }

      const row = el(
        "label",
        {
          className:
            "list-group-item bg-dark text-light border-secondary d-flex align-items-center gap-2 py-2",
        },
        [
          cb,
          el("div", { className: "min-w-0 flex-grow-1" }, [
            el("div", { className: "d-flex align-items-center gap-2 flex-wrap" }, [
              el("span", { className: "fw-semibold font-monospace small", text: inst.name }),
              ...badges,
            ]),
            el("div", {
              className: "small text-secondary font-monospace text-truncate",
              text: metaParts.join(" · "),
            }),
          ]),
        ],
      );
      listEl.appendChild(row);
    }
    syncSelectionUI();
  };

  let discoverSeq = 0;
  const discover = async (isInitial: boolean): Promise<void> => {
    const seq = ++discoverSeq;
    const project = projectInp.value.trim();
    const account = accountInp.value.trim();
    const credentialsFile = credFileInp.value.trim();

    if (!isInitial && !project) {
      setError("Enter a GCP Project ID to list Compute Engine VMs.");
      projectInp.focus();
      return;
    }

    loading = true;
    listBtn.disabled = true;
    listBtn.textContent = "Listing...";
    setError("");
    clearNode(listEl);
    listEl.appendChild(
      el("div", {
        className: "list-group-item bg-dark text-secondary border-secondary small py-3 text-center",
        attrs: { role: "status" },
        text: project ? `Listing VMs in ${project}...` : "Checking default Google Cloud project...",
      }),
    );
    syncSelectionUI();

    try {
      const res = await rpc.remoteDiscoverGCP({
        ...(project ? { project } : {}),
        ...(account ? { account } : {}),
        ...(credentialsFile ? { credentialsFile } : {}),
      });
      if (seq !== discoverSeq) return;
      const resolved = (res.project || res.defaultProject || project).trim();
      if (!projectInp.value.trim() && resolved) {
        projectInp.value = resolved;
      }
      instances = res.instances ?? [];
      selectedKeys.clear();
      renderInstances(resolved);
    } catch (e) {
      if (seq !== discoverSeq) return;
      instances = [];
      selectedKeys.clear();
      clearNode(listEl);
      toolbarEl.hidden = true;
      setError(formatError(e), true);
      listEl.appendChild(
        el("div", {
          className: "list-group-item bg-dark text-secondary border-secondary small py-3 text-center",
          text: "Could not list VMs. Check your project ID and Google Cloud credentials above.",
        }),
      );
      syncSelectionUI();
    } finally {
      if (seq === discoverSeq) {
        loading = false;
        listBtn.disabled = false;
        listBtn.textContent = "List VMs";
        syncSelectionUI();
      }
    }
  };

  const addSelected = async (): Promise<void> => {
    if (saving || selectedKeys.size === 0) return;
    const chosen = instances.filter(
      (i) => !i.alreadyConfigured && selectedKeys.has(instanceSelectionKey(i)),
    );
    if (chosen.length === 0) return;

    const account = accountInp.value.trim();
    const credentialsFile = credFileInp.value.trim();
    saving = true;
    listBtn.disabled = true;
    cancelBtn.disabled = true;
    closeBtn.disabled = true;
    setError("");
    syncSelectionUI();

    const added: RemoteHostItem[] = [];
    const errors: string[] = [];

    for (const inst of chosen) {
      const buildParams = (id: string) => ({
        id,
        transport: "gcp-iap" as const,
        ssh: "",
        iap: {
          project: inst.project,
          zone: inst.zone,
          instance: inst.name,
          ...(account ? { account } : {}),
          ...(credentialsFile ? { credentialsFile } : {}),
        },
        createOnly: true,
      });
      try {
        const saved = await rpc.remoteSave(buildParams(inst.name));
        added.push(saved);
        inst.alreadyConfigured = true;
        selectedKeys.delete(instanceSelectionKey(inst));
      } catch (firstErr) {
        const firstMsg = formatError(firstErr);
        if (DUPLICATE_HOST_RE.test(firstMsg) && inst.zone) {
          try {
            const saved = await rpc.remoteSave(buildParams(`${inst.name}-${inst.zone}`));
            added.push(saved);
            inst.alreadyConfigured = true;
            selectedKeys.delete(instanceSelectionKey(inst));
            continue;
          } catch (retryErr) {
            errors.push(`${inst.name} (${inst.zone}): ${formatError(retryErr)}`);
            continue;
          }
        }
        errors.push(`${inst.name} (${inst.zone}): ${firstMsg}`);
      }
    }

    saving = false;
    listBtn.disabled = false;
    cancelBtn.disabled = false;
    closeBtn.disabled = false;

    if (errors.length === 0 && added.length > 0) {
      dlg.close();
      await opts.onAdded(added);
      return;
    }

    if (added.length > 0) {
      await opts.onAdded(added);
    }
    renderInstances(projectInp.value.trim());
    if (errors.length > 0) {
      setError(`Some VMs could not be added:\n${errors.join("\n")}`);
    }
  };

  dlg.addEventListener("cancel", (ev) => {
    if (saving) ev.preventDefault();
  });
  attachBackdropDismiss(dlg, () => {
    if (!saving) dlg.close();
  });

  const credDetails = el("details", { className: "mb-3" }, [
    el("summary", {
      className: "small text-secondary mb-2",
      text: "Optional GCP Account / Credentials",
    }),
    el("div", { className: "row g-2 mt-1" }, [
      el("div", { className: "col-12 col-md-5" }, [
        el("label", {
          className: "form-label small mb-1",
          text: "Google Account",
          attrs: { for: "gcp-discover-account" },
        }),
        accountInp,
      ]),
      el("div", { className: "col-12 col-md-7" }, [
        el("label", {
          className: "form-label small mb-1",
          text: "Credentials / ADC JSON File",
          attrs: { for: "gcp-discover-credfile" },
        }),
        credFileInp,
      ]),
    ]),
    el("div", {
      className: "form-text text-secondary small mt-1",
      text: "Leave blank to use Application Default Credentials or gcloud CLI login.",
    }),
  ]);
  if (accountInp.value || credFileInp.value) {
    credDetails.open = true;
  }

  const headEl = el("div", { className: "sag-prov-modal-head" }, [
    el("div", { className: "sag-prov-modal-title-wrap" }, [
      el("h3", { className: "h6 mb-0 fw-semibold", text: "Discover Google Cloud VMs" }),
    ]),
    closeBtn,
  ]);

  const bodyEl = el("div", { className: "sag-prov-modal-body" }, [
    errEl,
    el("div", { className: "mb-2" }, [
      el("label", {
        className: "form-label small mb-1",
        text: "GCP Project ID",
        attrs: { for: "gcp-discover-project" },
      }),
      el("div", { className: "d-flex gap-2" }, [projectInp, listBtn]),
    ]),
    credDetails,
    toolbarEl,
    listEl,
  ]);

  bodyEl.addEventListener("keydown", (ev) => {
    if (isIMEComposing(ev)) return;
    if (
      ev.key === "Enter" &&
      ev.target instanceof HTMLInputElement &&
      ev.target.type !== "checkbox" &&
      !ev.defaultPrevented
    ) {
      ev.preventDefault();
      void discover(false);
    }
  });

  const footerEl = el("div", { className: "sag-prov-modal-footer" }, [
    el("div", { className: "d-flex align-items-center gap-2" }, [footerStatusEl]),
    el("div", { className: "d-flex align-items-center gap-2" }, [cancelBtn, addBtn]),
  ]);

  dlg.append(headEl, bodyEl, footerEl);
  dlg.showModal();
  requestAnimationFrame(() => projectInp.focus());
  void discover(true);
}

/** Options for openRunAsUserModal. */
export interface RunAsUserModalOptions {
  /** Workspace directory root path. */
  root: string;
  /** Remote host ID, or empty/omitted for local workspaces. */
  hostId?: string;
  /** Optional display label for the remote host. */
  hostLabel?: string;
  /** Currently configured sudo -u target user, if elevated. */
  currentUser?: string;
  /** Optional suggested POSIX username from a PermissionErrorData payload. */
  suggestedUser?: string;
  /** Called after project/setRunAs succeeds so the caller can refresh and reconnect. */
  onUpdated: (res: ProjectSetRunAsResult) => void | Promise<void>;
}

/**
 * Opens a stacked modal to configure, update, or disable per-workspace
 * `sudo -u <user>` elevation for a local or remote Unix workspace.
 */
export function openRunAsUserModal(opts: RunAsUserModalOptions): void {
  const hostId = opts.hostId?.trim() ?? "";
  const currentUser = opts.currentUser?.trim() ?? "";
  const initialUser = opts.suggestedUser?.trim() || currentUser;

  const dlg = el("dialog", {
    className: "sag-dialog-prov shadow-lg",
    attrs: { "aria-label": "Run Workspace as User (sudo -u)" },
  });
  document.body.appendChild(dlg);
  dlg.addEventListener("close", () => {
    dlg.remove();
  });

  const errEl = el("div", {
    className: "alert alert-danger py-2 px-3 small mb-3 pre-wrap",
    attrs: { role: "alert" },
  });
  errEl.hidden = true;
  const setErr = (msg: string): void => {
    errEl.textContent = msg;
    errEl.hidden = !msg;
  };

  const userInp = el("input", {
    id: "run-as-user-input",
    className: "form-control form-control-sm bg-black text-light border-secondary font-monospace",
    attrs: {
      type: "text",
      value: initialUser,
      placeholder: "e.g. www-data",
      autocomplete: "off",
    },
  });

  let submitting = false;
  const closeBtn = btn(
    "Close (Esc)",
    "btn btn-sm btn-outline-secondary py-0",
    () => {
      if (!submitting) dlg.close();
    },
    { "aria-label": "Close Run as user modal" },
  );
  const cancelBtn = btn("Cancel", "btn btn-sm btn-outline-secondary", () => {
    if (!submitting) dlg.close();
  });
  const applyBtn = btn("Apply & Reconnect", "btn btn-sm btn-primary", () => {
    void submit(userInp.value.trim(), false);
  });
  const disableBtn = currentUser
    ? btn("Disable sudo -u", "btn btn-sm btn-outline-warning", () => {
        void submit("", true);
      })
    : null;

  const setBusy = (busy: boolean, disabling: boolean): void => {
    submitting = busy;
    applyBtn.disabled = busy;
    applyBtn.textContent = busy && !disabling ? "Applying..." : "Apply & Reconnect";
    if (disableBtn) {
      disableBtn.disabled = busy;
      disableBtn.textContent = busy && disabling ? "Disabling..." : "Disable sudo -u";
    }
    cancelBtn.disabled = busy;
    closeBtn.disabled = busy;
  };

  const submit = async (targetUser: string, disabling: boolean): Promise<void> => {
    if (submitting) return;
    if (!disabling) {
      if (!targetUser || !isValidPosixUsername(targetUser)) {
        setErr(
          "Enter a valid POSIX username (lowercase a-z or _, followed by a-z, 0-9, _, or -, up to 32 characters).",
        );
        userInp.focus();
        return;
      }
    }
    setErr("");
    setBusy(true, disabling);
    try {
      const res = await rpc.projectSetRunAs({
        root: opts.root,
        ...(hostId ? { hostId } : {}),
        user: disabling ? "" : targetUser,
      });
      dlg.close();
      await opts.onUpdated(res);
    } catch (e) {
      setErr(formatError(e));
      setBusy(false, false);
    }
  };

  userInp.addEventListener("keydown", (ev) => {
    if (isIMEComposing(ev)) return;
    if (ev.key === "Enter" && !ev.defaultPrevented) {
      ev.preventDefault();
      void submit(userInp.value.trim(), false);
    }
  });
  dlg.addEventListener("cancel", (ev) => {
    if (submitting) ev.preventDefault();
  });
  attachBackdropDismiss(dlg, () => {
    if (!submitting) dlg.close();
  });

  const targetBadges: HTMLElement[] = [
    el("span", {
      className: hostId ? "badge text-bg-info text-dark" : "badge text-bg-secondary",
      text: hostId ? opts.hostLabel || hostId : "Local",
    }),
  ];
  if (currentUser) {
    targetBadges.push(
      el("span", {
        className: "badge text-bg-warning text-dark font-monospace",
        text: `sudo -u ${currentUser}`,
      }),
    );
  }

  const headEl = el("div", { className: "sag-prov-modal-head" }, [
    el("div", { className: "sag-prov-modal-title-wrap" }, [
      el("h3", { className: "h6 mb-0 fw-semibold", text: "Run Workspace as User (sudo -u)" }),
    ]),
    closeBtn,
  ]);

  const bodyEl = el("div", { className: "sag-prov-modal-body" }, [
    errEl,
    el("div", { className: "sag-inline-panel mb-3" }, [
      el("div", { className: "d-flex align-items-center gap-2 flex-wrap mb-1" }, targetBadges),
      el("div", {
        className: "small font-monospace text-light text-break",
        text: opts.root,
      }),
    ]),
    el("p", { className: "small text-secondary mb-3" }, [
      "Runs this workspace's file operations, ",
      el("code", { text: ".sagittarius" }),
      " setup, and shell commands as another user via ",
      el("code", { text: "sudo -n -u <user>" }),
      " (requires NOPASSWD sudoers permission).",
    ]),
    el("div", { className: "mb-2" }, [
      el("label", {
        className: "form-label small mb-1",
        text: "Target POSIX Username",
        attrs: { for: "run-as-user-input" },
      }),
      userInp,
      el("div", {
        className: "form-text text-secondary small",
        text: "Stored in global settings only so project repos cannot escalate themselves.",
      }),
    ]),
  ]);

  const footerEl = el("div", { className: "sag-prov-modal-footer" }, [
    el("div", { className: "d-flex align-items-center gap-2" }, [
      ...(disableBtn ? [disableBtn] : []),
    ]),
    el("div", { className: "d-flex align-items-center gap-2" }, [cancelBtn, applyBtn]),
  ]);

  dlg.append(headEl, bodyEl, footerEl);
  dlg.showModal();
  requestAnimationFrame(() => userInp.focus());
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
  /** Optional status notice callback (e.g. when Discover GCP VMs adds multiple hosts). */
  onNotice?: (message: string) => void;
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
  let transportMode: "ssh" | "gcp-iap" = "ssh";

  const sshInp = field("inline-host-ssh", "user@hostname or ~/.ssh/config alias");
  sshInp.setAttribute("list", "inline-host-aliases");
  const aliasList = el(
    "datalist",
    { id: "inline-host-aliases" },
    opts.aliases.map((a) => el("option", { attrs: { value: a } })),
  );
  const iapProjectInp = field("inline-iap-project", "my-gcp-project-id");
  const iapInstanceInp = field("inline-iap-instance", "gce-vm-name");
  const iapZoneInp = field("inline-iap-zone", "us-central1-a (optional, auto-detected)");
  const iapAccountInp = field("inline-iap-account", "optional Google email (multi-account)");
  const iapSshUserInp = field("inline-iap-ssh-user", "optional POSIX user override");
  const iapCredFileInp = field("inline-iap-credfile", "optional path to credentials / ADC JSON");
  const idInp = field("inline-host-id", "optional, derived from host or instance");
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
        chip.title = `Already added as "${existing.id}". Click to select.`;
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
    if (!msg) return;
    errBox.appendChild(el("div", { className: "alert alert-danger py-2 small mb-2", text: msg }));
  };
  const showInfo = (msg: string): void => {
    clearNode(errBox);
    if (!msg) return;
    errBox.appendChild(
      el("div", {
        className: "alert alert-info py-2 small mb-2",
        attrs: { role: "status" },
        text: msg,
      }),
    );
  };

  let saving = false;
  const saveBtn = btn("Add Host", "btn btn-sm btn-primary", () => {
    void save();
  });
  const save = async (): Promise<void> => {
    if (saving) return;
    const isIAP = transportMode === "gcp-iap";
    const ssh = sshInp.value.trim();
    const project = iapProjectInp.value.trim();
    const instance = iapInstanceInp.value.trim();
    const zone = iapZoneInp.value.trim();
    const account = iapAccountInp.value.trim();
    const sshUser = iapSshUserInp.value.trim();
    const credentialsFile = iapCredFileInp.value.trim();

    if (isIAP) {
      if (!project) {
        showError("Enter a GCP Project ID for Google Cloud IAP.");
        iapProjectInp.focus();
        return;
      }
      if (!instance) {
        showError("Enter a GCE VM Instance name for Google Cloud IAP.");
        iapInstanceInp.focus();
        return;
      }
    } else if (!ssh) {
      showError("Enter an SSH destination or a host alias.");
      sshInp.focus();
      return;
    }
    const parsedPort = Number.parseInt(portInp.value.trim(), 10);
    const port = Number.isFinite(parsedPort) && parsedPort > 0 ? parsedPort : undefined;
    showError("");
    saving = true;
    saveBtn.disabled = true;
    try {
      const saved = await rpc.remoteSave({
        id: idInp.value.trim(),
        transport: isIAP ? "gcp-iap" : "ssh",
        ssh: isIAP ? "" : ssh,
        ...(isIAP
          ? {
              iap: {
                project,
                instance,
                ...(zone ? { zone } : {}),
                ...(account ? { account } : {}),
                ...(sshUser ? { sshUser } : {}),
                ...(credentialsFile ? { credentialsFile } : {}),
              },
            }
          : {}),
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

  const sshSection = el("div", undefined, [
    ...(chips.childNodes.length > 0 ? [chips] : []),
    aliasList,
    el("div", { className: "mb-2" }, [
      el("label", {
        className: "form-label small mb-1",
        text: "SSH Host / Alias",
        attrs: { for: "inline-host-ssh" },
      }),
      sshInp,
    ]),
  ]);

  const discoverBtn = btn("Discover GCP VMs…", "btn btn-sm btn-outline-info", () => {
    const initialProject = iapProjectInp.value.trim();
    const initialAccount = iapAccountInp.value.trim();
    const initialCredentialsFile = iapCredFileInp.value.trim();
    openDiscoverGCPModal({
      ...(initialProject ? { initialProject } : {}),
      ...(initialAccount ? { initialAccount } : {}),
      ...(initialCredentialsFile ? { initialCredentialsFile } : {}),
      onAdded: async (added) => {
        const first = added[0];
        if (!first) return;
        const multiNote =
          added.length > 1
            ? `Added ${added.length} Google Cloud IAP hosts; selected "${first.label || first.id}" (${added.length - 1} more available in the host list).`
            : "";
        if (multiNote) {
          opts.onNotice?.(multiNote);
        }
        await opts.onSaved(first);
        if (multiNote && !opts.onNotice && panel.isConnected) {
          showInfo(multiNote);
        }
      },
    });
  });

  const iapSection = el("div", undefined, [
    el("div", { className: "d-flex justify-content-between align-items-center mb-2" }, [
      el("span", { className: "small text-secondary", text: "Native Google Cloud IAP tunnel" }),
      discoverBtn,
    ]),
    el("div", { className: "row g-2 mb-2" }, [
      col("col-12 col-md-6", "GCP Project", "inline-iap-project", iapProjectInp),
      col("col-12 col-md-6", "Instance Name", "inline-iap-instance", iapInstanceInp),
    ]),
    el("div", { className: "row g-2 mb-2" }, [
      col("col-12 col-md-6", "Zone (optional)", "inline-iap-zone", iapZoneInp),
      col("col-12 col-md-6", "SSH User (optional)", "inline-iap-ssh-user", iapSshUserInp),
    ]),
    el("div", { className: "row g-2 mb-2" }, [
      col("col-12 col-md-6", "Google Account (optional)", "inline-iap-account", iapAccountInp),
      col(
        "col-12 col-md-6",
        "Credentials / ADC File (optional)",
        "inline-iap-credfile",
        iapCredFileInp,
      ),
    ]),
  ]);

  const sshToggleBtn = btn(
    "OpenSSH",
    "btn btn-sm btn-primary",
    () => {
      setTransport("ssh");
    },
    { id: "inline-transport-ssh", "aria-pressed": "true" },
  );
  const iapToggleBtn = btn(
    "Google Cloud IAP",
    "btn btn-sm btn-outline-secondary",
    () => {
      setTransport("gcp-iap");
    },
    { id: "inline-transport-iap", "aria-pressed": "false" },
  );

  const setTransport = (next: "ssh" | "gcp-iap"): void => {
    transportMode = next;
    const isIAP = next === "gcp-iap";
    sshSection.hidden = isIAP;
    iapSection.hidden = !isIAP;
    sshToggleBtn.className = isIAP ? "btn btn-sm btn-outline-secondary" : "btn btn-sm btn-primary";
    iapToggleBtn.className = isIAP ? "btn btn-sm btn-primary" : "btn btn-sm btn-outline-secondary";
    sshToggleBtn.setAttribute("aria-pressed", isIAP ? "false" : "true");
    iapToggleBtn.setAttribute("aria-pressed", isIAP ? "true" : "false");
    showError("");
  };
  setTransport("ssh");

  const panel = el("div", { className: "sag-inline-panel mb-2" }, [
    el("div", { className: "small fw-semibold text-info mb-2", text: "Add Remote Host" }),
    errBox,
    el("div", { className: "mb-2" }, [
      el("div", { className: "form-label small mb-1", text: "Connection Type" }),
      el(
        "div",
        {
          className: "btn-group btn-group-sm",
          attrs: { role: "group", "aria-label": "Connection Type" },
        },
        [sshToggleBtn, iapToggleBtn],
      ),
    ]),
    sshSection,
    iapSection,
    el("div", { className: "row g-2 mb-2" }, [
      col("col-8 col-md-8", "Profile ID", "inline-host-id", idInp),
      col("col-4 col-md-4", "Port", "inline-host-port", portInp),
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
    if (isIMEComposing(ev)) return;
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
      current = "";
      header.textContent = target || "Remote home (~)";
      header.title = target || "";
      clearNode(list);
      list.appendChild(
        el(
          "div",
          {
            className:
              "alert alert-danger small py-2 mb-0 d-flex flex-wrap align-items-center justify-content-between gap-2",
            attrs: { role: "alert" },
          },
          [
            el("span", { text: formatError(e) }),
            btn("Browse Home (~)", "btn btn-sm btn-outline-light py-0 flex-shrink-0", () => {
              void load("");
            }),
          ],
        ),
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
  flash = "",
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

  let pendingNotice = "";
  const noteInlineAdd = (msg: string): void => {
    pendingNotice = msg;
    ws.showToast?.(msg);
  };

  // After an inline add, rebuild the dialog with the new host selected.
  const reopenWith = async (saved: RemoteHostItem): Promise<void> => {
    const nextFlash = pendingNotice;
    pendingNotice = "";
    await ws.refreshLists();
    await renderRemoteBrowseBody(bodyEl, ws, saved.id, onOpened, temporary, nextFlash);
  };

  if (hosts.length === 0) {
    bodyEl.append(
      el("p", {
        className: "small text-secondary mb-2",
        text: "No remote hosts yet. Add an OpenSSH or Google Cloud IAP host to browse its folders.",
      }),
      renderInlineAddHostForm({
        aliases,
        existingHosts: hosts,
        onNotice: noteInlineAdd,
        onSaved: reopenWith,
      }),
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
          text: `${h.label || h.id} (${formatRemoteHostTarget(h)})`,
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

  const loadDir = async (targetPath: string, syncInput = false): Promise<void> => {
    const seq = ++browseSeq;
    const reqHostId = activeHostId;
    if (syncInput) {
      pathInp.value = targetPath;
    }
    const before = pathInp.value;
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
      if (pathInp.value === before) {
        pathInp.value = res.path;
      }
      renderDirListing(entriesList, res, (next) => void loadDir(next, true));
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
    void loadDir(currentPath, true);
  };

  hostSel.addEventListener("change", () => {
    if (hostSel.value === ADD_SSH_HOST_VALUE) {
      clearNode(addHostSlot);
      addHostSlot.appendChild(
        renderInlineAddHostForm({
          aliases,
          existingHosts: hosts,
          onSelectExisting: selectBrowseHost,
          onNotice: noteInlineAdd,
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
    if (isIMEComposing(ev)) return;
    if (ev.key === "Enter" && !ev.defaultPrevented) {
      ev.preventDefault();
      void loadDir(pathInp.value.trim());
    }
  });

  const tempCb = el("input", {
    id: "rem-browse-temp",
    className: "form-check-input me-2",
    attrs: { type: "checkbox" },
  });
  tempCb.checked = temporary;

  // Install / update prompts come from the daemon's binary check, which
  // WorkspaceController.openAndSelectProject turns into a dialog.
  let opening = false;
  const openBtn = btn("Open Remote Workspace", "btn btn-sm btn-primary", () => {
    void openSelected();
  });
  const openSelected = async (): Promise<void> => {
    if (opening) return;
    const reqHostId = activeHostId;
    if (!reqHostId) return;
    const raw = pathInp.value.trim() || "~";
    opening = true;
    openBtn.disabled = true;
    let target = raw;
    try {
      if (raw.startsWith("~")) {
        let home = pathAc.homeFor(`ssh:${reqHostId}`);
        if (!home) {
          const res = await rpc.remoteBrowse(reqHostId, "~");
          home = (res.home || res.path || "").trim();
        }
        target = expandLeadingTilde(raw, home, "/");
      }
      while (target.length > 1 && target.endsWith("/")) {
        target = target.slice(0, -1);
      }
      if (!target || !target.startsWith("/")) {
        throw new Error("Could not resolve remote home directory. Enter an absolute POSIX path.");
      }
      await ws.openAndSelectProject(target, reqHostId, tempCb.checked ? { temporary: true } : undefined);
    } catch (e) {
      clearNode(entriesList);
      entriesList.appendChild(
        el("div", { className: "alert alert-danger small py-2 mb-0", text: formatError(e) }),
      );
      opening = false;
      openBtn.disabled = false;
      return;
    }
    opening = false;
    openBtn.disabled = false;
    onOpened();
  };

  bodyEl.append(
    ...(flash
      ? [
          el("div", {
            className: "alert alert-info py-2 small mb-2",
            attrs: { role: "status" },
            text: flash,
          }),
        ]
      : []),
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
    el("div", { className: "form-check mb-2" }, [
      tempCb,
      el("label", {
        className: "form-check-label small",
        text: "Temporary chat (deleted when closed)",
        attrs: { for: "rem-browse-temp" },
      }),
    ]),
    el("div", { className: "d-flex justify-content-between gap-2" }, [
      btn("Manage Hosts…", "btn btn-sm btn-outline-secondary", () => {
        ws.openRemoteHostsDialog();
      }),
      openBtn,
    ]),
  );

  await loadDir(currentPath);
}
